package subprocess

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Registry holds the process trees a running host started, so that a shutdown
// whose bound passed can force-stop the trees whose owners' cleanups are stuck.
type Registry struct {
	mu    sync.Mutex
	procs []*Process
	// record is the run/owners.json record OpenRegistry opened; nil keeps none.
	record *ownerRecord
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry { return &Registry{} }

// Add registers p and returns the function that removes it again; the owner calls
// remove once the tree is gone. A detached launch is not registered.
func (r *Registry) Add(p *Process) (remove func()) {
	if p.detached {
		return func() {} // never stopped by the host, so never held (Spec.Detach)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	// A tree is held once, whether its owner added it or the registry adopted it.
	if !slices.Contains(r.procs, p) {
		r.procs = append(r.procs, p)
		r.record.track(p) // recorded until its tree is gone (owners_record.go)
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			if i := slices.Index(r.procs, p); i >= 0 {
				r.procs = slices.Delete(r.procs, i, i+1)
			}
		})
	}
}

// Close ends the owner record at the host's shutdown, after the forced stop:
// this host's entries are removed in one last change and the record is not
// changed again, so a tree released later does not write it. The registry's
// trees stay; Live and StopAll keep working. Close is idempotent.
func (r *Registry) Close() { r.record.close() }

// Live returns the registered processes whose trees are not gone; a gone tree
// is dropped, so a tree whose owner never removed it does not linger.
func (r *Registry) Live() []*Process {
	r.mu.Lock()
	defer r.mu.Unlock()
	kept := r.procs[:0]
	for _, p := range r.procs {
		if !p.gone() {
			kept = append(kept, p)
		}
	}
	clear(r.procs[len(kept):])
	r.procs = kept
	return slices.Clone(kept)
}

// adopters are the registries that hold every tree Start creates (Adopt).
var adopters struct {
	sync.Mutex
	regs []*Registry
}

// Adopt makes r hold every tree Start creates in this process from now on, as
// though its owner had added it, until release is called. A host's registry
// adopts for the host's lifetime, so the trees its components start (the shell
// tools, plugin hosts, MCP servers, workflows, helpers) are in Live, StopAll,
// PeerTree and the owner record without each owner adding them. Release stops
// the adoption; the trees already held stay until they are gone. Two hosts in
// one process (tests) each adopt every tree either starts. Release is
// idempotent.
func (r *Registry) Adopt() (release func()) {
	adopters.Lock()
	adopters.regs = append(adopters.regs, r)
	adopters.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			adopters.Lock()
			defer adopters.Unlock()
			if i := slices.Index(adopters.regs, r); i >= 0 {
				adopters.regs = slices.Delete(adopters.regs, i, i+1)
			}
		})
	}
}

// adopt adds p to every adopting registry.
func adopt(p *Process) {
	adopters.Lock()
	regs := slices.Clone(adopters.regs)
	adopters.Unlock()
	for _, r := range regs {
		r.Add(p)
	}
}

// StopAll stops every registered tree with the grace given, in parallel, and
// returns the joined failures. Each tree is removed once it is gone. With no grace
// every tree is killed first, even one whose StopTree another caller is running.
// StopAll returns by ctx's end in any case: trees still stopping then are killed
// once more and reported, and their stops go on in the background.
func (r *Registry) StopAll(ctx context.Context, grace time.Duration) error {
	procs := r.Live()
	if grace <= 0 {
		for _, p := range procs {
			_ = p.Kill()
		}
	}
	errs := make([]error, len(procs))
	var wg sync.WaitGroup
	for i, p := range procs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if errs[i] = p.StopTree(ctx, grace); errs[i] == nil {
				r.mu.Lock()
				if j := slices.Index(r.procs, p); j >= 0 {
					r.procs = slices.Delete(r.procs, j, j+1)
				}
				r.mu.Unlock()
			}
		}()
	}
	all := make(chan struct{})
	go func() {
		wg.Wait()
		close(all)
	}()
	select {
	case <-all:
		return errors.Join(errs...)
	case <-ctx.Done():
	}
	var waiting []string
	for _, p := range r.Live() {
		if slices.Contains(procs, p) {
			_ = p.Kill()
			waiting = append(waiting, strconv.Itoa(p.Pid()))
		}
	}
	if len(waiting) == 0 {
		return nil
	}
	return fmt.Errorf("process trees %s still stopping: %w", strings.Join(waiting, ", "), context.Cause(ctx))
}
