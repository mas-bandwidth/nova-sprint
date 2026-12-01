# The card contract

What a brief must be before `add` accepts it. Glenn, 2026-11-06: the quality
of the cards into the system "was a BIG PART" of whether a sprint went
smoothly or was rough. `add` lints every brief against this page on every
path, with no bypass, and refuses naming the section; `check` lints a brief
directory before a sprint starts (LESSONS C.1; CORRECT-USE.md step 4). Every
line below is a lesson v1 paid for, cited as LESSONS (section.line) or
PRIORITY (LESSONS-PRIORITY-AND-MERGE.md). Nothing here is new.

## What a brief has

A cold card is complete: closed PATHS, done-when as checkable commands, the
only ref the row may push, and, for a read, the sha and "do not edit"
(LESSONS C.13). Its line 1 is its tier (`tier: <t>`, one of flash, pro,
heavy, frontier); the card's stored field is authoritative after that, and a
card is at its tier from its first deal (PRIORITY T1, T2, T17). An optional
`PRIORITY: <level>` line declares its level, one of `low`, `normal`,
`high`, `critical` or `blocker`; without it the level is `normal`, and any
other spelling, `read` included (the rung of read consumers, never a
brief's), is refused (PRIORITY D5). Glenn 2026-11-06: "There is low, normal,
high, read, critical, blocker in specific order." "Default is normal." and
"Priorities are manually set by request.": the line is written by the
person or the coordinator who asked for that level, and nothing computes it.

## Paths

Every card declares its paths, so the lander never meets the E12 refusals
v1 met after every gate had passed (LESSONS C.2). PATHS is plain comma-separated paths, and scope
notes go on a NOTE line, never inside PATHS: a space-joined PATHS became one
bad entry, and a "(note)" inside it was read as a path (LESSONS C.3). PATHS
is written from the build: generated outputs, registry rows, pinned digests,
the tests and docs that pin the rule, and TLA cfgs, because v1 widened PATHS
by machine 57 times in one day (LESSONS C.4).

## Needs and after

There is one needs form and one parser, which refuses every other spelling:
in v1 `Needs: none` overrode `DEPENDS-ON:` and 15 dependants were dealt at
once (LESSONS C.5). A need is written only when the card consumes the other
card's output, never for file overlap or rank order: 151 of 466 v1 edges
were overlap only, and one held a whole tree (LESSONS C.6; PRIORITY D29).
A cycle through needs or after is refused at add, naming the loop (LESSONS
2.19). `after` is soft and orders landing only (LAYER-2-CARD-MACHINE.md;
LESSONS 2.15).

## Done-when and its gates

Admission parses each done-when as one command and runs nothing (below);
a bench's worker runs every done-when at the head after the work, and a
red one fails the attempt. A gate has what is left of the card's deadline
(its tier's, less what the work took and a minute kept for the push and
the report) and no shorter bound; one still running then fails the
attempt, saying how long it ran and which gates were not run. A gate that would
stay red after a correct fix is a brief defect (LESSONS C.7) that no
machine catches before the deal: the author writes it red at base and green at head. Every gate's negative
control plants its fault in the real artifact the gate covers; a gate that
skips, cannot compile, or excludes by default checks nothing, as three v1
schema gates did (LESSONS C.8). The TEST line names a test absent at base,
red at base and green at head (LESSONS C.9). A gate names
the facts it needs (an OS, a tool), never a host: the lint refuses "ssh to
hetzner2" (LESSONS C.11). Every gate keeps its command, exit code and full
log; a finding names the path, and a read verdict without a file:line
finding is refused (LESSONS C.16).

## Stream gates

A rule every card of a stream must keep is declared once, on the stream,
never left to each brief to remember: on 2026-11-10 cards changed code
emitters without regenerating the committed generated tree three times in
one night, though every brief said to, and each was caught only at landing.
`nova-sprint stream set <s> --gate "<command>"` (and `stream add` with the
same flag; repeatable; given, it replaces the whole list, and a lone
`--gate none` clears it) stores the stream's gates
on its record (`sprint.streams.gates`, round 31). Each is parsed by
`edge.ParseGate` as a DONE-WHEN is, and refused at `stream add` and
`stream set` in the same words; `check` re-parses and prints each; `show
<s>` lists them; take carries them (`stream_gates`, and a `STREAM GATE:`
line per gate in its text for a work card).

A bench's worker runs the stream's gates after the card's DONE-WHENs, at the
same head, with the same bound and reason rules; a red one fails the
attempt, its reason naming the stream gate and keeping the lines that say
what failed. A stream gate that ran red at the head (it exited non-zero by
itself) is run at its base: the stream tip the head was merged with (the
consumer's base sha when nothing was merged), in a worktree of its own that
is removed after, so the job's tree stays at the head. Red there too, it is
the base's fault, not the card's, and the attempt is not failed for it; its
report's reason says `stream gate <command> is red at base <sha>`, and
`check` counts the cards each such base excused (`CHECK RED stream <s>:
stream gate <command> is red at base <sha> (N cards excused)`). Green
there, it is the card's `fail`; a green answer is kept per repository, base
and gate for the life of the worker, a red one is asked again each time. A
base the worker cannot judge (no tip, no checkout, a sandbox refusal, a
timeout, a kill signal, a stop) is a `fault`: the worker's, not the card's.
A stream gate that timed out, was killed or did not run at the head fails
or faults as a DONE-WHEN does, whatever the base. A worker below
v2.0.37 ignores `stream_gates`: `stream add`, `stream set` and `check` warn,
naming those bench rows. Friend rows run the stream gates on work cards
themselves under the same rule, as they run DONE-WHENs: no program checks
a friend's finish. Reads do not run DONE-WHEN or stream gate commands: a
read inspects the diff, code, invariants and tests as written.

## Trial isolation

A trial stream measures whether a model can implement a spec, so its
attempts must not reach another implementation, another attempt's result or
the score (Glenn, 2026-11-30: "I don't want to reward a cheater"). The
coordinator declares it on the stream (round 34; `stream add` takes the same
flags):

    nova-sprint stream set <s> --isolation trial \
        --referee "<driver command>" [--referee-dir <dir>[:<dir>...]] \
        [--referee-base-red yes] --trial-read <dir>[:<dir>...]

`--isolation none` clears the trial, its referee and its read list;
`--referee none` the referee alone, `--trial-read none` the list. Directory
lists are ':'-separated, each entry absolute or `~/` (the bench worker's
home); a bench uses the first referee directory that exists there.
`--referee-dir` defaults to `~/schema-referee`. A referee directory or read
entry under a root every trial wall reads (Linux's nova-sandbox minimal
roots: /usr /bin /sbin /lib /lib64 /etc /dev /proc /run/systemd/resolve)
is refused: every attempt reads those. /opt is none of them (minimal roots
drop it), so `--trial-read /opt/nova/sdk/<toolchain>` is the grant a trial
needs, and a referee under /opt is read by no attempt.

**Who takes it.** Trials are Linux-only for now (a subreaper, Landlock's
signal scoping, a closed /dev/shm; macOS's nova-sandbox grants /dev whole).
The deal gives a trial stream's work card only to Linux bench rows
(nova-config's machine os), and take refuses it to any other row and to a
bench caller without `--isolation trial` (an older worker), before the
acknowledgement. Reads are staged as ever: only work attempts are isolated.
Several trials may run on one bench at once (width matters); see the limits
for what they share.

**One attempt, measured alone.** A trial card pins its base: its brief names
the exact commit, `BASE: <40-hex>`, and add refuses a trial card without one.
Every attempt starts from that commit, never the stream's head: take sends no
prior head and no reader's finding, and the worker heeds none; staging merges
nothing in, and the head is judged on that base, no stream merged in after. A
trial's head is never pushed: the worker collects it into its own clone,
reports it, and keeps the collected tree and the clone on the bench for
audit; its ok ends the card done (measured: no review of a head no reader
could fetch, no landing). A trial stream lands nothing: its mode is hand and
`land` refuses its cards.

**Every started attempt is scored.** A fault or a give-back deals the same
attempt again, so it would buy a cheater another try (Glenn, 2026-11-30:
"it's important not to let people hack and get a retry"; the final design:
"OK let's do it"). From the harness's launch the outcome is ok or fail on
the head the attempt left, and nothing else: a provider's error, rate limit
or outage, a timeout, the wall's kill, any exit, OOM or a full disk during
the run, its result.json (a fault, a fail, a refutation), its words, a step
of the worker's own after the start that fails (an export, the copy-out, a
gate or the referee or its judge that did not run, a budget gone), the
worker's restart, a withdraw and a late report are all decided on the head;
when nothing scoreable exists the attempt is a fail ("trial attempt failed,
nothing scoreable: ..."). There is no void, and no fault or hold after the
start. Every started attempt counts toward the card's attempts, and no
attempt is ever dealt again with a fresh deadline. A wall that fails after
its command was executed (the sandbox, the reaper or the reset failing once
the harness ran) is no fault either: the attempt started, so it is scored,
a fail when nothing scoreable is left.

**The start is store-visible.** At the last instant before the wall's
exec, after every pre-start check (staging, the referee's configuration,
the provider gate, free disk, the harness and the reads, the PATH, the
probe, a trial user's slot, the pre-wall reset, the copy-in), the worker
marks the attempt started twice: its job record (`TrialStarted`), then
the store's `trial-start:<epoch>:<consumer>` cursor (`nova-sprint trial
start <card>@<gen>`, the holder's verb). Either write failing is no start
(nothing is launched, a fault before the start); any check failing before
it leaves no cursor. On a trial user's wall the marks are made at the
reaper's gate, inside the nova-reserve slot: the wall's reaper, its slot
held, waits on a FIFO for the worker's word before its command starts and
before its bound runs, so a busy bench's no-slot is always before the
start; a mark that fails ends the reaper at the gate, its command never
run. The provider gate is asked again at the mark, so a provider that
went down during staging is a fault before the start, never a started
attempt's fail. The run's proxy refuses content the provider would fetch
for the attempt (a source by URL or file, a non-data image_url, a
file_id), and an output entry the copy cannot read leaves the copy
incomplete, never a file taken as deleted. The store keys everything on that cursor: a
withdraw, release or unhook before it gives the card back with nothing
spent; after it, scores the attempt; an invalidation's window covers the
attempt by the cursor's time. A give-back planned before the cursor is
fenced on its absence (`CursorAbsent`), so committed after it, it is
refused, never a free re-deal of an attempt that runs.

- **Restart.** A worker that restarts with an attempt started scores it on
  the head it collected (the judging goes on from the harvested record);
  with none collected it gives the card to the store (`nova-sprint
  release`), which scores it a fail when the start's cursor is written and
  gives it back with nothing spent when not (the worker died between its
  record and the cursor, so nothing launched). Its own unhook at the restart keeps the
  started attempt in its hand ("trial attempts kept for their worker to
  score"), and the run's tick leaves it there while the row's only cause is
  that it is not hooked in; if the worker never comes back, its deadline,
  or its row gone silent or down, withdraws it, scored a fail. A started
  trial attempt is never preempted. A worker that cannot go on with one
  (`releaseNoBlame`) releases it, which the store scores the same way.
- **Withdraw.** Any withdraw of a started trial attempt (the coordinator's
  hold, drop or `release`, its own worker's `release`, its deadline passing
  with no report, its row silent or down) records it as a fail: the
  consumer done, result fail, its reason "trial attempt withdrawn, scored a
  fail:" and the note (e.g. "its row r1 (down)"), one bounce spent, the
  producer back for its next attempt. Before the start the worker gives a
  card back with `release` (its provider down at the take, too little
  disk, its trial users all at work), nothing spent.
- **No escalation or repeat hold.** A trial measures its card's tier and
  model: its producer is never escalated to another tier by its bounces,
  and a fail that repeats the last one's line, or refutes the brief, is
  that attempt's score, never a hold.
- **Invalidation is the operator's alone.** `nova-sprint trial invalidate
  --stream <s> (--since <time> [--until <time>] | --consumers <id,...>)
  --reason <why>` (the coordinator's verb) excludes from scoring every
  attempt of the stream that started in the window (by its trial-start
  cursor's time, never when its score was recorded, which an attempt can
  move), and the attempts it names, for a whole-run cause; it is recorded as a data
  version `trial-invalid:<s>` with who, when and why, changes no card and
  never deals anything again. Nothing a worker or an attempt sends reaches
  it. `nova-sprint trial show --stream <s>` lists the invalidations and
  each scored attempt, ok or fail, when it started and when the store
  recorded it, and the invalidation that excludes it.
- **Configuration before the start.** What a configuration gets wrong is
  found at staging, before the harness launches, as a route fault
  (`trial-config`) that holds the card with no attempt spent: a deadline
  shorter than the referee's reserve, a model naming no provider route
  exactly, a referee the receipt named and the bench lacks (none kept, no
  referee directory, no wall or git to run it), with `--referee-base-red
  yes` a referee green at the untouched base or whose plan does not fit its
  budget there, and a harness or read under the login's home. Found only
  after the start (a referee directory removed mid-attempt), it is nothing
  scoreable, a fail.

**Faults are before the start only, counted and capped.** Only the worker's
own evidence before the harness launches is a fault: the wall refusing or
failing to start, no slot, the snapshot or staging failing, a toolchain the
bench lacks (a route fault naming it), too little free disk to stage, the
referee's run at the base failing on the bench. A trial card may have at
most 2; the 3rd holds the card, as a route fault (`trial-faults`) naming
every fault's evidence. A trial never relaunches its harness.

**Bench health gates the deal.** Before the start only, so honest attempts
are not started on a bench that cannot carry them: the worker gives back a
trial card it has just taken, before its attempt starts, while the card's
provider is down at its gate or its disk has less than 5 GiB free where
trials are staged (checked again at staging); the trial users' play sets
each trial user's limits; and the copy-out never turns a missing file into
a deletion. The provider gate never touches a started attempt. It does not
share the attempts' key or rate limit: with a health key apart from the
attempts' (the provider's key name with `_HEALTH`, e.g.
`DEEPSEEK_API_KEY_HEALTH`, in the worker's environment) the worker probes
the provider itself (`ProbeRoute`: a GET of the route's model list with
that key, once a minute, each probe bounded by 15 seconds, on a goroutine
of its own beside the passes, so a provider that hangs never stalls the
worker); without one it never probes, and a provider is down when the
worker's requests to it from every job (the key proxy's upstream answers)
failed 3 times in a row (402, 429, 5xx, no answer), the last within 5
minutes, until one is answered; a trial run's own traffic never counts,
and with a health key only its probe decides. A trial user is reserved for a trial card at its take, atomically
against the worker's other reservations, so however many takes run at
once the worker holds no more trial cards than it has trial users (a take
past them is given back before its start); the reservation ends with the
job. A slot still held by a trial ending is waited for (polling, up to
the reserve wait), and the wait is never the attempt's: its bound runs
from the exec. Free disk is checked before a trial card is taken: room
for every trial the worker holds at its disk cap (4 GiB) beside a 5 GiB
reserve, so no attempt's copy-out fails for another's use. While an
attempt runs its slot's scratch and outputs are measured (du as the trial
user, in a wall of its own) every 15 seconds; past 4 GiB its wall is
killed and the attempt has failed by its own doing (its outputs not
taken, noted over a cap). A trial card's model must name one of the
worker's provider routes exactly (`<route>/<model>`), else staging refuses
it as a `trial-config` route fault.

**The proxy.** Each trial run gets its own key proxy listener on a random
port and a random token, `<consumer>.<random>`, in its wall's environment
and the proxy's binding alone (bound by the whole identity, dots and all).
It serves only the card's own route, and never forwards the attempt's
request: it builds the upstream request itself. The body (at most 4 MiB,
read as it comes) is parsed strictly: a key given twice, or beside one
that differs from it only in case, anywhere in it, refuses the request.
Only the endpoint's fields are kept (chat completions: messages,
max_tokens, max_completion_tokens, temperature, top_p, stop, stream,
tools, tool_choice; messages: those with system, top_k and stop_sequences
for stop; count_tokens: messages, system, tools, tool_choice), so `n`,
response formats, metadata and every provider option are dropped. Every
tool must be the attempt's own: an OpenAI function, or an Anthropic
custom tool; a provider's server tool (web search, web fetch, code
execution, a computer, a plugin) refuses the request. `model` is set from
the card whatever the attempt named, and an OpenAI stream is asked for its
usage (`stream_options.include_usage`). The headers are the proxy's
alone: the content type, the key it adds, and for Anthropic its version;
never the attempt's (no `anthropic-beta`). The run is capped at 8
requests in flight, 5000 requests and 200,000,000 tokens (the usage its
responses report, parsed from the body or from each streamed event),
refusing every request after.
A request without the bound token is refused with a 403 (no placeholder
fallback); so is anything but the inference endpoints by POST
(`/v1/chat/completions`, `/v1/messages`, `/v1/messages/count_tokens`): files,
batches and every other storage or management API. No request names its
host: the route's upstream is the only one.

**Hard bounds.** A trial wall command's bound runs from its own start: the
worker's reaper sits inside the nova-reserve slot (`--bound`), kills the
command and every descendant at the bound, and exits 124 saying so. The slot
wait has its own limit (the worker's reserve wait), is never taken from the
attempt or the referee, and no slot is a fault before the start, counted. Every
budget is computed from the job record's DeadlineAt less the referee's
reserve (kept in the record, beside DeadlineAt, never a referee secret), so a
worker that restarts gives the attempt nothing more. A trial's stream gates
run at its pinned base at staging, before the harness, a green verdict kept
per base (a red runs again each attempt, as the ordinary path's); the candidate cannot starve them. A DONE-WHEN or stream gate's red output is red, never a
missing route or an infra fault: the toolchain is checked before the attempt
(every `--trial-read` entry present and allowed, every trial tool on the
wall's PATH inside the grants), the one place a missing toolchain is a fault
(a route fault naming it, so the card waits for the coordinator).

**The attempt** (`modules/edge/worker/trial.go`, `trial_wall.go`):

1. Staging exports the start head's tree into the job directory: no `.git`,
   history, remote, other branch or sibling (a repository's SIBLINGS are its
   reference checkouts; schema's are serialize and its language ports). The
   commit lives in the worker's own clone outside the job directory. The
   referee is kept outside the job directory; the receipt there has neither
   command nor directory.
2. Every trial wall (the attempt's, its gates', the referee's) passes
   nova-sandbox `--system-roots minimal`, which drops `/opt` and the other
   broad roots (Linux's `/opt/nova/sdk` holds the SDK, serialize in it), so
   only the grants expose anything there. The worker asks the bench's
   nova-sandbox for its minimal roots, `nova-sandbox roots --system-roots
   minimal` (nova-tools #6527): one grant a line in the order applied,
   `<absolute path> ro` or `<absolute path> rw`, then last exactly
   `shm=none` (minimal mode closes /dev/shm, glibc's shm_open being bound to
   it with no mount namespace to give a wall its own, and refuses SysV IPC
   and POSIX message queues by seccomp). The answer is refused whole for a
   non-zero exit, a line that does not parse, a last line other than
   `shm=none`, `/opt` or anything under it, `/dev` itself or `/dev/shm`
   among the grants, or an `rw` grant that is not a device file under
   `/dev`. So no shared storage carries
   bytes between walls, an earlier attempt's survivor's among them. Without
   that answer every trial wall is refused. The same probe requires Linux,
   Landlock ABI 6 or later (its scoping keeps one wall's signals and
   abstract sockets from another's) and kernel.yama.ptrace_scope 1 or more
   (no wall traces another's processes). Every answer, good or bad, stands
   ten minutes, then it asks again. The
   roots it reports are the ones a closed directory may not lie under: the
   worker keeps no copy. A trial wall's PATH puts the granted toolchains'
   program directories first, then only those of the worker's PATH the
   wall can read (the system's program directories and what lies in a
   grant: a bench SDK's bin under /opt or the login's ~/.local/bin is
   dropped). A tool of the trial's (one a grant provides, or one of its
   language's, TAGS `lang=`: go and gofmt for go, zig, odin, java and javac,
   kotlin and kotlinc, scala-cli, godot, haxe and haxelib) that it would
   find outside the grants (a distro's /usr/bin/go on a go trial, a link in
   `~/sdk/bin` to a toolchain not granted) refuses the run as a
   `trial-config` route fault; another language's tool on the bench (a
   distro's java beside a zig trial) is none of the trial's. The harness is
   the bench's pinned, root-owned trial copy in `/opt/nova/trial/bin`
   (`opencode`, a wrapper running `opencode.bin` beside it: nova-tools
   #6537), run by that absolute path with `--read /opt/nova/trial/bin`
   (minimal roots drop /opt): never the login's `~/.local/bin` copy, never
   a PATH lookup; a bench without it refuses the trial as a `trial-config`
   route fault. Of the bench SDK's env.sh exports a trial wall
   keeps only those naming its grants. The brief never rides the harness's
   command line (where `ps` shows it to every user of the bench): it is in
   `PROMPT.md` in the slot, which the command names. A refusal of the
   bench's own (the harness's location, a read, the PATH, the minimal
   roots, a toolchain missing) is the same on every try, so a route fault
   (`trial-config`, or the missing toolchain's) the first time, never a
   counted fault burning the cap. The trial-assets play's marker
   directory `.nova-schema` at a cache's top passes the content check by
   its exact name. A trial worker still needs the repository's read token:
   staging fetches the pinned base from the repository into its own clone. Every read is resolved through its
   links before it is checked and granted: `~/sdk` on Linux is
   `/opt/nova/sdk`, the SDK root, and refused. The attempt's wall reads none of the bench's `--wall-read` grants, no work
   clone or mirror, only the read list (`--trial-read`), the harness binary's
   directory and its tree; it reaches only the key proxy and writes only its
   job directory, its tools' caches inside it (`GOCACHE`, `XDG_CACHE_HOME`,
   zig's; Go offline: `GOPROXY=off`, `GOWORK=off`, `GOFLAGS=-mod=mod`
   (`-mod=vendor` when the tree vendors), `GOTOOLCHAIN=local`,
   `GOMODCACHE` a listed `gomodcache*` directory, read-only, or an empty one;
   a listed `coursier*` directory is `COURSIER_CACHE`, offline). The worker
   refuses the attempt before its wall starts for: a harness with its own
   login or not through the proxy; a write outside the job directory; a read
   entry that is the home or holds it, under a dot-directory of the home, one
   of the worker's own directories, an SDK root or what holds one; an entry
   (or the harness binary's directory) that is, holds or lies in a
   `serialize*` tree of an SDK root, a referee directory, the work clones,
   the mirror, the siblings or the worker's root; one holding a directory
   named `serialize*` or `mas-bandwidth`, or a go.mod of a mas-bandwidth
   module, anywhere inside; one holding a link into a closed directory; and
   a bench whose SDK root, serialize tree or referee directory lies under a
   minimal system root.
3. **Trial users** (nova-tools #6530, its README's "worker's contract").
   Every trial wall runs as a slot's own user, `trialK`, never as the
   worker's login: `sudo -n -u trialK /opt/nova/trial/bin/nova-sandbox
   --system-roots minimal --net-deny --net-allow <the run's proxy port> ...`,
   exactly one `--net-allow`. The slot is held by a lock file for the run.
   Its inputs are copied fresh into `/var/lib/nova-trial/in/slotK` (the
   login's, group `trialK`, directories 0750, files 0640), its environment
   as a file there (sudo resets the environment), paths of the job directory
   rewritten to the slot's; every `--read` lies outside the login's home (a
   read under it is a `trial-config` route fault). `sudo -n
   /opt/nova/trial/bin/nova-trial-reset trialK` runs before and after every
   wall, and `nova-trial-reset --kill trialK` runs the moment the wall
   returns, before any output is read: no process of the attempt is alive
   while the worker reads. The outputs, from `/var/lib/nova-trial/out/slotK`,
   are read with openat2 (`RESOLVE_NO_SYMLINKS|RESOLVE_BENEATH`,
   `O_NOFOLLOW|O_NONBLOCK`), each checked on its own descriptor (a directory
   or a regular file owned by `trialK`; a link, a FIFO, a device or another
   owner's is left), each file within 64 MiB, 4 GiB in all and at most
   100000 entries (counted as each directory is read, in chunks), with 5
   GiB free where the copy goes, and copied into the
   worker's tree. Of the attempt's repo only PATHS are read: a directory
   that holds none of them (a node_modules, a target/) is never opened, and
   a link inside PATHS is recorded as a link (its target read with
   readlinkat, never followed). The head is collected from that copy, only
   within PATHS. Outputs not read whole (a cap passed, the kill or the
   copy failing) are noted beside the copy and nothing of them is
   committed, never a missing file as a deletion: over a cap the collect is
   refused as the tree's, else as the worker's. A finished trial's audit
   trees (`<root>/trial/<consumer>`) and referee log are kept 14 days after
   its job is retired (the time `.retired` there records), then pruned.
   The probe requires the users, their groups, the two programs and the
   sudo rules (`sudo -n -l`), and refuses every trial wall without them, and
   checks 5 GiB free where the attempt is staged.
4. On Linux every trial wall command runs under the worker's reaper
   (`nova-sprint --internal-reap`, a child subreaper): what the command leaves
   running (setsid, a cleared environment, cwd /) is killed and reaped when
   it ends, and on the worker's timeout or stop (SIGTERM to its group) it
   SIGKILLs every descendant, adopted or not (through a pidfd where the
   kernel has them), before the group's SIGKILL. Every gate, driver, build and launch
   directory is `<what>-<random>`, a path no earlier run or attempt used, so
   a survivor's grant never reaches a later run.
5. After the harness the worker takes the attempt's tree from the slot's
   output copy (or, without trial users, renames it out of the job directory)
   into `<root>/trial/<consumer>/collected` (0700), out of reach of
   anything of the attempt, checks it is a directory, and commits in its own clone only what
   changed inside PATHS. A change outside PATHS is named and never collected.
   A tree that cannot be collected or moved (deleted, replaced by a link,
   locked with chmod or chflags, an unreadable file) is the attempt's fail.
   A trial's record and receipt are the worker's alone: the job directory
   gets no copy, so nothing the attempt writes there is read. A deadline
   the attempt spent (before a DONE-WHEN, before or among the referee's
   cases) is its fail.
6. The DONE-WHENs and the stream's gates run on a fresh export of the
   collected head in `<root>/trial/<consumer>/gate` with a fresh home and
   caches, never the job directory.

**The referee** (`trial_referee.go`) is a trusted driver; the candidate never
judges itself (mas-bandwidth/schema-referee TRUSTED-DRIVER.md). The driver is
the stream's referee command, run in walls of its own (no network, the read
list, its scratch `<root>/trial/<consumer>/driver`) that never run the
candidate's code; the candidate runs in candidate walls that never read the
driver's ledger. Only the worker carries bytes between them. Each phase gets
`NOVA_SPRINT_REFEREE_PHASE`, `NOVA_SPRINT_CARD` (the producer),
`NOVA_SPRINT_CONSUMER`, `NOVA_SPRINT_STREAM`, `NOVA_SPRINT_PATHS`,
`NOVA_SPRINT_TAGS` and `NOVA_SPRINT_TAG_<key>`, `NOVA_SPRINT_HEAD`,
`NOVA_SPRINT_STAGED`, `NOVA_SPRINT_PLAN`, `NOVA_SPRINT_RESULTS`:

1. `stage`: the driver reads the referee directory (`NOVA_SPRINT_REFEREE_DIR`)
   and stages the slot's files into `NOVA_SPRINT_STAGED`. No later phase reads
   the referee directory.
2. `plan`: the driver writes `plan.json` into `NOVA_SPRINT_PLAN`:
   `{"build":{"argv":[...],"timeout_seconds":N},"launch":{"argv":[...]},
   "cases":[{"id":"c1","request":"c1.json"},...],"max_request_bytes":N,
   "max_response_bytes":N,"case_timeout_seconds":N}`, each request a file in
   the plan directory, never an expected response. Limits default to 1 MiB,
   1 MiB and 60 s, capped at 16 MiB, 16 MiB and 600 s; at most 10000 cases.
3. build, by the worker: a fresh export of the head in a candidate wall (the
   read list, no network, no referee, no ledger), the plan's build argv once.
4. launch, by the worker, per case: a fresh candidate wall with the build's
   tree copied in (no read of the worker's root: on a trial user's bench it
   lies under the login's home),
   the case's request copied to `NOVA_SPRINT_REQUEST` (the launch argv, the
   driver's and so the coordinator's, puts it on the binary's stdin, e.g.
   `sh -c 'exec ./out/candidate < "$NOVA_SPRINT_REQUEST"'`), its stdout,
   stderr, exit (`timeout` when killed) and a truncation mark kept in
   `NOVA_SPRINT_RESULTS/<id>/`, stdout bounded by the response limit.
5. `judge`: the driver reads its staged ledger and the results, compares
   every response, and only when every case passed prints
   `NOVA-REFEREE-PASS <nonce>` as its last line, the nonce a random one the
   worker wrote at `NOVA_SPRINT_NONCE_FILE` for this run.

The referee has its own budget, 30 minutes, reserved out of the card's
deadline before the attempt: the harness and the DONE-WHENs never spend it.
The plan must fit it at its bounds (the build, every case's bound and a
per-case overhead beside it, five minutes for the judge): the overhead is
what each case took at the base's run, end to end (the slot, the resets,
the kill, the copies in and out, the run; at the base the candidate
answers nothing, so it is the wall's own cost), at least 3 seconds. The
fit is checked at staging, before the start, against the referee's own
reserve (the driver's stage and plan, or the base's whole run with
`--referee-base-red yes`): a plan that does not fit is a `trial-config`
hold. A
candidate's case output is capped at 1 MiB (512 KiB of stdout and of
stderr, truncated and marked), every case's together at 64 MiB, over which it
is red. Green is the DONE-WHENs green and that line from a judge that exited
0, never excused at the base. A stage or plan the driver could not make, a driver phase
over the referee's own budget, a judge that exits 125, 126, 127 or 137 (the
wall's or the kernel's, not a verdict), the base's run with no budget left
(never a pass), or a walled run the worker could not start, leaves nothing
scoreable: a fail; a missing referee the receipt named (no kept referee, no
referee directory on the bench, a worker that cannot run it) is a
`trial-config` route fault at staging; anything the candidate did (a failed build, a crash, a
timeout, an empty case set, a response the judge chokes on, exit 0 without
the nonce line) is red. The report says only "referee red" or "referee
green"; the driver's output goes to `<root>/referee-logs/<consumer>@<gen>.log`
on the bench, and the record keeps the verdicts. With `--referee-base-red
yes` the whole protocol runs at the untouched base too, where it must be
red. That run is at staging, before the attempt starts, out of the
attempt's time (the referee's reserve is one budget): green there, or a plan
that does not fit its budget, is a `trial-config` route fault naming the
referee; a red is kept per repository, base and referee for the life of
the worker.

A brief tags its card for the referee with `TAGS: lang=go slot=3`
(key=value pairs split by spaces or commas, each key once; a key starts with
a letter and holds letters, digits and `_`; a value is 1 to 128 of a-z A-Z
0-9 . _ -), refused at add otherwise.

nova-sprint, which drives the protocol, holds no answer: it never reads the
driver's staged ledger, and carries only requests (to candidate walls) and
results (to the judge).

Residuals, raised with nova-sandbox separately: `--net-allow` opens the
proxy's port on every address (the port is random per job, but the wall
cannot name the proxy's address alone); and Landlock ABI 6 shows the kernel
can scope signals and abstract sockets, not that nova-sandbox applies the
scope.

Limits: trials running at once on one bench share the read-only toolchains,
so flock, inotify and futexes on those files, and /proc/<pid>/cmdline of
each other's processes, remain channels between them; they are accepted as
low-bandwidth and collusion-only (two attempts would have to cooperate).
A launch still sees its own case's request (it must decode it), and
every candidate wall reads the head it was built from; trials need a nova-sandbox with `--system-roots minimal`
(/dev/shm closed, SysV IPC and mqueue refused) and its `roots` verb on
every bench (nova-tools #6527), and the trial users (nova-tools #6530) on
every bench that takes them. Trials under different users no longer share
/proc's environ or signals; abstract sockets are kept apart by Landlock's
scoping, which crosses users. The model:
`tla/TrialIsolation.tla`, one model with every design choice a switch and a
reversed witness per switch, each a cfg on it, one trial in slot 1 under
trial1 beside a peer trial under trial2: NoRetryFromAttempt (no action
after the start leads to a deal of the same attempt again, a fresh
deadline, a second launch or an exclusion from scoring; the operator's
Invalidate is the only exclusion) broken by AttemptVoid, ProbeVoid,
RestartRedeal, WithdrawRedeal, ProxyStatusFault, RelaunchOnFault,
AgentFaultHonored, GateTextFault and FaultOnBroke; FaultIsBench (every
fault and hold before the start, counted, within the cap) by NoFaultCap
and PostStartHold; NeverPushed by PushHeads; WithinBound by BoundsShared and
ResumeFromNow; NoSurvivorAtStart by SkipReset; CollectSafe (no survivor
writes while the outputs are read) by ReadBeforeKill; NoCrossAttempt by
SameUid, SkipLandlockCheck, and SamePath and SharedShm (each with
SkipReset, the layers beneath the reset); NoPeek by RefereeEarly and
LeakReason; GreenIsBoth by ExcuseAtBase, NoNonceCheck and
SkipMissingReferee; GreenNeedsBaseRed (the base's run, opt-in, at staging)
by BaseNoTimePasses; ExpectedNeverInCandidate (the candidate's actual
grants) by CandidateInDriver; ModelFixed (every attempt measures the card's
model, and its upstream requests are a function of the card and the
allowed fields) by EscalateTrial, ProxyAnyModel and ForwardRaw;
NoRetryFromAttempt also by NoCursorFence (a give-back planned before the
start committed after it) and CursorEarly (the cursor before the checks); ExclusionByStart (the operator's
window covers attempts by their start) by KeyOnScore; FailOnlyStarted (a
fail only for an attempt whose start cursor was written) by KeyOnAck;
HeadKeptOnRestart (the tick leaves an unhooked row's started attempt for
its worker) by HoldsWithdrawUnhooked; reach checks NeverOk, NeverHeld,
NeverExcluded, NeverWithdrawn and NeverOkAfterRestart. The store-visible
start (the record's and the cursor's marks), the worker's restart (unhook,
the run's tick, rehook) and the pre-start withdraw are in every
configuration, so NoRetryFromAttempt holds on the real paths, not only
behind its switches. Checked with TLC 1.8.0 (tla/ci-tlc.sh): the main
configuration passes every invariant; every witness and reach check is
violated on its own invariant.

## What the brief tells the worker

The brief tells the worker to cite the base-reds table instead of
re-running the tree at base, and a fix card never edits that table (LESSONS
C.17). It tells the worker to run the whole package of every file it
touches, never a subset (LESSONS C.18).

A brief never names a commit identity: the sprint has one (`nova-sprint identity`), which
hook and take print and the bench worker writes into the job's clone, and every commit of
every card is authored and committed as it; the contributor's own name goes only in a
`By:` line and a `Co-Authored-By:` trailer of the message. A brief that tells a worker to
commit as itself or as a row is wrong; `finish` refuses such a head (CORRECT-USE, "one commit
identity").

## Size and kind

Cards are pro-sized from the start: the design piece lands first, and each
later piece names a landed worked example; heavy is for design, model and
standard pieces only (LESSONS C.12; PRIORITY D38, T5). A card that writes a
new TLA+ model is written heavy at least (PRIORITY T4; the author's rule,
not checked at add). A card's base is
its stream branch, never another card's branch (LESSONS C.10). A read is
staged detached at the exact head with push disabled (LESSONS C.14). A card
whose work is already on its base is a duplicate brief, refused at add,
never dealt and failed as a worker's fault (LESSONS 3.22).

## Reports

A report is machine-read: verdict and full head first; a hold is a report
with its reason, not a commit message or a file (LESSONS C.15). A HOLD is
honest: LAND only with every done-when gate green at the exact head
(LESSONS C.19).

## The card is a structured record (decided 2026-11-06)

Glenn: "There is some value in having things *structured* that was an idea we
learned from v1." "As long as the *structure* exists and things aren't free form text, I'm happy." "So the structure we choose here is the SQL database." So the card contract above is a typed record, defined once
in `modules/store/schema.sql` (the table and its checks are the structure; the Go types mirror the columns; there is no second definition): the markdown brief is a serialization of it, `add` parses
the brief into the record and the lint is the parser's refusals naming the
field; the store keeps as columns the fields the engine reads (needs, after,
paths, tier, priority, done-when) and the prose as text; the deal message, the
report and the dashboard feed carry the same fields as JSON, and the dashboard reads the table;
the only free text is the prose a mind reads: the task itself and the reason lines;
v1's 400k generated lines came from making every internal message a record,
and the engine's internals stay plain Go.

## Admission: what add proves before a card exists (built 2026-11-07)

Intent rule 34: whatever can be found at add is found at add, and each
refusal names its one fix. `add` (dry run too) parses the brief, then proves
against origin and the roster; `check` re-proves every waiting or ready
producer the same way, and `restore` prints the same proof for the cards it
restored (an `ADMIT` line each). The parse refuses:

- **NEEDS-ROUTE: <name>** (repeatable). A work card is dealt only to a row that
  serves every route it names (a read reviews the finished diff without running
  gates or touching devices, so any row serving the card's tier may read it). A
  machine serves a route its nova-config machine record names in `routes`
  (`nova-config machine set <bench> --routes <a,b>`); kin serve no routes. The one parse is
  `card.NeedsRoutes`, which the tick, the unserved judgement and admission all
  read. Uppercase like every other key.
- **DONE-WHEN** that is not one command. A DONE-WHEN is one argv: words
  split at white space, a single or double quote joining what it encloses,
  run directly with no shell. So the line is refused (decided 2026-11-07,
  directive 77) when it carries shell syntax outside a quote (a backquote,
  `;`, `&`, `&&`, `|`, `||`, `<`, `>`, `(`, `)`, a backslash, `$(`, `${`, or
  `$` before a letter or `_`; a lone `$`, as in `^TestX$`, is a literal), when
  a quote is left open, or when its first word is not a program: a path (it
  holds a `/`), or a name that starts with a lower-case letter or digit, holds
  only letters, digits and `. _ + - @`, does not end in a dot, and is not a
  shell builtin (`cd`, `export`, `source`, ...). A sentence is caught by
  that form (`Verify the tests pass`, `tests, pass`), a lower-case sentence is
  not: what the coordinator can check is the form, because the bench's PATH
  is not readable from it. A name of the right form that is not on the bench
  is met where the gate runs, as the wall's own command-not-found. The fix
  line says to wrap a gate that needs a shell: `sh -c '...'`. The one parser
  is `edge.ParseGate`; admission (add, check, restore) and the worker's
  `RunTest` both call it, so what is admitted is what runs. Nothing is run
  at add.

Then, against the roster and origin:

- the stream is in the store and its base is at origin;
- a row up at width above zero serves the card's tier and every route;
- no DONE-WHEN or TEST names a roster bench as a word;
- each PATHS entry is at the base: a glob (`*`, `?`, `[`) matches a file or
  directory there; a literal exists, or its directory does, or its directory
  is declared in PATHS as `dir/` and that directory's parent exists (a new
  directory is declared, never implied); a new directory beside a namesake
  differing only in case or a trailing s is refused, naming it (`test/` where
  `tests/` is; added 2026-11-09 after rocketnet cards were dealt with `test/`);
- what each DONE-WHEN runs is there (added 2026-11-09, after `make test` was
  dealt to a Makefile with no `test` rule): `make <target>` (with `-C`, `-f`)
  needs a Makefile there with a rule, pattern rule or built-in source for the
  target, its includes read; a repository path as the first DONE-WHEN's
  program must exist. Admitted as unknowable: a Makefile or program in the
  card's PATHS, a program after an earlier DONE-WHEN (which may build it), and
  a Makefile with a computed or absent include or target;
- the work is not already at the base: the card's branch at origin, a HEAD
  line, or a PR's head is not an ancestor of the base tip, and the PR has not
  merged.

A red base is said, never refused (added 2026-11-08, after 171 cards went
onto a base red on 155 of 205 jobs unseen and none could land for an hour;
not refused because the cards that make the base green must get in too).
For a github stream, `add` (dry run too) and `stream add` read the base
tip's checks once, through the forge the landing reads them with
(`forge.Forge.Checks`), and red is the landing's own rule (`forge.CheckRed`,
the rule behind its "the base itself is red": a check completed in failure,
other checks still running or not). They admit and print `BASE RED <repo>
<base> at <sha12>: <n> checks red (<first five> and <m> more); cards land
only once it is green: make it green first (cards for that are admitted)`;
`check` shows a `CHECK RED` line for the stream (one read per stream).
Pending checks, no checks, green and a gate fault print nothing; a read that
fails is not red, as the landing reads it, and is a `WARN`.

`stream add` (and `check`, per stream) also reads the status checks the base
branch requires (branch protection and rulesets, one `gh api` each) and,
when one is named like a contributor agreement (`CLA`, `CAA`, "contributor",
"assignment agreement", "license agreement"), prints a warning, never a
refusal: the check, and the sprint's one commit identity (`nova-sprint
identity`) that every bench and kin commits as, for the human to sign
before the first card lands. Decided 2026-11-07 (directive 63): a forge exposes who has signed
only where the agreement's bot does, and most do not, so the signed identities
are not listed and an unsigned one is not refused at add; the warning is the
closest correct thing. A required-checks read that fails is itself a warning.
Routing a stream's cards away from a row whose identity cannot land is the
deal's, not admission's, and is not built here.

`stream add` proves the card branches `sprint/<stream>/<card>` can be
created: the name passes git's ref-name rules, the base is not `sprint` or
`sprint/<stream>`, no branch at origin is their parent (git refuses a branch
under a branch), the base is at origin, and with forge github this host's gh
identity has write, maintain or admin on the repository.

A restore refuses a card record whose state this build does not map (one of
waiting, ready, working, review, merging, landed, fail, done; round 29
dropped the old problem state),
naming the record. A dump of another shape (a v1 store with a `landed`
timestamp column) is refused before that by the backup header's schema
hash; there is no import verb.
