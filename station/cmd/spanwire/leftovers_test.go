package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Spanwire/cli/station/internal/agent"
	"github.com/Spanwire/cli/station/internal/config"
	"github.com/Spanwire/cli/station/internal/container"
	"github.com/Spanwire/cli/station/internal/run"
	"github.com/Spanwire/cli/station/internal/run/runtest"
)

// Uninstall names the volumes of the station's sessions with what is on no remote, and removes them only after a yes.
func TestLeftVolumes(t *testing.T) {
	const mine, gone = "spanwire-session-00000000000000000000000000000001", "spanwire-session-00000000000000000000000000000002"
	cfg := config.Config{DataDir: t.TempDir(), Containers: &config.Containers{Podman: "podman"}}
	registry := &agent.Registry{Path: filepath.Join(cfg.DataDir, "sessions.json")}
	for id, c := range map[string]string{"a": mine, "b": mine, "c": gone} {
		if err := registry.Put(agent.Entry{SessionID: id, Name: "work", Container: &agent.Container{Name: c}}); err != nil {
			t.Fatal(err)
		}
	}
	fail := ""
	fake := &runtest.Fake{Func: func(c run.Cmd) (runtest.Reply, bool) {
		switch args := strings.Join(c.Args, " "); {
		case fail != "" && strings.HasPrefix(args, fail):
			return runtest.Reply{Fail: true, Stderr: "podman said no"}, true
		case strings.HasPrefix(args, "volume ls"):
			return runtest.Reply{Out: mine + "\nspanwire-session-of-another-station\n"}, true
		case strings.HasPrefix(args, "run "):
			return runtest.Reply{Out: `{"dirty":1,"unpushed":2,"stashes":0,"repositories":["app"],"digest":"` + strings.Repeat("1", 64) + `"}`}, true
		}
		return runtest.Reply{}, true
	}}
	runner, host, ask := containerRunner, containerHost, askOnTerminal
	containerRunner, containerHost = fake, container.Host{OS: "linux", UID: 1000}
	t.Cleanup(func() { containerRunner, containerHost, askOnTerminal = runner, host, ask })
	calls := func(prefix string) (n int) {
		for _, c := range fake.Calls {
			if strings.HasPrefix(strings.Join(c.Args, " "), prefix) {
				n++
			}
		}
		return n
	}
	left := func(yes bool) (string, error) {
		askOnTerminal = func(string) (bool, bool) { return yes, true }
		var out strings.Builder
		err := leftVolumes(context.Background(), cfg, &out)
		return out.String(), err
	}

	out, err := left(false)
	if err != nil || !strings.Contains(out, "unpushed commit") || !strings.Contains(out, "podman volume rm "+mine+"\n") ||
		strings.Contains(out, gone) || strings.Contains(out, "another-station") || calls("volume rm") != 0 {
		t.Fatalf("kept: %v, %v\n%s", err, fake.Calls, out)
	}
	fail = "volume rm"
	if out, err = left(true); err == nil || !strings.Contains(err.Error(), mine+" is left") {
		t.Fatalf("a volume that stays: %v\n%s", err, out)
	}
	fail = "volume ls"
	if out, err = left(true); err == nil || !strings.Contains(err.Error(), "are left") {
		t.Fatalf("Podman not answering: %v\n%s", err, out)
	}
	fail = ""
	if out, err = left(true); err != nil || !strings.Contains(out, "removed the volume "+mine) {
		t.Fatalf("removed: %v\n%s", err, out)
	}
	if entries, _ := registry.Load(); len(entries) != 1 || entries[0].SessionID != "c" {
		t.Errorf("registry: %+v", entries)
	}
	if out, err = left(true); err != nil || out != "" {
		t.Errorf("nothing left: %v\n%s", err, out)
	}
}
