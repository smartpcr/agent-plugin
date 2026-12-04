// Package manifest reads, checks, digests and copies a local plugin directory
// before anything runs from it (DH-D-EXT-1, C133; DH-ADR-13, DH-ADR-EXT-2,
// DH-ADR-EXT-3, M4-C-16). It is a pure library: it starts no process and touches
// nothing but the directory it reads and the copy it writes, so a command can use
// it without a host.
//
// The digest is "sha256:<hex>" over every entry of the directory in sorted
// slash-separated path order: a directory as "d <path>\n", a file as
// "f <path> <size>\n" followed by its bytes. File modes are not part of it, so the
// same bytes give the same digest on every system. A link is followed only when it
// names a file inside the directory; any other link is refused.
package manifest

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/schema"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/version"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
)

// Default limits of a plugin directory (host.Config copy{maxFiles, maxBytes}).
const (
	DefaultMaxFiles = 4096
	DefaultMaxBytes = 64 << 20
)

// Host is what a directory is checked against.
type Host struct {
	// OS is the platform name, as runtime.GOOS; empty is the running one.
	OS string
	// DSH is the running dsh version; the zero value skips the requires.dsh range
	// check (the range is still parsed).
	DSH version.Version
	// ProtocolVersions the host speaks; nil is []int{1}.
	ProtocolVersions []int
	// MaxFiles and MaxBytes bound the directory; zero is the default.
	MaxFiles int
	MaxBytes int64
}

func (h Host) withDefaults() Host {
	if h.OS == "" {
		h.OS = runtime.GOOS
	}
	if h.ProtocolVersions == nil {
		h.ProtocolVersions = []int{1}
	}
	if h.MaxFiles <= 0 {
		h.MaxFiles = DefaultMaxFiles
	}
	if h.MaxBytes <= 0 {
		h.MaxBytes = DefaultMaxBytes
	}
	return h
}

// Problem is one reason a directory cannot be approved. Path is a JSON Pointer
// into the manifest ("" for the whole file) or, for a directory problem, the
// slash-separated file path; Line and Col are 1-based and zero when unknown.
type Problem struct {
	Reason  string `json:"reason"`
	Path    string `json:"path,omitempty"`
	Line    int    `json:"line,omitempty"`
	Col     int    `json:"col,omitempty"`
	Message string `json:"message"`
}

func (p Problem) String() string {
	at := p.Path
	if p.Line > 0 {
		at = fmt.Sprintf("%s (line %d, column %d)", p.Path, p.Line, p.Col)
	}
	if at == "" {
		return p.Reason + ": " + p.Message
	}
	return p.Reason + ": " + at + ": " + p.Message
}

// Report is what Inspect found. Nothing was copied or started to make it.
type Report struct {
	Dir      string           `json:"dir"`
	Manifest *plugin.Manifest `json:"manifest,omitempty"` // nil when it did not decode
	Digest   string           `json:"digest,omitempty"`   // empty when the walk failed
	Files    int              `json:"files"`
	Bytes    int64            `json:"bytes"`
	Problems []Problem        `json:"problems,omitempty"`
}

// OK reports whether the directory may be approved.
func (r Report) OK() bool { return len(r.Problems) == 0 && r.Manifest != nil && r.Digest != "" }

// Err returns nil for an approvable report, else a *plugin.Error naming the first
// problem's reason and listing every problem.
func (r Report) Err() error {
	if r.OK() {
		return nil
	}
	if len(r.Problems) == 0 {
		return plugin.Errorf(plugin.ReasonManifestInvalid, r.Dir+": not inspected")
	}
	msgs := make([]string, len(r.Problems))
	for i, p := range r.Problems {
		msgs[i] = p.String()
	}
	return plugin.Errorf(r.Problems[0].Reason, r.Dir+": "+strings.Join(msgs, "; "))
}

// Inspect reads dir and returns every problem at once: the walk (links, limits),
// the manifest's strict decoding with positions, and the platform, version-range
// and protocol-version checks against h. It runs nothing.
func Inspect(dir string, h Host) Report {
	h = h.withDefaults()
	abs, err := filepath.Abs(dir)
	if err != nil {
		return Report{Dir: dir, Problems: []Problem{{Reason: plugin.ReasonManifestInvalid, Message: err.Error()}}}
	}
	r := Report{Dir: abs}
	t, problems := walk(abs, h)
	r.Problems = append(r.Problems, problems...)
	if t != nil {
		r.Files, r.Bytes = t.files, t.bytes
		if len(problems) == 0 {
			r.Digest = t.digest()
		}
	}
	raw, bad := readManifest(abs)
	if bad != nil {
		r.Problems = append(r.Problems, *bad)
		return r
	}
	m, problems := Decode(raw)
	r.Problems = append(r.Problems, problems...)
	if problems != nil {
		return r
	}
	r.Manifest = &m
	var files []string
	if t != nil {
		files = t.fileNames()
	}
	r.Problems = append(r.Problems, Check(m, raw, h, files)...)
	return r
}

func readManifest(dir string) ([]byte, *Problem) {
	f := filepath.Join(dir, plugin.ManifestFile)
	st, err := os.Lstat(f)
	switch {
	case err != nil:
		return nil, &Problem{Reason: plugin.ReasonManifestInvalid, Path: plugin.ManifestFile, Message: "no manifest: " + err.Error()}
	case !st.Mode().IsRegular():
		return nil, &Problem{Reason: plugin.ReasonManifestInvalid, Path: plugin.ManifestFile, Message: "the manifest is not a regular file"}
	case st.Size() > plugin.MaxManifestBytes:
		return nil, &Problem{Reason: plugin.ReasonTooLarge, Path: plugin.ManifestFile, Message: fmt.Sprintf("the manifest is %d bytes; at most %d", st.Size(), plugin.MaxManifestBytes)}
	}
	raw, err := os.ReadFile(f)
	if err != nil {
		return nil, &Problem{Reason: plugin.ReasonManifestInvalid, Path: plugin.ManifestFile, Message: err.Error()}
	}
	return raw, nil
}

var manifestType = schema.MustOf[plugin.Manifest]()

// Schema returns the manifest's JSON Schema document.
func Schema() []byte { return manifestType.JSONSchema() }

// Decode reads raw strictly: an unknown key, a wrong type or a value outside a
// declared bound is a problem with its position. It does not run Check.
func Decode(raw []byte) (plugin.Manifest, []Problem) {
	var m plugin.Manifest
	if len(raw) > plugin.MaxManifestBytes {
		return m, []Problem{{Reason: plugin.ReasonTooLarge, Message: fmt.Sprintf("the manifest is %d bytes; at most %d", len(raw), plugin.MaxManifestBytes)}}
	}
	issues := manifestType.Decode(raw, &m)
	if len(issues) == 0 {
		return m, nil
	}
	out := make([]Problem, 0, len(issues))
	for _, is := range issues {
		out = append(out, at(raw, is.Path, is.Message))
	}
	return plugin.Manifest{}, out
}

func at(raw []byte, ptr, msg string) Problem {
	return atReason(raw, plugin.ReasonManifestInvalid, ptr, msg)
}

func atReason(raw []byte, reason, ptr, msg string) Problem {
	p := Problem{Reason: reason, Path: ptr, Message: msg}
	// An absent value is placed at the nearest enclosing one that is present.
	for loc := ptr; ; {
		if line, col, ok := schema.Locate(raw, loc); ok {
			p.Line, p.Col = line, col
			break
		}
		i := strings.LastIndex(loc, "/")
		if i < 0 {
			break
		}
		loc = loc[:i]
	}
	return p
}

var (
	bareCommand  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._+-]*$`)
	localCommand = regexp.MustCompile(`^\./[A-Za-z0-9._+-][A-Za-z0-9._+/-]*$`)
	envName      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// Check applies the rules a strict decode cannot: the format, the version, the
// start command, the platform, the version range, the protocol versions, the
// capability table and the credentials. files are the directory's regular files
// (slash-separated), against which a "./" command is resolved; nil skips that.
func Check(m plugin.Manifest, raw []byte, h Host, files []string) []Problem {
	h = h.withDefaults()
	var ps []Problem
	bad := func(ptr, format string, args ...any) { ps = append(ps, at(raw, ptr, fmt.Sprintf(format, args...))) }

	if m.Format != plugin.ManifestFormat {
		bad("/manifest", "manifest format %d is not supported; this build reads %d", m.Format, plugin.ManifestFormat)
	}
	if _, err := version.Parse(m.Version); err != nil {
		bad("/version", "%v", err)
	}
	ps = append(ps, checkRun(m, raw, files)...)

	for i, p := range m.Platforms {
		if !slices.Contains(plugin.Platforms, p) {
			bad(fmt.Sprintf("/platforms/%d", i), "platform %q is not one of %s", p, strings.Join(plugin.Platforms, ", "))
		}
	}
	if len(m.Platforms) > 0 && !slices.Contains(m.Platforms, h.OS) {
		ps = append(ps, atReason(raw, plugin.ReasonUnsupportedPlatform, "/platforms", fmt.Sprintf("the plugin runs on %s, not on %s", strings.Join(m.Platforms, ", "), h.OS)))
	}
	if m.Requires != nil && m.Requires.DSH != "" {
		rng, err := version.ParseRange(m.Requires.DSH)
		switch {
		case err != nil:
			bad("/requires/dsh", "%v", err)
		case !h.DSH.IsZero() && !rng.Satisfies(h.DSH):
			ps = append(ps, atReason(raw, plugin.ReasonVersionUnsupported, "/requires/dsh", fmt.Sprintf("the plugin needs dsh %s; this is %s", rng, h.DSH)))
		}
	}
	switch m.Protocol {
	case plugin.ProtocolPlugin:
		if len(m.ProtocolVersions) == 0 {
			bad("/protocolVersions", "a plugin protocol manifest lists the protocol versions it speaks")
		} else if !slices.ContainsFunc(m.ProtocolVersions, func(v int) bool { return slices.Contains(h.ProtocolVersions, v) }) {
			ps = append(ps, atReason(raw, plugin.ReasonVersionUnsupported, "/protocolVersions", fmt.Sprintf("no protocol version in common: the plugin speaks %v, the host %v", m.ProtocolVersions, h.ProtocolVersions)))
		}
	case plugin.ProtocolMCP:
		// MCP negotiates its own protocol version at initialize; protocolVersions,
		// which names plugin protocol versions, is accepted and not used.
	}
	ps = append(ps, checkCapabilities(m, raw)...)
	if m.Limits != nil {
		if m.Limits.StartupTimeout < 0 {
			bad("/limits/startupTimeout", "must be positive")
		}
		if m.Limits.CallTimeout < 0 {
			bad("/limits/callTimeout", "must be positive")
		}
	}
	return ps
}

func checkRun(m plugin.Manifest, raw []byte, files []string) []Problem {
	var ps []Problem
	c := m.Run.Command
	switch {
	case c == "":
		ps = append(ps, at(raw, "/run/command", "the start command is empty"))
	case strings.HasPrefix(c, "./"):
		clean := path.Clean(c)
		if !localCommand.MatchString(c) || clean == "." || strings.HasPrefix(clean, "../") || slices.Contains(strings.Split(c, "/"), "..") {
			ps = append(ps, at(raw, "/run/command", fmt.Sprintf("%q is not a path inside the plugin directory", c)))
		} else if files != nil && !slices.Contains(files, clean) {
			ps = append(ps, at(raw, "/run/command", fmt.Sprintf("%q is not a file of the plugin directory", c)))
		}
	case !bareCommand.MatchString(c):
		ps = append(ps, at(raw, "/run/command", fmt.Sprintf("%q is not a program name: the command is an argument list, never a shell string or a path outside the directory", c)))
	}
	keys := make([]string, 0, len(m.Run.Env))
	for k := range m.Run.Env {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if !envName.MatchString(k) || strings.HasPrefix(strings.ToUpper(k), "DSH_") {
			ps = append(ps, at(raw, "/run/env/"+k, fmt.Sprintf("%q is not an environment variable a plugin may set", k)))
		}
	}
	return ps
}

func checkCapabilities(m plugin.Manifest, raw []byte) []Problem {
	var ps []Problem
	creds := map[string]bool{}
	envs := map[string]bool{}
	for i, c := range m.Credentials {
		ptr := fmt.Sprintf("/credentials/%d", i)
		if creds[c.Name] {
			ps = append(ps, at(raw, ptr+"/name", fmt.Sprintf("credential %q is requested twice", c.Name)))
		}
		if envs[c.Env] {
			ps = append(ps, at(raw, ptr+"/env", fmt.Sprintf("environment variable %s is requested twice", c.Env)))
		}
		creds[c.Name], envs[c.Env] = true, true
	}
	seen := map[string]bool{}
	for i, c := range m.Capabilities {
		ptr := fmt.Sprintf("/capabilities/%d", i)
		info, ok := plugin.LookupCapability(c.Name)
		if !ok {
			ps = append(ps, at(raw, ptr+"/name", fmt.Sprintf("capability %q is not in the capability table", c.Name)))
			continue
		}
		key := c.Name
		if c.Parameters != nil {
			key += "\x00" + c.Parameters.Name
		}
		if seen[key] {
			ps = append(ps, at(raw, ptr, fmt.Sprintf("capability %s is requested twice", c.Name)))
		}
		seen[key] = true
		if m.Protocol == plugin.ProtocolMCP && !info.MCP {
			ps = append(ps, at(raw, ptr+"/name", fmt.Sprintf("an mcp plugin cannot hold %s", c.Name)))
		}
		if msg := CheckParameters(info, c.Parameters, creds); msg != "" {
			ps = append(ps, at(raw, ptr+"/parameters", msg))
		}
	}
	return ps
}

// CheckParameters returns why p does not fit the capability info, or "". creds
// are the manifest's credential names, against which credential.use is checked.
func CheckParameters(info plugin.CapabilityInfo, p *plugin.Parameters, creds map[string]bool) string {
	var q plugin.Parameters
	if p != nil {
		q = *p
	}
	extra := func(fields ...bool) bool { return slices.Contains(fields, true) }
	switch info.Param {
	case plugin.ParamNone:
		if extra(len(q.Tools) > 0, len(q.Types) > 0, q.Name != "") {
			return info.Name + " takes no parameters"
		}
	case plugin.ParamTools:
		if extra(len(q.Types) > 0, q.Name != "") {
			return info.Name + " takes only tools"
		}
		return exactNames(info.Name, "tools", q.Tools)
	case plugin.ParamTypes:
		if extra(len(q.Tools) > 0, q.Name != "") {
			return info.Name + " takes only types"
		}
		return exactNames(info.Name, "types", q.Types)
	case plugin.ParamName:
		if extra(len(q.Tools) > 0, len(q.Types) > 0) {
			return info.Name + " takes only name"
		}
		if q.Name == "" {
			return info.Name + " names one credential"
		}
		if !creds[q.Name] {
			return fmt.Sprintf("%s names %q, which is not in credentials", info.Name, q.Name)
		}
	}
	return ""
}

func exactNames(capName, field string, names []string) string {
	if len(names) == 0 {
		return fmt.Sprintf("%s lists the %s it needs", capName, field)
	}
	seen := map[string]bool{}
	for _, n := range names {
		switch {
		case strings.TrimSpace(n) == "" || strings.ContainsAny(n, "*?[]"):
			return fmt.Sprintf("%s: %q is not an exact name; no wildcard", capName, n)
		case seen[n]:
			return fmt.Sprintf("%s: %q is listed twice", capName, n)
		}
		seen[n] = true
	}
	return ""
}
