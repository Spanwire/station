package main

// The set-up key (Spanwire/spanwire#483): station install with a set-up key from STATION_SET_UP_KEY (or
// --setup-key - on stdin) gets its own station and token from Spanwire, with nobody at a page. The installation
// keeps an install secret beside its configuration: swinst_ plus random bytes, made once, written before the
// set-up call goes out, read again by the next one. The same secret comes again, so a lost answer is retried
// safely and installing twice renews one station. The key itself is in no output, log, error or file: it is in
// the Authorization header of the set-up call alone.

import (
	"bufio"
	"context"
	crand "crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/hub"
	"github.com/Spanwire/station/station/internal/wire"
)

const (
	// setUpKeyEnv holds the set-up key; it never goes on the command line.
	setUpKeyEnv = "STATION_SET_UP_KEY"
	// setUp429Limit is how long install waits out Spanwire's limits (429) in total before it gives up.
	setUp429Limit = 10 * time.Minute
	// setUpRetries is how many times install asks again after a lost answer, no answer or a server error,
	// with a growing pause.
	setUpRetries = 3
)

// readSetUpKey reads the set-up key from the environment, or from stdin with --setup-key -, mirroring readToken.
// Any other value of the flag is refused: the key never goes on the command line, where it would stay in the
// shell's history and show in the process list while install runs.
func readSetUpKey(flagValue, env string, stdin io.Reader) (string, error) {
	switch {
	case flagValue == "-":
		line, err := bufio.NewReader(stdin).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		flagValue = strings.TrimSpace(line)
		if flagValue == "" {
			return "", errors.New("--setup-key -: no set-up key on stdin")
		}
		return flagValue, nil
	case flagValue != "":
		return "", errors.New("--setup-key takes only -: the set-up key never goes on the command line; use " +
			setUpKeyEnv + "=… or --setup-key - and paste it")
	}
	return strings.TrimSpace(env), nil
}

// installSecretPath is the installation's install secret: a file beside its configuration, named as the
// configuration is (config.json and <name>.json → config.secret and <name>.secret).
func installSecretPath(cfgPath string) string {
	dir, file := filepath.Split(cfgPath)
	return filepath.Join(dir, strings.TrimSuffix(file, ".json")+".secret")
}

// loadInstallSecret returns the installation's install secret: the one written before, or a new one — swinst_
// plus 32 random bytes, base64url without padding — made once and saved with mode 0600 before the set-up call
// goes out, the way the configuration is saved. Never derived from a machine id: two machines get two secrets.
func loadInstallSecret(cfgPath string) (string, error) {
	path := installSecretPath(cfgPath)
	if data, err := os.ReadFile(path); err == nil {
		if secret := strings.TrimSpace(string(data)); secret != "" {
			return secret, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	raw := make([]byte, 32)
	if _, err := crand.Read(raw); err != nil {
		return "", err
	}
	secret := "swinst_" + base64.RawURLEncoding.EncodeToString(raw)
	if err := writeInstallSecret(path, secret); err != nil {
		return "", err
	}
	return secret, nil
}

// writeInstallSecret saves the secret in one step with mode 0600, the way config.Save saves the configuration.
func writeInstallSecret(path, secret string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".secret-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.WriteString(secret + "\n"); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// resolveStationName is the name the station gets in Spanwire: --station-name, or the first label of this
// machine's name.
func resolveStationName(flagValue string) string {
	if flagValue != "" {
		return flagValue
	}
	hostname, _ := os.Hostname()
	return strings.SplitN(hostname, ".", 2)[0]
}

// setUpForInstall asks Spanwire for the station's token with the set-up key, through the client its
// configuration calls for, until answered, refused or Ctrl-C. The install secret is written before the call and
// read again by the next one; the key is in the Authorization header only. The token goes into the
// configuration only: it is in no output, log or error.
func setUpForInstall(cfg config.Config, name, cfgPath, stationName, key string, out io.Writer) (string, error) {
	if stationName == "" {
		return "", errors.New("the station needs a name in Spanwire and this machine's name is empty: install with --station-name")
	}
	if strings.IndexFunc(stationName, unshowable) >= 0 {
		return "", errors.New("--station-name has a control, format or bidi character, which Spanwire refuses to show; " +
			"nothing was sent. Choose another name")
	}
	secret, err := loadInstallSecret(cfgPath)
	if err != nil {
		return "", err
	}
	if name == "" {
		name = "default"
	}
	req := wire.SetUpRequest{InstallSecret: secret, StationName: stationName, Name: name, StartDir: cfg.StartDir}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	c := &hub.Client{URL: cfg.URL, Version: version}
	if cfg.Unencrypted() {
		c.HTTP = hub.LocalNetworkHTTP()
	}
	res, err := setUpWithRetries(ctx, c, key, req, out)
	if err != nil {
		return "", err
	}
	switch res.Status {
	case wire.SetUpAdded:
		fmt.Fprintf(out, "Spanwire added the station %s\n", res.Name)
	case wire.SetUpRenewed:
		fmt.Fprintf(out, "Spanwire renewed the station %s\n", res.Name)
	}
	return res.Token, nil
}

// setUpWithRetries asks once per attempt, as the hub client makes one call: 401 and 409 — and what Spanwire
// refuses outright — come back as they are, because the hub's error text is what the person reads and sending the
// same call again changes nothing. 429 waits out Retry-After until setUp429Limit has passed in total. A lost
// answer, no answer or a server error asks again with the same secret, a few times, with a growing pause.
func setUpWithRetries(ctx context.Context, c *hub.Client, key string, req wire.SetUpRequest, out io.Writer) (wire.SetUpResult, error) {
	waited := time.Duration(0)
	retries := 0
	for {
		res, err := c.SetUp(ctx, key, req)
		var lim *hub.LimitedError
		var refused *hub.SetUpRefused
		var rej *hub.RejectedError
		switch {
		case err == nil:
			return *res, nil
		case errors.As(err, &refused), errors.As(err, &rej):
			return wire.SetUpResult{}, err
		case errors.As(err, &lim):
			if waited+lim.RetryAfter > setUp429Limit {
				return wire.SetUpResult{}, fmt.Errorf("set-up: %w; Spanwire is still limiting after %s of waiting; nothing was installed", lim, setUp429Limit)
			}
			fmt.Fprintf(out, "%v; trying again in %s\n", lim, lim.RetryAfter)
			if err := pairWait(ctx, lim.RetryAfter); err != nil {
				return wire.SetUpResult{}, setUpStopped(err)
			}
			waited += lim.RetryAfter
		default:
			retries++
			if retries > setUpRetries {
				return wire.SetUpResult{}, fmt.Errorf("set-up: %w; nothing was installed", err)
			}
			pause := time.Duration(retries) * 2 * time.Second
			fmt.Fprintf(out, "warning: Spanwire did not answer the set-up (%v); asking again with the same secret in %s\n", err, pause)
			if err := pairWait(ctx, pause); err != nil {
				return wire.SetUpResult{}, setUpStopped(err)
			}
		}
	}
}

// setUpStopped says that Ctrl-C (or the end of ctx) stopped the set-up, else passes err on.
func setUpStopped(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return errors.New("set-up stopped; nothing was installed")
	}
	return err
}
