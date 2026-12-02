package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

// The offline helper and the pages are always checked again; the hashed files are kept for good.
func TestOfflineHelperIsAlwaysChecked(t *testing.T) {
	h := newHarness(t)
	h.s.webFS = fstest.MapFS{
		"index.html":           {Data: []byte("<html>app</html>")},
		"editor.html":          {Data: []byte("<html>editor</html>")},
		"sw.js":                {Data: []byte("// helper")},
		"assets/app-1.js":      {Data: []byte("x")},
		"manifest.webmanifest": {Data: []byte("{}")},
	}
	for path, want := range map[string]string{
		"/sw.js":           "no-cache",
		"/editor.html":     "no-cache",
		"/note/12":         "no-cache",
		"/assets/app-1.js": "public, max-age=31536000, immutable",
	} {
		rec := httptest.NewRecorder()
		h.s.handleSPA(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d", path, rec.Code)
		}
		if got := rec.Header().Get("Cache-Control"); got != want {
			t.Errorf("%s: Cache-Control %q, want %q", path, got, want)
		}
	}
}
