// Package filetype decides whether an uploaded file is a supported receipt
// format: a JPEG, PNG or WebP image, or a PDF document.
//
// The type is determined from the file's content (its magic bytes), never
// from the name or the Content-Type the client sent. A file name extension,
// when present, must be one of the supported ones and agree with the
// content. Images must also have a readable header with sane dimensions, so
// a truncated or oversized image is rejected before it reaches OCR.
package filetype

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image/jpeg"
	"image/png"
	"io"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Type is a supported receipt format.
type Type struct {
	// Name is stored in receipts.file_type.
	Name string
	// Label is shown to users.
	Label       string
	ContentType string
}

// Supported formats.
var (
	JPEG = Type{Name: "jpeg", Label: "JPEG image", ContentType: "image/jpeg"}
	PNG  = Type{Name: "png", Label: "PNG image", ContentType: "image/png"}
	WebP = Type{Name: "webp", Label: "WebP image", ContentType: "image/webp"}
	PDF  = Type{Name: "pdf", Label: "PDF document", ContentType: "application/pdf"}
)

var byExtension = map[string]Type{
	".jpg":  JPEG,
	".jpeg": JPEG,
	".jfif": JPEG,
	".png":  PNG,
	".webp": WebP,
	".pdf":  PDF,
}

var byName = map[string]Type{JPEG.Name: JPEG, PNG.Name: PNG, WebP.Name: WebP, PDF.Name: PDF}

// ByName returns the format stored under name in receipts.file_type.
func ByName(name string) (Type, bool) {
	t, ok := byName[name]
	return t, ok
}

// AcceptAttr is the value for the file input's accept attribute.
const AcceptAttr = ".jpg,.jpeg,.png,.webp,.pdf,image/jpeg,image/png,image/webp,application/pdf"

// Image size limits. Modern phone cameras produce up to about 50 megapixels;
// anything far beyond that is more likely a decompression bomb than a
// receipt.
const (
	MaxImageDimension = 20000
	MaxImagePixels    = 80_000_000
)

// Errors returned by Detect.
var (
	ErrEmpty           = errors.New("file is empty")
	ErrUnsupportedType = errors.New("unsupported file type")
	ErrContentMismatch = errors.New("file content does not match its extension")
	ErrCorrupt         = errors.New("file is damaged or incomplete")
	ErrImageTooLarge   = errors.New("image dimensions are too large")
)

const sniffLen = 1024

var (
	jpegMagic = []byte{0xFF, 0xD8, 0xFF}
	pngMagic  = []byte("\x89PNG\r\n\x1a\n")
	pdfMagic  = []byte("%PDF-")
)

// Detect checks a file of the given size and returns its format.
func Detect(filename string, r io.ReaderAt, size int64) (Type, error) {
	ext := strings.ToLower(path.Ext(baseName(filename)))
	extType, extKnown := byExtension[ext]
	if ext != "" && !extKnown {
		return Type{}, ErrUnsupportedType
	}
	if size <= 0 {
		return Type{}, ErrEmpty
	}

	head := make([]byte, min(size, sniffLen))
	if _, err := r.ReadAt(head, 0); err != nil && !errors.Is(err, io.EOF) {
		return Type{}, err
	}
	t, ok := sniff(head)
	switch {
	case !ok && extKnown:
		return Type{}, ErrContentMismatch
	case !ok:
		return Type{}, ErrUnsupportedType
	case extKnown && t != extType:
		return Type{}, ErrContentMismatch
	}

	if t != PDF {
		if err := checkImage(t, r, size); err != nil {
			return Type{}, err
		}
	}
	return t, nil
}

// sniff identifies the format from the first bytes of the file.
func sniff(head []byte) (Type, bool) {
	switch {
	case bytes.HasPrefix(head, jpegMagic):
		return JPEG, true
	case bytes.HasPrefix(head, pngMagic):
		return PNG, true
	case len(head) >= 12 && string(head[0:4]) == "RIFF" && string(head[8:12]) == "WEBP":
		return WebP, true
	// The PDF specification lets readers tolerate a little junk before the
	// header, so the first 1 KiB is searched.
	case bytes.Contains(head, pdfMagic):
		return PDF, true
	}
	return Type{}, false
}

// checkImage reads the image header and validates its dimensions. Pixel
// data is not decoded.
func checkImage(t Type, r io.ReaderAt, size int64) error {
	sr := io.NewSectionReader(r, 0, size)
	var w, h int
	switch t {
	case JPEG:
		cfg, err := jpeg.DecodeConfig(sr)
		if err != nil {
			return errors.Join(ErrCorrupt, err)
		}
		w, h = cfg.Width, cfg.Height
	case PNG:
		cfg, err := png.DecodeConfig(sr)
		if err != nil {
			return errors.Join(ErrCorrupt, err)
		}
		w, h = cfg.Width, cfg.Height
	case WebP:
		var err error
		if w, h, err = webpSize(sr); err != nil {
			return errors.Join(ErrCorrupt, err)
		}
	}
	if w <= 0 || h <= 0 {
		return ErrCorrupt
	}
	if w > MaxImageDimension || h > MaxImageDimension || int64(w)*int64(h) > MaxImagePixels {
		return ErrImageTooLarge
	}
	return nil
}

// webpSize reads the canvas size from the first chunk of a WebP file. See
// https://developers.google.com/speed/webp/docs/riff_container.
func webpSize(r io.Reader) (int, int, error) {
	var hdr [30]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, 0, errors.New("webp: header too short")
	}
	chunk, data := string(hdr[12:16]), hdr[20:]
	le16 := func(b []byte) int { return int(binary.LittleEndian.Uint16(b)) }
	le24 := func(b []byte) int { return int(b[0]) | int(b[1])<<8 | int(b[2])<<16 }
	switch chunk {
	case "VP8 ": // lossy: frame tag (3 bytes), start code, 14-bit sizes
		if data[3] != 0x9d || data[4] != 0x01 || data[5] != 0x2a {
			return 0, 0, errors.New("webp: bad VP8 start code")
		}
		return le16(data[6:8]) & 0x3fff, le16(data[8:10]) & 0x3fff, nil
	case "VP8L": // lossless: signature byte, then 14-bit sizes minus one
		if data[0] != 0x2f {
			return 0, 0, errors.New("webp: bad VP8L signature")
		}
		bits := binary.LittleEndian.Uint32(data[1:5])
		return int(bits&0x3fff) + 1, int(bits>>14&0x3fff) + 1, nil
	case "VP8X": // extended: flags (4 bytes), 24-bit sizes minus one
		return le24(data[4:7]) + 1, le24(data[7:10]) + 1, nil
	}
	return 0, 0, errors.New("webp: unknown chunk " + strings.ToValidUTF8(chunk, "?"))
}

// baseName strips any directory part, whichever separator the client used.
func baseName(name string) string {
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	return name
}

// maxFilenameBytes matches the receipts.original_filename limit and common
// filesystem limits.
const maxFilenameBytes = 255

// CleanFilename turns a client-supplied file name into safe display
// metadata: directory parts, control, formatting and invalid characters are
// removed and the result is limited to 255 bytes, keeping the extension. It
// never returns an empty string. The result is never used as a path.
func CleanFilename(name string) string {
	name = strings.ToValidUTF8(baseName(name), "")
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == utf8.RuneError || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, name)
	name = strings.Trim(name, " .")
	if name == "" {
		return "receipt"
	}
	if len(name) > maxFilenameBytes {
		ext := path.Ext(name)
		if len(ext) > 16 {
			ext = ""
		}
		stem := name[:maxFilenameBytes-len(ext)]
		for !utf8.ValidString(stem) {
			stem = stem[:len(stem)-1]
		}
		name = stem + ext
	}
	return name
}
