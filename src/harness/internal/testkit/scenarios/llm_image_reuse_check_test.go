//go:build scenario

package scenarios

import (
	"strings"
	"testing"
)

// DH-E-LLM-6 passes only when the image is uploaded once, both turns reference
// its file id and never send it inline, and every request carries the route's
// one key and no cookie.
func TestLLM6CheckBindsTheUploadAndTheKey(t *testing.T) {
	const key, inline = "k-1", "iVBORw0KGgo"
	up := llm6Exchange{Method: "POST", Path: "/anthropic/v1/files", Key: key, Status: 200, Response: []byte(`{"id":"file-7"}`)}
	model := func(body string) llm6Exchange {
		return llm6Exchange{Method: "POST", Path: "/anthropic/v1/messages", Key: key, Body: []byte(body)}
	}
	ref := model(`{"messages":[{"content":[{"type":"image","source":{"type":"file","file_id":"file-7"}}]}]}`)
	for _, c := range []struct {
		name  string
		ex    []llm6Exchange
		first int
		want  string
	}{
		{"uploaded once and reused", []llm6Exchange{up, ref, ref}, 2, ""},
		{"uploaded again in turn 2", []llm6Exchange{up, ref, up, ref}, 2, "uploaded 2 times"},
		{"never uploaded", []llm6Exchange{model(inline), model(inline)}, 1, "uploaded 0 times"},
		{"inline in turn 2", []llm6Exchange{up, ref, model(`"file-7" ` + inline)}, 2, "turn 2: model request /anthropic/v1/messages sends the image inline"},
		{"turn 2 sent nothing", []llm6Exchange{up, ref}, 2, "turn 2 sent no model request"},
		{"a different key", []llm6Exchange{up, ref, func() llm6Exchange { e := ref; e.Key = "k-2"; return e }()}, 2, "different credential"},
		{"a second credential header", []llm6Exchange{up, ref, func() llm6Exchange { e := ref; e.Authorization = "Bearer grant"; return e }()}, 2, "carries an Authorization header"},
		{"a cookie", []llm6Exchange{up, ref, func() llm6Exchange { e := ref; e.Cookie = true; return e }()}, 2, "carries a cookie"},
		{"no credential", []llm6Exchange{up, ref, func() llm6Exchange { e := ref; e.Key = ""; return e }()}, 2, "no x-api-key"},
		{"upload refused", []llm6Exchange{func() llm6Exchange { e := up; e.Status = 400; return e }(), ref, ref}, 2, "answered 400 with no file id"},
	} {
		id, errs := llm6Check(c.ex, c.first, inline)
		got := strings.Join(errs, "\n")
		switch {
		case c.want == "" && (len(errs) > 0 || id != "file-7"):
			t.Errorf("%s: llm6Check = %q, %q; want file-7 and no error", c.name, id, errs)
		case c.want != "" && !strings.Contains(got, c.want):
			t.Errorf("%s: llm6Check errors %q; want one containing %q", c.name, errs, c.want)
		}
	}
}
