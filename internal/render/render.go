// Package render parses and executes html/template pages.
package render

import (
	"bytes"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/nexusknox/receiptiq/internal/models"
	"github.com/nexusknox/receiptiq/internal/service"
	"github.com/nexusknox/receiptiq/internal/validation"
)

// PageData is the value passed to every template.
type PageData struct {
	Title       string
	CurrentUser *models.User
	// CSRFToken must be included in every form that changes state.
	CSRFToken string
	// Flash is a one-time message carried across a redirect.
	Flash string
	// Nav names the active navigation section.
	Nav string
	// Form holds submitted values to re-populate forms after errors.
	Form map[string]string
	// Errors holds per-field validation messages.
	Errors validation.Errors
	// Alert is a general message shown above the page content.
	Alert     string
	AlertKind string // success | danger | info | warning
	// Data is page-specific content.
	Data any
	Year int
}

// Renderer holds one parsed template set per page. Each set contains the
// base layout, all partials and the page itself, so page blocks never collide.
type Renderer struct {
	pages  map[string]*template.Template
	logger *slog.Logger
}

// New parses templates from fsys. Layouts live in layouts/, partials in
// partials/ and pages in pages/. Pages are addressed by file name without
// extension, e.g. "login".
func New(fsys fs.FS, logger *slog.Logger) (*Renderer, error) {
	shared, err := globAll(fsys, "layouts/*.html", "partials/*.html")
	if err != nil {
		return nil, err
	}
	pageFiles, err := fs.Glob(fsys, "pages/*.html")
	if err != nil {
		return nil, err
	}
	if len(pageFiles) == 0 {
		return nil, fmt.Errorf("no page templates found")
	}

	r := &Renderer{pages: map[string]*template.Template{}, logger: logger}
	for _, pf := range pageFiles {
		name := strings.TrimSuffix(path.Base(pf), ".html")
		files := append(append([]string{}, shared...), pf)
		t, err := template.New(name).Funcs(funcs).ParseFS(fsys, files...)
		if err != nil {
			return nil, fmt.Errorf("parse page %s: %w", name, err)
		}
		r.pages[name] = t
	}
	return r, nil
}

func globAll(fsys fs.FS, patterns ...string) ([]string, error) {
	var out []string
	for _, p := range patterns {
		m, err := fs.Glob(fsys, p)
		if err != nil {
			return nil, err
		}
		out = append(out, m...)
	}
	return out, nil
}

// Render executes the named page with the "base" layout. Output is buffered
// so a template error yields a clean 500 instead of a half-written page.
func (r *Renderer) Render(w http.ResponseWriter, status int, page string, data *PageData) {
	t, ok := r.pages[page]
	if !ok {
		r.logger.Error("unknown template", "page", page)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	if data == nil {
		data = &PageData{}
	}
	if data.Year == 0 {
		data.Year = time.Now().Year()
	}

	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, "base", data); err != nil {
		r.logger.Error("render template", "page", page, "err", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}

// Has reports whether a page template exists.
func (r *Renderer) Has(page string) bool {
	_, ok := r.pages[page]
	return ok
}

// inZone converts t to the named IANA zone (the user's preference). An
// empty or unknown zone leaves t unchanged.
func inZone(t time.Time, zone []string) time.Time {
	if len(zone) == 0 || zone[0] == "" {
		return t
	}
	loc, err := time.LoadLocation(zone[0])
	if err != nil {
		return t
	}
	return t.In(loc)
}

var funcs = template.FuncMap{
	// date and datetime take an optional time zone name, normally the
	// current user's: {{date .CreatedAt $.CurrentUser.Timezone}}.
	"date": func(t time.Time, zone ...string) string {
		if t.IsZero() {
			return ""
		}
		return inZone(t, zone).Format("2 Jan 2006")
	},
	// datetime accepts a time.Time or a *time.Time (nil shows a dash).
	"datetime": func(v any, zone ...string) string {
		var t time.Time
		switch v := v.(type) {
		case time.Time:
			t = v
		case *time.Time:
			if v != nil {
				t = *v
			}
		}
		if t.IsZero() {
			return "—"
		}
		return inZone(t, zone).Format("2 Jan 2006 15:04 MST")
	},
	"filesize": service.FormatBytes,
	// percent renders an optional 0-100 score such as an OCR confidence
	// as "87%" (nil shows a dash).
	"percent": func(v *float64) string {
		if v == nil {
			return "—"
		}
		return fmt.Sprintf("%.0f%%", *v)
	},
	// millis renders a duration in milliseconds as "850 ms" or "2.4 s".
	"millis": func(ms int) string {
		if ms < 1000 {
			return fmt.Sprintf("%d ms", ms)
		}
		return fmt.Sprintf("%.1f s", float64(ms)/1000)
	},
	// dict builds a map from key/value pairs so a partial can receive
	// several values: {{template "x" (dict "A" 1 "B" 2)}}.
	"dict": func(kv ...any) (map[string]any, error) {
		if len(kv)%2 != 0 {
			return nil, fmt.Errorf("dict: odd number of arguments")
		}
		m := make(map[string]any, len(kv)/2)
		for i := 0; i < len(kv); i += 2 {
			k, ok := kv[i].(string)
			if !ok {
				return nil, fmt.Errorf("dict: key %v is not a string", kv[i])
			}
			m[k] = kv[i+1]
		}
		return m, nil
	},
	// receiptStatuses lists every receipt status, e.g. for filter menus.
	"receiptStatuses": func() []models.ReceiptStatus { return models.ReceiptStatuses },
	// statusClass picks the Bootstrap badge colour for a receipt status.
	"statusClass": func(s models.ReceiptStatus) string {
		switch s {
		case models.ReceiptConfirmed:
			return "text-bg-success"
		case models.ReceiptFailed:
			return "text-bg-danger"
		case models.ReceiptProcessing:
			return "text-bg-info"
		case models.ReceiptTextExtracted:
			return "text-bg-primary"
		case models.ReceiptAwaitingReview:
			return "text-bg-warning"
		}
		return "text-bg-secondary"
	},
	"timezones": func() []string { return validation.CommonTimezones },
	"firstName": func(name string) string {
		if i := strings.IndexByte(name, ' '); i > 0 {
			return name[:i]
		}
		return name
	},
}
