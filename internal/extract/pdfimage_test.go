package extract

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"strings"
	"sync"
	"testing"

	"github.com/nexusknox/receiptiq/internal/models"
	"github.com/nexusknox/receiptiq/internal/ocr"
)

// fakeOCR records the images it is asked to read and answers with fn.
type fakeOCR struct {
	mu    sync.Mutex
	calls [][]byte
	fn    func(img []byte) (*ocr.Result, error)
}

func (f *fakeOCR) Recognize(_ context.Context, img []byte) (*ocr.Result, error) {
	f.mu.Lock()
	f.calls = append(f.calls, img)
	f.mu.Unlock()
	if f.fn != nil {
		return f.fn(img)
	}
	return &ocr.Result{Text: "SCANNED SHOP\nTOTAL 9.99", Confidence: 80, Words: 4}, nil
}

// grayPattern returns a w×h image with distinct pixel values.
func grayPattern(w, h int) *image.Gray {
	img := image.NewGray(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = byte(i*7 + i/w)
	}
	return img
}

func jpegBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, grayPattern(w, h), nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// pngPredicted encodes rows with PNG filters, cycling through all five
// filter types, as PDF writers do with /Predictor 15.
func pngPredicted(pix []byte, rowBytes, bpp int) []byte {
	rows := len(pix) / rowBytes
	var out []byte
	prev := make([]byte, rowBytes)
	for y := 0; y < rows; y++ {
		cur := pix[y*rowBytes : (y+1)*rowBytes]
		ft := byte(y % 5)
		out = append(out, ft)
		for i := range cur {
			var a, b, c byte
			if i >= bpp {
				a, c = cur[i-bpp], prev[i-bpp]
			}
			b = prev[i]
			var p byte
			switch ft {
			case 1:
				p = a
			case 2:
				p = b
			case 3:
				p = byte((int(a) + int(b)) / 2)
			case 4:
				p = paeth(a, b, c)
			}
			out = append(out, cur[i]-p)
		}
		prev = cur
	}
	return out
}

func decodePNG(t *testing.T, data []byte) *image.Gray {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("OCR input is not a PNG: %v", err)
	}
	g, ok := img.(*image.Gray)
	if !ok {
		t.Fatalf("OCR input is %T, want gray", img)
	}
	return g
}

func scannedPage(imgs ...testImage) testPage {
	return testPage{content: "q 612 0 0 792 0 0 cm /Im1 Do Q", images: imgs}
}

func TestScannedPDFJPEGIsOCRd(t *testing.T) {
	jpg := jpegBytes(t, 300, 400)
	data := buildPDF(t, []testPage{scannedPage(testImage{w: 300, h: 400, filter: "DCTDecode",
		colorSpace: "/DeviceGray", bpc: 8, data: jpg})})
	eng := &fakeOCR{}
	res, err := New(eng, Limits{}).Extract(context.Background(), "pdf", data)
	if err != nil {
		t.Fatal(err)
	}
	if len(eng.calls) != 1 || !bytes.Equal(eng.calls[0], jpg) {
		t.Fatalf("OCR should receive the embedded JPEG unchanged (%d calls)", len(eng.calls))
	}
	p := res.Pages[0]
	if p.Method != models.MethodOCR || p.Text != "SCANNED SHOP\nTOTAL 9.99" || p.Confidence == nil ||
		*p.Confidence != 80 || p.Words != 4 {
		t.Errorf("page %+v", p)
	}
}

func TestScannedPDFFlateImagesAreDecoded(t *testing.T) {
	const w, h = 240, 210
	gray := grayPattern(w, h)

	rgb := make([]byte, 0, w*h*3)
	for _, v := range gray.Pix {
		rgb = append(rgb, v, v, v)
	}
	bits := make([]byte, (w+7)/8*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if (x+y)%3 == 0 {
				bits[y*((w+7)/8)+x/8] |= 0x80 >> (x % 8)
			}
		}
	}
	cases := map[string]struct {
		img   testImage
		check func(t *testing.T, g *image.Gray)
	}{
		"gray predictor 15": {
			testImage{w: w, h: h, filter: "FlateDecode", colorSpace: "/DeviceGray", bpc: 8,
				extra: "/DecodeParms << /Predictor 15 /Colors 1 /Columns 240 >>",
				data:  zlibBytes(pngPredicted(gray.Pix, w, 1))},
			func(t *testing.T, g *image.Gray) {
				if !bytes.Equal(g.Pix, gray.Pix) {
					t.Error("pixels differ after unpredicting")
				}
			},
		},
		"rgb icc predictor 15": {
			testImage{w: w, h: h, filter: "FlateDecode", colorSpace: "[/ICCBased << /N 3 /Length 0 >>]", bpc: 8,
				extra: "/DecodeParms << /Predictor 15 /Colors 3 /Columns 240 >>",
				data:  zlibBytes(pngPredicted(rgb, w*3, 3))},
			func(t *testing.T, g *image.Gray) {
				for i, v := range gray.Pix {
					if d := int(g.Pix[i]) - int(v); d < -1 || d > 1 {
						t.Fatalf("pixel %d = %d, want %d", i, g.Pix[i], v)
					}
				}
			},
		},
		"uncompressed gray": {
			testImage{w: w, h: h, colorSpace: "/DeviceGray", bpc: 8, data: gray.Pix},
			func(t *testing.T, g *image.Gray) {
				if !bytes.Equal(g.Pix, gray.Pix) {
					t.Error("pixels differ")
				}
			},
		},
		"1-bit inverted": {
			testImage{w: w, h: h, filter: "FlateDecode", colorSpace: "/DeviceGray", bpc: 1,
				extra: "/Decode [1 0]", data: zlibBytes(bits)},
			func(t *testing.T, g *image.Gray) {
				if g.GrayAt(0, 0).Y != 0 || g.GrayAt(1, 0).Y != 255 || g.GrayAt(2, 1).Y != 0 {
					t.Errorf("pixels %v %v %v", g.GrayAt(0, 0), g.GrayAt(1, 0), g.GrayAt(2, 1))
				}
			},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			eng := &fakeOCR{}
			res, err := New(eng, Limits{}).Extract(context.Background(), "pdf", buildPDF(t, []testPage{scannedPage(c.img)}))
			if err != nil {
				t.Fatal(err)
			}
			if len(eng.calls) != 1 || res.Pages[0].Method != models.MethodOCR {
				t.Fatalf("calls=%d result=%+v", len(eng.calls), res)
			}
			g := decodePNG(t, eng.calls[0])
			if g.Bounds().Dx() != w || g.Bounds().Dy() != h {
				t.Fatalf("size %v", g.Bounds())
			}
			c.check(t, g)
		})
	}
}

func TestMixedPDF(t *testing.T) {
	jpg := jpegBytes(t, 300, 300)
	pages := []testPage{
		textPage("SUPERMARKET INVOICE 2024-05-01", "Bread 1.20"),
		scannedPage(testImage{w: 300, h: 300, filter: "DCTDecode", colorSpace: "/DeviceRGB", bpc: 8, data: jpg}),
	}
	data := buildPDF(t, pages)

	res, err := New(&fakeOCR{}, Limits{}).Extract(context.Background(), "pdf", data)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Pages) != 2 || res.Pages[0].Method != models.MethodPDFText || res.Pages[1].Method != models.MethodOCR ||
		res.Pages[1].Number != 2 {
		t.Fatalf("pages %+v", res.Pages)
	}

	// Without Tesseract the text page is still returned, and the scanned
	// page is reported.
	missing := &fakeOCR{fn: func([]byte) (*ocr.Result, error) { return nil, ocr.ErrNotInstalled }}
	res, err = New(missing, Limits{}).Extract(context.Background(), "pdf", data)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Pages) != 1 || res.UnreadablePages != 1 || !errors.Is(res.OCRError, ocr.ErrNotInstalled) {
		t.Fatalf("result %+v", res)
	}
}

func TestScannedPDFWithoutTesseract(t *testing.T) {
	jpg := jpegBytes(t, 300, 300)
	img := testImage{w: 300, h: 300, filter: "DCTDecode", colorSpace: "/DeviceGray", bpc: 8, data: jpg}
	data := buildPDF(t, []testPage{scannedPage(img), scannedPage(img), scannedPage(img)})

	missing := &fakeOCR{fn: func([]byte) (*ocr.Result, error) { return nil, ocr.ErrNotInstalled }}
	if _, err := New(missing, Limits{}).Extract(context.Background(), "pdf", data); !errors.Is(err, ocr.ErrNotInstalled) {
		t.Errorf("err = %v", err)
	}
	if len(missing.calls) != 1 {
		t.Errorf("OCR attempted %d times; it should stop after learning Tesseract is missing", len(missing.calls))
	}
	if _, err := New(nil, Limits{}).Extract(context.Background(), "pdf", data); !errors.Is(err, ocr.ErrNotInstalled) {
		t.Errorf("nil engine: %v", err)
	}
}

func TestScannedPDFLimitsAndSkips(t *testing.T) {
	jpg := jpegBytes(t, 300, 300)
	big := testImage{w: 300, h: 300, filter: "DCTDecode", colorSpace: "/DeviceGray", bpc: 8, data: jpg}

	t.Run("max OCR pages", func(t *testing.T) {
		eng := &fakeOCR{}
		data := buildPDF(t, []testPage{scannedPage(big), scannedPage(big), scannedPage(big)})
		res, err := New(eng, Limits{MaxOCRPages: 2}).Extract(context.Background(), "pdf", data)
		if err != nil {
			t.Fatal(err)
		}
		if len(eng.calls) != 2 || len(res.Pages) != 2 || !res.Truncated || res.UnreadablePages != 1 {
			t.Errorf("calls=%d %+v", len(eng.calls), res)
		}
	})
	t.Run("small images ignored", func(t *testing.T) {
		eng := &fakeOCR{}
		logo := testImage{w: 60, h: 40, filter: "DCTDecode", colorSpace: "/DeviceGray", bpc: 8, data: jpegBytes(t, 60, 40)}
		_, err := New(eng, Limits{}).Extract(context.Background(), "pdf", buildPDF(t, []testPage{scannedPage(logo)}))
		if !errors.Is(err, ErrNoText) || len(eng.calls) != 0 {
			t.Errorf("err=%v calls=%d", err, len(eng.calls))
		}
	})
	t.Run("unsupported encoding", func(t *testing.T) {
		eng := &fakeOCR{}
		fax := testImage{w: 1700, h: 2200, filter: "CCITTFaxDecode", colorSpace: "/DeviceGray", bpc: 1, data: []byte("xx")}
		res, err := New(eng, Limits{}).Extract(context.Background(), "pdf",
			buildPDF(t, []testPage{textPage("Scanned by OfficeScan 3000 printer header"), scannedPage(fax)}))
		if err != nil || len(eng.calls) != 0 || res.UnreadablePages != 1 || res.OCRError != nil {
			t.Errorf("err=%v calls=%d %+v", err, len(eng.calls), res)
		}
	})
	t.Run("image in form xobject", func(t *testing.T) {
		eng := &fakeOCR{}
		nested := big
		nested.inForm = true
		res, err := New(eng, Limits{}).Extract(context.Background(), "pdf", buildPDF(t, []testPage{scannedPage(nested)}))
		if err != nil || len(eng.calls) != 1 || res.Pages[0].Method != models.MethodOCR {
			t.Errorf("err=%v calls=%d", err, len(eng.calls))
		}
	})
	t.Run("oversized image", func(t *testing.T) {
		eng := &fakeOCR{}
		huge := testImage{w: 20000, h: 20000, filter: "FlateDecode", colorSpace: "/DeviceGray", bpc: 8,
			data: zlibBytes(make([]byte, 1000))}
		_, err := New(eng, Limits{}).Extract(context.Background(), "pdf", buildPDF(t, []testPage{scannedPage(huge)}))
		if !errors.Is(err, ErrTooLarge) || len(eng.calls) != 0 {
			t.Errorf("err=%v calls=%d", err, len(eng.calls))
		}
	})
	t.Run("truncated pixel data", func(t *testing.T) {
		eng := &fakeOCR{}
		short := testImage{w: 300, h: 300, filter: "FlateDecode", colorSpace: "/DeviceGray", bpc: 8,
			data: zlibBytes(make([]byte, 1000))}
		_, err := New(eng, Limits{}).Extract(context.Background(), "pdf", buildPDF(t, []testPage{scannedPage(short)}))
		if !errors.Is(err, ErrMalformed) || len(eng.calls) != 0 {
			t.Errorf("err=%v calls=%d", err, len(eng.calls))
		}
	})
	t.Run("OCR failure on one page", func(t *testing.T) {
		n := 0
		eng := &fakeOCR{fn: func([]byte) (*ocr.Result, error) {
			n++
			if n == 1 {
				return nil, ocr.ErrFailed
			}
			return &ocr.Result{Text: "page two text", Confidence: 70, Words: 3}, nil
		}}
		res, err := New(eng, Limits{}).Extract(context.Background(), "pdf", buildPDF(t, []testPage{scannedPage(big), scannedPage(big)}))
		if err != nil || len(res.Pages) != 1 || res.Pages[0].Number != 2 || res.UnreadablePages != 1 ||
			!errors.Is(res.OCRError, ocr.ErrFailed) {
			t.Errorf("err=%v %+v", err, res)
		}
	})
}

func TestUnpredictPNGRejectsBadFilter(t *testing.T) {
	if _, err := unpredictPNG([]byte{9, 1, 2}, 2, 1, 1); !errors.Is(err, ErrMalformed) {
		t.Errorf("err = %v", err)
	}
	if _, err := unpredictPNG([]byte{0, 1}, 2, 1, 1); !errors.Is(err, ErrMalformed) {
		t.Errorf("short: %v", err)
	}
}

func TestImageReceipts(t *testing.T) {
	ctx := context.Background()
	eng := &fakeOCR{fn: func([]byte) (*ocr.Result, error) {
		return &ocr.Result{Text: "  KIOSK  \r\n\r\n\r\nTOTAL\t5.00 ", Confidence: 91.5, Words: 3}, nil
	}}
	res, err := New(eng, Limits{}).Extract(ctx, "png", []byte("png bytes"))
	if err != nil {
		t.Fatal(err)
	}
	if res.PageCount != 1 || len(res.Pages) != 1 || res.Pages[0].Text != "KIOSK\n\nTOTAL 5.00" ||
		*res.Pages[0].Confidence != 91.5 || res.Pages[0].Method != models.MethodOCR {
		t.Errorf("result %+v", res.Pages)
	}
	if string(eng.calls[0]) != "png bytes" {
		t.Error("image bytes not passed to OCR")
	}

	empty := &fakeOCR{fn: func([]byte) (*ocr.Result, error) { return &ocr.Result{Text: " \n "}, nil }}
	if _, err := New(empty, Limits{}).Extract(ctx, "jpeg", []byte("x")); !errors.Is(err, ErrNoText) {
		t.Errorf("no text: %v", err)
	}
	failing := &fakeOCR{fn: func([]byte) (*ocr.Result, error) { return nil, ocr.ErrTimeout }}
	if _, err := New(failing, Limits{}).Extract(ctx, "webp", []byte("x")); !errors.Is(err, ocr.ErrTimeout) {
		t.Errorf("ocr error: %v", err)
	}
	if _, err := New(nil, Limits{}).Extract(ctx, "jpeg", []byte("x")); !errors.Is(err, ocr.ErrNotInstalled) {
		t.Errorf("no engine: %v", err)
	}
}

func TestMaxCharsTruncates(t *testing.T) {
	eng := &fakeOCR{fn: func([]byte) (*ocr.Result, error) {
		return &ocr.Result{Text: strings.Repeat("ab ", 100), Confidence: 90, Words: 100}, nil
	}}
	res, err := New(eng, Limits{MaxChars: 10}).Extract(context.Background(), "png", []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Pages[0].Text != "ab ab ab a" || !res.Truncated {
		t.Errorf("%q truncated=%v", res.Pages[0].Text, res.Truncated)
	}
}
