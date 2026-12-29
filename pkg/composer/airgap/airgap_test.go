package airgap_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	cliconfig "github.com/windsorcli/cli/api/config/v1alpha2"
	"github.com/windsorcli/cli/pkg/composer/airgap"
	"github.com/windsorcli/cli/pkg/composer/inventory"
	"github.com/windsorcli/cli/pkg/runtime"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/tools"
)

// =============================================================================
// Test Setup
// =============================================================================

// upstream is the internet of a test: a registry and a web server.
type upstream struct {
	registry string
	web      string
	mu       sync.Mutex
	files    map[string][]byte
	failures map[string]int
	requests map[string]int
}

// startUpstream starts an empty registry and an empty web server.
func startUpstream(t *testing.T) *upstream {
	t.Helper()
	oci := httptest.NewServer(registry.New())
	t.Cleanup(oci.Close)
	u := &upstream{registry: strings.TrimPrefix(oci.URL, "http://"),
		files: map[string][]byte{}, failures: map[string]int{}, requests: map[string]int{}}
	web := httptest.NewServer(http.HandlerFunc(u.serve))
	t.Cleanup(web.Close)
	u.web = web.URL
	return u
}

// serve returns a file, or an error while the path has failures left.
func (u *upstream) serve(w http.ResponseWriter, r *http.Request) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.requests[r.URL.Path]++
	if u.failures[r.URL.Path] > 0 {
		u.failures[r.URL.Path]--
		http.Error(w, "try again", http.StatusBadGateway)
		return
	}
	data, ok := u.files[r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	_, _ = w.Write(data)
}

// pushImage pushes a random image and returns its entry with no digest, and the digest.
func (u *upstream) pushImage(t *testing.T, repository, tag string) (inventory.Entry, string) {
	t.Helper()
	img, err := random.Image(256, 2)
	if err != nil {
		t.Fatal(err)
	}
	ref := u.reference(t, repository, tag)
	if err := remote.Write(ref, img); err != nil {
		t.Fatal(err)
	}
	digest, err := img.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return ociEntry(inventory.KindImage, u.registry+"/"+repository, tag), digest.String()
}

// pushIndex pushes an image for each architecture under one tag and returns its entry and the image digests.
func (u *upstream) pushIndex(
	t *testing.T, repository, tag string, architectures ...string,
) (inventory.Entry, map[string]string) {
	t.Helper()
	digests := map[string]string{}
	var index v1.ImageIndex = empty.Index
	for _, architecture := range architectures {
		img, err := random.Image(256, 1)
		if err != nil {
			t.Fatal(err)
		}
		img, err = mutate.ConfigFile(img, &v1.ConfigFile{OS: "linux", Architecture: architecture,
			RootFS: configOf(t, img).RootFS})
		if err != nil {
			t.Fatal(err)
		}
		digest, err := img.Digest()
		if err != nil {
			t.Fatal(err)
		}
		digests[architecture] = digest.String()
		index = mutate.AppendManifests(index, mutate.IndexAddendum{Add: img, Descriptor: v1.Descriptor{
			Platform: &v1.Platform{OS: "linux", Architecture: architecture}}})
	}
	if err := remote.WriteIndex(u.reference(t, repository, tag), index); err != nil {
		t.Fatal(err)
	}
	return ociEntry(inventory.KindImage, u.registry+"/"+repository, tag), digests
}

// configOf returns the config of img.
func configOf(t *testing.T, img v1.Image) *v1.ConfigFile {
	t.Helper()
	config, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	return config
}

// reference parses a tag of the registry.
func (u *upstream) reference(t *testing.T, repository, tag string) name.Reference {
	t.Helper()
	ref, err := name.ParseReference(u.registry + "/" + repository + ":" + tag)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

// addFile serves data at path and returns its entry as a boot file.
func (u *upstream) addFile(path string, data []byte) inventory.Entry {
	u.files[path] = data
	return inventory.Entry{Kind: inventory.KindFile, Transport: inventory.TransportHTTP,
		Reference: u.web + path, Name: filepath.Base(path), Version: "v1", Digest: digestOf(data)}
}

// addChart serves a Helm repository with one chart and returns its entry and the digest of its archive.
func (u *upstream) addChart(t *testing.T, chart, version string) (inventory.Entry, string) {
	t.Helper()
	metadata := fmt.Sprintf("apiVersion: v2\nname: %s\nversion: %s\n", chart, version)
	data := tarball(t, map[string]string{chart + "/Chart.yaml": metadata, chart + "/values.yaml": "a: 1\n"})
	archive := "/" + chart + "-" + version + ".tgz"
	u.files[archive] = data
	u.files["/index.yaml"] = fmt.Appendf(nil,
		"apiVersion: v1\nentries:\n  %s:\n    - {version: %q, digest: %s, urls: [%s]}\n",
		chart, version, strings.TrimPrefix(digestOf(data), "sha256:"), archive[1:])
	return inventory.Entry{Kind: inventory.KindChart, Transport: inventory.TransportHTTP,
		Reference: u.web, Name: chart, Version: version}, digestOf(data)
}

// addRelease serves the archives and the checksums file of a windsor release.
func (u *upstream) addRelease(t *testing.T, version string) {
	t.Helper()
	prefix := "/releases/v" + version + "/"
	var zipped bytes.Buffer
	writer := zip.NewWriter(&zipped)
	program, err := writer.Create("windsor.exe")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = program.Write([]byte("windows program"))
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	archives := map[string][]byte{
		"windsor_" + version + "_darwin_arm64.tar.gz": tarball(t, map[string]string{"windsor": "darwin program"}),
		"windsor_" + version + "_linux_amd64.tar.gz":  tarball(t, map[string]string{"windsor": "linux program"}),
		"windsor_" + version + "_windows_amd64.zip":   zipped.Bytes(),
	}
	var checksums strings.Builder
	for file, data := range archives {
		u.files[prefix+file] = data
		fmt.Fprintf(&checksums, "%s  %s\n", strings.TrimPrefix(digestOf(data), "sha256:"), file)
	}
	u.files[prefix+"windsor_"+version+"_checksums.txt"] = []byte(checksums.String())
}

// site is a context to bundle, with an output directory and a directory of windsor binaries.
type site struct {
	handler *config.MockConfigHandler
	builder *airgap.Builder
	tools   *tools.MockToolsManager
	options airgap.Options
	context string
	values  map[string]string
}

// newSite returns a context with a blueprint and values, whose build uses local windsor binaries.
func newSite(t *testing.T) *site {
	t.Helper()
	dir := t.TempDir()
	s := &site{
		handler: config.NewMockConfigHandler(),
		tools:   tools.NewMockToolsManager(),
		context: filepath.Join(dir, "context"),
		values:  map[string]string{},
		options: airgap.Options{Output: filepath.Join(dir, "bundle"), Binaries: filepath.Join(dir, "bin")},
	}
	s.handler.GetConfigRootFunc = func() (string, error) { return s.context, nil }
	s.handler.GetContextFunc = func() string { return "site" }
	s.handler.GetHeaderFunc = func() *cliconfig.Context { return &cliconfig.Context{} }
	s.handler.GetSensitivePathsFunc = func() []string { return []string{"dns.token"} }
	s.handler.GetStringFunc = func(key string, fallback ...string) string {
		if value, ok := s.values[key]; ok || len(fallback) == 0 {
			return value
		}
		return fallback[0]
	}
	writeFile(t, filepath.Join(s.context, "blueprint.yaml"), "kind: Blueprint\n")
	writeFile(t, filepath.Join(s.context, "values.yaml"), "dns:\n  token: ${secret(\"dns\")}\n")
	for _, program := range []string{"darwin_arm64/windsor", "linux_amd64/windsor", "windows_amd64/windsor.exe"} {
		writeFile(t, filepath.Join(s.options.Binaries, program), "program for "+program)
	}
	s.builder = airgap.NewBuilder(&runtime.Runtime{ConfigHandler: s.handler, ToolsManager: s.tools})
	s.builder.Version = "dev"
	s.builder.Now = func() time.Time { return time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC) }
	return s
}

// build writes the bundle for entries.
func (s *site) build(entries ...inventory.Entry) (*airgap.Summary, error) {
	return s.builder.Build(context.Background(), &inventory.Result{
		Inventory: inventory.Inventory{Context: "site", Artifacts: entries},
		Tree:      inventory.SourceTree{Name: "site", Artifacts: entries},
	}, s.options)
}

// mustBuild writes the bundle for entries and stops the test on an error.
func (s *site) mustBuild(t *testing.T, entries ...inventory.Entry) *airgap.Summary {
	t.Helper()
	summary, err := s.build(entries...)
	if err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}
	return summary
}

// read returns a file of the bundle.
func (s *site) read(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(s.options.Output, filepath.FromSlash(path)))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// hasBlob reports whether oci/ has the content with digest.
func (s *site) hasBlob(digest string) bool {
	_, err := os.Stat(filepath.Join(s.options.Output, "oci", "blobs", "sha256", strings.TrimPrefix(digest, "sha256:")))
	return err == nil
}

// bundleFiles returns the modification time of each file of the bundle.
func (s *site) bundleFiles(t *testing.T) map[string]time.Time {
	t.Helper()
	files := map[string]time.Time{}
	err := filepath.WalkDir(s.options.Output, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(s.options.Output, path)
		files[filepath.ToSlash(relative)] = info.ModTime()
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// ociEntry returns an entry of an OCI registry.
func ociEntry(kind inventory.Kind, reference, version string) inventory.Entry {
	return inventory.Entry{Kind: kind, Transport: inventory.TransportOCI, Reference: reference, Version: version}
}

// digestOf returns the SHA-256 digest of data.
func digestOf(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// writeFile writes a file and its parent directories.
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// tarball returns a .tar.gz archive with files.
func tarball(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	zipped := gzip.NewWriter(&buffer)
	writer := tar.NewWriter(zipped)
	for path, content := range files {
		if err := writer.WriteHeader(&tar.Header{Name: path, Mode: 0o644, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(writer.Close(), zipped.Close()); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

// expectError fails the test when err is nil or lacks one of the texts.
func expectError(t *testing.T, err error, texts ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("Expected an error with %q, got none", texts)
	}
	for _, text := range texts {
		if !strings.Contains(err.Error(), text) {
			t.Errorf("Expected an error with %q, got %v", text, err)
		}
	}
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestBuilder_Build(t *testing.T) {
	t.Run("WritesAndListsEveryArtifact", func(t *testing.T) {
		// Given a context with an image, a chart from each kind of repository, a blueprint and a boot file
		up, s := startUpstream(t), newSite(t)
		image, imageDigest := up.pushImage(t, "example/app", "1.0.0")
		image.Destination = "example/app:1.0.0"
		chart, chartDigest := up.pushImage(t, "charts/web", "2.0.0_build.1")
		chart.Kind, chart.Version = inventory.KindChart, "2.0.0+build.1"
		core, coreDigest := up.pushImage(t, "windsorcli/core", "v0.10.0")
		core.Kind = inventory.KindBlueprint
		helm, archiveDigest := up.addChart(t, "cert-manager", "v1.17.0")
		file := up.addFile("/talos/node.ova", []byte("a virtual machine"))

		// When building the bundle
		summary := s.mustBuild(t, image, chart, core, helm, file)

		// Then the manifest has each artifact with its digest, and oci/ or boot/ has the content
		byName := map[string]airgap.Artifact{}
		for _, artifact := range summary.Manifest.Artifacts {
			byName[artifact.Reference] = artifact
			if artifact.Path == "" && !s.hasBlob(artifact.Digest) {
				t.Errorf("Expected oci/ to have %s", artifact.Reference)
			}
		}
		for reference, digest := range map[string]string{
			image.Reference: imageDigest, chart.Reference: chartDigest, core.Reference: coreDigest, file.Reference: file.Digest,
		} {
			if byName[reference].Digest != digest {
				t.Errorf("Expected %s with %s, got %+v", reference, digest, byName[reference])
			}
		}
		if byName[helm.Reference].ArchiveDigest != archiveDigest ||
			byName[image.Reference].Destination != "example/app:1.0.0" {
			t.Errorf("Expected the archive digest and the destination, got %+v", summary.Manifest.Artifacts)
		}
		if got := string(s.read(t, "boot/node.ova")); got != "a virtual machine" {
			t.Errorf("Expected the boot file, got %q", got)
		}
		if bom := string(s.read(t, "bom.cdx.json")); !strings.Contains(bom, strings.TrimPrefix(imageDigest, "sha256:")) {
			t.Errorf("Expected the image digest in the BOM, got %s", bom)
		}
	})

	t.Run("WritesTheLicensesThatTheBundledFilesDeclare", func(t *testing.T) {
		// Given an image index with an annotated image, a chart whose archive has no annotation, and a boot file
		up, s := startUpstream(t), newSite(t)
		img, err := random.Image(64, 1)
		if err != nil {
			t.Fatal(err)
		}
		licensed := mutate.Annotations(img, map[string]string{"org.opencontainers.image.licenses": "MIT"}).(v1.Image)
		index := mutate.AppendManifests(empty.Index, mutate.IndexAddendum{Add: licensed,
			Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}}})
		if err := remote.WriteIndex(up.reference(t, "example/app", "1.0.0"), index); err != nil {
			t.Fatal(err)
		}
		image := ociEntry(inventory.KindImage, up.registry+"/example/app", "1.0.0")
		helm, _ := up.addChart(t, "cert-manager", "v1.17.0")
		file := up.addFile("/talos/node.ova", []byte("a virtual machine"))

		// When building the bundle
		s.mustBuild(t, image, helm, file)

		// Then the BOM has the license of the image, and tells that the others are unknown
		var bom struct {
			Components []struct {
				Type     string `json:"type"`
				Licenses []struct {
					License struct {
						ID   string `json:"id"`
						Name string `json:"name"`
					} `json:"license"`
				} `json:"licenses"`
			} `json:"components"`
		}
		if err := json.Unmarshal(s.read(t, "bom.cdx.json"), &bom); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, c := range bom.Components {
			for _, l := range c.Licenses {
				got = append(got, c.Type+" "+l.License.ID+l.License.Name)
			}
		}
		slices.Sort(got)
		if want := []string{"application NOASSERTION", "container MIT", "file NOASSERTION"}; !slices.Equal(got, want) {
			t.Errorf("Expected %v, got %v", want, got)
		}
	})

	t.Run("ListsEachFileWithItsDigest", func(t *testing.T) {
		// Given a context with one image
		up, s := startUpstream(t), newSite(t)
		image, _ := up.pushImage(t, "example/app", "1.0.0")

		// When building the bundle
		summary := s.mustBuild(t, image)

		// Then bundle.json lists every other file, and its own digest is the digest of the bundle
		data := s.read(t, airgap.ManifestName)
		var manifest airgap.Manifest
		if err := json.Unmarshal(data, &manifest); err != nil {
			t.Fatal(err)
		}
		size := int64(len(data))
		for _, file := range manifest.Files {
			content := s.read(t, file.Path)
			size += file.Size
			if digestOf(content) != file.Digest || int64(len(content)) != file.Size {
				t.Errorf("Expected the size and digest of %s, got %+v", file.Path, file)
			}
		}
		if files := s.bundleFiles(t); len(files) != len(manifest.Files)+1 {
			t.Errorf("Expected %d files, got %v", len(manifest.Files)+1, files)
		}
		if summary.Digest != digestOf(data) || summary.Size != size {
			t.Errorf("Expected digest %s and size %d, got %+v", digestOf(data), size, summary)
		}
		if manifest.Created != "2030-01-02T03:04:05Z" || !manifest.Development || manifest.Context != "site" {
			t.Errorf("Expected the date, the context and a development build, got %+v", manifest)
		}
		for _, path := range []string{"context/blueprint.yaml", "context/values.yaml", "bin/linux_amd64/windsor"} {
			if len(s.read(t, path)) == 0 {
				t.Errorf("Expected %s to have content", path)
			}
		}
	})

	t.Run("CopiesOnlyTheArchitectureOfTheContext", func(t *testing.T) {
		// Given an index for two architectures and an arm64 context
		up, s := startUpstream(t), newSite(t)
		image, digests := up.pushIndex(t, "example/app", "1.0.0", "amd64", "arm64")
		s.values["platform"], s.values["metal.arch"] = "metal", "arm64"

		// When building the bundle
		summary := s.mustBuild(t, image)

		// Then oci/ has the arm64 image only
		if !s.hasBlob(digests["arm64"]) || s.hasBlob(digests["amd64"]) {
			t.Errorf("Expected only %s", digests["arm64"])
		}
		if !slices.Equal(summary.Manifest.Platforms, []string{"linux/arm64"}) {
			t.Errorf("Expected linux/arm64, got %v", summary.Manifest.Platforms)
		}
	})

	t.Run("FailsWhenAnImageLacksTheArchitecture", func(t *testing.T) {
		// Given an index for arm64 only and an amd64 context
		up, s := startUpstream(t), newSite(t)
		image, _ := up.pushIndex(t, "example/app", "1.0.0", "arm64")

		// When building the bundle
		_, err := s.build(image)

		// Then the error names the image and the architecture
		expectError(t, err, "example/app", "amd64")
	})

	t.Run("AddsNoFileOnASecondBuild", func(t *testing.T) {
		// Given a finished bundle with a pinned image, a chart and a boot file
		up, s := startUpstream(t), newSite(t)
		image, digest := up.pushImage(t, "example/app", "1.0.0")
		image.Digest = digest
		helm, _ := up.addChart(t, "cert-manager", "v1.17.0")
		file := up.addFile("/talos/node.ova", []byte("a virtual machine"))
		first := s.mustBuild(t, image, helm, file)
		before := s.bundleFiles(t)

		// When building again
		second := s.mustBuild(t, image, helm, file)

		// Then each layer and boot file stays, the digest is the same, and the web server sends no file again
		for path, modified := range s.bundleFiles(t) {
			old, ok := before[path]
			if !ok || strings.HasPrefix(path, "oci/blobs/") && !old.Equal(modified) {
				t.Errorf("Expected no change to %s", path)
			}
		}
		if first.Digest != second.Digest {
			t.Errorf("Expected digest %s, got %s", first.Digest, second.Digest)
		}
		if up.requests["/talos/node.ova"] != 1 {
			t.Errorf("Expected one download, got %d", up.requests["/talos/node.ova"])
		}
	})

	t.Run("RepairsADamagedFile", func(t *testing.T) {
		// Given a finished bundle whose boot file has other content
		up, s := startUpstream(t), newSite(t)
		file := up.addFile("/talos/node.ova", []byte("a virtual machine"))
		s.mustBuild(t, file)
		writeFile(t, filepath.Join(s.options.Output, "boot", "node.ova"), "damaged")

		// When building again
		s.mustBuild(t, file)

		// Then the bundle has the correct content
		if got := string(s.read(t, "boot/node.ova")); got != "a virtual machine" {
			t.Errorf("Expected the boot file, got %q", got)
		}
	})

	t.Run("FailsWhenABootFileHasOtherContent", func(t *testing.T) {
		// Given a boot file whose content does not match its tag
		up, s := startUpstream(t), newSite(t)
		file := up.addFile("/talos/node.ova", []byte("a virtual machine"))
		up.files["/talos/node.ova"] = []byte("something else")

		// When building the bundle
		_, err := s.build(file)

		// Then the error names the file, and the bundle does not have it
		expectError(t, err, "node.ova", file.Digest)
		if _, statErr := os.Stat(filepath.Join(s.options.Output, "boot", "node.ova")); !errors.Is(statErr, fs.ErrNotExist) {
			t.Errorf("Expected no boot file, got %v", statErr)
		}
	})

	t.Run("GivesFilesWithOneNameTheirOwnPaths", func(t *testing.T) {
		// Given two boot files whose URLs end with the same name
		up, s := startUpstream(t), newSite(t)
		first := up.addFile("/a/node.ova", []byte("first"))
		second := up.addFile("/b/node.ova", []byte("second"))

		// When building the bundle
		s.mustBuild(t, first, second)

		// Then the second file has the start of its digest in its name
		path := "boot/" + strings.TrimPrefix(second.Digest, "sha256:")[:12] + "-node.ova"
		if string(s.read(t, "boot/node.ova")) != "first" || string(s.read(t, path)) != "second" {
			t.Error("Expected both files")
		}
	})

	t.Run("TriesAFailedDownloadAgain", func(t *testing.T) {
		// Given a web server that fails once
		up, s := startUpstream(t), newSite(t)
		file := up.addFile("/talos/node.ova", []byte("a virtual machine"))
		up.failures["/talos/node.ova"] = 1

		// When building the bundle
		s.mustBuild(t, file)

		// Then the build asks a second time
		if up.requests["/talos/node.ova"] != 2 {
			t.Errorf("Expected two requests, got %d", up.requests["/talos/node.ova"])
		}
	})

	t.Run("NamesAnArtifactThatItCannotBundle", func(t *testing.T) {
		up := startUpstream(t)
		git := inventory.Entry{Kind: inventory.KindChart, Transport: inventory.TransportGit,
			Reference: "https://git.example.com/charts", Name: "web", Version: "main"}
		helm, _ := up.addChart(t, "web", "1.0.0")
		helm.Version = ">=1.0.0"
		for name, entry := range map[string]inventory.Entry{
			"git":           git,
			"exact chart":   helm,
			"tag":           ociEntry(inventory.KindImage, up.registry+"/example/untagged", ""),
			"MANIFEST":      ociEntry(inventory.KindImage, up.registry+"/example/missing", "1.0.0"),
			"has no digest": ociEntry(inventory.KindImage, "bad reference", "1.0.0"),
		} {
			// Given a context with one artifact that a bundle cannot have
			s := newSite(t)

			// When building the bundle
			_, err := s.build(entry)

			// Then the error names the artifact
			if err == nil || !strings.Contains(err.Error(), entry.Reference) {
				t.Errorf("Expected an error that names %s for %s, got %v", entry.Reference, name, err)
			}
		}
	})

	t.Run("RefusesAURLWithAPassword", func(t *testing.T) {
		// Given a file whose URL has a user name and a password
		up, s := startUpstream(t), newSite(t)
		file := up.addFile("/disk.ova", []byte("disk"))
		file.Reference = strings.Replace(file.Reference, "http://", "http://bob:invented-password@", 1)

		// When building the bundle
		_, err := s.build(file)

		// Then the error names the file without the password, and nothing was downloaded
		expectError(t, err, "/disk.ova", "user name or a password")
		if err != nil && strings.Contains(err.Error(), "invented-password") {
			t.Errorf("Expected no password in the error, got %v", err)
		}
		if n := up.requests["/disk.ova"]; n != 0 {
			t.Errorf("Expected no request, got %d", n)
		}
	})

	t.Run("KeepsTheBytesOfACompressedResponse", func(t *testing.T) {
		// Given a server that labels a gzip file as a compressed response when the client accepts gzip
		data := tarball(t, map[string]string{"a": "b"})
		web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
				w.Header().Set("Content-Encoding", "gzip")
			}
			_, _ = w.Write(data)
		}))
		t.Cleanup(web.Close)
		s := newSite(t)

		// When building the bundle
		summary := s.mustBuild(t, inventory.Entry{Kind: inventory.KindFile, Transport: inventory.TransportHTTP,
			Reference: web.URL + "/x.tgz", Name: "x.tgz", Version: "v1", Digest: digestOf(data)})

		// Then the bundle has the file as the server stores it
		if got := s.read(t, summary.Manifest.Artifacts[0].Path); !bytes.Equal(got, data) {
			t.Errorf("Expected %d bytes, got %d", len(data), len(got))
		}
	})

	t.Run("CopiesTheBlueprintThatIsInTheCache", func(t *testing.T) {
		// Given a blueprint tag that moved after the cache got its content
		up, s := startUpstream(t), newSite(t)
		core, cached := up.pushImage(t, "example/core", "v1.0.0")
		core.Kind = inventory.KindBlueprint
		up.pushImage(t, "example/core", "v1.0.0")
		inCache := core
		inCache.Digest = cached

		// When building the bundle
		summary, err := s.builder.Build(context.Background(), &inventory.Result{
			Inventory: inventory.Inventory{Context: "site", Artifacts: []inventory.Entry{core}},
			Tree: inventory.SourceTree{Name: "site",
				Sources: []inventory.SourceTree{{Name: "core", Entry: inCache}}},
		}, s.options)

		// Then the bundle has the content of the cache
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if got := summary.Manifest.Artifacts[0].Digest; got != cached {
			t.Errorf("Expected %s, got %s", cached, got)
		}
	})

	t.Run("RefusesASourceWithNoArtifactList", func(t *testing.T) {
		// Given an inventory that could not read a source
		s := newSite(t)

		// When building the bundle
		_, err := s.builder.Build(context.Background(), &inventory.Result{Unread: []string{"local"}}, s.options)

		// Then the error names the source, and there is no bundle
		expectError(t, err, "local")
		if _, statErr := os.Stat(s.options.Output); !errors.Is(statErr, fs.ErrNotExist) {
			t.Errorf("Expected no bundle, got %v", statErr)
		}
	})

	t.Run("FailsWhenAPlainImageHasAnotherArchitecture", func(t *testing.T) {
		// Given an image with no index whose config names arm64, and a context for amd64
		up, s := startUpstream(t), newSite(t)
		s.values["workstation.arch"] = "amd64"
		img, err := random.Image(64, 1)
		if err != nil {
			t.Fatal(err)
		}
		img, err = mutate.ConfigFile(img, &v1.ConfigFile{OS: "linux", Architecture: "arm64"})
		if err != nil {
			t.Fatal(err)
		}
		if err := remote.Write(up.reference(t, "example/plain", "1.0.0"), img); err != nil {
			t.Fatal(err)
		}

		// When building the bundle
		_, err = s.build(ociEntry(inventory.KindImage, up.registry+"/example/plain", "1.0.0"))

		// Then the error names the image and the missing architecture
		expectError(t, err, "example/plain", "linux/amd64")
	})

	t.Run("NamesBlueprintsWithTheSameLastSegmentInFull", func(t *testing.T) {
		// Given two blueprints named core, and one that no other blueprint shares a name with
		up, s := startUpstream(t), newSite(t)
		var entries []inventory.Entry
		for _, repository := range []string{"one/core", "two/core", "one/other"} {
			entry, _ := up.pushImage(t, repository, "v1.0.0")
			entry.Kind = inventory.KindBlueprint
			entries = append(entries, entry)
		}

		// When building the bundle
		versions := s.mustBuild(t, entries...).Manifest.Versions

		// Then each blueprint has its own version
		for _, want := range []string{up.registry + "/one/core", up.registry + "/two/core", "other"} {
			if versions[want] != "v1.0.0" {
				t.Errorf("Expected a version for %s, got %v", want, versions)
			}
		}
	})

	t.Run("ReplacesABootFileWithNewContent", func(t *testing.T) {
		// Given a finished bundle, and a boot file that has new content at the same URL
		up, s := startUpstream(t), newSite(t)
		s.mustBuild(t, up.addFile("/talos.ova", []byte("first image")))
		before := s.bundleFiles(t)
		current := up.addFile("/talos.ova", []byte("second image"))

		// When building in the same directory
		s.mustBuild(t, current)

		// Then the bundle has the new content and no other new file
		if got := string(s.read(t, "boot/talos.ova")); got != "second image" {
			t.Errorf("Expected the new content, got %q", got)
		}
		if after := s.bundleFiles(t); len(after) != len(before) {
			t.Errorf("Expected %d files, got %v", len(before), after)
		}
	})

	t.Run("RefusesANewVersionBeforeADownload", func(t *testing.T) {
		// Given a finished bundle, and a context whose image and boot file have new versions
		up, s := startUpstream(t), newSite(t)
		old, _ := up.pushImage(t, "example/app", "1.0.0")
		s.mustBuild(t, old, up.addFile("/talos.ova", []byte("first image")))
		before := s.bundleFiles(t)
		current, _ := up.pushImage(t, "example/app", "2.0.0")
		boot := up.addFile("/talos.ova", []byte("second image"))
		requests := up.requests["/talos.ova"]

		// When building in the same directory
		_, err := s.build(current, boot)

		// Then the error names the older image, and the build downloads and changes nothing
		expectError(t, err, "example/app 1.0.0")
		if up.requests["/talos.ova"] != requests {
			t.Error("Expected no download")
		}
		if after := s.bundleFiles(t); !maps.Equal(before, after) {
			t.Errorf("Expected the files %v, got %v", before, after)
		}
	})

	t.Run("NamesAFileThatNoArtifactUses", func(t *testing.T) {
		// Given a directory with a layer of an older build and no bundle.json
		up, s := startUpstream(t), newSite(t)
		stale := "oci/blobs/sha256/" + strings.Repeat("a", 64)
		writeFile(t, filepath.Join(s.options.Output, filepath.FromSlash(stale)), "older layer")
		before := s.bundleFiles(t)
		entry, _ := up.pushImage(t, "example/app", "1.0.0")

		// When building in that directory
		_, err := s.build(entry)

		// Then the error names the layer, and the directory has the same files as before
		expectError(t, err, stale)
		if after := s.bundleFiles(t); !maps.Equal(before, after) {
			t.Errorf("Expected the files %v, got %v", before, after)
		}
	})
}

func TestBuilder_Build_Restore(t *testing.T) {
	for name, fail := range map[string]func(up *upstream, s *site) []inventory.Entry{
		"WhenAnotherBootFileFails": func(up *upstream, _ *site) []inventory.Entry {
			missing := up.addFile("/other.ova", []byte("other image"))
			delete(up.files, "/other.ova")
			return []inventory.Entry{missing}
		},
		"WhenTheReleaseDoesNotExist": func(_ *upstream, s *site) []inventory.Entry {
			s.builder.Version = "9.9.9"
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Given a finished bundle, a boot file with new content, and a later step that fails
			up, s := startUpstream(t), newSite(t)
			up.addRelease(t, "1.2.3")
			s.options.Binaries, s.builder.Version, s.builder.ReleaseURL = "", "1.2.3", up.web+"/releases"
			s.mustBuild(t, up.addFile("/talos.ova", []byte("first image")))
			before := s.bundleFiles(t)
			current := up.addFile("/talos.ova", []byte("second image"))
			extra := fail(up, s)

			// When building in the same directory
			_, err := s.build(append(extra, current)...)

			// Then the build fails and the older bundle has its own files
			if err == nil {
				t.Fatal("Expected an error")
			}
			if got := string(s.read(t, "boot/talos.ova")); got != "first image" {
				t.Errorf("Expected the older content, got %q", got)
			}
			if after := s.bundleFiles(t); !maps.Equal(before, after) {
				t.Errorf("Expected the files %v, got %v", before, after)
			}
		})
	}

	t.Run("DeletesTheOlderContentThatAStoppedBuildLeft", func(t *testing.T) {
		// Given a bundle, and a build that stopped after it replaced one file and moved another one
		up, s := startUpstream(t), newSite(t)
		entries := []inventory.Entry{
			up.addFile("/talos.ova", []byte("image")), up.addFile("/other.ova", []byte("other image")),
		}
		s.mustBuild(t, entries...)
		before := s.bundleFiles(t)
		boot := filepath.Join(s.options.Output, "boot")
		writeFile(t, filepath.Join(boot, "talos.ova.old"), "older image")
		if err := os.Rename(filepath.Join(boot, "other.ova"), filepath.Join(boot, "other.ova.old")); err != nil {
			t.Fatal(err)
		}

		// When building again
		s.mustBuild(t, entries...)

		// Then the bundle has the same files as before the stopped build
		if after := s.bundleFiles(t); len(after) != len(before) {
			t.Errorf("Expected %d files, got %v", len(before), after)
		}
	})
}

func TestBuilder_Build_Release(t *testing.T) {
	t.Run("CopiesTheProgramsOfTheRelease", func(t *testing.T) {
		// Given a release build of windsor
		up, s := startUpstream(t), newSite(t)
		up.addRelease(t, "1.2.3")
		s.options.Binaries, s.builder.Version, s.builder.ReleaseURL = "", "1.2.3", up.web+"/releases"

		// When building the bundle
		summary := s.mustBuild(t)

		// Then bin/ has the program of each platform
		for path, want := range map[string]string{
			"bin/darwin_arm64/windsor": "darwin program", "bin/linux_amd64/windsor": "linux program",
			"bin/windows_amd64/windsor.exe": "windows program",
		} {
			if got := string(s.read(t, path)); got != want {
				t.Errorf("Expected %q in %s, got %q", want, path, got)
			}
		}
		if summary.Manifest.Development || summary.Manifest.Versions["windsor"] != "1.2.3" {
			t.Errorf("Expected release 1.2.3, got %+v", summary.Manifest)
		}
	})

	t.Run("FailsWhenAnArchiveDoesNotMatchItsChecksum", func(t *testing.T) {
		// Given a release with one changed archive
		up, s := startUpstream(t), newSite(t)
		up.addRelease(t, "1.2.3")
		up.files["/releases/v1.2.3/windsor_1.2.3_linux_amd64.tar.gz"] = tarball(t, map[string]string{"windsor": "changed"})
		s.options.Binaries, s.builder.Version, s.builder.ReleaseURL = "", "1.2.3", up.web+"/releases"

		// When building the bundle
		_, err := s.build()

		// Then the error names the archive
		expectError(t, err, "windsor_1.2.3_linux_amd64.tar.gz", "checksums")
	})

	t.Run("FailsWhenAnArchiveHasNoProgram", func(t *testing.T) {
		// Given a release whose first archive has no program
		up, s := startUpstream(t), newSite(t)
		up.addRelease(t, "1.2.3")
		data := tarball(t, map[string]string{"README.md": "text"})
		up.files["/releases/v1.2.3/windsor_1.2.3_darwin_arm64.tar.gz"] = data
		up.files["/releases/v1.2.3/windsor_1.2.3_checksums.txt"] = []byte(
			strings.TrimPrefix(digestOf(data), "sha256:") + "  windsor_1.2.3_darwin_arm64.tar.gz\n")
		s.options.Binaries, s.builder.Version, s.builder.ReleaseURL = "", "1.2.3", up.web+"/releases"

		// When building the bundle
		_, err := s.build()

		// Then the error names the archive
		expectError(t, err, "windsor_1.2.3_darwin_arm64.tar.gz", "has no windsor")
	})

	t.Run("FailsWhenTheReleaseDoesNotExist", func(t *testing.T) {
		// Given a version with no release
		up, s := startUpstream(t), newSite(t)
		s.options.Binaries, s.builder.Version, s.builder.ReleaseURL = "", "9.9.9", up.web+"/releases"

		// When building the bundle
		_, err := s.build()

		// Then the error names the release file
		expectError(t, err, "windsor_9.9.9_checksums.txt")
	})
}

func TestBuilder_Build_Archive(t *testing.T) {
	t.Run("WritesOneArchive", func(t *testing.T) {
		// Given a build with an archive
		up, s := startUpstream(t), newSite(t)
		image, _ := up.pushImage(t, "example/app", "1.0.0")
		s.options.Archive = true

		// When building the bundle
		summary := s.mustBuild(t, image)

		// Then the archive has every file of the bundle under the name of the directory
		if !slices.Equal(summary.Archives, []string{s.options.Output + ".tar"}) {
			t.Fatalf("Expected one archive, got %v", summary.Archives)
		}
		file, err := os.Open(summary.Archives[0])
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		checkArchive(t, s, file)
	})

	t.Run("CutsTheArchiveIntoParts", func(t *testing.T) {
		// Given a build with parts of 1000 bytes
		up, s := startUpstream(t), newSite(t)
		image, _ := up.pushImage(t, "example/app", "1.0.0")
		s.options.Archive, s.options.Split = true, 1000

		// When building the bundle
		summary := s.mustBuild(t, image)

		// Then each part except the last has 1000 bytes, and the joined parts are the archive
		var joined []byte
		for i, part := range summary.Archives {
			data, err := os.ReadFile(part)
			if err != nil {
				t.Fatal(err)
			}
			if part != fmt.Sprintf("%s.tar.%03d", s.options.Output, i+1) {
				t.Errorf("Expected part %d, got %s", i+1, part)
			}
			if i < len(summary.Archives)-1 && len(data) != 1000 {
				t.Errorf("Expected 1000 bytes in %s, got %d", part, len(data))
			}
			joined = append(joined, data...)
		}
		checkArchive(t, s, bytes.NewReader(joined))
	})

	t.Run("FailsWhenThereAreTooManyParts", func(t *testing.T) {
		// Given a build with parts of 10 bytes
		s := newSite(t)
		s.options.Archive, s.options.Split = true, 10

		// When building the bundle
		_, err := s.build()

		// Then the error gives the limit, and no part stays
		expectError(t, err, "999 parts")
		if parts, _ := filepath.Glob(s.options.Output + ".tar*"); len(parts) != 0 {
			t.Errorf("Expected no parts, got %d", len(parts))
		}
	})

	t.Run("LeavesNoPartWhenTheBuildStops", func(t *testing.T) {
		// Given a build with an archive whose context is already canceled
		s := newSite(t)
		s.options.Archive = true
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		// When building the bundle
		_, err := s.builder.Build(ctx, &inventory.Result{}, s.options)

		// Then the build stops, and no archive or partial file stays
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Expected a canceled build, got %v", err)
		}
		if parts, _ := filepath.Glob(s.options.Output + ".tar*"); len(parts) != 0 {
			t.Errorf("Expected no archive, got %v", parts)
		}
	})

	t.Run("NamesTheFilesOfAnOlderBuild", func(t *testing.T) {
		// Given a signed bundle with an archive in two parts
		s := newSignedSite(t)
		s.options.Archive = true
		s.mustBuild(t)
		writeFile(t, s.options.Output+".tar.002", "old")
		writeFile(t, s.options.Output+".tar.gz", "another file")

		// When building it again with no archive, and then also with no signature
		s.options.Archive = false
		signed := s.mustBuild(t)
		s.options.Signer = nil
		unsigned := s.mustBuild(t)

		// Then each summary names the files that the build did not write, and the files stay
		if len(signed.Warnings) != 1 || !strings.Contains(signed.Warnings[0], s.options.Output+".tar and 1 more") {
			t.Errorf("Expected a warning about the archive, got %q", signed.Warnings)
		}
		if len(unsigned.Warnings) != 2 || !strings.Contains(unsigned.Warnings[1], s.sheet()) {
			t.Errorf("Expected a warning about the archive and the trust sheet, got %q", unsigned.Warnings)
		}
		for _, name := range []string{s.options.Output + ".tar", s.options.Output + ".tar.002", s.sheet()} {
			if _, err := os.Stat(name); err != nil {
				t.Errorf("Expected %s to stay, got %v", name, err)
			}
		}
	})

	t.Run("GivesNoWarningForTheFilesOfAnotherBundle", func(t *testing.T) {
		// Given a trust sheet of another bundle in the parent directory
		s := newSite(t)
		writeFile(t, s.sheet(), "another bundle")

		// When building a bundle with no signature
		summary := s.mustBuild(t)

		// Then there is no warning
		if len(summary.Warnings) != 0 {
			t.Errorf("Expected no warning, got %q", summary.Warnings)
		}
	})

	t.Run("KeepsAnExistingArchive", func(t *testing.T) {
		// Given a part of an older archive
		s := newSite(t)
		s.options.Archive = true
		writeFile(t, s.options.Output+".tar.002", "old")

		// When building the bundle
		_, err := s.build()

		// Then the build stops before it writes
		expectError(t, err, ".tar.002 already exists")
		if _, statErr := os.Stat(s.options.Output); !errors.Is(statErr, fs.ErrNotExist) {
			t.Errorf("Expected no bundle, got %v", statErr)
		}
	})
}

func TestBuilder_Check(t *testing.T) {
	t.Run("AcceptsAContext", func(t *testing.T) {
		// Given a context, a new output directory and the binaries
		s := newSite(t)

		// When checking the options
		err := s.builder.Check(s.options)

		// Then there is no error
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
	})

	for name, tc := range map[string]struct {
		change func(t *testing.T, s *site)
		want   []string
	}{
		"RefusesOpenTofu": {
			change: func(_ *testing.T, s *site) {
				s.tools.GetTerraformCommandFunc = func() string { return "tofu" }
			},
			want: []string{"OpenTofu"},
		},
		"RefusesAnUnknownArchitecture": {
			change: func(_ *testing.T, s *site) { s.values["platform"], s.values["proxmox.arch"] = "proxmox", "riscv64" },
			want:   []string{"riscv64"},
		},
		"RefusesADevelopmentBuildWithNoBinaries": {
			change: func(_ *testing.T, s *site) { s.options.Binaries = "" },
			want:   []string{"development build"},
		},
		"NamesAMissingBinary": {
			change: func(t *testing.T, s *site) {
				if err := os.Remove(filepath.Join(s.options.Binaries, "windows_amd64", "windsor.exe")); err != nil {
					t.Fatal(err)
				}
			},
			want: []string{"windows_amd64/windsor.exe"},
		},
		"NamesASecretInPlainText": {
			change: func(t *testing.T, s *site) {
				writeFile(t, filepath.Join(s.context, "values.yaml"), "dns:\n  token: invented-token\n")
			},
			want: []string{"dns.token"},
		},
		"RefusesABlueprintURLWithAPassword": {
			change: func(t *testing.T, s *site) {
				writeFile(t, filepath.Join(s.context, "blueprint.yaml"),
					"sources:\n  - url: https://bob:invented-token@git.example.com/core.git\n")
			},
			want: []string{"blueprint.yaml", "2"},
		},
		"RefusesABlueprintURLWithATokenAsUserName": {
			change: func(t *testing.T, s *site) {
				writeFile(t, filepath.Join(s.context, "blueprint.yaml"), "url: https://invented-token@git.example.com/core\n")
			},
			want: []string{"blueprint.yaml"},
		},
		"RefusesInvalidValues": {
			change: func(t *testing.T, s *site) {
				writeFile(t, filepath.Join(s.context, "values.yaml"), "dns: [")
			},
			want: []string{"values.yaml"},
		},
		"RefusesTheCurrentDirectory": {
			change: func(_ *testing.T, s *site) { s.options.Output = "./" },
			want:   []string{"own directory"},
		},
		"NamesAFileThatABundleDoesNotHave": {
			change: func(t *testing.T, s *site) {
				writeFile(t, filepath.Join(s.options.Output, "notes.txt"), "text")
			},
			want: []string{"notes.txt"},
		},
		"RefusesAFileAsOutput": {
			change: func(t *testing.T, s *site) { writeFile(t, s.options.Output, "text") },
			want:   []string{"failed to read"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Given a context that cannot make a bundle
			s := newSite(t)
			tc.change(t, s)

			// When checking the options
			err := s.builder.Check(s.options)

			// Then the error gives the cause and no secret
			expectError(t, err, tc.want...)
			if strings.Contains(err.Error(), "invented-token") {
				t.Errorf("Expected no secret in %v", err)
			}
		})
	}

	t.Run("AcceptsAURLWithNoPassword", func(t *testing.T) {
		// Given a blueprint with an SSH URL, and with a URL that reads its password from a secret
		s := newSite(t)
		writeFile(t, filepath.Join(s.context, "blueprint.yaml"), "a: ssh://git@git.example.com/core.git\n"+
			"b: https://bob:${secret(\"git\")}@git.example.com/core.git\nc: https://git.example.com/a@b\n")

		// When checking the options
		err := s.builder.Check(s.options)

		// Then there is no error
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
	})

	t.Run("AcceptsAContextWithNoValues", func(t *testing.T) {
		// Given a context with no values.yaml
		s := newSite(t)
		if err := os.Remove(filepath.Join(s.context, "values.yaml")); err != nil {
			t.Fatal(err)
		}

		// When checking the options
		err := s.builder.Check(s.options)

		// Then there is no error
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
	})
}

func TestSummary_String(t *testing.T) {
	t.Run("CountsEachKindOfArtifact", func(t *testing.T) {
		// Given a bundle with two images, a chart and the core blueprint
		summary := &airgap.Summary{Directory: "/bundle", Digest: "sha256:abc", Size: 4_100_000_000,
			Archives: []string{"/bundle.tar.001"},
			Manifest: airgap.Manifest{Versions: map[string]string{"windsor": "1.2.3", "core": "v0.10.0"},
				Artifacts: []airgap.Artifact{{Kind: inventory.KindImage}, {Kind: inventory.KindImage},
					{Kind: inventory.KindChart}, {Kind: inventory.KindBlueprint}}}}

		// When printing it
		got := summary.String()

		// Then it has each fact, and says how the site can check a bundle with no signature
		want := "Contents    core v0.10.0, 2 images, 1 chart\nSize        4.1 GB\nDigest      sha256:abc\n" +
			"Signature   none, because --key is not set. The bundle does not prove who built it.\n" +
			"            To check its files at the site, run windsor bundle inspect with --allow-unsigned.\n" +
			"            Send the digest to the site by a different path than the disk.\n" +
			"Directory   /bundle\nArchive     /bundle.tar.001\n"
		if got != want {
			t.Errorf("Expected %q, got %q", want, got)
		}
	})

	t.Run("ShowsTheKeyAndTheTrustSheetOfASignedBundle", func(t *testing.T) {
		// Given a signed bundle
		summary := &airgap.Summary{Directory: "/bundle", Digest: "sha256:abc", Key: "SHA256:key", Sheet: "/trust-sheet.html"}

		// When printing it
		got := summary.String()

		// Then the summary has the key and the sheet, and does not mention a missing signature
		for _, want := range []string{"Key         SHA256:key\n", "Trust sheet /trust-sheet.html\n"} {
			if !strings.Contains(got, want) {
				t.Errorf("Expected %q in %q", want, got)
			}
		}
		if strings.Contains(got, "--allow-unsigned") {
			t.Errorf("Expected no text about --allow-unsigned in %q", got)
		}
	})
}

func TestParseSize(t *testing.T) {
	t.Run("ReadsAUnit", func(t *testing.T) {
		for text, want := range map[string]int64{
			"4GB": 4_000_000_000, "700mb": 700_000_000, "2GiB": 2 << 30, "4GiB": 4<<30 - 1,
		} {
			// Given a size with a unit
			// When parsing it
			got, err := airgap.ParseSize(text)

			// Then the result is in bytes
			if err != nil || got != want {
				t.Errorf("Expected %d for %s, got %d %v", want, text, got, err)
			}
		}
	})

	t.Run("RefusesAnInvalidSize", func(t *testing.T) {
		for _, text := range []string{"", "large", "0", "1KB", "-4GB", "99EiB"} {
			// Given a size that is no size or is too small
			// When parsing it
			_, err := airgap.ParseSize(text)

			// Then the error names it
			expectError(t, err, fmt.Sprintf("%q", text))
		}
	})
}

// =============================================================================
// Test Helpers
// =============================================================================

// checkArchive fails the test when the archive does not have the same files as the bundle of s.
func checkArchive(t *testing.T, s *site, in io.Reader) {
	t.Helper()
	files := s.bundleFiles(t)
	reader := tar.NewReader(in)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		path := strings.TrimPrefix(header.Name, "bundle/")
		content, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := files[path]; !ok || !bytes.Equal(content, s.read(t, path)) {
			t.Errorf("Expected %s with the content of the bundle", header.Name)
		}
		delete(files, path)
	}
	if len(files) != 0 {
		t.Errorf("Expected every file in the archive, missing %v", files)
	}
}
