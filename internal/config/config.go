package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"
)

func Switch(raw []byte, target string) (string, []byte, error) {
	var cfg map[string]any
	if err := toml.Unmarshal(raw, &cfg); err != nil {
		return "", nil, err
	}
	providers, _ := cfg["model_providers"].(map[string]any)
	if _, ok := providers[target].(map[string]any); target != "openai" && (!ok || strings.TrimSpace(target) == "") {
		return "", nil, fmt.Errorf("unknown provider %q", target)
	}
	if strings.ContainsFunc(target, func(r rune) bool { return r < 32 || r == 127 }) {
		return "", nil, errors.New("invalid provider identifier")
	}
	literal, err := json.Marshal(target)
	if err != nil {
		return "", nil, err
	}
	if _, exists := cfg["model_provider"]; !exists {
		newline := "\n"
		if bytes.Contains(raw, []byte("\r\n")) {
			newline = "\r\n"
		}
		return "openai", append([]byte("model_provider = "+string(literal)+newline), raw...), nil
	}
	current, ok := cfg["model_provider"].(string)
	if !ok {
		return "", nil, errors.New("model_provider must be a string")
	}
	if current == target {
		return current, raw, nil
	}
	var parser unstable.Parser
	parser.Reset(raw)
	for parser.NextExpression() {
		expr := parser.Expression()
		if expr.Kind == unstable.Table || expr.Kind == unstable.ArrayTable {
			break
		}
		if expr.Kind != unstable.KeyValue {
			continue
		}
		key := expr.Key()
		if !key.Next() || string(key.Node().Data) != "model_provider" || key.Next() {
			continue
		}
		span := expr.Value().Raw
		if raw[span.Offset] == '\'' && !strings.Contains(target, "'") {
			literal = []byte("'" + target + "'")
		}
		edited := bytes.Join([][]byte{raw[:span.Offset], literal, raw[span.Offset+span.Length:]}, nil)
		return current, edited, nil
	}
	return "", nil, errors.New("cannot locate top-level model_provider")
}
