package helper_test

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakessh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh/helper"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
)

// start serves a helper over an in-memory pipe and returns the host's client.
func start(t *testing.T, o ...helper.Options) (*jsonrpc.Conn, *ssh.Mux, chan error) {
	t.Helper()
	host, remote := net.Pipe()
	done := make(chan error, 1)
	opt := helper.Options{Digest: "d1", Workspace: t.TempDir(), Receipts: "-"}
	if len(o) > 0 {
		opt = o[0]
	}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		done <- helper.Serve(t.Context(), remote, opt)
	}()
	mux, ctl, err := ssh.ClientMux(host, ssh.MuxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = mux.Close()
		// The instance writes its receipt as it ends: let it finish before
		// the test's directories go.
		select {
		case <-finished:
		case <-time.After(time.Minute):
			t.Error("the helper did not end")
		}
	})
	return jsonrpc.Serve(t.Context(), ctl, ctl, jsonrpc.Options{}), mux, done
}

func TestLeaseLapseEndsTheHelper(t *testing.T) {
	rpc, _, done := start(t)
	var h ssh.HelloResult
	if err := rpc.Call(t.Context(), ssh.MethodHello, ssh.HelloParams{Protocol: ssh.Protocol, LeaseMillis: ssh.MinLease.Milliseconds()}, &h); err != nil {
		t.Fatal(err)
	}
	if h.Protocol != ssh.Protocol || h.Digest != "d1" {
		t.Fatalf("hello %+v", h)
	}
	select {
	case err := <-done:
		if !herr.Has(err, ssh.ReasonConnectionLost) {
			t.Fatalf("serve ended with %v, want %s", err, ssh.ReasonConnectionLost)
		}
	case <-time.After(ssh.MinLease + 5*time.Second):
		t.Fatal("the helper outlived its lease")
	}
}

func TestHeartbeatKeepsTheLeaseAndCloseEnds(t *testing.T) {
	rpc, _, done := start(t)
	ctx := t.Context()
	if err := rpc.Call(ctx, ssh.MethodHello, ssh.HelloParams{Protocol: ssh.Protocol, LeaseMillis: ssh.MinLease.Milliseconds()}, nil); err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(ssh.MinLease + 2*time.Second)
	for time.Now().Before(until) {
		if err := rpc.Call(ctx, ssh.MethodHeartbeat, nil, nil); err != nil {
			t.Fatalf("heartbeat: %v", err)
		}
		time.Sleep(500 * time.Millisecond)
	}
	if err := rpc.Call(ctx, ssh.MethodClose, nil, nil); err != nil {
		t.Fatalf("close: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve after close: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the helper did not end on close")
	}
}

func TestReadOfAMissingFileKeepsItsReason(t *testing.T) {
	rpc, mux, _ := start(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	st, err := mux.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	err = rpc.Call(ctx, ssh.MethodRead, ssh.ReadParams{Path: "absent.txt", Stream: st.ID()}, nil)
	if !jsonrpc.HasReason(err, "fs/not-found") {
		t.Fatalf("read: %v, want fs/not-found", err)
	}
}

// endInstance serves one instance that says hello as owner and then loses its
// channel; it returns what Serve returned.
func endInstance(t *testing.T, dir, instance, owner string) error {
	t.Helper()
	rpc, mux, done := start(t, helper.Options{Digest: "d1", Workspace: t.TempDir(), Receipts: dir, Instance: instance})
	if err := rpc.Call(t.Context(), ssh.MethodHello, ssh.HelloParams{Protocol: ssh.Protocol, Owner: owner}, nil); err != nil {
		t.Fatal(err)
	}
	_ = mux.Close()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("the helper outlived its channel")
		return nil
	}
}

func seed(t *testing.T, dir, owner, instance string, mod time.Time) {
	t.Helper()
	p := filepath.Join(dir, owner+"~"+instance+".json")
	if err := os.WriteFile(p, fmt.Appendf(nil, `{"instance":%q,"why":"lease-lapsed","clean":true}`, instance), 0o600); err != nil {
		t.Fatal(err)
	}
	if !mod.IsZero() {
		if err := os.Chtimes(p, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
}

func hello(t *testing.T, rpc *jsonrpc.Conn, owner string) ssh.HelloResult {
	t.Helper()
	var h ssh.HelloResult
	if err := rpc.Call(t.Context(), ssh.MethodHello, ssh.HelloParams{Protocol: ssh.Protocol, Owner: owner}, &h); err != nil {
		t.Fatal(err)
	}
	return h
}

// A lost instance's receipt is reported to the next hello of the same owner
// only, at most ssh.MaxLostReceipts at a time, again and again until the host
// acknowledges it: a hello whose reply never reached the host, or a host that
// rejected the helper, loses nothing.
func TestLostReceiptsStayUntilAcknowledged(t *testing.T) {
	dir := t.TempDir()
	if err := endInstance(t, dir, "a", "o1"); err != nil {
		t.Fatal(err)
	}
	if err := endInstance(t, dir, "x", "o2"); err != nil {
		t.Fatal(err)
	}
	for i := range 40 {
		seed(t, dir, "o1", fmt.Sprintf("z%02d", i), time.Time{})
	}

	rpc, _, _ := start(t, helper.Options{Digest: "d1", Workspace: t.TempDir(), Receipts: dir, Instance: "b"})
	first := hello(t, rpc, "o1")
	if len(first.Lost) != ssh.MaxLostReceipts || len(first.ReceiptProblems) != 0 {
		t.Fatalf("first hello: %d receipts, problems %q; want %d and none", len(first.Lost), first.ReceiptProblems, ssh.MaxLostReceipts)
	}
	if r := first.Lost[0]; r.Instance != "a" || r.Why != "channel-ended" || !r.Clean || r.Ended.IsZero() {
		t.Fatalf("the lost instance's receipt is %+v", r)
	}
	for _, r := range first.Lost {
		if r.Instance == "x" || r.Instance == "b" {
			t.Fatalf("hello of o1 reported %s", r.Instance)
		}
	}
	// The host never saw the first reply: the same receipts come again.
	again := hello(t, rpc, "o1")
	if len(again.Lost) != ssh.MaxLostReceipts || again.Lost[0].Instance != "a" {
		t.Fatalf("unacknowledged receipts were not reported again: %d", len(again.Lost))
	}
	ids := make([]string, len(again.Lost))
	for i, r := range again.Lost {
		ids[i] = r.Instance
	}
	if err := rpc.Call(t.Context(), ssh.MethodAckLost, ssh.AckParams{Instances: ids}, nil); err != nil {
		t.Fatal(err)
	}
	if rest := hello(t, rpc, "o1"); len(rest.Lost) != 41-ssh.MaxLostReceipts {
		t.Fatalf("after the acknowledgement hello reported %d receipts, want %d", len(rest.Lost), 41-ssh.MaxLostReceipts)
	}
	if other := hello(t, rpc, "o2"); len(other.Lost) != 1 || other.Lost[0].Instance != "x" {
		t.Fatalf("owner o2 sees %+v, want only its instance x", other.Lost)
	}
	if err := rpc.Call(t.Context(), ssh.MethodAckLost, ssh.AckParams{Instances: []string{"../a"}}, nil); !jsonrpc.HasReason(err, jsonrpc.ReasonInvalidParams) {
		t.Fatalf("acknowledging a path: %v, want %s", err, jsonrpc.ReasonInvalidParams)
	}
}

// A receipt that cannot be decoded is set aside, not deleted, and reported as
// a problem once.
func TestCorruptReceiptIsKeptAndReported(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "o1~bad.json"), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	big := fmt.Appendf(nil, `{"instance":"big","why":"%s"}`, strings.Repeat("x", 8<<10))
	if err := os.WriteFile(filepath.Join(dir, "o1~big.json"), big, 0o600); err != nil {
		t.Fatal(err)
	}
	rpc, _, _ := start(t, helper.Options{Digest: "d1", Workspace: t.TempDir(), Receipts: dir, Instance: "b"})
	h := hello(t, rpc, "o1")
	if len(h.Lost) != 0 || len(h.ReceiptProblems) != 2 {
		t.Fatalf("hello: lost %+v, problems %q; want none and two", h.Lost, h.ReceiptProblems)
	}
	for _, name := range []string{"o1~bad.json.corrupt", "o1~big.json.corrupt"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("the unreadable receipt was not kept: %v", err)
		}
	}
	if again := hello(t, rpc, "o1"); len(again.ReceiptProblems) != 0 {
		t.Fatalf("problems reported twice: %q", again.ReceiptProblems)
	}
}

// The receipt directory never holds more than ssh.MaxRetainedReceipts files:
// writing one more evicts the oldest, and the new receipt counts them.
func TestReceiptRetentionIsBounded(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().Add(-time.Hour)
	over := ssh.MaxRetainedReceipts + 2
	for i := range over {
		seed(t, dir, "o9", fmt.Sprintf("s%03d", i), old.Add(time.Duration(i)*time.Second))
	}
	if err := endInstance(t, dir, "a", "o1"); err != nil {
		t.Fatal(err)
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	receipts := 0
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".json") {
			receipts++
		} else if e.Name() != ".lock" {
			t.Fatalf("unexpected file %s in the receipt directory", e.Name())
		}
	}
	if receipts != ssh.MaxRetainedReceipts {
		t.Fatalf("%d receipt files kept, want %d", receipts, ssh.MaxRetainedReceipts)
	}
	for i := range 3 {
		if _, err := os.Stat(filepath.Join(dir, fmt.Sprintf("o9~s%03d.json", i))); !os.IsNotExist(err) {
			t.Fatalf("the oldest receipt s%03d was kept: %v", i, err)
		}
	}
	rpc, _, _ := start(t, helper.Options{Digest: "d1", Workspace: t.TempDir(), Receipts: dir, Instance: "b"})
	h := hello(t, rpc, "o1")
	if len(h.Lost) != 1 || h.Lost[0].Evicted != 3 {
		t.Fatalf("lost %+v, want instance a with 3 evicted", h.Lost)
	}
}

// An instance that cannot write its receipt says so: Serve returns the error.
func TestUnwritableReceiptFailsServe(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err := endInstance(t, filepath.Join(file, "receipts"), "a", "o1")
	if err == nil || !strings.Contains(err.Error(), "cleanup receipt") {
		t.Fatalf("serve: %v, want the cleanup receipt failure", err)
	}
}

// Helpers ending together keep the bound: eviction and publication take the
// directory's kernel lock, so with one slot left, eight writers still leave at
// most ssh.MaxRetainedReceipts receipts. A lock file left behind does not
// block, and a dead writer's staging file is removed.
func TestConcurrentWritersKeepTheRetentionBound(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().Add(-time.Hour)
	for i := range ssh.MaxRetainedReceipts - 1 {
		seed(t, dir, "o9", fmt.Sprintf("s%03d", i), old.Add(time.Duration(i)*time.Second))
	}
	for name, mod := range map[string]time.Time{".lock": old, "o9~dead.json.tmp": old} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if !mod.IsZero() {
			if err := os.Chtimes(p, mod, mod); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Run("writers", func(t *testing.T) {
		for i := range 8 {
			t.Run(fmt.Sprint(i), func(t *testing.T) {
				t.Parallel()
				if err := endInstance(t, dir, fmt.Sprintf("w%d", i), "o1"); err != nil {
					t.Error(err)
				}
			})
		}
	})
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	kept, written := 0, 0
	names := map[string]bool{}
	for _, e := range ents {
		names[e.Name()] = true
		if strings.HasSuffix(e.Name(), ".json") {
			kept++
			if strings.HasPrefix(e.Name(), "o1~w") {
				written++
			}
		}
	}
	if kept > ssh.MaxRetainedReceipts || written != 8 {
		t.Fatalf("%d receipts kept (%d of the 8 writers), want at most %d with all 8", kept, written, ssh.MaxRetainedReceipts)
	}
	if names["o9~dead.json.tmp"] {
		t.Fatalf("left %v: want the dead writer's staging file gone", names)
	}
}

// The receipt lock excludes a holder in another process, and the kernel
// releases it when that holder dies: the helper waits, then writes its
// receipt, with no timestamp guess and no lock removed under a holder.
func TestReceiptLockOfADeadHolderIsReleased(t *testing.T) {
	// The fake is built before the minute starts. go build takes as long as the
	// host's load makes it, more than a minute during a full test run on a busy
	// host, and a minute that also covered the build had ended before the holder
	// started: the holder was stopped at once and reported as one that never
	// took the lock.
	bin := fakessh.Build(t)
	dir, marks := t.TempDir(), t.TempDir()
	mark := filepath.Join(marks, "locked")
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	var stderr testkit.Buffer
	holder, err := subprocess.Start(ctx, subprocess.Spec{Argv: []string{bin, "fake-lock", filepath.Join(dir, ".lock"), mark},
		Stderr: &stderr, Launch: sandbox.Trusted("test: a receipt lock holder that dies")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Kill(); _ = holder.Wait() })
	// The mark is the holder saying that it has the lock. A holder that has
	// exited will never write it, so the wait ends then as well, and the failure
	// says how the holder ended instead of waiting out the minute to say less.
	locked := func() bool {
		_, err := os.Stat(mark)
		return err == nil
	}
	exited := func() bool {
		select {
		case <-holder.Exited():
			return true
		default:
			return false
		}
	}
	_ = procwait.Poll(ctx, func() bool { return locked() || exited() })
	if !locked() {
		if ctx.Err() != nil {
			t.Fatalf("the holder did not take the lock within a minute of its start: %v; its standard error: %q", context.Cause(ctx), stderr.String())
		}
		t.Fatalf("the holder exited with code %d without taking the lock; its standard error: %q", holder.ExitCode(), stderr.String())
	}
	done := make(chan error, 1)
	go func() { done <- endInstance(t, dir, "a", "o1") }()
	select {
	case err := <-done:
		t.Fatalf("the helper wrote its receipt under another process's lock: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	if _, err := os.Stat(filepath.Join(dir, "o1~a.json")); !os.IsNotExist(err) {
		t.Fatalf("receipt published under another process's lock: %v", err)
	}
	if err := holder.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = holder.Wait()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "o1~a.json")); err != nil {
		t.Fatalf("no receipt after the holder died: %v", err)
	}
}
