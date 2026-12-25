package station

import (
	"context"
	"testing"

	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/snapshot"
	"github.com/Spanwire/station/station/internal/wire"
)

// A presence-only or local station measures and sends neither the load nor a wait (ADR 0038).
func TestStartLoad_OnlyConnected(t *testing.T) {
	for _, b := range []wire.Boundary{wire.PresenceOnly, wire.Local} {
		bld := &snapshot.Builder{}
		startLoad(context.Background(), config.Config{Boundary: b}, nil, bld, nil)
		if bld.Load != nil || bld.Wait != nil {
			t.Errorf("boundary %q measures", b)
		}
	}
}

// Every agent set up counts, with the server's key as its sessions use it.
func TestWaitTargets(t *testing.T) {
	got := waitTargets(config.Config{
		QwenCode: &config.QwenCode{BaseURL: "http://a/v1", Model: "q", APIKey: "k1"},
		OpenCode: &config.OpenCode{QwenCode: config.QwenCode{BaseURL: "http://b/v1", Model: "o"}},
	})
	if len(got) != 2 || got[0].Agent != "qwen-code" || got[0].APIKey != "k1" || got[1].Agent != "opencode" || got[1].BaseURL != "http://b/v1" {
		t.Fatalf("%+v", got)
	}
	if len(waitTargets(config.Config{})) != 0 {
		t.Fatal("targets without agents")
	}
}
