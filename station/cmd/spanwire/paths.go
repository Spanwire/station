package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func home() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return "/"
	}
	return h
}

// resolveClaude finds the claude command: claude on PATH when cmd is empty, otherwise cmd, a name on PATH or a
// path. It must be an executable file, e.g. a wrapper script that sets up one Claude Code setup.
func resolveClaude(cmd string, lookPath func(string) (string, error)) (string, error) {
	if cmd == "" {
		p, err := lookPath("claude")
		if err != nil {
			return "", errors.New("claude is not on PATH: install Claude Code first, then run spanwire install from the same shell, or pass --claude <command>")
		}
		return filepath.Abs(p)
	}
	p := expandHome(cmd)
	if !strings.ContainsRune(p, filepath.Separator) {
		found, err := lookPath(p)
		if err != nil {
			return "", fmt.Errorf("--claude %s: not found on PATH; %s", cmd, notAFile)
		}
		p = found
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		return "", fmt.Errorf("--claude %s is not an executable file; %s", abs, notAFile)
	}
	return abs, nil
}

const notAFile = "a shell alias or function can't be started by a service: put the command in a script " +
	"(#!/bin/sh, then the command with \"$@\" at its end), make it executable with chmod +x, and pass its path"

// resolveConfigDir is Claude Code's configuration folder for --claude-config-dir: ~/.claude when empty.
func resolveConfigDir(dir, home string) (string, error) {
	if dir == "" {
		return filepath.Join(home, ".claude"), nil
	}
	return filepath.Abs(expandHome(dir))
}

// expandHome expands a leading ~/, which the shell leaves alone in --flag=~/…
func expandHome(p string) string {
	if p == "~" {
		return home()
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home(), p[2:])
	}
	return p
}
