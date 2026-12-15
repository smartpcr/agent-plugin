//go:build e2e

package e2e

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// otgVerboseOut is go test -v output: fifty passing tests that log a
// _test.go line each, one failing test, then packages that pass after it.
func otgVerboseOut() string {
	var b strings.Builder
	for i := range 50 {
		fmt.Fprintf(&b, "=== RUN   TestA%d\n    a_test.go:%d: progress %d\n--- PASS: TestA%d (0.00s)\n", i, i+1, i, i)
	}
	b.WriteString("PASS\nok  \texample.com/a\t0.10s\n")
	b.WriteString("=== RUN   TestB\n    b_test.go:9: boom\n--- FAIL: TestB (0.00s)\nFAIL\nFAIL\texample.com/b\t0.20s\n")
	for i := range 30 {
		fmt.Fprintf(&b, "=== RUN   TestC%d\n    c_test.go:%d: fine\n--- PASS: TestC%d (0.00s)\n", i, i+1, i)
	}
	b.WriteString("PASS\nok  \texample.com/c\t0.30s\n")
	return b.String()
}

func TestOtgFailLinesIgnoresPassingTestsLogsAroundTheFailure(t *testing.T) {
	got := otgFailLines(otgVerboseOut())
	want := "failure lines:\n    b_test.go:9: boom\n--- FAIL: TestB (0.00s)\nFAIL\texample.com/b\t0.20s\ntail:\n"
	if got != want {
		t.Errorf("otgFailLines = %q, want %q", got, want)
	}
}

// Two packages each have a TestFoo; only the second package's fails. The
// passing TestFoo's logging, before or after the failure, is no failure
// line and does not use up the failing TestFoo's allowance.
func TestOtgFailLinesKeepsASameNamedTestApartPerPackage(t *testing.T) {
	var pass strings.Builder
	pass.WriteString("=== RUN   TestFoo\n")
	for i := range otgPerOwner + 2 {
		fmt.Fprintf(&pass, "    a_test.go:%d: noise %d\n", i+1, i)
	}
	pass.WriteString("--- PASS: TestFoo (0.00s)\nPASS\nok  \texample.com/a\t0.10s\n")
	fail := "=== RUN   TestFoo\n    b_test.go:9: want 1, got 2\n--- FAIL: TestFoo (0.00s)\nFAIL\nFAIL\texample.com/b\t0.20s\n"
	want := "failure lines:\n    b_test.go:9: want 1, got 2\n--- FAIL: TestFoo (0.00s)\nFAIL\texample.com/b\t0.20s\ntail:\n"
	for name, out := range map[string]string{"passing package first": pass.String() + fail, "passing package after": fail + pass.String()} {
		if got := otgFailLines(out); got != want {
			t.Errorf("%s: otgFailLines = %q, want %q", name, got, want)
		}
	}
}

func TestOtgFailLinesReadsCRLFOutputAsLF(t *testing.T) {
	lf := otgVerboseOut()
	if got, want := otgFailLines(strings.ReplaceAll(lf, "\n", "\r\n")), otgFailLines(lf); got != want {
		t.Errorf("otgFailLines of CRLF output = %q, want %q", got, want)
	}
}

func TestOtgFailLinesNamesAPanicAndItsTestFrame(t *testing.T) {
	out := "=== RUN   TestP\n--- FAIL: TestP (0.00s)\n" +
		"panic: boom [recovered]\n\tpanic: boom\n\n" +
		"goroutine 7 [running]:\ntesting.tRunner.func1.2({0x1, 0x2})\n\t/go/src/testing/testing.go:1631 +0x1c\n" +
		"example.com/p.TestP(0xc000)\n\t/w/p/p_test.go:12 +0x25\n" +
		"FAIL\texample.com/p\t0.01s\nok  \texample.com/q\t0.02s\n"
	got := otgFailLines(out)
	for _, w := range []string{"--- FAIL: TestP", "panic: boom [recovered]", "\tpanic: boom", "/w/p/p_test.go:12", "FAIL\texample.com/p"} {
		if !strings.Contains(got, w) {
			t.Errorf("otgFailLines lacks %q:\n%s", w, got)
		}
	}
	for _, no := range []string{"testing.go:1631", "goroutine 7", "example.com/q"} {
		if strings.Contains(got, no) {
			t.Errorf("otgFailLines holds %q:\n%s", no, got)
		}
	}
}

func TestOtgFailLinesNamesABuildError(t *testing.T) {
	out := "# example.com/b\nb/b.go:3:2: undefined: x\nFAIL\texample.com/b [build failed]\nok  \texample.com/c\t0.1s\n"
	want := "failure lines:\nb/b.go:3:2: undefined: x\nFAIL\texample.com/b [build failed]\ntail:\n"
	if got := otgFailLines(out); got != want {
		t.Errorf("otgFailLines = %q, want %q", got, want)
	}
}

// Without -v a failed test's lines follow its --- FAIL; a long dump under one
// test is cut at otgPerOwner, and every --- FAIL header outlives the cut.
func TestOtgFailLinesKeepsEveryFailHeaderOverLongDumps(t *testing.T) {
	var b strings.Builder
	for i := range 12 {
		fmt.Fprintf(&b, "--- FAIL: TestD%d (0.00s)\n    d_test.go:%d: exit 1\n", i, i+1)
		for j := range 10 {
			fmt.Fprintf(&b, "        dump %d.%d\n", i, j)
		}
	}
	b.WriteString("FAIL\nFAIL\texample.com/d\t0.5s\n")
	got := otgFailLines(b.String())
	for i := range 12 {
		if !strings.Contains(got, fmt.Sprintf("--- FAIL: TestD%d ", i)) {
			t.Errorf("otgFailLines lacks TestD%d's --- FAIL line:\n%s", i, got)
		}
	}
	if !strings.Contains(got, "    d_test.go:1: exit 1") || strings.Contains(got, "dump 0.5") {
		t.Errorf("otgFailLines does not keep TestD0's first %d lines only:\n%s", otgPerOwner, got)
	}
	if !strings.Contains(got, "more failure lines)") {
		t.Errorf("otgFailLines does not say it cut lines:\n%s", got)
	}
	if n := strings.Count(got, "\n") - 2; n > otgFailMax+1 {
		t.Errorf("otgFailLines has %d lines, want at most %d", n, otgFailMax+1)
	}
}

func TestOtgCheckNamesTheFailureOnAnExitError(t *testing.T) {
	err := otgCheck("go test ./...", otgVerboseOut(), errors.New("exit status 1"))
	otgWantTraced(t, err, "go test ./...: exit status 1")
}

func TestOtgCheckNamesTheFailureOnAPrintedFAIL(t *testing.T) {
	err := otgCheck("go test ./...", strings.ReplaceAll(otgVerboseOut(), "\n", "\r\n"), nil)
	otgWantTraced(t, err, `go test ./... printed "--- FAIL: TestB (0.00s)"`)
}

func TestOtgCheckPassesCleanOutput(t *testing.T) {
	if err := otgCheck("go test ./...", "ok  \texample.com/a\t0.1s\r\n", nil); err != nil {
		t.Errorf("otgCheck = %v, want nil", err)
	}
}

// otgWantTraced checks that the trace prints err whole: its first line, the
// failure and the output tail's last line, with no line cut.
func otgWantTraced(t *testing.T, err error, first string) {
	t.Helper()
	if err == nil {
		t.Fatal("otgCheck = nil, want an error")
	}
	head, rest := otgTraceLines(err)
	all := strings.Join(rest, "\n")
	if head != first {
		t.Errorf("first line = %q, want %q", head, first)
	}
	for _, w := range []string{"    b_test.go:9: boom", "--- FAIL: TestB (0.00s)", "ok  \texample.com/c\t0.30s"} {
		if !strings.Contains(all, w) {
			t.Errorf("the trace lacks %q:\n%s", w, all)
		}
	}
	if strings.Contains(all, "a_test.go") || strings.Contains(all, "more lines)") || strings.Contains(all, "\r") {
		t.Errorf("the trace holds a passing test's line, a cut or a CR:\n%s", all)
	}
}

func TestOtgTraceLinesCutsALongErrorAndSaysSo(t *testing.T) {
	ls := []string{"head"}
	for i := range otgTraceMax + 10 {
		ls = append(ls, fmt.Sprintf("l%d", i))
	}
	head, rest := otgTraceLines(errors.New(strings.Join(ls, "\n")))
	if head != "head" || len(rest) != otgTraceMax || rest[len(rest)-1] != "(11 more lines)" {
		t.Errorf("otgTraceLines = %q, %d lines ending %q; want head, %d lines ending \"(11 more lines)\"", head, len(rest), rest[len(rest)-1], otgTraceMax)
	}
}

// The longest error otgCheck builds fits the trace whole.
func TestOtgTraceLinesPrintsOtgChecksLongestErrorWhole(t *testing.T) {
	var b strings.Builder
	for i := range 60 {
		fmt.Fprintf(&b, "--- FAIL: TestE%d (0.00s)\n", i)
	}
	for i := range 40 {
		fmt.Fprintf(&b, "ok  \texample.com/e%d\t0.1s\n", i)
	}
	_, rest := otgTraceLines(otgCheck("go test", b.String(), errors.New("exit status 1")))
	if strings.Contains(strings.Join(rest, "\n"), "more lines)") || rest[len(rest)-1] != "ok  \texample.com/e39\t0.1s" {
		t.Errorf("the trace cut otgCheck's error; it ends %q", rest[len(rest)-1])
	}
}

// otgLoaderSrc is loader_test.go's readFile with the stage's retry.
const otgLoaderSrc = "package loader\n\nfunc readFile(t *testing.T, path string) string {\n\tt.Helper()\n\tdata, err := os.ReadFile(path)\n\tfor i := 0; i < 100 && runtime.GOOS == \"windows\" && errors.Is(err, syscall.Errno(32)); i++ {\n\t\ttime.Sleep(10 * time.Millisecond)\n\t\tdata, err = os.ReadFile(path)\n\t}\n\tNoError(t, err)\n\treturn string(data)\n}\n"

// otgLoaderDiff is the stage's -U0 hunk that adds readFile's retry.
const otgLoaderDiff = "--- a/src/go/loader/loader_test.go\n+++ b/src/go/loader/loader_test.go\n@@ -93,0 +101,5 @@ func readFile(t *testing.T, path string) string {\n+\tfor i := 0; i < 100 && runtime.GOOS == \"windows\" && errors.Is(err, syscall.Errno(32)); i++ {\n+\t\ttime.Sleep(10 * time.Millisecond)\n+\t\tdata, err = os.ReadFile(path)\n+\t}\n"

func TestOtgLoaderDiffCheckPassesTheRetryHunk(t *testing.T) {
	if err := otgLoaderDiffCheck(otgLoaderDiff, otgLoaderSrc); err != nil {
		t.Errorf("otgLoaderDiffCheck = %v, want nil", err)
	}
}

// loader_test.go asserts through the testkit helpers, not t.Error*; a diff
// that removes or weakens one of them changes an assertion line.
func TestOtgLoaderDiffCheckRejectsAChangedTestkitAssertion(t *testing.T) {
	for _, l := range []string{
		"-\tNoError(t, err)",
		"-\tEqual(t, \"+file\", h.echo.String())",
		"+\tTrue(t, true, \"weakened\")",
		"-\tWithin(t, \"save\", file.Save)",
		"-\tEventually(t, func() bool { return ok }, \"never\")",
		"-\tfiber := MustWait(t, Must(h.root.Use(c, o)))",
		"-\ttestkit.NoError(t, err)",
		"-\tt.Fatalf(\"boom\")",
	} {
		err := otgLoaderDiffCheck(otgLoaderDiff+"@@ -110 +0,0 @@\n"+l+"\n", otgLoaderSrc)
		if err == nil || !strings.Contains(err.Error(), "changes the assertion line") {
			t.Errorf("%q: otgLoaderDiffCheck = %v, want an assertion-line error", l, err)
		}
	}
}
