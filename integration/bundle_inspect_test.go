//go:build integration
// +build integration

package integration

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/secure-systems-lab/go-securesystemslib/encrypted"

	"github.com/windsorcli/cli/integration/helpers"
	"github.com/windsorcli/cli/pkg/composer/airgap"
)

const keyFilePassword = "a password for tests"

// newKeyFile writes a new cosign private key file. It returns the name of the file and the key fingerprint.
func newKeyFile(t *testing.T) (name, fingerprint string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	public, err := x509.MarshalPKIXPublicKey(key.Public())
	if err != nil {
		t.Fatal(err)
	}
	content, err := encrypted.Encrypt(private, []byte(keyFilePassword))
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	block := pem.EncodeToMemory(&pem.Block{Type: "ENCRYPTED SIGSTORE PRIVATE KEY", Bytes: content})
	writeProjectFile(t, directory, "cosign.key", string(block))
	sum := sha256.Sum256(public)
	return filepath.Join(directory, "cosign.key"), "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

// buildBundle builds a bundle of the air-gap project, signed when key is not empty. It returns the project,
// its environment and the directory of the bundle.
func buildBundle(t *testing.T, key string) (dir string, env []string, out string) {
	t.Helper()
	dir, env, bin := prepareAirGapProject(t)
	out = filepath.Join(t.TempDir(), "site")
	args := []string{"bundle", "--air-gap", "-o", out, "--bin", bin}
	if key != "" {
		args = append(args, "--key", key)
	}
	stdout, stderr, err := helpers.RunCLI(dir, args, append(env, "COSIGN_PASSWORD="+keyFilePassword))
	if err != nil {
		t.Fatalf("bundle --air-gap: %v\nstderr: %s", err, stderr)
	}
	if strings.Contains(string(stdout)+string(stderr), keyFilePassword) {
		t.Error("the command prints the password of the key")
	}
	return dir, env, out
}

// siteEnv returns the environment of a machine with no project and an empty home directory.
func siteEnv(t *testing.T) (dir, home string, env []string) {
	t.Helper()
	dir, home = t.TempDir(), t.TempDir()
	return dir, home, []string{"HOME=" + home, "USERPROFILE=" + home, "WINDSOR_CONTEXT="}
}

func TestBundleInspect_AcceptsASignedBundleWithNoProject(t *testing.T) {
	t.Parallel()
	key, fingerprint := newKeyFile(t)
	_, _, out := buildBundle(t, key)
	dir, home, env := siteEnv(t)
	before := filesIn(t, out)

	stdout, stderr, err := helpers.RunCLI(dir, []string{"bundle", "inspect", out, "--trust-key", fingerprint}, env)

	if err != nil {
		t.Fatalf("bundle inspect: %v\nstderr: %s", err, stderr)
	}
	manifest, err := os.ReadFile(filepath.Join(out, "bundle.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"local", fingerprint, "sha256:" + sha256Hex(manifest), "--trust-key"} {
		if !strings.Contains(string(stdout), want) {
			t.Errorf("the report has no %q:\n%s", want, stdout)
		}
	}
	if after := filesIn(t, out); !slices.Equal(before, after) {
		t.Errorf("the command changed the bundle from\n%v\nto\n%v", before, after)
	}
	for _, directory := range []string{dir, home} {
		if entries, err := os.ReadDir(directory); err != nil || len(entries) != 0 {
			t.Errorf("the command wrote to %s: %v %v", directory, entries, err)
		}
	}
	sheet, err := os.ReadFile(filepath.Join(filepath.Dir(out), "trust-sheet.html"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(sheet), sha256Hex(manifest)) {
		t.Error("the trust sheet does not have the digest of bundle.json")
	}
}

func TestBundleInspect_SaysThatNothingComparedTheKey(t *testing.T) {
	t.Parallel()
	key, fingerprint := newKeyFile(t)
	_, _, out := buildBundle(t, key)
	dir, _, env := siteEnv(t)

	stdout, stderr, err := helpers.RunCLI(dir, []string{"bundle", "inspect", out}, env)

	if err != nil {
		t.Fatalf("bundle inspect: %v\nstderr: %s", err, stderr)
	}
	for _, want := range []string{fingerprint, "did not compare this key", "trust sheet"} {
		if !strings.Contains(string(stdout), want) {
			t.Errorf("the report has no %q:\n%s", want, stdout)
		}
	}
}

func TestBundleInspect_RefusesAnotherKeyAndAChangedBundle(t *testing.T) {
	t.Parallel()
	key, fingerprint := newKeyFile(t)
	_, another := newKeyFile(t)
	_, _, out := buildBundle(t, key)
	dir, _, env := siteEnv(t)
	refuse := func(want []string, args ...string) {
		t.Helper()
		_, stderr, err := helpers.RunCLI(dir, append([]string{"bundle", "inspect", out}, args...), env)
		if err == nil {
			t.Errorf("bundle inspect %v accepted the bundle", args)
		}
		for _, text := range want {
			if !strings.Contains(string(stderr), text) {
				t.Errorf("bundle inspect %v: the error has no %q:\n%s", args, text, stderr)
			}
		}
	}

	refuse([]string{fingerprint, another}, "--trust-key", another)

	writeProjectFile(t, out, "context/values.yaml", "changed: true\n")
	writeProjectFile(t, out, "extra.txt", "extra")
	refuse([]string{"context/values.yaml", "extra.txt"}, "--trust-key", fingerprint)
	refuse([]string{"context/values.yaml", "extra.txt"}, "--allow-unsigned")

	writeProjectFile(t, out, "bundle.json", "{}")
	refuse([]string{"bundle.json"}, "--allow-unsigned")
}

func TestBundleInspect_NeedsAllowUnsignedForABundleWithNoSignature(t *testing.T) {
	t.Parallel()
	_, _, out := buildBundle(t, "")
	dir, _, env := siteEnv(t)

	_, stderr, err := helpers.RunCLI(dir, []string{"bundle", "inspect", out}, env)
	if err == nil || !strings.Contains(string(stderr), "has no signature") {
		t.Errorf("expected an error about the signature, got %v\nstderr: %s", err, stderr)
	}

	stdout, stderr, err := helpers.RunCLI(dir, []string{"bundle", "inspect", out, "--allow-unsigned"}, env)
	if err != nil {
		t.Fatalf("bundle inspect --allow-unsigned: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(string(stdout), "--allow-unsigned accepted this bundle") {
		t.Errorf("the report does not say that the bundle has no signature:\n%s", stdout)
	}
}

func TestBundleInspect_UsesTheKeyOfATrustedContext(t *testing.T) {
	t.Parallel()
	key, fingerprint := newKeyFile(t)
	_, another := newKeyFile(t)
	project, env, out := buildBundle(t, key)
	recorded := filepath.Join(project, "contexts", "local")
	if err := airgap.WriteTrustedKey(recorded, fingerprint); err != nil {
		t.Fatal(err)
	}

	stdout, stderr, err := helpers.RunCLI(project, []string{"bundle", "inspect", out}, env)
	if err != nil {
		t.Fatalf("bundle inspect: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(string(stdout), "the context recorded") {
		t.Errorf("the report does not name the recorded key:\n%s", stdout)
	}

	_, stderr, err = helpers.RunCLI(project, []string{"bundle", "inspect", out, "--allow-unsigned"}, env)
	if err == nil || !strings.Contains(string(stderr), "--allow-unsigned does not work") {
		t.Errorf("expected an error about --allow-unsigned, got %v\nstderr: %s", err, stderr)
	}

	writeProjectFile(t, recorded, airgap.TrustedKeyName, another+"\n")
	_, stderr, err = helpers.RunCLI(project, []string{"bundle", "inspect", out}, env)
	if err == nil || !strings.Contains(string(stderr), another) || !strings.Contains(string(stderr), fingerprint) {
		t.Errorf("expected an error with the two keys, got %v\nstderr: %s", err, stderr)
	}

	_, _, untrusted := siteEnv(t)
	stdout, stderr, err = helpers.RunCLI(project, []string{"bundle", "inspect", out}, append(untrusted, "WINDSOR_CONTEXT=local"))
	if err != nil {
		t.Fatalf("bundle inspect in a project that is not trusted: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(string(stderr), "did not use a trusted key") ||
		!strings.Contains(string(stdout), "did not compare this key") {
		t.Errorf("expected a warning and no trusted key\nstdout: %s\nstderr: %s", stdout, stderr)
	}
}

func TestBundleInspect_IgnoresAKeyThatTheBundleSupplies(t *testing.T) {
	t.Parallel()
	key, _ := newKeyFile(t)
	_, supplied := newKeyFile(t)
	_, _, out := buildBundle(t, key)
	writeProjectFile(t, out, "windsor.yaml", "version: v1alpha1\n")
	writeProjectFile(t, out, "contexts/local/"+airgap.TrustedKeyName, supplied+"\n")
	root, err := filepath.EvalSymlinks(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, trusted := range []string{filepath.Dir(root), root} {
		_, home, env := siteEnv(t)
		writeProjectFile(t, home, ".config/windsor/.trusted", trusted+"\n")

		_, stderr, err := helpers.RunCLI(root, []string{"bundle", "inspect", "."}, append(env, "WINDSOR_CONTEXT=local"))

		if err == nil || !strings.Contains(string(stderr), "windsor.yaml is not in bundle.json") {
			t.Errorf("expected an error about the added files, got %v\nstderr: %s", err, stderr)
		}
		if strings.Contains(string(stderr), supplied) || !strings.Contains(string(stderr), "warning: windsor did not use") {
			t.Errorf("expected a warning and no use of the key in the bundle with %s trusted:\n%s", trusted, stderr)
		}
	}
}

func TestBundleInspect_UsesTheRecordedKeyBehindAProjectOnTheDisk(t *testing.T) {
	t.Parallel()
	key, fingerprint := newKeyFile(t)
	_, another := newKeyFile(t)
	_, _, out := buildBundle(t, key)
	above, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	disk := filepath.Join(above, "disk")
	writeProjectFile(t, disk, "windsor.yaml", "version: v1alpha1\n")
	if err := os.Rename(out, filepath.Join(disk, "site")); err != nil {
		t.Fatal(err)
	}

	for name, project := range map[string]string{"global": "", "above": above} {
		_, home, env := siteEnv(t)
		env = append(env, "WINDSOR_CONTEXT=local")
		if project == "" {
			project = filepath.Join(home, ".config", "windsor")
		} else {
			writeProjectFile(t, project, "windsor.yaml", "version: v1alpha1\n")
			writeProjectFile(t, home, ".config/windsor/.trusted", project+"\n")
		}
		record := func(fingerprint string) {
			writeProjectFile(t, project, "contexts/local/"+airgap.TrustedKeyName, fingerprint+"\n")
		}

		record(another)
		_, stderr, err := helpers.RunCLI(disk, []string{"bundle", "inspect", "site"}, env)
		if err == nil || !strings.Contains(string(stderr), another) || !strings.Contains(string(stderr), "warning: windsor did not use") {
			t.Errorf("%s: expected a warning and an error with the recorded key, got %v\nstderr: %s", name, err, stderr)
		}

		record(fingerprint)
		stdout, stderr, err := helpers.RunCLI(disk, []string{"bundle", "inspect", "site"}, env)
		if err != nil || !strings.Contains(string(stdout), "the context recorded") {
			t.Errorf("%s: expected the recorded key in the report, got %v\nstdout: %s\nstderr: %s", name, err, stdout, stderr)
		}
	}
}

func TestBundleAirGap_NamesTheFilesOfAnOlderBuild(t *testing.T) {
	t.Parallel()
	key, _ := newKeyFile(t)
	dir, env, bin := prepareAirGapProject(t)
	out := filepath.Join(t.TempDir(), "site")
	args := []string{"bundle", "--air-gap", "-o", out, "--bin", bin}
	signed := append(slices.Clone(args), "--archive", "--key", key)
	if _, stderr, err := helpers.RunCLI(dir, signed, append(env, "COSIGN_PASSWORD="+keyFilePassword)); err != nil {
		t.Fatalf("bundle --air-gap --key: %v\nstderr: %s", err, stderr)
	}
	sheet := filepath.Join(filepath.Dir(out), "trust-sheet.html")

	_, stderr, err := helpers.RunCLI(dir, args, env)

	if err != nil {
		t.Fatalf("bundle --air-gap: %v\nstderr: %s", err, stderr)
	}
	for _, name := range []string{out + ".tar", sheet} {
		if !strings.Contains(string(stderr), "warning: this build did not write "+name) {
			t.Errorf("expected a warning about %s:\n%s", name, stderr)
		}
		if _, err := os.Stat(name); err != nil {
			t.Errorf("the build removed %s: %v", name, err)
		}
	}
}
