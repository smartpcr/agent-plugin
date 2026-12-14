package plugin

// Capability names: the closed table of extensions.md §6.2. A manifest that names
// anything else is invalid.
const (
	CapToolsOffer    = "tools.offer"
	CapToolsCall     = "tools.call"
	CapEventsRead    = "session.events.read"
	CapRecordsWrite  = "session.records.write"
	CapSkillsProvide = "skills.provide"
	CapNetOutbound   = "net.outbound"
	CapCredentialUse = "credential.use"
)

// Which parameter narrows a capability.
const (
	ParamNone  = ""
	ParamTools = "tools"
	ParamTypes = "types"
	ParamName  = "name"
)

// CapabilityInfo is one row of the capability table.
type CapabilityInfo struct {
	Name  string `json:"name"`
	Param string `json:"param,omitempty"` // ParamNone, or the one Parameters field it requires
	// Attachable: a model-authored (attached) plugin may hold it.
	Attachable bool `json:"attachable"`
	// MCP: a protocol "mcp" plugin may hold it.
	MCP    bool   `json:"mcp"`
	Grants string `json:"grants"` // what a grant allows, as shown to the operator
}

// Capabilities is the closed capability table, in documentation order.
var Capabilities = []CapabilityInfo{
	{CapToolsOffer, ParamNone, true, true, "the host lists and calls the plugin's tools"},
	{CapToolsCall, ParamTools, true, false, "host/callTool for the listed tools while serving a call"},
	{CapEventsRead, ParamTypes, true, false, "copies of committed session events of the listed types"},
	{CapRecordsWrite, ParamNone, true, false, "plugin records in a session the plugin served"},
	{CapSkillsProvide, ParamNone, false, false, "registration with the skill registry as source plugin"},
	{CapNetOutbound, ParamNone, true, true, "outbound network from the sandbox"},
	{CapCredentialUse, ParamName, false, true, "one mapped credential in the named environment variable"},
}

// LookupCapability returns the table row of name.
func LookupCapability(name string) (CapabilityInfo, bool) {
	for _, c := range Capabilities {
		if c.Name == name {
			return c, true
		}
	}
	return CapabilityInfo{}, false
}

// Method names of protocol version 1.
const (
	MethodInitialize    = "initialize"
	MethodInitialized   = "initialized"
	MethodPing          = "ping"
	MethodShutdown      = "shutdown"
	MethodCancel        = "$/cancel"
	MethodLog           = "log"
	MethodDescribe      = "host/describe"
	MethodToolsList     = "tools/list"
	MethodToolsCall     = "tools/call"
	MethodToolsChanged  = "tools/changed"
	MethodCallTool      = "host/callTool"
	MethodSubscribe     = "host/subscribe"
	MethodUnsubscribe   = "host/unsubscribe"
	MethodEventsNotify  = "events/notify"
	MethodEventsGap     = "events/gap"
	MethodAppendRecord  = "host/appendRecord"
	MethodSkillsList    = "skills/list"
	MethodSkillsRead    = "skills/read"
	MethodSkillsChanged = "skills/changed"
)

// Direction of a method.
type Direction string

const (
	HostToPlugin Direction = "host-to-plugin"
	PluginToHost Direction = "plugin-to-host"
	Both         Direction = "both"
)

// MethodInfo is one row of the method table.
type MethodInfo struct {
	Method       string    `json:"method"`
	Direction    Direction `json:"direction"`
	Notification bool      `json:"notification"`
	Needs        string    `json:"needs,omitempty"` // the capability a plugin-to-host message needs; "" is none
}

// Methods is the method table of protocol version 1 (extensions.md §6.2). Every
// plugin-to-host message is checked against its row before any handler runs; a
// method with no row cannot be dispatched (DH-ADR-EXT-6).
var Methods = []MethodInfo{
	{MethodInitialize, HostToPlugin, false, ""},
	{MethodInitialized, HostToPlugin, true, ""},
	{MethodPing, Both, false, ""},
	{MethodShutdown, HostToPlugin, false, ""},
	{MethodCancel, Both, true, ""},
	{MethodLog, PluginToHost, true, ""},
	{MethodDescribe, PluginToHost, false, ""},
	{MethodToolsList, HostToPlugin, false, CapToolsOffer},
	{MethodToolsCall, HostToPlugin, false, CapToolsOffer},
	{MethodToolsChanged, PluginToHost, true, CapToolsOffer},
	{MethodCallTool, PluginToHost, false, CapToolsCall},
	{MethodSubscribe, PluginToHost, false, CapEventsRead},
	{MethodUnsubscribe, PluginToHost, false, CapEventsRead},
	{MethodEventsNotify, HostToPlugin, true, CapEventsRead},
	{MethodEventsGap, HostToPlugin, true, CapEventsRead},
	{MethodAppendRecord, PluginToHost, false, CapRecordsWrite},
	{MethodSkillsList, HostToPlugin, false, CapSkillsProvide},
	{MethodSkillsRead, HostToPlugin, false, CapSkillsProvide},
	{MethodSkillsChanged, PluginToHost, true, CapSkillsProvide},
}

// LookupMethod returns the table row of method.
func LookupMethod(method string) (MethodInfo, bool) {
	for _, m := range Methods {
		if m.Method == method {
			return m, true
		}
	}
	return MethodInfo{}, false
}

// FromPlugin reports whether a plugin may send the method at all.
func (m MethodInfo) FromPlugin() bool { return m.Direction == PluginToHost || m.Direction == Both }
