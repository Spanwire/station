package station

import (
	"testing"

	"github.com/Spanwire/station/station/internal/config"
)

// The system's own folders above the administrator's files pass the check, on macOS too (this package's tests run
// there): a station without a file reads none and gets no error.
func TestAdminAgentsOnThisSystem(t *testing.T) {
	if a, err := config.ReadAdminAgents(config.AdminAgentsPath(1<<30, "no-such-station")); err != nil || a != (config.AdminAgents{}) {
		t.Fatalf("%+v %v", a, err)
	}
}
