//go:build e2e

package e2e

// The catalogue of the 22.x suites (implementation-plan Stage 5.1, "Every 22.x
// row has one feature"): each DH-S-22 scenario id of the committed acceptance
// index maps to exactly one feature of this directory (by its @<id> tag) with
// exactly one binding file, every scenario of that feature opens with the
// browser preflight, and the listing equals testdata/s22_catalogue.golden.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const s22CatalogueGolden = "testdata/s22_catalogue.golden"

var (
	s22RowTag   = regexp.MustCompile(`^@(DH-E-[A-Z0-9]+-\d+)$`)
	s22StepLine = regexp.MustCompile(`^(Given|When|Then|And|But) (.*)$`)
	s22Bridge   = regexp.MustCompile(s22BridgeRe)
	// s22Kinds are the patterns each kind of binding registers.
	s22Kinds = map[bool][]*regexp.Regexp{
		false: {regexp.MustCompile(s22PreflightRe), s22Bridge},
		true:  {regexp.MustCompile(s22PreflightRe), regexp.MustCompile(s22WalkRe), regexp.MustCompile(s22SafariRe)},
	}
)

type s22Catalogue struct {
	ids     []string
	listing string
	feature map[string][]string // id -> features tagged with it
	what    map[string]string   // feature -> its test, or "manual"
	binding map[string]string   // feature -> its binding file
}

// s22StageIDs lists the DH-S-22 scenario ids of index in index order.
func s22StageIDs(index string) ([]string, error) {
	data, err := os.ReadFile(index)
	if err != nil {
		return nil, err
	}
	var ids []string
	inStage := false
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		switch indent := len(line) - len(strings.TrimLeft(line, " ")); {
		case indent == 0:
			inStage = false
		case indent == 2:
			inStage = trim == brgStage+":"
		case inStage:
			if v, ok := strings.CutPrefix(trim, "- id:"); ok {
				ids = append(ids, strings.TrimSpace(v))
			}
		}
	}
	return ids, nil
}

func (c *s22Catalogue) readIndex(n int) error {
	root, err := brgRepoRoot()
	if err != nil {
		return err
	}
	if c.ids, err = s22StageIDs(filepath.Join(root, filepath.FromSlash(brgIndex))); err != nil {
		return err
	}
	if len(c.ids) != n {
		return fmt.Errorf("%s lists %d %s scenario ids, want %d: %v", brgIndex, len(c.ids), brgStage, n, c.ids)
	}
	return nil
}

func (c *s22Catalogue) list() error {
	features, err := filepath.Glob("*.feature")
	if err != nil {
		return err
	}
	bindings, err := filepath.Glob("*_test.go")
	if err != nil {
		return err
	}
	c.feature, c.what, c.binding = map[string][]string{}, map[string]string{}, map[string]string{}
	var errs []error
	for _, f := range features {
		data, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		tags, steps := s22ParseFeature(string(data))
		var rows []string
		manual := slices.Contains(tags, "@manual")
		for _, tag := range tags {
			if m := s22RowTag.FindStringSubmatch(tag); m != nil {
				rows = append(rows, m[1])
			}
		}
		if len(rows) == 0 {
			continue
		}
		if len(rows) != 1 {
			errs = append(errs, fmt.Errorf("%s is tagged with %d row ids %v, want one", f, len(rows), rows))
			continue
		}
		id := rows[0]
		if !slices.Contains(c.ids, id) {
			errs = append(errs, fmt.Errorf("%s records %s, which %s does not list under %s", f, id, brgIndex, brgStage))
		}
		c.feature[id] = append(c.feature[id], f)
		errs = append(errs, c.checkSteps(f, id, manual, steps))
		errs = append(errs, c.checkBinding(f, id, manual, bindings))
	}
	return errors.Join(errs...)
}

// s22ParseFeature returns the tags before Feature: and each scenario's steps.
func s22ParseFeature(text string) (tags []string, scenarios [][]string) {
	inFeature := false
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		trim := strings.TrimSpace(line)
		switch {
		case !inFeature && strings.HasPrefix(trim, "@"):
			tags = append(tags, strings.Fields(trim)...)
		case strings.HasPrefix(trim, "Feature:"):
			inFeature = true
		case strings.HasPrefix(trim, "Scenario:"):
			scenarios = append(scenarios, nil)
		case len(scenarios) > 0 && s22StepLine.MatchString(trim):
			scenarios[len(scenarios)-1] = append(scenarios[len(scenarios)-1], trim)
		}
	}
	return tags, scenarios
}

func (c *s22Catalogue) checkSteps(f, id string, manual bool, scenarios [][]string) error {
	if len(scenarios) == 0 {
		return fmt.Errorf("%s has no scenario", f)
	}
	var errs []error
	var tests []string
	for i, steps := range scenarios {
		if len(steps) == 0 || steps[0] != s22PreflightStep {
			errs = append(errs, fmt.Errorf("%s scenario %d does not open with %q", f, i+1, s22PreflightStep))
		}
		for _, s := range steps {
			text := s22StepLine.FindStringSubmatch(s)[2]
			if !slices.ContainsFunc(s22Kinds[manual], func(re *regexp.Regexp) bool { return re.MatchString(text) }) {
				errs = append(errs, fmt.Errorf("%s: no step of its binding matches %q", f, s))
			}
			if m := s22Bridge.FindStringSubmatch(text); m != nil {
				if m[2] != id {
					errs = append(errs, fmt.Errorf("%s is tagged %s but bridges %s", f, id, m[2]))
				}
				tests = append(tests, m[1])
			}
		}
	}
	switch {
	case manual && len(tests) > 0:
		errs = append(errs, fmt.Errorf("%s is manual (TC-25m) but bridges %v", f, tests))
	case manual:
		c.what[f] = "manual"
	case len(tests) == 0:
		errs = append(errs, fmt.Errorf("%s bridges no scenario test", f))
	default:
		c.what[f] = strings.Join(slices.Compact(tests), ",")
	}
	return errors.Join(errs...)
}

func (c *s22Catalogue) checkBinding(f, id string, manual bool, bindings []string) error {
	base := strings.TrimSuffix(f, ".feature")
	call := `s22Run(t, "` + base + `", `
	steps := `s22Bridged(t, "` + id + `")`
	if manual {
		steps = `s22Manual(t, "` + id + `")`
	}
	var found []string
	for _, b := range bindings {
		data, err := os.ReadFile(b)
		if err != nil {
			return err
		}
		if strings.Contains(string(data), call) {
			found = append(found, b)
		}
	}
	want := base + "_test.go"
	if len(found) != 1 || found[0] != want {
		return fmt.Errorf("%s: want exactly one binding %s running it through s22Run, found %v", f, want, found)
	}
	data, err := os.ReadFile(want)
	if err != nil {
		return err
	}
	if !strings.Contains(string(data), call+steps+")") {
		return fmt.Errorf("%s does not run %s with %s", want, f, steps)
	}
	c.binding[f] = want
	return nil
}

func (c *s22Catalogue) eachOnce() error {
	var errs []error
	var b strings.Builder
	for _, id := range c.ids {
		fs := c.feature[id]
		if len(fs) != 1 {
			errs = append(errs, fmt.Errorf("%s maps to %d features %v, want exactly one", id, len(fs), fs))
			continue
		}
		fmt.Fprintf(&b, "%s %s %s %s\n", id, fs[0], c.binding[fs[0]], c.what[fs[0]])
	}
	c.listing = b.String()
	return errors.Join(errs...)
}

func (c *s22Catalogue) golden(rel string) error {
	want, err := os.ReadFile(filepath.FromSlash(rel))
	if err != nil {
		return err
	}
	if got := c.listing; strings.ReplaceAll(string(want), "\r\n", "\n") != got {
		return fmt.Errorf("the catalogue differs from %s; got:\n%s", rel, got)
	}
	return nil
}
