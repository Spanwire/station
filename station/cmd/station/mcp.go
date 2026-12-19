package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
)

// Environment of `station mcp`, set by the station for a session it started with a name (ADR 0024).
const (
	envRelaySocket = "SPANWIRE_RELAY_SOCKET"
	envRelayHandle = "SPANWIRE_RELAY_HANDLE"
)

// mcpCmd is Spanwire's MCP server in a session of a station set to approve: it carries the session's stdio to the
// station's relay, which holds the agent's token and asks the person before anything leaves. Not for people.
func mcpCmd(in io.Reader, out io.Writer) error {
	path, handle := os.Getenv(envRelaySocket), os.Getenv(envRelayHandle)
	if path == "" || handle == "" {
		return errors.New("mcp runs only in a session the station started with a name")
	}
	c, err := net.Dial("unix", path)
	if err != nil {
		return fmt.Errorf("the station's relay: %w", err)
	}
	defer c.Close()
	if _, err := io.WriteString(c, handle+"\n"); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() {
		_, err := io.Copy(out, c)
		done <- err
	}()
	go func() {
		_, _ = io.Copy(c, in)
		if u, ok := c.(*net.UnixConn); ok {
			_ = u.CloseWrite()
		}
	}()
	return <-done
}
