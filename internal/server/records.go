package server

import (
	"mime"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
	"github.com/abjelosevic88/pocket-homelab-notes/internal/store"
)

// Listed fields only (pocket:records, docs/records.md in pocket-homelab-core):
// what a reader that only analyses (Pocket Insights) may read of a person's
// notes. The SDK sends every note cut down to noteRecordFields: titles,
// folders, tags, dates and counts. The text of a note, the names and
// contents of its attachments and where its files live never leave the app.

// noteRecordFields is the allowlist for a note.
var noteRecordFields = []string{
	"id", "title", "folder", "tags[]", "created_at", "updated_at",
	"words", "tasks_open", "tasks_done", "pinned", "favorite", "attachments[].mime",
}

// records is the route's declaration; its Kinds are filled per server
// (s.recordsRoute), the package value serves linkAllows and the manifest.
var records = &core.Records{
	Schema: "1",
	Meta: func(*http.Request) (map[string]any, error) {
		return map[string]any{"app": "pocket-notes", "version": Version}, nil
	},
	Kinds: []core.RecordKind{{Kind: "note", Fields: noteRecordFields}},
}

// noteRecord is one note as the records route lists it (before the SDK cuts
// it down to the allowlist).
type noteRecord struct {
	ID          int64          `json:"id"`
	Title       string         `json:"title"`
	Folder      string         `json:"folder"` // "" = the top of the notes folder
	Tags        []string       `json:"tags"`
	CreatedAt   string         `json:"created_at"`
	UpdatedAt   string         `json:"updated_at"`
	Words       int            `json:"words"`
	TasksOpen   int            `json:"tasks_open"`
	TasksDone   int            `json:"tasks_done"`
	Pinned      bool           `json:"pinned"`
	Favorite    bool           `json:"favorite"`
	Attachments []recordAttach `json:"attachments"`
}

// recordAttach is one file a note links to: only its type is listed.
type recordAttach struct {
	Mime string `json:"mime"`
}

// recordsRoute is records with this server's listing.
func (s *Server) recordsRoute() *core.Records {
	rs := *records
	rs.Kinds = []core.RecordKind{{Kind: "note", Fields: noteRecordFields, List: s.listNoteRecords}}
	return &rs
}

// listNoteRecords lists the person's own notes (the same ones /api/v1/notes
// and the export hold; notes shared with them stay their owner's).
func (s *Server) listNoteRecords(r *http.Request) (map[string]any, error) {
	notes, err := s.store.ListNotes(r.Context(), me(r), store.NoteFilter{Sort: "plain", Content: true})
	if err != nil {
		return nil, err
	}
	out := make(map[string]any, len(notes))
	for _, n := range notes {
		tags := n.Tags
		if tags == nil {
			tags = []string{}
		}
		out[strconv.FormatInt(n.ID, 10)] = noteRecord{ID: n.ID, Title: n.Title, Folder: n.Category, Tags: tags,
			CreatedAt: n.CreatedAt, UpdatedAt: n.UpdatedAt, Words: n.Words, TasksOpen: n.TasksOpen, TasksDone: n.TasksDone,
			Pinned: n.Pinned, Favorite: n.Favorite, Attachments: noteAttachments(n.Content)}
	}
	return out, nil
}

// fileLinkRe finds Markdown links and pictures: [label](target) / ![label](target).
var fileLinkRe = regexp.MustCompile(`\]\(<?([^()\s<>]+)>?(?:\s+"[^"]*")?\)`)

// noteAttachments lists the files a note keeps with it (relative links to a
// file that is not another note), by type only: the name and the place never
// leave the app.
func noteAttachments(content string) []recordAttach {
	out := []recordAttach{}
	seen := map[string]bool{}
	for _, m := range fileLinkRe.FindAllStringSubmatch(content, -1) {
		target := m[1]
		if i := strings.IndexAny(target, "#?"); i >= 0 {
			target = target[:i]
		}
		if target == "" || strings.Contains(target, ":") || strings.HasPrefix(target, "/") || seen[target] {
			continue // a web address, a mailto:, a pocket: link, an app page
		}
		ext := strings.ToLower(path.Ext(target))
		if ext == "" || ext == ".md" || ext == ".txt" {
			continue // a link to another note
		}
		seen[target] = true
		out = append(out, recordAttach{Mime: mimeOf(ext)})
	}
	return out
}

// mimeOf names a file's type by its extension: a fixed table first (the same
// answer on every box), then Go's own.
func mimeOf(ext string) string {
	switch ext {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".svg":
		return "image/svg+xml"
	case ".heic":
		return "image/heic"
	case ".pdf":
		return "application/pdf"
	case ".m4a":
		return "audio/mp4"
	case ".mp3":
		return "audio/mpeg"
	case ".mp4":
		return "video/mp4"
	case ".zip":
		return "application/zip"
	case ".docx":
		return "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	case ".xlsx":
		return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	}
	t := mime.TypeByExtension(ext)
	if t == "" {
		return "application/octet-stream"
	}
	if i := strings.IndexByte(t, ';'); i >= 0 {
		t = strings.TrimSpace(t[:i])
	}
	return t
}
