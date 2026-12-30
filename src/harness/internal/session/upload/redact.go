package upload

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Redactor rewrites one record before it may leave the machine: it masks part
// of the payload, or withholds the record (Withheld set, Payload empty). It
// must be deterministic: the same record and version give the same output, so
// a preview's digest can be recomputed after a restart. A new behaviour is a
// new Version, which changes the fingerprint.
type Redactor struct {
	ID      string
	Version int
	Apply   func(Record) (Record, error)
}

// Masker gives what masks the secret store's values: each call looks the store
// up as it is mounted now and returns every value it has released, with the
// store itself; with no store the snapshot is empty and the store nil. A pass
// over a session's records takes one snapshot before its first record and masks
// every record with it.
type Masker interface {
	Snapshot() (secret.Snapshot, *secret.Store)
}

// look is one lookup of the secret store: the store, nil when none is mounted,
// and what it had released.
type look struct {
	known secret.Snapshot
	store *secret.Store
}

// BaselineID is the baseline redactor's id; it always runs, and runs last.
const BaselineID = "baseline"

// baselineVersion is bumped whenever the baseline's patterns change, or how it
// masks. Version 2: released values that overlap are masked as one.
const baselineVersion = 2

// Mask is what the baseline writes over a secret.
const Mask = "[redacted]"

// secretPatterns are credentials of well-known shapes. Their matches hold no
// JSON metacharacter, so masking them in a payload's text keeps it valid JSON;
// a private-key block's line breaks are \n escapes there.
var secretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[^"]*?-----END [A-Z ]*PRIVATE KEY-----`),
	regexp.MustCompile(`(?i)\bbearer [A-Za-z0-9\-._~+/]{8,}=*`),
	regexp.MustCompile(`\bsk-[A-Za-z0-9_\-]{16,}`),
	regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{20,}`),
	regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}`),
	regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
	regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9\-]{10,}`),
}

// Baseline is the redactor every upload runs last: it masks known's values and
// credentials of well-known shapes in each payload.
func Baseline(known secret.Snapshot) Redactor {
	return Redactor{ID: BaselineID, Version: baselineVersion, Apply: func(r Record) (Record, error) {
		if r.Withheld || len(r.Payload) == 0 {
			return r, nil
		}
		text := known.MaskString(string(r.Payload))
		for _, p := range secretPatterns {
			text = p.ReplaceAllString(text, Mask)
		}
		r.Payload = json.RawMessage(text)
		return r, nil
	}}
}

// Registry is the ordered redactor rule set with the baseline last. Its
// Fingerprint names the rule set: adding, removing or re-versioning a
// redactor changes it, and an authorised upload then needs reconfirmation.
type Registry struct {
	mu     sync.Mutex
	list   []Redactor
	masker Masker
}

// NewRegistry returns a registry holding only the baseline over m; with a nil m
// it masks no released value.
func NewRegistry(m Masker) *Registry { return &Registry{masker: m} }

// Add mounts r after the redactors added before it (the baseline stays last).
func (g *Registry) Add(r Redactor) error {
	if r.ID == "" || r.Version < 1 || r.Apply == nil || strings.ContainsAny(r.ID, "@\n") {
		return herr.New(ReasonInvalid, "upload: a redactor needs an id without @ or a newline, a version of at least 1 and Apply")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if r.ID == BaselineID {
		return herr.Newf(ReasonInvalid, "upload: %q is the baseline's id", r.ID)
	}
	for _, x := range g.list {
		if x.ID == r.ID {
			return herr.Newf(ReasonInvalid, "upload: redactor %q is mounted", r.ID)
		}
	}
	g.list = append(g.list, r)
	return nil
}

// Fingerprint is "sha256:" and the hex SHA-256 over each mounted redactor's
// "id@version" line, in the order they run.
func (g *Registry) Fingerprint() string { return fingerprint(g.rules(secret.Snapshot{})) }

// rules returns the mounted redactors in their running order, the baseline over
// known.
func (g *Registry) rules(known secret.Snapshot) []Redactor {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append(append(make([]Redactor, 0, len(g.list)+1), g.list...), Baseline(known))
}

// look looks the masker's store up as it is mounted now.
func (g *Registry) look() look {
	if g.masker == nil {
		return look{}
	}
	known, st := g.masker.Snapshot()
	return look{known, st}
}

func fingerprint(rules []Redactor) string {
	h := sha256.New()
	for _, r := range rules {
		h.Write([]byte(r.ID + "@" + strconv.Itoa(r.Version) + "\n"))
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// redact runs rules over r in order and returns the result with the ids of the
// redactors that changed it. A redactor's error, a changed position or type,
// or a payload that is not JSON is upload/redactor: nothing unredacted is ever
// returned.
func redact(rules []Redactor, r Record) (Record, []string, error) {
	var changed []string
	for _, x := range rules {
		before := string(r.Canonical())
		out, err := x.Apply(r)
		if err != nil {
			return Record{}, nil, herr.Wrap(ReasonRedactor, err, "upload: redactor "+x.ID)
		}
		if out.Seq != r.Seq || out.Type != r.Type || out.Time != r.Time {
			return Record{}, nil, herr.Newf(ReasonRedactor, "upload: redactor %s moved record %d", x.ID, r.Seq)
		}
		if out.Withheld {
			out.Payload = nil
		} else if len(out.Payload) > 0 && !json.Valid(out.Payload) {
			return Record{}, nil, herr.Newf(ReasonRedactor, "upload: redactor %s left record %d's payload invalid", x.ID, r.Seq)
		}
		r = out
		if string(r.Canonical()) != before {
			changed = append(changed, x.ID)
		}
	}
	return r, changed, nil
}
