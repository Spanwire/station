package service

import (
	"encoding/xml"
	"io"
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

func TestSystemdUnit(t *testing.T) {
	for _, root := range []bool{true, false} {
		s := spec
		s.Root = root
		unit, _ := s.configFor("linux").Option["SystemdScript"].(string)
		for _, line := range []string{"TimeoutStopSec=150", "KillMode=process", "RestartSec=5", "Restart=always", "ExecStart={{Path | cmdEscape}}{{range Arguments}} {{. | cmd}}{{end}}", "{{range EnvVars}}{{.}}"} {
			if !strings.Contains(unit, line+"\n") {
				t.Errorf("root=%v: unit lacks %q:\n%s", root, line, unit)
			}
		}
		want := "WantedBy=multi-user.target\n"
		if !root {
			want = "WantedBy=default.target\n"
		}
		if !strings.HasSuffix(unit, want) {
			t.Errorf("root=%v: %q", root, unit[strings.LastIndex(unit, "WantedBy"):])
		}
	}
	if _, ok := spec.configFor("darwin").Option["SystemdScript"]; ok {
		t.Error("a systemd unit on macOS")
	}
	if spec.configFor("linux").Option["LogOutput"] != nil {
		t.Error("LogOutput on Linux sends the logs to files instead of the journal")
	}
}

// renderLaunchd fills the plist template the way kardianos/service does for one environment variable and
// one argument, enough to check the result is a well-formed plist with the keys the station relies on.
func renderLaunchd(t *testing.T, tmpl string) string {
	t.Helper()
	r := strings.NewReplacer(
		"{{if EnvVars}}", "", "{{range EnvVars}}{{.}}\n{{end}}", "\t\t<key>HOME</key>\n\t\t<string>/Users/m</string>\n",
		"{{KeepAlive}}", "true", "{{RunAtLoad}}", "true", "{{Name | html}}", "spanwire-station",
		"{{Path | html}}", "/opt/homebrew/bin/station", "{{range Arguments}}\t\t<string>{{. | html}}</string>\n{{end}}", "\t\t<string>run</string>\n",
		"{{if StandardErrorPath}}", "", "{{StandardErrorPath | html}}", "/Users/m/Library/Logs/spanwire-station.err.log",
		"{{if StandardOutPath}}", "", "{{StandardOutPath | html}}", "/Users/m/Library/Logs/spanwire-station.out.log",
		"{{end}}", "",
	)
	out := r.Replace(tmpl)
	if strings.Contains(out, "{{") {
		t.Fatalf("unrendered template left:\n%s", out)
	}
	return out
}

func TestLaunchdPlist(t *testing.T) {
	plist, _ := spec.configFor("darwin").Option["LaunchdConfig"].(string)
	out := renderLaunchd(t, plist)
	// Well-formed XML, and the top-level dict holds the keys with the values the station needs.
	dec := xml.NewDecoder(strings.NewReader(out))
	dec.Strict = true
	var keys []string
	depth, lastKey, values := 0, "", map[string]string{}
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("not well-formed: %v\n%s", err, out)
		}
		switch e := tok.(type) {
		case xml.StartElement:
			depth++
			if depth == 3 && e.Name.Local == "key" {
				var k string
				if err := dec.DecodeElement(&k, &e); err != nil {
					t.Fatal(err)
				}
				depth--
				keys, lastKey = append(keys, k), k
			} else if depth == 3 && lastKey != "" {
				var v string
				if err := dec.DecodeElement(&v, &e); err != nil {
					t.Fatal(err)
				}
				depth--
				values[lastKey] = e.Name.Local + ":" + v
				lastKey = ""
			}
		case xml.EndElement:
			depth--
		}
	}
	if values["AbandonProcessGroup"] != "true:" || values["ExitTimeOut"] != "integer:150" || values["KeepAlive"] != "true:" || values["Label"] != "string:spanwire-station" {
		t.Fatalf("keys %v, values %v", keys, values)
	}
	if _, ok := spec.configFor("linux").Option["LaunchdConfig"]; ok {
		t.Error("a launchd plist on Linux")
	}
}

func TestName(t *testing.T) {
	if Name("") != "spanwire-station" || Name("work") != "spanwire-station-work" {
		t.Fatalf("%q %q", Name(""), Name("work"))
	}
}

// A named instance is its own service, systemd unit and launchd label alike, and its run knows its name;
// the default instance stays exactly as before (TestConfig).
func TestConfig_NamedInstance(t *testing.T) {
	s := spec
	s.Instance, s.ConfigPath = "work", "/Users/you/.config/spanwire-station/work.json"
	for _, goos := range []string{"linux", "darwin"} {
		cfg := s.configFor(goos)
		if cfg.Name != "spanwire-station-work" || cfg.DisplayName != "Spanwire Station (work)" {
			t.Errorf("%s: %q %q", goos, cfg.Name, cfg.DisplayName)
		}
		if !reflect.DeepEqual(cfg.Arguments, []string{"run", "--name", "work", "--config", s.ConfigPath}) {
			t.Errorf("%s: arguments %q", goos, cfg.Arguments)
		}
	}
	if cfg := spec.configFor("linux"); cfg.Name == s.configFor("linux").Name {
		t.Error("the default and a named instance share a service")
	}
}

func TestServiceInstallsSecondUnit(t *testing.T) {
	s := spec
	s.Sessions, s.Instance = true, "work"
	c := s.configFor("linux")
	unit, _ := c.Option["SystemdScript"].(string)
	if c.Name != "spanwire-station-sessions-work" || SessionsName("") != "spanwire-station-sessions" || c.Arguments[0] != "sessions" {
		t.Fatalf("%s %v", c.Name, c.Arguments)
	}
	if strings.Contains(unit, "KillMode=process") || !strings.Contains(unit, "Restart=on-failure\n") {
		t.Fatalf("unit:\n%s", unit)
	}
	// One session running out of memory must not stop every other session the supervisor holds.
	if !strings.Contains(unit, "OOMPolicy=continue\n") {
		t.Fatalf("the supervisor's unit stops all its sessions on one OOM kill:\n%s", unit)
	}
	plist, _ := s.configFor("darwin").Option["LaunchdConfig"].(string)
	if strings.Contains(plist, "AbandonProcessGroup") {
		t.Fatal("the supervisor's launchd agent abandons its processes")
	}
	renderLaunchd(t, plist)
}

// go test is not started by systemd or launchd: the station counts as started from a terminal.
func TestInteractive(t *testing.T) {
	if !Interactive() {
		t.Fatal("go test counts as run by the service manager")
	}
}
