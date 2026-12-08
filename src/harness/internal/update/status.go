package update

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"sync"
	"time"
)

// Result is the outcome of the latest check.
type Result string

const (
	// ResultNone: no check has run.
	ResultNone Result = "none"
	// ResultCurrent: the feed verified and holds nothing newer for this
	// platform (or this install is outside an automatic check's rollout).
	ResultCurrent Result = "current"
	// ResultAvailable: a verified newer release; the only result that notifies.
	ResultAvailable Result = "available"
	// ResultRefused: the manifest failed verification; nothing is shown.
	ResultRefused Result = "refused"
	// ResultFailed: the feed could not be reached or read.
	ResultFailed Result = "failed"
)

// Status is what the web page's update rows read (DH-D-WEBAPP-10): the
// verified result of the latest check and whether the program file on disk is
// no longer the one this process started from.
type Status struct {
	Result         Result    `json:"result"`
	Running        string    `json:"running"`
	Available      string    `json:"available,omitempty"`
	Channel        string    `json:"channel,omitempty"`
	Required       bool      `json:"required,omitempty"`
	Reason         string    `json:"reason,omitempty"`
	Detail         string    `json:"detail,omitempty"`
	CheckedAt      time.Time `json:"checkedAt,omitzero"`
	RestartPending bool      `json:"restartPending"`
}

// Notice reports whether the status is one a person is told about.
func (s Status) Notice() bool { return s.Result == ResultAvailable }

// Image is the program file this process started from. A running process
// keeps its loaded image when the file is replaced (DH-R-ELECTRONUPDATER-9);
// Changed reports that the file now differs, which is "restart pending".
// Nothing is written to the home (DH-R-ELECTRONUPDATER-10): the record is the
// start-time digest held in memory.
type Image struct {
	path string

	mu      sync.Mutex
	size    int64
	mod     time.Time
	sum     string
	changed bool
}

// OpenImage records path's size, modification time and SHA-256.
func OpenImage(path string) (*Image, error) {
	sum, info, err := fileDigest(path)
	if err != nil {
		return nil, err
	}
	return &Image{path: path, size: info.Size(), mod: info.ModTime(), sum: sum}, nil
}

// Path is the program file.
func (i *Image) Path() string { return i.path }

// Digest is the SHA-256 recorded at start.
func (i *Image) Digest() string { return i.sum }

// Changed reports whether the file at Path is no longer the one recorded at
// start. Once changed it stays changed: a later swap back still needs a
// restart to be known. A file that is gone or unreadable counts as changed.
func (i *Image) Changed() bool {
	if i == nil {
		return false
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.changed {
		return true
	}
	info, err := os.Stat(i.path)
	if err != nil {
		i.changed = true
		return true
	}
	if info.Size() == i.size && info.ModTime().Equal(i.mod) {
		return false
	}
	sum, info, err := fileDigest(i.path)
	if err != nil || sum != i.sum {
		i.changed = true
		return true
	}
	i.size, i.mod = info.Size(), info.ModTime()
	return false
}

func fileDigest(path string) (string, os.FileInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", nil, err
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", nil, err
	}
	return hex.EncodeToString(h.Sum(nil)), info, nil
}
