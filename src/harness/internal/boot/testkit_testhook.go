//go:build testhook

package boot

// The test control of a testhook launch (DH-E-BOOT-2): a launch on a home holding
// the directory testkit/probe.ControlDir serves, on loopback, its probe report
// (GET /inspect), its last reload rejection (GET /rejection), an edit
// "<id>.<field>=<value>" applied through config.Service.Apply (POST /hook,
// form field edit) and the layer lock taken and kept until the process dies
// (POST /hold), and writes its address to <ControlDir>/<pid>.addr. No release
// build carries the tag.

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/probe"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/fsx"
)

func init() { testkitControl = serveTestkitControl }

type testkitCtl struct {
	svc      *config.Service // nil: the profile does not reload
	mu       sync.Mutex
	rejected string
	held     []*fsx.FileLock
}

func serveTestkitControl(ctx context.Context, s *State) {
	dir := filepath.Join(s.Home.Root(), probe.ControlDir)
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return
	}
	c := &testkitCtl{svc: s.Config}
	if c.svc != nil {
		c.svc.OnRejected(func(err error) {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.rejected = err.Error()
		})
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		s.note("dsh: testkit control: %v\n", err)
		return
	}
	srv := &http.Server{Handler: c.mux(), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	addr := filepath.Join(dir, strconv.Itoa(os.Getpid())+".addr")
	tmp := addr + ".tmp"
	if err := os.WriteFile(tmp, []byte("http://"+ln.Addr().String()), 0o600); err == nil {
		err = os.Rename(tmp, addr)
	}
	s.OnRelease(func() { _ = srv.Close(); _ = os.Remove(addr) })
}

func (c *testkitCtl) mux() *http.ServeMux {
	m := http.NewServeMux()
	m.HandleFunc("GET /inspect", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, probe.Report()) })
	m.HandleFunc("GET /rejection", func(w http.ResponseWriter, _ *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		fmt.Fprintln(w, c.rejected)
	})
	m.HandleFunc("POST /hook", func(w http.ResponseWriter, r *http.Request) {
		rev, err := c.hook(r.Context(), r.FormValue("edit"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		fmt.Fprintln(w, "applied", rev)
	})
	m.HandleFunc("POST /hold", func(w http.ResponseWriter, r *http.Request) {
		if err := c.hold(r.Context()); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		fmt.Fprintln(w, "held")
	})
	return m
}

// hook applies edit through the one edit path, against the layers on disk now.
func (c *testkitCtl) hook(ctx context.Context, edit string) (string, error) {
	if c.svc == nil {
		return "", fmt.Errorf("this launch does not reload")
	}
	op, err := probe.ParseEdit(edit)
	if err != nil {
		return "", err
	}
	draft, err := c.svc.Draft()
	if err != nil {
		return "", err
	}
	return c.svc.Apply(ctx, config.Edit{Revision: draft.Revision, Ops: []loader.Op{op}})
}

// hold takes the writable layer's lock, as Apply's guard does, and never
// releases it: only the process's death does.
func (c *testkitCtl) hold(ctx context.Context) error {
	if c.svc == nil {
		return fmt.Errorf("this launch does not reload")
	}
	path := c.svc.Current().Writable()
	if path == "" {
		return fmt.Errorf("no writable layer")
	}
	lock, err := fsx.Lock(ctx, path+".lock")
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.held = append(c.held, lock)
	return nil
}
