//go:build !darwin || !cgo

package approval

import (
	"context"
	"fmt"
)

func touchID(context.Context, string) (bool, error) {
	return false, fmt.Errorf("%w: no Touch ID on this platform", ErrUnavailable)
}

// TouchIDAvailable reports whether this machine can ask for Touch ID at all.
func TouchIDAvailable() bool { return false }

func deviceOwner(context.Context, string) (bool, error) {
	return false, fmt.Errorf("%w: no system dialog to ask the device's owner on this platform", ErrUnavailable)
}
