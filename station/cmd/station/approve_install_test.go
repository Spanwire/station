package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/config"
)

// installRoots installs with the fixture's arguments, its --root replaced by roots, and returns the approved set.
func installRoots(t *testing.T, f installFixture, roots ...string) ([]string, error) {
	t.Helper()
	var args []string
	for i := 0; i < len(f.args); i++ {
		if f.args[i] == "--root" {
			i++
			continue
		}
		args = append(args, f.args[i])
	}
	for _, r := range roots {
		args = append(args, "--root", r)
	}
	var out strings.Builder
	if err := install(args, &out); err != nil {
		return nil, err
	}
	cfg, err := config.Load(f.cfgPath, os.Getenv("HOME"))
	if err != nil {
		t.Fatal(err)
	}
	approved, _, err := config.ReadApproved(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	return approved, nil
}

func resolved(t *testing.T, dir string) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// A first install takes its roots as the approval and asks nothing; installing again with the same or narrower
// roots asks nothing either and keeps what was approved.
func TestInstallApprovesOnlyAFirstInstall(t *testing.T) {
	useFakeServices(t)
	f := newInstallFixture(t)
	asked := consent(t, false, false)
	approved, err := installRoots(t, f, f.root)
	if err != nil || !slices.Equal(approved, []string{f.root}) || len(*asked) != 0 {
		t.Fatalf("first install: approved %v, %v, asked %v", approved, err, *asked)
	}
	below := filepath.Join(f.root, "below")
	if err := os.Mkdir(below, 0o755); err != nil {
		t.Fatal(err)
	}
	same, narrower := []string{f.root}, []string{below}
	for _, roots := range [][]string{same, narrower} {
		approved, err := installRoots(t, f, roots...)
		if err != nil || !slices.Equal(approved, []string{f.root}) || len(*asked) != 0 {
			t.Fatalf("install again with %v: approved %v, %v, asked %v", roots, approved, err, *asked)
		}
	}
}

// Installing again with a root beyond the approved set asks the person; a no stops the install with nothing
// changed, a yes adds it.
func TestInstallAgainAsksForAWiderRoot(t *testing.T) {
	useFakeServices(t)
	f := newInstallFixture(t)
	consent(t, true, false)
	if _, err := installRoots(t, f, f.root); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(f.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	wider := t.TempDir()
	asked := consent(t, false, false)
	if _, err := installRoots(t, f, f.root, wider); err == nil || !strings.Contains(err.Error(), "widen") {
		t.Fatalf("install with a wider root, refused: %v", err)
	}
	after, _ := os.ReadFile(f.cfgPath)
	cfg, _ := config.Load(f.cfgPath, os.Getenv("HOME"))
	approved, _, _ := config.ReadApproved(cfg.DataDir)
	if len(*asked) != 1 || !strings.HasSuffix((*asked)[0], resolved(t, wider)) || string(after) != string(before) || !slices.Equal(approved, []string{f.root}) {
		t.Fatalf("refused: asked %v, approved %v, config changed %v", *asked, approved, string(after) != string(before))
	}
	consent(t, true, false)
	approved, err = installRoots(t, f, f.root, wider)
	if err != nil || !slices.Equal(approved, []string{f.root, resolved(t, wider)}) {
		t.Fatalf("install with a wider root, confirmed: approved %v, %v", approved, err)
	}
}

// A configuration without an approved set (a station from before ADR 0025) is installed again, not first: its
// roots are asked for.
func TestInstallAgainWithoutApprovedSetAsks(t *testing.T) {
	useFakeServices(t)
	f := newInstallFixture(t)
	consent(t, true, false)
	if _, err := installRoots(t, f, f.root); err != nil {
		t.Fatal(err)
	}
	cfg, _ := config.Load(f.cfgPath, os.Getenv("HOME"))
	if err := os.Remove(config.ApprovedPath(cfg.DataDir)); err != nil {
		t.Fatal(err)
	}
	asked := consent(t, false, false)
	if _, err := installRoots(t, f, f.root); err == nil || len(*asked) != 1 {
		t.Fatalf("install again without an approved set: %v, asked %v", err, *asked)
	}
	if _, ok, _ := config.ReadApproved(cfg.DataDir); ok {
		t.Fatal("a refused install wrote the approved set")
	}
}

// Inside a session the station started, install refuses before it asks or writes anything.
func TestInstallRefusedInsideASession(t *testing.T) {
	useFakeServices(t)
	f := newInstallFixture(t)
	asked := consent(t, true, true)
	if _, err := installRoots(t, f, f.root); !errors.Is(err, errInstallInSession) || len(*asked) != 0 {
		t.Fatalf("install inside a session: %v, asked %v", err, *asked)
	}
	if _, err := os.Stat(f.cfgPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("install inside a session saved the configuration: %v", err)
	}
}
