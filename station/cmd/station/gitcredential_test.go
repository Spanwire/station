package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestGitCredentialGivesNothingWithoutTheStation(t *testing.T) {
	t.Setenv("SPANWIRE_GIT_SOCKET", "")
	t.Setenv("SPANWIRE_GIT_HANDLE", "")
	for _, args := range [][]string{{"get"}, {"store"}, {"erase"}, nil} {
		var out bytes.Buffer
		if err := gitCredentialCmd(args, strings.NewReader("protocol=https\nhost=example.test\n\n"), &out); err != nil || out.Len() != 0 {
			t.Errorf("%v: out %q, err %v", args, out.String(), err)
		}
	}
}
