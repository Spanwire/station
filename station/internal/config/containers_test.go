package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestContainers(t *testing.T) {
	base := Config{URL: "https://spanwire.example", Token: "sta_abcdefghijkl", StartDir: "/srv", Home: "/srv"}
	for name, tc := range map[string]struct {
		c      Containers
		change func(*Config)
		ok     bool
	}{
		"plain":              {Containers{Podman: "/usr/bin/podman"}, nil, true},
		"memory":             {Containers{Podman: "/usr/bin/podman", Memory: "512m"}, nil, true},
		"an option":          {Containers{Podman: "/usr/bin/podman", Memory: "8g --privileged"}, nil, false},
		"a relative path":    {Containers{Podman: "podman"}, nil, false},
		"localhost":          {Containers{Podman: "/usr/bin/podman"}, func(c *Config) { c.URL = "http://localhost:3000" }, false},
		"loopback":           {Containers{Podman: "/usr/bin/podman"}, func(c *Config) { c.URL = "http://127.0.0.1:3000" }, false},
		"localhost, but off": {Containers{Podman: "/usr/bin/podman", Off: true}, func(c *Config) { c.URL = "http://localhost:3000" }, true},
		"approve":            {Containers{Podman: "/usr/bin/podman"}, func(c *Config) { c.Approve = true }, false},
	} {
		c := base
		c.Containers = &tc.c
		if tc.change != nil {
			tc.change(&c)
		}
		if err := c.CheckContainers(); (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
		if c.Contains() == tc.c.Off {
			t.Errorf("%s: contains %t", name, c.Contains())
		}
	}
	if base.Contains() || base.CheckContainers() != nil {
		t.Error("containers without a setting")
	}
}

// The setting changes no other field, those this station doesn't know included.
func TestSetContainers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	_ = os.WriteFile(path, []byte(`{"url":"https://spanwire.example","token":"sta_abcdefghijkl","startDir":"/srv","home":"/srv","future":1}`), 0o600)
	if err := SetContainers(path, "/srv", Containers{Podman: "/usr/bin/podman", Memory: "4g"}); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path, "/srv")
	if err != nil || !c.Contains() || c.Containers.Memory != "4g" {
		t.Errorf("%+v, %v", c.Containers, err)
	}
	if data, _ := os.ReadFile(path); !strings.Contains(string(data), `"future": 1`) {
		t.Errorf("%s", data)
	}
	if err := SetContainers(path, "/srv", Containers{Podman: "podman"}); err == nil {
		t.Error("a setting the station can't use was written")
	}
}
