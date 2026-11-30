// Package probe is the DH-E-BOOT-2 (and DH-E-LOADER-1) probe of a testhook
// build: the component session.testkit-probe, which records each start of its entry, and
// the control contract a testhook launch serves over loopback (boot's
// testkit_testhook.go): where it names its address, the probe report it prints
// and the edit form its hook applies through config.Service.Apply. No release
// build mounts the component or serves the control.
package probe

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
)

// Name is the component's catalogue name.
const Name = "session.testkit-probe"

// ControlDir is the home directory whose presence makes a testhook launch serve
// its control; the launch writes its token to <ControlDir>/<pid>.token, then its
// address (an http:// URL) to <ControlDir>/<pid>.addr.
const ControlDir = "testkit-control"

// TokenHeader carries a launch's control token, the content of
// <ControlDir>/<pid>.token, on every control call; a call without it is refused.
const TokenHeader = "X-Dsh-Testkit-Token"

// BundleFile is the file, in the home's config directory, a testhook launch adds
// as a bundle layer below the profile layer when it exists, so the probes it
// inserts can be merged by the profile layer every edit writes.
const BundleFile = "testkit.yml"

// Bundle is the BundleFile of DH-E-BOOT-2: it inserts probe1 and probe2.
const Bundle = "- insert:\n" +
	"    - id: probe1\n      name: session.testkit-probe\n      config: {id: probe1}\n" +
	"    - id: probe2\n      name: session.testkit-probe\n      config: {id: probe2}\n"

// Config is a probe's configuration: its id, repeated because a component does
// not know its tree id, and the fields the scenarios edit.
type Config struct {
	ID    string `json:"id"`
	Value string `json:"value,omitempty"`
	Left  string `json:"left,omitempty"`
	Right string `json:"right,omitempty"`
}

type state struct {
	starts int
	config string
}

var (
	mu     sync.Mutex
	states = map[string]*state{}
)

// Component records each start of a probe: its config and how many times its
// entry has started in this process.
var Component = cordis.Define(Name, func(_ *cordis.Context, cfg Config) error {
	if cfg.ID == "" {
		return fmt.Errorf("%s: config.id is empty", Name)
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	mu.Lock()
	defer mu.Unlock()
	s := states[cfg.ID]
	if s == nil {
		s = &state{}
		states[cfg.ID] = s
	}
	s.starts++
	s.config = string(b)
	return nil
})

// Report is the probe report: one line per probe started in this process, in id
// order, "<id> pid=<pid> starts=<n> config=<json>".
func Report() string {
	mu.Lock()
	defer mu.Unlock()
	ids := make([]string, 0, len(states))
	for id := range states {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	var b strings.Builder
	for _, id := range ids {
		fmt.Fprintf(&b, "%s pid=%d starts=%d config=%s\n", id, os.Getpid(), states[id].starts, states[id].config)
	}
	return b.String()
}

// ParseEdit reads a hook edit "<id>.<field>=<value>" as the merge of field's
// value into the entry id's config.
func ParseEdit(edit string) (loader.Op, error) {
	target, value, ok := strings.Cut(edit, "=")
	id, field, dot := strings.Cut(target, ".")
	if !ok || !dot || id == "" || field == "" {
		return loader.Op{}, fmt.Errorf("edit %q is not <id>.<field>=<value>", edit)
	}
	patch, err := json.Marshal(map[string]string{field: value})
	if err != nil {
		return loader.Op{}, err
	}
	return loader.Op{Kind: loader.OpMerge, ID: id, Patch: patch}, nil
}
