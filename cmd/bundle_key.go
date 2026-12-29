package cmd

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
)

// keyPasswordEnvVar has the password of a cosign private key file. cosign reads the same variable.
const keyPasswordEnvVar = "COSIGN_PASSWORD" // #nosec G101 -- the name of a variable, not a password

// keyPassword returns the password of the key file from COSIGN_PASSWORD, or asks for it on a terminal.
// It never prints the password.
func keyPassword(cmd *cobra.Command) ([]byte, error) {
	if password, ok := os.LookupEnv(keyPasswordEnvVar); ok {
		return []byte(password), nil
	}
	input := int(os.Stdin.Fd()) // #nosec G115 -- file descriptors are small, safe to cast to int
	if !term.IsTerminal(input) {
		return nil, werror.New("the key file needs a password", "Set "+keyPasswordEnvVar+" to the password.", nil)
	}
	return askPassword(cmd, input)
}

// askPassword asks for the password on the terminal input. The terminal does not show what the user types.
// An interrupt or a termination signal ends the question and restores the terminal.
func askPassword(cmd *cobra.Command, input int) ([]byte, error) {
	defer presenter.HandOff()()
	defer presenter.GuardInterrupts()()
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	state, err := term.GetState(input)
	if err != nil {
		return nil, werror.Wrap(err, "failed to read the terminal")
	}
	type answer struct {
		password []byte
		err      error
	}
	answers := make(chan answer, 1)
	fmt.Fprint(cmd.ErrOrStderr(), "Password of the key file: ")
	defer fmt.Fprintln(cmd.ErrOrStderr())
	go func() {
		password, err := term.ReadPassword(input)
		answers <- answer{password, err}
	}()
	select {
	case got := <-answers:
		return got.password, werror.Wrap(got.err, "failed to read the password")
	case <-ctx.Done():
		if err := term.Restore(input, state); err != nil {
			return nil, werror.Wrap(err, "failed to restore the terminal")
		}
		return nil, context.Cause(ctx)
	}
}
