package server

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
	"github.com/abjelosevic88/pocket-homelab-notes/internal/store"
)

// Cross-app links (Core docs/refs.md). After every save a note tells Core
// which items in other Pocket apps it points to (pocket:// addresses and the
// web addresses of their items, picked out of the title and text), so those
// items list the note under "Linked from"; a note that goes to the trash is
// forgotten (its page no longer opens). A restored note says its links again
// when it is indexed back. All of it is best effort: a failure only makes
// "Linked from" lag until the note is saved again.

const refsBackfillKey = "pocket_refs_backfill"

// refsBackfillPause spaces the one-time walk over a person's notes so Core
// is never flooded (tests make it 0).
var refsBackfillPause = 100 * time.Millisecond

func noteURI(id int64) string { return core.URI("notes", "note", strconv.FormatInt(id, 10)) }

// noteLinks are the addresses a note points to and a key that changes when
// they or its title do.
func noteLinks(n *store.Note) (to []string, key string) {
	to = core.FindLinks(n.Title + "\n" + n.Content)
	return to, n.Title + "\x00" + strings.Join(to, "\n")
}

type refJob struct {
	uid   int64
	title string
	to    []string
	key   string
	drop  bool
}

// refsQueue sends one note's links at a time, in order, newest wish per note
// winning, and skips saves that changed neither the links nor the title.
type refsQueue struct {
	once sync.Once
	mu   sync.Mutex
	want map[int64]refJob
	sent map[int64]string
	wake chan struct{}
}

func (q *refsQueue) init() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.want == nil {
		q.want, q.sent, q.wake = map[int64]refJob{}, map[int64]string{}, make(chan struct{}, 1)
	}
}

func (q *refsQueue) markSent(id int64, key string) {
	q.init()
	q.mu.Lock()
	q.sent[id] = key
	q.mu.Unlock()
}

// noteRefs queues telling Core what the saved note points to.
func (s *Server) noteRefs(n *store.Note) {
	if !s.core.Configured() || n == nil || n.ID <= 0 || n.UserID <= 0 {
		return
	}
	to, key := noteLinks(n)
	s.queueRefs(n.ID, refJob{uid: n.UserID, title: n.Title, to: to, key: key})
}

// dropNoteRefs queues forgetting a note that left (trash, gone from storage).
func (s *Server) dropNoteRefs(uid, id int64) {
	if !s.core.Configured() || id <= 0 || uid <= 0 {
		return
	}
	s.queueRefs(id, refJob{uid: uid, drop: true})
}

func (s *Server) queueRefs(id int64, j refJob) {
	q := &s.refs
	q.init()
	q.mu.Lock()
	if _, pending := q.want[id]; !pending && !j.drop && q.sent[id] == j.key {
		q.mu.Unlock()
		return
	}
	q.want[id] = j
	q.mu.Unlock()
	q.once.Do(func() { go s.refsWorker() })
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (s *Server) refsWorker() {
	q := &s.refs
	for range q.wake {
		for {
			q.mu.Lock()
			var id int64
			var j refJob
			found := false
			for k, v := range q.want {
				id, j, found = k, v, true
				break
			}
			if found {
				delete(q.want, id)
			}
			q.mu.Unlock()
			if !found {
				break
			}
			s.sendRefs(id, j)
		}
	}
}

func (s *Server) sendRefs(id int64, j refJob) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	email := s.userEmail(ctx, j.uid)
	if email == "" {
		return
	}
	q := &s.refs
	if j.drop {
		q.mu.Lock()
		delete(q.sent, id)
		q.mu.Unlock()
		if err := s.core.DropRefs(ctx, email, noteURI(id)); err != nil {
			s.log.Debug("pocket core: forget note links", "note", id, "err", err)
		}
		return
	}
	if _, err := s.core.SetRefs(ctx, email, core.RefFrom{URI: noteURI(id), Title: j.title}, j.to); err != nil {
		s.log.Debug("pocket core: note links", "note", id, "err", err)
		return
	}
	q.markSent(id, j.key)
}

// refsPending reports whether links are still waiting to be sent (tests).
func (s *Server) refsPending() bool {
	q := &s.refs
	q.init()
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.want) > 0
}

// backfillRefs tells Core, once per person, what their existing notes point
// to. It runs after each registration with Core and skips everyone already
// done; a person whose walk failed (Core away, Core too old) is tried again
// at the next registration.
func (s *Server) backfillRefs(ctx context.Context) {
	if !s.core.Configured() || !s.refsBackfilling.CompareAndSwap(false, true) {
		return
	}
	defer s.refsBackfilling.Store(false)
	for _, uid := range s.store.UserIDs(ctx) {
		if ctx.Err() != nil {
			return
		}
		if s.store.UserSetting(ctx, uid, refsBackfillKey) != "" {
			continue
		}
		email := s.userEmail(ctx, uid)
		if email == "" {
			continue
		}
		notes, err := s.store.ListNotes(ctx, uid, store.NoteFilter{Content: true, Sort: "plain"})
		if err != nil {
			continue
		}
		sent, ok := 0, true
		for i := range notes {
			n := &notes[i]
			if n.UserID != uid {
				continue
			}
			to, key := noteLinks(n)
			if len(to) == 0 {
				continue
			}
			if _, err := s.core.SetRefs(ctx, email, core.RefFrom{URI: noteURI(n.ID), Title: n.Title}, to); err != nil {
				s.log.Warn("pocket core: note links backfill stopped, trying again later", "user", uid, "err", err)
				ok = false
				break
			}
			s.refs.markSent(n.ID, key)
			sent++
			if refsBackfillPause > 0 {
				select {
				case <-ctx.Done():
					return
				case <-time.After(refsBackfillPause):
				}
			}
		}
		if ok {
			_ = s.store.SetUserSetting(ctx, uid, refsBackfillKey, store.Now())
			if sent > 0 {
				s.log.Info("pocket core: told Core what existing notes link to", "user", uid, "notes", sent)
			}
		}
	}
}

// backlinksEmail names the signed-in person for "Linked from".
func backlinksEmail(r *http.Request) string {
	if u := userFrom(r.Context()); u != nil {
		return u.Email
	}
	return ""
}
