package cli

// dsh sandbox status (C37, DH-D-SANDBOX-3): the confinement a workspace-write
// command gets on this machine now (Full, Partial or Unconfined), the backend,
// the promised effects it misses and the exposures, the peer rule a host's
// listener applies to the commands it starts (DH-ADR-HOST-12), each backend's
// probe, what each exposure lets a command do, and the not-audited statement
// of DH-ADR-SANDBOX-11.

import (
	"fmt"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/cmdline"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/local"
)

// sandboxStatusDoc is the JSON form of `dsh sandbox status --json`; its fields
// are part of the contract.
type sandboxStatusDoc struct {
	State   sandbox.State    `json:"state"`
	Backend sandbox.Backend  `json:"backend"`
	Missing []sandbox.Effect `json:"missing"`
	Exposed []sandbox.Effect `json:"exposed"`
	// PeerRule is how exactly a host's listener tells a request from a command
	// it started: exact, best-effort or not-applied (listen.Expected).
	PeerRule listen.PeerRule     `json:"peer_rule"`
	Backends []sandboxBackendDoc `json:"backends"`
	// Statement is the not-audited statement of DH-ADR-SANDBOX-11, verbatim.
	Statement string `json:"statement"`
}

type sandboxBackendDoc struct {
	Backend   sandbox.Backend  `json:"backend"`
	Custom    bool             `json:"custom,omitempty"`
	Available bool             `json:"available"`
	Reason    string           `json:"reason,omitempty"`
	Canary    string           `json:"canary,omitempty"`
	Governed  []sandbox.Effect `json:"governed"`
	Exposed   []sandbox.Effect `json:"exposed"`
}

func runSandboxStatus(st *state, _ *cmdline.Values) error {
	t, err := st.openAdmin()
	if err != nil {
		return err
	}
	defer t.close(st.env.Stderr)
	svc, err := adminService(t, local.Name, sandbox.ServiceKey)
	if err != nil {
		return err
	}
	statuses := svc.Describe(st.ctx)
	c := sandbox.Expect(statuses)
	doc := sandboxStatusDoc{State: c.State, Backend: c.Backend, Missing: orEmpty(c.Missing), Exposed: orEmpty(c.Exposed),
		PeerRule: listen.Expected(), Backends: []sandboxBackendDoc{}, Statement: sandbox.Unaudited}
	for _, s := range statuses {
		doc.Backends = append(doc.Backends, sandboxBackendDoc{Backend: s.Backend, Custom: s.Custom, Available: s.Available,
			Reason: s.Reason, Canary: s.Canary, Governed: orEmpty(s.Governed), Exposed: orEmpty(s.Exposed)})
	}
	if st.res.JSON() {
		return st.res.Value(doc)
	}
	return st.res.Text(sandboxReport(doc))
}

// sandboxReport is the text form: the state first, as Full, Partial or
// Unconfined, then one line per backend of the chain, one line per exposure of
// this machine (DH-S-47 step 47.7) and the not-audited statement. Readers of
// the verdict stop at "backends:", so the later lines are free to grow.
func sandboxReport(d sandboxStatusDoc) string {
	var b strings.Builder
	fmt.Fprintf(&b, "state:   %s\n", titleState(d.State))
	fmt.Fprintf(&b, "backend: %s\n", d.Backend)
	fmt.Fprintf(&b, "missing: %s\n", effectList(d.Missing))
	fmt.Fprintf(&b, "exposed: %s\n", effectList(d.Exposed))
	fmt.Fprintf(&b, "peer rule: %s\n", d.PeerRule)
	b.WriteString("backends:\n")
	if len(d.Backends) == 0 {
		b.WriteString("  none on this platform: commands run unconfined, under danger-full-access only\n")
	}
	for _, s := range d.Backends {
		if s.Available {
			fmt.Fprintf(&b, "  %s: available, canary %s, governs %s\n", s.Backend, s.Canary, effectList(s.Governed))
			continue
		}
		fmt.Fprintf(&b, "  %s: unavailable: %s\n", s.Backend, s.Reason)
	}
	exposures := reportedExposures(d.Missing, d.Exposed)
	if len(exposures) == 0 {
		b.WriteString("exposures: none\n")
	} else {
		b.WriteString("exposures:\n")
	}
	for _, e := range exposures {
		text, ok := exposureText[e]
		if !ok {
			text = "a command can reach this effect, which no backend in the chain governs"
		}
		fmt.Fprintf(&b, "  %s: %s\n", e, text)
	}
	fmt.Fprintf(&b, "\n%s\n", d.Statement)
	return b.String()
}

// reportedExposures is every effect named as missing or exposed, each once: the
// promised effects in sandbox.Effects order, then any other name the status
// carries (a reachable effect the policy does not promise) in first-seen order.
func reportedExposures(missing, exposed []sandbox.Effect) []sandbox.Effect {
	var out []sandbox.Effect
	for _, e := range sandbox.Effects {
		if slices.Contains(missing, e) || slices.Contains(exposed, e) {
			out = append(out, e)
		}
	}
	for _, e := range slices.Concat(missing, exposed) {
		if !slices.Contains(out, e) {
			out = append(out, e)
		}
	}
	return out
}

// exposureText is what a command can do when an effect is not governed, as the
// known-limits page of step 47.7 words it.
var exposureText = map[sandbox.Effect]string{
	sandbox.EffectFSWrite:            "a command can write, delete or rename files outside the write roots",
	sandbox.EffectNetwork:            "a command can reach the network",
	sandbox.EffectHarnessHome:        "a command can write the harness home",
	sandbox.EffectDelegatedExecution: "a command can ask a same-user service (a session bus, a task scheduler) to run a program outside the sandbox",
}

// titleState is the report's name of s: Full, Partial or Unconfined.
func titleState(s sandbox.State) string {
	if s == "" {
		return "Unknown"
	}
	return strings.ToUpper(string(s[:1])) + string(s[1:])
}

func effectList(es []sandbox.Effect) string {
	if len(es) == 0 {
		return "none"
	}
	out := make([]string, len(es))
	for i, e := range es {
		out[i] = string(e)
	}
	return strings.Join(out, ", ")
}

func orEmpty(es []sandbox.Effect) []sandbox.Effect {
	if es == nil {
		return []sandbox.Effect{}
	}
	return es
}
