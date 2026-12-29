// The pull of an artifact from a registry
// It reads the credentials from the Secret of the source, and extracts the first layer into a directory.

package directory

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/partial"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Constants
// =============================================================================

// pullTimeout is the time limit of one pull.
const pullTimeout = 5 * time.Minute

// maxArtifactSize limits the extracted size of one artifact.
const maxArtifactSize = 1 << 30

// maxArchiveSize limits the size of the archive, which also has a header for each entry.
const maxArchiveSize = maxArtifactSize + 1<<28

// maxArtifactEntries limits the number of files, directories, and links in one artifact.
const maxArtifactEntries = 50_000

// dockerConfigKey is the key of the registry credentials in a Secret.
const dockerConfigKey = ".dockerconfigjson"

// =============================================================================
// Types
// =============================================================================

// layerFile is a layer whose compressed content is in a file.
type layerFile struct {
	v1.Layer
	path string
}

// Compressed opens the file.
func (l layerFile) Compressed() (io.ReadCloser, error) {
	return os.Open(l.path)
}

// loginTransport refuses to send a login to another host without TLS. A POST request can have a token in
// its body.
type loginTransport struct {
	http.RoundTripper
}

// RoundTrip sends one request.
func (t loginTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	host := request.URL.Hostname()
	local := host == "localhost" || net.ParseIP(host).IsLoopback()
	login := request.Header.Get("Authorization") != "" || request.Method == http.MethodPost
	if request.URL.Scheme != "https" && login && !local {
		return nil, errPlainHTTP
	}
	return t.RoundTripper.RoundTrip(request)
}

// dockerConfig holds the credentials for each registry.
type dockerConfig struct {
	Auths map[string]authn.AuthConfig `json:"auths"`
}

// errArtifact is an artifact that windsor cannot extract.
var errArtifact = errors.New("the artifact is not valid")

// errPlainHTTP is a login that windsor does not send.
var errPlainHTTP = errors.New("windsor does not send a registry login without TLS")

// =============================================================================
// Private Methods
// =============================================================================

// authFor returns the credentials with the longest key that covers a repository, or nil.
func (c *dockerConfig) authFor(repository name.Repository) *authn.AuthConfig {
	target := repository.RegistryStr() + "/" + repository.RepositoryStr()
	var found *authn.AuthConfig
	longest := -1
	for key, auth := range c.Auths {
		key = registryKey(key)
		if len(key) > longest && (key == target || strings.HasPrefix(target, key+"/")) {
			found, longest = &auth, len(key)
		}
	}
	return found
}

// =============================================================================
// Helpers
// =============================================================================

// readDockerConfig reads registry credentials and registers them in the masker.
func readDockerConfig(data []byte, mask *masker) (*dockerConfig, error) {
	mask.add(string(data))
	var config dockerConfig
	if err := json.Unmarshal(data, &config); err != nil {
		return nil, werror.New("its registry login does not have the format that Docker uses", "", nil)
	}
	for _, auth := range config.Auths {
		for _, value := range []string{auth.Password, auth.Auth, auth.IdentityToken, auth.RegistryToken} {
			mask.add(value)
		}
	}
	return &config, nil
}

// registryKey returns a key of the credentials as host and path. Docker Hub has several names.
func registryKey(key string) string {
	_, rest, found := strings.Cut(key, "://")
	if found {
		key = rest
	}
	key = strings.TrimRight(key, "/")
	key = strings.TrimSuffix(strings.TrimSuffix(key, "/v1"), "/v2")
	host, path, nested := strings.Cut(key, "/")
	if host == "docker.io" || host == "registry-1.docker.io" {
		host = name.DefaultRegistry
	}
	if nested {
		return host + "/" + path
	}
	return host
}

// artifactReference returns the reference of an OCI source with its digest and without its tag.
func artifactReference(url, digest string) (name.Digest, error) {
	repository, _, _ := strings.Cut(strings.TrimPrefix(url, ociScheme), "@")
	if at := strings.LastIndex(repository, ":"); at > strings.LastIndex(repository, "/") {
		repository = repository[:at]
	}
	return name.NewDigest(repository + "@" + digest)
}

// pullArtifact pulls an artifact by its digest and extracts its first layer into dir.
func pullArtifact(ctx context.Context, reference name.Digest, auth *authn.AuthConfig, dir string) error {
	ctx, cancel := context.WithTimeout(ctx, pullTimeout)
	defer cancel()
	options := []remote.Option{remote.WithContext(ctx)}
	if auth != nil {
		options = append(
			options,
			remote.WithAuth(authn.FromConfig(*auth)),
			remote.WithTransport(loginTransport{remote.DefaultTransport}),
		)
	}
	image, err := remote.Image(reference, options...)
	if err != nil {
		return err
	}
	layers, err := image.Layers()
	if err != nil {
		return err
	}
	if len(layers) == 0 {
		return werror.Errorf("%w: it has no layer", errArtifact)
	}
	path := dir + ".layer"
	defer os.Remove(path)
	if err := download(layers[0], path); err != nil {
		return err
	}
	layer, err := partial.CompressedToLayer(layerFile{layers[0], path})
	if err != nil {
		return err
	}
	content, err := layer.Uncompressed()
	if err != nil {
		return err
	}
	defer content.Close()
	return extract(io.LimitReader(content, maxArchiveSize), dir)
}

// download writes the compressed content of a layer to a file. It reads the layer to its end, because
// only then does the registry client compare the content with the digest.
func download(layer v1.Layer, path string) (err error) {
	size, err := layer.Size()
	if err != nil {
		return err
	}
	if size > maxArtifactSize {
		return werror.Errorf("%w: it has more than %d bytes", errArtifact, maxArtifactSize)
	}
	content, err := layer.Compressed()
	if err != nil {
		return err
	}
	defer content.Close()
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- temporary file
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	_, err = io.Copy(file, content)
	return err
}

// extract writes the directories and the regular files of a tar stream into dir. It refuses a path
// that leaves dir, and it ignores links and devices.
func extract(content io.Reader, dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	reader := tar.NewReader(content)
	var total int64
	for entries := 0; ; entries++ {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return werror.Errorf("%w: its first layer is not complete", errArtifact)
		}
		if errors.Is(err, tar.ErrHeader) {
			return werror.Errorf("%w: its first layer is not a tar archive", errArtifact)
		}
		if err != nil {
			return err
		}
		if entries >= maxArtifactEntries {
			return werror.Errorf("%w: it has more than %d entries", errArtifact, maxArtifactEntries)
		}
		if total += header.Size; total > maxArtifactSize {
			return werror.Errorf("%w: it has more than %d bytes", errArtifact, maxArtifactSize)
		}
		path := filepath.Clean(filepath.FromSlash(header.Name))
		if path == "." {
			continue
		}
		if !filepath.IsLocal(path) {
			return werror.Errorf("%w: it has a path that leaves its directory", errArtifact)
		}
		switch header.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(path, 0o700); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := extractFile(root, path, reader); err != nil {
				return err
			}
		}
	}
}

// extractFile writes one file of a tar stream.
func extractFile(root *os.Root, path string, content io.Reader) (err error) {
	if err := root.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	file, err := root.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	_, err = io.Copy(file, io.LimitReader(content, maxArtifactSize))
	return err
}
