package airgap_test

import (
	"bytes"
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/google/go-containerregistry/pkg/v1/validate"
	"github.com/windsorcli/cli/pkg/composer/airgap"
	"github.com/windsorcli/cli/pkg/composer/artifact"
	"github.com/windsorcli/cli/pkg/composer/inventory"
)

// =============================================================================
// Test Setup
// =============================================================================

// testRegistry is a local registry. It fails the next blobFailures downloads of a blob after 10 bytes.
type testRegistry struct {
	t            *testing.T
	host         string
	blobFailures atomic.Int32
}

func setupRegistry(t *testing.T) *testRegistry {
	t.Helper()
	r := &testRegistry{t: t}
	backend := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && strings.Contains(req.URL.Path, "/blobs/") && r.blobFailures.Add(-1) >= 0 {
			_, _ = w.Write([]byte("incomplete"))
			w.(http.Flusher).Flush()
			return
		}
		backend.ServeHTTP(w, req)
	}))
	t.Cleanup(server.Close)
	r.host = strings.TrimPrefix(server.URL, "http://")
	return r
}

func (r *testRegistry) tag(repository, tag string) name.Tag {
	r.t.Helper()
	ref, err := name.NewTag(r.host + "/" + repository + ":" + tag)
	must(r.t, err)
	return ref
}

// pushImage pushes an image for the CPU type and returns its digest.
func (r *testRegistry) pushImage(repository, tag, architecture string) string {
	r.t.Helper()
	image := newImage(r.t, architecture)
	must(r.t, remote.Write(r.tag(repository, tag), image))
	return digestOf(r.t, image)
}

// pushIndex pushes an index with an image for each CPU type. It returns the digest of the index and of each image.
func (r *testRegistry) pushIndex(repository, tag string, architectures ...string) (string, map[string]string) {
	r.t.Helper()
	digests := make(map[string]string)
	index := mutate.IndexMediaType(empty.Index, types.OCIImageIndex)
	for _, architecture := range architectures {
		image := newImage(r.t, architecture)
		digests[architecture] = digestOf(r.t, image)
		index = mutate.AppendManifests(index, mutate.IndexAddendum{
			Add:        image,
			Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: architecture}},
		})
	}
	must(r.t, remote.WriteIndex(r.tag(repository, tag), index))
	return digestOf(r.t, index), digests
}

func (r *testRegistry) image(repository, tag, digest string) inventory.Entry {
	return inventory.Entry{
		Kind: inventory.KindImage, Transport: inventory.TransportOCI,
		Reference: r.host + "/" + repository, Version: tag, Digest: digest,
	}
}

// requestFor returns a request for amd64 with the images.
func requestFor(t *testing.T, images []inventory.Entry) airgap.LayoutRequest {
	t.Helper()
	return airgap.LayoutRequest{
		Inventory:    &inventory.Result{Inventory: inventory.Inventory{Artifacts: images}},
		Directory:    filepath.Join(t.TempDir(), "oci"),
		Architecture: "amd64",
	}
}

func save(request airgap.LayoutRequest) ([]airgap.Artifact, error) {
	writer := airgap.NewLayoutWriter(artifact.NewRegistryClient(nil))
	writer.RetryDelay = time.Millisecond
	return writer.Save(context.Background(), request)
}

// =============================================================================
// Test Constructor
// =============================================================================

func TestNewLayoutWriter(t *testing.T) {
	t.Run("PanicsWithNoRegistry", func(t *testing.T) {
		// Given no registry client
		defer func() {
			// Then the constructor panics
			if recover() == nil {
				t.Error("expected a panic")
			}
		}()

		// When a writer is created
		airgap.NewLayoutWriter(nil)
	})
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestLayoutWriter_Save(t *testing.T) {
	t.Run("SavesEachImageForOneCPUType", func(t *testing.T) {
		// Given two indexes, an image of one CPU type, and a chart
		r := setupRegistry(t)
		index, children := r.pushIndex("app", "1.0", "arm64", "amd64")
		single := r.pushImage("single", "2.0", "amd64")
		tagged, taggedChildren := r.pushIndex("tagged", "3.0", "amd64", "arm64")
		request := requestFor(t, []inventory.Entry{
			r.image("app", "1.0", index), r.image("single", "2.0", single), r.image("tagged", "3.0", ""),
			{Kind: inventory.KindChart, Transport: inventory.TransportHTTP, Reference: "https://127.0.0.1:1", Name: "chart"},
		})

		// When the layout is saved
		artifacts, err := save(request)

		// Then the layout has each amd64 image by digest, and the result has the original digest of each index
		must(t, err)
		wants := []struct{ digest, original string }{
			{children["amd64"], index}, {single, ""}, {taggedChildren["amd64"], tagged},
		}
		if len(artifacts) != len(wants) {
			t.Fatalf("expected %d images, got %+v", len(wants), artifacts)
		}
		for i, want := range wants {
			if got := artifacts[i]; got.Digest != want.digest || got.OriginalDigest != want.original {
				t.Errorf("expected %+v, got %+v", want, got)
			}
			must(t, validate.Image(savedImage(t, request.Directory, want.digest)))
		}
	})

	t.Run("WritesTheNameOfEachArtifactToTheIndex", func(t *testing.T) {
		// Given a digest of an index, a tag that now names another image, and an image with no tag
		r := setupRegistry(t)
		pinned, children := r.pushIndex("app", "1.0", "amd64")
		tagged := r.pushImage("app", "1.0", "amd64")
		other := r.pushImage("other", "1.0", "amd64")
		request := requestFor(t, []inventory.Entry{
			r.image("app", "1.0", ""), r.image("app", "1.0", pinned), r.image("other", "", other),
		})

		// When the layout is saved
		_, err := save(request)

		// Then each image has its own name, with the digest in the layout when the entry has a digest
		must(t, err)
		var names []string
		for _, descriptor := range savedIndex(t, request.Directory).Manifests {
			names = append(names, descriptor.Annotations["org.opencontainers.image.ref.name"], descriptor.Digest.String())
		}
		child := children["amd64"]
		want := strings.Join([]string{
			r.host + "/app:1.0", tagged, r.host + "/app:1.0@" + child, child, r.host + "/other@" + other, other,
		}, " ")
		if got := strings.Join(names, " "); got != want {
			t.Errorf("expected %q, got %q", want, got)
		}
	})

	t.Run("FailsWhenAnImageHasNoCPUType", func(t *testing.T) {
		r := setupRegistry(t)
		r.pushIndex("index", "1.0", "arm64", "s390x")
		r.pushImage("single", "1.0", "arm64")
		for _, repository := range []string{"index", "single"} {
			// Given an image with no content for amd64
			request := requestFor(t, []inventory.Entry{r.image(repository, "1.0", "")})

			// When the layout is saved
			_, err := save(request)

			// Then the error names the image and the CPU type
			if err == nil || !strings.Contains(err.Error(), "/"+repository+":1.0") ||
				!strings.Contains(err.Error(), "linux/amd64") {
				t.Errorf("expected an error for %s, got %v", repository, err)
			}
			assertMissing(t, request.Directory)
		}
	})

	t.Run("FailsWhenAnImageIsForAnotherOperatingSystem", func(t *testing.T) {
		// Given one image for Windows
		r := setupRegistry(t)
		image, err := mutate.ConfigFile(empty.Image, &v1.ConfigFile{OS: "windows", Architecture: "amd64"})
		must(t, err)
		must(t, remote.Write(r.tag("app", "1.0"), image))

		// When the layout is saved
		_, err = save(requestFor(t, []inventory.Entry{r.image("app", "1.0", "")}))

		// Then the error names the platform
		if err == nil || !strings.Contains(err.Error(), "linux/amd64") {
			t.Errorf("expected an error about the platform, got %v", err)
		}
	})

	t.Run("FailsWithNoCPUType", func(t *testing.T) {
		// Given a request with no CPU type
		request := requestFor(t, nil)
		request.Architecture = ""

		// When the layout is saved
		_, err := save(request)

		// Then it returns an error
		if err == nil || !strings.Contains(err.Error(), "CPU type is not set") {
			t.Errorf("expected an error about the CPU type, got %v", err)
		}
	})

	t.Run("FailsWhenTheDirectoryIsNotEmpty", func(t *testing.T) {
		// Given a directory with a file
		request := requestFor(t, nil)
		request.Directory = writeFile(t, "keep.txt", "keep")

		// When the layout is saved
		_, err := save(request)

		// Then it fails and the file stays
		if err == nil || !strings.Contains(err.Error(), "is not empty") {
			t.Errorf("expected an error about the directory, got %v", err)
		}
		if data, err := os.ReadFile(filepath.Join(request.Directory, "keep.txt")); err != nil || string(data) != "keep" {
			t.Errorf("expected the file to stay, got %q and %v", data, err)
		}
	})

	t.Run("TriesAgainAfterAnIncompleteDownload", func(t *testing.T) {
		// Given a registry that breaks the first downloads
		r := setupRegistry(t)
		_, children := r.pushIndex("app", "1.0", "amd64")
		r.pushImage("single", "1.0", "amd64")
		request := requestFor(t, []inventory.Entry{r.image("app", "1.0", ""), r.image("single", "1.0", "")})
		r.blobFailures.Store(8)

		// When the layout is saved
		_, err := save(request)

		// Then each file of the layout has the content that its name gives
		must(t, err)
		must(t, validate.Image(savedImage(t, request.Directory, children["amd64"])))
		assertComplete(t, request.Directory)
	})

	t.Run("RemovesTheDirectoryWhenADownloadFails", func(t *testing.T) {
		// Given a registry that breaks each download of a layer
		r := setupRegistry(t)
		r.pushIndex("app", "1.0", "amd64")
		request := requestFor(t, []inventory.Entry{r.image("app", "1.0", "")})
		r.blobFailures.Store(1000)

		// When the layout is saved
		_, err := save(request)

		// Then the error names the image and not a cancelled request, and the directory is gone
		if err == nil || !strings.Contains(err.Error(), "failed to save the image") ||
			strings.Contains(err.Error(), "context canceled") {
			t.Errorf("expected an error that names the image, got %v", err)
		}
		assertMissing(t, request.Directory)
	})
}

// =============================================================================
// Test Helpers
// =============================================================================

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func assertMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("expected no %s, got %v", path, err)
	}
}

// assertComplete checks that the content of each blob in the layout has the digest in its name.
func assertComplete(t *testing.T, directory string) {
	t.Helper()
	blobs := filepath.Join(directory, "blobs", "sha256")
	files, err := os.ReadDir(blobs)
	must(t, err)
	for _, file := range files {
		data, err := os.ReadFile(filepath.Join(blobs, file.Name()))
		must(t, err)
		if digest, _, err := v1.SHA256(bytes.NewReader(data)); err != nil || digest.Hex != file.Name() {
			t.Errorf("expected the content of %s, got %s and %v", file.Name(), digest, err)
		}
	}
}

// writeFile writes content to file under a new directory, and returns that directory.
func writeFile(t *testing.T, file, content string) string {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, filepath.FromSlash(file))
	must(t, os.MkdirAll(filepath.Dir(path), 0o755))
	must(t, os.WriteFile(path, []byte(content), 0o600))
	return root
}

func newImage(t *testing.T, architecture string) v1.Image {
	t.Helper()
	image, err := random.Image(256, 2)
	must(t, err)
	config, err := image.ConfigFile()
	must(t, err)
	config = config.DeepCopy()
	config.OS, config.Architecture = "linux", architecture
	image, err = mutate.ConfigFile(image, config)
	must(t, err)
	return image
}

func digestOf(t *testing.T, content interface{ Digest() (v1.Hash, error) }) string {
	t.Helper()
	digest, err := content.Digest()
	must(t, err)
	return digest.String()
}

func savedIndex(t *testing.T, directory string) *v1.IndexManifest {
	t.Helper()
	index, err := layout.ImageIndexFromPath(directory)
	must(t, err)
	manifest, err := index.IndexManifest()
	must(t, err)
	return manifest
}

func savedImage(t *testing.T, directory, digest string) v1.Image {
	t.Helper()
	index, err := layout.ImageIndexFromPath(directory)
	must(t, err)
	hash, err := v1.NewHash(digest)
	must(t, err)
	image, err := index.Image(hash)
	must(t, err)
	return image
}
