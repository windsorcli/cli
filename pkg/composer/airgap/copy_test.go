package airgap_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	cliconfig "github.com/windsorcli/cli/api/config/v1alpha2"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer/airgap"
	"github.com/windsorcli/cli/pkg/composer/inventory"
	"github.com/windsorcli/cli/pkg/runtime"
)

// =============================================================================
// Test Setup
// =============================================================================

// siteRegistry is the registry of a site. It records each blob that it stores.
type siteRegistry struct {
	host    string
	handler http.Handler
	server  *httptest.Server
	mu      sync.Mutex
	blobs   []string
	onBlob  func(count int)
	answer  func(r *http.Request) (status int, body string)
}

// startSiteRegistry starts an empty registry.
func startSiteRegistry(t *testing.T) *siteRegistry {
	t.Helper()
	s := &siteRegistry{}
	content := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	s.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.answer != nil {
			if status, body := s.answer(r); status != 0 {
				w.WriteHeader(status)
				_, _ = io.WriteString(w, body)
				return
			}
		}
		response := &statusRecorder{ResponseWriter: w}
		content.ServeHTTP(response, r)
		if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/blobs/uploads/") &&
			response.status == http.StatusCreated {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.blobs = append(s.blobs, r.URL.Query().Get("digest"))
			if s.onBlob != nil {
				s.onBlob(len(s.blobs))
			}
		}
	})
	s.serve(t)
	return s
}

// serve starts a server for the registry.
func (s *siteRegistry) serve(t *testing.T) {
	t.Helper()
	s.server = httptest.NewServer(s.handler)
	t.Cleanup(s.server.Close)
	s.host = strings.TrimPrefix(s.server.URL, "http://")
}

// restart closes the server and starts a new one on the same content. Close waits for the requests in
// progress, so a request that the client canceled cannot store a blob after restart returns.
func (s *siteRegistry) restart(t *testing.T) {
	t.Helper()
	s.server.Close()
	s.serve(t)
}

// statusRecorder keeps the status of a response.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

// digest returns the digest that the registry has for reference, or an empty string.
func (s *siteRegistry) digest(t *testing.T, reference string) string {
	t.Helper()
	ref, err := name.ParseReference(s.host + "/" + reference)
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := remote.Head(ref)
	if err != nil {
		return ""
	}
	return descriptor.Digest.String()
}

// copyTo copies the bundle of s to destination.
func (s *site) copyTo(ctx context.Context, destination string) (*airgap.CopySummary, error) {
	copier, err := airgap.NewCopierTo(destination)
	if err != nil {
		return nil, err
	}
	return copier.Copy(ctx, s.options.Output)
}

// copyToContext copies the bundle of s to the registries of its context.
func (s *site) copyToContext(registries map[string]string) (*airgap.CopySummary, error) {
	header := &cliconfig.Context{Registries: map[string]cliconfig.Registry{}}
	for host, endpoint := range registries {
		header.Registries[host] = cliconfig.Registry{Endpoint: &endpoint}
	}
	s.handler.GetHeaderFunc = func() *cliconfig.Context { return header }
	copier, err := airgap.NewCopier(&runtime.Runtime{ConfigHandler: s.handler})
	if err != nil {
		return nil, err
	}
	return copier.Copy(context.Background(), s.options.Output)
}

// expectRemedy fails the test when the remedy of err does not have text.
func expectRemedy(t *testing.T, err error, text string) {
	t.Helper()
	if found := werror.Find(err); found == nil || !strings.Contains(found.Remediation, text) {
		t.Errorf("Expected the remedy %q, got %v", text, err)
	}
}

// =============================================================================
// Test Constructor
// =============================================================================

func TestNewCopierTo(t *testing.T) {
	for _, value := range []string{"", "http://", "registry.example.com/Upper Case", "https://"} {
		t.Run("Refuses"+value, func(t *testing.T) {
			// Given a value that is not a registry

			// When a copier is made
			_, err := airgap.NewCopierTo(value)

			// Then the error says so
			expectError(t, err, "is not a registry")
		})
	}
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestCopier_Copy(t *testing.T) {
	t.Run("GivesEachArtifactItsDigestAndTag", func(t *testing.T) {
		// Given a bundle with an image, an index, a chart, and a file
		u, s, r := startUpstream(t), newSite(t), startSiteRegistry(t)
		image, imageDigest := u.pushImage(t, "library/nginx", "1.0.0")
		index, children := u.pushIndex(t, "library/redis", "2.0.0", "amd64")
		chart, _ := u.addChart(t, "cert-manager", "v1.17.0")
		file := u.addFile("/node.ova", []byte("node image"))
		built := s.mustBuild(t, image, index, chart, file)

		// When the copy runs with a path on the registry
		summary, err := s.copyTo(context.Background(), "http://"+r.host+"/windsor/")

		// Then each artifact has the digest of bundle.json, by tag and by digest
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		places := map[string]string{
			"windsor/library/nginx:1.0.0":          imageDigest,
			"windsor/library/redis:2.0.0":          "",
			"windsor/cert-manager:v1.17.0":         "",
			"windsor/library/nginx@" + imageDigest: imageDigest,
		}
		for _, a := range built.Manifest.Artifacts {
			switch {
			case strings.HasSuffix(a.Reference, "library/redis"):
				places["windsor/library/redis:2.0.0"] = a.Digest
			case a.Kind == inventory.KindChart:
				places["windsor/cert-manager:v1.17.0"] = a.Digest
			}
		}
		for place, want := range places {
			if got := r.digest(t, place); got == "" || got != want {
				t.Errorf("Expected %s to have the digest %s, got %q", place, want, got)
			}
		}
		if got := r.digest(t, "windsor/library/redis@"+children["amd64"]); got != children["amd64"] {
			t.Errorf("Expected the amd64 image in the registry, got %q", got)
		}
		if summary.Artifacts != 3 || summary.Files != 1 || int(summary.Sent) != len(r.blobs) {
			t.Errorf("Expected 3 artifacts, 1 file, and %d sent blobs, got %+v", len(r.blobs), summary)
		}
	})

	t.Run("ContinuesAfterABreakAndSendsNoBlobAgain", func(t *testing.T) {
		// Given a copy that stops after three blobs
		u, s, r := startUpstream(t), newSite(t), startSiteRegistry(t)
		var entries []inventory.Entry
		digests := map[string]string{}
		for _, repository := range []string{"app/one", "app/two", "app/three", "app/four"} {
			entry, digest := u.pushImage(t, repository, "1.0.0")
			entries, digests[repository] = append(entries, entry), digest
		}
		s.mustBuild(t, entries...)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r.onBlob = func(count int) {
			if count == 3 {
				cancel()
			}
		}
		if _, err := s.copyTo(ctx, "http://"+r.host); err == nil {
			t.Fatal("Expected the first copy to stop")
		}
		r.restart(t)
		first := len(r.blobs)
		r.onBlob = nil

		// When the copy runs again
		summary, err := s.copyTo(context.Background(), "http://"+r.host)

		// Then it sends only the other blobs, and each image has its digest
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if unique := slices.Compact(slices.Sorted(slices.Values(r.blobs))); len(unique) != len(r.blobs) {
			t.Errorf("Expected each blob once, got %d uploads of %d blobs", len(r.blobs), len(unique))
		}
		if int(summary.Sent) != len(r.blobs)-first || summary.Skipped < 3 {
			t.Errorf("Expected %d sent blobs and 3 or more skipped blobs, got %+v", len(r.blobs)-first, summary)
		}
		for repository, want := range digests {
			if got := r.digest(t, repository+":1.0.0"); got != want {
				t.Errorf("Expected %s to have the digest %s, got %q", repository, want, got)
			}
		}
	})

	t.Run("SendsNothingToAFullRegistry", func(t *testing.T) {
		// Given a registry that has the bundle
		u, s, r := startUpstream(t), newSite(t), startSiteRegistry(t)
		image, _ := u.pushImage(t, "library/nginx", "1.0.0")
		s.mustBuild(t, image)
		if _, err := s.copyTo(context.Background(), "http://"+r.host); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		r.blobs = nil

		// When the copy runs again
		summary, err := s.copyTo(context.Background(), "http://"+r.host)

		// Then the registry receives no blob
		if err != nil || len(r.blobs) != 0 || summary.Sent != 0 || summary.SentBytes != 0 {
			t.Errorf("Expected no sent blob, got %v, %+v, and %v", r.blobs, summary, err)
		}
	})

	t.Run("WritesNoTagThatAlreadyNamesTheArtifact", func(t *testing.T) {
		// Given a registry with immutable tags that has the bundle
		u, s, r := startUpstream(t), newSite(t), startSiteRegistry(t)
		image, digest := u.pushImage(t, "library/nginx", "1.0.0")
		s.mustBuild(t, image)
		if _, err := s.copyTo(context.Background(), "http://"+r.host); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		r.answer = func(req *http.Request) (int, string) {
			if req.Method == http.MethodPut && strings.HasSuffix(req.URL.Path, "/manifests/1.0.0") {
				return http.StatusBadRequest, ""
			}
			return 0, ""
		}

		// When the copy runs again
		_, err := s.copyTo(context.Background(), "http://"+r.host)

		// Then it succeeds and the tag names the image
		if got := r.digest(t, "library/nginx:1.0.0"); err != nil || got != digest {
			t.Errorf("Expected the tag %s and no error, got %q and %v", digest, got, err)
		}
	})

	t.Run("MovesATagThatNamesAnotherImage", func(t *testing.T) {
		// Given a registry whose tag names an older image
		u, r := startUpstream(t), startSiteRegistry(t)
		older, newer := newSite(t), newSite(t)
		image, _ := u.pushImage(t, "library/nginx", "1.0.0")
		older.mustBuild(t, image)
		if _, err := older.copyTo(context.Background(), "http://"+r.host); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		image, digest := u.pushImage(t, "library/nginx", "1.0.0")
		newer.mustBuild(t, image)

		// When the newer bundle is copied
		_, err := newer.copyTo(context.Background(), "http://"+r.host)

		// Then the tag names the newer image
		if got := r.digest(t, "library/nginx:1.0.0"); err != nil || got != digest {
			t.Errorf("Expected the tag %s and no error, got %q and %v", digest, got, err)
		}
	})

	t.Run("UsesTheRegistriesOfTheContext", func(t *testing.T) {
		// Given a context with an endpoint for every registry and one for charts
		u, s, r := startUpstream(t), newSite(t), startSiteRegistry(t)
		image, digest := u.pushImage(t, "library/nginx", "1.0.0")
		chart, _ := u.addChart(t, "cert-manager", "v1.17.0")
		s.mustBuild(t, image, chart)
		s.values["charts.registry"] = "http://" + r.host + "/charts"

		// When the copy runs with no destination
		_, err := s.copyToContext(map[string]string{"*": "http://" + r.host + "/mirror"})

		// Then images go to the endpoint, and charts go to charts.registry
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if got := r.digest(t, "mirror/library/nginx:1.0.0"); got != digest {
			t.Errorf("Expected the digest %s, got %q", digest, got)
		}
		if r.digest(t, "charts/cert-manager:v1.17.0") == "" {
			t.Error("Expected the chart in charts.registry")
		}
	})

	t.Run("NamesAnArtifactWithNoRegistry", func(t *testing.T) {
		// Given a context with no registries
		u, s := startUpstream(t), newSite(t)
		image, _ := u.pushImage(t, "library/nginx", "1.0.0")
		other, _ := u.pushImage(t, "library/redis", "1.0.0")
		s.mustBuild(t, image, other)

		// When the copy runs with no destination
		_, err := s.copyToContext(nil)

		// Then the error names one artifact and the number of artifacts
		expectError(t, err, "no registry for 2 artifacts", "library/")
	})

	t.Run("NamesAChartWithNoRegistry", func(t *testing.T) {
		// Given a context with an endpoint for images only
		u, s, r := startUpstream(t), newSite(t), startSiteRegistry(t)
		chart, _ := u.addChart(t, "cert-manager", "v1.17.0")
		s.mustBuild(t, chart)

		// When the copy runs with no destination
		_, err := s.copyToContext(map[string]string{"*": "http://" + r.host})

		// Then the error names the chart
		expectError(t, err, "no registry for the chart")
	})

	t.Run("RefusesTwoImagesWithOneDestination", func(t *testing.T) {
		// Given two upstream registries with a different image under one name
		one, two, s, r := startUpstream(t), startUpstream(t), newSite(t), startSiteRegistry(t)
		first, _ := one.pushImage(t, "library/nginx", "1.0.0")
		second, _ := two.pushImage(t, "library/nginx", "1.0.0")
		s.mustBuild(t, first, second)

		// When the copy runs
		_, err := s.copyTo(context.Background(), "http://"+r.host)

		// Then it stops before it sends a blob
		expectError(t, err, "have the same destination", one.registry, two.registry)
		if len(r.blobs) != 0 {
			t.Errorf("Expected no sent blob, got %v", r.blobs)
		}
	})

	t.Run("RefusesADamagedLayer", func(t *testing.T) {
		// Given a bundle whose layer has one changed byte
		u, s, r := startUpstream(t), newSite(t), startSiteRegistry(t)
		image, digest := u.pushImage(t, "library/nginx", "1.0.0")
		s.mustBuild(t, image)
		var manifest struct{ Layers []struct{ Digest string } }
		if err := json.Unmarshal(
			s.read(t, "oci/blobs/sha256/"+strings.TrimPrefix(digest, "sha256:")),
			&manifest,
		); err != nil {
			t.Fatal(err)
		}
		layer := "oci/blobs/sha256/" + strings.TrimPrefix(manifest.Layers[0].Digest, "sha256:")
		data := s.read(t, layer)
		data[len(data)/2] ^= 1
		if err := os.WriteFile(filepath.Join(s.options.Output, layer), data, 0600); err != nil {
			t.Fatal(err)
		}
		var received atomic.Bool
		r.answer = func(request *http.Request) (int, string) {
			if request.Method != http.MethodPatch {
				return 0, ""
			}
			body, err := io.ReadAll(request.Body)
			if err != nil {
				return http.StatusBadRequest, ""
			}
			if bytes.Equal(body, data) {
				received.Store(true)
			}
			request.Body = io.NopCloser(bytes.NewReader(body))
			return 0, ""
		}

		// When the copy runs
		_, err := s.copyTo(context.Background(), "http://"+r.host)

		// Then the error names the file, and the registry has no such image and did not receive the whole layer
		expectError(t, err, layer, "damaged")
		r.restart(t)
		if received.Load() {
			t.Errorf("Expected the registry not to receive all of %s", layer)
		}
		if got := r.digest(t, "library/nginx:1.0.0"); got != "" {
			t.Errorf("Expected no image in the registry, got %s", got)
		}
	})

	for _, test := range []struct {
		name   string
		change func(path string, data []byte) error
	}{
		{"ALongerLayer", func(path string, data []byte) error { return os.WriteFile(path, append(data, 'x'), 0600) }},
		{"AMuchLongerLayer", func(path string, _ []byte) error { return os.Truncate(path, 256<<20) }},
		{"AShorterLayer", func(path string, data []byte) error { return os.WriteFile(path, data[:len(data)/2], 0600) }},
		{"AMissingLayer", func(path string, _ []byte) error { return os.Remove(path) }},
	} {
		t.Run("Refuses"+test.name, func(t *testing.T) {
			// Given a bundle with one bad layer file
			u, s, r := startUpstream(t), newSite(t), startSiteRegistry(t)
			image, digest := u.pushImage(t, "library/nginx", "1.0.0")
			s.mustBuild(t, image)
			var manifest struct{ Layers []struct{ Digest string } }
			path := "oci/blobs/sha256/" + strings.TrimPrefix(digest, "sha256:")
			if err := json.Unmarshal(s.read(t, path), &manifest); err != nil {
				t.Fatal(err)
			}
			layer := "oci/blobs/sha256/" + strings.TrimPrefix(manifest.Layers[0].Digest, "sha256:")
			if err := test.change(filepath.Join(s.options.Output, layer), s.read(t, layer)); err != nil {
				t.Fatal(err)
			}

			// When the copy runs
			_, err := s.copyTo(context.Background(), "http://"+r.host)

			// Then the error names the file, and the registry does not have the layer
			expectError(t, err, layer, "damaged")
			r.restart(t)
			if slices.Contains(r.blobs, manifest.Layers[0].Digest) {
				t.Errorf("Expected the registry not to have %s", layer)
			}
		})
	}

	t.Run("RefusesARegistryWithNoHost", func(t *testing.T) {
		// Given a chart registry with no domain, which a client reads as a path on Docker Hub
		t.Setenv("DOCKER_CONFIG", t.TempDir())
		t.Setenv("HOME", t.TempDir())
		u, s := startUpstream(t), newSite(t)
		chart, _ := u.addChart(t, "cert-manager", "v1.17.0")
		s.mustBuild(t, chart)
		s.values["charts.registry"] = "harbor/charts"
		copier, err := airgap.NewCopier(&runtime.Runtime{ConfigHandler: s.handler})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		// When the copy runs
		_, err = copier.Copy(ctx, s.options.Output)

		// Then it stops before it connects
		expectError(t, err, "harbor/charts", "invalid destination")
	})

	t.Run("RefusesAPathThatLeavesTheRegistryPath", func(t *testing.T) {
		// Given a bundle manifest with a reference that goes up from its path
		u, s, r := startUpstream(t), newSite(t), startSiteRegistry(t)
		image, _ := u.pushImage(t, "library/nginx", "1.0.0")
		s.mustBuild(t, image)
		changed := strings.ReplaceAll(string(s.read(t, "bundle.json")), "library/nginx", "../nginx")
		writeFile(t, filepath.Join(s.options.Output, "bundle.json"), changed)

		// When the copy runs
		_, err := s.copyTo(context.Background(), "http://"+r.host+"/windsor")

		// Then it stops before it sends a blob
		expectError(t, err, "invalid destination")
		if len(r.blobs) != 0 {
			t.Errorf("Expected no sent blob, got %v", r.blobs)
		}
	})

	t.Run("TellsHowToSeparateTwoImagesWithTo", func(t *testing.T) {
		// Given two upstream registries with a different image under one name
		one, two, s, r := startUpstream(t), startUpstream(t), newSite(t), startSiteRegistry(t)
		first, _ := one.pushImage(t, "library/nginx", "1.0.0")
		second, _ := two.pushImage(t, "library/nginx", "1.0.0")
		s.mustBuild(t, first, second)

		// When the copy runs with one registry
		_, err := s.copyTo(context.Background(), "http://"+r.host)

		// Then the remedy does not send the user to the context only
		expectRemedy(t, err, "Remove --to")
	})

	t.Run("TellsHowToSeparateTwoCharts", func(t *testing.T) {
		// Given two chart repositories with a different chart under one name
		one, two, s, r := startUpstream(t), startUpstream(t), newSite(t), startSiteRegistry(t)
		first, _ := one.addChart(t, "web", "1.0.0")
		second, _ := two.pushImage(t, "charts/web", "1.0.0")
		second.Kind, second.Name = inventory.KindChart, "web"
		s.mustBuild(t, first, second)
		s.values["charts.registry"] = "http://" + r.host
		copier, err := airgap.NewCopier(&runtime.Runtime{ConfigHandler: s.handler})
		if err != nil {
			t.Fatal(err)
		}

		// When the copy runs
		_, err = copier.Copy(context.Background(), s.options.Output)

		// Then the remedy does not name the registries entries
		expectRemedy(t, err, "Remove one of the two charts")
	})

	t.Run("RefusesADamagedManifest", func(t *testing.T) {
		// Given a bundle whose manifest has other content
		u, s, r := startUpstream(t), newSite(t), startSiteRegistry(t)
		image, digest := u.pushImage(t, "library/nginx", "1.0.0")
		s.mustBuild(t, image)
		path := "oci/blobs/sha256/" + strings.TrimPrefix(digest, "sha256:")
		if err := os.WriteFile(filepath.Join(s.options.Output, path), []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}

		// When the copy runs
		_, err := s.copyTo(context.Background(), "http://"+r.host)

		// Then the error names the file
		expectError(t, err, path, "damaged")
	})

	t.Run("SendsTheImageOfOneArchitecture", func(t *testing.T) {
		// Given a bundle for amd64 with a multi-platform image
		u, s, r := startUpstream(t), newSite(t), startSiteRegistry(t)
		index, children := u.pushIndex(t, "library/redis", "2.0.0", "amd64", "arm64")
		s.mustBuild(t, index)

		// When the copy runs
		_, err := s.copyTo(context.Background(), "http://"+r.host)

		// Then the tag in the registry names the amd64 image, and the registry has no arm64 image
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if got := r.digest(t, "library/redis:2.0.0"); got != children["amd64"] {
			t.Errorf("Expected %s, got %q", children["amd64"], got)
		}
		if got := r.digest(t, "library/redis@"+children["arm64"]); got != "" {
			t.Errorf("Expected no arm64 image in the registry, got %q", got)
		}
	})

	t.Run("RefusesToReplaceTheImageOfAnotherArchitecture", func(t *testing.T) {
		// Given a registry with the arm64 image from another bundle, under a tag that no digest pins
		u, s, r := startUpstream(t), newSite(t), startSiteRegistry(t)
		index, children := u.pushIndex(t, "library/redis", "2.0.0", "amd64", "arm64")
		s.options.Arch = "arm64"
		s.mustBuild(t, index)
		if _, err := s.copyTo(context.Background(), "http://"+r.host); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		s.options.Arch, s.options.Output = "amd64", filepath.Join(t.TempDir(), "second")
		s.mustBuild(t, index)

		// When the copy of a bundle for amd64 runs
		_, err := s.copyTo(context.Background(), "http://"+r.host)

		// Then the copy stops, and the tag still names the arm64 image
		expectError(t, err, "library/redis", "linux/arm64", "linux/amd64")
		if got := r.digest(t, "library/redis:2.0.0"); got != children["arm64"] {
			t.Errorf("Expected %s, got %q", children["arm64"], got)
		}
	})

	t.Run("KeepsTheTagThatHasEveryPlatformOfTheImage", func(t *testing.T) {
		// Given a registry with the image from a bundle for all architectures
		u, s, r := startUpstream(t), newSite(t), startSiteRegistry(t)
		index, _ := u.pinnedIndex(t, "library/redis")
		untagged := index
		untagged.Digest = ""
		s.options.Arch = airgap.AllArchitectures
		s.mustBuild(t, untagged)
		if _, err := s.copyTo(context.Background(), "http://"+r.host); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		s.options.Arch, s.options.Output = "amd64", filepath.Join(t.TempDir(), "second")
		s.mustBuild(t, untagged)

		// When the copy of a bundle for amd64 runs
		_, err := s.copyTo(context.Background(), "http://"+r.host)

		// Then the copy succeeds, and the tag still names the index
		if got := r.digest(t, "library/redis:1.0.0"); err != nil || got != index.Digest {
			t.Errorf("Expected %s, got %q and %v", index.Digest, got, err)
		}
	})

	t.Run("RefusesToReplaceTheCompleteBlueprintOfAnotherVersion", func(t *testing.T) {
		// Given a registry whose tag names a blueprint that no build changed
		u, s, r := startUpstream(t), newSite(t), startSiteRegistry(t)
		index, _ := u.pinnedIndex(t, "library/redis")
		old := u.pushArchive(t, inventory.KindBlueprint, "example/core", map[string]string{"values.yaml": "old"})
		s.mustBuildSource(t, old)
		if _, err := s.copyTo(context.Background(), "http://"+r.host); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		core := u.pushArchive(t, inventory.KindBlueprint, "example/core", map[string]string{"values.yaml": index.Digest})
		s.options.Output = filepath.Join(t.TempDir(), "second")
		s.mustBuildSource(t, core, index)

		// When the copy of a bundle for amd64 runs
		_, err := s.copyTo(context.Background(), "http://"+r.host)

		// Then the copy stops, and the tag still names the old blueprint
		expectError(t, err, "example/core", "every platform", "linux/amd64")
		if got := r.digest(t, "example/core:v1.0.0"); got != old.Digest {
			t.Errorf("Expected %s, got %q", old.Digest, got)
		}
	})

	t.Run("QuotesThePlatformOfTheImageInTheRegistry", func(t *testing.T) {
		// Given a registry whose image has a platform with a terminal control sequence
		u, s, r := startUpstream(t), newSite(t), startSiteRegistry(t)
		index, _ := u.pushIndex(t, "library/redis", "1.0.0", "amd64", "arm64")
		s.options.Arch = "amd64"
		s.mustBuild(t, index)
		hostile, err := mutate.ConfigFile(empty.Image, &v1.ConfigFile{OS: "linux", Architecture: "\x1b[2Jarm64"})
		if err != nil {
			t.Fatal(err)
		}
		tag, err := name.NewTag(r.host+"/library/redis:1.0.0", name.Insecure)
		if err != nil {
			t.Fatal(err)
		}
		if err := remote.Write(tag, hostile); err != nil {
			t.Fatal(err)
		}

		// When the copy runs
		_, err = s.copyTo(context.Background(), "http://"+r.host)

		// Then the error has the platform with no control character
		expectError(t, err, `"linux/\x1b[2Jarm64"`, "linux/amd64")
		if strings.Contains(err.Error(), "\x1b") {
			t.Errorf("Expected no control character, got %q", err)
		}
	})

	t.Run("RefusesABlueprintDigestThatIsAPath", func(t *testing.T) {
		// Given a bundle whose manifest gives a path as the digest of a changed blueprint
		u, s, r := startUpstream(t), newSite(t), startSiteRegistry(t)
		index, _ := u.pinnedIndex(t, "library/redis")
		core := u.pushArchive(t, inventory.KindBlueprint, "example/core", map[string]string{"values.yaml": index.Digest})
		digest := artifact(t, s.mustBuildSource(t, core, index), core).Digest
		if _, err := s.copyTo(context.Background(), "http://"+r.host); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		manifest := strings.ReplaceAll(string(s.read(t, airgap.ManifestName)), digest, "sha256:../../../outside")
		if err := os.WriteFile(filepath.Join(s.options.Output, airgap.ManifestName), []byte(manifest), 0600); err != nil {
			t.Fatal(err)
		}

		// When the copy runs
		_, err := s.copyTo(context.Background(), "http://"+r.host)

		// Then the error names the manifest
		expectError(t, err, airgap.ManifestName, "invalid digest")
	})

	t.Run("SendsEveryPlatformOfAnIndex", func(t *testing.T) {
		// Given a bundle for all architectures with a multi-platform image
		u, s, r := startUpstream(t), newSite(t), startSiteRegistry(t)
		s.options.Arch = airgap.AllArchitectures
		index, children := u.pinnedIndex(t, "library/redis")
		s.mustBuild(t, index)

		// When the copy runs
		_, err := s.copyTo(context.Background(), "http://"+r.host)

		// Then the registry has the index with its digest, and each image
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if got := r.digest(t, "library/redis:1.0.0"); got != index.Digest {
			t.Errorf("Expected %s, got %q", index.Digest, got)
		}
		for architecture, digest := range children {
			if got := r.digest(t, "library/redis@"+digest); got != digest {
				t.Errorf("Expected the %s image in the registry, got %q", architecture, got)
			}
		}
	})

	for first, name := range map[string]string{
		"arm64":                 "RefusesToReplaceTheBlueprintOfAnotherArchitecture",
		airgap.AllArchitectures: "RefusesToReplaceTheCompleteBlueprint",
	} {
		t.Run(name, func(t *testing.T) {
			// Given a registry with a blueprint from a bundle for other architectures
			u, s, r := startUpstream(t), newSite(t), startSiteRegistry(t)
			index, children := u.pinnedIndex(t, "library/redis")
			index.Version = ""
			core := u.pushArchive(t, inventory.KindBlueprint, "example/core", map[string]string{"values.yaml": index.Digest})
			s.options.Arch = first
			s.mustBuildSource(t, core, index)
			if _, err := s.copyTo(context.Background(), "http://"+r.host); err != nil {
				t.Fatalf("Expected no error, got %v", err)
			}
			before := r.digest(t, "example/core:v1.0.0")
			s.options.Arch, s.options.Output = "amd64", filepath.Join(t.TempDir(), "second")
			s.mustBuildSource(t, core, index)

			// When the copy of a bundle for amd64 runs
			_, err := s.copyTo(context.Background(), "http://"+r.host)

			// Then the copy stops before it changes the registry
			expectError(t, err, "example/core", "linux/amd64")
			expectRemedy(t, err, "--arch all")
			if got := r.digest(t, "example/core:v1.0.0"); got != before {
				t.Errorf("Expected the tag to stay at %s, got %s", before, got)
			}
			if first == "arm64" && r.digest(t, "library/redis@"+children["amd64"]) != "" {
				t.Error("Expected no amd64 image in the registry")
			}
		})
	}

	t.Run("ReplacesTheBlueprintOfOneArchitectureWithTheCompleteOne", func(t *testing.T) {
		// Given a registry with a blueprint for amd64, and a bundle for all architectures
		u, s, r := startUpstream(t), newSite(t), startSiteRegistry(t)
		index, _ := u.pinnedIndex(t, "library/redis")
		core := u.pushArchive(t, inventory.KindBlueprint, "example/core", map[string]string{"values.yaml": index.Digest})
		s.mustBuildSource(t, core, index)
		for range 2 {
			if _, err := s.copyTo(context.Background(), "http://"+r.host); err != nil {
				t.Fatalf("Expected no error, got %v", err)
			}
		}
		s.options.Arch, s.options.Output = airgap.AllArchitectures, filepath.Join(t.TempDir(), "second")
		s.mustBuildSource(t, core, index)

		// When the copy runs
		_, err := s.copyTo(context.Background(), "http://"+r.host)

		// Then the tag names the original blueprint
		if got := r.digest(t, "example/core:v1.0.0"); err != nil || got != core.Digest {
			t.Errorf("Expected %s, got %s and %v", core.Digest, got, err)
		}
	})

	t.Run("NamesTheRegistryThatRefusesTheCredentials", func(t *testing.T) {
		// Given a registry that refuses each request
		u, s, r := startUpstream(t), newSite(t), startSiteRegistry(t)
		image, _ := u.pushImage(t, "library/nginx", "1.0.0")
		s.mustBuild(t, image)
		r.answer = func(q *http.Request) (int, string) {
			if q.URL.Path == "/v2/" {
				return 0, ""
			}
			return http.StatusUnauthorized, `{"errors":[{"code":"UNAUTHORIZED"}]}`
		}

		// When the copy runs
		_, err := s.copyTo(context.Background(), "http://"+r.host)

		// Then the error names the image and the registry
		expectError(t, err, "failed to copy the image", r.host+"/library/nginx")
	})

	t.Run("RefusesADirectoryThatIsNotABundle", func(t *testing.T) {
		// Given an empty directory
		copier, err := airgap.NewCopierTo("registry.example.com")
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// When the copy runs
		_, err = copier.Copy(context.Background(), t.TempDir())

		// Then the error says so
		expectError(t, err, "is not an air-gapped bundle")
	})

	t.Run("RefusesAnArchive", func(t *testing.T) {
		// Given a file
		archive := filepath.Join(t.TempDir(), "bundle.tar")
		writeFile(t, archive, "archive")
		copier, err := airgap.NewCopierTo("registry.example.com")
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// When the copy runs
		_, err = copier.Copy(context.Background(), archive)

		// Then the error says so
		expectError(t, err, "is a file")
	})

	t.Run("RefusesABundleOfAnotherVersion", func(t *testing.T) {
		// Given a bundle.json with an unknown version
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "bundle.json"), `{"version":"v9"}`)
		copier, err := airgap.NewCopierTo("registry.example.com")
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// When the copy runs
		_, err = copier.Copy(context.Background(), dir)

		// Then the error names the version
		expectError(t, err, `"v9"`)
	})
}

func TestCopySummary_String(t *testing.T) {
	t.Run("ShowsTheCounts", func(t *testing.T) {
		// Given a summary
		summary := &airgap.CopySummary{Registries: []string{"registry.example.com"},
			Artifacts: 4, Files: 1, Sent: 1, SentBytes: 2000, Skipped: 7}

		// When it becomes text
		text := summary.String()

		// Then the text has the registry and the counts
		for _, want := range []string{"registry.example.com", "Artifacts   4", "1 blob, 2.0 kB", "7 blobs", "1 file,"} {
			if !strings.Contains(text, want) {
				t.Errorf("Expected %q in:\n%s", want, text)
			}
		}
	})
}
