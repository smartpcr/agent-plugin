package helper_test

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh/helper"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
)

// start serves a helper over an in-memory pipe and returns the host's client.
func start(t *testing.T) (*jsonrpc.Conn, *ssh.Mux, chan error) {
	t.Helper()
	host, remote := net.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- helper.Serve(t.Context(), remote, helper.Options{Digest: "d1", Workspace: t.TempDir()})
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
