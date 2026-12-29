package airgap_test

import (
	"path/filepath"
	"testing"

	"github.com/windsorcli/cli/pkg/composer/airgap"
)

// =============================================================================
// Test Setup
// =============================================================================

// firstKey and secondKey are fingerprints of no real key.
const (
	firstKey  = "SHA256:47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU"
	secondKey = "SHA256:LPJNul+wow4m6DsqxbninhsWHlwfp0JecwQzYpOLmCQ"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestReadTrustedKey(t *testing.T) {
	t.Run("ReturnsNothingWhenTheContextHasNoKey", func(t *testing.T) {
		// Given an empty context and a context that does not exist
		dir := t.TempDir()
		for _, directory := range []string{dir, filepath.Join(dir, "missing")} {
			// When reading the key
			got, err := airgap.ReadTrustedKey(directory)

			// Then there is no key and no error
			if got != "" || err != nil {
				t.Errorf("Expected no key and no error, got %q and %v", got, err)
			}
		}
	})

	t.Run("RefusesATextThatIsNotAFingerprint", func(t *testing.T) {
		contents := []string{
			"", "SHA256:short", firstKey[len("SHA256:"):], firstKey + "=", firstKey + "\n" + secondKey,
		}
		for _, content := range contents {
			// Given a file with that text
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, airgap.TrustedKeyName), content)

			// When reading the key
			_, err := airgap.ReadTrustedKey(dir)

			// Then the error names the file
			expectError(t, err, airgap.TrustedKeyName, "is not the fingerprint of a key")
		}
	})
}

func TestWriteTrustedKey(t *testing.T) {
	t.Run("RecordsTheKeyThatReadTrustedKeyReturns", func(t *testing.T) {
		// Given a context
		dir := t.TempDir()

		// When writing the same key two times
		for range 2 {
			if err := airgap.WriteTrustedKey(dir, firstKey); err != nil {
				t.Fatalf("Expected no error, got %v", err)
			}
		}

		// Then the context has the key
		if got, err := airgap.ReadTrustedKey(dir); got != firstKey || err != nil {
			t.Errorf("Expected %s, got %q and %v", firstKey, got, err)
		}
	})

	t.Run("KeepsTheKeyWhenAnotherOneComes", func(t *testing.T) {
		// Given a context with a key
		dir := t.TempDir()
		if err := airgap.WriteTrustedKey(dir, firstKey); err != nil {
			t.Fatal(err)
		}

		// When writing another key
		err := airgap.WriteTrustedKey(dir, secondKey)

		// Then the error has both keys, and the first key stays
		expectError(t, err, firstKey, secondKey)
		if got, _ := airgap.ReadTrustedKey(dir); got != firstKey {
			t.Errorf("Expected %s, got %s", firstKey, got)
		}
	})

	t.Run("RefusesAWrongKeyAndAMissingContext", func(t *testing.T) {
		// Given an empty context
		dir := t.TempDir()

		// When writing a text, and a key to a directory that does not exist
		textErr := airgap.WriteTrustedKey(dir, "key")
		missingErr := airgap.WriteTrustedKey(filepath.Join(dir, "missing"), firstKey)

		// Then both fail
		expectError(t, textErr, "is not the fingerprint of a key")
		expectError(t, missingErr, "failed to write")
	})
}
