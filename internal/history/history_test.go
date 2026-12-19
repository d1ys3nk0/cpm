package history

import (
	"context"
	"database/sql"
	_ "github.com/mattn/go-sqlite3"
	"os"
	"path/filepath"
	"testing"
)

func TestPlanEligibleConversation(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "sessions", "rollout-12345678-1234-1234-1234-123456789abc.jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	original := []byte(`{"type":"session_meta","payload":{"id":"12345678-1234-1234-1234-123456789abc","model_provider":"old"}}` + "\n")
	if err := os.WriteFile(p, original, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, q := range []string{`create table threads(id, rollout_path, model_provider, model, archived, source, attached_thread_parent_id, preview)`, `attach ':memory:' as h`, `create table h.thread_turns(thread_id,turn_id,rollout_byte_offset,rollout_end_byte_offset)`, `create table h.thread_history_projection_state(thread_id,next_rollout_byte_offset,items_revision_byte_offset)`} {
		if _, err = c.ExecContext(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = c.ExecContext(context.Background(), `insert into threads values(?,?,?, ?,0,'cli',NULL,'hello')`, "12345678-1234-1234-1234-123456789abc", p, "old", "unknown"); err != nil {
		t.Fatal(err)
	}
	got, err := Plan(root, c, "new", "target", map[string]bool{"target": true})
	if err != nil {
		t.Fatal(err)
	}
	if got.Eligible != 1 || got.Affected != 1 || got.Substitutions != 1 || len(got.Files) != 1 || len(got.Rows) != 1 {
		t.Fatalf("unexpected plan: %+v", got)
	}
	if string(got.Rows[0].After[0].(string)) != "new" || got.Rows[0].After[1] != "target" {
		t.Fatalf("unexpected row: %+v", got.Rows[0])
	}
}

func TestProtectedReferenceBlocksGrowingHeader(t *testing.T) {
	root := t.TempDir()
	id := "12345678-1234-1234-1234-123456789abc"
	p := filepath.Join(root, "sessions", "rollout-"+id+".jsonl")
	archive := filepath.Join(root, "archived_sessions", "child.jsonl")
	for _, name := range []string{p, archive} {
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(p, []byte(`{"type":"session_meta","payload":{"id":"`+id+`","model_provider":"x"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(archive, []byte(`{"type":"session_meta","payload":{"id":"archived","history_base":{"thread_id":"`+id+`","end_byte_offset":100}}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, q := range []string{`create table threads(id, rollout_path, model_provider, model, archived, source, attached_thread_parent_id, preview)`, `attach ':memory:' as h`, `create table h.thread_turns(thread_id,turn_id,rollout_byte_offset,rollout_end_byte_offset)`, `create table h.thread_history_projection_state(thread_id,next_rollout_byte_offset,items_revision_byte_offset)`} {
		if _, err = c.ExecContext(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = c.ExecContext(context.Background(), `insert into threads values(?,?,?, ?,0,'cli',NULL,'hello')`, id, p, "x", "model"); err != nil {
		t.Fatal(err)
	}
	if _, err = Plan(root, c, "a-much-longer-provider", "model", map[string]bool{"model": true}); err == nil {
		t.Fatal("expected protected history error")
	}
}
