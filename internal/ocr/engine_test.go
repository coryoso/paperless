package ocr

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"paperless/internal/config"
)

const ocriaSample = `{"pages":[{"width":1000,"height":1400,"text_items":[
 {"text":"Stadt Lindenau","x":100,"y":50,"width":280,"height":40,"confidence":0.99},
 {"text":"Menge","x":100,"y":400,"width":100,"height":20,"confidence":0.9},
 {"text":"Preis","x":600,"y":402,"width":100,"height":20,"confidence":0.9},
 {"text":"Überprüfung Łódź 日本","x":100,"y":600,"width":400,"height":30,"confidence":0.95}],
 "blocks":[{"kind":"heading","text_item_indices":[0]},
 {"kind":"merged_table","rows":[[{"text_item_indices":[2]},{"text_item_indices":[1,99]}]]}]}]}`

func TestParseOCRiaKeepsBlocksRowsAndUnplacedText(t *testing.T) {
	words, err := parseOCRia([]byte(ocriaSample), 2000, 2800)
	if err != nil {
		t.Fatal(err)
	}
	if got := wordsText(words); got != "Stadt Lindenau\n\nMenge Preis\n\nÜberprüfung Łódź 日本\n" {
		t.Fatalf("%q", got)
	}
	first, second := words[0], words[1]
	if first.X != 200 || first.Y != 100 || first.Height != 80 || second.X <= first.X+first.Width || second.X+second.Width > 760.01 {
		t.Fatal(first, second)
	}
	if _, err := parseOCRia([]byte(`{"pages":[]}`), 1, 1); err == nil {
		t.Fatal("accepted an empty result")
	}
}

func TestModelLayoutBecomesBlocksAndCanBeRegrouped(t *testing.T) {
	words, _ := parseOCRia([]byte(ocriaSample), 2000, 2800)
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "ocr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ocr", "page-0001.tsv"), []byte(wordsTSV(words, 2000, 2800)), 0o644); err != nil {
		t.Fatal(err)
	}
	text := filepath.Join(dir, "ocr.txt")
	if err := os.WriteFile(text, []byte(wordsText(words)), 0o644); err != nil {
		t.Fatal(err)
	}
	doc, err := ReadBlockDocument(dir, text, 1, 1)
	if err != nil || len(doc.Blocks) != 3 || doc.Blocks[1].Content != "Menge Preis" || len(doc.Lines) != 4 {
		t.Fatal(doc, err)
	}
	regrouped, err := ReadBlockDocument(dir, text, 1, 0)
	if err != nil || len(regrouped.Blocks) <= 3 {
		t.Fatal("distance did not regroup the words", len(regrouped.Blocks), err)
	}
}

func TestSearchablePagePDFKeepsImageAndText(t *testing.T) {
	for _, tool := range []string{"qpdf", "pdftotext", "pdfinfo"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not installed")
		}
	}
	dir := t.TempDir()
	for name, img := range map[string]image.Image{
		"gray": image.NewGray(image.Rect(0, 0, 2000, 2800)),
		// Transparent pixels need converting before PDF can show them.
		"alpha": image.NewNRGBA(image.Rect(0, 0, 2000, 2800)),
	} {
		path := filepath.Join(dir, name+".png")
		file, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if gray, ok := img.(*image.Gray); ok {
			gray.SetGray(5, 5, color.Gray{Y: 200})
		}
		if err := png.Encode(file, img); err != nil {
			t.Fatal(err)
		}
		file.Close()
		page, err := readPDFImage(path)
		if err != nil {
			t.Fatal(err)
		}
		words, _ := parseOCRia([]byte(ocriaSample), 2000, 2800)
		output := filepath.Join(dir, name+".pdf")
		if err := os.WriteFile(output, searchablePagePDF(page, words, 300), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("qpdf", "--check", output).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v: %s", name, err, out)
		}
		text, err := exec.Command("pdftotext", "-layout", output, "-").CombinedOutput()
		if err != nil || !strings.Contains(string(text), "Stadt Lindenau") || !strings.Contains(string(text), "Überprüfung Łódź 日本") {
			t.Fatalf("%s: %v: %q", name, err, text)
		}
		info, _ := exec.Command("pdfinfo", output).CombinedOutput()
		if !strings.Contains(string(info), "480 x 672 pts") {
			t.Fatalf("%s page size: %s", name, info)
		}
	}
}

func TestEngineFallsBackUntilInstalled(t *testing.T) {
	cfg := config.Default()
	cfg.Paths.StateDir = t.TempDir()
	if engine, reason := Engine(cfg); engine != config.EngineTesseract || !strings.Contains(reason, "not installed") {
		t.Fatal(engine, reason)
	}
	cfg.OCR.Engine = config.EngineTesseract
	if engine, reason := Engine(cfg); engine != config.EngineTesseract || reason != "" {
		t.Fatal(engine, reason)
	}
}
