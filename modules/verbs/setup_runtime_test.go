package verbs

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/store"
	"testing"
)

type runtimeStore struct {
	ready   bool
	actions int
}

func (s *runtimeStore) Ready(context.Context) (bool, error) { return s.ready, nil }
func (s *runtimeStore) Install(context.Context) error       { s.ready = true; s.actions++; return nil }

type runtimeWork struct {
	services, workers, smoke bool
	actions                  int
}

func (w *runtimeWork) ServicesReady(context.Context, []string) (bool, error) { return w.services, nil }
func (w *runtimeWork) InstallServices(context.Context, []string) error {
	w.services = true
	w.actions++
	return nil
}
func (w *runtimeWork) WorkersReady(context.Context) (bool, error) { return w.workers, nil }
func (w *runtimeWork) InstallWorkers(context.Context) error {
	w.workers = true
	w.actions++
	return nil
}
func (w *runtimeWork) SmokeReady(context.Context) (bool, error) { return w.smoke, nil }
func (w *runtimeWork) RunSmoke(context.Context) error           { w.smoke = true; w.actions++; return nil }
func TestRuntimeSetupOwnerChecksAreReverified(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := &runtimeStore{}
	w := &runtimeWork{}
	r := RuntimeSetup{Store: st, Workload: w}
	for _, step := range []int{StepStore, StepSmoke} {
		for round := 0; round < 2; round++ {
			check, err := r.Verify(ctx, step, SetupInput{})
			if err != nil {
				t.Fatal(step, err)
			}
			if check.Action {
				if err = r.Act(ctx, step, SetupInput{}); err != nil {
					t.Fatal(step, err)
				}
				check, err = r.Verify(ctx, step, SetupInput{})
			}
			if err != nil || !check.Verified {
				t.Fatal(step, check, err)
			}
		}
	}
	if st.actions != 1 || w.actions != 1 {
		t.Fatal(st.actions, w.actions)
	}
	st.ready = false
	check, err := r.Verify(ctx, StepStore, SetupInput{})
	if err != nil || check.Verified || !check.Action {
		t.Fatal(check, err)
	}
}

// A service is an enabled nova-config provider record with a key, named
// once; any other name refuses, naming the nova-config verb that fixes it.
func TestRuntimeSetupUnknownServicesFailClosed(t *testing.T) {
	t.Parallel()
	list := `{"result":{"verb":"provider list","status":"ok","exit":0},"facts":{"kind":"provider","rows":4},"items":[` +
		`{"kind":"provider","fields":{"name":"deepseek","url":"https://api.deepseek.com","api":"openai","key":"DEEPSEEK_API_KEY","models_url":"https://api.deepseek.com/models","enabled":true}},` +
		`{"kind":"provider","fields":{"name":"ollama","url":"http://127.0.0.1:11434","api":"anthropic","key":"","enabled":true}},` +
		`{"kind":"provider","fields":{"name":"off","url":"https://off.example","api":"openai","key":"OFF_API_KEY","enabled":false}},` +
		`{"kind":"provider","fields":{"name":"openrouter","url":"https://openrouter.ai/api","api":"openai","key":"OPENROUTER_API_KEY","models_url":"https://openrouter.ai/api/v1/models","enabled":true}}]}`
	r := RuntimeSetup{Services: FleetServices{Command: func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name != "nova-config" || strings.Join(args, " ") != "provider list --json" {
			t.Fatalf("unexpected %s %v", name, args)
		}
		return []byte(list), nil
	}}}
	ctx := context.Background()
	for value, want := range map[string]string{"unknown": "nova-config provider add unknown --url", "deepseek,deepseek": "named twice", "deepseek,": "nova-config provider add  --url",
		"off": "is no enabled nova-config provider record", "ollama": "nova-config provider set ollama --key <SECRET_NAME>"} {
		if _, err := r.setupServices(ctx, value); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", value, err, want)
		}
	}
	chosen, err := r.setupServices(ctx, "openrouter,deepseek")
	if err != nil || len(chosen) != 2 || chosen[0].Name != "deepseek" || chosen[0].Key != "DEEPSEEK_API_KEY" || chosen[1].ModelsURL != "https://openrouter.ai/api/v1/models" {
		t.Fatal(chosen, err)
	}
	if none, err := r.setupServices(ctx, "none"); err != nil || none != nil {
		t.Fatal(none, err)
	}
}

type runtimeRun struct{ ready bool }

func (r *runtimeRun) Ready(context.Context, string, string) (bool, error) { return r.ready, nil }
func TestRuntimeSetupWalkTwiceAndRegression(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := store.NewFake()
	st := &runtimeStore{}
	worker := &runtimeWork{}
	run := &runtimeRun{}
	exists := false
	fleetUp := true
	plays := 0
	played := map[string]bool{}
	service := FleetService{Name: "sprint-run", Machine: "bench-a", Seat: "swarm-bench-a", Keys: []string{sprintPasswordName}, Argv: []string{"/bin/nova-sprint", "run"}}
	cmd := func(_ context.Context, name string, args ...string) ([]byte, error) {
		switch name {
		case "nova-bus":
			return []byte("WHO OK present=1\nalice\t1m\n"), nil
		case "nova-fleet":
			if !fleetUp {
				return nil, errors.New("fleet down")
			}
			if args[0] == "services" {
				plays++
				run.ready = true
			}
			if args[0] == "runner-packages" || args[0] == "netwatch" {
				// check mode: the first run of each play would change bench-a; the play itself then runs once
				if args[1] != "--check" {
					plays++
					played[args[0]] = true
				}
				changed := "1"
				if played[args[0]] {
					changed = "0"
				}
				return []byte("PLAY RECAP ****\nbench-a : ok=2 changed=" + changed + " unreachable=0 failed=0 skipped=0 rescued=0 ignored=0\n"), nil
			}
			return nil, nil
		case "nova-secrets":
			return nil, nil
		case "nova-config":
			if args[0] == "machine" {
				return []byte(`{"result":{"verb":"machine list","status":"ok","exit":0},"facts":{"kind":"machine","rows":1},"items":[{"kind":"machine","fields":{"name":"bench-a","roles":"bench,services","cores":8}}]}`), nil
			}
			if args[1] == "add" {
				exists = true
				return nil, nil
			}
			items := []any{}
			if exists {
				items = append(items, map[string]any{"kind": "service", "fields": map[string]any{"name": service.Name, "machine": service.Machine, "argv": service.Argv, "seat": "swarm-bench-a", "keys": sprintPasswordName, "every": 0, "keepalive": true, "enabled": true, "env": map[string]string{}, "log": ""}})
			}
			b, _ := json.Marshal(map[string]any{"result": map[string]any{"verb": "service list", "status": "ok", "exit": 0}, "facts": map[string]any{"kind": "service", "rows": len(items)}, "items": items})
			return b, nil
		}
		t.Fatalf("unexpected command %s", name)
		return nil, nil
	}
	c := Choices{Store: db, Actor: "alice", Now: func() time.Time { return time.Unix(1000, 0) }}
	transport := dashboardRoundTrip(func(req *http.Request) (*http.Response, error) {
		body := "ok"
		if req.URL.Path == "/api/sprint" {
			body = `{"ok":true,"data":{"epoch":1}}`
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})
	r := RuntimeSetup{Prerequisites: SetupPrerequisites{Env: ExecEnvironment{Choices: c, Command: cmd, Getenv: func(string) string { return "" }}, Pin: "v1.6.20", Installed: func(context.Context) (string, error) { return "v1.6.29", nil }}, Plays: FleetPlays{Command: cmd}, Store: st, Run: run, Workload: worker, Services: FleetServices{Command: cmd}, Role: SprintRoleBootstrap{Secrets: NovaSecrets{Seat: "studio", Store: "/store", KeyFile: "/key"}, Grants: FleetGrants{Store: "/store", KeyFile: "/key", Pins: "/pins", ControlSeat: "studio", Command: cmd}}, Snapshot: db, RunService: service, DefaultRunHost: "bench-a", Dashboards: map[string]DashboardTarget{"tailnet": {URL: "http://host"}}, Dashboard: DashboardProbe{Transport: transport}}
	in := SetupInput{Actor: "alice", Dash: "tailnet", Services: "none"}
	for round := 0; round < 2; round++ {
		for step := 1; step <= SetupSteps; step++ {
			if step == StepWorkers && round == 0 { // no commit identity yet: up asks the human, and no act makes it true
				check, err := r.Verify(ctx, step, in)
				if err != nil || check.Verified || check.Action || !strings.Contains(check.Line, "ASK the human which forge account") {
					t.Fatal(step, check, err)
				}
				setIdentity(t, db)
			}
			check, err := r.Verify(ctx, step, in)
			if err != nil {
				t.Fatal(step, err)
			}
			if !check.Verified && check.Action {
				if err = r.Act(ctx, step, in); err != nil {
					t.Fatal(step, err)
				}
				check, err = r.Verify(ctx, step, in)
			}
			if err != nil || !check.Verified {
				t.Fatal(step, check, err)
			}
		}
	}
	if st.actions != 1 || worker.actions != 3 || plays != 4 {
		t.Fatal(st.actions, worker.actions, plays)
	}
	fleetUp = false
	check, err := r.Verify(ctx, 1, in)
	if err != nil || check.Verified || check.Next != "nova-fleet check" {
		t.Fatal(check, err)
	}
}
func TestRuntimeSetupAsksBeforeChoosingDashboard(t *testing.T) {
	t.Parallel()
	db := store.NewFake()
	choices := Choices{Store: db, Actor: "alice", Now: func() time.Time { return time.Unix(1000, 0) }}
	r := RuntimeSetup{Prerequisites: SetupPrerequisites{Env: ExecEnvironment{Choices: choices}}}
	check, err := r.Verify(context.Background(), StepDashboard, SetupInput{})
	if err != nil || check.Verified || check.Action || !strings.Contains(check.Line, "ASK the human") || !strings.Contains(check.Next, "--dash tailnet") {
		t.Fatal(check, err)
	}
	_, saved, err := choices.Get(context.Background(), "dashboard")
	if err != nil || saved {
		t.Fatal("choice saved before asking", err)
	}
}
func TestRuntimeSetupFirstTimeRefusesUnhookedCoordinator(t *testing.T) {
	t.Parallel()
	db := store.NewFake()
	choices := Choices{Store: db, Actor: "rowan", Now: func() time.Time { return time.Unix(1000, 0) }}
	command := func(_ context.Context, name string, args ...string) ([]byte, error) {
		switch name {
		case "nova-bus":
			return []byte("WHO OK present=0\n"), nil
		default:
			return nil, nil
		}
	}
	runtime := RuntimeSetup{Prerequisites: SetupPrerequisites{Env: ExecEnvironment{Choices: choices, Command: command, Getenv: func(string) string { return "" }}, Pin: "v1.6.20", Installed: func(context.Context) (string, error) { return "v1.6.29", nil }}, Store: &runtimeStore{ready: true}}
	result := (&Engine{Actor: "rowan", Store: upStore(true), Bus: &fakeBus{}, Now: upNow, Setup: runtime, Lock: setupLeaseFake{}}).Execute(context.Background(), []string{"up"})
	want := "SPRINT REFUSED up: rowan is not on the bus: " + busRecipeFor("rowan") + "\n"
	if result.Exit != 1 || result.Output != want {
		t.Fatal(result)
	}
}

// The bench role is the only word: the run machine is a worker bench when
// it has the role.
func TestWorkerBenchesIncludeTheRunMachineWhenItIsABench(t *testing.T) {
	t.Parallel()
	got := WorkerBenches([]FleetMachine{{Name: "studio", Roles: []string{"services", "bench"}}, {Name: "edge", Roles: []string{"services"}}, {Name: "amd-1", Roles: []string{"bench"}}})
	if strings.Join(got, ",") != "studio,amd-1" {
		t.Fatal(got)
	}
}

// behindRun is a run whose lock names an older build until the services
// play restarts it.
type behindRun struct{ behind bool }

func (r *behindRun) Ready(context.Context, string, string) (bool, error) {
	if r.behind {
		return false, &RunNotReady{Why: "run on bench-a is build v2.0.36, below this build's v2.0.37", Behind: true}
	}
	return true, nil
}

// The run step restarts a run whose process is an older build than this
// one (its lock names the build; the binary on disk is not read), through
// the same services play naming its record; a current run is applied,
// never restarted.
func TestRuntimeSetupRestartsARunOfAnOlderBuild(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	run := &behindRun{behind: true}
	service := FleetService{Name: "sprint-run", Machine: "bench-a", Seat: "swarm-bench-a", Keys: []string{sprintPasswordName}, Argv: []string{"/bin/nova-sprint", "run"}}
	var plays [][]string
	cmd := func(_ context.Context, name string, args ...string) ([]byte, error) {
		switch name {
		case "nova-fleet":
			if args[0] != "services" {
				return nil, nil
			}
			plays = append(plays, args)
			if slices.Contains(args, "nova_service_restart=sprint-run") {
				run.behind = false
			}
			return nil, nil
		case "nova-config":
			item := map[string]any{"kind": "service", "fields": map[string]any{"name": service.Name, "machine": service.Machine, "argv": service.Argv, "seat": "swarm-bench-a", "keys": sprintPasswordName, "every": 0, "keepalive": true, "enabled": true, "env": map[string]string{}, "log": ""}}
			b, _ := json.Marshal(map[string]any{"result": map[string]any{"verb": "service list", "status": "ok", "exit": 0}, "facts": map[string]any{"kind": "service", "rows": 1}, "items": []any{item}})
			return b, nil
		}
		return nil, nil
	}
	c := Choices{Store: store.NewFake(), Actor: "alice", Now: func() time.Time { return time.Unix(1000, 0) }}
	r := RuntimeSetup{Prerequisites: SetupPrerequisites{Env: ExecEnvironment{Choices: c, Command: cmd}}, Run: run, Services: FleetServices{Command: cmd}, Role: SprintRoleBootstrap{Secrets: NovaSecrets{Seat: "studio", Store: "/store", KeyFile: "/key"}, Grants: FleetGrants{Store: "/store", KeyFile: "/key", Pins: "/pins", ControlSeat: "studio", Command: cmd}}, RunService: service, DefaultRunHost: "bench-a"}
	in := SetupInput{Actor: "alice"}
	restart := []string{"services", "--", "-l", "bench-a", "-e", "nova_service_only=sprint-run", "-e", "nova_service_restart=sprint-run"}
	if err := r.Act(ctx, StepRun, in); err != nil || len(plays) != 1 || !slices.Equal(plays[0], restart) || run.behind {
		t.Fatal(err, plays)
	}
	if err := r.Act(ctx, StepRun, in); err != nil || len(plays) != 2 || !slices.Equal(plays[1], restart[:len(restart)-2]) {
		t.Fatal(err, plays)
	}
}
