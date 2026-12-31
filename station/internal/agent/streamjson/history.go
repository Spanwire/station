package streamjson

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"unicode/utf8"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/confined"
	"github.com/Spanwire/station/station/internal/wire"
)

// History limits: a page's default and largest number of entries, and the longest text an entry keeps.
const (
	HistoryLimit    = 50
	HistoryMaxLimit = 500
	HistoryMaxText  = 20000
)

// History reads one page of a driven session's past from its transcript, newest page first, entries oldest first.
type History func(ctx context.Context, sessionID, folder string, before *string, limit int) (wire.HistoryPage, error)

// TranscriptHistory reads pages from the transcripts below configDir. The cursor (Before) is the byte offset of the
// oldest transcript line a page holds, so the next page reads backwards from there and a long transcript costs no
// more than the page.
func TranscriptHistory(configDir string) History {
	return transcripts(func(sessionID, folder string) string { return claude.FindTranscript(configDir, folder, sessionID) })
}

// ContainerHistory is TranscriptHistory of a session in the container c (ADR 0065), whose transcript is in its volume.
func ContainerHistory(c agent.Container) History {
	return transcripts(func(sessionID, _ string) string {
		return claude.TranscriptPath(c.ClaudeDir(), agent.ContainerProject, sessionID)
	})
}

func transcripts(path func(sessionID, folder string) string) History {
	return LineHistory(path,
		countEntries,
		func(sessionID string) func([]byte) []wire.HistoryEntry {
			tr := NewTranslator(sessionID)
			tr.History = true
			return func(data []byte) []wire.HistoryEntry { return translate(tr, data) }
		})
}

// LineHistory reads pages of a history kept one JSON line per record, in the file path names ("" or a missing file:
// nothing yet), backwards as TranscriptHistory does: count guesses how many entries a line yields, to fill a page,
// and translator gives a session's translation of its lines, oldest first. Claude Code's transcripts and Qwen Code's
// chats (ADR 0035) both read this way.
func LineHistory(path func(sessionID, folder string) string, count func([]byte) int, translator func(sessionID string) func([]byte) []wire.HistoryEntry) History {
	return func(ctx context.Context, sessionID, folder string, before *string, limit int) (wire.HistoryPage, error) {
		page := wire.HistoryPage{Entries: []wire.HistoryEntry{}}
		if limit <= 0 {
			limit = HistoryLimit
		}
		p := path(sessionID, folder)
		if p == "" {
			return page, nil
		}
		f, err := confined.Open(p)
		if errors.Is(err, os.ErrNotExist) {
			return page, nil // nothing written yet
		}
		if err != nil {
			return page, err
		}
		defer f.Close()
		lines, oldest, err := readPage(ctx, f, before, min(limit, HistoryMaxLimit), count)
		if err != nil {
			return page, err
		}
		tr := translator(sessionID)
		boundary, err := boundaryBefore(ctx, f, oldest)
		if err != nil {
			return page, err
		}
		if boundary != nil {
			tr(boundary)
		}
		for i := len(lines) - 1; i >= 0; i-- {
			page.Entries = append(page.Entries, tr(lines[i])...)
		}
		if oldest > 0 {
			c := strconv.FormatInt(oldest, 10)
			page.Before = &c
		}
		return page, nil
	}
}

// ParseCursor is the byte offset a page's cursor names, from 0 to end.
func ParseCursor(cursor string, end int64) (int64, error) {
	b, err := strconv.ParseInt(cursor, 10, 64)
	if err != nil || b < 0 || b > end {
		return 0, fmt.Errorf("%q is not a cursor of this history", cursor)
	}
	return b, nil
}

// readPage reads the transcript's lines backwards from before (its end when nil) until they hold limit entries:
// the lines, newest first, and the offset of the oldest.
func readPage(ctx context.Context, f *os.File, before *string, limit int, count func([]byte) int) ([][]byte, int64, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}
	end := info.Size()
	if before != nil {
		b, err := ParseCursor(*before, end)
		if err != nil {
			return nil, 0, err
		}
		end = b
	}
	var lines [][]byte
	n, oldest := 0, end
	err = linesBackward(f, end, func(at int64, data []byte) bool {
		if ctx.Err() != nil {
			return false
		}
		lines = append(lines, append([]byte(nil), data...))
		oldest = at
		n += count(data)
		return n < limit
	})
	if err != nil {
		return nil, 0, err
	}
	return lines, oldest, ctx.Err()
}

// A message a compaction kept comes again shortly after the compaction's boundary: a page that starts between the two
// must know the boundary. It is looked for in at most contextLines and about contextBytes before the page.
const (
	contextLines = 100
	contextBytes = 1 << 20
)

// boundaryBefore is the last compaction's boundary shortly before the offset end, nil for none. Only a line that holds
// its name is parsed, so a page costs no more than its own lines.
func boundaryBefore(ctx context.Context, f *os.File, end int64) ([]byte, error) {
	var boundary []byte
	n, size := 0, 0
	err := linesBackward(f, end, func(_ int64, data []byte) bool {
		if isBoundary(data) {
			boundary = bytes.Clone(data)
			return false
		}
		n++
		size += len(data)
		return ctx.Err() == nil && n < contextLines && size < contextBytes
	})
	return boundary, errors.Join(err, ctx.Err())
}

// isBoundary reports whether the line is a compaction's boundary, and not one that only speaks of it.
func isBoundary(data []byte) bool {
	var l historyLine
	return bytes.Contains(data, []byte(`"compact_boundary"`)) && json.Unmarshal(data, &l) == nil && l.Type == "system" && l.Subtype == "compact_boundary"
}

// historyLine is what tells whether a transcript line may yield entries.
type historyLine struct {
	Type        string      `json:"type"`
	Subtype     string      `json:"subtype"`
	Timestamp   string      `json:"timestamp"`
	IsSidechain bool        `json:"isSidechain"`
	IsSummary   bool        `json:"isCompactSummary"`
	Attachment  *attachment `json:"attachment"`
}

// shown reports whether the line is one the history shows: a message, a prompt taken mid-turn or a compaction.
func (l historyLine) shown() bool {
	switch l.Type {
	case "user", "assistant":
		return !l.IsSummary
	case "attachment":
		return l.Attachment.byPerson()
	case "system":
		return l.Subtype == "compact_boundary"
	}
	return false
}

// countEntries is a cheap guess how many entries a line yields, to count a page while reading backwards.
func countEntries(data []byte) int {
	var l historyLine
	if json.Unmarshal(data, &l) != nil || l.IsSidechain || !l.shown() {
		return 0
	}
	return 1
}

func translate(tr *Translator, data []byte) []wire.HistoryEntry {
	var l historyLine
	if json.Unmarshal(data, &l) != nil || !l.shown() {
		return nil
	}
	msgs, _, err := tr.ToACP(data)
	if err != nil {
		return nil
	}
	var out []wire.HistoryEntry
	for _, m := range msgs {
		if u := EntryUpdate(m); u != nil {
			out = append(out, wire.HistoryEntry{At: l.Timestamp, Update: u})
		}
	}
	return out
}

// EntryUpdate is a session/update's update for a history entry, its long texts cut and marked truncated, a person's
// image whole; nil for any other message.
func EntryUpdate(m acp.Message) json.RawMessage {
	var p struct {
		Update map[string]any `json:"update"`
	}
	if m.Method != "session/update" || json.Unmarshal(m.Params, &p) != nil || p.Update == nil {
		return nil
	}
	cut := false
	for k, v := range p.Update {
		if !agent.IsPersonImage(p.Update) {
			p.Update[k] = truncateStrings(v, &cut)
		}
	}
	if cut {
		p.Update["truncated"] = true
	}
	u, _ := json.Marshal(p.Update)
	return u
}

// truncateStrings cuts every string over HistoryMaxText characters to a preview.
func truncateStrings(v any, cut *bool) any {
	switch x := v.(type) {
	case string:
		if utf8.RuneCountInString(x) > HistoryMaxText {
			*cut = true
			return string([]rune(x)[:HistoryMaxText]) + "…"
		}
	case map[string]any:
		for k, e := range x {
			x[k] = truncateStrings(e, cut)
		}
	case []any:
		for i, e := range x {
			x[i] = truncateStrings(e, cut)
		}
	}
	return v
}

// LastLine is a file's last line that isn't empty and the byte offset it starts at; none for a missing or empty file.
func LastLine(path string) (at int64, line []byte, err error) {
	f, err := confined.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil, nil
	}
	if err != nil {
		return 0, nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0, nil, err
	}
	err = linesBackward(f, info.Size(), func(offset int64, data []byte) bool {
		at, line = offset, bytes.Clone(data)
		return false
	})
	return at, line, err
}

const readBlock = 64 << 10

// linesBackward calls fn with each line before end, newest first, and the byte offset it starts at.
func linesBackward(r io.ReaderAt, end int64, fn func(at int64, data []byte) bool) error {
	var carry []byte
	pos := end
	for pos > 0 {
		n := readBlock
		if pos < readBlock { // bounded: the conversion below cannot overflow
			n = int(pos)
		}
		pos -= int64(n)
		buf := make([]byte, n+len(carry))
		if _, err := r.ReadAt(buf[:n], pos); err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		copy(buf[n:], carry)
		var more bool
		if carry, more = eachLineBackward(buf, pos, fn); !more {
			return nil
		}
	}
	if len(bytes.TrimSpace(carry)) > 0 {
		fn(0, carry)
	}
	return nil
}

// eachLineBackward calls fn for each whole line of buf (read at pos), last first; it returns the part before the
// first newline, which goes on in the block before, and false once fn said stop.
func eachLineBackward(buf []byte, pos int64, fn func(at int64, data []byte) bool) ([]byte, bool) {
	for {
		i := bytes.LastIndexByte(buf, '\n')
		if i < 0 {
			return buf, true
		}
		if line := buf[i+1:]; len(bytes.TrimSpace(line)) > 0 && !fn(pos+int64(i)+1, line) {
			return nil, false
		}
		buf = buf[:i]
	}
}
