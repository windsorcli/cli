// The HeadDigest function reads the manifest digest of an OCI reference with a HEAD request.
// It provides a digest lookup that has a time limit and reads the mirror of the context.
// A HEAD request does not download the manifest, so it does not count against the Docker Hub pull limit.
// The inventory package uses it to write digests into the BOM of windsor bundle.

package artifact

import (
	"context"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Public Methods
// =============================================================================

// HeadDigest returns the digest of the manifest or index that ref names, as "sha256:<hex>".
// The ref is "registry/repository:tag" with no oci:// prefix. When the context has a mirror for
// the registry, HeadDigest reads the mirror. It uses the Docker keychain, and tries again without
// credentials when the registry rejects them. The lookup stops when ctx ends.
func (a *ArtifactBuilder) HeadDigest(ctx context.Context, ref string) (string, error) {
	location, opts, err := a.mirrorReference(ref)
	if err != nil {
		return "", err
	}
	parsed, err := name.ParseReference(location, opts...)
	if err != nil {
		return "", werror.Wrap(err, "invalid reference %s", location)
	}
	desc, err := remote.Head(parsed, remote.WithContext(ctx), remote.WithAuthFromKeychain(authn.DefaultKeychain))
	if err != nil && IsAuthenticationError(err) {
		if anon, anonErr := remote.Head(parsed, remote.WithContext(ctx), remote.WithAuth(authn.Anonymous)); anonErr == nil {
			desc, err = anon, nil
		}
	}
	if err != nil {
		return "", werror.Wrap(err, "failed to read the digest of %s", parsed.String())
	}
	return desc.Digest.String(), nil
}
