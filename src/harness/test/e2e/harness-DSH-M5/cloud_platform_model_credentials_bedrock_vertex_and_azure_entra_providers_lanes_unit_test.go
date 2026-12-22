//go:build e2e

package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
)

const m5bvUT = "**Changed coverage output (P-163): cb92bc5 windows run launch 1**"

func m5bvUTHeader(text string) string {
	sum := sha256.Sum256([]byte(text))
	return fmt.Sprintf("- exit: 0\n- sha256sum: `%s`\n- characters: %d\n", hex.EncodeToString(sum[:]), len(text))
}

func m5bvUTCheck(cs ...m5bvComment) (*m5bvOutBlock, []string) {
	b := m5bvOutBlocks(cs)[m5bvUT]
	c := &m5bvChk{}
	b.check(c)
	return b, c.bad
}

func TestM5bvOutBlockPart2PostedFirstStillRebuildsInPartOrder(t *testing.T) {
	p1 := m5bvComment{ID: 2, Body: m5bvUT + ", part 1 of 2\n" + m5bvUTHeader("a\nb\n") + "```text\na\n```"}
	p2 := m5bvComment{ID: 1, Body: m5bvUT + ", part 2 of 2\n```text\nb\n```"}
	b, bad := m5bvUTCheck(p2, p1)
	if b.text != "a\nb\n" || len(bad) != 0 || b.parts[0].ID != 2 {
		t.Fatalf("text %q, first part %d, failures %q", b.text, b.parts[0].ID, bad)
	}
}

func TestM5bvOutBlockMissingPartFails(t *testing.T) {
	p1 := m5bvComment{ID: 1, Body: m5bvUT + ", part 1 of 2\n" + m5bvUTHeader("a\n") + "```text\na\n```"}
	if _, bad := m5bvUTCheck(p1); len(bad) == 0 {
		t.Fatal("part 1 of 2 alone passed")
	}
}

func TestM5bvOutBlockWithoutHashHeadersFails(t *testing.T) {
	p := m5bvComment{ID: 1, Body: m5bvUT + "\n- exit: 0\n```text\na\n```"}
	if _, bad := m5bvUTCheck(p); len(bad) == 0 {
		t.Fatal("a block naming no sha256sum or character count passed")
	}
}

func TestM5bvOutBlockEmptyFenceIsEmptyText(t *testing.T) {
	p := m5bvComment{ID: 1, Body: m5bvUT + "\n" + m5bvUTHeader("") + "```text\n```"}
	if b, bad := m5bvUTCheck(p); b.text != "" || len(bad) != 0 {
		t.Fatalf("text %q, failures %q", b.text, bad)
	}
}

const (
	m5bvUTBuild = "      - `build-24-1.log` (120 lines, SHA-256 `" + "904BB3423DB0DE26A02F8B49E87FFEA276B8A0ED6D3DDA3C45A8AC4DE038BAC4" + "`): `harness-gate: PASSED all 3 gates`; Forge reports the build gate passed."
	m5bvUTSHA   = "520F8C86DF2B87C31AF4D1F87317D4F1BEF16403EE08B0DA281D8A0071B96C3F"
)

func m5bvUTRun(name, under string) string {
	return "      - `" + name + "` (379 lines, SHA-256 `" + m5bvUTSHA + "`).\n        - 378 result lines. Last line: `ok  x`.\n" + under
}

func m5bvUTRuns(isE bool, body ...string) []string {
	entry := "  - G2 = `fabbbe88`: candidate.\n" + strings.Join(body, "") + m5bvUTBuild
	c := &m5bvChk{}
	m5bvRunsOf(c, "G2", strings.Split(entry, "\n"), 0, isE)
	return c.bad
}

const (
	m5bvUTGreen = "        - green under P-125 (1) (P-129 (A2))\n"
	m5bvUTInfo  = "      - information only: `test-24-1.log` (P-129 (A2b))\n"
	m5bvUTAtt   = "        - no panic, build or setup failure, or kill message (P-129 (A2))\n"
)

// m5bvUTRed is a red run's complete P-142 (3a) record: TestX of package pkg
// failed, and the other run's line of pkg is other.
func m5bvUTRed(pkg, other string) string {
	return "        - go list prints 412 packages.\n        - package multiset equal to go list (P-142 (3a))\n" +
		"        - `--- FAIL: TestX (1.00s)`\n          - `    x_test.go:12: boom`\n          - `FAIL\tgithub.com/o/r/" + pkg + "\t1.20s`\n" +
		"        - other run: `" + other + "\tgithub.com/o/r/" + pkg + "\t1.00s`\n" + m5bvUTAtt
}

// m5bvUTRedPair: the first run fails package a, the retry fails package b.
func m5bvUTRedPair(isE bool, edit func(first string) string) []string {
	return m5bvUTRuns(isE, m5bvUTRun("test-24-1.log", edit(m5bvUTRed("a", "ok  "))), m5bvUTRun("test-retry-24-2.log", m5bvUTRed("b", "ok  ")))
}

func m5bvUTKeep(s string) string { return s }

func TestM5bvRunsOfOneGreenFirstRunPasses(t *testing.T) {
	if bad := m5bvUTRuns(true, "      - No retry log exists.\n", m5bvUTRun("test-24-1.log", m5bvUTGreen)); len(bad) != 0 {
		t.Fatal(bad)
	}
}

func TestM5bvRunsOfOneGreenRetryWithItsInformationOnlyLinePasses(t *testing.T) {
	if bad := m5bvUTRuns(true, m5bvUTRun("test-retry-24-2.log", m5bvUTGreen), m5bvUTInfo); len(bad) != 0 {
		t.Fatal(bad)
	}
}

func TestM5bvRunsOfInformationOnlyLineOnAFirstRunFails(t *testing.T) {
	if len(m5bvUTRuns(true, "      - No retry log exists.\n", m5bvUTRun("test-24-3.log", m5bvUTGreen), m5bvUTInfo)) == 0 {
		t.Fatal("an information-only line beside a first run passed")
	}
}

func TestM5bvRunsOfLineUnderInformationOnlyFails(t *testing.T) {
	if len(m5bvUTRuns(true, m5bvUTRun("test-retry-24-2.log", m5bvUTGreen), m5bvUTInfo, "        - it failed TestX\n")) == 0 {
		t.Fatal("a line under the information-only line passed")
	}
}

func TestM5bvRunsOfGreenRetryCountedWithItsRedRunAsTwoRunsFails(t *testing.T) {
	if len(m5bvUTRuns(true, m5bvUTRun("test-24-1.log", ""), m5bvUTRun("test-retry-24-2.log", m5bvUTGreen))) == 0 {
		t.Fatal("a red run and its green retry passed as two runs")
	}
}

func TestM5bvRunsOfGreenEntryNamingAnotherRawLogFails(t *testing.T) {
	if len(m5bvUTRuns(true, "      - No retry log exists; see also `test-23-9.log`.\n", m5bvUTRun("test-24-1.log", m5bvUTGreen))) == 0 {
		t.Fatal("a green entry naming a second raw log passed")
	}
}

func TestM5bvRunsOfRedEntryWithCompletePerRunEvidencePasses(t *testing.T) {
	if bad := m5bvUTRedPair(true, m5bvUTKeep); len(bad) != 0 {
		t.Fatal(bad)
	}
}

func TestM5bvRunsOfRedEntryFailingOnePackageInBothRunsPasses(t *testing.T) {
	r := m5bvUTRed("a", "FAIL")
	if bad := m5bvUTRuns(true, m5bvUTRun("test-24-1.log", r), m5bvUTRun("test-retry-24-2.log", r)); len(bad) != 0 {
		t.Fatal(bad)
	}
}

func TestM5bvRunsOfRedRunQuotingOnlyAFailHeadingFails(t *testing.T) {
	heading := "        - go list prints 412 packages.\n        - package multiset equal to go list (P-142 (3a))\n        - `--- FAIL: TestX (1.00s)`\n"
	if len(m5bvUTRedPair(true, func(string) string { return heading })) == 0 {
		t.Fatal("a red run quoting only its --- FAIL: heading passed")
	}
}

func TestM5bvRunsOfRedRunWithoutAttestationOrOffendingLineFails(t *testing.T) {
	if len(m5bvUTRedPair(true, func(s string) string { return strings.Replace(s, m5bvUTAtt, "", 1) })) == 0 {
		t.Fatal("a red run with neither P-129 (A2)'s attestation nor its first offending line passed")
	}
}

func TestM5bvRunsOfRedRunWithoutErrorLineFails(t *testing.T) {
	if len(m5bvUTRedPair(true, func(s string) string { return strings.Replace(s, "          - `    x_test.go:12: boom`\n", "", 1) })) == 0 {
		t.Fatal("a --- FAIL: line with no error line under it passed")
	}
}

func TestM5bvRunsOfRedRunWithoutPackageFailLineFails(t *testing.T) {
	if len(m5bvUTRedPair(true, func(s string) string {
		return strings.Replace(s, "          - `FAIL\tgithub.com/o/r/a\t1.20s`\n", "", 1)
	})) == 0 {
		t.Fatal("a --- FAIL: line with no package FAIL line under it passed")
	}
}

func TestM5bvRunsOfRedRunWithoutOtherRunLineFails(t *testing.T) {
	if len(m5bvUTRedPair(true, func(s string) string {
		return strings.Replace(s, "        - other run: `ok  \tgithub.com/o/r/a\t1.00s`\n", "", 1)
	})) == 0 {
		t.Fatal("a failing package with no quoted other-run line passed")
	}
}

func TestM5bvRunsOfOtherRunOkForAPackageTheRetryFailedFails(t *testing.T) {
	r := m5bvUTRed("a", "ok  ")
	if len(m5bvUTRuns(true, m5bvUTRun("test-24-1.log", r), m5bvUTRun("test-retry-24-2.log", r))) == 0 {
		t.Fatal("an other-run ok line for a package the other run failed passed")
	}
}

func TestM5bvRunsOfRedRunWithFirstOffendingLineInsteadOfAttestationPasses(t *testing.T) {
	bad := m5bvUTRedPair(true, func(s string) string {
		return strings.Replace(s, m5bvUTAtt, "        - first offending line: `panic: boom`\n", 1)
	})
	if len(bad) != 0 {
		t.Fatal(bad)
	}
}

func TestM5bvRunsOfRedRunWithoutGoListCountFails(t *testing.T) {
	if len(m5bvUTRedPair(false, func(s string) string { return strings.Replace(s, "        - go list prints 412 packages.\n", "", 1) })) == 0 {
		t.Fatal("a red run with no go list count passed")
	}
}

func TestM5bvRunsOfRedEWithMissingPackageFails(t *testing.T) {
	missing := func(s string) string {
		return strings.Replace(s, "package multiset equal to go list (P-142 (3a))", "missing package internal/x", 1)
	}
	if len(m5bvUTRedPair(true, missing)) == 0 {
		t.Fatal("a red E with a missing package passed")
	}
	if bad := m5bvUTRedPair(false, missing); len(bad) != 0 {
		t.Fatalf("a red non-E candidate listing its missing package: %q", bad)
	}
}
