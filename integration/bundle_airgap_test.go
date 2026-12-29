//go:build integration
// +build integration

package integration

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/windsorcli/cli/integration/helpers"
	"github.com/windsorcli/cli/pkg/composer/artifact"
	"sigs.k8s.io/yaml"
)

type bundleManifest struct {
	Context   string `json:"context"`
	Artifacts []struct {
		Kind      string   `json:"kind"`
		Reference string   `json:"reference"`
		Name      string   `json:"name"`
		Version   string   `json:"version"`
		Digest    string   `json:"digest"`
		Manifests []string `json:"manifests"`
		Path      string   `json:"path"`
		Signature struct {
			Status string `json:"status"`
			Reason string `json:"reason"`
		} `json:"signature"`
	} `json:"artifacts"`
	Files []struct {
		Path   string `json:"path"`
		Digest string `json:"digest"`
	} `json:"files"`
}

const nodeImage = "node image"

// prepareAirGapProject copies the show-artifacts fixture and serves its images, chart and file from
// a local server. It returns the project directory, the environment and a directory of binaries.
func prepareAirGapProject(t *testing.T) (dir string, env []string, bin string) {
	t.Helper()
	dir, env = helpers.PrepareFixture(t, "show-artifacts")
	env = append(env, "WINDSOR_CONTEXT=local")

	chart := chartArchive(t)
	mux := http.NewServeMux()
	mux.Handle("/v2/", registry.New())
	mux.HandleFunc("/index.yaml", func(w http.ResponseWriter, _ *http.Request) {
		data, _ := json.Marshal(map[string]any{"apiVersion": "v1", "entries": map[string]any{
			"cert-manager": []map[string]any{{"version": "v1.17.0", "digest": sha256Hex(chart), "urls": []string{"charts/cm.tgz"}}},
		}})
		_, _ = w.Write(data)
	})
	mux.HandleFunc("/charts/cm.tgz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(chart) })
	mux.HandleFunc("/v1/node.ova", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, nodeImage) })
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	host := strings.TrimPrefix(server.URL, "http://")
	replaceInFixture(t, dir, strings.NewReplacer(
		"ghcr.io/example/", host+"/example/",
		"https://charts.jetstack.io", server.URL,
		"https://files.example.com", server.URL,
		strings.Repeat("0a", 32), sha256Hex([]byte(nodeImage)),
	))
	pushTaggedImages(t, dir, host)

	bin = t.TempDir()
	for _, program := range []string{"darwin_arm64/windsor", "linux_amd64/windsor", "windows_amd64/windsor.exe"} {
		writeProjectFile(t, bin, program, strings.Repeat(program, 40000))
	}
	return dir, env, bin
}

// replaceInFixture applies replacer to each YAML and tfvars file in dir.
func replaceInFixture(t *testing.T, dir string, replacer *strings.Replacer) {
	t.Helper()
	for _, path := range filesIn(t, dir) {
		if !slices.Contains([]string{".yaml", ".tfvars"}, filepath.Ext(path)) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, path))
		if err != nil {
			t.Fatal(err)
		}
		writeProjectFile(t, dir, path, replacer.Replace(string(data)))
	}
}

// pushTaggedImages pushes a random image for each image tag in dir to the registry at host.
func pushTaggedImages(t *testing.T, dir, host string) {
	t.Helper()
	tags, err := artifact.ScanTagsDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, tag := range tags {
		if tag.Type != artifact.ArtifactTagImage || !strings.HasPrefix(tag.Name, host) {
			continue
		}
		img, err := random.Image(64, 1)
		if err != nil {
			t.Fatal(err)
		}
		ref, err := name.ParseReference(tag.Name + ":" + tag.Version)
		if err != nil {
			t.Fatal(err)
		}
		if err := remote.Write(ref, img); err != nil {
			t.Fatalf("push %s: %v", ref, err)
		}
	}
}

// pushWorkerIndex replaces the worker image of the fixture with an index for amd64 and arm64. It returns the digest
// of each image by its architecture, and the digest of the index as "all".
func pushWorkerIndex(t *testing.T, dir string) map[string]string {
	t.Helper()
	tags, err := artifact.ScanTagsDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(tags, func(tag artifact.ArtifactTag) bool {
		return strings.HasSuffix(tag.Name, "/example/worker")
	})
	if at < 0 {
		t.Fatal("the fixture has no worker image")
	}
	digests := make(map[string]string)
	record := func(name string, image interface{ Digest() (v1.Hash, error) }) {
		digest, err := image.Digest()
		if err != nil {
			t.Fatal(err)
		}
		digests[name] = digest.String()
	}
	var index v1.ImageIndex = empty.Index
	for _, architecture := range []string{"amd64", "arm64"} {
		img, err := random.Image(64, 1)
		if err != nil {
			t.Fatal(err)
		}
		record(architecture, img)
		index = mutate.AppendManifests(index, mutate.IndexAddendum{Add: img,
			Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: architecture}}})
	}
	record("all", index)
	ref, err := name.ParseReference(tags[at].Name + ":" + tags[at].Version)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.WriteIndex(ref, index); err != nil {
		t.Fatalf("push %s: %v", ref, err)
	}
	return digests
}

// chartArchive returns a packed cert-manager chart.
func chartArchive(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zip := gzip.NewWriter(&buf)
	archive := tar.NewWriter(zip)
	data := "apiVersion: v2\nname: cert-manager\nversion: v1.17.0\n"
	header := &tar.Header{Name: "cert-manager/Chart.yaml", Mode: 0644, Size: int64(len(data))}
	if err := archive.WriteHeader(header); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(archive, data); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zip.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// sha256Hex returns the SHA-256 of data in hexadecimal.
func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// filesIn returns the slash-separated path of each file in dir, relative to dir.
func filesIn(t *testing.T, dir string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		files = append(files, filepath.ToSlash(rel))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// readBundleManifest reads bundle.json from the bundle in dir.
func readBundleManifest(t *testing.T, dir string) bundleManifest {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "bundle.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest bundleManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	return manifest
}

func TestBundleAirGap_HasEveryArtifactOfShowArtifacts(t *testing.T) {
	t.Parallel()
	dir, env, bin := prepareAirGapProject(t)
	out := filepath.Join(t.TempDir(), "site")

	stdout, stderr, err := helpers.RunCLI(dir, []string{"bundle", "--air-gap", "-o", out, "--bin", bin}, env)
	if err != nil {
		t.Fatalf("bundle --air-gap: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(string(stdout), "3 images, 1 chart, 1 file") {
		t.Errorf("the output does not count the artifacts:\n%s", stdout)
	}
	if !strings.Contains(string(stdout), "run windsor bundle inspect with --allow-unsigned") {
		t.Errorf("the output does not say how to check a bundle with no signature:\n%s", stdout)
	}

	shown, stderr, err := helpers.RunCLI(dir, []string{"show", "artifacts", "-o", "yaml"}, env)
	if err != nil {
		t.Fatalf("show artifacts: %v\nstderr: %s", err, stderr)
	}
	var want bundleManifest
	if err := yaml.Unmarshal(shown, &want); err != nil {
		t.Fatal(err)
	}
	manifest := readBundleManifest(t, out)
	keys := func(m bundleManifest) (keys []string) {
		for _, a := range m.Artifacts {
			keys = append(keys, strings.Join([]string{a.Kind, a.Reference, a.Name, a.Version}, " "))
		}
		slices.Sort(keys)
		return keys
	}
	if got, want := keys(manifest), keys(want); !slices.Equal(got, want) {
		t.Errorf("bundle.json has\n%v\nshow artifacts has\n%v", got, want)
	}
	for _, a := range manifest.Artifacts {
		path := filepath.Join(out, "oci", "blobs", "sha256", strings.TrimPrefix(a.Digest, "sha256:"))
		if a.Kind == "file" {
			path = filepath.Join(out, filepath.FromSlash(a.Path))
		}
		data, err := os.ReadFile(path)
		if err != nil || "sha256:"+sha256Hex(data) != a.Digest {
			t.Errorf("%s: %s does not have the content of %s: %v", a.Reference, path, a.Digest, err)
		}
	}
}

func TestBundleAirGap_HasTheImagesOfOneArchitecture(t *testing.T) {
	t.Parallel()
	dir, env, bin := prepareAirGapProject(t)
	writeProjectFile(t, dir, "contexts/local/values.yaml", "platform: vsphere\n")
	digests := pushWorkerIndex(t, dir)
	cases := []struct {
		name string
		args []string
		arch string
		line string
	}{
		{"Default", nil, "amd64", "Cluster images: amd64 (default for vsphere)"},
		{"Arm64", []string{"--arch", "arm64"}, "arm64", "Cluster images: arm64 (from --arch)"},
		{"All", []string{"--arch", "all"}, "all", "Cluster images: all (from --arch)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out := filepath.Join(t.TempDir(), "site")

			args := append([]string{"bundle", "--air-gap", "-o", out, "--bin", bin}, tc.args...)
			stdout, stderr, err := helpers.RunCLI(dir, args, env)

			if err != nil {
				t.Fatalf("bundle --air-gap: %v\nstderr: %s", err, stderr)
			}
			if !strings.Contains(string(stdout)+string(stderr), tc.line) {
				t.Errorf("the output has no %q:\n%s%s", tc.line, stdout, stderr)
			}
			for _, a := range readBundleManifest(t, out).Artifacts {
				if strings.HasSuffix(a.Reference, "/example/worker") && a.Digest != digests[tc.arch] {
					t.Errorf("the worker image has %s, want %s", a.Digest, digests[tc.arch])
				}
			}
			for _, architecture := range []string{"amd64", "arm64"} {
				digest := digests[architecture]
				_, err := os.Stat(filepath.Join(out, "oci", "blobs", "sha256", strings.TrimPrefix(digest, "sha256:")))
				if want := tc.arch == architecture || tc.arch == "all"; want != (err == nil) {
					t.Errorf("the bundle has the %s image: %t, want %t", architecture, err == nil, want)
				}
			}
		})
	}
}

func TestBundleAirGap_ListsEveryFileInTheManifest(t *testing.T) {
	t.Parallel()
	dir, env, bin := prepareAirGapProject(t)
	out := filepath.Join(t.TempDir(), "site")

	if _, stderr, err := helpers.RunCLI(dir, []string{"bundle", "--air-gap", "-o", out, "--bin", bin}, env); err != nil {
		t.Fatalf("bundle --air-gap: %v\nstderr: %s", err, stderr)
	}

	listed := []string{"bundle.json"}
	for _, file := range readBundleManifest(t, out).Files {
		listed = append(listed, file.Path)
		data, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(file.Path)))
		if err != nil || "sha256:"+sha256Hex(data) != file.Digest {
			t.Errorf("%s does not match its digest: %v", file.Path, err)
		}
	}
	written := filesIn(t, out)
	slices.Sort(listed)
	slices.Sort(written)
	if !slices.Equal(listed, written) {
		t.Errorf("bundle.json lists\n%v\nthe directory has\n%v", listed, written)
	}
	for _, path := range []string{"bom.cdx.json", "context/blueprint.yaml", "context/values.yaml", "bin/linux_amd64/windsor"} {
		if !slices.Contains(written, path) {
			t.Errorf("the bundle has no %s", path)
		}
	}
}

func TestBundleAirGap_ChecksTheSignatureOfEachImage(t *testing.T) {
	t.Parallel()
	dir, env, bin := prepareAirGapProject(t)
	out := filepath.Join(t.TempDir(), "site")
	args := []string{"bundle", "--air-gap", "-o", out, "--bin", bin}
	var images []string
	statuses := func() map[string]int {
		if _, stderr, err := helpers.RunCLI(dir, args, env); err != nil {
			t.Fatalf("bundle --air-gap: %v\nstderr: %s", err, stderr)
		}
		counts := make(map[string]int)
		images = nil
		for _, a := range readBundleManifest(t, out).Artifacts {
			if a.Kind == "image" {
				counts[a.Signature.Status]++
				images = append(images, a.Reference)
			}
		}
		return counts
	}

	if got := statuses(); got["unlisted"] != 3 {
		t.Errorf("expected 3 unlisted images with no list, got %v", got)
	}
	prefix := images[0][:strings.LastIndex(images[0], "/")+1]

	writeProjectFile(t, dir, "contexts/_template/signers.yaml", "signers:\n  - prefix: "+prefix+"\n    signed: false\n")
	if got := statuses(); got["unsigned"] != 3 {
		t.Errorf("expected 3 unsigned images, got %v", got)
	}

	writeProjectFile(t, dir, "contexts/_template/signers.yaml", "signers:\n  - prefix: "+prefix+
		"\n    identity: release@example.com\n    issuer: https://issuer.example.com\n")
	_, stderr, err := helpers.RunCLI(dir, args, env)
	if err == nil {
		t.Fatal("expected an error for an image that must have a signature")
	}
	wanted := append([]string{"has no signature", "release@example.com", "--allow-unverified"}, images...)
	for _, want := range wanted {
		if !strings.Contains(string(stderr), want) {
			t.Errorf("expected %q in the error, got: %s", want, stderr)
		}
	}

	_, stderr, err = helpers.RunCLI(dir, append(args, "--allow-unverified"), env)
	if err != nil {
		t.Fatalf("bundle --air-gap --allow-unverified: %v\nstderr: %s", err, stderr)
	}
	report, _, err := helpers.RunCLI(dir, []string{"bundle", "inspect", out, "--allow-unsigned"}, env)
	if err != nil {
		t.Fatalf("bundle inspect: %v\nreport: %s", err, report)
	}
	for _, a := range readBundleManifest(t, out).Artifacts {
		if a.Kind != "image" {
			continue
		}
		if a.Signature.Status != "unverified" || a.Signature.Reason != "the image has no signature" {
			t.Errorf("expected %s to be unverified with a reason, got %+v", a.Reference, a.Signature)
		}
		if !strings.Contains(string(stderr), "--allow-unverified accepted "+a.Reference) {
			t.Errorf("expected a warning for %s, got: %s", a.Reference, stderr)
		}
		if !strings.Contains(string(report), a.Reference) {
			t.Errorf("expected %s in the report, got: %s", a.Reference, report)
		}
	}
}

func TestBundleAirGap_AddsNoLayerInASecondBuild(t *testing.T) {
	t.Parallel()
	dir, env, bin := prepareAirGapProject(t)
	out := filepath.Join(t.TempDir(), "site")
	layout := func() map[string]os.FileInfo {
		if _, stderr, err := helpers.RunCLI(dir, []string{"bundle", "--air-gap", "-o", out, "--bin", bin}, env); err != nil {
			t.Fatalf("bundle --air-gap: %v\nstderr: %s", err, stderr)
		}
		files := make(map[string]os.FileInfo)
		for _, path := range filesIn(t, filepath.Join(out, "oci")) {
			info, err := os.Stat(filepath.Join(out, "oci", path))
			if err != nil {
				t.Fatal(err)
			}
			files[path] = info
		}
		return files
	}

	first := layout()
	second := layout()

	if len(first) != len(second) {
		t.Errorf("oci/ has %d files after the first build and %d after the second", len(first), len(second))
	}
	for path, info := range second {
		if before, ok := first[path]; !ok || !os.SameFile(before, info) || !before.ModTime().Equal(info.ModTime()) {
			t.Errorf("the second build wrote %s", path)
		}
	}
}

func TestBundleAirGap_SplitsTheArchive(t *testing.T) {
	t.Parallel()
	dir, env, bin := prepareAirGapProject(t)
	out := filepath.Join(t.TempDir(), "site")

	args := []string{"bundle", "--air-gap", "-o", out, "--bin", bin, "--archive", "--split", "1MB"}
	if _, stderr, err := helpers.RunCLI(dir, args, env); err != nil {
		t.Fatalf("bundle --archive --split: %v\nstderr: %s", err, stderr)
	}

	parts, err := filepath.Glob(out + ".tar.*")
	if err != nil || len(parts) < 2 {
		t.Fatalf("expected two or more parts, got %v (%v)", parts, err)
	}
	var joined bytes.Buffer
	for _, part := range parts {
		data, err := os.ReadFile(part)
		if err != nil {
			t.Fatal(err)
		}
		if len(data) > 1000000 {
			t.Errorf("%s has %d bytes", part, len(data))
		}
		joined.Write(data)
	}
	var archived []string
	for reader := tar.NewReader(&joined); ; {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("read the joined archive: %v", err)
		}
		if header.Typeflag == tar.TypeReg {
			archived = append(archived, strings.TrimPrefix(header.Name, "site/"))
		}
	}
	written := filesIn(t, out)
	slices.Sort(archived)
	slices.Sort(written)
	if !slices.Equal(archived, written) {
		t.Errorf("the archive has\n%v\nthe directory has\n%v", archived, written)
	}
}

func TestBundleAirGap_StopsBeforeItWritesABundle(t *testing.T) {
	t.Parallel()
	dir, env, bin := prepareAirGapProject(t)
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"DevelopmentBuildWithoutBin", []string{"--air-gap"}, "development build"},
		{"BinWithoutAPlatform", []string{"--air-gap", "--bin", t.TempDir()}, "darwin_arm64"},
		{"ArchiveWithoutAirGap", []string{"--archive"}, "--archive needs --air-gap"},
		{"SplitWithoutArchive", []string{"--air-gap", "--bin", bin, "--split", "1GB"}, "--split needs --archive"},
		{"SplitWithoutAUnit", []string{"--air-gap", "--bin", bin, "--archive", "--split", "lots"}, "lots"},
		{"KeyWithoutAirGap", []string{"--key", "cosign.key"}, "--key needs --air-gap"},
		{"KeyThatIsNotThere", []string{"--air-gap", "--bin", bin, "--key", "missing.key"}, "missing.key"},
		{"AllowUnverifiedWithoutAirGap", []string{"--allow-unverified"}, "--allow-unverified needs --air-gap"},
		{"ArchWithoutAirGap", []string{"--arch", "arm64"}, "--arch needs --air-gap"},
		{"UnknownArch", []string{"--air-gap", "--bin", bin, "--arch", "x86"}, "the architecture x86 is not supported"},
		{"TagWithAirGap", []string{"--air-gap", "--bin", bin, "--tag", "app:v1.0.0"}, "--tag does not work with --air-gap"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out := filepath.Join(t.TempDir(), "site")

			_, stderr, err := helpers.RunCLI(dir, append([]string{"bundle", "-o", out}, tc.args...), env)

			if err == nil || !strings.Contains(string(stderr), tc.want) {
				t.Errorf("expected an error with %q, got %v\nstderr: %s", tc.want, err, stderr)
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Errorf("the command wrote %s", out)
			}
		})
	}
}

func TestBundleAirGap_RefusesABlueprintURLWithAPassword(t *testing.T) {
	t.Parallel()
	dir, env, bin := prepareAirGapProject(t)
	blueprint := filepath.Join(dir, "contexts", "local", "blueprint.yaml")
	data, err := os.ReadFile(blueprint)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	comment := "\n# https://bob:invented-password@git.example.com/core.git\n"
	writeProjectFile(t, dir, "contexts/local/blueprint.yaml", string(data)+comment)
	out := filepath.Join(t.TempDir(), "site")

	_, stderr, err := helpers.RunCLI(dir, []string{"bundle", "--air-gap", "--bin", bin, "-o", out}, env)

	if err == nil || !strings.Contains(string(stderr), "blueprint.yaml has a URL") {
		t.Errorf("expected an error about blueprint.yaml, got %v\nstderr: %s", err, stderr)
	}
	if strings.Contains(string(stderr), "invented-password") {
		t.Errorf("the error repeats the password: %s", stderr)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("the command wrote %s", out)
	}
}
