package airgap

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	bundlev1 "github.com/sigstore/protobuf-specs/gen/pb-go/bundle/v1"
	commonv1 "github.com/sigstore/protobuf-specs/gen/pb-go/common/v1"
	"github.com/sigstore/sigstore/pkg/cryptoutils"
	"github.com/sigstore/sigstore/pkg/signature"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/windsorcli/cli/internal/werror"
)

// The signature code reads and writes the signature of a bundle and the public key that checks it.
// It provides a Sigstore bundle that cosign verify-blob accepts, and one fixed form of each file.
// A file in another form is an error. One change stays valid: a person with no key can turn an ECDSA signature (r, s)
// into (r, n-s), which proves the same manifest and key.

// =============================================================================
// Constants
// =============================================================================

// SignatureName is the path of the signature of the manifest in a bundle.
const SignatureName = "bundle.sigstore.json"

// PublicKeyName is the path of the public key in a bundle. The key is only a hint, and its fingerprint decides trust.
const PublicKeyName = "cosign.pub"

// signatureMediaType is the media type of a Sigstore bundle.
const signatureMediaType = "application/vnd.dev.sigstore.bundle.v0.3+json"

// fingerprintPrefix is the start of each key fingerprint.
const fingerprintPrefix = "SHA256:"

// =============================================================================
// Types
// =============================================================================

// publicKey is a public key with its encoded forms and the hash of its signatures.
type publicKey struct {
	verifier  signature.Verifier
	sum       [sha256.Size]byte
	pem       []byte
	hash      crypto.Hash
	protoHash commonv1.HashAlgorithm
}

// =============================================================================
// Constructor
// =============================================================================

// newPublicKey returns the public key for key, which must be an ECDSA or an RSA key of a usual size.
func newPublicKey(key crypto.PublicKey) (*publicKey, error) {
	switch key.(type) {
	case *ecdsa.PublicKey, *rsa.PublicKey:
	default:
		return nil, unsupportedKeyError(nil)
	}
	details, err := signature.GetDefaultAlgorithmDetails(key)
	if err != nil {
		return nil, unsupportedKeyError(err)
	}
	verifier, err := signature.LoadDefaultVerifier(key)
	if err != nil {
		return nil, unsupportedKeyError(err)
	}
	der, err := cryptoutils.MarshalPublicKeyToDER(key)
	if err != nil {
		return nil, werror.Wrap(err, "failed to encode the public key")
	}
	return &publicKey{
		verifier: verifier, sum: sha256.Sum256(der), pem: cryptoutils.PEMEncode(cryptoutils.PublicKeyPEMType, der),
		hash: details.GetHashType(), protoHash: details.GetProtoHashType(),
	}, nil
}

// =============================================================================
// Private Methods
// =============================================================================

// fingerprint returns SHA256: and the unpadded base64 SHA-256 digest of the DER form of the key.
func (k *publicKey) fingerprint() string {
	return fingerprintPrefix + base64.RawStdEncoding.EncodeToString(k.sum[:])
}

// hint returns the name of the key in a Sigstore bundle, in the form that cosign writes.
func (k *publicKey) hint() string {
	return base64.StdEncoding.EncodeToString(k.sum[:])
}

// digest returns the digest of data with the hash of the key.
func (k *publicKey) digest(data []byte) []byte {
	hash := k.hash.New()
	hash.Write(data)
	return hash.Sum(nil)
}

// verify fails when signed is not the signature of data by the key.
func (k *publicKey) verify(signed, data []byte) error {
	return k.verifier.VerifySignature(bytes.NewReader(signed), bytes.NewReader(data))
}

// encodeSignature returns the content of the signature file for signed, the signature of data.
// It sets the spaces of the JSON itself, because the spaces that protojson writes depend on the build of windsor.
func (k *publicKey) encodeSignature(signed, data []byte) ([]byte, error) {
	encoded, err := protojson.Marshal(&bundlev1.Bundle{
		MediaType: signatureMediaType,
		VerificationMaterial: &bundlev1.VerificationMaterial{
			Content: &bundlev1.VerificationMaterial_PublicKey{
				PublicKey: &commonv1.PublicKeyIdentifier{Hint: k.hint()},
			},
		},
		Content: &bundlev1.Bundle_MessageSignature{MessageSignature: &commonv1.MessageSignature{
			MessageDigest: &commonv1.HashOutput{Algorithm: k.protoHash, Digest: k.digest(data)},
			Signature:     signed,
		}},
	})
	if err != nil {
		return nil, werror.Wrap(err, "failed to encode %s", SignatureName)
	}
	var indented bytes.Buffer
	if err := json.Indent(&indented, encoded, "", "  "); err != nil {
		return nil, werror.Wrap(err, "failed to encode %s", SignatureName)
	}
	return append(indented.Bytes(), '\n'), nil
}

// checkSignature fails when file is not the signature file of data by the key.
func (k *publicKey) checkSignature(file, data []byte) error {
	var parsed bundlev1.Bundle
	if err := protojson.Unmarshal(file, &parsed); err != nil {
		return signatureError(SignatureName+" is not a signature that windsor can read", err)
	}
	if parsed.GetVerificationMaterial().GetPublicKey().GetHint() != k.hint() {
		return signatureError(SignatureName+" does not name the key in "+PublicKeyName, nil)
	}
	message := parsed.GetMessageSignature()
	if !bytes.Equal(message.GetMessageDigest().GetDigest(), k.digest(data)) {
		return signatureError(ManifestName+" is not the file that "+SignatureName+" signs", nil)
	}
	if err := k.verify(message.GetSignature(), data); err != nil {
		return signatureError("the signature of "+ManifestName+" in "+SignatureName+" is wrong", err)
	}
	expected, err := k.encodeSignature(message.GetSignature(), data)
	if err != nil {
		return err
	}
	if !bytes.Equal(file, expected) {
		return signatureError(SignatureName+" is not in the form that windsor writes", nil)
	}
	return nil
}

// =============================================================================
// Helpers
// =============================================================================

// parsePublicKey returns the key in data, the content of the public key file.
func parsePublicKey(data []byte) (*publicKey, error) {
	parsed, err := cryptoutils.UnmarshalPEMToPublicKey(data)
	if err != nil {
		return nil, signatureError(PublicKeyName+" is not a public key", err)
	}
	key, err := newPublicKey(parsed)
	if err != nil {
		return nil, signatureError(PublicKeyName+" has a key that windsor cannot use", err)
	}
	if !bytes.Equal(data, key.pem) {
		return nil, signatureError(PublicKeyName+" is not in the form that windsor writes", nil)
	}
	return key, nil
}

// checkFingerprint fails when text is not a key fingerprint.
func checkFingerprint(text string) error {
	encoded, found := strings.CutPrefix(text, fingerprintPrefix)
	sum, err := base64.RawStdEncoding.Strict().DecodeString(encoded)
	if !found || err != nil || len(sum) != sha256.Size {
		return werror.New(strconv.Quote(text)+" is not the fingerprint of a key",
			fmt.Sprintf("Copy the fingerprint from the trust sheet. It starts with %s and has %d more characters.",
				fingerprintPrefix, base64.RawStdEncoding.EncodedLen(sha256.Size)), nil)
	}
	return nil
}

// signatureError returns the error for a signature that does not prove the source of the bundle.
// The cause can have text from the bundle.
func signatureError(message string, cause error) error {
	return werror.New(message, "Do not use this bundle. Get a new copy from the person who built it.", safeCause(cause))
}

// unsupportedKeyError returns the error for a key type that a bundle cannot have.
func unsupportedKeyError(cause error) error {
	return werror.New("windsor cannot use a key of this type",
		"Use an ECDSA key (P-256, P-384 or P-521) or an RSA key (2048, 3072 or 4096 bits).", cause)
}
