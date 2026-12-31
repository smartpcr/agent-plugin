package chatimport

import (
	"cmp"
	"encoding/json"
	"slices"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The export's files (version 3).
const (
	formatVersion = 3
	manifestEntry = "manifest.json"
	indexEntry    = "chat_session_index.json"
)

func conversationEntry(id string) string { return "chat_sessions/" + id + ".json" }

// row is one conversation of the export's index.
type row struct {
	id                string
	inserted, updated time.Time
}

// key is the provenance a session imported from the row records.
func (r row) key() string { return keyPrefix + r.id + "@" + r.updated.UTC().Format(time.RFC3339Nano) }

func checkManifest(data []byte) error {
	var m struct {
		Version *json.Number `json:"export_format_version"`
	}
	if err := json.Unmarshal(data, &m); err != nil || m.Version == nil {
		return herr.Newf(ReasonUnsupportedVersion, "%s declares no export_format_version", manifestEntry)
	}
	if v, err := m.Version.Int64(); err != nil || v != formatVersion {
		return herr.Newf(ReasonUnsupportedVersion, "export format %s: this build reads format %d", m.Version, formatVersion)
	}
	return nil
}

// parseIndex is the index's conversations, the most recently updated first. A
// row that repeats an id is dropped.
func parseIndex(data []byte) ([]row, error) {
	var raw []struct {
		ID       string `json:"id"`
		Inserted string `json:"inserted_at"`
		Updated  string `json:"updated_at"`
	}
	if err := json.Unmarshal(data, &raw); err != nil || raw == nil {
		return nil, herr.Newf(ReasonBadIndex, "%s is not a list of conversations", indexEntry)
	}
	seen := map[string]bool{}
	rows := make([]row, 0, len(raw))
	for i, x := range raw {
		inserted, err1 := parseTime(x.Inserted)
		updated, err2 := parseTime(x.Updated)
		if x.ID == "" || err1 != nil || err2 != nil {
			return nil, herr.Newf(ReasonBadIndex, "row %d of %s has no usable id, inserted_at and updated_at", i+1, indexEntry)
		}
		if !seen[x.ID] {
			seen[x.ID] = true
			rows = append(rows, row{x.ID, inserted, updated})
		}
	}
	slices.SortStableFunc(rows, func(a, b row) int {
		return cmp.Or(b.updated.Compare(a.updated), b.inserted.Compare(a.inserted), cmp.Compare(a.id, b.id))
	})
	return rows, nil
}

func parseTime(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err == nil && t.UnixMilli() < 0 {
		return t, malformed("the time %s is before 1970", s)
	}
	return t, err
}

// conversation is one chat_sessions file.
type conversation struct {
	ID       string    `json:"id"`
	Title    *string   `json:"title"`
	Current  *int64    `json:"current_message_id"`
	Messages []message `json:"messages"`
}

type message struct {
	ID       *int64 `json:"id"`
	Parent   *int64 `json:"parent_id"`
	Role     string `json:"role"`
	Status   string `json:"status"`
	Inserted string `json:"inserted_at"`
	// Fragments are decoded one by one, by their type: a type this build does
	// not know may have any shape.
	Fragments []json.RawMessage `json:"fragments"`
}

// fragment holds the fields of every type the import maps.
type fragment struct {
	Type    string   `json:"type"`
	Content *string  `json:"content"`
	Status  *string  `json:"status"`
	URL     *string  `json:"url"`
	Title   *string  `json:"title"`
	Queries []string `json:"queries"`
	Results []struct {
		URL   *string `json:"url"`
		Title *string `json:"title"`
	} `json:"results"`
	Files []exportFile `json:"files"`
}

type exportFile struct {
	Name    string  `json:"file_name"`
	Size    int64   `json:"file_size"`
	IsImage bool    `json:"is_image"`
	Path    *string `json:"export_path"`
}

// The fragment types the import maps; every other type is left out.
const (
	fragRequest  = "REQUEST"
	fragResponse = "RESPONSE"
	fragThink    = "THINK"
	fragTemplate = "TEMPLATE_RESPONSE"
	fragSearch   = "TOOL_SEARCH"
	fragOpen     = "TOOL_OPEN"
	fragReadLink = "READ_LINK"
	fragFile     = "FILE"
)

func parseConversation(data []byte) (*conversation, error) {
	c := &conversation{}
	if err := json.Unmarshal(data, c); err != nil {
		return nil, malformed("not a conversation: %v", err)
	}
	return c, nil
}

// decode is the mapped fragments of m, in order.
func (m *message) decode() ([]fragment, error) {
	var out []fragment
	for i, raw := range m.Fragments {
		var kind struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &kind); err != nil || kind.Type == "" {
			return nil, malformed("message %d: fragment %d has no type", *m.ID, i)
		}
		text := false
		switch kind.Type {
		case fragRequest, fragResponse, fragThink, fragTemplate:
			text = true
		case fragSearch, fragOpen, fragReadLink, fragFile:
		default:
			continue
		}
		var f fragment
		if err := json.Unmarshal(raw, &f); err != nil {
			return nil, malformed("message %d: fragment %d (%s): %v", *m.ID, i, kind.Type, err)
		}
		if text && f.Content == nil {
			return nil, malformed("message %d: fragment %d (%s) has no content", *m.ID, i, kind.Type)
		}
		out = append(out, f)
	}
	return out, nil
}

// branch is the line of messages the vendor's site shows: the one that ends at
// the current message or, when the file names none it holds, at the newest.
func (c *conversation) branch() ([]*message, error) {
	byID := make(map[int64]*message, len(c.Messages))
	var leaf *message
	for i := range c.Messages {
		m := &c.Messages[i]
		if m.ID == nil {
			return nil, malformed("message %d of the file has no id", i)
		}
		if byID[*m.ID] != nil {
			return nil, malformed("two messages have the id %d", *m.ID)
		}
		byID[*m.ID] = m
		if leaf == nil || *m.ID > *leaf.ID {
			leaf = m
		}
	}
	if c.Current != nil && byID[*c.Current] != nil {
		leaf = byID[*c.Current]
	}
	var line []*message
	for m := leaf; m != nil; {
		if len(line) == len(c.Messages) {
			return nil, malformed("the parents of message %d form a cycle", *leaf.ID)
		}
		line = append(line, m)
		if m.Parent == nil {
			break
		}
		next := byID[*m.Parent]
		if next == nil {
			return nil, malformed("message %d has the parent %d, which the file lacks", *m.ID, *m.Parent)
		}
		m = next
	}
	slices.Reverse(line)
	return line, nil
}

func malformed(format string, args ...any) error { return herr.Newf(ReasonMalformed, format, args...) }
