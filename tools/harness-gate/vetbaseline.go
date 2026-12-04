package main

import (
	"bufio"
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// VetBaselinePath is the vet baseline, relative to the repository root: the own
// analyzers' findings that were on main when the owner accepted them
// (DH-ADR-42). The vet gate fails only on findings beyond it. A root without the
// file has an empty baseline, so every finding fails, as before DH-ADR-42.
const VetBaselinePath = "tools/harness-gate/vet-baseline.txt"

// vetBaselineHeader opens the file VetBaselineWrite writes.
const vetBaselineHeader = `# Vet baseline (DH-ADR-42): findings of the project's own analyzers that were
# on main when the owner accepted them. The vet gate fails only on findings
# beyond these. Each line is: count <TAB> file <TAB> message. A file may have
# up to count findings with that exact message, at any line.
#
# The list may only shrink. After fixing findings, remove their entries with
#   GOWORK=off go -C tools/harness-gate run . vet-baseline --root ../..
# which never adds an entry. Adding one needs --grow and the owner's approval.
`

// VetFinding is one diagnostic of the own analyzers: the file relative to the
// repository root in slash form, its position, and the message.
type VetFinding struct {
	File      string
	Line, Col int
	Message   string
}

// key is what the baseline counts by: the file and the message, not the line, so
// an edit elsewhere in the file does not turn a known finding into a new one.
func (f VetFinding) key() vetKey { return vetKey{f.File, f.Message} }

func (f VetFinding) String() string {
	return fmt.Sprintf("%s:%d:%d: %s", f.File, f.Line, f.Col, f.Message)
}

type vetKey struct{ File, Message string }

// VetBaseline is the number of findings allowed per file and message.
type VetBaseline map[vetKey]int

var findingPattern = regexp.MustCompile(`^(.+?\.go):(\d+)(?::(\d+))?: (.+)$`)

// parseVetOutput reads the combined output of "go vet -vettool" run in dir. It
// returns the findings, with file paths made relative to root, and every line it
// could not explain: anything but a finding, a "# package" header, a blank line or
// a module download. A caller treats an unexplained line as a failure, so a build
// error is never mistaken for a known finding.
func parseVetOutput(out, root, dir string) (findings []VetFinding, unexplained []string) {
	for line := range strings.Lines(out) {
		line = strings.TrimRight(line, "\r\n")
		switch {
		case strings.TrimSpace(line) == "", strings.HasPrefix(line, "# "), strings.HasPrefix(line, "go: downloading "):
			continue
		}
		m := findingPattern.FindStringSubmatch(line)
		if m == nil {
			unexplained = append(unexplained, line)
			continue
		}
		file := m[1]
		if !filepath.IsAbs(file) {
			file = filepath.Join(dir, file)
		}
		if rel, err := filepath.Rel(root, file); err == nil && !strings.HasPrefix(rel, "..") {
			file = rel
		}
		ln, _ := strconv.Atoi(m[2])
		col, _ := strconv.Atoi(m[3])
		findings = append(findings, VetFinding{File: filepath.ToSlash(file), Line: ln, Col: col, Message: m[4]})
	}
	return findings, unexplained
}

// ReadVetBaseline reads VetBaselinePath under root. A missing file is an empty
// baseline; a malformed line is an error, never skipped.
func ReadVetBaseline(root string) (VetBaseline, error) {
	b := VetBaseline{}
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(VetBaselinePath)))
	if os.IsNotExist(err) {
		return b, nil
	}
	if err != nil {
		return nil, fmt.Errorf("vet baseline: %w", err)
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimRight(sc.Text(), "\r")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.SplitN(line, "\t", 3)
		count, err := strconv.Atoi(strings.TrimSpace(parts[0]))
		if len(parts) != 3 || err != nil || count < 1 {
			return nil, fmt.Errorf("vet baseline: %s:%d: want count<TAB>file<TAB>message with count >= 1", VetBaselinePath, n)
		}
		k := vetKey{parts[1], parts[2]}
		if _, dup := b[k]; dup {
			return nil, fmt.Errorf("vet baseline: %s:%d: duplicate entry for %s", VetBaselinePath, n, parts[1])
		}
		b[k] = count
	}
	return b, sc.Err()
}

// countFindings counts findings per key.
func countFindings(findings []VetFinding) VetBaseline {
	counts := VetBaseline{}
	for _, f := range findings {
		counts[f.key()]++
	}
	return counts
}

// VetCheck is the comparison of findings with a baseline.
type VetCheck struct {
	New       []VetFinding // every finding of a key that exceeds its allowance
	Known     int          // findings within the baseline
	Removable int          // allowed findings no longer present
}

// Check compares findings with b. When a file has more findings with one message
// than b allows, all of them are reported as new: line numbers are not recorded,
// so the gate cannot tell which one was added.
func (b VetBaseline) Check(findings []VetFinding) VetCheck {
	var c VetCheck
	counts := countFindings(findings)
	for _, f := range findings {
		if counts[f.key()] > b[f.key()] {
			c.New = append(c.New, f)
		} else {
			c.Known++
		}
	}
	for k, allowed := range b {
		if counts[k] < allowed {
			c.Removable += allowed - counts[k]
		}
	}
	sortFindings(c.New)
	return c
}

func sortFindings(fs []VetFinding) {
	slices.SortFunc(fs, func(a, b VetFinding) int {
		if c := strings.Compare(a.File, b.File); c != 0 {
			return c
		}
		if a.Line != b.Line {
			return a.Line - b.Line
		}
		if a.Col != b.Col {
			return a.Col - b.Col
		}
		return strings.Compare(a.Message, b.Message)
	})
}

// Shrink is the baseline after fixes: each entry lowered to the findings still
// present, and entries with none left removed. It never adds an entry or raises a
// count; refused is the number of findings it left out for that reason.
func (b VetBaseline) Shrink(findings []VetFinding) (next VetBaseline, refused int) {
	next = VetBaseline{}
	for k, n := range countFindings(findings) {
		keep := min(n, b[k])
		if keep > 0 {
			next[k] = keep
		}
		refused += n - keep
	}
	return next, refused
}

// Grow is b with every finding recorded: each entry raised to the findings present
// and new entries added. It never lowers or removes an entry, so running it on two
// hosts records what each host's C compiler lets it see (cgo files).
func (b VetBaseline) Grow(findings []VetFinding) VetBaseline {
	next := maps.Clone(b)
	for k, n := range countFindings(findings) {
		next[k] = max(next[k], n)
	}
	return next
}

// WriteVetBaseline writes b under root, sorted by file and message.
func WriteVetBaseline(root string, b VetBaseline) error {
	keys := slices.SortedFunc(maps.Keys(b), func(x, y vetKey) int {
		if c := strings.Compare(x.File, y.File); c != 0 {
			return c
		}
		return strings.Compare(x.Message, y.Message)
	})
	var buf bytes.Buffer
	buf.WriteString(vetBaselineHeader)
	for _, k := range keys {
		fmt.Fprintf(&buf, "%d\t%s\t%s\n", b[k], k.File, k.Message)
	}
	return os.WriteFile(filepath.Join(root, filepath.FromSlash(VetBaselinePath)), buf.Bytes(), 0o644)
}

// ownVetStep runs the own analyzers through "go vet -vettool" in mod with tags. A
// clean run prints "ok". A run whose output is only findings adds them to found and
// returns nil: the caller judges them against the baseline. Anything else fails
// the step with its full output, as goStep does.
func (c *Config) ownVetStep(ctx context.Context, w io.Writer, mod, tags string, found map[VetFinding]struct{}) error {
	args := []string{"vet", tags, "-vettool=" + c.VetTool, "./..."}
	label := "go " + strings.Join(args, " ")
	out, err := c.command(ctx, mod, c.env(vetToolEnv+"=1"), c.Go, args...)
	if err == nil {
		fmt.Fprintf(w, "ok   %s: %s\n", c.rel(mod), label)
		return nil
	}
	findings, unexplained := parseVetOutput(out, c.Root, mod)
	if ctx.Err() != nil || len(findings) == 0 || len(unexplained) > 0 {
		return c.report(ctx, w, mod, label, out, err)
	}
	for _, f := range findings {
		found[f] = struct{}{}
	}
	fmt.Fprintf(w, "ok   %s: %s: %d findings, checked against the vet baseline below\n", c.rel(mod), label, len(findings))
	return nil
}

// ownVetFindings runs ownVetStep for every module and vet tag set. A finding
// reported under several tag sets is counted once.
func (c *Config) ownVetFindings(ctx context.Context, w io.Writer) ([]VetFinding, []error) {
	found := map[VetFinding]struct{}{}
	var errs []error
	for _, mod := range c.Modules {
		for _, tags := range vetTagSets {
			if err := c.ownVetStep(ctx, w, mod, tags, found); err != nil {
				errs = append(errs, err)
			}
		}
	}
	findings := slices.Collect(maps.Keys(found))
	sortFindings(findings)
	return findings, errs
}

// VetBaselineGOOS are the systems whose files the baseline covers. A lane vets
// only its own system's files, so the baseline is taken for all of them at once:
// otherwise a file built only on Linux would lose its entries when the baseline is
// rewritten on Windows.
var VetBaselineGOOS = []string{"linux", "darwin", "windows"}

// allPlatformVetFindings is ownVetFindings for every VetBaselineGOOS, with a
// finding seen on several systems counted once.
func (c *Config) allPlatformVetFindings(ctx context.Context, w io.Writer) ([]VetFinding, []error) {
	found := map[VetFinding]struct{}{}
	var errs []error
	for _, goos := range VetBaselineGOOS {
		fmt.Fprintf(w, "vet baseline: GOOS=%s\n", goos)
		sys := *c
		sys.Environ = setEnv(c.Environ, "GOOS="+goos)
		if goos != runtime.GOOS {
			// The host's C compiler cannot build another system's cgo files.
			sys.Environ = setEnv(sys.Environ, "CGO_ENABLED=0")
		}
		findings, sysErrs := sys.ownVetFindings(ctx, w)
		errs = append(errs, sysErrs...)
		for _, f := range findings {
			found[f] = struct{}{}
		}
	}
	findings := slices.Collect(maps.Keys(found))
	sortFindings(findings)
	return findings, errs
}

// checkVetBaseline prints the new findings, one per line in the compiler's
// file:line:col form, and the totals; it fails when any finding is new.
func (c *Config) checkVetBaseline(w io.Writer, findings []VetFinding) error {
	b, err := ReadVetBaseline(c.Root)
	if err != nil {
		return err
	}
	res := b.Check(findings)
	for _, f := range res.New {
		fmt.Fprintln(w, f)
	}
	fmt.Fprintf(w, "vet baseline: %d new, %d known (%s), %d fixed and removable\n", len(res.New), res.Known, VetBaselinePath, res.Removable)
	if res.Removable > 0 {
		fmt.Fprintln(w, "vet baseline: remove the fixed entries with: harness-gate vet-baseline")
	}
	if len(res.New) > 0 {
		return fmt.Errorf("vet: %d findings not in the vet baseline; fix them (DH-ADR-42)", len(res.New))
	}
	return nil
}

// runVetBaseline is "harness-gate vet-baseline [--root dir] [--grow]". It runs the
// own analyzers and rewrites VetBaselinePath. Without --grow it only removes
// entries and lowers counts (Shrink), and exits 1 when findings beyond the baseline
// remain. With --grow it adds every current finding and removes nothing (Grow);
// that accepts new violations and needs the owner's approval (DH-ADR-42).
func runVetBaseline(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var grow bool
	root, ok := subcommandFlags("vet-baseline", args, stderr, func(f *flag.FlagSet) {
		f.BoolVar(&grow, "grow", false, "also record findings that are not in the baseline (accepts new violations; owner approval only)")
	})
	if !ok {
		return 2
	}
	cfg, err := NewConfig(root)
	if err != nil {
		fmt.Fprintf(stderr, "harness-gate vet-baseline: %v\n", err)
		return 2
	}
	findings, errs := cfg.allPlatformVetFindings(ctx, stdout)
	if len(errs) > 0 {
		fmt.Fprintf(stdout, "harness-gate vet-baseline: FAILED, baseline not written: %v\n", errs)
		return 1
	}
	old, err := ReadVetBaseline(cfg.Root)
	if err != nil {
		fmt.Fprintf(stderr, "harness-gate vet-baseline: %v\n", err)
		return 2
	}
	next, refused := old.Shrink(findings)
	if grow {
		next, refused = old.Grow(findings), 0
	}
	if err := WriteVetBaseline(cfg.Root, next); err != nil {
		fmt.Fprintf(stderr, "harness-gate vet-baseline: %v\n", err)
		return 2
	}
	total := 0
	for _, n := range next {
		total += n
	}
	fmt.Fprintf(stdout, "vet baseline: wrote %d entries, %d findings, to %s\n", len(next), total, VetBaselinePath)
	if refused > 0 {
		fmt.Fprintf(stdout, "vet baseline: %d findings are not in the baseline and were not added; fix them (or pass --grow with the owner's approval)\n", refused)
		return 1
	}
	return 0
}
