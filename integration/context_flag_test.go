//go:build integration
// +build integration

package integration

import (
	"strings"
	"testing"

	"github.com/windsorcli/cli/integration/helpers"
)

// =============================================================================
// Integration Tests
// =============================================================================

func TestContextFlag_OverridesActiveContextForOneInvocation(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "default"}, env)
	if err != nil {
		t.Fatalf("init default: %v\nstderr: %s", err, stderr)
	}

	stdout, stderr, err := helpers.RunCLI(dir, []string{"get", "context"}, env)
	if err != nil {
		t.Fatalf("get context: %v\nstderr: %s", err, stderr)
	}
	if got := strings.TrimSpace(string(stdout)); got != "default" {
		t.Fatalf("expected baseline context 'default', got %q", got)
	}

	stdout, stderr, err = helpers.RunCLI(dir, []string{"get", "context", "--context", "test"}, env)
	if err != nil {
		t.Fatalf("get context --context test: %v\nstderr: %s", err, stderr)
	}
	if got := strings.TrimSpace(string(stdout)); got != "test" {
		t.Errorf("expected --context to override to 'test', got %q", got)
	}

	stdout, stderr, err = helpers.RunCLI(dir, []string{"get", "context"}, env)
	if err != nil {
		t.Fatalf("get context (after override): %v\nstderr: %s", err, stderr)
	}
	if got := strings.TrimSpace(string(stdout)); got != "default" {
		t.Errorf("expected --context override not to persist to .windsor/context, got %q", got)
	}
}

func TestContextFlag_DoesNotBypassTrustedDirectoryCheck(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")
	_, stderr, err := helpers.RunCLI(dir, []string{"plan", "terraform", "cluster", "--context", "test"}, env)
	if err == nil {
		t.Fatal("expected failure but command succeeded")
	}
	if !strings.Contains(string(stderr), "trusted") {
		t.Errorf("expected stderr to mention 'trusted', got: %s", stderr)
	}
}

func TestContextFlag_EnvironmentOverrideReachesNestedCalls(t *testing.T) {
	t.Parallel()
	dir, env := helpers.CopyFixtureOnly(t, "default")
	helpers.MarkAsGitRepo(t, dir)
	_, stderr, err := helpers.RunCLI(dir, []string{"init", "default"}, env)
	if err != nil {
		t.Fatalf("init default: %v\nstderr: %s", err, stderr)
	}

	childEnv := append(append([]string{}, env...), "WINDSOR_CONTEXT_OVERRIDE=test")
	stdout, stderr, err := helpers.RunCLI(dir, []string{"get", "context"}, childEnv)
	if err != nil {
		t.Fatalf("get context with WINDSOR_CONTEXT_OVERRIDE: %v\nstderr: %s", err, stderr)
	}
	if got := strings.TrimSpace(string(stdout)); got != "test" {
		t.Errorf("expected WINDSOR_CONTEXT_OVERRIDE to override to 'test', got %q", got)
	}

	stdout, stderr, err = helpers.RunCLI(dir, []string{"get", "context", "--context", "default"}, childEnv)
	if err != nil {
		t.Fatalf("get context --context default: %v\nstderr: %s", err, stderr)
	}
	if got := strings.TrimSpace(string(stdout)); got != "default" {
		t.Errorf("expected --context to win over WINDSOR_CONTEXT_OVERRIDE, got %q", got)
	}

	stdout, stderr, err = helpers.RunCLI(dir, []string{"exec", "--context", "test", "--", "sh", "-c", "echo $WINDSOR_CONTEXT_OVERRIDE"}, env)
	if err != nil {
		t.Fatalf("exec --context test: %v\nstderr: %s", err, stderr)
	}
	if got := strings.TrimSpace(string(stdout)); !strings.HasSuffix(got, "test") {
		t.Errorf("expected exec child to inherit WINDSOR_CONTEXT_OVERRIDE=test, got %q", got)
	}
}
