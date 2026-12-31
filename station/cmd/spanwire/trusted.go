package main

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// trusted reports whether Claude Code trusts dir: its global settings file (claude.GlobalConfigFile, ~/.claude.json)
// records an accepted trust prompt per folder. Unknown means trusted, so a format change does not block installing.
func trusted(globalConfig, dir string) bool {
	data, err := os.ReadFile(globalConfig)
	if err != nil {
		return true
	}
	var c struct {
		Projects map[string]struct {
			HasTrustDialogAccepted *bool `json:"hasTrustDialogAccepted"`
		} `json:"projects"`
	}
	if json.Unmarshal(data, &c) != nil || c.Projects == nil {
		return true
	}
	for d := dir; ; d = filepath.Dir(d) {
		if p, ok := c.Projects[d]; ok && p.HasTrustDialogAccepted != nil && *p.HasTrustDialogAccepted {
			return true
		}
		if d == filepath.Dir(d) {
			return false
		}
	}
}
