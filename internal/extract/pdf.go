package extract

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/ledongthuc/pdf"
)

// PDFs are read with github.com/ledongthuc/pdf, a pure-Go reader (a
// maintained fork of rsc.io/pdf) with no cgo or external tools. The library
// reports some malformed input by panicking, so every call into it is
// guarded by recover.
//
// Text is rebuilt from positioned glyphs rather than the library's plain
// text helper, which drops the word spacing that PDFs often express as
// glyph positioning instead of space characters.

const (
	// maxPageContentBytes bounds the decompressed content stream of one
	// page; maxTotalContentBytes bounds all pages together. Both stop
	// "flate bombs" before the content is interpreted.
	maxPageContentBytes  = 32 << 20
	maxTotalContentBytes = 256 << 20
)

// pdfDoc is an opened PDF and the bytes it was read from.
type pdfDoc struct {
	r    *pdf.Reader
	data []byte
	// encrypted documents (opened with the empty password) have encrypted
	// stream bytes, so embedded images cannot be read directly.
	encrypted bool
}

func openPDF(data []byte) (doc *pdfDoc, err error) {
	defer func() {
		if v := recover(); v != nil {
			doc, err = nil, fmt.Errorf("%w: pdf: %v", ErrMalformed, v)
		}
	}()
	data = fixPDFHeader(data)
	r, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		if errors.Is(err, pdf.ErrInvalidPassword) || strings.Contains(strings.ToLower(err.Error()), "encrypt") {
			return nil, fmt.Errorf("%w: %v", ErrEncrypted, err)
		}
		return nil, fmt.Errorf("%w: %v", ErrMalformed, err)
	}
	if r.NumPage() <= 0 {
		return nil, fmt.Errorf("%w: no pages", ErrMalformed)
	}
	return &pdfDoc{r: r, data: data, encrypted: !r.Trailer().Key("Encrypt").IsNull()}, nil
}

// numPages returns the page count.
func (d *pdfDoc) numPages() int { return d.r.NumPage() }

// page returns page i (1-based), or an error for a malformed page tree.
func (d *pdfDoc) page(i int) (p pdf.Page, err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("%w: page %d: %v", ErrMalformed, i, v)
		}
	}()
	return d.r.Page(i), nil
}

// fixPDFHeader works around the library's strict header check, which
// rejects PDF 2.0 and headers not followed directly by a line break. The
// header is rewritten in a copy, in place, so object offsets stay valid.
func fixPDFHeader(data []byte) []byte {
	if len(data) < 9 || !bytes.HasPrefix(data, []byte("%PDF-")) {
		return data
	}
	okVersion := data[5] == '1' && data[6] == '.' && data[7] >= '0' && data[7] <= '7'
	okBreak := data[8] == '\n' || data[8] == '\r'
	if okVersion && okBreak {
		return data
	}
	if data[8] != '\n' && data[8] != '\r' && data[8] != ' ' && data[8] != '\t' && data[8] != '%' {
		return data
	}
	fixed := bytes.Clone(data)
	copy(fixed, "%PDF-1.7\n")
	return fixed
}

// pageContentSize decompresses the page's content streams into nowhere,
// counting bytes, and fails with ErrTooLarge past max.
func pageContentSize(p pdf.Page, max int64) (n int64, err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("%w: %v", ErrMalformed, v)
		}
	}()
	if p.V.IsNull() {
		return 0, nil
	}
	contents := p.V.Key("Contents")
	var streams []pdf.Value
	switch contents.Kind() {
	case pdf.Stream:
		streams = []pdf.Value{contents}
	case pdf.Array:
		for i := 0; i < contents.Len(); i++ {
			streams = append(streams, contents.Index(i))
		}
	}
	for _, s := range streams {
		if s.Kind() != pdf.Stream {
			continue
		}
		rc := s.Reader()
		m, err := io.Copy(io.Discard, io.LimitReader(rc, max-n+1))
		rc.Close()
		n += m
		if n > max {
			return n, ErrTooLarge
		}
		if err != nil {
			return n, fmt.Errorf("%w: %v", ErrMalformed, err)
		}
	}
	return n, nil
}

// pageText lays out the page's glyphs as lines of text.
func pageText(p pdf.Page) (text string, err error) {
	defer func() {
		if v := recover(); v != nil {
			text, err = "", fmt.Errorf("%w: %v", ErrMalformed, v)
		}
	}()
	if p.V.IsNull() {
		return "", nil
	}
	glyphs := p.Content().Text
	if !hasWidths(glyphs) {
		// Without glyph widths word gaps cannot be measured; fall back to
		// the library's plain text, which keeps explicit spaces only.
		return p.GetPlainText(nil)
	}
	return layoutGlyphs(glyphs), nil
}

func hasWidths(glyphs []pdf.Text) bool {
	withWidth, visible := 0, 0
	for _, g := range glyphs {
		if strings.TrimSpace(g.S) == "" {
			continue
		}
		visible++
		if g.W > 0 {
			withWidth++
		}
	}
	return visible == 0 || withWidth*2 >= visible
}

// layoutGlyphs joins glyphs in content-stream order, which usually follows
// reading order. A vertical move starts a new line (or a paragraph, for a
// large gap or a jump back up the page); a horizontal gap wider than a
// fraction of the font size becomes a space, which keeps a receipt's item
// names apart from their prices.
func layoutGlyphs(glyphs []pdf.Text) string {
	var b strings.Builder
	var prev *pdf.Text
	for i := range glyphs {
		g := &glyphs[i]
		if g.S == "" || g.S == "\n" || g.S == "\r" {
			continue
		}
		if prev != nil {
			size := math.Max(math.Abs(prev.FontSize), math.Abs(g.FontSize))
			if size < 1 {
				size = 10
			}
			dy := prev.Y - g.Y
			switch {
			case math.Abs(dy) > size*0.5:
				if dy > size*2 || dy < -size*0.5 {
					b.WriteString("\n\n")
				} else {
					b.WriteByte('\n')
				}
			default:
				gap := g.X - (prev.X + prev.W)
				if (gap > size*0.15 || gap < -size*2) && prev.S != " " && g.S != " " {
					b.WriteByte(' ')
				}
			}
		}
		b.WriteString(g.S)
		prev = g
	}
	return b.String()
}
