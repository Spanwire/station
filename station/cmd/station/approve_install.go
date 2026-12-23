package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Spanwire/station/station/internal/config"
)

// errInstallInSession refuses station install where a session of the station runs it: installing sets the
// station's folders, which only the person at this machine widens (ADR 0025).
var errInstallInSession = errors.New("install can't run inside a session the station started: the person at this machine runs it in a terminal of their own")

// installApproved is the approved set an install writes. A first install (neither the configuration at cfgPath
// nor an approved set exists) takes its roots as the person's approval. Installing again keeps what was approved,
// and every root beyond it is asked for as station folder add asks; a refusal stops the install before anything
// changed.
func installApproved(name, cfgPath string, cfg config.Config) ([]string, error) {
	if inSession() {
		return nil, errInstallInSession
	}
	approved, ok, err := config.ReadApproved(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	if _, err := os.Lstat(cfgPath); !ok && errors.Is(err, os.ErrNotExist) {
		return cfg.Roots, nil
	}
	for _, r := range cfg.Roots {
		dir, err := filepath.EvalSymlinks(r)
		if err != nil {
			return nil, err
		}
		if config.CoveredBy(dir, approved) != "" {
			continue
		}
		if err := confirmFolder(name, dir); err != nil {
			return nil, fmt.Errorf("installing again would widen this station's folders to %s: %w", dir, err)
		}
		approved = append(approved, dir)
	}
	return approved, nil
}
