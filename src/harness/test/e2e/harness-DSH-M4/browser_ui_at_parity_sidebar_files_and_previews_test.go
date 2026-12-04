//go:build e2e

package e2e

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"
	_ "modernc.org/sqlite"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
)

// Stage 8.5 (implementation-plan.md) on the real dsh web: the sidebar's archive,
// undo and delete (ui/nav's row menu over host/routes/workspaces and
// host/routes/sessions) persist in the host's modernc SQLite store. The host and
// its owner client are those of the Stage 8.1 suite (uhpState.startHost); the
// requests carry htmx's headers where the sidebar sends them.

var sfpOuterT *testing.T

type sfpState struct {
	uhpState
	sids   []string
	status int
	body   string
}

// webWithThreeSessions starts dsh web with a session in each of three
// workspaces (a workspace's blank session is reused, so one per workspace).
func (s *sfpState) webWithThreeSessions() error {
	if err := s.startHost(uhpBin); err != nil {
		return err
	}
	s.sids = []string{s.sid, s.other}
	dir := filepath.Join(s.root, "workspace3")
	var ws struct {
		ID string `json:"id"`
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := s.c.postJSON("/workspaces", url.Values{"path": {dir}}, &ws); err != nil {
		return err
	}
	third, err := s.newSession(ws.ID, "sfp-3")
	if err != nil {
		return err
	}
	s.sids = append(s.sids, third)
	if third == s.sid || third == s.other {
		return fmt.Errorf("the third session is an earlier one (%s)", third)
	}
	return nil
}

// sidebar sends what htmx sends from the sidebar: the owner's token and origin,
// HX-Request, and HTML accepted.
func (s *sfpState) sidebar(method, path string) error {
	code, body, err := s.c.request(method, path, nil, "text/html", map[string]string{"HX-Request": "true"})
	s.status, s.body = code, string(body)
	return err
}

func (s *sfpState) archivesFirst() error {
	return s.sidebar(http.MethodPost, "/sessions/"+s.sids[0]+"/archive")
}

func (s *sfpState) undoPath() string { return "/sessions/" + s.sids[0] + "/archive" }

func (s *sfpState) noticeOffersUndo() error {
	if s.status != http.StatusOK || !strings.Contains(s.body, "Session archived.") ||
		!strings.Contains(s.body, `hx-delete="`+s.undoPath()+`"`) {
		return fmt.Errorf("the archive answered %d:\n%s", s.status, s.body)
	}
	return nil
}

// undoes follows the notice's undo form: its hx-delete path.
func (s *sfpState) undoes() error { return s.sidebar(http.MethodDelete, s.undoPath()) }

func (s *sfpState) noticeRestored() error {
	if s.status != http.StatusOK || !strings.Contains(s.body, "Session restored.") {
		return fmt.Errorf("the undo answered %d:\n%s", s.status, s.body)
	}
	return nil
}

func (s *sfpState) deletesSecond() error {
	code, body, err := s.c.send(http.MethodDelete, "/sessions/"+s.sids[1], nil)
	if err != nil {
		return err
	}
	if code != http.StatusNoContent {
		return fmt.Errorf("DELETE /sessions/%s answered %d: %s", s.sids[1], code, body)
	}
	return nil
}

func (s *sfpState) stops() error {
	err := s.host.Stop()
	s.host = nil
	return err
}

func (s *sfpState) open() (*sql.DB, error) {
	return sql.Open("sqlite", home.New(filepath.Join(s.root, "home")).DB())
}

// storeShows reads the reopened store: the second session deleted (gone, or
// marked deleting for the collector) and the first and third active.
func (s *sfpState) storeShows() error {
	db, err := s.open()
	if err != nil {
		return err
	}
	defer db.Close()
	active := map[string]bool{}
	rows, err := db.Query(`SELECT id FROM sessions WHERE state = 'active'`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		active[id] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(active) != 2 || !active[s.sids[0]] || !active[s.sids[2]] || active[s.sids[1]] {
		return fmt.Errorf("active sessions %v, want %s and %s with %s deleted", active, s.sids[0], s.sids[2], s.sids[1])
	}
	var state string
	switch err := db.QueryRow(`SELECT state FROM sessions WHERE id = ?`, s.sids[1]).Scan(&state); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return err
	case state != "deleting":
		return fmt.Errorf("the deleted session reads %q", state)
	}
	return nil
}

func (s *sfpState) firstNotArchived() error {
	db, err := s.open()
	if err != nil {
		return err
	}
	defer db.Close()
	var archive string
	err = db.QueryRow(`SELECT f.archive FROM session_flags f JOIN sessions s ON s.uid = f.session WHERE s.id = ?`, s.sids[0]).Scan(&archive)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("the first session has no flags row: the archive never reached the store")
	}
	if err != nil {
		return err
	}
	if archive != "" {
		return fmt.Errorf("the first session's archive mark is %q after the undo", archive)
	}
	return nil
}

func InitializeScenario_browser_ui_at_parity_sidebar_files_and_previews(ctx *godog.ScenarioContext) {
	s := &sfpState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = sfpState{}
		s.ctx, s.cancel = context.WithTimeout(context.Background(), 5*time.Minute)
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if err != nil && s.host != nil {
			sfpOuterT.Logf("dsh web output:\n%s", uhpRedact(uhpPlain(s.host.Stdout.String()+s.host.Stderr.String())))
		}
		s.close()
		return c, nil
	})
	ctx.Step(`^dsh web on a temp home with three sessions$`, s.webWithThreeSessions)
	ctx.Step(`^the owner archives the first session from the sidebar$`, s.archivesFirst)
	ctx.Step(`^the answer is a notice offering undo$`, s.noticeOffersUndo)
	ctx.Step(`^the owner undoes the archive from the notice$`, s.undoes)
	ctx.Step(`^the answer is a notice that the session is restored$`, s.noticeRestored)
	ctx.Step(`^the owner deletes the second session$`, s.deletesSecond)
	ctx.Step(`^dsh web stops$`, s.stops)
	ctx.Step(`^the store reopened shows one deleted and two active sessions$`, s.storeShows)
	ctx.Step(`^the first session is not archived$`, s.firstNotArchived)
}

func TestE2E_browser_ui_at_parity_sidebar_files_and_previews(t *testing.T) {
	sfpOuterT, uhpOuterT = t, t
	mod := filepath.Join("..", "..", "..")
	uhpBin = launcher.Build(t, mod, "./cmd/dsh")
	uhpTermHost = launcher.Build(t, mod, "./internal/testkit/web/testdata/termhost")
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_browser_ui_at_parity_sidebar_files_and_previews,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"browser_ui_at_parity_sidebar_files_and_previews.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("sidebar files and previews scenarios failed")
	}
}
