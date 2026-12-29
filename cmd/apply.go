// The apply command applies terraform and installs the blueprint.
// It provides the apply terraform and apply kustomize subcommands for one component or kustomization.

package cmd

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/project"
	"github.com/windsorcli/cli/pkg/provisioner/planrecord"
	"github.com/windsorcli/cli/pkg/provisioner/stacklock"
	"github.com/windsorcli/cli/pkg/runtime/tools"
	tuiplan "github.com/windsorcli/cli/pkg/tui/plan"
)

var applyPruneFlag bool // Remove kustomizations the blueprint disables or no longer declares

// applyCmd applies all terraform components and installs all Flux kustomizations of the blueprint.
// It requests all tool requirements, and the config gates in CheckRequirements decide which tools to check.
// It reconciles at each blueprint version. When an upgrade did not finish, or a gate check fails, it warns and continues.
// It ignores the halted result of Up, because apply does not register the apply hook.
// After the Up step, it generates the blueprint again with the terraform outputs.
// With --prune, it deletes the kustomizations that the blueprint disables or no longer declares, after the declared set is Ready.
// Without --prune, it only reports them.
var applyCmd = &cobra.Command{
	Use:   "apply",
	Short: "Apply terraform and install the blueprint.",
	Long: `Run Terraform components, then install the Flux blueprint. Use the 'terraform' or 'kustomize' subcommand to scope to a single layer.

For workstation contexts, prefer 'windsor up' — it does the same work plus VM management.

Waits until every kustomization is Ready. Apply fails when a kustomization fails: a BuildFailed or ArtifactFailed condition, or a failed HelmRelease. Apply also fails when a kustomization is still in progress at the end of the wait. If the blueprint declares post-run notes and --prune is not set, apply gives a warning for a kustomization in progress, and does not fail.

When 'windsor plan' saved a record of its changes, apply plans again first. When the two plans are different, apply stops before it changes anything, on a terminal and in CI. When apply stops, run 'windsor plan' again, read the new changes, then run apply. Each apply uses the record one time, and on a terminal a record is valid for one hour. When there is no valid record, apply does not compare plans and does not ask for confirmation.

Pass --prune to also remove kustomizations the blueprint disables or no longer declares, once the new set is Ready.`,
	Example: `# Apply everything
windsor apply

# Apply and remove kustomizations that are disabled or no longer declared
windsor apply --prune

# Apply only the cluster terraform component
windsor apply terraform cluster

# Apply just the dns kustomization
windsor apply kustomize dns`,
	Annotations: map[string]string{
		migrationNoticeAnnotation: "true",
		"docs.seealso":            "[`plan`](plan.md), [`destroy`](destroy.md), [`up`](up.md), [`bootstrap`](bootstrap.md)",
		"docs.source":             "cmd/apply.go",
	},
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		proj, err := prepareProjectPinned(cmd, tools.AllRequirements())
		if err != nil {
			return err
		}

		if err := requireCloudAuth(cmd, proj); err != nil {
			return err
		}

		blueprint := proj.Composer.BlueprintHandler.Generate()
		if blueprint == nil {
			return fmt.Errorf("blueprint is not available")
		}

		if gate, gateErr := proj.Provisioner.CheckVersionGate(blueprint); gateErr != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "Warning: pre-apply version check: %v\n", gateErr)
		} else if gate.InFlight {
			fmt.Fprintln(cmd.ErrOrStderr(), "Warning: an upgrade is in progress or was interrupted for this context. apply will reconcile to the declared blueprint; run `windsor upgrade` to complete the version transition.")
		}

		return stacklock.With(cmd.Context(), proj.Runtime, "apply", lockTimeout, func() error {
			if err := usePlanRecord(cmd, proj, blueprint, planrecord.Scope{Kind: planrecord.ScopeAll}); err != nil {
				return err
			}
			if _, err := proj.Provisioner.Up(cmd.Context(), blueprint); err != nil {
				return werror.Wrap(err, "error applying terraform")
			}

			var resolveErr error
			blueprint, resolveErr = proj.Composer.BlueprintHandler.GenerateResolved()
			if resolveErr != nil {
				return werror.Wrap(resolveErr, "error resolving blueprint substitutions")
			}
			if blueprint == nil {
				return fmt.Errorf("resolved blueprint is not available")
			}

			if err := proj.Provisioner.Install(cmd.Context(), blueprint, applyPruneFlag); err != nil {
				if applyPruneFlag || warnNotReady(cmd.ErrOrStderr(), err, blueprint.Messages) != nil {
					return werror.Wrap(err, "error applying kustomize")
				}
				printPostRunMessages(cmd.ErrOrStderr(), blueprint.Messages)
			}

			prunable, err := proj.Provisioner.PrunableKustomizations(blueprint)
			if err != nil {
				return werror.Wrap(err, "error listing kustomizations to prune")
			}
			if len(prunable) > 0 && !applyPruneFlag {
				fmt.Fprintf(cmd.OutOrStdout(), "The following kustomizations are disabled or no longer declared; re-run with --prune to remove them:\n  %s\n", strings.Join(prunable, "\n  "))
			}
			if len(prunable) == 0 || !applyPruneFlag {
				return nil
			}
			return pruneOrphaned(cmd, proj, blueprint, prunable)
		})
	},
}

// applyTerraformCmd applies one terraform component.
// It requests terraform and the secrets tools, because terraform can resolve 1Password and SOPS values.
var applyTerraformCmd = &cobra.Command{
	Use:     "terraform <component>",
	Aliases: []string{"tf"},
	Short:   "Apply Terraform changes for a single component.",
	Long:    `Run terraform apply for a single component. The <component> argument is required and must match a terraform component declared in the blueprint.`,
	Example: `# Apply the cluster component
windsor apply terraform cluster

# Same, using the 'tf' alias
windsor apply tf cluster`,
	Annotations: map[string]string{
		"docs.seealso": "[`apply`](apply.md), [`plan terraform`](plan-terraform.md), [`destroy terraform`](destroy-terraform.md)",
		"docs.source":  "cmd/apply.go",
	},
	Args:         cobra.ExactArgs(1),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		componentID := args[0]
		scope := planrecord.Scope{Kind: planrecord.ScopeTerraform, Name: componentID}

		proj, err := prepareProjectForRecord(cmd, tools.Requirements{Terraform: true, Secrets: true}, scope)
		if err != nil {
			return err
		}

		if err := requireCloudAuth(cmd, proj); err != nil {
			return err
		}

		blueprint := proj.Composer.BlueprintHandler.Generate()
		return stacklock.With(cmd.Context(), proj.Runtime, "apply", lockTimeout, func() error {
			if err := usePlanRecord(cmd, proj, blueprint, scope); err != nil {
				return err
			}
			if err := proj.Provisioner.Apply(cmd.Context(), blueprint, componentID); err != nil {
				return werror.Wrap(err, "error applying terraform for %s", componentID)
			}
			return nil
		})
	},
}

// applyKustomizeCmd applies one Flux kustomization, or all of them.
// It requests only the secrets tools and kubelogin, because it does not run terraform or the container runtime.
var applyKustomizeCmd = &cobra.Command{
	Use:     "kustomize [name]",
	Aliases: []string{"k8s"},
	Short:   "Apply Flux kustomization(s) to the cluster.",
	Long: `Apply a single Flux kustomization to the cluster by name, or all kustomizations when no argument is given.

Waits until the applied kustomizations are Ready, and fails when one does not become Ready.

With --from, apply the blueprint in a directory when the plan in the --plan file still agrees with the cluster. This mode is experimental.`,
	Example: `# Apply all kustomizations
windsor apply kustomize

# Apply just the dns kustomization
windsor apply kustomize dns

# Same, using the 'k8s' alias
windsor apply k8s dns

# Apply the blueprint in a directory (experimental)
windsor apply kustomize --from ./input --plan ./plan.json --outcome ./outcome.json`,
	Annotations: map[string]string{
		"docs.seealso": "[`apply`](apply.md), [`plan kustomize`](plan-kustomize.md), [`destroy kustomize`](destroy-kustomize.md), [Plan and apply from a directory](../plan-from-directory.md)",
		"docs.source":  "cmd/apply.go",
	},
	Args:         cobra.MaximumNArgs(1),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := checkFromFlags(cmd, args); err != nil {
			return err
		}
		if runsFromDirectory(cmd) {
			return runFromDirectory(cmd, applyFromDirectory)
		}
		proj, err := configureProject(cmd)
		if err != nil {
			return err
		}
		proj.KeepSourcePins()
		proj.SetToolRequirements(tools.Requirements{Secrets: true, Kubelogin: true})
		if err := proj.Initialize(false); err != nil {
			return err
		}

		blueprint := proj.Composer.BlueprintHandler.Generate()
		if blueprint == nil {
			return fmt.Errorf("blueprint is not available")
		}

		scope := make(map[string]bool)
		if len(args) == 0 {
			for _, k := range blueprint.AllKustomizations() {
				if !k.IsInstallable() {
					continue
				}
				scope[k.Name] = true
			}
		} else {
			scope[args[0]] = true
		}
		if proj.Composer.BlueprintHandler.DeferredSubstitutionsInScope(scope) {
			return werror.New("unresolved terraform_output() substitutions in scope", "Run windsor apply or windsor upgrade first. If you do not, this command writes raw expression text over resolved ConfigMap values.", nil)
		}

		return stacklock.With(cmd.Context(), proj.Runtime, "apply", lockTimeout, func() error {
			recordScope := planrecord.Scope{Kind: planrecord.ScopeKustomize, Name: strings.Join(args, "")}
			if err := usePlanRecord(cmd, proj, blueprint, recordScope); err != nil {
				return err
			}
			if len(args) == 0 {
				if err := proj.Provisioner.ApplyKustomizeAll(cmd.Context(), blueprint); err != nil {
					return werror.Wrap(err, "error applying kustomize")
				}
			} else {
				componentID := args[0]
				if err := proj.Provisioner.ApplyKustomize(cmd.Context(), blueprint, componentID); err != nil {
					return werror.Wrap(err, "error applying kustomize for %s", componentID)
				}
			}

			return nil
		})
	},
}

// usePlanRecord compares the current state with the saved plan record, and stops the run when they differ.
// On a match it prints the age of the record, the components that it did not compare, and the plan summary.
// It deletes a record that it used before work starts, and keeps a record that does not count for the scope.
func usePlanRecord(cmd *cobra.Command, proj *project.Project, blueprint *blueprintv1alpha1.Blueprint, scope planrecord.Scope) error {
	check, err := proj.Provisioner.CheckPlanRecord(cmd.Context(), blueprint, scope, presenter.CanPrompt())
	if err != nil || check == nil {
		return err
	}
	if err := check.Err(); err != nil {
		return err
	}
	presenter.Message(cmd.Context(), fmt.Sprintf("The current state matches the plan that Windsor saved %s ago.", check.Age.Round(time.Second)))
	if len(check.Unknown) > 0 {
		presenter.Warn(cmd.Context(), "Windsor did not compare the changes of these components, because they need outputs that do not exist: "+strings.Join(check.Unknown, ", ")+".")
	}
	tuiplan.Summary(cmd.OutOrStdout(), check.Summary.Terraform, check.Summary.Kustomize, check.Summary.Hints, os.Getenv("NO_COLOR") != "")
	return proj.Provisioner.ClearPlanRecord()
}

// init registers the apply command, its subcommands and its flags with the root command.
func init() {
	addDeprecatedWaitFlag(applyCmd)
	applyCmd.Flags().BoolVar(&applyPruneFlag, "prune", false, "Remove kustomizations the blueprint disables or no longer declares.")
	addDeprecatedWaitFlag(applyKustomizeCmd)
	addFromFlags(applyKustomizeCmd, true)
	applyCmd.AddCommand(applyTerraformCmd)
	applyCmd.AddCommand(applyKustomizeCmd)
	rootCmd.AddCommand(applyCmd)
}
