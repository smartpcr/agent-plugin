package settings

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/claudecode"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/copilot"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/deepseek"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/gemini"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/openaichat"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/openairesp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// ReasonProvider is a provider edit the providers page refuses before any write.
const ReasonProvider herr.Reason = "settings/provider"

// ProviderNames are the keyed model route items a provider is added as
// (boot/builtin keyed.go, DH-D-LLM-4): one per protocol.
var ProviderNames = []string{"llm.openai-chat", "llm.openai-responses", "llm.gemini"}

// providerID is the tree id a new provider takes: it also names its key.
var providerID = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)

// Provider is a keyed model route of the running tree (DH-D-UISET-4): its
// configuration as the component resolved it, with its key as the secret
// reference only. Editable is set when the writable layer inserted it, so its
// models can be edited and it can be removed here.
type Provider struct {
	ID, Name, BaseURL string
	// Key is the key's secret reference ("secret://..."), "" for the vendor's.
	Key string
	// Route is the route id the entry registers: its configured one, or the
	// vendor's default.
	Route    string
	Models   []string
	Layer    string
	Editable bool
}

// vendorDefaults are each keyed protocol's default route id and key reference.
var vendorDefaults = map[string]struct {
	route vocab.RouteID
	key   string
}{
	"llm.openai-chat":      {openaichat.RouteID, openaichat.KeyRef.String()},
	"llm.openai-responses": {openairesp.RouteID, openairesp.KeyRef.String()},
	"llm.gemini":           {gemini.RouteID, gemini.KeyRef.String()},
}

// KeyUsed is the secret reference p's route resolves its key from: its own, or
// the vendor's default.
func (p Provider) KeyUsed() string {
	if p.Key != "" {
		return p.Key
	}
	return vendorDefaults[p.Name].key
}

// KeyRef is the secret reference a provider added here stores its key under.
func KeyRef(id string) string { return "secret://" + id + "/api-key" }

// Providers lists the keyed routes of the running tree, in tree order.
func (s *Service) Providers() []Provider {
	snap := s.config.Current()
	if snap == nil || snap.Report == nil {
		return nil
	}
	writable := ""
	for _, l := range snap.Layers {
		if l.Writable {
			writable = l.Label
		}
	}
	var out []Provider
	for _, pe := range snap.Report.Entries() {
		if pe.Group || pe.ID == "" || !slices.Contains(ProviderNames, pe.Name) {
			continue
		}
		p := Provider{ID: pe.ID, Name: pe.Name}
		if raw, ok := s.config.Effective(pe.ID); ok {
			var cfg struct {
				Route   string   `json:"route"`
				BaseURL string   `json:"baseURL"`
				Key     string   `json:"key"`
				Models  []string `json:"models"`
			}
			_ = json.Unmarshal(raw, &cfg)
			p.Route, p.BaseURL, p.Key, p.Models = cfg.Route, cfg.BaseURL, cfg.Key, cfg.Models
		}
		if p.Route == "" {
			p.Route = string(vendorDefaults[pe.Name].route)
		}
		if snap.Report.Index != nil {
			p.Layer, _ = snap.Report.Index.Owner(pe.ID, "")
		}
		p.Editable = writable != "" && p.Layer == writable
		out = append(out, p)
	}
	return out
}

// AddProvider inserts a keyed route of protocol name with tree id id into the
// writable layer, made against revision: its base URL, its models, id as its
// route id (so two routes of one protocol do not collide) and, as its key, only
// the reference KeyRef(id). The key itself is stored apart, through the secret
// store; this writes no secret.
func (s *Service) AddProvider(ctx context.Context, revision, name, id, baseURL string, models []string) Result {
	op, bad := s.providerOp(name, id, baseURL, models)
	if bad != nil {
		return *bad
	}
	return s.edit(ctx, config.Edit{Revision: revision, Ops: []loader.Op{op}})
}

// ConversationEntry is the name of the entry whose route and models are the
// conversation's one provider when no model catalogue is mounted.
const ConversationEntry = "host.conversation"

// AddFirstProvider is AddProvider that, in the same edit, makes the new route
// and its models the conversation's (ConversationEntry) when the running tree's
// conversation names no route yet, so a session started with no model of its
// own runs on it. A conversation already on a route is left alone.
func (s *Service) AddFirstProvider(ctx context.Context, revision, name, id, baseURL string, models []string) Result {
	op, bad := s.providerOp(name, id, baseURL, models)
	if bad != nil {
		return *bad
	}
	ops := []loader.Op{op}
	if conv, route, ok := s.conversation(); ok && route == "" {
		follow, err := pointConversation(conv, id, models)
		if err != nil {
			return refuse(id, err.Error())
		}
		ops = append(ops, follow...)
	}
	return s.edit(ctx, config.Edit{Revision: revision, Ops: ops})
}

// pointConversation is the merge of route and models onto the conversation
// entry conv.
func pointConversation(conv, route string, models []string) ([]loader.Op, error) {
	r, _ := json.Marshal(route)
	list, _ := json.Marshal(models)
	ops := make([]loader.Op, 0, 2)
	for _, f := range []struct {
		path  string
		value json.RawMessage
	}{{"config.route", r}, {"config.models", list}} {
		m, err := mergeOp(conv, f.path, f.value)
		if err != nil {
			return nil, err
		}
		ops = append(ops, m)
	}
	return ops, nil
}

// conversation is the id and route of the running ConversationEntry, ok when
// there is one and its config reads.
func (s *Service) conversation() (id, route string, ok bool) {
	snap := s.config.Current()
	if snap == nil || snap.Report == nil {
		return "", "", false
	}
	for _, pe := range snap.Report.Entries() {
		if pe.Group || pe.ID == "" || pe.Name != ConversationEntry {
			continue
		}
		raw, ok := s.config.Effective(pe.ID)
		if !ok {
			return "", "", false
		}
		var cfg struct {
			Route string `json:"route"`
		}
		if len(raw) > 0 && json.Unmarshal(raw, &cfg) != nil {
			return "", "", false
		}
		return pe.ID, cfg.Route, true
	}
	return "", "", false
}

// providerOp is the insert of a keyed route AddProvider writes, or why not.
func (s *Service) providerOp(name, id, baseURL string, models []string) (loader.Op, *Result) {
	no := func(r Result) (loader.Op, *Result) { return loader.Op{}, &r }
	if !slices.Contains(ProviderNames, name) {
		return no(refuse(id, "not a provider protocol: "+name))
	}
	if !providerID.MatchString(id) {
		return no(refuse(id, "an id is a lowercase letter, then lowercase letters, digits and dashes (at most 40)"))
	}
	if why := s.routeTaken(id); why != "" {
		return no(refuse(id, why))
	}
	if baseURL != "" {
		u, err := url.Parse(baseURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
			return no(refuse(id, "the base URL is an http or https address without credentials"))
		}
	}
	if bad := checkModels(id, models); bad != nil {
		return no(*bad)
	}
	cfg, err := json.Marshal(map[string]any{"route": id, "baseURL": baseURL, "key": KeyRef(id), "models": models})
	if err != nil {
		return no(refuse(id, err.Error()))
	}
	return loader.Op{Kind: loader.OpInsert, Entries: []loader.EntryOptions{{ID: id, Name: name, Config: cfg}}}, nil
}

// builtinRoutes are the route ids the shipped route items register: the keyed
// vendors' defaults (taken by a keyed entry without a route) and the client
// routes. A new provider's id is its route id, so it must not be one of them.
var builtinRoutes = []vocab.RouteID{openaichat.RouteID, openairesp.RouteID, gemini.RouteID,
	claudecode.RouteID, copilot.RouteID, deepseek.RouteID}

// routeTaken is why id cannot be a new route id ("" when it can): it is a
// built-in route's id, or another entry of the tree (in any layer) resolves its
// route to it. Registering it would fail the reload with llm.ErrDuplicateRoute
// and leave the writable layer holding an entry the tree cannot start.
func (s *Service) routeTaken(id string) string {
	if slices.Contains(builtinRoutes, vocab.RouteID(id)) {
		return fmt.Sprintf("%q is a built-in route id; pick another id", id)
	}
	snap := s.config.Current()
	if snap == nil || snap.Report == nil {
		return ""
	}
	for _, pe := range snap.Report.Entries() {
		if pe.Group || pe.ID == "" {
			continue
		}
		raw, ok := s.config.Effective(pe.ID)
		if !ok {
			continue
		}
		var cfg struct {
			Route string `json:"route"`
		}
		if json.Unmarshal(raw, &cfg) == nil && cfg.Route == id {
			return fmt.Sprintf("the entry %q already uses the route %q; pick another id", pe.ID, id)
		}
	}
	return ""
}

// SetModels replaces the models of the provider id the writable layer inserted,
// and, in the same edit, the conversation's when it runs on id's route, so its
// default model stays one the route serves.
func (s *Service) SetModels(ctx context.Context, revision, id string, models []string) Result {
	if bad := s.ownProvider(id); bad != nil {
		return *bad
	}
	if bad := checkModels(id, models); bad != nil {
		return *bad
	}
	value, err := json.Marshal(models)
	if err != nil {
		return refuse(id, err.Error())
	}
	op, err := mergeOp(id, "config.models", value)
	if err != nil {
		return refuse(id, err.Error())
	}
	ops := []loader.Op{op}
	if conv, route, ok := s.conversation(); ok && route != "" && route == s.routeOf(id) {
		follow, err := pointConversation(conv, route, models)
		if err != nil {
			return refuse(id, err.Error())
		}
		ops = append(ops, follow...)
	}
	return s.edit(ctx, config.Edit{Revision: revision, Ops: ops})
}

// RemoveProvider removes the provider id the writable layer inserted and, in the
// same edit, moves the conversation off id's route when it runs on it, so no
// default names a route that is gone: onto the first remaining provider that
// lists a model and whose key resolves (keyed, as setup.State decides a model is
// usable; a nil keyed resolves none), or onto no route when none does. Its key
// stays in the secret store; deleting it is the caller's separate step.
func (s *Service) RemoveProvider(ctx context.Context, revision, id string, keyed func(ctx context.Context, ref string) bool) Result {
	if bad := s.ownProvider(id); bad != nil {
		return *bad
	}
	ops := []loader.Op{{Kind: loader.OpRemove, ID: id}}
	if conv, route, ok := s.conversation(); ok && route != "" && route == s.routeOf(id) {
		next, models := "", []string(nil)
		for _, p := range s.Providers() {
			usable := p.KeyUsed() == "" || keyed != nil && keyed(ctx, p.KeyUsed())
			if p.ID != id && p.Route != route && len(p.Models) > 0 && usable {
				next, models = p.Route, p.Models
				break
			}
		}
		follow, err := pointConversation(conv, next, models)
		if err != nil {
			return refuse(id, err.Error())
		}
		ops = append(ops, follow...)
	}
	return s.edit(ctx, config.Edit{Revision: revision, Ops: ops})
}

// routeOf is the route provider id serves ("" when there is no such provider).
func (s *Service) routeOf(id string) string {
	for _, p := range s.Providers() {
		if p.ID == id {
			return p.Route
		}
	}
	return ""
}

// ownProvider refuses an id that is not a provider the writable layer inserted:
// a provider of another layer is not edited from here.
func (s *Service) ownProvider(id string) *Result {
	for _, p := range s.Providers() {
		if p.ID == id {
			if !p.Editable {
				r := refuse(id, "the "+p.Layer+" layer adds this provider; it is not edited here")
				return &r
			}
			return nil
		}
	}
	r := refuse(id, "no such provider")
	return &r
}

func checkModels(id string, models []string) *Result {
	if len(models) == 0 {
		r := refuse(id, "name at least one model")
		return &r
	}
	for _, m := range models {
		if m == "" || strings.ContainsAny(m, " \t\r\n") {
			r := refuse(id, fmt.Sprintf("%q is not a model name", m))
			return &r
		}
	}
	return nil
}

func refuse(id, why string) Result {
	return failed(herr.New(ReasonProvider, why), loader.Issue{Path: id, Message: why})
}

// edit checks the candidate of e, then applies it through config.Service.Apply.
func (s *Service) edit(ctx context.Context, e config.Edit) Result {
	cand, err := s.config.Candidate(e)
	if err != nil {
		return classify(err)
	}
	if !cand.Report.OK() {
		return Result{Status: Failed, Issues: cand.Report.Issues, Err: herr.Wrap(config.ReasonRejected, cand.Report.Err(), "edit rejected")}
	}
	rev, err := s.config.Apply(ctx, e)
	if err != nil {
		return classify(err)
	}
	return Result{Status: Applied, Revision: rev}
}
