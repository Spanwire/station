// Package service installs the station as a service of the system (kardianos/service, ADR 0005):
// a systemd unit on Linux (a user unit when not installed by root) and a launchd agent on macOS.
package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/kardianos/service"
)

// BaseName is the default instance's service: spanwire-station.service, or the launchd label spanwire-station.
const BaseName = "spanwire-station"

// Name is the service of the instance name: BaseName for the default instance (""), spanwire-station-<name>
// for a named one, both as the systemd unit and as the launchd label.
func Name(instance string) string {
	if instance == "" {
		return BaseName
	}
	return BaseName + "-" + instance
}

// SessionsName is the instance's second service, the supervisor of its driven sessions (`station sessions`):
// spanwire-station-sessions or spanwire-station-sessions-<name>.
func SessionsName(instance string) string {
	if instance == "" {
		return BaseName + "-sessions"
	}
	return BaseName + "-sessions-" + instance
}

// Spec is what the service runs.
type Spec struct {
	Sessions   bool   // the supervisor of driven sessions (SessionsName), not the station
	Executable string // the station binary; its PATH name (e.g. /opt/homebrew/bin/station), so upgrades keep working
	Instance   string // the instance's name; "" for the default instance
	ConfigPath string
	Home       string
	Path       string // PATH for the service
	Root       bool   // installed by root: a system unit; otherwise a user unit or agent
}

// Check refuses what can't work: on macOS the station must be a launchd agent of the user who uses claude,
// and an agent installed with sudo would run as root, which has no Claude Code login and no sessions.
func (s Spec) Check(goos string) error {
	if goos == "darwin" && s.Root {
		return errors.New("on macOS, run station install as the user who uses claude, without sudo: the station runs in that user's session")
	}
	return nil
}

func (s Spec) config() *service.Config { return s.configFor(runtime.GOOS) }

// systemdUnit is the unit the station installs on Linux (kardianos/service's template syntax).
//   - TimeoutStopSec: on stop the station finishes the command it is carrying out (at most 2 min) and posts
//     its result (at most 20 s), so systemd must not kill it before.
//   - KillMode=process: stopping or restarting the station must not take the Claude Code sessions it started
//     with it; they belong to Claude Code, not to the station.
//   - RestartSec=5 instead of the template's 120: a station that crashed is back within seconds.
//   - Output goes to the journal (journalctl -u spanwire-station).
const systemdUnit = `[Unit]
Description={{Description}}
ConditionFileIsExecutable={{Path | cmdEscape}}
After=network-online.target
Wants=network-online.target
StartLimitIntervalSec=60
StartLimitBurst=10

[Service]
ExecStart={{Path | cmdEscape}}{{range Arguments}} {{. | cmd}}{{end}}
Restart=always
RestartSec=5
TimeoutStopSec=150
KillMode=process
{{range EnvVars}}{{.}}
{{end}}
[Install]
WantedBy=%s
`

// sessionsUnit is the supervisor's unit. Unlike the station's, stopping it ends the driven sessions it holds
// (nothing else could reach them); it restarts only after a failure, so a station upgrade does not restart it.
//   - OOMPolicy=continue: the sessions and everything they run (test suites, browsers) share this unit's
//     cgroup. With systemd's default (stop), the kernel's OOM killer taking one process stopped the whole
//     unit and with it every session; now only the killed process is gone.
const sessionsUnit = `[Unit]
Description={{Description}}
ConditionFileIsExecutable={{Path | cmdEscape}}

[Service]
ExecStart={{Path | cmdEscape}}{{range Arguments}} {{. | cmd}}{{end}}
Restart=on-failure
RestartSec=5
TimeoutStopSec=30
OOMPolicy=continue
{{range EnvVars}}{{.}}
{{end}}
[Install]
WantedBy=%s
`

// launchdPlist is the agent the station installs on macOS (kardianos/service's template syntax, its own
// template plus two keys):
//   - AbandonProcessGroup: when the station stops or restarts, launchd must not kill the Claude Code sessions
//     it started; they belong to Claude Code, not to the station (systemd: KillMode=process).
//   - ExitTimeOut: on stop the station finishes the command it is carrying out (at most 2 min) and posts its
//     result (at most 20 s); launchd's default of 20 s would kill it before (systemd: TimeoutStopSec).
const launchdPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>AbandonProcessGroup</key>
	<true/>
	<key>Disabled</key>
	<false/>
	{{if EnvVars}}<key>EnvironmentVariables</key>
	<dict>
{{range EnvVars}}{{.}}
{{end}}	</dict>
	{{end}}<key>ExitTimeOut</key>
	<integer>150</integer>
	<key>KeepAlive</key>
	<{{KeepAlive}}/>
	<key>Label</key>
	<string>{{Name | html}}</string>
	<key>ProgramArguments</key>
	<array>
		<string>{{Path | html}}</string>
{{range Arguments}}		<string>{{. | html}}</string>
{{end}}	</array>
	<key>RunAtLoad</key>
	<{{RunAtLoad}}/>
	{{if StandardErrorPath}}<key>StandardErrorPath</key>
	<string>{{StandardErrorPath | html}}</string>
	{{end}}{{if StandardOutPath}}<key>StandardOutPath</key>
	<string>{{StandardOutPath | html}}</string>
	{{end}}</dict>
</plist>
`

func (s Spec) configFor(goos string) *service.Config {
	opts := service.KeyValue{"Restart": "always", "KeepAlive": true, "RunAtLoad": true}
	switch goos {
	case "darwin":
		opts["UserService"] = true // a launchd agent in the user's session, where `claude` is logged in
		opts["LogOutput"] = true
		opts["LaunchdConfig"] = launchdPlist
		if s.Sessions { // the supervisor's processes end with it
			opts["LaunchdConfig"] = strings.Replace(launchdPlist, "\t<key>AbandonProcessGroup</key>\n\t<true/>\n", "", 1)
		}
	case "linux":
		target := "multi-user.target"
		if !s.Root {
			opts["UserService"] = true
			target = "default.target" // a user unit has no multi-user.target
		}
		opts["SystemdScript"] = fmt.Sprintf(systemdUnit, target)
		if s.Sessions {
			opts["SystemdScript"] = fmt.Sprintf(sessionsUnit, target)
		}
	}
	env := map[string]string{}
	if s.Home != "" {
		env["HOME"] = s.Home
	}
	if s.Path != "" {
		env["PATH"] = s.Path
	}
	display, args := "Spanwire Station", []string{"run", "--config", s.ConfigPath}
	if s.Instance != "" {
		display += " (" + s.Instance + ")"
		args = []string{"run", "--name", s.Instance, "--config", s.ConfigPath}
	}
	name, description := Name(s.Instance), "Lets Spanwire start, wake, watch and stop the Claude Code sessions on this machine."
	if s.Sessions {
		name, description = SessionsName(s.Instance), "Holds the Claude Code sessions Spanwire drives on this machine, across station restarts."
		display += " sessions"
		args[0] = "sessions"
	}
	return &service.Config{
		Name:        name,
		DisplayName: display,
		Description: description,
		Executable:  s.Executable,
		Arguments:   args,
		Option:      opts,
		EnvVars:     env,
	}
}

type program struct {
	run    func(ctx context.Context) error
	cancel context.CancelFunc
	done   chan struct{}
	mu     sync.Mutex
}

func (p *program) Start(service.Service) error {
	ctx, cancel := context.WithCancel(context.Background())
	p.mu.Lock()
	p.cancel, p.done = cancel, make(chan struct{})
	p.mu.Unlock()
	go func() {
		defer close(p.done)
		if err := p.run(ctx); err != nil {
			fmt.Fprintln(os.Stderr, "station:", err)
			os.Exit(1)
		}
	}()
	return nil
}

func (p *program) Stop(service.Service) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cancel != nil {
		p.cancel()
		<-p.done
	}
	return nil
}

// Run runs fn under the service manager, or in the foreground when started from a terminal; either way
// it returns when the manager stops the service or the process gets SIGINT or SIGTERM.
func Run(spec Spec, fn func(ctx context.Context) error) error {
	s, err := service.New(&program{run: fn}, spec.config())
	if err != nil {
		return err
	}
	return s.Run()
}

// Interactive reports whether the station was started from a terminal, not by the service manager.
func Interactive() bool { return service.Interactive() }

// Install registers the service, replacing an earlier registration, and starts it.
func Install(spec Spec) error {
	if err := spec.Check(runtime.GOOS); err != nil {
		return err
	}
	s, err := service.New(&program{}, spec.config())
	if err != nil {
		return err
	}
	if st, err := s.Status(); err == nil && st != service.StatusUnknown {
		_ = s.Stop()
		if err := s.Uninstall(); err != nil {
			return fmt.Errorf("removing the earlier service: %w", err)
		}
	}
	if err := s.Install(); err != nil {
		return err
	}
	return s.Start()
}

// Uninstall stops and removes the service.
func Uninstall(spec Spec) error {
	s, err := service.New(&program{}, spec.config())
	if err != nil {
		return err
	}
	_ = s.Stop()
	if err := s.Uninstall(); err != nil && !errors.Is(err, service.ErrNotInstalled) {
		return err
	}
	return nil
}

// Status says whether the service is installed and running.
func Status(spec Spec) string {
	s, err := service.New(&program{}, spec.config())
	if err != nil {
		return "unknown (" + err.Error() + ")"
	}
	st, err := s.Status()
	switch {
	case errors.Is(err, service.ErrNotInstalled):
		return "not installed"
	case err != nil:
		return "unknown (" + err.Error() + ")"
	case st == service.StatusRunning:
		return "running"
	case st == service.StatusStopped:
		return "stopped"
	}
	return "unknown"
}

// Executable is the path to register: the name the station was called by, found on PATH and kept as a link
// (Homebrew's /opt/homebrew/bin/station survives upgrades; the Cellar path behind it does not).
func Executable() (string, error) {
	if p, err := exec.LookPath(os.Args[0]); err == nil {
		if abs, err := filepath.Abs(p); err == nil && !strings.Contains(abs, string(filepath.Separator)+"go-build") {
			return abs, nil
		}
	}
	return os.Executable()
}
