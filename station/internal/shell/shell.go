// Package shell quotes values for the places where a shell reads a line the station wrote: a hook's command, a command
// line shown to a person, and spanwire add's command over ssh.
package shell

import "strings"

// Quote makes s one word of a POSIX shell.
func Quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
