// Package selfupdate has the package manager that installed the station update it when Spanwire asks (ADR 0047). The
// station fetches, checks and swaps nothing itself, and Spanwire names nothing: no version, address, package or command.
package selfupdate

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/wire"
)

// The station's package, as Homebrew's tap and the apt repository call it.
const (
	brewPackage = "spanwire/tap/station"
	debPackage  = "spanwire-station"
)

// System is the machine a station runs on. Dpkg and AptGet are Debian's own programs when empty.
type System struct {
	GOOS   string
	Root   bool
	Runner run.Runner
	Dpkg   string
	AptGet string
}

// Manager is the package manager that installed the station: what it runs, in order, or why it can't update it.
type Manager struct {
	By    wire.Updates
	Why   string // why By is wire.UpdatesNone
	steps []run.Cmd
}

// brewPath is a program of Homebrew's package station: its prefix, then the Cellar (a formula) or the Caskroom (a cask,
// which releases are).
var brewPath = regexp.MustCompile(`^(/.+)/(?:Cellar|Caskroom)/station/[^/]+/`)

// findTimeout bounds asking dpkg.
const findTimeout = 10 * time.Second

// Find works out the package manager from where the program really lies, its links resolved: Homebrew's folder, or a
// file of the Debian package. Its programs are taken from their own fixed places, not from PATH.
func Find(ctx context.Context, program string, sys System) Manager {
	path, err := filepath.EvalSymlinks(program)
	if err != nil {
		return Manager{Why: "its program file can't be found: " + err.Error()}
	}
	if m := brewPath.FindStringSubmatch(path); m != nil {
		return homebrew(filepath.Join(m[1], "bin", "brew"), sys.Root)
	}
	if sys.GOOS == "linux" {
		return aptGet(ctx, path, sys)
	}
	return Manager{Why: notPackaged}
}

const notPackaged = "it was not installed with Homebrew or apt, so no package manager can update it"

func homebrew(brew string, root bool) Manager {
	if root {
		return Manager{Why: "it runs as root, and Homebrew refuses to run as root"}
	}
	if !executable(brew) {
		return Manager{Why: "Homebrew isn't at " + brew}
	}
	env := []string{"HOMEBREW_NO_AUTO_UPDATE=1", "HOMEBREW_NO_ASK=1", "HOMEBREW_NO_INSTALL_CLEANUP=1", "HOMEBREW_NO_INSTALLED_DEPENDENTS_CHECK=1",
		"HOMEBREW_NO_ENV_HINTS=1", "HOMEBREW_NO_COLOR=1", "HOMEBREW_NO_EMOJI=1"}
	return Manager{By: wire.UpdatesHomebrew, steps: []run.Cmd{
		{Name: brew, Args: []string{"update"}, Env: env},
		{Name: brew, Args: []string{"upgrade", brewPackage}, Env: env},
	}}
}

// aptGet is apt when the program at path is the Debian package's and the station may install packages.
func aptGet(ctx context.Context, path string, sys System) Manager {
	dpkg, apt := or(sys.Dpkg, "/usr/bin/dpkg"), or(sys.AptGet, "/usr/bin/apt-get")
	if !executable(dpkg) || !executable(apt) {
		return Manager{Why: notPackaged}
	}
	ctx, cancel := context.WithTimeout(ctx, findTimeout)
	defer cancel()
	out, err := sys.Runner.Run(ctx, run.Cmd{Name: dpkg, Args: []string{"-S", path}, Env: []string{"LC_ALL=C"}})
	if err != nil || !strings.HasPrefix(string(out), debPackage+": ") {
		return Manager{Why: notPackaged}
	}
	if !sys.Root {
		return Manager{Why: "it was installed with apt, which only root may run, and the station doesn't run as root"}
	}
	// needrestart, which apt calls, would restart this very station (and other services) in the middle of the update. A
	// configuration file the administrator changed stays as it is, unasked: with nobody to answer, dpkg would stop halfway.
	env := []string{"LC_ALL=C", "DEBIAN_FRONTEND=noninteractive", "NEEDRESTART_SUSPEND=1", "NEEDRESTART_MODE=l"}
	return Manager{By: wire.UpdatesApt, steps: []run.Cmd{
		{Name: apt, Args: []string{"update"}, Env: env},
		{Name: apt, Args: []string{"install", "--only-upgrade", "-y", "-o", "Dpkg::Options::=--force-confdef", "-o", "Dpkg::Options::=--force-confold", debPackage}, Env: env},
	}}
}

func or(s, otherwise string) string {
	if s != "" {
		return s
	}
	return otherwise
}

func executable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0
}
