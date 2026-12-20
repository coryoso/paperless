package ocr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"paperless/internal/config"
	"paperless/internal/ocria"
)

// layoutMarker starts word-position files whose block numbers come from a layout
// model. Readers of Tesseract's TSV skip it because it is not a 12-column row.
const layoutMarker = "#layout\tocria-nano"

// Engine reports which OCR engine will read scans, and why it differs from the
// configured one. Tesseract remains available until OCRia has been installed.
func Engine(cfg config.Config) (engine, fallbackReason string) {
	if cfg.OCR.Engine != config.EngineOCRia {
		return config.EngineTesseract, ""
	}
	if err := ocria.Available(cfg); err != nil {
		return config.EngineTesseract, err.Error()
	}
	return config.EngineOCRia, ""
}

type rect struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}
type ocriaLine struct {
	rect
	Text       string  `json:"text"`
	Confidence float64 `json:"confidence"`
}
type ocriaCell struct {
	Items []int `json:"text_item_indices"`
}
type ocriaBlock struct {
	Kind  string        `json:"kind"`
	Items []int         `json:"text_item_indices"`
	Rows  [][]ocriaCell `json:"rows"`
}
type ocriaPage struct {
	Width  float64      `json:"width"`
	Height float64      `json:"height"`
	Lines  []ocriaLine  `json:"text_items"`
	Blocks []ocriaBlock `json:"blocks"`
}

// pageWord is one recognized word in cleaned-image pixels. Block and line follow
// the reading order reported by the layout model.
type pageWord struct {
	rect
	Block, Line, Word int
	Confidence        float64
	Text              string
}

// runOCRia writes the same per-page PDF, text and word positions as Tesseract, so
// search, overlays and page tools do not depend on the engine.
func runOCRia(ctx context.Context, cfg config.Config, imagePath, outputBase string, dpi int) error {
	input, err := externalReadPath(imagePath)
	if err != nil {
		return fmt.Errorf("OCRia input image missing: %w", err)
	}
	output := outputBase + ".ocria.json"
	defer os.Remove(output)
	cmd := exec.CommandContext(ctx, ocria.Binary(cfg), "parse", input,
		"--format", "json", "--extract-blocks", "--ocr-backend", "ocria-nano",
		"--keep-headers-footers", "--preserve-small-text", "--quiet", "--output", externalWritePath(output))
	cmd.Env = ocria.Environment(cfg)
	if combined, err := cmd.CombinedOutput(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("OCRia recognition failed: %w: %s", err, strings.TrimSpace(string(combined)))
	}
	raw, err := os.ReadFile(output)
	if err != nil {
		return fmt.Errorf("OCRia wrote no result: %w", err)
	}
	img, err := compactPDFImage(imagePath)
	if err != nil {
		return err
	}
	words, err := parseOCRia(raw, img.width, img.height)
	if westernLanguages(cfg.OCR.Languages) {
		for i := range words {
			words[i].Text = romanianLookalikes.Replace(words[i].Text)
		}
	}
	if err != nil {
		return err
	}
	if err := os.WriteFile(outputBase+".tsv", []byte(wordsTSV(words, img.width, img.height)), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(outputBase+".txt", []byte(wordsText(words)), 0o644); err != nil {
		return err
	}
	return os.WriteFile(outputBase+".pdf", searchablePagePDF(img, words, dpi), 0o644)
}

// OCRia reads many languages at once and sometimes returns Romanian letters for
// a "t" or "s" touched by scanner noise. Neither German nor English uses them.
var romanianLookalikes = strings.NewReplacer("ț", "t", "ţ", "t", "Ț", "T", "Ţ", "T", "ș", "s", "ş", "s", "Ș", "S", "Ş", "S")

func westernLanguages(languages []string) bool {
	for _, language := range languages {
		if language != "deu" && language != "eng" && language != "osd" {
			return false
		}
	}
	return len(languages) > 0
}

func parseOCRia(raw []byte, width, height int) ([]pageWord, error) {
	var doc struct {
		Pages []ocriaPage `json:"pages"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("invalid OCRia result: %w", err)
	}
	if len(doc.Pages) != 1 {
		return nil, fmt.Errorf("OCRia returned %d pages for one image", len(doc.Pages))
	}
	page := doc.Pages[0]
	if page.Width <= 0 || page.Height <= 0 {
		return nil, errors.New("OCRia returned no page size")
	}
	scaleX, scaleY := float64(width)/page.Width, float64(height)/page.Height
	words := []pageWord{}
	used := make([]bool, len(page.Lines))
	block := 0
	// Each entry is one visual row: a text line, or all cells of a table row.
	addBlock := func(rows [][]int) {
		started, line := false, 0
		for _, row := range rows {
			number := 0
			for _, index := range row {
				if index < 0 || index >= len(page.Lines) || used[index] {
					continue
				}
				used[index] = true
				item := page.Lines[index]
				item.X, item.Width = item.X*scaleX, item.Width*scaleX
				item.Y, item.Height = item.Y*scaleY, item.Height*scaleY
				for _, word := range splitLine(item) {
					if !started {
						started = true
						block++
					}
					if number == 0 {
						line++
					}
					number++
					word.Block, word.Line, word.Word = block, line, number
					words = append(words, word)
				}
			}
		}
	}
	for _, b := range page.Blocks {
		rows := [][]int{}
		for _, row := range b.Rows {
			items := []int{}
			for _, cell := range row {
				for _, index := range cell.Items {
					if index >= 0 && index < len(page.Lines) {
						items = append(items, index)
					}
				}
			}
			// Read a row with multi-line cells one printed line at a time.
			sort.SliceStable(items, func(i, j int) bool {
				a, b := page.Lines[items[i]], page.Lines[items[j]]
				return a.Y+a.Height/2 < b.Y+b.Height/2
			})
			rows = append(rows, visualRows(page.Lines, items)...)
		}
		rows = append(rows, visualRows(page.Lines, b.Items)...)
		addBlock(rows)
	}
	// Never drop recognized text just because the layout model left it out.
	for index := range page.Lines {
		if !used[index] {
			addBlock([][]int{{index}})
		}
	}
	return words, nil
}

// visualRows joins text pieces that share a line and keeps the given order.
func visualRows(lines []ocriaLine, items []int) [][]int {
	rows := [][]int{}
	for _, index := range items {
		if index < 0 || index >= len(lines) {
			continue
		}
		if n := len(rows); n > 0 {
			last, next := lines[rows[n-1][len(rows[n-1])-1]], lines[index]
			overlap := math.Min(last.Y+last.Height, next.Y+next.Height) - math.Max(last.Y, next.Y)
			if overlap > 0.6*math.Min(last.Height, next.Height) {
				rows[n-1] = append(rows[n-1], index)
				continue
			}
		}
		rows = append(rows, []int{index})
	}
	for _, row := range rows {
		sort.SliceStable(row, func(i, j int) bool { return lines[row[i]].X < lines[row[j]].X })
	}
	return rows
}

// splitLine estimates word boxes from typical character widths. OCRia's command
// line reports exact line boxes only.
func splitLine(line ocriaLine) []pageWord {
	if line.Width <= 0 || line.Height <= 0 {
		return nil
	}
	fields := strings.Fields(line.Text)
	total := 0.0
	for i, field := range fields {
		if i > 0 {
			total += characterWidth(' ')
		}
		total += textWidth(field)
	}
	if total <= 0 {
		return nil
	}
	words := make([]pageWord, 0, len(fields))
	offset := 0.0
	for _, field := range fields {
		width := textWidth(field)
		words = append(words, pageWord{
			rect:       rect{X: line.X + line.Width*offset/total, Y: line.Y, Width: line.Width * width / total, Height: line.Height},
			Confidence: line.Confidence, Text: field,
		})
		offset += width + characterWidth(' ')
	}
	return words
}

func textWidth(text string) float64 {
	width := 0.0
	for _, r := range text {
		width += characterWidth(r)
	}
	return width
}

func characterWidth(r rune) float64 {
	switch {
	case strings.ContainsRune(" .,:;'|!iIlj()[]/-", r):
		return 0.3
	case strings.ContainsRune("ftr\"*", r):
		return 0.38
	case strings.ContainsRune("mwMW@%&—", r):
		return 0.88
	case unicode.IsUpper(r):
		return 0.68
	}
	return 0.55
}

func wordsTSV(words []pageWord, width, height int) string {
	var out strings.Builder
	out.WriteString(layoutMarker + "\n")
	out.WriteString("level\tpage_num\tblock_num\tpar_num\tline_num\tword_num\tleft\ttop\twidth\theight\tconf\ttext\n")
	for _, w := range words {
		left, top := clampInt(w.X, width-1), clampInt(w.Y, height-1)
		right, bottom := clampInt(w.X+w.Width, width), clampInt(w.Y+w.Height, height)
		fmt.Fprintf(&out, "5\t1\t%d\t1\t%d\t%d\t%d\t%d\t%d\t%d\t%.2f\t%s\n", w.Block, w.Line, w.Word,
			left, top, max(1, right-left), max(1, bottom-top), math.Max(0, math.Min(100, w.Confidence*100)), w.Text)
	}
	return out.String()
}

func clampInt(value float64, limit int) int {
	return max(0, min(limit, int(math.Round(value))))
}

func wordsText(words []pageWord) string {
	var out strings.Builder
	for i, w := range words {
		if i > 0 {
			switch last := words[i-1]; {
			case last.Block != w.Block:
				out.WriteString("\n\n")
			case last.Line != w.Line:
				out.WriteString("\n")
			default:
				out.WriteString(" ")
			}
		}
		out.WriteString(w.Text)
	}
	if out.Len() > 0 {
		out.WriteString("\n")
	}
	return out.String()
}

func hasModelLayout(tsv []byte) bool { return bytes.HasPrefix(tsv, []byte(layoutMarker+"\n")) }

func removeStaleOutputs(base string) {
	for _, ext := range []string{".pdf", ".txt", ".tsv"} {
		_ = os.Remove(filepath.Clean(base + ext))
	}
}
