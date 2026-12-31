package main

import (
	"bytes"
	"strings"
	"testing"
)

// Without the station, git gets no login and asks nobody else (quit); store and erase do nothing.
func TestGitCredentialGivesNothingWithoutTheStation(t *testing.T) {
	t.Setenv("SPANWIRE_GIT_SOCKET", "")
	t.Setenv("SPANWIRE_GIT_HANDLE", "")
	for _, args := range [][]string{{"get"}, {"store"}, {"erase"}, nil} {
		var out bytes.Buffer
		want := ""
		if len(args) == 1 && args[0] == "get" {
			want = "quit=1\n"
		}
		if err := gitCredentialCmd(args, strings.NewReader("protocol=https\nhost=example.test\n\n"), &out); err != nil || out.String() != want {
			t.Errorf("%v: out %q, err %v", args, out.String(), err)
		}
	}
}
