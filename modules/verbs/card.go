package verbs

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mas-bandwidth/nova-sprint/modules/cardkit"
	"github.com/mas-bandwidth/nova-sprint/modules/edge"
	"github.com/mas-bandwidth/nova-sprint/modules/store"
)

// CardBase opens the BASE tree a card names: dir as it is, or, when dir is
// a git clone and sha is given, the tree of commit sha in it (the binary's,
// cmd/nova-sprint; nil reads dir as an exported tree).
type CardBase func(ctx context.Context, dir, sha string) (*cardkit.Tree, error)

// cardVerbs are the brief tools (docs/CARD-KIT.md): they read files and a
// BASE tree, and need no store, bus or hook.
func cardVerbs() []*verb {
	return []*verb{
		{name: "card render", group: "work", usage: "<spec> --base <tree|clone> --out <brief> [--token <verdict>]... [--token-source <path>]... [--known <file>]...", flags: "base= out= token=* token-source=* known=*", min: 1, max: 1, run: runCardRender,
			about: "writes the brief a card spec describes, every fact pulled from BASE (PATHS by glob, declarations and § sections quoted verbatim with file:line, cited files pinned by sha256), then lints it",
			more:  []string{"--base is an exported BASE tree, or a git clone holding the spec's base commit; --token is a verdict the card's referee scores (lint checks it is live, not retired, in a --token-source BASE path prefix, default every .md document, and that a line citing a file for it cites one that holds it); --known is a file of language and toolchain names no BASE file holds (a project fact sheet's)"},
			needs: []string{"a directive whose fact BASE lacks (a glob matching nothing, a quote finding nothing): fix the spec", "lint findings in the brief written: fix the spec or its include, then render again"}},
		{name: "card lint", group: "work", usage: "<brief>... --base <tree|clone> [--token <verdict>]... [--token-source <path>]... [--known <file>]...", flags: "base= token=* token-source=* known=*", min: 1, max: -1, run: runCardLint,
			about: "checks each brief against its BASE: every cited path and § heading exists, every identifier shown as code is at BASE or declared by the brief, no retired term or verdict, a negative control required, no machine-local path; one line per finding with its defect class",
			needs: []string{"a finding: the fix printed beside it, in the spec or the hand text it came from"}},
		{name: "card verify", group: "work", usage: "<brief> --base <tree> [--run <command>]", flags: "base= run=", min: 1, max: 1, run: runCardVerify,
			about: "runs the brief's DONE-WHEN in the BASE tree (or --run, one command that runs it on a bench and prints its output) and checks the red: red at BASE, naming the card's PATHS or a stub, from no BASE file outside PATHS and not from the environment",
			needs: []string{"green at BASE, or red from outside PATHS: fix the card's stubs or PATHS, or land the slot it needs first", "red from the environment: fix the runner, then verify again"}},
	}
}

// cardOptions are lint's project inputs: --token verdicts, and the words of
// each --known file (whitespace-separated; # starts a comment).
func cardOptions(in *input) (cardkit.Options, error) {
	o := cardkit.Options{Tokens: in.list("token"), TokenSources: in.list("token-source")}
	for _, p := range in.list("known") {
		text, err := readCardFile(in.verb, p)
		if err != nil {
			return o, err
		}
		for _, line := range strings.Split(text, "\n") {
			line, _, _ = strings.Cut(line, "#")
			o.Known = append(o.Known, strings.Fields(line)...)
		}
	}
	return o, nil
}

func (e *Engine) cardTree(ctx context.Context, verb, dir, sha string) (*cardkit.Tree, error) {
	if dir == "" {
		return nil, misuse(verb, "--base <tree|clone> is required")
	}
	if e.CardBase != nil {
		t, err := e.CardBase(ctx, dir, sha)
		if err != nil {
			return nil, RefusalOr(err, broken("cannot read BASE "+dir+" at "+orWord(sha, "its tree")+" ("+errText(err)+")", "pass an exported BASE tree, or a clone that holds the commit"))
		}
		return t, nil
	}
	t, err := cardkit.DirTree(dir)
	if err != nil {
		return nil, RefusalOr(err, broken("cannot read BASE tree "+dir+" ("+errText(err)+")", "pass a readable --base directory"))
	}
	return t, nil
}

func readCardFile(verb, path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", RefusalOr(err, broken("cannot read "+path+" ("+errText(err)+")", "nova-sprint help "+verb))
	}
	return string(data), nil
}

func findingLines(name string, fs []cardkit.Finding) []string {
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = name + ": " + f.String()
	}
	return out
}

func lintRefusal(lines []string, fix string) *Fail {
	return &Fail{What: fmt.Sprintf("%d card finding(s)", len(lines)), Fix: fix, Detail: strings.Join(lines, "\n") + "\n", Exit: exitRefused}
}

func runCardRender(e *Engine, ctx context.Context, in *input, _ store.Snapshot) (string, error) {
	specPath, out := in.arg(0), in.str("out")
	if out == "" {
		return "", misuse(in.verb, "--out <brief> is required")
	}
	src, err := readCardFile(in.verb, specPath)
	if err != nil {
		return "", err
	}
	spec, err := cardkit.ParseSpec(src)
	if err != nil {
		return "", RefusalOr(err, refuse(specPath+": "+err.Error(), "fix the spec (docs/CARD-KIT.md)"))
	}
	t, err := e.cardTree(ctx, in.verb, in.str("base"), spec.Base)
	if err != nil {
		return "", err
	}
	dir := filepath.Dir(specPath)
	brief, err := cardkit.Render(spec, t, func(name string) (string, error) {
		return readCardFile(in.verb, filepath.Join(dir, name))
	})
	if err != nil {
		return "", RefusalOr(err, refuse(specPath+": "+err.Error(), "fix the spec: every fact it names must be at BASE"))
	}
	if err := os.WriteFile(out, []byte(brief), 0o644); err != nil {
		return "", RefusalOr(err, broken("cannot write "+out+" ("+errText(err)+")", "pass a writable --out"))
	}
	b, _ := cardkit.ParseBrief(brief)
	o, err := cardOptions(in)
	if err != nil {
		return "", err
	}
	if fs := cardkit.Lint(b, t, o); len(fs) > 0 {
		return "", lintRefusal(findingLines(out, fs), "fix the spec or its include, then nova-sprint card render "+specPath+" again")
	}
	return done("nova-sprint card verify "+out+" --base <tree>", fmt.Sprintf("rendered %s: %d lines, PATHS %s; lint clean", out, strings.Count(brief, "\n"), b.Field("PATHS"))), nil
}

func runCardLint(e *Engine, ctx context.Context, in *input, _ store.Snapshot) (string, error) {
	o, err := cardOptions(in)
	if err != nil {
		return "", err
	}
	var lines []string
	for _, p := range in.args {
		text, err := readCardFile(in.verb, p)
		if err != nil {
			return "", err
		}
		b, err := cardkit.ParseBrief(text)
		if err != nil {
			lines = append(lines, p+": form line 0: "+err.Error())
			continue
		}
		t, err := e.cardTree(ctx, in.verb, in.str("base"), b.Field("BASE"))
		if err != nil {
			return "", err
		}
		lines = append(lines, findingLines(p, cardkit.Lint(b, t, o))...)
	}
	if len(lines) > 0 {
		return "", lintRefusal(lines, "fix each finding at its source (the spec, the hand text or the fact sheet), then lint again")
	}
	return done("nova-sprint card verify <brief> --base <tree>", fmt.Sprintf("%d brief(s) lint clean", len(in.args))), nil
}

// cardVerifyTimeout bounds one gate run at BASE.
const cardVerifyTimeout = 2 * time.Hour

func runCardVerify(e *Engine, ctx context.Context, in *input, _ store.Snapshot) (string, error) {
	text, err := readCardFile(in.verb, in.arg(0))
	if err != nil {
		return "", err
	}
	b, err := cardkit.ParseBrief(text)
	if err != nil {
		return "", RefusalOr(err, refuse(in.arg(0)+": "+err.Error(), "fix the brief's form"))
	}
	t, err := e.cardTree(ctx, in.verb, in.str("base"), b.Field("BASE"))
	if err != nil {
		return "", err
	}
	line, dir := b.Field("DONE-WHEN"), in.str("base")
	if in.str("run") != "" {
		line, dir = in.str("run"), ""
	}
	argv, why := edge.ParseGate(line)
	if why != "" {
		return "", misuse(in.verb, "not one command ("+why+"): "+clip(line))
	}
	if e.CardExec == nil {
		return "", broken("card verify cannot run commands in this build", "run it from the nova-sprint binary")
	}
	res, err := e.CardExec.Run(ctx, edge.Cmd{Argv: argv, Dir: dir, Timeout: cardVerifyTimeout, MaxBytes: 4 << 20})
	if err != nil && res.ExitCode == 0 {
		return "", RefusalOr(err, broken("the gate did not run ("+errText(err)+")", "check the command and the runner"))
	}
	output := res.Stdout + "\n" + res.Stderr
	fs := cardkit.Judge(b, t, res.ExitCode, output)
	if len(fs) > 0 {
		return "", lintRefusal(findingLines(in.arg(0), fs), "fix the card (its stubs, PATHS or NEEDS) or the runner, then verify again")
	}
	return done("nova-sprint add", fmt.Sprintf("%s: red at BASE inside PATHS (exit %d)", in.arg(0), res.ExitCode), "the red: "+cardkit.RedLine(b, output)), nil
}
