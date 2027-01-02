// The RegistryClient is the client for each OCI registry that the CLI reads or writes.
// It provides the login from the Docker keychain, the private CAs, and a retry of a read without credentials.
// It reads from a mirror only when the settings that its caller gives have mirrors.
// A write always goes to the registry that its reference names.

package artifact

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/evaluator"
)

// =============================================================================
// Types
// =============================================================================

// RegistryClient reads and writes OCI registries. It is safe for concurrent calls.
type RegistryClient struct {
	shims    *Shims
	settings func() (config.RegistrySettings, error)

	mu         sync.Mutex
	transport  http.RoundTripper
	trustedCAs string
}

// =============================================================================
// Constructor
// =============================================================================

// NewRegistryClient returns a RegistryClient that calls settings before each request.
// The settings of a context can load after the client is created.
// With nil settings, the client uses no mirror and trusts only the system CAs.
func NewRegistryClient(settings func() (config.RegistrySettings, error)) *RegistryClient {
	client := &RegistryClient{shims: NewShims(), settings: settings}
	if settings == nil {
		client.UseSettings(config.RegistrySettings{})
	}
	return client
}

// =============================================================================
// Public Methods
// =============================================================================

// UseSettings makes the client use settings for each later request. Call it before the first request.
func (c *RegistryClient) UseSettings(settings config.RegistrySettings) {
	c.settings = func() (config.RegistrySettings, error) { return settings, nil }
}

// ReadReference returns the reference that a read of ref uses. It is on the mirror of the registry of ref,
// if the settings have one. ref is registry/repository:tag or registry/repository@digest, without oci://.
func (c *RegistryClient) ReadReference(ref string) (name.Reference, error) {
	location, opts, err := c.mirror(ref)
	if err != nil {
		return nil, err
	}
	parsed, err := c.shims.ParseReference(location, opts...)
	if err != nil {
		return nil, werror.Wrap(err, "failed to parse reference %s", location)
	}
	return parsed, nil
}

// ListTags returns the tags of repository, which is registry/repository without oci://.
// It reads the mirror of the registry, if the settings have one.
func (c *RegistryClient) ListTags(repository string) ([]string, error) {
	location, opts, err := c.mirror(repository)
	if err != nil {
		return nil, err
	}
	repo, err := c.shims.NewRepository(location, opts...)
	if err != nil {
		return nil, werror.Wrap(err, "invalid repository %q", repository)
	}
	tags, _, err := readRegistry(c, func(opts ...remote.Option) ([]string, error) {
		return c.shims.RemoteList(repo, opts...)
	})
	return tags, err
}

// Image returns the image at ref. The boolean result is true when the registry rejected the keychain
// credentials and the read passed without credentials.
func (c *RegistryClient) Image(ref name.Reference) (v1.Image, bool, error) {
	return readRegistry(c, func(opts ...remote.Option) (v1.Image, error) {
		return c.shims.RemoteImage(ref, opts...)
	})
}

// Get returns the descriptor and the content of the manifest at ref.
// Each later download from the descriptor also uses ctx.
func (c *RegistryClient) Get(ctx context.Context, ref name.Reference) (*remote.Descriptor, error) {
	desc, _, err := readRegistry(c, func(opts ...remote.Option) (*remote.Descriptor, error) {
		return c.shims.RemoteGet(ref, append(opts, remote.WithContext(ctx))...)
	})
	return desc, err
}

// Head returns the descriptor of the manifest at ref and does not download the manifest.
func (c *RegistryClient) Head(ctx context.Context, ref name.Reference) (*v1.Descriptor, error) {
	desc, _, err := readRegistry(c, func(opts ...remote.Option) (*v1.Descriptor, error) {
		return c.shims.RemoteHead(ref, append(opts, remote.WithContext(ctx))...)
	})
	return desc, err
}

// WriteLayer uploads layer to repo. It does not try again without credentials.
func (c *RegistryClient) WriteLayer(repo name.Repository, layer v1.Layer) error {
	opts, err := c.requestOptions(remote.WithAuthFromKeychain(authn.DefaultKeychain))
	if err != nil {
		return err
	}
	return c.shims.RemoteWriteLayer(repo, layer, opts...)
}

// Write uploads img to ref. It tries again with a backoff after a temporary error.
// It does not try again without credentials, so an artifact is never pushed without the login of the user.
func (c *RegistryClient) Write(ref name.Reference, img v1.Image) error {
	backoff := remote.Backoff{Duration: 1.0, Factor: 3.0, Jitter: 0.1, Steps: 5}
	opts, err := c.requestOptions(
		remote.WithAuthFromKeychain(authn.DefaultKeychain), remote.WithRetryBackoff(backoff))
	if err != nil {
		return err
	}
	return c.shims.RemoteWrite(ref, img, opts...)
}

// Transport returns the transport that trusts the private CAs of the settings, and the default one without them.
// Use it for a download from a chart repository, which is not an OCI registry.
func (c *RegistryClient) Transport() (http.RoundTripper, error) {
	settings, err := c.settings()
	if err != nil {
		return nil, err
	}
	if len(settings.TrustedCAs) == 0 {
		return remote.DefaultTransport, nil
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	trustedCAs := strings.Join(settings.TrustedCAs, "\n")
	if c.transport == nil || c.trustedCAs != trustedCAs {
		transport, err := newTrustTransport(settings.TrustedCAs)
		if err != nil {
			return nil, err
		}
		c.transport, c.trustedCAs = transport, trustedCAs
	}
	return c.transport, nil
}

// =============================================================================
// Private Methods
// =============================================================================

// mirror returns ref, or its place on the mirror of its registry when the settings have one.
// ref has no oci:// prefix. An http mirror adds name.Insecure to the options.
func (c *RegistryClient) mirror(ref string) (string, []name.Option, error) {
	settings, err := c.settings()
	if err != nil {
		return "", nil, err
	}
	location, insecure := readLocation(ref, settings.Mirrors)
	if insecure {
		return location, []name.Option{name.Insecure}, nil
	}
	return location, nil, nil
}

// requestOptions returns opts and, when the settings have private CAs, the option that trusts them.
// It keeps the transport until the CAs change, so the requests share their connections.
func (c *RegistryClient) requestOptions(opts ...remote.Option) ([]remote.Option, error) {
	transport, err := c.Transport()
	if err != nil {
		return nil, err
	}
	if transport == remote.DefaultTransport {
		return opts, nil
	}
	return append(opts, remote.WithTransport(transport)), nil
}

// =============================================================================
// Helpers
// =============================================================================

// readLocation returns ref, or its place on the mirror of its registry when mirrors has one.
// ref has no oci:// prefix. The boolean result is true when the mirror uses http.
func readLocation(ref string, mirrors config.Mirrors) (string, bool) {
	url, insecure := mirrors.OCIURL("oci://" + ref)
	return strings.TrimPrefix(url, "oci://"), insecure
}

// readRegistry runs read with the keychain credentials and the private CAs of c. If the registry rejects
// the credentials, it runs read again without credentials, because the keychain can hold an old token for
// a public artifact. The boolean result reports a successful retry.
// If the retry also fails, it returns the first error.
func readRegistry[T any](c *RegistryClient, read func(opts ...remote.Option) (T, error)) (T, bool, error) {
	var none T
	opts, err := c.requestOptions(remote.WithAuthFromKeychain(authn.DefaultKeychain))
	if err != nil {
		return none, false, err
	}
	result, err := read(opts...)
	if err == nil || !IsAuthenticationError(err) {
		return result, false, err
	}
	opts, optsErr := c.requestOptions(remote.WithAuth(authn.Anonymous))
	if optsErr != nil {
		return none, false, optsErr
	}
	if anonymous, anonErr := read(opts...); anonErr == nil {
		return anonymous, true, nil
	}
	return result, false, err
}

// newTrustTransport returns a transport that trusts the system CAs and each PEM certificate in trustedCAs.
// It skips an entry that is an expression, because the CLI does not evaluate this setting.
// It returns an error for any other entry with no certificate.
func newTrustTransport(trustedCAs []string) (http.RoundTripper, error) {
	pool, err := x509.SystemCertPool()
	if err != nil {
		return nil, werror.Wrap(err, "failed to read the system CA certificates")
	}
	for i, ca := range trustedCAs {
		if !evaluator.ContainsExpression(ca) && !pool.AppendCertsFromPEM([]byte(ca)) {
			return nil, werror.New(
				"Entry "+strconv.Itoa(i+1)+" of pki.trusted_cas has no PEM certificate.",
				"Set each entry to a PEM-encoded root certificate.",
				nil,
			)
		}
	}
	trust := remote.DefaultTransport.(*http.Transport).Clone()
	trust.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	return trust, nil
}

// IsAuthenticationError reports whether err comes from a registry authentication or authorization failure.
// It looks for a go-containerregistry *transport.Error with HTTP 401 or 403, or an UNAUTHORIZED or DENIED code.
// It uses errors.As, so a werror.Wrap frame or a fmt.Errorf %w wrap does not hide the error.
// The push command uses it to tell the user to run `docker login`.
func IsAuthenticationError(err error) bool {
	if err == nil {
		return false
	}
	var tErr *transport.Error
	if !errors.As(err, &tErr) {
		return false
	}
	if tErr.StatusCode == http.StatusUnauthorized || tErr.StatusCode == http.StatusForbidden {
		return true
	}
	for _, d := range tErr.Errors {
		if d.Code == transport.UnauthorizedErrorCode || d.Code == transport.DeniedErrorCode {
			return true
		}
	}
	return false
}
