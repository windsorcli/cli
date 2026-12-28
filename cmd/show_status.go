// The show_status file holds the show status command.
// It prints the readiness of each component of the active context.

package cmd

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"github.com/windsorcli/cli/pkg/constants"
	"github.com/windsorcli/cli/pkg/provisioner/kubernetes"
)

var showStatusJSON bool

var showStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "Display the readiness of each component.",
	Long:  `Print whether each Flux component of the current context is ready, and the reason for each one that is not. The command reads the cluster and changes nothing. It fails when the cluster does not answer in 10 seconds. It does not list Terraform components.`,
	Example: `# List the readiness of each component
windsor show status

# JSON for tooling
windsor show status --json`,
	Annotations: map[string]string{
		"docs.seealso": "[`check`](check.md), [`apply`](apply.md)\n" +
			"[Blueprint reference](../blueprint.md)",
		"docs.source": "cmd/show_status.go",
	},
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		proj, blueprint, _, validationErr := getBlueprint(cmd)
		if blueprint == nil {
			return validationErr
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), constants.DefaultComponentStatusTimeout)
		defer cancel()
		statuses, err := proj.Provisioner.ComponentStatuses(ctx, blueprint)
		if err != nil {
			return err
		}

		if showStatusJSON {
			if err := outputResource(componentStatusList{Components: statuses}, true, "component status"); err != nil {
				return err
			}
		} else if err := printComponentStatuses(cmd.OutOrStdout(), statuses); err != nil {
			return err
		}

		if validationErr != nil {
			fmt.Fprintf(os.Stderr, "\033[33mWarning: %v\033[0m\n", validationErr)
		}
		return nil
	},
}

// componentStatusList is the JSON document of show status.
type componentStatusList struct {
	Components []kubernetes.ComponentStatus `json:"components"`
}

// init registers the show status command and its flag with the show command.
func init() {
	showStatusCmd.Flags().BoolVar(&showStatusJSON, "json", false, "Output as JSON instead of a table.")
	showCmd.AddCommand(showStatusCmd)
}

// =============================================================================
// Helper Functions
// =============================================================================

// printComponentStatuses writes one aligned row for each component. The last column holds the
// reason and the message of a component that is not ready.
func printComponentStatuses(w io.Writer, statuses []kubernetes.ComponentStatus) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tREADY\tNAMESPACE\tREASON")
	for _, s := range statuses {
		reason := strings.Trim(s.Reason+": "+s.Message, ": ")
		fmt.Fprintf(tw, "%s\t%t\t%s\t%s\n", s.Name, s.Ready, s.Namespace, reason)
	}
	return tw.Flush()
}
