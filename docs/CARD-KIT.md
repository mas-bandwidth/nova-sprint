# The card kit: `nova-sprint card`

`nova-sprint card` writes a brief and checks it against the BASE tree the card
names, so that facts are pulled from the tree, never typed. It has three verbs.
None of them needs a store, the bus or a hook:

| verb | does | refuses (exit 1) |
|---|---|---|
| `card render <spec> --base <tree\|clone> --out <brief>` | writes the brief a card spec describes, then lints it | a directive whose fact BASE lacks; any lint finding in the brief written |
| `card lint <brief>... --base <tree\|clone>` | the mechanical checks below, one line per finding | any finding |
| `card verify <brief> --base <tree> [--run <command>]` | runs the DONE-WHEN in the BASE tree, or `--run` (one command that runs it on a bench), and judges the red | green at BASE; a red from outside PATHS or from the environment |

`--base` is an exported tree or a git clone. Given a clone and a brief or spec
with a `BASE:` line, the verb reads that commit's tree: it is exported once with
`git archive` into a cache under the system temp directory.
`--token <verdict>` names a verdict the card's referee scores.
`--token-source <path>` names a BASE path prefix the referee scores against;
with none given, that is every `.md` document.
`--known <file>` lists language and toolchain names that no BASE file holds.

The code is `modules/cardkit`, which is pure: it reads a tree and text and runs
nothing. The verbs are in `modules/verbs/card.go`, and the clone export is in
`cmd/nova-sprint/card_base.go`.

## The spec, the interface a project adapter writes

A spec has one directive per line and `#` comments. The header directives are:

    tier <tier>            base <sha>           needs <cards>|none    after <cards>
    paths <glob>...        create <path>...     priority <level>      tags <words>
    test <command>         done-when <command>

`paths` globs are matched at BASE (`path.Match`, so `*` does not cross a `/`).
Each glob must match a file, and each `create` must be absent at BASE. Together
they become PATHS.

The body directives run in order:

| directive | output |
|---|---|
| `text <line>`, or `text <<END` ... `END` | the literal lines |
| `include <file>` | a file beside the spec, verbatim: the hand text, a fact sheet |
| `section <title>` | `## <title>` |
| `quote <path> [<regex>]` | the whole BASE file, or every matching line as `path:line: text`, in a fenced block; nothing matching refuses the render |
| `declarations` | for every name an inline code span above shows, the line that declares it at BASE, from the PATHS directories or a cited file, as `file:line: <line>` |
| `sections [<n>]` | every `§N` the body above cites, quoted verbatim from its heading to the next heading of the same level. A section longer than `n` lines is pinned by its line range and sha256 instead |
| `fixtures` | every cited BASE file outside PATHS, other than a document, with its byte count and sha256 |
| `retired` | every term a BASE document's table marks `RETIRED` |

Everything project-specific stays in the project's adapter: which files are
hooks, which names matter, the referee's verdicts, the language fact sheets.
For mas-bandwidth/schema-referee, that adapter is
`calibration/gen/card_adapter.py`.

## The checks (`card lint`)

The defect classes are those of schema-referee's `calibration/CARD-QUALITY.md`.

- **form**: a tier line, PATHS, a DONE-WHEN that is one command
  (`edge.ParseGate`), and a body.
- **B, paths**: every token holding a `/` whose first segment is a top-level
  directory of BASE must exist at BASE or be one of PATHS.
- **B, sections**: every `§N` resolves to a heading numbered `N` in the document
  it belongs to. The document is a bare name just before it (`SPEC §4.3`,
  `` `SPEC-TABLES` §16 ``), else the last document named before it on its line,
  else its paragraph's. Lists (`§§4.3,4.6`) and ranges (`§§2–4`) are expanded.
  A § with no document fails. Another standard's section (`C11 §6.2.2`) is
  skipped.
- **A and C, identifiers**: every identifier that an inline code span shows must
  be one of these:
  - declared by the brief: in a fenced block (other than one render pulled from
    BASE), in a definition span (`func f`, `class C`, `f(x) -> T`, `x :: proc`,
    a value shape), introduced by the prose before it ("Define `f`", "a helper
    named `h`"), bound by an expression (`x = ...`), a declared prefix (`p03_`),
    or matched by a declared placeholder name (`R<min>_<max>`, a type variable
    `T`);
  - a `--known` name;
  - found in a BASE file.

  A `Type.member` must be found in one BASE file together with its owner. A
  span that leads with a name, on a line that cites exactly one BASE code file,
  must name something in that file.
- **G, verdicts**: no span uses a term that BASE marks RETIRED, unless its line
  says it is retired. Each `--token` must be in a `--token-source` file at BASE
  and must not be retired. A line that shows a token as code and cites a
  document or token source must cite one that holds the token.
- **H**: the brief requires a negative control.
- **I**: the body cites no machine-local path (`~/`, `$HOME/`, `/home/`,
  `/Users/`, `/var/tmp/`, `/opt/`, `/tmp/`). The header's TEST and DONE-WHEN may
  name the bench toolchain.

## The judgement (`card verify`)

The card is sound when all of these hold:

- the gate exits non-zero at BASE;
- some output line names a PATHS file or a not-implemented stub;
- no error line names a BASE file outside PATHS, other than a test file (classes
  D and E: the red belongs to a shared file or to another slot);
- no line is the environment's: no such file, permission denied, command not
  found, a read-only file system, an AppleDouble `._` file, and the like.

`verify` is one run and one judgement, not a state machine, so it has no TLA+
model.
