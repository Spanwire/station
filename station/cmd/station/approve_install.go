package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/Spanwire/station/station/internal/config"
)

// errInstallInSession refuses station install where a session of the station runs it: installing sets the
// station's folders, which only the person at this machine widens (ADR 0025).
var errInstallInSession = errors.New("install can't run inside a session the station started: the person at this machine runs it in a terminal of their own")

// installApproved is the approved set an install writes. A first install (neither the configuration at cfgPath
// nor an approved set exists) takes its roots as the person's approval. Installing again keeps what was approved,
// and every root beyond it is asked for as station folder add asks; a refusal stops the install before anything
// changed. A token another station on this machine already holds is refused: installing it under a new name
// would otherwise be a first install that widens the hub's station of that token without asking.
func installApproved(name, cfgPath string, cfg config.Config) ([]string, error) {
	if inSession() {
		return nil, errInstallInSession
	}
	if holder, err := config.TokenHolder(root(), home(), cfg.Token, cfgPath); err != nil {
		return nil, err
	} else if holder != "" {
		return nil, fmt.Errorf("the station in %s already holds this token: install that station again, or create a token of its own in Spanwire for this one", holder)
	}
	roots, err := resolveRoots(cfg.Roots)
	if err != nil {
		return nil, err
	}
	approved, ok, err := config.ReadApproved(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	if _, err := os.Lstat(cfgPath); !ok && errors.Is(err, os.ErrNotExist) {
		return roots, nil
	}
	for _, dir := range roots {
		if config.CoveredBy(dir, approved) != "" {
			continue
		}
		if cfg.ManagedFolders {
			continue // not used, so nothing is widened, and not approved: it would wait if the administrator's file went away
		}
		if err := confirmFolder(name, dir); err != nil {
			return nil, fmt.Errorf("installing again would widen this station's folders to %s: %w", dir, err)
		}
		approved = append(approved, dir)
	}
	return approved, nil
}

// resolveRoots gives each root as the approved set keeps it: absolute, cleaned, links resolved, and a folder.
func resolveRoots(roots []string) ([]string, error) {
	out := make([]string, 0, len(roots))
	for _, r := range roots {
		dir, err := config.ResolveFolder(r)
		if err != nil {
			return nil, fmt.Errorf("--root %s: %w", r, err)
		}
		out = append(out, dir)
	}
	return out, nil
}
