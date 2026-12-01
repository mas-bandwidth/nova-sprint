package bus

import (
	"context"
	"strings"
	"testing"

	"github.com/mas-bandwidth/nova-sprint/modules/edge"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEdgeSendAndWhoOverFakeExec(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fex := edge.NewFakeExec()
	assert.Equal(t, int64(1000), fex.Now())

	b := New(Config{Exec: fex})

	// 1. Confirmed send parses `<to> <id>`.
	fex.Enqueue("nova-bus", edge.FakeOutcome{
		ExitCode: 0,
		Stdout:   "amd-1.ds 1794000001001-0\n",
	})
	id, err := b.Send(ctx, "amd-1.ds", "DEAL", "DEAL: 1 card for amd-1.ds (epoch 1)")
	require.NoError(t, err)
	assert.Equal(t, "1794000001001-0", id)

	// 2. Exit 0 without `<to> <id>` confirmation is refused so cursor never moves.
	fex.Enqueue("nova-bus", edge.FakeOutcome{
		ExitCode: 0,
		Stdout:   "wrong-recipient 1794000001002-0\n",
	})
	_, err = b.Send(ctx, "amd-1.ds", "DEAL", "DEAL: 1 card for amd-1.ds (epoch 1)")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "missing `<recipient> <id>` confirmation")

	// 3. Non-zero exit (`SEND FAILED`) is refused naming the fix.
	fex.Enqueue("nova-bus", edge.FakeOutcome{
		ExitCode: 1,
		Stderr:   "SEND FAILED: sprint not hooked in\n",
	})
	_, err = b.Send(ctx, "amd-1.ds", "DEAL", "DEAL: 1 card for amd-1.ds (epoch 1)")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "nova-bus send --as sprint --to amd-1.ds DEAL \"DEAL: 1 card for amd-1.ds (epoch 1)\": exit 1; stderr \"SEND FAILED: sprint not hooked in\"")
	assert.Contains(t, err.Error(), "nova-bus who")

	// 4. Who parses present rows and the optional session column.
	fex.Enqueue("nova-bus", edge.FakeOutcome{
		ExitCode: 0,
		Stdout:   "WHO OK present=2\namd-1.ds\t14s\nrowan\t5m\t09505b39922930f7dd1d74367bc97eb3\n",
	})
	who, err := b.Who(ctx)
	require.NoError(t, err)
	require.Len(t, who, 2)
	assert.Equal(t, Presence{Name: "amd-1.ds", Uptime: "14s"}, who["amd-1.ds"])
	assert.Equal(t, Presence{Name: "rowan", Uptime: "5m", Session: "09505b39922930f7dd1d74367bc97eb3"}, who["rowan"])

	// 5. A body over the cap is refused before nova-bus runs.
	_, err = b.Send(ctx, "amd-1.ds", "DEAL", strings.Repeat("x", MaxMessageBytes+1))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "4096-byte cap")

	// 6. A who header that is not `WHO OK` is refused.
	fex.Enqueue("nova-bus", edge.FakeOutcome{ExitCode: 0, Stdout: "garbage\n"})
	_, err = b.Who(ctx)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "WHO OK present=<n>")
}

// TestParseWho: the one parse of nova-bus who (the bus edge, up's setup
// presence and the setup walk's hooked check all call it) refuses a count
// that does not match its lines, a repeated name and a line with no uptime.
func TestParseWho(t *testing.T) {
	t.Parallel()
	who, err := ParseWho([]byte("WHO OK present=0\n"))
	require.NoError(t, err)
	assert.Empty(t, who)
	for _, out := range []string{"WHO OK\nalice\t1m\n", "WHO OK present=2\nalice\t1m\n", "WHO OK present=2\nalice\t1m\nalice\t2m\n", "WHO OK present=1\nalice\n", "WHO OK present=x\n"} {
		if _, err := ParseWho([]byte(out)); err == nil {
			t.Errorf("%q: parsed", out)
		}
	}
}

// A Nexus AI's hook shows in who as nexus/<name>, the seat of <name>: who is
// keyed by the seat with the bus name kept, a seat hooked both ways is the
// nexus/ hook's, and a name with any other '/' is no seat and is left out.
func TestParseWhoKeysBySeat(t *testing.T) {
	t.Parallel()
	who, err := ParseWho([]byte("WHO OK present=5\nnexus/rowan\t1m\tnx-r\nemma\t2m\tbare-e\nnexus/emma\t3m\tnx-e\nother/x\t1m\nnexus/a/b\t1m\n"))
	require.NoError(t, err)
	assert.Equal(t, map[string]Presence{
		"rowan": {Name: "nexus/rowan", Uptime: "1m", Session: "nx-r"},
		"emma":  {Name: "nexus/emma", Uptime: "3m", Session: "nx-e"},
	}, who)
	who, err = ParseWho([]byte("WHO OK present=2\nnexus/emma\t3m\tnx-e\nemma\t2m\tbare-e\n"))
	require.NoError(t, err)
	assert.Equal(t, "nexus/emma", who["emma"].Name, "the nexus/ hook holds the seat whatever the order")
	who, err = ParseWho([]byte("WHO OK present=2\nnexus/sprint\t1m\tnx-s\nsprint\t9m\trun\n"))
	require.NoError(t, err)
	assert.Equal(t, map[string]Presence{"sprint": {Name: "sprint", Uptime: "9m", Session: "run"}}, who, "nexus/sprint never stands in for the run's hook")
	_, err = ParseWho([]byte("WHO OK present=2\nnexus/rowan\t1m\nnexus/rowan\t2m\n"))
	require.Error(t, err, "a bus name twice is refused, as before")
}

// A send to a row goes to the bus name its hook showed in the edge's last
// who: nexus/rowan for row rowan; a row with no such hook is sent to by its
// own name.
func TestEdgeSendsToTheSeatsBusName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fex := edge.NewFakeExec()
	b := New(Config{Exec: fex})
	fex.Enqueue("nova-bus", edge.FakeOutcome{Stdout: "WHO OK present=2\nnexus/rowan\t1m\tnx-r\nalice\t1m\ts-a\n"})
	_, err := b.Who(ctx)
	require.NoError(t, err)
	fex.Enqueue("nova-bus", edge.FakeOutcome{Stdout: "nexus/rowan 1-0\n"}, edge.FakeOutcome{Stdout: "alice 2-0\n"}, edge.FakeOutcome{Stdout: "bob 3-0\n"})
	for _, to := range []string{"rowan", "alice", "bob"} {
		_, err := b.Send(ctx, to, "DEAL", "DEAL")
		require.NoError(t, err)
	}
	var tos []string
	for _, c := range fex.Calls() {
		if c.Cmd.Argv[1] == "send" {
			tos = append(tos, c.Cmd.Argv[5])
		}
	}
	assert.Equal(t, []string{"nexus/rowan", "alice", "bob"}, tos)
}

// SendAs sends from the name given: the work board's wake, from the friend
// who ran the verb.
func TestEdgeSendAs(t *testing.T) {
	t.Parallel()
	fex := edge.NewFakeExec()
	b := New(Config{Exec: fex})
	fex.Enqueue("nova-bus", edge.FakeOutcome{ExitCode: 1, Stderr: "SEND FAILED: dave not hooked in\n"})
	_, err := b.SendAs(context.Background(), "dave", "alice", "work w2 for you", "w2")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "nova-bus send --as dave --to alice")
	assert.Contains(t, err.Error(), "verify dave is hooked in")
	// after a who that shows both hooked by Nexus, it sends from and to
	// their bus names
	fex.Enqueue("nova-bus", edge.FakeOutcome{Stdout: "WHO OK present=2\nnexus/dave\t1m\tnx-d\nnexus/alice\t1m\tnx-a\n"})
	_, err = b.Who(context.Background())
	require.NoError(t, err)
	fex.Enqueue("nova-bus", edge.FakeOutcome{Stdout: "nexus/alice 4-0\n"})
	_, err = b.SendAs(context.Background(), "dave", "alice", "work w2 for you", "w2")
	require.NoError(t, err)
	calls := fex.Calls()
	assert.Equal(t, []string{"send", "--as", "nexus/dave", "--to", "nexus/alice"}, calls[len(calls)-1].Cmd.Argv[1:6])
}
