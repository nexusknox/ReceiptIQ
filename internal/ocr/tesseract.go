package ocr

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Config configures the Tesseract runner.
type Config struct {
	// Path is the tesseract executable. Empty means "tesseract" on PATH or
	// in a usual install location.
	Path string
	// Language is passed to -l, e.g. "eng" or "eng+swa".
	Language string
	// Timeout bounds a single Tesseract run.
	Timeout time.Duration
}

const (
	// pageSegMode 4 ("assume a single column of text of variable sizes")
	// suits receipts: one narrow column of lines mixing large headings
	// and small item rows, which the default automatic mode often splits
	// into scattered blocks.
	pageSegMode = "4"
	// maxStdout bounds Tesseract's TSV output for one image. Real receipts
	// produce a few kilobytes; this stops a misbehaving binary from using
	// unbounded memory.
	maxStdout = 8 << 20
	// maxStderr bounds the diagnostics kept for logs.
	maxStderr = 8 << 10
	// infoTimeout bounds --version and --list-langs.
	infoTimeout = 15 * time.Second
	// waitDelay is how long to wait for output pipes after the process is
	// killed (a grandchild may still hold them open).
	waitDelay = 2 * time.Second
)

// Tesseract runs the tesseract command-line program.
type Tesseract struct {
	cfg    Config
	logger *slog.Logger
}

// NewTesseract returns a runner. It does not check that Tesseract is
// installed; see Locate and Version.
func NewTesseract(cfg Config, logger *slog.Logger) *Tesseract {
	if cfg.Language == "" {
		cfg.Language = "eng"
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = time.Minute
	}
	return &Tesseract{cfg: cfg, logger: logger}
}

// Language is the configured OCR language.
func (t *Tesseract) Language() string { return t.cfg.Language }

// Locate returns the path of the tesseract executable, or an error
// wrapping ErrNotInstalled. It is resolved on every call, so installing
// Tesseract while the server runs takes effect without a restart (as long
// as it lands on the configured path or a default location).
func (t *Tesseract) Locate() (string, error) {
	if p := t.cfg.Path; p != "" {
		if strings.ContainsAny(p, `/\`) {
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return p, nil
			}
			return "", fmt.Errorf("%w: TESSERACT_PATH %q does not exist", ErrNotInstalled, p)
		}
		if found, err := exec.LookPath(p); err == nil {
			return found, nil
		}
		return "", fmt.Errorf("%w: %q not found on PATH", ErrNotInstalled, p)
	}
	if found, err := exec.LookPath("tesseract"); err == nil {
		return found, nil
	}
	for _, p := range defaultLocations() {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
	}
	return "", fmt.Errorf("%w: tesseract not found on PATH or in the default install locations", ErrNotInstalled)
}

// defaultLocations lists where installers usually put tesseract when it is
// not on PATH (common for Windows installs and for services started with a
// minimal PATH).
func defaultLocations() []string {
	if runtime.GOOS == "windows" {
		var out []string
		for _, env := range []string{"ProgramFiles", "ProgramFiles(x86)", "LOCALAPPDATA"} {
			dir := os.Getenv(env)
			if dir == "" {
				continue
			}
			if env == "LOCALAPPDATA" {
				dir = filepath.Join(dir, "Programs")
			}
			out = append(out, filepath.Join(dir, "Tesseract-OCR", "tesseract.exe"))
		}
		return out
	}
	return []string{"/usr/bin/tesseract", "/usr/local/bin/tesseract", "/opt/homebrew/bin/tesseract"}
}

// Version returns the first line of `tesseract --version`, e.g.
// "tesseract v5.3.3.20231005".
func (t *Tesseract) Version(ctx context.Context) (string, error) {
	out, err := t.run(ctx, infoTimeout, "--version")
	if err != nil {
		return "", err
	}
	line, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	return strings.TrimSpace(line), nil
}

// Languages returns the installed language codes (`--list-langs`).
func (t *Tesseract) Languages(ctx context.Context) ([]string, error) {
	out, err := t.run(ctx, infoTimeout, "--list-langs")
	if err != nil {
		return nil, err
	}
	var langs []string
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(strings.ToLower(line), "list of available languages") {
			continue
		}
		langs = append(langs, line)
	}
	return langs, nil
}

// MissingLanguages returns the parts of the configured language (e.g.
// "swa" in "eng+swa") that are not in installed.
func (t *Tesseract) MissingLanguages(installed []string) []string {
	have := map[string]bool{}
	for _, l := range installed {
		have[l] = true
	}
	var missing []string
	for _, l := range strings.Split(t.cfg.Language, "+") {
		if !have[l] {
			missing = append(missing, l)
		}
	}
	return missing
}

// recognizePNG writes a PNG image to a private temporary file and runs
// Tesseract on it.
func (t *Tesseract) recognizePNG(ctx context.Context, png []byte) (*Result, error) {
	f, err := os.CreateTemp("", "receiptiq-ocr-*.png")
	if err != nil {
		return nil, fmt.Errorf("create temp image: %w", err)
	}
	name := f.Name()
	defer func() {
		if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.logger.Warn("could not remove OCR temp file", "path", name, "err", err)
		}
	}()
	_, werr := f.Write(png)
	cerr := f.Close()
	if werr != nil || cerr != nil {
		return nil, fmt.Errorf("write temp image: %w", errors.Join(werr, cerr))
	}
	return t.recognizeFile(ctx, name)
}

// recognizeFile runs Tesseract on an image file and parses its TSV output.
func (t *Tesseract) recognizeFile(ctx context.Context, path string) (*Result, error) {
	out, err := t.run(ctx, t.cfg.Timeout, path, "stdout", "-l", t.cfg.Language, "--psm", pageSegMode, "tsv")
	if err != nil {
		return nil, err
	}
	return parseTSV(out)
}

// run executes tesseract with args (no shell is involved, so arguments are
// never interpreted) and returns its standard output.
func (t *Tesseract) run(ctx context.Context, timeout time.Duration, args ...string) ([]byte, error) {
	bin, err := t.Locate()
	if err != nil {
		return nil, err
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	stdout := &cappedBuffer{max: maxStdout, onOverflow: cancel}
	stderr := &cappedBuffer{max: maxStderr}
	cmd := exec.CommandContext(runCtx, bin, args...)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	// Tesseract's OpenMP threads compete badly when several workers run
	// at once; one thread per process is faster overall.
	cmd.Env = append(os.Environ(), "OMP_THREAD_LIMIT=1")
	cmd.WaitDelay = waitDelay

	start := time.Now()
	err = cmd.Run()
	elapsed := time.Since(start)
	diag := strings.TrimSpace(stderr.String())

	switch {
	case stdout.overflow:
		return nil, fmt.Errorf("%w: more than %d bytes", ErrOutputTooLarge, maxStdout)
	case err == nil:
		t.logger.Debug("tesseract finished", "args", args, "duration_ms", elapsed.Milliseconds())
		return stdout.Bytes(), nil
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case runCtx.Err() != nil:
		return nil, fmt.Errorf("%w after %s", ErrTimeout, timeout)
	case errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("%w: %v", ErrNotInstalled, err)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		// Could not start the process (permissions, resources): may be
		// temporary, so it is not one of the sentinel errors.
		return nil, fmt.Errorf("start tesseract: %w", err)
	}
	if isLanguageError(diag) {
		return nil, fmt.Errorf("%w: %q: %s", ErrLanguageMissing, t.cfg.Language, firstLine(diag))
	}
	return nil, fmt.Errorf("%w: exit code %d: %s", ErrFailed, exitErr.ExitCode(), firstLine(diag))
}

func isLanguageError(stderr string) bool {
	s := strings.ToLower(stderr)
	return strings.Contains(s, "failed loading language") ||
		strings.Contains(s, "error opening data file") ||
		strings.Contains(s, "could not initialize tesseract")
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	line = strings.TrimSpace(line)
	if len(line) > 300 {
		line = line[:300]
	}
	return line
}

// cappedBuffer keeps at most max bytes. Writes beyond the limit are
// discarded (so the child never blocks on a full pipe), overflow is set and
// onOverflow is called once. The buffer is a named field rather than
// embedded: an embedded bytes.Buffer would expose ReadFrom, which io.Copy
// prefers over Write, bypassing the limit.
type cappedBuffer struct {
	buf        bytes.Buffer
	max        int
	overflow   bool
	onOverflow func()
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.buf.Len(); room > 0 {
		if len(p) <= room {
			return b.buf.Write(p)
		}
		b.buf.Write(p[:room])
	}
	if !b.overflow {
		b.overflow = true
		if b.onOverflow != nil {
			b.onOverflow()
		}
	}
	return len(p), nil
}

func (b *cappedBuffer) Bytes() []byte  { return b.buf.Bytes() }
func (b *cappedBuffer) String() string { return b.buf.String() }
