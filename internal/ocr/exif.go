package ocr

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"image"
	"io"
	"os"
)

// jpegOrientation returns the EXIF orientation from 1 to 8. Phones save photos
// the way the sensor was held and only note how to turn them, which Go's decoder
// ignores. Missing or damaged metadata means the image is already upright.
func jpegOrientation(path string) int {
	file, err := os.Open(path)
	if err != nil {
		return 1
	}
	defer file.Close()
	reader := bufio.NewReader(file)
	var marker [2]byte
	if _, err := io.ReadFull(reader, marker[:]); err != nil || marker != [2]byte{0xff, 0xd8} {
		return 1
	}
	for {
		var header [4]byte
		if _, err := io.ReadFull(reader, header[:]); err != nil || header[0] != 0xff || header[1] == 0xda {
			return 1
		}
		size := int(binary.BigEndian.Uint16(header[2:])) - 2
		if size < 0 {
			return 1
		}
		if header[1] != 0xe1 {
			if _, err := reader.Discard(size); err != nil {
				return 1
			}
			continue
		}
		segment := make([]byte, size)
		if _, err := io.ReadFull(reader, segment); err != nil {
			return 1
		}
		// XMP uses the same marker, so keep looking until EXIF is found.
		if tiff, ok := bytes.CutPrefix(segment, []byte("Exif\x00\x00")); ok {
			return tiffOrientation(tiff)
		}
	}
}

func tiffOrientation(tiff []byte) int {
	if len(tiff) < 8 {
		return 1
	}
	var order binary.ByteOrder = binary.BigEndian
	if bytes.HasPrefix(tiff, []byte("II")) {
		order = binary.LittleEndian
	}
	at := int64(order.Uint32(tiff[4:]))
	if at+2 > int64(len(tiff)) {
		return 1
	}
	entries := tiff[at+2:]
	for range order.Uint16(tiff[at:]) {
		if len(entries) < 12 {
			return 1
		}
		if order.Uint16(entries) == 0x0112 {
			if value := int(order.Uint16(entries[8:])); value >= 1 && value <= 8 {
				return value
			}
			return 1
		}
		entries = entries[12:]
	}
	return 1
}

// applyOrientation returns the image as its EXIF orientation says to show it.
func applyOrientation(img image.Image, orientation int) image.Image {
	switch orientation {
	case 2, 4, 5, 7:
		img = mirrorImage(img)
	}
	switch orientation {
	case 3, 4:
		return rotateRightAngleImage(img, 180)
	case 6, 7:
		return rotateRightAngleImage(img, 90)
	case 5, 8:
		return rotateRightAngleImage(img, 270)
	}
	return img
}

func mirrorImage(img image.Image) image.Image {
	bounds := img.Bounds()
	out := image.NewRGBA(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
	for y := range bounds.Dy() {
		for x := range bounds.Dx() {
			out.Set(bounds.Dx()-1-x, y, img.At(bounds.Min.X+x, bounds.Min.Y+y))
		}
	}
	return out
}
