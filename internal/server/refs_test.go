package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/abjelosevic88/pocket-homelab-notes/internal/config"
	"github.com/abjelosevic88/pocket-homelab-notes/internal/store"
)

type refsCall struct {
	Method string
	User   string
	URI    string
	Title  string
	To     []string
}

// fakeRefsCore records what Notes tells Core about links and answers
// "Linked from" with one item.
type fakeRefsCore struct {
	*httptest.Server
	mu    sync.Mutex
	calls []refsCall
	fail  bool
}

func newFakeRefsCore(t *testing.T) *fakeRefsCore {
	f := &fakeRefsCore{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/refs" && r.Method == http.MethodPut:
			var in struct {
				User string `json:"user"`
				From struct{ URI, Title string }
				To   []string `json:"to"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			f.mu.Lock()
			fail := f.fail
			f.calls = append(f.calls, refsCall{Method: "PUT", User: in.User, URI: in.From.URI, Title: in.From.Title, To: in.To})
			f.mu.Unlock()
			if fail {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = io.WriteString(w, `{"error":"down"}`)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"to": in.To})
		case r.URL.Path == "/api/v1/refs" && r.Method == http.MethodDelete:
			f.mu.Lock()
			f.calls = append(f.calls, refsCall{Method: "DELETE", User: r.URL.Query().Get("user"), URI: r.URL.Query().Get("uri")})
			f.mu.Unlock()
			_, _ = io.WriteString(w, `{}`)
		case r.URL.Path == "/api/v1/refs/backlinks":
			_, _ = io.WriteString(w, `[{"uri":"pocket://tasks/task/7","app":"tasks","app_name":"Pocket Tasks","kind":"task","title":"Pay rent","url":"https://tasks.example/?task=7","updated_at":"2026-11-28T10:00:00Z"}]`)
		default:
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeRefsCore) got() []refsCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]refsCall(nil), f.calls...)
}

func (f *fakeRefsCore) reset() {
	f.mu.Lock()
	f.calls = nil
	f.mu.Unlock()
}

// waitRefs waits until the queue is empty and the worker had time to send.
func waitRefs(t *testing.T, h *harness, f *fakeRefsCore, want int) []refsCall {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if c := f.got(); len(c) >= want && !h.s.refsPending() {
			time.Sleep(20 * time.Millisecond)
			return f.got()
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("waited for %d refs calls, got %+v", want, f.got())
	return nil
}

// Saving a note tells Core what it points to (title + text, through
// FindLinks); a save that changes neither sends nothing; trashing forgets it.
func TestNoteRefsOnSave(t *testing.T) {
	f := newFakeRefsCore(t)
	h := newHarnessWith(t, func(c *config.Config) { c.CoreURL = f.URL })
	_, tok := h.user("alice@example.com")

	var n store.Note
	body := "Receipt: https://files.example/f/12 and pocket://tasks/task/7."
	if code := h.do(tok, "POST", "/api/v1/notes", map[string]any{"title": "Rent", "content": body}, &n); code != 201 && code != 200 {
		t.Fatalf("create: %d", code)
	}
	calls := waitRefs(t, h, f, 1)
	c := calls[len(calls)-1]
	if c.Method != "PUT" || c.User != "alice@example.com" || c.URI != "pocket://notes/note/"+itoa(n.ID) || c.Title != "Rent" ||
		strings.Join(c.To, " ") != "https://files.example/f/12 pocket://tasks/task/7" {
		t.Fatalf("set refs on create: %+v", calls)
	}

	// Same links, same title: nothing new to say.
	f.reset()
	if code := h.do(tok, "PUT", "/api/v1/notes/"+itoa(n.ID), map[string]any{"content": body + "\n\nMore words."}, nil); code != 200 {
		t.Fatalf("update: %d", code)
	}
	time.Sleep(150 * time.Millisecond)
	if c := f.got(); len(c) != 0 {
		t.Fatalf("unchanged links were sent again: %+v", c)
	}

	// A link removed: Core hears the new list.
	if code := h.do(tok, "PUT", "/api/v1/notes/"+itoa(n.ID), map[string]any{"content": "Only pocket://tasks/task/7 now"}, nil); code != 200 {
		t.Fatalf("update: %d", code)
	}
	calls = waitRefs(t, h, f, 1)
	if c := calls[len(calls)-1]; c.Method != "PUT" || strings.Join(c.To, " ") != "pocket://tasks/task/7" {
		t.Fatalf("set refs on update: %+v", calls)
	}

	// "Linked from" for the open note comes from Core, for the signed-in person.
	var bl struct {
		Items []struct{ Title, AppName string }
	}
	if code := h.do(tok, "GET", "/api/v1/pocket/backlinks?kind=note&id="+itoa(n.ID), nil, &bl); code != 200 || len(bl.Items) != 1 || bl.Items[0].Title != "Pay rent" {
		t.Fatalf("backlinks: %d %+v", code, bl)
	}
	if code := h.do("", "GET", "/api/v1/pocket/backlinks?kind=note&id="+itoa(n.ID), nil, nil); code != 401 {
		t.Fatalf("backlinks without sign-in: %d", code)
	}

	// To the trash: Core forgets the note.
	f.reset()
	if code := h.do(tok, "DELETE", "/api/v1/notes/"+itoa(n.ID), nil, nil); code != 200 && code != 204 {
		t.Fatalf("delete: %d", code)
	}
	calls = waitRefs(t, h, f, 1)
	if c := calls[len(calls)-1]; c.Method != "DELETE" || c.URI != "pocket://notes/note/"+itoa(n.ID) || c.User != "alice@example.com" {
		t.Fatalf("drop refs on trash: %+v", calls)
	}
}

// The one-time walk over existing notes sends each note with links once, and
// is remembered per person; a failed walk is tried again.
func TestNoteRefsBackfillOnce(t *testing.T) {
	refsBackfillPause = 0
	t.Cleanup(func() { refsBackfillPause = 100 * time.Millisecond })
	f := newFakeRefsCore(t)
	h := newHarnessWith(t, func(c *config.Config) { c.CoreURL = f.URL })
	alice, _ := h.user("alice@example.com")
	ctx := context.Background()

	// Notes already in the index (as after an upgrade): straight into the store,
	// so no save sends anything.
	for i, content := range []string{"see https://photos.example/p/3", "no links here", "pocket://files/file/9"} {
		n := &store.Note{UserID: alice.ID, Path: "n" + itoa(int64(i)) + ".md", Title: "n" + itoa(int64(i)), Content: content}
		if err := h.st.InsertNote(ctx, n, 0); err != nil {
			t.Fatal(err)
		}
	}

	f.mu.Lock()
	f.fail = true
	f.mu.Unlock()
	h.s.backfillRefs(ctx)
	if h.st.UserSetting(ctx, alice.ID, refsBackfillKey) != "" {
		t.Fatal("a failed walk was marked done")
	}
	f.mu.Lock()
	f.fail = false
	f.mu.Unlock()
	f.reset()

	h.s.backfillRefs(ctx)
	calls := f.got()
	if len(calls) != 2 {
		t.Fatalf("backfill sent %d notes, want the 2 with links: %+v", len(calls), calls)
	}
	for _, c := range calls {
		if c.Method != "PUT" || c.User != "alice@example.com" || len(c.To) != 1 {
			t.Fatalf("backfill call %+v", c)
		}
	}
	if h.st.UserSetting(ctx, alice.ID, refsBackfillKey) == "" {
		t.Fatal("backfill not remembered")
	}

	f.reset()
	h.s.backfillRefs(ctx)
	if c := f.got(); len(c) != 0 {
		t.Fatalf("backfill ran again: %+v", c)
	}
}
