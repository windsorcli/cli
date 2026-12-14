// The OnePasswordCLIProvider is the secrets provider for a 1Password vault through the op CLI.
// It provides one field of one item for each secret() call.
// It runs op item get with the vault, account, and field of the reference.
// The runtime selects it when OP_SERVICE_ACCOUNT_TOKEN is not set.

package secrets

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Types
// =============================================================================

// OnePasswordCLIProvider implements the Provider interface using the 1Password CLI.
type OnePasswordCLIProvider struct {
	vault    OnePasswordVault
	unlocked bool
	shims    *Shims
}

// =============================================================================
// Constructor
// =============================================================================

// NewOnePasswordCLIProvider creates a new OnePasswordCLIProvider instance.
func NewOnePasswordCLIProvider(vault OnePasswordVault) *OnePasswordCLIProvider {
	return &OnePasswordCLIProvider{
		vault: vault,
		shims: NewShims(),
	}
}

// =============================================================================
// Provider Interface
// =============================================================================

// LoadSecrets marks the provider as unlocked.
func (s *OnePasswordCLIProvider) LoadSecrets() error {
	s.unlocked = true
	return nil
}

// Resolve fetches a secret from 1Password CLI. ref.Item is config-controlled and positional;
// it's placed after "--" (end-of-options) in the op argv so an item name beginning with "-"
// is parsed as the operand op expects, not as an op flag.
// Resolve reads the field as JSON because op prints plain --fields output as CSV, which quotes
// a value that contains a newline or a double quote.
// Returns handled=true only if the vault ID matches.
func (s *OnePasswordCLIProvider) Resolve(ref SecretRef) (string, bool, error) {
	if ref.Vault != s.vault.ID {
		return "", false, nil
	}
	if ref.Field == "" {
		return "", true, missingOnePasswordFieldError(ref)
	}
	if !s.unlocked {
		return "********", true, nil
	}

	secretRef := fmt.Sprintf("op://%s/%s/%s", s.vault.Name, ref.Item, ref.Field)
	args := []string{"item", "get", "--vault", s.vault.Name, "--fields", ref.Field, "--reveal", "--format", "json", "--account", s.vault.URL, "--", ref.Item}
	output, err := s.runOp(fmt.Sprintf("secret %q", secretRef), args)
	if err != nil {
		return "", true, err
	}

	value, err := parseOpFieldValue(output)
	if err != nil {
		return "", true, werror.Wrap(err, "failed to read secret %q from the op output", secretRef)
	}
	return strings.TrimSpace(value), true, nil
}

// Account returns the 1Password account this provider reads.
func (s *OnePasswordCLIProvider) Account() string {
	return s.vault.URL
}

// Check confirms that the account is reachable and signed in. It runs op vault list for the account.
// Unlike op whoami, op vault list needs authorization, so with the 1Password desktop app
// integration it raises the app approval prompt in any shell.
func (s *OnePasswordCLIProvider) Check() error {
	_, err := s.runOp("the account check", []string{"vault", "list", "--account", s.vault.URL, "--format", "json"})
	return err
}

// =============================================================================
// Private Methods
// =============================================================================

// runOp runs op with args under the 1Password call guard and returns its stdout.
// A failure returns the stderr of op and the fix for the common causes. what names the
// lookup in the messages.
func (s *OnePasswordCLIProvider) runOp(what string, args []string) ([]byte, error) {
	var stdout, stderr []byte
	err := runOnePasswordCall(s.shims, s.vault.URL, what, func(ctx context.Context) error {
		var runErr error
		stdout, stderr, runErr = s.shims.CmdOutput(ctx, s.shims.Command("op", args...))
		return runErr
	})
	if err == nil {
		return stdout, nil
	}
	if werror.Find(err) != nil {
		return nil, err
	}
	return nil, classifyOpError(err, stderr, s.vault.URL, what)
}

// parseOpFieldValue returns the value of the field in the JSON output of op item get --fields.
// op prints one field as a JSON object and more than one field as a JSON array.
// An array must hold exactly one field.
func parseOpFieldValue(output []byte) (string, error) {
	type opField struct {
		Value string `json:"value"`
	}
	trimmed := strings.TrimSpace(string(output))
	if strings.HasPrefix(trimmed, "[") {
		var fields []opField
		if err := json.Unmarshal([]byte(trimmed), &fields); err != nil {
			return "", err
		}
		if len(fields) != 1 {
			return "", fmt.Errorf("op returned %d fields, expected 1", len(fields))
		}
		return fields[0].Value, nil
	}
	var field opField
	if err := json.Unmarshal([]byte(trimmed), &field); err != nil {
		return "", err
	}
	return field.Value, nil
}

// =============================================================================
// Interface Compliance
// =============================================================================

var _ Provider = (*OnePasswordCLIProvider)(nil)
