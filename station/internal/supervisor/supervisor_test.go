package supervisor

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
)

func TestMain(m *testing.M) {
	fakeagent.RunIfAsked()
	os.Exit(m.Run())
}

func serve(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sv")
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "sessions.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, socket, slog.New(slog.NewTextHandler(io.Discard, nil))) }()
	t.Cleanup(func() {
		cancel()
		<-done
		os.RemoveAll(dir)
	})
	deadline := time.Now().Add(5 * time.Second)
	for !Available(context.Background(), socket) {
		if time.Now().After(deadline) {
			t.Fatal("the supervisor does not answer")
		}
		time.Sleep(10 * time.Millisecond)
	}
	return socket
}

func echo(t *testing.T) agent.ProcSpec {
	exe, _ := os.Executable()
	return agent.ProcSpec{Key: "8b0c6f2e-4d1a-4c3b-9e7f-2a5d1c0b9e84", Argv: []string{exe}, Dir: t.TempDir(),
		Env: []string{fakeagent.EnvRun + "=1", fakeagent.EnvMode + "=echo"}}
}

func read(t *testing.T, p agent.Proc, n int) []agent.Line {
	t.Helper()
	var out []agent.Line
	for len(out) < n {
		select {
		case l, ok := <-p.Lines():
			if !ok {
				t.Fatalf("lines ended after %d", len(out))
			}
			out = append(out, l)
		case <-time.After(10 * time.Second):
			t.Fatalf("got %d of %d lines", len(out), n)
		}
	}
	return out
}

func TestSurvivesClientRestart(t *testing.T) {
	socket := serve(t)
	ctx := context.Background()
	p, err := Dial(socket).Spawn(ctx, echo(t))
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 3; i++ {
		if err := p.Write([]byte(fmt.Sprintf(`{"n":%d}`, i))); err != nil {
			t.Fatal(err)
		}
	}
	read(t, p, 3)
	p.Detach() // the station restarts

	infos, err := Dial(socket).List(ctx)
	if err != nil || len(infos) != 1 || !infos[0].Running || infos[0].LastSeq != 3 {
		t.Fatalf("%+v %v", infos, err)
	}
	q, err := Dial(socket).Attach(ctx, echo(t).Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	_ = q.Write([]byte(`{"n":4}`))
	lines := read(t, q, 4)
	for i, l := range lines {
		if l.Seq != int64(i+1) || string(l.Data) != fmt.Sprintf(`{"n":%d}`, i+1) {
			t.Fatalf("line %d: %d %s", i, l.Seq, l.Data)
		}
	}
	if err := agent.Terminate(q, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	select {
	case <-q.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("not done")
	}
}

func TestAttachFromSeq(t *testing.T) {
	socket := serve(t)
	ctx := context.Background()
	p, err := Dial(socket).Spawn(ctx, echo(t))
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 5; i++ {
		_ = p.Write([]byte(fmt.Sprintf(`{"n":%d}`, i)))
	}
	read(t, p, 5)
	q, err := Dial(socket).Attach(ctx, echo(t).Key, 3)
	if err != nil {
		t.Fatal(err)
	}
	lines := read(t, q, 2)
	if lines[0].Seq != 4 || lines[1].Seq != 5 {
		t.Fatalf("%+v", lines)
	}
	if _, err := Dial(socket).Attach(ctx, "nobody", 0); err == nil {
		t.Fatal("attached to nothing")
	}
	_ = agent.Terminate(p, 2*time.Second)
}

func TestSocketMode0600(t *testing.T) {
	socket := serve(t)
	info, err := os.Stat(socket)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode().Perm())
	}
	if err := Serve(context.Background(), socket, slog.Default()); err == nil {
		t.Fatal("a second supervisor took the socket")
	}
}
