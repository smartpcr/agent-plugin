package command_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/wave"
)

// A virus scanner or an indexer holds a new file open for a moment and refuses
// its removal meanwhile: the recording is still gone when the call returns.
func TestCommandRemovesABrieflyHeldRecording(t *testing.T) {
	runDir := t.TempDir()
	closed, held := make(chan error, 1), false
	p, err := command.New(command.Options{
		Config: command.Config{Command: stub(t), Args: []string{command.PlaceholderWAV}},
		RunDir: runDir, Plan: unconfined(),
		Run: func(_ context.Context, spec subprocess.Spec, _ subprocess.RunOptions) (subprocess.Result, error) {
			name, err := windows.UTF16PtrFromString(filepath.Join(spec.Dir, "recording.wav"))
			if err != nil {
				return subprocess.Result{}, err
			}
			h, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, 0, 0)
			if err != nil {
				return subprocess.Result{}, err
			}
			if err := os.RemoveAll(spec.Dir); err == nil {
				t.Error("the held recording could be removed: the test holds nothing")
			}
			held = true
			time.AfterFunc(100*time.Millisecond, func() { closed <- windows.CloseHandle(h) })
			r := subprocess.Result{Started: true}
			r.Stdout.Bytes = []byte("hello")
			return r, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.Transcribe(context.Background(), wave.Silence(time.Second/4), "auto")
	if err != nil || got.Text != "hello" {
		t.Errorf("Transcribe = %+v, %v", got, err)
	}
	if left, err := os.ReadDir(runDir); err != nil || len(left) != 0 {
		t.Errorf("the run directory holds %v, %v after the call", left, err)
	}
	// Only a held recording is ever closed: without one nothing would be sent.
	if !held {
		t.Fatal("the recording was never held open")
	}
	if err := <-closed; err != nil {
		t.Error(err)
	}
}
