package folders

import "testing"

func TestWithin(t *testing.T) {
	for _, c := range []struct {
		path, dir string
		want      bool
	}{
		{"/home/you", "/home/you", true},
		{"/home/you/app", "/home/you", true},
		{"/home/you", "/", true},
		{"/home/you-too", "/home/you", false},
		{"/home", "/home/you", false},
	} {
		if got := Within(c.path, c.dir); got != c.want {
			t.Errorf("Within(%q, %q) = %v", c.path, c.dir, got)
		}
	}
}
