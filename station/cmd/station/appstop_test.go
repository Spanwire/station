package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestAppStopCmd(t *testing.T) {
	if err := appStopCmd(nil, strings.NewReader(""), &bytes.Buffer{}); err == nil {
		t.Error("no folder, no error")
	}
	var out bytes.Buffer
	in := strings.NewReader(`{"session_id":"0b0c8a2e-1f0a-4f63-9b1e-1c2d3e4f5a6b","prompt":"/stop"}`)
	if err := appStopCmd([]string{t.TempDir()}, in, &out); err != nil || !strings.Contains(out.String(), `"block"`) {
		t.Errorf("out %q, err %v", out.String(), err)
	}
}
