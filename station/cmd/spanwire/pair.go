package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/Spanwire/cli/station/internal/config"
	"github.com/Spanwire/cli/station/internal/hub"
	"github.com/Spanwire/cli/station/internal/wire"
)

// Pairing (Spanwire #398, Spanwire ADR 0080): spanwire install without a token asks Spanwire for a pairing, prints the
// code and the link, and polls until its person approved or refused it there. Nothing is saved before it is approved.

// pairWait waits d, or less when ctx ends first; tests replace it.
var pairWait = func(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// stdinTerminal reports whether stdin is a terminal, so install can ask its person; tests replace it.
var stdinTerminal = func() bool {
	info, err := os.Stdin.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

const (
	pairStarts      = 3                // tries to start a pairing while Spanwire answers 429
	slowDownBy      = 5 * time.Second  // RFC 8628: a slow_down adds 5 s to the interval
	maxPollInterval = 60 * time.Second // the longest Spanwire asks for
)

// expectation is whom the person running install expects to approve: an organization, by its id (names aren't unique
// in Spanwire, so anyone could name an organization of their own the same), and a handle.
// Without a terminal to ask on, install adds the station only when it is given and matches.
type expectation struct{ org, handle string }

func (e expectation) set() bool { return e.org != "" || e.handle != "" }

// pairingRequest is what the approval page shows of this station. A local name is required there: the default
// station is "default", as its local door calls it. Spanwire refuses a report whose text holds a character that
// would make the page show something other than what it is (pairing-request-hidden-text.json), so such a station
// is stopped here, before anything is sent, with what to do instead.
func pairingRequest(cfg config.Config, name string) (wire.PairingRequest, error) {
	if name == "" {
		name = "default"
	}
	hostname, _ := os.Hostname()
	roots := cfg.Roots
	if roots == nil {
		roots = []string{}
	}
	r := wire.PairingRequest{
		Name: name, Hostname: hostname, OS: runtime.GOOS, Version: version,
		Roots: roots, StartDir: cfg.StartDir, Boundary: cfg.Bound(),
	}
	texts := []struct{ what, text string }{{"the hostname", r.Hostname}, {"the OS", r.OS}, {"the station's version", r.Version}, {"--start-dir", r.StartDir}}
	for _, root := range roots {
		texts = append(texts, struct{ what, text string }{"the --root", root})
	}
	for _, t := range texts {
		if strings.IndexFunc(t.text, unshowable) >= 0 {
			return wire.PairingRequest{}, fmt.Errorf("%s %q has a control, format or bidi character, which Spanwire's approval page refuses to show; "+
				"nothing was sent. Rename it, or install with SPANWIRE_STATION_TOKEN (Spanwire: Stations, Add station)", t.what, t.text)
		}
	}
	return r, nil
}

// unshowable is what Spanwire refuses in what its approval page shows: control characters (C0, DEL, C1), format
// characters (Cf: bidi overrides, zero-width characters) and the line and paragraph separators.
func unshowable(r rune) bool {
	return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
}

// pair gets the station's token through a pairing. The token goes into the configuration only: it is in no output,
// log or error. in is where the person answers whether to add the station, when tty says it is a terminal.
func pair(ctx context.Context, c *hub.Client, req wire.PairingRequest, want expectation, in io.Reader, tty bool, out io.Writer) (string, error) {
	started, err := startPairing(ctx, c, req, out)
	if err != nil {
		return "", stopped(ctx, err)
	}
	fmt.Fprintf(out, "\nOpen %s and enter %s to add this station to Spanwire,\nor open %s\n",
		started.VerificationURI, started.UserCode, started.VerificationURIComplete)
	fmt.Fprintf(out, "The code runs out in %s. Waiting for you to approve it there (Ctrl-C stops)...\n\n", minutes(started.ExpiresIn))

	deadline := time.Now().Add(time.Duration(started.ExpiresIn) * time.Second)
	interval := seconds(started.Interval, 5*time.Second)
	for {
		if err := pairWait(ctx, interval); err != nil {
			return "", stopped(ctx, err)
		}
		if time.Now().After(deadline) {
			return "", errExpired
		}
		r, err := c.PollPairing(ctx, started.DeviceCode)
		var lim *hub.LimitedError
		var rej *hub.RejectedError
		var proto *hub.ProtocolError
		switch {
		case ctx.Err() != nil:
			return "", stopped(ctx, ctx.Err())
		case errors.As(err, &lim):
			interval = max(interval, lim.RetryAfter)
			continue
		case errors.As(err, &rej), errors.As(err, &proto), errors.Is(err, hub.ErrTooOld):
			return "", fmt.Errorf("pairing: %w; nothing was installed", err)
		case err != nil:
			fmt.Fprintf(out, "warning: asking Spanwire about the pairing failed (%v); trying again\n", err)
			continue
		}
		switch r.Status {
		case wire.PairingPending:
			interval = seconds(r.Interval, interval)
		case wire.PairingSlowDown:
			interval = min(max(seconds(r.Interval, 0), interval+slowDownBy), maxPollInterval)
		case wire.PairingRefused:
			return "", errors.New("the pairing was refused in Spanwire; nothing was installed. Run spanwire install again to pair anew")
		case wire.PairingExpired:
			return "", errExpired
		case wire.PairingApproved:
			if err := confirmApprover(ctx, r, want, in, tty, out); err != nil {
				return "", err
			}
			return r.Token, nil
		}
	}
}

var errExpired = errors.New("the pairing code ran out before it was approved; nothing was installed. Run spanwire install again for a new code")

// startPairing asks for a pairing, waiting out a 429 a few times.
func startPairing(ctx context.Context, c *hub.Client, req wire.PairingRequest, out io.Writer) (*wire.PairingStarted, error) {
	for attempt := 1; ; attempt++ {
		s, err := c.StartPairing(ctx, req)
		var lim *hub.LimitedError
		if !errors.As(err, &lim) || attempt == pairStarts {
			if err != nil {
				return nil, fmt.Errorf("pairing: %w; nothing was installed", err)
			}
			return s, nil
		}
		fmt.Fprintf(out, "%v; trying again in %s\n", lim, lim.RetryAfter)
		if err := pairWait(ctx, lim.RetryAfter); err != nil {
			return nil, err
		}
	}
}

// confirmApprover checks who approved against what the person running install expects, or asks them on a terminal. A code
// that leaked (a screen share, a log, CI output) lets anyone signed in to Spanwire approve it into their own account
// (RFC 8628, section 5.4); this is where the station finds out and keeps out of it.
func confirmApprover(ctx context.Context, r *wire.PairingPollResult, want expectation, in io.Reader, tty bool, out io.Writer) error {
	a := r.ApprovedBy
	if a == nil || a.Handle == "" || (a.Org != nil && (a.Org.ID == "" || a.Org.Name == "")) {
		return errors.New("Spanwire did not say who approved this pairing, so the station was not installed and the token was dropped")
	}
	// Who approved is shown and asked about: text that would show as something else is refused, as Spanwire refuses
	// it in what the station reports.
	texts := []string{a.Handle, r.Name}
	if a.Org != nil {
		texts = append(texts, a.Org.Name, a.Org.ID)
	}
	for _, t := range texts {
		if strings.IndexFunc(t, unshowable) >= 0 {
			return errors.New("who approved this pairing has a control, format or bidi character in their name, so it can't be shown truthfully: " +
				"nothing was installed and the token was dropped")
		}
	}
	// where is the account the station was added to: the organization's, or the approver's own.
	where := "@" + a.Handle + "'s own account"
	fmt.Fprintf(out, "Approved by @%s", a.Handle)
	if a.Org != nil {
		where = a.Org.Name
		fmt.Fprintf(out, " for %s (organization %s)", a.Org.Name, a.Org.ID)
	}
	fmt.Fprintf(out, ", as the station %s.\n", r.Name)
	left := fmt.Sprintf("; nothing was installed and the token was dropped. The station %s in %s stays offline: revoke it there", r.Name, where)
	if want.set() {
		if want.org != "" && (a.Org == nil || want.org != a.Org.ID) {
			return fmt.Errorf("approved into %s, but --expect-org is %s (an organization's id)%s", where, want.org, left)
		}
		if h := strings.TrimPrefix(want.handle, "@"); h != "" && !strings.EqualFold(h, a.Handle) {
			return fmt.Errorf("approved by @%s, but --expect-handle is @%s%s", a.Handle, h, left)
		}
		return nil
	}
	if !tty {
		return fmt.Errorf("no terminal to ask whether to add this station to %s: install with --expect-org or --expect-handle naming who approves%s", where, left)
	}
	fmt.Fprintf(out, "Add this station to %s? [y/N] ", where)
	answer := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(in).ReadString('\n')
		answer <- strings.ToLower(strings.TrimSpace(line))
	}()
	select {
	case <-ctx.Done():
		fmt.Fprintln(out)
		return stopped(ctx, ctx.Err())
	case s := <-answer:
		if s == "y" || s == "yes" {
			return nil
		}
		return fmt.Errorf("not added to %s%s", where, left)
	}
}

// stopped says that Ctrl-C (or the end of ctx) stopped the pairing, else passes err on.
func stopped(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return errors.New("pairing stopped; nothing was installed")
	}
	return err
}

func seconds(s int, otherwise time.Duration) time.Duration {
	if s > 0 {
		return time.Duration(s) * time.Second
	}
	return otherwise
}

func minutes(s int) string {
	if s%60 == 0 && s >= 120 {
		return fmt.Sprintf("%d minutes", s/60)
	}
	return (time.Duration(s) * time.Second).String()
}

// expectFlags adds --expect-org and --expect-handle to install's flags.
func expectFlags(fs *flag.FlagSet) *expectation {
	var e expectation
	fs.StringVar(&e.org, "expect-org", "", "pairing: add the station only if it is approved for the organization with this id (install prints it); needed without a terminal to ask on")
	fs.StringVar(&e.handle, "expect-handle", "", "pairing: add the station only if this person (their handle) approves it; needed without a terminal to ask on")
	return &e
}

// installToken reads the token for a station that connects, "" when it pairs; a local one takes none (ADR 0017).
func installToken(b wire.Boundary, flagValue string, out io.Writer) (string, error) {
	if b != wire.Local {
		return readToken(flagValue, os.Getenv("SPANWIRE_STATION_TOKEN"), os.Stdin, out)
	}
	if flagValue != "" {
		return "", errors.New("--boundary local: the station never connects, so it takes no --token")
	}
	return "", nil
}

// tokenOrPair gives cfg, checked but for its token, the token install saves: the one it was given, none for a local
// station, or one from a pairing (paired); then checks it whole. It runs before the checks of the folders and the
// token (installApproved), so the person confirms who approved before the folder dialog, and those checks see the
// paired token before anything is written.
func tokenOrPair(cfg *config.Config, name string, want expectation, out io.Writer) (paired bool, err error) {
	switch {
	case cfg.Token != "" && want.set():
		return false, errors.New("--expect-org and --expect-handle check who approves a pairing; with a token there is none")
	case cfg.Token == "" && cfg.Bound() != wire.Local:
		if inSession() { // installApproved refuses it too: before pairing, nobody approves in vain
			return false, errInstallInSession
		}
		tok, err := pairForInstall(*cfg, name, want, out)
		if err != nil {
			return false, err
		}
		cfg.Token, paired = tok, true
	}
	return paired, cfg.Validate()
}

// dropped is err from a check after the token came in (paired says it came from a pairing or a set-up), saying
// that its token was thrown away.
func dropped(paired bool, via string, err error) error {
	if !paired {
		return err
	}
	return fmt.Errorf("%w; the token from the %s was dropped: the station made in Spanwire stays offline, revoke it there", err, via)
}

// pairForInstall pairs the station install is about to save, through the client its configuration calls for, until
// approved, refused, expired or Ctrl-C.
func pairForInstall(cfg config.Config, name string, want expectation, out io.Writer) (string, error) {
	cfg, err := withManaged(cfg, name) // the page shows the folders that hold
	if err != nil {
		return "", err
	}
	req, err := pairingRequest(cfg, name)
	if err != nil {
		return "", err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	c := &hub.Client{URL: cfg.URL, Version: version}
	if cfg.Unencrypted() {
		c.HTTP = hub.LocalNetworkHTTP()
	}
	return pair(ctx, c, req, want, os.Stdin, stdinTerminal(), out)
}
