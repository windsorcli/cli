// The show schema command prints the configuration keys that the schema of the blueprint accepts.

package cmd

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime/config"
)

var showSchemaJSON bool

var showSchemaCmd = &cobra.Command{
	Use:   "schema [path]",
	Short: "Display the keys that the schema accepts.",
	Long: `Print the configuration keys that the schema of the loaded blueprint accepts. With no path, print one level. With a dotted path, print that key and all of its descendants. In a map with free keys, any name is a valid path segment. The entries of a list need no segment of their own. Defaults to YAML; use --json for JSON.

The output does not show the default of a key marked 'sensitive: true'.`,
	Example: `# List the top level keys
windsor show schema

# Show the keys under one path
windsor show schema cluster.workers

# JSON for tooling
windsor show schema cluster --json`,
	Annotations: map[string]string{
		"docs.seealso": "[`show values`](show-values.md), [`explain`](explain.md)\n" +
			"[Configuration reference](../configuration.md)",
		"docs.source": "cmd/show_schema.go",
	},
	Args:         cobra.MaximumNArgs(1),
	SilenceUsage: true,
	RunE:         runShowSchema,
}

// schemaOutput is the output of show schema: the requested path, then the fields of its node.
type schemaOutput struct {
	Path               string `json:"path,omitempty" yaml:"path,omitempty"`
	*config.SchemaNode `yaml:",inline"`
}

// init registers the flags of show schema.
func init() {
	showSchemaCmd.Flags().BoolVar(&showSchemaJSON, "json", false, "Output as JSON instead of YAML.")
}

// runShowSchema composes the blueprint to load its schema, and prints the node at the path in args.
// A composition error does not stop the command when a schema loaded, so that the schema can help
// to correct an invalid value. The command then prints the error as a warning.
func runShowSchema(cmd *cobra.Command, args []string) error {
	proj, _, _, composeErr := getBlueprint(cmd)
	if proj == nil {
		return composeErr
	}
	schema := proj.Runtime.ConfigHandler.GetSchema()
	if schema == nil {
		if composeErr != nil {
			return composeErr
		}
		return werror.New("The blueprint has no schema.", "Add schema.yaml to contexts/_template, or add a source that has one.", nil)
	}

	var path string
	if len(args) > 0 {
		path = args[0]
	}
	if composeErr != nil {
		fmt.Fprintf(os.Stderr, "\033[33mWarning: %v\033[0m\n", composeErr)
	}
	node, err := config.DescribeSchema(schema, path)
	if err != nil {
		return err
	}
	return outputResource(schemaOutput{Path: path, SchemaNode: node}, showSchemaJSON, "schema")
}
