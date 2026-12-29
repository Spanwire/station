//go:build !linux && !darwin

package gitcred

import "net"

// peerPid is nil where the asking process can't be told: nobody is answered.
var peerPid func(net.Conn) (int, error)
