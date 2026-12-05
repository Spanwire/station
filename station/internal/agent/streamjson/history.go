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

	"github.com/Spanwire/station/station/internal/claude"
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
	return func(ctx context.Context, sessionID, folder string, before *string, limit int) (wire.HistoryPage, error) {
		page := wire.HistoryPage{Entries: []wire.HistoryEntry{}}
		if limit <= 0 {
			limit = HistoryLimit
		}
		limit = min(limit, HistoryMaxLimit)
		f, err := os.Open(claude.FindTranscript(configDir, folder, sessionID))
		if errors.Is(err, os.ErrNotExist) {
			return page, nil // nothing written yet
		}
		if err != nil {
			return page, err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return page, err
		}
		end := info.Size()
		if before != nil {
			b, err := strconv.ParseInt(*before, 10, 64)
			if err != nil || b < 0 || b > end {
				return page, fmt.Errorf("%q is not a cursor of this history", *before)
			}
			end = b
		}
		type line struct {
			at   int64
			data []byte
		}
		var lines []line // newest first
		count := 0
		oldest := end
		err = linesBackward(f, end, func(at int64, data []byte) bool {
			if ctx.Err() != nil {
				return false
			}
			n := len(entriesOf(data))
			lines = append(lines, line{at, append([]byte(nil), data...)})
			oldest = at
			count += n
			return count < limit
		})
		if err != nil {
			return page, err
		}
		if ctx.Err() != nil {
			return page, ctx.Err()
		}
		tr := NewTranslator(sessionID)
		tr.History = true
		for i := len(lines) - 1; i >= 0; i-- {
			page.Entries = append(page.Entries, translate(tr, lines[i].data)...)
		}
		if oldest > 0 {
			c := strconv.FormatInt(oldest, 10)
			page.Before = &c
		}
		return page, nil
	}
}

// entriesOf is a cheap guess whether a line yields entries, to count a page while reading backwards.
func entriesOf(data []byte) []struct{} {
	var l struct {
		Type        string `json:"type"`
		IsSidechain bool   `json:"isSidechain"`
	}
	if json.Unmarshal(data, &l) != nil || l.IsSidechain || (l.Type != "user" && l.Type != "assistant") {
		return nil
	}
	return []struct{}{{}}
}

func translate(tr *Translator, data []byte) []wire.HistoryEntry {
	var l struct {
		Type      string `json:"type"`
		Timestamp string `json:"timestamp"`
	}
	if json.Unmarshal(data, &l) != nil || (l.Type != "user" && l.Type != "assistant") {
		return nil
	}
	msgs, _, err := tr.ToACP(data)
	if err != nil {
		return nil
	}
	var out []wire.HistoryEntry
	for _, m := range msgs {
		var p struct {
			Update map[string]any `json:"update"`
		}
		if m.Method != "session/update" || json.Unmarshal(m.Params, &p) != nil || p.Update == nil {
			continue
		}
		cut := false
		for k, v := range p.Update {
			p.Update[k] = truncateStrings(v, &cut)
		}
		if cut {
			p.Update["truncated"] = true
		}
		u, _ := json.Marshal(p.Update)
		out = append(out, wire.HistoryEntry{At: l.Timestamp, Update: u})
	}
	return out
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
		for {
			i := bytes.LastIndexByte(buf, '\n')
			if i < 0 {
				break
			}
			if line := buf[i+1:]; len(bytes.TrimSpace(line)) > 0 && !fn(pos+int64(i)+1, line) {
				return nil
			}
			buf = buf[:i]
		}
		carry = buf
	}
	if len(bytes.TrimSpace(carry)) > 0 {
		fn(0, carry)
	}
	return nil
}
