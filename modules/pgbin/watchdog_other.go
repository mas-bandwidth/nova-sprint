//go:build !unix

package pgbin

// watch has no watchdog off unix: the server is stopped only by the test's cleanup.
func watch(pgCtl, data string, env []string) error { return nil }
