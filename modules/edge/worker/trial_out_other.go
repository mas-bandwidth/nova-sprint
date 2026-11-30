//go:build !linux

package worker

import "errors"

// copyTrialOutTree_internal: trial users are Linux's (openat2 among it).
func copyTrialOutTree_internal(_, _ string, _ int, _ []string, _ map[string][]string) error {
	return errors.New("a trial user's output is read on Linux only")
}

// freeBytes_internal: trials run on Linux only.
func freeBytes_internal(string) (uint64, error) { return 0, errors.New("trials run on Linux only") }
