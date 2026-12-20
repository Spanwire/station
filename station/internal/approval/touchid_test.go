package approval

import (
	"context"
	"errors"
	"testing"
)

// Where nobody can answer Touch ID (no sensor, as on CI, or not on macOS), a request is refused as unavailable, so
// Any goes on to the app or fails closed; it never counts as approved. Skipped where Touch ID could show its dialog.
func TestTouchIDWithoutSensorIsUnavailable(t *testing.T) {
	if (TouchID{}).Available() != TouchIDAvailable() {
		t.Fatal("TouchID.Available is not TouchIDAvailable")
	}
	if TouchIDAvailable() {
		t.Skip("this machine has Touch ID: asking would show its dialog")
	}
	ok, err := TouchID{}.Approve(context.Background(), Request{Agent: "apple", Text: "hi"})
	if ok || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("got %v, %v; want unavailable", ok, err)
	}
}
