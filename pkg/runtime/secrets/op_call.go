// The shared guard around every 1Password CLI or SDK call: a timeout, an interrupt watch and an approval
// hint. It also turns op failures into messages that name a fix.

package secrets

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Constants
// =============================================================================

// opTimeoutEnv overrides the timeout of one 1Password call, as a Go duration such as 45s or 2m.
const opTimeoutEnv = "WINDSOR_OP_TIMEOUT"

// defaultOpTimeout is the timeout of one 1Password call.
const defaultOpTimeout = 30 * time.Second

// opApprovalHintDelay is how long a call runs before the approval hint prints. Tests shorten it.
var opApprovalHintDelay = 3 * time.Second

// opStderrLimit is the most bytes of op stderr quoted in an error.
const opStderrLimit = 300

// =============================================================================
// Private Helpers
// =============================================================================

// opTimeout returns the timeout from opTimeoutEnv. Unset, invalid or non-positive values silently use the
// default.
func opTimeout(getenv func(string) string) time.Duration {
	if d, err := time.ParseDuration(strings.TrimSpace(getenv(opTimeoutEnv))); err == nil && d > 0 {
		return d
	}
	return defaultOpTimeout
}

// runOnePasswordCall runs fn under a timeout and interrupt watch, printing an approval hint if it's slow. It
// returns on timeout or interrupt even if fn ignores ctx, leaving fn running. Other errors from fn pass
// through unchanged.
func runOnePasswordCall(shims *Shims, account, what string, fn func(ctx context.Context) error) error {
	timeout := opTimeout(shims.Getenv)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	interrupted, stopWatch := shims.WatchInterrupt()
	defer stopWatch()
	release := presenter.GuardInterrupts()
	defer release()

	hint := time.AfterFunc(opApprovalHintDelay, func() {
		if shims.HintWriter != nil {
			defer presenter.HandOff()()
			fmt.Fprintf(shims.HintWriter, "Waiting for 1Password (%s) to resolve %s. Approve the request in the 1Password app if it is asking.\n", account, what)
		}
	})
	defer hint.Stop()

	go func() {
		select {
		case <-interrupted:
			cancel()
		case <-ctx.Done():
		}
	}()

	errCh := make(chan error, 1)
	go func() { errCh <- fn(ctx) }()
	var err error
	select {
	case err = <-errCh:
	case <-ctx.Done():
		err = ctx.Err()
	}
	if err == nil {
		return nil
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return werror.New(fmt.Sprintf("Timed out after %s waiting for 1Password (%s) to resolve %s.", timeout, account, what),
			fmt.Sprintf("Unlock 1Password, check Settings > Developer > Integrate with 1Password CLI, then run `op vault list --account %s`. Set %s to wait longer.", account, opTimeoutEnv), err)
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return werror.New(fmt.Sprintf("Interrupted while resolving %s from 1Password (%s).", what, account), "", err)
	}
	return err
}

// classifyOpError turns a failed op call into an error with a fix, guessed by matching the stderr text (or
// the cause, if stderr is empty). Unrecognized failures have no fix, just the stderr and the cause.
func classifyOpError(cause error, stderr []byte, account, what string) error {
	text := strings.Join(strings.Fields(string(stderr)), " ")
	if text == "" && cause != nil {
		text = cause.Error()
	}
	if len(text) > opStderrLimit {
		text = text[:opStderrLimit] + "..."
	}
	lower := strings.ToLower(text)

	var summary, fix string
	switch {
	case strings.Contains(lower, "no account found") || strings.Contains(lower, "account not found") || strings.Contains(lower, "found no account"):
		summary = fmt.Sprintf("1Password has no account %s.", account)
		fix = fmt.Sprintf("Check the vault url in secrets.onepassword.vaults, or run `op account add --address %s`.", account)
	case strings.Contains(lower, "desktop app"):
		summary = fmt.Sprintf("Couldn't reach the 1Password desktop app for %s.", account)
		fix = fmt.Sprintf("Unlock 1Password, check Settings > Developer > Integrate with 1Password CLI, then run `op vault list --account %s`.", account)
	case strings.Contains(lower, "not signed in") || strings.Contains(lower, "no accounts configured") || strings.Contains(lower, "signin") || strings.Contains(lower, "sign in"):
		summary = fmt.Sprintf("1Password isn't signed in for %s.", account)
		fix = fmt.Sprintf("Unlock 1Password and turn on Settings > Developer > Integrate with 1Password CLI. Otherwise run `op signin --account %s`.", account)
	case strings.Contains(lower, "isn't a field") || strings.Contains(lower, "no field") || strings.Contains(lower, "field not found") || strings.Contains(lower, "does not have a field"):
		summary = fmt.Sprintf("1Password has no such field for %s.", what)
		fix = "Check the field name in secret()."
	case strings.Contains(lower, "isn't an item") || strings.Contains(lower, "item not found") || strings.Contains(lower, "could not find item") || strings.Contains(lower, "isn't a vault"):
		summary = fmt.Sprintf("1Password has no such item or vault for %s.", what)
		fix = "Check the vault name and the item name in secret()."
	default:
		summary = fmt.Sprintf("Failed to read %s from 1Password (%s).", what, account)
	}
	if text != "" {
		summary += " op said: " + text
	}
	return werror.New(summary, fix, cause)
}
