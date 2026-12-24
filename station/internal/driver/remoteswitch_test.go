package driver

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
	"github.com/Spanwire/station/station/internal/wire"
)

// prompted counts the prompts with exactly this text the fake adapter received.
func (f *fixture) prompted(t *testing.T, text string) int {
	t.Helper()
	data, _ := os.ReadFile(f.log)
	return strings.Count(string(data), `"text":"`+text+`"`)
}

// stored is the registry's Remote Control of the session.
func (f *fixture) stored(t *testing.T, id string) bool {
	t.Helper()
	e, ok := f.d.entry(id)
	if !ok {
		t.Fatalf("no entry %s", id)
	}
	return e.RemoteControl
}

func (f *fixture) switchRC(id string, on bool) (wire.RemoteControlResult, error) {
	return f.d.SetRemoteControl(context.Background(), wire.RemoteControlParams{SessionID: id, RemoteControl: on})
}

// A running idle session is switched on and off without a restart; the registry and the snapshot keep it (#293).
func TestRemoteControlSwitchesARunningSession(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false)
	id := f.start(t, "")
	pid := f.session(t, id).Pid
	offAtStart := f.prompted(t, "/remote-control off")
	r, err := f.switchRC(id, true)
	if err != nil || !r.RemoteControl {
		t.Fatalf("%+v %v", r, err)
	}
	if f.prompted(t, "/remote-control") != 1 || !f.stored(t, id) || !f.session(t, id).RemoteControl {
		t.Fatalf("on: prompted %d, stored %v, snapshot %v", f.prompted(t, "/remote-control"), f.stored(t, id), f.session(t, id).RemoteControl)
	}
	if r, err = f.switchRC(id, false); err != nil || r.RemoteControl {
		t.Fatalf("%+v %v", r, err)
	}
	if f.prompted(t, "/remote-control off") != offAtStart+1 || f.stored(t, id) || f.session(t, id).RemoteControl {
		t.Fatal("off was not sent or kept")
	}
	if s := f.session(t, id); s.Pid != pid || s.Status == "stopped" {
		t.Fatalf("restarted: pid %d → %d, %s", pid, s.Pid, s.Status)
	}
}

// Switching to what holds already sends the agent nothing.
func TestRemoteControlSameStateSendsNothing(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false)
	id := f.start(t, "")
	before := f.prompted(t, "/remote-control off")
	if _, err := f.switchRC(id, false); err != nil {
		t.Fatal(err)
	}
	if f.prompted(t, "/remote-control off") != before {
		t.Fatal("sent again")
	}
}

// Through the ACP adapter the switch is a prompt: refused while a turn runs, and nothing is kept.
func TestRemoteControlRefusedWhileWorking(t *testing.T) {
	f := setup(t, fakeagent.Script{Prompts: map[string][]fakeagent.Step{"slow": {{Sleep: 10000}}}}, false)
	id := f.start(t, "")
	f.send(t, id, prompt(id, "sw-1", "slow"))
	if _, err := f.switchRC(id, true); !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("%v", err)
	}
	if f.stored(t, id) || f.prompted(t, "/remote-control") != 0 {
		t.Fatal("switched while working")
	}
}

// A stopped session keeps the choice and resumes with it.
func TestRemoteControlStoppedResumesWithIt(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false)
	id := f.start(t, "")
	if err := f.d.Stop(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.switchRC(id, true); err != nil {
		t.Fatal(err)
	}
	if !f.stored(t, id) || !f.session(t, id).RemoteControl || f.prompted(t, "/remote-control") != 0 {
		t.Fatal("not kept, or sent to a stopped session")
	}
	if err := f.d.Reload(context.Background(), id, nil); err != nil {
		t.Fatal(err)
	}
	if f.prompted(t, "/remote-control") != 1 {
		t.Fatal("the resume didn't switch it on")
	}
}

// On is refused below the Claude Code Remote Control needs (ADR 0019); off never is.
func TestRemoteControlOnRefusedWithAnOldClaudeCode(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false, withClaude("2.1.322", nil))
	id := f.start(t, "")
	if _, err := f.switchRC(id, true); !errors.Is(err, agent.ErrRefused) || f.stored(t, id) {
		t.Fatalf("%v", err)
	}
	if _, err := f.switchRC(id, false); err != nil {
		t.Fatal(err)
	}
}

func TestRemoteControlUnknown(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false)
	if _, err := f.switchRC("00000000-0000-4000-8000-000000000000", true); !errors.Is(err, ErrUnknown) {
		t.Fatalf("%v", err)
	}
}

// The station's default is a setting Spanwire sets and the snapshot reports.
func TestSettingsDefaultRemoteControl(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false)
	on := true
	s, err := f.d.Settings(context.Background(), wire.SettingsArgs{DefaultRemoteControl: &on})
	if err != nil || !s.DefaultRemoteControl || !f.d.Station().DefaultRemoteControl {
		t.Fatalf("%+v %v", s, err)
	}
	if s, _ = f.d.Settings(context.Background(), wire.SettingsArgs{}); !s.DefaultRemoteControl {
		t.Fatal("a set without it changed it")
	}
}
