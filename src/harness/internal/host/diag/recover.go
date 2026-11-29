package diag

import (
	"fmt"
	"os"
	"runtime/debug"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
)

// PanicError is a recovered goroutine panic as an error: the value the goroutine
// panicked with and that goroutine's stack. A value that is an error, such as the
// runtime.Error of a nil dereference or of a fault under debug.SetPanicOnFault, is
// its cause.
type PanicError struct {
	Value any
	Stack []byte
}

func (e *PanicError) Error() string { return fmt.Sprintf("panic: %v\n%s", e.Value, e.Stack) }

// Unwrap is the panic value when it is an error, else nil.
func (e *PanicError) Unwrap() error {
	err, _ := e.Value.(error)
	return err
}

// fatalStop is what Go runs after Fatal: the stop boot.Run ends in after its own
// recover, a fatal stop of the launch with output.Fatal, so Run unloads the tree
// within FatalReleaseTimeout and the process exits non-zero. It runs even when an
// earlier fatal error was the one reported (Fatal then releases nothing). A test
// replaces it.
var fatalStop = func(app launch.App) { app.Stop(launch.Fatal, output.Fatal) }

// fatalExit is what Go runs after Fatal when ctx has no app to stop: the process
// exits at once with output.Fatal, so a reported panic never lets it continue
// (fail closed). A test replaces it.
var fatalExit = func() { os.Exit(output.Fatal) }

// Go runs fn in a new goroutine whose panic is the launch's fatal error (K10): the
// value is recovered, reported through the fatal path of ctx (Key) with source as
// its source, so one owner-only report under <home>/reports is written and named
// on standard error, and then the launch's app (launch.AppKey) gets a fatal stop;
// a ctx without an app makes the process exit with output.Fatal instead. Both
// services are read now, on the calling goroutine. A ctx without a fatal path
// leaves the panic to the runtime (its crash output, run/crash.txt): the goroutine
// panics again with the recovered error, so nothing is swallowed.
func Go(ctx *cordis.Context, source string, fn func()) {
	path, _ := Key.Lookup(ctx)
	app, _ := launch.AppKey.Lookup(ctx)
	go func() {
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			err := &PanicError{Value: v, Stack: debug.Stack()}
			if path == nil {
				panic(err)
			}
			path.Fatal(source, err)
			if app == nil {
				fatalExit()
				return
			}
			fatalStop(app)
		}()
		fn()
	}()
}
