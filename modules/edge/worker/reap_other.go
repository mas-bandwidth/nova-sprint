//go:build !linux

package worker

import "os"

func becomeSubreaper_internal() error { return nil }

// reapOrphans_internal: no subreaper off Linux (ReapMain).
func reapOrphans_internal() {}

// killDescendants_internal kills the command alone: off Linux the process
// group and the job sweep reach the rest.
func killDescendants_internal(p *os.Process) { _ = p.Kill() } // gone already is as good
