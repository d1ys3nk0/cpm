// Package transaction applies profile changes with a recoverable file journal.
package transaction

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"

	"github.com/d1ys3nk0/cpm/internal/history"
	"github.com/klauspost/compress/zstd"
	_ "github.com/mattn/go-sqlite3"
)

var ctx = context.Background()

const pendingName = "cpm-pending.json"

type fileEntry struct {
	Path, Before, After string
	Absent              bool
	Mode                uint32
	Index               int
}
type journal struct {
	Dir   string
	Files []fileEntry
	Rows  []history.Row
}

func Lock(stateDir string) (func(), error) {
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(stateDir, "switch.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("another switch is running: %w", err)
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }, nil
}

func Open(root string, write bool) (*sql.Conn, func(), error) {
	for _, name := range []string{"state_5.sqlite", "thread_history_1.sqlite"} {
		info, err := os.Lstat(filepath.Join(root, name))
		if err != nil {
			return nil, nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, nil, fmt.Errorf("unsafe database: %s", name)
		}
	}
	mode := "ro"
	if write {
		mode = "rw"
	}
	uri := func(p string) string {
		return (&url.URL{Scheme: "file", Path: p}).String() + "?mode=" + mode + "&_busy_timeout=3000"
	}
	db, err := sql.Open("sqlite3", uri(filepath.Join(root, "state_5.sqlite")))
	if err != nil {
		return nil, nil, err
	}
	c, err := db.Conn(ctx)
	if err != nil {
		db.Close()
		return nil, nil, err
	}
	closeFn := func() { _ = c.Close(); _ = db.Close() }
	if _, err = c.ExecContext(ctx, "ATTACH DATABASE ? AS h", uri(filepath.Join(root, "thread_history_1.sqlite"))); err != nil {
		closeFn()
		return nil, nil, err
	}
	if write {
		if _, err = c.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
			closeFn()
			return nil, nil, err
		}
	}
	return c, closeFn, nil
}

var tables = map[string]struct{ keys, cols []string }{
	"threads":                           {[]string{"id"}, []string{"model_provider", "model"}},
	"h.thread_turns":                    {[]string{"thread_id", "turn_id"}, []string{"rollout_byte_offset", "rollout_end_byte_offset"}},
	"h.thread_history_projection_state": {[]string{"thread_id"}, []string{"next_rollout_byte_offset", "items_revision_byte_offset"}},
}

func valuesEqual(a, b []any) bool { return reflect.DeepEqual(a, b) }
func normalizeRows(rs []history.Row) error {
	for i := range rs {
		for _, values := range [][]any{rs[i].Keys, rs[i].Before, rs[i].After} {
			for k, v := range values {
				if n, ok := v.(json.Number); ok {
					if strings.ContainsAny(string(n), ".eE") {
						f, err := strconv.ParseFloat(string(n), 64)
						if err != nil {
							return err
						}
						values[k] = f
					} else {
						n, err := n.Int64()
						if err != nil {
							return err
						}
						values[k] = n
					}
				}
			}
		}
	}
	return nil
}

func rows(db *sql.Conn, rs []history.Row, reverse bool) error {
	for _, r := range rs {
		spec, ok := tables[r.Table]
		if !ok || len(r.Keys) != len(spec.keys) || len(r.Before) != len(spec.cols) || len(r.After) != len(spec.cols) {
			return fmt.Errorf("invalid database change for %s", r.Table)
		}
		old, newv := r.Before, r.After
		if reverse {
			old, newv = newv, old
		}
		where := make([]string, len(spec.keys))
		for i, k := range spec.keys {
			where[i] = k + " IS ?"
		}
		query := "SELECT " + strings.Join(spec.cols, ",") + " FROM " + r.Table + " WHERE " + strings.Join(where, " AND ")
		current := make([]any, len(spec.cols))
		dest := make([]any, len(current))
		for i := range current {
			dest[i] = &current[i]
		}
		if err := db.QueryRowContext(ctx, query, r.Keys...).Scan(dest...); err != nil {
			return err
		}
		if reverse && valuesEqual(current, newv) {
			continue
		}
		if !valuesEqual(current, old) {
			return fmt.Errorf("database changed during switch: %s", r.Table)
		}
		set := make([]string, len(spec.cols))
		for i, c := range spec.cols {
			set[i] = c + "=?"
		}
		args := append(append([]any{}, newv...), r.Keys...)
		result, err := db.ExecContext(ctx, "UPDATE "+r.Table+" SET "+strings.Join(set, ",")+" WHERE "+strings.Join(where, " AND "), args...)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil || n != 1 {
			return fmt.Errorf("database update failed for %s", r.Table)
		}
	}
	return nil
}
func syncDir(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
func atomic(path string, mode os.FileMode, write func(io.Writer) error) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".cpm-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err = f.Chmod(mode); err == nil {
		err = write(f)
	}
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if err = os.Rename(tmp, path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}
func copyFile(dst, src string, mode os.FileMode) error {
	return atomic(dst, mode, func(w io.Writer) error {
		f, e := os.Open(src)
		if e != nil {
			return e
		}
		defer f.Close()
		_, e = io.Copy(w, f)
		return e
	})
}
func hash(path string) (string, error) {
	f, e := os.Open(path)
	if e != nil {
		return "", e
	}
	defer f.Close()
	h := sha256.New()
	if _, e = io.Copy(h, f); e != nil {
		return "", e
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
func current(path string) (string, bool, error) {
	h, e := hash(path)
	if os.IsNotExist(e) {
		return "", false, nil
	}
	return h, e == nil, e
}
func saveJSON(path string, v any) error {
	return atomic(path, 0600, func(w io.Writer) error { return json.NewEncoder(w).Encode(v) })
}
func safePath(path, base string) bool {
	rel, e := filepath.Rel(base, path)
	return e == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) && !filepath.IsAbs(rel)
}
func allowedPath(path, root, stateDir string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	base := root
	if path == filepath.Join(stateDir, "state.json") {
		base = stateDir
	} else if !safePath(path, root) {
		return false
	}
	realBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		return false
	}
	realParent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil || !safePath(realParent, realBase) {
		return false
	}
	info, err := os.Lstat(path)
	return os.IsNotExist(err) || (err == nil && info.Mode().IsRegular())
}

func Recover(root, stateDir string, db *sql.Conn) error {
	if _, e := os.Lstat(filepath.Join(stateDir, "pending.json")); e == nil {
		return errors.New("legacy pending.json requires recovery with codex-profile")
	} else if !os.IsNotExist(e) {
		return e
	}
	stateInfo, stateErr := os.Lstat(filepath.Join(stateDir, "state.json"))
	if stateErr != nil && !os.IsNotExist(stateErr) {
		return stateErr
	}
	if stateErr == nil && !stateInfo.Mode().IsRegular() {
		return errors.New("unsafe state.json")
	}
	pending := filepath.Join(stateDir, pendingName)
	pendingInfo, e := os.Lstat(pending)
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil {
		return e
	}
	if !pendingInfo.Mode().IsRegular() {
		return errors.New("unsafe recovery journal")
	}
	data, e := os.ReadFile(pending)
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil {
		return e
	}
	if db == nil {
		return errors.New("database required for recovery")
	}
	var j journal
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if e = dec.Decode(&j); e != nil {
		return e
	}
	if e = normalizeRows(j.Rows); e != nil {
		return e
	}
	backups := filepath.Join(stateDir, "backups")
	if !safePath(j.Dir, backups) || filepath.Dir(j.Dir) != backups {
		return errors.New("invalid journal path")
	}
	info, e := os.Lstat(j.Dir)
	if e != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("invalid journal directory")
	}
	seenPaths, seenIndexes := map[string]bool{}, map[int]bool{}
	for _, f := range j.Files {
		if seenPaths[f.Path] || seenIndexes[f.Index] {
			return errors.New("duplicate journal entry")
		}
		seenPaths[f.Path], seenIndexes[f.Index] = true, true
		if !allowedPath(f.Path, root, stateDir) || f.Index < 0 {
			return errors.New("invalid journal file path")
		}
	}
	// Validate every target and backup before restoring any file.
	for _, f := range j.Files {
		h, exists, err := current(f.Path)
		if err != nil {
			return err
		}
		if !((!exists && f.Absent) || (exists && ((!f.Absent && h == f.Before) || h == f.After))) {
			return fmt.Errorf("concurrent edit during recovery: %s", f.Path)
		}
		if !f.Absent {
			backup := filepath.Join(j.Dir, fmt.Sprint(f.Index))
			info, err := os.Lstat(backup)
			if err != nil || !info.Mode().IsRegular() {
				return errors.New("invalid backup")
			}
			bh, err := hash(backup)
			if err != nil || bh != f.Before {
				return errors.New("damaged backup")
			}
		}
	}
	if e = rows(db, j.Rows, true); e != nil {
		return e
	}
	for i := len(j.Files) - 1; i >= 0; i-- {
		f := j.Files[i]
		h, exists, err := current(f.Path)
		if err != nil {
			return err
		}
		if (!exists && f.Absent) || (exists && !f.Absent && h == f.Before) {
			continue
		}
		if !exists || h != f.After {
			return fmt.Errorf("concurrent edit during recovery: %s", f.Path)
		}
		if f.Absent {
			if err = os.Remove(f.Path); err == nil {
				err = syncDir(filepath.Dir(f.Path))
			}
		} else {
			backup := filepath.Join(j.Dir, fmt.Sprint(f.Index))
			var bh string
			bh, err = hash(backup)
			if err == nil && bh != f.Before {
				err = errors.New("damaged backup")
			}
			if err == nil {
				err = copyFile(f.Path, backup, os.FileMode(f.Mode))
			}
		}
		if err != nil {
			return err
		}
	}
	if _, e = db.ExecContext(ctx, "COMMIT"); e != nil {
		return e
	}
	if e = os.Remove(pending); e != nil {
		return e
	}
	if e = syncDir(stateDir); e != nil {
		return e
	}
	_, e = db.ExecContext(ctx, "BEGIN IMMEDIATE")
	return e
}

var availableSpace = func(path string) (uint64, error) {
	var fs syscall.Statfs_t
	if err := syscall.Statfs(path, &fs); err != nil {
		return 0, err
	}
	return uint64(fs.Bavail) * uint64(fs.Bsize), nil
}

func Apply(root, stateDir string, db *sql.Conn, changes history.Changes, configBefore, configAfter, stateBefore, stateAfter []byte, guard func() error) (err error) {
	if _, e := os.Lstat(filepath.Join(stateDir, pendingName)); e == nil {
		return errors.New("pending switch requires recovery")
	} else if !os.IsNotExist(e) {
		return e
	}
	available, err := availableSpace(stateDir)
	if err != nil {
		return err
	}
	required := uint64(32 << 20)
	for _, f := range changes.Files {
		s, e := os.Stat(f.Path)
		if e != nil {
			return e
		}
		required += uint64(s.Size()) * 3
	}
	if available < required {
		return errors.New("insufficient space for switch backup")
	}
	rootAvailable, e := availableSpace(root)
	if e != nil {
		return e
	}
	if rootAvailable < required {
		return errors.New("insufficient space for rollout replacement")
	}
	backups := filepath.Join(stateDir, "backups")
	if err = os.MkdirAll(backups, 0700); err != nil {
		return err
	}
	dir, e := os.MkdirTemp(backups, "switch-")
	if e != nil {
		return e
	}
	if e = syncDir(backups); e != nil {
		os.Remove(dir)
		return e
	}
	if e = syncDir(stateDir); e != nil {
		os.Remove(dir)
		return e
	}
	j := journal{Dir: dir, Rows: changes.Rows}
	pending := filepath.Join(stateDir, pendingName)
	published := false
	defer func() {
		if err != nil {
			_, _ = db.ExecContext(ctx, "ROLLBACK")
			if published {
				if _, e := db.ExecContext(ctx, "BEGIN IMMEDIATE"); e == nil {
					if e = Recover(root, stateDir, db); e != nil {
						err = fmt.Errorf("%w; recovery stopped: %v", err, e)
					}
				} else {
					err = fmt.Errorf("%w; recovery could not start: %v", err, e)
				}
			} else {
				_ = os.RemoveAll(dir)
			}
		}
	}()
	stage := func(path string, before, after []byte, rollout bool) error {
		if !allowedPath(path, root, stateDir) {
			return fmt.Errorf("unsafe path: %s", path)
		}
		entry := fileEntry{Path: path, Index: len(j.Files), Mode: 0600}
		info, e := os.Lstat(path)
		if os.IsNotExist(e) {
			entry.Absent = true
			if before != nil {
				return fmt.Errorf("file disappeared: %s", path)
			}
		} else if e != nil {
			return e
		} else {
			if !info.Mode().IsRegular() {
				return fmt.Errorf("unsafe file: %s", path)
			}
			entry.Mode = uint32(info.Mode().Perm())
			if e = copyFile(filepath.Join(dir, fmt.Sprint(entry.Index)), path, 0600); e != nil {
				return e
			}
			entry.Before, e = hash(filepath.Join(dir, fmt.Sprint(entry.Index)))
			if e != nil {
				return e
			}
		}
		dst := filepath.Join(dir, fmt.Sprintf("%d.new", entry.Index))
		e = atomic(dst, 0600, func(w io.Writer) error {
			if !rollout {
				if !entry.Absent {
					h := sha256.Sum256(before)
					if hex.EncodeToString(h[:]) != entry.Before {
						return fmt.Errorf("file changed: %s", path)
					}
				}
				_, e := w.Write(after)
				return e
			}
			f, e := os.Open(filepath.Join(dir, fmt.Sprint(entry.Index)))
			if e != nil {
				return e
			}
			defer f.Close()
			var input io.Reader = f
			var decoder *zstd.Decoder
			if strings.HasSuffix(path, ".zst") {
				decoder, e = zstd.NewReader(f)
				if e != nil {
					return e
				}
				defer decoder.Close()
				input = decoder
				encoder, e := zstd.NewWriter(w)
				if e != nil {
					return e
				}
				defer encoder.Close()
				w = encoder
			}
			reader := bufio.NewReader(input)
			line, e := reader.ReadBytes('\n')
			if e != nil && e != io.EOF {
				return e
			}
			if !bytes.Equal(line, before) {
				return fmt.Errorf("header changed: %s", path)
			}
			if _, e = w.Write(after); e != nil {
				return e
			}
			if _, e = io.Copy(w, reader); e != nil {
				return e
			}
			if enc, ok := w.(*zstd.Encoder); ok {
				return enc.Close()
			}
			return nil
		})
		if e != nil {
			return e
		}
		entry.After, e = hash(dst)
		if e != nil {
			return e
		}
		j.Files = append(j.Files, entry)
		return nil
	}
	for _, f := range changes.Files {
		if err = stage(f.Path, f.Before, f.After, true); err != nil {
			return err
		}
	}
	if err = stage(filepath.Join(root, "config.toml"), configBefore, configAfter, false); err != nil {
		return err
	}
	if err = stage(filepath.Join(stateDir, "state.json"), stateBefore, stateAfter, false); err != nil {
		return err
	}
	if err = saveJSON(filepath.Join(dir, "manifest.json"), j); err != nil {
		return err
	}
	if err = syncDir(dir); err != nil {
		return err
	}
	if guard != nil {
		if err = guard(); err != nil {
			return err
		}
	}
	if err = saveJSON(pending, j); err != nil {
		return err
	}
	published = true
	if err = rows(db, j.Rows, false); err != nil {
		return err
	}
	for _, f := range j.Files {
		h, exists, e := current(f.Path)
		if e != nil {
			return e
		}
		if (f.Absent && exists) || (!f.Absent && (!exists || h != f.Before)) {
			return fmt.Errorf("concurrent modification: %s", f.Path)
		}
		if err = copyFile(f.Path, filepath.Join(dir, fmt.Sprintf("%d.new", f.Index)), os.FileMode(f.Mode)); err != nil {
			return err
		}
		written, e := hash(f.Path)
		if e != nil {
			return e
		}
		if written != f.After {
			return fmt.Errorf("file verification failed: %s", f.Path)
		}
	}
	if guard != nil {
		if err = guard(); err != nil {
			return err
		}
	}
	if _, err = db.ExecContext(ctx, "COMMIT"); err != nil {
		return err
	}
	if err = os.Remove(pending); err != nil {
		return err
	}
	published = false
	for _, f := range j.Files {
		if e := os.Remove(filepath.Join(dir, fmt.Sprintf("%d.new", f.Index))); e != nil && !os.IsNotExist(e) {
			return e
		}
	}
	if err = syncDir(dir); err != nil {
		return err
	}
	if err = syncDir(stateDir); err != nil {
		return err
	}
	return nil
}
