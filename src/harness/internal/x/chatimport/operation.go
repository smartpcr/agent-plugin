package chatimport

import (
	"context"
	"errors"
	"runtime/debug"
	"sync"
)

// State is the stage of a form import.
type State string

// The states of an Operation.
const (
	StateUploading State = "uploading"
	StateImporting State = "importing"
	StateDone      State = "done"
	StateFailed    State = "failed"
)

// Operation is a form import as its page shows it.
type Operation struct {
	State State
	// Workspace is the workspace the sessions join; empty while uploading.
	Workspace string
	// Done of Total conversations are handled.
	Done, Total int
	// Result is what was written, of a failed import too. It is set at the end.
	Result Result
	// Err is why a failed import ended.
	Err error
	// CopyLeft says that the staging file could not be removed. The next form
	// import or start removes it.
	CopyLeft bool
}

// Ended reports whether the import is over.
func (o Operation) Ended() bool { return o.State == StateDone || o.State == StateFailed }

// errStopped refuses an upload to a component that is stopping.
var errStopped = errors.New("the chat import is stopping")

// operations runs the form imports of one component, one at a time in the
// importer's slot. A run belongs to the component, not to the request that
// started it. The last one stays readable until the next starts.
type operations struct {
	im      Importer
	staging *staging
	log     func(format string, args ...any)
	// changed is called, without the lock, after every change of the operation.
	changed func()
	ctx     context.Context
	cancel  context.CancelFunc

	mu      sync.Mutex
	closed  bool
	active  *Operation // an upload or a run
	last    *Operation // the last one that ended
	running sync.WaitGroup
}

// newOperations runs imports until close or the end of ctx.
func newOperations(ctx context.Context, im Importer, s *staging, log func(format string, args ...any), changed func()) *operations {
	if changed == nil {
		changed = func() {}
	}
	o := &operations{im: im, staging: s, log: log, changed: changed}
	o.ctx, o.cancel = context.WithCancel(ctx)
	return o
}

// close refuses further uploads, cancels the run and waits until it, and an
// upload under way, have cleaned up.
func (o *operations) close() {
	o.mu.Lock()
	o.closed = true
	o.mu.Unlock()
	o.cancel()
	o.running.Wait()
}

// current is the operation under way, or else the last one; false before the
// first.
func (o *operations) current() (Operation, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	switch {
	case o.active != nil:
		return *o.active, true
	case o.last != nil:
		return *o.last, true
	}
	return Operation{}, false
}

// set changes the operation under way.
func (o *operations) set(change func(*Operation)) {
	o.mu.Lock()
	change(o.active)
	o.mu.Unlock()
	o.changed()
}

// upload is an import that has the slot and is not started yet. Its request ends
// it with start or abandon; abandon after a start does nothing.
type upload struct {
	o     *operations
	slot  *Slot
	file  *staged
	ended bool
}

// begin takes the slot for an upload. It is ReasonBusy during another import.
func (o *operations) begin() (*upload, error) {
	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		return nil, errStopped
	}
	slot, err := o.im.Reserve()
	if err != nil {
		o.mu.Unlock()
		return nil, err
	}
	o.active = &Operation{State: StateUploading}
	o.running.Add(1)
	o.mu.Unlock()
	o.changed()
	return &upload{o: o, slot: slot}, nil
}

// stage makes the upload's staging file.
func (u *upload) stage(ctx context.Context) (err error) {
	u.file, err = u.o.staging.create(ctx)
	return err
}

// abandon removes the staging file and frees the slot. The last import's result
// is readable again: an upload that was refused is no import.
func (u *upload) abandon() {
	if u.ended {
		return
	}
	u.ended = true
	if u.file != nil {
		u.file.discard()
	}
	u.o.end(u.slot, nil)
}

// start runs the import of the staged file in the component. It fails, and the
// upload is still the caller's to abandon, when the component is stopping.
func (u *upload) start(opts Options) error {
	o := u.o
	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		return errStopped
	}
	u.ended = true
	*o.active = Operation{State: StateImporting, Workspace: opts.Workspace}
	o.mu.Unlock()
	o.changed()
	go func() {
		res, err := o.run(u, opts)
		left := !u.file.discard()
		o.end(u.slot, func(op *Operation) {
			op.State, op.Result, op.Err, op.CopyLeft = StateDone, res, err, left
			if err != nil {
				op.State = StateFailed
			}
		})
	}()
	return nil
}

// end frees the slot, and keeps the operation as the last one when result ends
// it. The slot is free before anyone can read the end.
func (o *operations) end(slot *Slot, result func(*Operation)) {
	o.mu.Lock()
	if result != nil {
		result(o.active)
		o.last = o.active
	}
	o.active = nil
	slot.Release()
	o.mu.Unlock()
	o.changed()
	o.running.Done()
}

// run imports the staged file. A panic over what the export holds fails this
// import, not the host.
func (o *operations) run(u *upload, opts Options) (res Result, err error) {
	res = noResult()
	z, err := u.file.open()
	if err != nil {
		return res, err
	}
	defer func() {
		if v := recover(); v != nil {
			// The value may quote the export, so only its type is logged.
			o.log("chat import: the import panicked with a %T\n%s", v, debug.Stack())
			err = errors.New("the import failed unexpectedly")
		}
	}()
	defer func() {
		if err := z.Close(); err != nil {
			o.log("chat import: closing the staging file: %v", pathless(err))
		}
	}()
	err = u.slot.runInto(o.ctx, &res, z, opts, func(done, total int) {
		o.set(func(op *Operation) { op.Done, op.Total = done, total })
	})
	return res, err
}
