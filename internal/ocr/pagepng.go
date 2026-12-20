package ocr

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"os"
)

const pngSignature = "\x89PNG\r\n\x1a\n"

// savePagePNG stores a page as an opaque 8-bit image. Searchable PDFs may
// embed its compressed pixels unchanged, so they must also suit PDF viewers.
func savePagePNG(path string, img image.Image) error {
	encoded, err := encodePagePNG(img)
	if err != nil {
		return err
	}
	return os.WriteFile(path, encoded, 0o644)
}

func encodePagePNG(img image.Image) ([]byte, error) {
	if _, gray := img.(*image.Gray); !gray {
		img = opaqueImage(img)
	}
	var buffer bytes.Buffer
	// The pixels are compressed again below, so only the row filters matter here.
	encoder := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := encoder.Encode(&buffer, img); err != nil {
		return nil, err
	}
	page, ok := pngStream(buffer.Bytes())
	if !ok {
		return nil, errors.New("page image has an unexpected PNG format")
	}
	if err := page.rewriteFirstRow(); err != nil {
		return nil, err
	}
	header := make([]byte, 13)
	binary.BigEndian.PutUint32(header, uint32(page.width))
	binary.BigEndian.PutUint32(header[4:], uint32(page.height))
	header[8] = 8
	if page.components == 3 {
		header[9] = 2
	}
	out := bytes.NewBufferString(pngSignature)
	writePNGChunk(out, "IHDR", header)
	// Chunks hold less than 2 GB, and readers expect far smaller ones.
	for data := page.data; len(data) > 0; {
		size := min(len(data), 1<<20)
		writePNGChunk(out, "IDAT", data[:size])
		data = data[size:]
	}
	writePNGChunk(out, "IEND", nil)
	return out.Bytes(), nil
}

// opaqueImage shows transparent pixels on white paper.
func opaqueImage(img image.Image) *image.RGBA {
	bounds := img.Bounds()
	opaque := image.NewRGBA(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
	draw.Draw(opaque, opaque.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.Draw(opaque, opaque.Bounds(), img, bounds.Min, draw.Over)
	return opaque
}

func writePNGChunk(out *bytes.Buffer, kind string, body []byte) {
	_ = binary.Write(out, binary.BigEndian, uint32(len(body)))
	start := out.Len()
	out.WriteString(kind)
	out.Write(body)
	_ = binary.Write(out, binary.BigEndian, crc32.ChecksumIEEE(out.Bytes()[start:]))
}

// rewriteFirstRow stores the first row without a filter. PNG filters may predict
// the first row from an imaginary black row above it, and Go's encoder does. But
// when Chrome's PDF viewer draws an image again, it predicts from the last row it
// decoded before instead, which turns the top of the page into colored noise.
func (p *pdfImage) rewriteFirstRow() error {
	reader, err := zlib.NewReader(bytes.NewReader(p.data))
	if err != nil {
		return fmt.Errorf("read page image: %w", err)
	}
	defer reader.Close()
	row := make([]byte, 1+p.width*p.components)
	if _, err := io.ReadFull(reader, row); err != nil {
		return fmt.Errorf("read page image: %w", err)
	}
	filter, pixels := row[0], row[1:]
	if filter > 4 {
		return fmt.Errorf("read page image: unknown row filter %d", filter)
	}
	for i := p.components; i < len(pixels); i++ {
		switch left := pixels[i-p.components]; filter {
		case 1, 4: // With nothing above, Paeth always predicts the left pixel.
			pixels[i] += left
		case 3:
			pixels[i] += left / 2
		}
	}
	row[0] = 0
	var out bytes.Buffer
	writer := zlib.NewWriter(&out)
	if _, err := writer.Write(row); err != nil {
		return err
	}
	if _, err := io.Copy(writer, bufio.NewReaderSize(reader, 1<<16)); err != nil {
		return fmt.Errorf("read page image: %w", err)
	}
	if err := writer.Close(); err != nil {
		return err
	}
	p.data = out.Bytes()
	return nil
}
