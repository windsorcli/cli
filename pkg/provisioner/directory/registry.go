// The pull of an artifact from a registry
// It reads the credentials from the Secret of the source, and extracts the first layer into a directory.

package directory

import (
	"archive/tar"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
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

// dockerConfigKey is the key of the registry credentials in a Secret.
const dockerConfigKey = ".dockerconfigjson"

// =============================================================================
// Types
// =============================================================================

// dockerConfig holds the credentials for each registry.
type dockerConfig struct {
	Auths map[string]authn.AuthConfig `json:"auths"`
}

// errArtifact is an artifact that windsor cannot extract.
var errArtifact = errors.New("the artifact is not valid")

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
		return nil, werror.New("the credentials are not valid JSON", "", nil)
	}
	for key, auth := range config.Auths {
		if auth.Auth != "" && auth.Username == "" {
			decoded, err := base64.StdEncoding.DecodeString(auth.Auth)
			if err != nil {
				return nil, werror.New("the auth field of the credentials is not valid base64", "", nil)
			}
			mask.add(string(decoded))
			auth.Username, auth.Password, _ = strings.Cut(string(decoded), ":")
			config.Auths[key] = auth
		}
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
		options = append(options, remote.WithAuth(authn.FromConfig(*auth)))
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
	content, err := layers[0].Uncompressed()
	if err != nil {
		return err
	}
	defer content.Close()
	return extract(content, dir)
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
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if errors.Is(err, tar.ErrHeader) {
			return werror.Errorf("%w: its first layer is not a tar archive", errArtifact)
		}
		if err != nil {
			return err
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
			if total += header.Size; total > maxArtifactSize {
				return werror.Errorf("%w: it has more than %d bytes", errArtifact, maxArtifactSize)
			}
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
