package ocr

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

// tesseractTestEnv enables the test against a real Tesseract installation
// (TESSERACT_PATH, or tesseract on PATH / in its default location).
const tesseractTestEnv = "RECEIPTIQ_TESSERACT_TEST"

// renderReceipt draws lines of text in black on white.
func renderReceipt(t *testing.T, lines []string) []byte {
	t.Helper()
	f, err := opentype.Parse(goregular.TTF)
	if err != nil {
		t.Fatal(err)
	}
	face, err := opentype.NewFace(f, &opentype.FaceOptions{Size: 40, DPI: 72})
	if err != nil {
		t.Fatal(err)
	}
	defer face.Close()
	img := image.NewGray(image.Rect(0, 0, 900, 80*len(lines)+80))
	draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src)
	d := font.Drawer{Dst: img, Src: image.NewUniform(color.Black), Face: face}
	for i, line := range lines {
		d.Dot = fixed.P(60, 90+80*i)
		d.DrawString(line)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestRealTesseract(t *testing.T) {
	if os.Getenv(tesseractTestEnv) != "1" {
		t.Skipf("set %s=1 to run against an installed Tesseract", tesseractTestEnv)
	}
	tess := NewTesseract(Config{Path: os.Getenv("TESSERACT_PATH"), Language: "eng", Timeout: time.Minute}, discard())
	if _, err := tess.Locate(); err != nil {
		t.Skipf("Tesseract not available: %v", err)
	}
	ctx := context.Background()
	v, err := tess.Version(ctx)
	if err != nil || !strings.Contains(strings.ToLower(v), "tesseract") {
		t.Fatalf("version %q: %v", v, err)
	}
	t.Logf("using %s", v)

	img := renderReceipt(t, []string{"CORNER GROCERY", "MILK 2.50", "BREAD 1.75", "TOTAL 4.25"})
	res, err := tess.Recognize(ctx, img)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("confidence %.1f, %d words:\n%s", res.Confidence, res.Words, res.Text)
	for _, want := range []string{"GROCERY", "MILK", "TOTAL", "4.25"} {
		if !strings.Contains(res.Text, want) {
			t.Errorf("recognized text lacks %q", want)
		}
	}
	if res.Confidence < 60 {
		t.Errorf("confidence %.1f is unexpectedly low for clean text", res.Confidence)
	}

	// The same receipt photographed sideways is still read.
	prepared, err := Prepare(img)
	if err != nil {
		t.Fatal(err)
	}
	sideways, _ := EncodePNG(Rotate(prepared, 90))
	res, err = tess.Recognize(ctx, sideways)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Text, "TOTAL") {
		t.Errorf("sideways receipt not recognized (rotation %d):\n%s", res.Rotation, res.Text)
	}
}
