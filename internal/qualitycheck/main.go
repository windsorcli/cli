// The qualitycheck command checks the code rules that golangci-lint cannot check.
// It provides the source subcommand for comments and variables, and the coverage subcommand for tests.
// Run both from the repository root with `task lint`.

package main

import (
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"
	"github.com/windsorcli/cli/internal/werror"
)

// lintConfigPath is the golangci-lint configuration, relative to the repository root.
const lintConfigPath = ".golangci.yaml"

// floorConfigPath is the coverage floor file, relative to the repository root.
const floorConfigPath = "internal/qualitycheck/coverage.yaml"

// main runs the qualitycheck command, and exits with status 1 when a check fails.
func main() {
	if err := newRootCmd(NewShims(), os.Stdout).Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// newRootCmd returns the root command with the source and coverage subcommands, which write to out.
func newRootCmd(shims *Shims, out io.Writer) *cobra.Command {
	var root string
	cmd := &cobra.Command{
		Use:           "qualitycheck",
		Short:         "Check the code rules of the Windsor CLI",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	cmd.PersistentFlags().StringVar(&root, "root", ".", "Repository root")
	cmd.AddCommand(&cobra.Command{
		Use:   "source",
		Short: "Check function headers, body comments, and function variables",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			return runSource(shims, root, out)
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:   "coverage",
		Short: "Check the black-box test coverage of each package",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			return runCoverage(shims, root, out)
		},
	})
	return cmd
}

// report writes each finding to out, and returns an error when there is at least one.
func report(out io.Writer, findings []string) error {
	for _, finding := range findings {
		if _, err := fmt.Fprintln(out, finding); err != nil {
			return werror.Errorf("writing findings: %w", err)
		}
	}
	if len(findings) > 0 {
		return werror.Errorf("%d findings", len(findings))
	}
	return nil
}
