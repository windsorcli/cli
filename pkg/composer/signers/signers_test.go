package signers_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer/signers"
	"github.com/windsorcli/cli/pkg/composer/signers/signertest"
)

// The signers test suite covers the signer lists of blueprints.
// It provides checks of each kind of entry, of the longest prefix, and of a conflict between two blueprints.
// The lists are files in a temporary directory.

// =============================================================================
// Test Setup
// =============================================================================

const (
	identityEntry = "{prefix: example.com/a/, identity: ci@example.com, issuer: https://issuer.example.com}"
	unsignedEntry = "{prefix: example.com/a/, signed: false}"

	localRemedy   = "Correct contexts/_template/signers.yaml."
	sourcesRemedy = "Use versions of the two source blueprints that expect the same signer for the image."
)

// readLists writes a list of entries for each blueprint and reads all lists. The first is the local blueprint.
func readLists(t *testing.T, blueprints ...[]string) (signers.Lists, error) {
	t.Helper()
	names := []string{"site", "base", "other"}
	var files []signers.File
	for i, entries := range blueprints {
		files = append(files, writeList(t, names[i], "signers:\n  - "+strings.Join(entries, "\n  - ")+"\n"))
	}
	return signers.Read(files)
}

// mustRead is readLists for lists that are valid.
func mustRead(t *testing.T, blueprints ...[]string) signers.Lists {
	t.Helper()
	lists, err := readLists(t, blueprints...)
	if err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}
	return lists
}

// writeList writes content as the signer list of blueprint.
func writeList(t *testing.T, blueprint, content string) signers.File {
	t.Helper()
	path := filepath.Join(t.TempDir(), signers.FileName)
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return signers.File{Blueprint: blueprint, Path: path}
}

// keyEntry returns an entry for example.com/a/ with a new key and the extra fields.
func keyEntry(t *testing.T, extra string) string {
	t.Helper()
	key := strings.ReplaceAll(signertest.PublicKey(t, signertest.NewKey(t)), "\n", `\n`)
	return `{prefix: example.com/a/, key: "` + key + `"` + extra + "}"
}

// expectError fails the test when err is nil or its message lacks one of texts.
func expectError(t *testing.T, err error, texts ...string) {
	t.Helper()
	if err == nil {
		t.Fatal("Expected an error, got nil")
	}
	for _, text := range texts {
		if !strings.Contains(err.Error(), text) {
			t.Errorf("Expected the error to contain %q, got %q", text, err.Error())
		}
	}
}

// expectRemedy fails the test when the remediation of err is not want.
func expectRemedy(t *testing.T, err error, want string) {
	t.Helper()
	if found := werror.Find(err); found == nil || found.Remediation != want {
		t.Errorf("Expected the remediation %q, got %+v", want, found)
	}
}

// =============================================================================
// Test Constructor
// =============================================================================

func TestRead(t *testing.T) {
	t.Run("AcceptsEachKindOfEntry", func(t *testing.T) {
		// Given an entry of each kind
		for name, entry := range map[string]string{
			"identity":   identityEntry,
			"pattern":    "{prefix: example.com/a, identityRegexp: '.*@example\\.com', issuer: https://issuer.example.com}",
			"key":        keyEntry(t, ""),
			"digest":     keyEntry(t, ", digestAlgorithm: sha512"),
			"signatures": keyEntry(t, ", signatures: example.com/signatures"),
			"unsigned":   unsignedEntry,
		} {
			// When windsor reads the list
			_, err := readLists(t, []string{entry})

			// Then it accepts the entry
			if err != nil {
				t.Errorf("%s: expected no error, got %v", name, err)
			}
		}
	})

	t.Run("AcceptsAMissingAndAnEmptyFile", func(t *testing.T) {
		// Given a blueprint with no list, and a blueprint with an empty list
		files := []signers.File{
			{Blueprint: "site", Path: filepath.Join(t.TempDir(), signers.FileName)}, writeList(t, "base", ""),
		}

		// When windsor reads the lists
		lists, err := signers.Read(files)

		// Then no list has a rule
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if rule, err := lists.Find("example.com/a/app"); rule != nil || err != nil {
			t.Errorf("Expected no rule and no error, got %v and %v", rule, err)
		}
	})

	t.Run("RejectsAMalformedEntry", func(t *testing.T) {
		// Given an entry with an error
		for entry, text := range map[string]string{
			"{prefix: example.com/a/}":                                    "set exactly one of",
			"{prefix: example.com/a/, signed: true}":                      "set exactly one of",
			"{prefix: example.com/a/, signed: false, identity: ci}":       "set exactly one of",
			"{prefix: example.com/a/, identity: ci}":                      "need issuer",
			"{prefix: example.com/a/, signed: false, issuer: ci}":         "need issuer",
			"{prefix: example.com/a/, identityRegexp: '(', issuer: x}":    "identityRegexp is not valid",
			"{prefix: example.com/a/, key: abc}":                          "not a public key",
			"{prefix: example.com/a/, signed: false, digestAlgorithm: x}": "digestAlgorithm",
			"{prefix: example.com/a/, signed: false, signatures: x.y/z}":  "signatures must be",
			"{prefix: example.com/a/, signed: false, comment: x}":         "comment",
			"{prefix: app, signed: false}":                                `"app": prefix must be`,
			"{signed: false}":                                             "prefix must be",
			"":                                                            "the 1st entry is empty",
			keyEntry(t, ", digestAlgorithm: md5"):                         "digestAlgorithm must be",
			keyEntry(t, ", signatures: example.com/a/"):                   "signatures must be",
		} {
			// When windsor reads the list
			_, err := readLists(t, []string{entry})

			// Then the message names the blueprint and the error
			expectError(t, err, `"site"`, text)
		}
	})

	t.Run("NamesEachErrorOfEachList", func(t *testing.T) {
		// Given a duplicate prefix in one list and an entry with no signer in another
		_, err := readLists(t, []string{unsignedEntry, "{prefix: EXAMPLE.com/a/, signed: false}"},
			[]string{"{prefix: example.com/b/}"})

		// Then the message names both
		expectError(t, err, `"site"`, "example.com/a/: duplicate prefix", `"base"`, "example.com/b/: set exactly one")
	})

	t.Run("AcceptsOneDocument", func(t *testing.T) {
		// Given lists with document markers, comments, or a directive
		entries := "signers:\n  - " + unsignedEntry + "\n"
		for text, entry := range map[string]bool{
			"# licence\n": false, "# licence\n---\n" + entries: true, "---\n# licence\n" + entries: true,
			entries + "...\n": true, "%YAML 1.2\n---\n" + entries: true,
		} {
			// When windsor reads the list
			lists, err := signers.Read([]signers.File{writeList(t, "site", text)})
			if err != nil {
				t.Errorf("%q: expected no error, got %v", text, err)
				continue
			}

			// Then it has the entry
			if rule, err := lists.Find("example.com/a/app"); err != nil || (rule != nil) != entry {
				t.Errorf("%q: expected an entry %t, got %v and %v", text, entry, rule, err)
			}
		}
	})

	t.Run("RejectsASecondDocument", func(t *testing.T) {
		// Given lists with entries in a second YAML document
		entries := "signers:\n  - " + unsignedEntry + "\n"
		for _, text := range []string{
			entries + "---\n" + entries, "---\n# licence\n---\n" + entries, "---\n---\n" + entries,
			entries + "---\n---\n" + entries, entries + "---\n# x\n---\n" + entries, "signers: []\n...\n" + entries,
			"---\r---\r" + entries,
		} {
			// When windsor reads the list
			_, err := signers.Read([]signers.File{writeList(t, "site", text)})

			// Then it does not drop the entries without an error
			if err == nil || !strings.Contains(err.Error(), "one YAML document") {
				t.Errorf("%q: expected an error for the second document, got %v", text, err)
			}
		}
	})

	t.Run("RejectsAnUnreadableFile", func(t *testing.T) {
		// Given a directory at the path of the list
		_, err := signers.Read([]signers.File{{Blueprint: "site", Path: t.TempDir()}})

		// Then windsor does not take it as a missing list
		expectError(t, err, "failed to read the list")
	})
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestLists_Find(t *testing.T) {
	t.Run("UsesTheLongestPrefix", func(t *testing.T) {
		// Given a prefix of a registry, a longer one, and a full repository
		lists := mustRead(t, []string{
			"{prefix: example.com/, identity: registry, issuer: x}",
			"{prefix: example.com/a/app, identity: app, issuer: x}",
			"{prefix: example.com/a/, identity: group, issuer: x}",
		})

		// When windsor finds the rule of an image, then the longest prefix applies
		for repository, want := range map[string]string{
			"example.com/a/app": "app", "example.com/a/application": "group", "example.com/a/app/sub": "group",
			"example.com/ab": "registry",
		} {
			rule, err := lists.Find(repository)
			if err != nil || rule == nil || rule.Identity != want {
				t.Errorf("%s: expected the rule of %q, got %v and %v", repository, want, rule, err)
			}
		}
		if rule, _ := lists.Find("example.org/a/app"); rule != nil {
			t.Errorf("Expected no rule, got %v", rule)
		}
	})

	t.Run("KnowsEachNameOfARepository", func(t *testing.T) {
		// Given rules for Docker Hub
		lists := mustRead(t, []string{
			"{prefix: docker.io/library/, signed: false}", "{prefix: docker.io/org/app, signed: false}",
		})

		// When an image has another name of the same repository, then the rule applies
		for _, repository := range []string{
			"docker.io/alpine", "index.docker.io/library/alpine", "docker.io:443/org/app", "DOCKER.IO/org/app",
			"docker.io./org/app", "docker.io.:443/org/app",
		} {
			if rule, err := lists.Find(repository); rule == nil || err != nil {
				t.Errorf("%s: expected a rule, got %v", repository, err)
			}
		}
	})

	t.Run("InheritsAndAcceptsAnEqualRule", func(t *testing.T) {
		// Given a source with two rules, and a local list that repeats one of them
		lists := mustRead(t, []string{identityEntry},
			[]string{identityEntry, "{prefix: example.com/b/, signed: false}"})

		// When windsor finds the rules
		repeated, err := lists.Find("example.com/a/app")
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		inherited, err := lists.Find("example.com/b/app")
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then each rule names its blueprint
		if repeated.Blueprint != "site" || inherited.Blueprint != "base" || !inherited.Unsigned() {
			t.Errorf("Expected the rules of site and base, got %q and %q", repeated.Blueprint, inherited.Blueprint)
		}
	})

	t.Run("RejectsDifferentSigners", func(t *testing.T) {
		// Given a source that expects a signer, and a local entry that differs from it
		for name, entry := range map[string]string{
			"unsigned":        unsignedEntry,
			"longer prefix":   "{prefix: example.com/a/app, signed: false}",
			"other identity":  "{prefix: example.com/a/, identity: me@example.com, issuer: https://issuer.example.com}",
			"other issuer":    "{prefix: example.com/a/, identity: ci@example.com, issuer: https://example.org}",
			"pattern":         "{prefix: example.com/a/, identityRegexp: .*, issuer: https://issuer.example.com}",
			"key":             keyEntry(t, ""),
			"other signature": strings.Replace(identityEntry, "}", ", signatures: example.com/s}", 1),
		} {
			lists := mustRead(t, []string{entry}, []string{identityEntry})

			// When windsor finds the rule
			_, err := lists.Find("example.com/a/app")

			// Then the message names the image and both blueprints
			if err == nil {
				t.Errorf("%s: expected an error, got nil", name)
				continue
			}
			expectError(t, err, "example.com/a/app", `"site"`, `"base"`)
			expectRemedy(t, err, "Make the two entries equal, or remove the entry from the local signers.yaml.")
		}
	})

	t.Run("RejectsDifferentSignersOfTwoSources", func(t *testing.T) {
		// Given two sources that differ, and a local list with no entry or with the entry of one source
		for name, entry := range map[string]string{
			"no local entry":        "{prefix: example.com/z/, signed: false}",
			"entry of one source":   identityEntry,
			"entry of other source": unsignedEntry,
		} {
			t.Run(name, func(t *testing.T) {
				lists := mustRead(t, []string{entry}, []string{identityEntry}, []string{unsignedEntry})

				// When windsor finds the rule
				_, err := lists.Find("example.com/a/app")

				// Then the message names both sources, and the hint does not blame the local list
				expectError(t, err, `"base"`, `"other"`)
				expectRemedy(t, err, sourcesRemedy)
			})
		}
	})
}

func TestLists_Check(t *testing.T) {
	t.Run("CountsTheCoveredImages", func(t *testing.T) {
		// Given a list for the local image and a source with one image that no list has
		lists := mustRead(t, []string{identityEntry}, []string{"{prefix: example.com/unused/, signed: false}"})

		// When windsor checks the images
		covered, err := lists.Check([]signers.Image{
			{Repository: "example.com/a/app", Local: true}, {Repository: "example.com/source/app"},
		})

		// Then the image and the unused entry of the source are no failure
		if err != nil || covered != 1 {
			t.Errorf("Expected 1 image and no error, got %d and %v", covered, err)
		}
	})

	t.Run("NamesEachFailure", func(t *testing.T) {
		// Given a local image with no rule, an unused local entry, and two lists that differ
		lists := mustRead(t, []string{unsignedEntry, "{prefix: example.com/unused/, signed: false}"},
			[]string{identityEntry})

		// When windsor checks the images
		_, err := lists.Check([]signers.Image{
			{Repository: "example.com/a/app", Local: true}, {Repository: "example.com/b/app", Local: true},
		})

		// Then the message names each of them
		expectError(t, err, "example.com/b/app: no prefix", "example.com/unused/: no image", `"base" expects signer`)
		expectRemedy(t, err, localRemedy)
	})

	t.Run("GivesTheHintForTwoSourcesThatDiffer", func(t *testing.T) {
		// Given two sources that differ for one image, and a local entry for another image
		lists := mustRead(t, []string{"{prefix: example.com/z/, signed: false}"},
			[]string{identityEntry}, []string{unsignedEntry})
		images := []signers.Image{{Repository: "example.com/a/app", Local: true}, {Repository: "example.com/z/app"}}

		// When no other check fails, then the hint is only about the sources
		_, err := lists.Check(images)
		expectError(t, err, `"base"`, `"other"`)
		expectRemedy(t, err, sourcesRemedy)

		// When a local image also has no entry, then the hint is about the local list and the sources
		_, err = lists.Check(append(images, signers.Image{Repository: "example.com/b/app", Local: true}))
		expectRemedy(t, err, localRemedy+" "+sourcesRemedy)
	})

	t.Run("NeedsAnEntryPerLocalImageWithNoList", func(t *testing.T) {
		// Given no list, when windsor checks a local image, then it fails
		_, err := signers.Lists(nil).Check([]signers.Image{{Repository: "example.com/a/app", Local: true}})
		expectError(t, err, "example.com/a/app")
	})

	t.Run("RejectsAnEmptyInventory", func(t *testing.T) {
		// Given no images, when windsor checks the lists, then it does not report success
		_, err := mustRead(t, []string{identityEntry}).Check(nil)
		expectError(t, err, "no images")
	})
}

func TestRule_String(t *testing.T) {
	t.Run("DescribesEachKindOfEntry", func(t *testing.T) {
		// Given an entry of each kind
		for entry, want := range map[string]string{
			identityEntry: `signer "ci@example.com" from issuer "https://issuer.example.com"`,
			unsignedEntry: "no signature",
			"{prefix: example.com/a/, identityRegexp: a.*, issuer: x}":      `a signer that matches "a.*" from issuer "x"`,
			keyEntry(t, ", digestAlgorithm: sha512, signatures: x.io/sigs"): " with sha512 in x.io/sigs",
		} {
			rule, err := mustRead(t, []string{entry}).Find("example.com/a/app")
			if err != nil {
				t.Fatalf("Expected no error, got %v", err)
			}

			// When windsor describes the rule, then the text has the signer
			if !strings.Contains(rule.String(), want) {
				t.Errorf("Expected %q, got %q", want, rule.String())
			}
		}
	})
}
