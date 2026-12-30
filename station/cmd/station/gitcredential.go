package main

import (
	"io"
	"os"

	"github.com/Spanwire/station/station/internal/gitcred"
)

// gitCredentialCmd is git's credential helper in a driven session whose task brought a repository token (ADR 0059),
// not for people: `get` asks the station over its socket and prints the login it gives, or nothing; git's `store` and
// `erase` are ignored, since the station keeps the token and git never stores it.
func gitCredentialCmd(args []string, in io.Reader, out io.Writer) error {
	if len(args) != 1 || args[0] != "get" {
		_, _ = io.Copy(io.Discard, in)
		return nil
	}
	return gitcred.Get(in, out, os.Getenv(gitcred.EnvSocket), os.Getenv(gitcred.EnvHandle))
}
