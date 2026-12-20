package ocr

import (
	"context"
	"image"
	"image/draw"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	xdraw "golang.org/x/image/draw"
)

const (
	// Tesseract's orientation detection is reliable above this confidence. Below
	// it, QR codes, logos and short receipts regularly turn pages upside down.
	sureOrientation = 8
	// minOrientationLetters is the evidence needed to overrule the detection.
	minOrientationLetters = 40
	// orientationReadEdge keeps trial reading fast while text stays legible.
	orientationReadEdge = 2200
)

// uprightRotation returns the clockwise quarter turns, in degrees, that make a
// page upright. When detection is unsure, it reads the page all four ways.
func uprightRotation(ctx context.Context, img image.Image, languages []string) int {
	dir, err := os.MkdirTemp("", "paperless-orientation-")
	if err != nil {
		return 0
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "page.png")
	if err := savePagePNG(path, img); err != nil {
		return 0
	}
	detected, confidence := detectOrientation(ctx, path)
	if confidence >= sureOrientation {
		return detected
	}
	selected, _, err := ResolveLanguages(ctx, languages)
	if err != nil {
		return detected
	}
	small := shrinkImage(img, orientationReadEdge)
	letters := map[int]int{}
	for _, degrees := range []int{0, 90, 180, 270} {
		if err := savePagePNG(path, rotateRightAngleImage(small, degrees)); err != nil {
			return detected
		}
		letters[degrees] = readableLetters(ctx, path, selected)
	}
	return pickRotation(detected, letters)
}

// pickRotation overrules the detected rotation only on clear evidence.
func pickRotation(detected int, letters map[int]int) int {
	best := detected
	for _, degrees := range []int{0, 90, 180, 270} {
		if letters[degrees] > letters[best] {
			best = degrees
		}
	}
	if letters[best] >= minOrientationLetters && letters[best] > 2*letters[detected] {
		return best
	}
	return detected
}

// readableLetters counts the letters in words Tesseract is confident about.
func readableLetters(ctx context.Context, path, languages string) int {
	input, err := externalReadPath(path)
	if err != nil {
		return 0
	}
	// Sparse text mode never turns text itself, unlike automatic segmentation.
	tsv, err := commandStdout(ctx, "tesseract", input, "stdout", "--psm", "11", "-l", languages, "tsv")
	if err != nil {
		return 0
	}
	return confidentLetters(tsv)
}

func confidentLetters(tsv string) int {
	total := 0
	for _, line := range strings.Split(tsv, "\n") {
		columns := strings.Split(line, "\t")
		if len(columns) < 12 || columns[0] != "5" {
			continue
		}
		if confidence, err := strconv.ParseFloat(columns[10], 64); err != nil || confidence < 70 {
			continue
		}
		letters := 0
		for _, r := range columns[11] {
			if unicode.IsLetter(r) {
				letters++
			}
		}
		// Noise and text read the wrong way up produce short words.
		if letters >= 3 {
			total += letters
		}
	}
	return total
}

// detectOrientation returns Tesseract's suggested rotation and its confidence,
// which is zero when there is too little text to tell.
func detectOrientation(ctx context.Context, inputPath string) (int, float64) {
	commandImagePath, err := externalReadPath(inputPath)
	if err != nil {
		return 0, 0
	}
	output, err := commandStdout(ctx, "tesseract", commandImagePath, "stdout", "--psm", "0", "-l", "osd")
	if err != nil {
		return 0, 0
	}
	return parseOrientation(output)
}

func parseOrientation(output string) (int, float64) {
	degrees, confidence := 0, 0.0
	rotate := false
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if value, ok := strings.CutPrefix(line, "Rotate:"); ok {
			degrees, rotate = rightAngleValue(value), true
		} else if value, ok := strings.CutPrefix(line, "Orientation in degrees:"); ok && !rotate {
			degrees = rightAngleValue(value)
		} else if value, ok := strings.CutPrefix(line, "Orientation confidence:"); ok {
			confidence, _ = strconv.ParseFloat(strings.TrimSpace(value), 64)
		}
	}
	return degrees, confidence
}

func rightAngleValue(value string) int {
	switch strings.TrimSpace(value) {
	case "90":
		return 90
	case "180":
		return 180
	case "270":
		return 270
	default:
		return 0
	}
}

// shrinkImage limits the longer edge and returns smaller images unchanged.
func shrinkImage(img image.Image, edge int) image.Image {
	bounds := img.Bounds()
	longest := max(bounds.Dx(), bounds.Dy())
	if longest <= edge {
		return img
	}
	out := image.NewRGBA(image.Rect(0, 0, max(1, bounds.Dx()*edge/longest), max(1, bounds.Dy()*edge/longest)))
	xdraw.ApproxBiLinear.Scale(out, out.Bounds(), img, bounds, draw.Src, nil)
	return out
}
