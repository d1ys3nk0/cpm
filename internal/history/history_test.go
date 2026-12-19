package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/klauspost/compress/zstd"
	_ "github.com/mattn/go-sqlite3"
	"os"
	"path/filepath"
	"strings"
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

func TestPlanRejectsMissingProjectionSchemaWithoutChanges(t *testing.T) {
	db, _ := sql.Open("sqlite3", ":memory:")
	defer db.Close()
	c, _ := db.Conn(context.Background())
	defer c.Close()
	for _, q := range []string{`create table threads(id, rollout_path, model_provider, model, archived, source, attached_thread_parent_id, preview)`, `attach ':memory:' as h`} {
		if _, err := c.ExecContext(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Plan(t.TempDir(), c, "p", "m", nil); err == nil {
		t.Fatal("expected schema error")
	}
}

func TestPlanRejectsMalformedHeaderAndOffset(t *testing.T) {
	for _, header := range []string{`{"type":"session_meta","payload":{"id":"id"}} trailing`, `{"type":"session_meta","payload":{"id":"id","history_base":{"thread_id":"parent","end_byte_offset":"bad"}}}`} {
		t.Run(header, func(t *testing.T) {
			root := t.TempDir()
			p := filepath.Join(root, "sessions", "a.jsonl")
			if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(header+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			db, _ := sql.Open("sqlite3", ":memory:")
			defer db.Close()
			c, _ := db.Conn(context.Background())
			defer c.Close()
			for _, q := range []string{`create table threads(id, rollout_path, model_provider, model, archived, source, attached_thread_parent_id, preview)`, `attach ':memory:' as h`, `create table h.thread_turns(thread_id,turn_id,rollout_byte_offset,rollout_end_byte_offset)`, `create table h.thread_history_projection_state(thread_id,next_rollout_byte_offset,items_revision_byte_offset)`} {
				if _, err := c.ExecContext(context.Background(), q); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := c.ExecContext(context.Background(), `insert into threads values('id',?,'p','m',0,'cli',NULL,'hi')`, p); err != nil {
				t.Fatal(err)
			}
			if _, err := Plan(root, c, "p", "m", nil); err == nil {
				t.Fatal("expected invalid header error")
			}
		})
	}
}

func TestPlanCompressedTransitiveLegacyAndEligibility(t *testing.T) {
	root := t.TempDir()
	id := "12345678-1234-1234-1234-123456789abc"
	child := "child"
	grand := "grand"
	path := filepath.Join(root, "sessions", "rollout-"+id+".jsonl")
	childPath := filepath.Join(root, "sessions", "child.jsonl")
	grandPath := filepath.Join(root, "sessions", "grand.jsonl")
	archivePath := filepath.Join(root, "archived_sessions", "same.jsonl")
	for _, p := range []string{path, archivePath} {
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
	}
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	compressed := enc.EncodeAll([]byte(`{"type":"session_meta","payload":{"id":"`+id+`","model_provider":"x"}}`+"\nbody\n"), nil)
	enc.Close()
	if err = os.WriteFile(path+".zst", compressed, 0600); err != nil {
		t.Fatal(err)
	}
	childHeader := `{ "type": "session_meta", "id": "child", "history_base": { "thread_id": "` + id + `", "end_byte_offset": 9 }, "extra": "preserve spaces" }` + "\n"
	grandHeader := `{"type":"session_meta","id":"grand","history_base":{"thread_id":"child","end_byte_offset":9}}` + "\n"
	archiveHeader := `{"type":"session_meta","payload":{"id":"` + id + `","history_base":{"thread_id":"unrelated","end_byte_offset":9}}}` + "\n"
	for p, content := range map[string]string{childPath: childHeader, grandPath: grandHeader, archivePath: archiveHeader} {
		if err = os.WriteFile(p, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	db, _ := sql.Open("sqlite3", ":memory:")
	defer db.Close()
	c, _ := db.Conn(context.Background())
	defer c.Close()
	for _, q := range []string{`create table threads(id, rollout_path, model_provider, model, archived, source, attached_thread_parent_id, preview)`, `attach ':memory:' as h`, `create table h.thread_turns(thread_id,turn_id,rollout_byte_offset,rollout_end_byte_offset)`, `create table h.thread_history_projection_state(thread_id,next_rollout_byte_offset,items_revision_byte_offset)`} {
		if _, err = c.ExecContext(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]any{{id, path, "x", "old", 0, "cli", nil, "hi"}, {child, childPath, "x", "m", 0, "cli", nil, ""}, {grand, grandPath, "x", "m", 0, "cli", nil, ""}, {"missing", filepath.Join(root, "missing"), "x", "m", 0, "cli", nil, "hi"}, {"archived", archivePath, "x", "m", 1, "cli", nil, "hi"}} {
		if _, err = c.ExecContext(context.Background(), `insert into threads values(?,?,?,?,?,?,?,?)`, args...); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = c.ExecContext(context.Background(), `insert into h.thread_turns values(?,?,?,?)`, child, "turn", int64(100), int64(0)); err != nil {
		t.Fatal(err)
	}
	if _, err = c.ExecContext(context.Background(), `insert into h.thread_history_projection_state values(?,?,?)`, id, int64(100), nil); err != nil {
		t.Fatal(err)
	}
	got, err := Plan(root, c, "provider-that-is-much-longer", "new", map[string]bool{"new": true})
	if err != nil {
		t.Fatal(err)
	}
	if got.Eligible != 1 || got.Excluded != 3 || got.Missing != 1 || got.Archived != 1 || got.References != 2 || got.Substitutions != 1 {
		t.Fatalf("unexpected summary %+v", got)
	}
	if len(got.Files) != 3 {
		t.Fatalf("files %+v", got.Files)
	}
	foundChild, foundGrand, foundProjection, foundTurn := false, false, false, false
	var rootShift int
	for _, f := range got.Files {
		if f.Path == path+".zst" {
			rootShift = len(f.After) - len(f.Before)
		}
	}
	for _, f := range got.Files {
		if f.Path == archivePath {
			t.Fatal("archive must remain unchanged")
		}
		if f.Path == childPath {
			foundChild = true
			expected := strings.Replace(childHeader, `"end_byte_offset": 9`, fmt.Sprintf(`"end_byte_offset": %d`, 9+rootShift), 1)
			if string(f.After) != expected {
				t.Fatalf("legacy bytes changed: %s", f.After)
			}
		}
		if f.Path == grandPath {
			foundGrand = true
		}
	}
	for _, r := range got.Rows {
		if r.Table == "h.thread_turns" {
			foundTurn = true
			if r.After[0] != int64(101) || r.After[1] != int64(0) {
				t.Fatalf("turn %+v", r)
			}
		}
		if r.Table == "h.thread_history_projection_state" {
			foundProjection = true
			if r.After[0].(int64) <= 100 || r.After[1] != nil {
				t.Fatalf("projection %+v", r)
			}
		}
	}
	if !foundChild || !foundGrand || !foundProjection || !foundTurn {
		t.Fatalf("missing files or projections: %+v", got)
	}
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"eligible":1`) || strings.Contains(string(b), `"Files"`) {
		t.Fatalf("unexpected JSON %s", b)
	}
}

func TestPlanUsesSegmentOffsets(t *testing.T) {
	root := t.TempDir()
	id := "11111111-1111-1111-1111-111111111111"
	a := "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
	b := "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"
	cID := "cccccccc-cccc-cccc-cccc-cccccccccccc"
	dir := filepath.Join(root, "sessions")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-"+id+".jsonl")
	headers := map[string]string{path: `{"type":"session_meta","payload":{"id":"` + id + `","model_provider":"x"}}   ` + "\n"}
	for _, x := range []struct {
		id, parent string
		padding    string
	}{{a, id, "   "}, {b, a, ""}, {cID, b, ""}} {
		headers[filepath.Join(dir, "rollout-"+id+"_"+x.id+".jsonl")] = `{"type":"session_meta","payload":{"id":"` + id + `","model_provider":"x","history_base":{"thread_id":"` + x.parent + `","end_byte_offset":100}}}` + x.padding + "\n"
	}
	for p, h := range headers {
		if err := os.WriteFile(p, []byte(h), 0600); err != nil {
			t.Fatal(err)
		}
	}
	db, _ := sql.Open("sqlite3", ":memory:")
	defer db.Close()
	conn, _ := db.Conn(context.Background())
	defer conn.Close()
	for _, q := range []string{`create table threads(id, rollout_path, model_provider, model, archived, source, attached_thread_parent_id, preview)`, `attach ':memory:' as h`, `create table h.thread_turns(thread_id,turn_id,rollout_byte_offset,rollout_end_byte_offset)`, `create table h.thread_history_projection_state(thread_id,next_rollout_byte_offset,items_revision_byte_offset)`} {
		if _, err := conn.ExecContext(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := conn.ExecContext(context.Background(), `insert into threads values(?,?,?, ?,0,'cli',NULL,'hi')`, id, filepath.Join(dir, "rollout-"+id+"_"+cID+".jsonl"), "x", "m"); err != nil {
		t.Fatal(err)
	}
	for _, segment := range []string{id, a, b, cID} {
		if _, err := conn.ExecContext(context.Background(), `insert into h.thread_history_projection_state values(?,100,0)`, segment); err != nil {
			t.Fatal(err)
		}
	}
	got, err := Plan(root, conn, "xxxx", "m", map[string]bool{"m": true})
	if err != nil {
		t.Fatal(err)
	}
	if got.References != 1 || got.Affected != 1 {
		t.Fatalf("references %d, affected %d", got.References, got.Affected)
	}
	for _, f := range got.Files {
		segmentC := filepath.Join(dir, "rollout-"+id+"_"+cID+".jsonl")
		if f.Path == segmentC && !strings.Contains(string(f.After), `"end_byte_offset":103`) {
			t.Fatalf("continuation reference: %s", f.After)
		}
	}
	shifted := map[string]int64{}
	for _, r := range got.Rows {
		if r.Table == "h.thread_history_projection_state" {
			shifted[r.Keys[0].(string)] = r.After[0].(int64)
		}
	}
	if len(shifted) != 2 || shifted[b] != 103 || shifted[cID] != 103 {
		t.Fatalf("projection shifts: %+v", shifted)
	}
}
