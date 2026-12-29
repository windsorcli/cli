package airgap

import (
	"bytes"
	"context"
	"crypto"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/secure-systems-lab/go-securesystemslib/encrypted"
	"github.com/sigstore/sigstore/pkg/signature"
	"github.com/sigstore/sigstore/pkg/signature/kms"
	_ "github.com/sigstore/sigstore/pkg/signature/kms/aws"        // registers awskms://
	_ "github.com/sigstore/sigstore/pkg/signature/kms/azure"      // registers azurekms://
	_ "github.com/sigstore/sigstore/pkg/signature/kms/gcp"        // registers gcpkms://
	_ "github.com/sigstore/sigstore/pkg/signature/kms/hashivault" // registers hashivault://
	"github.com/sigstore/sigstore/pkg/signature/options"

	"github.com/windsorcli/cli/internal/werror"
)

// The Signer is the private key that signs the manifest of a bundle.
// It provides one signature function for a cosign key file and for a key in a key management service (KMS).
// It never keeps or prints the password of a key file.

// =============================================================================
// Constants
// =============================================================================

// testMessage is the text that LoadSigner signs to find a key that cannot sign.
const testMessage = "windsor signs this text to test the key"

// =============================================================================
// Types
// =============================================================================

// PasswordFunc returns the password of an encrypted key file.
type PasswordFunc func() ([]byte, error)

// Signer signs the manifest of a bundle with one private key.
type Signer struct {
	signer signature.Signer
	key    *publicKey
}

// =============================================================================
// Constructor
// =============================================================================

// LoadSigner returns the signer for key, a cosign private key file or a KMS reference such as awskms:///alias/name.
// It calls password only when the key file needs one. It signs a test message, so that a key that cannot sign
// fails before a long build.
func LoadSigner(ctx context.Context, key string, password PasswordFunc) (*Signer, error) {
	var signer signature.Signer
	var err error
	if strings.Contains(key, "://") {
		signer, err = loadKMS(ctx, key)
	} else {
		signer, err = loadKeyFile(key, password)
	}
	if err != nil {
		return nil, err
	}
	public, err := signer.PublicKey(options.WithContext(ctx))
	if err != nil {
		return nil, werror.Wrap(err, "failed to read the public key of %s", key)
	}
	checked, err := newPublicKey(public)
	if err != nil {
		return nil, err
	}
	loaded := &Signer{signer: signer, key: checked}
	if _, err := loaded.sign(ctx, []byte(testMessage)); err != nil {
		return nil, werror.Wrap(err, "failed to test the key %s", key)
	}
	return loaded, nil
}

// =============================================================================
// Public Methods
// =============================================================================

// Fingerprint returns the fingerprint of the public key.
func (s *Signer) Fingerprint() string {
	return s.key.fingerprint()
}

// =============================================================================
// Private Methods
// =============================================================================

// sign returns the signature of data. It verifies the signature with the public key before it returns it.
func (s *Signer) sign(ctx context.Context, data []byte) ([]byte, error) {
	signed, err := s.signer.SignMessage(bytes.NewReader(data), options.WithContext(ctx))
	if err != nil {
		return nil, werror.Wrap(err, "failed to sign with the key %s", s.Fingerprint())
	}
	if err := s.key.verify(signed, data); err != nil {
		return nil, werror.Wrap(err, "the key %s made a signature that is not correct", s.Fingerprint())
	}
	return signed, nil
}

// signFile returns the content of the signature file for data.
func (s *Signer) signFile(ctx context.Context, data []byte) ([]byte, error) {
	signed, err := s.sign(ctx, data)
	if err != nil {
		return nil, err
	}
	return s.key.encodeSignature(signed, data)
}

// =============================================================================
// Helpers
// =============================================================================

// loadKMS returns the signer for a KMS reference. It refuses an unknown scheme, because the library
// would run a program with the name of that scheme. The signer uses the hash that belongs to the type of its key.
func loadKMS(ctx context.Context, reference string) (signature.Signer, error) {
	known := slices.ContainsFunc(kms.SupportedProviders(), func(scheme string) bool {
		return strings.HasPrefix(reference, scheme)
	})
	if !known {
		return nil, werror.New("the key "+strconv.Quote(reference)+" has an unknown scheme",
			"Use a cosign private key file, awskms://, gcpkms://, azurekms://, or hashivault://.", nil)
	}
	signer, err := kms.Get(ctx, reference, crypto.SHA256)
	if err != nil {
		return nil, werror.Wrap(err, "failed to open the key %s", reference)
	}
	public, err := signer.PublicKey(options.WithContext(ctx))
	if err != nil {
		return nil, werror.New("windsor cannot read the key "+reference,
			"Check the name of the key and your sign-in to its service.", err)
	}
	key, err := newPublicKey(public)
	if err != nil || key.hash == crypto.SHA256 {
		return signer, err
	}
	signer, err = kms.Get(ctx, reference, key.hash)
	return signer, werror.Wrap(err, "failed to open the key %s", reference)
}

// loadKeyFile returns the signer for the cosign private key file at name.
// It tries an empty password first, because cosign can write a key with no password.
func loadKeyFile(name string, password PasswordFunc) (signature.Signer, error) {
	data, err := os.ReadFile(name) // #nosec G304 -- the user names the key file
	if errors.Is(err, fs.ErrNotExist) {
		return nil, werror.New("there is no key file at "+name, "Set --key to a cosign private key file.", nil)
	}
	if err != nil {
		return nil, werror.Wrap(err, "failed to read the key file %s", name)
	}
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "ENCRYPTED SIGSTORE PRIVATE KEY" && block.Type != "ENCRYPTED COSIGN PRIVATE KEY" {
		return nil, werror.New(name+" is not a cosign private key",
			"Make a key with cosign generate-key-pair, or convert one with cosign import-key-pair.", nil)
	}
	content, err := encrypted.Decrypt(block.Bytes, nil)
	if err != nil {
		given, passwordErr := password()
		if passwordErr != nil {
			return nil, passwordErr
		}
		if content, err = encrypted.Decrypt(block.Bytes, given); err != nil {
			return nil, werror.New("windsor cannot decrypt the key file "+name,
				"Check the password of the key.", err)
		}
	}
	private, err := x509.ParsePKCS8PrivateKey(content)
	if err != nil {
		return nil, werror.Wrap(err, "failed to read the private key in %s", name)
	}
	signer, err := signature.LoadDefaultSigner(private)
	return signer, werror.Wrap(err, "failed to use the private key in %s", name)
}
