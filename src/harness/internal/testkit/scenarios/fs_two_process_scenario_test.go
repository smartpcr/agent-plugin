//go:build scenario

package scenarios

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// fs3Edits is the number of edit calls each process issues (areas/filesystem.md
// DH-E-FS-3).
const fs3Edits = 1_000

// fs3Batch is the number of edit calls one prompt's turn carries; the layer's
// step budget must allow it.
const fs3Batch = 100

// fs3Anchor is the line every edit inserts its marker before.
const fs3Anchor = "ANCHOR"

// TestTwoProcessesAndAnEditorChangeOneFile: two dsh processes and an outside
// editor change one file (areas/filesystem.md DH-E-FS-3; DH-D-FS-4;
// e2e-scenarios.md TC-19s1). Authored in DH-S-12 (implementation-plan Stage
// 2.8); executed in DH-S-16 on the guarded lane (Linux/WSL and Windows; macOS out
// of scope by decision platforms-windows-wsl). It needs the headless SDK launcher
// (DH-S-16).
//
// Given two built dsh processes, one session each in workspace-write on one
// scratch workspace, and the editor save script DSH_SCENARIO_FS3_EDITOR saving
// the same file throughout (write a temporary file, rename); when both sessions
// issue 1,000 edit calls on the file, each inserting a unique marker line before
// the anchor; then every edit either took effect or returned fs/stale-version,
// the final file is well formed (unique marker lines then the anchor), and one
// chronological history of the logged operations (fs3CheckVersions: each edit
// inserting its marker into the file as it then is and returning that version's
// SHA-256, each editor save writing back what it read) ends in the final file, so
// an edit reported applied and then missing is one an editor save overwrote with
// an earlier version and no edit builds on a version no longer on disk; and when
// one process is killed while it holds the file lock (frozen, its lock probed, then
// killed), the other's next edit takes effect on disk within the lock timeout.
//
// The edits are played by the keyless replay provider (llm.replay, DH-D-UTIL-7;
// operator decision fs-scripted-model-vs-replay, switched now that DH-S-16 has
// landed it) from a script the test writes (fs3Replay), and reach the file
// through dsh's whole tool pipeline. Each
// launched process gets its own home (launcher.Start); "one harness home" is met
// for the file lock by the layer's {locks} directory both processes share, and
// this deviation is recorded in evidence/DH-S-12.md.
//
// Cleanup: the editor and both processes are stopped and the workspace removed;
// when a reported edit is missing, both session logs are kept (keepExport).
//
// Inputs: DSH_SCENARIO_FS3_EDITOR an executable run as "<editor> <file> <log>
// <stop>" that saves file with an editor's save sequence every few milliseconds
// until stop exists, each save writing back the whole of what it read, logging each
// save as "<start> <end> <sha256>" (RFC 3339 times); DSH_SCENARIO_FS3_LAYER a
// layer template over {scenario}, {route}, {model} and {locks} inserting llm.replay
// with config scenario {scenario}, route {route} and model {model}, enabling edit,
// placing file locks under {locks} and allowing fs3Batch+1 steps a turn;
// DSH_SCENARIO_FS3_ROUTE and DSH_SCENARIO_FS3_MODEL the route and model;
// DSH_SCENARIO_FS3_LOCK_TIMEOUT the configured lock timeout (a Go duration).
//
//dsh:scenario DH-E-FS-3
func TestTwoProcessesAndAnEditorChangeOneFile(t *testing.T) {
	editor := need(t, "DSH_SCENARIO_FS3_EDITOR", "the editor save script")
	layerT := need(t, "DSH_SCENARIO_FS3_LAYER", "a layer inserting llm.replay over {scenario}, {route}, {model} and {locks}")
	route := &protocol.ModelRoute{
		Provider: need(t, "DSH_SCENARIO_FS3_ROUTE", "the route the replay registers"),
		Model:    need(t, "DSH_SCENARIO_FS3_MODEL", "a model of that route"),
	}
	lockTimeout, err := time.ParseDuration(need(t, "DSH_SCENARIO_FS3_LOCK_TIMEOUT", "the configured lock timeout"))
	if err != nil {
		t.Fatalf("DSH_SCENARIO_FS3_LOCK_TIMEOUT: %v", err)
	}
	bin := dshBinary(t)

	ws, locks := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(ws, "shared.txt")
	if err := os.WriteFile(file, []byte(fs3Anchor+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := fs3Hash(t, file)

	type proc struct {
		name    string
		r       *fs3Replay
		h       *sdkHost
		session string
		outs    []*toolOutcome
	}
	procs := []*proc{{name: "a"}, {name: "b"}}
	for _, p := range procs {
		// The whole script is written before the process starts: the batches,
		// then the kill leg's (fs3KillLeg) — a batch for a, one edit for b.
		p.r = newFS3Replay(p.name)
		for first := 0; first < fs3Edits; first += fs3Batch {
			var calls []scriptedCall
			for i := first; i < min(first+fs3Batch, fs3Edits); i++ {
				calls = append(calls, fs3Edit(file, fmt.Sprintf("%s%04d", p.name, i)))
			}
			p.r.turn(calls...)
		}
		if p.name == "a" {
			var calls []scriptedCall
			for i := range fs3Batch {
				calls = append(calls, fs3Edit(file, fmt.Sprintf("k%04d", i)))
			}
			p.r.turn(calls...)
		} else {
			p.r.turn(fs3Edit(file, "after-kill"))
		}
		layer := writeLayer(t, expand(layerT, map[string]string{
			"scenario": filepath.ToSlash(p.r.write(t)), "route": route.Provider, "model": route.Model, "locks": filepath.ToSlash(locks)}))
		p.h = startSDK(t, bin, nil, []string{"--layer", layer})
		p.session = p.h.createIn(t, route, ws, "workspace-write")
		p.h.keepExport(t, p.session)
	}

	saves := fs3StartEditor(t, editor, file)
	t.Run("edits", func(t *testing.T) {
		for _, p := range procs {
			t.Run(p.name, func(t *testing.T) {
				t.Parallel()
				for first := 0; first < fs3Edits; first += fs3Batch {
					outs := toolOutcomes(t, p.h.runPrompt(t, p.session, "Run the scripted calls.", 10*time.Minute))
					if want := min(fs3Batch, fs3Edits-first); len(outs) != want {
						t.Fatalf("process %s made %d of the %d scripted edits of the batch from %d", p.name, len(outs), want, first)
					}
					p.outs = append(p.outs, outs...)
				}
			})
		}
	})
	editorSaves := saves()
	if t.Failed() {
		return
	}

	final := fs3Read(t, file)
	present := map[string]bool{}
	for i, line := range final[:len(final)-1] {
		if present[line] || !strings.HasPrefix(line, "a") && !strings.HasPrefix(line, "b") {
			t.Fatalf("line %d of the final file, %q, is not a unique marker: the file is not a whole write", i+1, line)
		}
		present[line] = true
	}
	if final[len(final)-1] != fs3Anchor {
		t.Fatalf("the final file does not end with the anchor: %q", final[len(final)-1])
	}

	var edits []fs3Ack
	var stale int
	called := map[string]bool{}
	for _, p := range procs {
		for _, o := range p.outs {
			c, ok := p.r.call(o.ID)
			if !ok {
				t.Fatalf("call %s was not scripted", o.ID)
			}
			if o.calls != 1 || o.results != 1 || called[c.Tag] || !strings.HasPrefix(c.Tag, p.name) {
				t.Fatalf("edit %s: %d calls, %d results, seen before %v, by process %s; want each marker of its own process once with one result", c.Tag, o.calls, o.results, called[c.Tag], p.name)
			}
			called[c.Tag] = true
			if o.IsError {
				if !o.has(codeStaleVersion) {
					t.Fatalf("edit %s returned neither success nor %s: %s", c.Tag, codeStaleVersion, o.Raw)
				}
				stale++
				continue
			}
			edits = append(edits, fs3Ack{what: "edit " + c.Tag, start: fs3Time(t, o.CalledAt), end: fs3StoredEnd(t, o.DoneAt), sum: fs3Version(t, c.Tag, o.Raw), marker: c.Tag})
		}
	}
	for _, p := range procs {
		for i := range fs3Edits {
			if tag := fmt.Sprintf("%s%04d", p.name, i); !called[tag] {
				t.Fatalf("edit %s was never called: process %s ran %d of its %d edits", tag, p.name, len(p.outs), fs3Edits)
			}
		}
	}
	finalBytes, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	v, err := fs3CheckVersions(fs3Anchor+"\n", edits, editorSaves, finalBytes)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d edits applied, %d refused %s, %d applied then overwritten by an editor save of a version without them; %d editor saves",
		len(edits), stale, codeStaleVersion, v.lost, len(editorSaves))
	if stale == 0 {
		t.Logf("no edit was refused %s: the processes and the editor did not contend", codeStaleVersion)
	}
	got := fs3Hash(t, file)
	t.Logf("the final file is the version %s, last written by %s", got, v.last)
	t.Logf("evidence: file %s before %s, after %s, last acknowledged %s", filepath.Base(file), before, got, v.last)

	fs3KillLeg(t, procs[0].h, procs[0].session, procs[1].h, procs[1].session, file, locks, lockTimeout)
}

// fs3KillMade counts the kill batch's edits in the file (a is its only writer
// then).
func fs3KillMade(t *testing.T, file string) int {
	n := 0
	for _, l := range fs3Read(t, file) {
		if len(l) == 5 && l[0] == 'k' {
			n++
		}
	}
	return n
}

// fs3KillLeg kills a while it holds the file lock and requires b's next edit to
// take effect within the lock timeout. Holding is observed, not assumed: a is
// frozen (fs3Freeze), every lock file under locks is probed with a non-blocking
// exclusive lock (fs3LockHeld), and a is killed while frozen only when one is
// held; otherwise a resumes and is frozen again a moment later. b is idle and the
// editor stopped, so the held lock is a's. Both scripts already hold the leg's
// turns: a's kill batch and b's one edit.
func fs3KillLeg(t *testing.T, a *sdkHost, aSession string, b *sdkHost, bSession string, file, locks string, timeout time.Duration) {
	t.Helper()
	a.prompt(t, aSession, "Run the scripted calls.")
	waitUntil(t, time.Minute, "the killed process's first edit", func() bool { return fs3KillMade(t, file) > 0 })

	pid := a.Process.Pid()
	held, tries := "", 0
	// Each refreeze waits for a tick, so a runs between probes.
	tick := time.NewTicker(3 * time.Millisecond)
	defer tick.Stop()
	for deadline := time.Now().Add(time.Minute); held == "" && time.Now().Before(deadline) && fs3KillMade(t, file) < fs3Batch; tries++ {
		resume, err := fs3Freeze(pid)
		if err != nil {
			t.Fatalf("freeze process %d: %v", pid, err)
		}
		files, err := filepath.Glob(filepath.Join(locks, "*.lock"))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			ok, err := fs3LockHeld(f)
			if err != nil {
				t.Fatalf("probe lock %s: %v", f, err)
			}
			if ok {
				held = f
				break
			}
		}
		if held != "" {
			break
		}
		if err := resume(); err != nil {
			t.Fatalf("resume process %d: %v", pid, err)
		}
		<-tick.C
	}
	if held == "" {
		t.Fatalf("process %d was never observed holding a file lock under %s in %d freezes", pid, locks, tries)
	}
	if err := a.Process.Kill(); err != nil {
		t.Fatalf("kill: %v", err)
	}
	t.Logf("killed process %d while it held %s (freeze %d), with %d of its edits made", pid, filepath.Base(held), tries+1, fs3KillMade(t, file))

	started := time.Now()
	outs := toolOutcomes(t, b.runPrompt(t, bSession, "Run the scripted call.", timeout+time.Minute))
	took := time.Since(started)
	if len(outs) != 1 || outs[0].IsError {
		t.Fatalf("the edit after the kill answered %+v, want one success", outs)
	}
	if took > timeout+10*time.Second {
		t.Fatalf("the edit after the kill took %v, over the lock timeout %v", took, timeout)
	}
	// The survivor's edit is on disk: the file is the version it returned and holds
	// its marker, and the lock the killed process held is free again.
	if v, got := fs3Version(t, "after-kill", outs[0].Raw), fs3Hash(t, file); v != got {
		t.Fatalf("the edit after the kill returned version %s, but the file is %s", v, got)
	}
	if !slices.Contains(fs3Read(t, file), "after-kill") {
		t.Fatal("the edit after the kill succeeded, but its marker is not in the file")
	}
	if still, err := fs3LockHeld(held); err != nil || still {
		t.Fatalf("the killed process's lock %s is still held (%v) after the other process's edit", held, err)
	}
	t.Logf("the other process edited %v after the kill (lock timeout %v)", took, timeout)
}

// fs3Edit is one edit inserting marker before the anchor.
func fs3Edit(file, marker string) scriptedCall {
	return scriptedCall{Name: "edit", Tag: marker, Args: map[string]any{
		"file_path": file, "old_string": fs3Anchor, "new_string": marker + "\n" + fs3Anchor,
	}}
}

// fs3Replay is one process's replay script (llm.replay, replay.SessionFile in
// the product's export format): each prompt's turn is one model step a call,
// as the scripted endpoint answered, then "Done.". Only the agent's steps call
// the model, so the script is consumed in order; the request digests are not
// sha256 ones, so the requests are not compared.
type fs3Replay struct {
	name  string
	lines []string
	calls map[string]scriptedCall
}

func newFS3Replay(name string) *fs3Replay {
	return &fs3Replay{name: name, lines: []string{`{"dsh_export":1}`}, calls: map[string]scriptedCall{}}
}

// turn scripts one prompt's steps.
func (r *fs3Replay) turn(calls ...scriptedCall) {
	for _, c := range calls {
		id := fmt.Sprintf("fs3-%s-%05d", r.name, len(r.calls))
		r.calls[id] = c
		r.step(map[string]any{"kind": "tool_use", "tool_use": map[string]any{"id": id, "name": c.Name, "args": c.Args}})
	}
	r.step(map[string]any{"kind": "text", "text": map[string]any{"text": "Done."}})
}

// step scripts one model step: one assistant message of blocks.
func (r *fs3Replay) step(blocks ...map[string]any) {
	n := len(r.lines)
	data, err := json.Marshal(map[string]any{
		"message":        map[string]any{"id": fmt.Sprintf("fs3-%s-msg-%05d", r.name, n), "role": "assistant", "blocks": blocks},
		"request_digest": "authored",
		"usage":          map[string]int{"input": 1, "output": 1},
	})
	if err != nil {
		panic(err)
	}
	line, err := json.Marshal(map[string]any{"seq": n - 1, "type": "assistant/message", "pv": 4, "data": string(data)})
	if err != nil {
		panic(err)
	}
	r.lines = append(r.lines, string(line))
}

// call is the scripted call a tool-call id names.
func (r *fs3Replay) call(id string) (scriptedCall, bool) {
	c, ok := r.calls[id]
	return c, ok
}

// write puts the script in a fresh scenario directory and returns it.
func (r *fs3Replay) write(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "session.jsonl"), []byte(strings.Join(r.lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// fs3Ack is one acknowledged version of the file: what wrote it, when (the write
// call's start and acknowledgement) and the SHA-256 of the whole file; marker is
// the marker an edit inserted.
type fs3Ack struct {
	what, sum, marker string
	start, end        time.Time
}

// fs3Verdict is what fs3CheckVersions established: how many applied edits an
// editor save overwrote, and which write the final file is.
type fs3Verdict struct {
	lost int
	last string
}

// fs3CheckVersions requires one chronological history of the logged operations
// that ends in final; it takes nothing on the editor's word and judges no
// operation on its own.
//
// Each operation takes effect at one instant inside its logged window, and an
// operation that ended before another began takes effect first. From start:
//   - a successful edit inserts its marker before the anchor of the file as it
//     is at that instant (which must not hold the marker yet), and its returned
//     SHA-256 must be that result's digest;
//   - an editor save reads the file (its logged digest must be the file's at that
//     instant) and later writes back what it read;
//   - a save's write may instead be replaced by the dsh edit that takes effect
//     next, when dsh's version check passed just before the save landed and dsh's
//     publish then replaced it; the file is then as if the save never wrote.
//
// After every operation the file must be final. A version is thus reachable only
// through the logged operations in their order: a save cannot vouch for itself,
// an edit cannot build on a version no longer on disk, and a missing marker is
// explained only by a save that wrote back an earlier version after the edit.
func fs3CheckVersions(start string, edits []fs3Ack, saves []fs3Save, final []byte) (fs3Verdict, error) {
	h := &fs3History{edits: edits, saves: saves, final: string(final), content: map[string]string{}, failed: map[string]bool{}, readOp: map[int]int{}}
	for i, e := range edits {
		h.ops = append(h.ops, fs3Op{'e', i, e.start, e.end})
	}
	for i, s := range saves {
		h.ops = append(h.ops, fs3Op{'r', i, s.start, s.end}, fs3Op{'w', i, s.start, s.end})
	}
	sort.SliceStable(h.ops, func(i, j int) bool { return h.ops[i].start.Before(h.ops[j].start) })
	for i, o := range h.ops {
		if o.kind == 'r' {
			h.readOp[o.n] = i
		}
	}
	h.applied = make([]bool, len(h.ops))
	if !h.run(0, start, false) {
		stuck := "the end, with the file not the final file"
		if h.best < len(h.ops) {
			stuck = h.describe(h.ops[h.bestNext])
		}
		return fs3Verdict{}, fmt.Errorf("no chronological history of the %d logged operations ends in the final file %s: the longest consistent one applies %d and cannot continue at %s",
			len(h.ops), fs3Sum(h.final), h.best, stuck)
	}
	v := fs3Verdict{last: "the starting file"}
	if len(h.found) > 0 {
		v.last = h.found[len(h.found)-1]
	}
	for _, e := range edits {
		if !fs3HasLine(h.final, e.marker) {
			v.lost++
		}
	}
	return v, nil
}

// fs3Op is one logged operation: an edit ('e'), or an editor save's read ('r')
// or write ('w'); n indexes edits or saves.
type fs3Op struct {
	kind       byte
	n          int
	start, end time.Time
}

// fs3History searches the orders of ops (fs3CheckVersions), remembering the
// states that cannot reach final.
type fs3History struct {
	ops           []fs3Op
	edits         []fs3Ack
	saves         []fs3Save
	final         string
	applied       []bool
	readOp        map[int]int
	content       map[string]string
	failed        map[string]bool
	writes, found []string
	depth, best   int
	bestNext      int
}

func (h *fs3History) describe(o fs3Op) string {
	switch o.kind {
	case 'e':
		return fmt.Sprintf("%s (returned %s)", h.edits[o.n].what, h.edits[o.n].sum)
	case 'r':
		return fmt.Sprintf("the read of the editor save %s to %s of %s", h.saves[o.n].start, h.saves[o.n].end, h.saves[o.n].sum)
	}
	return fmt.Sprintf("the write of the editor save %s to %s of %s", h.saves[o.n].start, h.saves[o.n].end, h.saves[o.n].sum)
}

// run applies the remaining operations from cur; replaced is set when a save's
// write was just replaced, so the next operation must be a dsh edit.
func (h *fs3History) run(lo int, cur string, replaced bool) bool {
	for lo < len(h.ops) && h.applied[lo] {
		lo++
	}
	if h.depth > h.best || h.depth == h.best && lo < len(h.ops) {
		h.best, h.bestNext = h.depth, lo
	}
	if lo == len(h.ops) {
		if !replaced && cur == h.final {
			h.found = append([]string(nil), h.writes...)
			return true
		}
		return false
	}
	// Only operations that began before every pending one ended may go next.
	var minEnd time.Time
	hi := lo
	for ; hi < len(h.ops) && (minEnd.IsZero() || !h.ops[hi].start.After(minEnd)); hi++ {
		if !h.applied[hi] && (minEnd.IsZero() || h.ops[hi].end.Before(minEnd)) {
			minEnd = h.ops[hi].end
		}
	}
	sum := fs3Sum(cur)
	var key strings.Builder
	fmt.Fprintf(&key, "%d %s %v", lo, sum, replaced)
	for j := lo; j < hi; j++ {
		if h.applied[j] {
			fmt.Fprintf(&key, " %d", j)
		}
	}
	if h.failed[key.String()] {
		return false
	}
	try := func(j int, next string, nextReplaced bool, write string) bool {
		h.applied[j] = true
		h.depth++
		if write != "" {
			h.writes = append(h.writes, write)
		}
		ok := h.run(lo, next, nextReplaced)
		if write != "" {
			h.writes = h.writes[:len(h.writes)-1]
		}
		h.depth--
		h.applied[j] = false
		return ok
	}
	for j := lo; j < hi; j++ {
		if h.applied[j] {
			continue
		}
		o := h.ops[j]
		switch o.kind {
		case 'e':
			e := h.edits[o.n]
			if fs3HasLine(cur, e.marker) {
				continue
			}
			next := strings.Replace(cur, fs3Anchor, e.marker+"\n"+fs3Anchor, 1)
			if fs3Sum(next) == e.sum && try(j, next, false, e.what) {
				return true
			}
		case 'r':
			if !replaced && sum == h.saves[o.n].sum {
				h.content[sum] = cur
				if try(j, cur, false, "") {
					return true
				}
			}
		case 'w':
			if replaced || !h.applied[h.readOp[o.n]] {
				continue
			}
			wrote := h.content[h.saves[o.n].sum]
			if try(j, wrote, false, "an editor save") {
				return true
			}
			if wrote != cur && try(j, cur, true, "") {
				return true
			}
		}
	}
	h.failed[key.String()] = true
	return false
}

// fs3HasLine reports whether text holds line as a whole line.
func fs3HasLine(text, line string) bool {
	return strings.HasPrefix(text, line+"\n") || strings.Contains(text, "\n"+line+"\n")
}

// fs3Sum is the hex SHA-256 of text.
func fs3Sum(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// fs3VersionRE is the version a successful edit result names (world/fs/tools:
// "Edited file <path> (version sha256:<hex>)").
var fs3VersionRE = regexp.MustCompile(`\(version sha256:([0-9a-f]{64})\)`)

// fs3Version is the SHA-256 of the whole file a successful edit result reports.
func fs3Version(t *testing.T, tag string, raw []byte) string {
	t.Helper()
	m := fs3VersionRE.FindSubmatch(raw)
	if m == nil {
		t.Fatalf("successful edit %s returned no sha256 version: %s", tag, raw)
	}
	return string(m[1])
}

// fs3Save is one editor save.
type fs3Save struct {
	start, end time.Time
	sum        string
}

// fs3StartEditor starts the editor script; the returned func stops it and reads
// its log of saves.
func fs3StartEditor(t *testing.T, editor, file string) func() []fs3Save {
	t.Helper()
	dir := t.TempDir()
	logPath, stop := filepath.Join(dir, "saves.log"), filepath.Join(dir, "stop")
	cmd := exec.CommandContext(t.Context(), editor, file, logPath, stop)
	out, err := os.Create(filepath.Join(dir, "editor.out"))
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the editor script: %v", err)
	}
	var once sync.Once
	var saves []fs3Save
	stopIt := func() []fs3Save {
		once.Do(func() {
			_ = os.WriteFile(stop, nil, 0o600)
			if err := cmd.Wait(); err != nil {
				t.Errorf("the editor script: %v", err)
			}
			_ = out.Close()
			f, err := os.Open(logPath)
			if err != nil {
				t.Fatalf("the editor's log: %v", err)
			}
			defer f.Close()
			sc := bufio.NewScanner(f)
			for sc.Scan() {
				fields := strings.Fields(sc.Text())
				if len(fields) != 3 {
					t.Fatalf("editor log line %q: want <start> <end> <sha256>", sc.Text())
				}
				saves = append(saves, fs3Save{fs3Time(t, fields[0]), fs3Time(t, fields[1]), fields[2]})
			}
			if len(saves) == 0 {
				t.Fatal("the editor script logged no save")
			}
		})
		return saves
	}
	t.Cleanup(func() {
		stopIt()
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
		}
	})
	return stopIt
}

func fs3Time(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatalf("time %q: %v", s, err)
	}
	return v
}

// fs3StoredPrecision is the precision of dsh's stored event times
// (caltime.StoredLayout truncates to milliseconds).
const fs3StoredPrecision = time.Millisecond

// fs3StoredEnd is the latest instant a truncated stored time s can stand for: the
// real event happened before s plus the stored precision. A truncated start only
// widens its window, so starts are used as stored.
func fs3StoredEnd(t *testing.T, s string) time.Time {
	t.Helper()
	return fs3Time(t, s).Add(fs3StoredPrecision)
}

// TestFS3VersionsStoredPrecision checks that an edit whose stored acknowledgement
// is truncated to the millisecond is not forced ahead of an editor save that
// began inside that millisecond: the save read the starting file, the edit took
// effect after that read, and the save wrote the starting file back.
func TestFS3VersionsStoredPrecision(t *testing.T) {
	start := fs3Anchor + "\n"
	v1 := "a0000\n" + start
	base := "2023-11-14T22:13:20."
	// Real edit: 20.000100 to 20.000700; stored as 20.000 to 20.000.
	edit := fs3Ack{what: "edit a0000", marker: "a0000", sum: fs3Sum(v1),
		start: fs3Time(t, base+"000Z"), end: fs3StoredEnd(t, base+"000Z")}
	save := fs3Save{fs3Time(t, base+"000500Z"), fs3Time(t, base+"000900Z"), fs3Sum(start)}
	v, err := fs3CheckVersions(start, []fs3Ack{edit}, []fs3Save{save}, []byte(start))
	if err != nil {
		t.Fatalf("want accepted, got %v", err)
	}
	if v.lost != 1 {
		t.Fatalf("lost %d, want 1", v.lost)
	}
	// Taken as stored, the edit ends before the save began and must go first, so
	// the save's read of the starting file is impossible.
	edit.end = fs3Time(t, base+"000Z")
	if _, err := fs3CheckVersions(start, []fs3Ack{edit}, []fs3Save{save}, []byte(start)); err == nil || !strings.Contains(err.Error(), "no chronological history") {
		t.Fatalf("with the truncated end, want no chronological history, got %v", err)
	}
}

func fs3Read(t *testing.T, file string) []string {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n"), "\n")
}

func fs3Hash(t *testing.T, file string) string {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
