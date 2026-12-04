package builtin

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"maps"
	"net/url"
	"path/filepath"
	"reflect"
	"slices"
	"sync/atomic"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/account"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/claudecode"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/deepseek"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/wire/anthropic"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
)

// ClaudeCodeName is the catalogue name of the release claude-code route item
// (K1, DH-D-LLM-12): it registers the claude-code route (claudecode.Route) over
// the user's installed, signed-in Claude Code client. No shipped profile or
// preset mounts it (optional.yml), so a default dsh sends nothing off the
// machine; a configuration layer inserts it, and cli.headless's route config
// (or the SDK's session/model/set) selects it.
const ClaudeCodeName = "llm.claude-code"

// ClaudeCodeConfig is llm.claude-code's configuration. It has no sandbox field:
// the one unconfined-helper exemption the client needs is compiled in
// (unconfinedHelpers), so no layer can widen it.
type ClaudeCodeConfig struct {
	// Program is the client's absolute path; empty looks up "claude" on the
	// child's PATH.
	Program string `json:"program,omitempty"`
	// Models are the route's model names; empty is the client's aliases
	// (claudecode.Models). A name of claudecode.Models keeps its efforts.
	Models []string `json:"models,omitempty"`
	// TempDir is the parent of the attempt directories; empty is the system's.
	TempDir string `json:"tempDir,omitempty"`
	// Env are extra variables for the client. A name the secret store reports
	// as a secret name is refused, as is one the route removes.
	Env map[string]string `json:"env,omitempty"`
	// MaxConcurrent caps the route's concurrent attempts; zero is uncapped.
	MaxConcurrent int `json:"maxConcurrent,omitempty"`
}

// claudeCodeReason is why the client runs unconfined.
const claudeCodeReason = "the signed-in Claude Code client needs its own configuration home and network (DH-D-LLM-12, DH-ADR-LLM-10)"

// unconfinedHelpers are the helper kinds a release item lets run unconfined,
// with their reasons: only the claude-code client (INV-G2). A release item
// builds its helper resolver from this map and nothing else.
var unconfinedHelpers = map[string]string{string(claudecode.RouteID): claudeCodeReason}

// claudeCodeEnv is cfg.Env as NAME=value entries in name order, each name
// checked against the secret store.
func claudeCodeEnv(env map[string]string, secrets *secret.Store) ([]string, error) {
	out := make([]string, 0, len(env))
	for _, name := range slices.Sorted(maps.Keys(env)) {
		if secrets.IsSecretName(name) {
			return nil, fmt.Errorf("%s: env %q is a secret name; the client never gets a secret from configuration", ClaudeCodeName, name)
		}
		out = append(out, name+"="+env[name])
	}
	return out, nil
}

// claudeCodeModels maps names onto the route's models.
func claudeCodeModels(names []string) []llm.Model {
	if len(names) == 0 {
		return nil
	}
	out := make([]llm.Model, 0, len(names))
	for _, n := range names {
		m := llm.Model{Name: n}
		if i := slices.IndexFunc(claudecode.Models, func(k llm.Model) bool { return k.Name == n }); i >= 0 {
			m = claudecode.Models[i]
		}
		out = append(out, m)
	}
	return out
}

var claudeCode = cordis.Define(ClaudeCodeName, func(ctx *cordis.Context, cfg ClaudeCodeConfig) error {
	rt, err := llm.RuntimeKey.Get(ctx)
	if err != nil {
		return err
	}
	secrets, err := secret.Key.Get(ctx)
	if err != nil {
		return err
	}
	if cfg.Program != "" && !filepath.IsAbs(cfg.Program) {
		return fmt.Errorf("%s: program %q is not an absolute path", ClaudeCodeName, cfg.Program)
	}
	if cfg.TempDir != "" && !filepath.IsAbs(cfg.TempDir) {
		return fmt.Errorf("%s: tempDir %q is not an absolute path", ClaudeCodeName, cfg.TempDir)
	}
	if cfg.MaxConcurrent < 0 {
		return fmt.Errorf("%s: maxConcurrent %d is negative", ClaudeCodeName, cfg.MaxConcurrent)
	}
	// The stored references are named first, so a stored secret's variable is
	// refused in env and removed from the client's environment.
	if err := secrets.NameStored(ctx.Lifetime()); err != nil {
		return fmt.Errorf("%s: reading the stored secret names: %w", ClaudeCodeName, err)
	}
	env, err := claudeCodeEnv(cfg.Env, secrets)
	if err != nil {
		return err
	}
	res, err := ops.HelperResolver(ctx, unconfinedHelpers)
	if err != nil {
		return err
	}
	route, err := claudecode.Route(claudecode.Config{
		Program: cfg.Program, Models: claudeCodeModels(cfg.Models), Env: env, Secrets: secrets,
		TempDir: cfg.TempDir, MaxConcurrent: cfg.MaxConcurrent, Sandbox: res,
	})
	if err != nil {
		return fmt.Errorf("%s: %w", ClaudeCodeName, err)
	}
	_, err = ctx.Effect("llm.claude-code.register", func() (cordis.Disposer, error) {
		reg, err := rt.Register(ClaudeCodeName, route)
		if err != nil {
			return nil, err
		}
		return func() error { reg.Close(); return nil }, nil
	})
	return err
}, cordis.WithInject(llm.RuntimeKey.Name(), secret.Key.Name()))

// claudeCodeItem is the llm.claude-code catalogue item.
func claudeCodeItem() catalog.Item {
	return catalog.Item{Name: ClaudeCodeName, Component: claudeCode, Config: reflect.TypeFor[ClaudeCodeConfig]()}
}

// DeepSeekName is the catalogue name of the release DeepSeek route item (K22 of
// DSH-M2-GAPS): it registers the deepseek-official route (deepseek.Route) over
// the DeepSeek Anthropic-compatible API. No shipped profile or preset mounts it
// (optional.yml, INV-G1); a configuration layer inserts it, host.sharing must
// enable model-request for its endpoint, and cli.headless's route selects it.
const DeepSeekName = "llm.deepseek"

// DeepSeekConfig is llm.deepseek's configuration (architecture.md sec. 4.1).
type DeepSeekConfig struct {
	// BaseURL overrides deepseek.BaseURL (a gateway or a loopback test server).
	BaseURL string `json:"baseURL,omitempty"`
	// Key is the API key's secret reference ("secret://..."); empty is
	// deepseek.KeyRef. The key itself never appears in configuration.
	Key string `json:"key,omitempty"`
	// MaxConcurrent caps the route's concurrent attempts; zero is uncapped.
	MaxConcurrent int `json:"maxConcurrent,omitempty"`
	// Compat is the build's version for the vendor listing's gate; unset (the
	// shipped default) leaves every listed model with a minimum version
	// unavailable (DH-ADR-LLM-6).
	Compat string `json:"compat,omitempty"`
	// Listing is "follow" or "off"; empty follows the vendor listing on the
	// official origin only, so a custom endpoint is never asked for one unless
	// configured to (llm.md sec. 4).
	Listing string `json:"listing,omitempty"`
	// Credential is the route's credential kind: "api-key" (empty) or
	// "account", the signed-in grant. An account route never falls back to
	// the key, and is refused while vendor sign-in is disabled (M4-DIS-1).
	Credential string `json:"credential,omitempty"`
}

// deepSeekGrant is the signed-in account grant's secret reference.
var deepSeekGrant = secret.MustParse("secret://deepseek/account")

// deepSeekAccount is the route's account Authorizer: the configured kind, the
// key and the grant, released only to the route's own origin.
func deepSeekAccount(cfg DeepSeekConfig, key secret.Ref, secrets *secret.Store) (*account.Authorizer, error) {
	kind := account.Kind(cmp.Or(cfg.Credential, string(account.KindAPIKey)))
	if kind != account.KindAPIKey && kind != account.KindAccount {
		return nil, fmt.Errorf("credential %q is neither api-key nor account", cfg.Credential)
	}
	if key.IsZero() {
		key = deepseek.KeyRef
	}
	u, err := url.Parse(cmp.Or(cfg.BaseURL, deepseek.BaseURL))
	if err != nil {
		return nil, fmt.Errorf("baseURL: %w", err)
	}
	return account.NewAuthorizer(account.Config{Default: kind, APIKey: key, Grant: deepSeekGrant, InferenceOrigin: u.Scheme + "://" + u.Host}, secrets, nil), nil
}

// listingNamespace is the machine-state namespace of the last good DeepSeek
// listing, keyed by deepseek's endpoint and credential fingerprint.
const listingNamespace = "llm.deepseek.listing"

// kvListings is deepseek.ListingStore over a derived kv namespace.
type kvListings struct {
	ns *kv.Namespace[deepseek.Listing]
}

func (s kvListings) Load(_ context.Context, scope string) (deepseek.Listing, bool, error) {
	return s.ns.Get(scope)
}

func (s kvListings) Save(ctx context.Context, scope string, l deepseek.Listing) error {
	return s.ns.Update(ctx, func(tx *kv.Txn[deepseek.Listing]) error { return tx.Put(scope, l) })
}

var deepSeek = cordis.Define(DeepSeekName, func(ctx *cordis.Context, cfg DeepSeekConfig) error {
	rt, err := llm.RuntimeKey.Get(ctx)
	if err != nil {
		return err
	}
	secrets, err := secret.Key.Get(ctx)
	if err != nil {
		return err
	}
	svc, err := egress.Key.Get(ctx)
	if err != nil {
		return err
	}
	gate, err := sharing.Key.Get(ctx)
	if err != nil {
		return err
	}
	if cfg.MaxConcurrent < 0 {
		return fmt.Errorf("%s: maxConcurrent %d is negative", DeepSeekName, cfg.MaxConcurrent)
	}
	var key secret.Ref
	if cfg.Key != "" {
		if key, err = secret.Parse(cfg.Key); err != nil {
			return fmt.Errorf("%s: key: %w", DeepSeekName, err)
		}
	}
	acct, err := deepSeekAccount(cfg, key, secrets)
	if err != nil {
		return fmt.Errorf("%s: %w", DeepSeekName, err)
	}
	permit, err := gate.PermitFor(ctx.Lifetime(), sharing.ModelRequest)
	if err != nil {
		return fmt.Errorf("%s: %w", DeepSeekName, err)
	}
	tr, err := transport.New(svc, permit, transport.Options{Label: DeepSeekName, Owner: ctx.Lifetime()})
	if err != nil {
		permit.Release()
		return fmt.Errorf("%s: %w", DeepSeekName, err)
	}
	base := deepseek.Config{BaseURL: cfg.BaseURL, Key: key, Secrets: secrets, Transport: tr, MaxConcurrent: cfg.MaxConcurrent, Account: acct}
	base.Images = mountedImages(ctx)
	lister, reg, err := deepSeekLister(ctx, cfg, &base)
	if err != nil {
		permit.Release()
		return fmt.Errorf("%s: %w", DeepSeekName, err)
	}
	route, err := deepseek.Route(base)
	if err != nil {
		permit.Release()
		return fmt.Errorf("%s: %w", DeepSeekName, err)
	}
	_, err = ctx.Effect("llm.deepseek.register", func() (cordis.Disposer, error) {
		g, err := rt.Register(DeepSeekName, route)
		if err != nil {
			return nil, err
		}
		reg.Store(g)
		return func() error {
			if lister != nil {
				lister.Close()
			}
			g.Close()
			permit.Release()
			return nil
		}, nil
	})
	return err
}, cordis.WithInject(llm.RuntimeKey.Name(), secret.Key.Name(), egress.Key.Name(), sharing.Key.Name()))

// deepSeekLister sets base's lister when the route follows the vendor listing:
// the last good listing is kept in machine state when storage.db is mounted,
// and a changed listing replaces the route's models atomically (a call already
// prepared keeps the route it captured), then notifies llm.ModelsChanged.
func deepSeekLister(ctx *cordis.Context, cfg DeepSeekConfig, base *deepseek.Config) (*deepseek.Lister, *atomic.Pointer[llm.Registration], error) {
	reg := &atomic.Pointer[llm.Registration]{}
	follow, err := deepseek.FollowsListing(cfg.Listing, cfg.BaseURL)
	if err != nil || !follow {
		return nil, reg, err
	}
	log := ctx.Logger()
	o := deepseek.ListOptions{Compat: cfg.Compat, Owner: ctx.Lifetime(), Warn: func(err error) { log.Warnf("%s: %v", DeepSeekName, err) }}
	if db, ok := kv.DBKey.Lookup(ctx); ok && db != nil {
		ns, err := kv.Open(ctx.Lifetime(), db, kv.Spec[deepseek.Listing]{Namespace: listingNamespace, Version: 1, Authority: kv.Derived})
		if err != nil {
			return nil, reg, err
		}
		o.Store = kvListings{ns}
	}
	o.OnChange = func(deepseek.Listing) {
		g := reg.Load()
		if g == nil {
			return
		}
		r, err := deepseek.Route(*base)
		if err == nil {
			err = g.Replace(r)
		}
		if err != nil {
			log.Warnf("%s: the refreshed listing was not applied: %v", DeepSeekName, err)
			return
		}
		llm.ModelsChanged.Notify(ctx, llm.ModelsUpdate{Route: deepseek.RouteID})
	}
	lister, err := deepseek.NewLister(*base, o)
	if err != nil {
		return nil, reg, err
	}
	base.Lister = lister
	return lister, reg, nil
}

// storedImages reads an image block's bytes from the attachment store, which
// verifies them against their digest; one image is read up to the request's
// default image bound.
// mountedImages reads an image from the attachment store mounted when the
// image is sent. storage.attachments is not injected (a route needs no store),
// so it may load after the route; looking it up only at boot raced it and left
// a route that refused every image.
func mountedImages(ctx *cordis.Context) func(context.Context, vocab.Image) ([]byte, error) {
	return func(c context.Context, img vocab.Image) ([]byte, error) {
		store, ok := attachments.Key.Lookup(ctx)
		if !ok || store == nil {
			return nil, fmt.Errorf("no attachment store is mounted to read %s", img.Ref)
		}
		return storedImages(store)(c, img)
	}
}

func storedImages(store *attachments.Store) func(context.Context, vocab.Image) ([]byte, error) {
	return func(ctx context.Context, img vocab.Image) ([]byte, error) {
		r, err := store.OpenRef(ctx, img.Ref)
		if err != nil {
			return nil, err
		}
		defer r.Close()
		b, err := io.ReadAll(io.LimitReader(r, anthropic.DefaultMaxImageBytes+1))
		if err == nil && len(b) > anthropic.DefaultMaxImageBytes {
			err = fmt.Errorf("the image is over %d bytes", anthropic.DefaultMaxImageBytes)
		}
		return b, err
	}
}

// deepSeekItem is the llm.deepseek catalogue item.
func deepSeekItem() catalog.Item {
	return catalog.Item{Name: DeepSeekName, Component: deepSeek, Config: reflect.TypeFor[DeepSeekConfig]()}
}
