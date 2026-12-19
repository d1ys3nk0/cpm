package transaction

import (
	"context"
	"database/sql"
	"errors"

	"github.com/d1ys3nk0/cpm/internal/history"
	"os"
	"path/filepath"
	"testing"
)

func TestLockExcludesAnotherSwitch(t *testing.T) {
	dir := t.TempDir()
	release, err := Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := Lock(dir); err == nil {
		t.Fatal("second switch acquired lock")
	}
}

func TestRecoverRefusesLegacyPending(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pending.json"), []byte("legacy"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Recover(t.TempDir(), dir, nil); err == nil {
		t.Fatal("legacy journal accepted")
	}
}

func TestApplyAndGuardedRollback(t *testing.T) {
	root := t.TempDir()
	state := t.TempDir()
	for _, name := range []string{"state_5.sqlite", "thread_history_1.sqlite"} {
		db, err := sql.Open("sqlite3", filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		if name == "thread_history_1.sqlite" {
			if _, err = db.Exec("CREATE TABLE fixture (id TEXT)"); err != nil {
				t.Fatal(err)
			}
		}
		if name == "state_5.sqlite" {
			if _, err = db.Exec("CREATE TABLE threads (id TEXT PRIMARY KEY, model_provider TEXT, model TEXT); INSERT INTO threads VALUES ('one','old','model')"); err != nil {
				t.Fatal(err)
			}
		}
		if err = db.Close(); err != nil {
			t.Fatal(err)
		}
	}
	config := filepath.Join(root, "config.toml")
	rollout := filepath.Join(root, "rollout.jsonl")
	if err := os.WriteFile(config, []byte("old config"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rollout, []byte("old header\nbody\n"), 0600); err != nil {
		t.Fatal(err)
	}
	changes := history.Changes{Files: []history.File{{Path: rollout, Before: []byte("old header\n"), After: []byte("new header\n")}}, Rows: []history.Row{{Table: "threads", Keys: []any{"one"}, Before: []any{"old", "model"}, After: []any{"new", "model"}}}}
	db, closeDB, err := Open(root, true)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	err = Apply(root, state, db, changes, []byte("old config"), []byte("new config"), nil, []byte("new state"), func() error {
		count++
		if count == 2 {
			return errors.New("runtime restarted")
		}
		return nil
	})
	if err == nil {
		t.Fatal("guard failure accepted")
	}
	closeDB()
	for path, want := range map[string]string{config: "old config", rollout: "old header\nbody\n"} {
		b, e := os.ReadFile(path)
		if e != nil || string(b) != want {
			t.Fatalf("%s = %q, %v", path, b, e)
		}
	}
	if _, err = os.Stat(filepath.Join(state, "state.json")); !os.IsNotExist(err) {
		t.Fatalf("state should be absent, got %v", err)
	}
	db, closeDB, err = Open(root, true)
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB()
	var provider string
	if err = db.QueryRowContext(context.Background(), "SELECT model_provider FROM threads WHERE id='one'").Scan(&provider); err != nil || provider != "old" {
		t.Fatalf("provider %q, %v", provider, err)
	}
	if err = Apply(root, state, db, changes, []byte("old config"), []byte("new config"), nil, []byte("new state"), nil); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(rollout)
	if err != nil || string(b) != "new header\nbody\n" {
		t.Fatalf("rollout %q, %v", b, err)
	}
}
