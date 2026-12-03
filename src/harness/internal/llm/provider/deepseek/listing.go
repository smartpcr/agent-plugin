package deepseek

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/version"
)

// ProductKey is the key a listing entry's client_requirements and
// client_metadata are read under (DH-ADR-LLM-6: upstream's product token; the
// build never claims upstream's name or version, it only reads that entry).
const ProductKey = "deepseek-harness"

// MaxBadgeText is the longest badge text shown, in characters.
const MaxBadgeText = 12

// DefaultListingTTL is how long a listing serves before an access refreshes it.
const DefaultListingTTL = 5 * time.Minute

const maxListingBytes = 1 << 20

var languageID = regexp.MustCompile(`^[a-z]{2,8}(?:-[a-z0-9]{1,8})*$`)

// ListingURL is the listing endpoint of a Messages base: /models at its origin,
// the one origin that receives the route's credential.
func ListingURL(base string) string {
	u, err := url.Parse(base)
	if err != nil {
		return strings.TrimSuffix(base, "/") + "/models"
	}
	return u.Scheme + "://" + u.Host + "/models"
}

// Badge is a validated selector badge: Text by lowercase language id, "en"
// always present, and a tone.
type Badge struct {
	Text map[string]string `json:"text"`
	Tone string            `json:"tone"`
}

// Listed is one decoded and gated listing entry. A model the build cannot drive
// or whose minimum version this build does not meet is listed with Unavailable
// set to the reason; it is never dropped and never requested.
type Listed struct {
	ID              string   `json:"id"`
	Name            string   `json:"name,omitempty"`
	MinVersion      string   `json:"minVersion,omitempty"`
	InputModalities []string `json:"inputModalities,omitempty"`
	ContextWindow   int      `json:"contextWindow,omitempty"`
	MaxOutputTokens int      `json:"maxOutputTokens,omitempty"`
	Badge           *Badge   `json:"badge,omitempty"`
	// BadgeInvalid is why a declared badge is not shown; display only.
	BadgeInvalid string `json:"badgeInvalid,omitempty"`
	Unavailable  string `json:"unavailable,omitempty"`
	// Code is the failure a refused request gets: llm/client-upgrade-required
	// for the version gate, llm/model-unsupported otherwise.
	Code vocab.Code `json:"code,omitempty"`
}

// Listing is a decoded listing in listing order. Skipped counts rows without a
// usable id and repeated ids; Stale marks the last good listing served because
// a refresh failed.
type Listing struct {
	Models  []Listed `json:"models"`
	Skipped int      `json:"skipped"`
	Stale   bool     `json:"stale,omitempty"`
}

// ParseListing decodes a /models body row by row, so one bad row never rejects
// the listing, and gates each entry against compat, this build's compatibility
// version ("" in a shipped build: any minimum version is unmet). Versions are
// semantic versions compared by util/version, pre-releases included.
func ParseListing(body []byte, compat string) (Listing, error) {
	have, err := compatVersion(compat)
	if err != nil {
		return Listing{}, err
	}
	var top struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &top); err != nil || top.Data == nil {
		return Listing{}, transport.Fail(vocab.CodeMalformedResponse, "deepseek: the model listing has no data array")
	}
	var out Listing
	seen := map[string]bool{}
	for _, raw := range top.Data {
		var row map[string]json.RawMessage
		var id string
		if json.Unmarshal(raw, &row) != nil || json.Unmarshal(row["id"], &id) != nil || id == "" || seen[id] {
			out.Skipped++
			continue
		}
		seen[id] = true
		out.Models = append(out.Models, entry(id, row, have))
	}
	if len(out.Models) == 0 {
		return Listing{}, transport.Fail(vocab.CodeMalformedResponse, "deepseek: the model listing names no model")
	}
	return out, nil
}

func compatVersion(compat string) (version.Version, error) {
	if compat == "" {
		return version.Version{}, nil
	}
	v, err := version.Parse(compat)
	if err != nil {
		return version.Version{}, fmt.Errorf("deepseek: compat: %w", err)
	}
	return v, nil
}

func entry(id string, row map[string]json.RawMessage, have version.Version) Listed {
	e := Listed{ID: id}
	_ = json.Unmarshal(row["name"], &e.Name)
	min, reqErr := requirement(row["client_requirements"])
	e.MinVersion = min
	e.Badge, e.BadgeInvalid = badge(row["client_metadata"])
	why := capabilities(row, &e)
	switch {
	case why != "":
		e.Unavailable = why
	case reqErr != "":
		e.Unavailable = reqErr
	case min != "":
		gate(&e, have)
	}
	if e.Unavailable != "" && e.Code == "" {
		e.Code = vocab.CodeModelUnsupported
	}
	return e
}

// gate refuses e when this build does not meet its minimum version.
func gate(e *Listed, have version.Version) {
	want, err := version.Parse(e.MinVersion)
	if err != nil {
		e.Unavailable = fmt.Sprintf("its min_version %q is not a semantic version", e.MinVersion)
		e.Code = vocab.CodeModelUnsupported
	} else if !version.AtLeast(have, want) {
		e.Unavailable = "needs a newer build (minimum version " + e.MinVersion + ")"
		e.Code = vocab.CodeClientUpgradeRequired
	}
}

// own is the ProductKey member of an optional object: null or absent is none,
// ok false is a value that is not an object.
func own(raw json.RawMessage) (json.RawMessage, bool) {
	if isNull(raw) {
		return nil, true
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return nil, false
	}
	return m[ProductKey], true
}

func isNull(raw json.RawMessage) bool { return len(raw) == 0 || string(raw) == "null" }

func requirement(raw json.RawMessage) (min, invalid string) {
	mine, ok := own(raw)
	if !ok {
		return "", "client_requirements is not an object"
	}
	if isNull(mine) {
		return "", ""
	}
	var r map[string]json.RawMessage
	if json.Unmarshal(mine, &r) != nil {
		return "", "its client requirement is not an object"
	}
	if isNull(r["min_version"]) {
		return "", ""
	}
	if json.Unmarshal(r["min_version"], &min) != nil || min == "" {
		return "", "its min_version is not a version"
	}
	return min, ""
}

func badge(raw json.RawMessage) (*Badge, string) {
	mine, ok := own(raw)
	if !ok {
		return nil, "client_metadata is not an object"
	}
	if isNull(mine) {
		return nil, ""
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(mine, &m) != nil {
		return nil, "its client metadata is not an object"
	}
	if isNull(m["badge"]) {
		return nil, ""
	}
	var b struct {
		Text json.RawMessage `json:"text"`
		Tone string          `json:"tone"`
	}
	if json.Unmarshal(m["badge"], &b) != nil {
		return nil, "its badge is not an object"
	}
	texts := map[string]string{}
	var one string
	if json.Unmarshal(b.Text, &one) == nil {
		texts["en"] = one
	} else if json.Unmarshal(b.Text, &texts) != nil {
		texts = nil
	}
	for lang, t := range texts {
		t = strings.TrimSpace(t)
		if !languageID.MatchString(lang) || !badgeText(t) {
			texts = nil
			break
		}
		texts[lang] = t
	}
	if texts["en"] == "" {
		return nil, fmt.Sprintf("its badge text is not a string or an object of language ids including \"en\", each 1 to %d visible characters on one line", MaxBadgeText)
	}
	if !slices.Contains([]string{"neutral", "info", "success", "warning"}, b.Tone) {
		b.Tone = "neutral"
	}
	return &Badge{Text: texts, Tone: b.Tone}, ""
}

func badgeText(t string) bool {
	n := utf8.RuneCountInString(t)
	if n == 0 || n > MaxBadgeText {
		return false
	}
	visible := false
	for _, r := range t {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == '\u2028' || r == '\u2029' {
			return false
		}
		if !unicode.IsSpace(r) && !unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r) && !unicode.Is(unicode.Cf, r) {
			visible = true
		}
	}
	return visible
}

// capabilities fills e's facts and returns why the Messages route cannot drive
// the model, or "".
func capabilities(row map[string]json.RawMessage, e *Listed) string {
	var api map[string]json.RawMessage
	if json.Unmarshal(row["api_capabilities"], &api) != nil || isNull(api["anthropic_messages"]) {
		return "declares no api_capabilities.anthropic_messages"
	}
	outputs, ok := modalities(row["output_modalities"])
	if !ok || !slices.Contains(outputs, "text") {
		return "declares no text output"
	}
	inputs, ok := modalities(row["input_modalities"])
	if !ok || len(inputs) == 0 {
		return "declares no input modality this build sends"
	}
	e.InputModalities = inputs
	var okWin, okOut bool
	e.ContextWindow, okWin = capacity(row["context_window"])
	e.MaxOutputTokens, okOut = capacity(row["max_output_tokens"])
	if !okWin || !okOut {
		return "declares an invalid context_window or max_output_tokens"
	}
	return ""
}

// modalities is the text and image modalities a list declares, absent being
// text alone.
func modalities(raw json.RawMessage) ([]string, bool) {
	if len(raw) == 0 {
		return []string{"text"}, true
	}
	var all []any
	if json.Unmarshal(raw, &all) != nil || all == nil {
		return nil, false
	}
	var out []string
	for _, m := range all {
		if s, _ := m.(string); (s == "text" || s == "image") && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out, true
}

func capacity(raw json.RawMessage) (int, bool) {
	if len(raw) == 0 {
		return 0, true
	}
	var n int64
	if json.Unmarshal(raw, &n) != nil || n <= 0 || n > 1<<53 {
		return 0, false
	}
	return int(n), true
}

// ListedModels is the route's catalogue: the embedded Models, then every listed
// model the catalogue does not name, in listing order. A listed model carries
// its facts and, when refused, its reason and code: it is shown, and the
// runtime refuses it before any I/O, an embedded one included.
func ListedModels(l Listing) []llm.Model {
	out := slices.Clone(Models)
	for _, m := range l.Models {
		lm := llm.Model{Name: m.ID, ContextWindow: m.ContextWindow, MaxOutputTokens: m.MaxOutputTokens, Inputs: slices.Clone(m.InputModalities), Unavailable: m.Unavailable, UnavailableCode: m.Code}
		if i := slices.IndexFunc(out, func(c llm.Model) bool { return c.Name == m.ID }); i >= 0 {
			lm.Efforts = out[i].Efforts
			out[i] = lm
		} else {
			out = append(out, lm)
		}
	}
	return out
}

// FollowsListing resolves a route's listing setting: "follow", "off", or ""
// for the default, which follows the listing on the official origin only
// (llm.md sec. 4, deepseek.APIKeyConfig) so a custom endpoint is never asked
// for one unless configured to.
func FollowsListing(mode, base string) (bool, error) {
	switch mode {
	case "follow":
		return true, nil
	case "off":
		return false, nil
	case "":
		if base == "" {
			return true, nil
		}
		return ListingURL(base) == ListingURL(BaseURL), nil
	}
	return false, fmt.Errorf("deepseek: listing %q is not follow or off", mode)
}

// ListingStore keeps the last good listing per scope, an endpoint and
// credential fingerprint that is a keyed hash, never the key (llm.md sec. 5).
type ListingStore interface {
	Load(ctx context.Context, scope string) (Listing, bool, error)
	Save(ctx context.Context, scope string, l Listing) error
}

// ListOptions configures a Lister.
type ListOptions struct {
	// Compat is this build's compatibility version for the vendor gate; unset in
	// a shipped build (DH-ADR-LLM-6).
	Compat string
	// TTL is how long a listing serves before an access refreshes it; zero is
	// DefaultListingTTL. There is no idle timer (DH-ADR-LLM-7).
	TTL time.Duration
	Now func() time.Time
	// Store keeps the last good listing across starts, served stale until a
	// read succeeds; nil keeps it in memory only.
	Store ListingStore
	// Warn is told each failure to load or save the stored listing; nil drops it.
	Warn func(error)
	// OnChange is told each listing whose models differ from the last
	// (llm.ModelsChanged).
	OnChange func(Listing)
	// Owner bounds Touch's background refresh; nil is context.Background.
	Owner context.Context
}

// Lister reads the vendor's listing with the route's credential and transport.
// Its state belongs to one credential fingerprint (scope): when the route's key
// changes, the state is dropped and the new scope's stored listing, if any, is
// loaded, so a listing is never served for a key it was not read with.
type Lister struct {
	cfg    Config
	o      ListOptions
	compat version.Version

	mu      sync.Mutex
	synced  bool
	scopeID string // the scope cur belongs to; "" when the key does not resolve
	cur     Listing
	have    bool
	at      time.Time
	tried   time.Time // the last read attempt; a failure waits out the TTL too
	closed  bool
	running bool
	rebound bool // a rebind changed the listing; the next Touch tells OnChange
	bg      sync.WaitGroup
}

// NewLister returns the listing of cfg's route; cfg is as for Route.
func NewLister(cfg Config, o ListOptions) (*Lister, error) {
	if cfg.Secrets == nil || cfg.Transport == nil {
		return nil, errors.New("deepseek: a lister needs the secret store and the transport")
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = BaseURL
	}
	if cfg.Key.IsZero() {
		cfg.Key = KeyRef
	}
	if o.TTL <= 0 {
		o.TTL = DefaultListingTTL
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Owner == nil {
		o.Owner = context.Background()
	}
	if o.Warn == nil {
		o.Warn = func(error) {}
	}
	compat, err := compatVersion(o.Compat)
	if err != nil {
		return nil, err
	}
	return &Lister{cfg: cfg, o: o, compat: compat}, nil
}

// Current is the listing of the route's present key, read or loaded, and
// whether there is one.
func (l *Lister) Current(ctx context.Context) (Listing, bool) {
	l.sync(ctx)
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.cur, l.have
}

// sync binds the state to the present key's scope. On a change it drops the
// listing, its age and its last attempt, and loads the new scope's stored
// listing re-gated against this build. A rebind after the first that changes
// the served listing is left for the next Touch to announce.
func (l *Lister) sync(ctx context.Context) {
	var scope string
	key, _, err := l.cfg.Secrets.Resolve(ctx, l.cfg.Key)
	if err == nil {
		scope = l.scopeOf(key)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.synced && scope == l.scopeID {
		return
	}
	had, first := l.have, !l.synced
	l.synced, l.scopeID = true, scope
	l.cur, l.have, l.at, l.tried = Listing{}, false, time.Time{}, time.Time{}
	if scope != "" && l.o.Store != nil {
		got, ok, err := l.o.Store.Load(ctx, scope)
		if err != nil {
			l.o.Warn(fmt.Errorf("deepseek: the stored listing was not loaded: %w", err))
		} else if ok {
			got = regate(got, l.compat)
			got.Stale = true
			l.cur, l.have = got, true
		}
	}
	l.rebound = l.rebound || (!first && (had || l.have))
}

// regate re-applies the version gate to a stored listing: the build that
// stored it may have had another compatibility version. Refusals for any other
// reason stand.
func regate(l Listing, have version.Version) Listing {
	l.Models = slices.Clone(l.Models)
	for i := range l.Models {
		e := &l.Models[i]
		if e.Code == vocab.CodeClientUpgradeRequired {
			e.Unavailable, e.Code = "", ""
		}
		if e.Unavailable != "" || e.MinVersion == "" {
			continue
		}
		gate(e, have)
	}
	return l
}

// scopeOf is HMAC-SHA256 keyed by the credential over the listing URL: the
// same endpoint and key find their listing; the key cannot be recovered.
func (l *Lister) scopeOf(key secret.Value) string {
	mac := hmac.New(sha256.New, []byte(key.Reveal()))
	mac.Write([]byte("deepseek listing\x00" + ListingURL(l.cfg.BaseURL)))
	return hex.EncodeToString(mac.Sum(nil))
}

// Refresh reads the listing unless the last read is within the TTL. On a failed
// read the last good listing is returned marked stale, with the error. A
// listing is stored under the scope of the key it was read with, and served
// only while that is still the route's key.
func (l *Lister) Refresh(ctx context.Context) (Listing, error) {
	l.sync(ctx)
	l.mu.Lock()
	if l.have && !l.cur.Stale && l.o.Now().Sub(l.at) < l.o.TTL {
		cur := l.cur
		l.mu.Unlock()
		return cur, nil
	}
	l.tried = l.o.Now()
	l.mu.Unlock()
	got, used, err := l.read(ctx)
	if err != nil {
		cur, ok := l.Current(ctx)
		if ok {
			cur.Stale = true
		}
		return cur, err
	}
	if l.o.Store != nil {
		if err := l.o.Store.Save(ctx, used, got); err != nil {
			l.o.Warn(fmt.Errorf("deepseek: the listing was not stored: %w", err))
		}
	}
	l.mu.Lock()
	if l.scopeID != used {
		l.mu.Unlock()
		return got, nil
	}
	changed := !l.have || !sameModels(l.cur, got)
	l.cur, l.have, l.at = got, true, l.o.Now()
	l.mu.Unlock()
	if changed && l.o.OnChange != nil {
		l.o.OnChange(got)
	}
	return got, nil
}

// Touch is the route's access hook: it re-binds to the present key, telling
// OnChange when that changed the listing, and refreshes in the background when
// the listing is due, at most one at a time. Nothing starts after Close; a
// refresh running then still follows a rebind it raced.
func (l *Lister) Touch(ctx context.Context) {
	l.sync(ctx)
	l.mu.Lock()
	changed := l.rebound && l.o.OnChange != nil
	l.rebound = false
	due := l.tried.IsZero() || l.o.Now().Sub(l.tried) >= l.o.TTL
	refresh := due && !l.running
	if l.closed || (!refresh && !changed) {
		l.mu.Unlock()
		return
	}
	if refresh {
		l.running = true
	}
	scope := l.scopeID
	l.bg.Add(1)
	l.mu.Unlock()
	go func() {
		defer l.bg.Done()
		if changed {
			cur, _ := l.Current(l.o.Owner)
			l.o.OnChange(cur)
		}
		// A rebind while this refresh ran left the new scope's due refresh to
		// it: the result read under the old key is not served.
		for refresh {
			_, _ = l.Refresh(l.o.Owner)
			l.mu.Lock()
			refresh = l.scopeID != scope && (l.tried.IsZero() || l.o.Now().Sub(l.tried) >= l.o.TTL)
			scope = l.scopeID
			l.running = refresh
			l.mu.Unlock()
		}
	}()
}

// Close stops admitting refreshes and joins the one running.
func (l *Lister) Close() {
	l.mu.Lock()
	l.closed = true
	l.mu.Unlock()
	l.bg.Wait()
}

// read returns the listing and the scope of the key it was read with.
func (l *Lister) read(ctx context.Context) (Listing, string, error) {
	mask := l.cfg.Secrets.MaskString
	key, _, err := l.cfg.Secrets.Resolve(ctx, l.cfg.Key)
	if err != nil {
		return Listing{}, "", transport.Fail(vocab.CodeMissingCredential, "deepseek: listing: %s", mask(err.Error()))
	}
	h := Headers(key)
	h.Del("content-type")
	h.Set("accept", "application/json")
	resp, err := l.cfg.Transport.Post(ctx, transport.Request{Method: http.MethodGet, URL: ListingURL(l.cfg.BaseURL), Header: h, Classify: Classify(mask)})
	if err != nil {
		return Listing{}, "", masked(err, mask)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxListingBytes+1))
	if err != nil {
		return Listing{}, "", masked(err, mask)
	}
	if len(body) > maxListingBytes {
		return Listing{}, "", transport.Fail(vocab.CodeMalformedResponse, "deepseek: the model listing is over %d bytes", maxListingBytes)
	}
	got, err := ParseListing(body, l.o.Compat)
	return got, l.scopeOf(key), err
}
func sameModels(a, b Listing) bool {
	return reflect.DeepEqual(a.Models, b.Models)
}
