//go:build !linux

package worker

func becomeSubreaper_internal() error { return nil }

// reapOrphans_internal: no subreaper off Linux (ReapMain).
func reapOrphans_internal() {}
