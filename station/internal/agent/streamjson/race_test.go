//go:build race

package streamjson

// The race detector slows reading several times over; the time limit allows for it.
func init() { slowdown = 5 }
