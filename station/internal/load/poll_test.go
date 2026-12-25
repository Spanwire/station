package load

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/wire"
)

func TestPollerKeepsTheLastReadingForAWhile(t *testing.T) {
	c := &clock{t: at}
	var fail bool
	var logs bytes.Buffer
	p := &Poller{Now: c.Now, Log: slog.New(slog.NewTextHandler(&logs, nil)), Read: func(context.Context) (*wire.Load, error) {
		if fail {
			return nil, errors.New("no /proc")
		}
		return &wire.Load{CPU: 1, MemoryFree: 0.5, At: "x"}, nil
	}}
	if p.Current() != nil {
		t.Fatal("a reading before any")
	}
	p.Poll(context.Background())
	if l := p.Current(); l == nil || l.CPU != 1 {
		t.Fatalf("%+v", l)
	}
	fail = true
	p.Poll(context.Background())
	p.Poll(context.Background())
	c.add(KeepFor - time.Second)
	if p.Current() == nil {
		t.Fatal("a failed measurement dropped the last reading at once")
	}
	c.add(2 * time.Second)
	if p.Current() != nil {
		t.Fatal("a reading older than KeepFor is still reported")
	}
	if n := bytes.Count(logs.Bytes(), []byte("no /proc")); n != 1 {
		t.Fatalf("logged %d times: %s", n, logs.String())
	}
}
