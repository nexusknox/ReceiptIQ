package ocr

import (
	"bufio"
	"bytes"
	"fmt"
	"strconv"
	"strings"
)

// Tesseract's TSV output has one row per page, block, paragraph, line and
// word. Only word rows (level 5) carry text and a confidence:
//
//	level page_num block_num par_num line_num word_num left top width height conf text

const (
	tsvFields    = 12
	tsvWordLevel = "5"
)

// parseTSV rebuilds the text from Tesseract's TSV output and computes the
// mean word confidence. Words on the same line are joined with a space,
// lines with a newline, and text blocks are separated by a blank line.
func parseTSV(data []byte) (*Result, error) {
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64*1024), 1<<20)

	if !sc.Scan() {
		if err := sc.Err(); err != nil {
			return nil, fmt.Errorf("%w: read output: %v", ErrFailed, err)
		}
		return nil, fmt.Errorf("%w: empty output", ErrFailed)
	}
	if !strings.HasPrefix(sc.Text(), "level\t") {
		return nil, fmt.Errorf("%w: output is not TSV", ErrFailed)
	}

	type lineKey struct{ page, block, par, line string }
	var (
		b        strings.Builder
		prev     lineKey
		first    = true
		res      Result
		confSum  float64
		confWord int
	)
	for sc.Scan() {
		f := strings.SplitN(strings.TrimRight(sc.Text(), "\r"), "\t", tsvFields)
		if len(f) < tsvFields || f[0] != tsvWordLevel {
			continue
		}
		word := strings.TrimSpace(f[11])
		if word == "" {
			continue
		}
		key := lineKey{f[1], f[2], f[3], f[4]}
		switch {
		case first:
		case key.page != prev.page || key.block != prev.block:
			b.WriteString("\n\n")
		case key != prev:
			b.WriteByte('\n')
		default:
			b.WriteByte(' ')
		}
		b.WriteString(word)
		prev, first = key, false
		res.Words++

		if conf, err := strconv.ParseFloat(f[10], 64); err == nil && conf >= 0 && conf <= 100 {
			confSum += conf
			confWord++
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("%w: read output: %v", ErrFailed, err)
	}
	res.Text = b.String()
	if confWord > 0 {
		res.Confidence = confSum / float64(confWord)
	}
	return &res, nil
}
