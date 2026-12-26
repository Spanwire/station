package station

import (
	"testing"

	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/wire"
)

// Only a connected station whose owner didn't turn it off tells its network and wakes others (ADR 0043).
func TestNetwork_OnlyConnectedAndOn(t *testing.T) {
	off := false
	for _, cfg := range []config.Config{{Boundary: wire.PresenceOnly}, {Boundary: wire.Local}, {WakeOnLAN: &off}} {
		if network(cfg, nil, nil) != nil {
			t.Errorf("%+v tells its network", cfg)
		}
	}
	if n := network(config.Config{}, nil, nil); n == nil || n.Read == nil || n.Current() != nil {
		t.Errorf("%+v", n)
	}
}
