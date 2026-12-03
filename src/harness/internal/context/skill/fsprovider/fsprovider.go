// Package fsprovider is the filesystem skill provider of DH-D-CONTEXT-8
// (component C106, skill.filesystem; context-compaction-skill.md §6.2,
// DH-ADR-CONTEXT-7). It finds `<root>/<name>/SKILL.md` and `<root>/<name>.md`,
// one level under each root, through the filesystem seam, in three source
// classes: project (`<project>/.dsh/skills`, `<project>/.agents/skills`),
// custom (configured directories) and user (`<harness home>/skills`,
// `<agents home>/skills`). A project skill is fenced to its project root; a
// user skill's links are followed, since it is the user's own configuration.
package fsprovider

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/yamlx"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
)

// Config is fsprovider.Config (UP-CFG-dsh-skill-filesystem).
type Config struct {
	IncludeProjectRoots bool `json:"includeProjectRoots"`
	IncludeUserRoots    bool `json:"includeUserRoots"`
	// CustomDirs are absolute directories of class custom, in order.
	CustomDirs []string `json:"customDirs,omitempty"`
	// HarnessHome and AgentsHome are the absolute homes of the user roots; the
	// host fills them, and an empty one is not read.
	HarnessHome string `json:"harnessHome,omitempty"`
	AgentsHome  string `json:"agentsHome,omitempty"`
	// ProjectRootMarkers name the entries whose directory, the nearest at or
	// above the working directory, is the project root; with none found the
	// working directory is.
	ProjectRootMarkers []string `json:"projectRootMarkers,omitempty"`
}

// Default is the configuration with every default.
func Default() Config {
	return Config{IncludeProjectRoots: true, IncludeUserRoots: true, ProjectRootMarkers: []string{".git"}}
}

// Validate refuses a relative directory.
func (c Config) Validate() error {
	for _, d := range append(append([]string{}, c.CustomDirs...), c.HarnessHome, c.AgentsHome) {
		if d != "" && !filepath.IsAbs(d) {
			return fmt.Errorf("fsprovider: %q is not absolute", d)
		}
	}
	return nil
}

// The bounds of one read.
const (
	// MaxFileBytes bounds the read of one skill file; a longer file is listed
	// from its front matter and refused at load with its size and path.
	MaxFileBytes = 1 << 20
	// MaxEntries bounds the entries read of one root.
	MaxEntries = 1024
	// MaxResources bounds the bundle files a load lists.
	MaxResources = 256
	// MaxAge is how long the registry reuses a listing: a skill added or
	// edited on disk is seen at most this late.
	MaxAge = 2 * time.Second
)

// Registration is one provider with the options to register it under.
type Registration struct {
	Provider skill.Provider
	Options  skill.ProviderOptions
}

// Filesystem reads skills through a filesystem seam.
type Filesystem struct {
	seam    fs.FS
	bounded fs.BoundedOpener
	cfg     Config
}

// New is the provider over seam, which must read a bounded prefix.
func New(seam fs.FS, cfg Config) (*Filesystem, error) {
	b, ok := seam.(fs.BoundedOpener)
	if seam == nil || !ok {
		return nil, fmt.Errorf("fsprovider: the filesystem seam %T cannot read a bounded prefix", seam)
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &Filesystem{seam: seam, bounded: b, cfg: cfg}, nil
}

// Registrations are the providers of the classes the config includes, each
// named skill.filesystem/<class>.
func (f *Filesystem) Registrations() []Registration {
	var out []Registration
	add := func(c skill.Class, roots func(context.Context, skill.Lookup) ([]string, string, error)) {
		out = append(out, Registration{
			Provider: &classProvider{f: f, roots: roots},
			Options:  skill.ProviderOptions{Name: "skill.filesystem/" + string(c), Class: c, MaxAge: MaxAge},
		})
	}
	if f.cfg.IncludeProjectRoots {
		add(skill.ClassProject, f.projectRoots)
	}
	if len(f.cfg.CustomDirs) > 0 {
		add(skill.ClassCustom, func(context.Context, skill.Lookup) ([]string, string, error) { return f.cfg.CustomDirs, "", nil })
	}
	if f.cfg.IncludeUserRoots {
		add(skill.ClassUser, func(context.Context, skill.Lookup) ([]string, string, error) {
			var r []string
			for _, h := range []string{f.cfg.HarnessHome, f.cfg.AgentsHome} {
				if h != "" {
					r = append(r, filepath.Join(h, "skills"))
				}
			}
			return r, "", nil
		})
	}
	return out
}

// projectRoots are the skill roots of l.Dir's project and the project root
// they are fenced to.
func (f *Filesystem) projectRoots(ctx context.Context, l skill.Lookup) ([]string, string, error) {
	if l.Dir == "" {
		return nil, "", nil
	}
	if !filepath.IsAbs(l.Dir) {
		return nil, "", herr.Newf(fs.CodeInvalidPath, "fsprovider: %q is not absolute", l.Dir)
	}
	root := f.projectRoot(ctx, filepath.Clean(l.Dir))
	return []string{filepath.Join(root, ".dsh", "skills"), filepath.Join(root, ".agents", "skills")}, root, nil
}

// projectRoot is the nearest directory at or above dir holding a project root
// marker, else dir.
func (f *Filesystem) projectRoot(ctx context.Context, dir string) string {
	for d := dir; ; d = filepath.Dir(d) {
		for _, m := range f.cfg.ProjectRootMarkers {
			if in, err := f.seam.Stat(ctx, fs.Ref{Path: filepath.Join(d, m)}); err == nil && in.Exists {
				return d
			}
		}
		if filepath.Dir(d) == d {
			return dir
		}
	}
}

// classProvider is one class's provider; roots gives its roots for a lookup
// and the directory its files are fenced to ("" for none).
type classProvider struct {
	f     *Filesystem
	roots func(context.Context, skill.Lookup) ([]string, string, error)
}

// List reads each root one level deep. A missing root is skipped (it may
// appear later); an unreadable root or skill file makes the observation
// incomplete with a transient skip, so the registry keeps its last-good
// skills; a refused entry is skipped with its reason and never hides its
// siblings.
func (p *classProvider) List(ctx context.Context, l skill.Lookup) (skill.Observation, error) {
	roots, fence, err := p.roots(ctx, l)
	if err != nil {
		return skill.Observation{}, err
	}
	var o skill.Observation
	unreadable := func(name, path string, err error) {
		o.Incomplete = true
		o.Skipped = append(o.Skipped, skill.Skipped{Name: name, Path: path, Reason: string(herr.Kind(err)) + ": " + err.Error(), Transient: true})
	}
	for _, r := range roots {
		in, err := p.f.seam.Stat(ctx, fs.Ref{Path: r})
		switch {
		case err != nil:
			unreadable("", r, err)
			continue
		case !in.Exists:
			continue
		case in.Type != fs.TypeDir:
			o.Skipped = append(o.Skipped, skill.Skipped{Path: r, Reason: string(fs.CodeNotDirectory)})
			continue
		}
		ents, truncated, err := p.f.seam.ReadDir(ctx, fs.Ref{Path: r}, MaxEntries)
		switch {
		case err != nil:
			unreadable("", r, err)
		case truncated:
			o.Incomplete = true
		}
		for _, e := range ents {
			path, dir, name := filepath.Join(r, e.Name), "", strings.TrimSuffix(e.Name, ".md")
			if name == e.Name {
				if e.Type != fs.TypeDir && e.Type != fs.TypeSymlink {
					continue
				}
				dir, path = path, filepath.Join(path, "SKILL.md")
			}
			c, ok, reason, rerr := p.candidate(ctx, path, dir, name, fence)
			switch {
			case rerr != nil:
				unreadable(name, path, rerr)
			case reason != "":
				o.Skipped = append(o.Skipped, skill.Skipped{Name: name, Path: path, Reason: reason})
			case ok:
				o.Candidates = append(o.Candidates, c)
			}
		}
	}
	return o, nil
}

// candidate reads one skill file's front matter; ok is false for a directory
// that holds no SKILL.md. reason says why the file is refused; rerr is a
// failure to read it, which is not a verdict on the skill.
func (p *classProvider) candidate(ctx context.Context, path, dir, name, fence string) (c skill.Candidate, ok bool, reason string, rerr error) {
	data, _, err := p.f.read(ctx, path, fence)
	switch {
	case herr.Has(err, fs.CodeNotFound) && dir != "":
		return skill.Candidate{}, false, "", nil
	case herr.Has(err, fs.CodeNotFound), herr.Has(err, fs.CodeNotRegularFile), herr.Has(err, fs.CodeSandboxDenied):
		return skill.Candidate{}, false, string(herr.Kind(err)) + ": " + err.Error(), nil
	case err != nil:
		return skill.Candidate{}, false, "", err
	}
	c, _, err = Parse(data, name)
	if err != nil {
		return skill.Candidate{}, false, err.Error(), nil
	}
	c.Path, c.Dir = path, dir
	return c, true, "", nil
}

// Load reads c's file again, whole, with its bundle's file names.
func (p *classProvider) Load(ctx context.Context, l skill.Lookup, c skill.Candidate) (skill.Body, error) {
	_, fence, err := p.roots(ctx, l)
	if err != nil {
		return skill.Body{}, err
	}
	data, size, err := p.f.read(ctx, c.Path, fence)
	if err != nil {
		return skill.Body{}, err
	}
	if size > MaxFileBytes {
		return skill.Body{}, herr.Newf(skill.CodeTooLarge, "skill %q is %d bytes, over the %d a load reads; read %s in parts", c.Name, size, MaxFileBytes, c.Path)
	}
	_, body, err := Parse(data, c.Name)
	if err != nil {
		return skill.Body{}, herr.Newf(skill.CodeReadFailed, "skill %q: %v", c.Name, err)
	}
	sum := sha256.Sum256(data)
	b := skill.Body{Text: body, Digest: hex.EncodeToString(sum[:]), Bytes: len(data)}
	if c.Dir != "" {
		ents, truncated, err := p.f.seam.ReadDir(ctx, fs.Ref{Path: c.Dir}, MaxResources+1)
		if err == nil {
			for _, e := range ents {
				if e.Name == "SKILL.md" {
					continue
				}
				if e.Type == fs.TypeDir {
					e.Name += "/"
				}
				b.Resources = append(b.Resources, e.Name)
			}
			if truncated || len(b.Resources) > MaxResources {
				b.Resources, b.ResourcesTruncated = b.Resources[:min(len(b.Resources), MaxResources)], true
			}
		}
	}
	return b, nil
}

// read reads at most MaxFileBytes of the regular file path, fenced to fence
// when not "": a link that leaves it is refused before a byte is read. size
// is the whole file's.
func (f *Filesystem) read(ctx context.Context, path, fence string) ([]byte, int64, error) {
	in, err := f.seam.Stat(ctx, fs.Ref{Path: path})
	switch {
	case err != nil:
		return nil, 0, err
	case !in.Exists:
		return nil, 0, herr.Newf(fs.CodeNotFound, "%s does not exist", path)
	case in.Type != fs.TypeFile:
		return nil, 0, herr.Newf(fs.CodeNotRegularFile, "%s is not a regular file", path)
	}
	canon := ""
	if fence != "" {
		fi, err := f.seam.Stat(ctx, fs.Ref{Path: fence})
		if err != nil {
			return nil, 0, err
		}
		if canon = fi.Target.Display; canon == "" {
			canon = fence
		}
		if !fs.Within(canon, in.Target.Display) {
			return nil, 0, herr.Newf(fs.CodeSandboxDenied, "%s leaves the project root %s", path, fence)
		}
	}
	rc, oi, err := f.bounded.OpenBounded(ctx, fs.Ref{Path: path}, fence, MaxFileBytes)
	if err != nil {
		return nil, 0, err
	}
	defer rc.Close()
	if fence != "" && !fs.Within(canon, oi.Target.Display) {
		return nil, 0, herr.Newf(fs.CodeSandboxDenied, "%s leaves the project root %s", path, fence)
	}
	data, err := io.ReadAll(rc)
	return data, max(oi.Size, int64(len(data))), err
}

// authority are front-matter keys that claim what a skill cannot have: a
// tool, a policy, a model, a prompt section. They are ignored with a
// diagnostic (context-compaction-skill.md §6.2, "Skill trust").
var authority = []string{"allowed-tools", "tools", "model", "permissions", "sandbox", "approvals", "hooks", "system-prompt"}

// Parse reads a skill file: its front matter (name, description, whenToUse,
// disable-model-invocation, user-invocable; the booleans strictly true or
// false) and its body. name is the entry's name, used when the front matter
// names none.
func Parse(data []byte, name string) (skill.Candidate, string, error) {
	fields, body, err := yamlx.DecodeFrontmatter(data)
	if err != nil {
		return skill.Candidate{}, "", fmt.Errorf("skill/invalid-front-matter: %v", err)
	}
	c := skill.Candidate{Name: name, ModelInvocable: true, UserInvocable: true}
	text := func(key string, into *string) error {
		v, ok := fields.Get(key)
		if !ok || v.Kind == yamlx.Null {
			return nil
		}
		if v.Kind != yamlx.String {
			return fmt.Errorf("skill/invalid-front-matter: %s must be text", key)
		}
		*into = strings.TrimSpace(v.Text)
		return nil
	}
	flag := func(key string, into *bool, invert bool) error {
		v, ok := fields.Get(key)
		if !ok {
			return nil
		}
		if v.Kind != yamlx.Bool {
			return fmt.Errorf("skill/invalid-front-matter: %s must be true or false", key)
		}
		*into = v.Bool != invert
		return nil
	}
	if err := errors.Join(
		text("name", &c.Name), text("description", &c.Description), text("whenToUse", &c.WhenToUse),
		flag("disable-model-invocation", &c.ModelInvocable, true), flag("user-invocable", &c.UserInvocable, false),
	); err != nil {
		return skill.Candidate{}, "", err
	}
	if c.WhenToUse == "" {
		if err := text("when_to_use", &c.WhenToUse); err != nil {
			return skill.Candidate{}, "", err
		}
	}
	for _, k := range authority {
		if _, ok := fields.Get(k); ok {
			c.Diagnostics = append(c.Diagnostics, fmt.Sprintf("ignored %q: a skill is text and claims no authority", k))
		}
	}
	return c, string(body), nil
}
