package console_test

import (
	"compress/gzip"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/harehare/marquire/internal/console"
)

func get(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	console.Handler().ServeHTTP(rec, httptest.NewRequest("GET", path, nil))

	return rec
}

// built skips a test when web/ holds no build (`make console`): the files are build output and
// are not in git.
func built(t *testing.T) string {
	t.Helper()

	rec := get(t, "/")
	if rec.Code == http.StatusServiceUnavailable {
		t.Skip("the console is not built: run `make console`")
	}

	return rec.Body.String()
}

// assets are the scripts and styles the page loads.
func assets(t *testing.T, index string) []string {
	t.Helper()

	var out []string

	for _, m := range regexp.MustCompile(`(?:src|href)="(/assets/[^"]+)"`).FindAllStringSubmatch(index, -1) {
		out = append(out, m[1])
	}

	if len(out) == 0 {
		t.Fatal("index.html loads no assets")
	}

	return out
}

func TestServesTheAppWithAStrictPolicy(t *testing.T) {
	index := built(t)

	for _, p := range append(assets(t, index), "/", "/logo.svg") {
		rec := get(t, p)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d", p, rec.Code)
		}

		csp := rec.Header().Get("Content-Security-Policy")
		for _, want := range []string{"default-src 'none'", "script-src 'self'", "style-src 'self'", "frame-ancestors 'none'"} {
			if !strings.Contains(csp, want) {
				t.Errorf("%s: CSP %q lacks %q", p, csp, want)
			}
		}

		if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: no nosniff", p)
		}
	}
}

// The policy forbids inline code, so the page must not contain any.
func TestPageHasNoInlineCode(t *testing.T) {
	index := built(t)
	if strings.Contains(index, "onclick=") || strings.Contains(index, "style=") {
		t.Error("index.html has inline handlers or styles")
	}

	for _, m := range regexp.MustCompile(`<script[^>]*>`).FindAllString(index, -1) {
		if !strings.Contains(m, "src=") {
			t.Errorf("inline script: %s", m)
		}
	}

	if regexp.MustCompile(`(?s)<style`).MatchString(index) {
		t.Error("inline <style>")
	}
}

// API data must never be written as markup, and nothing may run text as code. The check reads the
// console's own source: the built bundle holds React's own use of these names.
func TestSourceNeverWritesMarkupOrRunsText(t *testing.T) {
	bad := []string{"dangerouslySetInnerHTML", "innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval(", "new Function(", " confirm(", "window.confirm("}

	err := filepath.WalkDir("ui/src", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !regexp.MustCompile(`\.tsx?$`).MatchString(p) || strings.HasSuffix(p, ".test.ts") || strings.HasSuffix(p, ".test.tsx") {
			return err
		}

		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}

		for _, w := range bad {
			if strings.Contains(string(b), w) {
				t.Errorf("%s uses %s", p, w)
			}
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Screens have real paths, so a reload or a pasted link must get the page; a missing file is a 404,
// and the page refers to its files by absolute path so it works under /databases/<id>.
func TestScreenPathsServeThePage(t *testing.T) {
	index := built(t)

	for _, p := range []string{"/databases", "/databases/0b9e", "/usage", "/settings/tokens", "/settings/organization", "/tokens", "/login", "/status"} {
		rec := get(t, p)
		if rec.Code != http.StatusOK || rec.Body.String() != index {
			t.Errorf("%s: %d, not the page", p, rec.Code)
		}
	}

	if rec := get(t, "/missing.js"); rec.Code != http.StatusNotFound {
		t.Errorf("/missing.js: %d", rec.Code)
	}

	for _, a := range assets(t, index) {
		if !strings.HasPrefix(a, "/") {
			t.Errorf("asset %s is not an absolute path", a)
		}
	}
}

func TestUnbuiltConsoleSaysSo(t *testing.T) {
	if get(t, "/").Code == http.StatusOK {
		t.Skip("the console is built")
	}

	if rec := get(t, "/databases"); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "make console") {
		t.Errorf("unbuilt console: %d %q", rec.Code, rec.Body)
	}
}

// The operator's settings reach the page as data, and only what Options holds.
func TestConfigNamesTheExternalStatusPage(t *testing.T) {
	for url, want := range map[string]string{"": `{}`, "https://status.example.com": `{"status_url":"https://status.example.com"}`} {
		rec := httptest.NewRecorder()
		console.Handler(console.Options{StatusURL: url}).ServeHTTP(rec, httptest.NewRequest("GET", "/config.json", nil))

		if rec.Code != http.StatusOK || rec.Body.String() != want {
			t.Errorf("%q: %d %s", url, rec.Code, rec.Body)
		}
	}
}

// A script has a hash in its name, so a browser keeps it; the page is asked for each time, and is
// not sent again while it is the same.
func TestFilesAreCompressedAndCached(t *testing.T) {
	index := built(t)
	ask := func(path string, hdr ...string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", path, nil)
		for i := 0; i+1 < len(hdr); i += 2 {
			req.Header.Set(hdr[i], hdr[i+1])
		}

		rec := httptest.NewRecorder()
		console.Handler().ServeHTTP(rec, req)

		return rec
	}

	for _, p := range append(assets(t, index), "/") {
		plain, small := ask(p), ask(p, "Accept-Encoding", "br, gzip;q=0.8", "Range", "bytes=0-9")
		if small.Code != 200 || small.Header().Get("Content-Encoding") != "gzip" || small.Header().Get("Vary") != "Accept-Encoding" || small.Body.Len() >= plain.Body.Len() {
			t.Errorf("%s: %d, %d of %d bytes, %v", p, small.Code, small.Body.Len(), plain.Body.Len(), small.Header())
			continue
		}

		if small.Header().Get("Content-Type") != plain.Header().Get("Content-Type") {
			t.Errorf("%s: type %q when compressed", p, small.Header().Get("Content-Type"))
		}

		z, err := gzip.NewReader(small.Body)
		if err != nil {
			t.Fatal(err)
		}

		if b, err := io.ReadAll(z); err != nil || string(b) != plain.Body.String() {
			t.Errorf("%s: unpacks to something else (%v)", p, err)
		}

		if rec := ask(p, "Accept-Encoding", "gzip;q=0"); rec.Header().Get("Content-Encoding") != "" {
			t.Errorf("%s: compressed for a caller that refuses it", p)
		}

		if rec := ask(p, "If-None-Match", plain.Header().Get("ETag")); rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
			t.Errorf("%s: %d for a file the caller has", p, rec.Code)
		}

		if kept := strings.Contains(plain.Header().Get("Cache-Control"), "immutable"); kept != (p != "/") {
			t.Errorf("%s: Cache-Control %q", p, plain.Header().Get("Cache-Control"))
		}
	}

	if rec := ask("/assets/gone.js"); rec.Code != http.StatusNotFound || strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
		t.Errorf("a missing asset: %d %v", rec.Code, rec.Header())
	}
}
