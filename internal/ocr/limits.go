package ocr

import (
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// These limits stop small crafted files from expanding into unbounded memory.
// They are deliberately far above real scans: A3 at 600 dpi is 70 megapixels
// and A4 at 1200 dpi is 139 megapixels.
const (
	// maxImagePixels applies to input images and rendered PDF pages. It also
	// admits photos from 200 megapixel phone cameras.
	maxImagePixels = 200_000_000
	// maxImageEdge is the largest side a JPEG can have.
	maxImageEdge = 65_535
	// maxCanvasPixels bounds images derived from accepted input, which deskewing
	// and page format matching may enlarge.
	maxCanvasPixels = 2 * maxImagePixels
	// maxRenderEdge stays below Tesseract's limit of 32,767 pixels per side and
	// leaves room for deskewing.
	maxRenderEdge = 32_000
	// minRenderDPI is the lowest resolution used to fit an oversized PDF page.
	// Pages that need less are larger than any real document.
	minRenderDPI = 36
	maxPDFPages  = 5_000
)

// decodeImageFile checks the dimensions in the header before allocating pixels.
func decodeImageFile(path string, maxPixels int64) (image.Image, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	header, _, err := image.DecodeConfig(file)
	if err != nil {
		return nil, err
	}
	width, height := int64(header.Width), int64(header.Height)
	// The edge check comes first so the multiplication cannot overflow.
	if width > maxImageEdge || height > maxImageEdge || width*height > maxPixels {
		return nil, fmt.Errorf("image %s is too large: %d x %d pixels; the limit is %d megapixels and %d pixels per side", filepath.Base(path), width, height, maxPixels/1_000_000, maxImageEdge)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	img, _, err := image.Decode(file)
	return img, err
}

func checkPDFPageCount(count int) error {
	if count > maxPDFPages {
		return fmt.Errorf("PDF has too many pages: %d; the limit is %d", count, maxPDFPages)
	}
	return nil
}

// pageRange is a run of consecutive pages rendered at one resolution.
type pageRange struct {
	first, last, dpi int
}

// planPDFRender bounds the pixels of every page before rendering. Oversized
// pages, common when photos or scans are saved at one point per pixel, are
// rendered at a lower resolution instead of being rejected.
func planPDFRender(ctx context.Context, path string, dpi int) ([]pageRange, error) {
	// pdftoppm renders the media box, while pdfinfo's page size is the crop box.
	info, err := commandStdout(ctx, "pdfinfo", "-box", "-f", "1", "-l", strconv.Itoa(maxPDFPages), path)
	if err != nil {
		return nil, err
	}
	count, err := parsePDFPageCount(info)
	if err != nil {
		return nil, err
	}
	if err := checkPDFPageCount(count); err != nil {
		return nil, err
	}
	sizes := parsePDFMediaBoxes(info)
	var ranges []pageRange
	for page := 1; page <= count; page++ {
		pageDPI := dpi
		// Poppler reports no box for pages it cannot load, and so cannot render.
		if size, ok := sizes[page]; ok {
			if pageDPI, err = fitRenderDPI(size, dpi); err != nil {
				return nil, fmt.Errorf("PDF page %d: %w", page, err)
			}
		}
		if last := len(ranges) - 1; last >= 0 && ranges[last].dpi == pageDPI {
			ranges[last].last = page
		} else {
			ranges = append(ranges, pageRange{first: page, last: page, dpi: pageDPI})
		}
	}
	return ranges, nil
}

type pdfPageSize struct {
	width, height float64 // points
}

func fitRenderDPI(size pdfPageSize, dpi int) (int, error) {
	if size.width <= 0 || size.height <= 0 {
		return dpi, nil
	}
	// Leave 1% for pdftoppm rounding partial pixels up.
	byArea := 72 * math.Sqrt(0.99*maxImagePixels/size.width/size.height)
	byEdge := 72 * maxRenderEdge / math.Max(size.width, size.height)
	fit := math.Min(byArea, byEdge)
	if fit >= float64(dpi) {
		return dpi, nil
	}
	if math.IsNaN(fit) || fit < minRenderDPI {
		return 0, fmt.Errorf("page is too large to render: %.0f x %.0f points", size.width, size.height)
	}
	return int(fit), nil
}

var mediaBoxLine = regexp.MustCompile(`^Page\s+(\d+)\s+MediaBox:\s+(\S+)\s+(\S+)\s+(\S+)\s+(\S+)\s*$`)

func parsePDFMediaBoxes(info string) map[int]pdfPageSize {
	sizes := map[int]pdfPageSize{}
	for _, line := range strings.Split(info, "\n") {
		match := mediaBoxLine.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		page, err := strconv.Atoi(match[1])
		if err != nil {
			continue
		}
		var box [4]float64
		valid := true
		for i := range box {
			box[i], err = strconv.ParseFloat(match[i+2], 64)
			valid = valid && err == nil
		}
		if valid {
			sizes[page] = pdfPageSize{width: math.Abs(box[2] - box[0]), height: math.Abs(box[3] - box[1])}
		}
	}
	return sizes
}

func parsePDFPageCount(info string) (int, error) {
	for _, line := range strings.Split(info, "\n") {
		label, value, ok := strings.Cut(line, ":")
		if !ok || !strings.EqualFold(strings.TrimSpace(label), "Pages") {
			continue
		}
		count, err := strconv.Atoi(strings.TrimSpace(value))
		if err == nil && count > 0 {
			return count, nil
		}
	}
	return 0, errors.New("pdfinfo did not report a positive page count")
}
