package handlers_test

import (
	"bytes"
	"fmt"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/nexusknox/receiptiq/internal/models"
	"github.com/nexusknox/receiptiq/internal/storage"
	"github.com/nexusknox/receiptiq/internal/testutil"
)

// multipartBody builds an upload form. An empty filename omits the file part.
func multipartBody(token, filename string, content []byte) (*bytes.Buffer, string) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if token != "" {
		mw.WriteField("csrf_token", token)
	}
	if filename != "" {
		fw, _ := mw.CreateFormFile("file", filename)
		fw.Write(content)
	}
	mw.Close()
	return &body, mw.FormDataContentType()
}

// upload submits the upload form like a browser would.
func (b *browser) upload(filename string, content []byte) response {
	b.t.Helper()
	body, ctype := multipartBody(b.csrfToken("/receipts/upload"), filename, content)
	req, _ := http.NewRequest(http.MethodPost, b.app.server.URL+"/receipts", body)
	req.Header.Set("Content-Type", ctype)
	return b.do(req)
}

var receiptPathRe = regexp.MustCompile(`^/receipts/(\d+)$`)

// mustUpload uploads a file and returns the new receipt's path.
func (b *browser) mustUpload(filename string, content []byte) string {
	b.t.Helper()
	res := b.upload(filename, content)
	if res.status != http.StatusSeeOther || !receiptPathRe.MatchString(res.location) {
		b.t.Fatalf("upload %s: %d %q\n%s", filename, res.status, res.location, res.body)
	}
	return res.location
}

// storedFiles lists the files under the storage directory, relative to it.
func (a *app) storedFiles(t *testing.T) []string {
	t.Helper()
	var out []string
	filepath.WalkDir(a.storageDir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(a.storageDir, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	return out
}

func registerAs(t *testing.T, a *app, name, email string) *browser {
	t.Helper()
	b := a.browser(t)
	form := url.Values{"display_name": {name}, "email": {email}, "password": {"secret123"},
		"confirm_password": {"secret123"}, "timezone": {"UTC"}}
	if res := b.post("/register", "/register", form); res.status != http.StatusSeeOther {
		t.Fatalf("register %s: %d", email, res.status)
	}
	return b
}

func TestUploadViewServeDelete(t *testing.T) {
	a := newApp(t)
	b := a.browser(t)
	b.register()
	content := testutil.PNG(30, 60)

	path := b.mustUpload("Supermarket 12 March.png", content)

	page := b.get(path)
	if page.status != http.StatusOK || !strings.Contains(page.body, "Supermarket 12 March.png") ||
		!strings.Contains(page.body, "Uploaded") || !strings.Contains(page.body, "Its text is being extracted") ||
		!strings.Contains(page.body, `src="`+path+`/file"`) {
		t.Fatalf("detail page: %d\n%s", page.status, page.body)
	}
	if list := b.get("/receipts"); !strings.Contains(list.body, `href="`+path+`"`) {
		t.Error("receipt missing from list")
	}
	if dash := b.get("/dashboard"); !strings.Contains(dash.body, `href="`+path+`"`) {
		t.Error("receipt missing from dashboard")
	}

	// Stored under a random key in the user's directory, never under the client name.
	stored := a.storedFiles(t)
	if len(stored) != 1 || !regexp.MustCompile(`^\d+/[0-9a-f]{32}$`).MatchString(stored[0]) {
		t.Fatalf("stored files: %v", stored)
	}

	file := b.get(path + "/file")
	if file.status != http.StatusOK || file.body != string(content) {
		t.Fatalf("file: %d (%d bytes)", file.status, len(file.body))
	}
	for header, want := range map[string]string{
		"Content-Type":           "image/png",
		"Content-Disposition":    `inline; filename="Supermarket 12 March.png"`,
		"X-Content-Type-Options": "nosniff",
		"Cache-Control":          "private, no-store",
	} {
		if got := file.header.Get(header); got != want {
			t.Errorf("%s = %q, want %q", header, got, want)
		}
	}
	if csp := file.header.Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") || !strings.Contains(csp, "default-src 'none'") {
		t.Errorf("file CSP %q", csp)
	}
	if dl := b.get(path + "/file?download=1"); !strings.HasPrefix(dl.header.Get("Content-Disposition"), "attachment;") {
		t.Errorf("download disposition %q", dl.header.Get("Content-Disposition"))
	}

	res := b.post(path, path+"/delete", nil)
	if res.status != http.StatusSeeOther || res.location != "/receipts" {
		t.Fatalf("delete: %d %q", res.status, res.location)
	}
	if page := b.get("/receipts"); !strings.Contains(page.body, "receipt was deleted") {
		t.Error("delete flash missing")
	}
	if res := b.get(path); res.status != http.StatusNotFound {
		t.Errorf("deleted receipt: %d", res.status)
	}
	if res := b.get(path + "/file"); res.status != http.StatusNotFound {
		t.Errorf("deleted receipt file: %d", res.status)
	}
	if files := a.storedFiles(t); len(files) != 0 {
		t.Errorf("file not removed from disk: %v", files)
	}
}

func TestUploadAllSupportedTypes(t *testing.T) {
	a := newApp(t)
	b := a.browser(t)
	b.register()
	webp := []byte("RIFF\x1a\x00\x00\x00WEBPVP8L\x0d\x00\x00\x00\x2f\x00\x00\x00\x10\x07\x10\x11\x11\x88\x88\xfe\x07\x00")
	cases := []struct {
		name        string
		content     []byte
		contentType string
		disposition string
	}{
		{"photo.jpg", testutil.JPEG(20, 20), "image/jpeg", "inline"},
		{"scan.png", testutil.PNG(20, 20), "image/png", "inline"},
		{"shot.webp", webp, "image/webp", "inline"},
		{"invoice.pdf", testutil.PDF(), "application/pdf", "attachment"},
	}
	for _, c := range cases {
		path := b.mustUpload(c.name, c.content)
		f := b.get(path + "/file")
		if f.body != string(c.content) || f.header.Get("Content-Type") != c.contentType ||
			!strings.HasPrefix(f.header.Get("Content-Disposition"), c.disposition+";") {
			t.Errorf("%s: type %q, disposition %q", c.name, f.header.Get("Content-Type"), f.header.Get("Content-Disposition"))
		}
	}
	if n := len(a.storedFiles(t)); n != len(cases) {
		t.Errorf("%d files stored", n)
	}
	if page := b.get("/receipts"); !strings.Contains(page.body, "4 receipts") {
		t.Error("list count wrong")
	}
}

func TestUploadRejectsInvalidFiles(t *testing.T) {
	a := newApp(t)
	b := a.browser(t)
	b.register()
	cases := []struct {
		name    string
		content []byte
		want    string
	}{
		{"", nil, "Choose a receipt file"},
		{"malware.exe", []byte("MZ\x90\x00"), "Only JPEG, PNG, WebP and PDF"},
		{"page.html", []byte("<html><script>alert(1)</script>"), "Only JPEG, PNG, WebP and PDF"},
		{"drawing.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), "Only JPEG, PNG, WebP and PDF"},
		{"fake.pdf", []byte("<script>alert(1)</script>"), "do not match"},
		{"fake.jpg", []byte("GIF89a......"), "do not match"},
		{"empty.png", []byte{}, "empty"},
		{"cut.jpg", testutil.JPEG(10, 10)[:30], "damaged"},
	}
	for _, c := range cases {
		res := b.upload(c.name, c.content)
		if res.status != http.StatusUnprocessableEntity || !strings.Contains(res.body, c.want) {
			t.Errorf("%q: %d, body lacks %q", c.name, res.status, c.want)
		}
	}
	if files := a.storedFiles(t); len(files) != 0 {
		t.Errorf("rejected uploads left files: %v", files)
	}
	if a.receipts.Count() != 0 {
		t.Error("rejected uploads created records")
	}
}

func TestUploadOverLimitIsRejected(t *testing.T) {
	a := newApp(t)
	b := a.browser(t)
	b.register()

	// Just over the limit: the body is read and the form explains the problem.
	res := b.upload("big.pdf", append(testutil.PDF(), bytes.Repeat([]byte("x"), testMaxUpload)...))
	if res.status != http.StatusRequestEntityTooLarge || !strings.Contains(res.body, "larger than the 64 KB upload limit") ||
		!strings.Contains(res.body, `enctype="multipart/form-data"`) {
		t.Fatalf("over limit: %d\n%s", res.status, res.body)
	}

	// Far beyond the limit plus multipart allowance: the body is cut off and
	// a friendly error page is shown instead of a CSRF failure.
	res = b.upload("huge.pdf", bytes.Repeat([]byte("x"), testMaxUpload+2<<20))
	if res.status != http.StatusRequestEntityTooLarge || !strings.Contains(res.body, "File too large") ||
		!strings.Contains(res.body, "64 KB") {
		t.Fatalf("oversize body: %d\n%s", res.status, res.body)
	}
	if files := a.storedFiles(t); len(files) != 0 {
		t.Errorf("oversize uploads left files: %v", files)
	}
}

func TestUploadRequiresCSRFToken(t *testing.T) {
	a := newApp(t)
	b := a.browser(t)
	b.register()
	b.get("/receipts/upload")
	body, ctype := multipartBody("", "receipt.pdf", testutil.PDF())
	req, _ := http.NewRequest(http.MethodPost, a.server.URL+"/receipts", body)
	req.Header.Set("Content-Type", ctype)
	if res := b.do(req); res.status != http.StatusForbidden || !strings.Contains(res.body, "Form expired") {
		t.Fatalf("upload without token: %d", res.status)
	}
	if files := a.storedFiles(t); len(files) != 0 {
		t.Errorf("forged upload stored: %v", files)
	}

	path := b.mustUpload("keep.pdf", testutil.PDF())
	if res := b.postRaw(path+"/delete", url.Values{}); res.status != http.StatusForbidden {
		t.Errorf("delete without token: %d", res.status)
	}
	if res := b.get(path); res.status != http.StatusOK {
		t.Error("receipt should survive a forged delete")
	}
}

func TestUploadFilenameIsSanitized(t *testing.T) {
	a := newApp(t)
	b := a.browser(t)
	b.register()
	path := b.mustUpload(`..\..\café "receipt".pdf`, testutil.PDF())
	dl := b.get(path + "/file")
	cd := dl.header.Get("Content-Disposition")
	if !strings.HasPrefix(cd, "attachment;") || strings.Contains(cd, "..") || strings.Contains(cd, `\`) {
		t.Errorf("Content-Disposition %q", cd)
	}
	if !strings.Contains(cd, "filename*=utf-8''caf%C3%A9%20%22receipt%22.pdf") {
		t.Errorf("non-ASCII name not encoded: %q", cd)
	}
	if page := b.get(path); !strings.Contains(page.body, "café &#34;receipt&#34;.pdf") {
		t.Error("cleaned name not shown")
	}
	// Stored names are server-generated keys only. (Checking for parts of
	// the client name would be flaky: random hex can contain "caf".)
	for _, f := range a.storedFiles(t) {
		if !storage.ValidKey(f) {
			t.Errorf("client name used on disk: %s", f)
		}
	}
}

func TestReceiptsAreOwnerOnly(t *testing.T) {
	a := newApp(t)
	alice := registerAs(t, a, "Alice", "alice@example.com")
	bob := registerAs(t, a, "Bob", "bob@example.com")

	path := alice.mustUpload("alice-private.png", testutil.PNG(5, 5))

	for _, p := range []string{path, path + "/file", path + "/file?download=1"} {
		if res := bob.get(p); res.status != http.StatusNotFound || strings.Contains(res.body, "alice-private") {
			t.Errorf("GET %s as bob: %d", p, res.status)
		}
	}
	if res := bob.post("/receipts", path+"/delete", nil); res.status != http.StatusNotFound {
		t.Errorf("POST delete as bob: %d", res.status)
	}
	// A receipt that does not exist looks the same as someone else's.
	if res := bob.post("/receipts", "/receipts/999999/delete", nil); res.status != http.StatusNotFound {
		t.Errorf("POST delete missing: %d", res.status)
	}
	if list := bob.get("/receipts"); strings.Contains(list.body, "alice-private") {
		t.Error("bob sees alice's receipt in his list")
	}
	if dash := bob.get("/dashboard"); strings.Contains(dash.body, "alice-private") {
		t.Error("bob sees alice's receipt on his dashboard")
	}

	if page := alice.get(path); page.status != http.StatusOK {
		t.Errorf("alice's receipt: %d", page.status)
	}
	if len(a.storedFiles(t)) != 1 || a.receipts.Count() != 1 {
		t.Error("alice's receipt was removed")
	}
}

func TestReceiptListFiltersAndPages(t *testing.T) {
	a := newApp(t)
	b := a.browser(t)
	b.register()
	var paths []string
	for i := 0; i < 22; i++ {
		paths = append(paths, b.mustUpload(fmt.Sprintf("shop-%02d.pdf", i), testutil.PDF()))
	}
	failedID := receiptPathRe.FindStringSubmatch(paths[3])[1]
	var id int64
	fmt.Sscan(failedID, &id)
	a.receipts.SetStatus(id, models.ReceiptFailed, "Could not read the receipt")

	first := b.get("/receipts")
	if !strings.Contains(first.body, "22 receipts") || !strings.Contains(first.body, "Page 1 of 2") ||
		!strings.Contains(first.body, `href="/receipts?page=2"`) || strings.Contains(first.body, `href="`+paths[0]+`"`) {
		t.Errorf("first page wrong")
	}
	second := b.get("/receipts?page=2")
	if !strings.Contains(second.body, `href="`+paths[0]+`"`) || !strings.Contains(second.body, "Page 2 of 2") {
		t.Errorf("second page wrong")
	}

	failed := b.get("/receipts?status=failed")
	if !strings.Contains(failed.body, "1 receipt matches your filters") || !strings.Contains(failed.body, `href="`+paths[3]+`"`) ||
		strings.Contains(failed.body, `href="`+paths[4]+`"`) {
		t.Errorf("status filter wrong")
	}
	if page := b.get(paths[3]); !strings.Contains(page.body, "Could not read the receipt") || !strings.Contains(page.body, "Failed") {
		t.Error("failure message not shown")
	}
	search := b.get("/receipts?q=SHOP-07")
	if !strings.Contains(search.body, `href="`+paths[7]+`"`) || strings.Contains(search.body, `href="`+paths[8]+`"`) {
		t.Errorf("search wrong")
	}
	if none := b.get("/receipts?q=nothing"); none.status != http.StatusOK || !strings.Contains(none.body, "No receipts match") {
		t.Errorf("empty search: %d", none.status)
	}
	// Junk parameters are tolerated.
	if res := b.get("/receipts?page=abc&status=%3Cscript%3E"); res.status != http.StatusOK || strings.Contains(res.body, "<script>") {
		t.Errorf("junk params: %d", res.status)
	}
	if dash := b.get("/dashboard"); !strings.Contains(dash.body, `href="/receipts?status=failed"`) {
		t.Error("dashboard status summary missing")
	}
}

func TestReceiptPagesRequireLogin(t *testing.T) {
	a := newApp(t)
	owner := a.browser(t)
	owner.register()
	path := owner.mustUpload("a.pdf", testutil.PDF())

	anon := a.browser(t)
	for _, p := range []string{"/receipts", "/receipts/upload", path, path + "/file"} {
		if res := anon.get(p); res.status != http.StatusSeeOther || !strings.HasPrefix(res.location, "/login") {
			t.Errorf("%s: %d %q", p, res.status, res.location)
		}
	}
	if res := owner.get("/receipts/abc"); res.status != http.StatusNotFound {
		t.Errorf("non-numeric id: %d", res.status)
	}
	if res := owner.get("/receipts/0/file"); res.status != http.StatusNotFound {
		t.Errorf("zero id: %d", res.status)
	}
}
