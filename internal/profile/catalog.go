package profile

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// LiteLLM selects the Codex response format when client_version is present.
// Use the discovery protocol verified with Codex 0.179.0 without launching Codex.
const catalogClientVersion = "0.179.0"
const catalogSizeLimit = 8 << 20

type remoteCatalog struct {
	url    url.URL
	envKey string
}

func loadLocalCatalog(dir, catalog, model string) (string, map[string]bool, error) {
	resolved, err := filepath.EvalSymlinks(filepath.Join(dir, catalog))
	if err != nil {
		return "", nil, err
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", nil, err
	}
	absDir, err = filepath.EvalSymlinks(absDir)
	if err != nil {
		return "", nil, err
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return "", nil, err
	}
	if filepath.Dir(resolved) != absDir {
		return "", nil, errors.New("catalog must be inside profile directory")
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		return "", nil, err
	}
	models, err := parseModels(data, model)
	return resolved, models, err
}

func parseModels(data []byte, model string) (map[string]bool, error) {
	var catalog struct {
		Models []struct {
			Slug string `json:"slug"`
		} `json:"models"`
	}
	if err := json.Unmarshal(data, &catalog); err != nil || len(catalog.Models) == 0 {
		return nil, errors.New("invalid model catalog")
	}
	models := make(map[string]bool, len(catalog.Models))
	for _, entry := range catalog.Models {
		if strings.TrimSpace(entry.Slug) == "" || models[entry.Slug] {
			return nil, errors.New("invalid model catalog")
		}
		models[entry.Slug] = true
	}
	if !models[model] {
		return nil, errors.New("default model absent from catalog")
	}
	return models, nil
}

func parseRemoteCatalog(provider map[string]any, catalogURL any) (*remoteCatalog, error) {
	raw, _ := catalogURL.(string)
	endpoint, err := providerURL(raw)
	if err != nil {
		return nil, errors.New("invalid remote model catalog URL")
	}
	base, err := providerURL(provider["base_url"].(string))
	if err != nil || endpoint.Scheme != base.Scheme || !strings.EqualFold(endpoint.Hostname(), base.Hostname()) ||
		effectivePort(endpoint) != effectivePort(base) {
		return nil, errors.New("remote model catalog URL must share the provider base URL origin")
	}
	for _, field := range []string{"auth", "experimental_bearer_token", "http_headers", "env_http_headers"} {
		if _, exists := provider[field]; exists {
			return nil, fmt.Errorf("remote model catalogs do not support provider setting %s", field)
		}
	}
	if provider["requires_openai_auth"] == true {
		return nil, errors.New("remote model catalogs require provider env_key authentication")
	}
	params, err := url.ParseQuery(endpoint.RawQuery)
	if err != nil {
		return nil, errors.New("invalid remote model catalog query")
	}
	if configured, exists := provider["query_params"]; exists {
		values, ok := configured.(map[string]any)
		if !ok {
			return nil, errors.New("invalid provider query parameters")
		}
		for key, value := range values {
			s, ok := value.(string)
			if !ok {
				return nil, errors.New("invalid provider query parameters")
			}
			params.Add(key, s)
		}
	}
	if params.Has("client_version") {
		return nil, errors.New("client_version is reserved for catalog discovery")
	}
	params.Set("client_version", catalogClientVersion)
	endpoint.RawQuery = params.Encode()
	return &remoteCatalog{url: *endpoint, envKey: provider["env_key"].(string)}, nil
}

func providerURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return nil, errors.New("invalid provider URL")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback()) {
		return nil, errors.New("provider URL requires HTTPS or a loopback IP address")
	}
	return u, nil
}

func effectivePort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}

func (p Profile) IsRemote() bool {
	return p.remote != nil
}

// ResolveModels fetches the remote catalog only when the profile is a switch target.
func (p Profile) ResolveModels() (map[string]bool, error) {
	if !p.IsRemote() {
		return p.Models, nil
	}
	key := os.Getenv(p.remote.envKey)
	if strings.TrimSpace(key) == "" {
		key = dotenvValue(filepath.Join(p.root, ".env"), p.remote.envKey)
	}
	if strings.TrimSpace(key) == "" {
		return nil, errors.New("missing credentials for selected profile")
	}
	req, err := http.NewRequest(http.MethodGet, p.remote.url.String(), nil)
	if err != nil {
		return nil, errors.New("invalid remote model catalog request")
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Accept", "application/json")
	client := &http.Client{
		Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	res, err := client.Do(req)
	if err != nil {
		// Transport errors can contain the endpoint URL or provider credentials.
		return nil, errors.New("could not reach remote model catalog")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("remote model catalog returned HTTP %d", res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, catalogSizeLimit+1))
	if err != nil {
		return nil, errors.New("could not read remote model catalog")
	}
	if len(data) > catalogSizeLimit {
		return nil, errors.New("remote model catalog exceeds size limit")
	}
	models, err := parseModels(data, p.Model)
	if err != nil {
		return nil, fmt.Errorf("remote model catalog: %w", err)
	}
	return models, nil
}
