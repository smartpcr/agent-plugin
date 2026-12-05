package cli

// The dsh plugin commands (DH-D-BOOT-9): the owner's management of a profile's
// entries and local plugins through boot.PluginManager, one checked write of the
// profile layer per change. They run in a second process: a host running the
// profile picks a change up on its next reload, and purge refuses a plugin any
// running host still owns.

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/cmdline"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/hostclient"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/local"
)

func pluginCommand() *command {
	profileOpt := cmdline.Option{Name: "profile", Kind: cmdline.String, Value: "name", Help: "The profile whose layer is changed or read"}
	id := cmdline.Args{Name: "id", Help: "The entry's tree id, such as plugins:hello", Min: 1, Max: 1}
	change := func(word, summary, desc string, run func(st *state, v *cmdline.Values) error, extra ...cmdline.Option) *command {
		return &command{
			spec: cmdline.Spec{Name: "dsh plugin " + word, Summary: summary, Description: desc,
				Options: append([]cmdline.Option{profileOpt}, append(extra, jsonOption())...), Args: id,
				Examples: []cmdline.Example{{Command: "dsh plugin " + word + " --profile headless plugins:hello"}}},
			run: run,
		}
	}
	return &command{
		spec: cmdline.Spec{Name: "dsh plugin", Summary: "Manage a profile's entries and local plugins"},
		children: []*command{
			{
				spec: cmdline.Spec{Name: "dsh plugin list", Summary: "List a profile's entries and plugins",
					Description: "Prints every entry of the profile's composed tree with its state, the layer\n" +
						"that holds it and whether it is protected. While every running host of the\n" +
						"profile is a --safe launch its plugins show as off (safe launch); while only\n" +
						"some are, as mixed, naming the safe launches. Writes nothing.",
					Options:  []cmdline.Option{profileOpt, jsonOption()},
					Examples: []cmdline.Example{{Command: "dsh plugin list --profile headless"}}},
				run: runPluginList,
			},
			{
				spec: cmdline.Spec{Name: "dsh plugin inspect", Summary: "Show what a plugin directory is and asks for",
					Description: "Reads the directory's manifest and files and prints its name, version, digest\n" +
						"and requested capabilities, or every problem. Runs no code, writes nothing.",
					Options:  []cmdline.Option{jsonOption()},
					Args:     cmdline.Args{Name: "dir", Help: "The plugin directory", Min: 1, Max: 1},
					Examples: []cmdline.Example{{Command: "dsh plugin inspect ./hello"}}},
				run: runPluginInspect,
			},
			{
				spec: cmdline.Spec{Name: "dsh plugin add", Summary: "Install a local plugin into a profile",
					Description: "Inspects <dir>, refuses it if its digest is not --digest (the one inspect\n" +
						"printed) or a --grant names a capability the manifest does not request, makes\n" +
						"the approved copy under the home, then writes one plugins:<name> entry.",
					Options: []cmdline.Option{profileOpt,
						{Name: "digest", Kind: cmdline.String, Value: "sha256:...", Help: "The digest dsh plugin inspect printed"},
						{Name: "grant", Kind: cmdline.Strings, Value: "capability", Help: "A requested capability to grant, as requested"},
						{Name: "accept-unenforced", Kind: cmdline.Bool, Help: "Accept grants this machine's sandbox cannot enforce"},
						jsonOption()},
					Args:     cmdline.Args{Name: "dir", Help: "The plugin directory", Min: 1, Max: 1},
					Examples: []cmdline.Example{{Command: "dsh plugin add --profile headless --digest sha256:... --grant tools.offer ./hello"}}},
				run: runPluginAdd,
			},
			change("enable", "Enable an entry or group", "Writes disabled: false for <id> in the profile layer.", runPluginSwitch(true)),
			change("disable", "Disable an entry or group",
				"Writes disabled: true for <id>; a required or management entry, or a group\nholding one, is refused.", runPluginSwitch(false)),
			change("restart", "Restart a plugin with a fresh restart budget",
				"Bumps the generation of the plugin entry <id>'s grant record in one write; a\n"+
					"host running the profile reloads the entry on its next reload, stopping the\n"+
					"plugin's process and starting a fresh one.", runPluginRestart),
			change("remove", "Remove an entry from a profile",
				"Removes <id> from the profile layer; with --purge the plugin's approved copy\n"+
					"and state go too, refused while a running host owns them. The plugin's own\n"+
					"directory is never changed.", runPluginRemove,
				cmdline.Option{Name: "purge", Kind: cmdline.Bool, Help: "Also delete the approved copy and state"}),
			change("grant", "Approve grants or a replaced plugin directory",
				"Checks each --grant against the manifest at --digest and writes the entry's\n"+
					"widened grant record. A --digest other than the recorded one is the\n"+
					"replacement approval: the entry's directory must be at that digest (the one\n"+
					"dsh plugin inspect printed), its approved copy is made, and the entry runs it\n"+
					"once it restarts.", runPluginGrant,
				cmdline.Option{Name: "digest", Kind: cmdline.String, Value: "sha256:...", Help: "The digest dsh plugin inspect printed"},
				cmdline.Option{Name: "grant", Kind: cmdline.Strings, Value: "capability", Help: "A requested capability to grant, as requested"}),
			change("revoke", "Withdraw grants from a plugin entry",
				"Removes each --grant from the entry's grant record, with the credential\n"+
					"mapping a withdrawn credential.use carried; the entry restarts without it.", runPluginRevoke,
				cmdline.Option{Name: "grant", Kind: cmdline.Strings, Value: "capability", Help: "A granted capability to withdraw"}),
			{
				spec: cmdline.Spec{Name: "dsh plugin purge", Summary: "Delete a removed plugin's approved copy and state",
					Description: "Deletes what a removed plugin left under the home, such as after a\n" +
						"remove --purge a running host refused. Refused while the profile installs the\n" +
						"plugin or any host runs it. Writes no config.",
					Options:  []cmdline.Option{profileOpt, jsonOption()},
					Args:     cmdline.Args{Name: "name", Help: "The plugin's name", Min: 1, Max: 1},
					Examples: []cmdline.Example{{Command: "dsh plugin purge --profile headless hello"}}},
				run: runPluginPurge,
			},
		},
	}
}

// pluginManager is the manager over --profile's layers under --home.
func (st *state) pluginManager(command string, v *cmdline.Values) (*plugins.Manager, error) {
	name := v.String("profile")
	if name == "" {
		return nil, cmdline.Usagef(command, "missing --profile (one of %s)", strings.Join(profile.Names(), ", "))
	}
	def, err := profile.Lookup(name)
	if err != nil {
		return nil, err
	}
	if st.env.probeErr != nil {
		return nil, st.env.probeErr
	}
	req := st.env.Request
	req.Args, req.Home, req.Profile, req.Overlays, req.Words, req.Safe = nil, st.home, def.Name, nil, nil, false
	return boot.PluginManager(st.ctx, boot.Options{Request: req, Profile: def, Stderr: st.env.Stderr}, nil)
}

func (st *state) closeManager(m *plugins.Manager, err *error) {
	*err = errors.Join(*err, m.Close(st.ctx))
}

func runPluginList(st *state, v *cmdline.Values) (err error) {
	m, err := st.pluginManager("dsh plugin list", v)
	if err != nil {
		return err
	}
	defer st.closeManager(m, &err)
	list, err := m.List(st.ctx)
	if err != nil {
		return err
	}
	if safe, others := st.launches(v.String("profile")); len(safe) > 0 {
		list = plugins.SafeLaunch(list, safe, others)
	}
	if st.res.JSON() {
		if list == nil {
			list = []plugins.Info{}
		}
		return st.res.Value(list)
	}
	var b strings.Builder
	for _, i := range list {
		state := "enabled"
		switch {
		case i.Disabled:
			state = "disabled"
		case i.Off == plugins.OffSafeLaunch:
			state = "off (safe launch)"
		case i.Off != "":
			state = fmt.Sprintf("mixed (off in safe launch pid %s, enabled in the other hosts)", joinInts(i.SafeHosts))
		}
		fmt.Fprintf(&b, "%s\t%s\t%s\t%s", i.ID, i.Name, state, i.Layer)
		if i.Protected {
			b.WriteString("\tprotected")
		}
		b.WriteByte('\n')
	}
	return st.res.Line(strings.TrimSuffix(b.String(), "\n"))
}

// launches returns the process ids of the live hosts of profile under the home
// that run --safe (their runtime records say so) and the number of its other live
// hosts: each launch has its own plugin state. A record that cannot be read is
// warned about and skipped.
func (st *state) launches(name string) (safe []int, others int) {
	l, err := st.commandLayout()
	if err != nil {
		return nil, 0
	}
	found, err := hostclient.List(st.ctx, l.Run())
	warnRecords(st.env.Stderr, err)
	for _, f := range found {
		switch {
		case f.State != hostclient.Live || f.Record.Profile != name:
		case f.Record.Safe:
			safe = append(safe, f.Record.PID)
		default:
			others++
		}
	}
	return safe, others
}

func joinInts(v []int) string {
	s := make([]string, len(v))
	for i, n := range v {
		s[i] = strconv.Itoa(n)
	}
	return strings.Join(s, ", ")
}
func runPluginInspect(st *state, v *cmdline.Values) error {
	rep := plugins.Local{}.Inspect(v.Args()[0])
	if st.res.JSON() {
		if err := st.res.Value(rep); err != nil {
			return err
		}
		return rep.Err()
	}
	if !rep.OK() {
		return rep.Err()
	}
	m := rep.Manifest
	lines := []string{fmt.Sprintf("%s %s (%s)", m.Name, m.Version, m.Protocol), "digest " + rep.Digest,
		"command " + strings.Join(append([]string{m.Run.Command}, m.Run.Args...), " ")}
	for _, c := range m.Capabilities {
		lines = append(lines, "requests "+c.Name+": "+c.Reason)
	}
	return st.res.Line(strings.Join(append(lines, pluginBackend(st)), "\n"))
}

// pluginBackend is the report's line naming the sandbox backend that would
// confine the plugin on this machine, as dsh sandbox status probes it; the
// plugin itself is not run.
func pluginBackend(st *state) string {
	t, err := st.openAdmin()
	if err != nil {
		return "backend unknown: " + err.Error()
	}
	defer t.close(st.env.Stderr)
	svc, err := adminService(t, local.Name, sandbox.ServiceKey)
	if err != nil {
		return "backend unknown: " + err.Error()
	}
	c := sandbox.Expect(svc.Describe(st.ctx))
	return fmt.Sprintf("backend %s (%s)", c.Backend, c.State)
}

func runPluginAdd(st *state, v *cmdline.Values) (err error) {
	digest := v.String("digest")
	if digest == "" {
		return cmdline.Usagef("dsh plugin add", "missing --digest: run dsh plugin inspect first")
	}
	dir := v.Args()[0]
	m, err := st.pluginManager("dsh plugin add", v)
	if err != nil {
		return err
	}
	defer st.closeManager(m, &err)
	rep, _ := m.Inspect(st.ctx, dir)
	// A bare name grants the capability as the manifest requests it: every
	// request of that name (credential.use once per credential), as Grant does.
	var grants []plugin.Capability
	for _, name := range v.Strings("grant") {
		bare := true
		if rep.Manifest != nil {
			for _, c := range rep.Manifest.Capabilities {
				if c.Name == name {
					grants, bare = append(grants, plugin.Capability{Name: c.Name, Parameters: c.Parameters}), false
				}
			}
		}
		if bare {
			grants = append(grants, plugin.Capability{Name: name})
		}
	}
	res, err := m.Add(st.ctx, dir, digest, grants, plugins.AddOptions{AcceptUnenforced: v.Bool("accept-unenforced")})
	if err != nil {
		return err
	}
	return st.pluginDone(res, "added "+plugins.Group+":"+string(rep.Manifest.Name))
}

func runPluginSwitch(on bool) func(st *state, v *cmdline.Values) error {
	word := map[bool]string{true: "enable", false: "disable"}[on]
	return func(st *state, v *cmdline.Values) (err error) {
		m, err := st.pluginManager("dsh plugin "+word, v)
		if err != nil {
			return err
		}
		defer st.closeManager(m, &err)
		res, err := m.SetEnabled(st.ctx, v.Args()[0], on)
		if err != nil {
			return err
		}
		return st.pluginDone(res, word+"d "+v.Args()[0])
	}
}

func runPluginRestart(st *state, v *cmdline.Values) (err error) {
	m, err := st.pluginManager("dsh plugin restart", v)
	if err != nil {
		return err
	}
	defer st.closeManager(m, &err)
	res, err := m.Restart(st.ctx, v.Args()[0])
	if err != nil {
		return err
	}
	return st.pluginDone(res, "restart requested for "+v.Args()[0])
}

func runPluginRemove(st *state, v *cmdline.Values) (err error) {
	m, err := st.pluginManager("dsh plugin remove", v)
	if err != nil {
		return err
	}
	defer st.closeManager(m, &err)
	res, err := m.Remove(st.ctx, v.Args()[0], v.Bool("purge"))
	if err != nil {
		return err
	}
	return st.pluginDone(res, "removed "+v.Args()[0])
}

func runPluginGrant(st *state, v *cmdline.Values) (err error) {
	digest := v.String("digest")
	if digest == "" {
		return cmdline.Usagef("dsh plugin grant", "missing --digest: run dsh plugin inspect first")
	}
	m, err := st.pluginManager("dsh plugin grant", v)
	if err != nil {
		return err
	}
	defer st.closeManager(m, &err)
	var grants []plugin.Capability
	for _, name := range v.Strings("grant") {
		grants = append(grants, plugin.Capability{Name: name})
	}
	res, err := m.Grant(st.ctx, v.Args()[0], digest, grants)
	if err != nil {
		return err
	}
	return st.pluginDone(res, "granted "+v.Args()[0])
}

func runPluginRevoke(st *state, v *cmdline.Values) (err error) {
	names := v.Strings("grant")
	if len(names) == 0 {
		return cmdline.Usagef("dsh plugin revoke", "missing --grant")
	}
	m, err := st.pluginManager("dsh plugin revoke", v)
	if err != nil {
		return err
	}
	defer st.closeManager(m, &err)
	res, err := m.Revoke(st.ctx, v.Args()[0], names)
	if err != nil {
		return err
	}
	return st.pluginDone(res, "revoked "+strings.Join(names, ", ")+" from "+v.Args()[0])
}

func runPluginPurge(st *state, v *cmdline.Values) (err error) {
	m, err := st.pluginManager("dsh plugin purge", v)
	if err != nil {
		return err
	}
	defer st.closeManager(m, &err)
	res, err := m.Purge(st.ctx, v.Args()[0])
	if err != nil {
		return err
	}
	return st.pluginDone(res, "purged "+v.Args()[0])
}

func (st *state) pluginDone(res plugins.Result, line string) error {
	if st.res.JSON() {
		return st.res.Value(res)
	}
	return st.res.Line(line + " (revision " + res.Revision + ")")
}
