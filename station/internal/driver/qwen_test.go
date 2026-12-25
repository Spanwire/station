package driver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/acprunner"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
	"github.com/Spanwire/station/station/internal/wire"
)

// withQwen adds Qwen Code's runner (the fake, offering Qwen Code's modes, logging to log) to a fixture's driver, and
// counts the driver's reads of Claude Code's session files.
func withQwen(log string, reads *atomic.Int32) func(*Options) {
	return func(o *Options) {
		exe, _ := os.Executable()
		sc, _ := json.Marshal(fakeagent.Script{Modes: agent.QwenModes})
		o.Agents[agent.QwenCode] = acprunner.New(acprunner.Config{Tool: agent.QwenCode, Command: []string{exe}, Roots: o.Roots, LiveRoots: o.LiveRoots,
			AllowBypass: o.AllowBypass, Env: []string{fakeagent.EnvRun + "=1", fakeagent.EnvLog + "=" + log, fakeagent.EnvScript + "=" + string(sc)}}, o.Spawner)
		o.Models = map[string]string{agent.QwenCode: "qwen4-35b-a3b"}
		o.RunningAs = func(context.Context, int) Running {
			reads.Add(1)
			return Running{}
		}
	}
}

func qwenStart(mode string) wire.StartArgs {
	return wire.StartArgs{Name: "local-1", DrivenStart: &wire.DrivenStart{Driven: true, Mode: mode, Tool: agent.QwenCode}}
}

// A Qwen Code session (ADR 0035) is in the registry and the snapshot as qwen-code, runs through Qwen Code's runner
// on start and resume, and the station offers the agent with its model and its modes, yolo only where bypass is
// allowed.
func TestQwenSession(t *testing.T) {
	var reads atomic.Int32
	qlog := filepath.Join(t.TempDir(), "qwen.jsonl")
	f := setup(t, fakeagent.Script{}, false, withQwen(qlog, &reads))
	ctx := context.Background()
	r, err := f.d.Start(ctx, qwenStart("auto-edit"))
	if err != nil {
		t.Fatal(err)
	}
	s := f.session(t, r.SessionID)
	if s.Agent != agent.QwenCode || s.Mode != "auto-edit" {
		t.Fatalf("session %+v", s.Driven)
	}
	for _, m := range s.Modes {
		if agent.IsBypass(m.ID) {
			t.Fatalf("modes %+v", s.Modes)
		}
	}
	st := f.d.Station()
	if len(st.Agents) != 2 || st.Agents[1].ID != agent.QwenCode || st.Agents[1].Model == nil || *st.Agents[1].Model != "qwen4-35b-a3b" ||
		st.Agents[1].RemoteControl || st.Agents[1].Connectors || !st.Agents[0].RemoteControl || st.Agents[1].DefaultMode != "default" || st.Agents[0].DefaultMode == "" {
		t.Fatalf("agents %+v", st.Agents)
	}
	for _, m := range st.Agents[1].Modes {
		if m.ID == "yolo" {
			t.Fatalf("yolo offered: %+v", st.Agents[1].Modes)
		}
	}
	// set_mode yolo is refused, auto passes
	setMode := func(id, mode string) error {
		m, _ := acp.NewRequest(json.RawMessage(`"m-`+mode+`"`), agent.MethodSetMode, map[string]string{"sessionId": id, "modeId": mode})
		raw, _ := m.Marshal()
		return f.d.Send(ctx, id, raw)
	}
	if err := setMode(r.SessionID, "yolo"); !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("set_mode yolo: %v", err)
	}
	if err := setMode(r.SessionID, "auto"); err != nil {
		t.Fatal(err)
	}
	// Remote Control is refused, a reload resumes it through Qwen Code's runner
	if _, err := f.d.SetRemoteControl(ctx, wire.RemoteControlParams{SessionID: r.SessionID, RemoteControl: true}); !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("Remote Control: %v", err)
	}
	if err := f.d.Reload(ctx, r.SessionID, nil); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(qlog)
	if strings.Count(string(data), `"session/resume"`) != 1 {
		t.Fatalf("Qwen Code's runner got %s", data)
	}
	if claude, _ := os.ReadFile(f.log); strings.Contains(string(claude), r.SessionID) {
		t.Fatalf("Claude Code's runner got the session")
	}
	f.d.StopIdle(ctx)
	if reads.Load() != 0 {
		t.Fatalf("Claude Code's session files read %d times for a Qwen Code session", reads.Load())
	}
}

// A start for Qwen Code is refused where the station doesn't offer it, with Remote Control, or with connectors; yolo
// only with bypass allowed; a start without a mode gets the station's default where Qwen Code has it.
func TestQwenStartChecks(t *testing.T) {
	ctx := context.Background()
	plain := setup(t, fakeagent.Script{}, false)
	if _, err := plain.d.Start(ctx, qwenStart("default")); !errors.Is(err, agent.ErrRefused) || !strings.Contains(err.Error(), "qwen-code") {
		t.Fatalf("not offered: %v", err)
	}
	if st := plain.d.Station(); len(st.Agents) != 1 || st.Agents[0].ID != agent.ClaudeCode {
		t.Fatalf("agents %+v", st.Agents)
	}
	var reads atomic.Int32
	f := setup(t, fakeagent.Script{}, false, withQwen(filepath.Join(t.TempDir(), "qwen.jsonl"), &reads))
	rc := qwenStart("default")
	rc.RemoteControl = true
	sel := qwenStart("default")
	sel.Selection = &wire.Selection{Choice: wire.SelectNone}
	other := qwenStart("default")
	other.Model = wire.Str("some-other-model")
	unknown := qwenStart("default")
	unknown.Tool = "codex"
	for name, a := range map[string]wire.StartArgs{"remote control": rc, "selection": sel, "yolo": qwenStart("yolo"), "a mode of Claude Code's": qwenStart("acceptEdits"), "unknown": unknown, "another model": other} {
		if _, err := f.d.Start(ctx, a); !errors.Is(err, agent.ErrRefused) {
			t.Errorf("%s: %v", name, err)
		}
	}
	r, err := f.d.Start(ctx, qwenStart(""))
	if err != nil {
		t.Fatal(err)
	}
	if s := f.session(t, r.SessionID); s.Mode != agent.KindOf(agent.QwenCode).DefaultMode {
		t.Fatalf("mode %s", s.Mode)
	}
	// a Claude Code start is as before
	if s := f.session(t, f.start(t, "")); s.Agent != agent.ClaudeCode {
		t.Fatalf("agent %s", s.Agent)
	}
	bypass := setup(t, fakeagent.Script{}, true, withQwen(filepath.Join(t.TempDir(), "qwen.jsonl"), &reads))
	if _, err := bypass.d.Start(ctx, qwenStart("yolo")); err != nil {
		t.Fatalf("yolo with bypass allowed: %v", err)
	}
}
