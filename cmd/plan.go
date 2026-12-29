// The plan command shows the terraform and Flux changes before an apply.
// It provides the plan terraform and plan kustomize subcommands for one component or kustomization.

package cmd

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
	composerblueprint "github.com/windsorcli/cli/pkg/composer/blueprint"
	"github.com/windsorcli/cli/pkg/project"
	"github.com/windsorcli/cli/pkg/provisioner"
	fluxinfra "github.com/windsorcli/cli/pkg/provisioner/flux"
	"github.com/windsorcli/cli/pkg/provisioner/planrecord"
	"github.com/windsorcli/cli/pkg/provisioner/stacklock"
	terraforminfra "github.com/windsorcli/cli/pkg/provisioner/terraform"
	"github.com/windsorcli/cli/pkg/runtime/tools"
	"github.com/windsorcli/cli/pkg/tui"
	tuiplan "github.com/windsorcli/cli/pkg/tui/plan"
)

var planNoColor bool
var planSummary bool
var planJSON bool
var planOutput string

// planCmd shows the terraform and Flux changes for the blueprint, or for one component.
// It requests terraform, the secrets tools and kubelogin, because the plan reads terraform state and the cluster.
// It takes the stack lock only when terraform runs.
// A kustomize-only plan is a read-only flux diff, so it does not block other windsor operations.
var planCmd = &cobra.Command{
	Use:   "plan [component]",
	Short: "Preview terraform and Flux changes.",
	Long: `Preview pending changes across Terraform components and Flux kustomizations without applying them.

With no argument, prints a compact summary across all components. Components that have never been applied show as '(new)' so you can distinguish first-time creates from updates.

With a component name, runs a full streaming plan for every layer (Terraform and/or Kustomize) that contains that component. Use a subcommand to restrict to a single layer.

Each run saves a record of the planned changes and replaces the earlier record. The next 'windsor apply' plans again, and stops when its own plan is different from the record.

The --summary, --json, and --no-color flags are persistent and apply to all subcommands.`,
	Example: `# Compact summary across both layers
windsor plan

# Full streaming plan for one component (both layers)
windsor plan cluster

# JSON-formatted summary, suitable for CI parsing
windsor plan --summary --json

# Just terraform, just one component
windsor plan terraform cluster`,
	Annotations: map[string]string{
		migrationNoticeAnnotation: "true",
		"docs.seealso":            "[`apply`](apply.md), [`show`](show.md), [`explain`](explain.md)",
		"docs.source":             "cmd/plan.go",
	},
	Args:         cobra.MaximumNArgs(1),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		proj, err := prepareProjectForPlan(cmd, tools.Requirements{Terraform: true, Secrets: true, Kubelogin: true})
		if err != nil {
			return err
		}

		blueprint := proj.Composer.BlueprintHandler.Generate()
		if err := proj.Provisioner.WarnDisabledComponentState(cmd.Context(), blueprint); err != nil {
			return werror.Wrap(err, "error checking disabled terraform components")
		}

		if len(args) == 0 {
			if err := requireCloudAuth(cmd, proj); err != nil {
				return err
			}
			return stacklock.With(cmd.Context(), proj.Runtime, "plan", lockTimeout, func() error {
				describeBackendMove(cmd, proj, blueprint)
				var summary *provisioner.PlanSummary
				if err := proj.Provisioner.RecordPlan(cmd.Context(), blueprint, planrecord.Scope{Kind: planrecord.ScopeAll}, func() error {
					return presenter.Track(cmd.Context(), "plan", "Generating plan", func(context.Context) error {
						var planErr error
						summary, planErr = proj.Provisioner.PlanAll(blueprint)
						return planErr
					})
				}); err != nil {
					return werror.Wrap(err, "error running plan")
				}
				if planJSON {
					return tuiplan.SummaryJSON(os.Stdout, summary.Terraform, summary.Kustomize)
				}
				describePlanMode(cmd, proj, blueprint)
				describePendingPrunes(cmd, proj, blueprint)
				tuiplan.Summary(os.Stdout, summary.Terraform, summary.Kustomize, summary.Hints, planNoColor || os.Getenv("NO_COLOR") != "")
				return nil
			})
		}

		componentID := args[0]
		inTerraform := blueprintHasTerraformComponent(blueprint, componentID)
		inKustomize := blueprintHasKustomization(blueprint, componentID) && !(inTerraform && blueprintDisablesKustomization(blueprint, componentID))

		if !inTerraform && !inKustomize {
			return fmt.Errorf("component %q not found in blueprint", componentID)
		}

		if inTerraform {
			if err := requireCloudAuth(cmd, proj); err != nil {
				return err
			}
		}

		scope := planrecord.Scope{Kind: planrecord.ScopeComponent, Name: componentID}
		runPlan := func(fn func() error) error {
			if inTerraform {
				return stacklock.With(cmd.Context(), proj.Runtime, "plan", lockTimeout, func() error {
					describeBackendMove(cmd, proj, blueprint)
					return proj.Provisioner.RecordPlan(cmd.Context(), blueprint, scope, fn)
				})
			}
			return proj.Provisioner.RecordPlan(cmd.Context(), blueprint, scope, fn)
		}

		if planSummary || planJSON {
			return runPlan(func() error {
				var tfResults []terraforminfra.TerraformComponentPlan
				var k8sResults []fluxinfra.KustomizePlan
				if inTerraform {
					result, err := proj.Provisioner.PlanTerraformComponentSummary(blueprint, componentID)
					if err != nil {
						return werror.Wrap(err, "error running plan")
					}
					tfResults = []terraforminfra.TerraformComponentPlan{result}
				}
				if inKustomize {
					result, err := proj.Provisioner.PlanKustomizeComponentSummary(blueprint, componentID)
					if err != nil {
						return werror.Wrap(err, "error running plan")
					}
					k8sResults = []fluxinfra.KustomizePlan{result}
				}
				if planJSON {
					return tuiplan.SummaryJSON(os.Stdout, tfResults, k8sResults)
				}
				tuiplan.Summary(os.Stdout, tfResults, k8sResults, nil, planNoColor || os.Getenv("NO_COLOR") != "")
				return nil
			})
		}

		return runPlan(func() error {
			if inTerraform {
				fmt.Fprintf(os.Stderr, "\n%s\n", tui.SectionHeader("Terraform: "+componentID))
				if err := proj.Provisioner.Plan(blueprint, componentID); err != nil {
					return werror.Wrap(err, "error planning terraform for %s", componentID)
				}
			}
			if inKustomize {
				if err := proj.Provisioner.PlanKustomization(blueprint, componentID); err != nil {
					return err
				}
			}
			return nil
		})
	},
}

// planTerraformCmd plans one terraform component, or all of them.
// It requests only terraform and the secrets tools.
var planTerraformCmd = &cobra.Command{
	Use:     "terraform [component]",
	Aliases: []string{"tf"},
	Short:   "Plan Terraform changes.",
	Long:    `Stream 'terraform init' and 'terraform plan' for a specific component, or all components when no argument is given. Inherits --summary, --json, and --no-color from the parent 'plan' command.`,
	Example: `# Stream the plan for one component
windsor plan terraform cluster

# Compact summary across all components
windsor plan terraform --summary

# Machine-readable JSON of all component plans
windsor plan terraform --json

# Full plan document for a security scanner (one component per run)
windsor plan terraform cluster --output=json-plan | checkov -f -

# One compact plan document per line, one line per component
windsor plan terraform --output=json-plan`,
	Annotations: map[string]string{
		"docs.seealso": "[`plan`](plan.md), [`apply terraform`](apply-terraform.md), [`destroy terraform`](destroy-terraform.md)",
		"docs.source":  "cmd/plan.go",
	},
	Args:         cobra.MaximumNArgs(1),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		proj, err := prepareProjectForPlan(cmd, tools.Requirements{Terraform: true, Secrets: true})
		if err != nil {
			return err
		}

		if err := requireCloudAuth(cmd, proj); err != nil {
			return err
		}

		if planOutput != "" {
			if planOutput != "json-plan" {
				return werror.New(fmt.Sprintf("invalid --output value %q", planOutput), "Set --output to json-plan.", nil)
			}
			if planSummary {
				return werror.New("--output=json-plan cannot be combined with --summary", "Remove --output or remove --summary.", nil)
			}
			if planJSON {
				return werror.New("--output=json-plan cannot be combined with --json", "Remove --output or remove --json.", nil)
			}
		}

		blueprint := proj.Composer.BlueprintHandler.Generate()

		return stacklock.With(cmd.Context(), proj.Runtime, "plan", lockTimeout, func() error {
			if err := proj.Provisioner.WarnDisabledComponentState(cmd.Context(), blueprint); err != nil {
				return werror.Wrap(err, "error checking disabled terraform components")
			}
			describeBackendMove(cmd, proj, blueprint)
			scope := planrecord.Scope{Kind: planrecord.ScopeTerraform, Name: strings.Join(args, "")}
			return proj.Provisioner.RecordPlan(cmd.Context(), blueprint, scope, func() error {
				if planOutput != "" {
					fmt.Fprintln(cmd.ErrOrStderr(), "This output can include sensitive values in plaintext. Handle it as sensitive data.")
					if len(args) == 0 {
						if err := proj.Provisioner.PlanTerraformAllResourceChangesJSON(blueprint); err != nil {
							return werror.Wrap(err, "error running plan")
						}
						return nil
					}
					if err := proj.Provisioner.PlanTerraformResourceChangesJSON(blueprint, args[0]); err != nil {
						return werror.Wrap(err, "error planning terraform for %s", args[0])
					}
					return nil
				}

				if len(args) == 0 {
					if planJSON && !planSummary {
						return proj.Provisioner.PlanTerraformAllJSON(blueprint)
					}
					if planSummary {
						summary, err := proj.Provisioner.PlanTerraformSummary(blueprint)
						if err != nil {
							return werror.Wrap(err, "error running plan")
						}
						if planJSON {
							return tuiplan.SummaryJSON(os.Stdout, summary.Terraform, nil)
						}
						tuiplan.Summary(os.Stdout, summary.Terraform, nil, nil, planNoColor || os.Getenv("NO_COLOR") != "")
						return nil
					}
					return proj.Provisioner.PlanTerraformAll(blueprint)
				}

				componentID := args[0]

				if planJSON && !planSummary {
					if err := proj.Provisioner.PlanTerraformJSON(blueprint, componentID); err != nil {
						return werror.Wrap(err, "error planning terraform for %s", componentID)
					}
					return nil
				}
				if planSummary {
					result, err := proj.Provisioner.PlanTerraformComponentSummary(blueprint, componentID)
					if err != nil {
						return werror.Wrap(err, "error running plan")
					}
					if planJSON {
						return tuiplan.SummaryJSON(os.Stdout, []terraforminfra.TerraformComponentPlan{result}, nil)
					}
					tuiplan.Summary(os.Stdout, []terraforminfra.TerraformComponentPlan{result}, nil, nil, planNoColor || os.Getenv("NO_COLOR") != "")
					return nil
				}

				fmt.Fprintf(os.Stderr, "\n%s\n", tui.SectionHeader("Terraform: "+componentID))
				if err := proj.Provisioner.Plan(blueprint, componentID); err != nil {
					return werror.Wrap(err, "error planning terraform for %s", componentID)
				}
				return nil
			})
		})
	},
}

// planKustomizeCmd runs flux diff for one kustomization, or all of them.
// It requests only the secrets tools and kubelogin, because it does not run terraform or docker.
var planKustomizeCmd = &cobra.Command{
	Use:     "kustomize [component]",
	Aliases: []string{"k8s"},
	Short:   "Plan Flux kustomization changes.",
	Long: `Stream 'flux diff' for a specific kustomization, or all kustomizations when no argument is given. Inherits --summary, --json, and --no-color from the parent 'plan' command.

With --from, plan the blueprint in a directory and write the result to the --outcome file. This mode is experimental.`,
	Example: `# Stream the diff for one kustomization
windsor plan kustomize dns

# Compact summary across all kustomizations
windsor plan kustomize --summary

# Plan the blueprint in a directory (experimental)
windsor plan kustomize --from ./input --outcome ./plan.json`,
	Annotations: map[string]string{
		"docs.seealso": "[`plan`](plan.md), [`apply kustomize`](apply-kustomize.md), [`destroy kustomize`](destroy-kustomize.md), [Plan and apply from a directory](../plan-from-directory.md)",
		"docs.source":  "cmd/plan.go",
	},
	Args:         cobra.MaximumNArgs(1),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := checkFromFlags(cmd, args); err != nil {
			return err
		}
		if runsFromDirectory(cmd) {
			return runFromDirectory(cmd, planFromDirectory)
		}
		proj, err := prepareProjectForPlan(cmd, tools.Requirements{Secrets: true, Kubelogin: true})
		if err != nil {
			return err
		}

		blueprint := proj.Composer.BlueprintHandler.Generate()

		scope := planrecord.Scope{Kind: planrecord.ScopeKustomize, Name: strings.Join(args, "")}
		return proj.Provisioner.RecordPlan(cmd.Context(), blueprint, scope, func() error {
			if len(args) == 0 {
				if planJSON && !planSummary {
					return proj.Provisioner.PlanKustomizeAllJSON(blueprint)
				}
				if planSummary {
					summary, err := proj.Provisioner.PlanKustomizeSummary(blueprint)
					if err != nil {
						return werror.Wrap(err, "error running plan")
					}
					if planJSON {
						return tuiplan.SummaryJSON(os.Stdout, nil, summary.Kustomize)
					}
					tuiplan.Summary(os.Stdout, nil, summary.Kustomize, summary.Hints, planNoColor || os.Getenv("NO_COLOR") != "")
					return nil
				}
				return proj.Provisioner.PlanKustomizeAll(blueprint)
			}

			componentID := args[0]

			if planJSON && !planSummary {
				return proj.Provisioner.PlanKustomizeJSON(blueprint, componentID)
			}
			if planSummary {
				result, err := proj.Provisioner.PlanKustomizeComponentSummary(blueprint, componentID)
				if err != nil {
					return werror.Wrap(err, "error running plan")
				}
				if planJSON {
					return tuiplan.SummaryJSON(os.Stdout, nil, []fluxinfra.KustomizePlan{result})
				}
				tuiplan.Summary(os.Stdout, nil, []fluxinfra.KustomizePlan{result}, nil, planNoColor || os.Getenv("NO_COLOR") != "")
				return nil
			}

			if err := proj.Provisioner.PlanKustomization(blueprint, componentID); err != nil {
				return err
			}
			return nil
		})
	},
}

// init registers plan subcommands and persistent flags on the plan command group.
func init() {
	planCmd.PersistentFlags().BoolVar(&planNoColor, "no-color", false, "Disable color output.")
	planCmd.PersistentFlags().BoolVar(&planSummary, "summary", false, "Show a compact summary table instead of streaming output.")
	planCmd.PersistentFlags().BoolVar(&planJSON, "json", false, "Output as JSON. Streams full plan JSON on subcommands; emits the summary as JSON on root 'plan'.")
	planTerraformCmd.Flags().StringVar(&planOutput, "output", "", "Set to 'json-plan' to print the plan document from 'terraform show -json', instead of the progress log.")
	addFromFlags(planKustomizeCmd, false)
	planCmd.AddCommand(planTerraformCmd)
	planCmd.AddCommand(planKustomizeCmd)
	rootCmd.AddCommand(planCmd)
}

// describePlanMode prints to stderr whether `plan` is previewing in-version content drift or a
// pending version transition, so the operator knows the path forward is apply or upgrade. It is
// best-effort: a legacy or unreadable marker prints nothing and lets the content plan speak for
// itself. The transition's content delta is the plan shown below; this only labels which mode the
// operator is in.
func describePlanMode(cmd *cobra.Command, proj *project.Project, blueprint *blueprintv1alpha1.Blueprint) {
	gate, err := proj.Provisioner.CheckVersionGate(blueprint)
	if err != nil || !gate.MarkerFound {
		return
	}
	switch {
	case gate.InFlight:
		fmt.Fprintln(cmd.ErrOrStderr(), "An upgrade is in progress for this context. Run `windsor upgrade` to resume it; the plan below shows the current content delta.")
	case !gate.VersionMatch:
		fmt.Fprintln(cmd.ErrOrStderr(), "The blueprint targets a different version than what is applied. The plan below shows the content delta; run `windsor upgrade` to transition versions.")
	}
}

// describeBackendMove prints one line to stderr when the terraform state of some components is still
// in another backend than the configured one. The line names each backend that holds such state. The
// plan reads that state, and apply moves it. It is best-effort: an error prints nothing.
func describeBackendMove(cmd *cobra.Command, proj *project.Project, blueprint *blueprintv1alpha1.Blueprint) {
	move, err := proj.Provisioner.PendingBackendMove(blueprint)
	if err != nil || move == nil {
		return
	}
	noun := "components"
	if len(move.Components) == 1 {
		noun = "component"
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "The terraform backend type changed from %s to %s. windsor apply moves the state of %d %s.\n", strings.Join(move.Sources(), " and "), move.To, len(move.Components), noun)
}

// describePendingPrunes prints to stderr the kustomizations a `windsor upgrade` would prune — those
// this context still has live but the blueprint no longer declares — so a pending removal is visible
// before it happens. It is best-effort: a legacy/unreachable cluster or no orphans prints nothing.
func describePendingPrunes(cmd *cobra.Command, proj *project.Project, blueprint *blueprintv1alpha1.Blueprint) {
	prunable, err := proj.Provisioner.PrunableKustomizations(blueprint)
	if err != nil || len(prunable) == 0 {
		return
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "These kustomizations are disabled or no longer declared and would be pruned by `windsor apply --prune` or `windsor upgrade --yes`:\n  %s\n", strings.Join(prunable, "\n  "))
}

// blueprintHasTerraformComponent reports whether the blueprint contains an enabled Terraform component with the given ID.
// Components with Enabled explicitly set to false are excluded, matching the filtering applied by TerraformStack.
func blueprintHasTerraformComponent(blueprint *blueprintv1alpha1.Blueprint, componentID string) bool {
	if blueprint == nil {
		return false
	}
	for i := range blueprint.TerraformComponents {
		c := blueprint.TerraformComponents[i]
		if c.Enabled != nil && !c.Enabled.IsEnabled() {
			continue
		}
		if c.GetID() == componentID {
			return true
		}
	}
	return false
}

// blueprintDisablesKustomization reports whether the blueprint declares a disabled Kustomization with
// the given name. A terraform component with the same name is then the only target of a plan.
func blueprintDisablesKustomization(blueprint *blueprintv1alpha1.Blueprint, componentID string) bool {
	if blueprint == nil {
		return false
	}
	return slices.ContainsFunc(blueprint.AllKustomizations(), func(k blueprintv1alpha1.Kustomization) bool {
		return k.Name == componentID && k.IsDisabled()
	})
}

// blueprintHasKustomization reports whether the blueprint contains a Kustomization with the given
// name. It includes the flux system tiers and the synthesized CRD layers (crds / crds-<source>) that the
// provisioner materializes from crds: at plan time, so each is a valid `windsor plan <name>` target.
func blueprintHasKustomization(blueprint *blueprintv1alpha1.Blueprint, componentID string) bool {
	if blueprint == nil {
		return false
	}
	for _, k := range blueprint.AllKustomizations() {
		if k.Name == componentID {
			return true
		}
	}
	for _, layer := range composerblueprint.CrdLayers(blueprint) {
		if blueprintv1alpha1.CrdKustomizationName(layer.Source) == componentID {
			return true
		}
	}
	return false
}
