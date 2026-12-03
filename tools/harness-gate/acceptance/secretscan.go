package acceptance

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// The secret scan of an acceptance run (M4-C-4, SP-11): no key, session token or
// call token value may appear in a run record or log. It looks for the exact
// values the run knows (the owner's run-time key, a call token, a web session
// token) and for token-shaped text of the kinds the product redacts
// (src/harness/internal/testkit/redact TokenShape), so a value the runner never
// saw is still caught. A hit names the file, the line and the kind, never the value.

// Secret is one value the run knows and that must appear nowhere: Kind names it in
// a hit (owner-runtime-key, session-token, call-token).
type Secret struct {
	Kind  string
	Value string
}

// minSecretLen is the shortest value scanned for: a shorter one would match
// ordinary text, so it is refused rather than scanned or silently dropped.
const minSecretLen = 8

// secretShapes are the token shapes no record or log may hold, whatever the run
// knows: vendor API keys, GitHub tokens, bearer credentials and a token in a URL
// query (a web launch link).
var secretShapes = []struct {
	kind string
	re   *regexp.Regexp
}{
	{"anthropic-key", regexp.MustCompile(`sk-ant-[A-Za-z0-9_-]{8,}`)},
	{"api-key", regexp.MustCompile(`\bsk-(?:proj-)?[A-Za-z0-9_-]{20,}`)},
	{"github-token", regexp.MustCompile(`\bgh[oupsr]_[A-Za-z0-9_]{16,}|\bgithub_pat_[A-Za-z0-9_]{16,}`)},
	{"bearer-token", regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]{16,}`)},
	{"url-token", regexp.MustCompile(`[?&]token=[A-Za-z0-9_-]{8,}`)},
}

// SecretHit is one secret found: the file (slash path as given or found), the
// 1-based line, and the kind. It never carries the value.
type SecretHit struct {
	File string
	Line int
	Kind string
}

func (h SecretHit) String() string { return fmt.Sprintf("%s:%d: %s", h.File, h.Line, h.Kind) }

// ScanSecrets reads every regular file of paths (a directory is walked) and
// returns each line that holds a secrets value or a secret shape, in path and line
// order. A secret shorter than minSecretLen is an error, as is a path that cannot
// be read: the scan never passes on what it did not read.
func ScanSecrets(paths []string, secrets []Secret) ([]SecretHit, error) {
	for _, s := range secrets {
		if len(strings.TrimSpace(s.Value)) < minSecretLen {
			return nil, fmt.Errorf("secret %s is shorter than %d characters: it cannot be scanned for without matching ordinary text", s.Kind, minSecretLen)
		}
	}
	var files []string
	var errs []error
	for _, p := range paths {
		err := filepath.WalkDir(p, func(f string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.Type().IsRegular() {
				files = append(files, f)
			}
			return nil
		})
		if err != nil {
			errs = append(errs, err)
		}
	}
	slices.Sort(files)
	var hits []SecretHit
	for _, f := range files {
		h, err := scanFile(f, secrets)
		if err != nil {
			errs = append(errs, err)
		}
		hits = append(hits, h...)
	}
	return hits, errors.Join(errs...)
}

func scanFile(path string, secrets []Secret) ([]SecretHit, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	name := filepath.ToSlash(path)
	var hits []SecretHit
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 16<<20)
	line := 0
	for sc.Scan() {
		line++
		text := sc.Text()
		var kinds []string
		for _, s := range secrets {
			if strings.Contains(text, s.Value) && !slices.Contains(kinds, s.Kind) {
				kinds = append(kinds, s.Kind)
			}
		}
		for _, sh := range secretShapes {
			if sh.re.MatchString(text) && !slices.Contains(kinds, sh.kind) {
				kinds = append(kinds, sh.kind)
			}
		}
		for _, k := range kinds {
			hits = append(hits, SecretHit{File: name, Line: line, Kind: k})
		}
	}
	if err := sc.Err(); err != nil {
		return hits, fmt.Errorf("%s: %w", name, err)
	}
	return hits, nil
}

// CheckSecrets is ScanSecrets as a check: it fails naming every hit's file, line
// and kind (M4-C-4, SP-11).
func CheckSecrets(paths []string, secrets []Secret) error {
	hits, err := ScanSecrets(paths, secrets)
	if err != nil {
		return fmt.Errorf("secret scan: %w", err)
	}
	if len(hits) == 0 {
		return nil
	}
	lines := make([]string, len(hits))
	for i, h := range hits {
		lines[i] = h.String()
	}
	return fmt.Errorf("secret scan: %d secret value(s) in the run records and logs (M4-C-4, SP-11); scrub the record and rotate the key:\n  %s", len(hits), strings.Join(lines, "\n  "))
}
