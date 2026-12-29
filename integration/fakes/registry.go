// The registry is an OCI registry in the memory of the test, with a switch for its failures.

package fakes

import (
	"archive/tar"
	"bytes"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
)

// =============================================================================
// Types
// =============================================================================

// File is one entry of a test artifact.
type File struct {
	Name, Content string
}

// Registry is an OCI registry at Host. After the first artifact, Status and Password control its answers.
type Registry struct {
	Host string

	status   atomic.Int64
	password atomic.Pointer[string]
	pulls    atomic.Int64
	swapped  atomic.Pointer[swap]
}

// swap is the content that the registry serves in place of the blob that has the digest.
type swap struct {
	digest  string
	content []byte
}

// =============================================================================
// Constructor
// =============================================================================

// NewRegistry starts an empty registry. The test stops it.
func NewRegistry(t *testing.T) *Registry {
	t.Helper()
	r := &Registry{}
	store := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if status := r.status.Load(); status != 0 {
			w.WriteHeader(int(status))
			return
		}
		if password := r.password.Load(); password != nil {
			if _, given, _ := request.BasicAuth(); given != *password {
				w.Header().Set("WWW-Authenticate", `Basic realm="fake"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		}
		if request.Method == http.MethodGet && strings.Contains(request.URL.Path, "/manifests/") {
			r.pulls.Add(1)
		}
		if other := r.swapped.Load(); other != nil && strings.HasSuffix(request.URL.Path, "/blobs/"+other.digest) {
			_, _ = w.Write(other.content)
			return
		}
		store.ServeHTTP(w, request)
	}))
	t.Cleanup(server.Close)
	r.Host = strings.TrimPrefix(server.URL, "http://")
	return r
}

// =============================================================================
// Public Methods
// =============================================================================

// Push stores an artifact with one layer that has the files, and returns its digest.
func (r *Registry) Push(t *testing.T, repository string, files ...File) string {
	t.Helper()
	var content bytes.Buffer
	archive := tar.NewWriter(&content)
	for _, file := range files {
		header := &tar.Header{Name: file.Name, Mode: 0o644, Size: int64(len(file.Content)), Typeflag: tar.TypeReg}
		if err := archive.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if _, err := archive.Write([]byte(file.Content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return r.PushLayer(t, repository, content.Bytes())
}

// PushLayer stores an artifact that has the given content as its only layer, and returns its digest.
// An artifact with no content has no layer.
func (r *Registry) PushLayer(t *testing.T, repository string, content []byte) string {
	t.Helper()
	var image v1.Image = empty.Image
	if len(content) > 0 {
		layer, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(slices.Clone(content))), nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if image, err = mutate.AppendLayers(empty.Image, layer); err != nil {
			t.Fatal(err)
		}
	}
	reference, err := name.NewTag(r.Host + "/" + repository + ":v1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(reference, image); err != nil {
		t.Fatal(err)
	}
	digest, err := image.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return digest.String()
}

// Answer makes the registry answer each request with an HTTP status. Zero stops this.
func (r *Registry) Answer(status int) {
	r.status.Store(int64(status))
}

// Swap makes the registry serve other content for the blob that has the digest.
func (r *Registry) Swap(digest string, content []byte) {
	r.swapped.Store(&swap{digest, content})
}

// Protect makes the registry ask for a password.
func (r *Registry) Protect(password string) {
	r.password.Store(&password)
}

// Pulls returns the number of manifests that clients read.
func (r *Registry) Pulls() int {
	return int(r.pulls.Load())
}
