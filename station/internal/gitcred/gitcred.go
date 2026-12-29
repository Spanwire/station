// Package gitcred gives git in a driven session the short-lived tokens of its tasks' repositories (station #205,
// Spanwire #576, ADR 0059), and never the machine's own login for those repositories.
//
// The station starts every driven process whose agent can carry one with a few environment variables: a git config
// include (GIT_CONFIG_COUNT, include.path) of a file that says nothing yet, the station's socket and the process's
// handle. When Spanwire hands the session a task's token, the station writes that file, which holds no secret: for
// the repository's host it empties git's credential helpers and extra headers and names `station git-credential`;
// the repository's ssh addresses go over https, and git uses no ssh at all. git then asks the station over the
// socket at each use, so a renewed token is taken over at once. The station answers only a process that descends
// from the session's own, and with nothing but quit where it has no token: git then fails instead of using another
// login. Once a session held a repository's token, its includes stay so until Spanwire removes the session, also when
// the task ends, its token runs out, its process is resumed or the station restarts (ADR 0109: fail closed; locks.go).
// The tokens are only in the station's memory. What git's configuration can't keep from the machine's login (a
// .netrc, a login in a pushurl) is in ADR 0059.
package gitcred

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/proc"
	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/wire"
)

// The environment of a driven process that can carry a token: the station's socket and the process's handle, which
// `station git-credential` asks with.
const (
	EnvSocket = "SPANWIRE_GIT_SOCKET"
	EnvHandle = "SPANWIRE_GIT_HANDLE"
)

var (
	hostRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?(:[0-9]{1,5})?$`)
	pathRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)+$`)
	userRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,200}$`)
	// a secret is one printable word: git's credential protocol is one line per value
	secretRe = regexp.MustCompile(`^[\x21-\x7e]{1,1000}$`)
	taskRe   = regexp.MustCompile(`^[A-Za-z0-9-]{1,100}$`)
)

// repo is a repository as git names it: its host and its path without .git.
type repo struct{ host, path string }

func repoOf(host, path string) repo {
	return repo{host: strings.ToLower(host), path: strings.TrimSuffix(strings.Trim(path, "/"), ".git")}
}

// id is the repository as GitHub tells repositories apart: by host and path in any letter case.
func (r repo) id() string { return r.host + "/" + strings.ToLower(r.path) }

// held is one task's token in one process's session.
type held struct {
	session string
	c       wire.RepositoryCredential
	r       repo
	expires time.Time
}

// process is what the station keeps of one driven process: the repositories its git may reach only with a task's
// token, from the first one it was given until it ends, and the tokens it holds now, by task.
type process struct {
	key    string
	locked map[string]repo
	tokens map[string]held
}

// Store holds the tokens of the driven sessions, in memory, by their process's handle.
type Store struct {
	key     []byte
	dir     string // the include files, one per process
	socket  string
	exe     string // the station's own program, which git runs as its helper
	now     func() time.Time
	started time.Time
	// Tree reads the machine's processes (proc.List).
	Tree func(ctx context.Context) (proc.Table, error)
	// Log, when set, says why a process was not started (Env).
	Log  *slog.Logger
	peer func(net.Conn) (int, error)

	mu    sync.Mutex
	procs map[string]*process // by handle
	pidOf func(procKey string) int
}

// SetPidOf says how to find the pid of the running process under a process key, 0 for none: only that process and
// its descendants are answered. Until it is set, nobody is.
func (s *Store) SetPidOf(f func(procKey string) int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pidOf = f
}

// New is the store of a station: key makes the handles (HMAC), dataDir holds the socket and the include files, exe
// is the station's program. It answers nobody before SetPidOf.
func New(key []byte, dataDir, exe string) *Store {
	return &Store{key: key, dir: filepath.Join(dataDir, "git"), socket: filepath.Join(dataDir, "git.sock"), exe: exe, now: time.Now, started: time.Now(),
		Tree: func(ctx context.Context) (proc.Table, error) { return proc.List(ctx, run.Exec{}) }, peer: peerPid, procs: map[string]*process{}}
}

// Handle is the handle of the process under key: the same after the station restarts.
func (s *Store) Handle(procKey string) string {
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte("git-credential:" + procKey))
	return hex.EncodeToString(m.Sum(nil))[:32]
}

// include is the file git includes for the process with handle h.
func (s *Store) include(h string) string {
	sum := sha256.Sum256([]byte(h))
	return filepath.Join(s.dir, hex.EncodeToString(sum[:8])+".gitconfig")
}

// Env is env with what the process under procKey, about to start, needs to carry a token: its include, added to the
// git config entries env has already (GIT_CONFIG_COUNT), the socket and its handle. The include says nothing until
// a token comes, so git works as before; that it is there says the process was started this way (Set).
//
// It fails, and the process must not start, when the station can't tell whether the session is locked or can't
// write the include: git skips an include that isn't there, so a locked session would run with the machine's login.
func (s *Store) Env(procKey string, env []string) ([]string, error) {
	h := s.Handle(procKey)
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.procs, h) // a new process under the key: what an earlier one held isn't its
	// A resumed session's process runs under the session's id: it is locked before it runs, as its session is.
	locked, err := s.lockedOf(procKey)
	if err == nil {
		include := emptyInclude
		if len(locked) > 0 {
			include = s.config(locked)
		}
		if werr := agent.WriteFile(s.include(h), []byte(include), 0o600); werr != nil {
			err = fmt.Errorf("the station can't write the session's git include: %w", werr)
		}
	}
	if err != nil {
		if s.Log != nil {
			s.Log.Error("driven session not started: its git could use the machine's login", "error", err)
		}
		return nil, err
	}
	out := WithGitConfig(env, [2]string{"include.path", s.include(h)})
	return append(out, EnvSocket+"="+s.socket, EnvHandle+"="+h), nil
}

// emptyInclude is the include of a process that never held a token.
const emptyInclude = "# Written by the Spanwire station for one driven session: it has no repository token (ADR 0059).\n"

// lockedLine marks a repository in an include, so a restarted station keeps it (Set).
const lockedLine = "# repository "

// WithGitConfig adds git config entries to env through GIT_CONFIG_COUNT, after those env or, without any there, the
// station's own environment has; a later GIT_CONFIG_COUNT in env wins, so it is the last one.
func WithGitConfig(env []string, pairs ...[2]string) []string {
	count := ""
	rest := make([]string, 0, len(env)+2*len(pairs)+1)
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "GIT_CONFIG_COUNT="); ok {
			count = v
			continue
		}
		rest = append(rest, kv)
	}
	if count == "" {
		count = os.Getenv("GIT_CONFIG_COUNT")
	}
	n, err := strconv.Atoi(count)
	if err != nil || n < 0 {
		n = 0
	}
	for _, p := range pairs {
		rest = append(rest, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", n, p[0]), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", n, p[1]))
		n++
	}
	return append(rest, fmt.Sprintf("GIT_CONFIG_COUNT=%d", n))
}

// Check refuses a credential that isn't one repository's: a host with a user, scheme or path, a path that isn't
// owner/name or leaves it, a secret that isn't one printable word, or one that has ended.
func Check(c wire.RepositoryCredential, now time.Time) (time.Time, error) {
	if !hostRe.MatchString(c.Host) {
		return time.Time{}, errors.New("its host is not a host")
	}
	if !pathOK(c.Path) {
		return time.Time{}, errors.New("its path is not one repository's")
	}
	if !userRe.MatchString(c.Username) || !secretRe.MatchString(c.Secret) {
		return time.Time{}, errors.New("its name or secret can't be given to git")
	}
	end, err := time.Parse(time.RFC3339, c.ExpiresAt)
	if err != nil {
		return time.Time{}, errors.New("it says no end")
	}
	if !end.After(now) {
		return time.Time{}, errors.New("it has ended")
	}
	return end, nil
}

// pathOK says whether path is one repository's owner/name, which leaves nowhere.
func pathOK(path string) bool {
	return pathRe.MatchString(path) && !strings.Contains("/"+path+"/", "/../") && !strings.Contains("/"+path+"/", "/./")
}

// ErrNotCarried: the session's process was started without what lets it carry a token.
var ErrNotCarried = errors.New("this session's process was started without a way for git to take a repository token; resume it on this station first")

// Set gives the session under procKey the token of task, in place of any it had for that task: its git uses it for
// c's repository from now on, and from now on until Spanwire removes the session, in this process and any that
// resumes it, it uses no other login for that repository that git's configuration can keep from it (ADR 0059).
func (s *Store) Set(procKey, sessionID, task string, c wire.RepositoryCredential) error {
	if !taskRe.MatchString(task) {
		return errors.New("it names no task")
	}
	end, err := Check(c, s.now())
	if err != nil {
		return err
	}
	h := s.Handle(procKey)
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.procs[h]
	if p == nil {
		data, err := os.ReadFile(s.include(h))
		if err != nil {
			// started without the include (by a station too old for tokens): its git would use the machine's login
			return ErrNotCarried
		}
		p = &process{key: procKey, locked: lockedIn(string(data)), tokens: map[string]held{}}
		s.procs[h] = p
	}
	r := repoOf(c.Host, c.Path)
	p.locked[r.id()] = r
	before, err := s.lockedOf(sessionID)
	if err != nil {
		return err
	}
	for id, l := range before {
		p.locked[id] = l
	}
	if err := s.lock(sessionID, p.locked); err != nil {
		return err
	}
	if err := agent.WriteFile(s.include(h), []byte(s.config(p.locked)), 0o600); err != nil {
		return err
	}
	p.tokens[task] = held{session: sessionID, c: c, r: r, expires: end}
	return nil
}

// lockedIn are the repositories an include names (a station before a restart wrote it).
func lockedIn(data string) map[string]repo {
	out := map[string]repo{}
	for _, line := range strings.Split(data, "\n") {
		if rest, ok := strings.CutPrefix(line, lockedLine); ok {
			if host, path, ok := strings.Cut(rest, " "); ok && hostRe.MatchString(host) && pathOK(path) {
				r := repoOf(host, path)
				out[r.id()] = r
			}
		}
	}
	return out
}

// Forget takes task's token from the session under procKey, if it is that session's: a session that went on after
// /clear in the same process keeps the one it was given since. git in the process still uses no other login for
// that repository: it gets none.
func (s *Store) Forget(procKey, sessionID, task string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := s.procs[s.Handle(procKey)]; p != nil {
		if cur, ok := p.tokens[task]; ok && (sessionID == "" || cur.session == sessionID) {
			delete(p.tokens, task)
		}
	}
}

// Done forgets the process under procKey, which ended: its tokens and its include go.
func (s *Store) Done(procKey string) {
	h := s.Handle(procKey)
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.procs, h)
	_ = os.Remove(s.include(h))
}

// Keep removes the includes of processes that ended while the station was away: every include from before the store
// was made but those of procKeys, the processes that may still run.
func (s *Store) Keep(procKeys []string) {
	keep := map[string]bool{}
	for _, k := range procKeys {
		keep[s.include(s.Handle(k))] = true
	}
	files, _ := filepath.Glob(filepath.Join(s.dir, "*.gitconfig"))
	for _, f := range files {
		if fi, err := os.Stat(f); err == nil && !keep[f] && fi.ModTime().Before(s.started) {
			_ = os.Remove(f)
		}
	}
}

// Repositories are the repositories the session under procKey holds a token for, by task, with when each ends.
func (s *Store) Repositories(procKey, sessionID string) []wire.SessionRepository {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.procs[s.Handle(procKey)]
	if p == nil {
		return nil
	}
	var out []wire.SessionRepository
	for task, cur := range p.tokens {
		if cur.session == sessionID && cur.expires.After(s.now()) {
			out = append(out, wire.SessionRepository{Task: task, Host: cur.c.Host, Path: cur.c.Path, ExpiresAt: cur.c.ExpiresAt})
		}
	}
	slices.SortFunc(out, func(a, b wire.SessionRepository) int { return strings.Compare(a.Task, b.Task) })
	return out
}

// Clear forgets every token: the station starts or stops. The includes stay, so the processes it takes over after a
// restart use no other login for their repositories until Spanwire gives their tokens again.
func (s *Store) Clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.procs = map[string]*process{}
}

// config is the include for a process with the locked repositories, which holds no secret. For each repository's
// host, git's credential helpers and extra headers are emptied and the station's named, with the path, so no login
// of the machine's, the person's or a working copy's own reaches that host. Each repository's https address is
// rewritten to itself, which beats a shorter rewrite of the person's to ssh; its ssh addresses go over https; and
// git uses no ssh at all, so its other forms (another letter case, no .git) fail instead of using the machine's key.
func (s *Store) config(locked map[string]repo) string {
	// "!" runs it through git's shell, which takes the quoted program: a path git would otherwise take for a helper's name
	helper := "!'" + strings.ReplaceAll(s.exe, "'", `'\''`) + "' git-credential"
	ids := slices.Sorted(maps.Keys(locked))
	var b strings.Builder
	b.WriteString("# Written by the Spanwire station for one driven session; it holds no secret (ADR 0059).\n")
	for _, id := range ids {
		fmt.Fprintf(&b, "%s%s %s\n", lockedLine, locked[id].host, locked[id].path)
	}
	hosts := map[string]bool{}
	for _, id := range ids {
		r := locked[id]
		if !hosts[r.host] {
			hosts[r.host] = true
			for _, scheme := range []string{"https://", "http://"} { // plain http gets no login at all
				fmt.Fprintf(&b, "[credential %q]\n\thelper =\n\thelper = %s\n\tuseHttpPath = true\n", scheme+r.host, quoteValue(helper))
				fmt.Fprintf(&b, "[http %q]\n\textraHeader =\n", scheme+r.host+"/")
			}
		}
		https := "https://" + r.host + "/" + r.path
		fmt.Fprintf(&b, "[url %q]\n\tinsteadOf = %s\n\tpushInsteadOf = %s\n", https, https, https)
		name := strings.Split(r.host, ":")[0]
		fmt.Fprintf(&b, "[url %q]\n\tinsteadOf = git@%s:%s.git\n\tinsteadOf = ssh://git@%s/%s.git\n", https+".git", name, r.path, name, r.path)
	}
	b.WriteString("[protocol \"ssh\"]\n\tallow = never\n")
	// a login written into a remote's address asks no helper; git 2.37 and later refuse it, but not in a pushurl
	b.WriteString("[transfer]\n\tcredentialsInUrl = die\n")
	return b.String()
}

// quoteValue quotes a git config value, so that its quotes and backslashes stay as they are.
func quoteValue(v string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(v) + `"`
}

// Ask is what `station git-credential get` asks the station: its handle, and the address git wants a login for.
type Ask struct {
	Handle   string `json:"handle"`
	Protocol string `json:"protocol"`
	Host     string `json:"host"`
	Path     string `json:"path"`
}

// Answer is the login the station gives, or none (both empty).
type Answer struct {
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
}

// answer is the login for a, asked by the process peer: a token of the process's while it lasts, for its own
// repository over https only, and only to a process that descends from the session's own: another process of the
// machine's user that read the handle gets nothing.
func (s *Store) answer(ctx context.Context, a Ask, peer int) Answer {
	s.mu.Lock()
	p := s.procs[a.Handle]
	var got *held
	key := ""
	if p != nil && a.Protocol == "https" {
		key = p.key
		want := repoOf(a.Host, a.Path).id()
		for _, cur := range p.tokens {
			if cur.r.id() == want && cur.expires.After(s.now()) {
				got = &cur
				break
			}
		}
	}
	pidOf := s.pidOf
	s.mu.Unlock()
	if got == nil || pidOf == nil || !s.descends(ctx, peer, pidOf(key)) {
		return Answer{}
	}
	return Answer{Username: got.c.Username, Password: got.c.Secret}
}

// descends says whether peer is root or one of its descendants.
func (s *Store) descends(ctx context.Context, peer, root int) bool {
	if peer <= 0 || root <= 0 {
		return false
	}
	t, err := s.Tree(ctx)
	return err == nil && t.Descends(peer, root)
}

// Listen serves the processes' git on the socket, in a folder only this user opens (0700, the socket 0600), until ctx
// ends; ready, when set, is told whether the socket opened. Each connection asks once, one JSON line, and gets one
// JSON line. Nothing it asks or answers is logged.
func (s *Store) Listen(ctx context.Context, log *slog.Logger, ready chan<- error) error {
	l, err := s.listen()
	if ready != nil {
		ready <- err
	}
	if err != nil {
		return err
	}
	go func() {
		<-ctx.Done()
		l.Close()
	}()
	for {
		c, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go s.serve(ctx, c, log)
	}
}

func (s *Store) serve(ctx context.Context, c net.Conn, log *slog.Logger) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	peer := 0 // answered with nothing
	if s.peer != nil {
		if pid, err := s.peer(c); err == nil {
			peer = pid
		}
	}
	line, err := bufio.NewReader(io.LimitReader(c, 8192)).ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return
	}
	var a Ask
	if json.Unmarshal(line, &a) != nil {
		return
	}
	got := s.answer(ctx, a, peer)
	if got.Password == "" && log != nil {
		log.Debug("git asked for a login the station gives no token for")
	}
	_ = json.NewEncoder(c).Encode(got)
}

// listen opens the socket, which only this user may use.
func (s *Store) listen() (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(s.socket), 0o700); err != nil {
		return nil, err
	}
	_ = os.Remove(s.socket)
	l, err := net.Listen("unix", s.socket)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(s.socket, 0o600); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

// Get is `station git-credential get`'s side: git's request on in (key=value lines), the station asked over the
// socket in the environment, git's answer on out. Without a token, or without the station, it says quit: git asks
// nobody else and prompts nobody, so the repository's host gets no other login (ADR 0109).
func Get(in io.Reader, out io.Writer, socket, handle string) error {
	got := ask(in, socket, handle)
	if got.Password == "" {
		_, err := io.WriteString(out, "quit=1\n")
		return err
	}
	_, err := fmt.Fprintf(out, "username=%s\npassword=%s\n", got.Username, got.Password)
	return err
}

// ask reads git's request and asks the station; nothing when either fails.
func ask(in io.Reader, socket, handle string) Answer {
	a := Ask{Handle: handle}
	sc := bufio.NewScanner(in)
	for sc.Scan() {
		k, v, _ := strings.Cut(sc.Text(), "=")
		switch k {
		case "protocol":
			a.Protocol = v
		case "host":
			a.Host = v
		case "path":
			a.Path = v
		}
	}
	if socket == "" || handle == "" {
		return Answer{}
	}
	c, err := net.DialTimeout("unix", socket, 5*time.Second)
	if err != nil {
		return Answer{}
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if err := json.NewEncoder(c).Encode(a); err != nil {
		return Answer{}
	}
	var got Answer
	if json.NewDecoder(c).Decode(&got) != nil {
		return Answer{}
	}
	return got
}
