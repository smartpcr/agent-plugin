package changes

import (
	"errors"
	"fmt"
	iofs "io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// MaxManifest bounds the entries of one manifest; a larger working directory
// records the turn with coverage none.
const MaxManifest = 200_000

// entry is one path of a manifest: its type, size and modification time.
type entry struct {
	link bool
	size int64
	mod  time.Time
	mode iofs.FileMode
}

// Manifest is the regular files and symbolic links below a directory, by
// path relative to it with forward slashes; the .git directory is skipped.
type Manifest map[string]entry

// manifestOf walks dir without following links. Without Git the start and end
// manifests of a turn stand in for its snapshots.
func manifestOf(dir string) (Manifest, error) {
	m := Manifest{}
	err := filepath.WalkDir(dir, func(path string, d iofs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != dir && d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() && d.Type()&iofs.ModeSymlink == 0 {
			return nil
		}
		fi, err := d.Info()
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if len(m) >= MaxManifest {
			return fmt.Errorf("manifest: more than %d files", MaxManifest)
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		m[filepath.ToSlash(rel)] = entry{link: d.Type()&iofs.ModeSymlink != 0, size: fi.Size(), mod: fi.ModTime(), mode: fi.Mode() & 0o111}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("manifest of %s: %w", dir, err)
	}
	return m, nil
}

// diffManifests lists the paths that differ between start and end, by path:
// A added, D deleted, T a file that became a link or back, M a changed size,
// modification time or executable bit.
func diffManifests(start, end Manifest) []File {
	files := []File{}
	for p, s := range start {
		e, ok := end[p]
		switch {
		case !ok:
			files = append(files, File{Path: p, Status: "D"})
		case s.link != e.link:
			files = append(files, File{Path: p, Status: "T"})
		case s.size != e.size || !s.mod.Equal(e.mod) || s.mode != e.mode:
			files = append(files, File{Path: p, Status: "M"})
		}
	}
	for p := range end {
		if _, ok := start[p]; !ok {
			files = append(files, File{Path: p, Status: "A"})
		}
	}
	slices.SortFunc(files, func(x, y File) int { return strings.Compare(x.Path, y.Path) })
	return files
}
