package ocr

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"strings"
	"unicode/utf16"
)

// pdfImage holds losslessly compressed pixels in PNG's row format, which PDF
// readers decode natively.
type pdfImage struct {
	width, height, components int
	data                      []byte
}

func readPDFImage(path string) (pdfImage, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return pdfImage{}, err
	}
	if img, ok := pngStream(raw); ok {
		return img, nil
	}
	// Palettes, transparency and interlacing need plain pixels first.
	decoded, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return pdfImage{}, fmt.Errorf("read page image for searchable PDF: %w", err)
	}
	bounds := decoded.Bounds()
	opaque := image.NewRGBA(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
	draw.Draw(opaque, opaque.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.Draw(opaque, opaque.Bounds(), decoded, bounds.Min, draw.Over)
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, opaque); err != nil {
		return pdfImage{}, err
	}
	img, ok := pngStream(buffer.Bytes())
	if !ok {
		return pdfImage{}, fmt.Errorf("page image cannot be stored in a searchable PDF")
	}
	return img, nil
}

func pngStream(raw []byte) (pdfImage, bool) {
	if !bytes.HasPrefix(raw, []byte("\x89PNG\r\n\x1a\n")) {
		return pdfImage{}, false
	}
	var img pdfImage
	for at := 8; at+12 <= len(raw); {
		size := int(binary.BigEndian.Uint32(raw[at:]))
		if size < 0 || size > len(raw)-at-12 {
			return pdfImage{}, false
		}
		kind, body := string(raw[at+4:at+8]), raw[at+8:at+8+size]
		switch kind {
		case "IHDR":
			if size != 13 || body[8] != 8 || body[12] != 0 {
				return pdfImage{}, false
			}
			img.width, img.height = int(binary.BigEndian.Uint32(body)), int(binary.BigEndian.Uint32(body[4:]))
			switch body[9] {
			case 0:
				img.components = 1
			case 2:
				img.components = 3
			default:
				return pdfImage{}, false
			}
		case "tRNS":
			return pdfImage{}, false
		case "IDAT":
			img.data = append(img.data, body...)
		}
		at += 12 + size
	}
	return img, img.components > 0 && img.width > 0 && img.height > 0 && len(img.data) > 0
}

const glyphsPerFont = 255

// searchablePagePDF shows the cleaned page unchanged with invisible, selectable
// text over it. Each font maps up to 255 characters to Unicode through a ToUnicode
// table, so any script can be searched without embedding a font file.
func searchablePagePDF(img pdfImage, words []pageWord, dpi int) []byte {
	if dpi <= 0 {
		dpi = 300
	}
	scale := 72 / float64(dpi)
	pageWidth, pageHeight := float64(img.width)*scale, float64(img.height)*scale
	codes := map[rune]int{}
	characters := []rune{}
	var content bytes.Buffer
	fmt.Fprintf(&content, "q %.3f 0 0 %.3f 0 0 cm /Im0 Do Q\nBT 3 Tr\n", pageWidth, pageHeight)
	for _, word := range words {
		size := word.Height * scale * 0.8
		width := word.Width * scale
		if size <= 0 || width <= 0 || word.Text == "" {
			continue
		}
		// The trailing space separates words when text is copied.
		text := []rune(word.Text + " ")
		stretch := 100 * width / (size * 0.5 * float64(len(text)-1))
		fmt.Fprintf(&content, "%.3f Tz 1 0 0 1 %.3f %.3f Tm\n", stretch, word.X*scale, pageHeight-(word.Y+word.Height*0.8)*scale)
		for start := 0; start < len(text); {
			font := -1
			hexText := ""
			end := start
			for ; end < len(text); end++ {
				code, ok := codes[text[end]]
				if !ok {
					code = len(characters)
					codes[text[end]] = code
					characters = append(characters, text[end])
				}
				if font >= 0 && code/glyphsPerFont != font {
					break
				}
				font = code / glyphsPerFont
				hexText += fmt.Sprintf("%02X", code%glyphsPerFont+1)
			}
			fmt.Fprintf(&content, "/F%d %.3f Tf <%s> Tj\n", font, size, hexText)
			start = end
		}
	}
	content.WriteString("ET\n")

	var out bytes.Buffer
	offsets := []int{}
	object := func(body string, stream []byte) {
		offsets = append(offsets, out.Len())
		fmt.Fprintf(&out, "%d 0 obj\n%s\n", len(offsets), body)
		if stream != nil {
			out.WriteString("stream\n")
			out.Write(stream)
			out.WriteString("\nendstream\n")
		}
		out.WriteString("endobj\n")
	}
	out.WriteString("%PDF-1.5\n%\xE2\xE3\xCF\xD3\n")
	fontCount := (len(characters) + glyphsPerFont - 1) / glyphsPerFont
	var fonts strings.Builder
	for i := 0; i < fontCount; i++ {
		fmt.Fprintf(&fonts, "/F%d %d 0 R ", i, 6+i*3)
	}
	object("<< /Type /Catalog /Pages 2 0 R >>", nil)
	object("<< /Type /Pages /Kids [3 0 R] /Count 1 >>", nil)
	object(fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %.3f %.3f] /Contents 4 0 R /Resources << /XObject << /Im0 5 0 R >> /Font << %s>> >> >>", pageWidth, pageHeight, fonts.String()), nil)
	compressed := deflate(content.Bytes())
	object(fmt.Sprintf("<< /Length %d /Filter /FlateDecode >>", len(compressed)), compressed)
	space := "/DeviceRGB"
	if img.components == 1 {
		space = "/DeviceGray"
	}
	object(fmt.Sprintf("<< /Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace %s /BitsPerComponent 8 /Filter /FlateDecode /DecodeParms << /Predictor 15 /Colors %d /BitsPerComponent 8 /Columns %d >> /Length %d >>",
		img.width, img.height, space, img.components, img.width, len(img.data)), img.data)
	for i := 0; i < fontCount; i++ {
		used := characters[i*glyphsPerFont : min(len(characters), (i+1)*glyphsPerFont)]
		widths := strings.TrimSpace(strings.Repeat("500 ", len(used)))
		object(fmt.Sprintf("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /FirstChar 1 /LastChar %d /Widths [%s] /FontDescriptor %d 0 R /ToUnicode %d 0 R >>", len(used), widths, 7+i*3, 8+i*3), nil)
		object("<< /Type /FontDescriptor /FontName /Helvetica /Flags 32 /FontBBox [0 -200 500 800] /ItalicAngle 0 /Ascent 800 /Descent -200 /CapHeight 700 /StemV 80 /MissingWidth 500 >>", nil)
		table := deflate(toUnicode(used))
		object(fmt.Sprintf("<< /Length %d /Filter /FlateDecode >>", len(table)), table)
	}
	start := out.Len()
	fmt.Fprintf(&out, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, offset := range offsets {
		fmt.Fprintf(&out, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&out, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, start)
	return out.Bytes()
}

func toUnicode(characters []rune) []byte {
	var out bytes.Buffer
	out.WriteString("/CIDInit /ProcSet findresource begin\n12 dict begin\nbegincmap\n/CMapName /Paperless def\n/CMapType 2 def\n1 begincodespacerange\n<00> <FF>\nendcodespacerange\n")
	for start := 0; start < len(characters); start += 100 {
		end := min(len(characters), start+100)
		fmt.Fprintf(&out, "%d beginbfchar\n", end-start)
		for i := start; i < end; i++ {
			fmt.Fprintf(&out, "<%02X> <", i+1)
			for _, unit := range utf16.Encode([]rune{characters[i]}) {
				fmt.Fprintf(&out, "%04X", unit)
			}
			out.WriteString(">\n")
		}
		out.WriteString("endbfchar\n")
	}
	out.WriteString("endcmap\nCMapName currentdict /CMap defineresource pop\nend\nend\n")
	return out.Bytes()
}

func deflate(data []byte) []byte {
	var out bytes.Buffer
	writer := zlib.NewWriter(&out)
	_, _ = writer.Write(data)
	_ = writer.Close()
	return out.Bytes()
}
