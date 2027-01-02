// The show command displays the rendered resources of a context.
// It provides the show artifacts, show blueprint, show kustomization and show values subcommands.

package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"

	kustomizev1 "github.com/fluxcd/kustomize-controller/api/v1"
	"github.com/goccy/go-yaml"
	"github.com/spf13/cobra"
	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/werror"
	blueprintcomposer "github.com/windsorcli/cli/pkg/composer/blueprint"
	"github.com/windsorcli/cli/pkg/composer/inventory"
	"github.com/windsorcli/cli/pkg/constants"
	"github.com/windsorcli/cli/pkg/project"
	"github.com/windsorcli/cli/pkg/provisioner/kubernetes"
	"github.com/windsorcli/cli/pkg/runtime/config"
)

var showBlueprintJSON bool
var showBlueprintRaw bool
var showBlueprintFull bool
var showKustomizationJSON bool
var showValuesJSON bool
var showArtifactsChartsTo string
var showArtifactsOutput string
var showArtifactsAll bool

var showCmd = &cobra.Command{
	Use:   "show",
	Short: "Display rendered resources.",
	Long: `Print rendered Windsor resources to stdout. Reads the project state and runs blueprint composition without applying anything.

Unresolved deferred values render as '<deferred>' by default in 'blueprint' and 'kustomization' output; pass --raw to keep the original expression text instead.`,
	Annotations: map[string]string{
		"docs.seealso": "[`explain`](explain.md), [`plan`](plan.md)\n" +
			"[Blueprint reference](../blueprint.md), [Configuration reference](../configuration.md)",
		"docs.source": "cmd/show.go",
	},
}

var showArtifactsCmd = &cobra.Command{
	Use:   "artifacts",
	Short: "List the charts and images that the context pulls.",
	Long:  `Print each chart and image that an artifact tag names in the files that the composed blueprint uses, and each oci:// blueprint source. The command reads the blueprint paths, the resources and components of each kustomization file, and local Terraform modules. It also reads all of contexts/, _template/ and kustomize/crds/, and it lists a tag in a facet only when the blueprint uses the tagged value. The command also writes a note to stderr for each image digest in those files that no artifact tag lists. The comment # artifact: none stops the note for an image that no cluster pulls. Use --all to read whole sources. The command copies nothing. Use -o flux-mirror or -o list to give the list to a relocation tool. Use -o cyclonedx to print a CycloneDX 1.6 BOM.`,
	Example: `# List the artifacts of the current context as YAML
windsor show artifacts

# Write a Flux Mirror config for the context
windsor show artifacts --charts-to registry.example.com/windsor -o flux-mirror | flux mirror sync -

# List each destination and upstream on one line
windsor show artifacts -o list

# List the artifact tags of whole sources
windsor show artifacts --all

# Print the CycloneDX BOM of whole sources, without the digests that windsor bundle reads
windsor show artifacts --all -o cyclonedx`,
	Annotations: map[string]string{
		"docs.seealso": "[`bundle`](bundle.md), [`plan`](plan.md)\n" +
			"[Blueprint reference](../blueprint.md)",
		"docs.source": "cmd/show.go",
	},
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		switch showArtifactsOutput {
		case "yaml", "flux-mirror", "list", "cyclonedx":
		default:
			return werror.New(fmt.Sprintf("invalid output format %q", showArtifactsOutput), "Set -o to yaml, flux-mirror, list or cyclonedx.", nil)
		}
		proj, err := configureProject(cmd)
		if err != nil {
			return err
		}
		result, err := listArtifacts(proj, inventory.Options{ChartsTo: showArtifactsChartsTo, All: showArtifactsAll})
		if err != nil {
			return err
		}
		notes := slices.Concat(result.Warnings, result.Notes)

		switch showArtifactsOutput {
		case "flux-mirror":
			cfg, mirrorNotes, err := inventory.FluxMirror(result.Inventory, showArtifactsChartsTo)
			if err != nil {
				return err
			}
			notes = append(notes, mirrorNotes...)
			if err := outputResource(cfg, false, "flux mirror config"); err != nil {
				return err
			}
		case "list":
			fmt.Print(inventory.ListLines(result.Inventory))
		case "cyclonedx":
			bom, err := inventory.CycloneDX(result.Tree, "", "")
			if err != nil {
				return err
			}
			fmt.Print(string(bom))
		default:
			if err := outputResource(result.Inventory, false, "artifacts"); err != nil {
				return err
			}
		}

		for _, note := range notes {
			fmt.Fprintln(os.Stderr, note)
		}
		return nil
	},
}

var showBlueprintCmd = &cobra.Command{
	Use:   "blueprint",
	Short: "Display the fully rendered blueprint.",
	Long:  `Print the fully composed blueprint to stdout, including all fields from underlying sources and computed values, except post-run messages (which bootstrap and up print separately, when applicable). Defaults to YAML; use --json for JSON. Unresolved deferred values render as '<deferred>' by default; use --raw to keep the original expression text instead. YAML output replaces a string longer than 20 lines with a placeholder; use --full to print every value. JSON output does not shorten strings. A value that the schema marks 'sensitive: true' renders as '<sensitive>', also inside a longer string and in base64.`,
	Example: `# Print the composed blueprint as YAML
windsor show blueprint

# Print long multi-line strings in full
windsor show blueprint --full

# Same, but keep deferred expressions visible
windsor show blueprint --raw

# JSON output for tooling
windsor show blueprint --json`,
	Annotations: map[string]string{
		"docs.seealso": "[`explain`](explain.md), [`plan`](plan.md)\n" +
			"[Blueprint reference](../blueprint.md)",
		"docs.source": "cmd/show.go",
	},
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		proj, blueprint, deferredPaths, validationErr := getBlueprint(cmd)
		if blueprint == nil {
			if validationErr != nil {
				return validationErr
			}
			return fmt.Errorf("failed to generate blueprint")
		}

		resource := sensitiveRedactor(proj).Redact(blueprintcomposer.RenderForDisplay(blueprint, showBlueprintRaw, deferredPaths))
		if !showBlueprintJSON && !showBlueprintFull {
			resource = blueprintcomposer.CollapseLongStrings(resource)
		}
		if err := outputResource(resource, showBlueprintJSON, "blueprint"); err != nil {
			return err
		}

		if validationErr != nil {
			fmt.Fprintf(os.Stderr, "\033[33mWarning: %v\033[0m\n", validationErr)
		}

		return nil
	},
}

var showKustomizationCmd = &cobra.Command{
	Use:     "kustomization [component-name]",
	Aliases: []string{"kustomizations"},
	Short:   "Display the Flux Kustomization resource for a component.",
	Long:    `Print the Flux Kustomization resource for the named component, including blueprint-level ConfigMaps in postBuild.substituteFrom. Except for hidden sensitive values, the output matches what 'windsor apply' would write to the cluster. Omit the name to list every compiled component. Defaults to YAML; use --json for JSON. A value that the schema marks 'sensitive: true' renders as '<sensitive>', also inside a longer string and in base64.`,
	Example: `# List every compiled component
windsor show kustomization

# Inspect the Flux Kustomization for one component
windsor show kustomization dns

# JSON for tooling
windsor show kustomization dns --json`,
	Annotations: map[string]string{
		"docs.seealso": "[`apply`](apply.md), [`plan`](plan.md)\n" +
			"[Blueprint reference](../blueprint.md)",
		"docs.source": "cmd/show.go",
	},
	Args:         cobra.MaximumNArgs(1),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		proj, blueprint, deferredPaths, validationErr := getBlueprint(cmd)
		if blueprint == nil {
			if validationErr != nil {
				return validationErr
			}
			return fmt.Errorf("failed to generate blueprint")
		}

		if len(args) == 0 {
			if err := listKustomizations(blueprint, showKustomizationJSON); err != nil {
				return err
			}
			if validationErr != nil {
				fmt.Fprintf(os.Stderr, "\033[33mWarning: %v\033[0m\n", validationErr)
			}
			return nil
		}

		componentName := args[0]
		kustomization, found := findKustomization(blueprint, componentName)
		if !found {
			return kustomizationNotFoundError(blueprint, componentName)
		}

		namespace := proj.Runtime.ConfigHandler.GetString("gitops.namespace", constants.DefaultGitopsNamespace)
		mode := constants.ParseGitopsMode(proj.Runtime.ConfigHandler.GetString("gitops.mode", ""))
		fluxKustomization := buildFluxKustomization(blueprint, &kustomization, proj.Runtime.BaseRel(), namespace, mode)
		resource := sensitiveRedactor(proj).Redact(blueprintcomposer.RenderForDisplay(fluxKustomization, true, deferredPaths))

		if err := outputResource(resource, showKustomizationJSON, "kustomization"); err != nil {
			return err
		}

		if validationErr != nil {
			fmt.Fprintf(os.Stderr, "\033[33mWarning: %v\033[0m\n", validationErr)
		}

		return nil
	},
}

var showValuesCmd = &cobra.Command{
	Use:   "values",
	Short: "Display the effective context values.",
	Long: `Print the effective context values, merging schema defaults with values.yaml overrides. YAML output includes schema descriptions as comments. Use --json for plain JSON.

A property marked 'sensitive: true' in its schema renders as '<sensitive>' instead of its actual value. See [Marking values sensitive](../contexts.md) in the Contexts reference.`,
	Example: `# Effective values for the current context, with schema descriptions
windsor show values

# Plain JSON for tooling
windsor show values --json`,
	Annotations: map[string]string{
		"docs.seealso": "[`explain`](explain.md)\n" +
			"[Configuration reference](../configuration.md)",
		"docs.source": "cmd/show.go",
	},
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		values, schema, err := getValues(cmd)
		if err != nil {
			return err
		}

		if showValuesJSON {
			return outputResource(values, true, "values")
		}

		fmt.Print(config.RenderValuesWithDescriptions(values, schema))
		return nil
	},
}

// listArtifacts composes the blueprint of proj and returns its artifact inventory. It adds the facet trace to
// opts, except for whole sources, because the trace must collect during composition.
func listArtifacts(proj *project.Project, opts inventory.Options) (*inventory.Result, error) {
	if bh, ok := proj.Composer.BlueprintHandler.(*blueprintcomposer.BaseBlueprintHandler); ok && !opts.All {
		collector := blueprintcomposer.NewTraceCollector()
		bh.SetTraceCollector(collector)
		opts.Trace = collector
	}
	if err := proj.ComposeBlueprint(); err != nil {
		return nil, sensitiveRedactor(proj).RedactError(err)
	}
	blueprint := proj.Composer.BlueprintHandler.Generate()
	if blueprint == nil {
		return nil, fmt.Errorf("failed to generate blueprint")
	}
	display, _ := blueprintcomposer.RenderForDisplay(blueprint, false, proj.Composer.BlueprintHandler.GetDeferredPaths()).(*blueprintv1alpha1.Blueprint)
	return inventory.NewLister(proj.Runtime, proj.Composer.ArtifactBuilder).List(display, opts)
}

// init registers the show command, its subcommands and its flags with the root command.
func init() {
	showBlueprintCmd.Flags().BoolVar(&showBlueprintJSON, "json", false, "Output as JSON instead of YAML.")
	showBlueprintCmd.Flags().BoolVar(&showBlueprintRaw, "raw", false, "Keep deferred expressions as text instead of <deferred>.")
	showBlueprintCmd.Flags().BoolVar(&showBlueprintFull, "full", false, "Print strings longer than 20 lines in full instead of a placeholder.")
	showKustomizationCmd.Flags().BoolVar(&showKustomizationJSON, "json", false, "Output as JSON instead of YAML.")
	showValuesCmd.Flags().BoolVar(&showValuesJSON, "json", false, "Output as JSON instead of YAML.")
	showArtifactsCmd.Flags().StringVar(&showArtifactsChartsTo, "charts-to", "", "Chart registry for chart destinations, e.g. registry.example.com/windsor.")
	showArtifactsCmd.Flags().StringVarP(&showArtifactsOutput, "output", "o", "yaml", "Output format: yaml, flux-mirror, list or cyclonedx.")
	showArtifactsCmd.Flags().BoolVar(&showArtifactsAll, "all", false, "Read the artifact tags of whole sources, also of the files that the blueprint does not use.")
	showCmd.AddCommand(showArtifactsCmd)
	showCmd.AddCommand(showBlueprintCmd)
	showCmd.AddCommand(showKustomizationCmd)
	showCmd.AddCommand(showSchemaCmd)
	showCmd.AddCommand(showValuesCmd)
	rootCmd.AddCommand(showCmd)
}

// =============================================================================
// Helper Functions
// =============================================================================

// getBlueprint configures the project and composes the blueprint without running full initialization.
// It loads blueprint sources and composes them; it does not write blueprint files, process terraform
// modules, or generate tfvars. Returns the configured project, composed blueprint, deferred composed
// paths, and any composition errors. Composition errors are non-fatal and allow the blueprint to be
// returned for inspection when possible, and their text hides the sensitive values of the context.
func getBlueprint(cmd *cobra.Command) (*project.Project, *blueprintv1alpha1.Blueprint, map[string]bool, error) {
	proj, err := configureProject(cmd)
	if err != nil {
		return nil, nil, nil, err
	}

	var validationErr error
	if err := proj.ComposeBlueprint(); err != nil {
		validationErr = sensitiveRedactor(proj).RedactError(err)
	}

	blueprint := proj.Composer.BlueprintHandler.Generate()
	if blueprint == nil {
		if validationErr != nil {
			return proj, nil, nil, validationErr
		}
		return proj, nil, nil, fmt.Errorf("failed to generate blueprint")
	}
	deferredPaths := proj.Composer.BlueprintHandler.GetDeferredPaths()
	return proj, blueprint, deferredPaths, validationErr
}

// sensitiveRedactor returns a redactor for the sensitive values of the context and of the composed
// config scope. Call it after composition, because a facet can set a sensitive value.
func sensitiveRedactor(proj *project.Project) *config.SensitiveRedactor {
	return config.NewContextRedactor(proj.Runtime.ConfigHandler, proj.Runtime.Evaluator, proj.Composer.BlueprintHandler.GetConfigScope())
}

// outputResource serializes the provided resource to YAML or JSON and writes it to stdout.
// If useJSON is true, the resource is marshaled as JSON with indentation; otherwise, it's marshaled as YAML.
// The resourceType parameter is used in error messages to identify the type of resource being output.
func outputResource(resource any, useJSON bool, resourceType string) error {
	var output []byte
	var err error

	if useJSON {
		output, err = json.MarshalIndent(resource, "", "  ")
		if err != nil {
			return werror.Wrap(err, "failed to marshal %s to JSON", resourceType)
		}
	} else {
		output, err = yaml.MarshalWithOptions(resource, yaml.UseLiteralStyleIfMultiline(true))
		if err != nil {
			return werror.Wrap(err, "failed to marshal %s to YAML", resourceType)
		}
	}

	fmt.Print(string(output))
	return nil
}

// findKustomization searches the blueprint's full compiled Kustomization set (plain kustomize:
// entries plus every flux: system's install/resources tiers) for the given name. Returns a copy,
// not a reference into the blueprint, since AllKustomizations() compiles tiers fresh on each call.
func findKustomization(blueprint *blueprintv1alpha1.Blueprint, name string) (blueprintv1alpha1.Kustomization, bool) {
	for _, k := range blueprint.AllKustomizations() {
		if k.Name == name {
			return k, true
		}
	}
	return blueprintv1alpha1.Kustomization{}, false
}

// kustomizationNotFoundError returns the error for a kustomization name that the blueprint does not have.
// If the name is a flux system, the hint lists the tiers of that system. A system name is not a valid argument.
func kustomizationNotFoundError(blueprint *blueprintv1alpha1.Blueprint, name string) error {
	for _, sys := range blueprint.FluxSystems {
		if sys.Name != name {
			continue
		}
		tiers := sys.TierNames()
		if len(tiers) == 0 {
			return fmt.Errorf("%q is a flux system with no compiled install or resources tiers", name)
		}
		return werror.New(fmt.Sprintf("%q is a flux system, not a kustomization", name), fmt.Sprintf("Use one of its tiers: %s.", strings.Join(tiers, ", ")), nil)
	}
	return fmt.Errorf("kustomization %q not found in blueprint", name)
}

// listKustomizations prints the name of every compiled Kustomization in the blueprint (plain
// kustomize: entries plus every flux: system's install/resources tiers), one per line as plain
// text, or as a JSON array when useJSON is true.
func listKustomizations(blueprint *blueprintv1alpha1.Blueprint, useJSON bool) error {
	all := blueprint.AllKustomizations()
	names := make([]string, len(all))
	for i, k := range all {
		names[i] = k.Name
	}

	if useJSON {
		return outputResource(names, true, "kustomization names")
	}

	for _, name := range names {
		fmt.Println(name)
	}
	return nil
}

// getValues configures the project and returns the effective context values and loaded schema without
// running full initialization. It merges schema defaults with values.yaml overrides, providing the
// complete set of configuration values available for use in blueprint processing. Values at
// schema-declared sensitive paths are redacted so `windsor show values` never prints secret material.
// No files are written or terraform modules processed. Returns values, schema (may be nil), and any error.
func getValues(cmd *cobra.Command) (map[string]any, map[string]any, error) {
	proj, err := configureProject(cmd)
	if err != nil {
		return nil, nil, err
	}

	values, err := proj.Runtime.ConfigHandler.GetContextValues()
	if err != nil {
		return nil, nil, werror.Wrap(err, "failed to get context values")
	}
	config.RedactSensitiveValues(values, proj.Runtime.ConfigHandler.GetSensitivePaths())

	schema := proj.Runtime.ConfigHandler.GetSchema()
	return values, schema, nil
}

// buildFluxKustomization converts a blueprint Kustomization to a Flux Kustomization resource,
// including blueprint-level ConfigMaps (e.g. values-common) in postBuild.substituteFrom to
// match what the kubernetes manager applies to the cluster. The mode parameter ensures
// `windsor show` renders the same default Interval that ApplyBlueprint would write, so the
// displayed manifest does not drift from the applied manifest across gitops modes.
func buildFluxKustomization(blueprint *blueprintv1alpha1.Blueprint, kustomization *blueprintv1alpha1.Kustomization, basePrefix, namespace string, mode constants.GitopsMode) kustomizev1.Kustomization {
	defaultSourceName := blueprint.Metadata.Name
	return kubernetes.FluxKustomization(kustomization, basePrefix, namespace, defaultSourceName, blueprint.Sources, mode, blueprint.ConfigMaps)
}
