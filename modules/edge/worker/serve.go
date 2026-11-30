package worker

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mas-bandwidth/nova-sprint/modules/edge"
	"github.com/mas-bandwidth/nova-sprint/modules/edge/forge"
)

// Config is one worker as `nova-sprint worker` starts it from its flags
// (drift rows 14, 15, 20: no host, model, deadline or provider literal;
// those come from the flags and the take receipt). Any
// machine nova-config gives the bench role runs one, the coordinator's too.
type Config struct {
	Row, Host, Root, StateDir, Harness string
	// WorkRoot holds a work clone per stream repo (default <root>/clones),
	// MirrorRoot its bare mirror, <name>.git, as mirror-refresh keeps them
	// (default ~/nova-bench/mirror). Both are made on first use.
	WorkRoot, MirrorRoot string
	SprintBin            string
	// Version is this worker process's own build, handed to every sprint
	// verb it runs (BuildEnv): nova-fleet install replaces SprintBin on disk
	// under a running worker, so its beat reports the process, not the file.
	Version string
	// Providers is --providers: the key proxy's routes (ParseProviders), in
	// place of nova-config's provider records.
	Providers string
	// Records reads nova-config's enabled provider and model records (the
	// binary's, through the sprint's credentials): the proxy's routes unless
	// --providers names them, and each model's harness, Harness's for a
	// model without a record. nil: the worker runs without nova-config.
	Records func(context.Context) (Records, error)
	// WallReads is --wall-read, repeatable: directories every job and probe
	// wall reads, never writes (a toolchain and its module cache;
	// CheckWallReads refuses the rest).
	WallReads []string
	// LookupEnv reads the worker's environment (os.LookupEnv when nil).
	LookupEnv func(string) (string, bool)
}

// lookupEnv_internal is c's environment reader.
func (c Config) lookupEnv_internal(name string) string {
	lookup := c.LookupEnv
	if lookup == nil {
		lookup = os.LookupEnv
	}
	v, _ := lookup(name)
	return strings.TrimSpace(v)
}

// Check refuses a config that cannot run, one line naming the fix.
func (c Config) Check() error {
	if strings.TrimSpace(c.Row) == "" {
		return fmt.Errorf("worker refused: missing --as <row>: pass --as <row>")
	}
	h, err := NewHarness(cmp.Or(c.Harness, DefaultHarnessName))
	if err != nil {
		return err
	}
	providers, err := ParseProviders(c.Providers)
	if err != nil {
		return err
	}
	if err := configureHarnessProxy_internal(h, providers); err != nil {
		return err
	}
	for _, d := range c.WallReads {
		if err := checkWallReadForm_internal(strings.TrimSpace(d)); err != nil {
			return err
		}
	}
	if c.lookupEnv_internal(forge.TokenEnv) == "" {
		return fmt.Errorf("worker refused: %s is not in the worker's environment, and it is the one github credential of the worker's git clones, fetches and pushes: on the control machine run nova-secrets grant %s --to %s --pins <dir> --store <dir> --key <file>, push the secrets store (grant does not), then nova-sprint up --as <coordinator>", forge.TokenEnv, forge.TokenEnv, strings.TrimSpace(c.Row))
	}
	return nil
}

// Serve builds the OS adapters and serves the row (Runner.ServeRow: hook,
// probe, then the wake loop) until ctx ends or the bus hook dies.
func Serve(ctx context.Context, c Config, out func(string)) error {
	if err := c.Check(); err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("worker refused: no home directory for the worker's state: %w", err)
	}
	recs, err := c.records_internal(ctx)
	if err != nil {
		return err
	}
	warnSkipped_internal(out, recs.Skipped)
	proxy := NewKeyProxy(recs.Providers, os.LookupEnv)
	srv, proxyAddr, err := proxy.ListenLoopback("127.0.0.1:0")
	if err != nil {
		return err
	}
	defer func() { reportTo(out, "key proxy close", srv.Close()) }()
	var flagged []Provider // --providers' routes: a claude --harness runs proxied on them
	if c.Providers != "" {
		flagged = recs.Providers
	}
	r, err := newOSRunner_internal(ctx, c, home, flagged, proxy, proxyAddr, out)
	if err != nil {
		return err
	}
	r.Records, r.ModelHarnesses, r.RecordRoutes = c.Records, recs.Harnesses, c.Providers == ""
	// the worker's provider gate for trial deals (health.go): its probe
	// with a provider's health key, or the failures its proxy sees from
	// every job; each trial run gets a key proxy of its own (runStep)
	r.Health = &ProviderHealth{}
	r.ProbeProvider = proxy.ProbeRoute
	health, now := r.Health, r.Now
	proxy.OnUpstream = func(route string, ok bool) { health.Observe(route, ok, now()) }
	out(fmt.Sprintf("worker: key-proxy routes %s (%s); %d model records name a harness, %s for a model without one",
		cmp.Or(strings.Join(proxy.RouteNames(), ","), "none"), recs.from, len(recs.Harnesses), cmp.Or(c.Harness, DefaultHarnessName)))
	return r.ServeRow(ctx, c.Row, cmp.Or(c.Harness, DefaultHarnessName))
}

// DefaultHarnessName is the harness of a model without a nova-config model
// record when the worker is given no --harness: nova-config's own default
// for a model record's harness.
const DefaultHarnessName = "opencode"

// startRecords_internal is what the worker starts on: the proxy's routes
// and each model record's harness, and where the routes came from.
type startRecords_internal struct {
	Records
	from string
}

// records_internal reads nova-config's records at start and takes the routes
// from --providers when it is given. A read that fails refuses the start
// only when the routes were to come from it: with --providers it is a
// warning (Skipped), each model then in --harness.
func (c Config) records_internal(ctx context.Context) (startRecords_internal, error) {
	var s startRecords_internal
	if c.Records != nil {
		rec, err := c.Records(ctx)
		switch {
		case err != nil && c.Providers == "":
			return s, fmt.Errorf("worker refused: nova-config's provider and model records could not be read: %w: nova-sprint check names what the sprint's credentials lack", err)
		case err != nil:
			s.Skipped = []string{"nova-config's provider and model records could not be read (" + err.Error() + "): the worker routes on --providers, each model in --harness; nova-sprint check names what the sprint's credentials lack"}
		default:
			s.Records, s.from = rec, "nova-config provider records"
		}
	}
	if c.Providers != "" || c.Records == nil {
		providers, err := ParseProviders(c.Providers)
		if err != nil {
			return s, err
		}
		s.Providers, s.from = providers, "--providers"
	}
	return s, nil
}

// newOSRunner_internal is the runner on the real clock, git, wall and bus.
// It holds no forge: the worker's contract ends at a pushed head, and the
// run's landing opens the PR with the host's identity (intent rules 16, 32).
func configureHarnessProxy_internal(h Harness, providers []Provider) error {
	ch, ok := h.(*ClaudeHarness)
	if !ok || len(providers) == 0 {
		return nil
	}
	for _, p := range providers {
		if !providerAnthropicCompatible_internal(p) {
			return fmt.Errorf("worker refused: --harness claude cannot route through OpenAI-only provider %s (claude speaks Anthropic /v1/messages): pass --harness opencode, omit --providers to run claude on its own login, or pass an Anthropic-compatible route such as inky=<url>@<KEY>", p.Name)
		}
	}
	ch.Proxied = true
	return nil
}

func newOSRunner_internal(ctx context.Context, c Config, home string, providers []Provider, proxy *KeyProxy, proxyAddr string, out func(string)) (*Runner, error) {
	h, err := NewHarness(cmp.Or(c.Harness, DefaultHarnessName))
	if err != nil {
		return nil, err
	}
	if err := configureHarnessProxy_internal(h, providers); err != nil {
		return nil, err
	}
	ex, timeouts := edge.NewOSExec(), DefaultTimeouts()
	root := cmp.Or(c.Root, filepath.Join(home, ".local", "state", "nova-worker", c.Row))
	workRoot, mirrorRoot := cmp.Or(c.WorkRoot, filepath.Join(root, "clones")), cmp.Or(c.MirrorRoot, filepath.Join(home, "nova-bench", "mirror"))
	stateDir := cmp.Or(c.StateDir, filepath.Join(home, ".local", "state"))
	own := [][2]string{{"--root", root}, {"--state-dir", stateDir}, {"--work-root", workRoot}, {"--mirror-root", mirrorRoot}, {"secrets store", c.lookupEnv_internal("NOVA_SECRETS_STORE")}}
	prependHarnessPath_internal(home, out)
	c = withBenchSDK_internal(c, home, own, out)
	wall, err := osWallConfig_internal(ctx, c, ex, timeouts.Stage, home, own, out)
	if err != nil {
		return nil, err
	}
	wall.ReserveBin, wall.SandboxBin, wall.ReserveWait, wall.NetDeny, wall.WorkRoot, wall.MirrorRoot = "nova-reserve", "nova-sandbox", timeouts.ReserveWait, true, workRoot, mirrorRoot
	wall.SDKRoots, wall.Own, wall.WorkerRoot, wall.SiblingsRoot = []string{filepath.Join(home, "sdk")}, own, root, filepath.Join(filepath.Dir(mirrorRoot), "siblings")
	if envSh := filepath.Join(home, "sdk", "env.sh"); slices.Contains(c.WallReads, filepath.Join(home, "sdk")) {
		if st, err := os.Stat(envSh); err == nil && st.Mode().IsRegular() {
			wall.SDKEnv = envSh
			out("worker: every job gets what " + envSh + " exports")
		}
	}
	sprint := &CLISprintClient{Exec: ex, Timeout: timeouts.Stage, SprintBin: cmp.Or(c.SprintBin, "nova-sprint"), Version: c.Version}
	killJob := func(jobDir string) (int, error) { return OSKillJob(root, jobDir, timeouts.TerminateGrace) }
	return NewRunner(Runner{
		Host: c.Host, RootDir: root,
		StateDir: stateDir,
		Sprint:   sprint, Beater: sprint,
		Git: &OSGitOps{WorkRoot: workRoot, MirrorRoot: mirrorRoot, SiblingsRoot: filepath.Join(filepath.Dir(mirrorRoot), "siblings"), Exec: ex, Timeouts: timeouts,
			Token: c.lookupEnv_internal(forge.TokenEnv), GitHubCredential: "gh"},
		Now: time.Now, Sleep: time.Sleep, After: time.After, WakeEvery: WakeEvery,
		BusHook: OSBusHook{Env: BusEnv(os.Environ()), ClaimWait: timeouts.BusClaim}.Start,
		Wall:    &OSReserveWall{UseSandbox: true, Exec: ex, KillGroup: OSKillGroup, KillJob: killJob, Config: wall, Reaper: reaper_internal(), TrialUsers: trialUsers_internal(home)},
		KillJob: killJob,
		Procs:   OSProcessTable{}, Proxy: proxy, Exec: ex, ProxyAddr: proxyAddr, DefaultHarness: h, Timeouts: timeouts,
		Warn: out, Meter: OSMeter{Exec: ex, ReserveBin: "nova-reserve", CPU: NewOSCPUSampler(ex)},
	})
}

// osWallConfig_internal is the wall's read grants: the operator's
// --wall-read (CheckWallReads against the worker's own directories; a
// refusal stops the start), then the GOROOT and GOMODCACHE `go env` names
// on the worker's PATH (DetectGo), each granted by the same checks or
// skipped with one line saying why; and the start line naming what go the
// wall reads (goWallGrant_internal); then ~/.cargo/registry when it is
// there (CargoWallEnv). A go that is missing, refused or does
// not answer is said, never fatal: cards that need no go still run.
func osWallConfig_internal(ctx context.Context, c Config, ex edge.Exec, timeout time.Duration, home string, own [][2]string, out func(string)) (WallConfig, error) {
	reads, err := CheckWallReads(c.WallReads, home, own)
	if err != nil {
		return WallConfig{}, err
	}
	cfg := WallConfig{ReadPaths: reads}
	if cfg.GoRoot, cfg.GoModCache, err = DetectGo(ctx, ex, timeout); err != nil {
		out("worker: go is on the worker's PATH and go env failed, so the wall is given no Go toolchain: " + edge.RedactN(err.Error(), edge.FailureMax))
	}
	for _, d := range [][2]string{{"GOROOT", cfg.GoRoot}, {"GOMODCACHE", cfg.GoModCache}} {
		if d[1] == "" {
			continue
		}
		got, err := CheckWallReads([]string{d[1]}, home, own)
		if err != nil {
			out(fmt.Sprintf("worker: go env's %s %s is skipped, not granted to the wall: %s", d[0], d[1], edge.RedactN(err.Error(), edge.FailureMax)))
			continue
		}
		if !slices.Contains(cfg.ReadPaths, got[0]) {
			cfg.ReadPaths = append(cfg.ReadPaths, got[0])
		}
	}
	_, notes := goWallGrant_internal(cfg)
	for _, n := range notes {
		out(n)
	}
	// Cargo's registry holds only downloaded public crates, so it alone of
	// ~/.cargo is granted (CheckWallReads with no home: the dot-directory
	// rule would refuse it; the worker's own directories still do). One that
	// resolves anywhere else gets every home check.
	if reg := filepath.Join(home, ".cargo", "registry"); checkWallReadForm_internal(reg) == nil {
		got, err := CheckWallReads([]string{reg}, "", own)
		if err == nil && got[0] != filepath.Join(resolvePath_internal(home), ".cargo", "registry") {
			got, err = CheckWallReads([]string{reg}, home, own)
		}
		if err != nil {
			out("worker: cargo's registry " + reg + " is skipped, not granted to the wall: " + edge.RedactN(err.Error(), edge.FailureMax))
		} else {
			cfg.CargoRegistry, cfg.ReadPaths = got[0], append(cfg.ReadPaths, got[0])
			out("worker: the wall reads cargo's registry " + got[0] + " (CARGO_NET_OFFLINE=true)")
		}
	}
	return cfg, nil
}

// prependHarnessPath_internal puts ~/.local/bin and /opt/homebrew/bin on PATH
// when present on disk so exec.LookPath finds claude and opencode under a
// LaunchAgent or systemd unit's minimal PATH even on a host without ~/sdk/bin;
// HarnessDirs then grants --read on the binary's directory and symlink target.
func prependHarnessPath_internal(home string, out func(string)) {
	curPath := cmp.Or(os.Getenv("PATH"), "/usr/local/bin:/usr/bin:/bin")
	entries := filepath.SplitList(curPath)
	var prepend []string
	for _, dir := range []string{filepath.Join(home, ".local", "bin"), "/opt/homebrew/bin"} {
		if st, err := os.Stat(dir); err == nil && st.IsDir() && !slices.Contains(entries, dir) {
			prepend = append(prepend, dir)
		}
	}
	if len(prepend) > 0 {
		reportTo(out, "setting PATH for user harness binaries", os.Setenv("PATH", strings.Join(append(prepend, curPath), string(os.PathListSeparator))))
	}
}

// withBenchSDK_internal wires the bench's ~/sdk and ~/go toolchains when
// ~/sdk/bin exists on the bench: prepending ~/sdk/bin and ~/go/bin to PATH so
// DetectGo and the wall's commands find go, elixir, luau, sbcl, dart, javac,
// rustc and dotnet under systemd's minimal PATH, and granting ~/sdk and ~/go
// read-only to the wall when CheckWallReads admits them. What ~/sdk/env.sh
// exports reaches each job through WallConfig.SDKEnv.
func withBenchSDK_internal(c Config, home string, own [][2]string, out func(string)) Config {
	sdkBin := filepath.Join(home, "sdk", "bin")
	if checkWallReadForm_internal(sdkBin) != nil {
		return c
	}
	curPath := cmp.Or(os.Getenv("PATH"), "/usr/local/bin:/usr/bin:/bin")
	pathEntries := filepath.SplitList(curPath)
	var prepend []string
	for _, binDir := range []string{sdkBin, filepath.Join(home, "go", "bin")} {
		if checkWallReadForm_internal(binDir) == nil && !slices.Contains(pathEntries, binDir) {
			prepend = append(prepend, binDir)
		}
	}
	if len(prepend) > 0 {
		reportTo(out, "setting PATH for bench SDK", os.Setenv("PATH", strings.Join(append(prepend, curPath), string(os.PathListSeparator))))
	}
	reportTo(out, "setting DOTNET_CLI_TELEMETRY_OPTOUT", os.Setenv("DOTNET_CLI_TELEMETRY_OPTOUT", "1"))
	reportTo(out, "setting DOTNET_NOLOGO", os.Setenv("DOTNET_NOLOGO", "1"))
	for _, dir := range []string{filepath.Join(home, "sdk"), filepath.Join(home, "go")} {
		if _, err := CheckWallReads([]string{dir}, home, own); err == nil && !slices.Contains(c.WallReads, dir) {
			c.WallReads = append(c.WallReads, dir)
		}
	}
	return c
}

// SplitList is a comma-separated flag as a list, blanks dropped.
func SplitList(s string) []string {
	var out []string
	for _, x := range strings.Split(s, ",") {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}

// reaper_internal is the reaper before every trial wall command: this
// binary's ReapMain, on Linux only (the subreaper is Linux's); nil
// elsewhere, or when the binary cannot name itself.
func reaper_internal() []string {
	exe, err := os.Executable()
	if runtime.GOOS != "linux" || err != nil {
		return nil
	}
	return []string{exe, ReapArg, "--"}
}

// trialUsers_internal is the bench's trial users (nova-fleet trial-users):
// root's tools in TrialUsersBin and trial1..trialN as os/user finds them;
// nil off Linux or with none (a trial is then refused).
func trialUsers_internal(home string) *TrialUsers {
	if runtime.GOOS != "linux" || !fileExists_internal(filepath.Join(TrialUsersBin, "nova-sandbox")) {
		return nil
	}
	n := 0
	for ; ; n++ {
		if _, err := user.Lookup("trial" + strconv.Itoa(n+1)); err != nil {
			break
		}
	}
	if n == 0 {
		return nil
	}
	return &TrialUsers{Root: TrialUsersRoot, Bin: TrialUsersBin, LockDir: filepath.Join(home, ".local", "state", "nova-trial-slots"), Home: home, Slots: n,
		LookupUser: func(name string) (int, error) {
			u, err := user.Lookup(name)
			if err != nil {
				return 0, err
			}
			return strconv.Atoi(u.Uid)
		},
		LookupGroup: func(name string) (int, error) {
			g, err := user.LookupGroup(name)
			if err != nil {
				return 0, err
			}
			return strconv.Atoi(g.Gid)
		}}
}
