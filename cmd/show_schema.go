// The show schema command lists the configuration keys you can set.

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
	Short: "Show the configuration keys you can set.",
	Long:  `Show the configuration keys under a path. With no path, show the top level.`,
	Example: `# Top level keys
windsor show schema

# Keys under one path
windsor show schema cluster.workers

# JSON output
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

// schemaOutput is the output of show schema.
type schemaOutput struct {
	Path               string `json:"path,omitempty" yaml:"path,omitempty"`
	*config.SchemaNode `yaml:",inline"`
}

// init registers the flags of show schema.
func init() {
	showSchemaCmd.Flags().BoolVar(&showSchemaJSON, "json", false, "Output as JSON.")
}

// runShowSchema prints the schema at the path in args. A composition error is only a warning when a
// schema loaded, because the schema helps to correct an invalid value.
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
