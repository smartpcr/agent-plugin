package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync/atomic"

	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
)

// Why a capability check refused, carried in the details of a
// plugin/capability-denied error beside the capability's name.
const (
	DenyNotGranted          = "capability-not-granted"
	DenyParameterNotGranted = "parameter-not-granted"
)

// Entry is the grant record of one installed plugin (DH-D-EXT-3, C134): what the
// owner approved, bound to the digest of the approved copy. It lives in the
// writable config layer; Validate is its load-time check.
type Entry struct {
	Dir     string       `json:"dir"`     // the source directory, absolute
	Digest  string       `json:"digest"`  // of the approved copy
	Version string       `json:"version"` // the manifest version approved
	Grants  []Capability `json:"grants,omitempty"`
	// Credentials maps a manifest credential entry to the operator's credential
	// reference; only entries granted through credential.use may appear.
	Credentials      map[string]string `json:"credentials,omitempty"`
	AcceptUnenforced bool              `json:"acceptUnenforced,omitempty"`
	// Generation counts the operator's restarts from a second process (dsh
	// plugin restart): bumping it changes the entry's configuration, so the
	// running host's reconciliation reloads the entry and the plugin starts
	// afresh with a fresh restart budget. It grants nothing.
	Generation int `json:"generation,omitempty"`
}

// Validate checks the record against the manifest and digest of the copy about to
// run. A grant is never wider than the manifest's request: every granted
// capability was requested, and its parameters are a subset of the requested
// ones. A digest or version that moved since approval voids the record.
func (e Entry) Validate(m *Manifest, digest string) error {
	var errs []error
	fail := func(reason, format string, args ...any) {
		errs = append(errs, Errorf(reason, fmt.Sprintf(format, args...)))
	}
	if !filepath.IsAbs(e.Dir) {
		fail(ReasonManifestInvalid, "the grant record's dir %q is not absolute", e.Dir)
	}
	if e.Digest != digest {
		fail(ReasonDigestMismatch, "approved %s, the copy is %s", e.Digest, digest)
	}
	if e.Version != m.Version {
		fail(ReasonIdentityMismatch, "approved version %q, the manifest says %q", e.Version, m.Version)
	}
	seen := map[string]bool{}
	credentials := map[string]bool{}
	for _, g := range e.Grants {
		key := GrantKey(g)
		if seen[key] {
			fail(ReasonCapabilityDenied, "%s is granted twice", describe(g))
			continue
		}
		seen[key] = true
		info, ok := LookupCapability(g.Name)
		if !ok {
			fail(ReasonCapabilityDenied, "%s is not a capability", g.Name)
			continue
		}
		i := slices.IndexFunc(m.Capabilities, func(c Capability) bool { return GrantKey(c) == key })
		if i < 0 {
			fail(ReasonCapabilityDenied, "%s is granted but the manifest does not request it", describe(g))
			continue
		}
		if err := narrower(info, g.Parameters, m.Capabilities[i].Parameters); err != "" {
			fail(ReasonCapabilityDenied, "%s: %s", g.Name, err)
			continue
		}
		if info.Name == CapCredentialUse {
			credentials[g.Parameters.Name] = true
		}
	}
	for name := range credentials {
		if e.Credentials[name] == "" {
			fail(ReasonCapabilityDenied, "credential %s is granted but mapped to no reference", name)
		}
	}
	for name := range e.Credentials {
		if !credentials[name] {
			fail(ReasonCapabilityDenied, "credential %s is mapped but credential.use does not grant it", name)
		}
	}
	return errors.Join(errs...)
}

// GrantKey identifies one grant or request: credential.use may appear once per
// credential, told apart by its name; every other capability appears once.
func GrantKey(c Capability) string {
	if c.Name == CapCredentialUse && c.Parameters != nil {
		return c.Name + "\x00" + c.Parameters.Name
	}
	return c.Name
}

func describe(c Capability) string {
	if c.Name == CapCredentialUse && c.Parameters != nil {
		return fmt.Sprintf("%s for credential %q", c.Name, c.Parameters.Name)
	}
	return c.Name
}

// CloneGrants deep-copies a grant set, so a holder of the copy sees no later
// change to the caller's parameters.
func CloneGrants(grants []Capability) []Capability {
	if grants == nil {
		return nil
	}
	out := make([]Capability, len(grants))
	for i, c := range grants {
		out[i] = c
		if c.Parameters != nil {
			p := *c.Parameters
			p.Tools = slices.Clone(p.Tools)
			p.Types = slices.Clone(p.Types)
			out[i].Parameters = &p
		}
	}
	return out
}

// narrower reports why granted is not within requested, or "".
func narrower(info CapabilityInfo, granted, requested *Parameters) string {
	var g, r Parameters
	if granted != nil {
		g = *granted
	}
	if requested != nil {
		r = *requested
	}
	switch info.Param {
	case ParamTools:
		if len(g.Tools) == 0 {
			return "the grant names no tools"
		}
		for _, t := range g.Tools {
			if !slices.Contains(r.Tools, t) {
				return fmt.Sprintf("tool %q is granted but not requested", t)
			}
		}
	case ParamTypes:
		if len(g.Types) == 0 {
			return "the grant names no event types"
		}
		for _, t := range g.Types {
			if !slices.Contains(r.Types, t) {
				return fmt.Sprintf("event type %q is granted but not requested", t)
			}
		}
	case ParamName:
		if g.Name == "" || g.Name != r.Name {
			return fmt.Sprintf("credential %q is granted, %q requested", g.Name, r.Name)
		}
	}
	if info.Param != ParamTools && len(g.Tools) > 0 || info.Param != ParamTypes && len(g.Types) > 0 || info.Param != ParamName && g.Name != "" {
		return "the grant carries a parameter the capability does not take"
	}
	return ""
}

// Gate is the capability gate of one protocol session (INV-7, DH-ADR-EXT-6): every
// plugin-to-host message passes Check before any handler sees it. Its grant set is
// fixed for the session; Close revokes all authority at once.
type Gate struct {
	grants map[string]Capability
	closed atomic.Bool
}

// NewGate returns the gate of a deep copy of grants: changing the caller's slice
// or parameters later does not change what the gate allows.
func NewGate(grants []Capability) *Gate {
	g := &Gate{grants: make(map[string]Capability, len(grants))}
	for _, c := range CloneGrants(grants) {
		g.grants[c.Name] = c
	}
	return g
}

// Granted reports whether capability name is held.
func (g *Gate) Granted(name string) bool {
	_, ok := g.grants[name]
	return ok && !g.closed.Load()
}

// Close revokes the grant set: every later Check refuses.
func (g *Gate) Close() { g.closed.Store(true) }

// Check decides one plugin-to-host message: a method with no row, or one only the
// host sends, is plugin/unknown-method; a method whose capability is not held, or
// whose tool or event types are outside the grant's parameters, is
// plugin/capability-denied with details naming the capability and why.
func (g *Gate) Check(method string, params json.RawMessage) *jsonrpc.Error {
	if g.closed.Load() {
		return &jsonrpc.Error{Code: jsonrpc.CodeApplication, Message: "the plugin's grants are closed", Reason: ReasonUnavailable}
	}
	row, ok := LookupMethod(method)
	if !ok || !row.FromPlugin() {
		return &jsonrpc.Error{Code: jsonrpc.CodeApplication, Message: fmt.Sprintf("%q is not a method a plugin may send", method), Reason: ReasonUnknownMethod}
	}
	if row.Needs == "" {
		return nil
	}
	grant, ok := g.grants[row.Needs]
	if !ok {
		return denied(row.Needs, DenyNotGranted, "", fmt.Sprintf("%s needs %s, which is not granted", method, row.Needs))
	}
	var p struct {
		Name  string   `json:"name"`
		Types []string `json:"types"`
	}
	switch method {
	case MethodCallTool, MethodSubscribe, MethodUnsubscribe:
		if err := json.Unmarshal(params, &p); err != nil {
			return &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: err.Error(), Reason: jsonrpc.ReasonInvalidParams}
		}
	}
	var allowed Parameters
	if grant.Parameters != nil {
		allowed = *grant.Parameters
	}
	switch method {
	case MethodCallTool:
		if !slices.Contains(allowed.Tools, p.Name) {
			return denied(row.Needs, DenyParameterNotGranted, p.Name, fmt.Sprintf("tool %q is not granted to %s", p.Name, row.Needs))
		}
	case MethodSubscribe, MethodUnsubscribe:
		// An empty list is refused so no later handler can read it as "every type".
		if len(p.Types) == 0 {
			return denied(row.Needs, DenyParameterNotGranted, "", fmt.Sprintf("%s names no event types; each type must be granted to %s", method, row.Needs))
		}
		for _, t := range p.Types {
			if !slices.Contains(allowed.Types, t) {
				return denied(row.Needs, DenyParameterNotGranted, t, fmt.Sprintf("event type %q is not granted to %s", t, row.Needs))
			}
		}
	}
	return nil
}

func denied(capability, why, parameter, msg string) *jsonrpc.Error {
	d, _ := json.Marshal(struct {
		Capability string `json:"capability"`
		Reason     string `json:"reason"`
		Parameter  string `json:"parameter,omitempty"`
	}{capability, why, parameter})
	return &jsonrpc.Error{Code: jsonrpc.CodeApplication, Message: msg, Reason: ReasonCapabilityDenied, Details: d}
}
