package service

import (
	"reflect"
	"strings"
	"testing"
)

var spec = Spec{Executable: "/usr/local/bin/station", ConfigPath: "/etc/spanwire-station/config.json", Home: "/root", Path: "/root/.local/bin:/usr/bin"}

func TestConfig(t *testing.T) {
	cases := []struct {
		goos string
		root bool
		user bool
	}{
		{"linux", true, false}, // a system unit
		{"linux", false, true}, // a user unit
		{"darwin", false, true},
	}
	for _, c := range cases {
		s := spec
		s.Root = c.root
		cfg := s.configFor(c.goos)
		if user, _ := cfg.Option["UserService"].(bool); user != c.user {
			t.Errorf("%s root=%v: UserService %v", c.goos, c.root, user)
		}
		if cfg.Name != "spanwire-station" || cfg.Executable != spec.Executable {
			t.Errorf("%+v", cfg)
		}
		if !reflect.DeepEqual(cfg.Arguments, []string{"run", "--config", spec.ConfigPath}) {
			t.Errorf("arguments %q", cfg.Arguments)
		}
		if cfg.EnvVars["HOME"] != "/root" || cfg.EnvVars["PATH"] != spec.Path {
			t.Errorf("env %v", cfg.EnvVars)
		}
		if cfg.Option["Restart"] != "always" || cfg.Option["KeepAlive"] != true {
			t.Errorf("options %v", cfg.Option)
		}
	}
}

func TestCheck_RootOnMacOSIsRefused(t *testing.T) {
	s := spec
	s.Root = true
	if err := s.Check("darwin"); err == nil || !strings.Contains(err.Error(), "without sudo") {
		t.Fatalf("got %v", err)
	}
	if err := s.Check("linux"); err != nil {
		t.Fatal(err)
	}
	s.Root = false
	if err := s.Check("darwin"); err != nil {
		t.Fatal(err)
	}
}
