package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
	"github.com/abjelosevic88/pocket-homelab-notes/internal/config"
	"github.com/abjelosevic88/pocket-homelab-notes/internal/store"
)

// fakeLinkCore answers introspection for link tokens pcx_<scope>_<name>:
// "rec" is pocket:records (Pocket Insights), "exp" move:export.
func fakeLinkCore(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/auth/introspect" {
			_ = json.NewEncoder(w).Encode(map[string]any{})
			return
		}
		var in struct{ Token string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		parts := strings.Split(in.Token, "_")
		if len(parts) != 3 {
			_ = json.NewEncoder(w).Encode(map[string]any{"active": false})
			return
		}
		scope := map[string]string{"rec": core.ScopeRecords, "exp": core.ScopeMoveExport}[parts[1]]
		_ = json.NewEncoder(w).Encode(map[string]any{
			"active": true, "kind": "delegated", "scope": scope, "audience": "notes", "iss": "https://core.test",
			"exp":  time.Now().Add(time.Hour).Unix(),
			"user": map[string]any{"sub": "sub-" + parts[2], "email": parts[2] + "@example.com", "name": parts[2]},
			"app":  map[string]any{"id": 7, "slug": "insights", "name": "Pocket Insights"},
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

const recordsSecretBody = "the private text of this note never crosses"

// The records route (pocket:records) lists the person's own notes cut down to
// titles, folders, tags, dates and counts: never the text, an attachment's
// name or where it is kept, and nothing of another person.
func TestRecordsContract(t *testing.T) {
	coreSrv := fakeLinkCore(t)
	h := newHarnessWith(t, func(c *config.Config) { c.CoreURL = coreSrv.URL })
	_, aTok := h.user("alice@example.com")
	_, bTok := h.user("bob@example.com")

	seed := []map[string]any{
		{"title": "Pick a database for the shop", "category": "Work/Decisions", "content": "# Pick a database for the shop\n\n" + recordsSecretBody + " #decision #shop\n\n- [x] compare\n- [ ] write it up\n\n![receipt-scan-alice](.attachments.1/receipt-scan-alice.png)\n[offer-letter-alice](.attachments.1/offer-letter-alice.pdf)\nSee [[Garden ideas]] and [web](https://example.com/x.zip)."},
		{"title": "Garden ideas", "category": "Ideas", "content": "# Garden ideas\n\nRaised beds by the fence #garden #idea\n"},
		{"title": "Shopping", "category": "", "content": "# Shopping\n\n- [ ] apples\n- [ ] bread\n"},
	}
	for _, n := range seed {
		if c := h.do(aTok, "POST", "/api/v1/notes", n, nil); c != 201 {
			t.Fatalf("create: %d", c)
		}
	}
	if c := h.do(bTok, "POST", "/api/v1/notes", map[string]any{"title": "Bob only", "category": "Bob", "content": "# Bob only\nbob's words #bob"}, nil); c != 201 {
		t.Fatalf("create bob: %d", c)
	}
	var mine []store.Note
	h.do(aTok, "GET", "/api/v1/notes", nil, &mine)
	for _, n := range mine {
		if n.Title == "Garden ideas" {
			if c := h.do(aTok, "PUT", "/api/v1/notes/"+itoa(n.ID), map[string]any{"pinned": true, "favorite": true}, nil); c != 200 {
				t.Fatalf("pin: %d", c)
			}
		}
	}

	// as alice (a pocket:records link token acting for her)
	code, raw := h.fetch("pcx_rec_alice", core.RecordsPath)
	if code != 200 {
		t.Fatalf("records with pocket:records: %d %s", code, raw)
	}
	var out struct {
		Format   string         `json:"format"`
		Filtered bool           `json:"filtered"`
		Full     bool           `json:"full"`
		Meta     map[string]any `json:"meta"`
		Changes  []struct {
			Kind   string         `json:"kind"`
			ID     string         `json:"id"`
			Record map[string]any `json:"record"`
		} `json:"changes"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out.Format != "pocket-records/1" || !out.Filtered || !out.Full || out.Meta["schema_version"] != "1" || out.Meta["app"] != "pocket-notes" {
		t.Fatalf("header %s", raw)
	}
	if len(out.Changes) != 3 {
		t.Fatalf("want alice's 3 notes, got %d: %s", len(out.Changes), raw)
	}
	seen := map[string]bool{}
	var titles []string
	for _, c := range out.Changes {
		if c.Kind != "note" {
			t.Fatalf("kind %q", c.Kind)
		}
		titles = append(titles, c.Record["title"].(string))
		for _, p := range core.RecordPaths(c.Record) {
			seen[p] = true
		}
	}
	for _, f := range noteRecordFields {
		if !seen[f] {
			t.Errorf("listed field %q is in no record", f)
		}
	}
	sort.Strings(titles)
	if strings.Join(titles, "|") != "Garden ideas|Pick a database for the shop|Shopping" {
		t.Errorf("titles %v", titles)
	}
	for _, bad := range []string{recordsSecretBody, "receipt-scan-alice", "offer-letter-alice", ".attachments", "example.com/x.zip", "Bob only", "bob's words", `"content"`, `"path"`, `"excerpt"`, "apples"} {
		if strings.Contains(string(raw), bad) {
			t.Errorf("%q crossed: %s", bad, raw)
		}
	}
	for _, c := range out.Changes {
		if c.Record["title"] == "Pick a database for the shop" {
			atts, _ := c.Record["attachments"].([]any)
			if len(atts) != 2 || c.Record["folder"] != "Work/Decisions" {
				t.Errorf("record %v", c.Record)
			}
			if m := atts[0].(map[string]any)["mime"]; m != "image/png" {
				t.Errorf("mime %v", m)
			}
		}
	}
	if p := os.Getenv("RECORDS_FIXTURE"); p != "" {
		if err := os.WriteFile(p, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// the scopes: pocket:records reaches this route only, move:export does not reach it
	for _, c := range []struct {
		tok, method, path string
		want              int
	}{
		{"pcx_rec_alice", "GET", "/api/v1/export.zip", 403},
		{"pcx_rec_alice", "GET", core.PortablePath, 403},
		{"pcx_rec_alice", "GET", "/api/v1/notes", 403},
		{"pcx_rec_alice", "POST", core.RecordsPath, 403},
		{"pcx_exp_alice", "GET", core.RecordsPath, 403},
		{"pcx_exp_alice", "GET", "/api/v1/export.zip", 200},
	} {
		if code, _ := h.fetch2(c.tok, c.method, c.path); code != c.want && !(c.want == 403 && code == 405) {
			t.Errorf("%s %s with %s: %d, want %d", c.method, c.path, c.tok, code, c.want)
		}
	}
	// the manifest offers the scope
	found := false
	for _, o := range linkOffers {
		found = found || o.Scope == core.ScopeRecords
	}
	if !found {
		t.Error("pocket:records is not offered")
	}
}

func (h *harness) fetch2(tok, method, p string) (int, []byte) {
	h.t.Helper()
	if method == "GET" {
		return h.fetch(tok, p)
	}
	return h.do(tok, method, p, map[string]any{}, nil), nil
}

func TestNoteAttachments(t *testing.T) {
	got := noteAttachments("![a](img/a.JPG) [b](<b.pdf>) [n](other.md) [w](https://x.test/y.png) [m](mailto:a@b.c) [[Wiki]] ![a again](img/a.JPG) [x](/note/3) [h](f.heic#p)")
	var ms []string
	for _, a := range got {
		ms = append(ms, a.Mime)
	}
	if strings.Join(ms, ",") != "image/jpeg,application/pdf,image/heic" {
		t.Fatalf("%v", ms)
	}
}
