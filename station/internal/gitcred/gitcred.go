// Package gitcred gives git in a driven session the short-lived token of its task's repository (station #205,
// Spanwire #576, ADR 0059), for that repository only, instead of the machine's own login.
//
// The station starts every driven process whose agent can carry one with a few environment variables: a git config
// include (GIT_CONFIG_COUNT, include.path) of a file that doesn't exist yet, the station's socket and the process's
// handle. When Spanwire hands the session a token, the station writes that file, which holds no secret: for
// https://host/path alone it empties git's list of credential helpers and names `station git-credential`, and has
// the repository's ssh addresses use https. git then asks the station over the socket, by the handle, at each use, so
// a renewed token is taken over at once while the session runs. The token is only in the station's memory; it goes
// when the session's process ends, when Spanwire takes it away, and when the station stops.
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
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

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
)

// held is the token of one process's session.
type held struct {
	session string
	c       wire.RepositoryCredential
	expires time.Time
}

// Store holds the tokens of the driven sessions, in memory, by their process's handle.
type Store struct {
	key    []byte
	dir    string // the include files, one per process that holds a token
	socket string
	exe    string // the station's own program, which git runs as its helper
	now    func() time.Time

	mu   sync.Mutex
	held map[string]held
}

// New is the store of a station: key makes the handles (HMAC), dataDir holds the socket and the include files, exe
// is the station's program.
func New(key []byte, dataDir, exe string) *Store {
	return &Store{key: key, dir: filepath.Join(dataDir, "git"), socket: filepath.Join(dataDir, "git.sock"), exe: exe, now: time.Now, held: map[string]held{}}
}

// Handle is the handle of the process under key: the same after the station restarts, which nobody can work out
// without the station's own key.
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

// Env is env with what the process under procKey needs to carry a token: its include, added to the git config entries
// env has already (GIT_CONFIG_COUNT), the socket and its handle. The include holds nothing until a token comes, so
// git works as before; that it is there says the process was started this way (Set).
func (s *Store) Env(procKey string, env []string) []string {
	h := s.Handle(procKey)
	if err := os.MkdirAll(s.dir, 0o700); err == nil {
		_ = writeFile(s.include(h), emptyInclude)
	}
	out := WithGitConfig(env, [2]string{"include.path", s.include(h)})
	return append(out, EnvSocket+"="+s.socket, EnvHandle+"="+h)
}

// emptyInclude is the include of a process without a token.
const emptyInclude = "# Written by the Spanwire station for one driven session: it has no repository token now (ADR 0059).\n"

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
	if !pathRe.MatchString(c.Path) || strings.Contains("/"+c.Path+"/", "/../") || strings.Contains("/"+c.Path+"/", "/./") {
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

// ErrNotCarried: the session's process was started without what lets it carry a token.
var ErrNotCarried = errors.New("this session's process was started without a way for git to take a repository token; resume it on this station first")

// Set gives the session under procKey the credential c, in place of any it had: its git uses it for c's repository
// from now on. It writes the process's include file, which holds no secret.
func (s *Store) Set(procKey, sessionID string, c wire.RepositoryCredential) error {
	end, err := Check(c, s.now())
	if err != nil {
		return err
	}
	h := s.Handle(procKey)
	if _, err := os.Stat(s.include(h)); err != nil {
		// started without the include (by a station too old for tokens, before it was updated): its git would use
		// the machine's own login
		return ErrNotCarried
	}
	if err := writeFile(s.include(h), s.config(c)); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.held[h] = held{session: sessionID, c: c, expires: end}
	return nil
}

// Forget takes the token from the session under procKey, if it is that session's: a session that went on after
// /clear in the same process keeps the one it was given since. Its git works as before.
func (s *Store) Forget(procKey, sessionID string) {
	h := s.Handle(procKey)
	s.mu.Lock()
	defer s.mu.Unlock()
	if cur, ok := s.held[h]; ok && (sessionID == "" || cur.session == sessionID) {
		delete(s.held, h)
		_ = writeFile(s.include(h), emptyInclude)
	}
}

// Done forgets the process under procKey, which ended: its token and its include go.
func (s *Store) Done(procKey string) {
	h := s.Handle(procKey)
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.held, h)
	_ = os.Remove(s.include(h))
}

// Repository says which repository the session under procKey has a token for, and until when; nil for none.
func (s *Store) Repository(procKey, sessionID string) *wire.SessionRepository {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.held[s.Handle(procKey)]
	if !ok || cur.session != sessionID || !cur.expires.After(s.now()) {
		return nil
	}
	return &wire.SessionRepository{Host: cur.c.Host, Path: cur.c.Path, ExpiresAt: cur.c.ExpiresAt}
}

// Clear forgets every token and empties every include file: the station starts or stops. The processes it takes over
// after a restart keep their includes, so Spanwire can give them their tokens again.
func (s *Store) Clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.held = map[string]held{}
	files, _ := filepath.Glob(filepath.Join(s.dir, "*.gitconfig"))
	for _, f := range files {
		_ = writeFile(f, emptyInclude)
	}
}

// config is the include file for c: for its repository's https address with and without .git, git's helpers are
// emptied and the station's named, and the repository's ssh addresses go over https, so the machine's own login
// (its helpers, its ssh key) isn't used for that repository. Nothing in it is secret.
func (s *Store) config(c wire.RepositoryCredential) string {
	bare := strings.TrimSuffix(c.Path, ".git")
	// "!" runs it through git's shell, which takes the quoted program: a path git would otherwise take for a helper's name
	helper := "!'" + strings.ReplaceAll(s.exe, "'", `'\''`) + "' git-credential"
	var b strings.Builder
	b.WriteString("# Written by the Spanwire station for one driven session; it holds no secret (ADR 0059).\n")
	for _, p := range []string{bare + ".git", bare} {
		fmt.Fprintf(&b, "[credential %q]\n\thelper =\n\thelper = %s\n\tuseHttpPath = true\n", "https://"+c.Host+"/"+p, quoteValue(helper))
	}
	host := strings.Split(c.Host, ":")[0]
	fmt.Fprintf(&b, "[url %q]\n\tinsteadOf = git@%s:%s.git\n\tinsteadOf = ssh://git@%s/%s.git\n", "https://"+c.Host+"/"+bare+".git", host, bare, host, bare)
	return b.String()
}

// quoteValue quotes a git config value, so that its quotes and backslashes stay as they are.
func quoteValue(v string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(v) + `"`
}

// writeFile writes data to path, readable by this user only, replacing what was there at once.
func writeFile(path, data string) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".gitconfig-*")
	if err != nil {
		return err
	}
	if _, err := tmp.WriteString(data); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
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

// answer is the login for a: the process's token, while it lasts, for its own repository over https only.
func (s *Store) answer(a Ask) Answer {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.held[a.Handle]
	if !ok || a.Protocol != "https" || a.Host != cur.c.Host || !cur.expires.After(s.now()) {
		return Answer{}
	}
	if strings.TrimSuffix(strings.Trim(a.Path, "/"), ".git") != strings.TrimSuffix(cur.c.Path, ".git") {
		return Answer{}
	}
	return Answer{Username: cur.c.Username, Password: cur.c.Secret}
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
		go s.serve(c, log)
	}
}

func (s *Store) serve(c net.Conn, log *slog.Logger) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	line, err := bufio.NewReader(io.LimitReader(c, 8192)).ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return
	}
	var a Ask
	if json.Unmarshal(line, &a) != nil {
		return
	}
	got := s.answer(a)
	if got.Password == "" && log != nil {
		log.Debug("git asked for a login the station has no token for")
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
// socket in the environment, git's answer on out. Without a token it answers nothing, and git goes on without a login
// (it has no other helper for this repository).
func Get(in io.Reader, out io.Writer, socket, handle string) error {
	if socket == "" || handle == "" {
		return nil
	}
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
	c, err := net.DialTimeout("unix", socket, 5*time.Second)
	if err != nil {
		return nil // the station is away: no login, as without a token
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if err := json.NewEncoder(c).Encode(a); err != nil {
		return nil
	}
	var got Answer
	if json.NewDecoder(c).Decode(&got) != nil || got.Password == "" {
		return nil
	}
	_, err = fmt.Fprintf(out, "username=%s\npassword=%s\n", got.Username, got.Password)
	return err
}
