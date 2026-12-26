package agent

import (
	"slices"
	"testing"
)

// Every kind is found by its id, "" is Claude Code, and an unknown id is not a kind (KindOf falls back to Claude
// Code's, which the driver never reaches for a start it refused).
func TestKinds(t *testing.T) {
	if got := Kinds(); len(got) < 2 || got[0].ID != ClaudeCode {
		t.Fatalf("Claude Code first: %+v", got)
	}
	for _, k := range Kinds() {
		if got, ok := LookupKind(k.ID); !ok || got.ID != k.ID {
			t.Fatalf("LookupKind(%q) = %+v, %v", k.ID, got, ok)
		}
		if len(k.Modes) == 0 || k.Name == "" {
			t.Fatalf("%s: no modes or no name", k.ID)
		}
		for _, b := range k.Bypass {
			if !slices.Contains(k.Modes, b) || !IsBypass(b) {
				t.Fatalf("%s: bypass mode %q not among its modes or not bypass", k.ID, b)
			}
		}
		if k.DefaultMode != "" && (!slices.Contains(k.Modes, k.DefaultMode) || IsBypass(k.DefaultMode)) {
			t.Fatalf("%s: default mode %q", k.ID, k.DefaultMode)
		}
	}
	if k, ok := LookupKind(""); !ok || k.ID != ClaudeCode {
		t.Fatalf(`"" is Claude Code: %+v %v`, k, ok)
	}
	if _, ok := LookupKind("no-such-agent"); ok {
		t.Fatal("an unknown agent is a kind")
	}
	if KindOf("no-such-agent").ID != ClaudeCode {
		t.Fatal("KindOf falls back to Claude Code")
	}
}

// What was Qwen Code's own before the kinds holds as it did: its modes, its bypass, its refused answers, its default.
func TestQwenKind(t *testing.T) {
	q := KindOf(QwenCode)
	if !slices.Equal(ModesOf(QwenCode), QwenModes) || !slices.Equal(ModesOf(""), KnownModes) {
		t.Fatal("modes")
	}
	if q.DefaultMode != "default" || !q.StationModel || q.RemoteControl || q.Connectors {
		t.Fatalf("%+v", q)
	}
	for _, o := range []string{"proceed_always_project", "proceed_always_user"} {
		if !slices.Contains(RefusedOptions, o) {
			t.Fatalf("%s not refused", o)
		}
	}
	if !IsBypass(BypassMode) || !IsBypass(QwenBypassMode) || IsBypass("auto") || IsBypass("default") {
		t.Fatal("bypass")
	}
	for mode, name := range map[string]string{"acceptEdits": "Accept edits", BypassMode: "Bypass permissions", "auto-edit": "Auto edit", QwenBypassMode: "YOLO", "custom": "custom"} {
		if got := ModeName(mode); got != name {
			t.Fatalf("ModeName(%q) = %q", mode, got)
		}
	}
}

// Only Claude Code takes a prompt while it works on another; an agent the station doesn't know better gets one at a time
// (ADR 0044).
func TestOnlyClaudeCodeQueuesPrompts(t *testing.T) {
	for _, k := range Kinds() {
		if k.QueuesPrompts != (k.ID == ClaudeCode) {
			t.Errorf("%s queues prompts: %t", k.ID, k.QueuesPrompts)
		}
	}
}
