package main

import (
	"errors"
	"io"

	"github.com/Spanwire/station/station/internal/appstop"
)

// appStopCmd is the driven sessions' UserPromptSubmit hook: station app-stop <folder> (ADR 0022).
func appStopCmd(args []string, in io.Reader, out io.Writer) error {
	if len(args) != 1 {
		return errors.New("app-stop takes the folder of its requests")
	}
	return appstop.Hook(in, out, args[0])
}
