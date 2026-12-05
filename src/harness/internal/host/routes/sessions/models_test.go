package sessions_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
)

type listedModels struct {
	Default string `json:"default"`
	Models  []struct {
		ID            string `json:"id"`
		DisplayName   string `json:"displayName"`
		Model         string `json:"model"`
		Wire          string `json:"wire"`
		ContextWindow int    `json:"contextWindow"`
		Images        bool   `json:"images"`
	} `json:"models"`
}

// H-5: the model list equals the catalogue, in its order and with its default,
// and PUT /sessions/{sid}/model takes a catalogue id exactly: an unknown or
// inexact id is 400 naming the id and records nothing; the picker's value (the
// id alone in model) records the entry's route and model.
func TestModelRoutesServeTheCatalogue(t *testing.T) {
	cat := must(llm.NewCatalogue("vendor/model-a",
		llm.Entry{ID: "vendor/model-a", Route: route, Model: model.ModelName, Wire: llm.WireAnthropic, DisplayName: "Model A", ContextWindow: 200000,
			Images: llm.ImageBudget{MaxImages: 1, MaxBytes: 1 << 20, MaxEdge: 1000}},
		llm.Entry{ID: "vendor/model-b", Route: route, Model: "other", Wire: llm.WireOpenAIChat, DisplayName: "Model B", ContextWindow: 8000}))
	h := newRigWith(t, filepath.Join(t.TempDir(), "dsh.db"), true, cat)

	code, body := fetch(t, h, "/models")
	if code != http.StatusOK {
		t.Fatalf("GET /models: %d %s", code, body)
	}
	var got listedModels
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("GET /models: %v in %s", err, body)
	}
	es := cat.Entries()
	if got.Default != "vendor/model-a" || len(got.Models) != len(es) {
		t.Fatalf("GET /models = %+v, want the catalogue %v", got, cat.IDs())
	}
	for i, e := range es {
		m := got.Models[i]
		if m.ID != string(e.ID) || m.DisplayName != e.DisplayName || m.Model != e.Model || m.Wire != string(e.Wire) ||
			m.ContextWindow != e.ContextWindow || m.Images != e.Images.Accepts() {
			t.Errorf("model %d = %+v, want %+v", i, m, e)
		}
	}

	c := must(h.cmds.Create(bg, conversation.CreateRequest{Workspace: t.TempDir(), Preset: "test-preset"}))
	path := "/sessions/" + string(c.Session) + "/model"
	for _, f := range []url.Values{
		{"model": {"vendor/model-"}},
		{"route": {"VENDOR/model-a"}, "model": {model.ModelName}},
		{"route": {"vendor/model-a"}, "model": {"other"}},
	} {
		id := f.Get("route")
		if id == "" {
			id = f.Get("model")
		}
		code, body := send(t, h, http.MethodPut, path, f, false)
		var p struct{ Code, Detail string }
		_ = json.Unmarshal([]byte(body), &p)
		if code != http.StatusBadRequest || p.Code != "web/bad-request" || !strings.Contains(p.Detail, strconv.Quote(id)) {
			t.Errorf("PUT model %v: %d %s, want 400 naming %q", f, code, body, id)
		}
	}
	if cont := must(h.cmds.Continuation(bg, c.Session)); cont.Model.Model == "other" {
		t.Errorf("a refused selection was recorded: %+v", cont.Model)
	}
	if code, body := send(t, h, http.MethodPut, path, url.Values{"model": {"vendor/model-b"}}, false); code != http.StatusOK {
		t.Fatalf("PUT model vendor/model-b: %d %s", code, body)
	}
	if cont := must(h.cmds.Continuation(bg, c.Session)); cont.Model.Route != route || cont.Model.Model != "other" {
		t.Errorf("selection after PUT = %+v, want %s other", cont.Model, route)
	}
	// The picker's effort field rides with the model (DH-D-UICHAT-7).
	if code, body := send(t, h, http.MethodPut, path, url.Values{"model": {"vendor/model-a"}, "effort": {"high"}}, false); code != http.StatusOK {
		t.Fatalf("PUT model vendor/model-a with effort: %d %s", code, body)
	}
	if cont := must(h.cmds.Continuation(bg, c.Session)); cont.Model.Model != model.ModelName || cont.Model.Controls.Effort != "high" {
		t.Errorf("selection after PUT with effort = %+v, want %s at high", cont.Model, model.ModelName)
	}
	// An effort the model does not take is refused before anything is recorded.
	code, body = send(t, h, http.MethodPut, path, url.Values{"model": {"vendor/model-a"}, "effort": {"extreme"}}, false)
	var refused struct{ Detail string }
	if _ = json.Unmarshal([]byte(body), &refused); code != http.StatusUnprocessableEntity || !strings.Contains(refused.Detail, strconv.Quote("extreme")) {
		t.Errorf("PUT model vendor/model-a with effort extreme: %d %s, want 422 naming the effort", code, body)
	}
	if cont := must(h.cmds.Continuation(bg, c.Session)); cont.Model.Controls.Effort != "high" {
		t.Errorf("a refused effort was recorded: %+v", cont.Model)
	}
}

// Without the model catalogue the list is empty and has no default.
func TestModelListWithoutACatalogueIsEmpty(t *testing.T) {
	h := bareHost(t)
	code, body := fetch(t, h, "/models")
	var got listedModels
	if code != http.StatusOK || json.Unmarshal([]byte(body), &got) != nil || got.Default != "" || got.Models == nil || len(got.Models) != 0 {
		t.Fatalf("GET /models without a catalogue: %d %s, want an empty list", code, body)
	}
}
