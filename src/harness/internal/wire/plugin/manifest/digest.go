package manifest

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
)

// DigestPrefix starts every digest.
const DigestPrefix = "sha256:"

type node struct {
	rel  string // slash-separated, relative to the root
	src  string // the file read for its bytes (a link's target)
	dir  bool
	size int64
	exec bool // the source's exec bit; never copied (see execPath)
}

type tree struct {
	nodes []node
	files int
	bytes int64
}

func (t *tree) fileNames() []string {
	var out []string
	for _, n := range t.nodes {
		if !n.dir {
			out = append(out, n.rel)
		}
	}
	return out
}

// digest hashes the tree's entries in order; a file that cannot be read makes
// the digest empty, which never matches a recorded one.
func (t *tree) digest() string {
	d, err := t.hash()
	if err != nil {
		return ""
	}
	return d
}

func (t *tree) hash() (string, error) {
	h := sha256.New()
	for _, n := range t.nodes {
		if n.dir {
			fmt.Fprintf(h, "d %s\n", n.rel)
			continue
		}
		fmt.Fprintf(h, "f %s %d\n", n.rel, n.size)
		f, err := os.Open(n.src)
		if err != nil {
			return "", err
		}
		c, err := io.Copy(h, io.LimitReader(f, n.size+1))
		_ = f.Close()
		if err != nil {
			return "", err
		}
		if c != n.size {
			return "", fmt.Errorf("%s changed size while it was read", n.rel)
		}
	}
	return DigestPrefix + hex.EncodeToString(h.Sum(nil)), nil
}

// walk lists root in sorted path order. A link is followed only to a regular file
// inside root; the limits of h bound the file count and the total size.
func walk(root string, h Host) (*tree, []Problem) {
	base, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, []Problem{{Reason: plugin.ReasonManifestInvalid, Message: "the plugin directory cannot be read: " + err.Error()}}
	}
	if st, err := os.Stat(base); err != nil || !st.IsDir() {
		return nil, []Problem{{Reason: plugin.ReasonManifestInvalid, Message: "the plugin path is not a directory"}}
	}
	t := &tree{}
	var ps []Problem
	refuse := func(rel, msg string) {
		ps = append(ps, Problem{Reason: plugin.ReasonManifestInvalid, Path: rel, Message: msg})
	}
	err = filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			refuse(relOf(base, p), err.Error())
			return nil
		}
		if p == base {
			return nil
		}
		rel := relOf(base, p)
		info, err := d.Info()
		if err != nil {
			refuse(rel, err.Error())
			return nil
		}
		src := p
		if info.Mode()&fs.ModeSymlink != 0 {
			target, err := filepath.EvalSymlinks(p)
			if err != nil {
				refuse(rel, "a link that cannot be resolved")
				return nil
			}
			if inside, err := filepath.Rel(base, target); err != nil || inside == ".." || strings.HasPrefix(inside, ".."+string(filepath.Separator)) || filepath.IsAbs(inside) {
				refuse(rel, "a link that leaves the plugin directory")
				return nil
			}
			if info, err = os.Stat(target); err != nil || !info.Mode().IsRegular() {
				refuse(rel, "a link to something other than a file")
				return nil
			}
			src = target
		}
		switch {
		case info.IsDir():
			t.nodes = append(t.nodes, node{rel: rel, dir: true})
		case info.Mode().IsRegular():
			t.files++
			t.bytes += info.Size()
			t.nodes = append(t.nodes, node{rel: rel, src: src, size: info.Size(), exec: info.Mode().Perm()&0o111 != 0})
		default:
			refuse(rel, "not a regular file or directory")
		}
		return nil
	})
	if err != nil {
		refuse("", err.Error())
	}
	if t.files > h.MaxFiles {
		ps = append(ps, Problem{Reason: plugin.ReasonTooLarge, Message: fmt.Sprintf("%d files; at most %d", t.files, h.MaxFiles)})
	}
	if t.bytes > h.MaxBytes {
		ps = append(ps, Problem{Reason: plugin.ReasonTooLarge, Message: fmt.Sprintf("%d bytes; at most %d", t.bytes, h.MaxBytes)})
	}
	slices.SortFunc(t.nodes, func(a, b node) int { return strings.Compare(a.rel, b.rel) })
	return t, ps
}

func relOf(root, p string) string {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return filepath.ToSlash(p)
	}
	return filepath.ToSlash(rel)
}

// Digest returns the digest of dir under the default limits, or an error naming
// every problem of the walk.
func Digest(dir string) (string, error) {
	return digestOf(dir, Host{}.withDefaults())
}

func digestOf(dir string, h Host) (string, error) {
	t, ps := walk(dir, h)
	if len(ps) > 0 {
		return "", Report{Dir: dir, Problems: ps}.Err()
	}
	return t.hash()
}

// CodeDir returns where the approved copy of digest lives under codeRoot
// (<home>/plugins/<id>/code): one directory per digest, named by its hex.
func CodeDir(codeRoot, digest string) string {
	return filepath.Join(codeRoot, strings.TrimPrefix(digest, DigestPrefix))
}

// Copy makes the approved copy of src under codeRoot and returns its path. The
// bytes are copied into a staging directory, digested there, and renamed into
// CodeDir(codeRoot, want) only when that digest equals want, the digest the
// operator approved; otherwise, or when any step fails, the staging directory is
// removed and nothing remains. An approved copy already in place is verified and
// reused. src itself is never modified.
//
// The digest covers names, sizes and bytes but not file modes, so the copy never
// takes its modes from src: every file is written 0o644 and only the file named by
// the approved manifest's run.command (when it is a ./ path) is made 0o755. The
// command is read from the staged copy after its digest matched, so the mode
// follows from approved bytes alone.
func Copy(src, codeRoot, want string) (string, error) {
	if !strings.HasPrefix(want, DigestPrefix) || len(want) != len(DigestPrefix)+64 {
		return "", plugin.Errorf(plugin.ReasonDigestMismatch, fmt.Sprintf("%q is not a digest", want))
	}
	h := Host{}.withDefaults()
	t, ps := walk(src, h)
	if len(ps) > 0 {
		return "", Report{Dir: src, Problems: ps}.Err()
	}
	final := CodeDir(codeRoot, want)
	if _, err := os.Stat(final); err == nil {
		if err := Verify(final, want); err != nil {
			return "", err
		}
		return final, nil
	}
	if err := os.MkdirAll(codeRoot, 0o700); err != nil {
		return "", err
	}
	staging, err := os.MkdirTemp(codeRoot, ".staging-")
	if err != nil {
		return "", err
	}
	if err := fill(staging, t); err != nil {
		_ = os.RemoveAll(staging)
		return "", err
	}
	staged, err := verifyDigest(staging, want)
	if err != nil {
		_ = os.RemoveAll(staging)
		return "", err
	}
	if err := applyModes(staging, staged); err != nil {
		_ = os.RemoveAll(staging)
		return "", err
	}
	if err := Verify(staging, want); err != nil {
		_ = os.RemoveAll(staging)
		return "", err
	}
	if err := os.Rename(staging, final); err != nil {
		_ = os.RemoveAll(staging)
		return "", err
	}
	return final, nil
}

func fill(dst string, t *tree) error {
	for _, n := range t.nodes {
		target := filepath.Join(dst, filepath.FromSlash(n.rel))
		if n.dir {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := copyFile(n, target); err != nil {
			return err
		}
	}
	return nil
}

func copyFile(n node, target string) error {
	in, err := os.Open(n.src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	c, err := io.Copy(out, io.LimitReader(in, n.size+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && c != n.size {
		err = errors.New(n.rel + " changed size while it was copied: " + strconv.FormatInt(c, 10) + " bytes, not " + strconv.FormatInt(n.size, 10))
	}
	return err
}

// execPath returns the slash path, relative to dir, of the one file the copy
// makes executable: the manifest's run.command when it names a file inside dir
// ("./bin/hello" gives "bin/hello"), and "" otherwise (a bare program name runs
// from PATH and nothing in the copy is executable). A missing or invalid
// manifest names no command, so nothing is executable.
func execPath(dir string) string {
	raw, bad := readManifest(dir)
	if bad != nil {
		return ""
	}
	m, ps := Decode(raw)
	if len(ps) > 0 {
		return ""
	}
	c := m.Run.Command
	if !strings.HasPrefix(c, "./") || !localCommand.MatchString(c) {
		return ""
	}
	clean := path.Clean(c)
	if clean == "." || strings.HasPrefix(clean, "../") || slices.Contains(strings.Split(c, "/"), "..") {
		return ""
	}
	return clean
}

// applyModes sets the fixed mode policy on the copy at dir: 0o755 for execPath,
// 0o644 for every other file of t.
func applyModes(dir string, t *tree) error {
	run := execPath(dir)
	for _, n := range t.nodes {
		if n.dir {
			continue
		}
		mode := fs.FileMode(0o644)
		if n.rel == run {
			mode = 0o755
		}
		if err := os.Chmod(filepath.Join(dir, filepath.FromSlash(n.rel)), mode); err != nil {
			return err
		}
	}
	return nil
}

// checkModes reports a file of the copy whose exec bit departs from the fixed
// mode policy. Windows has no exec bit, so there is nothing to check there.
func checkModes(dir string, t *tree) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	run := execPath(dir)
	for _, n := range t.nodes {
		if n.dir {
			continue
		}
		if want := n.rel == run; n.exec != want {
			if want {
				return fmt.Errorf("%s is the run command but is not executable", n.rel)
			}
			return fmt.Errorf("%s is executable but is not the run command", n.rel)
		}
	}
	return nil
}

func verifyDigest(dir, want string) (*tree, error) {
	t, ps := walk(dir, Host{}.withDefaults())
	if len(ps) > 0 {
		return nil, plugin.Errorf(plugin.ReasonDigestMismatch, dir+": "+Report{Dir: dir, Problems: ps}.Err().Error())
	}
	got, err := t.hash()
	if err != nil {
		return nil, plugin.Errorf(plugin.ReasonDigestMismatch, dir+": "+err.Error())
	}
	if got != want {
		return nil, plugin.Errorf(plugin.ReasonDigestMismatch, fmt.Sprintf("%s has digest %s, not the approved %s", dir, got, want))
	}
	return t, nil
}

// Verify returns nil when the approved copy at dir still has digest want and its
// file modes follow the fixed policy of Copy (only run.command executable), and a
// plugin/digest-mismatch error otherwise (failed{stage: verify}). The copy is
// left in place for the operator to examine.
func Verify(dir, want string) error {
	t, err := verifyDigest(dir, want)
	if err != nil {
		return err
	}
	if err := checkModes(dir, t); err != nil {
		return plugin.Errorf(plugin.ReasonDigestMismatch, dir+": "+err.Error())
	}
	return nil
}

// SourceChanged reports whether the source directory's bytes differ from the
// approved digest. A change runs nothing new: the approved copy keeps running
// until a new approval (extensions.md §6.3).
func SourceChanged(src, approved string) bool {
	got, err := Digest(src)
	return err != nil || got != approved
}
