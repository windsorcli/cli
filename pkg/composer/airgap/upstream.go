package airgap

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"slices"
	"strings"

	v1 "github.com/google/go-containerregistry/pkg/v1"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer/inventory"
	"github.com/windsorcli/cli/pkg/composer/signers"
)

// The upstream is the check of the signatures that image publishers make.
// It provides one result for each image. It reads signatures from the image registry
// or from the repository that a signer list names.

// =============================================================================
// Constants
// =============================================================================

const (
	// SignatureVerified means that windsor verified the signature of the publisher.
	SignatureVerified SignatureStatus = "verified"

	// SignatureNone means that a signer list says that the publisher does not sign the image.
	SignatureNone SignatureStatus = "unsigned"

	// SignatureUnlisted means that no signer list has the image.
	SignatureUnlisted SignatureStatus = "unlisted"
)

const (
	// simpleSigningType is the media type of a signature layer in the simple signing format.
	simpleSigningType = "application/vnd.dev.cosign.simplesigning.v1+json"

	// sigstoreBundleType is the start of the media type of each version of the Sigstore bundle.
	sigstoreBundleType = "application/vnd.dev.sigstore.bundle"

	// maxSignatures is the number of signature layers, and of Sigstore bundles, that windsor reads for one image.
	maxSignatures = 100

	// maxReferrers is the number of manifests that windsor reads to find the Sigstore bundles of one image.
	maxReferrers = 1000

	// maxUpstreamSize is the size of the largest signature that windsor reads. A usual one has 10 kB.
	maxUpstreamSize = 4 << 20

	// maxRefusalLength is the number of characters that windsor prints of the reason why an image fails the check.
	maxRefusalLength = 4000
)

// =============================================================================
// Types
// =============================================================================

// SignatureStatus is the result of the signature check of one image.
type SignatureStatus string

// Signature is the result of the signature check of one image, and the signer when windsor verified it.
// Blueprint is the blueprint whose signer list has the rule. Key is the fingerprint of a public key.
type Signature struct {
	Status    SignatureStatus `json:"status"`
	Identity  string          `json:"identity,omitempty"`
	Issuer    string          `json:"issuer,omitempty"`
	Key       string          `json:"key,omitempty"`
	Blueprint string          `json:"blueprint,omitempty"`
}

// upstream checks the images of one build.
type upstream struct {
	remote   *remoteSource
	lists    signers.Lists
	verifier *signers.Verifier
}

// =============================================================================
// Constructor
// =============================================================================

// newUpstream reads the signer lists of result. It fails for an invalid list or for two different signers for
// one image. The build then stops before it copies an image.
func newUpstream(remote *remoteSource, result *inventory.Result, trusted signers.TrustedRoot) (*upstream, error) {
	lists, err := signers.Read(result.Signers)
	if err != nil {
		return nil, err
	}
	for _, entry := range result.Inventory.Artifacts {
		if entry.Kind != inventory.KindImage {
			continue
		}
		if _, err := lists.Find(entry.Reference); err != nil {
			return nil, err
		}
	}
	return &upstream{remote: remote, lists: lists, verifier: signers.NewVerifier(trusted)}, nil
}

// =============================================================================
// Private Methods
// =============================================================================

// check returns the result for the image with digest in repository. It fails when the image must have a signature
// and has none by the expected signer. The error has the repository that windsor read, which can be a mirror.
func (u *upstream) check(ctx context.Context, repository, digest string) (*Signature, error) {
	rule, err := u.lists.Find(repository)
	if err != nil {
		return nil, err
	}
	if rule == nil {
		return &Signature{Status: SignatureUnlisted}, nil
	}
	if rule.Unsigned() {
		return &Signature{Status: SignatureNone, Blueprint: rule.Blueprint}, nil
	}
	source := repository
	if rule.Signatures != "" {
		source = rule.Signatures
	}
	location, err := u.remote.parseDigest(source, digest)
	if err != nil {
		return nil, err
	}
	signer, err := u.verifier.Verify(ctx, rule, digest, u.candidates(ctx, source, digest))
	if err != nil {
		return nil, werror.Wrap(safeCauseUpTo(err, maxRefusalLength),
			"the signer list of blueprint %q expects %s, and windsor looked in %s",
			rule.Blueprint, rule, location.Context().Name())
	}
	return &Signature{
		Status: SignatureVerified, Identity: signer.Identity, Issuer: signer.Issuer, Key: signer.Key,
		Blueprint: rule.Blueprint,
	}, nil
}

// candidates returns each possible signature of digest in repository. It reads the signature tag first,
// and then the manifests that refer to digest.
func (u *upstream) candidates(ctx context.Context, repository, digest string) iter.Seq2[signers.Candidate, error] {
	return func(yield func(signers.Candidate, error) bool) {
		if u.layers(ctx, repository, digest, yield) {
			u.bundles(ctx, repository, digest, yield)
		}
	}
}

// layers gives yield each layer of the signature tag of digest. It returns false when the caller must stop.
func (u *upstream) layers(
	ctx context.Context, repository, digest string, yield func(signers.Candidate, error) bool,
) bool {
	data, err := u.remote.optionalManifest(ctx, repository+":"+strings.Replace(digest, ":", "-", 1)+".sig")
	if err != nil {
		return yieldError(yield, err)
	}
	if data == nil {
		return true
	}
	var manifest v1.Manifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return yieldError(yield, werror.Wrap(err, "failed to parse a signature manifest"))
	}
	if len(manifest.Layers) > maxSignatures {
		return yieldError(yield, werror.Errorf("a signature manifest has more than %d layers", maxSignatures))
	}
	for _, layer := range manifest.Layers {
		if layer.MediaType != simpleSigningType {
			continue
		}
		payload, err := u.read(ctx, repository, layer)
		if err != nil {
			return yieldError(yield, err)
		}
		if !yield(signers.Candidate{Payload: payload, Annotations: layer.Annotations}, nil) {
			return false
		}
	}
	return true
}

// bundles gives yield each Sigstore bundle that refers to digest. The type in the list of referrers can be
// incorrect, so it reads each manifest in the list that has no annotation of another kind of statement.
func (u *upstream) bundles(
	ctx context.Context, repository, digest string, yield func(signers.Candidate, error) bool,
) bool {
	referrers, err := u.remote.referrers(ctx, repository, digest)
	if err != nil {
		return yieldError(yield, err)
	}
	manifests, bundles := 0, 0
	for _, referrer := range referrers {
		if !signers.IsSignature(referrer.Annotations) {
			continue
		}
		if manifests++; manifests > maxReferrers {
			return yieldError(yield, werror.Errorf("%s has more than %d manifests for the image", repository, maxReferrers))
		}
		layers, err := u.bundleLayers(ctx, repository, referrer.Digest.String())
		if err != nil {
			return yieldError(yield, err)
		}
		if bundles += len(layers); bundles > maxSignatures {
			return yieldError(yield, werror.Errorf("%s has more than %d signatures of the image", repository, maxSignatures))
		}
		for _, layer := range layers {
			content, err := u.read(ctx, repository, layer)
			if err != nil {
				return yieldError(yield, err)
			}
			if !yield(signers.Candidate{Bundle: content}, nil) {
				return false
			}
		}
	}
	return true
}

// bundleLayers returns the Sigstore bundles in the manifest with digest. Anyone who can write to the repository can
// refer to an image, so a manifest that is missing, invalid, or of another kind has no bundles.
func (u *upstream) bundleLayers(ctx context.Context, repository, digest string) ([]v1.Descriptor, error) {
	data, err := u.remote.optionalManifest(ctx, repository+"@"+digest)
	if err != nil {
		return nil, err
	}
	var manifest v1.Manifest
	if json.Unmarshal(data, &manifest) != nil || !signers.IsSignature(manifest.Annotations) {
		return nil, nil
	}
	return slices.DeleteFunc(manifest.Layers, func(layer v1.Descriptor) bool {
		return !strings.HasPrefix(string(layer.MediaType), sigstoreBundleType)
	}), nil
}

// read returns the content of layer, and fails when it is too large.
func (u *upstream) read(ctx context.Context, repository string, layer v1.Descriptor) ([]byte, error) {
	reader, err := u.remote.blob(ctx, repository, layer.Digest.String())
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	data, tooLarge, err := readAtMost(reader, maxUpstreamSize)
	if err != nil {
		return nil, werror.Wrap(err, "failed to read a signature in %s", repository)
	}
	if tooLarge {
		return nil, werror.Errorf("a signature in %s is larger than %d bytes", repository, maxUpstreamSize)
	}
	return data, nil
}

// signatures returns the number of images for each result of the signature check.
func (m Manifest) signatures() []string {
	totals := make(map[SignatureStatus]int)
	for _, a := range m.Artifacts {
		if a.Signature != nil {
			totals[a.Signature.Status]++
		}
	}
	var counts []string
	for _, part := range []struct {
		status SignatureStatus
		text   string
	}{
		{SignatureVerified, "verified"},
		{SignatureNone, "not signed by the publisher"},
		{SignatureUnlisted, "with no signer listed"},
	} {
		if totals[part.status] > 0 {
			counts = append(counts, fmt.Sprintf("%d %s", totals[part.status], part.text))
		}
	}
	return counts
}

// =============================================================================
// Helpers
// =============================================================================

// yieldError gives err to yield, and returns false.
func yieldError(yield func(signers.Candidate, error) bool, err error) bool {
	yield(signers.Candidate{}, err)
	return false
}
