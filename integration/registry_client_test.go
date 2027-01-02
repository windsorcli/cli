//go:build integration
// +build integration

package integration

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/pem"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/windsorcli/cli/integration/helpers"
)

// =============================================================================
// Test Helpers
// =============================================================================

const originalRegistriesLine = "Reading from the original registries. This command does not use the mirrors in `registries`.\n"

// The login that the test registries accept, and one that they reject. They exist only in this test.
const (
	testRegistryUser     = "test-user"
	testRegistryPassword = "invented-password"
	staleRegistryToken   = "invented-stale-token"
)

// registryAccess is the rule that a clientRegistry applies to the credentials of a request.
type registryAccess int

const (
	openAccess      registryAccess = iota // accepts each request
	loginAccess                           // accepts only the test login
	anonymousAccess                       // accepts only a request with no credentials
)

// clientRegistry is a local registry that holds the windsorcli/core:v0.1.0 blueprint and the example/app:1.0.0 image.
// It counts the requests and the rejected requests that it receives after the setup.
type clientRegistry struct {
	host     string
	core     string // the digest of the blueprint
	caPEM    string
	requests atomic.Int32
	rejected atomic.Int32
	hold     atomic.Pointer[func(r *http.Request)] // runs before the registry answers a request
}

// startClientRegistry starts a clientRegistry with the access rule. With useTLS, only a client that trusts caPEM can use it.
func startClientRegistry(t *testing.T, access registryAccess, useTLS bool) *clientRegistry {
	t.Helper()
	reg := &clientRegistry{}
	var ready atomic.Bool
	backend := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ready.Load() {
			reg.requests.Add(1)
			if hold := reg.hold.Load(); hold != nil {
				(*hold)(r)
			}
			user, password, _ := r.BasicAuth()
			loggedIn := user == testRegistryUser && password == testRegistryPassword
			if (access == loginAccess && !loggedIn) || (access == anonymousAccess && r.Header.Get("Authorization") != "") {
				reg.rejected.Add(1)
				w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}
		backend.ServeHTTP(w, r)
	}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	if useTLS {
		server.StartTLS()
		reg.caPEM = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	} else {
		server.Start()
	}
	t.Cleanup(server.Close)
	reg.host = server.Listener.Addr().String()

	img := blueprintImage(t, reg.host)
	digest, err := img.Digest()
	if err != nil {
		t.Fatal(err)
	}
	reg.core = digest.String()
	for _, repo := range []string{"/windsorcli/core:v0.1.0", "/example/app:1.0.0"} {
		ref, err := name.ParseReference(reg.host + repo)
		if err != nil {
			t.Fatal(err)
		}
		if err := remote.Write(ref, img, remote.WithTransport(server.Client().Transport)); err != nil {
			t.Fatalf("push %s: %v", repo, err)
		}
	}
	ready.Store(true)
	return reg
}

// blueprintImage returns an image with one gzipped tar layer that holds a small blueprint with a description.
func blueprintImage(t *testing.T, description string) v1.Image {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for path, content := range map[string]string{
		"metadata.yaml":            "name: core\nversion: v0.1.0\ndescription: " + description + "\n",
		"_template/blueprint.yaml": "kind: Blueprint\napiVersion: blueprints.windsorcli.dev/v1alpha1\nmetadata:\n  name: core\n",
	} {
		if err := tw.WriteHeader(&tar.Header{Name: path, Mode: 0644, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	img, err := mutate.AppendLayers(empty.Image, static.NewLayer(buf.Bytes(), types.DockerLayer))
	if err != nil {
		t.Fatal(err)
	}
	return img
}

// prepareRegistryProject makes a trusted project whose blueprint has the core source on host, and whose
// manifests have an image tag on host. password is the login for host in the Docker config, unless it is empty.
func prepareRegistryProject(t *testing.T, host, password string) (string, []string) {
	t.Helper()
	dir, env := helpers.PrepareFixture(t, "default")
	writeProjectFile(t, dir, "contexts/_template/blueprint.yaml", "kind: Blueprint\napiVersion: blueprints.windsorcli.dev/v1alpha1\n"+
		"metadata:\n  name: client\nsources:\n  - name: core\n    url: oci://"+host+"/windsorcli/core:v0.1.0\n    install: true\n")
	writeProjectFile(t, dir, "contexts/_template/metadata.yaml", "name: client\nversion: v1.0.0\n")
	writeProjectFile(t, dir, "kustomize/app/app.yaml", "image: "+host+"/example/app:1.0.0 # artifact: type=image\n")

	dockerDir := t.TempDir()
	auths := "{}"
	if password != "" {
		auths = `{"` + host + `": {"username": "` + testRegistryUser + `", "password": "` + password + `"}}`
	}
	if err := os.WriteFile(filepath.Join(dockerDir, "config.json"), []byte(`{"auths": `+auths+`}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, append(env, "DOCKER_CONFIG="+dockerDir, "WINDSOR_CONTEXT=local")
}

// registryCommands returns the arguments of each command that uses a registry, by a name for the test.
func registryCommands(dir, host string) map[string][]string {
	return map[string][]string{
		"Push":          {"push", host + "/example/client:v1.0.0"},
		"Bundle":        {"bundle", "-o", filepath.Join(dir, "out.tar.gz")},
		"ShowArtifacts": {"show", "artifacts"},
		"PullBlueprint": {"show", "blueprint"},
	}
}

// cachedCoreDigest returns the digest of the core blueprint of source in the OCI cache of the project in dir.
// source is a registry host, with http:// for an http mirror.
func cachedCoreDigest(t *testing.T, dir, source string) string {
	t.Helper()
	key := strings.NewReplacer("/", "_", ":", "_").Replace(source) + "_windsorcli_core_v0.1.0"
	digest, err := os.ReadFile(filepath.Join(dir, ".windsor", "cache", "oci", key, "digest"))
	if err != nil {
		t.Fatal(err)
	}
	return string(digest)
}

// pushedBOM returns the BOM of the blueprint at ref in a registry.
func pushedBOM(t *testing.T, ref string) extractedBOM {
	t.Helper()
	parsed, err := name.ParseReference(ref)
	if err != nil {
		t.Fatal(err)
	}
	img, err := remote.Image(parsed)
	if err != nil {
		t.Fatal(err)
	}
	layers, err := img.Layers()
	if err != nil {
		t.Fatal(err)
	}
	reader, err := layers[0].Compressed()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "pushed.tar.gz")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return readBOMFromBundle(t, path)
}

// trustedCAValues returns the values that add caPEM to pki.trusted_cas.
func trustedCAValues(caPEM string) string {
	return "pki:\n  trusted_cas:\n    - |\n      " + strings.ReplaceAll(strings.TrimSpace(caPEM), "\n", "\n      ") + "\n"
}

// =============================================================================
// Integration Tests
// =============================================================================

func TestRegistryClient_LogsInRetriesAndTrustsAPrivateCA(t *testing.T) {
	t.Parallel()
	for title, tc := range map[string]struct {
		access       registryAccess
		password     string
		useTLS       bool
		trustCA      bool
		wantRejected bool
		wantErr      bool
	}{
		"Login":              {access: loginAccess, password: testRegistryPassword},
		"FailsWithNoLogin":   {access: loginAccess, wantRejected: true, wantErr: true},
		"RetryWithNoLogin":   {access: anonymousAccess, password: staleRegistryToken, wantRejected: true},
		"PrivateCA":          {useTLS: true, trustCA: true},
		"FailsWithUnknownCA": {useTLS: true, wantErr: true},
	} {
		for command := range registryCommands("", "") {
			t.Run(title+"/"+command, func(t *testing.T) {
				t.Parallel()
				reg := startClientRegistry(t, tc.access, tc.useTLS)
				dir, env := prepareRegistryProject(t, reg.host, tc.password)
				if tc.trustCA {
					appendValues(t, dir, trustedCAValues(reg.caPEM))
				}

				target := reg.host
				if tc.access == anonymousAccess {
					target = startClientRegistry(t, openAccess, false).host
				}
				_, stderr, err := helpers.RunCLI(dir, registryCommands(dir, target)[command], env)
				if (err != nil) != tc.wantErr {
					t.Fatalf("expected an error: %v, got %v\nstderr: %s", tc.wantErr, err, stderr)
				}
				if !tc.wantErr && reg.requests.Load() == 0 {
					t.Error("expected the command to use the registry")
				}
				if tc.wantRejected && reg.rejected.Load() == 0 {
					t.Error("expected the registry to reject a request")
				}
				if tc.password != "" && strings.Contains(string(stderr), tc.password) {
					t.Error("expected no password in the output")
				}
			})
		}
	}
}

func TestRegistryClient_PushFailsWhenTheRegistryRejectsTheLogin(t *testing.T) {
	t.Parallel()
	reg := startClientRegistry(t, anonymousAccess, false)
	dir, env := prepareRegistryProject(t, reg.host, staleRegistryToken)

	_, stderr, err := helpers.RunCLI(dir, registryCommands(dir, reg.host)["Push"], env)
	if err == nil {
		t.Fatal("expected push to fail and not to push without the login")
	}
	if !strings.Contains(string(stderr), "docker login "+reg.host) {
		t.Errorf("expected the docker login hint, got: %s", stderr)
	}
}

func TestRegistryClient_BundleAndPushIgnoreTheMirrors(t *testing.T) {
	t.Parallel()
	for command, usesMirror := range map[string]bool{"Push": false, "Bundle": false, "ShowArtifacts": true, "PullBlueprint": true} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			original := startClientRegistry(t, openAccess, false)
			mirror := startClientRegistry(t, openAccess, false)
			dir, env := prepareRegistryProject(t, original.host, "")
			appendValues(t, dir, "registries:\n  \""+original.host+"\":\n    endpoint: http://"+mirror.host+"\n")

			_, stderr, err := helpers.RunCLI(dir, registryCommands(dir, original.host)[command], env)
			if err != nil {
				t.Fatalf("%s: %v\nstderr: %s", command, err, stderr)
			}

			read, unread := original, mirror
			wantLines := 1
			if usesMirror {
				read, unread = mirror, original
				wantLines = 0
			}
			if read.requests.Load() == 0 {
				t.Error("expected requests to the registry that the command reads")
			}
			if n := unread.requests.Load(); n != 0 {
				t.Errorf("expected no request to the other registry, got %d", n)
			}
			if got := strings.Count(string(stderr), originalRegistriesLine); got != wantLines {
				t.Errorf("expected the notice %d times, got %d\nstderr: %s", wantLines, got, stderr)
			}
		})
	}
}

func TestRegistryClient_BundleAndPushDoNotUseACachedBlueprintFromAMirror(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"Push", "Bundle"} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			original := startClientRegistry(t, openAccess, false)
			mirror := startClientRegistry(t, openAccess, false)
			dir, env := prepareRegistryProject(t, original.host, "")
			appendValues(t, dir, "registries:\n  \""+original.host+"\":\n    endpoint: http://"+mirror.host+"\n")

			for _, args := range [][]string{{"show", "blueprint"}, registryCommands(dir, original.host)[command]} {
				if _, stderr, err := helpers.RunCLI(dir, args, env); err != nil {
					t.Fatalf("%v: %v\nstderr: %s", args, err, stderr)
				}
			}
			for source, want := range map[string]string{"http://" + mirror.host: mirror.core, original.host: original.core} {
				if cached := cachedCoreDigest(t, dir, source); cached != want {
					t.Fatalf("expected the blueprint %s of %s in the cache, got %s", want, source, cached)
				}
			}
			if mirror.core == original.core {
				t.Fatal("expected two different blueprints")
			}

			var bom extractedBOM
			if command == "Bundle" {
				bom = readBOMFromBundle(t, filepath.Join(dir, "out.tar.gz"))
			} else {
				bom = pushedBOM(t, original.host+"/example/client:v1.0.0")
			}
			var found bool
			for _, c := range bom.Components {
				if c.Type == "data" {
					found = strings.Contains(c.Purl, original.core)
				}
			}
			if !found {
				t.Errorf("expected the blueprint of the original registry %s, got %+v", original.core, bom.Components)
			}
		})
	}
}

func TestRegistryClient_BundleAndPushWorkWithNoContext(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"Push", "Bundle"} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			reg := startClientRegistry(t, openAccess, false)
			dir, env := prepareRegistryProject(t, reg.host, "")
			for _, path := range []string{filepath.Join("contexts", "local"), ".windsor"} {
				if err := os.RemoveAll(filepath.Join(dir, path)); err != nil {
					t.Fatal(err)
				}
			}

			_, stderr, err := helpers.RunCLI(dir, registryCommands(dir, reg.host)[command], env)
			if err != nil {
				t.Fatalf("%s: %v\nstderr: %s", command, err, stderr)
			}
			if strings.Contains(string(stderr), "registries") || strings.Contains(string(stderr), "warning") {
				t.Errorf("expected no notice, got: %s", stderr)
			}
		})
	}
}

func TestRegistryClient_BundleIgnoresTheCAsOfAnUntrustedDirectory(t *testing.T) {
	t.Parallel()
	reg := startClientRegistry(t, openAccess, true)
	dir, env := prepareRegistryProject(t, reg.host, "")
	appendValues(t, dir, trustedCAValues(reg.caPEM))
	home := t.TempDir()

	_, stderr, err := helpers.RunCLI(dir, registryCommands(dir, reg.host)["Bundle"], append(env, "HOME="+home, "USERPROFILE="+home))
	if err == nil {
		t.Fatal("expected bundle to fail")
	}
	if !strings.Contains(string(stderr), "pki.trusted_cas is not used") {
		t.Errorf("expected a warning about pki.trusted_cas, got: %s", stderr)
	}
}
