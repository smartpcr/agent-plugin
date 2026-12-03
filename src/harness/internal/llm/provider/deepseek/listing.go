package deepseek

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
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
// version ("" in a shipped build: any minimum version is unmet).
func ParseListing(body []byte, compat string) (Listing, error) {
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
		out.Models = append(out.Models, entry(id, row, compat))
	}
	if len(out.Models) == 0 {
		return Listing{}, transport.Fail(vocab.CodeMalformedResponse, "deepseek: the model listing names no model")
	}
	return out, nil
}

func entry(id string, row map[string]json.RawMessage, compat string) Listed {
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
	case min != "" && !meets(compat, min):
		e.Unavailable = "needs a newer build (minimum version " + min + ")"
	}
	return e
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

// meets reports whether dotted numeric version have is at least want; an unset
// or unreadable have meets nothing.
func meets(have, want string) bool {
	h, w := strings.Split(have, "."), strings.Split(want, ".")
	if have == "" {
		return false
	}
	for i := range max(len(h), len(w)) {
		a, b := part(h, i), part(w, i)
		if a < 0 || b < 0 {
			return false
		}
		if a != b {
			return a > b
		}
	}
	return true
}

func part(p []string, i int) int {
	if i >= len(p) {
		return 0
	}
	n, err := strconv.Atoi(p[i])
	if err != nil || n < 0 {
		return -1
	}
	return n
}

// ListedModels is the route's catalogue: the embedded Models, then every
// available listed model the catalogue does not name, in listing order.
func ListedModels(l Listing) []llm.Model {
	out := slices.Clone(Models)
	for _, m := range l.Models {
		if m.Unavailable == "" && !slices.ContainsFunc(out, func(c llm.Model) bool { return c.Name == m.ID }) {
			out = append(out, llm.Model{Name: m.ID})
		}
	}
	return out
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
	// Load and Save keep the last good listing across starts; nil keeps it in
	// memory only.
	Load func(ctx context.Context) (Listing, bool, error)
	Save func(ctx context.Context, l Listing) error
	// OnChange is told each listing whose models differ from the last
	// (llm.ModelsChanged).
	OnChange func(Listing)
	// Owner bounds Touch's background refresh; nil is context.Background.
	Owner context.Context
}

// Lister reads the vendor's listing with the route's credential and transport.
type Lister struct {
	cfg Config
	o   ListOptions

	mu      sync.Mutex
	cur     Listing
	have    bool
	at      time.Time
	tried   time.Time // the last read attempt; a failure waits out the TTL too
	closed  bool
	running bool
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
	return &Lister{cfg: cfg, o: o}, nil
}

// Current is the listing last read or loaded, and whether there is one.
func (l *Lister) Current(ctx context.Context) (Listing, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.have && l.o.Load != nil {
		if got, ok, err := l.o.Load(ctx); err == nil && ok {
			got.Stale = true
			l.cur, l.have = got, true
		}
	}
	return l.cur, l.have
}

// Refresh reads the listing unless the last read is within the TTL. On a failed
// read the last good listing is returned marked stale, with the error.
func (l *Lister) Refresh(ctx context.Context) (Listing, error) {
	l.mu.Lock()
	if l.have && !l.cur.Stale && l.o.Now().Sub(l.at) < l.o.TTL {
		cur := l.cur
		l.mu.Unlock()
		return cur, nil
	}
	l.tried = l.o.Now()
	l.mu.Unlock()
	got, err := l.read(ctx)
	if err != nil {
		cur, ok := l.Current(ctx)
		if ok {
			cur.Stale = true
		}
		return cur, err
	}
	l.mu.Lock()
	changed := !l.have || !sameModels(l.cur, got)
	l.cur, l.have, l.at = got, true, l.o.Now()
	l.mu.Unlock()
	if l.o.Save != nil {
		_ = l.o.Save(ctx, got)
	}
	if changed && l.o.OnChange != nil {
		l.o.OnChange(got)
	}
	return got, nil
}

// Touch refreshes in the background when the listing is due, at most one at a
// time; it is the route's access hook. Nothing starts after Close.
func (l *Lister) Touch() {
	l.mu.Lock()
	due := l.tried.IsZero() || l.o.Now().Sub(l.tried) >= l.o.TTL
	if l.closed || l.running || !due {
		l.mu.Unlock()
		return
	}
	l.running = true
	l.bg.Add(1)
	l.mu.Unlock()
	go func() {
		defer l.bg.Done()
		_, _ = l.Refresh(l.o.Owner)
		l.mu.Lock()
		l.running = false
		l.mu.Unlock()
	}()
}

// Close stops admitting refreshes and joins the one running.
func (l *Lister) Close() {
	l.mu.Lock()
	l.closed = true
	l.mu.Unlock()
	l.bg.Wait()
}

func (l *Lister) read(ctx context.Context) (Listing, error) {
	mask := l.cfg.Secrets.MaskString
	key, _, err := l.cfg.Secrets.Resolve(ctx, l.cfg.Key)
	if err != nil {
		return Listing{}, transport.Fail(vocab.CodeMissingCredential, "deepseek: listing: %s", mask(err.Error()))
	}
	h := Headers(key)
	h.Del("content-type")
	h.Set("accept", "application/json")
	resp, err := l.cfg.Transport.Post(ctx, transport.Request{Method: http.MethodGet, URL: ListingURL(l.cfg.BaseURL), Header: h, Classify: Classify(mask)})
	if err != nil {
		return Listing{}, masked(err, mask)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxListingBytes+1))
	if err != nil {
		return Listing{}, masked(err, mask)
	}
	if len(body) > maxListingBytes {
		return Listing{}, transport.Fail(vocab.CodeMalformedResponse, "deepseek: the model listing is over %d bytes", maxListingBytes)
	}
	return ParseListing(body, l.o.Compat)
}

func sameModels(a, b Listing) bool {
	return slices.EqualFunc(a.Models, b.Models, func(x, y Listed) bool {
		return x.ID == y.ID && x.Unavailable == y.Unavailable
	})
}
