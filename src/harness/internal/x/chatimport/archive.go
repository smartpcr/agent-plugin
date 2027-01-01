package chatimport

import (
	"archive/zip"
	"context"
	"io"
	"io/fs"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// archive is an export opened for reading: its regular files and the size each
// declares. Nothing outside the table is ever opened, so neither a name that
// leaves the export nor a link in an extracted directory is followed.
type archive struct {
	src   fs.FS
	sizes map[string]int64
}

// openArchive lists src and holds what its files declare to the limits, before
// any of them is opened.
func openArchive(ctx context.Context, src fs.FS, cfg Config) (*archive, error) {
	a := &archive{src: src, sizes: map[string]int64{}}
	var total int64
	add := func(name string, size uint64) error {
		if size > uint64(cfg.MaxEntryBytes) {
			return herr.Newf(ReasonEntryTooLarge, "%q declares %d bytes, more than the %d an entry may have", name, size, cfg.MaxEntryBytes)
		}
		if total += int64(size); total > cfg.MaxArchiveBytes {
			return herr.Newf(ReasonArchiveTooLarge, "the export's files declare more than %d bytes together", cfg.MaxArchiveBytes)
		}
		a.sizes[name] = int64(size)
		return nil
	}
	if zr, ok := zipReader(src); ok {
		return a, listZip(zr, add)
	}
	return a, fs.WalkDir(src, ".", func(name string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return badArchive("list %s: %v", name, err)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return badArchive("list %s: %v", name, err)
		}
		return add(name, uint64(info.Size()))
	})
}

// zipReader is src as a ZIP, whose central directory says more than its file
// system shows: a name used twice, or one that leaves the archive.
func zipReader(src fs.FS) (*zip.Reader, bool) {
	switch z := src.(type) {
	case *zip.Reader:
		return z, true
	case *zip.ReadCloser:
		return &z.Reader, true
	}
	return nil, false
}

func listZip(zr *zip.Reader, add func(name string, size uint64) error) error {
	seen := map[string]bool{}
	for _, f := range zr.File {
		name := strings.TrimSuffix(f.Name, "/")
		if !fs.ValidPath(name) || strings.Contains(name, `\`) {
			return badArchive("the entry name %q is not a path inside the archive", f.Name)
		}
		if seen[name] {
			return badArchive("two entries are named %q", name)
		}
		seen[name] = true
		if !f.Mode().IsRegular() {
			continue
		}
		if err := add(name, f.UncompressedSize64); err != nil {
			return err
		}
	}
	return nil
}

func badArchive(format string, args ...any) error {
	return herr.Newf(ReasonBadArchive, format, args...)
}

// read is the whole of entry name. It stops with chatimport/entry-too-large at
// the first byte past the size the entry declares, however much more it holds.
func (a *archive) read(ctx context.Context, name string) ([]byte, error) {
	size, ok := a.sizes[name]
	if !ok {
		return nil, herr.Newf(ReasonMissingEntry, "the export has no file %q", name)
	}
	f, err := a.src.Open(name)
	if err != nil {
		return nil, badArchive("open %q: %v", name, err)
	}
	defer f.Close()
	b, err := io.ReadAll(&boundedReader{ctx: ctx, r: f, name: name, left: size})
	if err == nil {
		return b, nil
	}
	if _, coded := herr.ReasonOf(err); coded || ctx.Err() != nil {
		return nil, err
	}
	return nil, badArchive("read %q: %v", name, err)
}

// boundedReader reads at most left bytes of r and fails when r holds more. It
// looks at the context before every read.
type boundedReader struct {
	ctx  context.Context
	r    io.Reader
	name string
	left int64
}

func (b *boundedReader) Read(p []byte) (int, error) {
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	// One byte more than allowed is asked for, to tell the end from an excess.
	if int64(len(p)) > b.left+1 {
		p = p[:b.left+1]
	}
	n, err := b.r.Read(p)
	if int64(n) > b.left {
		return 0, herr.Newf(ReasonEntryTooLarge, "%q holds more bytes than it declares", b.name)
	}
	b.left -= int64(n)
	return n, err
}
