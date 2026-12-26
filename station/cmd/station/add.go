package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/service"
	"github.com/Spanwire/station/station/internal/wire"
)

// station add <ssh host> adds a station to another machine (ADR 0051). It runs the person's own ssh program, and on
// the other machine only what a person would type there: the package manager or the released archive, then that
// machine's station install, which pairs on the person's terminal. It never sees a credential and never uses sudo.

var (
	// addExtraPath is where programs often are that a command over ssh has not on its PATH; tests replace it.
	addExtraPath = "$HOME/.local/bin:/opt/homebrew/bin:/home/linuxbrew/.linuxbrew/bin:/usr/local/bin"
	// addUnitDir holds the units of a station that runs as root; tests replace it.
	addUnitDir = "/etc/systemd/system"
	// addPause is between two looks at whether the services run; tests replace it.
	addPause = 3 * time.Second
)

// sshFailed is ssh's exit code for its own errors, a connection that broke among them.
const sshFailed = 255

// probeScript only reads. Its arguments are the folders install is given; it answers in key=value lines.
const probeScript = `say() { echo "spanwire.$1=$2"; }
say home "$HOME"
os=$(uname -s); say os "$os"
say arch "$(uname -m)"
uid=$(id -u); say uid "$uid"
user=$(id -un); say user "$user"
for tool in station claude brew apt-get curl; do
  if command -v "$tool" >/dev/null 2>&1; then say has "$tool"; fi
done
if command -v station >/dev/null 2>&1; then
  say version "$(station version)"
  station list | while read -r name rest; do say station "$name"; done
fi
if command -v claude >/dev/null 2>&1; then
  if claude auth status >/dev/null 2>&1; then say signedin yes; else say signedin no; fi
fi
if [ "$os" = Linux ]; then
  if [ "$uid" = 0 ]; then
    systemctl show-environment >/dev/null 2>&1 && say services yes
  else
    systemctl --user show-environment >/dev/null 2>&1 && say services yes
    case $(loginctl show-user "$user" -p Linger 2>/dev/null) in *=yes) say linger yes ;; esac
    for unit in "$UNITS"/spanwire-station*.service; do
      if [ -e "$unit" ]; then say rootstation yes; fi
    done
  fi
elif [ "$os" = Darwin ]; then
  launchctl print "gui/$uid" >/dev/null 2>&1 && say services yes
fi
for dir; do
  case $dir in "~") full=$HOME ;; "~/"*) full=$HOME/${dir#??} ;; *) full=$dir ;; esac
  [ -d "$full" ] || say missing "$dir"
done
exit 0`

// aptScript is what https://docs.spanwire.app/stations/install/ says, run as root.
const aptScript = `set -eu
install -d -m 755 /etc/apt/keyrings
curl -fsSL -o /etc/apt/keyrings/spanwire.gpg https://apt.spanwire.app/spanwire-archive-keyring.gpg
chmod 644 /etc/apt/keyrings/spanwire.gpg
echo "deb [signed-by=/etc/apt/keyrings/spanwire.gpg] https://apt.spanwire.app stable main" > /etc/apt/sources.list.d/spanwire.list
apt-get update
apt-get install -y spanwire-station`

const brewScript = `brew install spanwire/tap/station`

// archiveScript installs the latest release's archive for this system, without root, once its checksum matches. $1 is
// linux or darwin, $2 amd64 or arm64.
const archiveScript = `set -eu
base=https://github.com/Spanwire/station/releases/latest/download
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
curl -fsSL -o "$tmp/checksums.txt" "$base/checksums.txt"
line=$(grep "  station_.*_$1_$2[.]tar[.]gz$" "$tmp/checksums.txt" | head -n 1)
[ -n "$line" ] || { echo "the release has no build for $1 $2" >&2; exit 1; }
sum=${line%% *}
file=${line##* }
curl -fsSL -o "$tmp/$file" "$base/$file"
if command -v sha256sum >/dev/null 2>&1; then got=$(sha256sum "$tmp/$file"); else got=$(shasum -a 256 "$tmp/$file"); fi
[ "${got%% *}" = "$sum" ] || { echo "the checksum of $file does not match: nothing was installed" >&2; exit 1; }
tar -xzf "$tmp/$file" -C "$tmp" station
mkdir -p "$HOME/.local/bin"
cp "$tmp/station" "$HOME/.local/bin/station.new"
chmod 755 "$HOME/.local/bin/station.new"
mv "$HOME/.local/bin/station.new" "$HOME/.local/bin/station"`

// quote makes s one word of a POSIX shell. ssh hands the other machine one line for its login shell, so every value
// goes through here; what a shell could read differently inside the quotes is refused before (plain).
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// plain refuses what can't be passed on unchanged: control characters, and the backslash, which some login shells
// read inside quotes.
func plain(what, s string) error {
	if strings.ContainsFunc(s, unicode.IsControl) || strings.Contains(s, `\`) {
		return fmt.Errorf("%s has a control character or a backslash, which can't be passed over ssh unchanged", what)
	}
	return nil
}

// remoteCommand is script with args as sh runs it on the other machine.
func remoteCommand(script string, args ...string) string {
	words := []string{"sh", "-c", quote(`PATH="$PATH:` + addExtraPath + `"; export PATH; UNITS="` + addUnitDir + `"` + "\n" + script), "spanwire-add"}
	for _, a := range args {
		words = append(words, quote(a))
	}
	return strings.Join(words, " ")
}

// overSSH runs script on host. With a terminal, the person answers what it asks there.
func overSSH(host string, terminal io.Reader, out, errOut io.Writer, script string, args ...string) error {
	sshArgs := []string{"--", host, remoteCommand(script, args...)}
	if terminal != nil {
		sshArgs = append([]string{"-t"}, sshArgs...)
	}
	_, err := run.Exec{}.Run(context.Background(), run.Cmd{Name: "ssh", Args: sshArgs, Stdin: terminal, Out: out, ErrOut: errOut})
	return err
}

// lost says whether err is ssh's own, not the remote command's.
func lost(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == sshFailed
}

// probed is what the other machine said about itself.
type probed map[string][]string

func (p probed) get(key string) string {
	if v := p[key]; len(v) > 0 {
		return v[0]
	}
	return ""
}

func (p probed) has(key, value string) bool { return slices.Contains(p[key], value) }

func probe(host string, folders []string) (probed, error) {
	var out bytes.Buffer
	if err := overSSH(host, nil, &out, os.Stderr, probeScript, folders...); err != nil {
		return nil, fmt.Errorf("looking at %s over ssh failed, so nothing was changed there: %w", host, err)
	}
	p := probed{}
	for _, line := range strings.Split(out.String(), "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "spanwire."); ok {
			k, v, _ := strings.Cut(rest, "=")
			p[k] = append(p[k], strings.Map(func(r rune) rune {
				if unshowable(r) {
					return -1
				}
				return r
			}, v))
		}
	}
	return p, nil
}

// releaseArch names the release's build for what uname says, "" when there is none.
func releaseArch(machine string) string {
	switch machine {
	case "x86_64", "amd64":
		return "amd64"
	case "aarch64", "arm64":
		return "arm64"
	}
	return ""
}

// unsupported is why host can't get a station, nil when it can. Nothing was changed when it says why.
func unsupported(host string, p probed) error {
	sys, uid := p.get("os"), p.get("uid")
	switch {
	case sys != "Linux" && sys != "Darwin":
		return fmt.Errorf("%s runs %q; a station runs on Linux and macOS only. Nothing was changed", host, sys)
	case releaseArch(p.get("arch")) == "":
		return fmt.Errorf("%s has the architecture %q; the station is built for amd64 and arm64 only. Nothing was changed", host, p.get("arch"))
	case sys == "Darwin" && uid == "0":
		return fmt.Errorf("on macOS a station runs as the user who uses claude: connect to %s as that user, not as root. Nothing was changed", host)
	case sys == "Darwin" && !p.has("services", "yes"):
		return fmt.Errorf("the station on a Mac starts with its user's login: get that user signed in at the Mac %s once, then run this again. Nothing was changed", host)
	case !p.has("services", "yes"):
		return fmt.Errorf("%s has no systemd this user can use, which the station's service needs. Nothing was changed", host)
	case !p.has("has", "claude"):
		return fmt.Errorf("claude (Claude Code) isn't on %s, or not on the PATH of a command over ssh: install it there and sign in (run claude once), "+
			"then run this again. Nothing was changed", host)
	}
	return nil
}

// installer is the script that brings the station program to the machine, its arguments and what it does.
func installer(p probed) (script string, args []string, note string, err error) {
	sys := strings.ToLower(p.get("os"))
	switch {
	case sys == "darwin" && p.has("has", "brew"):
		return brewScript, nil, "installs the station with Homebrew", nil
	case !p.has("has", "curl"):
		return "", nil, "", errors.New("curl isn't on the other machine, and the download needs it: install curl there. Nothing was changed")
	case sys == "linux" && p.get("uid") == "0" && p.has("has", "apt-get"):
		return aptScript, nil, "installs the station from Spanwire's apt repository", nil
	}
	note = "installs the latest release into ~/.local/bin, after checking its checksum. It does not update itself"
	if sys == "linux" && p.has("has", "apt-get") {
		note += "; for updates through apt, install the package there as root first (https://docs.spanwire.app/stations/install/)"
	}
	return archiveScript, []string{sys, releaseArch(p.get("arch"))}, note, nil
}

// readLine reads up to the end of one line and no further: what follows on the terminal is for ssh.
func readLine(in io.Reader) string {
	var line []byte
	b := make([]byte, 1)
	for {
		n, err := in.Read(b)
		if n > 0 && b[0] != '\n' {
			line = append(line, b[0])
		}
		if (n > 0 && b[0] == '\n') || err != nil {
			return strings.ToLower(strings.TrimSpace(string(line)))
		}
	}
}

func indent(s string) string { return "    " + strings.ReplaceAll(s, "\n", "\n    ") }

const addUsage = "usage: station add <ssh host> [--name <name>] [--start-dir <folder>] [--root <folder>]… [--boundary connected|presence|local] [--url <spanwire url>] [--allow-http]"

func stationAdd(args []string, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("add", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	name := fs.String("name", "", "")
	startDir := fs.String("start-dir", "", "")
	url := fs.String("url", "", "")
	boundary := fs.String("boundary", "", "")
	allowHTTP := fs.Bool("allow-http", false, "")
	var roots stringList
	fs.Var(&roots, "root", "")
	// The host comes first, as ssh and the issue write it; flag stops at it, so the rest is parsed again.
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("%w\n%s", err, addUsage)
	}
	if fs.NArg() == 0 {
		return errors.New(addUsage)
	}
	host := fs.Arg(0)
	if err := fs.Parse(fs.Args()[1:]); err != nil {
		return fmt.Errorf("%w\n%s", err, addUsage)
	}
	if fs.NArg() != 0 {
		return errors.New(addUsage)
	}
	if host == "" || strings.HasPrefix(host, "-") || strings.ContainsFunc(host, func(r rune) bool { return unicode.IsSpace(r) || unshowable(r) }) {
		return fmt.Errorf("%q is not an ssh host: it must not start with - or hold spaces", host)
	}
	if err := config.CheckName(*name); err != nil {
		return err
	}
	if b := wire.Boundary(*boundary); b != "" && b != wire.Connected && b != wire.PresenceOnly && b != wire.Local {
		return fmt.Errorf("--boundary is connected, presence or local, not %q", *boundary)
	}
	for _, v := range append([]string{*startDir, *url}, roots...) {
		if err := plain(fmt.Sprintf("%q", v), v); err != nil {
			return err
		}
	}
	if inSession() {
		return errors.New("station add can't run inside a session the station started: the person runs it in a terminal of their own")
	}
	if !stdinTerminal() {
		return errors.New("station add asks before it changes anything and pairs on your terminal: run it in a terminal")
	}

	fmt.Fprintf(out, "Looking at %s (this only reads)…\n", host)
	folders := slices.Clone([]string(roots))
	if *startDir != "" {
		folders = append(folders, *startDir)
	}
	p, err := probe(host, folders)
	if err != nil {
		return err
	}
	if err := unsupported(host, p); err != nil {
		return err
	}
	if missing := p.get("missing"); missing != "" {
		return fmt.Errorf("%s has no folder %s (put ~ in quotes, so that your own shell leaves it alone). Nothing was changed", host, missing)
	}

	listed := *name
	if listed == "" {
		listed = "(default)"
	}
	exists := p.has("station", listed)
	installArgs := []string{}
	add := func(flag, value string) {
		if value != "" {
			installArgs = append(installArgs, flag, value)
		}
	}
	// A station that is there keeps what it has for everything not given (station install does).
	address := *url
	if !exists && wire.Boundary(*boundary) != wire.Local {
		if address == "" {
			if mine, err := config.Load(config.PathFor(root(), home(), ""), home()); err == nil {
				address = mine.URL
			}
		}
		if address == "" {
			return errors.New("give Spanwire's address with --url: this machine has no station to take it from. Nothing was changed")
		}
	}
	if !exists && *startDir == "" {
		return errors.New("give the folder new sessions start in on that machine with --start-dir (in quotes, e.g. '~/work'). Nothing was changed")
	}
	// ~ is the other machine's home; install expands it for --root only.
	far := func(dir string) string {
		if dir == "~" || strings.HasPrefix(dir, "~/") {
			return p.get("home") + dir[1:]
		}
		return dir
	}
	add("--name", *name)
	add("--url", address)
	add("--boundary", *boundary)
	add("--start-dir", far(*startDir))
	for _, r := range roots {
		add("--root", far(r))
	}
	if *allowHTTP {
		installArgs = append(installArgs, "--allow-http")
	}

	var get, getNote string
	var getArgs []string
	if !p.has("has", "station") {
		if get, getArgs, getNote, err = installer(p); err != nil {
			return err
		}
	}
	linger := p.get("os") == "Linux" && p.get("uid") != "0" && !p.has("linger", "yes")
	user := p.get("user")

	fmt.Fprintf(out, "\n%s: %s %s, signed in as %s. The station runs as this user.\n", host, p.get("os"), p.get("arch"), user)
	if exists {
		fmt.Fprintf(out, "%s already has this station, version %s. Going on installs it again; its version stays.\n", host, p.get("version"))
	} else if len(p["station"]) > 0 {
		fmt.Fprintf(out, "%s has other stations (%s), version %s. This adds one more.\n", host, strings.Join(p["station"], ", "), p.get("version"))
	}
	if p.has("rootstation", "yes") {
		fmt.Fprintf(out, "%s also has a station that runs as root. This adds one for %s.\n", host, user)
	}
	fmt.Fprintf(out, "\nThese run on %s:\n", host)
	if get != "" {
		fmt.Fprintf(out, "\n  # %s\n%s\n", getNote, indent(get))
		if len(getArgs) > 0 {
			fmt.Fprintf(out, "    # with: %s\n", strings.Join(getArgs, " "))
		}
	}
	shown := []string{"station", "install"}
	for _, a := range installArgs {
		if strings.ContainsAny(a, " '\"$;&|()<>*?") {
			a = quote(a)
		}
		shown = append(shown, a)
	}
	fmt.Fprintf(out, "\n  # sets up the station and its service, and pairs it: you approve it in Spanwire\n    %s\n", strings.Join(shown, " "))
	if linger {
		fmt.Fprintf(out, "\n  # keeps the station running after you log out\n    loginctl enable-linger %s\n", user)
	}
	fmt.Fprintf(out, "\n  # says whether the services run\n    station status%s\n\nRun these on %s? [y/N] ", nameFlag(*name), host)
	if a := readLine(in); a != "y" && a != "yes" {
		return errors.New("not confirmed: nothing was changed on " + host)
	}

	done := []string{}
	// failed says what is left after a step that did not end well. The remote output is on the terminal already.
	failed := func(step string, err error) error {
		if len(done) > 0 {
			fmt.Fprintf(out, "\nDone on %s: %s.\n", host, strings.Join(done, ", "))
		}
		what := step + " failed on " + host
		if lost(err) {
			what = "the ssh connection to " + host + " failed during " + step
		}
		return fmt.Errorf("%s (%w); run the same command again to go on: it looks at what is there first", what, err)
	}
	if get != "" {
		if err := overSSH(host, nil, out, out, get, getArgs...); err != nil {
			return failed("installing the station program", err)
		}
		done = append(done, "the station program")
	}
	// The terminal goes to ssh itself, so that install there can ask who approved the pairing.
	var said bytes.Buffer
	both := io.MultiWriter(out, &said) // one writer for both, so that they are not written at once
	if err := overSSH(host, in, both, both, `exec station install "$@"`, installArgs...); err != nil {
		return failed("station install", err)
	}
	done = append(done, "the station's configuration and service")
	if linger {
		if err := overSSH(host, nil, out, out, `loginctl enable-linger "$1"`, user); err != nil {
			if lost(err) {
				return failed("loginctl enable-linger", err)
			}
			fmt.Fprintf(out, "\nThe station stops when %s logs out. That needs root; run this on %s:\n    sudo loginctl enable-linger %s\n", user, host, user)
		}
	}
	status, err := waitRunning(host, *name)
	if err != nil {
		return failed("station status", err)
	}
	fmt.Fprint(out, "\n"+status)

	switch {
	case !running(status, *name):
		return fmt.Errorf("the station's services on %s don't run: look at its log there (journalctl --user -u %s on Linux)", host, service.Name(*name))
	case strings.Contains(said.String(), "warning: Spanwire did not take"):
		return fmt.Errorf("the station is installed on %s but Spanwire did not take its first report (see above); it keeps trying", host)
	case wire.Boundary(*boundary) == wire.Local:
		fmt.Fprintf(out, "The station on %s runs. Its boundary is local, so it never connects.\n", host)
	default:
		fmt.Fprintf(out, "The station on %s is online; Spanwire's Stations page shows it.\n", host)
	}
	if p.has("signedin", "yes") {
		fmt.Fprintf(out, "Claude Code is on %s and signed in.\n", host)
	} else {
		fmt.Fprintf(out, "Claude Code is on %s but not signed in: run `ssh -t %s claude`, sign in there, and sessions can start.\n", host, host)
	}
	return nil
}

func nameFlag(name string) string {
	if name == "" {
		return ""
	}
	return " --name " + name
}

// running says whether station status named both services as running.
func running(status, name string) bool {
	return strings.Contains(status, service.Name(name)+": running") && strings.Contains(status, service.SessionsName(name)+": running")
}

// waitRunning asks station status on host until both services run, a few times.
func waitRunning(host, name string) (string, error) {
	args := []string{}
	if name != "" {
		args = []string{"--name", name}
	}
	for attempt := 1; ; attempt++ {
		time.Sleep(addPause) // a service that fails at once has ended by now
		var out bytes.Buffer
		if err := overSSH(host, nil, &out, os.Stderr, `exec station status "$@"`, args...); err != nil {
			return "", err
		}
		if running(out.String(), name) || attempt == 5 {
			return out.String(), nil
		}
	}
}
