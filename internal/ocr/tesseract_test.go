package ocr

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The tests run the test binary itself as a fake tesseract (the "helper
// process" pattern): when fakeEnv is set, TestMain behaves like tesseract
// according to fakeModeEnv instead of running the tests. This exercises the
// real process handling (arguments, exit codes, timeouts, output limits)
// without Tesseract being installed.
const (
	fakeEnv     = "RECEIPTIQ_FAKE_TESSERACT"
	fakeModeEnv = "RECEIPTIQ_FAKE_TESSERACT_MODE"
	fakeArgsEnv = "RECEIPTIQ_FAKE_TESSERACT_ARGS"
)

func TestMain(m *testing.M) {
	if os.Getenv(fakeEnv) == "1" {
		os.Exit(fakeTesseract(os.Args[1:]))
	}
	os.Exit(m.Run())
}

// goodTSV is what tesseract prints for a two-line receipt.
const goodTSV = "level\tpage_num\tblock_num\tpar_num\tline_num\tword_num\tleft\ttop\twidth\theight\tconf\ttext\n" +
	"1\t1\t0\t0\t0\t0\t0\t0\t100\t100\t-1\t\n" +
	"5\t1\t1\t1\t1\t1\t0\t0\t10\t10\t96.5\tCORNER\n" +
	"5\t1\t1\t1\t1\t2\t0\t0\t10\t10\t93.5\tSHOP\n" +
	"5\t1\t1\t1\t2\t1\t0\t0\t10\t10\t90\tTOTAL\n" +
	"5\t1\t1\t1\t2\t2\t0\t0\t10\t10\t88\t12.50\n"

// weakTSV is typical output for sideways text: one low-confidence word.
const weakTSV = "level\tpage_num\tblock_num\tpar_num\tline_num\tword_num\tleft\ttop\twidth\theight\tconf\ttext\n" +
	"5\t1\t1\t1\t1\t1\t0\t0\t10\t10\t12\t~|\n"

func fakeTesseract(args []string) int {
	if f := os.Getenv(fakeArgsEnv); f != "" {
		_ = os.WriteFile(f, []byte(strings.Join(args, "\n")), 0o600)
	}
	if len(args) == 1 && args[0] == "--version" {
		fmt.Println("tesseract v5.3.3.20231005\n leptonica-1.83.1")
		return 0
	}
	if len(args) == 1 && args[0] == "--list-langs" {
		fmt.Println("List of available languages in \"C:\\tessdata/\" (2):\neng\nosd")
		return 0
	}
	switch os.Getenv(fakeModeEnv) {
	case "sleep":
		time.Sleep(30 * time.Second)
		return 0
	case "fail":
		fmt.Fprintln(os.Stderr, "Error in pixReadStream: Unknown format: no pix returned")
		return 1
	case "nolang":
		fmt.Fprintln(os.Stderr, "Error opening data file C:\\tessdata/xyz.traineddata\nFailed loading language 'xyz'")
		return 1
	case "huge":
		chunk := bytes.Repeat([]byte("x"), 64<<10)
		for i := 0; i < 1024; i++ { // 64 MB unless killed first
			if _, err := os.Stdout.Write(chunk); err != nil {
				return 1
			}
		}
		return 0
	case "garbage":
		fmt.Print("this is not tsv")
		return 0
	case "orient":
		// Good text only when the image is wider than tall, as if the
		// receipt had been photographed sideways.
		img, err := readPNG(args[0])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if b := img.Bounds(); b.Dx() > b.Dy() {
			fmt.Print(goodTSV)
		} else {
			fmt.Print(weakTSV)
		}
		return 0
	case "empty":
		fmt.Print("level\tpage_num\tblock_num\tpar_num\tline_num\tword_num\tleft\ttop\twidth\theight\tconf\ttext\n")
		return 0
	}
	if _, err := readPNG(args[0]); err != nil {
		fmt.Fprintln(os.Stderr, "fake tesseract:", err)
		return 2
	}
	fmt.Print(goodTSV)
	return 0
}

func readPNG(path string) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return png.Decode(f)
}

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// fake returns a runner that executes this test binary as tesseract in
// the given mode, and the file its arguments are written to.
func fake(t *testing.T, mode string, timeout time.Duration) (*Tesseract, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	argsFile := filepath.Join(t.TempDir(), "args.txt")
	t.Setenv(fakeEnv, "1")
	t.Setenv(fakeModeEnv, mode)
	t.Setenv(fakeArgsEnv, argsFile)
	return NewTesseract(Config{Path: exe, Language: "eng+swa", Timeout: timeout}, discard()), argsFile
}

func pngBytes(w, h int) []byte {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, w, h))); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

func TestRecognizePassesArgumentsAndParsesTSV(t *testing.T) {
	tess, argsFile := fake(t, "ok", 20*time.Second)
	res, err := tess.recognizePNG(context.Background(), pngBytes(40, 20))
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "CORNER SHOP\nTOTAL 12.50" || res.Words != 4 || res.Confidence != 92 {
		t.Errorf("result: %+v", res)
	}
	raw, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(string(raw), "\n")
	want := []string{"stdout", "-l", "eng+swa", "--psm", "4", "tsv"}
	if len(args) != 7 || strings.Join(args[1:], " ") != strings.Join(want, " ") {
		t.Fatalf("args = %q", args)
	}
	// The image went through a temp file that is removed afterwards.
	if !strings.HasSuffix(args[0], ".png") || !strings.Contains(filepath.Base(args[0]), "receiptiq-ocr-") {
		t.Errorf("input file %q", args[0])
	}
	if _, err := os.Stat(args[0]); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("temp image not removed: %v", err)
	}
}

func TestRunnerErrors(t *testing.T) {
	cases := []struct {
		mode string
		want error
	}{
		{"fail", ErrFailed},
		{"nolang", ErrLanguageMissing},
		{"garbage", ErrFailed},
		{"huge", ErrOutputTooLarge},
	}
	for _, c := range cases {
		t.Run(c.mode, func(t *testing.T) {
			tess, _ := fake(t, c.mode, 30*time.Second)
			_, err := tess.recognizePNG(context.Background(), pngBytes(10, 10))
			if !errors.Is(err, c.want) {
				t.Errorf("err = %v, want %v", err, c.want)
			}
		})
	}
}

func TestFailureKeepsStderrForLogs(t *testing.T) {
	tess, _ := fake(t, "fail", 20*time.Second)
	_, err := tess.recognizePNG(context.Background(), pngBytes(10, 10))
	if err == nil || !strings.Contains(err.Error(), "pixReadStream") || !strings.Contains(err.Error(), "exit code 1") {
		t.Errorf("err = %v", err)
	}
}

func TestRunnerTimeout(t *testing.T) {
	tess, _ := fake(t, "sleep", 500*time.Millisecond)
	start := time.Now()
	_, err := tess.recognizePNG(context.Background(), pngBytes(10, 10))
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v, want timeout", err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("timeout took %s", d)
	}
}

func TestRunnerHonoursCancellation(t *testing.T) {
	tess, _ := fake(t, "sleep", 30*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, err := tess.recognizePNG(ctx, pngBytes(10, 10))
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrTimeout) {
		t.Errorf("err = %v, want the caller's context error", err)
	}
}

func TestVersionAndLanguages(t *testing.T) {
	tess, _ := fake(t, "ok", 10*time.Second)
	v, err := tess.Version(context.Background())
	if err != nil || v != "tesseract v5.3.3.20231005" {
		t.Errorf("version %q %v", v, err)
	}
	langs, err := tess.Languages(context.Background())
	if err != nil || strings.Join(langs, ",") != "eng,osd" {
		t.Errorf("langs %q %v", langs, err)
	}
	if missing := tess.MissingLanguages(langs); strings.Join(missing, ",") != "swa" {
		t.Errorf("missing %q", missing)
	}
}

func TestLocate(t *testing.T) {
	exe, _ := os.Executable()
	if p, err := NewTesseract(Config{Path: exe}, discard()).Locate(); err != nil || p != exe {
		t.Errorf("existing path: %q %v", p, err)
	}
	missing := filepath.Join(t.TempDir(), "nope", "tesseract.exe")
	if _, err := NewTesseract(Config{Path: missing}, discard()).Locate(); !errors.Is(err, ErrNotInstalled) {
		t.Errorf("missing path: %v", err)
	}
	if _, err := NewTesseract(Config{Path: "receiptiq-no-such-tesseract"}, discard()).Locate(); !errors.Is(err, ErrNotInstalled) {
		t.Errorf("missing name: %v", err)
	}
	// A directory is not an executable.
	if _, err := NewTesseract(Config{Path: t.TempDir()}, discard()).Locate(); !errors.Is(err, ErrNotInstalled) {
		t.Errorf("directory: %v", err)
	}
}

func TestNotInstalled(t *testing.T) {
	tess := NewTesseract(Config{Path: filepath.Join(t.TempDir(), "tesseract.exe")}, discard())
	if _, err := tess.recognizePNG(context.Background(), pngBytes(10, 10)); !errors.Is(err, ErrNotInstalled) {
		t.Errorf("recognize: %v", err)
	}
	if _, err := tess.Version(context.Background()); !errors.Is(err, ErrNotInstalled) {
		t.Errorf("version: %v", err)
	}
}

func TestParseTSV(t *testing.T) {
	tsv := "level\tpage_num\tblock_num\tpar_num\tline_num\tword_num\tleft\ttop\twidth\theight\tconf\ttext\r\n" +
		"5\t1\t1\t1\t1\t1\t0\t0\t1\t1\t90\tA\r\n" +
		"5\t1\t1\t2\t1\t1\t0\t0\t1\t1\t80\tB\r\n" + // new paragraph: new line
		"5\t1\t2\t1\t1\t1\t0\t0\t1\t1\t-1\tC\r\n" + // new block: blank line; no confidence
		"5\t1\t2\t1\t1\t2\t0\t0\t1\t1\t70\t   \r\n" + // blank word ignored
		"4\t1\t2\t1\t1\t0\t0\t0\t1\t1\t-1\t\r\n" +
		"5\t1\t2\t1\t1\t3\t0\t0\t1\t1\t70\tD\tE\r\n" // tab inside text kept in the last field
	res, err := parseTSV([]byte(tsv))
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "A\nB\n\nC D\tE" || res.Words != 4 || res.Confidence != 80 {
		t.Errorf("%q %+v", res.Text, res)
	}
	if _, err := parseTSV(nil); !errors.Is(err, ErrFailed) {
		t.Errorf("empty: %v", err)
	}
	if res, err := parseTSV([]byte("level\tpage_num\n")); err != nil || res.Words != 0 || res.Text != "" {
		t.Errorf("header only: %+v %v", res, err)
	}
}

func TestCappedBuffer(t *testing.T) {
	called := 0
	b := &cappedBuffer{max: 5, onOverflow: func() { called++ }}
	b.Write([]byte("abc"))
	n, err := b.Write([]byte("defgh"))
	b.Write([]byte("ij"))
	if n != 5 || err != nil || b.String() != "abcde" || !b.overflow || called != 1 {
		t.Errorf("n=%d err=%v buf=%q overflow=%v called=%d", n, err, b.String(), b.overflow, called)
	}
}
