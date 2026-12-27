package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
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
	return root
}

func TestSwitchAndToggle(t *testing.T) {
	root := switchFixture(t)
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

func TestSwitchWithRemoteCatalog(t *testing.T) {
	for _, tt := range []struct {
		name        string
		config      string
		localConfig string
	}{
		{"table without a prior flag", "[features]\nother = true\n", "[features]\nother = true"},
		{"inline with a prior false flag", "features = { other = true, api_key_model_discovery = false } # retain\n", "features = { other = true, api_key_model_discovery = false } # retain"},
		{"dotted with a prior true flag", "features.other = true\nfeatures.api_key_model_discovery = true\n", "features.other = true\nfeatures.api_key_model_discovery = true"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			testSwitchWithRemoteCatalog(t, tt.config, tt.localConfig)
		})
	}
}

func testSwitchWithRemoteCatalog(t *testing.T, originalFeatures, expectedLocalFeatures string) {
	t.Helper()
	root := switchFixture(t)
	var catalog atomic.Value
	catalog.Store(`{"models":[{"slug":"test"},{"slug":"remote-alias"}]}`)
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" || r.URL.Query().Get("client_version") == "" ||
			r.Header.Get("Authorization") != "Bearer fixture-key" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		body := catalog.Load().(string)
		switch body {
		case "":
			w.WriteHeader(http.StatusServiceUnavailable)
			body = "fixture-key"
		case "redirect":
			http.Redirect(w, r, "/unexpected", http.StatusFound)
			return
		}
		_, _ = fmt.Fprint(w, body)
	}))
	defer server.Close()
	write := func(name, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CPM_REMOTE_TEST_KEY", "")
	write(filepath.Join(root, ".env"), "CPM_REMOTE_TEST_KEY='fixture-key'\n")
	write(filepath.Join(root, "profiles", "remote", "config.toml"), fmt.Sprintf(`model_provider = "remote"
model = "test"

[model_providers.remote]
name = "Gateway"
base_url = "%s/v1"
wire_api = "responses"
env_key = "CPM_REMOTE_TEST_KEY"
model_catalog_url = "%s/v1/models"
`, server.URL, server.URL))
	write(filepath.Join(root, "config.toml"), "# keep\n"+originalFeatures)
	const id = "12345678-1234-1234-1234-123456789abc"
	rollout := filepath.Join(root, "sessions", "rollout-"+id+".jsonl")
	write(rollout, `{"type":"session_meta","payload":{"id":"`+id+`","model_provider":"old"}}`+"\n")
	db, err := sql.Open("sqlite3", filepath.Join(root, "state_5.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("INSERT INTO threads VALUES(?, ?, 'old', 'remote-alias', 0, 'cli', NULL, 'hello')", id, rollout); err != nil {
		t.Fatal(err)
	}
	call := func(args string) (string, error) {
		var out bytes.Buffer
		err := run(strings.Fields(args), &out, func() (bool, error) { return false, nil })
		return out.String(), err
	}
	ok := func(args string) string {
		t.Helper()
		out, err := call(args)
		if err != nil {
			t.Fatalf("%s: %v", args, err)
		}
		return out
	}
	read := func(path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	configPath := filepath.Join(root, "config.toml")
	statePath := filepath.Join(root, ".cpm", "state.json")
	ok("profiles")
	ok("info remote")
	ok("status")
	if hits.Load() != 0 {
		t.Fatal("profile inspection fetched a catalog")
	}
	originalConfig, originalRollout := read(configPath), read(rollout)
	if out := ok("switch remote --dry --json"); !strings.Contains(out, `"substitutions":0`) {
		t.Fatal(out)
	}
	if read(configPath) != originalConfig || read(rollout) != originalRollout {
		t.Fatal("dry run wrote configuration or history")
	}
	ok("switch remote")
	var model string
	if err := db.QueryRow("SELECT model FROM threads WHERE id = ?", id).Scan(&model); err != nil || model != "remote-alias" {
		t.Fatalf("switch did not keep the published alias: %q, %v", model, err)
	}
	config, history, state := read(configPath), read(rollout), read(statePath)
	if strings.Contains(config, "model_catalog_json") || !strings.Contains(config, "api_key_model_discovery = true") ||
		!strings.Contains(config, "model_catalog_url") || !strings.Contains(config, "other = true") {
		t.Fatalf("incorrect remote configuration:\n%s", config)
	}
	for _, invalid := range []string{"", "redirect", `{"data":[{"id":"test"}]}`} {
		catalog.Store(invalid)
		if _, err := call("switch remote"); err == nil || strings.Contains(err.Error(), "fixture-key") {
			t.Fatalf("expected a safe remote lookup error, got %v", err)
		}
		if read(configPath) != config || read(rollout) != history || read(statePath) != state {
			t.Fatal("failed switch changed configuration, history, or switch state")
		}
	}
	if out := ok("status --json"); !strings.Contains(out, `"active":"remote"`) || hits.Load() != 5 {
		t.Fatalf("offline status failed: %s, requests: %d", out, hits.Load())
	}
	catalog.Store(`{"models":[{"slug":"test"}]}`)
	if out := ok("switch remote --dry --json"); !strings.Contains(out, `"substitutions":1`) {
		t.Fatalf("preview did not use the refreshed catalog: %s", out)
	}
	catalog.Store("")
	ok("switch personal")
	if local := read(configPath); strings.Contains(local, "model_catalog_url") ||
		!strings.Contains(local, expectedLocalFeatures) ||
		(strings.Contains(local, "api_key_model_discovery") != strings.Contains(expectedLocalFeatures, "api_key_model_discovery")) ||
		!strings.Contains(local, "model_catalog_json") || hits.Load() != 6 {
		t.Fatal("switching to a local profile required the remote catalog or failed to restore the prior discovery setting")
	}
	catalog.Store(`{"models":[{"slug":"other"}]}`)
	if _, err := call("toggle --dry"); err == nil {
		t.Fatal("accepted a catalog without the configured default")
	}
	catalog.Store(`{"models":[{"slug":"test"}]}`)
	ok("toggle")
	if hits.Load() != 8 {
		t.Fatalf("remote toggle did not fetch a fresh catalog: %d", hits.Load())
	}
	if strings.Contains(read(configPath), "model_catalog_json") {
		t.Fatal("remote toggle retained the previous local catalog")
	}
}
