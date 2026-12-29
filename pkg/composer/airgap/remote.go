package airgap

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer/artifact"
	"github.com/windsorcli/cli/pkg/runtime/config"
)

// The remoteSource reads manifests, blobs, and files from the sources that the context names.
// It provides access through the registry mirrors of the context, with the credentials of the user first
// and with no credentials when the registry refuses them.

// =============================================================================
// Constants
// =============================================================================

// responseTimeout is the time that an HTTP server has to start its answer. The transfer itself has no limit.
const responseTimeout = 30 * time.Second

// =============================================================================
// Types
// =============================================================================

// remoteSource holds one registry client for each kind of access, and the HTTP client for files.
type remoteSource struct {
	mirrors config.Mirrors
	client  *http.Client
	mu      sync.Mutex
	pullers map[bool]*remote.Puller
}

// =============================================================================
// Constructor
// =============================================================================

// newRemoteSource returns a source that reads through mirrors. Its client does not decompress a file that a server
// sends with gzip encoding, because the digest is for the file as published.
func newRemoteSource(mirrors config.Mirrors) *remoteSource {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = responseTimeout
	transport.DisableCompression = true
	return &remoteSource{
		mirrors: mirrors,
		client:  &http.Client{Transport: transport},
		pullers: make(map[bool]*remote.Puller),
	}
}

// =============================================================================
// Private Methods
// =============================================================================

// manifest returns the content of the manifest that ref names by tag or by digest.
func (r *remoteSource) manifest(ctx context.Context, ref string) ([]byte, error) {
	parsed, err := r.parse(ref)
	if err != nil {
		return nil, err
	}
	var data []byte
	err = r.withRetry(func(puller *remote.Puller) error {
		descriptor, err := puller.Get(ctx, parsed)
		if err == nil {
			data = descriptor.Manifest
		}
		return err
	})
	if err != nil {
		return nil, werror.Wrap(err, "failed to read %s", ref)
	}
	return data, nil
}

// blob opens the blob with digest in repository.
func (r *remoteSource) blob(ctx context.Context, repository, digest string) (io.ReadCloser, error) {
	parsed, err := r.parse(repository + "@" + digest)
	if err != nil {
		return nil, err
	}
	reference, ok := parsed.(name.Digest)
	if !ok {
		return nil, werror.Errorf("%s is not a digest", digest)
	}
	var reader io.ReadCloser
	err = r.withRetry(func(puller *remote.Puller) error {
		layer, err := puller.Layer(ctx, reference)
		if err == nil {
			reader, err = layer.Compressed()
		}
		return err
	})
	if err != nil {
		return nil, werror.Wrap(err, "failed to read %s@%s", repository, digest)
	}
	return reader, nil
}

// file opens the file at url.
func (r *remoteSource) file(ctx context.Context, url string) (io.ReadCloser, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, werror.Wrap(err, "failed to read %s", url)
	}
	response, err := r.client.Do(request)
	if err != nil {
		return nil, werror.Wrap(err, "failed to download %s", url)
	}
	if response.StatusCode != http.StatusOK {
		_ = response.Body.Close()
		return nil, werror.Errorf("failed to download %s: the server returned %s", url, response.Status)
	}
	return response.Body, nil
}

// fileBytes returns the content of the file at url, and fails when it has more than limit bytes.
func (r *remoteSource) fileBytes(ctx context.Context, url string, limit int64) ([]byte, error) {
	reader, err := r.file(ctx, url)
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, werror.Wrap(err, "failed to download %s", url)
	}
	if int64(len(data)) > limit {
		return nil, werror.Errorf("%s is larger than %d bytes", url, limit)
	}
	return data, nil
}

// parse returns the reference that the mirrors of the context give for ref.
func (r *remoteSource) parse(ref string) (name.Reference, error) {
	url, insecure := r.mirrors.OCIURL("oci://" + ref)
	var options []name.Option
	if insecure {
		options = append(options, name.Insecure)
	}
	parsed, err := name.ParseReference(strings.TrimPrefix(url, "oci://"), options...)
	if err != nil {
		return nil, werror.Wrap(err, "%s is not a valid reference", ref)
	}
	return parsed, nil
}

// withRetry runs read with the credentials of the user, and again with none when the registry refuses them.
// When both fail, it returns the first error.
func (r *remoteSource) withRetry(read func(*remote.Puller) error) error {
	err := r.withPuller(false, read)
	if err == nil || !artifact.IsAuthenticationError(err) {
		return err
	}
	if r.withPuller(true, read) == nil {
		return nil
	}
	return err
}

// withPuller runs read with the shared client for the kind of access. It drops the client after an error,
// because a client keeps the result of a failed handshake.
func (r *remoteSource) withPuller(anonymous bool, read func(*remote.Puller) error) error {
	r.mu.Lock()
	puller := r.pullers[anonymous]
	if puller == nil {
		auth := remote.WithAuthFromKeychain(authn.DefaultKeychain)
		if anonymous {
			auth = remote.WithAuth(authn.Anonymous)
		}
		var err error
		if puller, err = remote.NewPuller(auth); err != nil {
			r.mu.Unlock()
			return werror.Wrap(err, "failed to create a registry client")
		}
		r.pullers[anonymous] = puller
	}
	r.mu.Unlock()
	err := read(puller)
	if err != nil {
		r.mu.Lock()
		if r.pullers[anonymous] == puller {
			delete(r.pullers, anonymous)
		}
		r.mu.Unlock()
	}
	return err
}

// =============================================================================
// Helpers
// =============================================================================

// openBytes returns an open function for data.
func openBytes(data []byte) func(context.Context) (io.ReadCloser, error) {
	return func(context.Context) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(data)), nil
	}
}
