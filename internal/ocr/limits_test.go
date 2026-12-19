package ocr

import (
	"encoding/binary"
	"hash/crc32"
	"image"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"paperless/internal/config"
)

// writePNGHeader writes a tiny file that claims the given dimensions.
func writePNGHeader(t *testing.T, path string, width, height uint32) {
	t.Helper()
	chunk := []byte("IHDR")
	chunk = binary.BigEndian.AppendUint32(chunk, width)
	chunk = binary.BigEndian.AppendUint32(chunk, height)
	chunk = append(chunk, 8, 2, 0, 0, 0)
	data := append([]byte("\x89PNG\r\n\x1a\n"), 0, 0, 0, 13)
	data = append(data, chunk...)
	data = binary.BigEndian.AppendUint32(data, crc32.ChecksumIEEE(chunk))
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestDecodeImageFileChecksDimensionsFirst(t *testing.T) {
	for _, tc := range []struct {
		name          string
		width, height uint32
		tooLarge      bool
	}{
		{"A3 at 600 dpi", 7016, 9921, false},
		{"A4 at 1200 dpi", 9921, 14031, false},
		{"200 megapixel photo", 16320, 12240, false},
		{"long receipt at 600 dpi", 1890, 47244, false},
		{"too many pixels", 20_000, 20_000, true},
		{"too long", 1, 70_000, true},
		{"too large both ways", 1_000_000_000, 1_000_000_000, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "scan.png")
			writePNGHeader(t, path, tc.width, tc.height)
			// Accepted sizes still fail here, because the file has no pixels.
			_, err := decodeImageFile(path, maxImagePixels)
			if err == nil || strings.Contains(err.Error(), "too large") != tc.tooLarge {
				t.Fatalf("error = %v, want too large: %v", err, tc.tooLarge)
			}
		})
	}
}

func TestImageEntryPointsRejectOversizedInput(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bomb.png")
	writePNGHeader(t, path, 60_000, 60_000)
	_, cleanErr := cleanImage(t.Context(), config.Default(), path, filepath.Join(dir, "out.png"))
	_, _, blankErr := BlankPage(path, "")
	_, formatErr := normalizePageImage(path, image.Pt(10, 10), image.Rect(0, 0, 10, 10))
	for name, err := range map[string]error{
		"cleanImage":         cleanErr,
		"BlankPage":          blankErr,
		"normalizePageImage": formatErr,
		"convertImageToPNG":  convertImageToPNG(path, filepath.Join(dir, "out.png")),
	} {
		if err == nil || !strings.Contains(err.Error(), "too large: 60000 x 60000 pixels") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestFitRenderDPI(t *testing.T) {
	for _, tc := range []struct {
		name    string
		size    pdfPageSize
		dpi     int
		want    int
		wantErr bool
	}{
		{"A4", pdfPageSize{595, 842}, 300, 300, false},
		{"A3 at 600 dpi", pdfPageSize{842, 1191}, 600, 600, false},
		{"A4 at 1200 dpi", pdfPageSize{595, 842}, 1200, 1200, false},
		{"A0 poster", pdfPageSize{2384, 3370}, 300, 300, false},
		{"two metre receipt", pdfPageSize{227, 5669}, 300, 300, false},
		{"A3 600 dpi scan at one point per pixel", pdfPageSize{7016, 9921}, 300, 121, false},
		{"largest standard PDF page", pdfPageSize{14400, 14400}, 300, 70, false},
		{"long strip", pdfPageSize{72, 14400}, 300, 160, false},
		{"absurd page", pdfPageSize{1e6, 1e6}, 300, 0, true},
		{"unknown size", pdfPageSize{}, 300, 300, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := fitRenderDPI(tc.size, tc.dpi)
			if got != tc.want || (err != nil) != tc.wantErr {
				t.Fatalf("dpi = %d, %v; want %d", got, err, tc.want)
			}
		})
	}
}

func TestPDFPageLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "long.pdf")
	if err := os.WriteFile(path, []byte("PDF"), 0o600); err != nil {
		t.Fatal(err)
	}
	installTool(t, "pdfinfo", `echo "Pages: 5000"`)
	ranges, err := planPDFRender(t.Context(), path, 300)
	if err != nil || !reflect.DeepEqual(ranges, []pageRange{{1, 5000, 300}}) {
		t.Fatalf("ranges = %v, %v", ranges, err)
	}
	// An inflated count must not allocate text for pages that do not exist.
	installTool(t, "pdfinfo", `echo "Pages: 2000000000"`)
	_, inspectErr := inspectNativePDF(t.Context(), path)
	_, renderErr := renderInput(t.Context(), config.Default(), path, t.TempDir())
	for _, err := range []error{inspectErr, renderErr} {
		if err == nil || !strings.Contains(err.Error(), "too many pages: 2000000000; the limit is 5000") {
			t.Fatalf("error = %v", err)
		}
	}
}

func TestRenderInputBoundsOversizedPDFPages(t *testing.T) {
	requireTools(t, "pdfinfo", "pdftoppm")
	cfg := config.Default()
	cfg.OCR.RenderDPI = 72
	path := filepath.Join(t.TempDir(), "mixed.pdf")
	pages := []string{"/MediaBox [0 0 72 144]"}
	// pdftoppm renders the media box, so a small crop box must not hide it.
	pages = append(pages, "/MediaBox [0 0 100 40000] /CropBox [0 0 72 72]")
	for range 9 {
		pages = append(pages, "/MediaBox [0 0 72 72]")
	}
	writePDF(t, path, false, pages...)
	files, err := renderInput(t.Context(), cfg, path, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var sizes []image.Point
	for _, file := range files {
		img, err := decodeImageFile(file, maxImagePixels)
		if err != nil {
			t.Fatal(err)
		}
		sizes = append(sizes, img.Bounds().Size())
	}
	if len(sizes) != len(pages) || sizes[0] != image.Pt(72, 144) || sizes[1].Y > maxRenderEdge || sizes[1].Y < 30_000 || sizes[2] != image.Pt(72, 72) {
		t.Fatalf("sizes = %v", sizes)
	}

	writePDF(t, path, false, "/MediaBox [0 0 72 72]", "/MediaBox [0 0 1000000 1000000]")
	if _, err := renderInput(t.Context(), cfg, path, t.TempDir()); err == nil || !strings.Contains(err.Error(), "PDF page 2: page is too large to render") {
		t.Fatalf("error = %v", err)
	}
}

func TestDerivedCanvasIsBounded(t *testing.T) {
	page := func(width, height int) imageAnalysis {
		bounds := image.Rect(0, 0, width, height)
		return imageAnalysis{SourceBounds: bounds, OutputBounds: bounds}
	}
	if got := documentPageFormat([]imageAnalysis{page(14_000, 14_000), page(3_000, 65_000)}); got != (image.Point{}) {
		t.Fatalf("format = %v, want none", got)
	}
	if rotatedPixels(image.Rect(0, 0, 9921, 14031), 3.3) > maxCanvasPixels {
		t.Fatal("A4 at 1200 dpi can no longer be deskewed")
	}
	if rotatedPixels(image.Rect(0, 0, 3_050, 65_535), 3.3) <= maxCanvasPixels {
		t.Fatal("long strip exceeds the canvas limit when deskewed")
	}
}
