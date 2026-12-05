package agent

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/agent/fakeagent"
)

// The test binary doubles as the helper process: fakeagent.Main runs instead of the tests when its env says so.
func TestMain(m *testing.M) {
	fakeagent.RunIfAsked()
	os.Exit(m.Run())
}

func helper(t *testing.T, key string, env ...string) ProcSpec {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return ProcSpec{Key: key, Argv: []string{exe}, Dir: t.TempDir(), Env: append([]string{fakeagent.EnvRun + "=1"}, env...)}
}

func collect(t *testing.T, p Proc, n int) []Line {
	t.Helper()
	var got []Line
	timeout := time.After(20 * time.Second)
	for len(got) < n {
		select {
		case l, ok := <-p.Lines():
			if !ok {
				t.Fatalf("lines ended after %d of %d", len(got), n)
			}
			got = append(got, l)
		case <-timeout:
			t.Fatalf("got %d of %d lines", len(got), n)
		}
	}
	return got
}

func TestDirectLongLine(t *testing.T) {
	p, err := Direct().Spawn(context.Background(), helper(t, "long", fakeagent.EnvMode+"=longline", fakeagent.EnvSize+"=5000000"))
	if err != nil {
		t.Fatal(err)
	}
	l := collect(t, p, 1)[0]
	var m struct {
		Params struct {
			Text string `json:"text"`
		} `json:"params"`
	}
	if err := json.Unmarshal(l.Data, &m); err != nil {
		t.Fatalf("the long line is not whole: %v (%d bytes)", err, len(l.Data))
	}
	if len(m.Params.Text) != 5000000 || l.Seq != 1 {
		t.Fatalf("got %d characters, seq %d", len(m.Params.Text), l.Seq)
	}
	<-p.Done()
}

func TestDirectSeq(t *testing.T) {
	p, err := Direct().Spawn(context.Background(), helper(t, "seq", fakeagent.EnvMode+"=lines", fakeagent.EnvSize+"=3"))
	if err != nil {
		t.Fatal(err)
	}
	got := collect(t, p, 3)
	for i, l := range got {
		if l.Seq != int64(i+1) || !strings.Contains(string(l.Data), `"n":`+string(rune('1'+i))) {
			t.Fatalf("line %d: seq %d %s", i, l.Seq, l.Data)
		}
	}
	if _, ok := <-p.Lines(); ok {
		t.Fatal("more lines than written")
	}
	<-p.Done()
	if p.ExitErr() != nil {
		t.Fatalf("exit %v", p.ExitErr())
	}
}

func TestDirectWriteAndAttach(t *testing.T) {
	sp := Direct()
	p, err := sp.Spawn(context.Background(), helper(t, "echo", fakeagent.EnvMode+"=echo"))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"one", "two"} {
		if err := p.Write([]byte(`"` + s + `"`)); err != nil {
			t.Fatal(err)
		}
	}
	collect(t, p, 2)
	p.Detach()
	again, err := sp.Attach(context.Background(), "echo", 1)
	if err != nil {
		t.Fatal(err)
	}
	if l := collect(t, again, 1)[0]; l.Seq != 2 || string(l.Data) != `"two"` {
		t.Fatalf("attached from seq 1: %d %s", l.Seq, l.Data)
	}
	infos, err := sp.List(context.Background())
	if err != nil || len(infos) != 1 || infos[0].Key != "echo" || !infos[0].Running || infos[0].LastSeq != 2 {
		t.Fatalf("list %+v %v", infos, err)
	}
	if err := Terminate(again, time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.Spawn(context.Background(), helper(t, "echo", fakeagent.EnvMode+"=echo")); err != nil {
		t.Fatalf("a key of an ended process can't be used again: %v", err)
	}
}

func TestCloseSIGTERMThenKill(t *testing.T) {
	p, err := Direct().Spawn(context.Background(), helper(t, "stubborn", fakeagent.EnvMode+"=ignoreterm"))
	if err != nil {
		t.Fatal(err)
	}
	collect(t, p, 1) // it says when it ignores SIGTERM
	start := time.Now()
	if err := Terminate(p, 300*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took < 300*time.Millisecond || took > 5*time.Second {
		t.Fatalf("took %s", took)
	}
	var ws syscall.WaitStatus
	if !exitedBy(p.ExitErr(), &ws) || ws.Signal() != syscall.SIGKILL {
		t.Fatalf("exit %v", p.ExitErr())
	}
}

func TestBufferPinOutlivesTheBuffer(t *testing.T) {
	b := NewBuffer()
	for i := 0; i < 3; i++ {
		b.Append([]byte("early"))
	}
	if err := b.Pin(2); err != nil {
		t.Fatal(err)
	}
	if err := b.Pin(3); err != nil {
		t.Fatal(err)
	}
	b.Unpin(3)
	for i := 0; i < KeepLines+5; i++ {
		b.Append([]byte("late"))
	}
	if err := b.Pin(1); err == nil {
		t.Fatal("pinned a line the buffer no longer holds")
	}
	b.Close()
	// a follower from after the pinned line gets it first, then what follows afterSeq
	lines, stop := b.Follow(b.Last() - 1)
	defer stop()
	var got []int64
	for l := range lines {
		got = append(got, l.Seq)
	}
	if len(got) != 2 || got[0] != 2 || got[1] != b.Last() {
		t.Fatalf("followed %v", got)
	}
	// one from before the buffer's reach gets the pinned line once, in order
	lines, stop2 := b.Follow(0)
	defer stop2()
	got = nil
	for l := range lines {
		got = append(got, l.Seq)
	}
	if len(got) != KeepLines+1 || got[0] != 2 || got[1] != b.Last()-KeepLines+1 {
		t.Fatalf("followed %d lines from %v", len(got), got[:3])
	}
}
