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
coordinator declares it on the stream, round 34:

    nova-sprint stream set <s> --isolation trial \
        --referee "<one command>" --referee-dir <dir>[:<dir>...] \
        [--referee-base-red yes] --trial-read <dir>[:<dir>...]

(`stream add` takes the same flags; `--isolation none` clears the trial and
its referee, `--referee none` the referee alone.) The referee is one command
as a DONE-WHEN is; its directory holds the held-out assets (the pristine
slot tests and the held-out cases), outside every `--wall-read`. The
directory is ':'-separated candidates, each absolute or `~/` (the bench
worker's home), and a bench uses the first that is a directory there:
`/opt/nova/schema-referee:~/sdk-referee` serves Linux benches and macOS
ones. The attempt's wall reaches none of the candidates.

`--trial-read` is the trial's toolchain allow-list (`none` clears it): a
trial's walls (the attempt's, its gates' and the referee's) read only these
directories, the harness binary's and the repository's siblings, never the
bench's `--wall-read` grants (`~/sdk` holds serialize-v2.1.1, a reference
implementation of the wire format, and `~/go` may hold checkouts). Each entry
is absolute or `~/` and names one toolchain's own directory, e.g.
`~/sdk/bin:~/sdk/zig-0.17.1`; an entry absent on a bench is left out there.
The worker refuses the attempt, before its wall starts, for an entry that is
an SDK root or holds one (or the home), one that is, holds or lies in a
`serialize*` tree of an SDK root, a referee directory, the work clones or the
mirror, and one holding a link into any of those. Any other link in a listed
directory (`~/sdk/bin`'s into toolchains not listed) leads where the wall
cannot read.

What a bench worker does with a work card of a trial stream
(`modules/edge/worker/trial.go`):

1. take gives the card only to a caller that passes `--isolation trial` (a
   bench worker that isolates); a friend row or an older worker is refused
   before the acknowledgement and releases it. The referee is kept outside
   the job directory; the receipt there has neither command nor directory.
2. Staging fetches as always into the bench's mirror and work clone, makes
   the worker's own clone of the job outside the job directory, at the start
   head (a retry's stream tip merged in), and exports that commit's tree into
   the job directory as a plain directory: no `.git`, no history, no remote,
   no other branch. JOB.md and the prompt say so: edit files, run no git.
3. The attempt's wall reads no work clone and no mirror (the trees of every
   card the bench fetched), and of the bench's toolchains only the trial
   read list, denies the network but the key proxy, whatever
   the wall's config, and writes only the job directory. It refuses to start
   a harness that reaches its provider with its own login or not through the
   proxy, a write outside the job directory, and any read or write grant
   that reaches the referee's directory.
4. After the harness (every process of the job killed), the worker commits,
   outside the wall, what the tree changed inside the card's PATHS, in its
   own clone; a change or new file outside PATHS (a hook planted in a
   sibling file) is never collected: the step log names it, and every gate
   runs on a fresh export of the collected head, so it is reverted. A tree
   replaced by a link is refused.
5. The DONE-WHENs, then the stream's gates (unchanged, a gate red at the base
   still excused), run on that export.
6. Then the referee, outside the attempt's wall: a fresh export of the head
   into `<root>/referee/<consumer>` (outside every job directory), its own
   wall with the referee's directory readable and no network at all, cwd the
   tree. Its environment: `NOVA_SPRINT_CARD` (the producer), `NOVA_SPRINT_CONSUMER`,
   `NOVA_SPRINT_STREAM`, `NOVA_SPRINT_PATHS` (comma-joined),
   `NOVA_SPRINT_TAGS` (`k=v` space-joined) and `NOVA_SPRINT_TAG_<key>` per
   tag, `NOVA_SPRINT_REFEREE_DIR`, `NOVA_SPRINT_HEAD`, `NOVA_SPRINT_TREE`.
   One dispatcher picks the suite from them, overwrites the slot's test file
   with the pristine one and adds the held-out files from the referee's
   directory into its scratch tree, and runs them. The referee is not a
   regression gate: green is the DONE-WHENs at exit 0 and the referee at exit
   0 at the head, never excused at the base. With `--referee-base-red yes`
   it is run at the untouched base too, where it must exit non-zero; green
   there is a fault naming the referee.
7. Its output is never in the report (a later attempt reads reports): the
   reason says its exit and where its log is kept on the bench,
   `<root>/referee-logs/<consumer>@<gen>.log`. The job record keeps both
   exits (`RefereeExit`, `RefereeBaseExit`). The worker pushes the collected
   head as it pushes any head; the attempt never runs git.

A brief tags its card for the referee with `TAGS: lang=go slot=3` (key=value
pairs split by spaces or commas, each key once: a key starts with a letter
and holds letters, digits and `_`; a value is 1 to 128 of a-z A-Z 0-9 . _ -),
refused at add otherwise. Reads of a trial stream are staged as ever (a
reviewer reads a checkout); only work attempts are isolated. The model:
`tla/TrialIsolation.tla` (NoPeek, GreenIsBoth, RefereeAfterAgent; reversed
witnesses Early, Leak, Excused).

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
