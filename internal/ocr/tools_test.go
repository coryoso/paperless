package ocr

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"paperless/internal/config"
)

// installTool puts a shell script ahead of the real tools on PATH.
func installTool(t *testing.T, name, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func requireTools(t *testing.T, tools ...string) {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping external tool integration test in short mode")
	}
	for _, tool := range tools {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var log bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &log
}

// writePDF writes one page per attribute string, such as a media box.
func writePDF(t *testing.T, path string, brokenXref bool, pages ...string) {
	t.Helper()
	var kids []string
	for i := range pages {
		kids = append(kids, fmt.Sprintf("%d 0 R", i+3))
	}
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), len(pages)),
	}
	for _, page := range pages {
		objects = append(objects, "<< /Type /Page /Parent 2 0 R /Resources << >> "+page+" >>")
	}
	var pdf bytes.Buffer
	pdf.WriteString("%PDF-1.4\n")
	var xref strings.Builder
	for i, object := range objects {
		fmt.Fprintf(&xref, "%010d 00000 n \n", pdf.Len())
		fmt.Fprintf(&pdf, "%d 0 obj\n%s\nendobj\n", i+1, object)
	}
	start := pdf.Len()
	if brokenXref {
		start = 5
	}
	fmt.Fprintf(&pdf, "xref\n0 %d\n0000000000 65535 f \n%strailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, xref.String(), len(objects)+1, start)
	if err := os.WriteFile(path, pdf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPopplerWarningsAreNotDocumentText(t *testing.T) {
	const warning = `echo "Syntax Warning: Invalid Font Weight in the embedded font descriptor" >&2`
	installTool(t, "pdfinfo", `echo "Pages: 9" >&2; echo "Pages: 1"`)
	installTool(t, "pdftotext", warning+`; printf '\f'`)
	installTool(t, "pdfimages", `echo "1 0 image 4912 6969 icc" >&2`)
	path := filepath.Join(t.TempDir(), "blank.pdf")
	if err := os.WriteFile(path, []byte("PDF"), 0o600); err != nil {
		t.Fatal(err)
	}
	profile, err := inspectNativePDF(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if profile.PageCount != 1 || profile.PageTexts[0] != "" || profile.Kind != "scan" || profile.UseEmbeddedText {
		t.Fatalf("stderr was used as document content: %#v", profile)
	}
	images, err := pdfPagesWithLargeImages(t.Context(), path)
	if err != nil || len(images) != 0 {
		t.Fatalf("images = %v, %v", images, err)
	}

	installTool(t, "pdftotext", warning+`; echo "page text"; exit 1`)
	_, err = inspectNativePDF(t.Context(), path)
	if err == nil || !strings.Contains(err.Error(), "Invalid Font Weight") || strings.Contains(err.Error(), "page text") {
		t.Fatalf("error should carry stderr only: %v", err)
	}
}

func TestTesseractWarningsAreNotParsed(t *testing.T) {
	installTool(t, "tesseract", `echo "Rotate: 90" >&2; echo eng`)
	languages, err := AvailableLanguages(t.Context())
	if err != nil || len(languages) != 1 || !languages["eng"] {
		t.Fatalf("languages = %v, %v", languages, err)
	}
	if degrees, _ := detectOrientation(t.Context(), t.TempDir()); degrees != 0 {
		t.Fatalf("orientation = %d", degrees)
	}
}

func TestRunQPDFExitStatus(t *testing.T) {
	const write = `for argument do output=$argument; done; printf pdf > "$output"; `
	for _, tc := range []struct {
		name, script string
		wantErr      bool
		wantLog      bool
	}{
		{"success", write + `exit 0`, false, false},
		{"warnings with output", write + `echo "file is damaged" >&2; exit 3`, false, true},
		{"warnings without output", `echo "file is damaged" >&2; exit 3`, true, false},
		{"warnings with empty output", `for argument do output=$argument; done; : > "$output"; echo "file is damaged" >&2; exit 3`, true, false},
		{"error with output", write + `echo "file is damaged" >&2; exit 2`, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installTool(t, "qpdf", tc.script)
			log := captureLog(t)
			err := RunQPDF(t.Context(), filepath.Join(t.TempDir(), "out.pdf"), "in.pdf")
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, want error %v", err, tc.wantErr)
			}
			if err != nil && !strings.Contains(err.Error(), "file is damaged") {
				t.Fatalf("error lost qpdf's message: %v", err)
			}
			if got := strings.Contains(log.String(), "file is damaged"); got != tc.wantLog {
				t.Fatalf("log = %q", log.String())
			}
		})
	}
}

func TestToolMessageIsBounded(t *testing.T) {
	if got := toolMessage(bytes.Repeat([]byte("ü"), 10_000)); len(got) > 4200 || !strings.HasSuffix(got, "(truncated)") {
		t.Fatalf("message has %d bytes", len(got))
	}
}

func TestMergePDFsAcceptsRepairedInput(t *testing.T) {
	requireTools(t, "qpdf", "pdfinfo")
	log := captureLog(t)
	dir := t.TempDir()
	first, second := filepath.Join(dir, "first.pdf"), filepath.Join(dir, "second.pdf")
	writePDF(t, first, true, "/MediaBox [0 0 72 72]")
	writePDF(t, second, false, "/MediaBox [0 0 72 72]", "/MediaBox [0 0 72 72]")
	output := filepath.Join(dir, "merged.pdf")
	if err := mergePDFs(t.Context(), []string{first, second}, output); err != nil {
		t.Fatal(err)
	}
	if count, err := pdfPageCount(t.Context(), output); err != nil || count != 3 {
		t.Fatalf("merged pages = %d, %v", count, err)
	}
	if !strings.Contains(log.String(), "file is damaged") {
		t.Fatalf("warnings were not logged: %q", log.String())
	}
	if err := os.WriteFile(second, []byte("not a PDF"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := mergePDFs(t.Context(), []string{first, second}, filepath.Join(dir, "invalid.pdf")); err == nil {
		t.Fatal("merging an invalid PDF succeeded")
	}
}

func TestProcessScannedPDFThroughRealTools(t *testing.T) {
	requireTools(t, "tesseract", "qpdf", "pdfinfo", "pdftotext", "pdfimages", "pdftoppm")
	cfg := config.Default()
	cfg.OCR.Languages = []string{"eng"}
	cfg.OCR.RenderDPI = 100
	input := filepath.Join(t.TempDir(), "scan.pdf")
	writePDF(t, input, true, "/MediaBox [0 0 595 842]", "/MediaBox [0 0 595 842]")
	result, err := Process(t.Context(), cfg, input, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if result.InputKind != "scan" || result.TextSource != "ocr" || result.PageCount != 2 {
		t.Fatalf("result = %#v", result)
	}
}
