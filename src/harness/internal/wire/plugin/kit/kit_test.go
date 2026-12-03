package kit

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/proto"
)

// Scenario: conformance kit round trip (DH-T-EXT-3) [golden]. Every v1 fixture
// encodes to its committed golden, and the golden's bytes decode strictly into the
// protocol type and encode back to the same bytes.
func TestConformanceKitRoundTrip(t *testing.T) {
	seen := map[string]bool{}
	for _, f := range Fixtures() {
		t.Run(f.Name, func(t *testing.T) {
			if seen[f.Name] {
				t.Fatalf("fixture %s twice", f.Name)
			}
			seen[f.Name] = true
			line, err := Encode(f)
			if err != nil {
				t.Fatal(err)
			}
			name := "plugin/v1-" + f.Name
			golden.Assert(t, name, append(line, '\n'))

			want, err := os.ReadFile(golden.Path(name))
			if err != nil {
				t.Fatal(err)
			}
			want = bytes.TrimSuffix(want, []byte("\n"))
			got, err := RoundTrip(f.Method, want)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("round trip changed the bytes:\n got %s\nwant %s", got, want)
			}
		})
	}
}

func TestRoundTripRefusesWhatIsNotTheProtocol(t *testing.T) {
	for name, c := range map[string]struct{ method, line string }{
		"unknown field":                {plugin.MethodSubscribe, `{"jsonrpc":"2.0","id":1,"method":"host/subscribe","params":{"types":["message"],"all":true}}`},
		"wrong type":                   {plugin.MethodSubscribe, `{"jsonrpc":"2.0","id":1,"method":"host/subscribe","params":{"types":"message"}}`},
		"other method":                 {plugin.MethodPing, `{"jsonrpc":"2.0","id":1,"method":"host/subscribe","params":{"types":[]}}`},
		"not a v1 method":              {"host/everything", `{"jsonrpc":"2.0","id":1,"method":"host/everything"}`},
		"ping as a notification":       {plugin.MethodPing, `{"jsonrpc":"2.0","method":"ping","params":{}}`},
		"initialized as a request":     {plugin.MethodInitialized, `{"jsonrpc":"2.0","id":1,"method":"initialized","params":{}}`},
		"a result to a notification":   {plugin.MethodLog, `{"jsonrpc":"2.0","id":1,"result":{}}`},
		"an error to a notification":   {plugin.MethodInitialized, `{"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":"no","data":{"code":"plugin/unavailable"}}}`},
		"tools/call as a notification": {plugin.MethodToolsCall, `{"jsonrpc":"2.0","method":"tools/call","params":{"callId":"c","name":"echo","session":"s","agent":"a"}}`},
	} {
		if _, err := RoundTrip(c.method, []byte(c.line)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The protocol's JSON Schema, derived from the message types, equals the
// committed one: a type change is a reviewed re-record.
func TestProtocolSchemaIsFresh(t *testing.T) {
	doc, err := proto.Schema()
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "plugin/v1-schema", doc)
	if !strings.Contains(string(doc), `"host/subscribe"`) {
		t.Fatal("the schema lacks host/subscribe")
	}
}
