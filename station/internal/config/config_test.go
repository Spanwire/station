package config

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestSaveLoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "spanwire-station", "config.json")
	in := Config{URL: "https://agents.example.org/", Token: "sta_abc", StartDir: "/root/coordinator"}
	if err := Save(path, in); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, want 0600", info.Mode().Perm())
	}
	if d, _ := os.Stat(filepath.Dir(path)); d.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", d.Mode().Perm())
	}
	got, err := Load(path, "/home/marcel")
	if err != nil {
		t.Fatal(err)
	}
	if got.URL != "https://agents.example.org" || got.DoneAfterMinutes != 120 || got.Home != "/home/marcel" || got.Claude != "claude" || got.StartDir != "/root/coordinator" {
		t.Fatalf("%+v", got)
	}
}

func TestDefaultPath(t *testing.T) {
	if DefaultPath(true, "/root") != "/etc/spanwire-station/config.json" {
		t.Fatal("root path")
	}
	if DefaultPath(false, "/Users/m") != "/Users/m/.config/spanwire-station/config.json" {
		t.Fatal("user path")
	}
}

func TestValidate(t *testing.T) {
	ok := []string{"https://agents.example.org", "http://localhost:3000", "http://127.0.0.1:3000", "http://[::1]:3000"}
	for _, u := range ok {
		if err := (Config{URL: u, Token: "sta_x"}).Validate(); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}
	bad := []string{"http://agents.example.org", "ftp://x", "agents.example.org", ""}
	for _, u := range bad {
		if err := (Config{URL: u, Token: "sta_x"}).Validate(); err == nil {
			t.Errorf("%s: accepted", u)
		}
	}
	if err := (Config{URL: "https://x", Token: "stn_x"}).Validate(); err == nil {
		t.Error("a non-station token was accepted")
	}
}

func TestRedacted(t *testing.T) {
	c := Config{Token: "sta_0123456789abcdef"}
	if r := c.Redacted(); r.Token != "sta_0123…" || c.Token != "sta_0123456789abcdef" {
		t.Fatalf("%q", r.Token)
	}
}

func TestAllowHTTP(t *testing.T) {
	old := lookupIP
	defer func() { lookupIP = old }()
	lookupIP = func(host string) ([]net.IP, error) {
		switch host {
		case "spanwire.lan":
			return []net.IP{net.ParseIP("192.168.178.137")}, nil
		case "mixed.example":
			return []net.IP{net.ParseIP("10.0.0.2"), net.ParseIP("93.184.216.34")}, nil
		case "public.example":
			return []net.IP{net.ParseIP("93.184.216.34")}, nil
		}
		return nil, errors.New("no such host")
	}
	lan := []string{"http://192.168.178.137:3000", "http://10.1.2.3", "http://172.16.0.9:8080", "http://169.254.1.1", "http://[fd00::1]:3000", "http://[fe80::1]:3000", "http://spanwire.lan:3000"}
	for _, u := range lan {
		if err := (Config{URL: u, Token: "sta_x"}).Validate(); err == nil {
			t.Errorf("%s accepted without --allow-http", u)
		}
		c := Config{URL: u, Token: "sta_x", AllowHTTP: true}
		if err := c.Validate(); err != nil {
			t.Errorf("%s with --allow-http: %v", u, err)
		}
		if !c.Unencrypted() {
			t.Errorf("%s: not reported as unencrypted", u)
		}
	}
	for _, u := range []string{"http://93.184.216.34", "http://172.32.0.1", "http://public.example", "http://mixed.example", "http://nowhere.invalid", "ftp://192.168.1.1"} {
		if err := (Config{URL: u, Token: "sta_x", AllowHTTP: true}).Validate(); err == nil {
			t.Errorf("%s accepted with --allow-http", u)
		}
	}
	for _, u := range []string{"https://spanwire.example.org", "http://localhost:3000", "http://127.0.0.1:3000"} {
		if (Config{URL: u}).Unencrypted() {
			t.Errorf("%s reported as unencrypted", u)
		}
	}
}
