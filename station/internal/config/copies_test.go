package config

import (
	"testing"

	"github.com/Spanwire/station/station/internal/wire"
)

func TestCopiesLimit(t *testing.T) {
	for _, c := range []struct {
		cfg  Config
		want string
	}{
		{Config{}, wire.CopiesClean},
		{Config{WorkingCopies: wire.CopiesKeep}, wire.CopiesKeep},
		{Config{WorkingCopies: wire.CopiesOff}, wire.CopiesOff},
		{Config{Boundary: wire.PresenceOnly, WorkingCopies: wire.CopiesClean}, ""},
		{Config{Boundary: wire.Local}, ""},
	} {
		if got := c.cfg.CopiesLimit(); got != c.want {
			t.Errorf("%+v: %q", c.cfg, got)
		}
	}
	if err := (Config{WorkingCopies: "all"}).validateDriven(); err == nil {
		t.Error("it takes a word it doesn't know")
	}
	a, err := ReadManaged(managedFixture(t, `{"workingCopies":"off"}`))
	if err != nil || (Config{}).WithManaged(a).CopiesLimit() != wire.CopiesOff || (Config{WorkingCopies: wire.CopiesKeep}).WithManaged(Managed{}).CopiesLimit() != wire.CopiesKeep {
		t.Errorf("the administrator's file does not replace it: %+v %v", a, err)
	}
	for _, bad := range []string{`{"workingCopies":"all"}`, `{"workingCopies":""}`, `{"workingCopies":null}`, `{"workingCopies":true}`} {
		if a, err := ReadManaged(managedFixture(t, bad)); err == nil {
			t.Errorf("%s: %+v", bad, a)
		}
	}
}
