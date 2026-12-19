package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVersionWithoutCodex(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var out bytes.Buffer
	if err := run([]string{"version", "--json"}, &out, running); err != nil {
		t.Fatal(err)
	}
	var result struct{ Version string }
	if json.Unmarshal(out.Bytes(), &result) != nil || result.Version != version {
		t.Fatal(out.String())
	}
}

func TestSwitchRequiresClosedCodex(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CODEX_HOME", "")
	var out bytes.Buffer
	err := run([]string{"switch", "office"}, &out, func() (bool, error) { return true, nil })
	if err == nil || !strings.Contains(err.Error(), "close Codex") {
		t.Fatal(err)
	}
}

func TestSwitchAndToggle(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, "isolated")
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", root)
	for _, name := range []string{"work", "personal"} {
		dir := filepath.Join(root, "profiles", name)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		for f, s := range map[string]string{"config.toml": "model_provider='openai'\nmodel_catalog_json='models.json'\nmodel='test'\n", "models.json": `{"models":[{"slug":"test"}]}`} {
			if err := os.WriteFile(filepath.Join(dir, f), []byte(s), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	for f, s := range map[string]string{"config.toml": "# preserved\n", "auth.json": `{"tokens":{"access_token":"synthetic"}}`} {
		if err := os.WriteFile(filepath.Join(root, f), []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for name, schema := range map[string]string{
		"state_5.sqlite":          "CREATE TABLE threads(id,rollout_path,model_provider,model,archived,source,attached_thread_parent_id,preview)",
		"thread_history_1.sqlite": "CREATE TABLE thread_turns(thread_id,turn_id,rollout_byte_offset,rollout_end_byte_offset); CREATE TABLE thread_history_projection_state(thread_id,next_rollout_byte_offset,items_revision_byte_offset)",
	} {
		db, err := sql.Open("sqlite3", filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(schema); err != nil {
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range []string{"switch personal --dry-run", "switch work", "switch personal", "switch personal", "toggle", "status"} {
		var out bytes.Buffer
		err := run(strings.Fields(args+" --json"), &out, func() (bool, error) { return false, nil })
		if err != nil {
			t.Fatalf("%s: %v", args, err)
		}
		if !json.Valid(out.Bytes()) || strings.Contains(out.String(), "synthetic") {
			t.Fatal("invalid diagnostic")
		}
		if args == "switch personal --dry-run" {
			if _, err := os.Stat(filepath.Join(root, ".cpm")); !os.IsNotExist(err) {
				t.Fatal("preview created state")
			}
		}
		if args == "status" {
			var got state
			if json.Unmarshal(out.Bytes(), &got) != nil || got.Active != "work" || got.Previous != "personal" {
				t.Fatal(out.String())
			}
		}
	}
}
