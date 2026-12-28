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
	"unicode"

	"github.com/d1ys3nk0/cpm/internal/config"
	"github.com/d1ys3nk0/cpm/internal/history"
	"github.com/d1ys3nk0/cpm/internal/transaction"
)

var version, commit = "dev", "unknown"

const usage = `Usage: cpm COMMAND [--json]
  catalog MODEL [MODEL ...]  Enable tool search for selected catalog models
  switch PROVIDER [--dry]   Switch provider and reconcile active conversations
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
	return runWithInput(args, os.Stdin, out, busy)
}

func runWithInput(args []string, in io.Reader, out io.Writer, busy func() (bool, error)) error {
	if len(args) > 0 && args[0] == "catalog" {
		return catalog(in, out, args[1:])
	}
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
	if len(words) == 1 && words[0] == "version" && !dry {
		return o.show(map[string]string{"version": version, "commit": commit}, "cpm %s (%s)", version, commit)
	}
	if len(words) != 2 || words[0] != "switch" {
		return fmt.Errorf("invalid arguments\n%s", usage)
	}
	name := words[1]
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
	write := !dry
	if write {
		if err := requireIdle(busy); err != nil {
			return err
		}
	}
	path := filepath.Join(root, "config.toml")
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	active, rendered, err := config.Switch(raw, name)
	if err != nil {
		return err
	}
	if write {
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
		restored, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !bytes.Equal(raw, restored) {
			raw = restored
			active, rendered, err = config.Switch(raw, name)
			if err != nil {
				return err
			}
		}
	}
	changes, err := history.Plan(root, db, name)
	if err != nil {
		return err
	}
	if write && (len(changes.Files) > 0 || len(changes.Rows) > 0 || !bytes.Equal(raw, rendered)) {
		if err := requireIdle(busy); err != nil {
			return err
		}
		if err := transaction.Apply(root, dir, db, changes, raw, rendered, func() error { return requireIdle(busy) }); err != nil {
			return err
		}
	}
	action := "Switched"
	if dry {
		action = "Preview"
	}
	result := struct {
		From     string `json:"from"`
		To       string `json:"to"`
		Dry      bool   `json:"dry_run"`
		Rollouts int    `json:"rollouts"`
		history.Changes
	}{active, name, dry, len(changes.Files), changes}
	return o.show(result, "%s  %s -> %s\nEligible     %d\nExcluded     %d (including %d missing)\nAffected     %d\nRollouts     %d\nReferences   %d",
		action, active, name, changes.Eligible, changes.Excluded, changes.Missing, changes.Affected, len(changes.Files), changes.References)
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

func catalog(in io.Reader, out io.Writer, selected []string) error {
	if len(selected) == 0 {
		return errors.New("catalog requires at least one model slug")
	}
	targets := make(map[string]bool, len(selected))
	for _, slug := range selected {
		if !validSlug(slug) || targets[slug] {
			return errors.New("catalog model slugs must be nonempty and unique")
		}
		targets[slug] = true
	}
	decoder := json.NewDecoder(in)
	var document map[string]json.RawMessage
	if err := decoder.Decode(&document); err != nil {
		return fmt.Errorf("invalid catalog: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return errors.New("invalid catalog: expected one JSON object")
	}
	var models []map[string]json.RawMessage
	if err := json.Unmarshal(document["models"], &models); err != nil || len(models) == 0 {
		return errors.New("invalid catalog: models must be a nonempty array")
	}
	seen := make(map[string]bool, len(models))
	matched := 0
	for _, model := range models {
		var slug string
		if err := json.Unmarshal(model["slug"], &slug); err != nil || !validSlug(slug) || seen[slug] {
			return errors.New("invalid catalog: model slugs must be nonempty and unique")
		}
		seen[slug] = true
		if targets[slug] {
			model["supports_search_tool"] = json.RawMessage("true")
			matched++
		}
	}
	if matched == 0 {
		return errors.New("catalog: no model slugs matched")
	}
	encoded, err := json.Marshal(models)
	if err != nil {
		return err
	}
	document["models"] = encoded
	return json.NewEncoder(out).Encode(document)
}

func validSlug(slug string) bool {
	return slug != "" && !strings.ContainsFunc(slug, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
}
