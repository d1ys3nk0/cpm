// Package profile reads Codex profiles and renders their managed settings.
package profile

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

type Profile struct {
	Name, Provider, Model, Catalog, Auth string
	Available                            bool
	Models                               map[string]bool
	root                                 string
	providers                            map[string]any
	remote                               *remoteCatalog
}

const discoveryFeature = "api_key_model_discovery"

var validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)
var validProvider = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
var assignment = regexp.MustCompile(`^(\s*)(model_provider|model_catalog_json|model)(\s*=\s*)("(?:[^"\\]|\\.)*"|'[^']*')(.*)$`)
var section = regexp.MustCompile(`^\s*\[([^\]]+)\]\s*(?:#.*)?$`)
var featureAssignment = regexp.MustCompile(`^(\s*api_key_model_discovery\s*=\s*)(true|false)(\s*(?:#.*)?)$`)

func Names(root string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(root, "profiles"))
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() && validName.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

func Load(root, name string) (Profile, error) {
	p := Profile{Name: name, root: root}
	if !validName.MatchString(name) {
		return p, fmt.Errorf("invalid profile name")
	}
	dir := filepath.Join(root, "profiles", name)
	info, err := os.Lstat(dir)
	if err != nil {
		return p, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return p, fmt.Errorf("invalid profile directory")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil {
		return p, err
	}
	var cfg map[string]any
	if err = toml.Unmarshal(raw, &cfg); err != nil {
		return p, fmt.Errorf("invalid profile configuration: %w", err)
	}
	for k := range cfg {
		if k != "model_provider" && k != "model_catalog_json" && k != "model" && k != "model_providers" && k != "features" {
			return p, fmt.Errorf("invalid profile setting")
		}
	}
	p.Provider, _ = cfg["model_provider"].(string)
	p.Model, _ = cfg["model"].(string)
	catalog, catalogString := cfg["model_catalog_json"].(string)
	_, hasCatalog := cfg["model_catalog_json"]
	if !validProvider.MatchString(p.Provider) || p.Model == "" || (hasCatalog && (!catalogString || catalog == "")) {
		return p, fmt.Errorf("invalid profile settings")
	}
	if features, exists := cfg["features"]; exists {
		settings, ok := features.(map[string]any)
		if !ok || len(settings) != 1 || settings[discoveryFeature] != true || hasCatalog {
			return p, fmt.Errorf("invalid profile feature settings")
		}
	}
	if hasCatalog {
		p.Catalog, p.Models, err = loadLocalCatalog(dir, catalog, p.Model)
		if err != nil {
			return p, err
		}
	}
	if p.Provider == "openai" {
		if !hasCatalog {
			return p, fmt.Errorf("built-in provider requires a local catalog")
		}
		if _, ok := cfg["model_providers"]; ok {
			return p, fmt.Errorf("built-in provider cannot be overridden")
		}
		p.Auth = "signed-in account"
		data, err := os.ReadFile(filepath.Join(root, "auth.json"))
		if err == nil {
			var auth struct {
				Tokens struct {
					AccessToken string `json:"access_token"`
				} `json:"tokens"`
			}
			if json.Unmarshal(data, &auth) == nil {
				p.Available = auth.Tokens.AccessToken != ""
			}
		}
		return p, nil
	}
	p.providers, _ = cfg["model_providers"].(map[string]any)
	if len(p.providers) != 1 {
		return p, fmt.Errorf("expected one provider definition")
	}
	provider, ok := p.providers[p.Provider].(map[string]any)
	if !ok {
		return p, fmt.Errorf("invalid provider definition")
	}
	for _, k := range []string{"name", "base_url", "env_key"} {
		s, ok := provider[k].(string)
		if !ok || s == "" {
			return p, fmt.Errorf("incomplete provider configuration")
		}
	}
	if provider["wire_api"] != "responses" {
		return p, fmt.Errorf("invalid provider wire API")
	}
	if !hasCatalog {
		catalogURL, exists := provider["model_catalog_url"]
		if !exists {
			return p, fmt.Errorf("missing model catalog")
		}
		p.remote, err = parseRemoteCatalog(provider, catalogURL)
		if err != nil {
			return p, err
		}
	}
	key := provider["env_key"].(string)
	p.Auth = "environment or ~/.codex/.env (" + key + ")"
	if strings.TrimSpace(os.Getenv(key)) != "" {
		p.Auth = "environment (" + key + ")"
		p.Available = true
	} else if dotenvValue(filepath.Join(root, ".env"), key) != "" {
		p.Auth = "~/.codex/.env (" + key + ")"
		p.Available = true
	}
	return p, nil
}

func dotenvValue(path, key string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	pattern := regexp.MustCompile(`^\s*(?:export\s+)?` + regexp.QuoteMeta(key) + `\s*=\s*(?:"([^"]*)"|'([^']*)'|([^'"\s#]\S*))\s*(?:#.*)?$`)
	for _, line := range strings.Split(strings.TrimPrefix(string(data), "\ufeff"), "\n") {
		if m := pattern.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			for _, v := range m[1:] {
				if strings.TrimSpace(v) != "" {
					return v
				}
			}
			return ""
		}
	}
	return ""
}

func Detect(root string, raw []byte) (string, error) {
	var cfg map[string]any
	if err := toml.Unmarshal(raw, &cfg); err != nil {
		return "", err
	}
	names, err := Names(root)
	if err != nil {
		return "", err
	}
	var matches []string
	for _, name := range names {
		p, e := Load(root, name)
		if e != nil {
			continue
		}
		catalog, _ := cfg["model_catalog_json"].(string)
		trial := filepath.Join(root, "profiles", name, "models-v1.json")
		if cfg["model_provider"] != p.Provider || cfg["model"] != p.Model {
			continue
		}
		if p.IsRemote() {
			features, _ := cfg["features"].(map[string]any)
			if _, hasCatalog := cfg["model_catalog_json"]; hasCatalog || features[discoveryFeature] != true {
				continue
			}
		} else if catalog != p.Catalog && catalog != trial {
			continue
		}
		current, _ := cfg["model_providers"].(map[string]any)
		match := true
		for k, v := range p.providers {
			if !reflect.DeepEqual(current[k], v) {
				match = false
			}
		}
		if match {
			matches = append(matches, name)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	return "", nil
}

func (p Profile) Render(raw []byte) ([]byte, error) {
	var old map[string]any
	if err := toml.Unmarshal(raw, &old); err != nil {
		return nil, err
	}
	names, err := Names(p.root)
	if err != nil {
		return nil, err
	}
	managed := map[string]bool{}
	for _, name := range names {
		q, e := Load(p.root, name)
		if e == nil {
			for k := range q.providers {
				managed[k] = true
			}
		}
	}
	for k := range p.providers {
		managed[k] = true
	}
	activeProvider, _ := old["model_provider"].(string)
	oldProviders, _ := old["model_providers"].(map[string]any)
	activeDefinition, _ := oldProviders[activeProvider].(map[string]any)
	oldFeatures, _ := old["features"].(map[string]any)
	_, oldRemote := activeDefinition["model_catalog_url"]
	_, oldLocal := old["model_catalog_json"]
	clearDiscovery := !p.IsRemote() && managed[activeProvider] && oldRemote && !oldLocal && oldFeatures[discoveryFeature] == true
	trial := false
	if catalog, ok := old["model_catalog_json"].(string); ok {
		for _, name := range names {
			if catalog == filepath.Join(p.root, "profiles", name, "models-v1.json") {
				if features, ok := old["features"].(map[string]any); ok && features["multi_agent_v2"] == false {
					trial = true
				}
			}
		}
	}
	values := map[string]string{"model_provider": p.Provider, "model_catalog_json": p.Catalog, "model": p.Model}
	if p.IsRemote() {
		delete(values, "model_catalog_json")
	}
	seen := map[string]bool{}
	current := ""
	skip := false
	featureTable := false
	var out strings.Builder
	for _, line := range strings.SplitAfter(string(raw), "\n") {
		trimmed := strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if m := section.FindStringSubmatch(trimmed); m != nil {
			current = m[1]
			skip = false
			for k := range managed {
				if current == "model_providers."+k || strings.HasPrefix(current, "model_providers."+k+".") {
					skip = true
				}
			}
			if current == "features" {
				featureTable = true
				if p.IsRemote() && oldFeatures[discoveryFeature] == nil {
					out.WriteString(line)
					if !strings.HasSuffix(line, "\n") {
						out.WriteByte('\n')
					}
					out.WriteString(discoveryFeature + " = true\n")
					continue
				}
			}
		}
		if skip {
			continue
		}
		if current == "" {
			if m := assignment.FindStringSubmatch(trimmed); m != nil {
				value, exists := values[m[2]]
				if !exists {
					continue
				}
				b, _ := json.Marshal(value)
				ending := ""
				if strings.HasSuffix(line, "\n") {
					ending = "\n"
				}
				out.WriteString(m[1] + m[2] + m[3] + string(b) + m[5] + ending)
				seen[m[2]] = true
				continue
			}
		}
		if current == "features" {
			if m := featureAssignment.FindStringSubmatch(trimmed); m != nil {
				if clearDiscovery {
					continue
				}
				if p.IsRemote() {
					out.WriteString(m[1] + "true" + m[3] + strings.TrimPrefix(line, trimmed))
					continue
				}
			}
		}
		if trial && current == "features" && regexp.MustCompile(`^\s*multi_agent_v2\s*=`).MatchString(trimmed) {
			continue
		}
		out.WriteString(line)
	}
	var prefix strings.Builder
	for _, k := range []string{"model_provider", "model_catalog_json", "model"} {
		if value, exists := values[k]; exists && !seen[k] {
			b, _ := json.Marshal(value)
			fmt.Fprintf(&prefix, "%s = %s\n", k, b)
		}
	}
	result := prefix.String() + out.String()
	if p.IsRemote() && !featureTable && oldFeatures == nil {
		result = strings.TrimRight(result, "\r\n") + "\n\n[features]\n" + discoveryFeature + " = true\n"
	}
	if len(p.providers) > 0 {
		b, e := toml.Marshal(map[string]any{"model_providers": p.providers})
		if e != nil {
			return nil, e
		}
		fragment := strings.TrimPrefix(string(b), "[model_providers]\n")
		result = strings.TrimRight(result, "\r\n") + "\n\n" + strings.TrimLeft(fragment, "\r\n")
	}
	var actual map[string]any
	if err := toml.Unmarshal([]byte(result), &actual); err != nil {
		return nil, fmt.Errorf("rendered configuration invalid: %w", err)
	}
	for k, v := range values {
		old[k] = v
	}
	if p.IsRemote() {
		delete(old, "model_catalog_json")
		if oldFeatures == nil {
			oldFeatures = map[string]any{}
			old["features"] = oldFeatures
		}
		oldFeatures[discoveryFeature] = true
	} else if clearDiscovery {
		delete(oldFeatures, discoveryFeature)
	}
	providers, _ := old["model_providers"].(map[string]any)
	if providers == nil {
		providers = map[string]any{}
	}
	for k := range managed {
		delete(providers, k)
	}
	for k, v := range p.providers {
		providers[k] = v
	}
	if len(providers) == 0 {
		if _, exists := actual["model_providers"]; exists {
			old["model_providers"] = providers
		} else {
			delete(old, "model_providers")
		}
	} else {
		old["model_providers"] = providers
	}
	if trial {
		delete(old["features"].(map[string]any), "multi_agent_v2")
	}
	if !reflect.DeepEqual(old, actual) {
		return nil, fmt.Errorf("refusing to alter unrelated TOML settings")
	}
	return []byte(result), nil
}
