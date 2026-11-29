package local

import (
	"context"
	"errors"
	"os"
	"runtime"
	"syscall"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
)

// The swap classifier's rules run here on every OS through the classifyWith
// seam: the error, the attempt record and the re-resolution are injected
// (filesystem.md "Windows swap mapping"; architecture.md sec. 3.2.9).

const (
	errSharing = syscall.Errno(32)
	errPending = syscall.Errno(303)
)

func idOf(parent, target byte) ident {
	return ident{
		parent:       objectID{volume: 7, file: [16]byte{parent}},
		target:       objectID{volume: 7, file: [16]byte{target}},
		parentExists: true,
		exists:       true,
	}
}

func recWith(sides ...side) *attemptRec {
	r := &attemptRec{}
	for i, s := range sides {
		s.recorded = true
		r.sides[i] = s
	}
	r.n = len(sides)
	return r
}

func targetSide(id ident) side {
	return side{role: "target", path: "/w/sub/f", dir: "/w", name: "sub/f", id: id}
}

// answers is a reresolve that returns, per role, a fixed identity or error.
type answer struct {
	id  ident
	err error
}

func answers(t *testing.T, by map[string]answer) func(side) (ident, error) {
	return func(s side) (ident, error) {
		a, ok := by[s.role]
		if !ok {
			t.Fatalf("re-resolved side %q, which has no answer", s.role)
		}
		return a.id, a.err
	}
}

// wantSame fails unless got is exactly mapErr's result for err.
func wantSame(t *testing.T, what string, got, err error) {
	t.Helper()
	want := mapErr(err, "/w/sub/f")
	if herr.Kind(got) != herr.Kind(want) || got.Error() != want.Error() {
		t.Fatalf("%s: %v (code %q), want mapErr's %v (code %q)", what, got, herr.Kind(got), want, herr.Kind(want))
	}
}

// E2E-G9-01: errno 32 and a re-resolution that finds the path changed.
//
//dsh:test DH-T-FS-10
func TestClassifyWithMapsSwappedPathsIntoTheAllowedSet(t *testing.T) {
	was := idOf(1, 2)
	cases := []struct {
		name string
		now  answer
		want herr.Reason
	}{
		{"escapes the write root (os.Root refusal)", answer{err: errRelinked}, fs.CodeSandboxDenied},
		{"escapes the write root (fence)", answer{err: herr.New(fs.CodeSandboxDenied, "outside every root")}, fs.CodeSandboxDenied},
		{"a component is missing", answer{err: herr.Wrap(fs.CodeNotFound, os.ErrNotExist, "gone")}, fs.CodeNotFound},
		{"a component is missing (raw)", answer{err: &os.PathError{Op: "open", Path: "sub", Err: os.ErrNotExist}}, fs.CodeNotFound},
		{"a parent is not a directory", answer{err: changed{herr.New(fs.CodeNotDirectory, "sub is a file")}}, fs.CodeNotDirectory},
		{"the target ID changed", answer{id: idOf(1, 3)}, fs.CodeNotFound},
		{"the parent ID changed", answer{id: idOf(9, 2)}, fs.CodeNotFound},
		{"the canonical path changed", answer{err: errSwapped}, fs.CodeNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyWith(errSharing, "/w/sub/f", recWith(targetSide(was)), answers(t, map[string]answer{"target": tc.now}))
			wantKind(t, tc.name, got, tc.want)
			if !errors.Is(got, errSharing) {
				t.Fatalf("%v does not keep the Windows error as its cause", got)
			}
		})
	}
	// A swap error that rooted() already coded fs/io (resolve's busy branch)
	// is classified too: its code is not the innermost one of the result.
	coded := changed{mapErr(errSharing, "/w/sub")}
	got := classifyWith(coded, "/w/sub/f", recWith(targetSide(was)), answers(t, map[string]answer{"target": {id: idOf(1, 3)}}))
	wantKind(t, "a coded fs/io swap error", got, fs.CodeNotFound)
}

// E2E-G9-02: a stable side, a plain errno 5 and an unrecorded attempt keep
// mapErr's result exactly (INV-G6).
//
//dsh:test DH-T-FS-10
func TestClassifyWithKeepsTheCodeOfStableOrUnrecordedPaths(t *testing.T) {
	was := idOf(1, 2)
	never := func(side) (ident, error) {
		t.Fatal("re-resolved although nothing may be rewritten")
		return ident{}, nil
	}

	for _, e := range []syscall.Errno{32, 303, 1920, 1921, 4390} {
		got := classifyWith(e, "/w/sub/f", recWith(targetSide(was)), answers(t, map[string]answer{"target": {id: was}}))
		wantSame(t, "stable path, errno "+e.Error(), got, e)
	}

	// A re-resolution that cannot measure the side (the unchanged object is
	// held by another process, or re-opening it is denied) proves no swap.
	for name, rerr := range map[string]error{
		"sharing violation":         errSharing,
		"pending delete":            errPending,
		"coded busy (fs/io)":        changed{mapErr(errSharing, "/w/sub")},
		"non-reparse access denied": errAccessDenied,
		"wrapped access denied":     &os.PathError{Op: "open", Path: "sub", Err: errAccessDenied},
		"coded permission-denied":   mapErr(errAccessDenied, "/w/sub"),
	} {
		got := classifyWith(errSharing, "/w/sub/f", recWith(targetSide(was)), answers(t, map[string]answer{"target": {err: rerr}}))
		wantSame(t, "re-resolution "+name, got, errSharing)
	}

	// Errno 5 on an ordinary file is a denial, not a swap: never re-resolved.
	got := classifyWith(errAccessDenied, "/w/sub/f", recWith(targetSide(was)), never)
	wantSame(t, "errno 5 on a non-reparse side", got, errAccessDenied)

	// Nothing recorded (the attempt failed before it captured a side).
	got = classifyWith(errSharing, "/w/sub/f", &attemptRec{}, never)
	wantSame(t, "no recorded side", got, errSharing)
	unrec := recWith(targetSide(was))
	unrec.sides[0].recorded = false
	got = classifyWith(errSharing, "/w/sub/f", unrec, never)
	wantSame(t, "a side whose capture failed", got, errSharing)
	got = classifyWith(errSharing, "/w/sub/f", nil, never)
	wantSame(t, "no attempt record", got, errSharing)

	// An error that is not a swap transient is never re-resolved.
	for _, e := range []error{os.ErrNotExist, os.ErrPermission, errors.New("disk on fire")} {
		got = classifyWith(e, "/w/sub/f", recWith(targetSide(was)), never)
		wantSame(t, "non-transient "+e.Error(), got, e)
	}

	// An unknown re-resolution failure proves nothing: the code stays.
	got = classifyWith(errSharing, "/w/sub/f", recWith(targetSide(was)), answers(t, map[string]answer{"target": {err: errors.New("odd")}}))
	wantSame(t, "an unknown re-resolution error", got, errSharing)
}

// The create case: a target that did not exist is stable while it is still
// absent, and swapped once something is there.
//
//dsh:test DH-T-FS-10
func TestClassifyWithCreateCase(t *testing.T) {
	was := ident{parent: objectID{volume: 7, file: [16]byte{1}}, parentExists: true}
	got := classifyWith(errSharing, "/w/sub/f", recWith(targetSide(was)), answers(t, map[string]answer{"target": {id: was}}))
	wantSame(t, "still absent", got, errSharing)
	got = classifyWith(errSharing, "/w/sub/f", recWith(targetSide(was)), answers(t, map[string]answer{"target": {id: idOf(1, 5)}}))
	wantKind(t, "a target appeared", got, fs.CodeNotFound)

	// No parent yet (mkdirAll has not run): still none is stable; one that
	// appeared is a change.
	none := ident{}
	got = classifyWith(errSharing, "/w/sub/f", recWith(targetSide(none)), answers(t, map[string]answer{"target": {id: none}}))
	wantSame(t, "parent still absent", got, errSharing)
	got = classifyWith(errSharing, "/w/sub/f", recWith(targetSide(none)), answers(t, map[string]answer{"target": {id: was}}))
	wantKind(t, "a parent appeared", got, fs.CodeNotFound)
}

// E2E-G9-03: errno 5 is transient only with a recorded reparse side.
//
//dsh:test DH-T-FS-10
func TestClassifyWithErrno5NeedsARecordedReparseSide(t *testing.T) {
	link := idOf(1, 2)
	link.reparse = true
	if !swapErrno(errAccessDenied, recWith(targetSide(link))) {
		t.Fatal("errno 5 with a recorded reparse side is not transient")
	}
	got := classifyWith(errAccessDenied, "/w/sub/f", recWith(targetSide(link)), answers(t, map[string]answer{"target": {id: idOf(1, 3)}}))
	wantKind(t, "errno 5, reparse side, changed ID", got, fs.CodeNotFound)
	got = classifyWith(errAccessDenied, "/w/sub/f", recWith(targetSide(link)), answers(t, map[string]answer{"target": {id: link}}))
	wantSame(t, "errno 5, reparse side, stable", got, errAccessDenied)

	unrec := recWith(targetSide(link))
	unrec.sides[0].recorded = false
	if swapErrno(errAccessDenied, unrec) {
		t.Fatal("errno 5 is transient on a reparse side that was not recorded")
	}
}

// Both sides of a move: each is measured on its own; the first rule 1-3 hit
// decides, otherwise any swapped side gives fs/not-found.
//
//dsh:test DH-T-FS-10
func TestClassifyWithMoveSides(t *testing.T) {
	src := side{role: "source", path: "/w/sub/file", dir: "/w", name: "sub/file", id: idOf(1, 2)}
	dst := side{role: "destination", path: "/w/other", dir: "/w", name: "other", id: ident{parent: objectID{file: [16]byte{4}}, parentExists: true}}
	stableSrc, stableDst := answer{id: src.id}, answer{id: dst.id}
	cases := []struct {
		name     string
		src, dst answer
		want     herr.Reason // "" is mapErr's code
	}{
		{"both stable", stableSrc, stableDst, ""},
		{"source swapped", answer{id: idOf(1, 9)}, stableDst, fs.CodeNotFound},
		{"destination swapped", stableSrc, answer{err: errSwapped}, fs.CodeNotFound},
		{"destination appeared", stableSrc, answer{id: idOf(4, 8)}, fs.CodeNotFound},
		{"source escapes", answer{err: errRelinked}, stableDst, fs.CodeSandboxDenied},
		{"destination parent not a directory", stableSrc, answer{err: herr.New(fs.CodeNotDirectory, "x")}, fs.CodeNotDirectory},
		{"source swapped, destination escapes", answer{id: idOf(1, 9)}, answer{err: errRelinked}, fs.CodeSandboxDenied},
		{"source missing decides before destination escapes", answer{err: herr.New(fs.CodeNotFound, "x")}, answer{err: errRelinked}, fs.CodeNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyWith(errSharing, "/w/sub/f", recWith(src, dst), answers(t, map[string]answer{"source": tc.src, "destination": tc.dst}))
			if tc.want == "" {
				wantSame(t, tc.name, got, errSharing)
				return
			}
			wantKind(t, tc.name, got, tc.want)
		})
	}
}

// capture fills one side per role, a later capture of a role replacing the
// earlier one, and reset clears the sides but keeps the pin.
//
//dsh:test DH-T-FS-10
func TestAttemptRecCaptureAndReset(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	pin := &pinned{}
	r := &attemptRec{pin: pin}
	r.capture("source", root, dir+"/a", dir, "a")
	r.capture("destination", root, dir+"/b", dir, "b")
	r.capture("destination", root, dir+"/b", dir, "b")
	if runtime.GOOS != "windows" {
		if r.n != 0 {
			t.Fatalf("capture recorded %d sides off Windows, want none", r.n)
		}
		return
	}
	if r.n != 2 || r.sides[0].role != "source" || r.sides[1].role != "destination" {
		t.Fatalf("sides %+v (n=%d), want source then destination", r.sides, r.n)
	}
	for _, s := range r.sides[:r.n] {
		if !s.recorded || !s.id.parentExists || s.id.exists {
			t.Fatalf("side %+v: want recorded, parent present, target absent", s)
		}
	}
	r.reset()
	if r.n != 0 || r.pin != pin || r.sides[0].recorded {
		t.Fatalf("after reset: %+v", r)
	}
}

// E2E-G9-08: isSwapTransient is false for every error off Windows.
//
//dsh:test DH-T-FS-10
func TestIsSwapTransientOnlyOnWindows(t *testing.T) {
	link := idOf(1, 2)
	link.reparse = true
	rec := recWith(targetSide(link))
	for _, e := range []syscall.Errno{5, 32, 303, 1920, 1921, 4390} {
		got := isSwapTransient(e, rec)
		if runtime.GOOS != "windows" && got {
			t.Fatalf("isSwapTransient(%d) is true on %s", e, runtime.GOOS)
		}
		if runtime.GOOS == "windows" && !got {
			t.Fatalf("isSwapTransient(%d) is false on Windows", e)
		}
	}
	if isSwapTransient(errors.New("x"), rec) || isSwapTransient(nil, rec) {
		t.Fatal("isSwapTransient is true for an error that is no swap errno")
	}
}

// setClassify makes mutate's terminal branches call f; the returned func
// restores classify.
func setClassify(f func(error, string, *attemptRec) error) (restore func()) {
	terminal = f
	return func() { terminal = classify }
}

// E2E-G9-04: once maxChanges changed{Errno(32)} attempts are spent, mutate's
// answer is classified with the last attempt's record: fs/not-found for a
// swapped identity, mapErr's code for a stable one, never the bare old
// mapping regardless.
//
//dsh:test DH-T-FS-10
func TestMutateClassifiesExhaustedChanges(t *testing.T) {
	was := idOf(1, 2)
	for _, tc := range []struct {
		name string
		now  ident
		want herr.Reason
	}{
		{"swapped", idOf(1, 3), fs.CodeNotFound},
		{"stable", was, herr.Kind(mapErr(errSharing, "/w/sub/f"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			restore := setClassify(func(err error, what string, rec *attemptRec) error {
				return classifyWith(err, what, rec, func(side) (ident, error) { return tc.now, nil })
			})
			defer restore()
			pin := &pinned{}
			calls := 0
			err := mutate(context.Background(), "/w/sub/f", pin, func(rec *attemptRec) error {
				calls++
				if rec.n != 0 || rec.pin != pin {
					t.Fatalf("attempt %d starts with %d sides (pin %p), want a reset record pinned to %p", calls, rec.n, rec.pin, pin)
				}
				rec.sides[0] = targetSide(was)
				rec.sides[0].recorded = true
				rec.n = 1
				return changed{errSharing}
			})
			if calls != maxChanges {
				t.Fatalf("%d attempts, want %d", calls, maxChanges)
			}
			wantKind(t, tc.name, err, tc.want)
		})
	}

	// The default branch is classified the same way.
	restore := setClassify(func(err error, what string, rec *attemptRec) error {
		return classifyWith(err, what, rec, func(side) (ident, error) { return idOf(1, 3), nil })
	})
	defer restore()
	err := mutate(context.Background(), "/w/sub/f", &pinned{}, func(rec *attemptRec) error {
		rec.sides[0], rec.n = targetSide(was), 1
		rec.sides[0].recorded = true
		return errPending
	})
	wantKind(t, "default branch, swapped", err, fs.CodeNotFound)
}
