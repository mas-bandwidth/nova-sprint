package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/roster"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/store"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/verbs"
)

// fleetFake is nova-config and nova-fleet for the workload: the machine
// list it was given, the service records added through it, and every
// argv it was asked to run, in order.
type fleetFake struct {
	machines  string // the items of machine list --json
	providers string // the items of provider list --json: "" is workloadProviders, "none" none
	rows      int
	services  []map[string]any
	calls     [][]string
	fail      map[string]error // by the call's first two words
}

func (f *fleetFake) command(_ context.Context, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, append([]string{name}, args...))
	if err := f.fail[name+" "+args[0]]; err != nil {
		return nil, err
	}
	switch {
	case name == "nova-config" && args[0] == "machine":
		return []byte(fmt.Sprintf(`{"result":{"verb":"machine list","status":"ok","exit":0},"facts":{"kind":"machine","rows":%d},"items":[%s]}`, f.rows, f.machines)), nil
	case name == "nova-config" && args[0] == "provider":
		items := cmp.Or(f.providers, workloadProviders)
		if items == "none" {
			items = ""
		}
		return []byte(fmt.Sprintf(`{"result":{"verb":"provider list","status":"ok","exit":0},"facts":{"kind":"provider","rows":%d},"items":[%s]}`, strings.Count(items, `"kind"`), items)), nil
	case name == "nova-config" && args[0] == "service" && args[1] == "list":
		items := []map[string]any{}
		for _, s := range f.services {
			items = append(items, map[string]any{"kind": "service", "fields": s})
		}
		out, err := json.Marshal(map[string]any{"result": map[string]any{"verb": "service list", "status": "ok", "exit": 0}, "facts": map[string]any{"kind": "service", "rows": len(items)}, "items": items})
		return out, err
	case name == "nova-config" && args[0] == "service" && args[1] == "add":
		f.services = append(f.services, serviceAdded(args))
	}
	return nil, nil
}

// serviceAdded is the record a service add's flags describe, as service
// list --json would return it.
func serviceAdded(args []string) map[string]any {
	flag := func(name string) string {
		i := slices.Index(args, name)
		return args[i+1]
	}
	var argv []string
	var env map[string]string
	_ = json.Unmarshal([]byte(flag("--argv")), &argv)
	_ = json.Unmarshal([]byte(flag("--env")), &env)
	return map[string]any{"name": args[2], "machine": flag("--machine"), "seat": flag("--seat"), "keys": flag("--keys"), "argv": argv, "every": 0, "keepalive": true, "enabled": true, "env": env, "log": ""}
}

// Two benches and studio, which runs the sprint and is not a bench here
// (a run machine with the bench role gets a worker like any bench); amd-2
// has no cores.
const workloadMachines = `{"kind":"machine","fields":{"name":"studio","address":"100.100.1.2","roles":"services","cores":8}},` +
	`{"kind":"machine","fields":{"name":"amd-1","address":"100.100.1.5","roles":"bench,runner","cores":16}},` +
	`{"kind":"machine","fields":{"name":"amd-2","address":"100.100.1.6","roles":"bench"}}`

// The provider records: two keyed and enabled, one keyless (a local
// model), one disabled.
const workloadProviders = `{"kind":"provider","fields":{"name":"deepseek","url":"https://api.deepseek.com","api":"openai","key":"DEEPSEEK_API_KEY","enabled":true}},` +
	`{"kind":"provider","fields":{"name":"ollama","url":"http://127.0.0.1:11434","api":"anthropic","key":"","enabled":true}},` +
	`{"kind":"provider","fields":{"name":"old","url":"https://old.example","api":"openai","key":"OLD_API_KEY","enabled":false}},` +
	`{"kind":"provider","fields":{"name":"openrouter","url":"https://openrouter.ai/api","api":"openai","key":"OPENROUTER_API_KEY","enabled":true}}`

func workloadRun() verbs.FleetService {
	return verbs.FleetService{Name: "sprint-run", Machine: "studio", Seat: "studio", Keys: []string{"NOVA_BUS_PASSWORD", "NOVA_SPRINT_PG_PASSWORD"},
		Env: map[string]string{"NOVA_PG_DSN": "postgres://nova_sprint@db:5432/nova", "NOVA_BUS_REDIS": "100.100.1.3:6379", "NOVA_BUS_USER": "sprint", "NOVA_PG_PASSWORD_ENV": "NOVA_SPRINT_PG_PASSWORD"}}
}

type snapReader struct{ snap store.Snapshot }

func (s snapReader) Snapshot(context.Context) (store.Snapshot, error) { return s.snap, nil }

func testWorkload(f *fleetFake, rows map[string]store.Row, present map[string]bool) productionWorkload {
	return productionWorkload{services: verbs.FleetServices{Command: f.command}.For("rowan", "nova-sprint up 9/10 workers"), run: workloadRun(),
		store:   snapReader{store.Snapshot{Epoch: 1, Rows: rows}},
		present: func(context.Context) (map[string]bool, error) { return present, nil },
		lastLine: func(_ context.Context, machine, service string) string {
			return fmt.Sprintf("%q", "last of "+service+" on "+machine)
		},
		version: func(context.Context, string) error { return nil }}
}

// One record per worker bench, exactly the worker's flags, its own seat,
// the keys (GH_GATE_TOKEN, its git's one github credential, among them)
// and environment sprint-run's store and bus need; one
// nova-fleet play limited to those benches applies them all.
func TestInstallWorkersWritesOneRecordPerBenchAndOnePlay(t *testing.T) {
	t.Parallel()
	f := &fleetFake{machines: workloadMachines, rows: 3}
	if err := testWorkload(f, nil, nil).InstallWorkers(context.Background()); err != nil {
		t.Fatal(err)
	}
	var adds, plays [][]string
	for _, c := range f.calls {
		if len(c) > 2 && c[1] == "service" && c[2] == "add" {
			adds = append(adds, c)
		}
		if c[0] == "nova-fleet" {
			plays = append(plays, c)
		}
	}
	want := []string{"nova-config", "service", "add", "sprint-worker-amd-1", "--machine", "amd-1",
		"--argv", `["nova-sprint","worker","--as","amd-1","--work-root",".local/share/nova-sprint/work","--root",".local/state/nova-worker/amd-1","--state-dir",".local/state"]`,
		"--keepalive", "true", "--enabled", "true",
		"--env", `{"NOVA_BUS_REDIS":"100.100.1.3:6379","NOVA_BUS_USER":"sprint","NOVA_PG_DSN":"postgres://nova_sprint@db:5432/nova"}`,
		"--seat", "amd-1", "--keys", "DEEPSEEK_API_KEY,GH_GATE_TOKEN,NOVA_BUS_PASSWORD,NOVA_SPRINT_PG_PASSWORD,OPENROUTER_API_KEY",
		"--actor", "rowan", "--reason", "nova-sprint up 9/10 workers"}
	if len(adds) != 2 || !slices.Equal(adds[0], want) || adds[1][3] != "sprint-worker-amd-2" {
		t.Fatalf("records:\n%q\nwant\n%q", adds, want)
	}
	play := []string{"nova-fleet", "services", "--", "-l", "amd-1,amd-2", "-e", "nova_service_only=sprint-worker-amd-1,sprint-worker-amd-2"}
	if len(plays) != 1 || !slices.Equal(plays[0], play) {
		t.Fatalf("plays %q, want %q", plays, play)
	}
	// Again: the records exist and match, nothing is added, the play runs.
	f.calls = nil
	if err := testWorkload(f, nil, nil).InstallWorkers(context.Background()); err != nil || slices.ContainsFunc(f.calls, func(c []string) bool { return len(c) > 2 && c[2] == "add" }) {
		t.Fatal(err, f.calls)
	}
}

// A worker process older than this build (the build it beats is its own,
// worker.BuildEnv, never the binary on disk) is restarted once, through the
// same play naming its record; the act waits until its row leaves the old
// process's session, and the walk then waits for the new process's beat,
// never restarting it again. A current process is not restarted.
func TestWorkersBehindThisBuildAreRestartedOnce(t *testing.T) {
	t.Parallel()
	f := &fleetFake{machines: workloadMachines, rows: 3}
	rows := map[string]store.Row{"amd-1": {Name: "amd-1", State: "up", Session: "s1", Version: "v2.0.37"}, "amd-2": {Name: "amd-2", State: "up", Session: "s2", Version: "v2.0.36"}}
	w := testWorkload(f, rows, map[string]bool{"amd-1": true, "amd-2": true})
	w.release = "v2.0.37"
	pauses := 0
	w.pause = func(context.Context, time.Duration) error { // the restarted process hooks, then beats its build
		pauses++
		switch pauses {
		case 1:
			rows["amd-2"] = store.Row{Name: "amd-2", State: "up", Session: "s3"}
		case 2:
			rows["amd-2"] = store.Row{Name: "amd-2", State: "up", Session: "s3", Version: "v2.0.37"}
		}
		return nil
	}
	ok, err := w.WorkersReady(context.Background())
	var nr *verbs.WorkloadNotReady
	if ok || !errors.As(err, &nr) || nr.Why != "amd-2's worker process is build v2.0.36, below this build's v2.0.37" || !strings.Contains(nr.Fix, "restarts each worker named once") || pauses != 0 {
		t.Fatal(ok, err, pauses)
	}
	if err = w.InstallWorkers(context.Background()); err != nil || pauses != 1 {
		t.Fatal(err, pauses)
	}
	play := []string{"nova-fleet", "services", "--", "-l", "amd-1,amd-2", "-e", "nova_service_only=sprint-worker-amd-1,sprint-worker-amd-2", "-e", "nova_service_restart=sprint-worker-amd-2"}
	if last := f.calls[len(f.calls)-1]; !slices.Equal(last, play) {
		t.Fatalf("play %q, want %q", last, play)
	}
	if ok, err = w.WorkersReady(context.Background()); !ok || err != nil || pauses != 2 {
		t.Fatal(ok, err, pauses)
	}
	if err = w.InstallWorkers(context.Background()); err != nil || slices.ContainsFunc(f.calls[len(f.calls)-1], func(a string) bool { return strings.HasPrefix(a, "nova_service_restart=") }) {
		t.Fatal(err, f.calls[len(f.calls)-1])
	}
}

// A worker behind this build whose bench's binary on disk is old too (its
// install failed, or up runs from a newer binary than the fleet's) is never
// restarted: it would give back its hand and come back on the same old
// binary, on every up. It is named with the install that fixes it; a bench
// whose disk binary is this build is restarted as before.
func TestABehindWorkerOnAnOldDiskBinaryIsNamedNotRestarted(t *testing.T) {
	t.Parallel()
	f := &fleetFake{machines: workloadMachines, rows: 3}
	rows := map[string]store.Row{"amd-1": {Name: "amd-1", State: "up", Session: "s1", Version: "v2.0.36"}, "amd-2": {Name: "amd-2", State: "up", Session: "s2", Version: "v2.0.36"}}
	w := testWorkload(f, rows, map[string]bool{"amd-1": true, "amd-2": true})
	w.release = "v2.0.37"
	w.version = func(_ context.Context, bench string) error {
		if bench == "amd-1" {
			return &verbs.OperationError{Problem: "amd-1's nova-sprint is v2.0.36, not v2.0.37", Fix: "nova-fleet install --repo mas-bandwidth/nova-sprint --tag v2.0.37 amd-1", Exit: 1}
		}
		return nil
	}
	w.pause = func(context.Context, time.Duration) error { // amd-2's restarted process hooks a new session
		rows["amd-2"] = store.Row{Name: "amd-2", State: "up", Session: "s3"}
		return nil
	}
	err := w.InstallWorkers(context.Background())
	var nr *verbs.WorkloadNotReady
	if !errors.As(err, &nr) || !strings.Contains(nr.Why, "amd-1") || !strings.Contains(nr.Fix, "nova-fleet install") || strings.Contains(nr.Why, "amd-2") {
		t.Fatalf("err %v, want a refusal naming amd-1 only, with the install", err)
	}
	play := []string{"nova-fleet", "services", "--", "-l", "amd-1,amd-2", "-e", "nova_service_only=sprint-worker-amd-1,sprint-worker-amd-2", "-e", "nova_service_restart=sprint-worker-amd-2"}
	if last := f.calls[len(f.calls)-1]; !slices.Equal(last, play) {
		t.Fatalf("play %q, want %q: amd-1 is not restarted, amd-2 is", last, play)
	}
}

// A worker hooked but not yet beaten (a new session clears the row's
// build) is waited for, beatWait at most, then named; it is never restarted.
func TestWorkerNotYetBeatenIsWaitedForNeverRestarted(t *testing.T) {
	t.Parallel()
	f := &fleetFake{machines: workloadMachines, rows: 3}
	rows := map[string]store.Row{"amd-1": {Name: "amd-1", State: "up", Session: "s1", Version: "v2.0.37"}, "amd-2": {Name: "amd-2", State: "up", Session: "s2"}}
	w := testWorkload(f, rows, map[string]bool{"amd-1": true, "amd-2": true})
	w.release = "v2.0.37"
	var waited time.Duration
	w.pause = func(_ context.Context, d time.Duration) error { waited += d; return nil }
	ok, err := w.WorkersReady(context.Background())
	var nr *verbs.WorkloadNotReady
	if ok || !errors.As(err, &nr) || !strings.Contains(nr.Why, "the worker on amd-2 hooked but has not beaten its build in 1m30s") || !strings.Contains(nr.Why, "it is not restarted") || waited != beatWait {
		t.Fatal(ok, err, waited)
	}
	if err = w.InstallWorkers(context.Background()); err != nil || slices.ContainsFunc(f.calls[len(f.calls)-1], func(a string) bool { return strings.HasPrefix(a, "nova_service_restart=") }) {
		t.Fatal(err, f.calls[len(f.calls)-1])
	}
	if ok, err = w.SmokeReady(context.Background()); ok || !errors.As(err, &nr) || !strings.Contains(nr.Why, "amd-2's worker process is not this build (not beaten yet)") {
		t.Fatal(ok, err)
	}
}

// A restarted worker whose row keeps the old process's session past
// beatWait is named by the act, not restarted again within it.
func TestRestartedWorkerStillOnItsOldSessionIsNamed(t *testing.T) {
	t.Parallel()
	f := &fleetFake{machines: workloadMachines, rows: 3}
	rows := map[string]store.Row{"amd-1": {Name: "amd-1", State: "up", Session: "s1", Version: "v2.0.37"}, "amd-2": {Name: "amd-2", State: "up", Session: "s2", Version: "v2.0.36"}}
	w := testWorkload(f, rows, map[string]bool{"amd-1": true, "amd-2": true})
	w.release = "v2.0.37"
	w.pause = func(context.Context, time.Duration) error { return nil }
	err := w.InstallWorkers(context.Background())
	var op *verbs.OperationError
	if !errors.As(err, &op) || !strings.Contains(op.Problem, "restarted the worker on amd-2, but after 1m30s its row still holds the session of the process it replaced") {
		t.Fatal(err)
	}
	if n := slices.IndexFunc(f.calls, func(c []string) bool { return c[0] == "nova-fleet" }); n != len(f.calls)-1 {
		t.Fatal("plays", f.calls)
	}
}

// A failed play is a refusal naming the benches and nova-fleet's cause; a
// record that differs is the record's own refusal, before any play.
func TestInstallWorkersRefusals(t *testing.T) {
	t.Parallel()
	f := &fleetFake{machines: workloadMachines, rows: 3, fail: map[string]error{"nova-fleet services": errors.New("amd-2: UNREACHABLE")}}
	err := testWorkload(f, nil, nil).InstallWorkers(context.Background())
	var op *verbs.OperationError
	if !errors.As(err, &op) || !strings.Contains(op.Problem, "amd-1,amd-2 failed: amd-2: UNREACHABLE") || !strings.Contains(op.Fix, "nova-fleet check") {
		t.Fatal(err)
	}
	f = &fleetFake{machines: workloadMachines, rows: 3}
	f.services = []map[string]any{{"name": "sprint-worker-amd-1", "machine": "amd-1", "seat": "amd-1", "keys": "", "argv": []string{"nova-sprint", "old"}, "keepalive": true, "enabled": true, "env": map[string]string{}}}
	err = testWorkload(f, nil, nil).InstallWorkers(context.Background())
	if !errors.As(err, &op) || !strings.Contains(op.Problem, "sprint-worker-amd-1 conflicts with setup") || slices.ContainsFunc(f.calls, func(c []string) bool { return c[0] == "nova-fleet" }) {
		t.Fatal(err, f.calls)
	}
	// the refusal is the exact service set that brings the record to setup's shape
	set := `nova-config service set sprint-worker-amd-1 --keys DEEPSEEK_API_KEY,GH_GATE_TOKEN,NOVA_BUS_PASSWORD,NOVA_SPRINT_PG_PASSWORD,OPENROUTER_API_KEY ` +
		`--argv '["nova-sprint","worker","--as","amd-1","--work-root",".local/share/nova-sprint/work","--root",".local/state/nova-worker/amd-1","--state-dir",".local/state"]' ` +
		`--env '<a JSON object of exactly NOVA_BUS_REDIS,NOVA_BUS_USER,NOVA_PG_DSN, as sprint-run's record holds them>' --actor <you> --reason <why>, then nova-sprint up again`
	if op.Fix != set {
		t.Fatalf("fix %q\nwant %q", op.Fix, set)
	}
	// no enabled provider record: no worker could reach a model
	f = &fleetFake{machines: workloadMachines, rows: 3, providers: `{"kind":"provider","fields":{"name":"old","url":"https://old.example","api":"openai","key":"OLD_API_KEY","enabled":false}}`}
	err = testWorkload(f, nil, nil).InstallWorkers(context.Background())
	if !errors.As(err, &op) || !strings.Contains(op.Problem, "no enabled provider record") || !strings.HasPrefix(op.Fix, "nova-config provider add <name> --url") || slices.ContainsFunc(f.calls, func(c []string) bool { return c[0] == "nova-fleet" || (len(c) > 2 && c[2] == "add") }) {
		t.Fatal(err, f.calls)
	}
}

// Step 7 asks the human for the sprint's commit identity when there is
// none, and then verifies only when every worker bench is on the bus and up in
// the store; through RuntimeSetup it is an act first, then a refusal
// naming each bench that is not, with its unit's last log line.
func TestWorkersReadyNamesEachBenchAndItsLog(t *testing.T) {
	t.Parallel()
	f := &fleetFake{machines: workloadMachines, rows: 3}
	rows := map[string]store.Row{"amd-1": {Name: "amd-1", State: "up", Role: "worker"}, "amd-2": {Name: "amd-2", State: "down", Role: "worker"}}
	w := testWorkload(f, rows, map[string]bool{"amd-1": true})
	ok, err := w.WorkersReady(context.Background())
	var nr *verbs.WorkloadNotReady
	if ok || !errors.As(err, &nr) || !strings.Contains(nr.Why, `1 of the worker benches are not hooked and up: amd-2 (not on the bus, store row down; last log line: "last of sprint-worker-amd-2 on amd-2")`) || strings.Contains(nr.Why, "amd-1 (") {
		t.Fatal(ok, err)
	}
	// No commit identity yet: a question for the human, no act, before any
	// bench is looked at.
	check, err := (verbs.RuntimeSetup{Workload: w, Snapshot: snapReader{store.Snapshot{Epoch: 1}}}).Verify(context.Background(), verbs.StepWorkers, verbs.SetupInput{})
	if err != nil || check.Verified || check.Action || !strings.Contains(check.Line, "the sprint has no commit identity\nASK the human") || !strings.HasPrefix(check.Next, "nova-sprint identity --name") {
		t.Fatalf("%+v %v", check, err)
	}
	withID := snapReader{store.Snapshot{Epoch: 1, Identity: store.Identity{Name: "Sprint Bot", Email: "1+bot@users.noreply.example.test"}}}
	check, err = (verbs.RuntimeSetup{Workload: w, Snapshot: withID}).Verify(context.Background(), verbs.StepWorkers, verbs.SetupInput{})
	if err != nil || check.Verified || !check.Action || check.Refusal == nil || !strings.Contains(check.Refusal.Problem, "amd-2 (not on the bus") || !strings.Contains(check.Refusal.Fix, "sprint-worker-<bench>") {
		t.Fatalf("%+v %v", check, err)
	}
	rows["amd-2"] = store.Row{Name: "amd-2", State: "up", Role: "worker"}
	w = testWorkload(f, rows, map[string]bool{"amd-1": true, "amd-2": true})
	if check, err = (verbs.RuntimeSetup{Workload: w, Snapshot: withID}).Verify(context.Background(), verbs.StepWorkers, verbs.SetupInput{}); err != nil || !check.Verified || !strings.Contains(check.Line, "probed with the policy's models") ||
		!strings.Contains(check.Line, "each committing as Sprint Bot <1+bot@users.noreply.example.test>: VERIFIED") {
		t.Fatalf("%+v %v", check, err)
	}
	// Every bench up, one at another version: not verified, naming it and
	// the install that fixes it (check's per-bench read).
	w.version = func(_ context.Context, m string) error {
		if m == "amd-2" {
			return serviceVersionRefusal("v2.1.0", m, "amd-2 reports v2.0.9, this binary is v2.1.0")
		}
		return nil
	}
	check, err = (verbs.RuntimeSetup{Workload: w, Snapshot: withID}).Verify(context.Background(), verbs.StepWorkers, verbs.SetupInput{})
	if err != nil || check.Verified || check.Refusal == nil || !strings.Contains(check.Refusal.Problem, "amd-2 reports v2.0.9") || !strings.Contains(check.Refusal.Fix, "--tag v2.1.0 amd-2") {
		t.Fatalf("%+v %v", check, err)
	}
	w.version = nil
	if ok, err := w.WorkersReady(context.Background()); ok || err == nil {
		t.Fatal("a workload with no version check verified")
	}
}

// Step 8: every worker row dealable; a bench with no cores is named, held
// at width 0, with the nova-config command that gives it cores.
func TestSmokeReadyNeedsEveryWorkerDealable(t *testing.T) {
	t.Parallel()
	f := &fleetFake{machines: workloadMachines, rows: 3}
	rows := map[string]store.Row{"amd-1": {Name: "amd-1", State: "up"}, "amd-2": {Name: "amd-2", State: "up"}}
	present := map[string]bool{"amd-1": true, "amd-2": true}
	ok, err := testWorkload(f, rows, present).SmokeReady(context.Background())
	var nr *verbs.WorkloadNotReady
	if ok || !errors.As(err, &nr) || nr.Why != "not every worker row is dealable: amd-2 is held at width 0: "+roster.NoCores || !strings.HasPrefix(nr.Fix, "nova-config machine set amd-2 --cores <n>") {
		t.Fatal(ok, err)
	}
	f.machines = strings.Replace(workloadMachines, `"roles":"bench"}`, `"roles":"bench","cores":4}`, 1)
	if ok, err = testWorkload(f, rows, present).SmokeReady(context.Background()); !ok || err != nil {
		t.Fatal(ok, err)
	}
	delete(present, "amd-1")
	if ok, err = testWorkload(f, rows, present).SmokeReady(context.Background()); ok || !errors.As(err, &nr) || !strings.Contains(nr.Why, "amd-1 is not hooked and up") {
		t.Fatal(ok, err)
	}
	if err = (productionWorkload{}).RunSmoke(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// "none" is a valid services choice and verifies.
func TestServicesNoneVerifies(t *testing.T) {
	t.Parallel()
	w := productionWorkload{}
	if ok, err := w.ServicesReady(context.Background(), nil); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if err := w.InstallServices(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
}

// The unit's last log line comes over the inventory's pinned ssh.
func TestLastServiceLogLineReadsTheUnitLogOverSSH(t *testing.T) {
	t.Parallel()
	var seen [][]string
	p := productionSetup{cfg: configForSetup(), command: func(_ context.Context, name string, args ...string) ([]byte, error) {
		seen = append(seen, append([]string{name}, args...))
		if name == "nova-config" {
			return []byte(`{"ansible_host":"100.100.1.6","ansible_user":"nova"}`), nil
		}
		return []byte("line one\nworker refused: missing --work-clone <dir>\n"), nil
	}}
	got := p.lastServiceLogLine(context.Background(), "amd-2", "sprint-worker-amd-2")
	if got != `"worker refused: missing --work-clone <dir>"` {
		t.Fatal(got)
	}
	want := []string{"ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10", "-o", "StrictHostKeyChecking=yes", "--", "nova@100.100.1.6", "tail", "-n", "1", ".local/state/nova/services/sprint-worker-amd-2.log"}
	if len(seen) != 2 || !slices.Equal(seen[1], want) {
		t.Fatalf("%q", seen)
	}
	p.command = func(context.Context, string, ...string) ([]byte, error) { return nil, errors.New("no route") }
	if got = p.lastServiceLogLine(context.Background(), "amd-2", "sprint-worker-amd-2"); !strings.Contains(got, "unreadable") || !strings.Contains(got, "no route") {
		t.Fatal(got)
	}
}

// The doctor's worker benches are the inventory's, each with its unit's
// last log line over ssh (check's worker lines, D14); one machine's alone
// for show; a process with no fleet configuration says so.
func TestDoctorReadsEveryBenchWorkerUnit(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var seen [][]string
	p := productionSetup{cfg: configForSetup(), command: func(_ context.Context, name string, args ...string) ([]byte, error) {
		mu.Lock()
		seen = append(seen, append([]string{name}, args...))
		mu.Unlock()
		switch {
		case name == "nova-config" && args[0] == "machine":
			return []byte(`{"result":{"verb":"machine list","status":"ok","exit":0},"facts":{"kind":"machine","rows":3},"items":[` + workloadMachines + `]}`), nil
		case name == "nova-config":
			return []byte(`{"ansible_host":"100.100.1.` + map[string]string{"amd-1": "5", "amd-2": "6"}[args[2]] + `","ansible_user":"nova"}`), nil
		case slices.Contains(args, "nova@100.100.1.5"):
			return []byte("SPRINT REFUSED worker: unknown flag --work-clone: nova-sprint help worker\n"), nil
		}
		return nil, errors.New("no route")
	}}
	p.runtime.Services = verbs.FleetServices{Command: p.command}
	d := fleetDoctor(credentials{}, p)
	units, err := d.Workers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []verbs.WorkerUnit{{Machine: "amd-1", Service: "sprint-worker-amd-1", LastLine: "SPRINT REFUSED worker: unknown flag --work-clone: nova-sprint help worker"},
		{Machine: "amd-2", Service: "sprint-worker-amd-2", Unread: "unreadable over ssh to nova@100.100.1.6 (no route)"}}
	if !slices.Equal(units, want) {
		t.Fatalf("%+v", units)
	}
	u, ok, err := d.Worker(context.Background(), "amd-1")
	if err != nil || !ok || u != want[0] {
		t.Fatalf("%+v %v %v", u, ok, err)
	}
	if u, ok, err = d.Worker(context.Background(), "studio"); err != nil || ok {
		t.Fatalf("%+v %v %v", u, ok, err)
	}
	if _, err = fleetDoctor(credentials{}, failedProductionSetup{errors.New("no hostname")}).Workers(context.Background()); err == nil || !strings.Contains(err.Error(), "no fleet configuration: no hostname") {
		t.Fatal(err)
	}
	if _, err = fleetDoctor(credentials{}, nil).Workers(context.Background()); err == nil || !strings.Contains(err.Error(), "no fleet configuration") {
		t.Fatal(err)
	}
	// show on a process with no fleet configuration prints the row alone.
	if u, ok, err = fleetDoctor(credentials{}, nil).Worker(context.Background(), "amd-1"); err != nil || ok {
		t.Fatalf("%+v %v %v", u, ok, err)
	}
}

// The Setup the engine really gets forwards every seam it type-asserts
// (section 40: up refused "the setup walk has no completion").
func TestProductionSetupForwardsEverySeam(t *testing.T) {
	t.Parallel()
	st := store.NewFake()
	env := verbs.ExecEnvironment{Choices: verbs.Choices{Store: st, Now: func() time.Time { return time.Unix(1000, 0) }}}
	setup, _ := makeProductionSetup(st, env, "alice", "v1.6.0", configForSetup())
	if _, ok := setup.(verbs.SetupCompletion); !ok {
		t.Fatal("no completion")
	}
	if _, ok := setup.(verbs.SetupHandoff); !ok {
		t.Fatal("no handoff")
	}
}

// The worker service records name their directories under the login's
// home; the worker takes a relative one there, never under its cwd.
func TestWorkerDirectoriesAreUnderHome(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{".local/state": "/home/nova/.local/state", "/abs/dir": "/abs/dir", "": ""} {
		if got := underHome("/home/nova", in); got != want {
			t.Fatalf("%q: %q, want %q", in, got, want)
		}
	}
}

// D15: a store or bus the run machine reaches on loopback is the run
// machine's fleet address on a bench, keeping user, port, database and
// query; an address that is not loopback is kept as it is.
func TestWorkerServiceStoreAndBusReachableFromTheBench(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ dsn, bus, wantDSN, wantBus string }{
		{"postgres://nova_sprint@127.0.0.1:5432/nova?sslmode=disable", "127.0.0.1:6379",
			"postgres://nova_sprint@studio.tail.ts.net:5432/nova?sslmode=disable", "studio.tail.ts.net:6379"},
		{"postgres://nova_sprint@localhost:5432/nova?sslmode=disable", "localhost:6379",
			"postgres://nova_sprint@studio.tail.ts.net:5432/nova?sslmode=disable", "studio.tail.ts.net:6379"},
		{"postgres://nova_sprint@[::1]:5432/nova", "[::1]:6379",
			"postgres://nova_sprint@studio.tail.ts.net:5432/nova", "studio.tail.ts.net:6379"},
		{"postgres://nova_sprint@100.76.29.55:5432/nova?sslmode=disable", "100.76.29.55:6379",
			"postgres://nova_sprint@100.76.29.55:5432/nova?sslmode=disable", "100.76.29.55:6379"},
	} {
		run := workloadRun()
		run.Env["NOVA_PG_DSN"], run.Env["NOVA_BUS_REDIS"] = c.dsn, c.bus
		env := workerService("amd-1", run, "studio.tail.ts.net", nil).Env
		if env["NOVA_PG_DSN"] != c.wantDSN || env["NOVA_BUS_REDIS"] != c.wantBus {
			t.Errorf("%s, %s: worker got %s, %s; want %s, %s", c.dsn, c.bus, env["NOVA_PG_DSN"], env["NOVA_BUS_REDIS"], c.wantDSN, c.wantBus)
		}
	}
}

// D15: a loopback store or bus with no fleet address for the run machine
// (no address, or not in the inventory) is a refusal naming the machine
// and how to give it one, before any record is written; a store that is
// not loopback needs no address.
func TestInstallWorkersRefusesLoopbackWithNoRunAddress(t *testing.T) {
	t.Parallel()
	noAddress := strings.Replace(workloadMachines, `"address":"100.100.1.2"`, `"address":""`, 1)
	notListed := workloadMachines[strings.Index(workloadMachines, `{"kind":"machine","fields":{"name":"amd-1"`):]
	for _, c := range []struct {
		machines string
		rows     int
	}{{noAddress, 3}, {notListed, 2}} {
		machines := c.machines
		f := &fleetFake{machines: machines, rows: c.rows}
		w := testWorkload(f, nil, nil)
		w.run.Env["NOVA_PG_DSN"] = "postgres://nova_sprint@LOCALHOST:5432/nova?sslmode=disable"
		err := w.InstallWorkers(context.Background())
		var op *verbs.OperationError
		if !errors.As(err, &op) || !strings.Contains(op.Problem, "studio") || !strings.Contains(op.Fix, "nova-config machine set studio --address") ||
			slices.ContainsFunc(f.calls, func(c []string) bool { return len(c) > 2 && c[2] == "add" }) {
			t.Fatal(err, f.calls)
		}
		f = &fleetFake{machines: machines, rows: c.rows}
		if err := testWorkload(f, nil, nil).InstallWorkers(context.Background()); err != nil {
			t.Fatal("a store that is not loopback needs no run address:", err)
		}
	}
}
