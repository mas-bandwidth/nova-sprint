package main

import (
	"context"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/policy"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/run"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/verbs"
	"runtime/debug"
	"strings"
	"testing"
)

func TestSelfBusReplyStopsWithoutSending(t *testing.T) { // unitlint: serial, it sets the process environment (t.Setenv)
	t.Setenv("NOVA_BUS_FROM", "sprint")
	t.Setenv("NOVA_BUS_ID", "1-1")
	t.Setenv("PATH", t.TempDir())
	if code := command([]string{"bus-reply"}); code != 0 {
		t.Fatalf("self callback exit %d", code)
	}
}
func TestDashRefusesAFlagItDoesNotTake(t *testing.T) {
	t.Parallel()
	if code := command([]string{"dash", "--pull", "http://example.test", "--pg", "fake"}); code != 2 {
		t.Fatalf("exit %d", code)
	}
}

func TestPolicyEvalIsTheChild(t *testing.T) {
	t.Parallel()
	if policy.EvalArg != "policy-eval" {
		t.Fatal(policy.EvalArg)
	}
}

func TestHiddenSetupModesFailClosedWithoutCredentials(t *testing.T) { // unitlint: serial, it sets the process environment (t.Setenv)
	t.Setenv("NOVA_PG_DSN", "")
	t.Setenv("NOVA_SPRINT_PG_PASSWORD", "")
	t.Setenv("NOVA_PG_ADMIN_PASSWORD", "")
	for _, args := range [][]string{{"--internal-model-probe", "unsupported", "openai", "UNSUPPORTED_API_KEY", "", ""}, {"--internal-setup-role"}, {"--internal-setup-role-fresh"}, {"--internal-write-continuation"}, {"--internal-role-exists"}, {"--internal-setup-role-password"}, {"--internal-store-probe"}, {"--internal-store-setup"}} {
		code, handled := internalCommand(context.Background(), args)
		if !handled || code == 0 {
			t.Fatalf("%v: handled=%v exit=%d", args, handled, code)
		}
	}
}

type oldTools struct{}

func (oldTools) Fleet(context.Context) error                         { return nil }
func (oldTools) ToolsVersion(context.Context) (string, error)        { return "v1.6.29", nil }
func (oldTools) Schema(context.Context) (bool, error)                { return true, nil }
func (oldTools) History(context.Context) error                       { return nil }
func (oldTools) Run(context.Context) (run.ChooserStatus, error)      { return run.ChooserStatus{}, nil }
func (oldTools) Workers(context.Context) ([]verbs.WorkerUnit, error) { return nil, nil }
func (oldTools) Worker(context.Context, string) (verbs.WorkerUnit, bool, error) {
	return verbs.WorkerUnit{}, false, nil
}

func TestCheckRefusesToolsBelowThePin(t *testing.T) {
	t.Parallel()
	e := verbs.Engine{Doctor: oldTools{}, Bus: present{}, ToolPin: toolPin}
	result := e.Execute(context.Background(), []string{"check"})
	if result.Exit == 0 || !strings.Contains(result.Output, "CHECK RED nova-tools v1.6.29 is below the pin "+toolPin) {
		t.Fatalf("result=%+v", result)
	}
}

func TestDirtyBuildDoesNotClaimCommitIdentity(t *testing.T) {
	t.Parallel()
	clean := []debug.BuildSetting{{Key: "vcs.revision", Value: "0123456789abcdef"}, {Key: "vcs.modified", Value: "false"}}
	if got := sourceVersion(clean); got != "dev+0123456789ab" {
		t.Fatalf("clean %q", got)
	}
	clean[1].Value = "true"
	if got := sourceVersion(clean); got != "dev+0123456789ab-dirty" {
		t.Fatalf("dirty %q", got)
	}
	if got := sourceVersion(nil); got != "dev" {
		t.Fatalf("unknown %q", got)
	}
}

func TestModuleInstallAnswersItsTag(t *testing.T) {
	t.Parallel()
	if got := buildVersion("v2.0.69", nil); got != "v2.0.69" {
		t.Fatalf("go install @tag %q", got)
	}
	checkout := []debug.BuildSetting{{Key: "vcs.revision", Value: "0123456789abcdef"}, {Key: "vcs.modified", Value: "false"}}
	if got := buildVersion("v2.0.70-0.20261212151206-0123456789ab", checkout); got != "dev+0123456789ab" {
		t.Fatalf("checkout %q", got)
	}
	if got := buildVersion("(devel)", nil); got != "dev" {
		t.Fatalf("devel %q", got)
	}
	if got := buildVersion("", nil); got != "dev" {
		t.Fatalf("empty %q", got)
	}
}
