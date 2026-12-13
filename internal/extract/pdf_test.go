package extract

import (
	"bytes"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nexusknox/receiptiq/internal/models"
)

// testImage is an image XObject in a test PDF.
type testImage struct {
	w, h       int
	filter     string // "", "DCTDecode", "FlateDecode", "CCITTFaxDecode"...
	colorSpace string // e.g. "/DeviceGray"; empty omits the key
	bpc        int
	extra      string // more dictionary entries
	data       []byte // stream bytes, already encoded
	inForm     bool   // wrap the image in a form XObject
}

// testPage is one page of a test PDF.
type testPage struct {
	content    string
	compressed bool
	images     []testImage
}

// pdfBuilder writes minimal valid PDFs with correct cross-reference tables.
type pdfBuilder struct {
	objs []string
}

func (b *pdfBuilder) add(obj string) int {
	b.objs = append(b.objs, obj)
	return len(b.objs)
}

func (b *pdfBuilder) set(n int, obj string) { b.objs[n-1] = obj }

func stream(dict string, body []byte) string {
	return fmt.Sprintf("<< %s /Length %d >>\nstream\n%s\nendstream", dict, len(body), body)
}

func zlibBytes(b []byte) []byte {
	var z bytes.Buffer
	zw, _ := zlib.NewWriterLevel(&z, zlib.BestCompression)
	zw.Write(b)
	zw.Close()
	return z.Bytes()
}

// buildPDF writes a PDF with one Courier font (with widths) and the pages.
func buildPDF(t *testing.T, pages []testPage) []byte {
	t.Helper()
	b := &pdfBuilder{}
	catalog := b.add("")
	pagesObj := b.add("")
	font := b.add("<< /Type /Font /Subtype /Type1 /BaseFont /Courier /FirstChar 32 /LastChar 126 /Widths [" +
		strings.TrimSpace(strings.Repeat("600 ", 95)) + "] >>")
	b.set(catalog, fmt.Sprintf("<< /Type /Catalog /Pages %d 0 R >>", pagesObj))

	var kids []string
	for _, p := range pages {
		var xobjs []string
		for i, img := range p.images {
			dict := fmt.Sprintf("/Type /XObject /Subtype /Image /Width %d /Height %d", img.w, img.h)
			if img.colorSpace != "" {
				dict += " /ColorSpace " + img.colorSpace
			}
			if img.bpc != 0 {
				dict += fmt.Sprintf(" /BitsPerComponent %d", img.bpc)
			}
			if img.filter != "" {
				dict += " /Filter /" + img.filter
			}
			dict += " " + img.extra
			ref := b.add(stream(dict, img.data))
			if img.inForm {
				ref = b.add(stream(fmt.Sprintf("/Type /XObject /Subtype /Form /BBox [0 0 612 792] "+
					"/Resources << /XObject << /Im0 %d 0 R >> >>", ref), []byte("q 612 0 0 792 0 0 cm /Im0 Do Q")))
			}
			xobjs = append(xobjs, fmt.Sprintf("/Im%d %d 0 R", i+1, ref))
		}
		body, filter := []byte(p.content), ""
		if p.compressed {
			body, filter = zlibBytes(body), "/Filter /FlateDecode"
		}
		contents := b.add(stream(filter, body))
		res := fmt.Sprintf("/Font << /F1 %d 0 R >>", font)
		if len(xobjs) > 0 {
			res += " /XObject << " + strings.Join(xobjs, " ") + " >>"
		}
		page := b.add(fmt.Sprintf("<< /Type /Page /Parent %d 0 R /MediaBox [0 0 612 792] /Resources << %s >> /Contents %d 0 R >>",
			pagesObj, res, contents))
		kids = append(kids, fmt.Sprintf("%d 0 R", page))
	}
	b.set(pagesObj, fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), len(kids)))

	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(b.objs))
	for i, o := range b.objs {
		offsets[i] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", len(b.objs)+1)
	for _, off := range offsets {
		fmt.Fprintf(&buf, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root %d 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(b.objs)+1, catalog, xref)
	return buf.Bytes()
}

// textPage renders lines of text, one per Td move.
func textPage(lines ...string) testPage {
	var b strings.Builder
	b.WriteString("BT /F1 12 Tf 72 720 Td\n")
	for i, l := range lines {
		if i > 0 {
			b.WriteString("0 -14 Td\n")
		}
		fmt.Fprintf(&b, "(%s) Tj\n", l)
	}
	b.WriteString("ET")
	return testPage{content: b.String()}
}

func noOCR() *Extractor { return New(nil, Limits{}) }

func TestExtractTextPDF(t *testing.T) {
	pages := []testPage{
		textPage("CORNER GROCERY LTD", "Receipt No 10234", "Milk 2L          3.20"),
		// Words separated only by TJ positioning.
		{content: "BT /F1 12 Tf 72 720 Td [(TOTAL)-3000(12.50)] TJ 0 -14 Td (Paid by card 1234) Tj ET", compressed: true},
	}
	res, err := noOCR().Extract(context.Background(), "pdf", buildPDF(t, pages))
	if err != nil {
		t.Fatal(err)
	}
	if res.PageCount != 2 || len(res.Pages) != 2 || res.Truncated || res.UnreadablePages != 0 {
		t.Fatalf("result %+v", res)
	}
	if p := res.Pages[0]; p.Number != 1 || p.Method != models.MethodPDFText || p.Confidence != nil ||
		p.Text != "CORNER GROCERY LTD\nReceipt No 10234\nMilk 2L 3.20" {
		t.Errorf("page 1: %+v", p)
	}
	if p := res.Pages[1]; p.Text != "TOTAL 12.50\nPaid by card 1234" {
		t.Errorf("page 2: %q", p.Text)
	}
}

func TestExtractPDFMaxPages(t *testing.T) {
	var pages []testPage
	for i := 0; i < 3; i++ {
		pages = append(pages, textPage(fmt.Sprintf("Invoice page number %d of three", i+1)))
	}
	res, err := New(nil, Limits{MaxPages: 2}).Extract(context.Background(), "pdf", buildPDF(t, pages))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Pages) != 2 || !res.Truncated || res.PageCount != 3 {
		t.Fatalf("got %+v", res)
	}
}

func TestExtractPDFVersionTwoHeader(t *testing.T) {
	data := buildPDF(t, []testPage{textPage("Modern PDF receipt with enough text")})
	copy(data, "%PDF-2.0\n")
	res, err := noOCR().Extract(context.Background(), "pdf", data)
	if err != nil || res.Pages[0].Text != "Modern PDF receipt with enough text" {
		t.Fatalf("got %+v, %v", res, err)
	}
}

func TestExtractPDFErrors(t *testing.T) {
	ctx := context.Background()
	blank := buildPDF(t, []testPage{{content: "q 1 0 0 1 0 0 cm Q"}})
	broken := buildPDF(t, []testPage{textPage("x")})
	broken = bytes.Replace(broken, []byte("startxref\n"), []byte("startxref\n999999"), 1)
	cases := map[string]struct {
		data []byte
		want error
	}{
		"garbage":         {[]byte("%PDF-1.4\nnot really a pdf\n%%EOF\n"), ErrMalformed},
		"truncated":       {[]byte("%PDF-1.4\n1 0 obj\n"), ErrMalformed},
		"bad xref offset": {broken, ErrMalformed},
		"blank page":      {blank, ErrNoText},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := noOCR().Extract(ctx, "pdf", c.data); !errors.Is(err, c.want) {
				t.Errorf("err = %v, want %v", err, c.want)
			}
		})
	}
}

func TestExtractPDFRejectsFlateBomb(t *testing.T) {
	bomb := testPage{content: "BT /F1 12 Tf 72 720 Td (x) Tj ET\n" + strings.Repeat(" ", maxPageContentBytes+1024), compressed: true}
	data := buildPDF(t, []testPage{bomb})
	if len(data) > 1<<20 {
		t.Fatalf("bomb fixture unexpectedly large: %d bytes", len(data))
	}
	if _, err := noOCR().Extract(context.Background(), "pdf", data); !errors.Is(err, ErrTooLarge) {
		t.Errorf("err = %v, want ErrTooLarge", err)
	}
}

func TestExtractHonoursCancellation(t *testing.T) {
	data := buildPDF(t, []testPage{textPage("a"), textPage("b")})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := noOCR().Extract(ctx, "pdf", data); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}

func TestExtractUnsupportedType(t *testing.T) {
	if _, err := noOCR().Extract(context.Background(), "docx", []byte("x")); !errors.Is(err, ErrUnsupported) {
		t.Errorf("err = %v", err)
	}
}

func TestFixPDFHeader(t *testing.T) {
	for in, want := range map[string]string{
		"%PDF-1.4\nrest":    "%PDF-1.4\nrest",
		"%PDF-2.0\nrest":    "%PDF-1.7\nrest",
		"%PDF-1.4 %abc\n":   "%PDF-1.7\n%abc\n",
		"%PDF-1.4x":         "%PDF-1.4x",
		"not a pdf at all!": "not a pdf at all!",
	} {
		if got := string(fixPDFHeader([]byte(in))); got != want {
			t.Errorf("fixPDFHeader(%q) = %q, want %q", in, got, want)
		}
	}
}
