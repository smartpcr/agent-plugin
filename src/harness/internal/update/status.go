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
	Result    Result `json:"result"`
	Running   string `json:"running"`
	Available string `json:"available,omitempty"`
	Channel   string `json:"channel,omitempty"`
	// Required: Running is below the manifest's minimumVersion. It is told to
	// the person whatever the rollout, and blocks nothing.
	Required       bool      `json:"required,omitempty"`
	Reason         string    `json:"reason,omitempty"`
	Detail         string    `json:"detail,omitempty"`
	CheckedAt      time.Time `json:"checkedAt,omitzero"`
	RestartPending bool      `json:"restartPending"`
	// Automatic is whether the automatic schedule is on and the sharing gate
	// lets it send; off, only "check now" and `dsh update` reach the feed.
	Automatic bool `json:"automatic"`
	// Baseline is why the start-time image is unknown, "" when it was
	// recorded; RestartPending is then always false.
	Baseline string `json:"baseline,omitempty"`
}

// Latest reports whether the verified release is no newer than Running. A
// newer one this installation is not offered (outside the staged rollout, or
// no build for this platform) is ResultCurrent too, and is not the latest.
func (s Status) Latest() bool {
	return s.Result == ResultCurrent && s.Reason == string(ReasonNotNewer)
}

// InstallCommand is the command that installs the release channel offers.
func InstallCommand(channel string) string {
	if channel == "" || channel == DefaultChannel {
		return "dsh update"
	}
	return "dsh update --channel " + channel
}

// Notice reports whether the status is one a person is told about.
func (s Status) Notice() bool { return s.Result == ResultAvailable }

// Image is the program file this process started from. A running process
// keeps its loaded image when the file is replaced (DH-R-ELECTRONUPDATER-9);
// Changed reports that the file now differs, which is "restart pending".
// Nothing is written to the home (DH-R-ELECTRONUPDATER-10): the record is the
// start-time identity and digest held in memory.
type Image struct {
	path  string
	info  os.FileInfo
	sum   string
	probe imageProbe

	mu      sync.Mutex
	seen    imageStat // the file when it last had sum
	changed bool
}

// imageProbe is how an Image looks at its file: systemProbe outside tests.
type imageProbe struct {
	ctime  func(*os.File) time.Time
	now    func() time.Time
	digest func(io.Reader) (string, error)
}

var systemProbe = imageProbe{ctime: changeTime, now: time.Now, digest: sha256Hex}

// imageStat is what the file system says of the program file, and when it was
// asked. Any write moves ctime, which no caller can put back; it is zero where
// the file system keeps none.
type imageStat struct {
	info      os.FileInfo
	ctime, at time.Time
}

// imageSettle is how much older than its reading a file's ctime must be to be
// relied on: a write within the file system's clock step leaves it unmoved.
const imageSettle = 2 * time.Second

// same reports whether now is certainly the file s describes, unwritten since.
func (s imageStat) same(now imageStat) bool {
	return !s.ctime.IsZero() && s.at.Sub(s.ctime) >= imageSettle && now.ctime.Equal(s.ctime) && os.SameFile(now.info, s.info) &&
		now.info.Size() == s.info.Size() && now.info.ModTime().Equal(s.info.ModTime())
}

// OpenImage records path's file identity and SHA-256.
func OpenImage(path string) (*Image, error) { return openImage(path, systemProbe) }

func openImage(path string, p imageProbe) (*Image, error) {
	sum, seen, err := p.read(path)
	if err != nil {
		return nil, err
	}
	return &Image{path: path, info: seen.info, sum: sum, probe: p, seen: seen}, nil
}

// Path is the program file.
func (i *Image) Path() string { return i.path }

// Digest is the SHA-256 recorded at start.
func (i *Image) Digest() string { return i.sum }

// Changed reports whether the file at Path is no longer the one recorded at
// start: another file (a swap renames a new one into place) or other bytes in
// the same file, whatever its size and modification time say. Once changed it
// stays changed: a later swap back still needs a restart to be known. A file
// that is gone or unreadable counts as changed. Every page and stream draw asks,
// so the file is read again only when its imageStat moved or is too fresh.
func (i *Image) Changed() bool {
	if i == nil {
		return false
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.changed {
		return true
	}
	if now, err := i.probe.stat(i.path); err == nil && i.seen.same(now) {
		return false
	}
	sum, seen, err := i.probe.read(i.path)
	if err != nil || !os.SameFile(seen.info, i.info) || sum != i.sum {
		i.changed = true
	}
	i.seen = seen
	return i.changed
}

// stat is path's imageStat, without reading its bytes.
func (p imageProbe) stat(path string) (imageStat, error) {
	f, err := os.Open(path)
	if err != nil {
		return imageStat{}, err
	}
	defer f.Close()
	return p.statOpen(f)
}

func (p imageProbe) statOpen(f *os.File) (imageStat, error) {
	at := p.now()
	info, err := f.Stat()
	if err != nil {
		return imageStat{}, err
	}
	return imageStat{info: info, ctime: p.ctime(f), at: at}, nil
}

// read is path's digest and its imageStat from before the read.
func (p imageProbe) read(path string) (string, imageStat, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", imageStat{}, err
	}
	defer f.Close()
	seen, err := p.statOpen(f)
	if err != nil {
		return "", imageStat{}, err
	}
	sum, err := p.digest(f)
	return sum, seen, err
}

func sha256Hex(r io.Reader) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
