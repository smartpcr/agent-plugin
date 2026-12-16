//go:build dsh_azure

// Package azureentra is the Azure OpenAI route authenticated by Microsoft Entra ID
// (DH-D-LLM-9, C186): deployments of an Azure OpenAI resource over the Chat
// Completions or Responses driver, reached through the shared model transport.
// Every request carries an Entra bearer token for the Cognitive Services scope from
// one non-interactive identity already on the machine (a service principal's secret
// or certificate, a workload identity or a managed identity; the Azure CLI's
// account is refused, since az's own requests bypass egress, P-60); the harness
// starts no sign-in, browser or device-code flow (DH-ADR-41,
// DH-LIB-AZIDENTITY-R1). No identity fails the attempt with llm/missing-credential
// before the model request is sent.
//
// The token is shared by every process on one home: it is kept owner-only in the
// home's secrets directory, and an expired one is refreshed once, under the secret
// store's cross-process lock (DH-LIB-AZIDENTITY-R2): a process that waited for the
// lock finds the token its holder wrote and requests none.
//
// The package is built only under the dsh_azure tag (D-M5-3, INV-M5-6) and is the
// one importer of the Azure modules (archtest CloudModules rule 4;
// docs/harness/libs/azure-sdk-for-go-azidentity.md). The authority is reached by the
// library's own client, at AZURE_AUTHORITY_HOST when set, with instance discovery
// disabled (DH-LIB-AZIDENTITY-R4), and that client is Config.Chain: an egress
// client per credential origin the sharing gate lists under model-request
// (P-60 (b)). The model request goes only through the egress-permitted transport.
package azureentra

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"iter"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/keyed"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/openaichat"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/openairesp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/fsx"
)

// DefaultRouteID is the route id when the configuration names none.
const DefaultRouteID vocab.RouteID = "azure-entra"

// Scope is the Entra scope of an Azure OpenAI token.
const Scope = "https://cognitiveservices.azure.com/.default"

// Default API versions of the two drivers.
const (
	ChatAPIVersion      = "2024-10-21"
	ResponsesAPIVersion = "2025-04-01-preview"
)

// The identity kinds; each constructs only its own non-interactive credential.
const (
	ClientSecret      = "client-secret"
	ClientCertificate = "client-certificate"
	WorkloadIdentity  = "workload-identity"
	ManagedIdentity   = "managed-identity"
	// AzureCLI is accepted in configuration and refused at the attempt with
	// llm/missing-credential: az's requests would not go through egress (P-60).
	AzureCLI = "azure-cli"
)

// refreshMargin is how long before its expiry a shared token is replaced.
const refreshMargin = 2 * time.Minute

// lockWait bounds the wait for the store lock, the holder's refresh included.
const lockWait = 30 * time.Second

// Identity names the credential. Empty ids are taken from AZURE_TENANT_ID and
// AZURE_CLIENT_ID, a secret from AZURE_CLIENT_SECRET, a certificate from
// AZURE_CLIENT_CERTIFICATE_PATH and AZURE_CLIENT_CERTIFICATE_PASSWORD: nothing
// secret is configuration.
type Identity struct {
	Kind     string // ClientSecret when empty
	TenantID string
	ClientID string // for ManagedIdentity a user-assigned identity; empty is system-assigned
}

// Config configures the route.
type Config struct {
	// ID is the route id; empty is DefaultRouteID.
	ID vocab.RouteID
	// Endpoint is the resource root ("https://name.openai.azure.com"); required.
	Endpoint string
	// Wire is llm.WireOpenAIChat (empty) or llm.WireOpenAIResponses.
	Wire llm.Wire
	// APIVersion is the api-version query value; empty is the wire's default.
	APIVersion string
	// Identity selects the credential.
	Identity Identity
	// Credential replaces Identity's credential (tests); nil constructs it on the
	// first attempt.
	Credential azcore.TokenCredential
	// Chain sends the credential's own requests to the authority through egress
	// under the gate's permits for the route's credential origins (P-60); nil
	// refuses every such request.
	Chain *transport.Credentials
	// Dir holds the shared token and the store lock: the home's secrets
	// directory; required.
	Dir string
	// Transport sends the model requests; required.
	Transport *transport.Transport
	// Models are the deployment names; required.
	Models []llm.Model
	// Defaults are the route's control defaults.
	Defaults vocab.Controls
	// MaxConcurrent caps the route's concurrent attempts; zero is uncapped.
	MaxConcurrent int
	// Retry is the route's retry policy; zero is llm.DefaultRetry.
	Retry llm.RetryPolicy
	// Diagnose receives the encoder's diagnostics; nil drops them.
	Diagnose func(string)
}

// Route is the Azure Entra route over cfg. It reads no credential: the identity
// is constructed on the first attempt and a token taken on every one.
func Route(cfg Config) (llm.Route, error) {
	if cfg.Wire == "" {
		cfg.Wire = llm.WireOpenAIChat
	}
	switch {
	case cfg.Transport == nil:
		return llm.Route{}, errors.New("azure-entra: no transport")
	case len(cfg.Models) == 0:
		return llm.Route{}, errors.New("azure-entra: no models")
	case strings.TrimSpace(cfg.Endpoint) == "":
		return llm.Route{}, errors.New("azure-entra: no endpoint")
	case cfg.Dir == "":
		return llm.Route{}, errors.New("azure-entra: no secrets directory")
	case cfg.Wire != llm.WireOpenAIChat && cfg.Wire != llm.WireOpenAIResponses:
		return llm.Route{}, errors.New("azure-entra: wire " + string(cfg.Wire) + " is neither " + string(llm.WireOpenAIChat) + " nor " + string(llm.WireOpenAIResponses))
	}
	switch cfg.Identity.Kind {
	case ClientSecret, ClientCertificate, WorkloadIdentity, ManagedIdentity, AzureCLI, "":
	default:
		return llm.Route{}, errors.New("azure-entra: identity kind " + cfg.Identity.Kind + " is unknown")
	}
	cfg.Identity = cfg.Identity.resolved()
	if cfg.ID == "" {
		cfg.ID = DefaultRouteID
	}
	if cfg.APIVersion == "" {
		cfg.APIVersion = ChatAPIVersion
		if cfg.Wire == llm.WireOpenAIResponses {
			cfg.APIVersion = ResponsesAPIVersion
		}
	}
	if cfg.Retry == (llm.RetryPolicy{}) {
		cfg.Retry = llm.DefaultRetry()
	}
	cfg.Endpoint = strings.TrimSuffix(cfg.Endpoint, "/")
	w := openaichat.Wire
	if cfg.Wire == llm.WireOpenAIResponses {
		w = openairesp.Wire
	}
	return llm.Route{
		ID:            cfg.ID,
		Wire:          cfg.Wire,
		Models:        append([]llm.Model(nil), cfg.Models...),
		Defaults:      cfg.Defaults,
		MaxConcurrent: cfg.MaxConcurrent,
		Retry:         cfg.Retry,
		Adapter:       &adapter{cfg: cfg, w: w, cred: cfg.Credential},
	}, nil
}

// URL is the streaming endpoint of deployment: the deployment's Chat Completions,
// or the resource's Responses with the deployment named in the body.
func URL(endpoint string, wire llm.Wire, apiVersion, deployment string) string {
	q := "?api-version=" + url.QueryEscape(apiVersion)
	if wire == llm.WireOpenAIResponses {
		return strings.TrimSuffix(endpoint, "/") + "/openai/responses" + q
	}
	return strings.TrimSuffix(endpoint, "/") + "/openai/deployments/" + url.PathEscape(deployment) + "/chat/completions" + q
}

// TokenPath is the shared token of identity in dir: one file per resolved
// identity and scope, beside the store lock.
func TokenPath(dir string, id Identity) string {
	id = id.resolved()
	key := id.Kind + "\x00" + id.TenantID + "\x00" + id.ClientID + "\x00" + Scope
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(dir, "azure-entra-"+hex.EncodeToString(sum[:8])+".json")
}

// resolved is id with its kind defaulted and its empty ids taken from
// AZURE_TENANT_ID and AZURE_CLIENT_ID: the one identity both the credential is
// constructed from and the shared token is kept under.
func (id Identity) resolved() Identity {
	if id.Kind == "" {
		id.Kind = ClientSecret
	}
	id.TenantID, id.ClientID = or(id.TenantID, "AZURE_TENANT_ID"), or(id.ClientID, "AZURE_CLIENT_ID")
	return id
}

type adapter struct {
	cfg Config
	w   keyed.Wire

	mu    sync.Mutex
	cred  azcore.TokenCredential
	token shared
}

// shared is the token kept in the secrets directory.
type shared struct {
	Token     string    `json:"token"`
	ExpiresOn time.Time `json:"expiresOn"`
}

func (s shared) fresh(now time.Time) bool {
	return s.Token != "" && s.ExpiresOn.After(now.Add(refreshMargin))
}

func (a *adapter) Prepare(_ context.Context, route vocab.RouteID, model string, cfg vocab.CallConfig) (llm.Call, error) {
	if route != a.cfg.ID {
		return nil, transport.Fail(vocab.CodeNoRoute, "azure-entra: asked for route %q", route)
	}
	return &call{a: a, model: model, call: cfg}, nil
}

// credential constructs the identity's credential once. A missing input fails
// with llm/missing-credential and nothing is sent.
func (a *adapter) credential() (azcore.TokenCredential, error) {
	if a.cred != nil {
		return a.cred, nil
	}
	id := a.cfg.Identity
	tenant, client := id.TenantID, id.ClientID
	// Every request a credential sends goes through Chain (P-60): azure-cli would
	// run az, whose requests no egress client carries, and a route that names no
	// credential origin has no client for the authority.
	if id.Kind == AzureCLI {
		return nil, transport.Fail(vocab.CodeMissingCredential, "azure-entra: the azure-cli identity is not supported: az's token requests would not go through egress (P-60)")
	}
	if len(a.cfg.Chain.Origins()) == 0 {
		return nil, transport.Fail(vocab.CodeMissingCredential, "azure-entra: %s identity: the route names no credentialOrigins for the Entra authority or the identity endpoint", id.Kind)
	}
	co := azcore.ClientOptions{Transport: a.cfg.Chain}
	missing := func(what string) error {
		return transport.Fail(vocab.CodeMissingCredential, "azure-entra: %s identity: %s is not set", id.Kind, what)
	}
	var cred azcore.TokenCredential
	var err error
	switch id.Kind {
	case ClientSecret, ClientCertificate:
		if tenant == "" || client == "" {
			return nil, missing("the tenant or client id (AZURE_TENANT_ID, AZURE_CLIENT_ID)")
		}
		if id.Kind == ClientSecret {
			s := os.Getenv("AZURE_CLIENT_SECRET")
			if s == "" {
				return nil, missing("AZURE_CLIENT_SECRET")
			}
			cred, err = azidentity.NewClientSecretCredential(tenant, client, s,
				&azidentity.ClientSecretCredentialOptions{ClientOptions: co, DisableInstanceDiscovery: true})
			break
		}
		path := os.Getenv("AZURE_CLIENT_CERTIFICATE_PATH")
		if path == "" {
			return nil, missing("AZURE_CLIENT_CERTIFICATE_PATH")
		}
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil, transport.Fail(vocab.CodeMissingCredential, "azure-entra: the client certificate cannot be read: %s", clip(rerr.Error()))
		}
		certs, key, perr := azidentity.ParseCertificates(data, []byte(os.Getenv("AZURE_CLIENT_CERTIFICATE_PASSWORD")))
		if perr != nil {
			return nil, transport.Fail(vocab.CodeInvalidCredential, "azure-entra: the client certificate does not parse: %s", clip(perr.Error()))
		}
		cred, err = azidentity.NewClientCertificateCredential(tenant, client, certs, key,
			&azidentity.ClientCertificateCredentialOptions{ClientOptions: co, DisableInstanceDiscovery: true})
	case WorkloadIdentity:
		cred, err = azidentity.NewWorkloadIdentityCredential(&azidentity.WorkloadIdentityCredentialOptions{
			ClientOptions: co, TenantID: tenant, ClientID: client, DisableInstanceDiscovery: true})
	case ManagedIdentity:
		o := &azidentity.ManagedIdentityCredentialOptions{ClientOptions: co}
		if client != "" {
			o.ID = azidentity.ClientID(client)
		}
		cred, err = azidentity.NewManagedIdentityCredential(o)
	}
	if err != nil {
		return nil, transport.Fail(vocab.CodeMissingCredential, "azure-entra: %s identity: %s", id.Kind, clip(err.Error()))
	}
	a.cred = cred
	return cred, nil
}

func (a *adapter) read() shared {
	var s shared
	if b, err := fsx.ReadFile(TokenPath(a.cfg.Dir, a.cfg.Identity)); err == nil {
		_ = json.Unmarshal(b, &s)
	}
	return s
}

// bearer is a token fresh for this attempt: the process's own, the one another
// process shared, or a new one requested under the store lock. The lock holder
// reads the shared token again first, so of the processes that want a token at
// once only the first requests one.
func (a *adapter) bearer(ctx context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	// A credential origin the gate does not list fails here, before any request
	// and before any cached token is used: warm and cold caches refuse alike.
	if err := a.cfg.Chain.Ready(); err != nil {
		return "", err
	}
	if a.token.fresh(time.Now()) {
		return a.token.Token, nil
	}
	cred, err := a.credential()
	if err != nil {
		return "", err
	}
	if s := a.read(); s.fresh(time.Now()) {
		a.token = s
		return s.Token, nil
	}
	if err := os.MkdirAll(a.cfg.Dir, 0o700); err != nil {
		return "", transport.Fail(vocab.CodeTransport, "azure-entra: the secrets directory: %s", clip(err.Error()))
	}
	wait, cancel := context.WithTimeout(ctx, lockWait)
	defer cancel()
	lock, err := fsx.Lock(wait, filepath.Join(a.cfg.Dir, file.LockFileName))
	if err != nil {
		if ctx.Err() != nil {
			return "", context.Cause(ctx)
		}
		return "", transport.Fail(vocab.CodeTransport, "azure-entra: the secret store's lock was not free within %s", lockWait)
	}
	defer lock.Unlock()
	if s := a.read(); s.fresh(time.Now()) {
		a.token = s
		return s.Token, nil
	}
	tok, err := cred.GetToken(wait, policy.TokenRequestOptions{Scopes: []string{Scope}})
	if err != nil || tok.Token == "" {
		if ctx.Err() != nil {
			return "", context.Cause(ctx)
		}
		code, msg := vocab.CodeMissingCredential, "the credential returned no token"
		var auth *azidentity.AuthenticationFailedError
		if errors.As(err, &auth) {
			code = vocab.CodeInvalidCredential
		}
		if err != nil {
			msg = err.Error()
		}
		return "", transport.Fail(code, "azure-entra: no Entra token: %s", clip(msg))
	}
	a.token = shared{Token: tok.Token, ExpiresOn: tok.ExpiresOn.UTC()}
	b, err := json.Marshal(a.token)
	if err == nil {
		err = fsx.WriteFile(TokenPath(a.cfg.Dir, a.cfg.Identity), b, fsx.Options{Perm: 0o600, Durable: true})
	}
	if err != nil {
		return "", transport.Fail(vocab.CodeTransport, "azure-entra: the shared token was not written: %s", clip(err.Error()))
	}
	return a.token.Token, nil
}

type call struct {
	a     *adapter
	model string
	call  vocab.CallConfig
}

// Attempt encodes req, takes a fresh token, posts and decodes the stream. No
// model request is sent unless a token was taken; the token and the identity's
// secret material are masked out of every failure text the attempt returns.
func (c *call) Attempt(ctx context.Context, req session.Request) iter.Seq2[vocab.Chunk, error] {
	var red keyed.Redactor
	red.Add(os.Getenv("AZURE_CLIENT_SECRET"), os.Getenv("AZURE_CLIENT_CERTIFICATE_PASSWORD"))
	return keyed.Masked("azure-entra", c.attempt(ctx, req, &red), red.Mask)
}

func (c *call) attempt(ctx context.Context, req session.Request, red *keyed.Redactor) iter.Seq2[vocab.Chunk, error] {
	a := c.a
	return func(yield func(vocab.Chunk, error) bool) {
		body, diags, err := a.w.Encode(req, c.model, c.call)
		if err != nil {
			yield(nil, err)
			return
		}
		if a.cfg.Diagnose != nil {
			for _, d := range diags {
				a.cfg.Diagnose(d)
			}
		}
		tok, err := a.bearer(ctx)
		if err != nil {
			yield(nil, err)
			return
		}
		red.Add(tok)
		h := a.w.Header.Clone()
		h.Set("Authorization", "Bearer "+tok)
		classify := func(status int, hd http.Header, b []byte) *vocab.Failure {
			f := a.w.Classify(status, hd, b)
			f.Message = "azure-entra: " + f.Message
			return f
		}
		resp, err := a.cfg.Transport.Post(ctx, transport.Request{
			URL: URL(a.cfg.Endpoint, a.cfg.Wire, a.cfg.APIVersion, c.model), Header: h, Body: body, Classify: classify,
		})
		if err != nil {
			yield(nil, err)
			return
		}
		defer resp.Body.Close()
		for chunk, err := range a.w.Decode(resp.Body, classify) {
			var f *vocab.Failure
			if err != nil && errors.As(err, &f) && f.RequestID == "" {
				f.RequestID = resp.RequestID
			}
			if fin, ok := chunk.(vocab.Finish); ok && fin.Failure != nil && fin.Failure.RequestID == "" {
				fin.Failure.RequestID = resp.RequestID
			}
			if !yield(chunk, err) || err != nil {
				return
			}
		}
	}
}

func or(v, env string) string {
	if v != "" {
		return v
	}
	return os.Getenv(env)
}

func clip(s string) string {
	const max = 512
	s = strings.ToValidUTF8(s, "\uFFFD")
	if len(s) > max {
		s = strings.ToValidUTF8(s[:max], "") + "…"
	}
	return s
}
