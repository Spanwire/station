package approval

import (
	"context"
	"fmt"
)

// MaxReason is the longest reason the Touch ID dialog shows in full; a longer request needs the app (ADR 0024).
// Measured on macOS 26 (Spanwire #377).
const MaxReason = 300

// TouchID asks for the person's fingerprint, with the request as the dialog's reason. Unavailable without Touch ID,
// when it is locked out, and for a reason the dialog wouldn't show in full. Its "Use Password…" is a refusal.
type TouchID struct{}

func (TouchID) Approve(ctx context.Context, r Request) (bool, error) {
	reason := r.Reason()
	if len([]rune(reason)) > MaxReason {
		return false, fmt.Errorf("%w: too long for Touch ID, shorten it or open Spanwire", ErrUnavailable)
	}
	return touchID(ctx, reason)
}
