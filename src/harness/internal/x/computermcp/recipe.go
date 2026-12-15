// Package computermcp is the computer-use adapter (X4, DH-D-XCUA-1, C203): one
// computer.Provider over the operator's computer-use MCP server, driven through
// a recipe that maps the harness's fixed computer_* catalogue onto the driver's
// tools. At start it checks the driver's tool list against the recipe and names
// exactly which tool, argument or operating-system permission is missing; until
// the check passes every method answers computer/unavailable.
package computermcp

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/conn"
)

// Capability is one harness capability a recipe maps onto driver tools: a
// computer.Provider method.
type Capability string

// The capabilities, in the order computer.Provider declares them.
const (
	CapApps       Capability = "apps"
	CapWindows    Capability = "windows"
	CapSnapshot   Capability = "snapshot"
	CapScreenshot Capability = "screenshot"
	CapClick      Capability = "click"
	CapType       Capability = "type"
	CapKey        Capability = "key"
	CapScroll     Capability = "scroll"
)

// Capabilities are every capability a recipe must serve.
var Capabilities = []Capability{CapApps, CapWindows, CapSnapshot, CapScreenshot, CapClick, CapType, CapKey, CapScroll}

// Need is one driver tool a capability calls and the arguments it sends.
type Need struct {
	Tool string
	Args []string
}

// Recipe is data plus the mapping of recipe_cuadriver.go: the provider name,
// the default command, the version it was tested with, the driver tools each
// capability calls, and the permission-status tool.
type Recipe struct {
	// Name is the provider name (no colon) and the fleet entry's name.
	Name string
	// Driver is the program's human name, for messages.
	Driver  string
	Command string
	Args    []string
	// TestedVersion is the driver version the recipe was proven against; a
	// different version is a warning, never a failure.
	TestedVersion string
	// Needs lists, per capability, the driver tools and arguments it uses.
	Needs map[Capability][]Need
	// Permissions is the permission-status tool, called once with
	// PermissionArgs; "" for none.
	Permissions    string
	PermissionArgs json.RawMessage
	// RequiredPermissions are the permissions the report must name, each as a
	// boolean that is true; a report missing any of them, or giving one of them
	// another value, leaves the adapter unavailable. Other keys in the report are
	// ignored, except that one reported false is a warning. When empty, every
	// boolean in the report is required and the report must hold at least one.
	RequiredPermissions []string
}

// AllowTools are the only driver tools the adapter may call: the recipe's
// tools and its permission tool, sorted.
func (r Recipe) AllowTools() []string {
	var out []string
	for _, needs := range r.Needs {
		for _, n := range needs {
			out = append(out, n.Tool)
		}
	}
	if r.Permissions != "" {
		out = append(out, r.Permissions)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Missing checks the driver's tool list against the recipe: "" when every
// capability is served, else one sentence naming the first capability that is
// not, the driver tool or argument it lacks, and the driver's version.
func (r Recipe) Missing(tools []conn.Tool, version string) string {
	byName := map[string]conn.Tool{}
	for _, t := range tools {
		byName[t.Name] = t
	}
	who := strings.TrimSpace(r.Driver + " " + version)
	if version == "" {
		who += " (version not reported)"
	}
	for _, c := range Capabilities {
		needs, ok := r.Needs[c]
		if !ok {
			return fmt.Sprintf("the %s recipe maps no driver tool for %s", r.Name, c)
		}
		for _, n := range needs {
			t, ok := byName[n.Tool]
			if !ok {
				return fmt.Sprintf("%s lacks what %s needs: it has no tool %s", who, c, n.Tool)
			}
			props := properties(t.InputSchema)
			for _, a := range n.Args {
				if !props[a] {
					return fmt.Sprintf("%s lacks what %s needs: %s has no argument %s", who, c, n.Tool, a)
				}
			}
		}
	}
	if r.Permissions != "" {
		t, ok := byName[r.Permissions]
		if !ok {
			return fmt.Sprintf("%s cannot report its operating-system permissions: it has no tool %s", who, r.Permissions)
		}
		var args map[string]json.RawMessage
		_ = json.Unmarshal(r.PermissionArgs, &args)
		props := properties(t.InputSchema)
		for _, a := range slices.Sorted(maps.Keys(args)) {
			if !props[a] {
				return fmt.Sprintf("%s cannot report its permissions without prompting: %s has no argument %s", who, r.Permissions, a)
			}
		}
	}
	return ""
}

// properties are the top-level property names of a JSON object schema.
func properties(schema json.RawMessage) map[string]bool {
	var s struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	_ = json.Unmarshal(schema, &s)
	out := make(map[string]bool, len(s.Properties))
	for k := range s.Properties {
		out[k] = true
	}
	return out
}

// Recipes are the recipes the adapter knows, by name.
var Recipes = map[string]Recipe{CuaDriver.Name: CuaDriver}
