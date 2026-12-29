// The kustomize_from_test file tests the --from flags of plan kustomize and apply kustomize.
// Fakes replace the two runs, so the tests need no cluster and no registry.

package cmd_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	cliCmd "github.com/windsorcli/cli/cmd"
	"github.com/windsorcli/cli/pkg/provisioner/directory"
)

// =============================================================================
// Test Setup
// =============================================================================

// fromRun is the record of the directory runs that the commands started.
type fromRun struct {
	command string
	options directory.Options
	context string
	stopped bool
	err     error
}

// setupFrom runs windsor with args in a project that needs a migration, with a fake for each directory run.
func setupFrom(t *testing.T, args ...string) (run *fromRun, stdout, stderr *bytes.Buffer) {
	t.Helper()
	run = &fromRun{}
	fake := func(command string) func(context.Context, directory.Options) error {
		return func(ctx context.Context, options directory.Options) error {
			run.command = command
			run.options = options
			run.context = os.Getenv("WINDSOR_CONTEXT_OVERRIDE")
			run.stopped = ctx.Err() != nil
			_, _ = fmt.Fprintln(options.Out, "progress")
			return run.err
		}
	}
	plan, apply := *cliCmd.PlanFromDirectory, *cliCmd.ApplyFromDirectory
	*cliCmd.PlanFromDirectory, *cliCmd.ApplyFromDirectory = fake("plan"), fake("apply")
	t.Cleanup(func() {
		*cliCmd.PlanFromDirectory, *cliCmd.ApplyFromDirectory = plan, apply
		*cliCmd.KustomizeFrom = directory.Options{}
		for _, cmd := range []*cobra.Command{cliCmd.PlanKustomizeCmd, cliCmd.ApplyKustomizeCmd} {
			cmd.SilenceErrors = false
			cmd.Flags().VisitAll(func(flag *pflag.Flag) {
				if flag.Changed {
					_ = flag.Value.Set(flag.DefValue)
					flag.Changed = false
				}
			})
		}
	})
	stdout, stderr, _ = setupMigrateProject(t, map[string]string{"windsor.yaml": migrateV1Root}, args...)
	return run, stdout, stderr
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestKustomizeFrom(t *testing.T) {
	t.Run("PlansFromTheDirectory", func(t *testing.T) {
		// Given a plan of a directory
		run, stdout, stderr := setupFrom(t, "plan", "kustomize", "--from", "in", "--outcome", "out.json")

		// When windsor runs
		err := cliCmd.Execute()

		// Then it plans with the options of the flags, and writes only to stderr
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if run.command != "plan" || run.options.Dir != "in" || run.options.OutcomeFile != "out.json" || run.stopped {
			t.Errorf("expected a plan of in, got %+v", run)
		}
		if stdout.String() != "" || stderr.String() != "progress\n" {
			t.Errorf("expected only the progress on stderr, got %q and %q", stdout, stderr)
		}
	})

	t.Run("AppliesFromTheDirectory", func(t *testing.T) {
		// Given an apply of a directory
		run, _, stderr := setupFrom(t,
			"apply", "kustomize", "--from", "in", "--plan", "plan.json", "--outcome", "out.json")

		// When windsor runs
		err := cliCmd.Execute()

		// Then it applies with the options of the flags, and does not ask for a migration
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if run.command != "apply" || run.options.Dir != "in" || run.options.PlanFile != "plan.json" ||
			run.options.OutcomeFile != "out.json" {
			t.Errorf("expected an apply of in, got %+v", run)
		}
		if strings.Contains(stderr.String(), "windsor migrate") {
			t.Errorf("expected no migration notice, got %q", stderr)
		}
	})

	t.Run("ReturnsTheErrorOfTheRunAndDoesNotPrintIt", func(t *testing.T) {
		// Given a run that fails
		run, _, stderr := setupFrom(t, "plan", "kustomize", "--from", "in", "--outcome", "out.json")
		run.err = errors.New("the run printed this")

		// When windsor runs
		err := cliCmd.Execute()

		// Then the error comes back, and only the run prints
		if !errors.Is(err, run.err) || stderr.String() != "progress\n" {
			t.Errorf("expected the error of the run and no other text, got %v and %q", err, stderr)
		}
	})

	t.Run("IgnoresTheContextOverride", func(t *testing.T) {
		// Given a run with --context
		t.Setenv("WINDSOR_CONTEXT_OVERRIDE", "")
		run, _, _ := setupFrom(t, "plan", "kustomize", "--context", "other", "--from", "in", "--outcome", "out.json")
		t.Cleanup(func() { _ = cliCmd.PlanKustomizeCmd.Root().PersistentFlags().Set("context", "") })

		// When windsor runs
		err := cliCmd.Execute()

		// Then the run does not see the context
		if err != nil || run.context != "" {
			t.Errorf("expected no context, got %q and %v", run.context, err)
		}
	})
}

func TestKustomizeFrom_Flags(t *testing.T) {
	cases := map[string]struct{ args, text string }{
		"FromWithoutADirectory": {"plan kustomize --from= --outcome o", "--from needs a directory."},
		"FromWithoutOutcome":    {"plan kustomize --from in", "--from needs --outcome."},
		"OutcomeWithoutFrom":    {"plan kustomize --outcome o", "--outcome needs --from."},
		"ApplyWithoutPlan":      {"apply kustomize --from in --outcome o", "--from needs --plan."},
		"PlanWithoutFrom":       {"apply kustomize --plan p", "--plan needs --from."},
		"PlanWithAName":         {"plan kustomize apps --from in --outcome o", "--from does not accept a kustomization name."},
		"PlanWithJSON":          {"plan kustomize --json --from in --outcome o", "--from does not accept --json."},
		"PlanWithSummary":       {"plan kustomize --summary --from in --outcome o", "--from does not accept --summary."},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			// Given flags that do not agree
			run, _, _ := setupFrom(t, strings.Fields(c.args)...)

			// When windsor runs
			err := cliCmd.Execute()

			// Then it names the flag and starts no run
			if err == nil || !strings.Contains(err.Error(), c.text) || run.command != "" {
				t.Errorf("expected %q and no run, got %v and %+v", c.text, err, run)
			}
		})
	}
}
