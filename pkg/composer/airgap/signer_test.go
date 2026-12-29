package airgap_test

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/secure-systems-lab/go-securesystemslib/encrypted"
	"github.com/sigstore/sigstore/pkg/signature/kms/fake"

	"github.com/windsorcli/cli/pkg/composer/airgap"
)

// =============================================================================
// Test Setup
// =============================================================================

// newECDSAKey returns a new key on curve.
func newECDSAKey(t *testing.T, curve elliptic.Curve) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// kmsSigner returns the signer for key, which a fake KMS holds.
func kmsSigner(t *testing.T, key crypto.Signer) *airgap.Signer {
	t.Helper()
	signer, err := airgap.LoadSigner(context.WithValue(context.Background(), fake.KmsCtxKey{}, key), "fakekms://key", nil)
	if err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}
	return signer
}

// writeKeyFile writes key as a cosign private key file with password, and returns its name.
func writeKeyFile(t *testing.T, key crypto.Signer, password string) string {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	content, err := encrypted.Encrypt(der, []byte(password))
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(t.TempDir(), "cosign.key")
	block := pem.EncodeToMemory(&pem.Block{Type: "ENCRYPTED SIGSTORE PRIVATE KEY", Bytes: content})
	writeFile(t, name, string(block))
	return name
}

// fingerprintOf returns the fingerprint of the public key of key.
func fingerprintOf(t *testing.T, key crypto.Signer) string {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(key.Public())
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(der)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

// noPassword fails the test, because the key needs no password.
func noPassword(t *testing.T) airgap.PasswordFunc {
	return func() ([]byte, error) {
		t.Error("Expected no question for a password")
		return nil, nil
	}
}

// =============================================================================
// Test Constructor
// =============================================================================

func TestLoadSigner(t *testing.T) {
	t.Run("ReadsAKeyFileWithAPassword", func(t *testing.T) {
		// Given a key file with a password
		key := newECDSAKey(t, elliptic.P256())
		name := writeKeyFile(t, key, "correct")

		// When loading it with that password
		signer, err := airgap.LoadSigner(context.Background(), name, func() ([]byte, error) { return []byte("correct"), nil })

		// Then the signer has the fingerprint of the key
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if want := fingerprintOf(t, key); signer.Fingerprint() != want {
			t.Errorf("Expected %s, got %s", want, signer.Fingerprint())
		}
	})

	t.Run("AsksNoPasswordForAKeyFileThatHasNone", func(t *testing.T) {
		// Given a key file with an empty password
		name := writeKeyFile(t, newECDSAKey(t, elliptic.P256()), "")

		// When loading it
		_, err := airgap.LoadSigner(context.Background(), name, noPassword(t))

		// Then there is no error
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
	})

	t.Run("RefusesAWrongPasswordAndDoesNotShowIt", func(t *testing.T) {
		// Given a key file with another password
		name := writeKeyFile(t, newECDSAKey(t, elliptic.P256()), "correct")

		// When loading it
		_, err := airgap.LoadSigner(context.Background(), name, func() ([]byte, error) { return []byte("hunter2"), nil })

		// Then the error names the file and not the password
		expectError(t, err, "cannot decrypt the key file "+name)
		if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("Expected no password in %v", err)
		}
	})

	t.Run("ReturnsTheErrorOfThePasswordFunction", func(t *testing.T) {
		// Given a key file with a password that nobody gives
		name := writeKeyFile(t, newECDSAKey(t, elliptic.P256()), "correct")
		refused := errors.New("no password")

		// When loading it
		_, err := airgap.LoadSigner(context.Background(), name, func() ([]byte, error) { return nil, refused })

		// Then the error is the one of the function
		if !errors.Is(err, refused) {
			t.Errorf("Expected %v, got %v", refused, err)
		}
	})

	t.Run("RefusesAFileThatIsNotACosignKey", func(t *testing.T) {
		// Given a missing file, a text, and a private key with no encryption
		der, err := x509.MarshalPKCS8PrivateKey(newECDSAKey(t, elliptic.P256()))
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		text, plain := filepath.Join(dir, "text"), filepath.Join(dir, "plain")
		writeFile(t, text, "text")
		writeFile(t, plain, string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})))

		for name, want := range map[string]string{
			filepath.Join(dir, "missing"): "there is no key file",
			dir:                           "failed to read the key file",
			text:                          "is not a cosign private key",
			plain:                         "is not a cosign private key",
		} {
			// When loading it
			_, err := airgap.LoadSigner(context.Background(), name, noPassword(t))

			// Then the error says what is wrong
			expectError(t, err, want)
		}
	})

	t.Run("RefusesAnUnknownSchemeAndRunsNoProgram", func(t *testing.T) {
		// Given a program with the name that the library runs for an unknown scheme
		dir := t.TempDir()
		marker := filepath.Join(dir, "ran")
		program := filepath.Join(dir, "sigstore-kms-otherkms")
		writeFile(t, program, "#!/bin/sh\ntouch "+marker+"\n")
		if err := os.Chmod(program, 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

		// When loading a key with that scheme
		_, err := airgap.LoadSigner(context.Background(), "otherkms://key", noPassword(t))

		// Then the error names the known schemes, and the program did not run
		expectError(t, err, "unknown scheme")
		expectRemedy(t, err, "hashivault://")
		if _, err := os.Stat(marker); err == nil {
			t.Error("Expected that the program did not run")
		}
	})

	t.Run("SendsEachKnownSchemeToItsService", func(t *testing.T) {
		// Given references that each service refuses before it opens a connection
		for _, reference := range []string{"awskms://", "gcpkms://bad", "azurekms://bad", "hashivault://bad/key/"} {
			// When loading the key
			_, err := airgap.LoadSigner(context.Background(), reference, noPassword(t))

			// Then the service gives the error
			expectError(t, err, "failed to open the key "+reference)
		}
	})

	t.Run("UsesEachUsualKeyOfAKMS", func(t *testing.T) {
		// Given keys that need different hashes
		small, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range []crypto.Signer{
			newECDSAKey(t, elliptic.P256()), newECDSAKey(t, elliptic.P384()), newECDSAKey(t, elliptic.P521()), small,
		} {
			// When signing a bundle with the key
			s := newSite(t)
			s.options.Signer = kmsSigner(t, key)
			s.mustBuild(t)

			// Then the inspection accepts the signature
			report, err := airgap.Inspect(context.Background(), s.options.Output, airgap.InspectOptions{})
			if err != nil {
				t.Fatalf("Expected no error, got %v", err)
			}
			if want := fingerprintOf(t, key); report.Key != want {
				t.Errorf("Expected %s, got %s", want, report.Key)
			}
		}
	})

	t.Run("RefusesAnUnusualKey", func(t *testing.T) {
		// Given a key of a type that a bundle cannot have
		_, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		ctx := context.WithValue(context.Background(), fake.KmsCtxKey{}, crypto.Signer(key))

		// When loading it
		_, err = airgap.LoadSigner(ctx, "fakekms://key", noPassword(t))

		// Then the error names the types that work
		expectError(t, err, "cannot use a key of this type")
		expectRemedy(t, err, "ECDSA")
	})
}
