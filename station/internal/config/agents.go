package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Spanwire/station/station/internal/agent"
)

// SetQwenCode sets Qwen Code in the configuration file at path, or removes it with nil (ADR 0035), changing no other
// field: the file keeps what this version of the station doesn't know. The configuration must still validate.
func SetQwenCode(path, home string, q *QwenCode) error {
	return setAgent(path, home, "qwenCode", q == nil, q, func(c *Config) { c.QwenCode = q })
}

// SetOpenCode sets OpenCode in the configuration file at path, or removes it with nil (ADR 0036), as SetQwenCode.
func SetOpenCode(path, home string, o *OpenCode) error {
	return setAgent(path, home, "openCode", o == nil, o, func(c *Config) { c.OpenCode = o })
}

// setAgent sets the configuration file's field key to value, or removes it when off, changing no other field;
// apply sets it in the loaded configuration, which must still validate.
func setAgent(path, home, key string, off bool, value any, apply func(*Config)) error {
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
	apply(&cfg)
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
	if off {
		delete(fields, key)
	} else if fields[key], err = json.Marshal(value); err != nil {
		return err
	}
	out, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return err
	}
	return agent.WriteFile(path, append(out, '\n'), info.Mode().Perm())
}
