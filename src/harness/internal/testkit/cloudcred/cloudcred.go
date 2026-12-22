// Package cloudcred is the test kit's fake cloud credential and model service (C241;
// M5 Stage 4.1, e2e-scenarios Phase 5 "Cloud services"). It serves, on loopback only:
//
//   - the AWS credential sources: the container credentials endpoint
//     (AWS_CONTAINER_CREDENTIALS_FULL_URI), STS AssumeRoleWithWebIdentity
//     (AWS_ENDPOINT_URL_STS) and the IMDSv2 instance metadata service
//     (AWS_EC2_METADATA_SERVICE_ENDPOINT), each issuing the same session credentials;
//   - a fake Bedrock InvokeModelWithResponseStream endpoint that verifies the request's
//     SigV4 signature against those credentials itself and streams a scripted
//     Anthropic Messages reply in the vnd.amazon.eventstream framing;
//   - the Google metadata server's token endpoint (GCE_METADATA_HOST), which requires
//     Metadata-Flavor: Google and issues expiring tokens;
//   - a Microsoft Entra authority (AZURE_AUTHORITY_HOST) over TLS, since the
//     authentication library refuses a plain-HTTP authority: tenant discovery and a
//     token endpoint that issues expiring tokens and counts requests.
//
// The Entra fake serves no instance discovery. The authentication library (MSAL Go)
// sends instance discovery for any authority host outside its trusted list, which a
// loopback host never is, to https://login.microsoftonline.com/common/discovery/instance
// and not to this server. An azidentity client pointed at the fake must therefore set
// DisableInstanceDiscovery: true in its credential options; it then fetches
// /{tenant}/v2.0/.well-known/openid-configuration from this server directly. Without
// it the client contacts the real Entra service, or fails offline before reaching here.
//
// With that rule kept, no real cloud is contacted. No vendor module is imported: the
// package is standard library only, so the untagged dsh build stays cloud-free
// (D-M5-3). Every credential is minted per server and means nothing outside the test.
package cloudcred

import (
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// RoleName is the instance role the IMDS fake reports.
const RoleName = "dsh-test-role"

// Endpoint names a fake endpoint for Requests.
type Endpoint string

// The endpoints Requests counts. Entra and Google count their token endpoints only.
const (
	Container Endpoint = "container"
	STS       Endpoint = "sts"
	IMDS      Endpoint = "imds"
	Google    Endpoint = "google"
	Entra     Endpoint = "entra"
	Bedrock   Endpoint = "bedrock"
)

// Credentials are AWS session credentials.
type Credentials struct {
	AccessKeyID, SecretAccessKey, SessionToken string
}

// Options configure a Server. Zero values take the defaults.
type Options struct {
	Region string        // the Bedrock signing region; default "us-east-1"
	TTL    time.Duration // the lifetime of every issued credential and token; default 1h
	Reply  string        // the text of the Bedrock reply; default "ok"
}

// Server is a running fake.
type Server struct {
	opts   Options
	creds  Credentials
	plain  *httptest.Server
	secure *httptest.Server

	mu        sync.Mutex
	counts    map[Endpoint]int
	imds      map[string]bool
	entra     []string
	authority []string
}

// New starts the fakes on loopback ports and closes them when t ends.
func New(t testing.TB, opts Options) *Server {
	t.Helper()
	if opts.Region == "" {
		opts.Region = "us-east-1"
	}
	if opts.TTL <= 0 {
		opts.TTL = time.Hour
	}
	if opts.Reply == "" {
		opts.Reply = "ok"
	}
	s := &Server{
		opts: opts,
		creds: Credentials{
			AccessKeyID:     "ASIA" + rand.Text()[:16],
			SecretAccessKey: rand.Text(),
			SessionToken:    "cloudcred-" + rand.Text(),
		},
		counts: map[Endpoint]int{},
		imds:   map[string]bool{},
	}
	plain := http.NewServeMux()
	plain.HandleFunc("GET /ecs/credentials", s.container)
	plain.HandleFunc("POST /sts", s.sts)
	plain.HandleFunc("POST /sts/", s.sts)
	plain.HandleFunc("PUT /latest/api/token", s.imdsToken)
	plain.HandleFunc("GET /latest/meta-data/iam/security-credentials/", s.imdsRole)
	plain.HandleFunc("GET /latest/meta-data/iam/security-credentials/{role}", s.imdsRole)
	plain.HandleFunc("GET /computeMetadata/v1/", s.google)
	plain.HandleFunc("POST /model/{model}/invoke-with-response-stream", s.bedrock)
	secure := http.NewServeMux()
	secure.HandleFunc("GET /{tenant}/v2.0/.well-known/openid-configuration", s.entraTenant)
	secure.HandleFunc("POST /{tenant}/oauth2/v2.0/token", s.entraToken)
	s.plain = httptest.NewServer(plain)
	t.Cleanup(s.plain.Close)
	s.secure = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.authority = append(s.authority, r.Method+" "+r.URL.Path)
		s.mu.Unlock()
		secure.ServeHTTP(w, r)
	}))
	t.Cleanup(s.secure.Close)
	return s
}

// URL is the plain-HTTP base URL of the AWS, Google and Bedrock fakes.
func (s *Server) URL() string { return s.plain.URL }

// EntraURL is the HTTPS base URL of the Entra authority. A client using it must set
// DisableInstanceDiscovery: true, or MSAL sends instance discovery to the real Entra
// service (see the package doc).
func (s *Server) EntraURL() string { return s.secure.URL }

// EntraClient is an HTTP client that trusts the Entra authority's certificate.
func (s *Server) EntraClient() *http.Client { return s.secure.Client() }

// EntraCertPEM is the Entra authority's certificate, for a process that must trust it.
func (s *Server) EntraCertPEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.secure.Certificate().Raw})
}

// EntraCertPool is a pool holding the Entra authority's certificate.
func (s *Server) EntraCertPool() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(s.secure.Certificate())
	return pool
}

// Credentials are the session credentials every AWS source issues and the fake
// Bedrock accepts.
func (s *Server) Credentials() Credentials { return s.creds }

// Region is the region the fake Bedrock requires in a signature's scope.
func (s *Server) Region() string { return s.opts.Region }

// Env is the credential-chain environment that points the vendors' own variables at
// the fakes, sorted; the caller scrubs every other cloud variable. AZURE_AUTHORITY_HOST
// alone does not keep an azidentity client on loopback: the client must also set
// DisableInstanceDiscovery: true in its credential options (see the package doc).
func (s *Server) Env() []string {
	env := []string{
		"AWS_CONTAINER_CREDENTIALS_FULL_URI=" + s.plain.URL + "/ecs/credentials",
		"AWS_EC2_METADATA_SERVICE_ENDPOINT=" + s.plain.URL + "/",
		"AWS_ENDPOINT_URL_BEDROCK_RUNTIME=" + s.plain.URL,
		"AWS_ENDPOINT_URL_STS=" + s.plain.URL + "/sts",
		"AWS_REGION=" + s.opts.Region,
		"AZURE_AUTHORITY_HOST=" + s.secure.URL + "/",
		"GCE_METADATA_HOST=" + strings.TrimPrefix(s.plain.URL, "http://"),
	}
	slices.Sort(env)
	return env
}

// Requests is how many requests e has received, rejected ones included.
func (s *Server) Requests(e Endpoint) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.counts[e]
}

// AuthorityRequests are the requests the Entra authority received, tenant
// discovery included, each as "METHOD /path", in order.
func (s *Server) AuthorityRequests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.authority)
}

// EntraTokens are the Entra access tokens issued so far, in order.
func (s *Server) EntraTokens() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.entra)
}

func (s *Server) count(e Endpoint) {
	s.mu.Lock()
	s.counts[e]++
	s.mu.Unlock()
}

func (s *Server) expiry() time.Time { return time.Now().UTC().Add(s.opts.TTL).Truncate(time.Second) }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// awsCreds is the JSON shape of the container and IMDS credential documents.
func (s *Server) awsCreds() map[string]string {
	return map[string]string{
		"AccessKeyId":     s.creds.AccessKeyID,
		"SecretAccessKey": s.creds.SecretAccessKey,
		"Token":           s.creds.SessionToken,
		"Expiration":      s.expiry().Format(time.RFC3339),
	}
}

func (s *Server) container(w http.ResponseWriter, r *http.Request) {
	s.count(Container)
	writeJSON(w, http.StatusOK, s.awsCreds())
}

type stsCredentials struct {
	AccessKeyID     string `xml:"AccessKeyId"`
	SecretAccessKey string `xml:"SecretAccessKey"`
	SessionToken    string `xml:"SessionToken"`
	Expiration      string `xml:"Expiration"`
}

type stsResponse struct {
	XMLName     xml.Name       `xml:"https://sts.amazonaws.com/doc/2011-06-15/ AssumeRoleWithWebIdentityResponse"`
	Credentials stsCredentials `xml:"AssumeRoleWithWebIdentityResult>Credentials"`
	RoleArn     string         `xml:"AssumeRoleWithWebIdentityResult>AssumedRoleUser>Arn"`
	RoleID      string         `xml:"AssumeRoleWithWebIdentityResult>AssumedRoleUser>AssumedRoleId"`
	RequestID   string         `xml:"ResponseMetadata>RequestId"`
}

type stsError struct {
	XMLName xml.Name `xml:"https://sts.amazonaws.com/doc/2011-06-15/ ErrorResponse"`
	Type    string   `xml:"Error>Type"`
	Code    string   `xml:"Error>Code"`
	Message string   `xml:"Error>Message"`
}

// sts answers AssumeRoleWithWebIdentity, the unsigned STS call of a web identity
// credential; any other action, or a missing role or token, is refused.
func (s *Server) sts(w http.ResponseWriter, r *http.Request) {
	s.count(STS)
	w.Header().Set("Content-Type", "text/xml")
	if err := r.ParseForm(); err != nil || r.PostForm.Get("Action") != "AssumeRoleWithWebIdentity" ||
		r.PostForm.Get("RoleArn") == "" || r.PostForm.Get("WebIdentityToken") == "" {
		w.WriteHeader(http.StatusBadRequest)
		_ = xml.NewEncoder(w).Encode(stsError{Type: "Sender", Code: "ValidationError",
			Message: "cloudcred: want Action=AssumeRoleWithWebIdentity with RoleArn and WebIdentityToken"})
		return
	}
	session := r.PostForm.Get("RoleSessionName")
	_ = xml.NewEncoder(w).Encode(stsResponse{
		Credentials: stsCredentials{s.creds.AccessKeyID, s.creds.SecretAccessKey, s.creds.SessionToken, s.expiry().Format(time.RFC3339)},
		RoleArn:     r.PostForm.Get("RoleArn") + "/" + session,
		RoleID:      "AROACLOUDCRED:" + session,
		RequestID:   rand.Text(),
	})
}

// imdsToken is IMDSv2's session token call: a PUT with a TTL header in 1..21600.
func (s *Server) imdsToken(w http.ResponseWriter, r *http.Request) {
	s.count(IMDS)
	ttl, err := strconv.Atoi(r.Header.Get("X-aws-ec2-metadata-token-ttl-seconds"))
	if err != nil || ttl < 1 || ttl > 21600 {
		http.Error(w, "cloudcred: X-aws-ec2-metadata-token-ttl-seconds must be 1..21600", http.StatusBadRequest)
		return
	}
	token := rand.Text()
	s.mu.Lock()
	s.imds[token] = true
	s.mu.Unlock()
	w.Header().Set("X-aws-ec2-metadata-token-ttl-seconds", strconv.Itoa(ttl))
	_, _ = io.WriteString(w, token)
}

// imdsRole lists the instance role, or returns its credentials, to a caller holding a
// session token; IMDSv1 (no token) is refused.
func (s *Server) imdsRole(w http.ResponseWriter, r *http.Request) {
	s.count(IMDS)
	s.mu.Lock()
	ok := s.imds[r.Header.Get("X-aws-ec2-metadata-token")]
	s.mu.Unlock()
	switch role := r.PathValue("role"); {
	case !ok:
		http.Error(w, "cloudcred: IMDSv2 session token required", http.StatusUnauthorized)
	case role == "":
		_, _ = io.WriteString(w, RoleName)
	case role != RoleName:
		http.NotFound(w, r)
	default:
		doc := s.awsCreds()
		doc["Code"], doc["Type"] = "Success", "AWS-HMAC"
		doc["LastUpdated"] = time.Now().UTC().Format(time.RFC3339)
		writeJSON(w, http.StatusOK, doc)
	}
}

// google is the metadata server: every call needs Metadata-Flavor: Google, as the
// real server's does, and the token endpoint issues an expiring bearer token.
func (s *Server) google(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/computeMetadata/v1/")
	token := path == "instance/service-accounts/default/token"
	if token {
		s.count(Google)
	}
	if r.Header.Get("Metadata-Flavor") != "Google" {
		http.Error(w, "cloudcred: Metadata-Flavor: Google required", http.StatusForbidden)
		return
	}
	w.Header().Set("Metadata-Flavor", "Google")
	switch path {
	case "instance/service-accounts/default/token":
		writeJSON(w, http.StatusOK, map[string]any{
			"access_token": "ya29.cloudcred-" + rand.Text(),
			"expires_in":   int(s.opts.TTL / time.Second),
			"token_type":   "Bearer",
		})
	case "project/project-id":
		_, _ = io.WriteString(w, "cloudcred-project")
	case "universe/universe-domain":
		_, _ = io.WriteString(w, "googleapis.com")
	default:
		http.NotFound(w, r)
	}
}

// entraTenant is tenant discovery, the first request of a client that has instance
// discovery disabled.
func (s *Server) entraTenant(w http.ResponseWriter, r *http.Request) {
	base := s.secure.URL + "/" + r.PathValue("tenant")
	writeJSON(w, http.StatusOK, map[string]string{
		"token_endpoint":         base + "/oauth2/v2.0/token",
		"authorization_endpoint": base + "/oauth2/v2.0/authorize",
		"issuer":                 base + "/v2.0",
	})
}

// entraToken issues a fresh token to a non-interactive grant (client credentials:
// a secret or an assertion); every request is counted, a refused one included.
func (s *Server) entraToken(w http.ResponseWriter, r *http.Request) {
	s.count(Entra)
	if err := r.ParseForm(); err != nil || r.PostForm.Get("grant_type") != "client_credentials" ||
		r.PostForm.Get("client_id") == "" || r.PostForm.Get("scope") == "" ||
		(r.PostForm.Get("client_secret") == "" && r.PostForm.Get("client_assertion") == "") {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error":             "invalid_request",
			"error_description": "cloudcred: want grant_type=client_credentials with client_id, scope and a client_secret or client_assertion",
		})
		return
	}
	s.mu.Lock()
	token := fmt.Sprintf("entra-%d-%s", len(s.entra)+1, rand.Text())
	s.entra = append(s.entra, token)
	s.mu.Unlock()
	ttl := int(s.opts.TTL / time.Second)
	writeJSON(w, http.StatusOK, map[string]any{
		"token_type": "Bearer", "access_token": token, "expires_in": ttl, "ext_expires_in": ttl,
	})
}
