package ocr

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// grainyPage looks like paper in a photo: smooth shading plus sensor noise.
func grainyPage(width, height int) *image.RGBA {
	random := rand.New(rand.NewPCG(1, 2))
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			level := 170 + x*40/width + random.IntN(9)
			img.SetRGBA(x, y, color.RGBA{R: uint8(level), G: uint8(level - random.IntN(6)), B: uint8(level - 20 + random.IntN(6)), A: 255})
		}
	}
	return img
}

func savedPage(t *testing.T, img image.Image) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "page.png")
	if err := savePagePNG(path, img); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCompactPDFImageChoosesJPEGForGrainOnly(t *testing.T) {
	gray := image.NewGray(image.Rect(0, 0, 1400, 1400))
	random := rand.New(rand.NewPCG(3, 4))
	for i := range gray.Pix {
		gray.Pix[i] = uint8(200 + random.IntN(12))
	}
	// Random black and white dots exceed the size limit but suit JPEG badly.
	dots := image.NewGray(image.Rect(0, 0, 3000, 3000))
	for i := range dots.Pix {
		dots.Pix[i] = uint8(random.IntN(2) * 255)
	}
	print := image.NewGray(image.Rect(0, 0, 2480, 3508))
	for i := range print.Pix {
		print.Pix[i] = 255
		if i/2480%60 < 30 && i%2480%20 < 4 {
			print.Pix[i] = 0
		}
	}
	for _, tc := range []struct {
		name       string
		img        image.Image
		jpeg       bool
		components int
	}{
		{"color photo", grainyPage(1200, 1200), true, 3},
		{"gray photo", gray, true, 1},
		{"small photo", grainyPage(200, 200), false, 3},
		{"clean print", print, false, 1},
		{"black and white dots", dots, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := savedPage(t, tc.img)
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			lossless, err := readPDFImage(path)
			if err != nil {
				t.Fatal(err)
			}
			page, err := compactPDFImage(path)
			if err != nil {
				t.Fatal(err)
			}
			size := tc.img.Bounds().Size()
			if page.jpeg != tc.jpeg || page.components != tc.components || page.width != size.X || page.height != size.Y {
				t.Fatalf("got jpeg=%v components=%d %dx%d", page.jpeg, page.components, page.width, page.height)
			}
			if !tc.jpeg {
				if !bytes.Equal(page.data, lossless.data) {
					t.Fatal("lossless page changed")
				}
			} else {
				if len(page.data) > len(lossless.data)/2 {
					t.Fatalf("JPEG has %d bytes, lossless %d", len(page.data), len(lossless.data))
				}
				decoded, err := jpeg.Decode(bytes.NewReader(page.data))
				if err != nil {
					t.Fatal(err)
				}
				assertClosePixels(t, decoded, tc.img)
			}
			// OCR reads this file, so it must stay lossless.
			if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
				t.Fatal("cleaned page changed", err)
			}
		})
	}
}

func assertClosePixels(t *testing.T, got, want image.Image) {
	t.Helper()
	total, count := 0.0, 0
	for y := 0; y < want.Bounds().Dy(); y += 7 {
		for x := 0; x < want.Bounds().Dx(); x += 7 {
			difference := lumaValue(got.At(x, y)) - lumaValue(want.At(x, y))
			total += max(difference, -difference)
			count++
		}
	}
	if average := total / float64(count); average > 3 {
		t.Fatalf("pixels differ by %.1f on average", average)
	}
}

func TestSearchablePagePDFShowsJPEG(t *testing.T) {
	requireTools(t, "qpdf", "pdftotext", "pdfimages", "pdfinfo", "pdftoppm")
	img := grainyPage(1200, 1400)
	page, err := compactPDFImage(savedPage(t, img))
	if err != nil || !page.jpeg {
		t.Fatal("expected a JPEG", err)
	}
	words := []pageWord{{rect: rect{X: 100, Y: 100, Width: 400, Height: 40}, Text: "Lindenau"}}
	output := filepath.Join(t.TempDir(), "page.pdf")
	if err := os.WriteFile(output, searchablePagePDF(page, words, 300), 0o644); err != nil {
		t.Fatal(err)
	}
	assertJPEGPage(t, output, "288 x 336 pts", "Lindenau")
	assertClosePixels(t, renderedPage(t, output, 300), img)
}

func TestTesseractPDFKeepsTextWhenImageShrinks(t *testing.T) {
	requireTools(t, "tesseract", "qpdf", "pdftotext", "pdfimages", "pdfinfo", "pdftoppm")
	img := grainyPage(1600, 1200)
	printText(t, img, "Please pay invoice number 2048 today")
	imagePath := savedPage(t, img)
	before, err := os.ReadFile(imagePath)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	original := filepath.Join(dir, "original")
	if output, err := exec.CommandContext(t.Context(), "tesseract", imagePath, original, "--dpi", "300", "-l", "eng", "pdf").CombinedOutput(); err != nil {
		t.Fatalf("tesseract: %v: %s", err, output)
	}
	base := filepath.Join(dir, "page-0001")
	if err := runTesseract(t.Context(), "eng", imagePath, base, 300, nil, 1, 1, 0, 3); err != nil {
		t.Fatal(err)
	}
	assertJPEGPage(t, base+".pdf", "384 x 288 pts", "invoice")
	if got, want := textPositions(t, base+".pdf"), textPositions(t, original+".pdf"); got != want {
		t.Fatalf("text positions changed:\n%s\nwant:\n%s", got, want)
	}
	smaller, _ := os.Stat(base + ".pdf")
	larger, _ := os.Stat(original + ".pdf")
	if smaller.Size() > larger.Size()/2 {
		t.Fatalf("PDF has %d bytes, %d before", smaller.Size(), larger.Size())
	}
	assertClosePixels(t, renderedPage(t, base+".pdf", 300), img)
	if after, err := os.ReadFile(imagePath); err != nil || !bytes.Equal(before, after) {
		t.Fatal("cleaned page changed", err)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(dir, "compact-*")); len(leftovers) > 0 {
		t.Fatal("temporary files left behind", leftovers)
	}
}

func TestCompactPagePDFKeepsOriginalOnFailure(t *testing.T) {
	requireTools(t, "qpdf")
	imagePath := savedPage(t, grainyPage(1200, 1200))
	pdf := filepath.Join(t.TempDir(), "page.pdf")
	// This PDF shows an image of another size, so it must not be replaced.
	other, err := readPDFImage(savedPage(t, grainyPage(300, 300)))
	if err != nil {
		t.Fatal(err)
	}
	content := searchablePagePDF(other, nil, 300)
	if err := os.WriteFile(pdf, content, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := compactPagePDF(t.Context(), pdf, imagePath); err == nil {
		t.Fatal("replaced an unrelated image")
	}
	if after, err := os.ReadFile(pdf); err != nil || !bytes.Equal(after, content) {
		t.Fatal("PDF changed", err)
	}
}

// printText prints text in the middle of the page, leaving its grain visible.
func printText(t *testing.T, img *image.RGBA, text string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "text.pdf")
	writeTextPDF(t, path, text)
	ink := renderedPage(t, path, 300)
	bounds := ink.Bounds()
	found := image.Rectangle{}
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			if lumaValue(ink.At(x, y)) < 128 {
				found = found.Union(image.Rect(x, y, x+1, y+1))
			}
		}
	}
	if found.Empty() || found.Dx() > img.Rect.Dx() {
		t.Fatalf("printed text covers %v", found)
	}
	offset := image.Pt((img.Rect.Dx()-found.Dx())/2-found.Min.X, (img.Rect.Dy()-found.Dy())/2-found.Min.Y)
	for y := found.Min.Y; y < found.Max.Y; y++ {
		for x := found.Min.X; x < found.Max.X; x++ {
			if lumaValue(ink.At(x, y)) < 128 {
				img.SetRGBA(x+offset.X, y+offset.Y, color.RGBA{R: 30, G: 30, B: 35, A: 255})
			}
		}
	}
}

func assertJPEGPage(t *testing.T, path, size, text string) {
	t.Helper()
	run := func(name string, args ...string) string {
		output, err := exec.CommandContext(t.Context(), name, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v: %s", name, err, output)
		}
		return string(output)
	}
	run("qpdf", "--check", path)
	if images := run("pdfimages", "-list", path); strings.Count(images, " jpeg ") != 1 || strings.Count(images, "\n") != 3 {
		t.Fatalf("page images:\n%s", images)
	}
	if info := run("pdfinfo", path); !strings.Contains(info, size) {
		t.Fatalf("page size, want %s:\n%s", size, info)
	}
	if got := run("pdftotext", path, "-"); !strings.Contains(got, text) {
		t.Fatalf("text %q does not contain %q", got, text)
	}
}

var pdfWord = regexp.MustCompile(`<(page|word) [^\n]*`)

func textPositions(t *testing.T, path string) string {
	t.Helper()
	output, err := exec.CommandContext(t.Context(), "pdftotext", "-bbox", path, "-").Output()
	if err != nil {
		t.Fatal(err)
	}
	words := pdfWord.FindAllString(string(output), -1)
	if len(words) < 2 {
		t.Fatalf("no words in %s", output)
	}
	return strings.Join(words, "\n")
}

func renderedPage(t *testing.T, path string, dpi int) image.Image {
	t.Helper()
	base := filepath.Join(t.TempDir(), "render")
	if output, err := exec.CommandContext(t.Context(), "pdftoppm", "-png", "-singlefile", "-r", strconv.Itoa(dpi), path, base).CombinedOutput(); err != nil {
		t.Fatalf("pdftoppm: %v: %s", err, output)
	}
	file, err := os.Open(base + ".png")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	img, _, err := image.Decode(file)
	if err != nil {
		t.Fatal(err)
	}
	return img
}
