// Package program is program.mode (C111, DH-D-PTC-1, docs/harness/areas/
// ptc-workflow.md): the script-calling mode of a preset. Mounted, it lets the
// configured hosting tools mint a call token (tools.Service.AllowScriptCalls) and
// registers one prompt section, program, that teaches the model the tool command
// line. Unmounted, neither exists, so the token and the text cannot disagree;
// mounted without a tool endpoint (tools.endpoint), no token can be minted and
// the section is empty too.
//
// The section's text is Contract, a pure function of the command's usage text,
// the endpoint bounds in force, the script-reachable tools of the step and the
// hosting shells the step can use.
package program

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/toolcmd"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
)

// Name is the component's catalogue name.
const Name = "program.mode"

// SectionName is the prompt section the component registers.
const SectionName = "program"

// DefaultHosts are the hosting tools of a config that names none: the shell tools.
var DefaultHosts = []string{"bash", "pwsh"}

// Config is the component's config.
type Config struct {
	// Hosts are the hosting tools whose calls may mint a token; empty is
	// DefaultHosts.
	Hosts []string `json:"hosts,omitempty"`
	// Example false leaves the worked examples out; nil is true.
	Example *bool `json:"example,omitempty"`
}

// Validate is the static check of the config.
func (c Config) Validate() error {
	var issues []cordis.ConfigIssue
	seen := map[string]bool{}
	for i, h := range c.Hosts {
		at := fmt.Sprintf("hosts[%d]", i)
		switch {
		case strings.TrimSpace(h) == "" || strings.TrimSpace(h) != h:
			issues = append(issues, cordis.ConfigIssue{Path: at, Message: fmt.Sprintf("%q is not a tool name", h)})
		case seen[h]:
			issues = append(issues, cordis.ConfigIssue{Path: at, Message: fmt.Sprintf("%q is listed twice", h)})
		}
		seen[h] = true
	}
	if len(issues) > 0 {
		return &cordis.ConfigError{Issues: issues}
	}
	return nil
}

func (c Config) hosts() []string {
	if len(c.Hosts) == 0 {
		return slices.Clone(DefaultHosts)
	}
	return slices.Clone(c.Hosts)
}

// Component is program.mode.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	svc, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	ps, err := prompt.Key.Get(ctx)
	if err != nil {
		return err
	}
	hosts := cfg.hosts()
	if _, err := svc.AllowScriptCalls(ctx, hosts...); err != nil {
		return err
	}
	example := cfg.Example == nil || *cfg.Example
	_, err = ps.Section(ctx, prompt.Section{Name: SectionName, Order: prompt.OrderTools, Literal: true,
		Func: func(in prompt.Input) (string, error) {
			// No tool endpoint seat: every ScriptEnv fails, so teach nothing.
			if svc.EndpointDir() == "" {
				return "", nil
			}
			return Contract(FactsOf(in.View, hosts, svc.ScriptLimits(), example)), nil
		}})
	return err
}, cordis.WithInject(tools.Key.Name(), prompt.Key.Name()))

// Item is the component's catalogue entry.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config]()}
}

// Facts are everything the contract is made of.
type Facts struct {
	// Limits are the endpoint bounds in force.
	Limits tools.ScriptLimits
	// Tools are the names of the step's script-reachable tools, sorted.
	Tools []string
	// Shells are the hosting tools of the step, in config order.
	Shells []string
	// Example adds one worked example per shell.
	Example bool
}

// FactsOf reads the facts of one step: the hosting tools of hosts the view
// holds, and the view's tools a script may reach.
func FactsOf(v tools.StepView, hosts []string, limits tools.ScriptLimits, example bool) Facts {
	f := Facts{Limits: limits, Example: example}
	if v == nil {
		return f
	}
	for _, d := range v.Tools() {
		if d.Reaches(tools.OriginScript) {
			f.Tools = append(f.Tools, d.Name())
		}
	}
	slices.Sort(f.Tools)
	for _, h := range hosts {
		if d, ok := v.Lookup(h); ok && d.HostsScripts() != tools.HostsNone {
			f.Shells = append(f.Shells, h)
		}
	}
	return f
}

// Contract is the text of the program section; "" (no section) when the step
// has no hosting tool, since no script of it could call a tool.
func Contract(f Facts) string {
	if len(f.Shells) == 0 {
		return ""
	}
	var b strings.Builder
	w := func(s ...string) {
		for _, l := range s {
			b.WriteString(l)
			b.WriteByte('\n')
		}
	}
	w("# Calling tools from a script",
		"",
		"A script you start with "+orList(f.Shells)+" in this turn can call your tools with the `dsh tool` command:",
		"",
		"```",
		toolcmd.Synopsis,
		"```",
		"",
		"- `dsh tool list` prints the tools a script may call and `dsh tool describe <name>` one tool's input schema; read them before calling a tool you have not used.",
		"- Pass arguments with `--arg field=value` (a string) and `--arg field:=json` (a number, boolean, array or object), or a whole document with `--args-file <file>` or `--args -` (standard input). Never build JSON by joining strings: quoting breaks on the first odd value.",
		"- `dsh tool call` prints the result's JSON value; `--text` prints what you would read, `--pick /a/0` one value (a string prints raw) and `--lines` an array one element per line.",
		"- `dsh tool pick <json-pointer> --file \"$DSH_WORKFLOW_ARGS\"` reads one value of a JSON document, such as a workflow's arguments.",
		"",
		"Exit statuses:",
		"")
	for _, s := range toolcmd.Statuses {
		w("- " + strconv.Itoa(s.Status) + ": " + s.Meaning)
	}
	w("",
		"A denied call (3) was refused on purpose: do not retry it in a loop; report it or choose another way.",
		"",
		"Every call is checked like your own calls, may wait for a person to approve it, and is logged.",
		"",
		"Bounds per hosting call:",
		"")
	l := f.Limits
	w("- at most "+strconv.Itoa(l.MaxNestedCalls)+" calls in all, "+strconv.Itoa(l.NestedCallsPerMinute)+" per minute, "+
		strconv.Itoa(l.MaxParallelNested)+" running at once and "+strconv.Itoa(l.MaxPending)+" waiting;",
		"- at most "+strconv.Itoa(l.MaxNestedValueBytes)+" bytes of result value per call;",
		"- at most "+strconv.Itoa(l.MaxConnections)+" open connections, and "+duration(l.RequestTimeout)+" per request.",
		"",
		"Only what the script prints comes back to you, cut to the hosting tool's output bound; the results of the calls it makes do not. Print only what you need.",
		"",
		"`dsh tool` works only inside a script a hosting tool started in this turn: not in a background job, not on a remote host, and not after the hosting call ends (status 4). Nothing is kept between scripts except files.",
		"")
	if len(f.Tools) > 0 {
		w("Tools a script may call: "+strings.Join(f.Tools, ", ")+".", "")
	} else {
		w("No tool of this step may be called from a script.", "")
	}
	if f.Example {
		for _, sh := range f.Shells {
			if ex, ok := examples[sh]; ok {
				w("Example ("+sh+"):", "", "```"+sh, ex, "```", "")
			}
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// examples are the fixed worked examples, one per shell.
var examples = map[string]string{
	"bash": `dsh tool describe grep
files=$(dsh tool call grep --arg pattern=TODO --arg include='*.go' --arg output=files --text)
status=$?
if [ "$status" -eq 3 ]; then echo "grep was denied; not retrying"; exit 3; fi
[ "$status" -eq 0 ] || exit "$status"
printf '%s\n' "$files" | head -n 20`,
	"pwsh": `dsh tool describe grep
$files = dsh tool call grep --arg pattern=TODO --arg include='*.go' --arg output=files --text
if ($LASTEXITCODE -eq 3) { Write-Output 'grep was denied; not retrying'; exit 3 }
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
$files | Select-Object -First 20`,
}

func orList(s []string) string {
	q := make([]string, len(s))
	for i, n := range s {
		q[i] = "`" + n + "`"
	}
	if len(q) <= 1 {
		return strings.Join(q, "")
	}
	return strings.Join(q[:len(q)-1], ", ") + " or " + q[len(q)-1]
}

func duration(d time.Duration) string {
	if d <= 0 {
		return "no time limit"
	}
	return d.String()
}
