package signers

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"iter"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	bundlev1 "github.com/sigstore/protobuf-specs/gen/pb-go/bundle/v1"
	commonv1 "github.com/sigstore/protobuf-specs/gen/pb-go/common/v1"
	rekorv1 "github.com/sigstore/protobuf-specs/gen/pb-go/rekor/v1"
	"github.com/sigstore/sigstore-go/pkg/bundle"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/tuf"
	"github.com/sigstore/sigstore-go/pkg/verify"
	"github.com/sigstore/sigstore/pkg/httpretry"
	"github.com/sigstore/sigstore/pkg/signature"
	"github.com/theupdateframework/go-tuf/v2/metadata/fetcher"

	"github.com/windsorcli/cli/internal/werror"
)

// The Verifier is the check of image signatures against a rule.
// It provides the signer that a valid signature names, and reads the Sigstore trusted root once.

// =============================================================================
// Constants
// =============================================================================

const (
	// SignatureAnnotation holds the signature of a layer in the simple signing format, in base64.
	SignatureAnnotation = "dev.cosignproject.cosign/signature"

	// certificateAnnotation holds the certificate of a keyless signature, in PEM format.
	certificateAnnotation = "dev.sigstore.cosign/certificate"

	// logAnnotation holds the transparency log entry of a signature.
	logAnnotation = "dev.sigstore.cosign/bundle"

	// predicateAnnotation holds the type of the statement in a Sigstore bundle.
	predicateAnnotation = "dev.sigstore.bundle.predicateType"

	// signaturePredicate is the type of a statement that is an image signature. Another type is an attestation.
	signaturePredicate = "https://sigstore.dev/cosign/sign/v1"

	// layerBundleType is the version of the Sigstore bundle that has no inclusion proof, as in a layer annotation.
	layerBundleType = "application/vnd.dev.sigstore.bundle+json;version=0.1"
)

const (
	// maxCauses is the number of different causes that the error of an image has.
	maxCauses = 5

	// maxCauseLength is the number of characters of one cause.
	maxCauseLength = 500

	// responseTimeout is the time that the server of the trusted root has to start its answer.
	responseTimeout = 30 * time.Second
)

// =============================================================================
// Types
// =============================================================================

// Candidate is one possible signature of an image. Bundle is a Sigstore bundle. When Bundle is empty,
// Payload and Annotations are a layer in the simple signing format.
type Candidate struct {
	Bundle      []byte
	Payload     []byte
	Annotations map[string]string
}

// Signer is the signer that a valid signature names. Key is the fingerprint of a public key.
type Signer struct {
	Identity string
	Issuer   string
	Key      string
}

// Refusal is the error for an image with no signature by the expected signer. Verify returns it only after it read
// each signature of the image, so a registry or a trusted root that does not answer gives another error.
type Refusal struct {
	reason string
}

// TrustedRoot returns the certificate authorities and the logs that keyless signatures use.
type TrustedRoot func(context.Context) (root.TrustedMaterial, error)

// Verifier checks signatures. It reads the trusted root only when a rule needs it.
type Verifier struct {
	fetch   TrustedRoot
	mu      sync.Mutex
	trusted root.TrustedMaterial
}

// payload is the content of a layer in the simple signing format.
type payload struct {
	Critical struct {
		Image struct {
			Digest string `json:"docker-manifest-digest"`
		} `json:"image"`
	} `json:"critical"`
}

// causes holds the different reasons why no signature of an image is acceptable. A registry can send many signatures
// with a long text in each, so it keeps the first maxCauses and shortens them.
type causes []string

// rootFetcher downloads the files of the trusted root, and stops when ctx ends.
type rootFetcher struct {
	ctx      context.Context
	download *fetcher.DefaultFetcher
}

// logEntry is the content of the transparency log annotation.
type logEntry struct {
	SignedEntryTimestamp []byte
	Payload              struct {
		Body           []byte `json:"body"`
		IntegratedTime int64  `json:"integratedTime"`
		LogIndex       int64  `json:"logIndex"`
		LogID          string `json:"logID"`
	}
}

// =============================================================================
// Constructor
// =============================================================================

// NewVerifier returns a Verifier that gets the trusted root from fetch.
func NewVerifier(fetch TrustedRoot) *Verifier {
	return &Verifier{fetch: fetch}
}

// =============================================================================
// Public Methods
// =============================================================================

// Verify returns the signer of the image with digest when one candidate is a valid signature by the signer of rule.
// It reads no candidate after that one. An error of candidates or of the trusted root stops the check.
// The error for an image has the signer or the fault of the signatures before it. It is a Refusal when windsor read
// each candidate and none is acceptable.
func (v *Verifier) Verify(
	ctx context.Context, rule *Rule, digest string, candidates iter.Seq2[Candidate, error],
) (*Signer, error) {
	if rule.key == nil {
		if _, err := v.trustedRoot(ctx); err != nil {
			return nil, err
		}
	}
	var others, failed causes
	for candidate, err := range candidates {
		if err != nil {
			return nil, refusal(others, failed, err)
		}
		signer, isSignature, err := v.check(ctx, rule, digest, candidate)
		switch {
		case !isSignature && err == nil:
			continue
		case err != nil:
			failed.add(err.Error())
		case rule.accepts(signer):
			return signer, nil
		default:
			others.add(signer.String())
		}
	}
	return nil, refusal(others, failed, ctx.Err())
}

// DownloadFile returns the content of the file at url, and fails when it has more than limit bytes.
func (f *rootFetcher) DownloadFile(url string, limit int64, _ time.Duration) ([]byte, error) {
	return f.download.DownloadFileContext(f.ctx, url, limit)
}

// Error returns the reason why the image has no acceptable signature.
func (r *Refusal) Error() string {
	return r.reason
}

// String describes the signer.
func (s *Signer) String() string {
	if s.Key != "" {
		return "key " + s.Key
	}
	return fmt.Sprintf("%q from issuer %q", s.Identity, s.Issuer)
}

// =============================================================================
// Private Methods
// =============================================================================

// check verifies one candidate, and returns the signer that it names. The result is false for an attestation.
func (v *Verifier) check(ctx context.Context, rule *Rule, digest string, c Candidate) (*Signer, bool, error) {
	if len(c.Bundle) > 0 {
		return v.checkBundle(ctx, rule, digest, c.Bundle)
	}
	signer, err := v.checkLayer(ctx, rule, digest, c)
	return signer, true, err
}

// checkBundle verifies a Sigstore bundle that signs a statement about the image.
func (v *Verifier) checkBundle(ctx context.Context, rule *Rule, digest string, data []byte) (*Signer, bool, error) {
	entity := new(bundle.Bundle)
	if err := entity.UnmarshalJSON(data); err != nil {
		return nil, true, werror.Wrap(err, "failed to read a Sigstore bundle")
	}
	content, err := entity.SignatureContent()
	if err != nil {
		return nil, true, werror.Wrap(err, "failed to read a Sigstore bundle")
	}
	envelope := content.EnvelopeContent()
	if envelope == nil {
		return nil, true, werror.Errorf("the Sigstore bundle has no statement")
	}
	statement, err := envelope.Statement()
	if err != nil {
		return nil, true, werror.Wrap(err, "failed to read the statement of a Sigstore bundle")
	}
	if statement.GetPredicateType() != signaturePredicate {
		return nil, false, nil
	}
	sum, err := hex.DecodeString(strings.TrimPrefix(digest, "sha256:"))
	if err != nil {
		return nil, true, werror.Wrap(err, "%s is not a SHA-256 digest", digest)
	}
	signer, err := v.verifyEntity(ctx, rule, entity, verify.WithArtifactDigest("sha256", sum))
	return signer, true, err
}

// checkLayer verifies a layer in the simple signing format, and compares the digest that it signs with digest.
func (v *Verifier) checkLayer(ctx context.Context, rule *Rule, digest string, c Candidate) (*Signer, error) {
	signed, err := base64.StdEncoding.DecodeString(c.Annotations[SignatureAnnotation])
	if err != nil {
		return nil, werror.Wrap(err, "failed to read a signature")
	}
	signer := &Signer{}
	if rule.key != nil {
		verifier, err := signature.LoadVerifier(rule.key, rule.hash)
		if err != nil {
			return nil, werror.Wrap(err, "failed to load the key")
		}
		if err := verifier.VerifySignature(bytes.NewReader(signed), bytes.NewReader(c.Payload)); err != nil {
			return nil, werror.Wrap(err, "the signature is not from %s", rule)
		}
		signer.Key = Fingerprint(rule.key)
	} else {
		entity, err := layerBundle(c, signed)
		if err != nil {
			return nil, err
		}
		signer, err = v.verifyEntity(ctx, rule, entity, verify.WithArtifact(bytes.NewReader(c.Payload)))
		if err != nil {
			return nil, err
		}
	}
	var content payload
	if err := json.Unmarshal(c.Payload, &content); err != nil {
		return nil, werror.Wrap(err, "failed to read the signed content")
	}
	if content.Critical.Image.Digest != digest {
		return nil, werror.Errorf(
			"the signature is for %q, and the image has digest %s", content.Critical.Image.Digest, digest)
	}
	return signer, nil
}

// verifyEntity verifies entity with the key of rule, or with the trusted root for a keyless rule.
// It does not compare the identity with rule.
func (v *Verifier) verifyEntity(
	ctx context.Context, rule *Rule, entity verify.SignedEntity, artifact verify.ArtifactPolicyOption,
) (*Signer, error) {
	if rule.key != nil {
		return verifyWithKey(rule, entity, artifact)
	}
	trusted, err := v.trustedRoot(ctx)
	if err != nil {
		return nil, err
	}
	verifier, err := verify.NewVerifier(trusted, verify.WithSignedCertificateTimestamps(1),
		verify.WithTransparencyLog(1), verify.WithObserverTimestamps(1))
	if err != nil {
		return nil, werror.Wrap(err, "failed to prepare the signature check")
	}
	result, err := verifier.Verify(entity, verify.NewPolicy(artifact, verify.WithoutIdentitiesUnsafe()))
	if err != nil {
		return nil, werror.Wrap(err, "the signature is not valid")
	}
	if result.Signature == nil || result.Signature.Certificate == nil {
		return nil, werror.Errorf("the signature has no certificate")
	}
	certificate := result.Signature.Certificate
	return &Signer{Identity: certificate.SubjectAlternativeName, Issuer: certificate.Issuer}, nil
}

// trustedRoot returns the trusted root, and reads it on the first call. It reads it again after an error.
func (v *Verifier) trustedRoot(ctx context.Context) (root.TrustedMaterial, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.trusted != nil {
		return v.trusted, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	trusted, err := v.fetch(ctx)
	if err != nil {
		return nil, werror.New("windsor cannot read the Sigstore trusted root",
			"Make sure that this computer can reach "+tuf.DefaultMirror+".", err)
	}
	v.trusted = trusted
	return trusted, nil
}

// add adds text when it is a new cause and the list is not full.
func (c *causes) add(text string) {
	if runes := []rune(text); len(runes) > maxCauseLength {
		text = string(runes[:maxCauseLength]) + "..."
	}
	if len(*c) < maxCauses && !slices.Contains(*c, text) {
		*c = append(*c, text)
	}
}

// accepts reports whether signer is the signer that the rule expects.
func (r *Rule) accepts(signer *Signer) bool {
	if r.key != nil {
		return signer.Key == Fingerprint(r.key)
	}
	if signer.Identity == "" || signer.Issuer != r.Issuer {
		return false
	}
	if r.pattern != nil {
		return r.pattern.MatchString(signer.Identity)
	}
	return r.Identity != "" && signer.Identity == r.Identity
}

// =============================================================================
// Helpers
// =============================================================================

// PublicRoot reads the trusted root of the public Sigstore service. It writes no file.
func PublicRoot(ctx context.Context) (root.TrustedMaterial, error) {
	download, err := newRootFetcher(ctx)
	if err != nil {
		return nil, werror.Wrap(err, "failed to download the trusted root")
	}
	trusted, err := root.FetchTrustedRootWithOptions(tuf.DefaultOptions().WithDisableLocalCache().WithFetcher(download))
	if err != nil {
		return nil, werror.Wrap(err, "failed to download the trusted root")
	}
	return trusted, nil
}

// IsSignature reports whether a manifest with annotations can hold an image signature. It is false for a manifest
// that names another type of statement, such as an SBOM.
func IsSignature(annotations map[string]string) bool {
	predicate := annotations[predicateAnnotation]
	return predicate == "" || predicate == signaturePredicate
}

// newRootFetcher returns a fetcher that stops when ctx ends or when the server gives no answer in responseTimeout.
func newRootFetcher(ctx context.Context) (*rootFetcher, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = responseTimeout
	download := fetcher.NewDefaultFetcher()
	if err := download.SetTransport(httpretry.NewTransport(transport)); err != nil {
		return nil, err
	}
	return &rootFetcher{ctx: ctx, download: download}, nil
}

// refusal returns the error for an image with no acceptable signature. It has the other signers, the faults of the
// signatures, and unread, which is the error that stopped the check or nil.
func refusal(others, failed causes, unread error) error {
	var parts []string
	if len(others) > 0 {
		parts = append(parts, "the image has a different signer: "+strings.Join(others, ", "))
	}
	if len(failed) > 0 {
		subject := "no signature of the image is valid: "
		if len(others) > 0 {
			subject = "another signature is not valid: "
		}
		parts = append(parts, subject+strings.Join(failed, ", "))
	}
	text := strings.Join(parts, "; ")
	switch {
	case unread != nil && text != "":
		return werror.Errorf("%s; windsor did not read each signature: %w", text, unread)
	case unread != nil:
		return unread
	case text != "":
		return &Refusal{reason: text}
	}
	return &Refusal{reason: "the image has no signature"}
}

// verifyWithKey verifies entity with the key of rule. A key has no certificate that a log entry must date.
func verifyWithKey(rule *Rule, entity verify.SignedEntity, artifact verify.ArtifactPolicyOption) (*Signer, error) {
	key, err := signature.LoadVerifier(rule.key, rule.hash)
	if err != nil {
		return nil, werror.Wrap(err, "failed to load the key")
	}
	material := root.NewTrustedPublicKeyMaterial(func(string) (root.TimeConstrainedVerifier, error) {
		return root.NewExpiringKey(key, time.Time{}, time.Time{}), nil
	})
	verifier, err := verify.NewVerifier(material, verify.WithNoObserverTimestamps())
	if err != nil {
		return nil, werror.Wrap(err, "failed to prepare the signature check")
	}
	if _, err := verifier.Verify(entity, verify.NewPolicy(artifact, verify.WithKey())); err != nil {
		return nil, werror.Wrap(err, "the signature is not from %s", rule)
	}
	return &Signer{Key: Fingerprint(rule.key)}, nil
}

// layerBundle returns the keyless signature of a layer as a Sigstore bundle.
func layerBundle(c Candidate, signed []byte) (*bundle.Bundle, error) {
	block, _ := pem.Decode([]byte(c.Annotations[certificateAnnotation]))
	if block == nil {
		return nil, werror.Errorf("the signature has no certificate")
	}
	if c.Annotations[logAnnotation] == "" {
		return nil, werror.Errorf("the signature has no transparency log entry")
	}
	entry, err := transparencyEntry([]byte(c.Annotations[logAnnotation]))
	if err != nil {
		return nil, werror.Wrap(err, "failed to read the transparency log entry")
	}
	sum := sha256.Sum256(c.Payload)
	entity, err := bundle.NewBundle(&bundlev1.Bundle{
		MediaType: layerBundleType,
		VerificationMaterial: &bundlev1.VerificationMaterial{
			Content: &bundlev1.VerificationMaterial_X509CertificateChain{
				X509CertificateChain: &commonv1.X509CertificateChain{
					Certificates: []*commonv1.X509Certificate{{RawBytes: block.Bytes}},
				},
			},
			TlogEntries: []*rekorv1.TransparencyLogEntry{entry},
		},
		Content: &bundlev1.Bundle_MessageSignature{MessageSignature: &commonv1.MessageSignature{
			MessageDigest: &commonv1.HashOutput{Algorithm: commonv1.HashAlgorithm_SHA2_256, Digest: sum[:]},
			Signature:     signed,
		}},
	})
	return entity, werror.Wrap(err, "failed to read a signature")
}

// transparencyEntry returns the log entry in data as a Sigstore bundle holds it.
func transparencyEntry(data []byte) (*rekorv1.TransparencyLogEntry, error) {
	var entry logEntry
	if err := json.Unmarshal(data, &entry); err != nil {
		return nil, err
	}
	logID, err := hex.DecodeString(entry.Payload.LogID)
	if err != nil {
		return nil, err
	}
	var kind struct {
		Kind    string `json:"kind"`
		Version string `json:"apiVersion"`
	}
	if err := json.Unmarshal(entry.Payload.Body, &kind); err != nil {
		return nil, err
	}
	return &rekorv1.TransparencyLogEntry{
		LogIndex:          entry.Payload.LogIndex,
		LogId:             &commonv1.LogId{KeyId: logID},
		KindVersion:       &rekorv1.KindVersion{Kind: kind.Kind, Version: kind.Version},
		IntegratedTime:    entry.Payload.IntegratedTime,
		InclusionPromise:  &rekorv1.InclusionPromise{SignedEntryTimestamp: entry.SignedEntryTimestamp},
		CanonicalizedBody: entry.Payload.Body,
	}, nil
}
