//go:build linux

package worker

import "syscall"

const (
	sysLandlockCreateRuleset_internal = 444 // landlock_create_ruleset, every Linux architecture
	landlockCreateRulesetVersion      = 1   // LANDLOCK_CREATE_RULESET_VERSION
)

// landlockABI_internal is the kernel's Landlock ABI version (0 and the
// error when Landlock is absent or disabled).
func landlockABI_internal() (int, error) {
	v, _, e := syscall.Syscall(sysLandlockCreateRuleset_internal, 0, 0, landlockCreateRulesetVersion)
	if e != 0 {
		return 0, e
	}
	return int(v), nil
}
