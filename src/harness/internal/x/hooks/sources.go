package hooks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/hooks/dialect"
)

// Confinement is a source's confine setting.
type Confinement string

// The confinements: under the session's sandbox policy ("" is the same), or as the
// user.
const (
	ConfineSession Confinement = "session"
	ConfineNone    Confinement = "none"
)

// Source is a hook file an operator layer lists: listing it is trusting it.
type Source struct {
	Dialect dialect.Dialect `json:"dialect"`
	// Path is the hook file's absolute path.
	Path string `json:"path"`
	// PluginRoot is given to the hooks as CLAUDE_PLUGIN_ROOT, and ProjectDir as
	// CLAUDE_PROJECT_DIR in place of the session's project root.
	PluginRoot string      `json:"pluginRoot,omitempty"`
	ProjectDir string      `json:"projectDir,omitempty"`
	Confine    Confinement `json:"confine,omitempty"`
	// Transcript writes the session's export to a private file for each run and
	// names it in transcript_path, which is empty otherwise. The file is deleted
	// when the hook has ended.
	Transcript bool `json:"transcript,omitempty"`
}

// Digest is the SHA-256 of a hook file's bytes, in lower-case hexadecimal.
type Digest string

// Trusted is an owner's approval of a project hook file's exact bytes.
type Trusted struct {
	Path   string `json:"path"`
	SHA256 Digest `json:"sha256"`
}

// Trust is whether a source's hooks run.
type Trust string

// The trust states. A project file is untrusted until an owner approves its bytes,
// and again once they change. An approved file that cannot be read stays approved.
const (
	TrustOperator  Trust = "operator"
	TrustApproved  Trust = "approved"
	TrustUntrusted Trust = "untrusted"
)

// SourceStatus is one hook file as last read.
type SourceStatus struct {
	Path    string
	Dialect dialect.Dialect
	Project bool
	Trust   Trust
	Confine Confinement
	Digest  Digest
	// Hooks counts the handlers that can run.
	Hooks       int
	Unsupported []string
	Diagnostics []string
}

// projectFiles are the hook files looked for in a session's project root.
var projectFiles = []struct {
	dialect dialect.Dialect
	path    string
}{
	{dialect.ClaudeCode, ".claude/settings.json"},
	{dialect.ClaudeCode, ".claude/settings.local.json"},
	{dialect.Codex, ".codex/hooks.json"},
}

// maxFile bounds a hook file.
const maxFile = 1 << 20

// facts are what a payload takes from the live session.
type facts struct {
	cwd, root, model, permission, last string
}

// sources selects the hooks of the configured and discovered files. A file is read
// at every event: the bytes whose digest is approved are the bytes that are parsed,
// and an edit takes effect, or loses its approval, at the next event.
type sources struct {
	facts func(context.Context, Event) (facts, error)
	// transcript writes a session's export and returns its file.
	transcript func(context.Context, session.ID) (path string, done func(), err error)

	mu  sync.Mutex
	cfg Config
	// roots are the projects seen, for Sources, and dirs each open session's last
	// directories: a session that ends has none any more.
	roots map[string]bool
	dirs  map[session.ID]facts
	// parsed keeps the last parse of each file, and warned the digests a refusal
	// was logged for.
	parsed map[string]parsed
	warned map[string]Digest
}

type parsed struct {
	digest Digest
	file   dialect.File
	err    error
}

func newSources(cfg Config, live func(context.Context, Event) (facts, error)) *sources {
	return &sources{facts: live, cfg: cfg, roots: map[string]bool{}, dirs: map[session.ID]facts{}, parsed: map[string]parsed{}, warned: map[string]Digest{}}
}

// configure replaces the configuration; the next event uses it.
func (s *sources) configure(cfg Config) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg = cfg
}

func (s *sources) config() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

// samePath compares cleaned paths as the host's file system does.
func samePath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	return a == b || runtime.GOOS == "windows" && strings.EqualFold(a, b)
}

// loaded is a source with the bytes it had when it was read.
type loaded struct {
	Source
	parsed
	project bool
	trust   Trust
}

// load reads the operator's files and, with discoverProject, root's.
func (s *sources) load(cfg Config, root string) []loaded {
	var out []loaded
	for _, src := range cfg.Sources {
		out = append(out, loaded{Source: src, parsed: s.read(src.Dialect, src.Path), trust: TrustOperator})
	}
	if !cfg.DiscoverProject || root == "" {
		return out
	}
	for _, p := range projectFiles {
		path := filepath.Join(root, filepath.FromSlash(p.path))
		if slices.ContainsFunc(cfg.Sources, func(o Source) bool { return samePath(o.Path, path) }) {
			continue
		}
		f := s.read(p.dialect, path)
		if errors.Is(f.err, os.ErrNotExist) {
			continue
		}
		l := loaded{Source: Source{Dialect: p.dialect, Path: path, Confine: ConfineSession}, parsed: f, project: true, trust: TrustUntrusted}
		// Without a digest there are no bytes to compare, or to run: an approved file
		// stays approved, so that hooks reports it as broken and it keeps guarding.
		if slices.ContainsFunc(cfg.Trusted, func(t Trusted) bool { return samePath(t.Path, path) && (f.digest == "" || t.SHA256 == f.digest) }) {
			l.trust = TrustApproved
		}
		out = append(out, l)
	}
	return out
}

// read reads and parses path, keeping the parse while the bytes are the same.
func (s *sources) read(d dialect.Dialect, path string) parsed {
	data, err := readFile(path)
	if err != nil {
		return parsed{err: err}
	}
	sum := sha256.Sum256(data)
	digest, key := Digest(hex.EncodeToString(sum[:])), string(d)+"\n"+path
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.parsed[key]; ok && p.digest == digest {
		return p
	}
	p := parsed{digest: digest}
	p.file, p.err = dialect.Parse(d, data)
	s.parsed[key] = p
	return p
}

// readFile reads a regular file of at most maxFile bytes: opening a named pipe in a
// project would never return.
func readFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err == nil && len(data) > maxFile {
		err = fmt.Errorf("%s is larger than %d bytes", path, maxFile)
	}
	return data, err
}

// of is the live session's facts; a session that is gone has its last directories.
func (s *sources) of(ctx context.Context, ev Event) (facts, error) {
	f, err := s.facts(ctx, ev)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		last, ok := s.dirs[ev.Session]
		if !ok {
			return f, err
		}
		f = last
	}
	if ev.Point == SessionEnd {
		delete(s.dirs, ev.Session)
	} else {
		s.dirs[ev.Session] = f
	}
	s.roots[f.root] = true
	return f, nil
}

// hooks are the hooks that match ev, in the order of the sources and their files.
// A file or a matcher that cannot be read gives a hook that cannot start, so its
// guard fails as ADR-2 says and never disappears.
func (s *sources) hooks(ctx context.Context, ev Event) []Hook {
	cfg := s.config()
	if len(cfg.Sources) == 0 && !cfg.DiscoverProject {
		return nil
	}
	f, broken := s.of(ctx, ev)
	in := payload(ev, f)
	aliases := cfg.aliases()
	var out []Hook
	for _, l := range s.load(cfg, f.root) {
		if l.trust == TrustUntrusted {
			s.warn(l)
			continue
		}
		base := Hook{Source: l.Path, Dialect: string(l.Dialect), Timeout: cfg.timeout(ev.Point), MaxOutput: cfg.MaxOutputBytes, OnFailure: cfg.OnFailure}
		if l.err != nil {
			base.Name, base.Broken = l.Path, "the hook file could not be read: "+l.err.Error()
			out = append(out, base)
			continue
		}
		rules := l.file.Select(l.Dialect, in, aliases)
		if len(rules) == 0 {
			continue
		}
		stdin, err := l.Dialect.Encode(in, aliases)
		if err = errors.Join(broken, err); err != nil {
			base.Broken = err.Error()
		}
		for _, r := range rules {
			h := base
			h.Name, h.Matcher, h.Stdin = r.Command, r.Matcher, stdin
			if strings.TrimSpace(h.Name) == "" {
				h.Name = l.Path + "#" + r.At
			}
			if r.Broken != "" {
				h.Broken = r.Broken
			}
			if r.Timeout > 0 {
				h.Timeout = r.Timeout
			}
			if l.Transcript {
				h.Prepare = s.withTranscript(l.Dialect, in, aliases)
			}
			h.Command = l.command(r, f)
			h.Command.Session = ev.Session
			out = append(out, h)
		}
	}
	return out
}

// withTranscript encodes in with the path of a fresh export of its session.
func (s *sources) withTranscript(d dialect.Dialect, in dialect.Event, aliases map[string]string) func(context.Context) ([]byte, func(), error) {
	return func(ctx context.Context) (stdin []byte, done func(), err error) {
		if in.Transcript, done, err = s.transcript(ctx, session.ID(in.Session)); err != nil {
			return nil, nil, fmt.Errorf("the transcript could not be written: %w", err)
		}
		if stdin, err = d.Encode(in, aliases); err != nil {
			done()
			return nil, nil, err
		}
		return stdin, done, nil
	}
}

// command is the process r starts in the session's directory.
func (l loaded) command(r dialect.Rule, f facts) Command {
	c := Command{Dir: f.cwd, Unconfined: l.Confine == ConfineNone && !l.project}
	vars := map[string]string{}
	if l.Dialect == dialect.ClaudeCode {
		vars["CLAUDE_PROJECT_DIR"] = f.root
		if l.ProjectDir != "" {
			vars["CLAUDE_PROJECT_DIR"] = l.ProjectDir
		}
	}
	if l.PluginRoot != "" {
		vars["CLAUDE_PLUGIN_ROOT"] = l.PluginRoot
	}
	var pairs, env []string
	for _, k := range []string{"CLAUDE_PROJECT_DIR", "CLAUDE_PLUGIN_ROOT"} {
		if v, ok := vars[k]; ok {
			c.Env = append(c.Env, k+"="+v)
			pairs = append(pairs, "${"+k+"}", v)
			env = append(env, "${"+k+"}", "${env:"+k+"}")
		}
	}
	switch {
	case r.Args != nil:
		// No shell expands these.
		expand := strings.NewReplacer(pairs...)
		for _, a := range append([]string{r.Command}, r.Args...) {
			c.Argv = append(c.Argv, expand.Replace(a))
		}
	case r.Shell == "powershell":
		// There ${NAME} is a PowerShell variable. As in Claude Code it becomes the
		// environment's, whose value is never parsed as code.
		c.PowerShell = strings.NewReplacer(env...).Replace(r.Command)
	default:
		c.Line = r.Command
	}
	return c
}

// warn logs a project file that is not approved, once for each of its contents and
// once while it cannot be read, when its digest is empty.
func (s *sources) warn(l loaded) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if last, ok := s.warned[l.Path]; ok && last == l.digest {
		return
	}
	s.warned[l.Path] = l.digest
	if l.digest == "" {
		slog.Warn("a project hook file is not trusted and could not be read, so none of its hooks run", "path", l.Path, "error", l.err)
		return
	}
	slog.Warn("a project hook file is not trusted, so none of its hooks run", "path", l.Path, "sha256", l.digest)
}

// status is every file of the configuration and of the projects seen.
func (s *sources) status() []SourceStatus {
	s.mu.Lock()
	cfg, roots := s.cfg, []string{}
	for r := range s.roots {
		roots = append(roots, r)
	}
	s.mu.Unlock()
	slices.Sort(roots)
	var out []SourceStatus
	add := func(l loaded) {
		st := SourceStatus{Path: l.Path, Dialect: l.Dialect, Project: l.project, Trust: l.trust, Confine: l.Confine, Digest: l.digest,
			Hooks: len(l.file.Rules), Unsupported: slices.Clone(l.file.Unsupported), Diagnostics: slices.Clone(l.file.Diagnostics)}
		if st.Confine == "" {
			st.Confine = ConfineSession
		}
		if l.err != nil {
			st.Diagnostics = append(st.Diagnostics, l.err.Error())
		}
		out = append(out, st)
	}
	for _, l := range s.load(cfg, "") {
		add(l)
	}
	for _, r := range roots {
		for _, l := range s.load(cfg, r) {
			if l.project {
				add(l)
			}
		}
	}
	return out
}

// payload is ev as the dialects' payloads tell it.
func payload(ev Event, f facts) dialect.Event {
	d := dialect.Event{Name: string(ev.Point), Session: string(ev.Session), Cwd: f.cwd, Permission: f.permission, Model: f.model, Turn: ev.Turn}
	switch ev.Point {
	case SessionStart:
		d.Source = "startup"
		if ev.Resume {
			d.Source = "resume"
		}
	case SessionEnd:
		d.Reason = "other"
	case UserPromptSubmit:
		d.Prompt = ev.Prompt
	case Stop:
		d.StopActive, d.LastMessage = ev.StopActive, f.last
	case PreToolUse, PostToolUse, PostToolUseFailure:
		d.Tool, d.CallID, d.Input = ev.Call.Name(), ev.Call.ID(), ev.Call.Arguments()
		if ev.Point == PostToolUse {
			d.Response = &dialect.Response{Text: ev.Outcome.Text, Value: ev.Outcome.Value}
		}
		if ev.Point == PostToolUseFailure {
			d.Error = ev.Outcome.Text
		}
	case SubagentStart:
		d.AgentID, d.AgentType = string(ev.Started.Child), ev.Started.Provider
	case SubagentStop:
		d.AgentID, d.AgentType, d.LastMessage = string(ev.Settled.Child), ev.Started.Provider, ev.Settled.Output
	}
	if c := ev.Started.Creator; c != "" && d.AgentID != "" {
		d.Session = string(c)
	}
	return d
}

// timeout is the bound of a hook whose file sets none.
func (c Config) timeout(p Point) time.Duration {
	t, d := c.Timeouts.Default, DefaultTimeout
	switch p {
	case UserPromptSubmit:
		t, d = c.Timeouts.Prompt, DefaultPromptTimeout
	case SessionStart:
		t, d = c.Timeouts.SessionStart, DefaultStartTimeout
	}
	if t > 0 {
		return t
	}
	return d
}
