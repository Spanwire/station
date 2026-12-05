package driver

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
	"github.com/Spanwire/station/station/internal/wire"
)

func TestBatchingBySizeAndTime(t *testing.T) {
	every := FlushEvery
	FlushEvery = time.Hour
	defer func() { FlushEvery = every }()
	big := strings.Repeat("x", FlushBytes+10)
	f := setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{"big": {{Say: big}}}}, false)
	id := f.start(t, "big")
	waitFor(t, "the big message, posted by size", f.post.has(big[:100]))
	f.post.mu.Lock()
	n := len(f.post.batches)
	f.post.mu.Unlock()
	if n == 0 {
		t.Fatal("no batch")
	}
	FlushEvery = 50 * time.Millisecond
	g := setup(t, fakeagent.Script{}, false)
	g.start(t, "small")
	waitFor(t, "the small message, posted in time", g.post.has("echo: small"))
	_ = id
}

func TestReplayFromSeq(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false)
	id := f.start(t, "one")
	waitFor(t, "the echo", f.post.has("echo: one"))
	before := len(f.post.items())
	if _, err := f.d.Replay(context.Background(), id, 1); err != nil {
		t.Fatal(err)
	}
	items := f.post.items()[before:]
	if len(items) != before-1 || items[0].Seq != 2 {
		t.Fatalf("replayed %d of %d: %+v", len(items), before, items)
	}
	if _, err := f.d.Replay(context.Background(), "00000000-0000-4000-8000-000000000000", 0); err == nil {
		t.Fatal("replayed an unknown session")
	}
}

func TestHugeMessageCut(t *testing.T) {
	f := setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{"huge": {{Say: "yyyy", Repeat: 1 << 20}}}}, false)
	f.start(t, "huge")
	var it wire.ACPItem
	waitFor(t, "the cut message", func() bool {
		var ok bool
		it, ok = f.post.find("yyyy", `"truncated":true`)
		return ok
	})
	if len(it.Message) > MaxMessageBytes {
		t.Fatalf("%d bytes", len(it.Message))
	}
}

func TestRefusedBatchDropped(t *testing.T) {
	p := &refusingPoster{}
	d := New(Options{Post: p})
	d.queue = []queued{{sessionID: "s", item: &wire.ACPItem{SessionID: "s", Seq: 1, Message: json.RawMessage(`{}`)}, size: 2}}
	d.bytes = 2
	if err := d.flush(context.Background()); err != nil || len(d.queue) != 0 || p.calls != 1 {
		t.Fatalf("%v, %d queued, %d calls", err, len(d.queue), p.calls)
	}
}

// A refused message leaves the replay ring too: a replay skips it and says so, instead of being refused again.
func TestRefusedMessageLeavesTheRing(t *testing.T) {
	reg := &agent.Registry{Path: filepath.Join(t.TempDir(), "sessions.json")}
	id := "6f1c2b9e-0a47-4c3e-9d0b-1f2e3a4b5c6d"
	_ = reg.Put(agent.Entry{SessionID: id})
	p := &refusingPoster{}
	d := New(Options{Registry: reg, Post: p})
	l := &live{seq: 1, ring: []wire.ACPItem{{SessionID: id, Seq: 1, Message: json.RawMessage(`{}`)}}}
	d.live[id] = l
	d.queue = []queued{{sessionID: id, item: &l.ring[0], size: 2}}
	d.bytes = 2
	if err := d.flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	r, err := d.Replay(context.Background(), id, 0)
	if err != nil || p.calls != 1 || r.OldestSeq == nil || *r.OldestSeq != 2 {
		t.Fatalf("%+v %v, %d posts", r, err, p.calls)
	}
}

// The newest history page says up to which relayed seq it goes, so the live stream continues exactly after it;
// an older page doesn't.
func TestHistorySeq(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false)
	cursor := "1234"
	f.d.o.History = func(_ context.Context, _, _ string, before *string, _ int) (wire.HistoryPage, error) {
		return wire.HistoryPage{Before: &cursor}, nil
	}
	id := f.start(t, "one")
	waitFor(t, "the echo", f.post.has("echo: one"))
	waitFor(t, "idle", func() bool { return f.session(t, id).Status == "idle" })
	items := f.post.items()
	last := items[len(items)-1].Seq
	page, err := f.d.History(context.Background(), wire.HistoryArgs{SessionID: id, Limit: 50})
	if err != nil || page.Seq == nil || *page.Seq != last {
		t.Fatalf("newest page: seq %v, want %d (%v)", page.Seq, last, err)
	}
	raw, _ := json.Marshal(page)
	if !strings.Contains(string(raw), fmt.Sprintf(`"seq":%d`, last)) {
		t.Fatalf("%s", raw)
	}
	older, err := f.d.History(context.Background(), wire.HistoryArgs{SessionID: id, Before: &cursor, Limit: 50})
	if err != nil || older.Seq != nil {
		t.Fatalf("older page: seq %v (%v)", older.Seq, err)
	}
	if raw, _ := json.Marshal(older); strings.Contains(string(raw), `"seq"`) {
		t.Fatalf("an older page names a seq: %s", raw)
	}
}

// Replay posts in batches no larger than ReplayBytes, and says from which seq on it holds the messages when the
// gap asked about starts before that: what came before is gone, and Spanwire goes on from there.
func TestReplayBatchesAndOldestSeq(t *testing.T) {
	reg := &agent.Registry{Path: filepath.Join(t.TempDir(), "sessions.json")}
	id := "6f1c2b9e-0a47-4c3e-9d0b-1f2e3a4b5c6d"
	_ = reg.Put(agent.Entry{SessionID: id, Seq: 9})
	p := &poster{}
	d := New(Options{Registry: reg, Post: p})
	msg := json.RawMessage(`{"jsonrpc":"2.0","method":"session/update","params":{"x":"` + strings.Repeat("a", 100) + `"}}`)
	l := &live{seq: 20}
	for seq := int64(11); seq <= 20; seq++ {
		l.ring = append(l.ring, wire.ACPItem{SessionID: id, Seq: seq, Message: msg})
	}
	d.live[id] = l
	bytes := ReplayBytes
	ReplayBytes = 3 * len(msg)
	defer func() { ReplayBytes = bytes }()

	r, err := d.Replay(context.Background(), id, 12)
	if err != nil || r.OldestSeq != nil {
		t.Fatalf("%+v %v", r, err)
	}
	if len(p.batches) != 3 || len(p.items()) != 8 || p.items()[0].Seq != 13 {
		t.Fatalf("%d batches, %d items", len(p.batches), len(p.items()))
	}
	for _, b := range p.batches {
		size := 0
		for _, it := range b.Messages {
			size += len(it.Message)
		}
		if size > ReplayBytes {
			t.Fatalf("a batch of %d bytes", size)
		}
	}
	r, err = d.Replay(context.Background(), id, 4)
	if err != nil || r.OldestSeq == nil || *r.OldestSeq != 11 {
		t.Fatalf("from before the ring: %+v %v", r, err)
	}
	// a stopped session keeps no messages: everything after afterSeq is gone
	delete(d.live, id)
	r, err = d.Replay(context.Background(), id, 4)
	if err != nil || r.OldestSeq == nil || *r.OldestSeq != 10 {
		t.Fatalf("stopped: %+v %v", r, err)
	}
	if r, err = d.Replay(context.Background(), id, 9); err != nil || r.OldestSeq != nil {
		t.Fatalf("nothing missing: %+v %v", r, err)
	}
}

// The person's words the station adds count in the seq it keeps: once posted, the registry has their seq, so a
// restart doesn't number the next message the same.
func TestSentChunkPersistsSeq(t *testing.T) {
	f := setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{"slow": {{Sleep: 5000}}}}, false)
	id := f.start(t, "")
	f.send(t, id, prompt(id, "sw-1", "slow"))
	var chunk wire.ACPItem
	waitFor(t, "the person's words posted", func() bool {
		var ok bool
		chunk, ok = f.post.find(`"user_message_chunk"`, `"slow"`)
		return ok
	})
	waitFor(t, "their seq kept", func() bool {
		e, _ := f.d.entry(id)
		return e.Seq == chunk.Seq
	})
}

// Spanwire drops what it hears of a driven session before a snapshot listed it, and a start's first turn can answer
// before that snapshot went: the live check lost Claude's first answer so. The station holds a session's messages
// until Listed says a snapshot with it reached Spanwire, then posts them all, from seq 1.
func TestMessagesWaitForListing(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false, func(o *Options) { o.AwaitListing = true })
	id := f.start(t, "first words")
	time.Sleep(3 * FlushEvery)
	if n := len(f.post.items()); n != 0 {
		t.Fatalf("%d messages posted before the session was listed", n)
	}
	other := f.start(t, "")
	f.d.Listed([]string{other})
	time.Sleep(3 * FlushEvery)
	for _, it := range f.post.items() {
		if it.SessionID == id {
			t.Fatal("a message of the unlisted session went with the listed one's")
		}
	}
	f.d.Listed([]string{id, other})
	waitFor(t, "the first answer", f.post.has("echo: first words"))
	var seqs []int64
	for _, it := range f.post.items() {
		if it.SessionID == id {
			seqs = append(seqs, it.Seq)
		}
	}
	for i, s := range seqs {
		if s != int64(i+1) {
			t.Fatalf("seqs %v", seqs)
		}
	}
}

// The newest page's seq is the last seq Spanwire took, not the last given: a message given its seq but not yet
// posted would otherwise be in neither the page nor the stream after it.
func TestHistorySeqIsPosted(t *testing.T) {
	reg := &agent.Registry{Path: filepath.Join(t.TempDir(), "sessions.json")}
	id := "6f1c2b9e-0a47-4c3e-9d0b-1f2e3a4b5c6d"
	_ = reg.Put(agent.Entry{SessionID: id, Seq: 9})
	d := New(Options{Registry: reg, Post: &poster{}, History: func(context.Context, string, string, *string, int) (wire.HistoryPage, error) {
		return wire.HistoryPage{}, nil
	}})
	d.live[id] = &live{seq: 16, posted: 14}
	page, err := d.History(context.Background(), wire.HistoryArgs{SessionID: id, Limit: 50})
	if err != nil || page.Seq == nil || *page.Seq != 14 {
		t.Fatalf("seq %v (%v)", page.Seq, err)
	}
}
