package transaction

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"github.com/klauspost/compress/zstd"
	"io"
	"os/exec"
	"strings"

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
	entries, err := os.ReadDir(filepath.Join(state, "backups"))
	if err != nil {
		t.Fatal(err)
	}
	foundComplete := false
	for _, dir := range entries {
		contents, e := os.ReadDir(filepath.Join(state, "backups", dir.Name()))
		if e != nil {
			t.Fatal(e)
		}
		manifest, staged := false, false
		for _, entry := range contents {
			if entry.Name() == "manifest.json" {
				manifest = true
			}
			if strings.HasSuffix(entry.Name(), ".new") {
				staged = true
			}
		}
		if manifest && !staged {
			foundComplete = true
		}
	}
	if !foundComplete {
		t.Fatal("completed backup lacks manifest or retains staged files")
	}

	b, err := os.ReadFile(rollout)
	if err != nil || string(b) != "new header\nbody\n" {
		t.Fatalf("rollout %q, %v", b, err)
	}
}

func TestInterruptedRecovery(t *testing.T) {
	if root := os.Getenv("CPM_TEST_ROOT"); root != "" {
		state := os.Getenv("CPM_TEST_STATE")
		db, closeDB, err := Open(root, true)
		if err != nil {
			t.Fatal(err)
		}
		defer closeDB()
		calls := 0
		err = Apply(root, state, db, history.Changes{Files: []history.File{{Path: filepath.Join(root, "rollout.jsonl.zst"), Before: []byte("old\n"), After: []byte("new\n")}}, Rows: []history.Row{{Table: "h.thread_turns", Keys: []any{"one", "turn"}, Before: []any{int64(10), int64(20)}, After: []any{int64(14), int64(24)}}}}, []byte("old config"), []byte("new config"), nil, []byte("state"), func() error {
			calls++
			if calls == 2 {
				os.Exit(17)
			}
			return nil
		})
		t.Fatalf("apply returned: %v", err)
	}
	root, state := t.TempDir(), t.TempDir()
	for _, name := range []string{"state_5.sqlite", "thread_history_1.sqlite"} {
		db, e := sql.Open("sqlite3", filepath.Join(root, name))
		if e != nil {
			t.Fatal(e)
		}
		q := "CREATE TABLE fixture (id TEXT)"
		if name == "thread_history_1.sqlite" {
			q = "CREATE TABLE thread_turns (thread_id TEXT, turn_id TEXT, rollout_byte_offset INTEGER, rollout_end_byte_offset INTEGER); INSERT INTO thread_turns VALUES ('one','turn',10,20)"
		}
		if _, e = db.Exec(q); e != nil {
			t.Fatal(e)
		}
		db.Close()
	}
	if err := os.WriteFile(filepath.Join(root, "config.toml"), []byte("old config"), 0600); err != nil {
		t.Fatal(err)
	}
	var compressed bytes.Buffer
	enc, err := zstd.NewWriter(&compressed)
	if err != nil {
		t.Fatal(err)
	}
	enc.Write([]byte("old\nbody preserved\n"))
	enc.Close()
	rollout := filepath.Join(root, "rollout.jsonl.zst")
	if err = os.WriteFile(rollout, compressed.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestInterruptedRecovery$")
	cmd.Env = append(os.Environ(), "CPM_TEST_ROOT="+root, "CPM_TEST_STATE="+state)
	if err = cmd.Run(); err == nil {
		t.Fatal("child did not interrupt")
	}
	// Verify the staged compressed file preserves the complete body.
	staged, err := os.ReadFile(rollout)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := zstd.NewReader(bytes.NewReader(staged))
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(reader)
	reader.Close()
	if err != nil || string(body) != "new\nbody preserved\n" {
		t.Fatalf("staged rollout %q, %v", body, err)
	}
	// Model a crash after the database commit but before the journal was removed.
	committed, e := sql.Open("sqlite3", filepath.Join(root, "thread_history_1.sqlite"))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = committed.Exec("UPDATE thread_turns SET rollout_byte_offset=14, rollout_end_byte_offset=24"); e != nil {
		t.Fatal(e)
	}
	committed.Close()
	// A later edit must prevent all restoration, including files earlier in the journal.
	config := filepath.Join(root, "config.toml")
	if err = os.WriteFile(config, []byte("subsequent edit"), 0600); err != nil {
		t.Fatal(err)
	}
	db, closeDB, err := Open(root, true)
	if err != nil {
		t.Fatal(err)
	}
	if err = Recover(root, state, db); err == nil {
		t.Fatal("recovery overwrote a subsequent edit")
	}
	closeDB()
	if _, err = os.Stat(filepath.Join(state, "state.json")); err != nil {
		t.Fatal("recovery partially restored files", err)
	}
	if err = os.WriteFile(config, []byte("new config"), 0600); err != nil {
		t.Fatal(err)
	}
	db, closeDB, err = Open(root, true)
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB()
	if err = Recover(root, state, db); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(rollout)
	if err != nil {
		t.Fatal(err)
	}
	decoder, err := zstd.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := io.ReadAll(decoder)
	decoder.Close()
	if err != nil || string(plain) != "old\nbody preserved\n" {
		t.Fatalf("restored rollout %q, %v", plain, err)
	}
	var n int64
	if err = db.QueryRowContext(context.Background(), "SELECT rollout_byte_offset FROM h.thread_turns").Scan(&n); err != nil || n != 10 {
		t.Fatalf("offset %d, %v", n, err)
	}
}

func TestInsufficientSpaceStopsBeforeChanges(t *testing.T) {
	root, state := t.TempDir(), t.TempDir()
	original := availableSpace
	availableSpace = func(string) (uint64, error) { return 1, nil }
	defer func() { availableSpace = original }()
	if err := Apply(root, state, nil, history.Changes{}, nil, nil, nil, nil, nil); err == nil {
		t.Fatal("insufficient space accepted")
	}
	if _, err := os.Stat(filepath.Join(state, pendingName)); !os.IsNotExist(err) {
		t.Fatalf("journal created: %v", err)
	}
}
func TestRejectsUnsafeDatabaseAndState(t *testing.T) {
	root, state := t.TempDir(), t.TempDir()
	target := filepath.Join(root, "target")
	if err := os.WriteFile(target, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, "state_5.sqlite")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Open(root, true); err == nil {
		t.Fatal("symlinked database accepted")
	}
	if err := os.Symlink(target, filepath.Join(state, "state.json")); err != nil {
		t.Fatal(err)
	}
	if err := Recover(root, state, nil); err == nil {
		t.Fatal("symlinked state accepted")
	}
}
