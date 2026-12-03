package helper_test

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh/helper"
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
	go func() {
		done <- helper.Serve(t.Context(), remote, opt)
	}()
	mux, ctl, err := ssh.ClientMux(host, ssh.MuxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mux.Close() })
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

// An instance whose channel ends writes a cleanup receipt; the next instance's
// hello reports it once, at most ssh.MaxLostReceipts at a time, drops what it
// cannot read and never reports its own.
func TestLostInstanceReceiptsAreReportedOnce(t *testing.T) {
	dir := t.TempDir()
	ctx := t.Context()
	rpc, mux, done := start(t, helper.Options{Digest: "d1", Workspace: t.TempDir(), Receipts: dir, Instance: "a"})
	if err := rpc.Call(ctx, ssh.MethodHello, ssh.HelloParams{Protocol: ssh.Protocol}, nil); err != nil {
		t.Fatal(err)
	}
	_ = mux.Close()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the helper outlived its channel")
	}
	for i := range 40 {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("z%02d.json", i)), fmt.Appendf(nil, `{"instance":"z%02d","why":"lease-lapsed","clean":true}`, i), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "bad.json"), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.json"), []byte(`{"instance":"b"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	rpc, _, _ = start(t, helper.Options{Digest: "d1", Workspace: t.TempDir(), Receipts: dir, Instance: "b"})
	var h ssh.HelloResult
	if err := rpc.Call(ctx, ssh.MethodHello, ssh.HelloParams{Protocol: ssh.Protocol}, &h); err != nil {
		t.Fatal(err)
	}
	if len(h.Lost) != ssh.MaxLostReceipts {
		t.Fatalf("first hello reported %d receipts, want %d", len(h.Lost), ssh.MaxLostReceipts)
	}
	if r := h.Lost[0]; r.Instance != "a" || r.Why != "channel-ended" || !r.Clean || r.Ended.IsZero() {
		t.Fatalf("the lost instance's receipt is %+v", r)
	}
	for _, r := range h.Lost {
		if r.Instance == "b" {
			t.Fatal("hello reported its own instance")
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "bad.json")); !os.IsNotExist(err) {
		t.Fatalf("the unreadable receipt was kept: %v", err)
	}
	var again ssh.HelloResult
	if err := rpc.Call(ctx, ssh.MethodHello, ssh.HelloParams{Protocol: ssh.Protocol}, &again); err != nil {
		t.Fatal(err)
	}
	if want := 41 - ssh.MaxLostReceipts; len(again.Lost) != want {
		t.Fatalf("second hello reported %d receipts, want %d", len(again.Lost), want)
	}
}
