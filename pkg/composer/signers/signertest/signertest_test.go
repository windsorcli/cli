package signertest_test

import (
	"context"
	"crypto"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/windsorcli/cli/pkg/composer/signers"
	"github.com/windsorcli/cli/pkg/composer/signers/signertest"
)

// The Sigstore test suite covers the signing service for tests.
// It provides one check that the verifier accepts each kind of signature that the service makes.

// =============================================================================
// Test Public Methods
// =============================================================================

func TestSigstore(t *testing.T) {
	t.Run("MakesSignaturesThatTheVerifierAccepts", func(t *testing.T) {
		// Given a signature of each kind
		const identity, issuer = "ci@example.com", "https://issuer.example.com"
		digest := "sha256:" + strings.Repeat("a1", 32)
		sigstore, key := signertest.New(t), signertest.NewKey(t)
		keyless := "identity: " + identity + ", issuer: '" + issuer + "'"
		withKey := "key: " + strconv.Quote(signertest.PublicKey(t, key))

		for name, signed := range map[string]struct {
			fields    string
			candidate signers.Candidate
		}{
			"Layer":     {keyless, sigstore.Layer(t, identity, issuer, digest)},
			"Bundle":    {keyless, sigstore.Bundle(t, identity, issuer, digest, signertest.SignPredicate)},
			"KeyLayer":  {withKey, signertest.KeyLayer(t, key, crypto.SHA256, digest)},
			"KeyBundle": {withKey, signertest.KeyBundle(t, key, digest)},
		} {
			path := filepath.Join(t.TempDir(), signers.FileName)
			content := "signers: [{prefix: example.com/app, " + signed.fields + "}]"
			if err := os.WriteFile(path, []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
			lists, err := signers.Read([]signers.File{{Blueprint: "local", Path: path}})
			if err != nil {
				t.Fatal(err)
			}
			rule, err := lists.Find("example.com/app")
			if err != nil {
				t.Fatal(err)
			}

			// When the verifier checks it against the trusted root of the service
			_, err = signers.NewVerifier(sigstore.TrustedRoot).Verify(context.Background(), rule, digest,
				func(yield func(signers.Candidate, error) bool) { yield(signed.candidate, nil) })

			// Then the verifier accepts it
			if err != nil {
				t.Errorf("%s: expected no error, got %v", name, err)
			}
		}
	})
}
