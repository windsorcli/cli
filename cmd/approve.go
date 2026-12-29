// The approve file holds the approve command.
// It shows the holds of a run and releases the run after the user confirms.

package cmd

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/provisioner/kubernetes"
	"golang.org/x/term"
)

// approveCanAsk reports whether a person can answer a question. It is true only when stdin and
// stderr are terminals and no CI job runs the command.
var approveCanAsk = func() bool {
	ci := os.Getenv("CI")
	return (ci == "" || ci == "false") && term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stderr.Fd()))
}

var approveCmd = &cobra.Command{
	Use:   "approve <run>",
	Short: "Approve a held run of the blueprint controller.",
	Long:  `Show why the blueprint controller holds a run, ask you to confirm, and approve the plan that you saw. This command is experimental and needs the blueprint controller in the cluster. It needs a terminal. It approves nothing when the plan or its holds change before you answer.`,
	Example: `# Review and approve the held run prod-7k2fd
windsor approve prod-7k2fd`,
	Annotations: map[string]string{
		"docs.seealso": "[`show status`](show-status.md), [`apply`](apply.md)",
		"docs.source":  "cmd/approve.go",
	},
	Args:         cobra.ExactArgs(1),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		proj, blueprint, _, composeErr := getBlueprint(cmd)
		if blueprint == nil {
			return composeErr
		}
		run, err := proj.Provisioner.ReadRun(args[0])
		if err != nil {
			return err
		}
		w := cmd.ErrOrStderr()
		if composeErr != nil {
			fmt.Fprintf(w, "Warning: %v\n", composeErr)
		}
		if run.Phase != kubernetes.RunPhaseHeld {
			fmt.Fprintf(w, "Run %s is not held. Its phase is %q. There is nothing to approve.\n", run.Name, run.Phase)
			return nil
		}
		if len(run.Holds) == 0 {
			fmt.Fprintf(w, "Run %s has no holds. There is nothing to approve.\n", run.Name)
			return nil
		}
		if run.PlanDigest == "" {
			return werror.New(fmt.Sprintf("run %q has no plan digest", run.Name), "Wait for the controller to finish the plan.", nil)
		}

		question, err := printHeldRun(w, run)
		if err != nil {
			return err
		}
		if !approveCanAsk() {
			return werror.New(fmt.Sprintf("run %q is still held", run.Name), fmt.Sprintf("Run 'windsor approve %s' on a terminal. windsor does not ask in a CI job.", run.Name), nil)
		}
		if !askYesNo(cmd.InOrStdin(), w, question) {
			return werror.New(fmt.Sprintf("run %q is still held", run.Name), "", nil)
		}

		approval, err := proj.Provisioner.ApproveRun(run)
		if err != nil {
			return err
		}
		fmt.Fprintf(w, "Approved run %s with Approval %s.\n", run.Name, approval)
		return nil
	},
}

// init registers the approve command with the root command.
func init() {
	rootCmd.AddCommand(approveCmd)
}

// =============================================================================
// Helper Functions
// =============================================================================

// askYesNo writes the question and reads one line. Only y and yes mean yes. An empty line, other
// text, and the end of the input mean no.
func askYesNo(r io.Reader, w io.Writer, question string) bool {
	fmt.Fprintf(w, "\n%s [y/N] ", question)
	scanner := bufio.NewScanner(r)
	if !scanner.Scan() {
		fmt.Fprintln(w)
		return false
	}
	answer := strings.ToLower(strings.TrimSpace(scanner.Text()))
	return answer == "y" || answer == "yes"
}

// printHeldRun writes the holds of a run and returns the question for them. It lists the deletes
// that nobody saw first, with a mark on each delete that also removes the objects in it, or that
// windsor does to create the object again. It writes the message of each other hold below them.
func printHeldRun(w io.Writer, run kubernetes.Run) (string, error) {
	var deletes, others []kubernetes.RunHold
	for _, h := range run.Holds {
		if h.Reason == kubernetes.HoldReasonDeleteNotShown && h.Kind != "" {
			deletes = append(deletes, h)
		} else {
			others = append(others, h)
		}
	}

	fmt.Fprintf(w, "Cluster layer        run %s is held\n", run.Name)
	question := "Approve this run?"
	if len(deletes) > 0 {
		noun, pronoun := "objects that were", "them"
		if len(deletes) == 1 {
			noun, pronoun = "object that was", "it"
		}
		if len(others) == 0 {
			question = fmt.Sprintf("Delete %s?", pronoun)
		}
		fmt.Fprintf(w, "\n  This run deletes %d %s not in the plan:\n", len(deletes), noun)
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		for _, h := range deletes {
			fmt.Fprintf(tw, "    %s\t%s/%s%s\n", holdNamespace(h), h.Kind, h.Name, holdMarks(h))
		}
		if err := tw.Flush(); err != nil {
			return "", err
		}
	}
	for _, h := range others {
		fmt.Fprintln(w)
		if h.Kind != "" {
			fmt.Fprintf(w, "  %s %s/%s%s\n", holdNamespace(h), h.Kind, h.Name, holdMarks(h))
		}
		message := h.Message
		if message == "" {
			message = h.Reason
		}
		if h.Kind == "" {
			message += holdMarks(h)
		}
		fmt.Fprintf(w, "  %s\n", message)
	}
	return question, nil
}

// holdNamespace returns the namespace of the object of a hold. A Namespace has its own name there,
// and another cluster-scoped object has a dash.
func holdNamespace(h kubernetes.RunHold) string {
	switch {
	case h.Namespace != "":
		return h.Namespace
	case h.Kind == "Namespace":
		return h.Name
	default:
		return "-"
	}
}

// holdMarks returns the text that marks a delete with a larger effect than one object.
func holdMarks(h kubernetes.RunHold) string {
	var marks string
	if h.Cascades {
		marks += "   and every object in it"
	}
	if h.Recreate {
		marks += "   (windsor deletes it to create it again)"
	}
	return marks
}
