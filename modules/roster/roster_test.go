package roster

import (
	"context"
	"errors"
	"testing"

	"github.com/mas-bandwidth/nova-sprint/modules/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Unit tests: the Fake only. No real time, no sockets, no network, no
// outside services.

var all = []string{"flash", "pro", "heavy", "frontier"}

func fleet() Fake {
	return Fake{
		Ms: []Machine{
			{Name: "hulk", Roles: []string{"bench"}, Cores: 64, OS: "linux", Arch: "amd64"},
			{Name: "mini", Roles: []string{"bench", "ci"}, Cores: 4, OS: "darwin", Arch: "arm64"},
			{Name: "eight", Roles: []string{"bench"}, Cores: 8},
			{Name: "studio", Roles: []string{"keeper"}, Cores: 24},
		},
		Fs: []Friend{
			{Name: "stella", Harness: "codex", Model: "m1", Width: 16, Tiers: []string{"pro", "heavy"}, Pronouns: "she/her", Enabled: true},
			{Name: "alex", Harness: "claude", Model: "m2", Width: 2, Tiers: []string{"flash"}, Pronouns: "he/him", Enabled: true},
			{Name: "off", Harness: "x", Width: 4, Tiers: []string{"pro"}, Enabled: false},
		},
	}
}

func TestLoad(t *testing.T) {
	t.Parallel()
	r, err := Load(context.Background(), fleet(), 8)
	require.NoError(t, err)
	assert.Equal(t, map[string]Worker{
		"hulk":  {Name: "hulk", Width: 8, Tiers: all, Harness: "nova-worker", OS: "linux"},
		"mini":  {Name: "mini", Width: 4, Tiers: all, Harness: "nova-worker", OS: "darwin"},
		"eight": {Name: "eight", Width: 8, Tiers: all, Harness: "nova-worker"},
	}, r.Workers, "bench machines only; width min(cores, 8)")
	assert.Equal(t, map[string]Kin{
		"stella": {Name: "stella", Model: "m1", Harness: "codex", Width: 16, Tiers: []string{"pro", "heavy"}},
		"alex":   {Name: "alex", Model: "m2", Harness: "claude", Width: 2, Tiers: []string{"flash"}},
	}, r.Kin, "enabled friends only, at their own width: no cap")
	assert.Equal(t, map[string]bool{"stella": true, "alex": true, "off": true}, r.Friends, "every friend listed, enabled or not")
}

// TestAFriendWithNoRecordIsDefaulted: a friend the store holds no
// friend:<name> record for works at the defaults and says so (Defaulted,
// carried to its kin row for check's warning); one with a record does not.
func TestAFriendWithNoRecordIsDefaulted(t *testing.T) {
	t.Parallel()
	recs := map[string]FriendRecord{"alex": {Setting: FriendSetting{Width: 2, Tiers: []string{"heavy", "pro"}}, Version: 3}}
	none := Friend{Name: "rowan", Enabled: true}.Settings(recs)
	set := Friend{Name: "alex", Enabled: true}.Settings(recs)
	assert.True(t, none.Defaulted)
	assert.Equal(t, 1, none.Width)
	assert.False(t, set.Defaulted)
	r, err := Load(context.Background(), Fake{Fs: []Friend{none, set}}, 8)
	require.NoError(t, err)
	assert.True(t, r.Kin["rowan"].Defaulted)
	assert.False(t, r.Kin["alex"].Defaulted)
}

func TestHulkAt64CoresIsWidth8(t *testing.T) {
	t.Parallel()
	r, err := Load(context.Background(), Fake{Ms: []Machine{{Name: "hulk", Roles: []string{"bench"}, Cores: 64}}}, 8)
	require.NoError(t, err)
	kind, width, tiers, ok := r.Row("hulk")
	assert.Equal(t, []any{KindWorker, 8, all, true}, []any{kind, width, tiers, ok})
	r, err = Load(context.Background(), Fake{Ms: []Machine{{Name: "hulk", Roles: []string{"bench"}, Cores: 64}}}, 16)
	require.NoError(t, err)
	assert.Equal(t, 16, r.Workers["hulk"].Width, "policy may pass its own cap")
}

func TestRow(t *testing.T) {
	t.Parallel()
	r, err := Load(context.Background(), fleet(), 8)
	require.NoError(t, err)
	kind, width, tiers, ok := r.Row("stella")
	assert.Equal(t, []any{KindKin, 16, []string{"pro", "heavy"}, true}, []any{kind, width, tiers, ok})
	tiers[0] = "changed"
	assert.Equal(t, []string{"pro", "heavy"}, r.Kin["stella"].Tiers, "Row returns a copy")
	for _, name := range []string{"studio", "off", "nobody", ""} {
		kind, width, tiers, ok := r.Row(name)
		assert.Equal(t, []any{"", 0, []string(nil), false}, []any{kind, width, tiers, ok}, name)
	}
}

func TestLoadRefuses(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	for want, c := range map[string]struct {
		src Source
		cap int
	}{
		"roster: width cap 0 is below 1": {Fake{}, 0},
		"roster: machines: boom":         {Fake{Err: boom}, 8},
	} {
		_, err := Load(context.Background(), c.src, c.cap)
		assert.EqualError(t, err, want)
	}
}

// TestLoadSkipsABadRow: a row that cannot be loaded is skipped and named,
// and the rest load (live: one bench with 0 cores emptied the whole board).
func TestLoadSkipsABadRow(t *testing.T) {
	t.Parallel()
	bench := []string{"bench"}
	for name, c := range map[string]struct {
		src  Source
		want []Refused
	}{
		"twice": {Fake{Ms: []Machine{{Name: "m", Roles: bench, Cores: 1}, {Name: "m", Roles: bench, Cores: 2}}},
			[]Refused{{"m", KindWorker, "machine m is named twice"}}},
		"machine and friend": {Fake{Ms: []Machine{{Name: "f1", Roles: bench, Cores: 1}}, Fs: []Friend{{Name: "f1", Enabled: true}}},
			[]Refused{{"f1", KindKin, "friend f1 is named twice"}}},
		"no name": {Fake{Fs: []Friend{{Enabled: true}}},
			[]Refused{{"", KindKin, "friend with no name"}}},
		"width": {Fake{Fs: []Friend{{Name: "f", Width: -1, Enabled: true}}},
			[]Refused{{"f", KindKin, "friend f has width -1"}}},
		"tier": {Fake{Fs: []Friend{{Name: "f", Tiers: []string{"big"}, Enabled: true}}},
			[]Refused{{"f", KindKin, `friend f has tier "big", not one of [flash pro heavy frontier]`}}},
		"settings unread": {Fake{Fs: []Friend{{Name: "f", Width: 1, Tiers: []string{"pro"}, Enabled: true, Unread: "policy v3: bad"}}},
			[]Refused{{"f", KindKin, "friend f's sprint settings cannot be read: policy v3: bad"}}},
	} {
		f := fleet()
		src := c.src.(Fake)
		f.Ms = append(f.Ms, src.Ms...)
		f.Fs = append(f.Fs, src.Fs...)
		r, err := Load(context.Background(), f, 8)
		require.NoError(t, err, name)
		assert.Equal(t, c.want, r.Refused, name)
		for _, good := range []string{"hulk", "mini", "eight", "stella", "alex"} {
			_, _, _, ok := r.Row(good)
			assert.True(t, ok, "%s: %s still loads", name, good)
		}
	}
}

// A bench with no cores in nova-config loads at width 0, held with the
// reason, never refused; the rest of the roster loads (Glenn, 2026-11-07).
func TestLoadHoldsABenchWithNoCores(t *testing.T) {
	t.Parallel()
	f := fleet()
	f.Ms = append(f.Ms, Machine{Name: "m", Roles: []string{"bench"}})
	r, err := Load(context.Background(), f, 8)
	require.NoError(t, err)
	assert.Empty(t, r.Refused)
	assert.Equal(t, Worker{Name: "m", Width: 0, Tiers: store.Tiers, Harness: WorkerHarness, Held: NoCores}, r.Workers["m"])
	kind, width, _, ok := r.Row("m")
	assert.True(t, ok)
	assert.Equal(t, KindWorker, kind)
	assert.Equal(t, 0, width)
	_, _, _, ok = r.Row("hulk")
	assert.True(t, ok, "the rest still loads")
}

func TestCloneCopiesRefused(t *testing.T) {
	t.Parallel()
	r := Roster{Refused: []Refused{{"m", KindWorker, "why"}}}
	c := r.Clone()
	c.Refused[0].Reason = "changed"
	assert.Equal(t, "why", r.Refused[0].Reason)
	x, ok := r.RefusedNamed("m")
	assert.True(t, ok)
	assert.Equal(t, "why", x.Reason)
}

type friendsFail struct{ Fake }

func (friendsFail) Friends(context.Context) ([]Friend, error) { return nil, errors.New("down") }

func TestLoadFriendsError(t *testing.T) {
	t.Parallel()
	_, err := Load(context.Background(), friendsFail{}, 8)
	assert.EqualError(t, err, "roster: friends: down")
}

// TestRoutesFromTheMachineRecord: a bench serves the routes its machine
// record names (sorted, once each, blanks dropped); a role is never a route;
// kin and unknown names serve none; ServesRoutes is every route served (none
// needed is always served).
func TestRoutesFromTheMachineRecord(t *testing.T) {
	t.Parallel()
	src := Fake{Ms: []Machine{{Name: "b1", Roles: []string{"bench"}, Routes: []string{"usb", "ipad", "ipad", ""}, Cores: 2}, {Name: "b2", Roles: []string{"bench", "route:ipad"}, Cores: 2}},
		Fs: []Friend{{Name: "k1", Harness: "h", Width: 1, Tiers: []string{"pro"}, Enabled: true}}}
	r, err := Load(context.Background(), src, 8)
	require.NoError(t, err)
	assert.Equal(t, []string{"ipad", "usb"}, r.Routes("b1"))
	assert.Empty(t, r.Routes("b2"))
	assert.True(t, r.ServesRoutes("b1", []string{"usb", "ipad"}))
	assert.False(t, r.ServesRoutes("b2", []string{"ipad"}))
	assert.False(t, r.ServesRoutes("k1", []string{"ipad"}))
	assert.True(t, r.ServesRoutes("k1", nil))
	c := r.Clone()
	c.Workers["b1"].Routes[0] = "x"
	assert.Equal(t, "ipad", r.Workers["b1"].Routes[0], "a clone keeps its own routes")
}

// Defect 74: a worker that advertised in its heartbeat is dealt its own
// tiers at width min(width, slots); one that advertised nothing, or read no
// slots, keeps nova-config's shape; kin are untouched; the input is not
// changed.
func TestAdvertisedWidthAndTiers(t *testing.T) {
	t.Parallel()
	ro := Roster{
		Workers: map[string]Worker{
			"b1": {Name: "b1", Width: 8, Tiers: store.Tiers, Harness: WorkerHarness},
			"b2": {Name: "b2", Width: 8, Tiers: store.Tiers, Harness: WorkerHarness},
			"b3": {Name: "b3", Width: 4, Tiers: store.Tiers, Harness: WorkerHarness},
			"b4": {Name: "b4", Width: 2, Tiers: store.Tiers, Harness: WorkerHarness},
		},
		Kin: map[string]Kin{"k1": {Name: "k1", Width: 3, Tiers: []string{"frontier"}}},
	}
	got := ro.Advertised(map[string]store.Row{
		"b1": {Name: "b1", Session: "s", Tiers: "flash", SlotsTotal: 3},
		"b2": {Name: "b2", Session: "s", SlotsTotal: 3},      // advertised no tiers: nova-config's shape
		"b3": {Name: "b3", Session: "s", Tiers: "flash,pro"}, // no slots read: width stays
		"b4": {Name: "b4", Session: "s", Tiers: "pro", SlotsTotal: 6},
		"k1": {Name: "k1", Session: "s", Tiers: "flash", SlotsTotal: 1},
	}, "")
	assert.Equal(t, []string{"flash"}, got.Workers["b1"].Tiers)
	assert.Equal(t, 3, got.Workers["b1"].Width)
	assert.Equal(t, store.Tiers, got.Workers["b2"].Tiers)
	assert.Equal(t, 8, got.Workers["b2"].Width)
	assert.Equal(t, []string{"flash", "pro"}, got.Workers["b3"].Tiers)
	assert.Equal(t, 4, got.Workers["b3"].Width)
	assert.Equal(t, 2, got.Workers["b4"].Width, "slots above the cores-cap width never widen it")
	assert.Equal(t, ro.Kin["k1"], got.Kin["k1"])
	assert.Equal(t, 8, ro.Workers["b1"].Width, "the input roster is not changed")
	assert.Equal(t, store.Tiers, ro.Workers["b1"].Tiers)
}

// TestAdvertisedDropsAWorkerBehindTheRun: a worker whose row's binary is
// below the run's release serves no tier (its heartbeat is a build whose take
// receipt may not match the run's; defect D3, 2026-11-07), whatever it
// advertised; a row at the run's release or above keeps its advertisement;
// a row whose version is unknown ("" or not a release) is behind; a run that
// is not a release (a dev build) compares nothing. Kin are untouched.
func TestAdvertisedDropsAWorkerBehindTheRun(t *testing.T) {
	t.Parallel()
	ro := Roster{
		Workers: map[string]Worker{
			"b1": {Name: "b1", Width: 8, Tiers: store.Tiers, Harness: WorkerHarness},
			"b2": {Name: "b2", Width: 8, Tiers: store.Tiers, Harness: WorkerHarness},
			"b3": {Name: "b3", Width: 8, Tiers: store.Tiers, Harness: WorkerHarness},
			"b4": {Name: "b4", Width: 8, Tiers: store.Tiers, Harness: WorkerHarness},
		},
		Kin: map[string]Kin{"k1": {Name: "k1", Width: 3, Tiers: []string{"frontier"}}},
	}
	rows := map[string]store.Row{
		"b1": {Name: "b1", Session: "s", Tiers: "flash,pro", SlotsTotal: 4, Version: "v2.0.5"},
		"b2": {Name: "b2", Session: "s", Tiers: "flash,pro", SlotsTotal: 4, Version: "v2.0.6"},
		"b3": {Name: "b3", Session: "s", Tiers: "flash,pro", SlotsTotal: 4}, // no version in its heartbeat: a build before the version was carried
		"b4": {Name: "b4", Session: "s", Tiers: "flash,pro", SlotsTotal: 4, Version: "v2.1.0"},
		"k1": {Name: "k1", Session: "s"},
	}
	got := ro.Advertised(rows, "v2.0.6")
	assert.Empty(t, got.Workers["b1"].Tiers, "below the run: serves no tier")
	assert.Equal(t, []string{"flash", "pro"}, got.Workers["b2"].Tiers, "at the run's release")
	assert.Empty(t, got.Workers["b3"].Tiers, "no version is below every release")
	assert.Equal(t, []string{"flash", "pro"}, got.Workers["b4"].Tiers, "above the run")
	assert.Equal(t, 4, got.Workers["b1"].Width, "the width is the row's; only the tiers go")
	assert.Equal(t, ro.Kin["k1"], got.Kin["k1"])
	dev := ro.Advertised(rows, "dev+0123456789ab")
	assert.Equal(t, []string{"flash", "pro"}, dev.Workers["b1"].Tiers, "a run that is not a release compares nothing")
	assert.Equal(t, []string{"flash", "pro"}, dev.Workers["b3"].Tiers)
	assert.Equal(t, store.Tiers, ro.Workers["b1"].Tiers, "the input roster is not changed")
}

// TestBehind: have is behind want when want is a release and have is not,
// or is a lower release; never when want is not a release.
func TestBehind(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		have, want string
		behind     bool
	}{
		{"v2.0.5", "v2.0.6", true}, {"v2.0.6", "v2.0.6", false}, {"v2.1.0", "v2.0.6", false}, {"v1.9.9", "v2.0.6", true},
		{"", "v2.0.6", true}, {"dev+0123456789ab", "v2.0.6", true}, {"v2.0.5", "dev", false}, {"", "", false}, {"v2.0.5", "v2.0.0-test", false},
	} {
		assert.Equal(t, c.behind, Behind(c.have, c.want), "%q behind %q", c.have, c.want)
	}
}
