package main

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Spanwire/cli/station/internal/agent"
	"github.com/Spanwire/cli/station/internal/config"
	"github.com/Spanwire/cli/station/internal/container"
	"github.com/Spanwire/cli/station/internal/run"
	"github.com/Spanwire/cli/station/internal/run/runtest"
)

const setupToken = "sk-ant-oat01-notarealtokennotarealtoken"

// containersFixture is a station "work" on a Linux machine whose Podman answers as info says.
func containersFixture(t *testing.T, info string) (*runtest.Fake, config.Config, func(args ...string) (string, error)) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(container.TokenEnv, "")
	path := config.PathFor(root(), home, "work")
	if err := config.Save(path, config.Config{URL: "https://spanwire.example", Token: "sta_abcdefghijkl", StartDir: home, Home: home}); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(home, "podman")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", home+string(os.PathListSeparator)+os.Getenv("PATH"))
	fake := &runtest.Fake{Func: func(c run.Cmd) (runtest.Reply, bool) {
		if c.Args[0] == "info" {
			return runtest.Reply{Out: info}, true
		}
		return runtest.Reply{}, true
	}}
	runner, host := containerRunner, containerHost
	containerRunner, containerHost = fake, container.Host{OS: "linux", UID: 1000}
	t.Cleanup(func() { containerRunner, containerHost = runner, host })
	cfg, err := loadInstance(path, "work")
	if err != nil {
		t.Fatal(err)
	}
	pipe, w, _ := os.Pipe() // no terminal
	w.Close()
	t.Cleanup(func() { pipe.Close() })
	return fake, cfg, func(args ...string) (string, error) {
		var out bytes.Buffer
		err := containersCmd(append(args, "--name", "work"), pipe, &out)
		return out.String(), err
	}
}

const goodPodman = `{"version":{"Version":"5.4.2"},"host":{"cgroupControllers":["memory","pids"],"security":{"rootless":true}}}`

func containersOf(t *testing.T) *config.Containers {
	t.Helper()
	c, err := config.Load(config.PathFor(root(), os.Getenv("HOME"), "work"), os.Getenv("HOME"))
	if err != nil {
		t.Fatal(err)
	}
	return c.Containers
}

func TestContainersOnAndOff(t *testing.T) {
	_, cfg, run := containersFixture(t, goodPodman)
	agreeAgent(t, true, false)
	if out, err := run("on"); err != nil || !strings.Contains(out, "No Claude token is kept here") || containersOf(t) == nil {
		t.Fatalf("on without a token: %s, %v", out, err)
	}
	t.Setenv(container.TokenEnv, setupToken)
	out, err := run("on", "--memory", "4g")
	if err != nil || strings.Contains(out, setupToken) {
		t.Fatalf("%s, %v", out, err)
	}
	if c := containersOf(t); c == nil || c.Off || c.Memory != "4g" || filepath.Base(c.Podman) != "podman" {
		t.Fatalf("%+v", c)
	}
	if got, err := container.ReadToken(cfg.DataDir); err != nil || got != setupToken {
		t.Errorf("the token isn't kept: %v", err)
	}
	t.Setenv(container.TokenEnv, "") // again: the token and the memory stay
	if _, err := run("on"); err != nil || containersOf(t).Memory != "4g" {
		t.Errorf("%+v, %v", containersOf(t), err)
	}
	if out, err := run("on", "--new-token"); err != nil || !strings.Contains(out, "No Claude token is kept here") {
		t.Errorf("a new token without a terminal: %s, %v", out, err)
	}
	agreeAgent(t, false, false)
	if _, err := run("off"); err == nil || containersOf(t).Off {
		t.Errorf("turned off without a yes: %v", err)
	}
	asked := agreeAgent(t, true, false)
	if _, err := run("off"); err != nil || !containersOf(t).Off || len(*asked) != 1 {
		t.Errorf("%+v, %v, asked %v", containersOf(t), err, *asked)
	}
	if out, err := run("off"); err != nil || !strings.Contains(out, "already") || len(*asked) != 1 {
		t.Errorf("%s, %v", out, err)
	}
}

func TestContainersRefused(t *testing.T) {
	_, _, run := containersFixture(t, `{"version":{"Version":"4.3.1"},"host":{"security":{"rootless":true}}}`)
	t.Setenv(container.TokenEnv, setupToken)
	for _, args := range [][]string{{"on"}, {"on", "--memory", "lots"}, {"on", "extra"}, {"sideways"}, {"on", "--what"}} {
		if _, err := run(args...); err == nil || containersOf(t) != nil {
			t.Errorf("%v: %v", args, err)
		}
	}
	if err := containersCmd(nil, os.Stdin, &bytes.Buffer{}); err == nil {
		t.Error("containers alone does something")
	}
	agreeAgent(t, true, true)
	for _, sub := range []string{"on", "off"} {
		if _, err := run(sub); err == nil || !strings.Contains(err.Error(), "inside a session") {
			t.Errorf("%s in a session: %v", sub, err)
		}
	}
	t.Setenv("PATH", t.TempDir())
	agreeAgent(t, true, false)
	if _, err := run("on"); err == nil || !strings.Contains(err.Error(), "install Podman") {
		t.Errorf("without podman: %v", err)
	}
}

func TestContainersStatus(t *testing.T) {
	_, cfg, run := containersFixture(t, goodPodman)
	if out, err := run("status"); err != nil || !strings.Contains(out, "on this machine") || strings.Contains(out, "podman") {
		t.Errorf("%s, %v", out, err)
	}
	t.Setenv(container.TokenEnv, setupToken)
	if _, err := run("on"); err != nil {
		t.Fatal(err)
	}
	reg := &agent.Registry{Path: filepath.Join(cfg.DataDir, "sessions.json")}
	_ = reg.Put(agent.Entry{SessionID: "a", Name: "boxed", Created: time.Now(), Stopped: true, Container: &agent.Container{Name: "spanwire-session-1"}})
	_ = reg.Put(agent.Entry{SessionID: "b", Name: "plain", Created: time.Now()})
	out, err := run("status")
	if err != nil || !strings.Contains(out, "in containers") || !strings.Contains(out, "podman  ok") || !strings.Contains(out, "token   ok") ||
		!strings.Contains(out, "boxed") || !strings.Contains(out, "stopped") || strings.Contains(out, "plain") || strings.Contains(out, setupToken) {
		t.Errorf("%s, %v", out, err)
	}
}

// The administrator's file holds: on and off don't go against it, status says what it says, and a station that can't
// run containers starts no driven session.
func TestContainersSetByTheFile(t *testing.T) {
	_, cfg, run := containersFixture(t, goodPodman)
	on, off := true, false
	t.Setenv(container.TokenEnv, setupToken)
	fileSays(t, config.Managed{Containers: &off}, nil)
	if _, err := run("on"); err == nil || !strings.Contains(err.Error(), "administrator") || containersOf(t) != nil {
		t.Errorf("on against the file: %v", err)
	}
	fileSays(t, config.Managed{Containers: &on}, nil)
	if _, err := run("off"); err == nil || !strings.Contains(err.Error(), "administrator") {
		t.Errorf("off against the file: %v", err)
	}
	if out, err := run("status"); err != nil || !strings.Contains(out, "in containers") {
		t.Errorf("status: %s, %v", out, err)
	}
	if _, err := run("on"); err != nil { // as the file says: this is how the token gets there
		t.Errorf("on with the file: %v", err)
	}
	if got, err := withManaged(cfg, "work"); err != nil || !got.Contains() {
		t.Errorf("%+v, %v", got.Containers, err)
	}
	cfg.Approve = true
	if got, err := withManaged(cfg, "work"); err == nil || !got.ManagedFolders || len(got.Roots) != 0 {
		t.Errorf("a station that can't run containers is not held back: %v", err)
	}
	var log bytes.Buffer
	if logManaged("work", slog.New(slog.NewTextHandler(&log, nil))); !strings.Contains(log.String(), "containers=true") {
		t.Errorf("log: %s", log.String())
	}
}
