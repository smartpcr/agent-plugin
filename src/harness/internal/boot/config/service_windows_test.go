//go:build windows

package config_test

import (
	"testing"

	"golang.org/x/sys/windows"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
)

// A read of the layers in flight holds no layer against the rename that publishes
// an edit, nor against the file's removal: the service opens a layer sharing
// delete access, which os.ReadFile does not. Two handles on a file either share
// or they do not, whichever was opened first, so the layer is held here the way
// that rename holds it, with delete access, and read beside it; a read that did
// not share delete access is refused as "being used by another process".
func TestLayersAreReadSharingDeleteAccess(t *testing.T) {
	h, p := newHome(t), newProbes(t)
	cs, err := config.NewService(config.ServiceOptions{Stack: h.stack, Catalog: p.cat})
	if err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(profile.LayerPath(h.root, h.def.Name))
	if err != nil {
		t.Fatal(err)
	}
	held, err := windows.CreateFile(name, windows.DELETE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(held)
	if _, err := cs.Draft(); err != nil {
		t.Fatalf("reading a layer held with delete access: %v", err)
	}
}
