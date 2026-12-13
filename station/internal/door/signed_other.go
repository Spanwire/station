//go:build !(darwin && cgo)

package door

import (
	"fmt"
	"net"
)

// Verify lets nobody in: the signature check needs macOS's Security framework (cgo), and on Linux the door waits for
// a native app (ADR 0017: then SO_PEERCRED and a pairing token).
func (s Signed) Verify(*net.UnixConn) error {
	if _, err := s.requirement(); err != nil {
		return err
	}
	return fmt.Errorf("%w: the local door checks signatures only on macOS, in a build with cgo", ErrNotSigned)
}
