// The terraform command runs terraform state commands for one component.
// It provides the terraform import and terraform untaint subcommands.
// Each subcommand sets up the backend, variables, and var files as windsor apply does.
// Each subcommand runs terraform plan after it changes the state.

package cmd

import (
	"github.com/spf13/cobra"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/project"
	"github.com/windsorcli/cli/pkg/provisioner/stacklock"
	"github.com/windsorcli/cli/pkg/runtime/tools"
)

// terraformCmd groups the terraform state commands.
var terraformCmd = &cobra.Command{
	Use:     "terraform",
	Aliases: []string{"tf"},
	Short:   "Run Terraform state commands for one component.",
	Long:    `Run a Terraform state command for one terraform component of the blueprint. Windsor sets up the backend, TF_DATA_DIR, variables, and var files as windsor apply does.`,
	Annotations: map[string]string{
		"docs.seealso": "[`apply terraform`](apply-terraform.md), [`plan terraform`](plan-terraform.md)",
		"docs.source":  "cmd/terraform.go",
	},
}

// terraformImportCmd imports one existing resource into the state of a component.
var terraformImportCmd = &cobra.Command{
	Use:   "import <component> <address> <id>",
	Short: "Import an existing resource into the state of a component.",
	Long: `Run terraform import for one resource, then run terraform plan for the component. The <component> argument must match a terraform component in the blueprint. The <address> argument is the resource address in the component configuration. The <id> argument is the ID that the provider expects for the resource.

Do not copy the ID from terraform error text without a check. Error text can show the ID in a different format, for example a GUID without its dashes.`,
	Example: `# Import an existing resource group into the network component
windsor terraform import network module.main.azurerm_resource_group.this /subscriptions/<subscription>/resourceGroups/example

# Same, using the 'tf' alias
windsor tf import network module.main.azurerm_resource_group.this /subscriptions/<subscription>/resourceGroups/example`,
	Annotations: map[string]string{
		"docs.seealso": "[`terraform untaint`](terraform-untaint.md), [`plan terraform`](plan-terraform.md)",
		"docs.source":  "cmd/terraform.go",
	},
	Args:         cobra.ExactArgs(3),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		componentID, address, id := args[0], args[1], args[2]
		return runTerraformStateCommand(cmd, "import", componentID, func(proj *project.Project) error {
			blueprint := proj.Composer.BlueprintHandler.Generate()
			if err := proj.Provisioner.Import(cmd.Context(), blueprint, componentID, address, id); err != nil {
				return werror.Wrap(err, "error importing %s into %s", address, componentID)
			}
			return proj.Provisioner.Plan(blueprint, componentID)
		})
	},
}

// terraformUntaintCmd removes the tainted mark from one resource in the state of a component.
var terraformUntaintCmd = &cobra.Command{
	Use:   "untaint <component> <address>",
	Short: "Remove the tainted mark from a resource in the state of a component.",
	Long:  `Run terraform untaint for one resource, then run terraform plan for the component. The <component> argument must match a terraform component in the blueprint. The <address> argument is the resource address in the component configuration.`,
	Example: `# Remove the tainted mark from a virtual machine in the cluster component
windsor terraform untaint cluster module.main.azurerm_linux_virtual_machine.this`,
	Annotations: map[string]string{
		"docs.seealso": "[`terraform import`](terraform-import.md), [`plan terraform`](plan-terraform.md)",
		"docs.source":  "cmd/terraform.go",
	},
	Args:         cobra.ExactArgs(2),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		componentID, address := args[0], args[1]
		return runTerraformStateCommand(cmd, "untaint", componentID, func(proj *project.Project) error {
			blueprint := proj.Composer.BlueprintHandler.Generate()
			if err := proj.Provisioner.Untaint(cmd.Context(), blueprint, componentID, address); err != nil {
				return werror.Wrap(err, "error untainting %s in %s", address, componentID)
			}
			return proj.Provisioner.Plan(blueprint, componentID)
		})
	},
}

// runTerraformStateCommand prepares the project, checks cloud auth, and runs fn under the stack lock.
// It requests terraform and the secrets tools, because terraform can resolve 1Password and SOPS values.
func runTerraformStateCommand(cmd *cobra.Command, operation, componentID string, fn func(proj *project.Project) error) error {
	proj, err := prepareProject(cmd, tools.Requirements{Terraform: true, Secrets: true})
	if err != nil {
		return err
	}
	if err := requireCloudAuth(cmd, proj); err != nil {
		return err
	}
	return stacklock.With(cmd.Context(), proj.Runtime, operation, lockTimeout, func() error {
		return fn(proj)
	})
}

// init registers the terraform command and its subcommands with the root command.
func init() {
	terraformCmd.AddCommand(terraformImportCmd)
	terraformCmd.AddCommand(terraformUntaintCmd)
	rootCmd.AddCommand(terraformCmd)
}
