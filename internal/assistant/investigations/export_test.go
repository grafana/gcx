package investigations

import "io"

// MaxSecretInputBytes exposes the secret size limit to external tests.
const MaxSecretInputBytes = maxSecretInputBytes

// SetStdinIsTerminal replaces the terminal check for a test and returns a
// function that restores it.
func SetStdinIsTerminal(fn func(io.Reader) bool) func() {
	orig := stdinIsTerminal
	stdinIsTerminal = fn
	return func() { stdinIsTerminal = orig }
}
