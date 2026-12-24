package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// SetQwenCode sets Qwen Code in the configuration file at path, or removes it with nil (ADR 0035), changing no other
// field: the file keeps what this version of the station doesn't know. The configuration must still validate.
func SetQwenCode(path, home string, q *QwenCode) error {
	if target, err := filepath.EvalSymlinks(path); err == nil {
		path = target
	}
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%s does not exist: install the station first, or pass --name or --config", path)
		}
		return err
	}
	cfg, err := Load(path, home)
	if err != nil {
		return err
	}
	cfg.QwenCode = q
	if err := cfg.Validate(); err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if q == nil {
		delete(fields, "qwenCode")
	} else if fields["qwenCode"], err = json.Marshal(q); err != nil {
		return err
	}
	out, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return err
	}
	return replace(path, append(out, '\n'), info.Mode().Perm())
}
