package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/speechstub"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// clip is the smallest file the recogniser takes for a clip: a RIFF header
// naming WAVE.
const clip = "RIFF\x04\x00\x00\x00WAVE"

// recognise runs the built recogniser with args as o says.
func recognise(t *testing.T, bin string, o speechstub.Options, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	r, err := subprocess.Run(t.Context(), subprocess.Spec{
		Argv: append([]string{bin}, args...), Env: append(subprocess.Env(os.Environ()), o.Env()...), Grace: launcher.Grace,
		Launch: sandbox.Trusted("speechstub: the test kit's speech recogniser"),
	}, subprocess.RunOptions{Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	return r.ExitCode, string(r.Stdout.Bytes), string(r.Stderr.Bytes)
}

func write(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// A call the recogniser cannot serve exits 2 with its reason on standard error,
// answers nothing and records no run, so a provider test that hands it a wrong
// file fails instead of reading the stub's text.
func TestRecogniserRefusesWhatIsNoClip(t *testing.T) {
	bin := speechstub.Build(t)
	for _, tc := range []struct {
		name   string
		args   []string
		reason string
	}{
		{"no arguments", nil, "want <wav> [language]"},
		{"missing file", []string{filepath.Join(t.TempDir(), "absent.wav")}, "absent.wav"},
		{"directory", []string{t.TempDir()}, "recogniser: read "},
		{"empty file", []string{write(t, "empty.wav", "")}, "not a RIFF/WAVE file"},
		{"header cut short", []string{write(t, "short.wav", clip[:11])}, "not a RIFF/WAVE file"},
		{"not RIFF", []string{write(t, "ogg.wav", "OggS\x04\x00\x00\x00WAVE")}, "not a RIFF/WAVE file"},
		{"RIFF but not WAVE", []string{write(t, "avi.wav", "RIFF\x04\x00\x00\x00AVI ")}, "not a RIFF/WAVE file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := filepath.Join(t.TempDir(), "record.txt")
			code, stdout, stderr := recognise(t, bin, speechstub.Options{Record: rec}, tc.args...)
			if code != 2 || stdout != "" || !strings.Contains(stderr, tc.reason) {
				t.Errorf("exit %d, stdout %q, stderr %q; want exit 2, no output and %q", code, stdout, stderr, tc.reason)
			}
			if got := speechstub.Records(t, rec); len(got) != 0 {
				t.Errorf("records %q, want none", got)
			}
		})
	}
}

// Each switch steers the answer to a clip as speechstub.Options documents.
func TestRecogniserAnswersAsTold(t *testing.T) {
	bin, wav := speechstub.Build(t), write(t, "clip.wav", clip)
	for _, tc := range []struct {
		name   string
		o      speechstub.Options
		code   int
		stdout string
		stderr string
	}{
		{"default text", speechstub.Options{}, 0, speechstub.Text + "\n", ""},
		{"text", speechstub.Options{Text: "hello world"}, 0, "hello world\n", ""},
		{"JSON", speechstub.Options{Text: `say "hi"`, JSONField: "text"}, 0, `{"text":"say \"hi\""}` + "\n", ""},
		{"blank", speechstub.Options{Blank: true}, 0, "  \n", ""},
		{"blank JSON", speechstub.Options{Blank: true, JSONField: "text"}, 0, `{"text": null}` + "\n", ""},
		{"noise before the text", speechstub.Options{Text: "hi", Noise: 5}, 0, "xxxxxhi\n", ""},
		{"slow", speechstub.Options{Text: "hi", Sleep: time.Millisecond}, 0, "hi\n", ""},
		{"failing", speechstub.Options{Exit: 7, Noise: 5}, 7, "", "recogniser: failing as told\n"},
		// The record is a side note: the answer does not depend on it.
		{"record that cannot be opened", speechstub.Options{Text: "hi", Record: t.TempDir()}, 0, "hi\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := recognise(t, bin, tc.o, wav)
			if code != tc.code || stdout != tc.stdout || stderr != tc.stderr {
				t.Errorf("exit %d, stdout %q, stderr %q; want %d, %q, %q", code, stdout, stderr, tc.code, tc.stdout, tc.stderr)
			}
		})
	}
}

// Every run on a clip appends one line, a failing one too, with the language it
// was given and the clip's size.
func TestRecogniserRecordsEachRun(t *testing.T) {
	bin, wav := speechstub.Build(t), write(t, "clip.wav", clip)
	rec := filepath.Join(t.TempDir(), "record.txt")
	recognise(t, bin, speechstub.Options{Record: rec}, wav, "en-US")
	recognise(t, bin, speechstub.Options{Record: rec, Exit: 3}, wav)

	got := speechstub.Records(t, rec)
	want := []string{
		fmt.Sprintf("transcribe %s en-US %d ", wav, len(clip)),
		fmt.Sprintf("transcribe %s  %d ", wav, len(clip)),
	}
	if len(got) != len(want) {
		t.Fatalf("records %q, want %d lines", got, len(want))
	}
	for i, prefix := range want {
		if pid, ok := strings.CutPrefix(got[i], prefix); !ok || pid == "" {
			t.Errorf("record %d is %q, want %q and a process id", i, got[i], prefix)
		}
	}
}
