//go:build scenario

package scenarios

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// cloudChain is one scenario of areas/llm.md DH-E-LLM-7 to -9: a cloud
// credential-chain component (DH-D-LLM-7 to -9) linked by its build tag, the
// TEC-3 service its preflight names, and the credential variables the tester's
// shell holds. The launcher drops credential-shaped names from the inherited
// environment, so they are passed on by name and never on a command line.
type cloudChain struct {
	id, svc, tag, input string
	creds               []string
	secrets             []string // the creds whose values are secret
	ready               func() error
	removed             func(dir string) []string // entries that empty the chain
}

// cloudPreflight is the TEC-3 preflight: the inputs, the tester's credentials
// for c.svc, and dsh built with c.tag, which becomes the run's binary.
func cloudPreflight(t *testing.T, s *scenario.S, c cloudChain) (layer, prompt string) {
	t.Helper()
	layer = writeLayer(t, m5Input(t, c.svc, c.input+"_LAYER", "a layer registering the "+c.tag+" component's route with its credentialOrigins, listing each of them under sharing.kinds.model-request.origins (P-60 (b)), and making it the default route"))
	prompt = m5Input(t, c.svc, c.input+"_PROMPT", "the prompt of DH-E-LLM-1's turn, answered with text")
	m5Preflight(t, c.svc, c.ready())
	s.Bin = dshBinary(t, c.tag)
	return layer, prompt
}

// cloudHeadless runs one headless turn on the scenario's home, the route's
// credential chain taken from env, and returns its session's log.
func cloudHeadless(t *testing.T, s *scenario.S, env []string, layer, prompt string) []protocol.Event {
	t.Helper()
	r := dshIn(t, s, 10*time.Minute, env, "--layer", layer, "headless", "--json", prompt)
	return storedHistory(t, s, s.Home, runResultLine(t, r.stdout).Session)
}

// cloudTurn checks that the turn completed on one route, with no failed
// attempt, and returns that route.
func cloudTurn(t *testing.T, evs []protocol.Event) string {
	t.Helper()
	if end := turnEnd(t, evs); end.Reason.Kind != "completed" {
		t.Fatalf("the turn ended %+v, want completed", end.Reason)
	}
	if n := len(ofType(evs, "assistant/attempt")); n != 0 || len(ofType(evs, "assistant/message")) == 0 {
		t.Fatalf("%d failed attempts and %d assistant/message, want accepted, streamed messages only", n, len(ofType(evs, "assistant/message")))
	}
	return cloudRoute(t, evs, "")
}

// cloudRoute is the one route every request/header of evs names; want, when
// set, is the route they must name (no other route is used).
func cloudRoute(t *testing.T, evs []protocol.Event, want string) string {
	t.Helper()
	for _, e := range ofType(evs, "request/header") {
		var h struct {
			Route string `json:"route"`
		}
		decode(t, e, &h)
		if want == "" {
			want = h.Route
		}
		if h.Route == "" || h.Route != want {
			t.Fatalf("request/header %d names route %q, want %q only", e.Seq, h.Route, want)
		}
	}
	if want == "" {
		t.Fatal("no request/header names a route")
	}
	return want
}

// cloudWithout runs the turn with the chain's credentials removed through a
// recording proxy, and checks it failed with llm/missing-credential on the same
// route before any connection was made.
func cloudWithout(t *testing.T, s *scenario.S, c cloudChain, layer, prompt, route string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var conns atomic.Int32
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			conns.Add(1)
			_ = conn.Close()
		}
	}()
	t.Cleanup(func() { _ = l.Close() })
	proxy := "http://" + l.Addr().String()
	env := append(c.removed(t.TempDir()), "HTTPS_PROXY="+proxy, "HTTP_PROXY="+proxy, "ALL_PROXY="+proxy, "NO_PROXY=")
	evs := cloudHeadless(t, s, env, layer, prompt)
	if end := turnEnd(t, evs); end.Reason.Kind == "completed" || len(ofType(evs, "assistant/message")) != 0 {
		t.Fatalf("without credentials the turn ended %+v with %d messages, want a failed turn", end.Reason, len(ofType(evs, "assistant/message")))
	}
	attempts := ofType(evs, "assistant/attempt")
	for _, a := range attempts {
		var st wireSettlement
		decode(t, a, &st)
		if st.Failure == nil || st.Failure.Code != "llm/missing-credential" {
			t.Fatalf("attempt %d settled %s, want llm/missing-credential", a.Seq, a.Data)
		}
	}
	if len(attempts) == 0 {
		t.Fatal("without credentials no attempt was settled")
	}
	cloudRoute(t, evs, route)
	if n := conns.Load(); n != 0 {
		t.Fatalf("without credentials %d connections were made, want none before the failure", n)
	}
}

// cloudEnv passes on the tester's credential variables that are set.
func cloudEnv(names []string) []string {
	var out []string
	for _, n := range names {
		if v := os.Getenv(n); v != "" {
			out = append(out, n+"="+v)
		}
	}
	return out
}

// cloudEmpty is an entry emptying each name.
func cloudEmpty(names []string) []string {
	out := make([]string, 0, len(names))
	for _, n := range names {
		out = append(out, n+"=")
	}
	return out
}

// cloudCleanup removes the credential material the run left in the home, the
// shared Entra token, and fails when any secret value is in a file of the home.
// The home itself is removed by scenario.Run; nothing is created in the account.
func cloudCleanup(t *testing.T, home string, c cloudChain) {
	var secrets [][]byte
	for _, n := range c.secrets {
		if v := os.Getenv(n); v != "" {
			secrets = append(secrets, []byte(v))
		}
	}
	err := filepath.WalkDir(home, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if data, rerr := os.ReadFile(path); rerr == nil {
			for _, v := range secrets {
				if bytes.Contains(data, v) {
					t.Errorf("a credential value is in %s", path)
				}
			}
		}
		if strings.HasPrefix(d.Name(), "azure-entra-") {
			return os.Remove(path)
		}
		return nil
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("cleanup of %s: %v", home, err)
	}
}

// cloudNeeds bounds each cloud scenario.
var cloudNeeds = scenario.Needs{Deadline: 45 * time.Minute}

// cloudRun is the body after the preflight: the turn with the tester's
// credentials, expire (DH-E-LLM-9 only), then the turn without them.
func cloudRun(t *testing.T, s *scenario.S, c cloudChain, layer, prompt string, expire func(*testing.T, *scenario.S, []string, string, string)) {
	t.Helper()
	env := cloudEnv(c.creds)
	route := cloudTurn(t, cloudHeadless(t, s, env, layer, prompt))
	if expire != nil {
		expire(t, s, env, layer, prompt)
	}
	cloudWithout(t, s, c, layer, prompt, route)
}

// TestBedrockTurnThroughTheAWSChain is areas/llm.md DH-E-LLM-7 (DH-D-LLM-7),
// recorded open (credential policy) at DH-S-58 step 58.1 under D-M5-3.
//
// Given dsh built with dsh_bedrock, a real AWS account with model access and
// credentials from the standard chain in the tester's shell, when the turn of
// DH-E-LLM-1 runs through llm.bedrock and then runs with the chain emptied
// (variables blank, shared files absent, instance metadata off), then the
// signed requests are accepted and streamed, and without credentials the turn
// fails with llm/missing-credential on the same route with no connection made.
//
// Inputs: DSH_SCENARIO_LLM7_LAYER, DSH_SCENARIO_LLM7_PROMPT; AWS_REGION and the
// chain's variables (keys, a profile, a web identity or a container endpoint).
// Cleanup: the home is deleted; nothing is created in the account.
//
//dsh:scenario DH-E-LLM-7
func TestBedrockTurnThroughTheAWSChain(t *testing.T) {
	creds := []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_PROFILE", "AWS_SHARED_CREDENTIALS_FILE",
		"AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_ROLE_ARN", "AWS_CONTAINER_CREDENTIALS_FULL_URI", "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI", "AWS_CONTAINER_AUTHORIZATION_TOKEN"}
	c := cloudChain{
		id: "DH-E-LLM-7", svc: "aws-account", tag: "dsh_bedrock", input: "DSH_SCENARIO_LLM7", creds: creds,
		secrets: []string{"AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"},
		ready: func() error {
			if len(cloudEnv(creds)) == 0 {
				return errors.New("no AWS credential variable is set in the tester's shell")
			}
			return nil
		},
		removed: func(dir string) []string {
			absent := filepath.Join(dir, "absent")
			return append(cloudEmpty(creds), "AWS_CONFIG_FILE="+absent, "AWS_SHARED_CREDENTIALS_FILE="+absent, "AWS_EC2_METADATA_DISABLED=true")
		},
	}
	scenario.Run(t, c.id, cloudNeeds, func(s *scenario.S) {
		layer, prompt := cloudPreflight(t, s, c)
		t.Cleanup(func() { cloudCleanup(t, s.Home, c) })
		cloudRun(t, s, c, layer, prompt, nil)
	})
}

// TestVertexTurnThroughApplicationDefaultCredentials is areas/llm.md DH-E-LLM-8
// (DH-D-LLM-8), recorded open (credential policy) at DH-S-58 step 58.1.
//
// Given dsh built with dsh_vertex, a real Google Cloud project and the
// application-default credentials file named by GOOGLE_APPLICATION_CREDENTIALS,
// when the turn of DH-E-LLM-1 runs through llm.vertex and then runs with that
// variable naming an absent file, then the authenticated requests are accepted
// and streamed, and without credentials the turn fails with
// llm/missing-credential on the same route with no connection made.
//
// Inputs: DSH_SCENARIO_LLM8_LAYER (project and location), DSH_SCENARIO_LLM8_PROMPT;
// GOOGLE_APPLICATION_CREDENTIALS. Cleanup: the home is deleted; nothing is
// created in the project.
//
//dsh:scenario DH-E-LLM-8
func TestVertexTurnThroughApplicationDefaultCredentials(t *testing.T) {
	const adc = "GOOGLE_APPLICATION_CREDENTIALS"
	c := cloudChain{
		id: "DH-E-LLM-8", svc: "gcp-project", tag: "dsh_vertex", input: "DSH_SCENARIO_LLM8", creds: []string{adc},
		ready: func() error {
			if _, err := os.Stat(os.Getenv(adc)); os.Getenv(adc) == "" || err != nil {
				return fmt.Errorf("%s names no readable credentials file: %v", adc, err)
			}
			return nil
		},
		removed: func(dir string) []string { return []string{adc + "=" + filepath.Join(dir, "absent.json")} },
	}
	scenario.Run(t, c.id, cloudNeeds, func(s *scenario.S) {
		layer, prompt := cloudPreflight(t, s, c)
		t.Cleanup(func() { cloudCleanup(t, s.Home, c) })
		cloudRun(t, s, c, layer, prompt, nil)
	})
}

// TestAzureTurnThroughEntraIdentity is areas/llm.md DH-E-LLM-9 (DH-D-LLM-9),
// recorded open (credential policy) at DH-S-58 step 58.1.
//
// Given dsh built with dsh_azure, a real Azure OpenAI deployment and an Entra
// identity in the tester's shell (tenant, client and a secret, certificate or
// federated token file), when the turn of DH-E-LLM-1 runs through
// llm.azure-entra, the shared token in the home is then made expired and two
// launcher-started dsh processes run the turn at once on that home, and the turn
// then runs with the identity removed, then the requests are accepted and
// streamed, the expired token is replaced by one new token that both processes'
// turns completed with, and without the identity the turn fails with
// llm/missing-credential on the same route with no connection made.
//
// Inputs: DSH_SCENARIO_LLM9_LAYER (endpoint, deployment, identity kind),
// DSH_SCENARIO_LLM9_PROMPT; AZURE_TENANT_ID, AZURE_CLIENT_ID and the identity's
// secret variable. Cleanup: the shared token and the home are deleted; nothing
// is created in the subscription.
//
//dsh:scenario DH-E-LLM-9
func TestAzureTurnThroughEntraIdentity(t *testing.T) {
	creds := []string{"AZURE_TENANT_ID", "AZURE_CLIENT_ID", "AZURE_CLIENT_SECRET", "AZURE_CLIENT_CERTIFICATE_PATH", "AZURE_CLIENT_CERTIFICATE_PASSWORD", "AZURE_FEDERATED_TOKEN_FILE"}
	c := cloudChain{
		id: "DH-E-LLM-9", svc: "azure-deployment", tag: "dsh_azure", input: "DSH_SCENARIO_LLM9", creds: creds,
		secrets: []string{"AZURE_CLIENT_SECRET", "AZURE_CLIENT_CERTIFICATE_PASSWORD"},
		ready: func() error {
			if os.Getenv("AZURE_TENANT_ID") == "" || os.Getenv("AZURE_CLIENT_ID") == "" || len(cloudEnv(creds[2:])) == 0 {
				return errors.New("no Entra identity (tenant, client and a secret, certificate or federated token file) in the tester's shell")
			}
			return nil
		},
		removed: func(string) []string { return cloudEmpty(creds) },
	}
	scenario.Run(t, c.id, cloudNeeds, func(s *scenario.S) {
		layer, prompt := cloudPreflight(t, s, c)
		t.Cleanup(func() { cloudCleanup(t, s.Home, c) })
		cloudRun(t, s, c, layer, prompt, azureExpireOnce)
	})
}

// azureExpireOnce makes the home's shared Entra token expired, runs the turn in
// two launcher-started processes at once, and checks both completed and the
// token was replaced by one new, unexpired token.
func azureExpireOnce(t *testing.T, s *scenario.S, env []string, layer, prompt string) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(s.Home, "*", "azure-entra-*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("shared Entra tokens in the home: %v (%v), want one", files, err)
	}
	var tok map[string]any
	data, err := os.ReadFile(files[0])
	if err == nil {
		err = json.Unmarshal(data, &tok)
	}
	if err != nil {
		t.Fatalf("the shared token %s: %v", files[0], err)
	}
	old := tok["token"]
	tok["expiresOn"] = time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	if data, err = json.Marshal(tok); err == nil {
		err = os.WriteFile(files[0], data, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	runs := make([]*launcher.Host, 2)
	errs := make([]error, 2)
	for i := range runs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runs[i], errs[i] = launcher.Run(t, 10*time.Minute, s.Program(env, "--home", s.Home, "--layer", layer, "headless", "--json", prompt))
		}()
	}
	wg.Wait()
	for i, h := range runs {
		if errs[i] != nil {
			t.Fatalf("process %d: %v\n%s", i, errs[i], h.Stderr.String())
		}
		cloudTurn(t, storedHistory(t, s, s.Home, runResultLine(t, h.Stdout.String()).Session))
	}
	var now struct {
		Token     string    `json:"token"`
		ExpiresOn time.Time `json:"expiresOn"`
	}
	if data, err = os.ReadFile(files[0]); err == nil {
		err = json.Unmarshal(data, &now)
	}
	if err != nil || now.Token == "" || now.Token == old || !now.ExpiresOn.After(time.Now()) {
		t.Fatalf("after the refresh the shared token is unchanged, empty or expired (%v)", err)
	}
}
