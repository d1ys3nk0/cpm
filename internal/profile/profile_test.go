package profile_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/d1ys3nk0/cpm/internal/profile"
)

func TestLoadAndRender(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "profiles", "sample")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"config.toml": "model_provider = \"custom\"\nmodel_catalog_json = \"models.json\"\nmodel = \"alpha\"\n[model_providers.custom]\nname = \"Custom\"\nbase_url = \"https://example.test\"\nenv_key = \"CPM_TEST_KEY\"\nwire_api = \"responses\"\n",
		"models.json": `{"models":[{"slug":"alpha"}]}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("export CPM_TEST_KEY='synthetic' # comment\n"), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := profile.Load(root, "sample")
	if err != nil {
		t.Fatal(err)
	}
	if !p.Available || !p.Models["alpha"] {
		t.Fatalf("unexpected profile: %+v", p)
	}
	raw := []byte("# keep\nmodel = \"old\" # model comment\n[other]\nvalue = 1\n")
	out, err := p.Render(raw)
	if err != nil {
		t.Fatal(err)
	}
	got, err := profile.Detect(root, out)
	if err != nil || got != "sample" {
		t.Fatalf("detect %q: %v\n%s", got, err, out)
	}
}

func TestRenderPreservesSettingsAndClearsTrialFlag(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"one", "two"} {
		dir := filepath.Join(root, "profiles", name)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("model_provider = 'openai'\nmodel = 'alpha'\nmodel_catalog_json = 'models.json'\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "models.json"), []byte(`{"models":[{"slug":"alpha"}]}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	p, err := profile.Load(root, "one")
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte("# retain\n[features]\nother = true # retain\n[model_providers.unmanaged]\nname = 'keep'\n")
	out, err := p.Render(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "# retain") || !strings.Contains(string(out), "name = 'keep'") {
		t.Fatalf("lost settings: %s", out)
	}
	got, err := profile.Detect(root, out)
	if err != nil || got != "one" {
		t.Fatalf("got %q, %v", got, err)
	}
	trial := []byte("model_provider = 'openai'\nmodel = 'alpha'\nmodel_catalog_json = '" + filepath.Join(root, "profiles", "one", "models-v1.json") + "'\n[features]\nmulti_agent_v2 = false\n")
	out, err = p.Render(trial)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "multi_agent_v2") {
		t.Fatalf("trial flag retained: %s", out)
	}
}

func TestRenderRoundTrip(t *testing.T) {
	root := t.TempDir()
	for name, cfg := range map[string]string{
		"personal": "model_provider = 'openai'\nmodel = 'alpha'\nmodel_catalog_json = 'models.json'\n",
		"custom":   "model_provider = 'custom'\nmodel = 'alpha'\nmodel_catalog_json = 'models.json'\n[model_providers.custom]\nname = 'Custom'\nbase_url = 'https://example.test'\nenv_key = 'CPM_ROUNDTRIP_KEY'\nwire_api = 'responses'\n",
	} {
		dir := filepath.Join(root, "profiles", name)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(cfg), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "models.json"), []byte(`{"models":[{"slug":"alpha"}]}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	personal, err := profile.Load(root, "personal")
	if err != nil {
		t.Fatal(err)
	}
	custom, err := profile.Load(root, "custom")
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte("# retain\n[model_providers]\n# parent comment\n[model_providers.unmanaged]\nname = 'retain'\n[features]\nother = true\n")
	for _, p := range []profile.Profile{personal, custom, custom, personal, personal} {
		raw, err = p.Render(raw)
		if err != nil {
			t.Fatalf("render %s: %v", p.Name, err)
		}
		if !strings.Contains(string(raw), "# parent comment") || !strings.Contains(string(raw), "name = 'retain'") {
			t.Fatalf("lost unrelated content: %s", raw)
		}
		again, e := p.Render(raw)
		if e != nil || string(again) != string(raw) {
			t.Fatalf("render %s not idempotent: %v\n%s\n%s", p.Name, e, raw, again)
		}
	}
	// An empty parent left by older versions must also be accepted.
	raw = []byte("[model_providers]\n# keep this comment\n[model_providers.custom]\nname = 'Custom'\nbase_url = 'https://example.test'\nenv_key = 'CPM_ROUNDTRIP_KEY'\nwire_api = 'responses'\n")
	raw, err = personal.Render(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "# keep this comment") {
		t.Fatal("lost parent comment")
	}
}

func TestCredentialPriorityAndInvalidCatalog(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "profiles", "custom")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	cfg := "model_provider = 'custom'\nmodel = 'alpha'\nmodel_catalog_json = 'models.json'\n[model_providers.custom]\nname = 'Custom'\nbase_url = 'https://example.test'\nenv_key = 'CPM_PRIORITY_TEST_KEY'\nwire_api = 'responses'\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	catalog := filepath.Join(dir, "models.json")
	if err := os.WriteFile(catalog, []byte(`{"models":[{"slug":"alpha"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("CPM_PRIORITY_TEST_KEY='fixture'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CPM_PRIORITY_TEST_KEY", "fixture")
	p, err := profile.Load(root, "custom")
	if err != nil || !p.Available || p.Auth != "environment (CPM_PRIORITY_TEST_KEY)" {
		t.Fatalf("environment priority: %+v %v", p, err)
	}
	t.Setenv("CPM_PRIORITY_TEST_KEY", " ")
	p, err = profile.Load(root, "custom")
	if err != nil || !p.Available || p.Auth != "~/.codex/.env (CPM_PRIORITY_TEST_KEY)" {
		t.Fatalf("dotenv fallback: %+v %v", p, err)
	}
	for _, data := range []string{`{"models":[{"slug":"alpha"},{"slug":"alpha"}]}`, `{"models":[{"slug":"other"}]}`, `{"models":[{"slug":""}]}`} {
		if err := os.WriteFile(catalog, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := profile.Load(root, "custom"); err == nil {
			t.Fatalf("accepted invalid catalog %s", data)
		}
	}
}
