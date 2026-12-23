package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/Spanwire/station/station/internal/acpbridge"
	"github.com/Spanwire/station/station/internal/station"
)

// DefaultHub is where `spanwire acp` connects without --url or SPANWIRE_HUB.
const DefaultHub = "https://app.spanwire.app"

// acpCmd is `spanwire acp` (Spanwire ADR 0078): the ACP agent a person's client starts on stdio, with every driven session the
// person may drive, on every station, carried to the hub's ACP endpoint, and this machine's stations' sessions read over their local
// doors (Spanwire #392). The token comes from SPANWIRE_TOKEN or --token-file.
func acpCmd(args []string, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("acp", flag.ContinueOnError)
	hub := fs.String("url", envOr("SPANWIRE_HUB", DefaultHub), "the hub's address (SPANWIRE_HUB when set)")
	tokenFile := fs.String("token-file", "", "a file holding your API token (swp_…), readable only by you; default SPANWIRE_TOKEN")
	if err := fs.Parse(args); err != nil {
		return err
	}
	token := os.Getenv("SPANWIRE_TOKEN")
	if *tokenFile != "" {
		t, err := readTokenFile(*tokenFile)
		if err != nil {
			return err
		}
		token = t
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return acpbridge.Run(ctx, in, out, acpbridge.Options{Hub: *hub, Token: token, Home: home(), Doors: localDoors(runtime.GOOS, home())})
}

// localDoors are this machine's stations' local doors, in the folder stations open them in; none where stations open no door (ADR 0017).
func localDoors(goos, home string) acpbridge.Doors {
	path := station.DoorPath(goos, home, "any")
	if path == "" {
		return nil
	}
	return acpbridge.SocketDoors(filepath.Dir(path))
}

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

// asStation lets the binary answer as spanwire as well (Spanwire ADR 0078): `spanwire station <command>` is `station <command>`, and
// `spanwire acp` is `station acp`.
func asStation(args []string) []string {
	if len(args) > 2 && filepath.Base(args[0]) == "spanwire" && args[1] == "station" {
		return append([]string{args[0]}, args[2:]...)
	}
	return args
}

// readTokenFile reads the API token from a file only its owner may read, as ssh does with a key: a token others can read is refused.
func readTokenFile(path string) (string, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("the token file: %w", err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("the token file %s can be read by others: chmod 600 %s", path, path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("the token file: %w", err)
	}
	return strings.TrimSpace(string(b)), nil
}
