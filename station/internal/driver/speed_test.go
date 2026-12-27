package driver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/acprunner"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
	"github.com/Spanwire/station/station/internal/agent/waiting"
	"log/slog"
)

// speedQueueing runs OpenCode sessions as the fake agent with script, with its model set, as the
// station sets it on its machine.
func speedQueueing(dir string, script fakeagent.Script) func(*Options) {
	return func(o *Options) {
		exe, _ := os.Executable()
		sc, _ := json.Marshal(script)
		o.Agents[agent.OpenCode] = acprunner.New(acprunner.Config{Tool: agent.OpenCode, Command: []string{exe}, Roots: o.Roots, LiveRoots: o.LiveRoots,
			Env:        []string{fakeagent.EnvRun + "=1", fakeagent.EnvLog + "=" + filepath.Join(dir, "agent.jsonl"), fakeagent.EnvScript + "=" + string(sc)},
			ModeOption: "mode", Modes: agent.OpenCodeModes}, o.Spawner)
		o.Models = map[string]string{agent.OpenCode: OpenCodeModel("qwen4-35b-a3b")}
		o.Waiting = &waiting.Store{Dir: filepath.Join(dir, "waiting"), Log: slog.New(slog.DiscardHandler)}
	}
}

var speedScript = fakeagent.Script{OneAtATime: true, Images: true, Prompts: map[string][]fakeagent.Step{
	"fast": {{Say: "hello"}, {Sleep: 2600}, {Say: "world"}},
}}

func speedOf(d *Driver) (float64, bool) {
	for _, a := range d.Station().Agents {
		if a.ID == agent.OpenCode {
			if a.Speed == nil {
				return 0, false
			}
			return a.Speed.TokensPerSecond, true
		}
	}
	return 0, false
}

// A turn with seconds of writing and a usage in its answer makes offers name a speed, the
// output and thought tokens together over the time written (ADR 0055).
func TestSpeedFromARealAnswer(t *testing.T) {
	script := speedScript
	script.Usage = &fakeagent.PromptUsage{OutputTokens: 200, ThoughtTokens: 100}
	dir := t.TempDir()
	f := setup(t, fakeagent.Script{}, false, speedQueueing(dir, script))
	id := startQueueing(t, f.d)
	f.send(t, id, prompt(id, "sw-1", "fast"))
	waitFor(t, "a speed", func() bool {
		per, ok := speedOf(f.d)
		return ok && per > 100 && per < 150 // 300 tokens over about 2.6 seconds
	})
}

// A turn of the fake agent makes RealWait say a wait for its first piece (ADR 0056).
func TestRealWaitFromARealTurn(t *testing.T) {
	dir := t.TempDir()
	f := setup(t, fakeagent.Script{}, false, speedQueueing(dir, speedScript))
	id := startQueueing(t, f.d)
	f.send(t, id, prompt(id, "sw-1", "fast"))
	waitFor(t, "a real wait", func() bool {
		_, _, ok := f.d.RealWait(agent.OpenCode, 3*time.Second)
		return ok
	})
}

// Without any turn RealWait says false (ADR 0056).
func TestRealWaitWithoutATurn(t *testing.T) {
	dir := t.TempDir()
	f := setup(t, fakeagent.Script{}, false, speedQueueing(dir, speedScript))
	if wait, when, ok := f.d.RealWait(agent.OpenCode, 3*time.Second); ok || wait != 0 || !when.IsZero() {
		t.Fatalf("got %v %v %v", wait, when, ok)
	}
}

// An answer without usage makes no speed, however long the turn wrote (ADR 0055).
func TestNoSpeedWithoutUsage(t *testing.T) {
	dir := t.TempDir()
	f := setup(t, fakeagent.Script{}, false, speedQueueing(dir, speedScript))
	id := startQueueing(t, f.d)
	f.send(t, id, prompt(id, "sw-1", "fast"))
	waitFor(t, "the turn", f.post.ended("sw-1", "end_turn"))
	if per, ok := speedOf(f.d); ok {
		t.Fatalf("a speed %v without usage", per)
	}
}
