//go:build testhook

package scenariodriver

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
	"github.com/smartpcr/agent-plugin/src/sdk/sdk"
)

// TestHuman2SessionCreatesOnTheSDKCarrier (DH-E-HUMAN-2 smoke): on a home
// provisioned as human2-sdk provisions it (Human2Layers, with the route's
// client pointed at the stand-in so no sign-in is needed), a testhook
// `dsh --profile sdk` creates the session Human2Create describes; the
// read-only preset the driver once named is refused permission/unavailable,
// since the SDK carrier serves no presets.
func TestHuman2SessionCreatesOnTheSDKCarrier(t *testing.T) {
	const model = "claude-sonnet-4-5"
	bin := dshbin.Path(t, "testhook")
	program := dshbin.Program(t, "./internal/testkit/claudestandin/cmd/claude-standin", "e2e")
	home := temphome.New(t).Root()
	if err := WriteHuman2Layers(home, model, filepath.Join(t.TempDir(), "marks")); err != nil {
		t.Fatal(err)
	}
	user := profile.UserLayerPath(home)
	data, err := os.ReadFile(user)
	if err != nil {
		t.Fatal(err)
	}
	q, _ := json.Marshal(program)
	const at = "name: llm.claude-code\n      config:\n"
	if !strings.Contains(string(data), at) {
		t.Fatalf("the user layer has no llm.claude-code config:\n%s", data)
	}
	text := strings.Replace(string(data), at, at+"        program: "+string(q)+"\n", 1)
	if err := os.WriteFile(user, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var stderr lockedBuffer
	h, err := sdk.Start(ctx, sdk.Options{Bin: bin, Home: home, Stderr: &stderr,
		ClientInfo: protocol.Implementation{Name: "human2-smoke", Version: "1"}})
	if err != nil {
		t.Fatalf("start: %v\nstderr:\n%s", err, stderr.String())
	}
	defer func() { _ = h.Close(context.WithoutCancel(ctx)) }()
	route := &protocol.ModelRoute{Provider: "claude-code", Model: model}
	s, err := h.Create(ctx, Human2Create(t.TempDir(), route))
	if err != nil || s.ID == "" {
		t.Fatalf("Create(Human2Create) = %v, %v\nstderr:\n%s", s, err, stderr.String())
	}
	preset := Human2Create(t.TempDir(), route)
	preset.PermissionMode = "read-only"
	if _, err := h.Create(ctx, preset); err == nil || !strings.Contains(err.Error(), "permission/unavailable") {
		t.Errorf("Create with read-only = %v, want permission/unavailable", err)
	}
}

// lockedBuffer is a bytes.Buffer safe for the child's writer and the test.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}
