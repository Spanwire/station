package config

import (
	"testing"

	"github.com/Spanwire/station/station/internal/wire"
)

func TestUpdatesItself(t *testing.T) {
	on, off := true, false
	for _, c := range []struct {
		cfg  Config
		want bool
	}{
		{Config{}, true},
		{Config{Updates: &on}, true},
		{Config{Updates: &off}, false},
		{Config{Boundary: wire.PresenceOnly, Updates: &on}, false},
		{Config{Boundary: wire.Local}, false},
	} {
		if got := c.cfg.UpdatesItself(); got != c.want {
			t.Errorf("%+v: %v", c.cfg, got)
		}
	}
	a, err := ReadManaged(managedFixture(t, `{"updates":false}`))
	if err != nil || (Config{Updates: &on}).WithManaged(a).UpdatesItself() || !(Config{}).WithManaged(Managed{}).UpdatesItself() {
		t.Errorf("the administrator's file does not replace it: %+v %v", a, err)
	}
}
