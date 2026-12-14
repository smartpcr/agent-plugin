package upstreamimport

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// refusedAs translates text as the session file name under a fresh root and
// fails unless the file is refused for want.
func refusedAs(t *testing.T, name, text string, want herr.Reason, setup func(root string)) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "up")
	path := filepath.Join(root, "s", name)
	writeFile(t, path, text)
	if setup != nil {
		setup(root)
	}
	_, err := translateFile(root, sessionFile{path: path, format: Format}, event.Default())
	var rf *refusal
	if !errors.As(err, &rf) || rf.reason != want {
		t.Fatalf("err = %v, want a %s refusal", err, want)
	}
}

// A header the importer cannot map refuses the file: not a session header, a
// bad creation time, a seeded session, an origin other than a subagent, an
// unknown field, no version, a newer format, no header at all, and a .zstd
// file that is not a Zstandard stream.
func TestHeaderRefusals(t *testing.T) {
	const ok = `"version":4,"id":"s","createdAt":"2026-01-01T00:00:00Z","isSeeded":false,"delegationDepth":0`
	cases := []struct {
		name, file, text string
		want             herr.Reason
	}{
		{"not a session", "session.v4.jsonl", `{"type":"other",` + ok + "}\n", ReasonMalformed},
		{"negative depth", "session.v4.jsonl", `{"type":"session","version":4,"id":"s","createdAt":"2026-01-01T00:00:00Z","isSeeded":false,"delegationDepth":-1}` + "\n", ReasonMalformed},
		{"bad creation time", "session.v4.jsonl", `{"type":"session","version":4,"id":"s","createdAt":"yesterday","isSeeded":false,"delegationDepth":0}` + "\n", ReasonMalformed},
		{"seeded", "session.v4.jsonl", `{"type":"session","version":4,"id":"s","createdAt":"2026-01-01T00:00:00Z","isSeeded":true,"delegationDepth":0}` + "\n", ReasonUnmapped},
		{"origin", "session.v4.jsonl", `{"type":"session",` + ok + `,"origin":"fork"}` + "\n", ReasonUnmapped},
		{"unknown field", "session.v4.jsonl", `{"type":"session",` + ok + `,"mood":1}` + "\n", ReasonUnmapped},
		{"no version", "session.v4.jsonl", `{"type":"session"}` + "\n", ReasonMalformed},
		{"newer format", "session.v4.jsonl", `{"type":"session","version":5}` + "\n", ReasonFormatUnsupported},
		{"no header", "session.v4.jsonl", "", ReasonMalformed},
		{"zstd name without a stream", "session.v4.jsonl.zstd", headerV4, ReasonMalformed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { refusedAs(t, c.file, c.text, c.want, nil) })
	}
}

// An event the translation cannot map refuses the file: each event type's
// unknown data field, a surface operation it cannot apply, a content list or
// part it cannot read, and values outside upstream's vocabulary.
func TestEventRefusals(t *testing.T) {
	start := `{"type":"turn/start","seq":0,"time":1,"data":{"turn":1}}` + "\n"
	user := func(op, data string) string {
		return `{"type":"user/message","seq":1,"time":1,"surfaceOp":` + op + `,"data":` + data + "}\n"
	}
	appendOp := `{"kind":"append"}`
	cases := []struct {
		name, events string
		want         herr.Reason
	}{
		{"no time", `{"type":"turn/start","seq":0,"data":{"turn":1}}` + "\n", ReasonMalformed},
		{"an append naming a range", start + user(`{"kind":"append","start":0}`, `{"content":[]}`), ReasonMalformed},
		{"a replace reaching the event", start + user(`{"kind":"replace","start":0,"end":1}`, `{"content":[]}`), ReasonMalformed},
		{"a replace of dropped events only", `{"type":"schedule/change","seq":0,"time":1,"data":{}}` + "\n" +
			user(`{"kind":"replace","start":0,"end":0}`, `{"content":[]}`), ReasonUnmapped},
		{"an unknown surface kind", start + user(`{"kind":"insert"}`, `{"content":[]}`), ReasonUnmapped},
		{"content not a list", start + user(appendOp, `{"content":"x"}`), ReasonMalformed},
		{"an unknown part field", start + user(appendOp, `{"content":[{"type":"text","text":"a","bold":true}]}`), ReasonUnmapped},
		{"an attachment that is no digest", start + user(appendOp, `{"content":[{"type":"image","mimeType":"image/png","attachment":"AB"}]}`), ReasonMalformed},
		{"thinking from the user", start + user(appendOp, `{"content":[{"type":"thinking","thinking":"t"}]}`), ReasonUnmapped},
		{"a user source", start + user(appendOp, `{"content":[],"source":"robot"}`), ReasonUnmapped},
		{"a user field", start + user(appendOp, `{"content":[],"mood":1}`), ReasonUnmapped},
		{"a turn end reason", start + `{"type":"turn/end","seq":1,"time":1,"data":{"turn":1,"reason":"bored"}}` + "\n", ReasonUnmapped},
		{"a turn end field", start + `{"type":"turn/end","seq":1,"time":1,"data":{"turn":1,"reason":"completed","mood":1}}` + "\n", ReasonUnmapped},
		{"a step start field", start + `{"type":"step/start","seq":1,"time":1,"data":{"turn":1,"step":1,"mood":1}}` + "\n", ReasonUnmapped},
		{"a step end field", start + `{"type":"step/end","seq":1,"time":1,"data":{"turn":1,"step":1,"mood":1}}` + "\n", ReasonUnmapped},
		{"a system field", start + `{"type":"system/message","seq":1,"time":1,"surfaceOp":{"kind":"append"},"data":{"content":"s","mood":1}}` + "\n", ReasonUnmapped},
		{"an assistant field", start + `{"type":"assistant/message","seq":1,"time":1,"surfaceOp":{"kind":"append"},"data":{"provider":"p","model":"m","content":[],"mood":1}}` + "\n", ReasonUnmapped},
		{"assistant content not a list", start + `{"type":"assistant/message","seq":1,"time":1,"surfaceOp":{"kind":"append"},"data":{"provider":"p","model":"m","content":{}}}` + "\n", ReasonMalformed},
		{"a tool call field", start + `{"type":"tool/call","seq":1,"time":1,"data":{"callId":"c","name":"n","arguments":"{}","mood":1}}` + "\n", ReasonUnmapped},
		{"a tool result field", start + `{"type":"tool/result","seq":1,"time":1,"surfaceOp":{"kind":"append"},"data":{"callId":"c","content":[],"mood":1}}` + "\n", ReasonUnmapped},
		{"tool result content not a list", start + `{"type":"tool/result","seq":1,"time":1,"surfaceOp":{"kind":"append"},"data":{"callId":"c","content":"x"}}` + "\n", ReasonMalformed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { refusedAs(t, "session.v4.jsonl", headerV4+c.events, c.want, nil) })
	}
}

// An attachment whose bytes hash to another digest than its name is missing.
func TestAttachmentOfOtherBytesIsMissing(t *testing.T) {
	digest := strings.Repeat("ab", 32)
	events := `{"type":"turn/start","seq":0,"time":1,"data":{"turn":1}}` + "\n" +
		`{"type":"user/message","seq":1,"time":1,"surfaceOp":{"kind":"append"},"data":{"content":[{"type":"image","mimeType":"image/png","attachment":"` + digest + `"}]}}` + "\n"
	refusedAs(t, "session.v4.jsonl", headerV4+events, ReasonMissingBlob, func(root string) {
		writeFile(t, filepath.Join(root, attachmentsDir, digest), "other bytes")
	})
}
