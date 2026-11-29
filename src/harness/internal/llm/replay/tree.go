package replay

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

// The workspace directories of a scenario directory: the tree a run starts in
// and, when present, the tree it must leave.
const (
	WorkspaceDir         = "workspace"
	ExpectedWorkspaceDir = "workspace.expected"
)

// readTree reads every regular file under dir by slash-separated relative path;
// anything but a directory or a regular file fails.
func readTree(dir string) (map[string][]byte, error) {
	out := map[string][]byte{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("replay: %s is not a regular file", p)
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(p)
		out[filepath.ToSlash(rel)] = b
		return err
	})
	return out, err
}

// CopyTree copies the regular files under src into dst, creating directories
// private to the owner.
func CopyTree(src, dst string) error {
	files, err := readTree(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	for name, b := range files {
		p := filepath.Join(dst, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(p, b, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// CompareTrees is a plain tree compare: it fails, naming each, every file that
// is missing, extra or different under got against want.
func CompareTrees(got, want string) error {
	g, err := readTree(got)
	if err != nil {
		return err
	}
	w, err := readTree(want)
	if err != nil {
		return err
	}
	var errs []error
	for _, name := range sortedNames(w) {
		switch gb, ok := g[name]; {
		case !ok:
			errs = append(errs, fmt.Errorf("%s: missing", name))
		case !bytes.Equal(gb, w[name]):
			errs = append(errs, fmt.Errorf("%s: differs", name))
		}
	}
	for _, name := range sortedNames(g) {
		if _, ok := w[name]; !ok {
			errs = append(errs, fmt.Errorf("%s: not expected", name))
		}
	}
	return errors.Join(errs...)
}

func sortedNames(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
