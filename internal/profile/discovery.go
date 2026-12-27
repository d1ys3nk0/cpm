package profile

import (
	"bytes"
	"errors"
	"slices"
	"strconv"

	"github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"
)

// DiscoverySetting records the global setting before CPM activates a remote
// profile. A nil Value records that the setting was absent.
type DiscoverySetting struct {
	Value *bool `json:"value"`
}

func ReadDiscovery(raw []byte) (*DiscoverySetting, error) {
	var cfg map[string]any
	if err := toml.Unmarshal(raw, &cfg); err != nil {
		return nil, err
	}
	features, ok := cfg["features"].(map[string]any)
	if !ok && cfg["features"] != nil {
		return nil, errors.New("invalid features table")
	}
	value, exists := features[discoveryFeature]
	if !exists {
		return &DiscoverySetting{}, nil
	}
	enabled, ok := value.(bool)
	if !ok {
		return nil, errors.New("invalid model discovery setting")
	}
	return &DiscoverySetting{Value: &enabled}, nil
}

// Apply edits only the discovery setting, preserving other feature entries and
// comments in regular tables, dotted keys and inline tables.
func (d DiscoverySetting) Apply(raw []byte) ([]byte, error) {
	current, err := ReadDiscovery(raw)
	if err != nil {
		return nil, err
	}
	if (d.Value == nil && current.Value == nil) ||
		(d.Value != nil && current.Value != nil && *d.Value == *current.Value) {
		return raw, nil
	}
	var value string
	if d.Value != nil {
		value = strconv.FormatBool(*d.Value)
	}
	var parser unstable.Parser
	parser.Reset(raw)
	var table []string
	insertAfter := -1
	for parser.NextExpression() {
		expr := parser.Expression()
		switch expr.Kind {
		case unstable.Table, unstable.ArrayTable:
			table = expressionKey(expr)
			if slices.Equal(table, []string{"features"}) {
				offset := int(expr.Child().Raw.Offset)
				insertAfter = len(raw)
				if newline := bytes.IndexByte(raw[offset:], '\n'); newline >= 0 {
					insertAfter = offset + newline + 1
				}
			}
		case unstable.KeyValue:
			key := expressionKey(expr)
			switch {
			case len(table) == 0 && slices.Equal(key, []string{"features"}):
				return editInlineDiscovery(raw, expr.Value(), value), nil
			case slices.Equal(slices.Concat(table, key), []string{"features", discoveryFeature}):
				if d.Value == nil {
					return removeDiscoveryLine(raw, expr.Raw), nil
				}
				return replaceRange(raw, expr.Value().Raw, value), nil
			}
		}
	}
	if parser.Error() != nil || d.Value == nil || current.Value != nil {
		return nil, errors.New("could not update model discovery setting")
	}
	assignment := discoveryFeature + " = " + value + "\n"
	if insertAfter >= 0 {
		if insertAfter > 0 && raw[insertAfter-1] != '\n' {
			assignment = "\n" + assignment
		}
		return slices.Concat(raw[:insertAfter], []byte(assignment), raw[insertAfter:]), nil
	}
	return slices.Concat([]byte("features."+assignment), raw), nil
}

func expressionKey(expr *unstable.Node) []string {
	var key []string
	for part := expr.Key(); part.Next(); {
		key = append(key, string(part.Node().Data))
	}
	return key
}

func editInlineDiscovery(raw []byte, table *unstable.Node, value string) []byte {
	var prev *unstable.Node
	for pair := table.Child(); pair != nil; pair = pair.Next() {
		if slices.Equal(expressionKey(pair), []string{discoveryFeature}) {
			if value != "" {
				return replaceRange(raw, pair.Value().Raw, value)
			}
			return removeInlineDiscovery(raw, pair, prev)
		}
		prev = pair
	}
	text := discoveryFeature + " = " + value
	if table.Child() != nil {
		text += ", "
	}
	pos := int(table.Raw.Offset) + 1
	return slices.Concat(raw[:pos], []byte(text), raw[pos:])
}

func removeInlineDiscovery(raw []byte, pair, prev *unstable.Node) []byte {
	start, end := int(pair.Raw.Offset), int(pair.Raw.Offset+pair.Raw.Length)
	// Remove one adjacent comma, leaving intervening comments alone.
	if comma := inlineComma(raw, end); comma >= 0 {
		return slices.Concat(raw[:start], raw[end:comma], raw[comma+1:])
	}
	if prev != nil {
		if comma := inlineComma(raw, int(prev.Raw.Offset+prev.Raw.Length)); comma >= 0 {
			return slices.Concat(raw[:comma], raw[comma+1:start], raw[end:])
		}
	}
	return slices.Concat(raw[:start], raw[end:])
}

func inlineComma(raw []byte, pos int) int {
	for pos < len(raw) {
		switch raw[pos] {
		case ',':
			return pos
		case ' ', '\t', '\r', '\n':
			pos++
		case '#':
			newline := bytes.IndexByte(raw[pos:], '\n')
			if newline < 0 {
				return -1
			}
			pos += newline + 1
		default:
			return -1
		}
	}
	return -1
}

func replaceRange(raw []byte, span unstable.Range, value string) []byte {
	return slices.Concat(raw[:span.Offset], []byte(value), raw[span.Offset+span.Length:])
}

func removeDiscoveryLine(raw []byte, span unstable.Range) []byte {
	start := bytes.LastIndexByte(raw[:span.Offset], '\n') + 1
	end := int(span.Offset + span.Length)
	lineEnd := len(raw)
	if newline := bytes.IndexByte(raw[end:], '\n'); newline >= 0 {
		lineEnd = end + newline + 1
	}
	if len(bytes.TrimSpace(raw[end:lineEnd])) != 0 {
		return replaceRange(raw, span, "")
	}
	return slices.Concat(raw[:start], raw[lineEnd:])
}
