package main

import (
	"flag"
	"os"
	"strings"
	"testing"

	"github.com/Spanwire/cli/station/internal/config"
	"github.com/Spanwire/cli/station/internal/wire"
)

// installedBefore is a station installed with everything install can keep, and SPANWIRE_STATION_TOKEN gone since.
func installedBefore(t *testing.T) (installFixture, config.Config) {
	t.Helper()
	useFakeServices(t)
	can := config.CanApprove
	t.Cleanup(func() { config.CanApprove = can })
	config.CanApprove = true
	f := newInstallFixture(t)
	args := append(f.args, "--boundary", "presence", "--approve", "--allow-bypass", "--done-after", "3h", "--claude-config-dir", t.TempDir())
	return f, installAgain(t, f, args...)
}

func installAgain(t *testing.T, f installFixture, args ...string) config.Config {
	t.Helper()
	var out strings.Builder
	if err := install(args, &out); err != nil {
		t.Fatalf("install %q: %v\n%s", args, err, out.String())
	}
	if strings.Contains(out.String(), "sta_0123456789abcdef") {
		t.Errorf("the output shows the token:\n%s", out.String())
	}
	cfg, err := config.Load(f.cfgPath, os.Getenv("HOME"))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// Installing again with no flag at all changes nothing (#117): not even the address, the start folder or the token.
func TestInstallAgain_KeepsEverything(t *testing.T) {
	f, before := installedBefore(t)
	t.Setenv("SPANWIRE_STATION_TOKEN", "")
	after := installAgain(t, f, "--config", f.cfgPath)
	if after.Token != before.Token || after.URL != before.URL || after.StartDir != before.StartDir || after.Claude != before.Claude ||
		after.ClaudeConfigDir != before.ClaudeConfigDir || after.Boundary != wire.PresenceOnly || !after.Approve || !after.AllowBypass ||
		after.DoneAfterMinutes != 180 || after.Runner != "stream-json" || after.SlashCommands() {
		t.Errorf("before %+v\nafter  %+v", before, after)
	}
}

// A flag that is given wins, also one that switches something off.
func TestInstallAgain_AGivenFlagWins(t *testing.T) {
	f, _ := installedBefore(t)
	t.Setenv("SPANWIRE_STATION_TOKEN", "sta_another0123456789")
	after := installAgain(t, f, "--config", f.cfgPath, "--done-after", "4h", "--allow-bypass=false", "--boundary", "connected")
	if after.DoneAfterMinutes != 240 || after.AllowBypass || after.Bound() != wire.Connected || after.Token != "sta_another0123456789" || !after.Approve {
		t.Errorf("after %+v", after)
	}
}

// The token goes to no other address, and isn't kept where a new pairing is asked for.
func TestInstallAgain_WhenTheTokenIsKept(t *testing.T) {
	f, before := installedBefore(t)
	t.Setenv("SPANWIRE_STATION_TOKEN", "")
	for _, c := range []struct {
		args  []string
		pairs bool
		want  string
	}{
		{nil, false, before.Token},
		{[]string{"--url", before.URL}, false, before.Token},
		{[]string{"--url", "https://other.example"}, false, ""},
		{[]string{"--token", ""}, false, ""},
		{[]string{"--boundary", "local"}, false, ""},
		{nil, true, ""},
	} {
		fs := flag.NewFlagSet("install", flag.ContinueOnError)
		fs.String("boundary", "connected", "")
		for _, name := range []string{"token", "url", "start-dir", "claude", "claude-config-dir", "runner", "done-after"} {
			fs.String(name, "", "")
		}
		for _, name := range []string{"approve", "allow-bypass", "allow-http", "no-slash-commands", "no-updates"} {
			fs.Bool(name, false, "")
		}
		if err := fs.Parse(c.args); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		got, err := keepFlags(fs, f.cfgPath, c.pairs, &out)
		if err != nil || got != c.want {
			t.Errorf("%q, pairs %v: token kept %v, want %v (%v)", c.args, c.pairs, got != "", c.want != "", err)
		}
	}
}
