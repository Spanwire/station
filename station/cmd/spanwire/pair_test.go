package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Spanwire/cli/station/internal/config"
	"github.com/Spanwire/cli/station/internal/hub"
	"github.com/Spanwire/cli/station/internal/wire"
)

// wireFixture reads Spanwire's fixture testdata/wire/<name>.
func wireFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "wire", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// approvedBy is pairing-poll-approved-org.json: approved by @ana for the organization Bruckner Labs.
func approvedBy(t *testing.T) []byte { return wireFixture(t, "pairing-poll-approved-org.json") }

// approvedOwn is pairing-poll-approved.json: approved by @ana into her own account.
func approvedOwn(t *testing.T) []byte { return wireFixture(t, "pairing-poll-approved.json") }

const orgID = "6f1d2c3b-4a5e-4f60-8b7c-9d0e1f2a3b4c"

// pairingHub is a Spanwire that answers a start with pairing-started.json (or the starts given first) and each poll
// with the next of polls; it records what it was sent.
type pairingHub struct {
	*httptest.Server
	mu      sync.Mutex
	starts  []func(http.ResponseWriter)
	polls   [][]byte
	headers []http.Header
	bodies  [][]byte
}

func newPairingHub(t *testing.T, polls ...[]byte) *pairingHub {
	t.Helper()
	h := &pairingHub{polls: polls}
	started := wireFixture(t, "pairing-started.json")
	h.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		defer h.mu.Unlock()
		h.headers = append(h.headers, r.Header.Clone())
		h.bodies = append(h.bodies, body)
		switch r.URL.Path {
		case wire.PathPairing:
			if len(h.starts) > 0 {
				h.starts[0](w)
				h.starts = h.starts[1:]
				return
			}
			_, _ = w.Write(started)
		case wire.PathPairingPoll:
			if len(h.polls) == 0 {
				_, _ = w.Write(wireFixture(t, "pairing-poll-expired.json"))
				return
			}
			_, _ = w.Write(h.polls[0])
			h.polls = h.polls[1:]
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(h.Close)
	return h
}

func limitedStart(t *testing.T) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write(wireFixture(t, "pairing-limited.json"))
	}
}

// fakeWait records the waits instead of sleeping.
func fakeWait(t *testing.T) *[]time.Duration {
	var waits []time.Duration
	old := pairWait
	pairWait = func(ctx context.Context, d time.Duration) error {
		waits = append(waits, d)
		return ctx.Err()
	}
	t.Cleanup(func() { pairWait = old })
	return &waits
}

func request(t *testing.T) wire.PairingRequest {
	var r wire.PairingRequest
	if err := json.Unmarshal(wireFixture(t, "pairing-request.json"), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

const (
	approvedToken = "sta_8hT2nW5qK0vR3yL6cM9bX1zF4gJ7dP0sA3eU6iO9rTw" // pairing-poll-approved-org.json's
	ownToken      = "sta_3kQ9vX2mL7pR0tN5wZ8cB1yH4jF6dS9gA2eU7iO0rTq" // pairing-poll-approved.json's
)

// Approved after pending and slow_down, on a terminal that says yes: the token comes back, the output shows the code,
// the link and who approved, and neither the token nor the device code.
func TestPair_ApprovedYes(t *testing.T) {
	waits := fakeWait(t)
	h := newPairingHub(t, wireFixture(t, "pairing-poll-pending.json"), wireFixture(t, "pairing-poll-slow-down.json"), approvedBy(t))
	var out strings.Builder
	tok, err := pair(context.Background(), &hub.Client{URL: h.URL, Version: "test"}, request(t), expectation{}, strings.NewReader("y\n"), true, &out)
	if err != nil || tok != approvedToken {
		t.Fatalf("pair: %v\n%s", err, out.String())
	}
	for _, want := range []string{
		"Open https://spanwire.example/pair and enter WXZB-HJKT to add this station to Spanwire",
		"https://spanwire.example/pair?code=WXZB-HJKT", "10 minutes", "Ctrl-C",
		"Approved by @ana for Bruckner Labs (organization " + orgID + "), as the station build-box.", "Add this station to Bruckner Labs? [y/N]",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "sta_") || strings.Contains(out.String(), "swpair_") {
		t.Fatalf("the output shows a secret:\n%s", out.String())
	}
	// 5 s, the pending answer's 5 s, then slow_down's 10 s.
	if want := []time.Duration{5 * time.Second, 5 * time.Second, 10 * time.Second}; !reflect.DeepEqual(*waits, want) {
		t.Fatalf("waits %v, want %v", *waits, want)
	}
}

// Both requests carry the protocol and no token or boundary, the start exactly the fixture's fields, the poll the
// device code.
func TestPair_Requests(t *testing.T) {
	fakeWait(t)
	h := newPairingHub(t, approvedBy(t))
	if _, err := pair(context.Background(), &hub.Client{URL: h.URL, Version: "test"}, request(t), expectation{org: orgID}, nil, false, io.Discard); err != nil {
		t.Fatal(err)
	}
	for i, hd := range h.headers {
		if hd.Get("Authorization") != "" || hd.Get(wire.BoundaryHeader) != "" || hd.Get(wire.ProtocolHeader) == "" {
			t.Errorf("request %d headers %v", i, hd)
		}
	}
	var got, want map[string]any
	_ = json.Unmarshal(h.bodies[0], &got)
	_ = json.Unmarshal(wireFixture(t, "pairing-request.json"), &want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("start sent %s", h.bodies[0])
	}
	_ = json.Unmarshal(h.bodies[1], &got)
	_ = json.Unmarshal(wireFixture(t, "pairing-poll.json"), &want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("poll sent %s", h.bodies[1])
	}
}

// Who approved decides: a terminal's no, no terminal and no expectation, and an expectation that doesn't match all
// keep the token out; a matching one (id, name or handle) lets it in without asking.
func TestPair_Confirm(t *testing.T) {
	cases := []struct {
		name  string
		own   bool // approved into @ana's own account, not for Bruckner Labs
		want  expectation
		in    string
		tty   bool
		ok    bool
		error string
	}{
		{name: "no", in: "n\n", tty: true, error: "not added to Bruckner Labs"},
		{name: "enter", in: "\n", tty: true, error: "not added to Bruckner Labs"},
		{name: "own no", own: true, in: "no\n", tty: true, error: "not added to @ana's own account"},
		{name: "own yes", own: true, in: "yes\n", tty: true, ok: true},
		{name: "no terminal", error: "--expect-org or --expect-handle"},
		{name: "other org", want: expectation{org: "Initech"}, tty: true, error: "--expect-org is Initech"},
		{name: "org expected, own account", own: true, want: expectation{org: "Bruckner Labs"}, error: "approved into @ana's own account"},
		{name: "other handle", want: expectation{org: orgID, handle: "@eve"}, error: "--expect-handle is @eve"},
		{name: "org id", want: expectation{org: orgID}, ok: true},
		{name: "org name", want: expectation{org: "Bruckner Labs"}, error: "--expect-org is Bruckner Labs (an organization's id)"},
		{name: "handle", want: expectation{handle: "@Ana"}, ok: true},
		{name: "own handle", own: true, want: expectation{handle: "ana"}, ok: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fakeWait(t)
			answer, token := approvedBy(t), approvedToken
			if c.own {
				answer, token = approvedOwn(t), ownToken
			}
			h := newPairingHub(t, answer)
			var out strings.Builder
			tok, err := pair(context.Background(), &hub.Client{URL: h.URL}, request(t), c.want, strings.NewReader(c.in), c.tty, &out)
			if c.ok {
				if err != nil || tok != token {
					t.Fatalf("%q %v", tok, err)
				}
				if c.want.set() && strings.Contains(out.String(), "[y/N]") {
					t.Error("asked though the expectation matched")
				}
				return
			}
			if err == nil || tok != "" || !strings.Contains(err.Error(), c.error) || !strings.Contains(err.Error(), "nothing was installed") {
				t.Fatalf("%q %v", tok, err)
			}
			if strings.Contains(err.Error()+out.String(), "sta_") {
				t.Fatalf("the token shows: %v\n%s", err, out.String())
			}
		})
	}
}

// An approved answer without who approved isn't taken.
func TestPair_ApprovedByNobody(t *testing.T) {
	fakeWait(t)
	h := newPairingHub(t, []byte(`{"status":"approved","token":"sta_x","name":"devbox"}`))
	if _, err := pair(context.Background(), &hub.Client{URL: h.URL}, request(t), expectation{org: orgID}, nil, false, io.Discard); err == nil ||
		!strings.Contains(err.Error(), "who approved") {
		t.Fatal(err)
	}
}

// Refused and expired end the pairing with what to do.
func TestPair_RefusedExpired(t *testing.T) {
	ends := map[string]string{"pairing-poll-refused.json": "refused", "pairing-poll-expired.json": "ran out"}
	for fx, want := range ends {
		fakeWait(t)
		h := newPairingHub(t, wireFixture(t, fx))
		if _, err := pair(context.Background(), &hub.Client{URL: h.URL}, request(t), expectation{}, nil, true, io.Discard); err == nil ||
			!strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "spanwire install again") {
			t.Errorf("%s: %v", fx, err)
		}
	}
}

// A 429 on the start is waited out with its Retry-After, a few times, then reported.
func TestPair_Limited(t *testing.T) {
	waits := fakeWait(t)
	h := newPairingHub(t, approvedBy(t))
	h.starts = []func(http.ResponseWriter){limitedStart(t)}
	var out strings.Builder
	if _, err := pair(context.Background(), &hub.Client{URL: h.URL}, request(t), expectation{org: orgID}, nil, false, &out); err != nil {
		t.Fatal(err)
	}
	if (*waits)[0] != 7*time.Second || !strings.Contains(out.String(), "too many pairings were started from here") {
		t.Fatalf("waits %v\n%s", *waits, out.String())
	}

	h = newPairingHub(t)
	h.starts = []func(http.ResponseWriter){limitedStart(t), limitedStart(t), limitedStart(t)}
	_, err := pair(context.Background(), &hub.Client{URL: h.URL}, request(t), expectation{}, nil, true, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "no more pairings") || !strings.Contains(err.Error(), "nothing was installed") {
		t.Fatal(err)
	}
}

// Ctrl-C while waiting, or while asking, stops the pairing.
func TestPair_Interrupted(t *testing.T) {
	h := newPairingHub(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := pair(ctx, &hub.Client{URL: h.URL}, request(t), expectation{}, nil, true, io.Discard); err == nil || !strings.Contains(err.Error(), "pairing stopped") {
		t.Fatal(err)
	}

	fakeWait(t)
	h = newPairingHub(t, approvedBy(t))
	ctx, cancel = context.WithCancel(context.Background())
	in, w := io.Pipe() // the person never answers
	defer w.Close()
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	if _, err := pair(ctx, &hub.Client{URL: h.URL}, request(t), expectation{}, in, true, io.Discard); err == nil || !strings.Contains(err.Error(), "pairing stopped") {
		t.Fatal(err)
	}
}

// The request names the default station "default", and nothing is sent for a station whose text Spanwire would
// refuse (pairing-request-hidden-text.json): control, format and bidi characters and the line separators.
func TestPairingRequest(t *testing.T) {
	cfg := config.Config{URL: "https://x", StartDir: "/srv", Roots: []string{"/srv"}}
	r, err := pairingRequest(cfg, "")
	if err != nil || r.Name != "default" || r.Version != version || r.Boundary != wire.Connected || !reflect.DeepEqual(r.Roots, []string{"/srv"}) {
		t.Fatalf("%+v %v", r, err)
	}
	if r, _ := pairingRequest(cfg, "devbox"); r.Name != "devbox" {
		t.Fatalf("%+v", r)
	}
	var hidden wire.PairingRequest
	_ = json.Unmarshal(wireFixture(t, "pairing-request-hidden-text.json"), &hidden)
	bads := []config.Config{{StartDir: "/srv/\u2066x"}, {StartDir: "/srv", Roots: []string{"/srv/a\nb"}}, {StartDir: "/srv/a\u2028b"},
		{StartDir: "/srv/a\u200bb"}, {StartDir: "/srv/a\u0085b"}, {StartDir: hidden.Hostname}}
	for _, bad := range bads {
		if _, err := pairingRequest(bad, ""); err == nil || !strings.Contains(err.Error(), "nothing was sent") || !strings.Contains(err.Error(), "SPANWIRE_STATION_TOKEN") {
			t.Errorf("%q: %v", bad.StartDir, err)
		}
	}
	old := version
	version = "1.2\u202e3"
	t.Cleanup(func() { version = old })
	if _, err := pairingRequest(cfg, ""); err == nil || !strings.Contains(err.Error(), "the station's version") {
		t.Fatal(err)
	}
}

// A station whose report Spanwire would refuse sends nothing at all.
func TestPair_HiddenTextSendsNothing(t *testing.T) {
	h := newPairingHub(t)
	services := useFakeServices(t)
	f := newInstallFixture(t)
	t.Setenv("SPANWIRE_STATION_TOKEN", "")
	dir := filepath.Join(t.TempDir(), "a\u202eb")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	args := append([]string{"--url", h.URL, "--root", dir}, f.args[2:]...)
	if err := install(args, io.Discard); err == nil || !strings.Contains(err.Error(), "nothing was sent") {
		t.Fatal(err)
	}
	if len(h.bodies) != 0 || len(services.installed) != 0 {
		t.Fatalf("sent %d, installed %d", len(h.bodies), len(services.installed))
	}
}

// install without SPANWIRE_STATION_TOKEN pairs, then saves the token as SPANWIRE_STATION_TOKEN would and installs as always; the token
// shows nowhere in its output. With a token, the expectations have nothing to check.
func TestInstall_Pairs(t *testing.T) {
	fakeWait(t)
	services := useFakeServices(t)
	f := newInstallFixture(t)
	t.Setenv("SPANWIRE_STATION_TOKEN", "")
	h := newPairingHub(t, wireFixture(t, "pairing-poll-pending.json"), approvedBy(t))
	args := append([]string{"--url", h.URL, "--expect-handle", "ana"}, f.args[2:]...)
	var out strings.Builder
	if err := install(args, &out); err != nil {
		t.Fatalf("install: %v\n%s", err, out.String())
	}
	cfg, err := config.Load(f.cfgPath, os.Getenv("HOME"))
	if err != nil || cfg.Token != approvedToken {
		t.Fatalf("saved %+v %v", cfg.Redacted(), err)
	}
	if strings.Contains(out.String(), approvedToken) || !strings.Contains(out.String(), "Approved by @ana for Bruckner Labs") || len(services.installed) != 2 {
		t.Fatalf("installed %d\n%s", len(services.installed), out.String())
	}

	t.Setenv("SPANWIRE_STATION_TOKEN", "sta_0123456789abcdef")
	if err := install(append(f.args, "--expect-org", orgID), &out); err == nil {
		t.Fatal("--expect-org taken with a token")
	}
}

// A pairing that isn't taken saves nothing and installs nothing.
func TestInstall_PairingRefused(t *testing.T) {
	fakeWait(t)
	services := useFakeServices(t)
	f := newInstallFixture(t)
	t.Setenv("SPANWIRE_STATION_TOKEN", "")
	old := stdinTerminal
	stdinTerminal = func() bool { return false }
	t.Cleanup(func() { stdinTerminal = old })
	h := newPairingHub(t, approvedBy(t))
	args := append([]string{"--url", h.URL}, f.args[2:]...)
	if err := install(args, io.Discard); err == nil || !strings.Contains(err.Error(), "--expect-org") {
		t.Fatal(err)
	}
	if _, err := os.Stat(f.cfgPath); !os.IsNotExist(err) || len(services.installed) != 0 {
		t.Fatalf("saved or installed: %v %d", err, len(services.installed))
	}
}

// While polling: a 429 waits its Retry-After, a failure Spanwire may get over is tried again with a warning, and a
// refused poll ends it.
func TestPair_PollErrors(t *testing.T) {
	waits := fakeWait(t)
	var n int
	approved := approvedBy(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == wire.PathPairing {
			_, _ = w.Write(wireFixture(t, "pairing-started.json"))
			return
		}
		n++
		switch n {
		case 1:
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(http.StatusTooManyRequests)
		case 2:
			w.WriteHeader(http.StatusBadGateway)
		case 3:
			_, _ = w.Write(approved)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()
	var out strings.Builder
	if _, err := pair(context.Background(), &hub.Client{URL: srv.URL}, request(t), expectation{org: orgID}, nil, false, &out); err != nil {
		t.Fatal(err)
	}
	if want := []time.Duration{5 * time.Second, 30 * time.Second, 30 * time.Second}; !reflect.DeepEqual(*waits, want) || !strings.Contains(out.String(), "trying again") {
		t.Fatalf("waits %v\n%s", *waits, out.String())
	}
	if _, err := pair(context.Background(), &hub.Client{URL: srv.URL}, request(t), expectation{org: orgID}, nil, false, io.Discard); err == nil ||
		!strings.Contains(err.Error(), "400") {
		t.Fatal(err)
	}
}

// A configuration install couldn't save is refused before a pairing starts, so nobody approves a station that never
// gets its token.
func TestInstall_ChecksBeforePairing(t *testing.T) {
	h := newPairingHub(t)
	useFakeServices(t)
	f := newInstallFixture(t)
	t.Setenv("SPANWIRE_STATION_TOKEN", "")
	args := append([]string{"--url", h.URL}, f.args[2:]...)
	if err := install(append(args, "--runner", "shell"), io.Discard); err == nil || !strings.Contains(err.Error(), "runner") {
		t.Fatal(err)
	}
	if len(h.bodies) != 0 {
		t.Fatalf("sent %d requests", len(h.bodies))
	}
}

// Organization names aren't unique: a leaked code approved into someone else's organization of the same name has
// another id, and --expect-org, an id, refuses it.
func TestPair_SameOrgNameOtherID(t *testing.T) {
	fakeWait(t)
	other := strings.Replace(string(approvedBy(t)), orgID, "0a1b2c3d-0000-4000-8000-000000000000", 1)
	h := newPairingHub(t, []byte(other))
	tok, err := pair(context.Background(), &hub.Client{URL: h.URL}, request(t), expectation{org: orgID}, nil, false, io.Discard)
	if err == nil || tok != "" || !strings.Contains(err.Error(), "--expect-org is "+orgID) {
		t.Fatalf("%q %v", tok, err)
	}
}

// Who approved is checked for hidden text before it is shown or asked about: the handle, the organization's name
// and the station's name.
func TestPair_ApproverHiddenText(t *testing.T) {
	swaps := [][2]string{{`"ana"`, `"ana\u202e"`}, {`"Bruckner Labs"`, `"Bruckner\u200bLabs"`}, {`"build-box"`, `"build\u2028box"`}}
	for _, swap := range swaps {
		fakeWait(t)
		answer := strings.Replace(string(approvedBy(t)), swap[0], swap[1], 1)
		h := newPairingHub(t, []byte(answer))
		var out strings.Builder
		tok, err := pair(context.Background(), &hub.Client{URL: h.URL}, request(t), expectation{}, strings.NewReader("y\n"), true, &out)
		if err == nil || tok != "" || !strings.Contains(err.Error(), "token was dropped") || strings.Contains(out.String(), "Approved by") {
			t.Errorf("%s: %q %v\n%s", swap[1], tok, err, out.String())
		}
	}
}

// Inside a session the station started, install refuses before it pairs (ADR 0025), so nobody approves in vain.
func TestInstall_PairInSessionSendsNothing(t *testing.T) {
	h := newPairingHub(t)
	useFakeServices(t)
	f := newInstallFixture(t)
	consent(t, true, true)
	t.Setenv("SPANWIRE_STATION_TOKEN", "")
	if err := install(append([]string{"--url", h.URL}, f.args[2:]...), io.Discard); !errors.Is(err, errInstallInSession) {
		t.Fatal(err)
	}
	if len(h.bodies) != 0 {
		t.Fatalf("sent %d requests", len(h.bodies))
	}
}

// Installing again by pairing: the person confirms who approved first, then the folder dialog asks for a wider root
// (ADR 0025). Refusing it drops the paired token and leaves the saved configuration as it was.
func TestInstall_PairedThenFolderRefused(t *testing.T) {
	fakeWait(t)
	useFakeServices(t)
	f := newInstallFixture(t)
	if err := install(f.args, io.Discard); err != nil { // the first install, with SPANWIRE_STATION_TOKEN
		t.Fatal(err)
	}
	asked := consent(t, false, false)
	t.Setenv("SPANWIRE_STATION_TOKEN", "")
	h := newPairingHub(t, approvedBy(t))
	wider := t.TempDir()
	args := append([]string{"--url", h.URL, "--expect-handle", "ana", "--root", wider}, f.args[2:]...)
	var out strings.Builder
	err := install(args, &out)
	if err == nil || !strings.Contains(err.Error(), "widen") || !strings.Contains(err.Error(), "token from the pairing was dropped") {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if len(*asked) != 1 || !strings.Contains(out.String(), "Approved by @ana") {
		t.Fatalf("asked %v\n%s", *asked, out.String())
	}
	if cfg, err := config.Load(f.cfgPath, os.Getenv("HOME")); err != nil || cfg.Token != "sta_0123456789abcdef" {
		t.Fatalf("saved %+v %v", cfg.Redacted(), err)
	}
}
