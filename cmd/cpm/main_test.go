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

func switchFixture(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	root := filepath.Join(home, "isolated")
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", root)
	if err := os.MkdirAll(filepath.Join(root, "sessions"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "config.toml"), []byte(original), 0600); err != nil {
		t.Fatal(err)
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
	return root
}

const original = "# preserved\r\nmodel = 'special'\r\n'model_provider'  =  \"openai\" # keep\r\n[model_providers.sws]\r\nenv_key='UNSET'\r\n[features]\r\napi_key_model_discovery=true\r\n[profiles.test]\r\nmodel_provider='other'"

func invoke(t *testing.T, args string) string {
	t.Helper()
	var out bytes.Buffer
	if err := run(strings.Fields(args), &out, func() (bool, error) { return false, nil }); err != nil {
		t.Fatalf("%s: %v", args, err)
	}
	return out.String()
}

func expectFile(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || string(got) != want {
		t.Fatalf("%s: %q, %v", path, got, err)
	}
}

func TestProviderOnly(t *testing.T) {
	root := switchFixture(t)
	path := filepath.Join(root, "config.toml")
	const id = "12345678-1234-1234-1234-123456789abc"
	rollout := filepath.Join(root, "sessions", "rollout-"+id+".jsonl")
	const header = `{"type":"session_meta","payload":{"id":"` + id + `","model_provider":"openai","model":"special"}}`
	if err := os.WriteFile(rollout, []byte(header+"\nbody\n"), 0600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", filepath.Join(root, "state_5.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`INSERT INTO threads VALUES(?,?,'openai','special',0,'vscode',NULL,'hi');
 CREATE TRIGGER protect_model BEFORE UPDATE OF model ON threads BEGIN SELECT RAISE(FAIL,'model touched'); END;`, id, rollout); err != nil {
		t.Fatal(err)
	}
	invoke(t, "switch sws --dry")
	expectFile(t, path, original)
	expectFile(t, rollout, header+"\nbody\n")
	if _, err = os.Stat(filepath.Join(root, ".cpm")); !os.IsNotExist(err) {
		t.Fatal("preview created state")
	}
	for _, target := range []string{"sws", "sws", "openai"} {
		invoke(t, "switch "+target)
		expectFile(t, path, strings.Replace(original, "openai", target, 1))
		var provider, model string
		if err = db.QueryRow("SELECT model_provider,model FROM threads").Scan(&provider, &model); err != nil || provider != target || model != "special" {
			t.Fatal(provider, model, err)
		}
		b, err := os.ReadFile(rollout)
		if err != nil || !strings.HasSuffix(string(b), "\nbody\n") || !strings.Contains(string(b), `"model_provider":"`+target+`"`) || !strings.Contains(string(b), `"model":"special"`) {
			t.Fatal(string(b), err)
		}
		if target == "sws" {
			if _, err = db.Exec("UPDATE threads SET model_provider='old'"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err = os.Stat(filepath.Join(root, ".cpm", "state.json")); !os.IsNotExist(err) {
		t.Fatal("created profile state")
	}
}

func TestUnknownProviderLeavesHomeUntouched(t *testing.T) {
	root := switchFixture(t)
	var out bytes.Buffer
	for _, args := range []string{"switch unknown", "profiles", "toggle", "status", "info sws"} {
		if err := run(strings.Fields(args), &out, func() (bool, error) { return false, nil }); err == nil {
			t.Fatalf("accepted %s", args)
		}
	}
	expectFile(t, filepath.Join(root, "config.toml"), original)
	if _, err := os.Stat(filepath.Join(root, ".cpm")); !os.IsNotExist(err) {
		t.Fatal("created state")
	}
}

func TestInsertProvider(t *testing.T) {
	root := switchFixture(t)
	path := filepath.Join(root, "config.toml")
	const rest = "# model_provider = 'comment'\n[model_providers.sws]\nname = 'SWS'\n"
	if err := os.WriteFile(path, []byte(rest), 0600); err != nil {
		t.Fatal(err)
	}
	invoke(t, "switch sws")
	expectFile(t, path, "model_provider = \"sws\"\n"+rest)
}
