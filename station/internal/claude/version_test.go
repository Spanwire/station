package claude

import (
	"context"
	"testing"

	"github.com/Spanwire/station/station/internal/run/runtest"
)

func TestParseVersion(t *testing.T) {
	for _, tc := range []struct {
		out  string
		want [3]int
	}{
		{"2.1.337 (Claude Code)\n", [3]int{2, 1, 337}},
		{"  2.1.322\n", [3]int{2, 1, 322}},
		{"10.0.1 - @anthropic-ai/claude-code", [3]int{10, 0, 1}},
	} {
		got, err := ParseVersion(tc.out)
		if err != nil || got != tc.want {
			t.Errorf("ParseVersion(%q) = %v, %v; want %v", tc.out, got, err, tc.want)
		}
	}
	if _, err := ParseVersion("Claude Code"); err == nil {
		t.Error("a text without a version must be an error")
	}
}

func TestOlderThan(t *testing.T) {
	minimum, _ := ParseVersion(MinRemoteControl)
	for _, tc := range []struct {
		v    [3]int
		want bool
	}{
		{[3]int{2, 1, 322}, true},
		{[3]int{2, 0, 999}, true},
		{[3]int{1, 99, 999}, true},
		{[3]int{2, 1, 337}, false},
		{[3]int{2, 1, 338}, false},
		{[3]int{2, 2, 0}, false},
		{[3]int{3, 0, 0}, false},
	} {
		if got := OlderThan(tc.v, minimum); got != tc.want {
			t.Errorf("OlderThan(%v, %v) = %v; want %v", tc.v, minimum, got, tc.want)
		}
	}
}

func TestVersion(t *testing.T) {
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{"/opt/claude --version": {Out: "2.1.337 (Claude Code)\n"}}}
	got, err := CLI{Runner: fake, Command: "/opt/claude"}.Version(context.Background())
	if err != nil || got != "2.1.337" {
		t.Fatalf("Version = %q, %v", got, err)
	}
	fake = &runtest.Fake{Replies: map[string]runtest.Reply{"claude --version": {Fail: true, Stderr: "boom"}}}
	if _, err := (CLI{Runner: fake}).Version(context.Background()); err == nil {
		t.Fatal("a failing claude --version must be an error")
	}
}
