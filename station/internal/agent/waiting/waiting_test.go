package waiting

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/agent"
)

const session = "8b0c6f2e-4d1a-4c3b-9e7f-2a5d1c0b9e84"

func text(n int64, s string) *Prompt {
	return &Prompt{N: n, ID: json.RawMessage(`"sw-` + s + `"`), Params: agent.TextPrompt(session, s), Seq: n}
}

func texts(ps []*Prompt) string {
	var out []string
	for _, p := range ps {
		s := p.Params.Text()
		if p.Given {
			s += " given"
		}
		if p.Again {
			s += " again"
		}
		out = append(out, s)
	}
	return strings.Join(out, ", ")
}

// Prompts come back in order, with how each stands, readable only by the station's user.
func TestStoreKeepsTheOrderAndHowEachStands(t *testing.T) {
	st := &Store{Dir: filepath.Join(t.TempDir(), "waiting"), Log: slog.New(slog.DiscardHandler)}
	one := text(1, "one")
	two := text(2, "two")
	ten := text(10, "ten")
	for _, p := range []*Prompt{ten, one, two} {
		st.Put(session, p)
	}
	st.Mark(session, one, true, false)
	st.Mark(session, two, true, true)
	if got := texts(st.Load(session)); got != "one given, two given again, ten" {
		t.Fatal(got)
	}
	st.Mark(session, one, false, true)
	st.Remove(session, two)
	got := st.Load(session)
	if texts(got) != "one again, ten" || string(got[1].ID) != `"sw-ten"` || got[1].Seq != 10 || got[1].N != 10 {
		t.Fatalf("%s %+v", texts(got), got[1])
	}
	files, _ := filepath.Glob(filepath.Join(st.Dir, session, "*"))
	for _, f := range append(files, filepath.Join(st.Dir, session)) {
		info, err := os.Stat(f)
		if err != nil || info.Mode().Perm()&0o077 != 0 {
			t.Fatalf("%s: %v %v", f, info.Mode(), err)
		}
	}
	st.Clear(session)
	if left, _ := os.ReadDir(st.Dir); len(left) != 0 {
		t.Fatalf("left %v", left)
	}
}

// A file that can't be read or written costs its prompt's survival, never the others', and the log says nothing of its
// words.
func TestStoreFailuresAreLoggedWithoutTheWords(t *testing.T) {
	var log bytes.Buffer
	dir := t.TempDir()
	st := &Store{Dir: filepath.Join(dir, "waiting"), Log: slog.New(slog.NewTextHandler(&log, nil))}
	st.Put(session, text(1, "one"))
	if err := os.WriteFile(filepath.Join(st.Dir, session, "00000000000000000002.json"), []byte(`{"secret words`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := texts(st.Load(session)); got != "one" || !strings.Contains(log.String(), session) || strings.Contains(log.String(), "secret") {
		t.Fatalf("%s; %s", got, log.String())
	}
	log.Reset()
	file := filepath.Join(dir, "file")
	_ = os.WriteFile(file, nil, 0o600)
	st.Dir = file
	st.Put(session, text(2, "secret"))
	if !strings.Contains(log.String(), session) || strings.Contains(log.String(), "secret") {
		t.Fatal(log.String())
	}
}

// What is no session's id names no folder; a nil store keeps nothing.
func TestStoreTakesOnlySessionIDs(t *testing.T) {
	st := &Store{Dir: filepath.Join(t.TempDir(), "waiting"), Log: slog.New(slog.DiscardHandler)}
	st.Put("../up", text(1, "one"))
	if _, err := os.Stat(filepath.Join(st.Dir, "..", "up")); err == nil {
		t.Fatal("wrote outside its folder")
	}
	st = nil
	st.Put(session, text(1, "one"))
	st.Mark(session, text(1, "one"), true, false)
	st.Remove(session, text(1, "one"))
	st.Clear(session)
	if st.Load(session) != nil {
		t.Fatal("a nil store holds something")
	}
}
