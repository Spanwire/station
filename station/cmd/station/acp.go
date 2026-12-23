package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/Spanwire/station/station/internal/acpbridge"
)

// DefaultHub is where `spanwire acp` connects without --url or SPANWIRE_HUB.
const DefaultHub = "https://app.spanwire.app"

// acpCmd is `spanwire acp` (Spanwire ADR 0078): the ACP agent a person's client starts on stdio, with every driven session the
// person may drive, on every station, carried to the hub's ACP endpoint. The token comes from SPANWIRE_TOKEN or --token-file.
func acpCmd(args []string, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("acp", flag.ContinueOnError)
	hub := fs.String("url", envOr("SPANWIRE_HUB", DefaultHub), "the hub's address (default SPANWIRE_HUB, else "+DefaultHub+")")
	tokenFile := fs.String("token-file", "", "a file holding your API token (swp_…), readable only by you; default SPANWIRE_TOKEN")
	if err := fs.Parse(args); err != nil {
		return err
	}
	token := os.Getenv("SPANWIRE_TOKEN")
	if *tokenFile != "" {
		b, err := os.ReadFile(*tokenFile)
		if err != nil {
			return fmt.Errorf("the token file: %w", err)
		}
		token = strings.TrimSpace(string(b))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return acpbridge.Run(ctx, in, out, acpbridge.Options{Hub: *hub, Token: token, Home: home()})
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
