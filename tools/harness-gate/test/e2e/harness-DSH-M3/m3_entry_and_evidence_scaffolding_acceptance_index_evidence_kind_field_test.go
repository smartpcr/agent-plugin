//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

// aiekModuleRoot is tools/harness-gate, seen from tools/harness-gate/test/e2e/harness-DSH-M3.
func aiekModuleRoot() (string, error) {
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return "", err
	}
	if !bytes.Contains(data, []byte("module github.com/smartpcr/agent-plugin/tools/harness-gate")) {
		return "", fmt.Errorf("%s is not the harness-gate module", root)
	}
	return root, nil
}

// aiekList renders a parsed index one entry per line, the form of the committed
// testdata/index_m2.golden listing of the acceptance package.
func aiekList(x *acceptance.Index) string {
	var b strings.Builder
	b.WriteString("built-through: " + x.BuiltThrough + "\n")
	for _, s := range x.Stages {
		if len(s.Scenarios) == 0 {
			b.WriteString(s.ID + " (none)\n")
		}
		for _, e := range s.Scenarios {
			ev := string(e.Evidence)
			if e.Evidence == acceptance.EvidenceUnstated {
				ev = "unstated"
			}
			b.WriteString(s.ID + " " + e.ID + " authored=" + e.Authored + " credential=" + string(e.Credential) +
				" evidence=" + ev + " requires=[" + strings.Join(e.Requires, ",") + "]\n")
		}
	}
	return b.String()
}

type aiekParse struct {
	src   string
	index *acceptance.Index
	err   error
}

type aiekM3Row struct {
	stage, evidence, section string
}

type aiekState struct {
	entry   string
	texts   map[string]*aiekParse
	order   []string
	path    string
	src     []byte
	index   *acceptance.Index
	loadErr error
	m3      map[string]aiekM3Row
}

func (s *aiekState) givenTexts(entry, authored, stage string, table *godog.Table) error {
	if len(table.Rows) < 2 {
		return fmt.Errorf("the table lists no index text")
	}
	s.entry = entry
	s.texts = map[string]*aiekParse{}
	head := "built-through: DH-S-1\nstages:\n  " + stage + ":\n    - id: " + entry + "\n      authored: " + authored + "\n"
	for _, row := range table.Rows[1:] {
		name, lines := row.Cells[0].Value, row.Cells[1].Value
		var b strings.Builder
		b.WriteString(head)
		for _, l := range strings.Split(lines, ";") {
			b.WriteString("      " + strings.TrimSpace(l) + "\n")
		}
		if _, dup := s.texts[name]; dup {
			return fmt.Errorf("index text %q given twice", name)
		}
		s.texts[name] = &aiekParse{src: b.String()}
		s.order = append(s.order, name)
	}
	return nil
}

func (s *aiekState) parseEach() error {
	for _, name := range s.order {
		p := s.texts[name]
		p.index, p.err = acceptance.ParseIndex(strings.NewReader(p.src))
	}
	return nil
}

func (s *aiekState) text(name string) (*aiekParse, error) {
	p, ok := s.texts[name]
	if !ok {
		return nil, fmt.Errorf("no index text %q", name)
	}
	return p, nil
}

func (s *aiekState) entryOf(name string) (acceptance.Entry, error) {
	p, err := s.text(name)
	if err != nil {
		return acceptance.Entry{}, err
	}
	if p.err != nil {
		return acceptance.Entry{}, fmt.Errorf("index text %q failed to parse: %v\n%s", name, p.err, p.src)
	}
	e, ok := p.index.Entry(s.entry)
	if !ok {
		return acceptance.Entry{}, fmt.Errorf("index text %q has no entry %s", name, s.entry)
	}
	return e, nil
}

func (s *aiekState) parsesWithEvidence(name, want string) error {
	e, err := s.entryOf(name)
	if err != nil {
		return err
	}
	if e.Evidence != acceptance.Evidence(want) {
		return fmt.Errorf("%s of %q has evidence %q; want %q", s.entry, name, e.Evidence, want)
	}
	return nil
}

func (s *aiekState) parsesUnstated(name string) error {
	e, err := s.entryOf(name)
	if err != nil {
		return err
	}
	if e.Evidence != acceptance.EvidenceUnstated {
		return fmt.Errorf("%s of %q has evidence %q; want it unstated", s.entry, name, e.Evidence)
	}
	return nil
}

func (s *aiekState) failsNaming(name string, line int, entry string) error {
	p, err := s.text(name)
	if err != nil {
		return err
	}
	if p.err == nil {
		return fmt.Errorf("index text %q parsed; want an error\n%s", name, p.src)
	}
	msg := p.err.Error()
	if !strings.HasPrefix(msg, "line "+strconv.Itoa(line)+": ") {
		return fmt.Errorf("error of %q is %q; want it to name line %d", name, msg, line)
	}
	if !strings.Contains(msg, entry) {
		return fmt.Errorf("error of %q is %q; want it to name %s", name, msg, entry)
	}
	return nil
}

func (s *aiekState) errorMentions(name, want string) error {
	p, err := s.text(name)
	if err != nil {
		return err
	}
	if p.err == nil || !strings.Contains(p.err.Error(), want) {
		return fmt.Errorf("error of %q is %v; want it to mention %q", name, p.err, want)
	}
	return nil
}

func (s *aiekState) givenFixture(rel string) error {
	mod, err := aiekModuleRoot()
	if err != nil {
		return err
	}
	s.path = filepath.Join(mod, "acceptance", filepath.FromSlash(rel))
	s.src, err = os.ReadFile(s.path)
	if err != nil {
		return fmt.Errorf("the committed fixture: %w", err)
	}
	return nil
}

func (s *aiekState) loadFixture() error {
	s.index, s.loadErr = acceptance.ParseIndex(bytes.NewReader(s.src))
	return nil
}

func (s *aiekState) parsesClean() error {
	if s.loadErr != nil {
		return fmt.Errorf("%s: %v", s.path, s.loadErr)
	}
	return nil
}

func (s *aiekState) golden(rel string) (string, error) {
	mod, err := aiekModuleRoot()
	if err != nil {
		return "", err
	}
	want, err := os.ReadFile(filepath.Join(mod, "acceptance", filepath.FromSlash(rel)))
	if err != nil {
		return "", fmt.Errorf("the committed golden: %w", err)
	}
	return strings.ReplaceAll(string(want), "\r\n", "\n"), nil
}

func (s *aiekState) loaded() error {
	if s.loadErr != nil {
		return s.loadErr
	}
	if s.index == nil {
		return fmt.Errorf("no index was loaded")
	}
	return nil
}

func (s *aiekState) listingEquals(rel string) error {
	if err := s.loaded(); err != nil {
		return err
	}
	want, err := s.golden(rel)
	if err != nil {
		return err
	}
	if got := aiekList(s.index); got != want {
		return fmt.Errorf("listing differs from %s:\ngot\n%s\nwant\n%s", rel, got, want)
	}
	return nil
}

func (s *aiekState) builtThrough(want string) error {
	if err := s.loaded(); err != nil {
		return err
	}
	if s.index.BuiltThrough != want {
		return fmt.Errorf("built-through = %s; want %s", s.index.BuiltThrough, want)
	}
	return nil
}

func (s *aiekState) noEvidence() error {
	if err := s.loaded(); err != nil {
		return err
	}
	n := 0
	for _, st := range s.index.Stages {
		for _, e := range st.Scenarios {
			n++
			if e.Evidence != acceptance.EvidenceUnstated {
				return fmt.Errorf("pre-M3 entry %s states evidence %q", e.ID, e.Evidence)
			}
		}
	}
	if n == 0 {
		return fmt.Errorf("the fixture lists no entry")
	}
	return nil
}

func (s *aiekState) givenLiveIndex(rel string) error {
	if rel != acceptance.IndexPath {
		return fmt.Errorf("index path %q; the gate reads %q", rel, acceptance.IndexPath)
	}
	mod, err := aiekModuleRoot()
	if err != nil {
		return err
	}
	s.path = filepath.Join(mod, "..", "..")
	if _, err := os.Stat(filepath.Join(s.path, filepath.FromSlash(rel))); err != nil {
		return fmt.Errorf("the committed index: %w", err)
	}
	return nil
}

func (s *aiekState) readLive() error {
	s.index, s.loadErr = acceptance.ReadIndex(s.path)
	return nil
}

func (s *aiekState) m3Listed(table *godog.Table) error {
	if err := s.loaded(); err != nil {
		return err
	}
	if len(table.Rows) < 2 {
		return fmt.Errorf("the table lists no scenario")
	}
	s.m3 = map[string]aiekM3Row{}
	for _, row := range table.Rows[1:] {
		id := row.Cells[0].Value
		if _, dup := s.m3[id]; dup {
			return fmt.Errorf("the table lists %s twice", id)
		}
		s.m3[id] = aiekM3Row{stage: row.Cells[1].Value, evidence: row.Cells[2].Value, section: row.Cells[3].Value}
	}
	seen := map[string][]string{}
	var problems []string
	for _, st := range s.index.Stages {
		for _, e := range st.Scenarios {
			want, ok := s.m3[e.ID]
			if !ok {
				continue
			}
			seen[e.ID] = append(seen[e.ID], st.ID)
			if st.ID != want.stage {
				problems = append(problems, fmt.Sprintf("%s is under %s; want %s", e.ID, st.ID, want.stage))
			}
			if string(e.Evidence) != want.evidence {
				problems = append(problems, fmt.Sprintf("%s states evidence %q; want %q", e.ID, e.Evidence, want.evidence))
			}
		}
	}
	for id := range s.m3 {
		if len(seen[id]) != 1 {
			problems = append(problems, fmt.Sprintf("%s is listed %d times (%v); want exactly once", id, len(seen[id]), seen[id]))
		}
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return fmt.Errorf("%s:\n%s", acceptance.IndexPath, strings.Join(problems, "\n"))
	}
	return nil
}

func (s *aiekState) sectionCounts(n42 int, sec42 string, n45 int, sec45 string) error {
	count := map[string]int{}
	for _, r := range s.m3 {
		count[r.section]++
	}
	if count[sec42] != n42 || count[sec45] != n45 || len(s.m3) != n42+n45 {
		return fmt.Errorf("the table holds %v (%d rows); want %d of %s and %d of %s", count, len(s.m3), n42, sec42, n45, sec45)
	}
	return nil
}

func (s *aiekState) credentialsMatch(none string) error {
	if err := s.loaded(); err != nil {
		return err
	}
	for _, st := range s.index.Stages {
		for _, e := range st.Scenarios {
			if _, ok := s.m3[e.ID]; !ok {
				continue
			}
			if e.Evidence == acceptance.EvidenceRealModel {
				if e.Credential == acceptance.Credential(none) {
					return fmt.Errorf("%s is real-model with credential %s", e.ID, e.Credential)
				}
			} else if e.Credential != acceptance.Credential(none) {
				return fmt.Errorf("%s is %s with credential %s; want %s", e.ID, e.Evidence, e.Credential, none)
			}
		}
	}
	return nil
}

func (s *aiekState) othersUnchanged(rel string) error {
	if err := s.loaded(); err != nil {
		return err
	}
	want, err := s.golden(rel)
	if err != nil {
		return err
	}
	got := strings.Split(aiekList(s.index), "\n")
	others := 0
	for _, line := range strings.Split(want, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || f[0] == "built-through:" {
			continue
		}
		if _, m3 := s.m3[f[1]]; m3 {
			continue
		}
		others++
		if !slices.Contains(got, line) {
			return fmt.Errorf("%s no longer lists %q (%s)", acceptance.IndexPath, line, rel)
		}
	}
	if others == 0 {
		return fmt.Errorf("%s holds no entry outside the M3 table", rel)
	}
	return nil
}

func InitializeScenario_m3_entry_and_evidence_scaffolding_acceptance_index_evidence_kind_field(ctx *godog.ScenarioContext) {
	s := &aiekState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = aiekState{}
		return c, nil
	})
	ctx.Step(`^these in-memory index texts, each with one entry "([^"]*)" authored "([^"]*)" under "([^"]*)":$`, s.givenTexts)
	ctx.Step(`^acceptance parses each index text$`, s.parseEach)
	ctx.Step(`^index text "([^"]*)" parses with evidence "([^"]*)"$`, s.parsesWithEvidence)
	ctx.Step(`^index text "([^"]*)" parses with an unstated evidence kind$`, s.parsesUnstated)
	ctx.Step(`^index text "([^"]*)" fails with an error naming line (\d+) and entry "([^"]*)"$`, s.failsNaming)
	ctx.Step(`^the error of index text "([^"]*)" mentions "((?:[^"\\]|\\.)*)"$`, func(name, want string) error {
		return s.errorMentions(name, strings.ReplaceAll(want, `\"`, `"`))
	})
	ctx.Step(`^the committed pre-M3 fixture "([^"]*)" of the acceptance package$`, s.givenFixture)
	ctx.Step(`^the parser loads the fixture$`, s.loadFixture)
	ctx.Step(`^the fixture parses without error$`, s.parsesClean)
	ctx.Step(`^its listing equals the committed golden "([^"]*)"$`, s.listingEquals)
	ctx.Step(`^its built-through is "([^"]*)"$`, s.builtThrough)
	ctx.Step(`^no entry of it states an evidence kind$`, s.noEvidence)
	ctx.Step(`^the committed acceptance index "([^"]*)"$`, s.givenLiveIndex)
	ctx.Step(`^the index test loads it through ReadIndex$`, s.readLive)
	ctx.Step(`^these harness:DSH-M3 scenarios each appear exactly once under their stage with their evidence:$`, s.m3Listed)
	ctx.Step(`^the table holds (\d+) scenarios of section "([^"]*)" and (\d+) of section "([^"]*)"$`, s.sectionCounts)
	ctx.Step(`^every real-model entry names a signed-in credential and every other M3 entry credential "([^"]*)"$`, s.credentialsMatch)
	ctx.Step(`^every other entry is listed as in the committed golden "([^"]*)"$`, s.othersUnchanged)
}

func TestE2E_m3_entry_and_evidence_scaffolding_acceptance_index_evidence_kind_field(t *testing.T) {
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_m3_entry_and_evidence_scaffolding_acceptance_index_evidence_kind_field,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"m3_entry_and_evidence_scaffolding_acceptance_index_evidence_kind_field.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog suite failed")
	}
}
