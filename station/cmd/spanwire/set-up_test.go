package main

// The set-up key half of install (Spanwire/spanwire#483): with a key and no token, install asks Spanwire for its
// own station and token instead of pairing. The fake Spanwire here answers set-up calls from a queue, takes
// snapshots and presence reports as the install fixture does, and records what the set-up calls carried.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Spanwire/cli/station/internal/config"
	"github.com/Spanwire/cli/station/internal/wire"
)

const (
	setUpTestKey   = "swset_key_not_a_real_one_0123456789"
	setUpTestToken = "sta_3kQ9vX2mL7pR0tN5wZ8cB1yH4jF6dS9gA2eU7iO0rTq"
	setUpNewToken  = "sta_9zX2cVbNm1QwErTyUiOpAsDfGhJkL0oI8uYtReWqZ1xC"
)

// setUpFixture is an install fixture whose fake Spanwire answers set-up calls from a queue.
type setUpFixture struct {
	args      []string
	cfgPath   string
	root      string
	startDir  string
	setUps    atomic.Int32
	snapshots atomic.Int32
	// refuseToken, when set, makes the fake Spanwire refuse (401) a snapshot that carries this token.
	refuseToken atomic.Pointer[string]

	mu       sync.Mutex
	answers  []func(http.ResponseWriter, *http.Request)
	requests []wire.SetUpRequest
	// onSetUp runs when a set-up call arrives, before the answer, to check what the disk holds then.
	onSetUp func()
}

func newSetUpFixture(t *testing.T) *setUpFixture {
	t.Helper()
	asRoot, inside := root, inSession
	root = func() bool { return false }      // the data dir under HOME, never a shared /var/lib
	inSession = func() bool { return false } // the tests may run in a session a station started
	t.Cleanup(func() { root, inSession = asRoot, inside })
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SPANWIRE_STATION_TOKEN", "")
	t.Setenv(setUpKeyEnv, "")
	dir := t.TempDir()
	claudeScript := filepath.Join(dir, "claude")
	if err := os.WriteFile(claudeScript, []byte("#!/bin/sh\necho '[]'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	f := &setUpFixture{cfgPath: filepath.Join(t.TempDir(), "station.json"), startDir: t.TempDir()}
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == wire.PathSetUp:
			f.handleSetUp(w, r)
		case r.Method == http.MethodPost && r.URL.Path == wire.PathSnapshot:
			if rt := f.refuseToken.Load(); rt != nil && r.Header.Get("Authorization") == "Bearer "+*rt {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			f.snapshots.Add(1)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == wire.PathPresence:
			f.snapshots.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(hub.Close)
	rootDir, _ := filepath.EvalSymlinks(t.TempDir()) // as the approved set keeps it
	f.root = rootDir
	f.args = []string{"--url", hub.URL, "--start-dir", f.startDir, "--claude", claudeScript, "--config", f.cfgPath,
		"--root", f.root, "--runner", "stream-json", "--node", "no-such-node", "--no-slash-commands"}
	return f
}

// with appends arguments to the fixture's install arguments.
func (f *setUpFixture) with(extra ...string) []string {
	args := append([]string{}, f.args...)
	return append(args, extra...)
}

func (f *setUpFixture) handleSetUp(w http.ResponseWriter, r *http.Request) {
	f.setUps.Add(1)
	var req wire.SetUpRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.requests = append(f.requests, req)
	var answer func(http.ResponseWriter, *http.Request)
	if len(f.answers) > 0 {
		answer, f.answers[0] = f.answers[0], nil
		f.answers = f.answers[1:]
	} else {
		// An unqueued call is refused outright: a test that forgot its answer fails fast instead of retrying.
		answer = func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(wire.SetUpRefused{Error: "the test queued no answer for this set-up call"})
		}
	}
	f.mu.Unlock()
	if f.onSetUp != nil {
		f.onSetUp()
	}
	answer(w, r)
}

// answer queues what the fake Spanwire answers a set-up call: a status and a body (nil answers with nothing).
func (f *setUpFixture) answer(status int, body any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers = append(f.answers, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if body != nil {
			_ = json.NewEncoder(w).Encode(body)
		}
	})
}

// answerLimited queues a 429 with a Retry-After header, in seconds.
func (f *setUpFixture) answerLimited(retryAfterSeconds string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers = append(f.answers, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", retryAfterSeconds)
		w.WriteHeader(http.StatusTooManyRequests)
	})
}

// answerLost queues an answer that is lost: the connection drops before Spanwire says anything.
func (f *setUpFixture) answerLost() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers = append(f.answers, func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "no hijack", http.StatusInternalServerError)
			return
		}
		conn, _, err := hj.Hijack()
		if err == nil {
			conn.Close()
		}
	})
}

// requests returns what the set-up calls carried, in order.
func (f *setUpFixture) requestsSent() []wire.SetUpRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]wire.SetUpRequest{}, f.requests...)
}

// The first install with a set-up key: Spanwire adds the station, the token goes into the configuration, and the
// install secret is made and saved before the call goes out. The key and the secret are in no output.
func TestSetUp_FirstInstall(t *testing.T) {
	services := useFakeServices(t)
	f := newSetUpFixture(t)
	t.Setenv(setUpKeyEnv, setUpTestKey)
	f.answer(http.StatusOK, wire.SetUpResult{Status: wire.SetUpAdded, Token: setUpTestToken, Name: "build-01"})
	var out strings.Builder
	if err := install(f.with("--station-name", "build-01"), &out); err != nil {
		t.Fatalf("install: %v\n%s", err, out.String())
	}
	if f.setUps.Load() != 1 {
		t.Fatalf("set-up called %d times, want 1", f.setUps.Load())
	}
	reqs := f.requestsSent()
	req := reqs[0]
	if !strings.HasPrefix(req.InstallSecret, "swinst_") {
		t.Fatalf("install secret %q: want swinst_ plus random bytes", req.InstallSecret)
	}
	if req.StationName != "build-01" || req.Name != "default" || req.StartDir != f.startDir {
		t.Fatalf("request %+v, want the station name, the installation and the start dir", req)
	}
	cfg, err := config.Load(f.cfgPath, os.Getenv("HOME"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Token != setUpTestToken {
		t.Fatalf("token %q: want the one Spanwire answered with", cfg.Token)
	}
	if !strings.Contains(out.String(), "added") || !strings.Contains(out.String(), "build-01") {
		t.Fatalf("output does not say the station was added:\n%s", out.String())
	}
	if strings.Contains(out.String(), setUpTestKey) || strings.Contains(out.String(), req.InstallSecret) {
		t.Fatalf("the key or the secret is in the output:\n%s", out.String())
	}
	if data, err := os.ReadFile(f.cfgPath); err != nil || strings.Contains(string(data), setUpTestKey) || strings.Contains(string(data), req.InstallSecret) {
		t.Fatalf("the key or the secret is in the configuration: %v", err)
	}
	if len(services.installed) != 2 {
		t.Fatalf("installed %+v, want the station and the supervisor", services.installed)
	}
	if f.snapshots.Load() != 1 {
		t.Fatalf("Spanwire got %d snapshots, want 1", f.snapshots.Load())
	}
}

// Installing again keeps the token: Spanwire is not called for set-up while the kept token works.
func TestSetUp_SecondInstallKeepsTheToken(t *testing.T) {
	useFakeServices(t)
	f := newSetUpFixture(t)
	t.Setenv(setUpKeyEnv, setUpTestKey)
	f.answer(http.StatusOK, wire.SetUpResult{Status: wire.SetUpAdded, Token: setUpTestToken, Name: "build-01"})
	var out strings.Builder
	if err := install(f.with("--station-name", "build-01"), &out); err != nil {
		t.Fatalf("first install: %v\n%s", err, out.String())
	}
	out.Reset()
	if err := install(f.with("--station-name", "build-01"), &out); err != nil {
		t.Fatalf("second install: %v\n%s", err, out.String())
	}
	if f.setUps.Load() != 1 {
		t.Fatalf("set-up called %d times, want 1: the kept token works, Spanwire is not asked", f.setUps.Load())
	}
	cfg, err := config.Load(f.cfgPath, os.Getenv("HOME"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Token != setUpTestToken {
		t.Fatalf("token %q: want the kept one", cfg.Token)
	}
}

// A kept token Spanwire refuses (401) is answered with the set-up key: the station is set up again, the new token
// is saved, and the same secret proves the station is its own.
func TestSetUp_KeptTokenRefusedSetsUpAgain(t *testing.T) {
	useFakeServices(t)
	f := newSetUpFixture(t)
	t.Setenv(setUpKeyEnv, setUpTestKey)
	f.answer(http.StatusOK, wire.SetUpResult{Status: wire.SetUpAdded, Token: setUpTestToken, Name: "build-01"})
	var out strings.Builder
	if err := install(f.with("--station-name", "build-01"), &out); err != nil {
		t.Fatalf("first install: %v\n%s", err, out.String())
	}
	// the token is revoked in Spanwire: the station's next snapshot is refused
	refused := setUpTestToken
	f.refuseToken.Store(&refused)
	f.answer(http.StatusOK, wire.SetUpResult{Status: wire.SetUpRenewed, Token: setUpNewToken, Name: "build-01"})
	out.Reset()
	if err := install(f.with("--station-name", "build-01"), &out); err != nil {
		t.Fatalf("second install: %v\n%s", err, out.String())
	}
	if f.setUps.Load() != 2 {
		t.Fatalf("set-up called %d times, want 2", f.setUps.Load())
	}
	reqs := f.requestsSent()
	if reqs[1].InstallSecret != reqs[0].InstallSecret {
		t.Fatalf("the second set-up carries a different secret: %q then %q", reqs[0].InstallSecret, reqs[1].InstallSecret)
	}
	cfg, err := config.Load(f.cfgPath, os.Getenv("HOME"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Token != setUpNewToken {
		t.Fatalf("token %q: want the renewed one", cfg.Token)
	}
	if !strings.Contains(out.String(), "renewed") || !strings.Contains(out.String(), "build-01") {
		t.Fatalf("output does not say the station was renewed:\n%s", out.String())
	}
	if strings.Contains(out.String(), setUpTestKey) || strings.Contains(out.String(), reqs[0].InstallSecret) {
		t.Fatalf("the key or the secret is in the output:\n%s", out.String())
	}
}

// A 409 (the name is taken) installs nothing: the hub's error text is what the person reads, and the call is not
// sent again.
func TestSetUp_NameTakenInstallsNothing(t *testing.T) {
	services := useFakeServices(t)
	f := newSetUpFixture(t)
	t.Setenv(setUpKeyEnv, setUpTestKey)
	f.answer(http.StatusConflict, wire.SetUpRefused{Error: "the station name build-01 is taken in Spanwire"})
	var out strings.Builder
	err := install(f.with("--station-name", "build-01"), &out)
	if err == nil || !strings.Contains(err.Error(), "the station name build-01 is taken") {
		t.Fatalf("err %v, want the hub's error text", err)
	}
	if strings.Contains(err.Error(), setUpTestKey) {
		t.Fatalf("the key is in the error: %v", err)
	}
	if f.setUps.Load() != 1 {
		t.Fatalf("set-up called %d times, want 1: a refusal is not sent again", f.setUps.Load())
	}
	if _, err := os.Stat(f.cfgPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the configuration was saved anyway: %v", err)
	}
	// the secret was written before the call and stays: the next attempt proves the station is its own again
	if _, err := os.Stat(installSecretPath(f.cfgPath)); err != nil {
		t.Fatalf("the install secret is gone: %v", err)
	}
	if len(services.installed) != 0 {
		t.Fatalf("installed %+v, want nothing", services.installed)
	}
}

// A lost answer or a server error is asked again with the same secret, a few times, with a growing pause.
func TestSetUp_LostAnswerKeepsTheSameSecret(t *testing.T) {
	useFakeServices(t)
	f := newSetUpFixture(t)
	t.Setenv(setUpKeyEnv, setUpTestKey)
	waits := fakeWait(t)
	f.answerLost()                                // the first answer is lost: the connection drops
	f.answer(http.StatusInternalServerError, nil) // the second is a server error
	f.answer(http.StatusOK, wire.SetUpResult{Status: wire.SetUpAdded, Token: setUpTestToken, Name: "build-01"})
	var out strings.Builder
	if err := install(f.with("--station-name", "build-01"), &out); err != nil {
		t.Fatalf("install: %v\n%s", err, out.String())
	}
	if f.setUps.Load() != 3 {
		t.Fatalf("set-up called %d times, want 3", f.setUps.Load())
	}
	reqs := f.requestsSent()
	for i, req := range reqs {
		if req.InstallSecret != reqs[0].InstallSecret {
			t.Fatalf("attempt %d carries a different secret: %q then %q", i, reqs[0].InstallSecret, req.InstallSecret)
		}
	}
	if len(*waits) != 2 || (*waits)[0] != 2*time.Second || (*waits)[1] != 4*time.Second {
		t.Fatalf("waits %v, want the growing pause", *waits)
	}
	data, err := os.ReadFile(installSecretPath(f.cfgPath))
	if err != nil || strings.TrimSpace(string(data)) != reqs[0].InstallSecret {
		t.Fatalf("the secret on disk is not the one sent: %q %v", string(data), err)
	}
}

// 429 waits out Retry-After and asks again.
func TestSetUp_LimitedWaitsOutRetryAfter(t *testing.T) {
	useFakeServices(t)
	f := newSetUpFixture(t)
	t.Setenv(setUpKeyEnv, setUpTestKey)
	waits := fakeWait(t)
	f.answerLimited("7")
	f.answer(http.StatusOK, wire.SetUpResult{Status: wire.SetUpAdded, Token: setUpTestToken, Name: "build-01"})
	var out strings.Builder
	if err := install(f.with("--station-name", "build-01"), &out); err != nil {
		t.Fatalf("install: %v\n%s", err, out.String())
	}
	if f.setUps.Load() != 2 {
		t.Fatalf("set-up called %d times, want 2", f.setUps.Load())
	}
	if len(*waits) != 1 || (*waits)[0] != 7*time.Second {
		t.Fatalf("waits %v, want the Retry-After", *waits)
	}
}

// Limits that outlast install's ten minutes of waiting stop the install: nothing is saved.
func TestSetUp_GivesUpOnLimits(t *testing.T) {
	useFakeServices(t)
	f := newSetUpFixture(t)
	t.Setenv(setUpKeyEnv, setUpTestKey)
	waits := fakeWait(t)
	f.answerLimited("480") // eight minutes, twice: the second wait would pass install's ten minutes
	f.answerLimited("480")
	var out strings.Builder
	err := install(f.with("--station-name", "build-01"), &out)
	if err == nil || !strings.Contains(err.Error(), "still limiting") {
		t.Fatalf("err %v, want the limits outlasted", err)
	}
	if f.setUps.Load() != 2 {
		t.Fatalf("set-up called %d times, want 2", f.setUps.Load())
	}
	if len(*waits) != 1 || (*waits)[0] != 8*time.Minute {
		t.Fatalf("waits %v, want the first Retry-After", *waits)
	}
	if _, err := os.Stat(f.cfgPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the configuration was saved anyway: %v", err)
	}
}

// Ctrl-C while install waits says so in plain words, and nothing is saved.
func TestSetUp_StoppedWhileWaiting(t *testing.T) {
	useFakeServices(t)
	f := newSetUpFixture(t)
	t.Setenv(setUpKeyEnv, setUpTestKey)
	old := pairWait
	pairWait = func(context.Context, time.Duration) error { return context.Canceled }
	t.Cleanup(func() { pairWait = old })
	f.answerLimited("7")
	var out strings.Builder
	err := install(f.with("--station-name", "build-01"), &out)
	if err == nil || !strings.Contains(err.Error(), "set-up stopped; nothing was installed") {
		t.Fatalf("err %v, want the set-up stopped", err)
	}
	if _, err := os.Stat(f.cfgPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the configuration was saved anyway: %v", err)
	}
}

// The set-up key beside a token is refused before anything is sent, be it SPANWIRE_STATION_TOKEN or --token.
func TestSetUp_KeyWithTokenIsRefused(t *testing.T) {
	useFakeServices(t)
	f := newSetUpFixture(t)
	t.Setenv(setUpKeyEnv, setUpTestKey)
	t.Setenv("SPANWIRE_STATION_TOKEN", "sta_0123456789abcdef")
	var out strings.Builder
	err := install(f.args, &out)
	if err == nil || !strings.Contains(err.Error(), "not both") {
		t.Fatalf("err %v, want the key and the token refused together", err)
	}
	if f.setUps.Load() != 0 {
		t.Fatal("Spanwire was called anyway")
	}
	if _, err := os.Stat(f.cfgPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the configuration was saved anyway: %v", err)
	}
	// the same beside --token
	t.Setenv("SPANWIRE_STATION_TOKEN", "")
	err = install(f.with("--token", "sta_0123456789abcdef"), &out)
	if err == nil || !strings.Contains(err.Error(), "not both") {
		t.Fatalf("err %v, want the key and the token refused together", err)
	}
	if f.setUps.Load() != 0 {
		t.Fatal("Spanwire was called anyway")
	}
}

// A local station never connects, so it takes no set-up key.
func TestSetUp_LocalTakesNoKey(t *testing.T) {
	useFakeServices(t)
	f := newSetUpFixture(t)
	t.Setenv(setUpKeyEnv, setUpTestKey)
	var out strings.Builder
	err := install(f.with("--boundary", "local"), &out)
	if err == nil || !strings.Contains(err.Error(), "local") {
		t.Fatalf("err %v, want the local boundary refused with the key", err)
	}
	if f.setUps.Load() != 0 {
		t.Fatal("Spanwire was called anyway")
	}
}

// A station name Spanwire could not show is refused before anything is sent and before a secret is made.
func TestSetUp_UnshowableNameIsRefusedBeforeSending(t *testing.T) {
	useFakeServices(t)
	f := newSetUpFixture(t)
	t.Setenv(setUpKeyEnv, setUpTestKey)
	var out strings.Builder
	err := install(f.with("--station-name", "build\x7f01"), &out)
	if err == nil || !strings.Contains(err.Error(), "control") {
		t.Fatalf("err %v, want the name refused", err)
	}
	if f.setUps.Load() != 0 {
		t.Fatal("Spanwire was called anyway")
	}
	if _, err := os.Stat(installSecretPath(f.cfgPath)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the install secret was made anyway: %v", err)
	}
}

// The install secret is on disk, mode 0600, when the set-up call arrives — and it is the one the call carries.
func TestSetUp_SecretIsWrittenBeforeTheRequest(t *testing.T) {
	useFakeServices(t)
	f := newSetUpFixture(t)
	t.Setenv(setUpKeyEnv, setUpTestKey)
	var statErr, readErr error
	var mode os.FileMode
	var onDisk string
	f.onSetUp = func() {
		path := installSecretPath(f.cfgPath)
		info, err := os.Stat(path)
		if err != nil {
			statErr = err
			return
		}
		mode = info.Mode().Perm()
		data, err := os.ReadFile(path)
		readErr = err
		onDisk = strings.TrimSpace(string(data))
	}
	f.answer(http.StatusOK, wire.SetUpResult{Status: wire.SetUpAdded, Token: setUpTestToken, Name: "build-01"})
	var out strings.Builder
	if err := install(f.with("--station-name", "build-01"), &out); err != nil {
		t.Fatalf("install: %v\n%s", err, out.String())
	}
	if statErr != nil || readErr != nil {
		t.Fatalf("the secret was not on disk when the call arrived: %v %v", statErr, readErr)
	}
	if mode != 0o600 {
		t.Fatalf("secret mode %v, want 0600", mode)
	}
	if onDisk != f.requestsSent()[0].InstallSecret {
		t.Fatalf("the secret on disk is not the one sent: %q", onDisk)
	}
}

// uninstall removes the install secret wherever it removes the configuration.
func TestSetUp_UninstallRemovesTheSecret(t *testing.T) {
	useFakeServices(t)
	f := newSetUpFixture(t)
	t.Setenv(setUpKeyEnv, setUpTestKey)
	f.answer(http.StatusOK, wire.SetUpResult{Status: wire.SetUpAdded, Token: setUpTestToken, Name: "build-01"})
	var out strings.Builder
	if err := install(f.with("--station-name", "build-01"), &out); err != nil {
		t.Fatalf("install: %v\n%s", err, out.String())
	}
	out.Reset()
	if err := uninstall([]string{"--config", f.cfgPath}, &out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(f.cfgPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the configuration is still there: %v", err)
	}
	if _, err := os.Stat(installSecretPath(f.cfgPath)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the install secret is still there: %v", err)
	}
	if !strings.Contains(out.String(), installSecretPath(f.cfgPath)) {
		t.Fatalf("output does not say the secret was removed:\n%s", out.String())
	}
}

// Two installations on one machine each make their own secret and set themselves up as their own station.
func TestSetUp_TwoInstallationsOnOneMachine(t *testing.T) {
	useFakeServices(t)
	f := newSetUpFixture(t)
	t.Setenv(setUpKeyEnv, setUpTestKey)
	f.answer(http.StatusOK, wire.SetUpResult{Status: wire.SetUpAdded, Token: setUpTestToken, Name: "one"})
	f.answer(http.StatusOK, wire.SetUpResult{Status: wire.SetUpAdded, Token: setUpNewToken, Name: "two"})
	cfgA := filepath.Join(t.TempDir(), "one.json")
	cfgB := filepath.Join(t.TempDir(), "two.json")
	var out strings.Builder
	if err := install(f.with("--name", "one", "--config", cfgA, "--station-name", "one"), &out); err != nil {
		t.Fatalf("first install: %v\n%s", err, out.String())
	}
	out.Reset()
	if err := install(f.with("--name", "two", "--config", cfgB, "--station-name", "two"), &out); err != nil {
		t.Fatalf("second install: %v\n%s", err, out.String())
	}
	if f.setUps.Load() != 2 {
		t.Fatalf("set-up called %d times, want 2", f.setUps.Load())
	}
	reqs := f.requestsSent()
	if reqs[0].InstallSecret == reqs[1].InstallSecret {
		t.Fatalf("both installations share a secret: %q", reqs[0].InstallSecret)
	}
	secretA, err := os.ReadFile(installSecretPath(cfgA))
	if err != nil || strings.TrimSpace(string(secretA)) != reqs[0].InstallSecret {
		t.Fatalf("the first installation's secret is not on disk: %q %v", string(secretA), err)
	}
	secretB, err := os.ReadFile(installSecretPath(cfgB))
	if err != nil || strings.TrimSpace(string(secretB)) != reqs[1].InstallSecret {
		t.Fatalf("the second installation's secret is not on disk: %q %v", string(secretB), err)
	}
}

// readSetUpKey reads the key from the environment or from stdin with --set-up-key -; any other value of the flag
// is refused, for the key never goes on the command line.
func TestReadSetUpKey(t *testing.T) {
	if key, err := readSetUpKey("", "swset_env_key", strings.NewReader("")); err != nil || key != "swset_env_key" {
		t.Fatalf("key %q err %v, want the environment's", key, err)
	}
	if key, err := readSetUpKey("-", "", strings.NewReader("swset_stdin_key\n")); err != nil || key != "swset_stdin_key" {
		t.Fatalf("key %q err %v, want stdin's", key, err)
	}
	if _, err := readSetUpKey("swset_argument", "", strings.NewReader("")); err == nil || !strings.Contains(err.Error(), "command line") {
		t.Fatalf("err %v, want a key on the command line refused", err)
	}
	if _, err := readSetUpKey("-", "", strings.NewReader("")); err == nil {
		t.Fatal("empty stdin accepted as a key")
	}
}

// The install secret: swinst_ plus 32 random bytes, base64url without padding, made once per installation and
// saved with mode 0600; another installation gets another secret, never one of the machine's.
func TestInstallSecret(t *testing.T) {
	if got := installSecretPath("/home/you/.config/spanwire/station.json"); got != "/home/you/.config/spanwire/station.secret" {
		t.Fatalf("installSecretPath %q", got)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "station.json")
	secret, err := loadInstallSecret(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(secret, "swinst_") || len(secret) != len("swinst_")+43 {
		t.Fatalf("secret %q: want swinst_ plus 43 base64url characters, no padding", secret)
	}
	info, err := os.Stat(installSecretPath(path))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("secret mode %v, want 0600", info.Mode().Perm())
	}
	// the next install reads the same secret again
	again, err := loadInstallSecret(path)
	if err != nil || again != secret {
		t.Fatalf("again %q err %v, want the same secret", again, err)
	}
	// another installation gets another secret
	other, err := loadInstallSecret(filepath.Join(dir, "other.json"))
	if err != nil || other == secret || !strings.HasPrefix(other, "swinst_") {
		t.Fatalf("other %q err %v, want another secret", other, err)
	}
}

// resolveStationName takes the name as given.
func TestResolveStationName(t *testing.T) {
	if got := resolveStationName("build-01"); got != "build-01" {
		t.Fatalf("got %q, want the given name", got)
	}
}
