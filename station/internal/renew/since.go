package renew

// Since notes the program at path as it is now; what it returns says whether another one lies there since. A program
// that is missing, before or after, was not replaced.
func Since(path string) func() bool {
	before, ok := look(path)
	return func() bool {
		now, there := look(path)
		return ok && there && !now.sameAs(before)
	}
}
