package airgap_test

import (
	"context"
	"crypto/elliptic"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer/airgap"
	"github.com/windsorcli/cli/pkg/composer/inventory"
)

// =============================================================================
// Test Setup
// =============================================================================

// inspectBundle inspects the bundle of s and stops the test on an error.
func inspectBundle(t *testing.T, s *site, options airgap.InspectOptions) *airgap.Report {
	t.Helper()
	report, err := airgap.Inspect(context.Background(), s.options.Output, options)
	if err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}
	return report
}

// removeFile deletes a file.
func removeFile(t *testing.T, name string) {
	t.Helper()
	if err := os.Remove(name); err != nil {
		t.Fatal(err)
	}
}

// flipped returns data with one bit of the byte at index changed.
func flipped(data []byte, index int) string {
	changed := slices.Clone(data)
	changed[index] ^= 1
	return string(changed)
}

// editManifest changes the manifest of an unsigned bundle.
func (s *site) editManifest(t *testing.T, edit func(manifest *airgap.Manifest)) {
	t.Helper()
	var manifest airgap.Manifest
	if err := json.Unmarshal(s.read(t, "bundle.json"), &manifest); err != nil {
		t.Fatal(err)
	}
	edit(&manifest)
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(s.options.Output, "bundle.json"), string(data))
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestInspect(t *testing.T) {
	t.Run("ReportsACorrectBundleAndWritesNothing", func(t *testing.T) {
		// Given a signed bundle with an image and a boot file
		up, s := startUpstream(t), newSignedSite(t)
		image, _ := up.pushImage(t, "library/app", "1.0.0")
		summary := s.mustBuild(t, image, up.addFile("/talos.ova", []byte("boot image")))
		before := s.bundleFiles(t)

		// When inspecting it with the fingerprint of its key
		report := inspectBundle(t, s, airgap.InspectOptions{TrustedKey: summary.Key})

		// Then the report agrees with the build, and the bundle did not change
		if report.Digest != summary.Digest || report.Size != summary.Size || report.Key != summary.Key {
			t.Errorf("Expected the values of %+v, got %+v", summary, report)
		}
		if report.Files != len(before) {
			t.Errorf("Expected %d files, got %d", len(before), report.Files)
		}
		if after := s.bundleFiles(t); !maps.Equal(before, after) {
			t.Errorf("Expected the files %v, got %v", before, after)
		}
		if want := "Key         " + summary.Key + "\nTrust       the key is the same as --trust-key\n"; !strings.HasPrefix(
			report.String(), want) {
			t.Errorf("Expected %q at the start of %s", want, report)
		}
		for _, want := range []string{"Context     site\n", "1 image", "all correct", summary.Digest} {
			if !strings.Contains(report.String(), want) {
				t.Errorf("Expected %q in %s", want, report)
			}
		}
	})

	t.Run("NamesEachFileThatHasOneChangedByte", func(t *testing.T) {
		// Given a signed bundle with an image and a boot file
		up, s := startUpstream(t), newSignedSite(t)
		image, _ := up.pushImage(t, "library/app", "1.0.0")
		s.mustBuild(t, image, up.addFile("/talos.ova", []byte("boot image")))
		for name := range s.bundleFiles(t) {
			target, data := filepath.Join(s.options.Output, filepath.FromSlash(name)), s.read(t, name)
			for _, index := range []int{0, len(data) / 2, len(data) - 1} {
				writeFile(t, target, flipped(data, index))

				// When inspecting it
				_, err := airgap.Inspect(context.Background(), s.options.Output, airgap.InspectOptions{})

				// Then the error names the file
				expectError(t, err, name)
			}
			writeFile(t, target, string(data))
		}
		inspectBundle(t, s, airgap.InspectOptions{})
	})

	t.Run("RefusesEachChangedByteOfTheSignatureAndTheKey", func(t *testing.T) {
		// Given a signed bundle
		s := newSignedSite(t)
		s.mustBuild(t)
		for _, name := range []string{airgap.SignatureName, airgap.PublicKeyName} {
			target, data := filepath.Join(s.options.Output, name), s.read(t, name)
			for index := range data {
				writeFile(t, target, flipped(data, index))

				// When inspecting it, also with --allow-unsigned
				_, err := airgap.Inspect(context.Background(), s.options.Output, airgap.InspectOptions{AllowUnsigned: true})

				// Then the error names the file
				expectError(t, err, name)
			}
			writeFile(t, target, string(data)+"\n")
			_, err := airgap.Inspect(context.Background(), s.options.Output, airgap.InspectOptions{})
			expectError(t, err, name)
			writeFile(t, target, string(data))
		}
	})

	t.Run("NamesAddedMissingAndResizedFiles", func(t *testing.T) {
		// Given a bundle with one added file, one missing file and one longer file
		up, s := startUpstream(t), newSignedSite(t)
		s.mustBuild(t, up.addFile("/talos.ova", []byte("boot image")))
		writeFile(t, filepath.Join(s.options.Output, "context", "extra", "file"), "")
		removeFile(t, filepath.Join(s.options.Output, "boot", "talos.ova"))
		writeFile(t, filepath.Join(s.options.Output, "bin", "linux_amd64", "windsor"), "a program with another size")

		// When inspecting it
		_, err := airgap.Inspect(context.Background(), s.options.Output, airgap.InspectOptions{})

		// Then one error names all three
		expectError(t, err, "context/extra/file is not in bundle.json", "boot/talos.ova is missing",
			"bin/linux_amd64/windsor has 27 bytes instead of ")
	})

	t.Run("LimitsTheNumberOfNamedFiles", func(t *testing.T) {
		// Given a bundle with 25 added files
		s := newSignedSite(t)
		s.mustBuild(t)
		for i := range 25 {
			writeFile(t, filepath.Join(s.options.Output, fmt.Sprintf("extra-%02d", i)), "")
		}

		// When inspecting it
		_, err := airgap.Inspect(context.Background(), s.options.Output, airgap.InspectOptions{})

		// Then the error names 20 files and counts the others
		expectError(t, err, "extra-19", "and 5 more")
		if strings.Contains(err.Error(), "extra-20") {
			t.Errorf("Expected 20 names, got %v", err)
		}
	})

	t.Run("RefusesASymlink", func(t *testing.T) {
		// Given a program, and then a directory, behind a symlink with the correct content
		for _, name := range []string{"bin/linux_amd64/windsor", "bin/linux_amd64"} {
			s := newSignedSite(t)
			s.mustBuild(t)
			target, moved := filepath.Join(s.options.Output, filepath.FromSlash(name)), filepath.Join(t.TempDir(), "moved")
			if err := os.Rename(target, moved); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(moved, target); err != nil {
				t.Skipf("this computer cannot make a symlink: %v", err)
			}

			// When inspecting it
			_, err := airgap.Inspect(context.Background(), s.options.Output, airgap.InspectOptions{})

			// Then the error names the symlink
			expectError(t, err, name+" is a symlink")
		}
	})

	t.Run("RefusesADirectoryThatIsNotABundle", func(t *testing.T) {
		// Given a missing directory, a file, and an empty directory
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "file"), "")
		for name, want := range map[string]string{
			filepath.Join(dir, "missing"): "there is no directory", filepath.Join(dir, "file"): "is a file",
			t.TempDir(): "is not a complete air-gapped bundle",
		} {
			// When inspecting it
			_, err := airgap.Inspect(context.Background(), name, airgap.InspectOptions{AllowUnsigned: true})

			// Then the error says what is wrong
			expectError(t, err, want)
		}
	})

	t.Run("StopsWhenTheContextEnds", func(t *testing.T) {
		// Given a bundle and a context that ended
		s := newSignedSite(t)
		s.mustBuild(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		// When inspecting it
		_, err := airgap.Inspect(ctx, s.options.Output, airgap.InspectOptions{})

		// Then the error is the one of the context
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Expected %v, got %v", context.Canceled, err)
		}
	})
}

func TestInspect_Trust(t *testing.T) {
	t.Run("RefusesABundleThatAnotherKeySigned", func(t *testing.T) {
		// Given a bundle that a second key signed again
		s := newSignedSite(t)
		first := s.mustBuild(t).Key
		s.options.Signer = kmsSigner(t, newECDSAKey(t, elliptic.P256()))
		second := s.mustBuild(t).Key

		for _, options := range []airgap.InspectOptions{
			{TrustedKey: first}, {RecordedKey: first}, {TrustedKey: first, RecordedKey: second},
		} {
			// When inspecting it with the first key
			_, err := airgap.Inspect(context.Background(), s.options.Output, options)

			// Then the error names the signed file and both keys
			expectError(t, err, "bundle.json", first, second)
		}
	})

	t.Run("RefusesTheKeyFileOfAnotherBundle", func(t *testing.T) {
		// Given a bundle of a second key with the key file of the first one
		s, other := newSignedSite(t), newSignedSite(t)
		s.mustBuild(t)
		other.mustBuild(t)
		writeFile(t, filepath.Join(other.options.Output, airgap.PublicKeyName), string(s.read(t, airgap.PublicKeyName)))

		// When inspecting it with the first key
		_, err := airgap.Inspect(context.Background(), other.options.Output,
			airgap.InspectOptions{TrustedKey: s.options.Signer.Fingerprint()})

		// Then the signature does not match the key
		expectError(t, err, airgap.SignatureName+" does not name the key in "+airgap.PublicKeyName)
	})

	t.Run("SaysHowItTrustedTheKey", func(t *testing.T) {
		// Given a signed bundle
		s := newSignedSite(t)
		key := s.mustBuild(t).Key
		for want, options := range map[string]airgap.InspectOptions{
			"the same as --trust-key":                    {TrustedKey: key, RecordedKey: firstKey},
			"the same as the key that the context":       {RecordedKey: key},
			"did not compare this key":                   {},
			"Compare the key with the trust sheet":       {AllowUnsigned: true},
			"Windsor did not compare this key with a tr": {},
		} {
			// When inspecting it
			report := inspectBundle(t, s, options)

			// Then the report says how
			if got := report.String(); !strings.Contains(got, want) || !strings.Contains(got, key) {
				t.Errorf("Expected %q and %s in %s", want, key, got)
			}
		}
	})

	t.Run("RefusesABundleWithNoSignatureWithoutTheFlag", func(t *testing.T) {
		// Given a bundle with no signature
		s := newSite(t)
		s.mustBuild(t)

		// When inspecting it with and without the option
		_, err := airgap.Inspect(context.Background(), s.options.Output, airgap.InspectOptions{})
		report := inspectBundle(t, s, airgap.InspectOptions{AllowUnsigned: true})

		// Then only the option accepts it, and the report says so
		expectError(t, err, "has no signature")
		expectRemedy(t, err, "--allow-unsigned")
		if !strings.Contains(report.String(), "--allow-unsigned accepted this bundle") || report.Key != "" {
			t.Errorf("Expected a report with no key, got %s", report)
		}
	})

	t.Run("RefusesABundleWithNoSignatureWhenThereIsATrustedKey", func(t *testing.T) {
		// Given a bundle with no signature
		s := newSite(t)
		s.mustBuild(t)

		for _, options := range []airgap.InspectOptions{{RecordedKey: firstKey}, {TrustedKey: firstKey}} {
			// When inspecting it with a trusted key
			_, err := airgap.Inspect(context.Background(), s.options.Output, options)

			// Then the error does not name an option that also fails
			expectError(t, err, "has no signature")
			expectRemedy(t, err, "Get a bundle that the trusted key signed.")
			if strings.Contains(werror.Find(err).Remediation, "--allow-unsigned") {
				t.Errorf("Expected a remedy that works with a trusted key, got %v", werror.Find(err).Remediation)
			}
		}
	})

	t.Run("RefusesAllowUnsignedWithARecordedKey", func(t *testing.T) {
		for _, s := range []*site{newSite(t), newSignedSite(t)} {
			// Given a bundle and a context with a recorded key
			s.mustBuild(t)

			// When inspecting it with --allow-unsigned
			_, err := airgap.Inspect(context.Background(), s.options.Output,
				airgap.InspectOptions{AllowUnsigned: true, RecordedKey: firstKey})

			// Then the error says how to continue
			expectError(t, err, "--allow-unsigned does not work", airgap.TrustedKeyName)
			expectRemedy(t, err, "outside of the project")
		}
	})

	t.Run("RefusesAPartOfASignature", func(t *testing.T) {
		for removed, want := range map[string]string{
			airgap.SignatureName: airgap.PublicKeyName + " is not in bundle.json",
			airgap.PublicKeyName: airgap.PublicKeyName + " is missing",
		} {
			// Given a signed bundle that lost one of its two files
			s := newSignedSite(t)
			s.mustBuild(t)
			removeFile(t, filepath.Join(s.options.Output, removed))

			// When inspecting it with --allow-unsigned
			_, err := airgap.Inspect(context.Background(), s.options.Output, airgap.InspectOptions{AllowUnsigned: true})

			// Then the error names the file
			expectError(t, err, want)
		}
	})

	t.Run("RefusesWrongOptions", func(t *testing.T) {
		// Given a signed bundle
		s := newSignedSite(t)
		s.mustBuild(t)
		for want, options := range map[string]airgap.InspectOptions{
			"--trust-key does not work with --allow-unsigned": {TrustedKey: firstKey, AllowUnsigned: true},
			"is not the fingerprint of a key":                 {TrustedKey: "SHA256:short"},
		} {
			// When inspecting it
			_, err := airgap.Inspect(context.Background(), s.options.Output, options)

			// Then the error says what is wrong
			expectError(t, err, want)
		}
	})
}

func TestInspect_HostileManifest(t *testing.T) {
	t.Run("RefusesAPathThatCanLeaveTheBundle", func(t *testing.T) {
		for _, path := range []string{
			"", ".", "../outside", "/etc/passwd", "a/../b", "a//b", "./a", "a/", `a\b`, "C:/file", "a\nb", "BUNDLE.json",
			"Cosign.pub", "bundle.SIGSTORE.json", "BOM.cdx.json",
		} {
			// Given a manifest that lists the path
			s := newSite(t)
			s.mustBuild(t)
			s.editManifest(t, func(manifest *airgap.Manifest) {
				manifest.Files = append(manifest.Files, airgap.File{Path: path, Digest: "sha256:"},
					airgap.File{Path: "bom.cdx.json", Digest: "sha256:"})
			})

			// When inspecting it
			_, err := airgap.Inspect(context.Background(), s.options.Output, airgap.InspectOptions{AllowUnsigned: true})

			// Then the error is about the list
			expectError(t, err, "bundle.json lists ")
		}
	})

	t.Run("RefusesTwoNamesThatAreTheSameOnSomeDisks", func(t *testing.T) {
		// Given two forms of the same letter, and two cases of the same name
		for _, pair := range [][2]string{{"caf\u00e9", "cafe\u0301"}, {"a/File", "A/file"}, {"same", "same"}} {
			s := newSite(t)
			s.mustBuild(t)
			s.editManifest(t, func(manifest *airgap.Manifest) {
				manifest.Files = append(manifest.Files, airgap.File{Path: pair[0], Digest: "sha256:"},
					airgap.File{Path: pair[1], Digest: "sha256:"})
			})

			// When inspecting it
			_, err := airgap.Inspect(context.Background(), s.options.Output, airgap.InspectOptions{AllowUnsigned: true})

			// Then the error says that they are the same file
			expectError(t, err, "is the same file as")
		}
	})

	t.Run("PrintsNoControlCharacters", func(t *testing.T) {
		// Given a manifest with terminal codes in its texts
		s := newSite(t)
		s.mustBuild(t)
		s.editManifest(t, func(manifest *airgap.Manifest) {
			manifest.Context = "\x1b[2Jsite\u202e"
			manifest.Versions["core"] = "\x1b]0;title\a" + strings.Repeat("x", 500)
			manifest.Artifacts = []airgap.Artifact{{Kind: inventory.KindImage, Reference: "app", Digest: "sha256:"}}
		})

		// When printing the report
		got := inspectBundle(t, s, airgap.InspectOptions{AllowUnsigned: true}).String()

		// Then it has no code and no long text
		if strings.ContainsAny(got, "\x1b\a\u202e") || strings.Contains(got, strings.Repeat("x", 300)) {
			t.Errorf("Expected a safe text, got %q", got)
		}
	})

	t.Run("PrintsASafeAndShortListOfUnverifiedImages", func(t *testing.T) {
		// Given a manifest with 30 unverified images that have terminal codes and long texts
		s := newSite(t)
		s.mustBuild(t)
		s.editManifest(t, func(manifest *airgap.Manifest) {
			long := "\x1b[2J" + strings.Repeat("x", 500) + "\nKey         " + firstKey
			manifest.Artifacts = nil
			for range 30 {
				manifest.Artifacts = append(manifest.Artifacts, airgap.Artifact{
					Kind: inventory.KindImage, Reference: long, Digest: "sha256:", Signature: &airgap.Signature{
						Status: airgap.SignatureUnverified, Blueprint: long, Expected: long, Reason: long,
					}})
			}
		})

		// When printing the report
		got := inspectBundle(t, s, airgap.InspectOptions{AllowUnsigned: true}).String()

		// Then it has 20 images with no code, no long text and no false line
		if strings.Contains(got, "\x1b") || strings.Contains(got, strings.Repeat("x", 300)) ||
			strings.Contains(got, firstKey) {
			t.Errorf("Expected a safe text, got %q", got)
		}
		if !strings.Contains(got, "and 10 more\n") {
			t.Errorf("Expected a count of the other images in:\n%s", got)
		}
	})

	t.Run("PrintsNoTextThatLooksLikeALineOfTheReport", func(t *testing.T) {
		// Given a manifest with texts that wrap into false lines on a terminal with 80 columns
		s := newSite(t)
		s.mustBuild(t)
		wrapped := "site" + strings.Repeat(
			" ",
			64,
		) + "Key         " + firstKey + strings.Repeat(
			" ",
			18,
		) + "Trust       the same"
		s.editManifest(t, func(manifest *airgap.Manifest) {
			manifest.Context, manifest.Development = wrapped, true
			manifest.Versions = map[string]string{"windsor": wrapped, wrapped: wrapped}
			for i := range 30 {
				manifest.Versions[fmt.Sprintf("source-%02d", i)] = strings.Repeat("x", 100)
			}
		})

		// When printing the report
		got := inspectBundle(t, s, airgap.InspectOptions{AllowUnsigned: true}).String()

		// Then each line of a bundle text fits, has no run of spaces, and comes after the lines about the signature
		lines := strings.Split(strings.TrimSuffix(got, "\n"), "\n")
		if !strings.HasPrefix(lines[0], "Signature   none") || len(lines) > 25 {
			t.Errorf("Expected the signature first and at most 25 lines, got:\n%s", got)
		}
		start := slices.IndexFunc(lines, func(line string) bool { return strings.HasPrefix(line, "Contents ") })
		if start < 0 {
			t.Fatalf("Expected a context in:\n%s", got)
		}
		for _, line := range lines[start:] {
			if len(line) > 80 || strings.Contains(line[min(len(line), 12):], "  ") || strings.Contains(line, firstKey) {
				t.Errorf("Expected a short line with no run of spaces, got %q", line)
			}
		}
		if !strings.Contains(got, "and 21 more") {
			t.Errorf("Expected a count of the other sources in:\n%s", got)
		}
	})

	t.Run("ExplainsTheFilesThatMacOSAdds", func(t *testing.T) {
		for _, tc := range []struct {
			added  []string
			remedy []string
			hint   bool
		}{
			{[]string{"._bundle.json", "bin/._windsor"}, []string{"dot_clean -m '"}, true},
			{[]string{"._bundle.json", "context/.DS_Store"}, []string{"dot_clean -m '", "delete each .DS_Store file"}, true},
			{[]string{".DS_Store"}, []string{"Delete each .DS_Store file"}, true},
			{[]string{"._bundle.json", "extra"}, []string{"Do not use this bundle"}, false},
			{[]string{"bundle._json"}, []string{"Do not use this bundle"}, false},
		} {
			// Given a bundle in a directory with a space and a quote in its name, and added files
			s := newSite(t)
			s.options.Output = filepath.Join(filepath.Dir(s.options.Output), "a site's bundle")
			s.mustBuild(t)
			for _, name := range tc.added {
				writeFile(t, filepath.Join(s.options.Output, filepath.FromSlash(name)), "")
			}

			// When inspecting it
			_, err := airgap.Inspect(context.Background(), s.options.Output, airgap.InspectOptions{AllowUnsigned: true})

			// Then the inspection still fails, and only the names of macOS get the hint
			expectError(t, err, tc.added[0]+" is not in bundle.json")
			for _, want := range tc.remedy {
				expectRemedy(t, err, want)
			}
			if strings.Contains(werror.Find(err).Remediation, "macOS") != tc.hint {
				t.Errorf("Expected a hint about macOS to be %v for %q, got %q", tc.hint, tc.added, werror.Find(err).Remediation)
			}
		}
	})

	t.Run("KeepsTheRefusalOfAChangedFileNextToAFileOfMacOS", func(t *testing.T) {
		// Given a bundle with a file of macOS and a changed file
		s := newSite(t)
		s.mustBuild(t)
		writeFile(t, filepath.Join(s.options.Output, "._bundle.json"), "")
		writeFile(t, filepath.Join(s.options.Output, "context", "values.yaml"), "changed: true\n")

		// When inspecting it
		_, err := airgap.Inspect(context.Background(), s.options.Output, airgap.InspectOptions{AllowUnsigned: true})

		// Then the remedy says not to use the bundle
		expectRemedy(t, err, "Do not use this bundle")
	})

	t.Run("QuotesARunOfSpacesInAnError", func(t *testing.T) {
		// Given a bundle with an unlisted file that has a run of spaces in its name
		s := newSite(t)
		s.mustBuild(t)
		writeFile(t, filepath.Join(s.options.Output, "a          Key"), "")

		// When inspecting it
		_, err := airgap.Inspect(context.Background(), s.options.Output, airgap.InspectOptions{AllowUnsigned: true})

		// Then the error quotes the name
		expectError(t, err, `"a          Key" is not in bundle.json`)
	})

	t.Run("PrintsNoControlCharactersInAnError", func(t *testing.T) {
		copier, err := airgap.NewCopierTo("registry.example.com")
		if err != nil {
			t.Fatal(err)
		}
		code := "\x1b[2J\x1b[H\u202eKey"
		encoded, err := json.Marshal(code)
		if err != nil {
			t.Fatal(err)
		}
		hash := "sha256:" + strings.Repeat("0", 64)
		for _, text := range []string{
			`{"versions":{` + string(encoded) + `:1}}`,
			`{` + string(encoded) + `:` + code + `}`,
			"\u202e",
			`{"version":` + string(encoded) + `}`,
			`{"version":"` + strings.Repeat("x", 5000) + `"}`,
			`{"version":"v1alpha1","artifacts":[{"kind":"image","reference":"app","digest":` + string(encoded) + `}]}`,
			`{"version":"v1alpha1","artifacts":[{"kind":"image","reference":` + string(encoded) + `,"digest":"` + hash + `"}]}`,
			`{"version":"v1alpha1","artifacts":[{"kind":` + string(encoded) + `,"reference":"app","digest":"` + hash + `"}]}`,
		} {
			// Given a directory with a manifest that has terminal codes or a long text
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, airgap.ManifestName), text)

			// When inspecting it and copying it
			_, inspectErr := airgap.Inspect(context.Background(), dir, airgap.InspectOptions{AllowUnsigned: true})
			_, copyErr := copier.Copy(context.Background(), dir)

			// Then neither error has a code or a long text
			for _, err := range []error{inspectErr, copyErr} {
				if err == nil {
					continue
				}
				got := err.Error()
				if found := werror.Find(err); found != nil {
					got += found.Remediation
				}
				if strings.ContainsAny(got, "\x1b\u202e") || strings.Contains(got, strings.Repeat("x", 300)) {
					t.Errorf("Expected a safe error for %q, got %q", text[:min(len(text), 80)], got)
				}
			}
			if copyErr == nil {
				t.Errorf("Expected an error for %q", text[:min(len(text), 80)])
			}
		}
	})

	t.Run("PrintsNoControlCharactersOfAnImageManifest", func(t *testing.T) {
		copier, err := airgap.NewCopierTo("registry.example.com")
		if err != nil {
			t.Fatal(err)
		}
		for _, content := range []string{
			`{"mediaType":"\u001b[2J"}`, `{"config":{"annotations":{"\u001b[2J":1}}}`, "\x1b[2J",
			`{"config":{"digest":"\u001b[2J"}}`, `{"config":{"digest":"sha256:\u202e"}}`,
		} {
			// Given a bundle with an image manifest that has terminal codes
			dir, digest := t.TempDir(), strings.TrimPrefix(digestOf([]byte(content)), "sha256:")
			writeFile(t, filepath.Join(dir, "oci", "blobs", "sha256", digest), content)
			writeFile(
				t,
				filepath.Join(dir, airgap.ManifestName),
				`{"version":"v1alpha1","artifacts":[`+
					`{"kind":"image","reference":"docker.io/library/app","digest":"sha256:`+digest+`"}]}`,
			)

			// When copying it
			_, err := copier.Copy(context.Background(), dir)

			// Then the error has no code
			expectError(t, err, "failed to copy the image docker.io/library/app")
			if strings.ContainsAny(err.Error(), "\x1b\u202e") {
				t.Errorf("Expected a safe error for %q, got %q", content, err)
			}
		}
	})

	t.Run("RefusesAManifestThatNoBuildWrites", func(t *testing.T) {
		copier, err := airgap.NewCopierTo("registry.example.com")
		if err != nil {
			t.Fatal(err)
		}
		list := func(name, entry string, count int) string {
			return `{"version":"v1alpha1","` + name + `":[` + strings.Repeat(entry+",", count-1) + entry + `]}`
		}
		for want, text := range map[string]string{
			"bundle.json is too large":                       strings.Repeat(" ", 9<<20) + "{}",
			"bundle.json has too many entries":               list("artifacts", "{}", 1<<20),
			"bundle.json lists an artifact with no kind":     list("artifacts", "{}", 1),
			"bundle.json lists an artifact with no kind, no": list("artifacts", `{"kind":"image","digest":"sha256:"}`, 1),
			"bundle.json lists an image signature with no status": list("artifacts",
				`{"kind":"image","reference":"a","digest":"sha256:`+strings.Repeat("0a", 32)+`","signature":{}}`, 1),
			"bundle.json lists a file with no path":    list("files", "{}", 1),
			"bundle.json lists a file with no path or": list("files", `{"path":"a"}`, 1),
		} {
			// Given a directory with a hostile manifest
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, airgap.ManifestName), text)

			// When inspecting it and copying it
			_, inspectErr := airgap.Inspect(context.Background(), dir, airgap.InspectOptions{AllowUnsigned: true})
			_, copyErr := copier.Copy(context.Background(), dir)

			// Then both errors say what is wrong
			expectError(t, inspectErr, want)
			expectError(t, copyErr, want)
		}
	})

	t.Run("RefusesATopFileThatIsTooLarge", func(t *testing.T) {
		// Given a bundle with a very large signature
		s := newSignedSite(t)
		s.mustBuild(t)
		writeFile(t, filepath.Join(s.options.Output, airgap.SignatureName), strings.Repeat(" ", 1<<20))

		// When inspecting it
		_, err := airgap.Inspect(context.Background(), s.options.Output, airgap.InspectOptions{})

		// Then the error names the file
		expectError(t, err, airgap.SignatureName+" is too large")
	})
}
