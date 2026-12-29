// The directory mode of plan kustomize and apply kustomize
// With --from, both commands read their input from a directory and write an outcome file.
// They read no project, no context folder and no plan record, and they take no stack lock.

package cmd

import (
	"context"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"
	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/provisioner/directory"
)

// =============================================================================
// Constants
// =============================================================================

const (
	fromFlag    = "from"
	outcomeFlag = "outcome"
	planFlag    = "plan"
)

// =============================================================================
// Package Properties
// =============================================================================

// kustomizeFrom holds the values of the directory flags. Only one command runs in a process.
var kustomizeFrom directory.Options

// planFromDirectory and applyFromDirectory are the two runs. Tests replace them.
var (
	planFromDirectory  = directory.Plan
	applyFromDirectory = directory.Apply
)

// =============================================================================
// Helpers
// =============================================================================

// addFromFlags registers the flags of the directory mode on cmd. Only an apply has --plan.
func addFromFlags(cmd *cobra.Command, applies bool) {
	cmd.Flags().StringVar(&kustomizeFrom.Dir, fromFlag, "", "Experimental. Read the input from this directory and not from a project. Requires --outcome.")
	cmd.Flags().StringVar(&kustomizeFrom.OutcomeFile, outcomeFlag, "", "Experimental. Write the result of a --from run to this file.")
	if applies {
		cmd.Flags().StringVar(&kustomizeFrom.PlanFile, planFlag, "", "Experimental. Apply only the changes in this outcome file of 'windsor plan kustomize --from'.")
	}
}

// runsFromDirectory reports whether the caller set --from on cmd.
func runsFromDirectory(cmd *cobra.Command) bool {
	return cmd.Flags().Changed(fromFlag)
}

// checkFromFlags returns an error when the flags and args of cmd do not agree with the directory mode.
func checkFromFlags(cmd *cobra.Command, args []string) error {
	applies := cmd.Flags().Lookup(planFlag) != nil
	if !runsFromDirectory(cmd) {
		for _, name := range []string{outcomeFlag, planFlag} {
			if cmd.Flags().Changed(name) {
				return werror.New("--"+name+" needs --from.", "Add --from with the input directory, or remove --"+name+".", nil)
			}
		}
		return nil
	}
	switch {
	case kustomizeFrom.Dir == "":
		return werror.New("--from needs a directory.", "Set --from to the input directory.", nil)
	case kustomizeFrom.OutcomeFile == "":
		return werror.New("--from needs --outcome.", "Add --outcome with the path of the result file.", nil)
	case applies && kustomizeFrom.PlanFile == "":
		return werror.New("--from needs --plan.", "Add --plan with the outcome file of 'windsor plan kustomize --from'.", nil)
	case len(args) > 0:
		return werror.New("--from does not accept a kustomization name.", "Remove the name. The command uses each kustomization in the input.", nil)
	}
	for _, name := range []string{"json", "summary"} {
		if cmd.Flags().Changed(name) {
			return werror.New("--from does not accept --"+name+".", "Remove --"+name+". The command writes its result to the --outcome file.", nil)
		}
	}
	return nil
}

// runFromDirectory does one directory run. SIGINT and SIGTERM stop the run, which then still writes its
// outcome file. The run prints its own error, so Execute does not print it again.
func runFromDirectory(cmd *cobra.Command, run func(context.Context, directory.Options) error) error {
	release := presenter.GuardInterrupts()
	defer release()
	ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	options := kustomizeFrom
	options.Out = cmd.ErrOrStderr()
	cmd.SilenceErrors = true
	return run(ctx, options)
}
