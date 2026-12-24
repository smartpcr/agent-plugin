//go:build scenario

package scenarios

import (
	"strings"
	"testing"
)

// The replay model preflight of DH-E-XHOOKS-5 passes only a tree that turns the
// tools on over the scripted endpoint, whatever turns them off.
func TestXhooks5ComposedNeedsTheToolsAndTheEndpoint(t *testing.T) {
	const url = "http://127.0.0.1:9"
	route := `{"id":"route","name":"llm.deepseek","config":{"baseURL":"` + url + `"}}`
	tools := `{"id":"x.termtools:tools","name":"x.terminal.tools"}`
	group := func(state string) string { return `{"id":"x.termtools","group":true` + state + `}` }
	for _, tc := range []struct{ name, doc, want string }{
		{"on", `{"issues":[],"entries":[` + route + `,` + group("") + `,` + tools + `]}`, ""},
		{"the group off", `{"entries":[` + route + `,` + group(`,"disabled":true`) + `,` + tools + `]}`, "x.terminal.tools"},
		{"the group off by an expression", `{"entries":[` + route + `,` + group(`,"disabledExpr":"true"`) + `,` + tools + `]}`, "x.terminal.tools"},
		{"no tools", `{"entries":[` + route + `]}`, "x.terminal.tools"},
		{"another endpoint", `{"entries":[{"id":"route","config":{"baseURL":"http://127.0.0.1:8"}},` + tools + `]}`, "scripted endpoint"},
		{"issues", `{"issues":["layer.yml:3: unknown field"],"entries":[` + route + `,` + tools + `]}`, "unknown field"},
		{"no document", `dsh: usage`, "config show"},
	} {
		err := xhooks5Composed(tc.doc, url)
		if (tc.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: %v; want %q", tc.name, err, tc.want)
		}
	}
}

// The endpoint's own preflight passes the running endpoint, leaves its script
// alone, and names one that is gone.
func TestScriptedModelAnswers(t *testing.T) {
	m := startScriptedModel(t)
	m.script(scriptedCall{Name: "terminal_open"})
	if err := scriptedModelAnswers(m.URL); err != nil || m.pending() != 1 {
		t.Fatalf("a running endpoint: %v, %d calls left; want 1", err, m.pending())
	}
	if err := scriptedModelAnswers(m.URL + "/gone"); err == nil {
		t.Fatal("an endpoint that answers 404 passed")
	}
}
