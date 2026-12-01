package worker

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"
	"syscall"
)

// gateName_internal is a gate's file name for slot k, this attempt's
// alone (random): a reaper orphaned by an earlier holder of the slot,
// still waiting at its own gate, can never open the next attempt's.
func gateName_internal(k int) (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("the trial's gate name: %w", err)
	}
	return "slot" + strconv.Itoa(k) + "." + hex.EncodeToString(b) + ".gate", nil
}

// SlotGate holds a trial user's wall at its reaper, inside its
// nova-reserve slot, until the worker has marked the attempt's start
// (the reaper's --gate): the start is marked only once the slot is held,
// so a busy bench's no-slot is always before the start, a fault dealt
// again, never a started attempt's (TrialIsolation.tla MarkStart, whose
// checks before the mark include the slot; CursorEarly is the reversal).
type SlotGate interface {
	// Make readies the gate at path (in the login's slot locks'
	// directory, the slot's while its lock is held) before the wall runs.
	Make(path string) error
	// Await blocks until the wall's reaper is at the gate, its slot held
	// (true, and open: open(true) lets its command start, open(false)
	// ends it unstarted), or until done closes first, the wall over
	// without reaching it (false).
	Await(path string, done <-chan struct{}) (open func(start bool) error, held bool)
}

// gateStop_internal orders the worker's stop against a mark at the gate:
// a stop before the mark ends the wall at once (no mark follows); a stop
// during the mark waits for its word to the reaper, then ends the wall.
type gateStop_internal struct {
	mu                sync.Mutex
	stopped, inFlight bool
}

// stop is the worker's stop: end now, or once the mark in flight is done.
func (g *gateStop_internal) stop(end func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.stopped = true
	if !g.inFlight {
		end()
	}
}

// marking is whether a mark may begin (false once stopped).
func (g *gateStop_internal) marking() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.inFlight = !g.stopped
	return g.inFlight
}

// decided ends the mark in flight, ending the wall if a stop came during it.
func (g *gateStop_internal) decided(end func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.inFlight = false
	if g.stopped {
		end()
	}
}

// fifoGate_internal is the gate as a FIFO: the reaper opens it to read,
// which completes the worker's open to write, and reads the worker's one
// byte (passGate_internal).
type fifoGate_internal struct{}

func (fifoGate_internal) Make(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("the trial's gate %s: an old one could not be removed: %w", path, err)
	}
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		return fmt.Errorf("the trial's gate %s could not be made: %w", path, err)
	}
	return nil
}

func (fifoGate_internal) Await(path string, done <-chan struct{}) (func(bool) error, bool) {
	type opened struct {
		f   *os.File
		err error
	}
	at := make(chan opened, 1)
	go func() {
		f, err := os.OpenFile(path, os.O_WRONLY, 0) // blocks until the reaper opens it to read
		at <- opened{f, err}
	}()
	var o opened
	select {
	case o = <-at:
	case <-done:
		// the wall ended without reaching the gate: a reader of the
		// worker's own completes the pending open (O_RDWR on a FIFO never
		// blocks), and the writer is closed unwritten
		rf, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			reportTo(nil, "the trial's gate "+path+" could not be closed unreached", err)
			return nil, false
		}
		o = <-at
		_ = rf.Close()
		if o.f != nil {
			_ = o.f.Close()
		}
		return nil, false
	}
	if o.err != nil {
		reportTo(nil, "the trial's gate "+path, o.err)
		return nil, false
	}
	return func(start bool) error {
		b := []byte{'x'}
		if start {
			b[0] = 'g'
		}
		_, werr := o.f.Write(b)
		cerr := o.f.Close()
		return errors.Join(werr, cerr)
	}, true
}
