// Package acceptance keeps the authored real-environment scenarios (DH-E-*) and the
// acceptance index test/harness/acceptance-index.yaml in agreement, and decides the
// preflight of the credentialed scenario workflow (DH-ADR-TOOLCHAIN-6, -12; QG-10).
//
// The index is keyed by the stage that executes a scenario. Each entry lists the
// authored scenario IDs with the stage that authors them:
//
//	built-through: DH-S-1
//	stages:
//	  DH-S-17:
//	    - id: DH-E-TOOLCHAIN-1
//	      authored: DH-S-11
//	      credential: claude-session
//	    - id: DH-E-LLM-3
//	      authored: DH-S-9
//	      credential: claude-session
//	      requires: [DH-S-11, DH-S-16]
//	  DH-S-18:
//	    - id: DH-E-TOOLCHAIN-2
//	      authored: DH-S-1
//	      credential: none
//	  DH-S-19:
//	    - id: DH-E-EXAMPLE-1
//	      authored: DH-S-8
//	      credential: claude-session
//	      evidence: real-model
//	  DH-S-22: []
//	stage-status:
//	  DH-S-22: open
//
// The optional stage-status section gives a listed stage's status, open or closed
// (harness:DSH-M4 implementation-plan Stage 1.1); a stage it does not name is
// unstated, as every stage before harness:DSH-M4 is.
//
// built-through is the last stage built at the commit: every indexed scenario
// authored at or before it must have its scenario test. Every entry states the
// signed-in session it needs (credential: none, claude-session or copilot-session;
// M1-G-TOOL-16), which the preflight checks with the client's own sign-in status
// command before any scenario starts (signin.go). An entry may state the kind of
// evidence that passes it (evidence: replay, real-model or no-model; harness:DSH-M3
// tech-spec sec. 4.2): real-model needs a credential other than none, replay and
// no-model need credential none (M3-C-6), and an entry without the line is
// unstated, as every M1 and M2 entry is. CheckM5Index holds the harness:DSH-M5 keys
// (DH-S-49..DH-S-59) to the plan's lists and authoring stages. The file is read by a
// strict line parser that accepts exactly this shape (comments and blank lines
// aside), so the gate needs no YAML dependency.
package acceptance

import (
	"bufio"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// IndexPath is the acceptance index, relative to the repository root.
const IndexPath = "test/harness/acceptance-index.yaml"

var (
	stagePattern    = regexp.MustCompile(`^DH-S-([1-9][0-9]*)$`)
	scenarioPattern = regexp.MustCompile(`^DH-E-[A-Z][A-Z0-9]*-[1-9][0-9]*$`)
)

// Entry is one indexed scenario: its ID, the stage that authors its test, the
// signed-in session it needs, the kind of evidence that passes it (unstated for
// the entries indexed before harness:DSH-M3), and the stages that must be built
// before it runs (none for most entries).
type Entry struct {
	ID         string
	Authored   string
	Credential Credential
	Evidence   Evidence
	Requires   []string
}

// Evidence is the kind of evidence that passes an indexed scenario (harness:DSH-M3
// tech-spec sec. 4.2, "three kinds of evidence, never interchangeable").
type Evidence string

const (
	// EvidenceUnstated is an entry without an evidence line (every M1 and M2 entry).
	EvidenceUnstated Evidence = ""
	// EvidenceReplay is passed on a replay recording: the scenario's Given names
	// the replay provider or no model.
	EvidenceReplay Evidence = "replay"
	// EvidenceRealModel is passed only by a signed-in run; a replay run of it never
	// counts (M3-C-6, M3-DEC-5).
	EvidenceRealModel Evidence = "real-model"
	// EvidenceNoModel needs neither a model nor a recording.
	EvidenceNoModel Evidence = "no-model"
)

// Evidences are the accepted values of an index entry's evidence field.
var Evidences = []Evidence{EvidenceReplay, EvidenceRealModel, EvidenceNoModel}

// ParseEvidence returns the evidence kind value names.
func ParseEvidence(value string) (Evidence, error) {
	e := Evidence(value)
	if !slices.Contains(Evidences, e) {
		names := make([]string, len(Evidences))
		for i, k := range Evidences {
			names[i] = string(k)
		}
		return "", fmt.Errorf("evidence %q is not one of %s", value, strings.Join(names, ", "))
	}
	return e, nil
}

// checkEvidence holds an entry's evidence kind to its credential: a real-model
// scenario needs a signed-in session, a replay or no-model one needs none
// (M3-C-6, M3-DEC-5).
func checkEvidence(e *Entry) error {
	switch e.Evidence {
	case EvidenceRealModel:
		if e.Credential == CredentialNone {
			return fmt.Errorf("%s: evidence real-model needs a signed-in credential, not none (M3-C-6)", e.ID)
		}
	case EvidenceReplay, EvidenceNoModel:
		if e.Credential != CredentialNone {
			return fmt.Errorf("%s: evidence %s needs credential none, not %s (M3-C-6)", e.ID, e.Evidence, e.Credential)
		}
	}
	return nil
}

// Stage is one executing stage of the index, the scenarios it runs and, when the
// index's stage-status section names it, its status.
type Stage struct {
	ID        string
	Status    StageStatus
	Scenarios []Entry
}

// StageStatus is a stage's line in the stage-status section (harness:DSH-M4
// implementation-plan Stage 1.1): open until its record closes. A stage the section
// does not name is unstated, as every stage before harness:DSH-M4 is.
type StageStatus string

const (
	StageStatusUnstated StageStatus = ""
	StageStatusOpen     StageStatus = "open"
	StageStatusClosed   StageStatus = "closed"
)

// Index is the parsed acceptance index, stages in file order.
type Index struct {
	BuiltThrough string
	Stages       []Stage
}

// Stage returns the entry of the executing stage id.
func (x *Index) Stage(id string) (Stage, bool) {
	for _, s := range x.Stages {
		if s.ID == id {
			return s, true
		}
	}
	return Stage{}, false
}

// Entry returns the index entry of scenario id, in whichever stage lists it.
func (x *Index) Entry(id string) (Entry, bool) {
	for _, s := range x.Stages {
		for _, e := range s.Scenarios {
			if e.ID == id {
				return e, true
			}
		}
	}
	return Entry{}, false
}

// Required returns the scenario IDs the acceptance of stage runs, the value the
// scenario workflow sets DSH_REQUIRE_SCENARIOS to. An empty stage requires none; a
// stage the index does not list is an error, never an empty list.
func (x *Index) Required(stage string) ([]string, error) {
	if stage == "" {
		return nil, nil
	}
	s, ok := x.Stage(stage)
	if !ok {
		return nil, fmt.Errorf("stage %s has no entry in %s", stage, IndexPath)
	}
	ids := make([]string, 0, len(s.Scenarios))
	for _, e := range s.Scenarios {
		ids = append(ids, e.ID)
	}
	return ids, nil
}

// StageNumber returns n of "DH-S-n".
func StageNumber(stage string) (int, bool) {
	m := stagePattern.FindStringSubmatch(stage)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	return n, err == nil
}

// ReadIndex reads the acceptance index of the repository at root.
func ReadIndex(root string) (*Index, error) {
	f, err := os.Open(filepath.Join(root, filepath.FromSlash(IndexPath)))
	if err != nil {
		return nil, fmt.Errorf("%s not found under %s: the acceptance index cannot be checked: %w", IndexPath, root, err)
	}
	defer f.Close()
	x, err := ParseIndex(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", IndexPath, err)
	}
	return x, nil
}

// ParseIndex parses an acceptance index; see the package documentation for the one
// accepted shape. Every error names its line.
func ParseIndex(r io.Reader) (*Index, error) {
	x := &Index{}
	var (
		inStages   bool
		inStatus   bool
		stagesSeen bool
		statusSeen bool
		status     = map[string]StageStatus{}
		statusAt   = map[string]int{}
		stage      *Stage
		entry      *Entry
		evLine     int
		seen       = map[string]bool{}
		lineNo     int
	)
	closeEntry := func() error {
		if entry != nil && entry.Authored == "" {
			return fmt.Errorf("line %d: %s has no authored stage", lineNo, entry.ID)
		}
		if entry != nil && entry.Credential == "" {
			return fmt.Errorf("line %d: %s has no credential (%s)", lineNo, entry.ID, credentialList())
		}
		if entry != nil {
			if err := checkEvidence(entry); err != nil {
				return fmt.Errorf("line %d: %w", evLine, err)
			}
		}
		entry = nil
		return nil
	}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		lineNo++
		line := strings.TrimRight(sc.Text(), " \t\r")
		if i := strings.Index(line, " #"); i >= 0 {
			line = strings.TrimRight(line[:i], " \t")
		}
		trimmed := strings.TrimLeft(line, " ")
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.Contains(line, "\t") {
			return nil, fmt.Errorf("line %d: tab in indentation", lineNo)
		}
		indent := len(line) - len(trimmed)
		key, value, hasColon := strings.Cut(trimmed, ":")
		value = strings.TrimSpace(value)
		switch {
		case indent == 0 && key == "built-through" && hasColon:
			if x.BuiltThrough != "" {
				return nil, fmt.Errorf("line %d: built-through given twice", lineNo)
			}
			if _, ok := StageNumber(value); !ok {
				return nil, fmt.Errorf("line %d: built-through %q is not a stage ID (DH-S-n)", lineNo, value)
			}
			x.BuiltThrough = value
		case indent == 0 && key == "stages" && hasColon && value == "":
			if stagesSeen {
				return nil, fmt.Errorf("line %d: stages given twice", lineNo)
			}
			if err := closeEntry(); err != nil {
				return nil, err
			}
			inStages, inStatus, stage, stagesSeen = true, false, nil, true
		case indent == 0 && key == "stage-status" && hasColon && value == "":
			if statusSeen {
				return nil, fmt.Errorf("line %d: stage-status given twice", lineNo)
			}
			if err := closeEntry(); err != nil {
				return nil, err
			}
			inStatus, inStages, stage, statusSeen = true, false, nil, true
		case indent == 2 && inStatus && hasColon:
			if _, ok := StageNumber(key); !ok {
				return nil, fmt.Errorf("line %d: %q is not a stage ID (DH-S-n)", lineNo, key)
			}
			if _, dup := status[key]; dup {
				return nil, fmt.Errorf("line %d: stage-status gives %s twice", lineNo, key)
			}
			if s := StageStatus(value); s != StageStatusOpen && s != StageStatusClosed {
				return nil, fmt.Errorf("line %d: %s: status %q is neither open nor closed", lineNo, key, value)
			}
			status[key], statusAt[key] = StageStatus(value), lineNo
		case indent == 2 && inStages && hasColon && (value == "" || value == "[]"):
			if err := closeEntry(); err != nil {
				return nil, err
			}
			if _, ok := StageNumber(key); !ok {
				return nil, fmt.Errorf("line %d: %q is not a stage ID (DH-S-n)", lineNo, key)
			}
			if seen[key] {
				return nil, fmt.Errorf("line %d: stage %s listed twice", lineNo, key)
			}
			seen[key] = true
			x.Stages = append(x.Stages, Stage{ID: key})
			stage = &x.Stages[len(x.Stages)-1]
			if value == "[]" {
				stage = nil
			}
		case indent == 4 && stage != nil && strings.HasPrefix(trimmed, "- "):
			if err := closeEntry(); err != nil {
				return nil, err
			}
			k, v, ok := strings.Cut(strings.TrimPrefix(trimmed, "- "), ":")
			v = strings.TrimSpace(v)
			if !ok || k != "id" || !scenarioPattern.MatchString(v) {
				return nil, fmt.Errorf("line %d: want \"- id: DH-E-<AREA>-<n>\", got %q", lineNo, trimmed)
			}
			stage.Scenarios = append(stage.Scenarios, Entry{ID: v})
			entry = &stage.Scenarios[len(stage.Scenarios)-1]
		case indent == 6 && entry != nil && key == "authored" && hasColon:
			if entry.Authored != "" {
				return nil, fmt.Errorf("line %d: %s has two authored stages", lineNo, entry.ID)
			}
			if _, ok := StageNumber(value); !ok {
				return nil, fmt.Errorf("line %d: authored %q is not a stage ID (DH-S-n)", lineNo, value)
			}
			entry.Authored = value
		case indent == 6 && entry != nil && key == "credential" && hasColon:
			if entry.Credential != "" {
				return nil, fmt.Errorf("line %d: %s has two credentials", lineNo, entry.ID)
			}
			c, err := ParseCredential(value)
			if err != nil {
				return nil, fmt.Errorf("line %d: %s: %w", lineNo, entry.ID, err)
			}
			entry.Credential = c
		case indent == 6 && entry != nil && key == "evidence" && hasColon:
			if entry.Evidence != EvidenceUnstated {
				return nil, fmt.Errorf("line %d: %s has two evidence kinds", lineNo, entry.ID)
			}
			e, err := ParseEvidence(value)
			if err != nil {
				return nil, fmt.Errorf("line %d: %s: %w", lineNo, entry.ID, err)
			}
			entry.Evidence, evLine = e, lineNo
		case indent == 6 && entry != nil && key == "requires" && hasColon:
			if entry.Requires != nil {
				return nil, fmt.Errorf("line %d: %s has two requires lists", lineNo, entry.ID)
			}
			req, err := parseRequires(stage.ID, value)
			if err != nil {
				return nil, fmt.Errorf("line %d: %s: %w", lineNo, entry.ID, err)
			}
			entry.Requires = req
		default:
			return nil, fmt.Errorf("line %d: unexpected %q", lineNo, trimmed)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if err := closeEntry(); err != nil {
		return nil, err
	}
	if x.BuiltThrough == "" {
		return nil, fmt.Errorf("no built-through stage")
	}
	if !stagesSeen {
		return nil, fmt.Errorf("no stages")
	}
	for _, id := range slices.Sorted(maps.Keys(status)) {
		i := slices.IndexFunc(x.Stages, func(s Stage) bool { return s.ID == id })
		if i < 0 {
			return nil, fmt.Errorf("line %d: stage-status gives %s, which stages does not list", statusAt[id], id)
		}
		x.Stages[i].Status = status[id]
	}
	return x, nil
}

// parseRequires parses a requires value, a non-empty flow list of distinct stage
// IDs none of which comes after the executing stage.
func parseRequires(executing, value string) ([]string, error) {
	inner, open := strings.CutPrefix(value, "[")
	inner, closed := strings.CutSuffix(inner, "]")
	if !open || !closed || strings.TrimSpace(inner) == "" {
		return nil, fmt.Errorf("requires %q is not a non-empty list [DH-S-n, ...]", value)
	}
	last, _ := StageNumber(executing)
	var out []string
	for _, item := range strings.Split(inner, ",") {
		item = strings.TrimSpace(item)
		n, ok := StageNumber(item)
		if !ok {
			return nil, fmt.Errorf("requires %q is not a stage ID (DH-S-n)", item)
		}
		if n > last {
			return nil, fmt.Errorf("requires %s, after its executing stage %s", item, executing)
		}
		if slices.Contains(out, item) {
			return nil, fmt.Errorf("requires %s twice", item)
		}
		out = append(out, item)
	}
	return out, nil
}
