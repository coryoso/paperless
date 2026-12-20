package ocr

import (
	"fmt"
	"image"
	"os"
	"paperless/internal/document"
	"path/filepath"
	"strconv"
	"strings"
)

// ReadBlockDocument reconstructs old and new jobs from their original OCR text
// and word positions. Native text has explicit null geometry, never invented boxes.
func ReadBlockDocument(workDir, textPath string, pageCount int, multiplier float64) (document.Document, error) {
	raw, err := os.ReadFile(textPath)
	if err != nil {
		return document.Document{}, err
	}
	parts := strings.Split(string(raw), "\f")
	if pageCount < 1 {
		pageCount = len(parts)
	}
	fingerprint := append([]byte(fmt.Sprintf("blocks-v%d:%d\n", document.Version, pageCount)), raw...)
	doc := document.Document{Version: document.Version, DistanceMultiplier: multiplier, Blocks: []document.Block{}}
	for i := 0; i < pageCount; i++ {
		tsv, err := os.ReadFile(filepath.Join(workDir, "ocr", fmt.Sprintf("page-%04d.tsv", i+1)))
		if err != nil && !os.IsNotExist(err) {
			return document.Document{}, err
		}
		fingerprint = append(fingerprint, []byte(fmt.Sprintf("\npage:%d:%d\n", i, len(tsv)))...)
		fingerprint = append(fingerprint, tsv...)
		words := []document.Word{}
		for _, row := range strings.Split(string(tsv), "\n") {
			f := strings.SplitN(row, "\t", 12)
			if len(f) != 12 || f[0] != "5" || strings.TrimSpace(f[11]) == "" {
				continue
			}
			values := make([]float64, 4)
			valid := true
			for j := range values {
				v, e := strconv.ParseFloat(f[6+j], 64)
				if e != nil {
					valid = false
					break
				}
				values[j] = v
			}
			if valid {
				words = append(words, document.Word{X: values[0], Y: values[1], W: values[2], H: values[3], Text: strings.TrimSpace(f[11])})
			}
		}
		var blocks []document.Block
		// The layout model's own grouping is the default. Choosing another
		// distance in the block editor regroups the same words geometrically.
		if hasModelLayout(tsv) && multiplier == 1 {
			blocks = modelBlocks(string(tsv), i+1)
		} else {
			blocks = document.Cluster(words, i+1, multiplier)
		}
		if len(blocks) == 0 && i < len(parts) {
			for _, paragraph := range strings.Split(strings.TrimSpace(parts[i]), "\n\n") {
				if text := strings.TrimSpace(paragraph); text != "" {
					blocks = append(blocks, document.Block{Page: i + 1, Representation: "paragraph", Content: text})
				}
			}
		}
		doc.Blocks = append(doc.Blocks, blocks...)
		if i == 0 {
			width, height := pageExtent(workDir, i+1, words)
			doc.Lines = document.Lines(words, i+1, width, height)
		}
	}
	for i := range doc.Blocks {
		doc.Blocks[i].ID = i + 1
	}
	doc.SourceHash = document.Hash(fingerprint)
	return doc, nil
}

// modelBlocks keeps the block and line numbers written by runOCRia.
func modelBlocks(tsv string, page int) []document.Block {
	blocks := []document.Block{}
	var rows [][]document.Word
	lastBlock, lastLine := "", ""
	flush := func() {
		if len(rows) > 0 {
			blocks = append(blocks, document.BlockFromLines(rows, page))
			rows = nil
		}
	}
	for _, row := range strings.Split(tsv, "\n") {
		f := strings.SplitN(row, "\t", 12)
		if len(f) != 12 || f[0] != "5" {
			continue
		}
		values := make([]float64, 4)
		valid := true
		for j := range values {
			v, err := strconv.ParseFloat(f[6+j], 64)
			values[j], valid = v, valid && err == nil
		}
		if !valid {
			continue
		}
		if f[2] != lastBlock {
			flush()
			lastBlock, lastLine = f[2], ""
		}
		if f[4] != lastLine {
			rows = append(rows, nil)
			lastLine = f[4]
		}
		rows[len(rows)-1] = append(rows[len(rows)-1], document.Word{X: values[0], Y: values[1], W: values[2], H: values[3], Text: f[11]})
	}
	flush()
	return blocks
}

// pageExtent prefers the cleaned page image. Archived work folders may have lost
// it, and then the recognized text's own extent is close enough.
func pageExtent(workDir string, page int, words []document.Word) (float64, float64) {
	if file, err := os.Open(filepath.Join(workDir, "cleaned", fmt.Sprintf("page-%04d.png", page))); err == nil {
		defer file.Close()
		if size, _, err := image.DecodeConfig(file); err == nil {
			return float64(size.Width), float64(size.Height)
		}
	}
	width, height := 0.0, 0.0
	for _, w := range words {
		width, height = max(width, w.X+w.W), max(height, w.Y+w.H)
	}
	return width * 1.05, height * 1.03
}
