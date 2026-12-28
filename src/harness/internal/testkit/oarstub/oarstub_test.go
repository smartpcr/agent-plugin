package oarstub

import (
	"strings"
	"testing"
)

// The scripted run speaks the bridge protocol in order and records what it saw.
func TestServePlaysTheScriptedRun(t *testing.T) {
	dir := t.TempDir()
	in := `{"type":"open","runtime":"codex"}` + "\n" + `{"type":"prompt","text":"do it"}` + "\n" + `{"type":"close"}` + "\n"
	var out strings.Builder
	if err := Serve(Script{Dir: dir, Texts: []Text{{ID: "m1", Text: "done"}}}, strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	at := 0
	for _, want := range []string{`"type":"ready"`, `"type":"installation"`, `"type":"opened"`, `"text":"done"`, `"outcome":"completed"`} {
		i := strings.Index(out.String()[at:], want)
		if i < 0 {
			t.Fatalf("no %s in order in\n%s", want, out.String())
		}
		at += i
	}
	seen, ok := Read(dir)
	if !ok || !strings.Contains(string(seen.Open), "codex") || !strings.Contains(string(seen.Prompt), "do it") || seen.Hanging {
		t.Fatalf("seen %+v (%v)", seen, ok)
	}
}

// A message out of order is the host's fault and fails the stub; an input that
// ends is a closed run.
func TestServeChecksTheHost(t *testing.T) {
	for in, fails := range map[string]bool{"": false, `{"type":"prompt"}` + "\n": true, "nonsense\n": true, `{"type":"close"}` + "\n": false} {
		var out strings.Builder
		if err := Serve(Script{}, strings.NewReader(in), &out); (err != nil) != fails {
			t.Errorf("input %q: %v, want failure %v", in, err, fails)
		}
	}
}
