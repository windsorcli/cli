package secrets_test

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/windsorcli/cli/pkg/runtime/secrets"
)

// =============================================================================
// LoadSecrets
// =============================================================================

func TestOnePasswordCLIProvider_LoadSecrets(t *testing.T) {
	t.Parallel()
	p := secrets.NewOnePasswordCLIProvider(secrets.OnePasswordVault{ID: "v"})
	if err := p.LoadSecrets(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !p.Unlocked() {
		t.Error("expected unlocked after LoadSecrets")
	}
}

// =============================================================================
// Resolve
// =============================================================================

func TestOnePasswordCLIProvider_Resolve(t *testing.T) {
	t.Parallel()
	vault := secrets.OnePasswordVault{ID: "my-vault", Name: "My Vault", URL: "my.1p.com"}

	t.Run("ReturnsUnhandledForDifferentVault", func(t *testing.T) {
		t.Parallel()
		p := secrets.NewOnePasswordCLIProvider(vault)
		_, handled, err := p.Resolve(secrets.SecretRef{Vault: "other-vault", Item: "item", Field: "field"})
		if err != nil || handled {
			t.Errorf("expected unhandled/nil, got handled=%v err=%v", handled, err)
		}
	})

	t.Run("ReturnsMaskedWhenLocked", func(t *testing.T) {
		t.Parallel()
		p := secrets.NewOnePasswordCLIProvider(vault)
		// not unlocked
		value, handled, err := p.Resolve(secrets.SecretRef{Vault: "my-vault", Item: "item", Field: "password"})
		if err != nil || !handled || value != "********" {
			t.Errorf("expected (********, true, nil), got (%q, %v, %v)", value, handled, err)
		}
	})

	t.Run("ReturnsErrorWhenFieldEmpty", func(t *testing.T) {
		t.Parallel()
		p := secrets.NewOnePasswordCLIProvider(vault)
		p.SetUnlocked(true)
		_, handled, err := p.Resolve(secrets.SecretRef{Vault: "my-vault", Item: "item", Field: ""})
		if !handled || err == nil {
			t.Errorf("expected handled=true and error for empty field, got handled=%v err=%v", handled, err)
		}
	})

	t.Run("ResolvesSuccessfully", func(t *testing.T) {
		t.Parallel()
		p := secrets.NewOnePasswordCLIProvider(vault)
		p.SetUnlocked(true)

		p.Shims().Command = func(name string, args ...string) *exec.Cmd {
			return &exec.Cmd{}
		}
		p.Shims().CmdOutput = func(ctx context.Context, cmd *exec.Cmd) ([]byte, []byte, error) {
			return []byte(`{"id":"password","type":"CONCEALED","label":"password","value":"supersecret"}` + "\n"), nil, nil
		}

		value, handled, err := p.Resolve(secrets.SecretRef{Vault: "my-vault", Item: "myitem", Field: "password"})
		if err != nil || !handled || value != "supersecret" {
			t.Errorf("expected (supersecret, true, nil), got (%q, %v, %v)", value, handled, err)
		}
	})

	t.Run("PropagatesCommandError", func(t *testing.T) {
		t.Parallel()
		p := secrets.NewOnePasswordCLIProvider(vault)
		p.SetUnlocked(true)

		p.Shims().Command = func(name string, args ...string) *exec.Cmd {
			return &exec.Cmd{}
		}
		p.Shims().CmdOutput = func(ctx context.Context, cmd *exec.Cmd) ([]byte, []byte, error) {
			return nil, nil, fmt.Errorf("op command failed")
		}

		_, handled, err := p.Resolve(secrets.SecretRef{Vault: "my-vault", Item: "item", Field: "password"})
		if !handled || err == nil || !strings.Contains(err.Error(), "op command failed") {
			t.Errorf("expected handled error, got handled=%v err=%v", handled, err)
		}
		// The error names the secret reference that failed so the operator knows
		// which vault/item/field to check rather than only that some secret failed.
		if err == nil || !strings.Contains(err.Error(), "op://My Vault/item/password") {
			t.Errorf("expected error to name the secret reference, got: %v", err)
		}
	})

	t.Run("PlacesItemAfterEndOfOptionsGuard", func(t *testing.T) {
		t.Parallel()
		// A config-controlled item name starting with "-" must be parsed as the operand op
		// expects, not as an op flag (argument injection).
		p := secrets.NewOnePasswordCLIProvider(vault)
		p.SetUnlocked(true)

		var capturedArgs []string
		p.Shims().Command = func(name string, args ...string) *exec.Cmd {
			capturedArgs = args
			return &exec.Cmd{}
		}
		p.Shims().CmdOutput = func(ctx context.Context, cmd *exec.Cmd) ([]byte, []byte, error) {
			return []byte(`{"value":"value"}`), nil, nil
		}

		if _, _, err := p.Resolve(secrets.SecretRef{Vault: "my-vault", Item: "--reveal", Field: "field"}); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if len(capturedArgs) < 2 || capturedArgs[len(capturedArgs)-2] != "--" || capturedArgs[len(capturedArgs)-1] != "--reveal" {
			t.Errorf("expected item as the last arg preceded by '--', got %v", capturedArgs)
		}
	})

	t.Run("TrimsWhitespaceFromValue", func(t *testing.T) {
		t.Parallel()
		p := secrets.NewOnePasswordCLIProvider(vault)
		p.SetUnlocked(true)

		p.Shims().Command = func(name string, args ...string) *exec.Cmd { return &exec.Cmd{} }
		p.Shims().CmdOutput = func(ctx context.Context, cmd *exec.Cmd) ([]byte, []byte, error) {
			return []byte(`{"value":"  secret-value  \n"}`), nil, nil
		}

		value, _, err := p.Resolve(secrets.SecretRef{Vault: "my-vault", Item: "item", Field: "field"})
		if err != nil || value != "secret-value" {
			t.Errorf("expected trimmed value, got %q err=%v", value, err)
		}
	})

	t.Run("RequestsJSONOutput", func(t *testing.T) {
		t.Parallel()
		// Given a provider that records the op argv
		p := secrets.NewOnePasswordCLIProvider(vault)
		p.SetUnlocked(true)

		var capturedArgs []string
		p.Shims().Command = func(name string, args ...string) *exec.Cmd {
			capturedArgs = args
			return &exec.Cmd{}
		}
		p.Shims().CmdOutput = func(ctx context.Context, cmd *exec.Cmd) ([]byte, []byte, error) {
			return []byte(`{"value":"value"}`), nil, nil
		}

		// When the provider resolves a field by label
		if _, _, err := p.Resolve(secrets.SecretRef{Vault: "my-vault", Item: "loft key (home)", Field: "private_key"}); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		// Then op gets the field label and JSON format, and the item stays a positional operand
		joined := strings.Join(capturedArgs, " ")
		if !strings.Contains(joined, "--fields private_key") || !strings.Contains(joined, "--format json") {
			t.Errorf("expected --fields private_key and --format json, got %v", capturedArgs)
		}
		if capturedArgs[len(capturedArgs)-1] != "loft key (home)" {
			t.Errorf("expected item as the last arg, got %v", capturedArgs)
		}
	})

	t.Run("ReturnsMultiLineValueRaw", func(t *testing.T) {
		t.Parallel()
		// Given op returns a multi-line SSH private key as JSON
		p := secrets.NewOnePasswordCLIProvider(vault)
		p.SetUnlocked(true)

		key := "-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA\nQyNTUxOQAAACDp\n-----END OPENSSH PRIVATE KEY-----"
		p.Shims().Command = func(name string, args ...string) *exec.Cmd { return &exec.Cmd{} }
		p.Shims().CmdOutput = func(ctx context.Context, cmd *exec.Cmd) ([]byte, []byte, error) {
			return []byte(`{"id":"private_key","type":"CONCEALED","label":"private_key","value":"-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA\nQyNTUxOQAAACDp\n-----END OPENSSH PRIVATE KEY-----\n"}` + "\n"), nil, nil
		}

		// When the provider resolves the field
		value, _, err := p.Resolve(secrets.SecretRef{Vault: "my-vault", Item: "item", Field: "private_key"})

		// Then the value is the key without CSV quotes
		if err != nil || value != key {
			t.Errorf("expected %q, got %q err=%v", key, value, err)
		}
	})

	t.Run("ReturnsValueWithEmbeddedQuoteRaw", func(t *testing.T) {
		t.Parallel()
		// Given op returns a value that holds double quotes
		p := secrets.NewOnePasswordCLIProvider(vault)
		p.SetUnlocked(true)

		p.Shims().Command = func(name string, args ...string) *exec.Cmd { return &exec.Cmd{} }
		p.Shims().CmdOutput = func(ctx context.Context, cmd *exec.Cmd) ([]byte, []byte, error) {
			return []byte(`{"value":"pa\"ss\"word"}`), nil, nil
		}

		// When the provider resolves the field
		value, _, err := p.Resolve(secrets.SecretRef{Vault: "my-vault", Item: "item", Field: "password"})

		// Then each quote appears once and the value has no outer quotes
		if err != nil || value != `pa"ss"word` {
			t.Errorf("expected %q, got %q err=%v", `pa"ss"word`, value, err)
		}
	})

	t.Run("ReturnsSingleFieldFromArray", func(t *testing.T) {
		t.Parallel()
		// Given op returns the field as a one-element JSON array
		p := secrets.NewOnePasswordCLIProvider(vault)
		p.SetUnlocked(true)

		p.Shims().Command = func(name string, args ...string) *exec.Cmd { return &exec.Cmd{} }
		p.Shims().CmdOutput = func(ctx context.Context, cmd *exec.Cmd) ([]byte, []byte, error) {
			return []byte(`[{"value":"token"}]`), nil, nil
		}

		// When the provider resolves the field
		value, _, err := p.Resolve(secrets.SecretRef{Vault: "my-vault", Item: "item", Field: "token"})

		// Then the value is the single field value
		if err != nil || value != "token" {
			t.Errorf("expected token, got %q err=%v", value, err)
		}
	})

	t.Run("ReturnsErrorWhenArrayHoldsSeveralFields", func(t *testing.T) {
		t.Parallel()
		// Given op returns two fields
		p := secrets.NewOnePasswordCLIProvider(vault)
		p.SetUnlocked(true)

		p.Shims().Command = func(name string, args ...string) *exec.Cmd { return &exec.Cmd{} }
		p.Shims().CmdOutput = func(ctx context.Context, cmd *exec.Cmd) ([]byte, []byte, error) {
			return []byte(`[{"value":"a"},{"value":"b"}]`), nil, nil
		}

		// When the provider resolves the field
		_, handled, err := p.Resolve(secrets.SecretRef{Vault: "my-vault", Item: "item", Field: "a,b"})

		// Then it returns an error that names the secret reference
		if !handled || err == nil || !strings.Contains(err.Error(), "op://My Vault/item/a,b") {
			t.Errorf("expected handled error naming the reference, got handled=%v err=%v", handled, err)
		}
	})

	t.Run("ReturnsErrorWhenOutputIsNotJSON", func(t *testing.T) {
		t.Parallel()
		// Given op prints output that is not JSON
		p := secrets.NewOnePasswordCLIProvider(vault)
		p.SetUnlocked(true)

		p.Shims().Command = func(name string, args ...string) *exec.Cmd { return &exec.Cmd{} }
		p.Shims().CmdOutput = func(ctx context.Context, cmd *exec.Cmd) ([]byte, []byte, error) {
			return []byte("plain"), nil, nil
		}

		// When the provider resolves the field
		_, handled, err := p.Resolve(secrets.SecretRef{Vault: "my-vault", Item: "item", Field: "field"})

		// Then it returns an error
		if !handled || err == nil {
			t.Errorf("expected handled error, got handled=%v err=%v", handled, err)
		}
	})

	t.Run("InterfaceCompliance", func(t *testing.T) {
		t.Parallel()
		var _ secrets.Provider = secrets.NewOnePasswordCLIProvider(vault)
	})
}
