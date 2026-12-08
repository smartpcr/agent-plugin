package cloudcred_test

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"encoding/xml"
	"hash/crc32"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/cloudcred"
)

const model = "anthropic.claude-sonnet-4-v1:0"

// TestSignMatchesTheAWSTestSuite: Sign reproduces the get-vanilla case of the AWS
// SigV4 test suite, so the fake checks the vendor's algorithm, not only itself.
func TestSignMatchesTheAWSTestSuite(t *testing.T) {
	r, err := http.NewRequest(http.MethodGet, "https://example.amazonaws.com/", nil)
	if err != nil {
		t.Fatal(err)
	}
	c := cloudcred.Credentials{AccessKeyID: "AKIDEXAMPLE", SecretAccessKey: "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY"}
	cloudcred.Sign(r, nil, c, "us-east-1", "service", time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC))
	want := "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/service/aws4_request, SignedHeaders=host;x-amz-date, Signature=5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31"
	if got := r.Header.Get("Authorization"); got != want {
		t.Errorf("Authorization =\n%s\nwant\n%s", got, want)
	}
}

// bedrockRequest is a Bedrock streaming request for body, signed by sign.
func bedrockRequest(t *testing.T, s *cloudcred.Server, body string, sign func(*http.Request, []byte)) *http.Request {
	t.Helper()
	r, err := http.NewRequest(http.MethodPost, s.URL()+"/model/"+url.PathEscape(model)+"/invoke-with-response-stream", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	sign(r, []byte(body))
	return r
}

const messages = `{"anthropic_version":"bedrock-2023-05-31","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`

// readFrame decodes one eventstream message, checking both CRCs.
func readFrame(t *testing.T, r io.Reader) (map[string]string, []byte, bool) {
	t.Helper()
	prelude := make([]byte, 12)
	if _, err := io.ReadFull(r, prelude); err == io.EOF {
		return nil, nil, false
	} else if err != nil {
		t.Fatal(err)
	}
	total, hlen := binary.BigEndian.Uint32(prelude), binary.BigEndian.Uint32(prelude[4:])
	if crc32.ChecksumIEEE(prelude[:8]) != binary.BigEndian.Uint32(prelude[8:]) {
		t.Fatal("prelude CRC does not match")
	}
	rest := make([]byte, total-12)
	if _, err := io.ReadFull(r, rest); err != nil {
		t.Fatal(err)
	}
	msg := append(prelude, rest...)
	if crc32.ChecksumIEEE(msg[:total-4]) != binary.BigEndian.Uint32(msg[total-4:]) {
		t.Fatal("message CRC does not match")
	}
	headers := map[string]string{}
	for h := rest[:hlen]; len(h) > 0; {
		n := int(h[0])
		name, typ := string(h[1:1+n]), h[1+n]
		vlen := int(binary.BigEndian.Uint16(h[2+n:]))
		if typ != 7 {
			t.Fatalf("header %s has type %d, want 7 (string)", name, typ)
		}
		headers[name] = string(h[4+n : 4+n+vlen])
		h = h[4+n+vlen:]
	}
	return headers, rest[hlen : total-16], true
}

// TestBedrockAcceptsChainCredentialsAndStreamsTheReply: credentials fetched from the
// container endpoint sign a request the fake Bedrock accepts, and the stream's
// chunks carry the scripted reply (DH-T-AWSSDK-2).
//
//dsh:test DH-T-AWSSDK-2
func TestBedrockAcceptsChainCredentialsAndStreamsTheReply(t *testing.T) {
	s := cloudcred.New(t, cloudcred.Options{Region: "eu-west-1", Reply: "scripted reply"})
	resp, err := http.Get(s.URL() + "/ecs/credentials")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]string
	err = json.NewDecoder(resp.Body).Decode(&doc)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	c := cloudcred.Credentials{AccessKeyID: doc["AccessKeyId"], SecretAccessKey: doc["SecretAccessKey"], SessionToken: doc["Token"]}
	if c != s.Credentials() {
		t.Fatalf("container credentials %+v, want the issued %+v", c, s.Credentials())
	}
	resp, err = http.DefaultClient.Do(bedrockRequest(t, s, messages, func(r *http.Request, b []byte) {
		cloudcred.Sign(r, b, c, "eu-west-1", cloudcred.BedrockService, time.Now())
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/vnd.amazon.eventstream" {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d %s: %s", resp.StatusCode, resp.Header.Get("Content-Type"), b)
	}
	var types []string
	var text string
	for {
		headers, payload, ok := readFrame(t, resp.Body)
		if !ok {
			break
		}
		if headers[":event-type"] != "chunk" || headers[":message-type"] != "event" {
			t.Errorf("frame headers %v, want a chunk event", headers)
		}
		var wrap struct{ Bytes []byte }
		var ev struct {
			Type  string
			Delta struct{ Text string }
		}
		if err := json.Unmarshal(payload, &wrap); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(wrap.Bytes, &ev); err != nil {
			t.Fatal(err)
		}
		types = append(types, ev.Type)
		text += ev.Delta.Text
	}
	want := []string{"message_start", "content_block_start", "content_block_delta", "content_block_stop", "message_delta", "message_stop"}
	if !slices.Equal(types, want) || text != "scripted reply" {
		t.Errorf("stream %v with text %q, want %v with %q", types, text, want, "scripted reply")
	}
}

// TestBedrockRejectsAnInvalidSignature: every way a signature can fail to verify is
// refused with 403 before the body is read as a model request (DH-T-AWSSDK-2).
//
//dsh:test DH-T-AWSSDK-2
func TestBedrockRejectsAnInvalidSignature(t *testing.T) {
	s := cloudcred.New(t, cloudcred.Options{})
	good := s.Credentials()
	signWith := func(c cloudcred.Credentials, region, service string, at time.Time) func(*http.Request, []byte) {
		return func(r *http.Request, b []byte) { cloudcred.Sign(r, b, c, region, service, at) }
	}
	now := time.Now()
	wrongSecret, unknownKey, noToken := good, good, good
	wrongSecret.SecretAccessKey += "x"
	unknownKey.AccessKeyID = "ASIAUNKNOWN"
	noToken.SessionToken = ""
	for name, tc := range map[string]struct {
		sign func(*http.Request, []byte)
		kind string
		want string
	}{
		"unsigned":      {func(*http.Request, []byte) {}, "InvalidSignatureException", "is not AWS4-HMAC-SHA256"},
		"wrong secret":  {signWith(wrongSecret, "us-east-1", "bedrock", now), "InvalidSignatureException", "signature does not match"},
		"unknown key":   {signWith(unknownKey, "us-east-1", "bedrock", now), "UnrecognizedClientException", "not issued"},
		"wrong region":  {signWith(good, "us-west-2", "bedrock", now), "InvalidSignatureException", "credential scope"},
		"wrong service": {signWith(good, "us-east-1", "s3", now), "InvalidSignatureException", "credential scope"},
		"no token":      {signWith(noToken, "us-east-1", "bedrock", now), "InvalidSignatureException", "X-Amz-Security-Token"},
		"stale date":    {signWith(good, "us-east-1", "bedrock", now.Add(-time.Hour)), "InvalidSignatureException", "more than 5m0s"},
		"tampered body": {func(r *http.Request, b []byte) {
			cloudcred.Sign(r, []byte(strings.Replace(string(b), "hi", "ho", 1)), good, "us-east-1", "bedrock", now)
		}, "InvalidSignatureException", "signature does not match"},
		"tampered header": {func(r *http.Request, b []byte) {
			cloudcred.Sign(r, b, good, "us-east-1", "bedrock", now)
			r.Header.Set("Content-Type", "text/plain")
		}, "InvalidSignatureException", "signature does not match"},
		"date unsigned": {func(r *http.Request, b []byte) {
			cloudcred.Sign(r, b, good, "us-east-1", "bedrock", now)
			r.Header.Set("Authorization", strings.Replace(r.Header.Get("Authorization"), ";x-amz-date", "", 1))
		}, "InvalidSignatureException", "does not sign x-amz-date"},
	} {
		resp, err := http.DefaultClient.Do(bedrockRequest(t, s, messages, tc.sign))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden || resp.Header.Get("x-amzn-ErrorType") != tc.kind || !strings.Contains(string(b), tc.want) {
			t.Errorf("%s: %d %s %s, want 403 %s naming %q", name, resp.StatusCode, resp.Header.Get("x-amzn-ErrorType"), b, tc.kind, tc.want)
		}
	}
	resp, err := http.DefaultClient.Do(bedrockRequest(t, s, `{"messages":[]}`, signWith(good, "us-east-1", "bedrock", now)))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || resp.Header.Get("x-amzn-ErrorType") != "ValidationException" {
		t.Errorf("signed non-Messages body: %d %s, want 400 ValidationException", resp.StatusCode, resp.Header.Get("x-amzn-ErrorType"))
	}
	if got := s.Requests(cloudcred.Bedrock); got != 11 {
		t.Errorf("Requests(Bedrock) = %d, want 11", got)
	}
}

func do(t *testing.T, c *http.Client, method, u string, header map[string]string, body string) (int, http.Header, string) {
	t.Helper()
	r, err := http.NewRequest(method, u, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		r.Header.Set(k, v)
	}
	resp, err := c.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(b)
}

// TestAWSSourcesIssueTheSameExpiringCredentials: STS web identity and IMDSv2 issue the
// credentials the container endpoint does, with an expiry one TTL away, and refuse a
// malformed call.
func TestAWSSourcesIssueTheSameExpiringCredentials(t *testing.T) {
	s := cloudcred.New(t, cloudcred.Options{TTL: 10 * time.Minute})
	c, want := http.DefaultClient, s.Credentials()
	form := map[string]string{"Content-Type": "application/x-www-form-urlencoded"}
	checkExpiry := func(src, exp string) {
		at, err := time.Parse(time.RFC3339, exp)
		if d := time.Until(at); err != nil || d < 9*time.Minute || d > 11*time.Minute {
			t.Errorf("%s: Expiration %q is not ten minutes away (%v)", src, exp, err)
		}
	}

	code, _, body := do(t, c, "POST", s.URL()+"/sts/", form, "Action=AssumeRoleWithWebIdentity&Version=2011-06-15&RoleArn=arn:aws:iam::1:role/r&RoleSessionName=dsh&WebIdentityToken=jwt")
	var sts struct {
		Creds struct{ AccessKeyId, SecretAccessKey, SessionToken, Expiration string } `xml:"AssumeRoleWithWebIdentityResult>Credentials"`
	}
	if err := xml.Unmarshal([]byte(body), &sts); code != 200 || err != nil {
		t.Fatalf("STS: %d %v\n%s", code, err, body)
	}
	if got := (cloudcred.Credentials{AccessKeyID: sts.Creds.AccessKeyId, SecretAccessKey: sts.Creds.SecretAccessKey, SessionToken: sts.Creds.SessionToken}); got != want {
		t.Errorf("STS credentials %+v, want %+v", got, want)
	}
	checkExpiry("STS", sts.Creds.Expiration)
	if code, _, body := do(t, c, "POST", s.URL()+"/sts", form, "Action=AssumeRoleWithWebIdentity&RoleArn=r"); code != 400 || !strings.Contains(body, "ValidationError") {
		t.Errorf("STS without a token: %d %s, want 400 ValidationError", code, body)
	}

	if code, _, _ := do(t, c, "PUT", s.URL()+"/latest/api/token", nil, ""); code != 400 {
		t.Errorf("IMDS token without a TTL: %d, want 400", code)
	}
	role := s.URL() + "/latest/meta-data/iam/security-credentials/"
	if code, _, _ := do(t, c, "GET", role, nil, ""); code != 401 {
		t.Errorf("IMDSv1 call: %d, want 401", code)
	}
	code, _, token := do(t, c, "PUT", s.URL()+"/latest/api/token", map[string]string{"X-aws-ec2-metadata-token-ttl-seconds": "21600"}, "")
	if code != 200 || token == "" {
		t.Fatalf("IMDS token: %d %q", code, token)
	}
	auth := map[string]string{"X-aws-ec2-metadata-token": token}
	if code, _, name := do(t, c, "GET", role, auth, ""); code != 200 || name != cloudcred.RoleName {
		t.Errorf("IMDS role list: %d %q, want %s", code, name, cloudcred.RoleName)
	}
	if code, _, _ := do(t, c, "GET", role+"other", auth, ""); code != 404 {
		t.Errorf("IMDS unknown role: %d, want 404", code)
	}
	code, _, body = do(t, c, "GET", role+cloudcred.RoleName, auth, "")
	var doc map[string]string
	if err := json.Unmarshal([]byte(body), &doc); code != 200 || err != nil || doc["Code"] != "Success" {
		t.Fatalf("IMDS credentials: %d %v %s", code, err, body)
	}
	if got := (cloudcred.Credentials{AccessKeyID: doc["AccessKeyId"], SecretAccessKey: doc["SecretAccessKey"], SessionToken: doc["Token"]}); got != want {
		t.Errorf("IMDS credentials %+v, want %+v", got, want)
	}
	checkExpiry("IMDS", doc["Expiration"])
	if s.Requests(cloudcred.STS) != 2 || s.Requests(cloudcred.IMDS) != 6 || s.Requests(cloudcred.Container) != 0 {
		t.Errorf("Requests STS/IMDS/container = %d/%d/%d, want 2/6/0", s.Requests(cloudcred.STS), s.Requests(cloudcred.IMDS), s.Requests(cloudcred.Container))
	}
}

// TestGoogleMetadataRequiresTheFlavorHeader: the metadata server refuses a call
// without Metadata-Flavor: Google and issues an expiring token with it
// (DH-T-GOOGLEADC-2).
//
//dsh:test DH-T-GOOGLEADC-2
func TestGoogleMetadataRequiresTheFlavorHeader(t *testing.T) {
	s := cloudcred.New(t, cloudcred.Options{TTL: 90 * time.Second})
	base := s.URL() + "/computeMetadata/v1/"
	tokenURL := base + "instance/service-accounts/default/token?scopes=https://www.googleapis.com/auth/cloud-platform"
	if code, _, _ := do(t, http.DefaultClient, "GET", tokenURL, nil, ""); code != 403 {
		t.Errorf("token without Metadata-Flavor: %d, want 403", code)
	}
	flavor := map[string]string{"Metadata-Flavor": "Google"}
	code, h, body := do(t, http.DefaultClient, "GET", tokenURL, flavor, "")
	var tok struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
		TokenType   string `json:"token_type"`
	}
	if err := json.Unmarshal([]byte(body), &tok); code != 200 || err != nil || h.Get("Metadata-Flavor") != "Google" {
		t.Fatalf("token: %d %v %s", code, err, body)
	}
	if !strings.HasPrefix(tok.AccessToken, "ya29.cloudcred-") || tok.ExpiresIn != 90 || tok.TokenType != "Bearer" {
		t.Errorf("token %+v, want a 90s Bearer token", tok)
	}
	for path, want := range map[string]string{"project/project-id": "cloudcred-project", "universe/universe-domain": "googleapis.com"} {
		if code, _, got := do(t, http.DefaultClient, "GET", base+path, flavor, ""); code != 200 || got != want {
			t.Errorf("%s: %d %q, want %q", path, code, got, want)
		}
	}
	if code, _, _ := do(t, http.DefaultClient, "GET", base+"instance/zone", flavor, ""); code != 404 {
		t.Errorf("unserved path: %d, want 404", code)
	}
	if got := s.Requests(cloudcred.Google); got != 2 {
		t.Errorf("Requests(Google) = %d, want 2 token calls", got)
	}
}

// TestEntraIssuesExpiringTokensAndCountsRequests: the authority serves its discovery
// documents over TLS only, and each token request is counted and gets a distinct
// expiring token; a refused request is counted too (DH-T-AZIDENTITY-2).
//
//dsh:test DH-T-AZIDENTITY-2
func TestEntraIssuesExpiringTokensAndCountsRequests(t *testing.T) {
	s := cloudcred.New(t, cloudcred.Options{TTL: 5 * time.Minute})
	c := s.EntraClient()
	if _, err := http.Get(s.EntraURL() + "/common/discovery/instance"); err == nil {
		t.Error("an untrusting client reached the TLS authority")
	}
	code, _, body := do(t, c, "GET", s.EntraURL()+"/common/discovery/instance?api-version=1.1&authorization_endpoint="+url.QueryEscape(s.EntraURL()+"/tenant1/oauth2/v2.0/authorize"), nil, "")
	var inst struct {
		Discovery string `json:"tenant_discovery_endpoint"`
	}
	if err := json.Unmarshal([]byte(body), &inst); code != 200 || err != nil || inst.Discovery != s.EntraURL()+"/tenant1/v2.0/.well-known/openid-configuration" {
		t.Fatalf("instance discovery: %d %v %s", code, err, body)
	}
	code, _, body = do(t, c, "GET", inst.Discovery, nil, "")
	var oidc struct {
		Token string `json:"token_endpoint"`
	}
	if err := json.Unmarshal([]byte(body), &oidc); code != 200 || err != nil || oidc.Token != s.EntraURL()+"/tenant1/oauth2/v2.0/token" {
		t.Fatalf("tenant discovery: %d %v %s", code, err, body)
	}
	form := map[string]string{"Content-Type": "application/x-www-form-urlencoded"}
	if code, _, body := do(t, c, "POST", oidc.Token, form, "grant_type=device_code&client_id=a&scope=x/.default"); code != 400 || !strings.Contains(body, "invalid_request") {
		t.Errorf("interactive grant: %d %s, want 400 invalid_request", code, body)
	}
	var got []string
	for _, cred := range []string{"client_secret=s", "client_assertion=jwt&client_assertion_type=urn:ietf:params:oauth:client-assertion-type:jwt-bearer"} {
		code, _, body := do(t, c, "POST", oidc.Token, form, "grant_type=client_credentials&client_id=a&scope=https://cognitiveservices.azure.com/.default&"+cred)
		var tok struct {
			AccessToken string `json:"access_token"`
			ExpiresIn   int    `json:"expires_in"`
		}
		if err := json.Unmarshal([]byte(body), &tok); code != 200 || err != nil || tok.ExpiresIn != 300 {
			t.Fatalf("token: %d %v %s", code, err, body)
		}
		got = append(got, tok.AccessToken)
	}
	if !slices.Equal(got, s.EntraTokens()) || got[0] == got[1] {
		t.Errorf("tokens %q, EntraTokens %q: want two distinct tokens recorded in order", got, s.EntraTokens())
	}
	if n := s.Requests(cloudcred.Entra); n != 3 {
		t.Errorf("Requests(Entra) = %d, want 3 token requests", n)
	}
	if !bytes.Contains(s.EntraCertPEM(), []byte("BEGIN CERTIFICATE")) || !s.EntraCertPool().Equal(c.Transport.(*http.Transport).TLSClientConfig.RootCAs) {
		t.Error("EntraCertPEM or EntraCertPool does not hold the authority's certificate")
	}
}

// TestEnvPointsTheVendorVariablesAtLoopback: Env sets each vendor's own variable to
// this server, on the loopback address, sorted.
func TestEnvPointsTheVendorVariablesAtLoopback(t *testing.T) {
	s := cloudcred.New(t, cloudcred.Options{Region: "ap-south-1"})
	env := s.Env()
	if !slices.IsSorted(env) {
		t.Errorf("Env is not sorted: %q", env)
	}
	want := []string{
		"AWS_CONTAINER_CREDENTIALS_FULL_URI=" + s.URL() + "/ecs/credentials",
		"AWS_EC2_METADATA_SERVICE_ENDPOINT=" + s.URL() + "/",
		"AWS_ENDPOINT_URL_STS=" + s.URL() + "/sts",
		"AWS_REGION=ap-south-1",
		"AZURE_AUTHORITY_HOST=" + s.EntraURL() + "/",
		"GCE_METADATA_HOST=" + strings.TrimPrefix(s.URL(), "http://"),
	}
	for _, kv := range want {
		if !slices.Contains(env, kv) {
			t.Errorf("Env %q lacks %q", env, kv)
		}
	}
	for _, kv := range env {
		if _, v, _ := strings.Cut(kv, "="); strings.Contains(v, ":") && !strings.Contains(v, "127.0.0.1:") {
			t.Errorf("%s is not on loopback", kv)
		}
	}
	if s.Region() != "ap-south-1" {
		t.Errorf("Region = %q", s.Region())
	}
}
