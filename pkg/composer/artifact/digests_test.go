package artifact_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/windsorcli/cli/pkg/composer/artifact"
)

// =============================================================================
// Test Public Methods
// =============================================================================

var (
	hexA = strings.Repeat("a", 64)
	hexB = strings.Repeat("b", 64)
)

func TestScanDigests(t *testing.T) {
	cases := []struct {
		name    string
		file    string
		content string
		want    []string
	}{
		{"ImageWithTag", "k/a.yaml", "image: repo.io/a:v1@sha256:" + hexA, []string{"repo.io/a:v1@sha256:" + hexA}},
		{"ImageWithNoTag", "k/a.yaml", "- image: repo.io/a@sha256:" + hexA, []string{"repo.io/a@sha256:" + hexA}},
		{"HelmTagValue", "k/a.yaml", `tag: "1.2.3@sha256:` + hexA + `"`, []string{"1.2.3@sha256:" + hexA}},
		{"TerraformString", "t/a.tf", `  name = "repo.io/a:v1@sha256:` + hexA + `"`, []string{"repo.io/a:v1@sha256:" + hexA}},
		{
			"QuotedInJSON", "k/a.yaml",
			`vms: '[{"image":"repo.io/a@sha256:` + hexA + `"}]'`,
			[]string{"repo.io/a@sha256:" + hexA},
		},
		{"Flag", "k/a.yaml", "- --image=repo.io/a@sha256:" + hexA, []string{"repo.io/a@sha256:" + hexA}},
		{
			"TwoOnOneLine", "k/a.yaml",
			"x: [a@sha256:" + hexA + ", b@sha256:" + hexB + "]",
			[]string{"a@sha256:" + hexA, "b@sha256:" + hexB},
		},
		{
			"HashInQuotes", "k/a.yaml",
			`x: "a # b" # c@sha256:` + hexA + "\ny: \"# d@sha256:" + hexB + `"`,
			[]string{"d@sha256:" + hexB},
		},
		{"ApostropheBeforeComment", "k/a.yaml", "x: don't # a@sha256:" + hexA, nil},
		{"YAMLComment", "k/a.yaml", "# digest-pin: a:v1@sha256:" + hexA + "\nx: y # a@sha256:" + hexB, nil},
		{"HCLComments", "t/a.tf", "// a@sha256:" + hexA + "\n/* b\n a@sha256:" + hexA + " */\nx = 1 # a@sha256:" + hexB, nil},
		{"CodeAfterBlockComment", "t/a.tf", `/* c */ x = "a@sha256:` + hexA + `"`, []string{"a@sha256:" + hexA}},
		{"HCLCommentsWithNoSpace", "t/a.tf", "x = 1#a@sha256:" + hexA + "\nx = \"y\"//a@sha256:" + hexA, nil},
		{
			"CommentMarkerInHeredoc", "t/a.tf",
			"x = <<-EOT\n  ls /* # a@sha256:" + hexB + "\n  EOT\nimage = \"a@sha256:" + hexA + "\"",
			[]string{"a@sha256:" + hexA},
		},
		{"DoubledSingleQuote", "k/a.yaml", "d: 'it''s # a@sha256:" + hexA + "'", []string{"a@sha256:" + hexA}},
		{"Checksum", "k/a.yaml", "checksum: sha256:" + hexA + "\ndigest: sha256:" + hexB, nil},
		{"DockerURL", "k/a.yaml", "url: docker://quay.io/a/disk@sha256:" + hexA, []string{"quay.io/a/disk@sha256:" + hexA}},
		{"SourceURL", "k/a.yaml", "url: oci://ghcr.io/windsorcli/core:v1@sha256:" + hexA, nil},
		{"ShortDigest", "k/a.yaml", "image: a@sha256:abc123", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Given a file body

			// When it is scanned
			refs := artifact.ScanDigests(tc.file, []byte(tc.content))

			// Then each image digest outside a comment is a reference
			var got []string
			for _, ref := range refs {
				got = append(got, ref.Value)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("expected %q, got %q", tc.want, got)
			}
		})
	}
}

func TestScanDigestsNoneMarker(t *testing.T) {
	image := "image: a@sha256:" + hexA
	cases := []struct {
		name    string
		file    string
		content string
		want    []int
	}{
		{"LineOfItsOwn", "k/a.yaml", "# artifact: none\n" + image, nil},
		{"SkipsBlankAndCommentLines", "k/a.yaml", "# artifact: none\n\n# builds only\n" + image, nil},
		{"EndOfLine", "k/a.yaml", image + " # artifact: none", nil},
		{"SlashesOnItsOwnLine", "t/a.tf", "// artifact: none\nx = \"a@sha256:" + hexA + "\"", nil},
		{"SlashesAtEndOfLine", "t/a.tf", "x = \"a@sha256:" + hexA + "\" // artifact: none", nil},
		{"SameDigestOnAnotherLine", "k/a.yaml", "# artifact: none\n" + image + "\n" + image, []int{3}},
		{"EndOfLineBindsOnlyItsLine", "k/a.yaml", image + " # artifact: none\n" + image, []int{2}},
		{"AboveALineWithNoDigest", "k/a.yaml", "# artifact: none\nx: y\n" + image, []int{3}},
		{"AnotherWord", "k/a.yaml", "# artifact: nonesuch\n" + image, []int{2}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Given a file body with a marker

			// When it is scanned for digests and for tags
			refs := artifact.ScanDigests(tc.file, []byte(tc.content))
			tags, err := artifact.ScanTags(tc.file, []byte(tc.content))

			// Then only the lines with no marker give references, and the marker is not a tag
			var got []int
			for _, ref := range refs {
				got = append(got, ref.Line)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("expected lines %v, got %v", tc.want, got)
			}
			if err != nil || len(tags) != 0 {
				t.Errorf("expected no tags and no error, got %v and %v", tags, err)
			}
		})
	}
}

func TestScanDigestsScoped(t *testing.T) {
	t.Run("ReadsOnlyTheFilesOfTheScopeAndNoTestFiles", func(t *testing.T) {
		// Given a used file, an unused file, a facet and a blueprint test
		root := t.TempDir()
		line := "image: a@sha256:" + hexA + "\n"
		writeTree(t, root, map[string]string{
			"kustomize/used/a.yaml":         line,
			"kustomize/unused/a.yaml":       line,
			"_template/facets/f.yaml":       line,
			"_template/tests/f.test.yaml":   line,
			"contexts/_template/x.test.yml": line,
		})

		// When the scope has one kustomization
		refs, err := artifact.ScanDigestsScoped(root, artifact.TagScope{
			Kustomizations: []artifact.KustomizationScope{{Name: "used", Dir: "kustomize/used"}},
		})

		// Then the references come from the used file and the facet, with their lines
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		var got []string
		for _, ref := range refs {
			if ref.Line != 1 || ref.Digest != "sha256:"+hexA {
				t.Errorf("unexpected reference %+v", ref)
			}
			got = append(got, ref.File)
		}
		want := []string{"_template/facets/f.yaml", "kustomize/used/a.yaml"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("expected %v, got %v", want, got)
		}
	})
}

func TestScanDigestsDir(t *testing.T) {
	t.Run("ReadsTheWholeSource", func(t *testing.T) {
		// Given a source with a file that no scope names, and a blueprint test
		root := t.TempDir()
		writeTree(t, root, map[string]string{
			"kustomize/unused/a.yaml":     "image: a@sha256:" + hexA + "\n",
			"_template/tests/f.test.yaml": "image: b@sha256:" + hexB + "\n",
		})

		// When the whole source is scanned
		refs, err := artifact.ScanDigestsDir(root)

		// Then the unused file gives a reference and the test gives none
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if len(refs) != 1 || refs[0].File != "kustomize/unused/a.yaml" {
			t.Errorf("unexpected references %+v", refs)
		}
	})
}
