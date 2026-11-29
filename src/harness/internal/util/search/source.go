package search

import (
	"io"
	"io/fs"
)

// Source is the caller's view of the workspace: list a directory, open a file.
// Names are slash-separated and relative to the view's root; "." is the root.
// It is not io/fs.FS because fs.ValidPath rejects names that are not valid UTF-8,
// so such a file could be listed but never opened.
type Source interface {
	ReadDir(name string) ([]fs.DirEntry, error)
	Open(name string) (io.ReadCloser, error)
}
