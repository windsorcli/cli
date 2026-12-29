package airgap_test

import (
	"crypto/elliptic"
	"errors"
	"html"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/windsorcli/cli/pkg/composer/airgap"
)

// =============================================================================
// Test Setup
// =============================================================================

// newSignedSite returns a site whose builds are signed with a new key.
func newSignedSite(t *testing.T) *site {
	t.Helper()
	s := newSite(t)
	s.options.Signer = kmsSigner(t, newECDSAKey(t, elliptic.P256()))
	return s
}

// sheet returns the name of the trust sheet of the site.
func (s *site) sheet() string {
	return filepath.Join(filepath.Dir(s.options.Output), "trust-sheet.html")
}

// readSheet returns the text of the trust sheet with no HTML escapes.
func (s *site) readSheet(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(s.sheet())
	if err != nil {
		t.Fatal(err)
	}
	return html.UnescapeString(string(data))
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestBuilder_Build_Signature(t *testing.T) {
	t.Run("SignsTheManifestAndListsNoSignature", func(t *testing.T) {
		// Given a site with a key
		s := newSignedSite(t)

		// When building
		summary := s.mustBuild(t)

		// Then the bundle has the signature and the key, and the manifest names neither
		files := s.bundleFiles(t)
		var size int64
		for name := range files {
			size += int64(len(s.read(t, name)))
		}
		if summary.Size != size {
			t.Errorf("Expected the size %d, got %d", size, summary.Size)
		}
		for _, name := range []string{airgap.SignatureName, airgap.PublicKeyName} {
			if _, ok := files[name]; !ok {
				t.Errorf("Expected the file %s in %v", name, files)
			}
			if strings.Contains(string(s.read(t, "bundle.json")), name) {
				t.Errorf("Expected no %s in bundle.json", name)
			}
		}
		if want := digestOf(
			s.read(t, "bundle.json"),
		); summary.Digest != want ||
			summary.Key != s.options.Signer.Fingerprint() {
			t.Errorf("Expected the digest %s and the key %s, got %+v", want, s.options.Signer.Fingerprint(), summary)
		}
	})

	t.Run("TakesTheSignatureAwayInABuildWithNoKey", func(t *testing.T) {
		// Given a signed bundle
		s := newSignedSite(t)
		s.mustBuild(t)
		s.options.Signer = nil

		// When building with no key
		summary := s.mustBuild(t)

		// Then the bundle has no signature
		files := s.bundleFiles(t)
		for _, name := range []string{airgap.SignatureName, airgap.PublicKeyName, airgap.SignatureName + ".old"} {
			if _, ok := files[name]; ok {
				t.Errorf("Expected no file %s", name)
			}
		}
		if !strings.Contains(summary.String(), "Signature   none") {
			t.Errorf("Expected a summary with no signature, got %s", summary)
		}
	})

	t.Run("KeepsTheOlderSignedBundleWhenTheBuildFails", func(t *testing.T) {
		// Given a signed bundle, new content, and a file in the place of the sheet that appears during the build
		s := newSignedSite(t)
		s.mustBuild(t)
		before := s.bundleFiles(t)
		manifest := string(s.read(t, "bundle.json"))
		writeFile(t, filepath.Join(s.context, "values.yaml"), "other: true\n")
		writeFile(t, s.sheet(), "another sheet")

		// When building
		_, err := s.build()

		// Then the older manifest and its signature are there
		expectError(t, err, "is not the trust sheet of the bundle bundle")
		if after := s.bundleFiles(t); !maps.Equal(before, after) {
			t.Errorf("Expected the files %v, got %v", before, after)
		}
		if got := string(s.read(t, "bundle.json")); got != manifest {
			t.Errorf("Expected the older manifest, got %s", got)
		}
		inspectBundle(t, s, airgap.InspectOptions{TrustedKey: s.options.Signer.Fingerprint()})
	})

	t.Run("LeavesNoSignatureWhenTheFirstBuildFails", func(t *testing.T) {
		// Given a file in the place of the sheet
		s := newSignedSite(t)
		writeFile(t, s.sheet(), "another sheet")

		// When building
		_, err := s.build()

		// Then there is no bundle directory
		expectError(t, err, "is not the trust sheet")
		if _, err := os.Stat(s.options.Output); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Expected no directory %s, got %v", s.options.Output, err)
		}
	})

	t.Run("ReplacesASignatureThatAStoppedBuildLeft", func(t *testing.T) {
		// Given a signed bundle, and the older signature of a build that stopped
		s := newSignedSite(t)
		s.mustBuild(t)
		writeFile(t, filepath.Join(s.options.Output, airgap.SignatureName+".old"), "older signature")

		// When building again
		s.mustBuild(t)

		// Then the bundle is correct and the older signature is not there
		inspectBundle(t, s, airgap.InspectOptions{})
	})
}

func TestBuilder_Build_TrustSheet(t *testing.T) {
	t.Run("HasEachValueThatAPersonCompares", func(t *testing.T) {
		// Given a signed build of three programs
		s := newSignedSite(t)

		// When building
		summary := s.mustBuild(t)

		// Then the sheet is outside of the bundle, and has each digest, command and fingerprint
		if summary.Sheet != s.sheet() {
			t.Errorf("Expected %s, got %s", s.sheet(), summary.Sheet)
		}
		if _, ok := s.bundleFiles(t)["trust-sheet.html"]; ok {
			t.Error("Expected no trust sheet in the bundle")
		}
		text := s.readSheet(t)
		wants := []string{
			summary.Key, summary.Digest, "by a different path", "development build",
			"shasum -a 256 bin/darwin_arm64/windsor", "sha256sum bin/linux_amd64/windsor",
			`C:\Windows\System32\certutil.exe -hashfile bin\windows_amd64\windsor.exe SHA256`,
			"./bin/linux_amd64/windsor bundle inspect . --trust-key " + summary.Key,
		}
		for _, program := range []string{"darwin_arm64/windsor", "linux_amd64/windsor", "windows_amd64/windsor.exe"} {
			wants = append(wants, strings.TrimPrefix(digestOf(s.read(t, "bin/"+program)), "sha256:"))
		}
		for _, want := range wants {
			if !strings.Contains(text, want) {
				t.Errorf("Expected %q in the sheet", want)
			}
		}
		for _, unwanted := range []string{"linux/arm64", "http://", "https://", "<script"} {
			if strings.Contains(text, unwanted) {
				t.Errorf("Expected no %q in the sheet", unwanted)
			}
		}
	})

	t.Run("NeverRunsACertutilOfTheBundle", func(t *testing.T) {
		// Given a signed build with a Windows program
		s := newSignedSite(t)

		// When building
		s.mustBuild(t)

		// Then each certutil on the sheet has its full path
		text := s.readSheet(t)
		all, full := strings.Count(text, "certutil"), strings.Count(text, `C:\Windows\System32\certutil.exe `)
		if all == 0 || all != full {
			t.Errorf("Expected a full path for each certutil, got %d of %d", full, all)
		}
	})

	t.Run("EscapesTheNamesOfTheBundle", func(t *testing.T) {
		// Given a context whose name has HTML
		s := newSignedSite(t)
		s.handler.GetContextFunc = func() string { return "<b>site</b>" }

		// When building
		s.mustBuild(t)

		// Then the page shows the name as text
		data, err := os.ReadFile(s.sheet())
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "<b>") {
			t.Error("Expected an escaped name")
		}
	})

	t.Run("ReplacesTheSheetOfTheSameBundle", func(t *testing.T) {
		// Given a signed bundle and a new key
		s := newSignedSite(t)
		s.mustBuild(t)
		s.options.Signer = kmsSigner(t, newECDSAKey(t, elliptic.P256()))

		// When building again
		summary := s.mustBuild(t)

		// Then the sheet has the new key
		if !strings.Contains(s.readSheet(t), summary.Key) {
			t.Errorf("Expected the key %s in the sheet", summary.Key)
		}
	})
}

func TestBuilder_Check_TrustSheet(t *testing.T) {
	t.Run("AcceptsTheSheetOfTheSameBundle", func(t *testing.T) {
		// Given a signed bundle
		s := newSignedSite(t)
		s.mustBuild(t)

		// When checking the options again
		err := s.builder.Check(s.options)

		// Then there is no error, and the check left no file
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
		left, err := filepath.Glob(filepath.Join(filepath.Dir(s.options.Output), ".trust-sheet*"))
		if err != nil || len(left) > 0 {
			t.Errorf("Expected no temporary file, got %v and %v", left, err)
		}
	})

	t.Run("RefusesTheSheetOfAnotherBundle", func(t *testing.T) {
		// Given a signed bundle and a second output directory next to it
		s := newSignedSite(t)
		s.mustBuild(t)
		s.options.Output = filepath.Join(filepath.Dir(s.options.Output), "second")

		// When checking the options
		err := s.builder.Check(s.options)

		// Then the error names the sheet
		expectError(t, err, "trust-sheet.html is not the trust sheet of the bundle second")
		expectRemedy(t, err, "Move that file")
	})

	t.Run("RefusesADirectoryInThePlaceOfTheSheet", func(t *testing.T) {
		// Given a directory with the name of the sheet
		s := newSignedSite(t)
		writeFile(t, filepath.Join(s.sheet(), "file"), "content")

		// When checking the options
		err := s.builder.Check(s.options)

		// Then the check fails
		expectError(t, err, "is not the trust sheet")
	})

	t.Run("RefusesTheRootOfADisk", func(t *testing.T) {
		// Given a site whose output is the parent of the sheet itself
		s := newSignedSite(t)
		s.options.Output = filepath.VolumeName(s.options.Output) + string(filepath.Separator)

		// When checking the options
		err := s.builder.Check(s.options)

		// Then the check fails
		if err == nil {
			t.Error("Expected an error")
		}
	})
}
