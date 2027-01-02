//go:build integration
// +build integration

package integration

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/windsorcli/cli/integration/helpers"
)

// =============================================================================
// Test Helpers
// =============================================================================

// airGapContents is the part of bundle.cdx.json that the integration tests check.
type airGapContents struct {
	Metadata struct {
		Component struct {
			Name       string           `json:"name"`
			Properties []airGapProperty `json:"properties"`
		} `json:"component"`
	} `json:"metadata"`
	Components []struct {
		Type       string           `json:"type"`
		Name       string           `json:"name"`
		Properties []airGapProperty `json:"properties"`
		Hashes     []struct {
			Content string `json:"content"`
		} `json:"hashes"`
	} `json:"components"`
}

// airGapProperty is one CycloneDX property.
type airGapProperty struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// pushAirGapIndex replaces example/app:1.0.0 in the registry at host with an index for amd64 and arm64.
// It returns the digest of the index and of the image for each CPU type.
func pushAirGapIndex(t *testing.T, host string) (string, map[string]string) {
	t.Helper()
	digests := make(map[string]string)
	var index v1.ImageIndex = empty.Index
	for _, architecture := range []string{"amd64", "arm64"} {
		image, err := mutate.ConfigFile(blueprintImage(t, architecture), &v1.ConfigFile{OS: "linux", Architecture: architecture})
		if err != nil {
			t.Fatal(err)
		}
		digest, err := image.Digest()
		if err != nil {
			t.Fatal(err)
		}
		digests[architecture] = digest.String()
		index = mutate.AppendManifests(index, mutate.IndexAddendum{
			Add: image, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: architecture}},
		})
	}
	ref, err := name.ParseReference(host + "/example/app:1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.WriteIndex(ref, index); err != nil {
		t.Fatal(err)
	}
	digest, err := index.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return digest.String(), digests
}

// useAppInBlueprint adds a kustomization with the image example/app to the blueprint of the project in dir.
func useAppInBlueprint(t *testing.T, dir string) {
	t.Helper()
	path := filepath.Join(dir, "contexts", "_template", "blueprint.yaml")
	blueprint, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	writeProjectFile(t, dir, "contexts/_template/blueprint.yaml", string(blueprint)+"kustomize:\n  - name: app\n    path: app\n")
	writeProjectFile(t, dir, "kustomize/app/kustomization.yaml", "resources:\n  - app.yaml\n")
}

// pushAirGapChart pushes example/charts/web:2.0.0 to the registry at host, as helm push does. Its values pin digest.
func pushAirGapChart(t *testing.T, host, digest string) {
	t.Helper()
	var archive bytes.Buffer
	compressed := gzip.NewWriter(&archive)
	writer := tar.NewWriter(compressed)
	for _, file := range [][2]string{
		{"web/Chart.yaml", "apiVersion: v2\nname: web\nversion: 2.0.0\n"}, {"web/values.yaml", "digest: " + digest + "\n"},
	} {
		header := &tar.Header{Name: file[0], Mode: 0o644, Size: int64(len(file[1])), Typeflag: tar.TypeReg}
		if err := writer.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write([]byte(file[1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(writer.Close(), compressed.Close()); err != nil {
		t.Fatal(err)
	}
	chart, err := mutate.AppendLayers(empty.Image,
		static.NewLayer(archive.Bytes(), "application/vnd.cncf.helm.chart.content.v1.tar+gzip"))
	if err != nil {
		t.Fatal(err)
	}
	ref, err := name.ParseReference(host + "/example/charts/web:2.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(ref, chart); err != nil {
		t.Fatal(err)
	}
}

// readAirGapContents returns the text and the parsed form of bundle.cdx.json in directory.
func readAirGapContents(t *testing.T, directory string) (string, airGapContents) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(directory, "bundle.cdx.json"))
	if err != nil {
		t.Fatal(err)
	}
	var contents airGapContents
	if err := json.Unmarshal(data, &contents); err != nil {
		t.Fatal(err)
	}
	return string(data), contents
}

// =============================================================================
// Tests
// =============================================================================

func TestBundleAirGap_WritesABundleFromTheOriginalRegistries(t *testing.T) {
	t.Parallel()
	for _, arch := range []string{"amd64", "arm64", "all"} {
		t.Run(arch, func(t *testing.T) {
			t.Parallel()
			original := startClientRegistry(t, openAccess, false)
			mirror := startClientRegistry(t, openAccess, false)
			index, images := pushAirGapIndex(t, original.host)
			dir, env := prepareRegistryProject(t, original.host, "")
			useAppInBlueprint(t, dir)
			appendValues(t, dir, "registries:\n  \""+original.host+"\":\n    endpoint: http://"+mirror.host+"\n")
			// The connected command puts the blueprint of the mirror in the cache.
			if _, stderr, err := helpers.RunCLI(dir, []string{"show", "blueprint"}, env); err != nil {
				t.Fatalf("show blueprint: %v\nstderr: %s", err, stderr)
			}
			mirror.requests.Store(0)

			args := []string{"bundle", "--air-gap", "--arch", arch, "-o", "out"}
			stdout, stderr, err := helpers.RunCLI(dir, args, env)
			if err != nil {
				t.Fatalf("bundle: %v\nstderr: %s", err, stderr)
			}

			if n := mirror.requests.Load(); n != 0 {
				t.Errorf("expected no request to the mirror, got %d", n)
			}
			if !strings.Contains(string(stderr), "because --arch selects it") {
				t.Errorf("expected the reason for the CPU type, got: %s", stderr)
			}
			if !strings.Contains(string(stdout), "No command can install from it yet.") {
				t.Errorf("expected a line about the missing parts, got: %s", stdout)
			}

			before, contents := readAirGapContents(t, filepath.Join(dir, "out"))
			if contents.Metadata.Component.Name != "local" {
				t.Errorf("expected the context local, got %+v", contents.Metadata)
			}
			want, wantProperty := images[arch], airGapProperty{Name: "windsor:originalDigest", Value: index}
			if arch == "all" {
				want, wantProperty = index, airGapProperty{}
			}
			found := map[string]bool{}
			for _, component := range contents.Components {
				switch component.Name {
				case original.host + "/example/app":
					found["app"] = true
					if got := "sha256:" + component.Hashes[0].Content; got != want {
						t.Errorf("expected the image %s, got %s", want, got)
					}
					if slices.Contains(component.Properties, wantProperty) != (arch != "all") || arch == "all" && len(component.Properties) > 0 {
						t.Errorf("expected the original digest only after a change, got %+v", component.Properties)
					}
				case original.host + "/windsorcli/core":
					found["core"] = true
					if got := "sha256:" + component.Hashes[0].Content; got != original.core {
						t.Errorf("expected the blueprint %s, got %s", original.core, got)
					}
				case "oci/index.json":
					found["file"] = true
				}
			}
			if len(found) != 3 {
				t.Errorf("expected the image, the blueprint, and index.json, got %v", found)
			}

			if _, stderr, err = helpers.RunCLI(dir, args, env); err == nil || !strings.Contains(string(stderr), "already holds a bundle") {
				t.Errorf("expected the second run to stop, got %v\nstderr: %s", err, stderr)
			}
			if after, _ := readAirGapContents(t, filepath.Join(dir, "out")); after != before {
				t.Error("expected the second run to change nothing")
			}
		})
	}
}

func TestBundleAirGap_PassesWhenNoArtifactIsMissing(t *testing.T) {
	t.Parallel()
	// Given two registries with one mirror, and a facet tag that the trace cannot resolve
	first, second := startClientRegistry(t, openAccess, false), startClientRegistry(t, openAccess, false)
	pushAirGapIndex(t, first.host)
	dir, env := prepareRegistryProject(t, first.host, "")
	useAppInBlueprint(t, dir)
	writeProjectFile(t, dir, "kustomize/app/other.yaml", "image: "+second.host+"/example/app:1.0.0 # artifact: type=image\n")
	writeProjectFile(t, dir, "kustomize/app/kustomization.yaml", "resources:\n  - app.yaml\n  - other.yaml\n")
	writeProjectFile(t, dir, "contexts/_template/facets/open.yaml", "kind: Facet\napiVersion: blueprints.windsorcli.dev/v1alpha1\n"+
		"metadata:\n  name: open\n  # artifact: type=image name="+second.host+"/example/app\n  description: 1.0.0\n")
	appendValues(t, dir, "registries:\n  \""+first.host+"\":\n    endpoint: http://mirror.invalid\n  \""+second.host+"\":\n    endpoint: http://mirror.invalid\n")

	// When two bundles are written inside the context directory
	for _, name := range []string{"bundle-1", "bundle-2"} {
		_, stderr, err := helpers.RunCLI(dir, []string{"bundle", "--air-gap", "--arch", "all", "-o", "contexts/local/" + name}, env)

		// Then each run passes and warns about the tag
		if err != nil {
			t.Fatalf("%s: %v\nstderr: %s", name, err, stderr)
		}
		if !strings.Contains(string(stderr), "level=WARN msg=\"The trace cannot resolve") {
			t.Errorf("expected a warning about the tag, got: %s", stderr)
		}
	}
}

func TestBundleAirGap_SavesAChartAndTellsWhichImageItPins(t *testing.T) {
	t.Parallel()
	// Given a chart that pins an image by the digest of its index
	original := startClientRegistry(t, openAccess, false)
	index, _ := pushAirGapIndex(t, original.host)
	pushAirGapChart(t, original.host, index)
	dir, env := prepareRegistryProject(t, original.host, "")
	useAppInBlueprint(t, dir)
	writeProjectFile(t, dir, "kustomize/app/release.yaml",
		"# artifact: type=chart name=web repo=oci://"+original.host+"/example/charts\nversion: 2.0.0\n")

	// When a bundle is built for one CPU type
	stdout, stderr, err := helpers.RunCLI(dir, []string{"bundle", "--air-gap", "--arch", "amd64", "-o", "out"}, env)

	// Then the chart is in the bundle, and the output names the image that keeps each CPU type
	if err != nil {
		t.Fatalf("bundle: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(string(stdout), "chart: 1") || strings.Contains(string(stdout), "does not have these artifacts") {
		t.Errorf("expected one chart and nothing missing, got: %s", stdout)
	}
	if !strings.Contains(string(stderr), "/example/app:1.0.0 keeps each CPU type") || !strings.Contains(string(stderr), "web:2.0.0") {
		t.Errorf("expected a note about the image that the chart pins, got: %s", stderr)
	}
}

func TestBundleAirGap_TellsAnIncusClusterFromAWorkstation(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{
		"prod":  "for amd64, because it is the default of the platform incus",
		"local": "for " + runtime.GOARCH + ", because the workstation has that CPU type",
	} {
		// Given an incus context, which has a workstation on this machine only when its name is local
		original := startClientRegistry(t, openAccess, false)
		pushAirGapIndex(t, original.host)
		dir, env := prepareRegistryProject(t, original.host, "")
		useAppInBlueprint(t, dir)
		env = append(env, "WINDSOR_CONTEXT="+name)
		if _, stderr, err := helpers.RunCLI(dir, []string{"init", name, "--platform", "incus"}, env); err != nil {
			t.Fatalf("%s: init: %v\nstderr: %s", name, err, stderr)
		}

		// When a bundle is built
		_, stderr, err := helpers.RunCLI(dir, []string{"bundle", "--air-gap", "-o", "out"}, env)

		// Then only the workstation uses the CPU type of this machine
		if err != nil || !strings.Contains(string(stderr), want) {
			t.Errorf("%s: expected %q, got %v\nstderr: %s", name, want, err, stderr)
		}
	}
}

func TestBundleAirGap_RemovesItsFilesAfterAnInterrupt(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("a test cannot send an interrupt to another process on Windows")
	}
	// Given a registry that does not finish the download of the image
	original := startClientRegistry(t, openAccess, false)
	pushAirGapIndex(t, original.host)
	dir, env := prepareRegistryProject(t, original.host, "")
	useAppInBlueprint(t, dir)
	started := make(chan struct{})
	var once sync.Once
	hold := func(r *http.Request) {
		if strings.Contains(r.URL.Path, "/example/app/blobs/") {
			once.Do(func() { close(started) })
			<-r.Context().Done()
		}
	}
	original.hold.Store(&hold)

	// When the command receives an interrupt during the download
	var stderr bytes.Buffer
	cmd := exec.Command(helpers.BinaryPath, "bundle", "--air-gap", "--arch", "all", "-o", "out")
	cmd.Dir, cmd.Env, cmd.Stderr = dir, append(os.Environ(), env...), &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() { finished <- cmd.Wait() }()
	select {
	case <-started:
	case err := <-finished:
		t.Fatalf("expected a download, got %v\nstderr: %s", err, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "out", "oci")); err != nil {
		t.Errorf("expected files during the download, got %v", err)
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	err := <-finished

	// Then it fails, and it leaves no directory
	if err == nil || !strings.Contains(stderr.String(), "An interrupt stopped the command") {
		t.Errorf("expected an error about the interrupt, got %v\nstderr: %s", err, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "out")); !os.IsNotExist(err) {
		t.Errorf("expected no directory, got %v", err)
	}
}

func TestBundleAirGap_StopsWhenADigestHasNoArtifactTag(t *testing.T) {
	t.Parallel()
	original := startClientRegistry(t, openAccess, false)
	dir, env := prepareRegistryProject(t, original.host, "")
	first, second := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	appendValues(t, dir, "first: ghcr.io/example/first@"+first+"\nsecond: ghcr.io/example/second@"+second+"\n")

	_, stderr, err := helpers.RunCLI(dir, []string{"bundle", "--air-gap", "-o", "out"}, env)
	if err == nil {
		t.Fatal("expected the command to stop")
	}
	for _, want := range []string{first, second} {
		if !strings.Contains(string(stderr), want) {
			t.Errorf("expected the digest %s in the error, got: %s", want, stderr)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "out")); !os.IsNotExist(err) {
		t.Errorf("expected no directory, got %v", err)
	}
}

func TestBundleAirGap_RefusesFlagsThatHaveNoEffect(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "default")
	env = append(env, "WINDSOR_CONTEXT=local")
	for want, args := range map[string][]string{
		"needs a directory":     {"bundle", "--air-gap"},
		"--tag has no effect":   {"bundle", "--air-gap", "-o", "out", "-t", "app:v1.0.0"},
		"--arch has no effect":  {"bundle", "--arch", "arm64"},
		`"mips" is not support`: {"bundle", "--air-gap", "-o", "out", "--arch", "mips"},
	} {
		_, stderr, err := helpers.RunCLI(dir, args, env)
		if err == nil || !strings.Contains(string(stderr), want) {
			t.Errorf("expected %q for %v, got %v\nstderr: %s", want, args, err, stderr)
		}
	}
}
