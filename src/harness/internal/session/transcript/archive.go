package transcript

import (
	"archive/zip"
	"compress/flate"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"strings"
	"unicode"
)

// Config is the export configuration (session-views.md §4).
type Config struct {
	// CompressionLevel is the archive's deflate level, 0 (stored) to 9; the
	// default is 6.
	CompressionLevel int
}

// DefaultConfig is the shipped configuration.
func DefaultConfig() Config { return Config{CompressionLevel: 6} }

// Validate refuses a level outside 0 to 9.
func (c Config) Validate() error {
	if c.CompressionLevel < 0 || c.CompressionLevel > 9 {
		return fmt.Errorf("transcript: compression level %d is outside 0 to 9", c.CompressionLevel)
	}
	return nil
}

// ManifestFormat is the format number of the archive's manifest.
const ManifestFormat = 1

// ManifestName is the archive's last entry.
const ManifestName = "manifest.json"

// ArchiveSession is one session to archive. Export writes its committed events
// in the per-session line format (DH-D-STORE-7; the store's Export).
type ArchiveSession struct {
	ID string
	// Parent is the session it descends from; "" for the archived session.
	Parent string
	Export func(ctx context.Context, w io.Writer) error
}

// Attachment is one stored object a session cites. Open fails when the object
// is gone; the archive then omits it and says so in the manifest.
type Attachment struct {
	Session string
	Name    string
	Open    func(ctx context.Context) (io.ReadCloser, error)
}

// Archive is what WriteArchive writes: the session first, then descendants.
type Archive struct {
	Sessions    []ArchiveSession
	Attachments []Attachment
}

// ArchiveOptions are WriteArchive's options.
type ArchiveOptions struct {
	// Visible is the caller's visibility; nil sees nothing.
	Visible Visible
	Config  Config
}

// Manifest is the archive's last entry: what it holds and what it omitted.
type Manifest struct {
	Format      int             `json:"format"`
	Sessions    []ManifestEntry `json:"sessions"`
	Attachments []ManifestEntry `json:"attachments"`
	Omitted     []Omission      `json:"omitted"`
}

// ManifestEntry is one entry the archive holds.
type ManifestEntry struct {
	Entry   string `json:"entry"`
	Session string `json:"session"`
	Parent  string `json:"parent,omitempty"`
	Name    string `json:"name,omitempty"`
	Bytes   int64  `json:"bytes"`
}

// Omission is one thing the archive should have held and does not.
type Omission struct {
	Session string `json:"session"`
	Name    string `json:"name"`
	Reason  string `json:"reason"`
}

// CheckName refuses an entry name that could escape the directory it is
// unpacked into or that another system reads differently: empty, absolute, a
// drive or backslash, a "." or ".." element, an empty element or a control
// character.
func CheckName(name string) error {
	bad := func(why string) error { return fmt.Errorf("transcript: unsafe entry name %q: %s", name, why) }
	switch {
	case name == "":
		return bad("empty")
	case strings.HasPrefix(name, "/"):
		return bad("absolute")
	case strings.ContainsAny(name, `\:`):
		return bad("holds a backslash or a colon")
	case strings.ContainsFunc(name, unicode.IsControl):
		return bad("holds a control character")
	}
	for _, el := range strings.Split(name, "/") {
		if el == "" || el == "." || el == ".." {
			return bad("has an empty, . or .. element")
		}
	}
	if path.Clean(name) != name {
		return bad("is not clean")
	}
	return nil
}

// WriteArchive writes a as a ZIP to w: each visible session's line file, then
// its attachments, then the manifest, which it also returns. Every entry name is
// checked before anything is written, so an unsafe name refuses the whole
// archive. A session the caller does not see is left out with its attachments,
// unmentioned; an attachment that cannot be opened is omitted and listed. The
// entries carry no time, so the same input writes the same bytes.
func WriteArchive(ctx context.Context, w io.Writer, a Archive, o ArchiveOptions) (Manifest, error) {
	if err := o.Config.Validate(); err != nil {
		return Manifest{}, err
	}
	seen := map[string]bool{}
	var sessions []ArchiveSession
	for _, s := range a.Sessions {
		ok, err := sees(ctx, o.Visible, s.ID)
		if err != nil {
			return Manifest{}, err
		}
		if ok {
			seen[s.ID] = true
			sessions = append(sessions, s)
		}
	}
	names := map[string]bool{ManifestName: true}
	claim := func(name string) error {
		if err := CheckName(name); err != nil {
			return err
		}
		if names[name] {
			return fmt.Errorf("transcript: entry %q appears twice", name)
		}
		names[name] = true
		return nil
	}
	for _, s := range sessions {
		if err := CheckName(s.ID); err != nil || strings.Contains(s.ID, "/") {
			return Manifest{}, fmt.Errorf("transcript: unsafe session id %q in an entry name", s.ID)
		}
		if err := claim(sessionEntry(s.ID)); err != nil {
			return Manifest{}, err
		}
	}
	var atts []Attachment
	for _, at := range a.Attachments {
		if !seen[at.Session] {
			continue
		}
		if err := CheckName(at.Name); err != nil {
			return Manifest{}, err
		}
		if err := claim(attachmentEntry(at)); err != nil {
			return Manifest{}, err
		}
		atts = append(atts, at)
	}

	m := Manifest{Format: ManifestFormat, Sessions: []ManifestEntry{}, Attachments: []ManifestEntry{}, Omitted: []Omission{}}
	zw := zip.NewWriter(w)
	method := zip.Deflate
	if o.Config.CompressionLevel == 0 {
		method = zip.Store
	} else {
		level := o.Config.CompressionLevel
		zw.RegisterCompressor(zip.Deflate, func(out io.Writer) (io.WriteCloser, error) {
			return flate.NewWriter(out, level)
		})
	}
	entry := func(name string) (*counter, error) {
		ew, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: method})
		if err != nil {
			return nil, err
		}
		return &counter{w: ew}, nil
	}
	for _, s := range sessions {
		name := sessionEntry(s.ID)
		cw, err := entry(name)
		if err != nil {
			return Manifest{}, err
		}
		if err := s.Export(ctx, cw); err != nil {
			return Manifest{}, fmt.Errorf("transcript: session %q: %w", s.ID, err)
		}
		m.Sessions = append(m.Sessions, ManifestEntry{Entry: name, Session: s.ID, Parent: s.Parent, Bytes: cw.n})
	}
	for _, at := range atts {
		if err := ctx.Err(); err != nil {
			return Manifest{}, err
		}
		rc, err := at.Open(ctx)
		if err != nil {
			m.Omitted = append(m.Omitted, Omission{Session: at.Session, Name: at.Name, Reason: err.Error()})
			continue
		}
		name := attachmentEntry(at)
		cw, err := entry(name)
		if err == nil {
			_, err = io.Copy(cw, rc)
		}
		if cerr := rc.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return Manifest{}, fmt.Errorf("transcript: attachment %q of session %q: %w", at.Name, at.Session, err)
		}
		m.Attachments = append(m.Attachments, ManifestEntry{Entry: name, Session: at.Session, Name: at.Name, Bytes: cw.n})
	}
	mw, err := entry(ManifestName)
	if err != nil {
		return Manifest{}, err
	}
	enc := json.NewEncoder(mw)
	enc.SetIndent("", "  ")
	if err := enc.Encode(m); err != nil {
		return Manifest{}, err
	}
	if err := zw.Close(); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

func sessionEntry(id string) string { return "sessions/" + id + ".jsonl" }

func attachmentEntry(a Attachment) string { return "attachments/" + a.Session + "/" + a.Name }

// counter counts the bytes written through it.
type counter struct {
	w io.Writer
	n int64
}

func (c *counter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}
