package history

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/klauspost/compress/zstd"
)

type Summary struct {
	Eligible int `json:"eligible"`
	Excluded int `json:"excluded"`
	Missing  int `json:"missing"`
	Archived int `json:"archived"`
}
type Changes struct {
	Summary
	Affected      int    `json:"affected"`
	References    int    `json:"references"`
	Substitutions int    `json:"substitutions"`
	Files         []File `json:"-"`
	Rows          []Row  `json:"-"`
}
type File struct {
	Path          string
	Before, After []byte
}
type Row struct {
	Table               string
	Keys, Before, After []any
}
type thread struct {
	path            string
	provider, model sql.NullString
}
type record struct {
	base, path string
	owner      string
	line       []byte
	obj        map[string]any
	data       map[string]any
	protected  bool
}

var filenameID = regexp.MustCompile(`([a-f0-9-]{36})(?:_([a-f0-9-]{36}))?\.jsonl$`)
var offsetPattern = regexp.MustCompile(`("end_byte_offset"\s*:\s*)[0-9]+`)

func conversations(root string, db *sql.Conn) (map[string]thread, Summary, error) {
	ctx := context.Background()
	var s Summary
	var total int
	if err := db.QueryRowContext(ctx, `select count(*) from threads where archived=0`).Scan(&total); err != nil {
		return nil, s, err
	}
	if err := db.QueryRowContext(ctx, `select count(*) from threads where archived<>0`).Scan(&s.Archived); err != nil {
		return nil, s, err
	}
	rows, err := db.QueryContext(ctx, `select id, rollout_path, model_provider, model from threads where archived=0 and source in ('vscode','cli') and attached_thread_parent_id is null and trim(preview)<>''`)
	if err != nil {
		return nil, s, err
	}
	defer rows.Close()
	out := map[string]thread{}
	for rows.Next() {
		var id string
		var p sql.NullString
		var t thread
		if err = rows.Scan(&id, &p, &t.provider, &t.model); err != nil {
			return nil, s, err
		}
		t.path = p.String
		if p.Valid && p.String != "" && (isFile(p.String) || isFile(p.String+".zst")) {
			out[id] = t
		} else {
			s.Missing++
		}
	}
	if err = rows.Err(); err != nil {
		return nil, s, err
	}
	s.Eligible = len(out)
	s.Excluded = total - s.Eligible
	return out, s, nil
}
func isFile(p string) bool { x, e := os.Stat(p); return e == nil && x.Mode().IsRegular() }
func Stats(root string, db *sql.Conn) (Summary, error) {
	_, s, e := conversations(root, db)
	return s, e
}
func safe(root, p string) error {
	info, e := os.Lstat(p)
	if e != nil {
		return e
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("unsafe history path: %s", p)
	}
	resolved, e := filepath.EvalSymlinks(p)
	if e != nil {
		return e
	}
	base, e := filepath.Abs(root)
	if e != nil {
		return e
	}
	baseInfo, e := os.Lstat(base)
	if e != nil {
		return e
	}
	if baseInfo.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("unsafe history path: %s", p)
	}
	base, e = filepath.EvalSymlinks(base)
	if e != nil {
		return e
	}
	rel, e := filepath.Rel(base, resolved)
	if e != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("unsafe history path: %s", p)
	}
	return nil
}
func readHeader(p string) ([]byte, map[string]any, error) {
	f, e := os.Open(p)
	if e != nil {
		return nil, nil, e
	}
	defer f.Close()
	var rd io.Reader = f
	if strings.HasSuffix(p, ".zst") {
		z, err := zstd.NewReader(f)
		if err != nil {
			return nil, nil, err
		}
		defer z.Close()
		rd = z
	}
	line, e := bufio.NewReader(rd).ReadBytes('\n')
	if e != nil && e != io.EOF {
		return nil, nil, e
	}
	var obj map[string]any
	d := json.NewDecoder(bytes.NewReader(line))
	d.UseNumber()
	if e = d.Decode(&obj); e != nil {
		return nil, nil, e
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return nil, nil, fmt.Errorf("invalid header in %s", p)
	}
	if obj == nil {
		return nil, nil, fmt.Errorf("invalid header in %s", p)
	}
	data := payload(obj)
	if raw, exists := data["history_base"]; exists && raw != nil {
		parent, ok := raw.(map[string]any)
		if !ok {
			return nil, nil, fmt.Errorf("invalid history base in %s", p)
		}
		if v, exists := parent["end_byte_offset"]; exists && v != nil {
			n, ok := v.(json.Number)
			if !ok {
				return nil, nil, fmt.Errorf("invalid history offset in %s", p)
			}
			i, err := n.Int64()
			if err != nil || i < 0 {
				return nil, nil, fmt.Errorf("invalid history offset in %s", p)
			}
		}
	}
	return line, obj, nil
}
func payload(obj map[string]any) map[string]any {
	if p, ok := obj["payload"].(map[string]any); ok {
		return p
	}
	return obj
}
func historyBase(data map[string]any) map[string]any {
	p, _ := data["history_base"].(map[string]any)
	return p
}
func number(v any) int64 {
	switch n := v.(type) {
	case json.Number:
		i, _ := n.Int64()
		return i
	case int64:
		return n
	}
	return 0
}
func walk(root string, visit func(string) error) error {
	_, e := os.Stat(root)
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil {
		return e
	}
	return filepath.WalkDir(root, func(p string, d os.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(p, ".jsonl") && !strings.HasSuffix(p, ".jsonl.zst") {
			return nil
		}
		return visit(p)
	})
}
func Plan(root string, db *sql.Conn, provider, model string, models map[string]bool) (Changes, error) {
	var out Changes
	threads, s, e := conversations(root, db)
	out.Summary = s
	if e != nil {
		return out, e
	}
	ctx := context.Background()
	for _, query := range []string{
		`select thread_id,turn_id,rollout_byte_offset,rollout_end_byte_offset from h.thread_turns limit 0`,
		`select thread_id,next_rollout_byte_offset,items_revision_byte_offset from h.thread_history_projection_state limit 0`,
	} {
		rows, err := db.QueryContext(ctx, query)
		if err != nil {
			return out, err
		}
		if err = rows.Close(); err != nil {
			return out, err
		}
	}
	files := map[string][]*record{}
	selected := map[string]bool{}
	paths := map[string]string{}
	for id, t := range threads {
		paths[filepath.Clean(t.path)] = id
	}
	sessions := filepath.Join(root, "sessions")
	archived := filepath.Join(root, "archived_sessions")
	e = walk(sessions, func(p string) error {
		base := strings.TrimSuffix(p, ".zst")
		id := paths[filepath.Clean(base)]
		if id == "" {
			m := filenameID.FindStringSubmatch(filepath.Base(base))
			if m != nil {
				id = m[1]
			}
		}
		if _, ok := threads[id]; !ok {
			return nil
		}
		if e := safe(sessions, p); e != nil {
			return e
		}
		line, obj, e := readHeader(p)
		if e != nil {
			return e
		}
		data, ok := obj["payload"].(map[string]any)
		if obj["type"] != "session_meta" || !ok || data["id"] != id {
			return fmt.Errorf("unexpected session identity in %s", p)
		}
		segment := id
		if match := filenameID.FindStringSubmatch(filepath.Base(base)); match != nil && match[1] == id && match[2] != "" {
			segment = match[2]
		}
		files[segment] = append(files[segment], &record{base: base, path: p, owner: id, line: line, obj: obj, data: data})
		selected[p] = true
		return nil
	})
	if e != nil {
		return out, e
	}
	active := map[string]bool{}
	rs, e := db.QueryContext(ctx, `select id from threads where archived=0`)
	if e != nil {
		return out, e
	}
	for rs.Next() {
		var id string
		if e = rs.Scan(&id); e != nil {
			rs.Close()
			return out, e
		}
		active[id] = true
	}
	e = rs.Err()
	rs.Close()
	if e != nil {
		return out, e
	}
	for _, dir := range []string{sessions, archived} {
		e = walk(dir, func(p string) error {
			if selected[p] {
				return nil
			}
			if e := safe(dir, p); e != nil {
				return e
			}
			line, obj, e := readHeader(p)
			if e != nil {
				return e
			}
			data := payload(obj)
			parent := historyBase(data)
			ref, _ := parent["thread_id"].(string)
			if ref == "" || number(parent["end_byte_offset"]) == 0 {
				return nil
			}
			id, ok := data["id"].(string)
			if !ok {
				return fmt.Errorf("missing history identity in %s", p)
			}
			segment := id
			if match := filenameID.FindStringSubmatch(filepath.Base(strings.TrimSuffix(p, ".zst"))); match != nil && match[1] == id && match[2] != "" {
				segment = match[2]
			}
			files[segment] = append(files[segment], &record{base: p, path: p, owner: id, line: line, obj: obj, data: data, protected: dir != sessions || !active[id] || obj["type"] != "session_meta"})
			return nil
		})
		if e != nil {
			return out, e
		}
	}
	deltas := map[string]int64{}
	pending := map[string]bool{}
	affected := map[string]bool{}
	var delta func(string) (int64, error)
	delta = func(id string) (int64, error) {
		group, ok := files[id]
		if !ok {
			return 0, nil
		}
		if n, ok := deltas[id]; ok {
			return n, nil
		}
		if pending[id] {
			return 0, fmt.Errorf("cyclic history reference")
		}
		pending[id] = true
		var rootDelta int64
		sort.SliceStable(group, func(i, j int) bool {
			a := historyBase(group[i].data)
			b := historyBase(group[j].data)
			ai := a["thread_id"] == id
			bi := b["thread_id"] == id
			if ai != bi {
				return !ai
			}
			return group[i].base < group[j].base
		})
		for _, r := range group {
			parent := historyBase(r.data)
			ref, _ := parent["thread_id"].(string)
			shift := rootDelta
			if ref != id {
				var err error
				shift, err = delta(ref)
				if err != nil {
					return 0, err
				}
			}
			changed := false
			if shift != 0 && number(parent["end_byte_offset"]) != 0 {
				if r.protected {
					return 0, fmt.Errorf("protected history would be invalidated in %s", r.path)
				}
				oldOffset := number(parent["end_byte_offset"])
				if (shift > 0 && oldOffset > int64(^uint64(0)>>1)-shift) || (shift < 0 && oldOffset < -shift) {
					return 0, fmt.Errorf("invalid history offset in %s", r.path)
				}
				parent["end_byte_offset"] = json.Number(fmt.Sprint(oldOffset + shift))
				out.References++
				changed = true
			}
			_, eligible := threads[r.owner]
			if eligible && selected[r.path] && r.data["model_provider"] != provider {
				r.data["model_provider"] = provider
				changed = true
			}
			if !changed {
				continue
			}
			var updated []byte
			if eligible && selected[r.path] {
				var buf bytes.Buffer
				encoder := json.NewEncoder(&buf)
				encoder.SetEscapeHTML(false)
				if err := encoder.Encode(r.obj); err != nil {
					return 0, err
				}
				updated = bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
				if n := len(r.line) - 1 - len(updated); n > 0 {
					updated = append(updated, bytes.Repeat([]byte(" "), n)...)
				}
				updated = append(updated, '\n')
				affected[r.owner] = true
			} else {
				loc := offsetPattern.FindSubmatchIndex(r.line)
				if loc == nil {
					return 0, fmt.Errorf("missing history offset in %s", r.path)
				}
				updated = append([]byte(nil), r.line[:loc[0]]...)
				updated = append(updated, r.line[loc[2]:loc[3]]...)
				updated = append(updated, []byte(fmt.Sprint(number(parent["end_byte_offset"])))...)
				updated = append(updated, r.line[loc[1]:]...)
			}
			var verify map[string]any
			dec := json.NewDecoder(bytes.NewReader(updated))
			dec.UseNumber()
			if err := dec.Decode(&verify); err != nil {
				return 0, err
			}
			a, _ := json.Marshal(verify)
			b, _ := json.Marshal(r.obj)
			if !bytes.Equal(a, b) {
				return 0, fmt.Errorf("header serialization mismatch: %s", r.path)
			}
			if ref != id {
				rootDelta = int64(len(updated) - len(r.line))
			}
			out.Files = append(out.Files, File{r.path, r.line, updated})
		}
		delete(pending, id)
		deltas[id] = rootDelta
		return rootDelta, nil
	}
	ids := make([]string, 0, len(threads))
	for id := range threads {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		t := threads[id]
		if _, e = delta(id); e != nil {
			return out, e
		}
		found := false
		for _, r := range files[id] {
			if filepath.Clean(r.base) == filepath.Clean(t.path) {
				found = true
			}
		}
		if !found {
			return out, fmt.Errorf("unindexed rollout for %s", id)
		}
		var oldProvider, oldModel any
		if t.provider.Valid {
			oldProvider = t.provider.String
		}
		if t.model.Valid {
			oldModel = t.model.String
		}
		target := oldModel
		if t.model.Valid && t.model.String != "" && !models[t.model.String] && t.model.String != "codex-auto-review" {
			target = model
			out.Substitutions++
		}
		if oldProvider != provider || oldModel != target {
			out.Rows = append(out.Rows, Row{"threads", []any{id}, []any{oldProvider, oldModel}, []any{provider, target}})
			affected[id] = true
		}
	}
	ids = ids[:0]
	for id := range files {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if _, e = delta(id); e != nil {
			return out, e
		}
	}
	out.Affected = len(affected)
	for _, spec := range []struct {
		table, keys, cols string
		n                 int
	}{
		{"h.thread_turns", "thread_id,turn_id", "rollout_byte_offset,rollout_end_byte_offset", 2},
		{"h.thread_history_projection_state", "thread_id", "next_rollout_byte_offset,items_revision_byte_offset", 1},
	} {
		rs, err := db.QueryContext(ctx, "select "+spec.keys+","+spec.cols+" from "+spec.table)
		if err != nil {
			return out, err
		}
		for rs.Next() {
			values := make([]any, spec.n+2)
			dest := make([]any, len(values))
			for i := range values {
				dest[i] = &values[i]
			}
			if err = rs.Scan(dest...); err != nil {
				rs.Close()
				return out, err
			}
			id, ok := values[0].(string)
			if !ok {
				rs.Close()
				return out, fmt.Errorf("invalid thread id in %s", spec.table)
			}
			shift := deltas[id]
			before := append([]any(nil), values[spec.n:]...)
			after := append([]any(nil), before...)
			changed := false
			for i, v := range after {
				if v == nil {
					continue
				}
				n, ok := v.(int64)
				if !ok || n < 0 || (shift > 0 && n > int64(^uint64(0)>>1)-shift) || (shift < 0 && n != 0 && n < -shift) {
					rs.Close()
					return out, fmt.Errorf("invalid projection offset in %s", spec.table)
				}
				if n != 0 && shift != 0 {
					after[i] = n + shift
					changed = true
				}
			}
			if changed {
				out.Rows = append(out.Rows, Row{spec.table, append([]any(nil), values[:spec.n]...), before, after})
			}
		}
		err = rs.Err()
		rs.Close()
		if err != nil {
			return out, err
		}
	}
	return out, nil
}
