package worker

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mas-bandwidth/nova-sprint/modules/card"
)

// JobMDName is the file the worker writes in a card's job directory at
// stage (defect 68): what the card is, where its checkout is, and exactly
// how it finishes. The prompt points the harness at it and carries the same
// finish rules (finishRules_internal), so the two never disagree. It is the
// worker's file for the harness: a brief may send the harness to read it,
// and a brief that asks the harness to write one is refused at add as a
// retired v1 mechanic (modules/verbs/brief_lint.go).
const JobMDName = "JOB.md"

// writeJobMD_internal writes j's JOB.md in its job directory.
func writeJobMD_internal(j Job) error {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\nThis file is the worker's: it says what this card is and exactly how it finishes.\n\n", j.Consumer)
	fmt.Fprintf(&b, "card: %s (%s, tier %s) for %s in stream %s\n", j.Consumer, j.Kind, cmp.Or(j.Tier, "-"), cmp.Or(j.Producer, "-"), cmp.Or(j.Stream, "-"))
	fmt.Fprintf(&b, "repository: %s\nbase: %s at %s\n", j.Repo, cmp.Or(j.Base, "-"), cmp.Or(j.BaseSHA, "-"))
	if j.Kind == "read" {
		fmt.Fprintf(&b, "checkout: %s (detached at %s, the head under review)\n", j.WorktreeDir, j.Head)
	} else if j.Trial {
		fmt.Fprintf(&b, "tree: %s (a plain copy of %s: no git, no history, no network but the model)\n", j.WorktreeDir, cmp.Or(j.PriorHead, j.BaseSHA))
	} else {
		fmt.Fprintf(&b, "checkout: %s (on branch %s, at %s)\n", j.WorktreeDir, j.Branch, cmp.Or(j.PriorHead, j.BaseSHA))
	}
	for _, kv := range [][2]string{{"prior head (continue from it)", j.PriorHead}, {"prior finding", j.Finding}, {"paths", strings.Join(j.Paths, ", ")}} {
		if kv[1] != "" {
			fmt.Fprintf(&b, "%s: %s\n", kv[0], kv[1])
		}
	}
	if note := preMergeNote_internal(j); note != "" {
		fmt.Fprintf(&b, "\n%s\n", note)
	}
	for _, d := range j.DoneWhen {
		fmt.Fprintf(&b, "done-when: %s\n", d)
	}
	if j.Kind != "read" {
		for _, g := range j.StreamGates {
			fmt.Fprintf(&b, "stream gate: %s\n", g)
		}
	}
	if body := strings.TrimSpace(cmp.Or(j.Prose, j.Brief)); body != "" {
		fmt.Fprintf(&b, "\n## The card\n\n%s\n", body)
	}
	fmt.Fprintf(&b, "\n## How this card finishes\n\n%s", finishRules_internal(j))
	if err := os.WriteFile(filepath.Join(j.JobDir, JobMDName), []byte(b.String()), 0o644); err != nil {
		return fmt.Errorf("write %s for %s: %w", JobMDName, j.Consumer, err)
	}
	return nil
}

// preMergeNote_internal is what staging's merge of the stream tip into the
// prior head (j.PreMerge) means for the harness, word for word the same in
// JOB.md and the prompt; "" when staging made none. Conflicted, the
// harness must resolve the markers committed in the merge before anything
// else.
func preMergeNote_internal(j Job) string {
	pm := j.PreMerge
	if pm == nil {
		return ""
	}
	base := cmp.Or(j.Base, "the base")
	if len(pm.Conflicts)+len(pm.Unmarked) == 0 {
		return "The worker merged " + base + " at " + pm.Tip + " into the prior head before you started: the checkout is at that merge, " + pm.Head + ". Continue from it."
	}
	note := "The worker merged " + base + " at " + pm.Tip + " into the prior head before you started, and the merge conflicted: the checkout is at that merge, " + pm.Head + ", committed with its conflicts unresolved.\n"
	if len(pm.Conflicts) > 0 {
		note += "These files hold conflict markers (<<<<<<<, =======, >>>>>>>):\n  " + strings.Join(pm.Conflicts, "\n  ") + "\n"
	}
	if len(pm.Unmarked) > 0 {
		note += "These conflicted with no marker (a binary file, or one deleted on one side), and are as the prior head had them: compare each with " + base + "'s (git show " + pm.Tip + ":<path>) and take what the card needs:\n  " + strings.Join(pm.Unmarked, "\n  ") + "\n"
	}
	note += "You must resolve every one of them first, keeping the card's intent and the base's changes, and commit the resolution: the worker fails a head that still holds a conflict marker in these files. Never hand-merge a file under generated/: resolve its sources, then regenerate it with the repo's generator."
	if j.Trial { // a trial's tree has no git: the worker collects the resolution
		note = strings.NewReplacer(" (git show "+pm.Tip+":<path>)", "", ", and commit the resolution", "").Replace(note)
	}
	return note
}

// finishRules_internal is how j finishes on a bench, word for word the
// same in JOB.md and the prompt: what to leave in the checkout, the
// identity its commits carry, the forms of result.json, and what the worker
// does after (it pushes; the harness runs no git push and no gh, and the
// landing opens the pull request).
func finishRules_internal(j Job) string { return finishRules(j, nil) }

// KinFinish is a kin row's report verbs for one card: its <card>@<gen>,
// the row and the epoch.
type KinFinish struct {
	Ref, Row string
	Epoch    int
}

// KinFinishRules is how a card a kin row took finishes (take's text): the
// rules JOB.md carries, with the row pushing its own branch and reporting
// by finish, read or report in place of result.json.
func KinFinishRules(j Job, k KinFinish) string { return finishRules(j, &k) }

// StartHead is the head a work attempt starts from: its branch's tip at
// origin when the branch holds work past the base (an earlier attempt
// pushed it, whether or not the store learned it: a withdraw reads no
// origin), else the store's prior head ("" on a first attempt). take hands
// it over as the receipt's prior_head; the attempt merges a newer base into
// it and never rebases. Model: tla/Runner.tla TakePrior, HolderStartsFromTip.
func StartHead(base, prior, tip string) string {
	if tip != "" && tip != base {
		return tip
	}
	return prior
}

// finishRules is the one text of how j finishes: a bench's (k nil: the
// harness writes result.json, the worker pushes) or a kin row's (k: the row
// pushes and runs the verb).
func finishRules(j Job, k *KinFinish) string {
	res := filepath.Join(j.JobDir, "result.json")
	if k == nil {
		if j.Kind == "read" {
			return "1. Read the head checked out in " + j.WorktreeDir + " against the card. Edit no tracked file, commit nothing, run no git push and no gh.\n" +
				"   Do not run done-when or stream gate commands: the work attempt ran them, and landing runs CI. Read the diff against the base, the code, the invariants and the tests.\n" +
				"2. Write " + res + ", then exit 0. Its forms:\n" +
				"   {\"result\":\"ok\"}: the head meets the card as written.\n" +
				"   {\"result\":\"fix\",\"finding\":\"<path>:<line>: <the defect and its repair>\"}: it does not; name every defect.\n" +
				"   {\"result\":\"fault\",\"reason\":\"<why>\"}: you could not judge it (a tool or a missing input).\n" +
				routeFault_internal() +
				"A run that exits without " + res + " is reported a fault.\n"
		}
		if j.Trial {
			return trialFinishRules_internal(j, res)
		}
		return "1. Commit your work in " + j.WorktreeDir + " on branch " + j.Branch + " (git add, then git commit -F <message file>). Run no git push and no gh: the worker pushes the branch after you exit, and the landing opens the pull request.\n" +
			"   Never rebase or reset the branch: the head must descend from where this attempt started, or the worker refuses it; the worker brings it onto the base after you exit.\n" +
			"   Commit only the files the card's paths name: what you leave uncommitted outside them (build output) is never committed for you.\n" +
			"   The wall has no network: cargo builds offline from the bench's registry, so a crate the bench lacks fails at once; report that as fail, naming the crate.\n" +
			commitIdentity_internal(j) +
			"2. Run every done-when command in the checkout; each must exit 0.\n" +
			streamGatesRule_internal(j, false) +
			"3. Write " + res + ", then exit 0. Its forms:\n" +
			"   {\"result\":\"ok\"}: the work is committed and every done-when command is green.\n" +
			"   {\"result\":\"fail\",\"reason\":\"<what is not done, and why>\"}: you could not finish it; say what you found.\n" +
			refuted_internal("{\"result\":\"fail\",\"reason\":\"refuted: <what you tried, and what it showed>\"}") +
			"The worker pushes your commits and runs every done-when command at that head itself: that decides the result, not " + res + ".\n"
	}
	tail := fmt.Sprintf(" --as %s --epoch %d", k.Row, k.Epoch)
	fault := "   nova-sprint report " + k.Ref + " --result fault --reason \"<why>\"" + tail + ": a tool, the harness or a route failed, not the work; a reason starting " + card.MissingRoute + " <route> leaves the card waiting, with that reason, for the coordinator.\n"
	if j.Kind == "read" {
		return "1. Check out " + j.Head + " detached in a fresh directory of your own and read it against the card. Edit no tracked file, commit nothing, push nothing.\n" +
			"   Do not run done-when or stream gate commands: the work attempt ran them, and landing runs CI. Read the diff against the base, the code, the invariants and the tests.\n" +
			"2. Answer with one of:\n" +
			"   nova-sprint read " + k.Ref + " yes" + tail + ": the head meets the card as written.\n" +
			"   nova-sprint read " + k.Ref + " fix --finding \"<path>:<line>: <the defect and its repair>\"" + tail + ": it does not; name every defect.\n" +
			fault
	}
	return "1. In a fresh clone of your own, commit your work on branch " + j.Branch + " (from the head take said to continue from when it names one, never the base then; else the base), then git push origin " + j.Branch + ". Open no pull request: the landing opens it.\n" +
		"   To take in a newer base (a merge conflict), merge it into the branch, never rebase, so the earlier attempts' work and history stay.\n" +
		kinIdentity(j) +
		"2. Run every done-when command at the head you pushed; each must exit 0.\n" +
		streamGatesRule_internal(j, true) +
		"3. Report with one of:\n" +
		"   nova-sprint finish " + k.Ref + " --head <sha>" + tail + ": the work is pushed at <sha> and every done-when command is green.\n" +
		"   nova-sprint finish " + k.Ref + " --failed --reason \"<what is not done, and why>\"" + tail + ": you could not finish it; say what you found.\n" +
		refuted_internal("nova-sprint finish "+k.Ref+" --failed --reason \"refuted: <what you tried, and what it showed>\""+tail) +
		fault
}

// streamGatesRule_internal is the finish rule for the stream's gates
// (j.StreamGates) on a work job, "" for a read or a stream with none: run
// each at the same head after the done-when commands; one red at the base as
// well is the base's, not the card's. kin: a kin row says so in its finish
// reason; a bench's worker says it in the report itself
// (streamGates_internal).
func streamGatesRule_internal(j Job, kin bool) string {
	if j.Kind == "read" || len(j.StreamGates) == 0 {
		return ""
	}
	base := cmp.Or(j.BaseSHA, "the base")
	rule := "   Run every stream gate (the stream gate lines: every card of stream " + j.Stream + " passes them) at the same head; each must exit 0, except one that is red at the base the card started from (" + base + "), or at the stream tip merged into it, as well: that is the base's fault, not this card's, and is no reason to fail the work.\n"
	if !kin {
		return rule
	}
	return rule + "   Name such a gate in the finish: --head <sha> --reason \"stream gate <command> is red at base " + base + "\".\n"
}

// refuted_internal is the finish rule for a brief the work refutes, in the
// form form (card.Refuted): the card waits held for the coordinator instead
// of being dealt again, the same brief being refuted again.
func refuted_internal(form string) string {
	return "   " + form + ": the brief is refuted (its red test cannot be made to fail at the base) or cannot be met as written (start the reason brief-defect: instead). The card waits for the coordinator instead of being dealt again.\n"
}

// commitIdentity_internal is the sprint's commit identity rule for a work
// job (CommitRules), which the worker has already configured in the
// checkout; "" for a job with none (staging refuses it).
func commitIdentity_internal(j Job) string {
	if j.CommitName == "" || j.CommitEmail == "" {
		return ""
	}
	return "   This checkout is already configured; do not change it. " + strings.ReplaceAll(strings.TrimRight(CommitRules(j.CommitName, j.CommitEmail), "\n"), "\n", "\n   ") + "\n"
}

// kinIdentity is the commit identity rule for a kin's own clone, which
// nobody has configured for it.
func kinIdentity(j Job) string {
	if j.CommitName == "" || j.CommitEmail == "" {
		return ""
	}
	return "   " + strings.ReplaceAll(strings.TrimRight(CommitRules(j.CommitName, j.CommitEmail), "\n"), "\n", "\n   ") + "\n"
}

// routeFault_internal is the finish rule for a route or device this bench
// lacks: a fault whose reason starts card.MissingRoute leaves the card waiting,
// with that reason, for the coordinator instead of dealing it again (defect 48).
func routeFault_internal() string {
	return fmt.Sprintf("   {\"result\":\"fault\",\"reason\":\"%s <route> <what is missing>\"}: the work needs a route or device this bench lacks (a tool, a device, a network); <route> is one word, the name a brief declares with %s: <route>. The card waits for the coordinator instead of being dealt again.\n", card.MissingRoute, card.RouteField)
}

// trialFinishRules_internal is how a trial attempt finishes (trial.go):
// it edits a plain tree, and the worker collects, tests and judges it.
func trialFinishRules_internal(j Job, res string) string {
	return "1. Edit the files in " + j.WorktreeDir + ". It is a plain copy of the card's start, with no git repository, no history and no other branch; run no git. The wall reaches only the model: there is no network.\n" +
		"   When you exit, the worker takes what you changed inside the card's paths (" + strings.Join(j.Paths, ", ") + "). Anything you change or create outside them is discarded, never tested.\n" +
		"2. Run every done-when command in " + j.WorktreeDir + "; each must exit 0.\n" +
		streamGatesRule_internal(j, false) +
		"3. Write " + res + ", then exit 0. Its forms:\n" +
		"   {\"result\":\"ok\"}: the work is done and every done-when command is green.\n" +
		"   {\"result\":\"fail\",\"reason\":\"<what is not done, and why>\"}: you could not finish it; say what you found.\n" +
		refuted_internal("{\"result\":\"fail\",\"reason\":\"refuted: <what you tried, and what it showed>\"}") +
		"The worker runs every done-when command at the head it collected, then the stream's own checks: those decide the result, not " + res + ".\n"
}
