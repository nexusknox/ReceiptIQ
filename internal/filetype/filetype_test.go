package filetype_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nexusknox/receiptiq/internal/filetype"
)

func pngBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.White)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func jpegBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewGray(image.Rect(0, 0, w, h)), nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// pngHeader returns a PNG signature and IHDR chunk claiming the given size,
// without pixel data (enough for DecodeConfig).
func pngHeader(w, h uint32) []byte {
	var b bytes.Buffer
	b.WriteString("\x89PNG\r\n\x1a\n")
	binary.Write(&b, binary.BigEndian, uint32(13))
	chunk := []byte("IHDR")
	chunk = binary.BigEndian.AppendUint32(chunk, w)
	chunk = binary.BigEndian.AppendUint32(chunk, h)
	chunk = append(chunk, 8, 0, 0, 0, 0)
	b.Write(chunk)
	binary.Write(&b, binary.BigEndian, crc32.ChecksumIEEE(chunk))
	return b.Bytes()
}

// webp builds a RIFF/WEBP container whose first chunk is chunk/payload.
func webp(chunk string, payload []byte) []byte {
	var b bytes.Buffer
	b.WriteString("RIFF")
	binary.Write(&b, binary.LittleEndian, uint32(4+8+len(payload)))
	b.WriteString("WEBP")
	b.WriteString(chunk)
	binary.Write(&b, binary.LittleEndian, uint32(len(payload)))
	b.Write(payload)
	for b.Len() < 40 {
		b.WriteByte(0)
	}
	return b.Bytes()
}

func webpLossy(w, h int) []byte {
	p := []byte{0x30, 0x01, 0x00, 0x9d, 0x01, 0x2a, 0, 0, 0, 0}
	binary.LittleEndian.PutUint16(p[6:], uint16(w))
	binary.LittleEndian.PutUint16(p[8:], uint16(h))
	return webp("VP8 ", p)
}

func webpLossless(w, h int) []byte {
	p := make([]byte, 5)
	p[0] = 0x2f
	binary.LittleEndian.PutUint32(p[1:], uint32(w-1)|uint32(h-1)<<14)
	return webp("VP8L", p)
}

func webpExtended(w, h int) []byte {
	p := make([]byte, 10)
	put24 := func(b []byte, v int) { b[0], b[1], b[2] = byte(v), byte(v>>8), byte(v>>16) }
	put24(p[4:], w-1)
	put24(p[7:], h-1)
	return webp("VP8X", p)
}

func detect(name string, content []byte) (filetype.Type, error) {
	return filetype.Detect(name, bytes.NewReader(content), int64(len(content)))
}

func TestDetectAccepts(t *testing.T) {
	pdf := []byte("%PDF-1.7\n%âãÏÓ\n1 0 obj\n")
	cases := []struct {
		name    string
		content []byte
		want    filetype.Type
	}{
		{"shop.jpg", jpegBytes(t, 40, 60), filetype.JPEG},
		{"SHOP.JPEG", jpegBytes(t, 1, 1), filetype.JPEG},
		{"whatsapp.jfif", jpegBytes(t, 8, 8), filetype.JPEG},
		{"scan.png", pngBytes(t, 30, 90), filetype.PNG},
		{"lossy.webp", webpLossy(800, 1200), filetype.WebP},
		{"lossless.webp", webpLossless(3, 5), filetype.WebP},
		{"extended.webp", webpExtended(4000, 3000), filetype.WebP},
		{"invoice.pdf", pdf, filetype.PDF},
		{"junk-prefix.pdf", append(bytes.Repeat([]byte{' '}, 100), "%PDF-1.4"...), filetype.PDF},
		{`C:\Users\me\Pictures\receipt.png`, pngBytes(t, 2, 2), filetype.PNG},
		// Without an extension the content alone decides.
		{"image", jpegBytes(t, 2, 2), filetype.JPEG},
		{"", pdf, filetype.PDF},
		// At the limit.
		{"big.png", pngHeader(filetype.MaxImageDimension, 4000), filetype.PNG},
	}
	for _, c := range cases {
		got, err := detect(c.name, c.content)
		if err != nil || got != c.want {
			t.Errorf("%s: got %q, %v; want %q", c.name, got.Name, err, c.want.Name)
		}
	}
}

func TestDetectRejects(t *testing.T) {
	jpg := jpegBytes(t, 4, 4)
	cases := []struct {
		name    string
		content []byte
		want    error
	}{
		{"virus.exe", []byte("MZ\x90\x00"), filetype.ErrUnsupportedType},
		{"page.html", []byte("<html>"), filetype.ErrUnsupportedType},
		{"logo.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`), filetype.ErrUnsupportedType},
		{"photo.heic", []byte("\x00\x00\x00\x18ftypheic"), filetype.ErrUnsupportedType},
		{"anim.gif", []byte("GIF89a"), filetype.ErrUnsupportedType},
		{"receipt.jpg.exe", jpg, filetype.ErrUnsupportedType},
		{"noext", []byte("hello world"), filetype.ErrUnsupportedType},
		{"empty.jpg", nil, filetype.ErrEmpty},
		{"fake.pdf", []byte("<html><script>alert(1)</script>"), filetype.ErrContentMismatch},
		{"fake.jpg", []byte("<html><script>alert(1)</script>"), filetype.ErrContentMismatch},
		{"late-header.pdf", append(bytes.Repeat([]byte{' '}, 2000), "%PDF-1.4"...), filetype.ErrContentMismatch},
		{"png-named.jpg", pngBytes(t, 2, 2), filetype.ErrContentMismatch},
		{"jpeg-named.pdf", jpg, filetype.ErrContentMismatch},
		{"truncated.jpg", jpg[:3], filetype.ErrCorrupt},
		{"truncated.png", pngBytes(t, 2, 2)[:12], filetype.ErrCorrupt},
		{"truncated.webp", []byte("RIFF\x10\x00\x00\x00WEBPVP8 "), filetype.ErrCorrupt},
		{"badchunk.webp", webp("ABCD", []byte("0123456789")), filetype.ErrCorrupt},
		{"badstart.webp", webp("VP8 ", []byte{0, 0, 0, 1, 2, 3, 4, 0, 4, 0}), filetype.ErrCorrupt},
		{"zero.webp", webpLossy(0, 10), filetype.ErrCorrupt},
		{"bomb.png", pngHeader(30000, 30000), filetype.ErrImageTooLarge},
		{"wide.png", pngHeader(filetype.MaxImageDimension+1, 10), filetype.ErrImageTooLarge},
		{"bomb.webp", webpExtended(15000, 15000), filetype.ErrImageTooLarge},
	}
	for _, c := range cases {
		_, err := detect(c.name, c.content)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, err, c.want)
		}
	}
}

func TestByName(t *testing.T) {
	for _, ft := range []filetype.Type{filetype.JPEG, filetype.PNG, filetype.WebP, filetype.PDF} {
		if got, ok := filetype.ByName(ft.Name); !ok || got != ft {
			t.Errorf("ByName(%q) = %v, %v", ft.Name, got, ok)
		}
	}
	if _, ok := filetype.ByName("gif"); ok {
		t.Error("gif should be unknown")
	}
}

func TestCleanFilename(t *testing.T) {
	long := strings.Repeat("\u00e9", 200) + ".jpg" // 404 bytes
	cases := map[string]string{
		"receipt.jpg":                      "receipt.jpg",
		"../../etc/passwd":                 "passwd",
		`C:\Users\me\Shop 12 March.png`:    "Shop 12 March.png",
		"bad\x00name\r\n.pdf":              "badname.pdf",
		"  .hidden.png ":                   "hidden.png",
		"\u202Egpj.exe":                    "gpj.exe", // right-to-left override removed
		"":                                 "receipt",
		"..":                               "receipt",
		"/":                                "receipt",
		"caf\xe9.jpg":                      "caf.jpg",
		`<script>alert(1)</script>.png`:    "script>.png",
		`a/<img src=x onerror=alert(1)>.j`: "<img src=x onerror=alert(1)>.j",
	}
	for in, want := range cases {
		if got := filetype.CleanFilename(in); got != want {
			t.Errorf("CleanFilename(%q) = %q, want %q", in, got, want)
		}
	}
	got := filetype.CleanFilename(long)
	if len(got) > 255 || !strings.HasSuffix(got, ".jpg") || !utf8.ValidString(got) {
		t.Errorf("long name: %d bytes, %q", len(got), got[len(got)-8:])
	}
}
