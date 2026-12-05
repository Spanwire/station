package acp

import "testing"

func TestErrorText(t *testing.T) {
	if got := (&Error{Code: InvalidParams, Message: "bad"}).Error(); got != "bad (-32602)" {
		t.Fatalf("%q", got)
	}
}
