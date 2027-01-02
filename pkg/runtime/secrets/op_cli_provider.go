// 1Password secrets through the op CLI, one field per secret() call. The runtime uses this provider when
// OP_SERVICE_ACCOUNT_TOKEN isn't set.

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

// OnePasswordCLIProvider reads one 1Password vault with the op CLI.
type OnePasswordCLIProvider struct {
	vault    OnePasswordVault
	unlocked bool
	shims    *Shims
}

// =============================================================================
// Constructor
// =============================================================================

// NewOnePasswordCLIProvider returns a locked provider for vault.
func NewOnePasswordCLIProvider(vault OnePasswordVault) *OnePasswordCLIProvider {
	return &OnePasswordCLIProvider{
		vault: vault,
		shims: NewShims(),
	}
}

// =============================================================================
// Provider Interface
// =============================================================================

// LoadSecrets unlocks the provider. It doesn't contact 1Password.
func (s *OnePasswordCLIProvider) LoadSecrets() error {
	s.unlocked = true
	return nil
}

// Resolve reads one field as JSON (plain op output is CSV-quoted) and trims surrounding whitespace. It
// returns a mask until unlocked. The item goes after "--", so a name starting with "-" isn't taken as a
// flag.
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

// Account returns the vault's 1Password account URL.
func (s *OnePasswordCLIProvider) Account() string {
	return s.vault.URL
}

// Check runs op vault list for the account. Unlike op whoami it needs authorization, so the desktop app
// integration prompts for approval in any shell.
func (s *OnePasswordCLIProvider) Check() error {
	_, err := s.runOp("the account check", []string{"vault", "list", "--account", s.vault.URL, "--format", "json"})
	return err
}

// =============================================================================
// Private Methods
// =============================================================================

// runOp runs op under the call guard and returns stdout. what names the lookup in error messages, and
// failures include op's stderr.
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

// parseOpFieldValue reads the value from op item get --fields JSON. op prints an object for one field and an
// array for several, and an array must hold exactly one.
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
