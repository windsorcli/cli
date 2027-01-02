package airgap_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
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
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/google/go-containerregistry/pkg/v1/validate"
	"github.com/windsorcli/cli/pkg/composer/airgap"
	"github.com/windsorcli/cli/pkg/composer/artifact"
	"github.com/windsorcli/cli/pkg/composer/inventory"
)

// =============================================================================
// Test Setup
// =============================================================================

const blueprintConfigType = types.MediaType("application/vnd.windsorcli.blueprint.v1+json")

// testRegistry is a local registry. It fails the next blobFailures downloads of a blob after 10 bytes.
// When brokenBlob is set, only a download of that digest fails.
type testRegistry struct {
	t            *testing.T
	host         string
	brokenBlob   string
	blobFailures atomic.Int32
}

func setupRegistry(t *testing.T) *testRegistry {
	t.Helper()
	r := &testRegistry{t: t}
	backend := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && strings.Contains(req.URL.Path, "/blobs/") &&
			strings.HasSuffix(req.URL.Path, r.brokenBlob) && r.blobFailures.Add(-1) >= 0 {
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

// pushBlueprint pushes a blueprint that holds content in one file, and returns its digest.
func (r *testRegistry) pushBlueprint(repository, tag, file, content string) string {
	r.t.Helper()
	return r.pushLayer(repository, tag, archiveOf(r.t, file, content))
}

func (r *testRegistry) pushLayer(repository, tag string, layer []byte) string {
	r.t.Helper()
	image, err := mutate.AppendLayers(empty.Image, static.NewLayer(layer, types.DockerLayer))
	must(r.t, err)
	image = mutate.ConfigMediaType(mutate.MediaType(image, types.OCIManifestSchema1), blueprintConfigType)
	image = mutate.Annotations(image, map[string]string{"org.opencontainers.image.version": tag}).(v1.Image)
	must(r.t, remote.Write(r.tag(repository, tag), image))
	return digestOf(r.t, image)
}

func (r *testRegistry) entry(kind inventory.Kind, repository, tag, digest string) inventory.Entry {
	return inventory.Entry{
		Kind: kind, Transport: inventory.TransportOCI,
		Reference: r.host + "/" + repository, Version: tag, Digest: digest,
	}
}

func (r *testRegistry) image(repository, tag, digest string) inventory.Entry {
	return r.entry(inventory.KindImage, repository, tag, digest)
}

func (r *testRegistry) source(repository, tag, digest string, sources ...inventory.SourceTree) inventory.SourceTree {
	return inventory.SourceTree{
		Name: repository, Entry: r.entry(inventory.KindBlueprint, repository, tag, digest), Sources: sources,
	}
}

// requestFor returns a request for amd64 with the images and the sources.
func requestFor(t *testing.T, images []inventory.Entry, sources ...inventory.SourceTree) airgap.LayoutRequest {
	t.Helper()
	return airgap.LayoutRequest{
		Inventory: &inventory.Result{
			Inventory: inventory.Inventory{Artifacts: images},
			Tree:      inventory.SourceTree{Sources: sources},
		},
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
	t.Run("SavesEachArtifactWithTheDigestsOfOneCPUType", func(t *testing.T) {
		// Given a blueprint that names a source by digest, which names an index and an image by digest
		r := setupRegistry(t)
		index, children := r.pushIndex("app", "1.0", "arm64", "amd64")
		single := r.pushImage("single", "2.0", "amd64")
		_, tagged := r.pushIndex("tagged", "3.0", "amd64", "arm64")
		base := r.pushBlueprint("base", "v1", "kustomize/app.yaml", "app@"+index+"\nsingle@"+single+"\n")
		core := r.pushBlueprint("core", "v2", "_template/blueprint.yaml", "url: oci://base@"+base+"\n")
		request := requestFor(t, []inventory.Entry{
			r.image("app", "1.0", index), r.image("single", "2.0", single), r.image("tagged", "3.0", ""),
			{Kind: inventory.KindChart, Transport: inventory.TransportHTTP, Reference: "https://127.0.0.1:1", Name: "chart"},
		}, r.source("core", "v2", core, r.source("base", "", base)))

		// When the layout is saved
		artifacts, err := save(request)

		// Then the layout has each artifact by digest, and each blueprint names the digests in the layout
		must(t, err)
		if len(artifacts) != 5 {
			t.Fatalf("expected 3 images and 2 blueprints, got %+v", artifacts)
		}
		for i, want := range []struct{ digest, original string }{
			{children["amd64"], index}, {single, ""}, {tagged["amd64"], ""},
		} {
			got := artifacts[i]
			if got.Digest != want.digest || (want.original != "" && got.OriginalDigest != want.original) {
				t.Errorf("expected %+v, got %+v", want, got)
			}
			must(t, validate.Image(savedImage(t, request.Directory, got.Digest)))
		}
		if artifacts[1].OriginalDigest != "" {
			t.Errorf("expected no original digest for an unchanged image, got %s", artifacts[1].OriginalDigest)
		}
		savedBase, savedCore := artifacts[3], artifacts[4]
		if savedBase.OriginalDigest != base || savedCore.OriginalDigest != core {
			t.Errorf("expected the original digests of the blueprints, got %+v and %+v", savedBase, savedCore)
		}
		wantBase := "app@" + children["amd64"] + "\nsingle@" + single + "\n"
		if got := savedFile(t, request.Directory, savedBase.Digest); got != wantBase {
			t.Errorf("expected %q, got %q", wantBase, got)
		}
		if got := savedFile(t, request.Directory, savedCore.Digest); got != "url: oci://base@"+savedBase.Digest+"\n" {
			t.Errorf("expected the digest of the saved source, got %q", got)
		}
	})

	t.Run("WritesTheNewDigestOfABlueprintForEachOrderOfTheSources", func(t *testing.T) {
		// Given core, which names base by digest, and base, which names core by tag
		r := setupRegistry(t)
		index, _ := r.pushIndex("app", "1.0", "amd64")
		base := r.pushBlueprint("base", "v1", "_template/blueprint.yaml", "url: oci://core:v2\nimage: "+index+"\n")
		core := r.pushBlueprint("core", "v2", "_template/blueprint.yaml", "url: oci://base@"+base+"\n")
		for title, sources := range map[string][]inventory.SourceTree{
			"CoreFirst": {r.source("core", "v2", core, r.source("base", "", base, r.source("core", "v2", core)))},
			"BaseFirst": {r.source("base", "", base, r.source("core", "v2", core, r.source("base", "", base)))},
			"Siblings":  {r.source("core", "v2", core), r.source("base", "", base)},
		} {
			t.Run(title, func(t *testing.T) {
				request := requestFor(t, []inventory.Entry{r.image("app", "1.0", index)}, sources...)

				// When the layout is saved
				artifacts, err := save(request)

				// Then the layout has each blueprint once, and core names the digest that base has in the layout
				must(t, err)
				if len(artifacts) != 3 {
					t.Fatalf("expected 1 image and 2 blueprints, got %+v", artifacts)
				}
				savedBase, savedCore := artifacts[1], artifacts[2]
				if savedBase.OriginalDigest != base || savedCore.OriginalDigest != core {
					t.Fatalf("expected base and then core, got %+v and %+v", savedBase, savedCore)
				}
				got := savedFile(t, request.Directory, savedCore.Digest)
				if got != "url: oci://base@"+savedBase.Digest+"\n" {
					t.Errorf("expected the digest of the saved source, got %q", got)
				}
			})
		}
	})

	t.Run("KeepsTheConfigAndTheAnnotationsOfABlueprint", func(t *testing.T) {
		// Given a blueprint whose digest changes
		r := setupRegistry(t)
		index, _ := r.pushIndex("app", "1.0", "amd64")
		core := r.pushBlueprint("core", "v2", "kustomize/app.yaml", index)
		request := requestFor(t, []inventory.Entry{r.image("app", "1.0", index)}, r.source("core", "v2", core))

		// When the layout is saved
		artifacts, err := save(request)

		// Then only the layer of the manifest differs from the original
		must(t, err)
		original, err := remote.Image(r.tag("core", "v2"))
		must(t, err)
		want, err := original.Manifest()
		must(t, err)
		got, err := savedImage(t, request.Directory, artifacts[1].Digest).Manifest()
		must(t, err)
		if got.Config.Digest != want.Config.Digest || got.Config.MediaType != blueprintConfigType ||
			got.MediaType != want.MediaType || got.Layers[0].MediaType != want.Layers[0].MediaType ||
			got.Annotations["org.opencontainers.image.version"] != "v2" {
			t.Errorf("expected the fields of %+v, got %+v", want, got)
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

	t.Run("GivesTheSameDigestsForTheSameInput", func(t *testing.T) {
		// Given a blueprint whose digest changes
		r := setupRegistry(t)
		index, _ := r.pushIndex("app", "1.0", "amd64")
		core := r.pushBlueprint("core", "v2", "kustomize/app.yaml", index)
		images := []inventory.Entry{r.image("app", "1.0", index)}

		// When the layout is saved two times
		first, err := save(requestFor(t, images, r.source("core", "v2", core)))
		must(t, err)
		second, err := save(requestFor(t, images, r.source("core", "v2", core)))
		must(t, err)

		// Then the blueprint has the same digest
		if first[1].Digest != second[1].Digest {
			t.Errorf("expected one digest, got %s and %s", first[1].Digest, second[1].Digest)
		}
	})

	t.Run("KeepsTheIndexThatAProjectFileNames", func(t *testing.T) {
		// Given an index that a file of the context names, and one that an artifact tag of the project names
		r := setupRegistry(t)
		inFile, _ := r.pushIndex("file", "1.0", "amd64", "arm64")
		inTag, _ := r.pushIndex("tag", "1.0", "amd64", "arm64")
		core := r.pushBlueprint("core", "v2", "kustomize/app.yaml", inFile+inTag)
		request := requestFor(t,
			[]inventory.Entry{r.image("file", "1.0", inFile), r.image("tag", "1.0", inTag)},
			r.source("core", "v2", core))
		request.Inventory.Tree.Artifacts = []inventory.Entry{r.image("tag", "1.0", inTag)}
		request.ProjectPaths = []string{writeFile(t, "patches/app.yaml", "image: file@"+inFile), "missing"}

		// When the layout is saved
		artifacts, err := save(request)

		// Then no digest changes, and the layout has each image of the indexes
		must(t, err)
		for i, want := range []string{inFile, inTag, core} {
			if artifacts[i].Digest != want || artifacts[i].OriginalDigest != "" {
				t.Errorf("expected %s, got %+v", want, artifacts[i])
			}
		}
		root, err := layout.ImageIndexFromPath(request.Directory)
		must(t, err)
		for _, digest := range []string{inFile, inTag} {
			hash, err := v1.NewHash(digest)
			must(t, err)
			saved, err := root.ImageIndex(hash)
			must(t, err)
			must(t, validate.Index(saved))
		}
	})

	t.Run("KeepsTheIndexThatASymlinkedProjectFileNames", func(t *testing.T) {
		// Given a symlink to a context directory, which has symlinks to files, to a directory, and to itself
		r := setupRegistry(t)
		index, _ := r.pushIndex("app", "1.0", "amd64", "arm64")
		other, _ := r.pushIndex("other", "1.0", "amd64", "arm64")
		shared := writeFile(t, "values.yaml", "image: app@"+index)
		root := t.TempDir()
		configRoot := filepath.Join(root, "real")
		must(t, os.Mkdir(configRoot, 0o755))
		link := filepath.Join(root, "link")
		if err := os.Symlink(configRoot, link); err != nil {
			t.Skipf("cannot create a symlink: %v", err)
		}
		must(t, os.Symlink(filepath.Join(shared, "values.yaml"), filepath.Join(configRoot, "values.yaml")))
		must(t, os.Symlink(filepath.Join(shared, "missing.yaml"), filepath.Join(configRoot, "missing.yaml")))
		must(t, os.Symlink(writeFile(t, "app.yaml", "image: other@"+other), filepath.Join(configRoot, "patches")))
		must(t, os.Symlink(configRoot, filepath.Join(configRoot, "loop")))
		request := requestFor(t, []inventory.Entry{r.image("app", "1.0", index), r.image("other", "1.0", other)})
		request.ProjectPaths = []string{link}

		// When the layout is saved
		artifacts, err := save(request)

		// Then the layout has each complete index
		must(t, err)
		if artifacts[0].Digest != index || artifacts[1].Digest != other {
			t.Errorf("expected %s and %s, got %+v", index, other, artifacts)
		}
	})

	t.Run("FindsADigestAtEachPositionOfALargeProjectFile", func(t *testing.T) {
		// Given a project file with the digest of an index across the edges of the read buffers
		for _, offset := range []int{0, 32*1024 - 70, 32*1024 - 63, 32*1024 - 1, 64*1024 - 32} {
			r := setupRegistry(t)
			index, _ := r.pushIndex("app", "1.0", "amd64")
			request := requestFor(t, []inventory.Entry{r.image("app", "1.0", index)})
			content := strings.Repeat(" ", offset) + index + strings.Repeat("z", 100)
			request.ProjectPaths = []string{writeFile(t, "values.yaml", content)}

			// When the layout is saved
			artifacts, err := save(request)

			// Then the layout keeps the index
			must(t, err)
			if artifacts[0].Digest != index {
				t.Errorf("expected the index at offset %d, got %s", offset, artifacts[0].Digest)
			}
		}
	})

	t.Run("FindsADigestInALongerHexadecimalText", func(t *testing.T) {
		// Given a project file in which other hexadecimal text touches the digest
		r := setupRegistry(t)
		index, _ := r.pushIndex("app", "1.0", "amd64")
		request := requestFor(t, []inventory.Entry{r.image("app", "1.0", index)})
		content := "abc" + strings.TrimPrefix(index, "sha256:") + "def"
		request.ProjectPaths = []string{writeFile(t, "values.yaml", content)}

		// When the layout is saved
		artifacts, err := save(request)

		// Then the layout keeps the index
		must(t, err)
		if artifacts[0].Digest != index {
			t.Errorf("expected the index, got %s", artifacts[0].Digest)
		}
	})

	t.Run("KeepsTheTextOfALargeProjectFileOutOfMemory", func(t *testing.T) {
		// Given a large project file with no digest
		const size = 64 << 20
		r := setupRegistry(t)
		request := requestFor(t, []inventory.Entry{r.image("app", "1.0", r.pushImage("app", "1.0", "amd64"))})
		request.ProjectPaths = []string{writeFile(t, "bundle.tar", strings.Repeat("x", size))}
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)

		// When the layout is saved
		_, err := save(request)

		// Then the memory that the save allocates is less than the file
		must(t, err)
		runtime.ReadMemStats(&after)
		if allocated := after.TotalAlloc - before.TotalAlloc; allocated > size/2 {
			t.Errorf("expected less than %d bytes, got %d", size/2, allocated)
		}
	})

	t.Run("SkipsASymlinkThatResolvesToNothing", func(t *testing.T) {
		// Given a project directory with a symlink to itself, a loop of two, and a link through a file
		r := setupRegistry(t)
		request := requestFor(t, []inventory.Entry{r.image("app", "1.0", r.pushImage("app", "1.0", "amd64"))})
		root := writeFile(t, "values.yaml", "a: 1")
		for link, target := range map[string]string{
			"self": "self", "first": "second", "second": "first", "through": "values.yaml/file", "gone": "missing",
		} {
			if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
				t.Skipf("this system cannot make a symlink: %v", err)
			}
		}
		request.ProjectPaths = []string{root, filepath.Join(root, "self")}

		// When the layout is saved
		_, err := save(request)

		// Then the save passes
		must(t, err)
	})

	t.Run("FailsWhenAProjectFileCannotBeRead", func(t *testing.T) {
		// Given a project file with no read permission
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("this user can read each file")
		}
		r := setupRegistry(t)
		request := requestFor(t, []inventory.Entry{r.image("app", "1.0", r.pushImage("app", "1.0", "amd64"))})
		root := writeFile(t, "values.yaml", "a: 1")
		must(t, os.Chmod(filepath.Join(root, "values.yaml"), 0))
		request.ProjectPaths = []string{root}

		// When the layout is saved
		_, err := save(request)

		// Then the save fails
		if !errors.Is(err, fs.ErrPermission) {
			t.Errorf("expected a permission error, got %v", err)
		}
	})

	t.Run("IgnoresADigestInADirectoryWithState", func(t *testing.T) {
		// Given an index that only a file under a directory with a dot names
		r := setupRegistry(t)
		index, children := r.pushIndex("app", "1.0", "amd64", "arm64")
		request := requestFor(t, []inventory.Entry{r.image("app", "1.0", index)})
		request.ProjectPaths = []string{writeFile(t, ".terraform/state.json", index)}

		// When the layout is saved
		artifacts, err := save(request)

		// Then the layout has the image of one CPU type
		must(t, err)
		if artifacts[0].Digest != children["amd64"] {
			t.Errorf("expected %s, got %+v", children["amd64"], artifacts[0])
		}
	})

	t.Run("IgnoresADigestInAnEarlierBundle", func(t *testing.T) {
		for _, file := range []string{"bundle.cdx.json", "oci-layout"} {
			// Given an index that only the files of an earlier bundle in the project name
			r := setupRegistry(t)
			index, children := r.pushIndex("app", "1.0", "amd64", "arm64")
			request := requestFor(t, []inventory.Entry{r.image("app", "1.0", index)})
			root := writeFile(t, "bundle-1/"+file, index)
			must(t, os.WriteFile(filepath.Join(root, "bundle-1", "index.json"), []byte(index), 0o600))
			request.ProjectPaths = []string{root}

			// When the layout is saved
			artifacts, err := save(request)

			// Then the layout has the image of one CPU type
			must(t, err)
			if artifacts[0].Digest != children["amd64"] {
				t.Errorf("expected %s next to %s, got %+v", children["amd64"], file, artifacts[0])
			}
		}
	})

	t.Run("ReadsAProjectPathThatHoldsAContentsFile", func(t *testing.T) {
		// Given a project directory with a copied contents file, and a value that names an index
		r := setupRegistry(t)
		index, _ := r.pushIndex("app", "1.0", "amd64", "arm64")
		request := requestFor(t, []inventory.Entry{r.image("app", "1.0", index)})
		root := writeFile(t, "values.yaml", "image: app@"+index)
		must(t, os.WriteFile(filepath.Join(root, "bundle.cdx.json"), []byte("{}"), 0o600))
		request.ProjectPaths = []string{root}

		// When the layout is saved
		artifacts, err := save(request)

		// Then the layout has the complete index
		must(t, err)
		if artifacts[0].Digest != index {
			t.Errorf("expected %s, got %+v", index, artifacts[0])
		}
	})

	t.Run("FailsWhenTheProjectNamesABlueprintWhoseDigestChanges", func(t *testing.T) {
		// Given a project file that names a blueprint by digest
		r := setupRegistry(t)
		index, _ := r.pushIndex("app", "1.0", "amd64")
		core := r.pushBlueprint("core", "v2", "kustomize/app.yaml", index)
		request := requestFor(t, []inventory.Entry{r.image("app", "1.0", index)}, r.source("core", "", core))
		request.ProjectPaths = []string{writeFile(t, "blueprint.yaml", "url: oci://core@"+core)}

		// When the layout is saved
		_, err := save(request)

		// Then the error names the blueprint, and no directory exists
		if err == nil || !strings.Contains(err.Error(), r.host+"/core by digest") {
			t.Fatalf("expected an error that names the blueprint, got %v", err)
		}
		assertMissing(t, request.Directory)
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

	t.Run("FailsWhenABlueprintIsAnIndex", func(t *testing.T) {
		// Given a blueprint source that names an index
		r := setupRegistry(t)
		index, _ := r.pushIndex("core", "v2", "amd64")

		// When the layout is saved
		_, err := save(requestFor(t, nil, r.source("core", "v2", index)))

		// Then the error names the problem
		if err == nil || !strings.Contains(err.Error(), "this is an index") {
			t.Errorf("expected an error about the index, got %v", err)
		}
	})

	t.Run("SavesABlueprintWithAPlainTarLayer", func(t *testing.T) {
		// Given a blueprint with a plain tar layer that names the digest of an index
		r := setupRegistry(t)
		index, images := r.pushIndex("app", "1.0", "amd64")
		compressed, err := gzip.NewReader(bytes.NewReader(archiveOf(t, "app.yaml", "image: app@"+index)))
		must(t, err)
		plain, err := io.ReadAll(compressed)
		must(t, err)
		core := r.pushLayer("core", "v2", plain)
		request := requestFor(t, []inventory.Entry{r.image("app", "1.0", index)}, r.source("core", "v2", core))

		// When the layout is saved
		artifacts, err := save(request)

		// Then the saved layer is a plain tar archive with the new digest
		must(t, err)
		layers, err := savedImage(t, request.Directory, artifacts[1].Digest).Layers()
		must(t, err)
		reader, err := layers[0].Compressed()
		must(t, err)
		defer reader.Close()
		files := tar.NewReader(reader)
		_, err = files.Next()
		must(t, err)
		data, err := io.ReadAll(files)
		must(t, err)
		if string(data) != "image: app@"+images["amd64"] {
			t.Errorf("expected the digest of the image, got %q", data)
		}
		assertComplete(t, request.Directory)
	})

	t.Run("FailsWhenABlueprintIsNotAGzipArchive", func(t *testing.T) {
		// Given a blueprint with a layer that is not an archive
		r := setupRegistry(t)
		core := r.pushLayer("core", "v2", []byte("plain text"))

		// When the layout is saved
		_, err := save(requestFor(t, nil, r.source("core", "v2", core)))

		// Then the error names the problem
		if err == nil || !strings.Contains(err.Error(), "not a gzip archive") {
			t.Errorf("expected an error about the archive, got %v", err)
		}
	})

	t.Run("FailsWhenAFileNameOfABlueprintHasAReplacedDigest", func(t *testing.T) {
		// Given a blueprint with the digest of an index in a file name
		r := setupRegistry(t)
		index, _ := r.pushIndex("app", "1.0", "amd64")
		core := r.pushBlueprint("core", "v2", strings.TrimPrefix(index, "sha256:"), "text")
		request := requestFor(t, []inventory.Entry{r.image("app", "1.0", index)}, r.source("core", "v2", core))

		// When the layout is saved
		_, err := save(request)

		// Then it does not save a damaged archive
		if err == nil || !strings.Contains(err.Error(), "not a valid tar archive") {
			t.Errorf("expected an error about the archive, got %v", err)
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
		index, children := r.pushIndex("app", "1.0", "amd64")
		r.pushImage("single", "1.0", "amd64")
		core := r.pushBlueprint("core", "v2", "kustomize/app.yaml", index)
		request := requestFor(t,
			[]inventory.Entry{r.image("app", "1.0", ""), r.image("single", "1.0", "")}, r.source("core", "v2", core))
		r.blobFailures.Store(8)

		// When the layout is saved
		_, err := save(request)

		// Then each file of the layout has the content that its name gives
		must(t, err)
		must(t, validate.Image(savedImage(t, request.Directory, children["amd64"])))
		assertComplete(t, request.Directory)
	})

	t.Run("DownloadsAnIncompleteBlobOfAnIndexAgain", func(t *testing.T) {
		// Given an index with a child that is a plain blob, and a registry that breaks its first download
		r := setupRegistry(t)
		blob := static.NewLayer([]byte("an attestation that is longer than the broken answer"), "application/json")
		index := mutate.IndexMediaType(empty.Index, types.OCIImageIndex)
		index = mutate.AppendManifests(index,
			mutate.IndexAddendum{
				Add:        newImage(t, "amd64"),
				Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}},
			},
			mutate.IndexAddendum{Add: blob},
		)
		must(t, remote.WriteIndex(r.tag("app", "1.0"), index))
		digest := digestOf(t, index)
		r.brokenBlob = digestOf(t, blob)
		r.blobFailures.Store(1)
		request := requestFor(t, []inventory.Entry{r.image("app", "1.0", digest)})
		request.ProjectPaths = []string{writeFile(t, "app.yaml", "image: app@"+digest)}

		// When the layout is saved
		_, err := save(request)

		// Then each blob is complete
		must(t, err)
		if r.blobFailures.Load() >= 0 {
			t.Fatal("expected a broken download of the blob")
		}
		assertComplete(t, request.Directory)
	})

	t.Run("GivesEachBlobTheModeOfANormalFile", func(t *testing.T) {
		// Given an image, whose layers the layout package writes through temporary files
		if runtime.GOOS == "windows" {
			t.Skip("Windows has no file mode")
		}
		r := setupRegistry(t)
		request := requestFor(t, []inventory.Entry{r.image("app", "1.0", r.pushImage("app", "1.0", "amd64"))})

		// When the layout is saved
		_, err := save(request)

		// Then each blob has the mode of index.json, without the execute bits
		must(t, err)
		index, err := os.Stat(filepath.Join(request.Directory, "index.json"))
		must(t, err)
		want := index.Mode().Perm() &^ 0o111
		blobs := filepath.Join(request.Directory, "blobs", "sha256")
		files, err := os.ReadDir(blobs)
		must(t, err)
		for _, file := range files {
			info, err := file.Info()
			must(t, err)
			if info.Mode().Perm() != want {
				t.Errorf("expected the mode %o for %s, got %o", want, file.Name(), info.Mode().Perm())
			}
		}
	})

	t.Run("SavesAnEmptyLayoutWithNoImageAndNoBlueprint", func(t *testing.T) {
		// Given an inventory with a chart only
		r := setupRegistry(t)
		request := requestFor(t, []inventory.Entry{r.entry(inventory.KindChart, "chart", "1.0", "")})

		// When the layout is saved
		artifacts, err := save(request)

		// Then the layout is valid and empty
		must(t, err)
		if len(artifacts) != 0 || len(savedIndex(t, request.Directory).Manifests) != 0 {
			t.Errorf("expected an empty layout, got %+v", artifacts)
		}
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

	t.Run("KeepsNoFileInTheWorkingDirectoryWhenADownloadFails", func(t *testing.T) {
		// Given the working directory as the directory, and a registry that breaks each download of a layer
		r := setupRegistry(t)
		r.pushIndex("app", "1.0", "amd64")
		directory := t.TempDir()
		t.Chdir(directory)
		request := requestFor(t, []inventory.Entry{r.image("app", "1.0", "")})
		request.Directory = "."
		r.blobFailures.Store(1000)

		// When the layout is saved
		_, err := save(request)

		// Then no file of the layout stays
		if err == nil {
			t.Fatal("expected an error")
		}
		for _, file := range []string{"oci-layout", "index.json", "blobs"} {
			assertMissing(t, filepath.Join(directory, file))
		}
	})
}

// =============================================================================
// Test Helpers
// =============================================================================

func TestSetBlobModes(t *testing.T) {
	// setupLayout returns a directory with index.json and two blobs.
	setupLayout := func(t *testing.T) string {
		t.Helper()
		directory := t.TempDir()
		blobs := filepath.Join(directory, "blobs", "sha256")
		if err := os.MkdirAll(blobs, 0o750); err != nil {
			t.Fatal(err)
		}
		files := []string{filepath.Join(directory, "index.json"), filepath.Join(blobs, "a"), filepath.Join(blobs, "b")}
		for _, file := range files {
			if err := os.WriteFile(file, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return directory
	}
	// failWith returns a chmod that fails with cause, and the number of its calls.
	failWith := func(cause error) (func(string, fs.FileMode) error, *int) {
		calls := 0
		return func(path string, _ fs.FileMode) error {
			calls++
			return &fs.PathError{Op: "chmod", Path: path, Err: cause}
		}, &calls
	}

	for name, cause := range map[string]error{
		"NotPermitted": syscall.EPERM, "AccessDenied": syscall.EACCES, "Unsupported": errors.ErrUnsupported,
	} {
		t.Run("KeepsTheLayoutWhenChmodIs"+name, func(t *testing.T) {
			// Given a file system that refuses chmod
			chmod, calls := failWith(cause)

			// When the modes are set
			err := airgap.SetBlobModes(setupLayout(t), chmod)

			// Then it tries each blob and returns no error
			if err != nil || *calls != 2 {
				t.Errorf("expected no error and 2 calls, got %v and %d", err, *calls)
			}
		})
	}

	t.Run("FailsForAnotherChmodError", func(t *testing.T) {
		// Given a disk that fails
		chmod, _ := failWith(syscall.EIO)

		// When the modes are set
		err := airgap.SetBlobModes(setupLayout(t), chmod)

		// Then it returns the error
		if !errors.Is(err, syscall.EIO) {
			t.Errorf("expected the error of the disk, got %v", err)
		}
	})
}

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

func archiveOf(t *testing.T, file, content string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	compressor := gzip.NewWriter(&buffer)
	writer := tar.NewWriter(compressor)
	must(t, writer.WriteHeader(&tar.Header{Name: file, Mode: 0o644, Size: int64(len(content))}))
	_, err := writer.Write([]byte(content))
	must(t, err)
	must(t, writer.Close())
	must(t, compressor.Close())
	return buffer.Bytes()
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

// savedFile returns the content of the one file in the blueprint with digest.
func savedFile(t *testing.T, directory, digest string) string {
	t.Helper()
	layers, err := savedImage(t, directory, digest).Layers()
	must(t, err)
	compressed, err := layers[0].Compressed()
	must(t, err)
	defer compressed.Close()
	content, err := gzip.NewReader(compressed)
	must(t, err)
	reader := tar.NewReader(content)
	_, err = reader.Next()
	must(t, err)
	data, err := io.ReadAll(reader)
	must(t, err)
	return string(data)
}
