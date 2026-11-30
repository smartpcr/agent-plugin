//go:build testhook

package boot

// The test control of a testhook launch (DH-E-BOOT-2): a launch on a home holding
// the directory testkit/probe.ControlDir serves, on loopback, its probe report
// (GET /inspect), its last reload rejection (GET /rejection), an edit
// "<id>.<field>=<value>" applied through config.Service.Apply (POST /hook,
// form field edit) and the layer lock taken and kept until the process dies
// (POST /hold). Every call carries the launch's token (probe.TokenHeader), a
// random value written to <ControlDir>/<pid>.token (0600, in the private home)
// before the address is written to <ControlDir>/<pid>.addr; a call without it is
// refused 403. No release build carries the tag.

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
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
	token    string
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
	_, stop, err := startTestkitControl(dir, os.Getpid(), c)
	if err != nil {
		s.note("dsh: testkit control: %v\n", err)
		return
	}
	s.OnRelease(stop)
}

// startTestkitControl serves c on loopback and publishes its token, then its
// address, under dir for pid. When publication fails the server is closed and
// no file is left, so a waiting test sees the diagnostic rather than a server
// nobody can find.
func startTestkitControl(dir string, pid int, c *testkitCtl) (url string, stop func(), err error) {
	c.token = rand.Text()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	url = "http://" + ln.Addr().String()
	srv := &http.Server{Handler: c.mux(), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	base := filepath.Join(dir, strconv.Itoa(pid))
	token, addr := base+".token", base+".addr"
	remove := func() {
		_ = os.Remove(token)
		_ = os.Remove(addr)
		_ = os.Remove(token + ".tmp")
		_ = os.Remove(addr + ".tmp")
	}
	if err := errors.Join(publish(token, c.token), publish(addr, url)); err != nil {
		_ = srv.Close()
		remove()
		return url, nil, fmt.Errorf("publish the control at %s: %w", url, err)
	}
	return url, func() { _ = srv.Close(); remove() }, nil
}

// publish writes text to path atomically; it stops at the first failure.
func publish(path, text string) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(text), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (c *testkitCtl) mux() http.Handler {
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
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get(probe.TokenHeader)), []byte(c.token)) != 1 {
			http.Error(w, "testkit/token: the token does not match this launch's", http.StatusForbidden)
			return
		}
		m.ServeHTTP(w, r)
	})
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
