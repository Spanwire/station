//go:build !linux && !darwin

package gitcred

import (
	"errors"
	"net"
)

// peerPid can't tell who asks on this system: nobody is answered.
func peerPid(net.Conn) (int, error) {
	return 0, errors.New("the asking process can't be told on this system")
}
