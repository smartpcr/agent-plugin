package loader_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	. "github.com/smartpcr/agent-plugin/src/go/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/go/loader"
)

// mountBase is a base layer whose one group mounts children.yml, beside it.
const mountBase = `[
  { "insert": [ { "id": "grp", "group": true, "mount": "children.yml" } ] }
]
`

// mountedChildren is a mounted file of two Tagged entries, x and y, with the given n.
func mountedChildren(x, y int) string {
	return fmt.Sprintf(`[
  { "id": "x", "name": "Tagged", "config": { "tag": "x", "n": %d } },
  { "id": "y", "name": "Tagged", "config": { "tag": "y", "n": %d } }
]
`, x, y)
}

type taggedOptions struct {
	Tag string `json:"tag"`
	N   int    `json:"n"`
}

// mountHarness is a layer set over base.jsonc and a writable user.jsonc in dir, with
// a Tagged component that counts its loads by tag.
type mountHarness struct {
	dir    string
	loader *loader.Service
	set    *loader.LayerSet
	logs   *cordis.MemoryExporter
	mu     sync.Mutex
	loads  map[string]int
}

func (h *mountHarness) path(name string) string { return filepath.Join(h.dir, name) }

func (h *mountHarness) loadCount(tag string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.loads[tag]
}

func (h *mountHarness) fiber(t *testing.T, id string) *cordis.Fiber {
	t.Helper()
	entry := h.loader.Find(id)
	True(t, entry != nil, "no entry "+id)
	return h.loader.Fiber(entry)
}

// startMounted writes files (name to text) into a temporary directory and loads a
// layer set over its base.jsonc and a writable user.jsonc.
func startMounted(t *testing.T, watch bool, files map[string]string) *mountHarness {
	t.Helper()
	h := &mountHarness{dir: t.TempDir(), loads: map[string]int{}}
	for name, text := range files {
		writeFile(t, h.path(name), text)
	}
	root, logs := Quiet()
	h.logs = logs
	tagged := cordis.Define("Tagged", func(ctx *cordis.Context, config taggedOptions) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.loads[config.Tag]++
		return nil
	})
	t.Cleanup(func() { Within(t, "root dispose", root.Dispose) })
	MustWait(t, Must(root.Use(loader.Component, loader.Options{Resolver: loader.Components{"Tagged": tagged}})))
	h.loader = Must(loader.Key.Get(root))
	fiber := MustWait(t, Must(root.Use(loader.LayerSetComponent, loader.LayerSetOptions{
		Watch: watch,
		Layers: []loader.Layer{
			{Label: "base", Path: h.path("base.jsonc")},
			{Label: "user", Path: h.path("user.jsonc"), Writable: true},
		},
	})))
	h.set = fiber.Instance().(*loader.LayerSet)
	return h
}

// A group that mounts a file loads its entries as children; an edit of one child in
// that file reloads that child only, and no layer file is written.
//
//dsh:test DH-T-LOADER-16
func TestLayerSetAMountedGroupReloadsOnlyTheChangedChild(t *testing.T) {
	h := startMounted(t, false, map[string]string{"base.jsonc": mountBase, "children.yml": mountedChildren(1, 1)})
	Equal(t, 1, h.loadCount("x"))
	Equal(t, 1, h.loadCount("y"))
	group, x := h.fiber(t, "grp"), h.fiber(t, "grp:x")

	writeFile(t, h.path("children.yml"), mountedChildren(1, 2))
	Within(t, "reload", func() { NoError(t, h.set.Reload()) })
	Equal(t, 2, h.loadCount("y"), "the changed child was not reloaded")
	Equal(t, 1, h.loadCount("x"), "an unchanged child was reloaded")
	True(t, h.fiber(t, "grp:x") == x, "the unchanged child has a new fiber")
	True(t, h.fiber(t, "grp") == group, "the group has a new fiber")
	Equal(t, mountBase, readFile(t, h.path("base.jsonc")))
	_, err := os.Stat(h.path("user.jsonc"))
	True(t, os.IsNotExist(err), "a reload with no runtime edit wrote the writable layer")
}

// The watcher sees a mounted file change, as it sees a layer file change.
//
//dsh:test DH-T-LOADER-16
func TestLayerSetWatchesAMountedFile(t *testing.T) {
	h := startMounted(t, true, map[string]string{"base.jsonc": mountBase, "children.yml": mountedChildren(1, 1)})
	x := h.fiber(t, "grp:x")
	writeFile(t, h.path("children.yml"), mountedChildren(1, 3))
	Eventually(t, func() bool { return h.loadCount("y") == 2 }, "the watcher did not reload the changed child")
	Equal(t, 1, h.loadCount("x"))
	True(t, h.fiber(t, "grp:x") == x, "the unchanged child has a new fiber")
}

// A runtime edit of a mounted child is saved to the writable layer, never to the
// mounted file, and the writable layer's operation still applies after the mounted
// file changes.
func TestLayerSetARuntimeEditOfAMountedChildIsSavedToTheWritableLayer(t *testing.T) {
	h := startMounted(t, false, map[string]string{"base.jsonc": mountBase, "children.yml": mountedChildren(1, 1)})
	Within(t, "update", func() { NoError(t, h.fiber(t, "grp:x").Update(taggedOptions{Tag: "x", N: 7}, false)) })
	Within(t, "flush", func() { NoError(t, h.set.Flush()) })
	Equal(t, mountedChildren(1, 1), readFile(t, h.path("children.yml")), "the mounted file was written")
	True(t, strings.Contains(readFile(t, h.path("user.jsonc")), `"grp:x"`), "the edit is not in the writable layer: "+readFile(t, h.path("user.jsonc")))

	writeFile(t, h.path("children.yml"), mountedChildren(1, 2))
	before := h.loadCount("x")
	Within(t, "reload", func() { NoError(t, h.set.Reload()) })
	children := config0(t, h.loader.Snapshot(), "grp").Children
	Equal(t, `{"n":7,"tag":"x"}`, config(t, children, "x"))
	Equal(t, `{"n":2,"tag":"y"}`, config(t, children, "y"))
	Equal(t, before, h.loadCount("x"), "the edited child was reloaded by a change to its sibling")
}

func config0(t *testing.T, tree []loader.EntryOptions, id string) loader.EntryOptions {
	t.Helper()
	for _, entry := range tree {
		if entry.ID == id {
			return entry
		}
	}
	t.Fatalf("no entry %q in the composed tree", id)
	return loader.EntryOptions{}
}

// A mounted file that is missing gives the group no children and is reported; once
// it is written, the next read mounts it. A file that no longer parses keeps the
// children it gave, and a file that mounts itself is refused.
func TestLayerSetAMissingOrSelfMountedFileIsReported(t *testing.T) {
	h := startMounted(t, false, map[string]string{"base.jsonc": mountBase})
	True(t, h.loader.Find("grp") != nil, "the group is not loaded")
	True(t, h.loader.Find("grp:x") == nil, "a missing mounted file gave children")
	True(t, mentions(h.logs, "does not exist"), "the missing mounted file was not reported")

	writeFile(t, h.path("children.yml"), mountedChildren(1, 1))
	Within(t, "reload", func() { NoError(t, h.set.Reload()) })
	Equal(t, 1, h.loadCount("x"))
	x := h.fiber(t, "grp:x")

	writeFile(t, h.path("children.yml"), `{ not an array`)
	Within(t, "reload", func() { NoError(t, h.set.Reload()) })
	True(t, h.fiber(t, "grp:x") == x, "a corrupt mounted file dropped its children")
	True(t, mentions(h.logs, "keeping its last children"), "the corrupt mounted file was not reported")

	writeFile(t, h.path("children.yml"), `[ { "id": "loop", "group": true, "mount": "children.yml" } ]`)
	Within(t, "reload", func() { NoError(t, h.set.Reload()) })
	True(t, h.loader.Find("grp:loop") != nil, "the self-mounting group is not loaded")
	True(t, h.loader.Find("grp:x") == nil, "the old children were kept")
	True(t, mentions(h.logs, "already being mounted"), "the mount cycle was not reported")
}

func mentions(logs *cordis.MemoryExporter, text string) bool {
	for _, level := range []cordis.LogLevel{cordis.LevelWarn, cordis.LevelError} {
		for _, line := range Texts(logs, level) {
			if strings.Contains(line, text) {
				return true
			}
		}
	}
	return false
}

// "source" is not a key of an entry: a group written with it has one "unknown key"
// issue at that key and no children.
func TestAGroupSourceKeyIsAnUnknownKey(t *testing.T) {
	doc := Must(loader.ParseLayer(loader.JSON, "layer.json", []byte(`[
  { "insert": [ { "id": "grp", "group": true, "source": "children.yml" } ] }
]`)))
	Equal(t, 1, len(doc.Ops))
	entries := doc.Ops[0].Entries
	issues := (&loader.Document{Entries: entries}).Issues()
	Equal(t, 1, len(issues), fmt.Sprint(issues))
	Equal(t, "unknown key", issues[0].Message)
	True(t, strings.HasSuffix(issues[0].Path, ".source"), "issue path "+issues[0].Path)
	Equal(t, 0, len(entries[0].Children))
	Equal(t, "", entries[0].Mount)
}

// mount must be a path, is exclusive with children written in place, and needs a group.
func TestMountIsCheckedWhereItIsWritten(t *testing.T) {
	for _, tc := range []struct{ entry, want string }{
		{`{ "id": "g", "group": true, "mount": 3 }`, "must be a file path"},
		{`{ "id": "g", "group": true, "mount": "" }`, "must be a file path"},
		{`{ "id": "g", "group": true, "mount": "c.yml", "children": [] }`, "cannot also be written in place"},
	} {
		doc := Must(loader.Parse(loader.JSON, "f.json", []byte("["+tc.entry+"]")))
		issues := doc.Issues()
		Equal(t, 1, len(issues), tc.entry)
		True(t, strings.Contains(issues[0].Message, tc.want), tc.entry+": "+issues[0].Message)
		Equal(t, "[0].mount", issues[0].Path, tc.entry)
	}

	h := startMounted(t, false, map[string]string{"base.jsonc": `[]`})
	doc := Must(loader.Parse(loader.JSON, "f.json", []byte(`[ { "id": "n", "name": "Tagged", "mount": "c.yml" } ]`)))
	issues := h.loader.Validate(doc.Entries)
	Equal(t, 1, len(issues), fmt.Sprint(issues))
	True(t, strings.Contains(issues[0].Message, "not a group"), issues[0].Message)
}
