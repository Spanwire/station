//go:build !linux && !darwin

package gitcred

import (
	"errors"
	"net"
)

// errNoPeer: the asking process can't be told on this system, so nobody is answered.
var errNoPeer = errors.New("the asking process can't be told on this system")

// peerPid can't tell who asks on this system.
var peerPid = func(net.Conn) (int, error) { return 0, errNoPeer }
