package container

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Spanwire/cli/station/internal/agent"
)

// A session Spanwire started runs on its starter's token and on no other; one started here on the owner's.
func TestStarterToken(t *testing.T) {
	owner, starter := "sk-ant-oat01-"+strings.Repeat("o", 40), "sk-ant-oat01-"+strings.Repeat("s", 40)
	p := &Podman{Command: "/usr/bin/podman", DataDir: t.TempDir(), Host: Host{OS: "linux", UID: 1000}}
	if err := WriteToken(p.DataDir, owner); err != nil {
		t.Fatal(err)
	}
	theirs, here := agent.Container{Name: "a", UserToken: true}, agent.Container{Name: "b"}
	env := func(c agent.Container) ([]string, error) {
		_, environ, err := p.Contain(c, []string{"adapter"}, nil)
		return environ, err
	}
	if _, err := env(theirs); !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("started without its starter's token: %v", err)
	}
	p.Keep("a", starter)
	argv, environ, err := p.Contain(theirs, []string{"adapter"}, nil)
	if err != nil || !slices.Contains(environ, TokenEnv+"="+starter) || strings.Contains(strings.Join(argv, " "), starter) {
		t.Fatalf("%v", err)
	}
	if got, err := env(here); err != nil || !slices.Contains(got, TokenEnv+"="+owner) {
		t.Fatalf("a session started here: %v", err)
	}
	p.Keep("a", "")
	if _, err := env(theirs); err == nil {
		t.Error("the token its owner removed is still used")
	}
}
