// 1Password secrets through the SDK, authenticated by OP_SERVICE_ACCOUNT_TOKEN. The runtime uses this
// provider when that variable is set.

package secrets

import (
	"context"
	"fmt"
	"sync"

	"github.com/1password/onepassword-sdk-go"
	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Constants
// =============================================================================

// One SDK client is shared by the whole process because it's expensive to build. It's keyed by token, so a
// changed OP_SERVICE_ACCOUNT_TOKEN gets a new client.
var (
	globalClient      *onepassword.Client
	globalClientToken string
	clientLock        sync.Mutex
)

// sdkAccountLabel stands in for the account in messages, since one token covers every vault.
const sdkAccountLabel = "service account"

// =============================================================================
// Types
// =============================================================================

// OnePasswordSDKProvider reads one 1Password vault with the SDK.
type OnePasswordSDKProvider struct {
	vault    OnePasswordVault
	unlocked bool
	shims    *Shims
}

// =============================================================================
// Constructor
// =============================================================================

// NewOnePasswordSDKProvider returns a locked provider for vault.
func NewOnePasswordSDKProvider(vault OnePasswordVault) *OnePasswordSDKProvider {
	return &OnePasswordSDKProvider{
		vault: vault,
		shims: NewShims(),
	}
}

// =============================================================================
// Provider Interface
// =============================================================================

// LoadSecrets unlocks the provider. It doesn't contact 1Password.
func (s *OnePasswordSDKProvider) LoadSecrets() error {
	s.unlocked = true
	return nil
}

// Resolve reads one field through the SDK under the call guard. It returns a mask until unlocked. Unlike the
// CLI provider, it doesn't trim the value.
func (s *OnePasswordSDKProvider) Resolve(ref SecretRef) (string, bool, error) {
	if ref.Vault != s.vault.ID {
		return "", false, nil
	}
	if ref.Field == "" {
		return "", true, missingOnePasswordFieldError(ref)
	}
	if !s.unlocked {
		return "********", true, nil
	}

	token := s.shims.Getenv("OP_SERVICE_ACCOUNT_TOKEN")
	if token == "" {
		return "", true, werror.New("The 1Password SDK needs the OP_SERVICE_ACCOUNT_TOKEN environment variable.",
			"Set OP_SERVICE_ACCOUNT_TOKEN to a 1Password service account token.", nil)
	}

	secretRefURI := fmt.Sprintf("op://%s/%s/%s", s.vault.Name, ref.Item, ref.Field)
	what := fmt.Sprintf("secret %q", secretRefURI)

	var value string
	err := runOnePasswordCall(s.shims, sdkAccountLabel, what, func(ctx context.Context) error {
		client, err := s.client(ctx, token)
		if err != nil {
			return err
		}
		value, err = s.shims.ResolveSecret(client, ctx, secretRefURI)
		return err
	})
	if err != nil {
		if werror.Find(err) != nil {
			return "", true, err
		}
		return "", true, werror.Wrap(err, "failed to resolve secret %q", secretRefURI)
	}

	return value, true, nil
}

// Account returns the same label for every SDK provider, so the account is checked once.
func (s *OnePasswordSDKProvider) Account() string {
	return sdkAccountLabel
}

// Check lists the vaults the token can see, to confirm that it authenticates.
func (s *OnePasswordSDKProvider) Check() error {
	token := s.shims.Getenv("OP_SERVICE_ACCOUNT_TOKEN")
	if token == "" {
		return werror.New("The 1Password SDK needs the OP_SERVICE_ACCOUNT_TOKEN environment variable.",
			"Set OP_SERVICE_ACCOUNT_TOKEN to a 1Password service account token.", nil)
	}
	err := runOnePasswordCall(s.shims, sdkAccountLabel, "the service account check", func(ctx context.Context) error {
		client, err := s.client(ctx, token)
		if err != nil {
			return err
		}
		return s.shims.ListVaults(client, ctx)
	})
	if err != nil && werror.Find(err) == nil {
		return werror.New(fmt.Sprintf("1Password rejected the service account token: %v", err),
			"Check that OP_SERVICE_ACCOUNT_TOKEN holds a valid 1Password service account token.", err)
	}
	return err
}

// =============================================================================
// Private Methods
// =============================================================================

// client returns the shared SDK client, building a new one if the token has changed.
func (s *OnePasswordSDKProvider) client(ctx context.Context, token string) (*onepassword.Client, error) {
	clientLock.Lock()
	defer clientLock.Unlock()
	if globalClient != nil && globalClientToken == token {
		return globalClient, nil
	}
	client, err := s.shims.NewOnePasswordClient(
		ctx,
		onepassword.WithServiceAccountToken(token),
		onepassword.WithIntegrationInfo("windsor-cli", version),
	)
	if err != nil {
		return nil, werror.Wrap(err, "failed to create 1Password client")
	}
	if client == nil {
		return nil, fmt.Errorf("failed to create 1Password client: client is nil")
	}
	globalClient = client
	globalClientToken = token
	return client, nil
}

// =============================================================================
// Interface Compliance
// =============================================================================

var _ Provider = (*OnePasswordSDKProvider)(nil)
