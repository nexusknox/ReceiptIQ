package extract

import (
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/ledongthuc/pdf"
)

// Scanned PDFs have no text layer: each page is a picture. Rasterizing
// arbitrary PDF pages needs a full renderer, which pure Go lacks, so
// instead the images embedded in a page are extracted and OCR'd. This
// covers what scanners and phone "scan to PDF" apps produce: one
// full-page image per page, stored as a JPEG (DCTDecode) or as
// Flate-compressed pixels.
//
// Not supported (the page is reported as unreadable): CCITT fax and JBIG2
// (common in black-and-white office scans), JPEG 2000, indexed and other
// exotic color spaces, inline images, and text drawn as vector outlines.

const (
	// maxImagesPerPage bounds the images OCR'd on one page (largest first).
	maxImagesPerPage = 2
	// minImageSide skips logos, icons and rules.
	minImageSide = 200
	// maxImagePixels matches the limit for uploaded images.
	maxImagePixels = 80_000_000
	// maxEncodedImageBytes bounds a JPEG copied out of the file.
	maxEncodedImageBytes = 32 << 20
	// maxFormDepth bounds recursion into form XObjects.
	maxFormDepth = 2
)

// pdfImage is an image XObject found on a page.
type pdfImage struct {
	v    pdf.Value
	w, h int
	key  string // identifies the stream, to skip repeats
}

// pageImages returns the page's image XObjects that are large enough to
// hold text, largest first.
func (d *pdfDoc) pageImages(p pdf.Page) (out []pdfImage, err error) {
	defer func() {
		if v := recover(); v != nil {
			out, err = nil, fmt.Errorf("%w: %v", ErrMalformed, v)
		}
	}()
	seen := map[string]bool{}
	var walk func(res pdf.Value, depth int)
	walk = func(res pdf.Value, depth int) {
		xobjs := res.Key("XObject")
		for _, name := range xobjs.Keys() {
			x := xobjs.Key(name)
			if x.Kind() != pdf.Stream {
				continue
			}
			key := x.String()
			if seen[key] {
				continue
			}
			seen[key] = true
			switch x.Key("Subtype").Name() {
			case "Image":
				w, h := int(x.Key("Width").Int64()), int(x.Key("Height").Int64())
				if x.Key("ImageMask").Bool() || w < minImageSide || h < minImageSide {
					continue
				}
				out = append(out, pdfImage{v: x, w: w, h: h, key: key})
			case "Form":
				if depth < maxFormDepth {
					walk(x.Key("Resources"), depth+1)
				}
			}
		}
	}
	walk(p.Resources(), 0)
	sort.SliceStable(out, func(i, j int) bool { return out[i].w*out[i].h > out[j].w*out[j].h })
	if len(out) > maxImagesPerPage {
		out = out[:maxImagesPerPage]
	}
	return out, nil
}

// errUnsupportedImage marks images whose encoding cannot be decoded here.
var errUnsupportedImage = errors.New("unsupported image encoding")

// encodedImage returns the image as JPEG or PNG bytes for OCR.
func (d *pdfDoc) encodedImage(img pdfImage) (data []byte, err error) {
	defer func() {
		if v := recover(); v != nil {
			data, err = nil, fmt.Errorf("%w: %v", ErrMalformed, v)
		}
	}()
	if int64(img.w)*int64(img.h) > maxImagePixels {
		return nil, fmt.Errorf("%w: image of %dx%d pixels", ErrTooLarge, img.w, img.h)
	}
	filters := filterNames(img.v.Key("Filter"))
	switch {
	case len(filters) == 1 && filters[0] == "DCTDecode":
		return d.rawJPEG(img)
	case len(filters) == 0:
		return d.flateImage(img, false)
	case len(filters) == 1 && filters[0] == "FlateDecode":
		return d.flateImage(img, true)
	}
	return nil, fmt.Errorf("%w: filters %v", errUnsupportedImage, filters)
}

func filterNames(v pdf.Value) []string {
	switch v.Kind() {
	case pdf.Name:
		return []string{v.Name()}
	case pdf.Array:
		out := make([]string, 0, v.Len())
		for i := 0; i < v.Len(); i++ {
			out = append(out, v.Index(i).Name())
		}
		return out
	}
	return nil
}

// rawStream returns a stream's bytes as stored in the file, before any
// filter. The PDF library decodes only some filters (no DCT, and Flate
// only with one PNG predictor), but it reports the stream's file offset in
// its String form ("<<...>>@offset"); together with /Length that locates
// the bytes.
func (d *pdfDoc) rawStream(img pdfImage) ([]byte, error) {
	at := strings.LastIndexByte(img.key, '@')
	if at < 0 {
		return nil, fmt.Errorf("%w: stream offset unknown", ErrMalformed)
	}
	off, err := strconv.ParseInt(img.key[at+1:], 10, 64)
	n := img.v.Key("Length").Int64()
	if err != nil || off < 0 || n <= 0 || off+n > int64(len(d.data)) {
		return nil, fmt.Errorf("%w: image stream out of bounds", ErrMalformed)
	}
	if n > maxEncodedImageBytes {
		return nil, fmt.Errorf("%w: image stream of %d bytes", ErrTooLarge, n)
	}
	return d.data[off : off+n], nil
}

// rawJPEG returns a DCTDecode stream, which is a complete JPEG file.
func (d *pdfDoc) rawJPEG(img pdfImage) ([]byte, error) {
	if d.encrypted {
		return nil, fmt.Errorf("%w: image in an encrypted PDF", errUnsupportedImage)
	}
	raw, err := d.rawStream(img)
	if err != nil {
		return nil, err
	}
	if len(raw) < 3 || raw[0] != 0xFF || raw[1] != 0xD8 {
		return nil, fmt.Errorf("%w: image stream is not a JPEG", ErrMalformed)
	}
	return bytes.Clone(raw), nil
}

// flateImage decodes uncompressed or Flate-compressed pixels (with or
// without PNG predictors) and encodes them as PNG. Supported: 8-bit gray,
// RGB and CMYK, and 1-bit gray.
func (d *pdfDoc) flateImage(img pdfImage, flate bool) ([]byte, error) {
	v := img.v
	bpc := int(v.Key("BitsPerComponent").Int64())
	comps, ok := colorComponents(v.Key("ColorSpace"))
	if !ok || (bpc != 8 && !(bpc == 1 && comps == 1)) {
		return nil, fmt.Errorf("%w: %d bits, color space %v", errUnsupportedImage, bpc, v.Key("ColorSpace"))
	}
	if d.encrypted {
		return nil, fmt.Errorf("%w: image in an encrypted PDF", errUnsupportedImage)
	}
	rowBytes := (img.w*comps*bpc + 7) / 8
	pix, err := d.imagePixels(img, flate, rowBytes, max(comps*bpc/8, 1))
	if err != nil {
		return nil, err
	}

	out := image.NewGray(image.Rect(0, 0, img.w, img.h))
	invert := decodeInverted(v.Key("Decode"))
	for y := 0; y < img.h; y++ {
		row := pix[y*rowBytes : (y+1)*rowBytes]
		dst := out.Pix[y*out.Stride : y*out.Stride+img.w]
		for x := range dst {
			var g uint8
			switch {
			case bpc == 1:
				if row[x/8]&(0x80>>(x%8)) != 0 {
					g = 255
				}
			case comps == 1:
				g = row[x]
			case comps == 3:
				g = color.GrayModel.Convert(color.RGBA{row[3*x], row[3*x+1], row[3*x+2], 255}).(color.Gray).Y
			default: // 4: CMYK
				c := color.CMYK{C: row[4*x], M: row[4*x+1], Y: row[4*x+2], K: row[4*x+3]}
				g = color.GrayModel.Convert(c).(color.Gray).Y
			}
			if invert {
				g = 255 - g
			}
			dst[x] = g
		}
	}
	var buf bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&buf, out); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// imagePixels returns exactly rowBytes*h bytes of pixel data. Decompression
// stops once that much has been produced, so a "zip bomb" costs nothing.
func (d *pdfDoc) imagePixels(img pdfImage, flate bool, rowBytes, bpp int) ([]byte, error) {
	raw, err := d.rawStream(img)
	if err != nil {
		return nil, err
	}
	want := int64(rowBytes) * int64(img.h)
	if !flate {
		if int64(len(raw)) < want {
			return nil, fmt.Errorf("%w: image data too short", ErrMalformed)
		}
		return raw[:want], nil
	}

	pred := d.predictor(img.v.Key("DecodeParms"))
	if pred == 2 || pred > 15 {
		return nil, fmt.Errorf("%w: predictor %d", errUnsupportedImage, pred)
	}
	size := want
	if pred >= 10 {
		size += int64(img.h) // one filter-type byte per row
	}
	zr, err := zlib.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("%w: image data: %v", ErrMalformed, err)
	}
	defer zr.Close()
	buf := make([]byte, size)
	if _, err := io.ReadFull(zr, buf); err != nil {
		return nil, fmt.Errorf("%w: image data: %v", ErrMalformed, err)
	}
	if pred < 10 {
		return buf, nil
	}
	return unpredictPNG(buf, rowBytes, bpp, img.h)
}

// predictor returns the /Predictor of a stream's decode parameters (1 when
// absent).
func (d *pdfDoc) predictor(params pdf.Value) int {
	if params.Kind() == pdf.Array && params.Len() > 0 {
		params = params.Index(0)
	}
	if p := params.Key("Predictor"); p.Kind() == pdf.Integer {
		return int(p.Int64())
	}
	return 1
}

// unpredictPNG reverses PNG row filters (predictors 10-15). Each input row
// starts with its filter type.
func unpredictPNG(data []byte, rowBytes, bpp, rows int) ([]byte, error) {
	stride := rowBytes + 1
	if len(data) < stride*rows {
		return nil, fmt.Errorf("%w: image data too short", ErrMalformed)
	}
	out := make([]byte, rowBytes*rows)
	prev := make([]byte, rowBytes)
	for y := 0; y < rows; y++ {
		ft := data[y*stride]
		cur := data[y*stride+1 : (y+1)*stride]
		dst := out[y*rowBytes : (y+1)*rowBytes]
		for i, c := range cur {
			var a, b, ul byte
			if i >= bpp {
				a, ul = dst[i-bpp], prev[i-bpp]
			}
			b = prev[i]
			switch ft {
			case 0:
				dst[i] = c
			case 1:
				dst[i] = c + a
			case 2:
				dst[i] = c + b
			case 3:
				dst[i] = c + byte((int(a)+int(b))/2)
			case 4:
				dst[i] = c + paeth(a, b, ul)
			default:
				return nil, fmt.Errorf("%w: PNG filter type %d", ErrMalformed, ft)
			}
		}
		prev = dst
	}
	return out, nil
}

func paeth(a, b, c byte) byte {
	p := int(a) + int(b) - int(c)
	pa, pb, pc := abs(p-int(a)), abs(p-int(b)), abs(p-int(c))
	switch {
	case pa <= pb && pa <= pc:
		return a
	case pb <= pc:
		return b
	}
	return c
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// colorComponents returns the number of color components of a color
// space, for the spaces flateImage supports.
func colorComponents(cs pdf.Value) (int, bool) {
	name := cs.Name()
	if cs.Kind() == pdf.Array && cs.Len() > 0 {
		name = cs.Index(0).Name()
		if name == "ICCBased" && cs.Len() > 1 {
			switch cs.Index(1).Key("N").Int64() {
			case 1:
				return 1, true
			case 3:
				return 3, true
			case 4:
				return 4, true
			}
			return 0, false
		}
	}
	switch name {
	case "DeviceGray", "CalGray", "G":
		return 1, true
	case "DeviceRGB", "CalRGB", "RGB":
		return 3, true
	case "DeviceCMYK", "CMYK":
		return 4, true
	}
	return 0, false
}

// decodeInverted reports a /Decode array of [1 0], which inverts the
// first component (common for 1-bit scans).
func decodeInverted(dec pdf.Value) bool {
	return dec.Kind() == pdf.Array && dec.Len() >= 2 && dec.Index(0).Float64() == 1 && dec.Index(1).Float64() == 0
}
