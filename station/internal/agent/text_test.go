package agent

import (
	"errors"
	"strings"
	"testing"
)

func TestTruncateRunes(t *testing.T) {
	if got := truncateRunes("häuser", 3); got != "häu" {
		t.Fatalf("%q", got)
	}
	if got := truncateRunes("kurz", 10); got != "kurz" {
		t.Fatalf("%q", got)
	}
}

func TestExitErrorSaysTheLastLine(t *testing.T) {
	e := &ExitError{Err: errors.New("exit status 1"), Stderr: "starting\nfatal: no auth\n"}
	if !strings.Contains(e.Error(), "fatal: no auth") || strings.Contains(e.Error(), "starting") {
		t.Fatalf("%q", e.Error())
	}
	if got := lastLine(strings.Repeat("x", 600)); len(got) != 500 {
		t.Fatalf("%d runes", len(got))
	}
}
