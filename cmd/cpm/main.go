package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/d1ys3nk0/cpm/internal/history"
	"github.com/d1ys3nk0/cpm/internal/profile"
	"github.com/d1ys3nk0/cpm/internal/transaction"
)

var version, commit = "dev", "unknown"

const usage = `Usage: cpm COMMAND [--json]
  status                Show current and previous profiles and history counts
  profiles              List profiles and local credential availability
  info NAME             Inspect a profile without displaying credentials
  switch NAME [--dry]   Select a profile and reconcile visible conversations
  toggle [--dry]        Return to the previous profile
  version               Show build information

--dry and --dry-run preview changes while Codex is running.
Close Codex Desktop and CLI sessions before applying a switch.`

func main() {
	if err := run(os.Args[1:], os.Stdout, running); err != nil {
		fmt.Fprintln(os.Stderr, "cpm:", err)
		os.Exit(1)
	}
}

func running() (bool, error) {
	data, err := exec.Command("/bin/ps", "-ax", "-o", "comm=").Output()
	if err != nil {
		return false, fmt.Errorf("cannot inspect Codex processes: %w", err)
	}
	for line := range strings.Lines(string(data)) {
		switch strings.ToLower(filepath.Base(strings.TrimSpace(line))) {
		case "codex", "codex-cli", "codex desktop":
			return true, nil
		}
	}
	return false, nil
}

type state struct {
	Active    string                    `json:"active"`
	Previous  string                    `json:"previous"`
	Discovery *profile.DiscoverySetting `json:"previous_discovery,omitempty"`
}

type output struct {
	io.Writer
	json bool
}

func (o output) show(data any, format string, args ...any) error {
	if o.json {
		return json.NewEncoder(o.Writer).Encode(data)
	}
	_, err := fmt.Fprintf(o.Writer, format+"\n", args...)
	return err
}

func run(args []string, out io.Writer, busy func() (bool, error)) error {
	o := output{Writer: out}
	dry := false
	var words []string
	for _, a := range args {
		switch a {
		case "--dry", "--dry-run":
			dry = true
		case "--json":
			o.json = true
		case "--help", "-h":
			_, err := fmt.Fprintln(out, usage)
			return err
		default:
			words = append(words, a)
		}
	}
	if len(words) == 0 {
		return fmt.Errorf("invalid arguments\n%s", usage)
	}
	command := words[0]
	if dry && command != "switch" && command != "toggle" {
		return fmt.Errorf("invalid arguments\n%s", usage)
	}
	var name string
	switch command {
	case "info", "switch":
		if len(words) != 2 {
			return fmt.Errorf("invalid arguments\n%s", usage)
		}
		name = words[1]
	case "status", "profiles", "toggle", "version":
		if len(words) != 1 {
			return fmt.Errorf("invalid arguments\n%s", usage)
		}
	default:
		return fmt.Errorf("invalid arguments\n%s", usage)
	}
	if command == "version" {
		return o.show(map[string]string{"version": version, "commit": commit}, "cpm %s (%s)", version, commit)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	root := os.Getenv("CODEX_HOME")
	standard := filepath.Join(home, ".codex")
	dir := filepath.Join(home, ".local", "state", "codex-profile")
	if root == "" {
		root = standard
	}
	if !filepath.IsAbs(root) {
		return errors.New("CODEX_HOME must be absolute")
	}
	root = filepath.Clean(root)
	if root != standard {
		dir = filepath.Join(root, ".cpm")
	}
	if command == "profiles" || command == "info" {
		return inspect(o, root, name)
	}
	write := !dry && command != "status"
	if write {
		if err := requireIdle(busy); err != nil {
			return err
		}
		unlock, err := transaction.Lock(dir)
		if err != nil {
			return err
		}
		defer unlock()
	}
	db, closeDB, err := transaction.Open(root, write)
	if err != nil {
		return err
	}
	defer closeDB()
	if write {
		if err := transaction.Recover(root, dir, db); err != nil {
			return err
		}
	}
	raw, err := os.ReadFile(filepath.Join(root, "config.toml"))
	if err != nil {
		return err
	}
	active, err := profile.Detect(root, raw)
	if err != nil {
		return err
	}
	prior, err := os.ReadFile(filepath.Join(dir, "state.json"))
	var saved state
	if err == nil {
		if json.Unmarshal(prior, &saved) != nil {
			return errors.New("invalid profile state.json")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if command == "status" {
		stats, err := history.Stats(root, db)
		if err != nil {
			return err
		}
		return o.show(struct {
			state
			history.Summary
		}{state{Active: active, Previous: saved.Previous}, stats},
			"Active       %s\nPrevious     %s\nEligible     %d\nExcluded     %d (including %d missing)\nArchived     %d", label(active), label(saved.Previous), stats.Eligible, stats.Excluded, stats.Missing, stats.Archived)
	}
	if command == "toggle" {
		if active == "" || saved.Active != active {
			return errors.New("configuration drift, use cpm switch NAME")
		}
		if saved.Previous == "" {
			return errors.New("no previous profile, use cpm switch NAME")
		}
		name = saved.Previous
	}
	p, err := profile.Load(root, name)
	if err != nil {
		return err
	}
	rendered, err := p.Render(raw)
	if err != nil {
		return err
	}
	discovery := saved.Discovery
	if active == "" || active != saved.Active {
		discovery = nil
	}
	if p.IsRemote() && discovery == nil {
		discovery, err = profile.ReadDiscovery(raw)
	} else if !p.IsRemote() && discovery != nil {
		rendered, err = discovery.Apply(rendered)
		discovery = nil
	}
	if err != nil {
		return err
	}
	models, err := p.ResolveModels()
	if err != nil {
		return err
	}
	changes, err := history.Plan(root, db, p.Provider, p.Model, models)
	if err != nil {
		return err
	}
	if write {
		if !p.Available {
			return errors.New("missing credentials for selected profile")
		}
		next := state{Active: name, Previous: active, Discovery: discovery}
		if name == active {
			next.Previous = saved.Previous
		}
		if len(changes.Files) > 0 || len(changes.Rows) > 0 || !bytes.Equal(raw, rendered) || saved != next {
			if err := requireIdle(busy); err != nil {
				return err
			}
			encoded, err := json.Marshal(next)
			if err != nil {
				return err
			}
			if err := transaction.Apply(root, dir, db, changes, raw, rendered, prior, append(encoded, '\n'), func() error { return requireIdle(busy) }); err != nil {
				return err
			}
		}
	}
	action := "Switched"
	if dry {
		action = "Preview"
	}
	result := struct {
		From      string `json:"from"`
		To        string `json:"to"`
		Dry       bool   `json:"dry_run"`
		Available bool   `json:"credentials_available"`
		Rollouts  int    `json:"rollouts"`
		history.Changes
	}{active, name, dry, p.Available, len(changes.Files), changes}
	if err := o.show(result, "%s  %s -> %s\nProvider     %s\nModel        %s\nCredentials  %t\nEligible     %d\nExcluded     %d (including %d missing)\nAffected     %d\nRollouts     %d\nReferences   %d\nSubstitutions %d",
		action, label(active), name, p.Provider, p.Model, p.Available, changes.Eligible, changes.Excluded, changes.Missing, changes.Affected, len(changes.Files), changes.References, changes.Substitutions); err != nil {
		return err
	}
	if !p.Available {
		return errors.New("missing credentials for selected profile")
	}
	return nil
}

func label(name string) string {
	if name == "" {
		return "-"
	}
	return name
}
func requireIdle(busy func() (bool, error)) error {
	running, err := busy()
	if err != nil {
		return err
	}
	if running {
		return errors.New("close Codex Desktop and CLI sessions before switching")
	}
	return nil
}

func inspect(o output, root, name string) error {
	if name != "" {
		p, err := profile.Load(root, name)
		if err != nil {
			return err
		}
		if p.IsRemote() {
			return o.show(map[string]any{"name": p.Name, "provider": p.Provider, "model": p.Model, "catalog": "remote", "models": nil, "authentication": p.Auth, "credentials_available": p.Available},
				"Profile      %s\nProvider     %s\nModel        %s\nCatalog      remote (checked on switch)\nAuth         %s\nCredentials  %t", p.Name, p.Provider, p.Model, p.Auth, p.Available)
		}
		return o.show(map[string]any{"name": p.Name, "provider": p.Provider, "model": p.Model, "catalog": p.Catalog, "models": len(p.Models), "authentication": p.Auth, "credentials_available": p.Available},
			"Profile      %s\nProvider     %s\nModel        %s\nCatalog      %s (%d models)\nAuth         %s\nCredentials  %t", p.Name, p.Provider, p.Model, p.Catalog, len(p.Models), p.Auth, p.Available)
	}
	names, err := profile.Names(root)
	if err != nil {
		return err
	}
	type entry struct {
		Name      string `json:"name"`
		Readiness string `json:"readiness"`
	}
	entries := make([]entry, 0, len(names))
	var buf strings.Builder
	for _, n := range names {
		p, err := profile.Load(root, n)
		status := "ready"
		if err != nil {
			status = "invalid"
		} else if !p.Available {
			status = "missing credentials"
		}
		entries = append(entries, entry{n, status})
		fmt.Fprintf(&buf, "%-18s %s\n", n, status)
	}
	return o.show(entries, "%s", strings.TrimSuffix(buf.String(), "\n"))
}
