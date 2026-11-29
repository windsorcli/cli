// The SopsProvider is the secrets provider for the "sops" vault.
// It provides values from the secrets files in the context directory, decrypted with sops.
// It decrypts the files in parallel and merges them in a fixed order.
// It refuses a conventionally plaintext file that fails to decrypt.

package secrets

import (
	"fmt"
	"maps"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Constants
// =============================================================================

const (
	secretsFileNameYaml    = "secrets.yaml"
	secretsFileNameYml     = "secrets.yml"
	secretsFileNameEncYaml = "secrets.enc.yaml" // #nosec G101 -- file name constant, not a credential
	secretsFileNameEncYml  = "secrets.enc.yml"  // #nosec G101 -- file name constant, not a credential
)

// =============================================================================
// Types
// =============================================================================

// SopsProvider implements the Provider interface using SOPS for decryption.
type SopsProvider struct {
	secrets    map[string]string
	unlocked   bool
	configPath string
	shims      *Shims
}

// =============================================================================
// Constructor
// =============================================================================

// NewSopsProvider creates a new SopsProvider instance.
func NewSopsProvider(configPath string) *SopsProvider {
	return &SopsProvider{
		secrets:    make(map[string]string),
		configPath: configPath,
		shims:      NewShims(),
	}
}

// =============================================================================
// Provider Interface
// =============================================================================

// LoadSecrets loads and decrypts secrets from all existing secrets files, including the
// conventionally-unencrypted secrets.yaml/secrets.yml names: content decides whether a file is
// SOPS-encrypted, not its name, since an operator's own SOPS file can be named either way. A
// secrets.yaml/secrets.yml that fails to decrypt is refused with a clear error naming the path
// rather than the raw sops failure, since the far more likely cause is a genuinely plaintext file
// that was never encrypted. Windsor does not ignore these names in the context .gitignore, so an
// unencrypted file stays visible to git until the operator encrypts it.
func (s *SopsProvider) LoadSecrets() error {
	if s.unlocked {
		return nil
	}

	secretsFilePaths := s.findSecretsFilePaths()
	if len(secretsFilePaths) == 0 {
		return nil
	}

	var flatten func(map[string]any, string, map[string]string)
	flatten = func(data map[string]any, prefix string, result map[string]string) {
		for key, value := range data {
			fullKey := key
			if prefix != "" {
				fullKey = prefix + "." + key
			}
			switch v := value.(type) {
			case map[string]any:
				flatten(v, fullKey, result)
			default:
				result[fullKey] = fmt.Sprintf("%v", v)
			}
		}
	}

	type fileResult struct {
		index   int
		secrets map[string]string
		err     error
	}

	results := make([]fileResult, len(secretsFilePaths))
	var wg sync.WaitGroup

	for i, secretsFilePath := range secretsFilePaths {
		wg.Add(1)
		go func(idx int, filePath string) {
			defer wg.Done()

			plaintextBytes, err := s.shims.DecryptFile(filePath, "yaml")
			if err != nil {
				if isConventionallyPlaintextName(filePath) {
					err = werror.New(fmt.Sprintf("Windsor does not load the unencrypted secrets file %s.", filePath),
						"Encrypt the file with sops and save it as secrets.enc.yaml.", err)
				} else {
					err = werror.New(fmt.Sprintf("Windsor cannot decrypt the secrets file %s: %v", filePath, err),
						fmt.Sprintf("Make sure that your sops key can decrypt the file. Run 'sops --decrypt %s' to see the full error.", filePath), err)
				}
				results[idx] = fileResult{index: idx, err: err}
				return
			}

			var sopsSecrets map[string]any
			if err := s.shims.YamlUnmarshal(plaintextBytes, &sopsSecrets); err != nil {
				results[idx] = fileResult{
					index: idx,
					err:   werror.Wrap(err, "error converting YAML to secrets map from %s", filePath),
				}
				return
			}

			fileSecrets := make(map[string]string)
			flatten(sopsSecrets, "", fileSecrets)

			results[idx] = fileResult{
				index:   idx,
				secrets: fileSecrets,
			}
		}(i, secretsFilePath)
	}

	wg.Wait()

	secretsMap := make(map[string]string)

	sort.Slice(results, func(i, j int) bool {
		return results[i].index < results[j].index
	})

	for _, result := range results {
		if result.err != nil {
			return result.err
		}
		maps.Copy(secretsMap, result.secrets)
	}

	s.secrets = secretsMap
	s.unlocked = true

	return nil
}

// Resolve fetches a SOPS secret by reference. Returns handled=true only if
// the vault is "sops" (case-insensitive).
func (s *SopsProvider) Resolve(ref SecretRef) (string, bool, error) {
	if !strings.EqualFold(ref.Vault, "sops") {
		return "", false, nil
	}

	keyPath := ref.Item
	if ref.Field != "" {
		keyPath = ref.Item + "." + ref.Field
	}

	if !s.unlocked {
		return "********", true, nil
	}

	value, ok := s.secrets[keyPath]
	if !ok {
		return "", true, werror.New(fmt.Sprintf("The SOPS secrets files have no value at %s.", keyPath),
			"Add the value to secrets.enc.yaml, or correct the item and field in the secret() call.", nil)
	}
	return value, true, nil
}

// =============================================================================
// Private Methods
// =============================================================================

// findSecretsFilePaths returns existing secrets files of any name; LoadSecrets decides encrypted
// vs. plaintext by attempting decryption, not by which of these candidate names matched.
func (s *SopsProvider) findSecretsFilePaths() []string {
	candidates := []string{
		filepath.Join(s.configPath, secretsFileNameYaml),
		filepath.Join(s.configPath, secretsFileNameYml),
		filepath.Join(s.configPath, secretsFileNameEncYaml),
		filepath.Join(s.configPath, secretsFileNameEncYml),
	}

	var existingPaths []string
	for _, path := range candidates {
		if _, err := s.shims.Stat(path); err == nil {
			existingPaths = append(existingPaths, path)
		}
	}
	return existingPaths
}

// isConventionallyPlaintextName reports whether path uses Windsor's unencrypted naming convention
// (secrets.yaml/secrets.yml), used only to pick a decrypt-failure message, never to skip decryption.
func isConventionallyPlaintextName(path string) bool {
	base := filepath.Base(path)
	return base == secretsFileNameYaml || base == secretsFileNameYml
}

// =============================================================================
// Interface Compliance
// =============================================================================

var _ Provider = (*SopsProvider)(nil)
