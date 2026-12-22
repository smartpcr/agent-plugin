//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/archtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/cloudcred"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Stage 4.2 "Bedrock Vertex and Azure Entra Providers". The provider packages
// compile only under their build tags, so the behavioural scenarios run the
// stage's named tests in a `go test -json` child under those tags and require
// each to pass, not skip. The untagged gate, archtest graph and cloudcred fake
// are checked in process. The lane-proof scenarios are in the _lanes_test.go
// file beside this one.

const m5bvFeature = "cloud_platform_model_credentials_bedrock_vertex_and_azure_entra_providers.feature"

// m5bvT is the suite's test, for the cloudcred fake's cleanup.
var m5bvT *testing.T

type m5bvState struct {
	runs   []m5bvGoRun
	notes  []string
	gate   *sharing.Gate
	origin string
	stop   func()
	live   *m5bvLive
	e      string
}

func (s *m5bvState) dispose() {
	if s.stop != nil {
		s.stop()
	}
}

// m5bvGoRun is one `go test -json` child: its command, exit status, output, and
// the last action of each test it reported.
type m5bvGoRun struct {
	cmd    string
	code   int
	out    string
	action map[string]string
}

// m5bvGoTest runs `go test -count=1 -json -v` for the tests named by run in pkgs
// of the harness module under tags.
func m5bvGoTest(tags, run string, pkgs ...string) (m5bvGoRun, error) {
	goTool, err := m5arGoTool()
	if err != nil {
		return m5bvGoRun{}, err
	}
	root, err := m5arModuleRoot()
	if err != nil {
		return m5bvGoRun{}, err
	}
	args := []string{"test", "-count=1", "-json", "-v", "-timeout", "20m", "-tags=" + tags, "-run", run}
	args = append(args, pkgs...)
	stdout, stderr, code, err := m5arRun(root, goTool, args...)
	r := m5bvGoRun{cmd: "go " + strings.Join(args, " "), code: code, out: stdout + stderr, action: map[string]string{}}
	if err != nil {
		return r, err
	}
	sc := bufio.NewScanner(strings.NewReader(stdout))
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		var ev struct{ Action, Package, Test string }
		if json.Unmarshal(sc.Bytes(), &ev) != nil || ev.Test == "" {
			continue
		}
		switch ev.Action {
		case "pass", "fail", "skip":
			r.action[ev.Package+" "+ev.Test] = ev.Action
		}
	}
	return r, nil
}

// m5bvRequire runs the tests and requires each named test (a top-level name, or
// a subtest path) of pkg to pass, nothing to fail or skip, and exit 0.
func (s *m5bvState) m5bvRequire(tags, pkg string, tests ...string) error {
	pat := make([]string, len(tests))
	for i, t := range tests {
		pat[i] = regexp.QuoteMeta(strings.SplitN(t, "/", 2)[0])
	}
	r, err := m5bvGoTest(tags, "^("+strings.Join(pat, "|")+")$", "./"+pkg)
	s.runs = append(s.runs, r)
	if err != nil {
		return err
	}
	var bad []string
	for k, a := range r.action {
		if a != "pass" {
			bad = append(bad, k+" "+a)
		}
	}
	full := "github.com/smartpcr/agent-plugin/src/harness/" + pkg
	for _, t := range tests {
		if got := r.action[full+" "+strings.ReplaceAll(t, " ", "_")]; got != "pass" {
			bad = append(bad, fmt.Sprintf("%s %s: %q, want pass", full, t, got))
		}
	}
	if r.code != 0 {
		bad = append(bad, fmt.Sprintf("exit %d", r.code))
	}
	if len(bad) > 0 {
		slices.Sort(bad)
		return fmt.Errorf("%s:\n%s\n%s", r.cmd, strings.Join(bad, "\n"), m5bvTail(r.out, 40))
	}
	return nil
}

func m5bvTail(s string, n int) string {
	l := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(l) > n {
		l = l[len(l)-n:]
	}
	return strings.Join(l, "\n")
}

// --- Bedrock SigV4 ---

func (s *m5bvState) fakeVerifiesSigV4() error {
	cc := cloudcred.New(m5bvT, cloudcred.Options{Region: "eu-west-1", Reply: "scripted reply"})
	resp, err := http.Get(cc.URL() + "/ecs/credentials")
	if err != nil {
		return err
	}
	var doc map[string]string
	err = json.NewDecoder(resp.Body).Decode(&doc)
	resp.Body.Close()
	if err != nil {
		return err
	}
	c := cloudcred.Credentials{AccessKeyID: doc["AccessKeyId"], SecretAccessKey: doc["SecretAccessKey"], SessionToken: doc["Token"]}
	if c != cc.Credentials() {
		return fmt.Errorf("the chain's container credentials %+v are not the issued ones", c)
	}
	body := []byte(`{"anthropic_version":"bedrock-2023-05-31","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`)
	send := func(signBody []byte) (*http.Response, error) {
		r, err := http.NewRequest(http.MethodPost, cc.URL()+"/model/"+url.PathEscape("anthropic.claude-3-haiku")+"/invoke-with-response-stream", bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		r.Header.Set("Content-Type", "application/json")
		cloudcred.Sign(r, signBody, c, "eu-west-1", cloudcred.BedrockService, time.Now())
		return http.DefaultClient.Do(r)
	}
	bad, err := send(bytes.Replace(body, []byte(`"hi"`), []byte(`"ho"`), 1))
	if err != nil {
		return err
	}
	io.Copy(io.Discard, bad.Body)
	bad.Body.Close()
	if bad.StatusCode != http.StatusForbidden || bad.Header.Get("x-amzn-ErrorType") != "InvalidSignatureException" {
		return fmt.Errorf("a tampered signature got %d %s, want 403 InvalidSignatureException", bad.StatusCode, bad.Header.Get("x-amzn-ErrorType"))
	}
	ok, err := send(body)
	if err != nil {
		return err
	}
	defer ok.Body.Close()
	if ok.StatusCode != http.StatusOK || ok.Header.Get("Content-Type") != "application/vnd.amazon.eventstream" {
		b, _ := io.ReadAll(ok.Body)
		return fmt.Errorf("a chain-signed request got %d %s: %s", ok.StatusCode, ok.Header.Get("Content-Type"), b)
	}
	text, err := m5bvEventText(ok.Body)
	if err != nil {
		return err
	}
	if text != "scripted reply" {
		return fmt.Errorf("the fake's stream text is %q, want %q", text, "scripted reply")
	}
	if n := cc.Requests(cloudcred.Bedrock); n != 2 {
		return fmt.Errorf("the fake counted %d Bedrock requests, want 2", n)
	}
	return nil
}

// m5bvEventText joins the delta text of an eventstream of Bedrock chunk events.
func m5bvEventText(r io.Reader) (string, error) {
	var text strings.Builder
	for {
		var prelude [12]byte
		if _, err := io.ReadFull(r, prelude[:]); err == io.EOF {
			return text.String(), nil
		} else if err != nil {
			return "", err
		}
		total, hlen := binary.BigEndian.Uint32(prelude[0:4]), binary.BigEndian.Uint32(prelude[4:8])
		if total < 16+hlen {
			return "", fmt.Errorf("eventstream frame of %d bytes with %d header bytes", total, hlen)
		}
		rest := make([]byte, total-12)
		if _, err := io.ReadFull(r, rest); err != nil {
			return "", err
		}
		payload := rest[hlen : len(rest)-4]
		var wrap struct{ Bytes []byte }
		var ev struct{ Delta struct{ Text string } }
		if err := json.Unmarshal(payload, &wrap); err != nil {
			return "", err
		}
		if err := json.Unmarshal(wrap.Bytes, &ev); err != nil {
			return "", err
		}
		text.WriteString(ev.Delta.Text)
	}
}

func (s *m5bvState) bedrockTurn() error {
	return s.m5bvRequire("dsh_bedrock", "internal/llm/provider/bedrock", "TestSignedTurnWithChainCredentials")
}

func (s *m5bvState) bedrockAccepted() error {
	return s.m5bvRequire("", "internal/testkit/cloudcred", "TestBedrockAcceptsChainCredentialsAndStreamsTheReply", "TestBedrockRejectsAnInvalidSignature")
}

// --- missing credential ---

func (s *m5bvState) emptyChain() error {
	return m5bvSourceHas("internal/llm/provider/vertex/vertex_test.go", "func TestMissingCredentialFailsBeforeIO", "llm/missing-credential")
}

func (s *m5bvState) vertexTurnStarts() error {
	return s.m5bvRequire("dsh_vertex", "internal/llm/provider/vertex", "TestMissingCredentialFailsBeforeIO", "TestMissingCredentialFailsBeforeIO/empty token source", "TestMissingCredentialFailsBeforeIO/no ADC file")
}

func (s *m5bvState) missingBeforeIO() error {
	if err := s.m5bvRequire("dsh_bedrock", "internal/llm/provider/bedrock", "TestMissingCredentialFailsBeforeIO"); err != nil {
		return err
	}
	return s.m5bvRequire("dsh_azure", "internal/llm/provider/azureentra", "TestMissingCredentialBeforeIO")
}

// m5bvSourceHas requires the harness file to hold each of want.
func m5bvSourceHas(rel string, want ...string) error {
	root, err := m5arModuleRoot()
	if err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return err
	}
	for _, w := range want {
		if !strings.Contains(string(b), w) {
			return fmt.Errorf("%s does not hold %q", rel, w)
		}
	}
	return nil
}

// --- Entra across processes ---

func (s *m5bvState) twoProcesses() error {
	if err := m5bvSourceHas("internal/boot/builtin/cloud_azure_release_test.go", "//go:build dsh_azure", "func TestReleaseEntraRefreshOnceAcrossDshProcesses"); err != nil {
		return err
	}
	return s.m5bvRequire("", "internal/testkit/cloudcred", "TestEntraIssuesExpiringTokensAndCountsRequests")
}

func (s *m5bvState) bothRefresh() error {
	return s.m5bvRequire("dsh_azure", "internal/boot/builtin", "TestReleaseEntraRefreshOnceAcrossDshProcesses")
}

// oneTokenRequest requires the cross-process test that passed in the When step
// to still assert that cloudcred's authority saw one token request and that
// both processes' model requests carried that one issued token.
func (s *m5bvState) oneTokenRequest() error {
	const test = "github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin TestReleaseEntraRefreshOnceAcrossDshProcesses"
	if len(s.runs) == 0 {
		return errors.New("the cross-process Entra test was not run")
	}
	if r := s.runs[len(s.runs)-1]; r.code != 0 || r.action[test] != "pass" {
		return fmt.Errorf("the cross-process Entra test did not pass (exit %d, %q)", r.code, r.action[test])
	}
	return m5bvSourceHas("internal/boot/builtin/cloud_azure_release_test.go",
		"issued := cc.EntraTokens()",
		"n := cc.Requests(cloudcred.Entra); n != 1 || len(issued) != 1",
		"len(bearers) != 2 || bearers[0] != issued[0] || bearers[1] != issued[0]",
		"want one token used by both processes")
}

// --- egress ---

func (s *m5bvState) egressFakes() error {
	return s.m5bvRequire("", "internal/testkit/cloudcred", "TestChainSendsCredentialRequestsThroughObservedPermits")
}

func (s *m5bvState) oneTurnEachRoute() error {
	if err := s.m5bvRequire("dsh_bedrock", "internal/llm/provider/bedrock", "TestSignedTurnWithChainCredentials"); err != nil {
		return err
	}
	if err := s.m5bvRequire("dsh_vertex", "internal/llm/provider/vertex", "TestServiceAccountJWTExchange"); err != nil {
		return err
	}
	return s.m5bvRequire("dsh_azure", "internal/llm/provider/azureentra", "TestEntraTurn")
}

func (s *m5bvState) everyRequestObserved() error {
	return s.m5bvRequire("dsh_azure", "internal/llm/provider/azureentra", "TestCredentialOutsideEgressRefused")
}

// --- refused before I/O ---

func (s *m5bvState) observeHook() error {
	return m5bvSourceHas("internal/llm/provider/bedrock/bedrock_test.go", "func TestUnlistedSTSOriginRefusedBeforeIO", "Observe")
}

func (s *m5bvState) refusedTurns() error {
	if err := s.m5bvRequire("dsh_bedrock", "internal/llm/provider/bedrock", "TestUnlistedSTSOriginRefusedBeforeIO"); err != nil {
		return err
	}
	return s.m5bvRequire("dsh_vertex", "internal/llm/provider/vertex", "TestMetadataSourceRefusedBeforeIO")
}

func (s *m5bvState) refusedNoRequests() error {
	if err := m5bvSourceHas("internal/llm/provider/bedrock/bedrock_test.go", "ReasonOriginNotAllowed"); err != nil {
		return err
	}
	return m5bvSourceHas("internal/llm/provider/vertex/vertex_test.go", "func TestMetadataSourceRefusedBeforeIO", "GCE_METADATA_HOST")
}

// --- the gate's listed origins ---

func (s *m5bvState) gateWithOrigin() error {
	srv := httptest.NewServer(http.NotFoundHandler())
	s.stop = srv.Close
	s.origin = srv.URL
	s.gate = sharing.New(s.m5bvCfg(true, "http://127.0.0.1:9/model", s.origin), nil)
	return nil
}

func (s *m5bvState) m5bvCfg(enabled bool, endpoint string, origins ...string) sharing.Config {
	return sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.ModelRequest: {Enabled: enabled, Endpoint: endpoint, Origins: origins}}}
}

func (s *m5bvState) permitsAsked() error {
	ctx := context.Background()
	g, o := s.gate, s.origin
	var bad []string
	ask := func(what string) *sharing.Permit {
		p, err := g.PermitTo(ctx, sharing.ModelRequest, o)
		if err != nil || p.Destination() != o || p.DataKind() != sharing.ModelRequest {
			bad = append(bad, fmt.Sprintf("%s: PermitTo(listed) = %v, %v; want a model-request permit to %s", what, p, err, o))
			return nil
		}
		return p
	}
	refused := func(what string, k sharing.Kind, origin string, want herr.Reason) {
		if _, err := g.PermitTo(ctx, k, origin); herr.Kind(err) != want {
			bad = append(bad, fmt.Sprintf("%s: PermitTo(%s, %s) err = %v, want %s", what, k, origin, err, want))
		}
	}
	ended := func(what string, p *sharing.Permit, want bool) {
		if p != nil && (p.Context().Err() != nil) != want {
			bad = append(bad, fmt.Sprintf("%s: permit ended = %v, want %v (cause %v)", what, !want, want, context.Cause(p.Context())))
		}
	}
	p := ask("listed")
	refused("unlisted", sharing.ModelRequest, "http://127.0.0.1:1", sharing.ReasonOriginNotAllowed)
	g.Configure(s.m5bvCfg(true, "http://127.0.0.1:10/model", o))
	ended("endpoint change", p, false)
	g.Configure(s.m5bvCfg(true, "http://127.0.0.1:10/model"))
	ended("origin dropped", p, true)
	if p != nil && herr.Kind(context.Cause(p.Context())) != sharing.ReasonWithdrawn {
		bad = append(bad, fmt.Sprintf("origin dropped: cause %v, want %s", context.Cause(p.Context()), sharing.ReasonWithdrawn))
	}
	refused("after the drop", sharing.ModelRequest, o, sharing.ReasonOriginNotAllowed)
	g.Configure(s.m5bvCfg(true, "http://127.0.0.1:10/model", o))
	p = ask("listed again")
	g.Configure(s.m5bvCfg(false, "http://127.0.0.1:10/model", o))
	ended("kind disabled", p, true)
	refused("kind disabled", sharing.ModelRequest, o, sharing.ReasonDisabled)
	g.Configure(s.m5bvCfg(true, "http://127.0.0.1:10/model", o))
	p = ask("enabled again")
	g.SetOff(true)
	ended("off-switch", p, true)
	refused("off-switch", sharing.ModelRequest, o, sharing.ReasonOff)
	g.SetOff(false)
	ask("off-switch cleared")
	refused("mcp", sharing.MCP, o, sharing.ReasonNotPerOrigin)
	s.notes = bad
	return nil
}

func (s *m5bvState) permitsHeld() error {
	if len(s.notes) > 0 {
		return errors.New("the gate's permits:\n" + strings.Join(s.notes, "\n"))
	}
	if err := s.m5bvRequire("", "internal/host/sharing", "TestWebFetchPermitPerOrigin", "TestModelRequestCredentialOrigins"); err != nil {
		return err
	}
	sq, err := m5bvSquash()
	if err != nil {
		return err
	}
	const f = "src/harness/internal/host/sharing/sharing_test.go"
	before, err := m5arGit("show", sq+"^:"+f)
	if err != nil {
		return err
	}
	after, err := m5arGit("show", sq+":"+f)
	if err != nil {
		return err
	}
	b, a := m5bvFunc(before, "TestWebFetchPermitPerOrigin"), m5bvFunc(after, "TestWebFetchPermitPerOrigin")
	if b == "" || b != a {
		return fmt.Errorf("TestWebFetchPermitPerOrigin changed in the stage's squash %s (before %d bytes, after %d)", sq[:8], len(b), len(a))
	}
	return nil
}

// m5bvSquash is the stage's one squash commit on origin/main. It fetches main
// first: scenario 6 can run before m5bvGitCheckout, the other fetch of main.
func m5bvSquash() (string, error) {
	if _, err := m5arGit("fetch", "--quiet", "--no-tags", "origin", "+refs/heads/main:refs/remotes/origin/main"); err != nil {
		return "", err
	}
	out, err := m5arGit("log", "origin/main", "--format=%H", "--fixed-strings", "--grep", "[impl] Bedrock Vertex and Azure Entra Providers")
	if err != nil {
		return "", err
	}
	if l := strings.Fields(out); len(l) != 1 {
		return "", fmt.Errorf("the stage's squash on origin/main: %q, want one hash", out)
	}
	return strings.TrimSpace(out), nil
}

// m5bvFunc is the source of the top-level func name in src, through its closing brace.
func m5bvFunc(src, name string) string {
	src = strings.ReplaceAll(src, "\r\n", "\n")
	i := strings.Index(src, "\nfunc "+name+"(")
	if i < 0 {
		return ""
	}
	j := strings.Index(src[i:], "\n}\n")
	if j < 0 {
		return ""
	}
	return src[i : i+j+3]
}

// --- senders golden (M5-TC-07) ---

func (s *m5bvState) sendersTest() error {
	root, err := m5clRepoRoot()
	if err != nil {
		return err
	}
	goTool, err := m5arGoTool()
	if err != nil {
		return err
	}
	stdout, stderr, code, err := m5arRun(root, goTool, "-C", "src/harness", "test", "-count=1", "-run", "^TestSendersTableIsTheCommittedGolden$", "./internal/host/sharing")
	if err != nil {
		return err
	}
	if code != 0 || !regexp.MustCompile(`(?m)^ok\s+github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing\s`).MatchString(stdout) {
		return fmt.Errorf("senders golden test: exit %d\n%s", code, m5bvTail(stdout+stderr, 30))
	}
	return nil
}

func (s *m5bvState) sendersGolden() error {
	root, err := m5clRepoRoot()
	if err != nil {
		return err
	}
	const golden = "src/harness/internal/host/sharing/testdata/senders.golden"
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(golden)))
	if err != nil {
		return err
	}
	if n := len(m5bvRows(string(b))); n != 13 {
		return fmt.Errorf("%s holds %d rows, want 13", golden, n)
	}
	out, err := m5arGit("log", "--format=%H", "--first-parent", "--no-merges", s.e, "--not", "origin/main", "--", golden)
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) != "" {
		return fmt.Errorf("commits of E %s re-recorded %s:\n%s", s.e[:8], golden, out)
	}
	return nil
}

// m5bvRows are the golden's sender rows: its numbered entry lines
// (` 1 model-request`), numbered from 1 without a gap.
func m5bvRows(s string) []string {
	var rows []string
	re := regexp.MustCompile(`^\s*(\d+) [a-z][a-z0-9-]*$`)
	for _, l := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if m := re.FindStringSubmatch(l); m != nil && m[1] == strconv.Itoa(len(rows)+1) {
			rows = append(rows, l)
		}
	}
	return rows
}

// --- catalogue ---

func (s *m5bvState) everyTagCatalogue() error {
	return m5bvSourceHas("internal/boot/builtin/catalogue_golden_test.go", "func TestCatalogueGolden", "catalogue.golden")
}

func (s *m5bvState) catalogueRuns() error {
	for _, tags := range []string{"", "dsh_bedrock", "dsh_vertex", "dsh_azure", "dsh_bedrock,dsh_vertex,dsh_azure"} {
		if err := s.m5bvRequire(tags, "internal/boot/builtin", "TestCatalogueGolden"); err != nil {
			return err
		}
	}
	return nil
}

func (s *m5bvState) catalogueNoSignIn() error {
	root, err := m5arModuleRoot()
	if err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join(root, "internal", "boot", "builtin", "testdata", "catalogue.golden"))
	if err != nil {
		return err
	}
	text := string(b)
	for _, want := range []string{"dsh_bedrock: llm.bedrock", "dsh_vertex: llm.vertex", "dsh_azure: llm.azure-entra"} {
		if !strings.Contains(text, want) {
			return fmt.Errorf("catalogue.golden does not list %q", want)
		}
	}
	if m := regexp.MustCompile(`(?i)sign-?in|log-?in|callback|oauth|account|device-?code`).FindString(text); m != "" {
		return fmt.Errorf("catalogue.golden names a sign-in component: %q", m)
	}
	return nil
}

// --- tagged lists (M5-TC-57) ---

// m5bvLoadVendors returns the cloud vendor path families by their provider's tag,
// read from the gate's registry (modcheck.CloudVendors) so TC-57 and modcheck agree.
func m5bvLoadVendors() (map[string][]string, error) {
	repo, err := m5clRepoRoot()
	if err != nil {
		return nil, err
	}
	list, err := m5clLoadVendors(repo)
	if err != nil {
		return nil, err
	}
	vendors := map[string][]string{}
	for _, v := range list {
		vendors[v.tag] = append(vendors[v.tag], v.prefixes...)
	}
	for _, tag := range []string{"dsh_bedrock", "dsh_vertex", "dsh_azure"} {
		if len(vendors[tag]) == 0 {
			return nil, fmt.Errorf("modcheck.CloudVendors lists no prefix for tag %s", tag)
		}
	}
	return vendors, nil
}

// m5bvVendorOf returns the tag whose vendor holds path, as modcheck.CloudVendorOf does.
func m5bvVendorOf(vendors map[string][]string, path string) string {
	for tag, ps := range vendors {
		for _, p := range ps {
			if path == p || strings.HasPrefix(path, p+"/") {
				return tag
			}
		}
	}
	return ""
}

func (s *m5bvState) threeProviders() error {
	for _, p := range []string{archtest.BedrockPackage, archtest.VertexPackage, archtest.AzureEntraPackage} {
		if err := m5bvSourceHas(strings.TrimPrefix(p, archtest.HarnessModule+"/")+"/"+filepath.Base(p)+".go", "package "); err != nil {
			return err
		}
	}
	return nil
}

func (s *m5bvState) taggedLists() error {
	goTool, err := m5arGoTool()
	if err != nil {
		return err
	}
	root, err := m5arModuleRoot()
	if err != nil {
		return err
	}
	vendors, err := m5bvLoadVendors()
	if err != nil {
		return err
	}
	owner := map[string]string{"dsh_bedrock": archtest.BedrockPackage, "dsh_vertex": archtest.VertexPackage, "dsh_azure": archtest.AzureEntraPackage}
	var bad []string
	for _, tag := range []string{"dsh_bedrock", "dsh_vertex", "dsh_azure"} {
		stdout, stderr, code, err := m5arRun(root, goTool, "list", "-deps", "-json", "-tags="+tag, "./cmd/dsh")
		if err != nil {
			return err
		}
		if code != 0 {
			return fmt.Errorf("go list -deps -tags=%s ./cmd/dsh: exit %d: %s", tag, code, m5bvTail(stderr, 20))
		}
		pkgs, err := archtest.Parse(strings.NewReader(stdout))
		if err != nil {
			return err
		}
		own := 0
		for _, p := range pkgs {
			v := m5bvVendorOf(vendors, p.ImportPath)
			switch {
			case v == tag:
				own++
			case v != "":
				bad = append(bad, fmt.Sprintf("-tags %s lists %s of %s", tag, p.ImportPath, v))
			}
			if v != "" || !strings.HasPrefix(p.ImportPath, archtest.HarnessModule+"/") {
				continue
			}
			for _, imp := range p.Imports {
				if m5bvVendorOf(vendors, imp) != "" && p.ImportPath != owner[tag] {
					bad = append(bad, fmt.Sprintf("-tags %s: %s imports %s; only %s may (rule 4)", tag, p.ImportPath, imp, owner[tag]))
				}
			}
		}
		if own == 0 {
			bad = append(bad, fmt.Sprintf("-tags %s lists no path of its own vendor", tag))
		}
		for _, r := range archtest.TaggedRules(tag) {
			for _, v := range r.Check(pkgs) {
				bad = append(bad, r.Name+": "+v)
			}
		}
	}
	s.notes = bad
	return nil
}

func (s *m5bvState) onlyOwnVendor() error {
	if len(s.notes) > 0 {
		return errors.New("the tagged lists:\n" + strings.Join(s.notes, "\n"))
	}
	return nil
}

// --- default build modcheck (M5-TC-14) ---

func (s *m5bvState) modcheckRuns() error {
	root, err := m5clRepoRoot()
	if err != nil {
		return err
	}
	goTool, err := m5arGoTool()
	if err != nil {
		return err
	}
	const run = "^(TestDefaultBuildHasNoCloudModule|TestDefaultBuildFilterUsesTheRegistry)$"
	stdout, stderr, code, err := m5arRun(root, goTool, "-C", "tools/harness-gate", "test", "-count=1", "-run", run, "./modcheck")
	if err != nil {
		return err
	}
	if code != 0 || !regexp.MustCompile(`(?m)^ok\s+\S+/modcheck\s`).MatchString(stdout) {
		return fmt.Errorf("modcheck tests: exit %d\n%s", code, m5bvTail(stdout+stderr, 30))
	}
	stdout, _, code, err = m5arRun(root, goTool, "-C", "tools/harness-gate", "test", "-count=1", "-json", "-v", "-run", run, "./modcheck")
	if err != nil {
		return err
	}
	for _, t := range []string{"TestDefaultBuildHasNoCloudModule", "TestDefaultBuildFilterUsesTheRegistry"} {
		if !strings.Contains(stdout, `"Action":"pass","Package":"github.com/smartpcr/agent-plugin/tools/harness-gate/modcheck","Test":"`+t+`"`) {
			return fmt.Errorf("%s did not pass (exit %d)\n%s", t, code, m5bvTail(stdout, 20))
		}
	}
	return nil
}

func (s *m5bvState) modcheckGolden() error {
	root, err := m5clRepoRoot()
	if err != nil {
		return err
	}
	const golden = "tools/harness-gate/modcheck/testdata/default_cloud_modules.golden"
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(golden)))
	if err != nil {
		return err
	}
	if got := strings.ReplaceAll(string(b), "\r\n", "\n"); got != "# cloud vendor modules in the default build\n" {
		return fmt.Errorf("%s is %q, want only its header line", golden, got)
	}
	out, err := m5arGit("log", "--format=%H", "--first-parent", "--no-merges", s.e, "--not", "origin/main", "--", golden)
	if err != nil {
		return err
	}
	if l := strings.Fields(out); len(l) != 1 {
		return fmt.Errorf("commits of E %s that recorded %s: %q, want exactly one", s.e[:8], golden, l)
	}
	return nil
}

// --- trace ---

var m5bvKW map[string][]string

func m5bvKeywords() (map[string][]string, error) {
	b, err := os.ReadFile(m5bvFeature)
	if err != nil {
		return nil, err
	}
	m := map[string][]string{}
	cur := ""
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(l)
		if n, ok := strings.CutPrefix(t, "Scenario: "); ok {
			cur = strings.TrimSpace(n)
			continue
		}
		for _, k := range []string{"Given ", "When ", "Then ", "And ", "But "} {
			if cur != "" && strings.HasPrefix(t, k) {
				m[cur] = append(m[cur], strings.TrimSpace(k))
			}
		}
	}
	return m, nil
}

type m5bvTraced struct {
	id, text string
	done     bool
}

// m5bvTrace prints each step as "<Keyword> <text>" before it runs and its
// outcome after, and checks at the scenario's end that every feature step was
// traced in order and ended "-> done.".
type m5bvTrace struct {
	name    string
	ids     map[string]int
	want    []string
	printed []m5bvTraced
	start   time.Time
	failed  bool
}

func (tr *m5bvTrace) register(ctx *godog.ScenarioContext) {
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*tr = m5bvTrace{name: sc.Name, ids: map[string]int{}}
		for i, st := range sc.Steps {
			tr.ids[st.Id] = i
			tr.want = append(tr.want, st.Text)
		}
		fmt.Printf("Scenario: %s\n", sc.Name)
		return c, nil
	})
	ctx.StepContext().Before(func(c context.Context, st *godog.Step) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		kw := "*"
		if i, ok := tr.ids[st.Id]; ok && i < len(m5bvKW[tr.name]) {
			kw = m5bvKW[tr.name][i]
		}
		fmt.Printf("  %s %s\n", kw, st.Text)
		tr.printed = append(tr.printed, m5bvTraced{id: st.Id, text: st.Text})
		tr.start = time.Now()
		return c, nil
	})
	ctx.StepContext().After(func(c context.Context, st *godog.Step, status godog.StepResultStatus, err error) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		d := time.Since(tr.start).Seconds()
		n := len(tr.printed) - 1
		switch {
		case n < 0 || tr.printed[n].id != st.Id:
			tr.failed = true
			fmt.Printf("  -> error: step %q ended without its trace line (%.3fs)\n", st.Text, d)
		case err != nil:
			tr.failed = true
			fmt.Printf("  -> error: %s (%.3fs)\n", strings.SplitN(err.Error(), "\n", 2)[0], d)
			if _, rest, ok := strings.Cut(err.Error(), "\n"); ok {
				fmt.Printf("    | %s\n", strings.ReplaceAll(rest, "\n", "\n    | "))
			}
		case status == godog.StepPassed:
			tr.printed[n].done = true
			fmt.Printf("  -> done. (%.3fs)\n", d)
		default:
			tr.failed = true
			fmt.Printf("  -> error: step %s (%.3fs)\n", status, d)
		}
		return c, nil
	})
	ctx.After(func(c context.Context, sc *godog.Scenario, err error) (context.Context, error) {
		if err != nil {
			return c, err
		}
		if tr.failed {
			return c, errors.New("trace check: a step did not end -> done.")
		}
		if len(tr.printed) != len(tr.want) {
			return c, fmt.Errorf("trace check: %d of %d steps traced", len(tr.printed), len(tr.want))
		}
		for i, p := range tr.printed {
			if p.text != tr.want[i] || !p.done {
				return c, fmt.Errorf("trace check: step %d is %q (done %v), want %q done", i+1, p.text, p.done, tr.want[i])
			}
		}
		if kws := m5bvKW[tr.name]; len(kws) != len(tr.want) {
			return c, fmt.Errorf("trace check: the feature file lists %d keywords for %q, the scenario has %d steps", len(kws), tr.name, len(tr.want))
		}
		return c, nil
	})
}

func InitializeScenario_cloud_platform_model_credentials_bedrock_vertex_and_azure_entra_providers(ctx *godog.ScenarioContext) {
	s := &m5bvState{}
	(&m5bvTrace{}).register(ctx)
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.dispose()
		return c, err
	})

	ctx.Step(`^cloudcred serving STS and a fake Bedrock that refuses a tampered SigV4 signature$`, s.fakeVerifiesSigV4)
	ctx.Step(`^a tagged Bedrock turn runs with credentials from the fake chain$`, s.bedrockTurn)
	ctx.Step(`^the fake accepts the signature and the stream yields the scripted reply$`, s.bedrockAccepted)

	ctx.Step(`^an empty credential chain and a request trap$`, s.emptyChain)
	ctx.Step(`^a Vertex turn starts$`, s.vertexTurnStarts)
	ctx.Step(`^it fails llm/missing-credential and the trap recorded zero requests$`, s.missingBeforeIO)

	ctx.Step(`^two dsh processes sharing a temp home and cloudcred issuing an expiring Entra token$`, s.twoProcesses)
	ctx.Step(`^both refresh at once$`, s.bothRefresh)
	ctx.Step(`^cloudcred saw exactly one token request and both use the same token$`, s.oneTokenRequest)

	ctx.Step(`^cloudcred serving STS, the Entra token endpoint and a Google token endpoint with each origin listed under model-request$`, s.egressFakes)
	ctx.Step(`^one turn runs on each of the Bedrock, Vertex and Azure routes$`, s.oneTurnEachRoute)
	ctx.Step(`^every request cloudcred received was observed by egress under model-request with one credential client handed per authorized origin$`, s.everyRequestObserved)

	ctx.Step(`^cloudcred and an Observe hook recording every request$`, s.observeHook)
	ctx.Step(`^a Bedrock turn runs with its STS origin unlisted and a Vertex turn runs with only the metadata source$`, s.refusedTurns)
	ctx.Step(`^the Bedrock turn fails sharing/origin-not-allowed, the Vertex turn fails llm/missing-credential naming the metadata source, and neither made a request$`, s.refusedNoRequests)

	ctx.Step(`^a gate with model-request enabled, an endpoint set and one listed loopback origin$`, s.gateWithOrigin)
	ctx.Step(`^PermitTo asks for the listed origin, an unlisted origin, and the listed origin again under each configuration change$`, s.permitsAsked)
	ctx.Step(`^the listed origin gets a permit to itself, the unlisted one is refused, each withdrawal ends the live permit, an endpoint change does not, MCP stays not-per-origin and the web-fetch tests pass unchanged$`, s.permitsHeld)

	ctx.Step(`^E as the Stage 4\.2 lanes block names it$`, s.namedE)
	ctx.Step(`^the committed senders golden test runs with the workspace off$`, s.sendersTest)
	ctx.Step(`^the rendered table equals the 13-row golden and no commit of this stage re-recorded it$`, s.sendersGolden)

	ctx.Step(`^the composed component catalogue of every build tag$`, s.everyTagCatalogue)
	ctx.Step(`^the catalogue golden test runs untagged and under each provider tag$`, s.catalogueRuns)
	ctx.Step(`^it equals testdata/catalogue\.golden and names no sign-in flow, callback route or account credential kind$`, s.catalogueNoSignIn)

	ctx.Step(`^HEAD with the three provider packages$`, s.threeProviders)
	ctx.Step(`^go list -deps \./cmd/dsh runs with dsh_bedrock, dsh_vertex and dsh_azure in turn$`, s.taggedLists)
	ctx.Step(`^each tagged list holds only its own vendor's cloud modules, each imported only from its provider package$`, s.onlyOwnVendor)

	ctx.Step(`^the default-build modcheck tests run with the workspace off$`, s.modcheckRuns)
	ctx.Step(`^both pass, the golden holds only its header line and exactly one commit of this stage recorded it$`, s.modcheckGolden)

	m5bvLaneSteps(ctx, s)
}

func TestE2E_cloud_platform_model_credentials_bedrock_vertex_and_azure_entra_providers(t *testing.T) {
	m5bvT = t
	t.Cleanup(m5bvRemoveCheckouts)
	var err error
	if m5bvKW, err = m5bvKeywords(); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	suite := godog.TestSuite{
		Name:                "cloud_platform_model_credentials_bedrock_vertex_and_azure_entra_providers",
		ScenarioInitializer: InitializeScenario_cloud_platform_model_credentials_bedrock_vertex_and_azure_entra_providers,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{m5bvFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads; godog's own pretty
			// report would repeat each Scenario header out of order.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the Bedrock, Vertex and Azure Entra provider scenarios failed")
	}
}
