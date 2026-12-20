package ocr

import (
	"context"
	"image"
	"image/color"
	"math"
	"slices"

	"paperless/internal/config"
)

const (
	// photoGuideEdge is the size of the copy used to find the document.
	photoGuideEdge = 2400
	// photoInk separates print and paper edges from grain, out of 255.
	photoInk = 200
	// maxPhotoSkew is the largest tilt corrected in photos. Nobody lines up a
	// phone as precisely as a scanner does.
	maxPhotoSkew = 10.0
)

// cleanPhoto straightens and crops documents photographed on a table, or scanned
// on tinted paper. The surface is as dark as ink there, so fixed brightness
// limits find neither the text nor the document. A smaller copy with the
// lighting evened out guides every step instead. It reports false for pages with
// a white background and those without a distinct document.
func cleanPhoto(ctx context.Context, cfg config.Config, img image.Image) (image.Image, imageAnalysis, bool) {
	guide := grayImage(shrinkImage(img, photoGuideEdge))
	if !darkBackground(guide) {
		return nil, imageAnalysis{}, false
	}
	guide = evenLighting(guide)
	content, ok := dominantContentBounds(guide, 0)
	if !ok {
		return nil, imageAnalysis{}, false
	}

	// Detect the orientation on the document alone. Tesseract finds too few
	// characters when a small receipt is surrounded by empty table.
	degrees := uprightRotation(ctx, cropImage(img, scaleRect(content, guide.Bounds(), img.Bounds())), cfg.OCR.Languages)
	if degrees != 0 {
		img = rotateRightAngleImage(img, degrees)
		guide = grayImage(rotateRightAngleImage(guide, degrees))
		if content, ok = dominantContentBounds(guide, 0); !ok {
			content = guide.Bounds()
		}
	}
	analysis := imageAnalysis{SourceBounds: img.Bounds(), Bounds: img.Bounds(), OrientationDegrees: degrees, Layout: "letter"}

	document := cropImage(guide, content)
	skew := bestProjectionAngleWithin(document.Bounds(), collectTextSkewPoints(document), maxPhotoSkew)
	if skew != 0 && rotatedPixels(img.Bounds(), skew) <= maxCanvasPixels {
		img = rotateImage(img, skew)
		guide = grayImage(rotateImage(guide, skew))
		analysis.DeskewAngle = skew
		if content, ok = dominantContentBounds(guide, 0); !ok {
			content = guide.Bounds()
		}
	}

	analysis.ContentAreaRatio = areaRatio(content, guide.Bounds())
	analysis.Content = scaleRect(content, guide.Bounds(), img.Bounds())
	if analysis.ContentAreaRatio < 0.75 {
		analysis.CropConfidence = 0.95
		analysis.Layout = "receipt-or-small-document"
		if cfg.OCR.CropContent {
			img = cropImage(img, analysis.Content)
			analysis.ShouldCrop = true
		}
	}
	analysis.OutputBounds = img.Bounds()
	return img, analysis, true
}

// darkBackground reports whether most of the page is darker than the limit that
// tells ink from paper in a scan.
func darkBackground(img *image.Gray) bool {
	dark := 0
	for _, luma := range img.Pix {
		if luma < 225 {
			dark++
		}
	}
	return dark > len(img.Pix)/2
}

// evenLighting divides every pixel by the brightest surface close to it. Print
// and paper edges stay dark because they are sharp. Shading, glare and tinted
// surfaces change slowly, so they turn white.
func evenLighting(img *image.Gray) *image.Gray {
	w, h := img.Rect.Dx(), img.Rect.Dy()
	smooth := smoothGray(img)
	radius := max(4, min(w, h)/100)
	// The brightest pixel in a square is the brightest of its rows' brightest.
	rows := make([]uint8, w*h)
	for y := range h {
		line := smooth.Pix[y*w : (y+1)*w]
		for x := range w {
			rows[y*w+x] = slices.Max(line[max(0, x-radius):min(w, x+radius+1)])
		}
	}
	surface := make([]uint8, w*h)
	for y := range h {
		line := surface[y*w : (y+1)*w]
		for near := max(0, y-radius); near < min(h, y+radius+1); near++ {
			for x, luma := range rows[near*w : (near+1)*w] {
				line[x] = max(line[x], luma)
			}
		}
	}
	out := image.NewGray(image.Rect(0, 0, w, h))
	for i, luma := range smooth.Pix {
		out.Pix[i] = 255
		if level := int(luma) * 255 / max(1, int(surface[i])); level < photoInk {
			out.Pix[i] = uint8(level)
		}
	}
	return out
}

// smoothGray averages neighboring pixels, so that grain in dark photos is not
// mistaken for print.
func smoothGray(img *image.Gray) *image.Gray {
	w, h := img.Rect.Dx(), img.Rect.Dy()
	out := image.NewGray(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			sum, count := 0, 0
			for ny := max(0, y-1); ny <= min(h-1, y+1); ny++ {
				for nx := max(0, x-1); nx <= min(w-1, x+1); nx++ {
					sum += int(img.Pix[ny*img.Stride+nx])
					count++
				}
			}
			out.Pix[y*w+x] = uint8(sum / count)
		}
	}
	return out
}

func grayImage(img image.Image) *image.Gray {
	bounds := img.Bounds()
	out := image.NewGray(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
	for y := range bounds.Dy() {
		for x := range bounds.Dx() {
			out.SetGray(x, y, color.Gray{Y: uint8(lumaValue(img.At(bounds.Min.X+x, bounds.Min.Y+y)))})
		}
	}
	return out
}

func scaleRect(rect, from, to image.Rectangle) image.Rectangle {
	x := float64(to.Dx()) / float64(from.Dx())
	y := float64(to.Dy()) / float64(from.Dy())
	return image.Rect(
		to.Min.X+int(float64(rect.Min.X-from.Min.X)*x),
		to.Min.Y+int(float64(rect.Min.Y-from.Min.Y)*y),
		to.Min.X+int(math.Ceil(float64(rect.Max.X-from.Min.X)*x)),
		to.Min.Y+int(math.Ceil(float64(rect.Max.Y-from.Min.Y)*y)),
	).Intersect(to)
}
