//go:build e2e

package e2e

// Step definitions of dh_s_20_ui_shell_and_design_system_stored_ui_preferences.feature:
// Stage 3.7, the per-principal preference store of ui.prefs (C70,
// DH-D-UICORE-5). TC-13s runs on a real modernc.org/sqlite file under a
// testkit/temphome home: the store is closed, the database closed and reopened,
// and the values read back; a row then rewritten the way another build would
// (a string for an int) reads the default and is logged once. TC-09a runs on an
// in-memory store. Nothing skips.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
)

// supOuterT is the suite's *testing.T: temphome needs a testing.TB, which
// godog's step context does not provide.
var supOuterT *testing.T

var supBG = context.Background()

const supWidthDefault = 240

type supState struct {
	cleanups []func()

	// Preferences survive a restart
	path   string
	db     *sqlite.Store
	store  *prefs.Store
	width  prefs.Pref[int]
	who    access.Principal
	other  access.Principal
	logMu  sync.Mutex
	logged []string

	// Typed handles reject wrong types
	mem       *prefs.Store
	collapsed prefs.Pref[bool]
	decodeErr error
}

func (s *supState) cleanup() {
	for i := len(s.cleanups) - 1; i >= 0; i-- {
		s.cleanups[i]()
	}
	s.cleanups = nil
}

func (s *supState) log(format string, args ...any) {
	s.logMu.Lock()
	defer s.logMu.Unlock()
	s.logged = append(s.logged, fmt.Sprintf(format, args...))
}

func (s *supState) takeLogs() []string {
	s.logMu.Lock()
	defer s.logMu.Unlock()
	out := s.logged
	s.logged = nil
	return out
}

// supRowKey is the kv key ui.prefs keeps a principal's unkeyed preference under:
// kind/id/name, each part path-escaped.
func supRowKey(who access.Principal, name string) string {
	return url.PathEscape(who.Kind) + "/" + url.PathEscape(who.ID) + "/" + url.PathEscape(name)
}

func (s *supState) openDB() error {
	db, err := sqlite.Open(supBG, s.path)
	if err != nil {
		return fmt.Errorf("open the preference database %s: %w", s.path, err)
	}
	s.db = db
	s.cleanups = append(s.cleanups, func() { _ = db.Close(supBG) })
	return nil
}

// openStore opens the store over the current database and declares the width.
func (s *supState) openStore() error {
	st, err := prefs.Open(supBG, s.db, prefs.WithLog(s.log))
	if err != nil {
		return fmt.Errorf("open the preference store: %w", err)
	}
	s.store = st
	s.cleanups = append(s.cleanups, st.Close)
	if s.width, err = prefs.Define(st, "pane.nav.width", supWidthDefault); err != nil {
		return fmt.Errorf("declare pane.nav.width: %w", err)
	}
	return nil
}

func (s *supState) storedRaw(name string) (string, bool, error) {
	var raw string
	err := s.db.ReadTx(supBG, func(tx *sql.Tx) error {
		return tx.QueryRowContext(supBG, `SELECT value FROM kv WHERE namespace = ? AND key = ?`,
			prefs.Namespace, supRowKey(s.who, name)).Scan(&raw)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return raw, err == nil, err
}

// ---- Preferences survive a restart (TC-13s) ----

func (s *supState) aPreferenceStoreOnASqliteFile() error {
	if supOuterT == nil {
		return fmt.Errorf("the suite's *testing.T is not set")
	}
	s.path = temphome.New(supOuterT).DB()
	s.who = access.Principal{Kind: "peer", ID: "p1"}
	s.other = access.Principal{Kind: "peer", ID: "p2"}
	if err := s.openDB(); err != nil {
		return err
	}
	return s.openStore()
}

func (s *supState) isSetAndTheStoreIsReopened(name string, v int) error {
	if name != s.width.Name {
		return fmt.Errorf("the scenario declares %q, not %q", s.width.Name, name)
	}
	if err := s.width.Set(supBG, s.who, v); err != nil {
		return fmt.Errorf("set %s = %d: %w", name, v, err)
	}
	s.store.Close()
	if err := s.db.Close(supBG); err != nil {
		return fmt.Errorf("close the database: %w", err)
	}
	if err := s.openDB(); err != nil {
		return err
	}
	if err := s.openStore(); err != nil {
		return err
	}
	raw, ok, err := s.storedRaw(name)
	if err != nil {
		return fmt.Errorf("read the stored row of %s: %w", name, err)
	}
	if !ok || raw != fmt.Sprint(v) {
		return fmt.Errorf("the database row %q of %s after reopen = %q (present %v), want %d",
			supRowKey(s.who, name), name, raw, ok, v)
	}
	return nil
}

func (s *supState) reads(name string, want int) error {
	if got := s.width.Get(supBG, s.who); got != want {
		return fmt.Errorf("%s reads %d, want %d", name, got, want)
	}
	if got := s.takeLogs(); len(got) != 0 {
		return fmt.Errorf("a valid row was reported: %q", got)
	}
	return nil
}

func (s *supState) anotherPrincipalReadsTheDefault(want int) error {
	if got := s.width.Get(supBG, s.other); got != want {
		return fmt.Errorf("another principal reads %d, want the default %d", got, want)
	}
	return nil
}

func (s *supState) theStoredRowIsReplacedByTheString(name, text string) error {
	s.store.Close()
	value := fmt.Sprintf("%q", text)
	if err := s.db.WriteTx(supBG, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(supBG, `UPDATE kv SET value = ? WHERE namespace = ? AND key = ?`,
			value, prefs.Namespace, supRowKey(s.who, name))
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return fmt.Errorf("rewrote %d rows (%v), want 1", n, err)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("rewrite the row of %s: %w", name, err)
	}
	return s.openStore()
}

func (s *supState) readsTheDefault(name string, want int) error {
	for range 2 {
		if got := s.width.Get(supBG, s.who); got != want {
			return fmt.Errorf("a stored string for the int %s reads %d, want the default %d", name, got, want)
		}
	}
	raw, ok, err := s.storedRaw(name)
	if err != nil || !ok || raw != `"wide"` {
		return fmt.Errorf("reading the default must leave the bad row in place: %q present %v (%v)", raw, ok, err)
	}
	return nil
}

func (s *supState) theBadRowIsReportedOnce() error {
	got := s.takeLogs()
	if len(got) != 1 || !strings.Contains(got[0], `"wide"`) || !strings.Contains(got[0], "pane.nav.width") {
		return fmt.Errorf("reports = %q, want exactly one naming pane.nav.width and \"wide\"", got)
	}
	return nil
}

// ---- Typed handles reject wrong types (TC-09a) ----

func (s *supState) anInMemoryStoreWithABoolPref(name string) error {
	s.mem = prefs.NewMemory()
	s.cleanups = append(s.cleanups, s.mem.Close)
	s.who = access.OwnerPrincipal()
	var err error
	if s.collapsed, err = prefs.Define(s.mem, name, false); err != nil {
		return fmt.Errorf("declare %s: %w", name, err)
	}
	if err := s.collapsed.Set(supBG, s.who, true); err != nil {
		return fmt.Errorf("store %s = true: %w", name, err)
	}
	if !s.collapsed.Get(supBG, s.who) {
		return fmt.Errorf("%s does not read the stored true", name)
	}
	return nil
}

func (s *supState) itIsDecodedFromTheFormValue(v string) error {
	_, s.decodeErr = s.collapsed.Decode(url.Values{prefs.FormField: {v}})
	return nil
}

func (s *supState) itReturnsAValidationError() error {
	if !errors.Is(s.decodeErr, prefs.ErrInvalid) {
		return fmt.Errorf("Decode = %v, want %s", s.decodeErr, prefs.ReasonInvalid)
	}
	return nil
}

func (s *supState) settingItFromTheFormValueReturnsAValidationError(v string) error {
	if err := s.collapsed.SetForm(supBG, s.who, url.Values{prefs.FormField: {v}}); !errors.Is(err, prefs.ErrInvalid) {
		return fmt.Errorf("SetForm(%q) = %v, want %s", v, err, prefs.ReasonInvalid)
	}
	return nil
}

func (s *supState) theStoredValueIsUnchanged() error {
	if !s.collapsed.Get(supBG, s.who) {
		return fmt.Errorf("%s changed from the stored true after a refused form value", s.collapsed.Name)
	}
	return nil
}

func InitializeScenario_dh_s_20_ui_shell_and_design_system_stored_ui_preferences(ctx *godog.ScenarioContext) {
	s := &supState{}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.cleanup()
		return c, err
	})

	ctx.Step(`^a preference store on a sqlite file in a temporary home$`, s.aPreferenceStoreOnASqliteFile)
	ctx.Step(`^"([^"]+)" is set to (\d+) and the store is closed and reopened$`, s.isSetAndTheStoreIsReopened)
	ctx.Step(`^"([^"]+)" reads (\d+)$`, s.reads)
	ctx.Step(`^another principal reads the default (\d+)$`, s.anotherPrincipalReadsTheDefault)
	ctx.Step(`^the stored row of "([^"]+)" is replaced by the string "([^"]*)"$`, s.theStoredRowIsReplacedByTheString)
	ctx.Step(`^"([^"]+)" reads the default (\d+)$`, s.readsTheDefault)
	ctx.Step(`^the bad row is reported once$`, s.theBadRowIsReportedOnce)

	ctx.Step(`^an in-memory store with a Pref\[bool\] "([^"]+)" stored as true$`, s.anInMemoryStoreWithABoolPref)
	ctx.Step(`^it is decoded from the form value "([^"]*)"$`, s.itIsDecodedFromTheFormValue)
	ctx.Step(`^it returns a validation error$`, s.itReturnsAValidationError)
	ctx.Step(`^setting it from the form value "([^"]*)" returns a validation error$`, s.settingItFromTheFormValueReturnsAValidationError)
	ctx.Step(`^the stored value is unchanged$`, s.theStoredValueIsUnchanged)
}

func TestE2E_dh_s_20_ui_shell_and_design_system_stored_ui_preferences(t *testing.T) {
	supOuterT = t
	suite := godog.TestSuite{
		Name:                "dh_s_20_ui_shell_and_design_system_stored_ui_preferences",
		ScenarioInitializer: InitializeScenario_dh_s_20_ui_shell_and_design_system_stored_ui_preferences,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_20_ui_shell_and_design_system_stored_ui_preferences.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
