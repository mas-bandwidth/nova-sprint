//go:build !linux

package worker

import "errors"

// landlockABI_internal: Landlock is Linux's.
func landlockABI_internal() (int, error) { return 0, errors.New("no Landlock off Linux") }
