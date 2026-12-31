// Package container runs driven sessions in containers of their own with rootless Podman (ADR 0065). Each session has one
// volume, which holds its clone and its conversation, and one container at a time over it, of the same name; nothing of
// the machine's is mounted. The station stays outside: what the session writes is never run on the machine, and read
// there only through the package confined.
package container

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Spanwire/cli/station/internal/agent"
	"github.com/Spanwire/cli/station/internal/confined"
	"github.com/Spanwire/cli/station/internal/run"
	"github.com/Spanwire/cli/station/internal/wire"
)

// The limits a session's container gets: its memory when the configuration names none, and its processes.
const (
	DefaultMemory = "8g"
	processes     = "4096"
)

// How long preparing a session's volume (its clone) and each other call of Podman may take. A start has 2 minutes in all.
var (
	PrepareTimeout = 90 * time.Second
	CallTimeout    = 30 * time.Second
)

// label marks the station's images and volumes.
const label = "app.spanwire.session"

// Podman runs the sessions' containers.
type Podman struct {
	Command string // podman, absolute
	Memory  string // the most memory of one session's container, as podman --memory takes it; "" DefaultMemory
	// DataDir is the station's data folder, where the owner's Claude token is (TokenPath).
	DataDir string
	Run     run.Runner
	Log     *slog.Logger
	Host    Host

	mu    sync.Mutex
	state state
	err   error         // why it isn't ready, in stateFailed
	done  chan struct{} // closed when the preparing under way ended
	// tokens are the Claude tokens of sessions' starters, by container (Spanwire #721): in memory only.
	tokens map[string]string
}

// Host is the machine and the user the station runs as.
type Host struct {
	OS  string // runtime.GOOS
	UID int
}

type state int

const (
	stateNew state = iota
	statePreparing
	stateReady
	stateFailed
)

// ErrPreparing refuses a start while the image is being built.
var ErrPreparing = fmt.Errorf("%w: the image sessions' containers run is still being built on this station; try again in a few minutes", agent.ErrRefused)

// ReadyWait is how long a start waits for the station to look whether it can start containers. That takes a moment;
// building the image, which only the first start after an update meets, takes longer and goes on in the background.
var ReadyWait = 10 * time.Second

// Ready says whether a session's container can start now. It looks again after a failure, so that a start finds what
// the person put right; a session never runs on the machine instead.
func (p *Podman) Ready(ctx context.Context) error {
	p.mu.Lock()
	if p.state == stateReady {
		p.mu.Unlock()
		return nil
	}
	if p.state != statePreparing {
		p.state, p.done = statePreparing, make(chan struct{})
		go p.prepare()
	}
	done := p.done
	p.mu.Unlock()
	select {
	case <-done:
	case <-time.After(ReadyWait):
		return ErrPreparing
	case <-ctx.Done():
		return ctx.Err()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state == stateFailed {
		return fmt.Errorf("%w: sessions run in containers on this station, which it can't start now: %v", agent.ErrRefused, p.err)
	}
	return nil
}

func (p *Podman) prepare() {
	ctx, cancel := context.WithTimeout(context.Background(), BuildTimeout)
	defer cancel()
	err := p.Ensure(ctx, nil)
	p.mu.Lock()
	defer p.mu.Unlock()
	defer close(p.done)
	if p.state, p.err = stateReady, err; err != nil {
		p.state = stateFailed
		p.Log.Error("driven sessions: containers can't start, so no new session can", "error", agent.Redact(run.Output(err)))
		return
	}
	p.Log.Info("driven sessions run in containers", "image", Image())
}

// failed has the next start prepare again: what Podman said may be a missing image.
func (p *Podman) failed(err error) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state == stateReady {
		p.state = stateNew
	}
	return errors.New(agent.Redact(run.Output(err)))
}

// Source is what a new session's volume begins with.
type Source struct {
	Origin string `json:"origin"` // the repository to clone; "" none
	Branch string `json:"branch"` // its branch, when the remote has it
	Name   string `json:"name"`   // the person's, for the session's commits
	Email  string `json:"email"`
}

// Create makes a new session's volume and has a container prepare it. Nothing is left of one that fails.
func (p *Podman) Create(ctx context.Context, s Source) (agent.Container, error) {
	var none agent.Container
	if s.Origin != "" {
		var err error
		if s.Origin, err = reachable(s.Origin); err != nil {
			return none, err
		}
	}
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	c := agent.Container{Name: confined.VolumePrefix + hex.EncodeToString(id)}
	if _, err := p.podman(ctx, CallTimeout, nil, "volume", "create", "--label", label, c.Name); err != nil {
		return none, fmt.Errorf("a volume for the session: %w", p.failed(err))
	}
	if err := p.fill(ctx, &c, s); err != nil {
		if derr := p.Destroy(context.WithoutCancel(ctx), c); derr != nil {
			p.Log.Error("driven session not started: its volume is left", "volume", c.Name, "error", derr)
		}
		return none, err
	}
	return c, nil
}

func (p *Podman) fill(ctx context.Context, c *agent.Container, s Source) error {
	out, err := p.podman(ctx, CallTimeout, nil, "volume", "inspect", "--format", "{{.Mountpoint}}", c.Name)
	if err != nil {
		return fmt.Errorf("the session's volume: %w", p.failed(err))
	}
	c.Data = strings.TrimSpace(string(out))
	if root, _, ok := confined.Volume(filepath.Join(c.Data, "claude")); !ok || root != c.Data {
		return fmt.Errorf("the session's volume is at %q, which the station doesn't know as one", c.Data)
	}
	in, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if _, err := p.podman(ctx, PrepareTimeout, in, p.args(c.Name, ownAddress, nil, "/opt/spanwire/prepare.js")...); err != nil {
		if s.Origin != "" {
			return fmt.Errorf("cloning %s into the session's container (it has no login of the machine's, so only a public repository can be cloned at the start): %w", s.Origin, p.failed(err))
		}
		return fmt.Errorf("preparing the session's container: %w", p.failed(err))
	}
	return nil
}

// ownAddress gives the container addresses of its own. Left alone, pasta gives it the machine's, and then the machine itself
// (a Spanwire server on it, say) can't be reached: its address leads back into the container. The addresses are of
// blocks no network uses (RFC 5737, RFC 3849).
const ownAddress = "--network=pasta:--address,192.0.2.100,--netmask,24,--gateway,192.0.2.2,--address,2001:db8::100"

// args are podman's arguments that run command in c's container: as the station's user without any privilege, on a
// read-only system, with nothing of the machine's but the session's volume. env are names only: podman takes their values
// from its own environment, so none is in a command line. network is its network option.
func (p *Podman) args(name, network string, env []string, command ...string) []string {
	memory := p.Memory
	if memory == "" {
		memory = DefaultMemory
	}
	out := []string{"run", "--interactive", "--rm", "--replace", "--name", name, "--label", label, "--pull=never", "--init",
		"--userns=keep-id:uid=1000,gid=1000", "--cap-drop=all", "--security-opt=no-new-privileges",
		"--read-only", "--read-only-tmpfs=false", "--tmpfs=/run/spanwire:rw,mode=1777,size=1m", "--tmpfs=/var/tmp:rw,mode=1777",
		"--memory=" + memory, "--memory-swap=" + memory, "--pids-limit=" + processes, "--volume=" + name + ":/session"}
	for _, e := range env {
		out = append(out, "--env="+e)
	}
	return append(append(out, network, Image()), command...)
}

// Contain is how the ACP runner starts command with env in c's container (acprunner.Config.Contain), with the owner's
// Claude token.
func (p *Podman) Contain(c agent.Container, command, env []string) (argv, environ []string, err error) {
	token, err := p.claudeToken(c)
	if err != nil {
		return nil, nil, refused(err)
	}
	env = append(append([]string{}, env...), TokenEnv+"="+token)
	names := make([]string, 0, len(env))
	for _, e := range env {
		name, _, _ := strings.Cut(e, "=")
		names = append(names, name)
	}
	return append([]string{p.Command}, p.args(c.Name, ownAddress, names, command...)...), append(env, userEnv()...), nil
}

// End removes c's container, if one is left: a podman that was killed leaves it running.
func (p *Podman) End(ctx context.Context, c agent.Container) error {
	_, err := p.podman(ctx, CallTimeout, nil, "rm", "--force", "--ignore", "--time=0", c.Name)
	return err
}

// Destroy removes c's container and its volume, with everything the session kept.
func (p *Podman) Destroy(ctx context.Context, c agent.Container) error {
	p.Keep(c.Name, "")
	if err := p.End(ctx, c); err != nil {
		return err
	}
	_, err := p.podman(ctx, CallTimeout, nil, "volume", "rm", "--force", c.Name)
	return err
}

// Give hands git in c's running container a task's repository token (ADR 0059), over stdin into the container's memory.
func (p *Podman) Give(ctx context.Context, c agent.Container, task string, r wire.RepositoryCredential) error {
	return p.token(ctx, c, "set", struct {
		Task string `json:"task"`
		wire.RepositoryCredential
	}{task, r})
}

// Take takes task's token away again.
func (p *Podman) Take(ctx context.Context, c agent.Container, task string) error {
	return p.token(ctx, c, "forget", map[string]string{"task": task})
}

func (p *Podman) token(ctx context.Context, c agent.Container, action string, v any) error {
	in, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = p.podman(ctx, CallTimeout, in, "exec", "--interactive", c.Name, "/opt/spanwire/git-token.js", action)
	return err
}

func (p *Podman) podman(ctx context.Context, timeout time.Duration, stdin []byte, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	c := run.Cmd{Name: p.Command, Args: args, Dir: "/", Env: userEnv()}
	if stdin != nil {
		c.Stdin = bytes.NewReader(stdin)
	}
	return p.Run.Run(ctx, c)
}

// userEnv is what rootless Podman needs and a service may lack: the user's runtime folder.
func userEnv() []string {
	if os.Getenv("XDG_RUNTIME_DIR") != "" {
		return nil
	}
	dir := filepath.Join("/run/user", strconv.Itoa(os.Getuid()))
	if _, err := os.Stat(dir); err != nil {
		return nil
	}
	return []string{"XDG_RUNTIME_DIR=" + dir}
}

// MinPodman is the oldest major version of Podman the station runs sessions with.
const MinPodman = 5

// Check says why this machine can't run sessions in containers, nil when it can.
func (p *Podman) Check(ctx context.Context) error {
	if p.Host.OS != "linux" {
		return errors.New("sessions run in containers on Linux only so far")
	}
	if p.Host.UID == 0 {
		return errors.New("this station runs as root; sessions run in containers only under a user of their own, whose Podman is rootless")
	}
	out, err := p.podman(ctx, CallTimeout, nil, "info", "--format", "json")
	if err != nil {
		return fmt.Errorf("podman info: %s", run.Output(err))
	}
	var info struct {
		Host struct {
			CgroupControllers []string `json:"cgroupControllers"`
			Security          struct {
				Rootless bool `json:"rootless"`
			} `json:"security"`
		} `json:"host"`
		Version struct {
			Version string `json:"Version"`
		} `json:"version"`
	}
	if err := json.Unmarshal(out, &info); err != nil {
		return fmt.Errorf("podman info: %w", err)
	}
	major, _, _ := strings.Cut(info.Version.Version, ".")
	if n, err := strconv.Atoi(major); err != nil || n < MinPodman {
		return fmt.Errorf("Podman %s is too old: sessions' containers need Podman %d or newer", info.Version.Version, MinPodman)
	}
	if !info.Host.Security.Rootless {
		return errors.New("Podman doesn't run rootless here")
	}
	for _, c := range []string{"memory", "pids"} {
		if !strings.Contains(" "+strings.Join(info.Host.CgroupControllers, " ")+" ", " "+c+" ") {
			return fmt.Errorf("Podman can't limit %s for this user: systemd doesn't delegate that cgroup controller to it", c)
		}
	}
	return nil
}
