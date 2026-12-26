package config

import (
	"testing"

	"github.com/Spanwire/station/station/internal/wire"
)

func TestWakesOnLAN(t *testing.T) {
	on, off := true, false
	for _, c := range []struct {
		cfg  Config
		want bool
	}{
		{Config{}, true},
		{Config{WakeOnLAN: &on}, true},
		{Config{WakeOnLAN: &off}, false},
		{Config{Boundary: wire.PresenceOnly, WakeOnLAN: &on}, false},
		{Config{Boundary: wire.Local}, false},
	} {
		if got := c.cfg.WakesOnLAN(); got != c.want {
			t.Errorf("%+v: %v", c.cfg, got)
		}
	}
	a, err := ReadManaged(managedFixture(t, `{"wakeOnLan":false}`))
	if err != nil || (Config{WakeOnLAN: &on}).WithManaged(a).WakesOnLAN() || !(Config{}).WithManaged(Managed{}).WakesOnLAN() {
		t.Errorf("the administrator's file does not replace it: %+v %v", a, err)
	}
}
