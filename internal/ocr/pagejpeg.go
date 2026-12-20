package ocr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
)

const (
	// pageJPEGQuality keeps print sharp: compression noise stays below the grain
	// of the scans and photos that are stored this way.
	pageJPEGQuality = 90
	// minLossyPage is the lossless size below which a page opens quickly anyway.
	// Clean print stays below it and keeps its exact edges.
	minLossyPage = 1_000_000
)

// compactPDFImage returns the page as it should appear in a searchable PDF. Grain
// makes photos and many scans large without adding anything readable, so they
// become JPEGs when that at least halves their size. OCR never sees the result.
func compactPDFImage(path string) (pdfImage, error) {
	img, err := readPDFImage(path)
	if err != nil || len(img.data) < minLossyPage {
		return img, err
	}
	file, err := os.Open(path)
	if err != nil {
		return pdfImage{}, err
	}
	defer file.Close()
	decoded, _, err := image.Decode(file)
	if err != nil {
		return pdfImage{}, fmt.Errorf("read page image for searchable PDF: %w", err)
	}
	// JPEG has no transparency, and the lossless image shows it on white.
	if _, gray := decoded.(*image.Gray); !gray {
		decoded = opaqueImage(decoded)
	}
	var encoded bytes.Buffer
	// Pages too large for the JPEG format stay lossless.
	if err := jpeg.Encode(&encoded, decoded, &jpeg.Options{Quality: pageJPEGQuality}); err != nil || encoded.Len() > len(img.data)/2 {
		return img, nil
	}
	components := 3
	if _, gray := decoded.(*image.Gray); gray {
		components = 1
	}
	return pdfImage{width: img.width, height: img.height, components: components, jpeg: true, data: encoded.Bytes()}, nil
}

// compactPagePDF replaces the page image in a PDF written by Tesseract, which can
// only embed the image it reads. Page size, text and positions stay as they are.
func compactPagePDF(ctx context.Context, pdfPath, imagePath string) error {
	img, err := compactPDFImage(imagePath)
	if err != nil || !img.jpeg {
		return err
	}
	input, err := externalReadPath(pdfPath)
	if err != nil {
		return err
	}
	output, err := commandStdout(ctx, "qpdf", "--json", "--json-key=pages", input)
	if err != nil {
		return err
	}
	var layout struct {
		Pages []struct {
			Images []struct {
				Object string `json:"object"`
				Width  int    `json:"width"`
				Height int    `json:"height"`
			} `json:"images"`
		} `json:"pages"`
	}
	if err := json.Unmarshal([]byte(output), &layout); err != nil {
		return fmt.Errorf("invalid qpdf page list: %w", err)
	}
	if len(layout.Pages) != 1 || len(layout.Pages[0].Images) != 1 {
		return errors.New("expected one page with one image")
	}
	current := layout.Pages[0].Images[0]
	if current.Width != img.width || current.Height != img.height {
		return fmt.Errorf("page image is %dx%d, want %dx%d", current.Width, current.Height, img.width, img.height)
	}

	dir, err := os.MkdirTemp(filepath.Dir(externalWritePath(pdfPath)), "compact-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	data := filepath.Join(dir, "page.jpg")
	if err := os.WriteFile(data, img.data, 0o644); err != nil {
		return err
	}
	update, err := json.Marshal(map[string]any{"qpdf": []any{
		map[string]any{"jsonversion": 2, "pushedinheritedpageresources": false, "calledgetallpages": false},
		map[string]any{"obj:" + current.Object: map[string]any{"stream": map[string]any{
			"datafile": data,
			"dict": map[string]any{
				"/Type": "/XObject", "/Subtype": "/Image", "/Width": img.width, "/Height": img.height,
				"/ColorSpace": img.colorSpace(), "/BitsPerComponent": 8, "/Filter": "/DCTDecode",
			},
		}}},
	}})
	if err != nil {
		return err
	}
	updatePath := filepath.Join(dir, "update.json")
	if err := os.WriteFile(updatePath, update, 0o644); err != nil {
		return err
	}
	compacted := filepath.Join(dir, "page.pdf")
	if err := RunQPDF(ctx, compacted, input, "--update-from-json="+updatePath); err != nil {
		return fmt.Errorf("replace page image: %w", err)
	}
	return os.Rename(compacted, externalWritePath(pdfPath))
}
