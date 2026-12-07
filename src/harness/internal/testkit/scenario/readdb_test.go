package scenario

import (
	"context"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
)

// OpenDBReadOnly reads the database the store created in a home, and refuses a
// write.
func TestOpenDBReadOnlyReadsAndRefusesWrites(t *testing.T) {
	l := home.New(Home(t))
	ctx := context.Background()
	st, err := sqlite.OpenHome(ctx, l)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(ctx); err != nil {
		t.Fatal(err)
	}
	db, err := OpenDBReadOnly(l.DB())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM kv`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the kv rows of a new home: %d, %v; want 0, nil", n, err)
	}
	if _, err := db.Exec(`CREATE TABLE scratch (a)`); err == nil {
		t.Fatal("a write through OpenDBReadOnly succeeded")
	}
}
