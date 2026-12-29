//go:build integration
// +build integration

package integration

import (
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
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/windsorcli/cli/integration/helpers"
)

// startCountingRegistry starts an empty registry and returns its URL and the number of blobs that it received.
func startCountingRegistry(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	var uploads atomic.Int64
	content := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/blobs/uploads/") {
			uploads.Add(1)
		}
		content.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return server.URL, &uploads
}

// expectDigests fails the test when the registry lacks an image or a chart of the bundle under its digest.
func expectDigests(t *testing.T, images, charts, bundle string) {
	t.Helper()
	for _, a := range readBundleManifest(t, bundle).Artifacts {
		_, path, _ := strings.Cut(a.Reference, "/")
		place := images + "/" + path
		switch a.Kind {
		case "file":
			continue
		case "chart":
			place = charts + "/" + a.Name
		}
		ref, err := name.ParseReference(strings.TrimPrefix(place, "http://") + "@" + a.Digest)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := remote.Head(ref); err != nil {
			t.Errorf("the registry does not have %s: %v", ref, err)
		}
	}
}

func TestBundleCopy_FillsOneRegistryWithNoProject(t *testing.T) {
	t.Parallel()
	dir, env, bin := prepareAirGapProject(t)
	out := filepath.Join(t.TempDir(), "site")
	if _, stderr, err := helpers.RunCLI(dir, []string{"bundle", "--air-gap", "-o", out, "--bin", bin}, env); err != nil {
		t.Fatalf("bundle --air-gap: %v\nstderr: %s", err, stderr)
	}
	server, uploads := startCountingRegistry(t)
	args := []string{"bundle", "copy", out, "--to", server + "/windsor"}
	bastion := t.TempDir()

	stdout, stderr, err := helpers.RunCLI(bastion, args, nil)
	if err != nil {
		t.Fatalf("bundle copy: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(string(stdout), "Artifacts   4") || !strings.Contains(string(stdout), "Not copied  1 file") {
		t.Errorf("the output does not count the artifacts:\n%s", stdout)
	}
	expectDigests(t, server+"/windsor", server+"/windsor", out)
	if left, err := os.ReadDir(bastion); err != nil || len(left) != 0 {
		t.Errorf("the command wrote %v in the working directory (%v)", left, err)
	}

	sent := uploads.Load()
	if _, stderr, err := helpers.RunCLI(bastion, args, nil); err != nil {
		t.Fatalf("second bundle copy: %v\nstderr: %s", err, stderr)
	}
	if sent == 0 || uploads.Load() != sent {
		t.Errorf("the first copy sent %d blobs and the second sent %d", sent, uploads.Load()-sent)
	}
}

func TestBundleCopy_FillsTheRegistriesOfTheContext(t *testing.T) {
	t.Parallel()
	dir, env, bin := prepareAirGapProject(t)
	out := filepath.Join(t.TempDir(), "site")
	if _, stderr, err := helpers.RunCLI(dir, []string{"bundle", "--air-gap", "-o", out, "--bin", bin}, env); err != nil {
		t.Fatalf("bundle --air-gap: %v\nstderr: %s", err, stderr)
	}

	_, stderr, err := helpers.RunCLI(dir, []string{"bundle", "copy", out}, env)
	if err == nil || !strings.Contains(string(stderr), "no registry for") {
		t.Fatalf("expected an error for a context with no registries, got %v\nstderr: %s", err, stderr)
	}

	server, _ := startCountingRegistry(t)
	appendToValues(t, dir, "registries:\n  \"*\":\n    endpoint: "+server+"/mirror\ncharts:\n  registry: "+server+"/charts\n")
	if _, stderr, err := helpers.RunCLI(dir, []string{"bundle", "copy", out}, env); err != nil {
		t.Fatalf("bundle copy: %v\nstderr: %s", err, stderr)
	}
	expectDigests(t, server+"/mirror", server+"/charts", out)
}

// appendToValues adds text to the values.yaml of the local context.
func appendToValues(t *testing.T, dir, text string) {
	t.Helper()
	path := filepath.Join(dir, "contexts", "local", "values.yaml")
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, []byte("\n"+text)...), 0600); err != nil {
		t.Fatal(err)
	}
}
