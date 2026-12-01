// Package bus is the nova-bus edge of layer 4 (docs/LAYER-4-EDGES.md): it sends
// one message and reads who is present, through the nova-bus binary. What to
// send, to whom and when the cursor moves is run's (layer 6); this package
// holds no cursor and reads no store.
package bus

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mas-bandwidth/nova-sprint/modules/edge"
	"github.com/mas-bandwidth/nova-sprint/modules/store"
)

const (
	DefaultSender   = "sprint"
	DefaultTimeout  = 5 * time.Second
	MaxMessageBytes = 4096
)

type (
	// Bus is the seam run sends and asks presence through.
	Bus interface {
		Send(ctx context.Context, to, subject, body string) (msgID string, err error)
		Who(ctx context.Context) (map[string]Presence, error)
	}
	// Presence is one line of nova-bus who: the name, how long its hook
	// has been up, and the hook's session id, new each time the hook is
	// started and kept across its reconnects ("" from a nova-bus that
	// prints none). Name is the bus name as who printed it (nexus/rowan
	// for a Nexus AI); ParseWho keys it by its seat (rowan).
	Presence struct{ Name, Uptime, Session string }
	Config   struct {
		Exec        edge.Exec
		Bin, Sender string
		Timeout     time.Duration
		Env         []string
		AllowNew    bool
	}
	Edge struct {
		exec        edge.Exec
		bin, sender string
		timeout     time.Duration
		env         []string
		allowNew    bool
		mu          sync.Mutex
		busNames    map[string]string // seat -> the bus name its hook showed in the last who
	}
)

func New(cfg Config) *Edge {
	return &Edge{
		exec: cmp.Or[edge.Exec](cfg.Exec, edge.NewOSExec()), bin: cmp.Or(cfg.Bin, "nova-bus"),
		sender: cmp.Or(cfg.Sender, DefaultSender), timeout: cmp.Or(cfg.Timeout, DefaultTimeout),
		env: slices.Clone(cfg.Env), allowNew: cfg.AllowNew,
	}
}

// Send runs `nova-bus send` and returns the message id only when nova-bus
// exited 0 and printed `<to> <id>`; anything else is an error and the caller's
// cursor does not move.
// to is a row (a seat): it is sent to the bus name that row's hook showed in
// this edge's last who (nexus/rowan for row rowan hooked by Nexus), else to
// the row's own name.
func (e *Edge) Send(ctx context.Context, to, subject, body string) (string, error) {
	return e.send(ctx, e.sender, e.busName_internal(to), subject, body)
}

// SendAs is Send from the name from: a verb's message on behalf of the
// friend who ran it (the work board's wake, from the friend who added or
// unblocked the item), so a receiver that delivers only its peers' mail
// (a Nexus server) delivers it.
func (e *Edge) SendAs(ctx context.Context, from, to, subject, body string) (string, error) {
	return e.send(ctx, e.busName_internal(cmp.Or(from, e.sender)), e.busName_internal(to), subject, body)
}

// busName_internal is the bus name of row to: the name its hook showed in
// this edge's last who (nexus/rowan for row rowan hooked by Nexus), else
// the row's own. SendAs sends from the sender's bus name too, so a friend
// hooked by Nexus sends as the name it is hooked in under.
func (e *Edge) busName_internal(to string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return cmp.Or(e.busNames[to], to)
}

func (e *Edge) send(ctx context.Context, sender, to, subject, body string) (string, error) {
	switch {
	case strings.TrimSpace(to) == "" || strings.TrimSpace(subject) == "":
		return "", fmt.Errorf("bus send: recipient and subject are required; pass --to <name> and a non-empty subject")
	case len(body) > MaxMessageBytes:
		return "", fmt.Errorf("bus send to %s (%s): body is %d bytes, exceeding the %d-byte cap; truncate before sending", to, subject, len(body), MaxMessageBytes)
	}
	argv := []string{e.bin, "send", "--as", sender, "--to", to}
	if e.allowNew {
		argv = append(argv, "--new")
	}
	cmd := edge.Cmd{Argv: append(argv, subject, body), Env: e.env, Timeout: e.timeout}
	res, err := e.exec.Run(ctx, cmd)
	if err != nil {
		return "", fmt.Errorf("bus send to %s (%s): %w", to, subject, edge.Failed(cmd, res, err))
	}
	if res.ExitCode != 0 {
		return "", fmt.Errorf("bus send to %s (%s): %w; verify %s is hooked in (`nova-bus who`)", to, subject, edge.Failed(cmd, res, nil), sender)
	}
	if msgID, ok := parseSendConfirmation_internal(res.Stdout, to); ok {
		return msgID, nil
	}
	return "", fmt.Errorf("bus send to %s (%s): missing `<recipient> <id>` confirmation: %s; leaving cursor unmoved", to, subject, edge.ParseRefused("no `"+to+" <id>` line", 0, []byte(res.Stdout)))
}

func parseSendConfirmation_internal(stdout, to string) (string, bool) {
	for _, line := range strings.Split(stdout, "\n") {
		if fields := strings.Fields(strings.TrimSpace(line)); len(fields) == 2 && fields[0] == to && fields[1] != "" {
			return fields[1], true
		}
	}
	return "", false
}
func (e *Edge) Who(ctx context.Context) (map[string]Presence, error) {
	cmd := edge.Cmd{Argv: []string{e.bin, "who"}, Env: e.env}
	res, err := edge.RunArgv(ctx, e.exec, e.timeout, "", cmd.Env, cmd.Argv...)
	if err != nil {
		return nil, fmt.Errorf("bus who: %w", edge.Failed(cmd, res, err))
	}
	if res.ExitCode != 0 {
		return nil, fmt.Errorf("bus who: %w; check NOVA_BUS_REDIS and daemon status", edge.Failed(cmd, res, nil))
	}
	who, err := ParseWho([]byte(res.Stdout))
	if err != nil {
		return nil, err
	}
	names := make(map[string]string, len(who))
	for seat, p := range who {
		if p.Name != seat {
			names[seat] = p.Name
		}
	}
	e.mu.Lock()
	e.busNames = names
	e.mu.Unlock()
	return who, nil
}

// ParseWho is the one parse of `nova-bus who`: "WHO OK present=<n>", then
// n lines of name<TAB>uptime[<TAB>session], each name once. The map is
// keyed by each name's seat (store.Seat): nexus/rowan, a Nexus AI's hook,
// is row rowan's presence. When both rowan and nexus/rowan are present (a
// hook moving to the prefix), the nexus/ hook is the seat's: Nexus holds
// it. A name holding any other '/' is no seat and is left out.
func ParseWho(out []byte) (map[string]Presence, error) {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if !strings.HasPrefix(lines[0], "WHO OK present=") {
		return nil, fmt.Errorf("bus who: expected `WHO OK present=<n>`: %s", edge.ParseRefused("unexpected header", 0, out))
	}
	n, err := strconv.Atoi(strings.TrimPrefix(lines[0], "WHO OK present="))
	if err != nil {
		return nil, fmt.Errorf("bus who: expected `WHO OK present=<n>`: %s", edge.ParseFailure(err, out))
	}
	if n != len(lines)-1 {
		return nil, fmt.Errorf("bus who: %s", edge.ParseRefused(fmt.Sprintf("present=%d but %d name lines", n, len(lines)-1), len(lines[0]), out))
	}
	who, names := make(map[string]Presence, n), make(map[string]bool, n)
	at := len(lines[0]) + 1
	for _, line := range lines[1:] {
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) < 2 || parts[0] == "" || names[parts[0]] {
			return nil, fmt.Errorf("bus who: %s", edge.ParseRefused("a name line is not a new name<TAB>uptime", at, out))
		}
		at += len(line) + 1
		p := Presence{Name: parts[0], Uptime: parts[1]}
		if len(parts) == 3 {
			p.Session = parts[2]
		}
		names[p.Name] = true
		seat, ok := store.Seat(p.Name)
		if had, taken := who[seat]; !ok || (taken && had.Name != seat) {
			continue // no seat, or the seat's nexus/ hook is already in
		}
		who[seat] = p
	}
	return who, nil
}
