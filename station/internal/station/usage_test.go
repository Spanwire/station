package station

import (
	"testing"

	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/wire"
)

// Only a connected station reads its Claude usage (V13, ADR 0031): a presence-only or local one never touches the sign-in.
func TestUsagePoller_OnlyConnected(t *testing.T) {
	for b, want := range map[string]bool{"": true, "connected": true, "presence": false, "local": false} {
		p := usagePoller(config.Config{Boundary: wire.Boundary(b), ClaudeConfigDir: t.TempDir()}, "test", func() {}, nil)
		if (p != nil) != want {
			t.Errorf("boundary %q: poller %v", b, p != nil)
		}
	}
}
