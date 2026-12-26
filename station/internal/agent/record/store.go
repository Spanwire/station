package record

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/streamjson"
	"github.com/Spanwire/station/station/internal/wire"
)

// MaxBytes bounds a session's record: what a session/load holds at most in Spanwire (32 MiB). Over it, the oldest
// quarter goes.
var MaxBytes int64 = 32 << 20

// Store is the folder of the records, one file per session, readable only by the station's user. A failure to write
// costs the history and is logged, never the session.
type Store struct {
	Dir string
	Log *slog.Logger

	mu   sync.Mutex      // of the files
	gone map[string]bool // sessions removed: nothing late brings their file back
}

// header is the first line of a record that lost its oldest entries: how many bytes of it are gone, so a cursor given
// before still names its place.
type header struct {
	Dropped int64 `json:"dropped"`
}

// path is the session's file; "" for what is no session id.
func (st *Store) path(id string) string {
	if !agent.ValidSessionID(id) {
		return ""
	}
	return filepath.Join(st.Dir, id+".jsonl")
}

// Open begins the record of a session's process, the gen-th, or goes on with it after a restart of the station.
func (st *Store) Open(id string, gen int64) *Session {
	if st == nil {
		return nil
	}
	s := &Session{store: st, id: id, gen: gen, calls: map[string]*call{}}
	st.mu.Lock()
	defer st.mu.Unlock()
	if err := st.goOn(s); err != nil {
		st.Log.Warn("a driven session's history: reading where it stands", "session", id, "error", err)
	}
	return s
}

// goOn takes up where the record ends: the process lines it holds, and a message the station stopped in, which leaves
// the file to be completed. A line a crash cut off goes. With st.mu held.
func (st *Store) goOn(s *Session) error {
	path := st.path(s.id)
	at, last, err := streamjson.LastLine(path)
	if err != nil || len(last) == 0 {
		return err
	}
	var e entry
	if json.Unmarshal(last, &e) != nil {
		return os.Truncate(path, at)
	}
	if e.Gen != s.gen {
		return nil
	}
	s.seen, s.line = e.Line, e.Line
	if !e.Open {
		return nil
	}
	m := &message{at: e.At}
	if err := json.Unmarshal(e.Update, &m.update); err != nil {
		return err
	}
	text, _ := textOf(m.update)
	m.text.WriteString(text)
	s.open = m
	return os.Truncate(path, at)
}

// add appends items to the session's file.
func (st *Store) add(id string, items []item) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.gone[id] || st.path(id) == "" {
		return
	}
	if err := st.write(st.path(id), items); err != nil {
		st.Log.Warn("a driven session's history: writing it", "session", id, "error", err)
	}
}

func (st *Store) write(path string, items []item) error {
	var b bytes.Buffer
	for _, it := range items {
		line, err := json.Marshal(it.entry)
		if err != nil {
			return err
		}
		b.Write(append(line, '\n'))
	}
	if err := os.MkdirAll(st.Dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b.Bytes())
	info, serr := f.Stat()
	if err := errors.Join(err, serr, f.Close()); err != nil {
		return err
	}
	if info.Size() > MaxBytes {
		return trim(path, info.Size())
	}
	return nil
}

// trim replaces a record by its newest three quarters of MaxBytes, from the next whole line on.
func trim(path string, size int64) error {
	dropped, _, err := base(path)
	if err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	from := size - MaxBytes/4*3
	if _, err := f.Seek(from, io.SeekStart); err != nil {
		return err
	}
	rest := bufio.NewReader(f)
	cut, err := rest.ReadBytes('\n')
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".trim-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	head, _ := json.Marshal(header{Dropped: dropped + from + int64(len(cut))})
	_, err = tmp.Write(append(head, '\n'))
	if err == nil {
		_, err = io.Copy(tmp, rest)
	}
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// base is what to add to a place in the file for its place in the whole record, and where the file's entries begin.
func base(path string) (add, begin int64, err error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()
	line, err := bufio.NewReader(io.LimitReader(f, 64)).ReadBytes('\n') // a header is shorter; an entry has none of its field
	var h header
	if err != nil || json.Unmarshal(line, &h) != nil || h.Dropped == 0 {
		return 0, 0, nil
	}
	return h.Dropped - int64(len(line)), int64(len(line)), nil
}

// History reads a page of a session's record (streamjson.History). The cursor is a place in the whole record, dropped
// entries included.
func (st *Store) History(ctx context.Context, sessionID, folder string, before *string, limit int) (wire.HistoryPage, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	none := wire.HistoryPage{Entries: []wire.HistoryEntry{}}
	add, begin, err := base(st.path(sessionID))
	if err != nil {
		return none, err
	}
	if before != nil {
		at, err := strconv.ParseInt(*before, 10, 64)
		if err != nil || at < 0 {
			return none, fmt.Errorf("%q is not a cursor of this history", *before)
		}
		if at -= add; at <= begin {
			return none, nil // what came before it was dropped
		}
		c := strconv.FormatInt(at, 10)
		before = &c
	}
	page, err := st.lines(ctx, sessionID, folder, before, limit)
	if err != nil || page.Before == nil {
		return page, err
	}
	at, err := strconv.ParseInt(*page.Before, 10, 64)
	if err != nil {
		return none, err
	}
	page.Before = nil
	if at > begin {
		c := strconv.FormatInt(at+add, 10)
		page.Before = &c
	}
	return page, nil
}

// lines reads a page of the file, one entry a line.
func (st *Store) lines(ctx context.Context, sessionID, folder string, before *string, limit int) (wire.HistoryPage, error) {
	read := streamjson.LineHistory(func(id, _ string) string { return st.path(id) },
		func(data []byte) int { return len(entries(data)) },
		func(string) func([]byte) []wire.HistoryEntry { return entries })
	return read(ctx, sessionID, folder, before, limit)
}

// entries is a line's history entry; none for the header.
func entries(data []byte) []wire.HistoryEntry {
	var e entry
	if json.Unmarshal(data, &e) != nil || len(e.Update) == 0 {
		return nil
	}
	return []wire.HistoryEntry{{At: e.At, Update: e.Update}}
}

// Remove deletes a session's record; a missing one is fine.
func (st *Store) Remove(id string) error {
	if st == nil || st.path(id) == "" {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.gone == nil {
		st.gone = map[string]bool{}
	}
	st.gone[id] = true
	if err := os.Remove(st.path(id)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
