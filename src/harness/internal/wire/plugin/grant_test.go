package plugin

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
)

func TestGateChecksEveryPluginMessage(t *testing.T) {
	g := NewGate([]Capability{
		{Name: CapToolsOffer},
		{Name: CapToolsCall, Parameters: &Parameters{Tools: []string{"read_file"}}},
		{Name: CapEventsRead, Parameters: &Parameters{Types: []string{"message"}}},
	})
	for _, c := range []struct {
		method, params string
		reason, why    string // "" is allowed
	}{
		{MethodLog, `{"level":"info","message":"x"}`, "", ""},
		{MethodToolsChanged, `{}`, "", ""},
		{MethodCallTool, `{"name":"read_file"}`, "", ""},
		{MethodCallTool, `{"name":"write_file"}`, ReasonCapabilityDenied, DenyParameterNotGranted},
		{MethodSubscribe, `{"types":["message"]}`, "", ""},
		{MethodSubscribe, `{"types":["message","tool-call"]}`, ReasonCapabilityDenied, DenyParameterNotGranted},
		{MethodUnsubscribe, `{"types":["tool-call"]}`, ReasonCapabilityDenied, DenyParameterNotGranted},
		{MethodAppendRecord, `{}`, ReasonCapabilityDenied, DenyNotGranted},
		{MethodSkillsChanged, `{}`, ReasonCapabilityDenied, DenyNotGranted},
		{MethodToolsCall, `{}`, ReasonUnknownMethod, ""},  // host to plugin only
		{MethodInitialize, `{}`, ReasonUnknownMethod, ""}, // host to plugin only
		{"host/runProgram", `{}`, ReasonUnknownMethod, ""},
		{MethodCallTool, `{"name":`, jsonrpc.ReasonInvalidParams, ""},
	} {
		err := g.Check(c.method, json.RawMessage(c.params))
		if c.reason == "" {
			if err != nil {
				t.Errorf("%s %s refused: %v", c.method, c.params, err)
			}
			continue
		}
		if err == nil || err.Reason != c.reason {
			t.Errorf("%s %s = %v, want %s", c.method, c.params, err, c.reason)
			continue
		}
		if c.why != "" && !strings.Contains(string(err.Details), `"reason":"`+c.why+`"`) {
			t.Errorf("%s %s details %s, want reason %s", c.method, c.params, err.Details, c.why)
		}
	}
	g.Close()
	if g.Granted(CapToolsOffer) {
		t.Fatal("a closed gate still grants")
	}
	if err := g.Check(MethodLog, json.RawMessage(`{}`)); err == nil || err.Reason != ReasonUnavailable {
		t.Fatalf("closed gate: %v", err)
	}
}

func TestGrantRecordIsNoWiderThanTheRequest(t *testing.T) {
	m := &Manifest{Version: "1.0.0", Capabilities: []Capability{
		{Name: CapToolsOffer},
		{Name: CapToolsCall, Parameters: &Parameters{Tools: []string{"read_file", "grep"}}},
		{Name: CapEventsRead, Parameters: &Parameters{Types: []string{"message"}}},
		{Name: CapCredentialUse, Parameters: &Parameters{Name: "github"}},
	}}
	dir, _ := filepath.Abs("source")
	good := Entry{Dir: dir, Digest: "sha256:aa", Version: "1.0.0", Grants: []Capability{
		{Name: CapToolsOffer},
		{Name: CapToolsCall, Parameters: &Parameters{Tools: []string{"grep"}}},
		{Name: CapCredentialUse, Parameters: &Parameters{Name: "github"}},
	}, Credentials: map[string]string{"github": "keyring:gh"}}
	if err := good.Validate(m, "sha256:aa"); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		edit   func(e *Entry)
		digest string
		want   string
	}{
		"moved digest":       {func(e *Entry) {}, "sha256:bb", ReasonDigestMismatch},
		"other version":      {func(e *Entry) { e.Version = "1.1.0" }, "sha256:aa", ReasonIdentityMismatch},
		"relative dir":       {func(e *Entry) { e.Dir = "source" }, "sha256:aa", ReasonManifestInvalid},
		"not requested":      {func(e *Entry) { e.Grants = append(e.Grants, Capability{Name: CapNetOutbound}) }, "sha256:aa", "does not request"},
		"unknown capability": {func(e *Entry) { e.Grants = append(e.Grants, Capability{Name: "host.everything"}) }, "sha256:aa", "is not a capability"},
		"twice":              {func(e *Entry) { e.Grants = append(e.Grants, Capability{Name: CapToolsOffer}) }, "sha256:aa", "granted twice"},
		"wider tools": {func(e *Entry) {
			e.Grants[1] = Capability{Name: CapToolsCall, Parameters: &Parameters{Tools: []string{"grep", "write_file"}}}
		}, "sha256:aa", `tool "write_file"`},
		"no tools": {func(e *Entry) { e.Grants[1] = Capability{Name: CapToolsCall} }, "sha256:aa", "names no tools"},
		"wider types": {func(e *Entry) {
			e.Grants = append(e.Grants, Capability{Name: CapEventsRead, Parameters: &Parameters{Types: []string{"message", "tool-call"}}})
		}, "sha256:aa", `event type "tool-call"`},
		"stray parameter": {func(e *Entry) {
			e.Grants[0] = Capability{Name: CapToolsOffer, Parameters: &Parameters{Tools: []string{"grep"}}}
		}, "sha256:aa", "does not take"},
		"unmapped credential": {func(e *Entry) { e.Credentials = nil }, "sha256:aa", "mapped to no reference"},
		"ungranted credential": {func(e *Entry) {
			e.Credentials = map[string]string{"github": "keyring:gh", "npm": "keyring:npm"}
		}, "sha256:aa", "credential npm is mapped"},
		"credential twice": {func(e *Entry) {
			e.Grants = append(e.Grants, Capability{Name: CapCredentialUse, Parameters: &Parameters{Name: "github"}})
		}, "sha256:aa", `credential.use for credential "github" is granted twice`},
		"unrequested credential": {func(e *Entry) {
			e.Grants = append(e.Grants, Capability{Name: CapCredentialUse, Parameters: &Parameters{Name: "aws"}})
			e.Credentials = map[string]string{"github": "keyring:gh", "aws": "keyring:aws"}
		}, "sha256:aa", `credential.use for credential "aws" is granted but the manifest does not request it`},
	} {
		e := good
		e.Grants = append([]Capability(nil), good.Grants...)
		c.edit(&e)
		err := e.Validate(m, c.digest)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

// credential.use is requested once per credential; each request is granted on its
// own, told apart by the credential's name.
func TestGrantRecordWithSeveralCredentials(t *testing.T) {
	m := &Manifest{Version: "1.0.0", Capabilities: []Capability{
		{Name: CapCredentialUse, Parameters: &Parameters{Name: "github"}},
		{Name: CapCredentialUse, Parameters: &Parameters{Name: "npm"}},
	}}
	dir, _ := filepath.Abs("source")
	use := func(name string) Capability {
		return Capability{Name: CapCredentialUse, Parameters: &Parameters{Name: name}}
	}
	for name, e := range map[string]Entry{
		"both":            {Grants: []Capability{use("github"), use("npm")}, Credentials: map[string]string{"github": "keyring:gh", "npm": "keyring:npm"}},
		"only the second": {Grants: []Capability{use("npm")}, Credentials: map[string]string{"npm": "keyring:npm"}},
	} {
		e.Dir, e.Digest, e.Version = dir, "sha256:aa", "1.0.0"
		if err := e.Validate(m, "sha256:aa"); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A gate's grant set is a snapshot: the caller changing its grants afterwards
// widens nothing.
func TestGateKeepsItsOwnCopyOfTheGrants(t *testing.T) {
	grants := []Capability{
		{Name: CapToolsCall, Parameters: &Parameters{Tools: []string{"read_file"}}},
		{Name: CapEventsRead, Parameters: &Parameters{Types: []string{"message"}}},
	}
	g := NewGate(grants)
	grants[0].Parameters.Tools[0] = "write_file"
	grants[1].Parameters.Types = append(grants[1].Parameters.Types, "tool-call")
	grants[1].Parameters = &Parameters{Types: []string{"*"}}
	if err := g.Check(MethodCallTool, json.RawMessage(`{"name":"write_file"}`)); err == nil {
		t.Error("write_file allowed after the caller rewrote its slice")
	}
	if err := g.Check(MethodCallTool, json.RawMessage(`{"name":"read_file"}`)); err != nil {
		t.Errorf("read_file: %v", err)
	}
	if err := g.Check(MethodSubscribe, json.RawMessage(`{"types":["tool-call"]}`)); err == nil {
		t.Error("tool-call allowed after the caller widened its parameters")
	}
}
