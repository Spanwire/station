package approval

import (
	"context"
	"fmt"
)

// MaxReason is the longest reason the Touch ID dialog is trusted to show in full; a longer request needs the app
// (ADR 0024). A guess on the safe side until it is measured on macOS 26 (Spanwire #377, #379).
const MaxReason = 200

// TouchID asks for the person's fingerprint, with the request as the dialog's reason. Unavailable without Touch ID,
// when it is locked out, and for a reason the dialog wouldn't show in full. Its "Use Password…" is a refusal.
type TouchID struct{}

// Available says whether this Mac can ask for Touch ID now; a held request offers it only then.
func (TouchID) Available() bool { return TouchIDAvailable() }

func (TouchID) Approve(ctx context.Context, r Request) (bool, error) {
	reason := r.Reason()
	if len([]rune(reason)) > MaxReason {
		return false, fmt.Errorf("%w: too long for Touch ID, shorten it or open Spanwire", ErrUnavailable)
	}
	return touchID(ctx, reason)
}

// DeviceOwner asks the device's owner in the system's dialog: Touch ID, or else the login password, so a Mac without
// Touch ID can answer too. Unavailable where there is no such dialog (not macOS, no screen to show it on) and for a
// reason the dialog wouldn't show in full.
type DeviceOwner struct{}

func (DeviceOwner) Approve(ctx context.Context, r Request) (bool, error) {
	reason := r.Reason()
	if len([]rune(reason)) > MaxReason {
		return false, fmt.Errorf("%w: too long for the dialog", ErrUnavailable)
	}
	return deviceOwner(ctx, reason)
}
