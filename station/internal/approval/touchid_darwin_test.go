//go:build darwin && cgo

package approval

import "testing"

// The LAError codes that mean nobody can answer get a name; any other code is shown as it is.
func TestWhyNamesTheCodesNobodyCanAnswer(t *testing.T) {
	for got, want := range map[string]string{
		why(-6): "no Touch ID",
		why(-8): "Touch ID locked out",
		why(-1): "Touch ID unavailable (-1)",
	} {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
