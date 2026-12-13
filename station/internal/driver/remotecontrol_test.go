package driver

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
	"github.com/Spanwire/station/station/internal/wire"
)

func withClaude(version string, err error) func(*Options) {
	return func(o *Options) {
		o.ClaudeVersion = func(context.Context) (string, error) { return version, err }
	}
}

func remoteStart() wire.StartArgs {
	return wire.StartArgs{Prompt: "hello", Name: "devbox-1", DrivenStart: &wire.DrivenStart{Driven: true, RemoteControl: true}}
}

func TestStartRefusesRemoteControlWithAnOldClaudeCode(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false, withClaude("2.1.322", nil))
	_, err := f.d.Start(context.Background(), remoteStart())
	if !errors.Is(err, agent.ErrRefused) || !strings.Contains(err.Error(), "2.1.337 or later") || !strings.Contains(err.Error(), "which has 2.1.322") {
		t.Fatalf("err = %v", err)
	}
	if entries, _ := f.reg.Load(); len(entries) != 0 {
		t.Fatalf("a refused start registered %+v", entries)
	}
}

func TestStartAllowsRemoteControlFromTheMinimum(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false, withClaude("2.1.337", nil))
	if _, err := f.d.Start(context.Background(), remoteStart()); err != nil {
		t.Fatal(err)
	}
}

func TestStartWithoutRemoteControlIgnoresTheVersion(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false, withClaude("2.1.322", nil))
	a := remoteStart()
	a.RemoteControl = false
	if _, err := f.d.Start(context.Background(), a); err != nil {
		t.Fatal(err)
	}
}

func TestStartGoesOnWhenTheVersionIsUnknown(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false, withClaude("", errors.New("claude: not found")))
	if _, err := f.d.Start(context.Background(), remoteStart()); err != nil {
		t.Fatal(err)
	}
}

func TestTakeOverRefusesRemoteControlBeforeEndingTheTerminalSession(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false, withClaude("2.1.322", nil))
	ended := false
	_, err := f.d.TakeOver(context.Background(), wire.TakeOverArgs{SessionID: "73fa1024-c63a-4eed-9340-35723ddac6c1", RemoteControl: true}, "devbox-5e", f.root,
		func(context.Context) error {
			ended = true
			return nil
		})
	if !errors.Is(err, agent.ErrRefused) || ended {
		t.Fatalf("err = %v, ended = %v", err, ended)
	}
}
