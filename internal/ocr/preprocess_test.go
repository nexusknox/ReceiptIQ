package ocr

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
	"time"
)

// marked returns a w×h gray image that is white except for a black pixel
// at (1, 0), near the top-left corner, so transformations can be checked.
func marked(w, h int) *image.Gray {
	img := image.NewGray(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = 255
	}
	img.SetGray(1, 0, color.Gray{})
	return img
}

func blackAt(img *image.Gray) (int, int) {
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if img.GrayAt(x, y).Y == 0 {
				return x, y
			}
		}
	}
	return -1, -1
}

func TestRotateAndOrient(t *testing.T) {
	src := marked(4, 3) // marker at (1,0)
	cases := []struct {
		name         string
		got          *image.Gray
		w, h, mx, my int
	}{
		{"rotate 90", Rotate(src, 90), 3, 4, 2, 1},
		{"rotate 180", Rotate(src, 180), 4, 3, 2, 2},
		{"rotate 270", Rotate(src, 270), 3, 4, 0, 2},
		{"rotate 45 ignored", Rotate(src, 45), 4, 3, 1, 0},
		{"exif 1", orient(src, 1), 4, 3, 1, 0},
		{"exif 2 mirror", orient(src, 2), 4, 3, 2, 0},
		{"exif 3", orient(src, 3), 4, 3, 2, 2},
		{"exif 4 flip", orient(src, 4), 4, 3, 1, 2},
		{"exif 5 transpose", orient(src, 5), 3, 4, 0, 1},
		{"exif 6", orient(src, 6), 3, 4, 2, 1},
		{"exif 7 transverse", orient(src, 7), 3, 4, 2, 2},
		{"exif 8", orient(src, 8), 3, 4, 0, 2},
	}
	for _, c := range cases {
		b := c.got.Bounds()
		x, y := blackAt(c.got)
		if b.Dx() != c.w || b.Dy() != c.h || x != c.mx || y != c.my {
			t.Errorf("%s: %dx%d marker (%d,%d), want %dx%d (%d,%d)", c.name, b.Dx(), b.Dy(), x, y, c.w, c.h, c.mx, c.my)
		}
	}
}

func TestToGrayFlattensTransparencyOntoWhite(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 2, 1))
	img.SetNRGBA(0, 0, color.NRGBA{0, 0, 0, 255}) // opaque black text
	// (1,0) stays fully transparent
	g := toGray(img)
	if g.GrayAt(0, 0).Y != 0 || g.GrayAt(1, 0).Y != 255 {
		t.Errorf("pixels %v %v", g.GrayAt(0, 0), g.GrayAt(1, 0))
	}
}

func TestToGrayUsesLumaOfSubImages(t *testing.T) {
	ycc := image.NewYCbCr(image.Rect(0, 0, 4, 4), image.YCbCrSubsampleRatio420)
	for i := range ycc.Y {
		ycc.Y[i] = byte(i)
	}
	sub := ycc.SubImage(image.Rect(1, 1, 3, 3)).(*image.YCbCr)
	g := toGray(sub)
	if g.Bounds().Dx() != 2 || g.GrayAt(0, 0).Y != 5 || g.GrayAt(1, 1).Y != 10 {
		t.Errorf("gray %v %v %v", g.Bounds(), g.GrayAt(0, 0), g.GrayAt(1, 1))
	}
}

func TestRescale(t *testing.T) {
	small := rescale(image.NewGray(image.Rect(0, 0, 400, 200)))
	if b := small.Bounds(); b.Dx() != 1200 || b.Dy() != 600 { // capped at 3x
		t.Errorf("small: %v", b)
	}
	mid := rescale(image.NewGray(image.Rect(0, 0, 800, 1000)))
	if b := mid.Bounds(); b.Dy() != 1600 || b.Dx() != 1280 {
		t.Errorf("mid: %v", b)
	}
	ok := image.NewGray(image.Rect(0, 0, 2000, 3000))
	if rescale(ok) != ok {
		t.Error("an image of a good size must be left alone")
	}
	huge := rescale(image.NewGray(image.Rect(0, 0, 6000, 6000)))
	if b := huge.Bounds(); int64(b.Dx())*int64(b.Dy()) > maxOCRPixels || b.Dx() < 4800 {
		t.Errorf("huge: %v", b)
	}
}

// withEXIF inserts an APP1 Exif segment with the given orientation into a
// JPEG, using the given byte order.
func withEXIF(jpg []byte, orientation uint16, bigEndian bool) []byte {
	var bo binary.AppendByteOrder = binary.LittleEndian
	tiff := []byte("II")
	if bigEndian {
		bo, tiff = binary.BigEndian, []byte("MM")
	}
	tiff = bo.AppendUint16(tiff, 42)
	tiff = bo.AppendUint32(tiff, 8)
	tiff = bo.AppendUint16(tiff, 2) // two entries
	// An unrelated tag first (ImageWidth, LONG).
	tiff = bo.AppendUint16(tiff, 0x0100)
	tiff = bo.AppendUint16(tiff, 4)
	tiff = bo.AppendUint32(tiff, 1)
	tiff = bo.AppendUint32(tiff, 640)
	tiff = bo.AppendUint16(tiff, 0x0112)
	tiff = bo.AppendUint16(tiff, 3)
	tiff = bo.AppendUint32(tiff, 1)
	tiff = bo.AppendUint16(tiff, orientation)
	tiff = bo.AppendUint16(tiff, 0)
	tiff = bo.AppendUint32(tiff, 0) // next IFD

	payload := append([]byte("Exif\x00\x00"), tiff...)
	seg := []byte{0xFF, 0xE1}
	seg = binary.BigEndian.AppendUint16(seg, uint16(len(payload)+2))
	seg = append(seg, payload...)
	out := append([]byte{}, jpg[:2]...)
	out = append(out, seg...)
	return append(out, jpg[2:]...)
}

func encodeJPEG(img image.Image) []byte {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 95}); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

func TestJPEGOrientation(t *testing.T) {
	plain := encodeJPEG(image.NewGray(image.Rect(0, 0, 8, 8)))
	if o := jpegOrientation(plain); o != 1 {
		t.Errorf("no exif: %d", o)
	}
	for _, big := range []bool{false, true} {
		if o := jpegOrientation(withEXIF(plain, 6, big)); o != 6 {
			t.Errorf("bigEndian=%v: %d", big, o)
		}
	}
	if o := jpegOrientation(withEXIF(plain, 9, false)); o != 1 {
		t.Errorf("invalid value: %d", o)
	}
	// Truncated and corrupt metadata never panics.
	full := withEXIF(plain, 6, false)
	for n := 0; n < 60; n++ {
		jpegOrientation(full[:n])
	}
	if o := jpegOrientation([]byte("not a jpeg")); o != 1 {
		t.Errorf("garbage: %d", o)
	}
}

func TestPrepareAppliesEXIFOrientation(t *testing.T) {
	// A 2000x1000 landscape JPEG tagged "rotate 90° clockwise" must come out
	// as portrait.
	img := image.NewGray(image.Rect(0, 0, 2000, 1000))
	got, err := Prepare(withEXIF(encodeJPEG(img), 6, false))
	if err != nil {
		t.Fatal(err)
	}
	if b := got.Bounds(); b.Dx() != 1000 || b.Dy() != 2000 {
		t.Errorf("bounds %v", b)
	}
}

// tinyWebP is a 1x1 lossless WebP image.
const tinyWebP = "UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA=="

func TestPrepareFormats(t *testing.T) {
	var pngBuf bytes.Buffer
	png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 100, 50)))
	webp, _ := base64.StdEncoding.DecodeString(tinyWebP)
	for name, data := range map[string][]byte{"png": pngBuf.Bytes(), "webp": webp,
		"jpeg": encodeJPEG(image.NewGray(image.Rect(0, 0, 30, 30)))} {
		img, err := Prepare(data)
		if err != nil || img.Bounds().Dx() == 0 {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := Prepare([]byte("%PDF-1.4")); !errors.Is(err, ErrImage) {
		t.Errorf("not an image: %v", err)
	}
	// A header claiming a gigantic image is refused before decoding.
	var huge bytes.Buffer
	png.Encode(&huge, image.NewGray(image.Rect(0, 0, 1, 1)))
	b := huge.Bytes()
	binary.BigEndian.PutUint32(b[16:], 100000)
	binary.BigEndian.PutUint32(b[20:], 100000)
	if _, err := Prepare(b); !errors.Is(err, ErrImage) {
		t.Errorf("huge: %v", err)
	}
}

func TestRecognizeTriesRotationsForWeakResults(t *testing.T) {
	// The fake returns good text only for landscape images; a portrait
	// image must be retried rotated.
	tess, _ := fake(t, "orient", 20*time.Second)
	var buf bytes.Buffer
	png.Encode(&buf, image.NewGray(image.Rect(0, 0, 300, 600)))
	res, err := tess.Recognize(context.Background(), buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if res.Rotation != 90 || res.Words != 4 {
		t.Errorf("result %+v", res)
	}

	// An upright image is read once, without rotation.
	buf.Reset()
	png.Encode(&buf, image.NewGray(image.Rect(0, 0, 600, 300)))
	res, err = tess.Recognize(context.Background(), buf.Bytes())
	if err != nil || res.Rotation != 0 || res.Words != 4 {
		t.Errorf("upright: %+v %v", res, err)
	}
}

func TestRecognizeEmptyImageKeepsBestResult(t *testing.T) {
	tess, _ := fake(t, "empty", 20*time.Second)
	res, err := tess.Recognize(context.Background(), pngBytes(50, 50))
	if err != nil || res.Words != 0 || res.Text != "" {
		t.Errorf("%+v %v", res, err)
	}
}

func TestRecognizeChecksInstallationBeforeDecoding(t *testing.T) {
	tess := NewTesseract(Config{Path: t.TempDir() + "/missing/tesseract"}, discard())
	if _, err := tess.Recognize(context.Background(), []byte("garbage")); !errors.Is(err, ErrNotInstalled) {
		t.Errorf("err = %v", err)
	}
}
