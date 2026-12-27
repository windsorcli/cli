// The explain command traces a blueprint value back to its sources.
// It prints each source that sets the value, with its file and line when they are known.

package cmd

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer/blueprint"
	"github.com/windsorcli/cli/pkg/project"
)

// explainJSON selects JSON output for the explain command.
var explainJSON bool

var explainCmd = &cobra.Command{
	Use:   "explain <path>",
	Short: "Trace a blueprint value back to its sources.",
	Long: `Print the value at the given dotted path and the contributions that produced it. Use explain to debug blueprint composition: when a value isn't what you expected, it tells you which facet, source, or expression set it (and which others were overridden).

Path patterns:

    terraform.<component>.inputs.<field>             A terraform input value.
    terraform.<component>.inputs.<field>.components  List of contributions for a list field.
    kustomize.<name>.substitutions.<key>             A Flux substitution.
    kustomize.<name>.components                      List of components in a kustomization.
    configMaps.<name>.<key>                          A blueprint-level ConfigMap entry.
    substitutions.<key>                              A blueprint-level substitution.

For a flux system, <name> is a compiled tier name, such as demo-install or demo-resources-extra.

Status markers in the output:

    (deferred)  value depends on a terraform output not yet available
    (empty)     resolved to an empty string
    (not set)   the referenced facet config was never provided
    (cycle)     the expression chain forms a cycle

A value that the schema marks 'sensitive: true' renders as '<sensitive>', also inside a longer string and in base64.

With --json, the contributions include the overridden ones, and 'reads' holds the references of each effective expression.`,
	Example: `# Where does the cluster endpoint come from?
windsor explain terraform.cluster.inputs.cluster_endpoint

# Trace a Flux substitution
windsor explain kustomize.dns.substitutions.external_domain

# Inspect a list field's contributions
windsor explain terraform.cluster.inputs.common_config_patches.components

# Print the trace as JSON
windsor explain terraform.cluster.inputs.cluster_endpoint --json`,
	Annotations: map[string]string{
		"docs.seealso": "[`show`](show.md), [`plan`](plan.md)\n" +
			"[Facets reference](../facets.md), [Blueprint reference](../blueprint.md)",
		"docs.source": "cmd/explain.go",
	},
	Args: cobra.ExactArgs(1),
	RunE: runExplain,
}

// init registers the explain command with the root command.
func init() {
	explainCmd.Flags().BoolVar(&explainJSON, "json", false, "Output as JSON instead of text.")
	rootCmd.AddCommand(explainCmd)
}

// runExplain composes the blueprint with a trace collector and prints the trace for the path in args.
// With --json, it prints the trace as JSON, and stdout holds nothing else.
// It still prints the trace when the blueprint fails validation, and then it prints the validation error as a warning.
// The trace and the errors hide the sensitive values of the context.
func runExplain(cmd *cobra.Command, args []string) error {
	pathStr := args[0]
	if _, err := blueprint.ParseExplainPath(pathStr); err != nil {
		return err
	}

	var opts []*project.Project
	if overridesVal := cmd.Context().Value(projectOverridesKey); overridesVal != nil {
		opts = []*project.Project{overridesVal.(*project.Project)}
	}
	proj := project.NewProject("", opts...)
	proj.Runtime.Shell.SetVerbosity(verbose)
	if err := proj.Runtime.Shell.CheckTrustedDirectory(); err != nil {
		return werror.New("not in a trusted directory", trustDirectoryHint, err)
	}
	if err := proj.Configure(nil); err != nil {
		return sensitiveRedactor(proj).RedactError(err)
	}
	if bh, ok := proj.Composer.BlueprintHandler.(*blueprint.BaseBlueprintHandler); ok {
		bh.SetTraceCollector(blueprint.NewTraceCollector())
	}
	var validationErr error
	if err := proj.ComposeBlueprint(); err != nil {
		validationErr = sensitiveRedactor(proj).RedactError(err)
	}

	trace, err := proj.Composer.BlueprintHandler.Explain(pathStr)
	if err != nil {
		err = sensitiveRedactor(proj).RedactError(err)
		if validationErr != nil {
			return fmt.Errorf("%w: %v", validationErr, err)
		}
		return err
	}

	deferredPaths := map[string]bool(nil)
	if bh, ok := proj.Composer.BlueprintHandler.(*blueprint.BaseBlueprintHandler); ok {
		deferredPaths = bh.GetDeferredPaths()
	}
	trace.Deferred = deferredPaths[trace.Path] || strings.Contains(trace.Value, "${")
	if explainJSON {
		if err := outputResource(trace, true, "trace"); err != nil {
			return err
		}
	} else {
		printTrace(trace)
	}
	if validationErr != nil {
		fmt.Fprintf(os.Stderr, "\033[33mWarning: %v\033[0m\n", validationErr)
	}
	return nil
}

// printTrace prints the path and value of t, then each source that sets the value.
// For a components list, it prints each effective component with its index.
func printTrace(t *blueprint.ExplainTrace) {
	isList := strings.HasSuffix(t.Path, ".components")
	if isList {
		fmt.Printf("%s\n", t.Path)
		idx := 0
		for _, c := range t.Contributions {
			if !c.Effective {
				continue
			}
			fmt.Printf("  [%d] %s\n", idx, c.Expression)
			idx++
			printContribution(c)
		}
		return
	}
	value := t.Value
	switch {
	case value == "":
		fmt.Printf("%s (empty)\n", t.Path)
	case t.Deferred:
		fmt.Printf("%s (deferred)\n", t.Path)
	case len(value) > 60:
		fmt.Printf("%s\n", t.Path)
	default:
		fmt.Printf("%s = %s\n", t.Path, value)
	}
	for _, c := range t.Contributions {
		if !c.Effective {
			continue
		}
		printContribution(c)
	}
}

// printContribution prints the facet file and line of c, or its source name, then its scope references.
func printContribution(c blueprint.ExplainContribution) {
	indent := "  "
	if c.AbsFacetPath != "" && c.Line > 0 {
		fmt.Printf("%s%s:%d\n", indent, c.AbsFacetPath, c.Line)
	} else if c.FacetPath != "" {
		fmt.Printf("%s%s\n", indent, c.FacetPath)
	} else {
		fmt.Printf("%s%s\n", indent, c.SourceName)
		if len(c.ScopeRefs) == 0 {
			return
		}
	}
	for _, ref := range c.ScopeRefs {
		printScopeRef(ref, "    ")
	}
}

// printScopeRef prints a scope reference with its status and source location, then its nested references.
func printScopeRef(ref blueprint.ExplainScopeRef, indent string) {
	switch ref.Status {
	case "not set":
		fmt.Printf("%s%s (not set)\n", indent, ref.Name)
	case "deferred":
		fmt.Printf("%s%s (deferred)\n", indent, ref.Name)
	case "cycle":
		fmt.Printf("%s%s (cycle)\n", indent, ref.Name)
	default:
		fmt.Printf("%s%s\n", indent, ref.Name)
	}
	if ref.Source != "" && ref.Line > 0 {
		fmt.Printf("%s  %s:%d\n", indent, ref.Source, ref.Line)
	}
	for _, n := range ref.Nested {
		printScopeRef(n, indent+"  ")
	}
}
