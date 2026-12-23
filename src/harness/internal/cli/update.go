package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/cmdline"
	"github.com/smartpcr/agent-plugin/src/harness/internal/update"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// FeedEnv names the update feed's root in the launch environment; a channel's
// files are under <root>/<channel>/. No production feed or key exists in M5
// (D-M5-6): a build without a compiled key has no update source whatever it says.
const FeedEnv = "DSH_UPDATE_FEED_URL"

// updateChannels are the channels `dsh update --channel` takes (app-cli.md).
var updateChannels = []string{update.DefaultChannel, "nightly"}

type updateDoc struct {
	Result    string `json:"result"`
	Running   string `json:"running"`
	Available string `json:"available,omitempty"`
	Source    string `json:"source,omitempty"`
	Program   string `json:"program,omitempty"`
	Previous  string `json:"previous,omitempty"`
}

// runUpdate is `dsh update`: the user's explicit request, so it runs with the
// sharing off-switch set (DH-ADR-27). It names the feed before connecting,
// verifies the manifest's signature and then the archive's signed digest, and
// swaps the one program file; a running host keeps its loaded image.
func runUpdate(st *state, v *cmdline.Values) error {
	doc := updateDoc{Running: st.env.Request.Build.Version}
	root := update.Compiled()
	if root.Empty() {
		return herr.New(update.ReasonNoSource, "no update source: this build trusts no update key")
	}
	goos := st.env.Request.OS
	if goos == "" {
		goos = runtime.GOOS
	}
	snap := launch.NewSnapshot(goos, st.env.Request.Environ)
	lookup := func(name string) (string, bool) { v, _, ok := snap.Lookup(name); return v, ok }
	feed, _ := lookup(FeedEnv)
	if feed == "" {
		return herr.Newf(update.ReasonNoSource, "no update source: %s is not set", FeedEnv)
	}
	src := update.ChannelSource(feed, v.String("channel"))
	doc.Source = src.Base
	origin := src.Origin()
	if origin == "" {
		return herr.Newf(update.ReasonNoSource, "no update source: %s is not an http or https URL", FeedEnv)
	}
	exe := st.env.executable
	if exe == "" {
		var err error
		if exe, err = os.Executable(); err != nil {
			return herr.Wrap(update.ReasonNotOwned, err, "cannot find this program's file")
		}
	}
	doc.Program = exe

	fmt.Fprintf(st.env.Stderr, "dsh update: reading %s\n", doc.Source)
	svc, _, err := egress.Resolve(lookup, egress.Config{})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(st.ctx)
	defer cancel()
	client, err := svc.Client(update.PermitKind, update.Request{Origin: origin, Ctx: ctx},
		egress.Options{Label: "dsh update", HeaderWait: 30 * time.Second})
	if err != nil {
		return err
	}
	defer svc.Release(client)
	src.Client = client
	verifier := update.Verifier{Root: root}

	m, err := src.Manifest(ctx, verifier)
	if err != nil {
		return err
	}
	doc.Available = m.Version
	if err := m.Newer(doc.Running); err != nil {
		if herr.Kind(err) != update.ReasonNotNewer {
			return err
		}
		doc.Result = "current"
		return updateResult(st, doc, fmt.Sprintf("dsh %s is up to date", doc.Running))
	}
	p, err := m.For(goos, runtime.GOARCH)
	if err != nil {
		return err
	}
	if v.Bool("check") {
		doc.Result = "available"
		install := "dsh update"
		if m.Channel != update.DefaultChannel {
			install += " --channel " + m.Channel
		}
		return updateResult(st, doc, fmt.Sprintf("dsh %s is available (running %s); run `%s` to install it", m.Version, doc.Running, install))
	}
	if err := update.Owned(exe); err != nil {
		return err
	}
	if err := confirmUpdate(st, v.Bool("yes"), exe, doc.Running, m.Version); err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "dsh-update-*")
	if err != nil {
		return herr.Wrap(update.ReasonSwap, err, "cannot create a download directory")
	}
	defer os.RemoveAll(dir)
	archive, err := src.Archive(ctx, verifier, p, dir)
	if err != nil {
		return err
	}
	probe := st.env.updateProbe
	if probe == nil {
		probe = update.ProbeVersion
	}
	doc.Previous, err = update.Install{Exe: exe, Archive: archive, GOOS: goos, Version: m.Version,
		Probe: probe, Publisher: st.env.updatePublisher}.Run(ctx)
	if err != nil {
		return err
	}
	doc.Result = "updated"
	return updateResult(st, doc, fmt.Sprintf("updated %s from %s to %s; the old program is at %s.\n"+
		"A running host keeps %s until it is restarted.", exe, doc.Running, m.Version, doc.Previous, doc.Running))
}

func updateResult(st *state, doc updateDoc, line string) error {
	if st.res.JSON() {
		return st.res.Value(doc)
	}
	return st.res.Line(line)
}

// confirmUpdate asks on a terminal before the program file is replaced; --yes
// is the answer given ahead, and with neither nobody can be asked.
func confirmUpdate(st *state, yes bool, exe, from, to string) error {
	if yes {
		return nil
	}
	f, ok := st.env.Stdin.(*os.File)
	if !ok || !isTerminal(f) {
		return herr.New(update.ReasonDeclined,
			"replacing the program needs a yes and nobody can be asked here (standard input is not a terminal); pass --yes. Nothing was changed")
	}
	_, _ = io.WriteString(st.env.Stderr, fmt.Sprintf("Replace %s (%s) with %s? [y/N] ", exe, from, to))
	line, _ := bufio.NewReader(f).ReadString('\n')
	if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
		return herr.New(update.ReasonDeclined, "the update was declined; nothing was changed")
	}
	return nil
}
