package ocr

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"os"
	"path/filepath"
	"testing"

	"paperless/internal/config"
)

func noisyPage(width, height int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			img.Set(x, y, color.RGBA{R: uint8(x*3 + y), G: uint8(x ^ y), B: uint8(90 + y*2), A: 255})
		}
	}
	return img
}

func TestPagePNGFirstRowNeedsNoRowAbove(t *testing.T) {
	gray := image.NewGray(image.Rect(0, 0, 61, 40))
	for i := range gray.Pix {
		gray.Pix[i] = uint8(i * 7)
	}
	for name, img := range map[string]image.Image{"color": noisyPage(61, 40), "gray": gray} {
		encoded, err := encodePagePNG(img)
		if err != nil {
			t.Fatal(name, err)
		}
		page, ok := pngStream(encoded)
		if !ok {
			t.Fatal(name, "page cannot be embedded in a PDF")
		}
		reader, err := zlib.NewReader(bytes.NewReader(page.data))
		if err != nil {
			t.Fatal(name, err)
		}
		rows, err := io.ReadAll(reader)
		if err != nil || len(rows) != 40*(1+61*page.components) {
			t.Fatal(name, len(rows), err)
		}
		if rows[0] != 0 {
			t.Fatalf("%s: first row uses filter %d", name, rows[0])
		}
		decoded, err := png.Decode(bytes.NewReader(encoded))
		if err != nil {
			t.Fatal(name, err)
		}
		assertSamePixels(t, name, decoded, img)
	}
}

func TestRewriteFirstRowHandlesEveryFilter(t *testing.T) {
	// Two RGB pixels, filtered against an imaginary black row.
	want := []byte{0, 10, 20, 30, 50, 70, 90}
	for filter, row := range map[byte][]byte{
		0: {10, 20, 30, 50, 70, 90},
		1: {10, 20, 30, 40, 50, 60},
		2: {10, 20, 30, 50, 70, 90},
		3: {10, 20, 30, 45, 60, 75},
		4: {10, 20, 30, 40, 50, 60},
	} {
		page := pdfImage{width: 2, height: 1, components: 3, data: deflate(append([]byte{filter}, row...))}
		if err := page.rewriteFirstRow(); err != nil {
			t.Fatal(filter, err)
		}
		reader, _ := zlib.NewReader(bytes.NewReader(page.data))
		if got, err := io.ReadAll(reader); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("filter %d: got %v, %v", filter, got, err)
		}
	}
}

func assertSamePixels(t *testing.T, name string, got, want image.Image) {
	t.Helper()
	if got.Bounds().Size() != want.Bounds().Size() {
		t.Fatalf("%s: size %v, want %v", name, got.Bounds(), want.Bounds())
	}
	for y := range want.Bounds().Dy() {
		for x := range want.Bounds().Dx() {
			if a, b := color.RGBAModel.Convert(got.At(x, y)), color.RGBAModel.Convert(want.At(x, y)); a != b {
				t.Fatalf("%s: pixel %d,%d is %v, want %v", name, x, y, a, b)
			}
		}
	}
}

// writeEXIFJPEG stores img with an orientation tag, as phones do.
func writeEXIFJPEG(t *testing.T, path string, img image.Image, order binary.AppendByteOrder, orientation uint16) {
	t.Helper()
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	tiff := []byte("MM")
	if order.String() == binary.LittleEndian.String() {
		tiff = []byte("II")
	}
	tiff = order.AppendUint16(tiff, 42)
	tiff = order.AppendUint32(tiff, 8)
	tiff = order.AppendUint16(tiff, 1)
	tiff = order.AppendUint16(tiff, 0x0112)
	tiff = order.AppendUint16(tiff, 3)
	tiff = order.AppendUint32(tiff, 1)
	tiff = order.AppendUint16(tiff, orientation)
	tiff = append(tiff, 0, 0, 0, 0, 0, 0)
	segment := append([]byte("Exif\x00\x00"), tiff...)
	out := []byte{0xff, 0xd8, 0xff, 0xe1}
	out = binary.BigEndian.AppendUint16(out, uint16(len(segment)+2))
	out = append(append(out, segment...), encoded.Bytes()[2:]...)
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestConvertImageToPNGAppliesEXIFOrientation(t *testing.T) {
	// The corner that EXIF says is shown at the top left.
	stored := map[uint16]image.Point{1: {0, 0}, 2: {1, 0}, 3: {1, 1}, 4: {0, 1}, 5: {0, 0}, 6: {0, 1}, 7: {1, 1}, 8: {1, 0}}
	for orientation, corner := range stored {
		for _, order := range []binary.AppendByteOrder{binary.BigEndian, binary.LittleEndian} {
			img := image.NewRGBA(image.Rect(0, 0, 96, 64))
			fill(img, img.Bounds(), color.White)
			fill(img, image.Rect(0, 0, 32, 16).Add(image.Pt(corner.X*64, corner.Y*48)), color.Black)
			path := filepath.Join(t.TempDir(), "photo.jpg")
			writeEXIFJPEG(t, path, img, order, orientation)
			if err := convertImageToPNG(path, path+".png"); err != nil {
				t.Fatal(err)
			}
			got, err := decodeImageFile(path+".png", maxImagePixels)
			if err != nil {
				t.Fatal(err)
			}
			want := image.Pt(96, 64)
			if orientation >= 5 {
				want = image.Pt(64, 96)
			}
			if got.Bounds().Size() != want || lumaValue(got.At(4, 4)) > 60 || lumaValue(got.At(want.X-5, want.Y-5)) < 200 {
				t.Fatalf("orientation %d (%v): size %v, top left %v", orientation, order, got.Bounds().Size(), got.At(4, 4))
			}
		}
	}
}

func TestJPEGOrientationIgnoresDamagedMetadata(t *testing.T) {
	for name, data := range map[string]string{
		"empty": "", "not a JPEG": "PNG", "no metadata": "\xff\xd8\xff\xda\x00\x02",
		"short segment":  "\xff\xd8\xff\xe1\x00\x01",
		"truncated":      "\xff\xd8\xff\xe1\x00\xffExif\x00\x00MM",
		"offset too big": "\xff\xd8\xff\xe1\x00\x10Exif\x00\x00MM\x00\x2a\xff\xff\xff\xff",
	} {
		path := filepath.Join(t.TempDir(), "photo.jpg")
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := jpegOrientation(path); got != 1 {
			t.Errorf("%s: orientation %d", name, got)
		}
	}
}

func TestPickRotationNeedsClearEvidence(t *testing.T) {
	for _, tc := range []struct {
		detected int
		letters  map[int]int
		want     int
	}{
		{180, map[int]int{0: 154, 180: 9}, 0}, // Receipt with a large QR code.
		{0, map[int]int{0: 6, 180: 86}, 180},  // The same, scanned upside down.
		{0, map[int]int{0: 60, 180: 100}, 0},  // Not clear enough.
		{90, map[int]int{0: 12}, 90},          // Too little text.
		{270, map[int]int{}, 270},
	} {
		if got := pickRotation(tc.detected, tc.letters); got != tc.want {
			t.Errorf("pickRotation(%d, %v) = %d, want %d", tc.detected, tc.letters, got, tc.want)
		}
	}
}

// photographedReceipt shows a tilted receipt on a gray table with uneven light.
func photographedReceipt(skew float64) *image.RGBA {
	receipt := image.NewRGBA(image.Rect(0, 0, 360, 1200))
	fill(receipt, receipt.Bounds(), color.RGBA{R: 205, G: 203, B: 198, A: 255})
	for y := 60; y < 1140; y += 36 {
		fill(receipt, image.Rect(40, y, 320, y+8), color.RGBA{R: 50, G: 50, B: 50, A: 255})
	}
	img := image.NewRGBA(image.Rect(0, 0, 1200, 1600))
	center := image.Pt(500, 800)
	sin, cos := math.Sincos(skew * math.Pi / 180)
	for y := range 1600 {
		for x := range 1200 {
			light := 1 - 0.4*math.Hypot(float64(x-800), float64(y-300))/1600
			luma := 165.0
			dx, dy := float64(x-center.X), float64(y-center.Y)
			at := image.Pt(int(math.Round(cos*dx+sin*dy))+180, int(math.Round(-sin*dx+cos*dy))+600)
			if at.In(receipt.Bounds()) {
				luma = lumaValue(receipt.At(at.X, at.Y))
			}
			img.SetRGBA(x, y, color.RGBA{R: uint8(luma * light), G: uint8(luma * light), B: uint8(luma * light), A: 255})
		}
	}
	return img
}

func TestCleanPhotoFindsAndStraightensReceipt(t *testing.T) {
	// Orientation needs real text, which the synthetic receipt does not have.
	installTool(t, "tesseract", `exit 1`)
	for _, skew := range []float64{0, -2.5, 6} {
		photo := photographedReceipt(skew)
		out, analysis, ok := cleanPhoto(t.Context(), config.Default(), photo)
		if !ok {
			t.Fatal("receipt not found")
		}
		if math.Abs(analysis.DeskewAngle+skew) > 0.3 {
			t.Errorf("skew %.1f: corrected by %.2f", skew, analysis.DeskewAngle)
		}
		// All print is kept, with only a narrow strip of table around the paper.
		size := out.Bounds().Size()
		if !analysis.ShouldCrop || size.X < 300 || size.X > 480 || size.Y < 1100 || size.Y > 1340 {
			t.Errorf("skew %.1f: cropped to %v", skew, size)
		}
	}
	cfg := config.Default()
	cfg.OCR.CropContent = false
	if out, analysis, ok := cleanPhoto(t.Context(), cfg, photographedReceipt(0)); !ok || analysis.ShouldCrop || out.Bounds().Dx() < 1200 {
		t.Errorf("cropped although cropping is off: %v", analysis)
	}
}

func TestCleanPhotoLeavesOtherPagesAlone(t *testing.T) {
	table := image.NewRGBA(image.Rect(0, 0, 900, 1100))
	fill(table, table.Bounds(), color.RGBA{R: 150, G: 150, B: 150, A: 255})
	for name, img := range map[string]image.Image{"scan": syntheticTextPage(), "empty table": table} {
		if _, _, ok := cleanPhoto(t.Context(), config.Default(), img); ok {
			t.Errorf("%s was treated as a photographed document", name)
		}
	}
}
