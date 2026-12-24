// Package worktree is x.worktree (DH-D-XFORGE-1 and -2, C208): Git worktrees a
// session creates, enters and leaves, and the cleanup of the ones it owns. Git
// runs through world/subprocess only, under the session's sandbox policy. Every
// change is journalled in kv first, so a crash leaves a row that is reported
// (Pending) and never acted on by itself.
package worktree

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The seam's error codes.
const (
	CodeAlreadyExists herr.Reason = "worktree/already-exists"
	CodeNotFound      herr.Reason = "worktree/not-found"
	CodeOutsideRoots  herr.Reason = "worktree/outside-roots"
	CodeNotRepository herr.Reason = "worktree/not-a-repository"
	CodeInvalid       herr.Reason = "worktree/invalid"
	CodeUncertain     herr.Reason = "worktree/uncertain"
	CodeGit           herr.Reason = "worktree/git-failed"
)

// Config is x.worktree.service's configuration.
type Config struct {
	// RetainOnArchive keeps an archived session's worktrees.
	RetainOnArchive bool `json:"retainOnArchive,omitempty"`
	// Directory is the pool, relative to the repository root.
	Directory string `json:"directory,omitempty"`
	// NamePrefix starts every branch the seam creates.
	NamePrefix string `json:"namePrefix,omitempty"`
	// GitCommand is the git program: a name on PATH or an absolute path.
	GitCommand string `json:"gitCommand,omitempty"`
	// Timeout and Grace bound one Git run and its polite stop.
	Timeout time.Duration `json:"timeout,omitempty"`
	Grace   time.Duration `json:"grace,omitempty"`
	// MaxOutputBytes bounds each captured stream of one Git run.
	MaxOutputBytes int `json:"maxOutputBytes,omitempty"`
	// ReapInterval is how often a host looks for sessions another process deleted.
	ReapInterval time.Duration `json:"reapInterval,omitempty"`
}

// WithDefaults fills c's zero fields.
func (c Config) WithDefaults() Config {
	if c.Directory == "" {
		c.Directory = ".agents/worktrees"
	}
	if c.NamePrefix == "" {
		c.NamePrefix = "dsh-"
	}
	if c.GitCommand == "" {
		c.GitCommand = "git"
	}
	if c.Timeout == 0 {
		c.Timeout = 5 * time.Minute
	}
	if c.Grace == 0 {
		c.Grace = 3 * time.Second
	}
	if c.MaxOutputBytes == 0 {
		c.MaxOutputBytes = 64 << 10
	}
	if c.ReapInterval == 0 {
		c.ReapInterval = 30 * time.Second
	}
	return c
}

// Validate refuses a pool outside the repository and non-positive bounds.
func (c Config) Validate() error {
	c = c.WithDefaults()
	d := filepath.FromSlash(c.Directory)
	if !filepath.IsLocal(d) || filepath.Clean(d) == "." {
		return fmt.Errorf("directory %q is not a path below the repository root", c.Directory)
	}
	if !nameRE.MatchString(c.NamePrefix + "x") {
		return fmt.Errorf("namePrefix %q cannot start a branch name", c.NamePrefix)
	}
	if c.Timeout <= 0 || c.Grace <= 0 || c.MaxOutputBytes <= 0 || c.ReapInterval <= 0 {
		return errors.New("timeout, grace, maxOutputBytes and reapInterval must be positive")
	}
	return nil
}

var nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// Payload is what worktree/created and worktree/entered record. Session is the
// session that did it: a fork inherits the event, never the ownership.
type Payload struct {
	Session    session.ID `json:"session"`
	Path       string     `json:"path"`
	Branch     string     `json:"branch"`
	Base       string     `json:"base"`
	Repository string     `json:"repository"`
	// From is the directory the session was in, which exit returns to.
	From string `json:"from,omitempty"`
	// CommonDir is the common Git directory when it was inside the write roots
	// at entry, so the session may commit from inside the worktree.
	CommonDir string `json:"commonDir,omitempty"`
}

func validPayload(p Payload) error {
	if p.Session == "" || p.Branch == "" || !filepath.IsAbs(p.Path) || !filepath.IsAbs(p.Repository) {
		return errors.New("a worktree event needs its session, branch, absolute path and repository")
	}
	return nil
}

// The durable, log-only events.
var (
	CreatedType = event.MustDefine(event.Default(), event.Spec[Payload]{Name: "worktree/created", Version: 1, Validate: validPayload})
	EnteredType = event.MustDefine(event.Default(), event.Spec[Payload]{Name: "worktree/entered", Version: 1, Validate: validPayload})
	LeftType    = event.MustDefine(event.Default(), event.Spec[Payload]{Name: "worktree/left", Version: 1, Validate: validPayload})
)

// FoldKey is the worktree fold's key.
const FoldKey = "worktree"

// State is the worktree fold: what the session created and entered, and the
// worktree it is in now (nil outside one).
type State struct {
	Created []Payload `json:"created,omitempty"`
	Entered []Payload `json:"entered,omitempty"`
	Current *Payload  `json:"current,omitempty"`
}

// FoldView is the worktree fold.
func FoldView() views.Definition[State] {
	add := func(ps []Payload, p Payload) []Payload {
		out := make([]Payload, 0, len(ps)+1)
		for _, x := range ps {
			if x.Path != p.Path || x.Session != p.Session {
				out = append(out, x)
			}
		}
		return append(out, p)
	}
	return views.Definition[State]{
		Key: FoldKey, Version: 1, Stored: true,
		Types: []string{CreatedType.Name(), EnteredType.Name(), LeftType.Name()},
		Init:  func(session.Header) State { return State{} },
		Apply: func(s State, ev event.Event) (State, bool) {
			switch ev.Type() {
			case CreatedType.Name():
				p, err := CreatedType.As(ev)
				if err != nil {
					return s, false
				}
				s.Created = add(s.Created, p)
			case EnteredType.Name():
				p, err := EnteredType.As(ev)
				if err != nil {
					return s, false
				}
				s.Entered, s.Current = add(s.Entered, p), &p
			default:
				if s.Current == nil {
					return s, false
				}
				s.Current = nil
			}
			return s, true
		},
	}
}

// inside reports whether path is root or below it.
func inside(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && (rel == "." || filepath.IsLocal(rel))
}

// same compares two paths as the file system names them.
func same(a, b string) bool {
	a, b = resolved(a), resolved(b)
	return inside(a, b) && inside(b, a)
}

// resolved is path with the links and short names of its longest existing part
// resolved, so paths Git printed compare with paths a user typed.
func resolved(path string) string {
	rest := ""
	for p := filepath.Clean(path); ; p = filepath.Dir(p) {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(r, rest)
		}
		if p == filepath.Dir(p) {
			return filepath.Clean(path)
		}
		rest = filepath.Join(filepath.Base(p), rest)
	}
}

func lines(s string) []string {
	return strings.Split(strings.ReplaceAll(strings.TrimSpace(s), "\r\n", "\n"), "\n")
}
