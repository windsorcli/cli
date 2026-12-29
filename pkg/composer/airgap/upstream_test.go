package airgap_test

import (
	"context"
	"crypto"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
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

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer/airgap"
	"github.com/windsorcli/cli/pkg/composer/inventory"
	"github.com/windsorcli/cli/pkg/composer/signers"
	"github.com/windsorcli/cli/pkg/composer/signers/signertest"
)

// =============================================================================
// Test Setup
// =============================================================================

const (
	publisher = "https://github.com/example/app/.github/workflows/release.yaml@refs/heads/main"
	issuer    = "https://token.actions.githubusercontent.com"

	// simpleSigning is the media type of a signature layer in the simple signing format.
	simpleSigning = "application/vnd.dev.cosign.simplesigning.v1+json"
)

// listedSite is a site whose blueprint has a signer list, and the certificate authority of its publishers.
type listedSite struct {
	*site
	sigstore *signertest.Sigstore
	files    []signers.File
}

// newListedSite returns a site with the entries of one signer list.
func newListedSite(t *testing.T, entries ...string) *listedSite {
	t.Helper()
	s := &listedSite{site: newSite(t), sigstore: signertest.New(t)}
	s.builder.TrustedRoot = s.sigstore.TrustedRoot
	s.addList(t, "local", entries...)
	return s
}

// addList adds the signer list of blueprint.
func (s *listedSite) addList(t *testing.T, blueprint string, entries ...string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), signers.FileName)
	writeFile(t, path, "signers:\n"+strings.Join(entries, ""))
	s.files = append(s.files, signers.File{Blueprint: blueprint, Path: path})
}

// build writes the bundle for images.
func (s *listedSite) build(images ...inventory.Entry) (*airgap.Summary, error) {
	return s.builder.Build(context.Background(), &inventory.Result{
		Inventory: inventory.Inventory{Context: "site", Artifacts: images},
		Tree:      inventory.SourceTree{Name: "site", Artifacts: images},
		Signers:   s.files,
	}, s.options)
}

// keyless returns a list entry for prefix with an exact identity.
func keyless(prefix, identity string) string {
	return fmt.Sprintf("  - prefix: %s\n    identity: %s\n    issuer: %s\n", prefix, identity, issuer)
}

// pushSignature pushes candidate as a signature of digest, in the format that the candidate has.
func (u *upstream) pushSignature(t *testing.T, repository, digest string, candidate signers.Candidate) {
	t.Helper()
	if candidate.Bundle != nil {
		u.pushReferrer(t, repository, digest, candidate.Bundle)
		return
	}
	layer := static.NewLayer(candidate.Payload, simpleSigning)
	img, err := mutate.Append(mutate.MediaType(empty.Image, types.OCIManifestSchema1),
		mutate.Addendum{Layer: layer, Annotations: candidate.Annotations})
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(u.reference(t, repository, strings.Replace(digest, ":", "-", 1)+".sig"), img); err != nil {
		t.Fatal(err)
	}
}

// pushReferrer pushes a Sigstore bundle in a manifest that refers to digest.
func (u *upstream) pushReferrer(t *testing.T, repository, digest string, bundle []byte) {
	t.Helper()
	u.pushManifest(t, repository, digest, map[string]string{
		"dev.sigstore.bundle.content": "dsse-envelope", "dev.sigstore.bundle.predicateType": signertest.SignPredicate,
	}, mutate.Addendum{Layer: static.NewLayer(bundle, signertest.BundleType)})
}

// pushReferrerLayer pushes a layer in the simple signing format in a manifest that refers to digest.
func (u *upstream) pushReferrerLayer(t *testing.T, repository, digest string, candidate signers.Candidate) {
	t.Helper()
	u.pushManifest(t, repository, digest, nil, mutate.Addendum{
		Layer: static.NewLayer(candidate.Payload, simpleSigning), Annotations: candidate.Annotations})
}

// pushManifest pushes a manifest with layers that refers to digest, and returns its reference.
func (u *upstream) pushManifest(
	t *testing.T, repository, digest string, annotations map[string]string, layers ...mutate.Addendum,
) name.Digest {
	t.Helper()
	subject, err := v1.NewHash(digest)
	if err != nil {
		t.Fatal(err)
	}
	img, err := mutate.Append(mutate.MediaType(empty.Image, types.OCIManifestSchema1), layers...)
	if err != nil {
		t.Fatal(err)
	}
	referrer := mutate.Subject(mutate.Annotations(img, annotations), v1.Descriptor{
		MediaType: types.OCIManifestSchema1, Digest: subject}).(v1.Image)
	manifest, err := referrer.Digest()
	if err != nil {
		t.Fatal(err)
	}
	ref, err := name.NewDigest(u.registry + "/" + repository + "@" + manifest.String())
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(ref, referrer); err != nil {
		t.Fatal(err)
	}
	return ref
}

// refuseFirst makes the registry refuse the first read of a signature tag. It answers later reads with status 404
// and code.
func (u *upstream) refuseFirst(t *testing.T, code string) {
	t.Helper()
	var reads atomic.Int32
	images := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, ".sig") {
			images.ServeHTTP(w, r)
			return
		}
		status, body := http.StatusNotFound, fmt.Sprintf(`{"errors":[{"code":%q}]}`, code)
		if reads.Add(1) == 1 {
			status, body = http.StatusForbidden, `{"errors":[{"code":"DENIED","message":"\u001b[2Jno access"}]}`
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	u.registry = strings.TrimPrefix(server.URL, "http://")
}

// indexDigest returns the digest of the index at a tag.
func (u *upstream) indexDigest(t *testing.T, repository, tag string) string {
	t.Helper()
	descriptor, err := remote.Head(u.reference(t, repository, tag))
	if err != nil {
		t.Fatal(err)
	}
	return descriptor.Digest.String()
}

// recorded returns the signature that bundle.json has for reference.
func (s *listedSite) recorded(t *testing.T, reference string) *airgap.Signature {
	t.Helper()
	var manifest airgap.Manifest
	if err := json.Unmarshal(s.read(t, airgap.ManifestName), &manifest); err != nil {
		t.Fatal(err)
	}
	for _, entry := range manifest.Artifacts {
		if entry.Reference == reference {
			return entry.Signature
		}
	}
	t.Fatalf("Expected %s in %s", reference, airgap.ManifestName)
	return nil
}

// expectNoBundle fails the test when the output directory has a manifest.
func (s *listedSite) expectNoBundle(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(s.options.Output, airgap.ManifestName)); !os.IsNotExist(err) {
		t.Errorf("Expected no %s, got %v", airgap.ManifestName, err)
	}
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestBuilder_Build_Signatures(t *testing.T) {
	t.Run("RecordsTheSignerOfAnImage", func(t *testing.T) {
		for format, push := range map[string]func(*testing.T, *upstream, *signertest.Sigstore, string){
			"SignatureTag": func(t *testing.T, up *upstream, s *signertest.Sigstore, digest string) {
				up.pushSignature(t, "example/app", digest, s.Layer(t, publisher, issuer, digest))
			},
			"BundleInReferrer": func(t *testing.T, up *upstream, s *signertest.Sigstore, digest string) {
				up.pushSignature(t, "example/app", digest,
					s.Bundle(t, publisher, issuer, digest, signertest.SignPredicate))
			},
			"LayerInReferrer": func(t *testing.T, up *upstream, s *signertest.Sigstore, digest string) {
				up.pushReferrerLayer(t, "example/app", digest, s.Layer(t, publisher, issuer, digest))
			},
		} {
			t.Run(format, func(t *testing.T) {
				// Given a signed image of the listed publisher
				up := startUpstream(t)
				s := newListedSite(t, keyless(up.registry+"/example/", publisher))
				image, digest := up.pushImage(t, "example/app", "1.0.0")
				push(t, up, s.sigstore, digest)

				// When building the bundle
				summary, err := s.build(image)
				if err != nil {
					t.Fatalf("Expected no error, got %v", err)
				}

				// Then the bundle has the result
				want := airgap.Signature{Status: airgap.SignatureVerified, Identity: publisher, Issuer: issuer,
					Blueprint: "local"}
				if got := s.recorded(t, image.Reference); got == nil || *got != want {
					t.Errorf("Expected %+v, got %+v", want, got)
				}
				if got := summary.String(); !strings.Contains(got, "Images      1 verified\n") {
					t.Errorf("Expected the result in the summary, got %q", got)
				}
			})
		}
	})

	t.Run("RecordsTheKeyOfAnImage", func(t *testing.T) {
		// Given an image with the signature of a public key
		up, key := startUpstream(t), signertest.NewKey(t)
		pem := strings.ReplaceAll(strings.TrimSpace(signertest.PublicKey(t, key)), "\n", "\n      ")
		s := newListedSite(t, "  - prefix: "+up.registry+"/example/\n    key: |\n      "+pem+"\n")
		image, digest := up.pushImage(t, "example/app", "1.0.0")
		up.pushSignature(t, "example/app", digest, signertest.KeyLayer(t, key, crypto.SHA256, digest))

		// When building the bundle
		if _, err := s.build(image); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the bundle has the fingerprint of the key
		got := s.recorded(t, image.Reference)
		if got == nil || got.Status != airgap.SignatureVerified || !strings.HasPrefix(got.Key, "SHA256:") {
			t.Errorf("Expected a verified key, got %+v", got)
		}
	})

	t.Run("ChecksTheIndexDigestOfAnImageWithOneArchitecture", func(t *testing.T) {
		// Given a context for amd64, and an image for two architectures whose publisher signed the index
		up := startUpstream(t)
		s := newListedSite(t, keyless(up.registry+"/example/", publisher))
		s.values["workstation.arch"] = "amd64"
		image, architectures := up.pushIndex(t, "example/app", "1.0.0", "amd64", "arm64")
		digest := up.indexDigest(t, "example/app", "1.0.0")
		up.pushSignature(t, "example/app", digest, s.sigstore.Layer(t, publisher, issuer, digest))

		// When building the bundle
		summary, err := s.build(image)

		// Then windsor verifies the signature of the index, and the bundle has one architecture
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if got := artifact(t, summary, image); got.Digest != architectures["amd64"] || got.OriginalDigest != digest {
			t.Errorf("Expected the amd64 image with the digest of the index, got %+v", got)
		}
		if !s.hasBlob(architectures["amd64"]) || s.hasBlob(architectures["arm64"]) {
			t.Error("Expected oci/ to have only the amd64 image")
		}
		if got := s.recorded(t, image.Reference); got == nil || got.Status != airgap.SignatureVerified {
			t.Errorf("Expected a verified image, got %+v", got)
		}
	})

	t.Run("ReadsTheSignatureRepositoryOfTheEntry", func(t *testing.T) {
		// Given a publisher that keeps its signatures in another repository
		up := startUpstream(t)
		s := newListedSite(t, keyless(up.registry+"/example/", publisher)+
			"    signatures: "+up.registry+"/example/signatures\n")
		image, digest := up.pushImage(t, "example/app", "1.0.0")
		up.pushSignature(t, "example/signatures", digest, s.sigstore.Layer(t, publisher, issuer, digest))

		// When building the bundle
		_, err := s.build(image)

		// Then windsor finds the signature
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
	})

	t.Run("RecordsAnUnsignedAndAnUnlistedImage", func(t *testing.T) {
		// Given an image that its publisher does not sign, and an image that no list has
		up := startUpstream(t)
		s := newListedSite(t, "  - prefix: "+up.registry+"/example/\n    signed: false\n")
		unsigned, _ := up.pushImage(t, "example/app", "1.0.0")
		unlisted, _ := up.pushImage(t, "other/app", "1.0.0")

		// When building the bundle
		summary, err := s.build(unsigned, unlisted)
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the bundle tells the two apart
		if got := s.recorded(t, unsigned.Reference); got == nil || got.Status != airgap.SignatureNone ||
			got.Blueprint != "local" {
			t.Errorf("Expected an unsigned image, got %+v", got)
		}
		bare := airgap.Signature{Status: airgap.SignatureUnlisted}
		if got := s.recorded(t, unlisted.Reference); got == nil || *got != bare {
			t.Errorf("Expected an unlisted image, got %+v", got)
		}
		want := "Images      1 not signed by the publisher, 1 with no signer listed\n"
		if got := summary.String(); !strings.Contains(got, want) {
			t.Errorf("Expected %q, got %q", want, got)
		}
	})

	t.Run("NamesTheUnlistedImagesInTheSummary", func(t *testing.T) {
		// Given 21 images that no list has
		up := startUpstream(t)
		s := newListedSite(t, "  - prefix: "+up.registry+"/example/\n    signed: false\n")
		var images []inventory.Entry
		for i := range 21 {
			image, _ := up.pushImage(t, fmt.Sprintf("other/app-%02d", i), "1.0.0")
			images = append(images, image)
		}

		// When building the bundle
		summary, err := s.build(images...)
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the summary names the first 20 images and counts the others
		got := summary.String()
		for _, want := range []string{
			"No signer   " + up.registry + "/other/app-00:1.0.0\n", "/other/app-19:1.0.0\n            and 1 more\n",
		} {
			if !strings.Contains(got, want) {
				t.Errorf("Expected %q in:\n%s", want, got)
			}
		}
		if strings.Contains(got, "app-20") {
			t.Errorf("Expected 20 names, got:\n%s", got)
		}
	})

	t.Run("NamesEachUnverifiedImageInOneError", func(t *testing.T) {
		// Given an image with no signature, and an image with the signature of another identity
		up := startUpstream(t)
		s := newListedSite(t, keyless(up.registry+"/example/", publisher))
		missing, _ := up.pushImage(t, "example/missing", "1.0.0")
		wrong, digest := up.pushImage(t, "example/wrong", "2.0.0")
		up.pushSignature(t, "example/wrong", digest, s.sigstore.Layer(t, "https://example.com/other", issuer, digest))

		// When building the bundle
		_, err := s.build(missing, wrong)

		// Then the error has both images with their reasons, and the remedy starts with the publisher
		expectError(t, err, missing.Reference+":1.0.0: the image has no signature", publisher,
			wrong.Reference+":2.0.0: ", "https://example.com/other", "windsor looked in "+wrong.Reference)
		found := werror.Find(err)
		if found == nil || !strings.HasPrefix(found.Remediation, "Ask the publisher") ||
			!strings.Contains(found.Remediation, "--allow-unverified") {
			t.Errorf("Expected a remedy with the publisher and the flag, got %+v", found)
		}
		s.expectNoBundle(t)
	})

	t.Run("NamesTheSourceDigestOfAnUnverifiedImageWithNoTag", func(t *testing.T) {
		// Given an image with no signature that the project names by the digest of its index
		up := startUpstream(t)
		s := newListedSite(t, keyless(up.registry+"/example/", publisher))
		image, architectures := up.pinnedIndex(t, "example/app")
		image.Version = ""

		// When building the bundle for one architecture
		_, err := s.build(image)

		// Then the error has the digest that the publisher can sign
		expectError(t, err, image.Reference+"@"+image.Digest+": the image has no signature")
		for architecture, digest := range architectures {
			if strings.Contains(err.Error(), digest) {
				t.Errorf("Expected no digest of the %s image, got %v", architecture, err)
			}
		}
	})

	t.Run("RecordsAnUnverifiedImageThatTheBuilderAllows", func(t *testing.T) {
		// Given an image with no signature, an image of another signer, and a signed image
		up := startUpstream(t)
		s := newListedSite(t, keyless(up.registry+"/example/", publisher))
		s.options.AllowUnverified = true
		missing, _ := up.pushImage(t, "example/missing", "1.0.0")
		wrong, digest := up.pushImage(t, "example/wrong", "2.0.0")
		up.pushSignature(t, "example/wrong", digest, s.sigstore.Layer(t, "https://example.com/other", issuer, digest))
		signed, digest := up.pushImage(t, "example/signed", "3.0.0")
		up.pushSignature(t, "example/signed", digest, s.sigstore.Layer(t, publisher, issuer, digest))

		// When building the bundle
		summary, err := s.build(missing, wrong, signed)
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the bundle has the reason and the expected signer of each exception
		for reference, reason := range map[string]string{
			missing.Reference: "the image has no signature", wrong.Reference: "https://example.com/other",
		} {
			got := s.recorded(t, reference)
			if got == nil || got.Status != airgap.SignatureUnverified || got.Blueprint != "local" ||
				!strings.Contains(got.Reason, reason) || !strings.Contains(got.Expected, publisher) || got.Identity != "" {
				t.Errorf("Expected %s to be unverified because of %q, got %+v", reference, reason, got)
			}
		}
		if got := s.recorded(t, signed.Reference); got == nil || got.Status != airgap.SignatureVerified || got.Reason != "" {
			t.Errorf("Expected a verified image, got %+v", got)
		}

		// And the build warns about each one
		if len(summary.Warnings) != 2 || !strings.Contains(summary.Warnings[0], missing.Reference+":1.0.0") ||
			!strings.Contains(summary.Warnings[1], wrong.Reference+":2.0.0") {
			t.Errorf("Expected a warning for each unverified image, got %q", summary.Warnings)
		}
		if want := "Images      1 verified, 2 not verified\n"; !strings.Contains(summary.String(), want) {
			t.Errorf("Expected %q, got %q", want, summary)
		}

		// And the report of the site names each one
		report := inspectBundle(t, s.site, airgap.InspectOptions{AllowUnsigned: true}).String()
		for _, want := range []string{
			"Images      1 verified, 2 not verified\n",
			"Unverified  " + missing.Reference + ":1.0.0: the image has no signature. The signer list",
			wrong.Reference + ":2.0.0: ", publisher,
		} {
			if !strings.Contains(report, want) {
				t.Errorf("Expected %q in:\n%s", want, report)
			}
		}
	})

	t.Run("RefusesAnImageWithOnlyAttestations", func(t *testing.T) {
		// Given an image with an SBOM and a provenance statement of its publisher, and no image signature
		for _, annotated := range []bool{true, false} {
			up := startUpstream(t)
			s := newListedSite(t, keyless(up.registry+"/example/", publisher))
			image, digest := up.pushImage(t, "example/app", "1.0.0")
			for _, predicate := range []string{"https://spdx.dev/Document", "https://slsa.dev/provenance/v1"} {
				var annotations map[string]string
				if annotated {
					annotations = map[string]string{"dev.sigstore.bundle.predicateType": predicate}
				}
				bundle := s.sigstore.Bundle(t, publisher, issuer, digest, predicate).Bundle
				up.pushManifest(t, "example/app", digest, annotations,
					mutate.Addendum{Layer: static.NewLayer(bundle, signertest.BundleType)})
			}

			// When building the bundle
			_, err := s.build(image)

			// Then windsor finds no signature
			expectError(t, err, "the image has no signature")
			s.expectNoBundle(t)
		}
	})

	t.Run("StopsForAFaultThatIsNotARefusalWithAllowUnverified", func(t *testing.T) {
		// Given a builder that allows unverified images, and a registry that refuses to give the signatures
		up := startUpstream(t)
		up.refuseFirst(t, "NAME_UNKNOWN")
		s := newListedSite(t, keyless(up.registry+"/example/", publisher))
		s.options.AllowUnverified = true
		image, _ := up.pushImage(t, "example/app", "1.0.0")

		// When building the bundle
		_, err := s.build(image)

		// Then the build stops
		expectError(t, err, "DENIED")
		s.expectNoBundle(t)
	})

	t.Run("StopsForAConflictWithAllowUnverified", func(t *testing.T) {
		// Given a builder that allows unverified images, and a list that loosens the rule of its source
		up := startUpstream(t)
		s := newListedSite(t, "  - prefix: "+up.registry+"/example/app\n    signed: false\n")
		s.addList(t, "core", keyless(up.registry+"/example/", publisher))
		s.options.AllowUnverified = true
		image, _ := up.pushImage(t, "example/app", "1.0.0")

		// When building the bundle
		_, err := s.build(image)

		// Then the build stops
		expectError(t, err, "core", up.registry+"/example/app")
		s.expectNoBundle(t)
	})

	t.Run("StopsForAnotherSigner", func(t *testing.T) {
		// Given an image with a valid signature of an identity that the list does not have
		up := startUpstream(t)
		s := newListedSite(t, keyless(up.registry+"/example/", publisher))
		image, digest := up.pushImage(t, "example/app", "1.0.0")
		other := "https://github.com/attacker/app/.github/workflows/release.yaml@refs/heads/main"
		up.pushSignature(t, "example/app", digest, s.sigstore.Layer(t, other, issuer, digest))

		// When building the bundle
		_, err := s.build(image)

		// Then the error names the image and both signers, and there is no bundle
		expectError(t, err, image.Reference, "different signer", other, publisher)
		s.expectNoBundle(t)
	})

	t.Run("StopsForAMissingSignature", func(t *testing.T) {
		// Given an image with no signature
		up := startUpstream(t)
		s := newListedSite(t, keyless(up.registry+"/example/", publisher))
		image, _ := up.pushImage(t, "example/app", "1.0.0")

		// When building the bundle
		_, err := s.build(image)

		// Then the error names the image and the expected signer, and there is no bundle
		expectError(t, err, image.Reference, "has no signature", publisher)
		s.expectNoBundle(t)
	})

	t.Run("StopsForTheSignatureOfAnotherImage", func(t *testing.T) {
		// Given an image whose signature tag has the signature of another digest
		up := startUpstream(t)
		s := newListedSite(t, keyless(up.registry+"/example/", publisher))
		image, digest := up.pushImage(t, "example/app", "1.0.0")
		_, older := up.pushImage(t, "example/app", "0.9.0")
		up.pushSignature(t, "example/app", digest, s.sigstore.Layer(t, publisher, issuer, older))

		// When building the bundle
		_, err := s.build(image)

		// Then the error has both digests
		expectError(t, err, image.Reference, digest, older)
		s.expectNoBundle(t)
	})

	t.Run("StopsForAnotherSignerInAReferrer", func(t *testing.T) {
		// Given an image whose referrer has a signature layer of an identity that the list does not have
		up := startUpstream(t)
		s := newListedSite(t, keyless(up.registry+"/example/", publisher))
		image, digest := up.pushImage(t, "example/app", "1.0.0")
		other := "https://github.com/attacker/app/.github/workflows/release.yaml@refs/heads/main"
		up.pushReferrerLayer(t, "example/app", digest, s.sigstore.Layer(t, other, issuer, digest))

		// When building the bundle
		_, err := s.build(image)

		// Then the error names the image and both signers, and there is no bundle
		expectError(t, err, image.Reference, "different signer", other, publisher)
		s.expectNoBundle(t)
	})

	t.Run("StopsForTheSignatureOfAnotherImageInAReferrer", func(t *testing.T) {
		// Given an image whose referrer has a signature layer of the listed publisher for another digest
		up := startUpstream(t)
		s := newListedSite(t, keyless(up.registry+"/example/", publisher))
		image, digest := up.pushImage(t, "example/app", "1.0.0")
		_, older := up.pushImage(t, "example/app", "0.9.0")
		up.pushReferrerLayer(t, "example/app", digest, s.sigstore.Layer(t, publisher, issuer, older))

		// When building the bundle
		_, err := s.build(image)

		// Then the error has both digests, and there is no bundle
		expectError(t, err, image.Reference, digest, older)
		s.expectNoBundle(t)
	})

	t.Run("StopsForAConflictBeforeItCopiesAnImage", func(t *testing.T) {
		// Given a list that loosens the rule of its source
		up := startUpstream(t)
		s := newListedSite(t, "  - prefix: "+up.registry+"/example/app\n    signed: false\n")
		s.addList(t, "core", keyless(up.registry+"/example/", publisher))
		image, digest := up.pushImage(t, "example/app", "1.0.0")

		// When building the bundle
		_, err := s.build(image)

		// Then the error names the image and both blueprints, and oci/ does not have the image
		expectError(t, err, image.Reference, "local", "core")
		if s.hasBlob(digest) {
			t.Error("Expected no image in oci/")
		}
	})

	t.Run("StopsForTooManySignatureLayers", func(t *testing.T) {
		// Given a signature tag with more layers than windsor reads
		up := startUpstream(t)
		s := newListedSite(t, keyless(up.registry+"/example/", publisher))
		image, digest := up.pushImage(t, "example/app", "1.0.0")
		layer := static.NewLayer([]byte("{}"), simpleSigning)
		layers := make([]mutate.Addendum, 101)
		for i := range layers {
			layers[i] = mutate.Addendum{Layer: layer}
		}
		img, err := mutate.Append(empty.Image, layers...)
		if err != nil {
			t.Fatal(err)
		}
		tag := up.reference(t, "example/app", strings.Replace(digest, ":", "-", 1)+".sig")
		if err := remote.Write(tag, img); err != nil {
			t.Fatal(err)
		}

		// When building the bundle
		_, err = s.build(image)

		// Then the error has the limit
		expectError(t, err, "more than 100 layers")
	})

	t.Run("StopsForTooManySignaturesInReferrers", func(t *testing.T) {
		bundle := mutate.Addendum{Layer: static.NewLayer([]byte("{}"), signertest.BundleType)}
		layer := mutate.Addendum{Layer: static.NewLayer([]byte("{}"), simpleSigning)}
		for name, layers := range map[string][]mutate.Addendum{
			"Bundles": slices.Repeat([]mutate.Addendum{bundle}, 101),
			"Layers":  slices.Repeat([]mutate.Addendum{layer}, 101),
			"Both":    append(slices.Repeat([]mutate.Addendum{bundle}, 50), slices.Repeat([]mutate.Addendum{layer}, 51)...),
		} {
			t.Run(name, func(t *testing.T) {
				// Given a referrer with more signatures than windsor reads
				up := startUpstream(t)
				s := newListedSite(t, keyless(up.registry+"/example/", publisher))
				image, digest := up.pushImage(t, "example/app", "1.0.0")
				up.pushManifest(t, "example/app", digest, nil, layers...)

				// When building the bundle
				_, err := s.build(image)

				// Then the error has the limit
				expectError(t, err, "more than 100 signatures")
			})
		}
	})

	t.Run("StopsForASignatureThatIsTooLargeInAReferrer", func(t *testing.T) {
		// Given a referrer with a signature layer that is larger than windsor reads
		up := startUpstream(t)
		s := newListedSite(t, keyless(up.registry+"/example/", publisher))
		image, digest := up.pushImage(t, "example/app", "1.0.0")
		up.pushReferrerLayer(t, "example/app", digest, signers.Candidate{Payload: make([]byte, 4<<20+1)})

		// When building the bundle
		_, err := s.build(image)

		// Then the error has the limit
		expectError(t, err, "larger than 4194304 bytes")
	})

	t.Run("IgnoresReferrersThatAreNotSignatures", func(t *testing.T) {
		// Given a signed image with 101 attestations, a referrer with 101 layers, and a referrer that is deleted
		up := startUpstream(t)
		s := newListedSite(t, keyless(up.registry+"/example/", publisher))
		image, digest := up.pushImage(t, "example/app", "1.0.0")
		for i := range 101 {
			attestation := static.NewLayer(fmt.Appendf(nil, "{%d}", i), signertest.BundleType)
			up.pushManifest(t, "example/app", digest, map[string]string{
				"dev.sigstore.bundle.predicateType": "https://slsa.dev/provenance/v1",
			}, mutate.Addendum{Layer: attestation})
		}
		text := static.NewLayer([]byte("notes"), "text/plain")
		up.pushManifest(t, "example/app", digest, nil, slices.Repeat([]mutate.Addendum{{Layer: text}}, 101)...)
		deleted := up.pushManifest(t, "example/app", digest, nil, mutate.Addendum{Layer: text})
		up.pushSignature(t, "example/app", digest,
			s.sigstore.Bundle(t, publisher, issuer, digest, signertest.SignPredicate))
		if err := remote.Delete(deleted); err != nil {
			t.Fatal(err)
		}

		// When building the bundle
		_, err := s.build(image)

		// Then windsor finds the signature
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if signature := s.recorded(t, image.Reference); signature.Status != airgap.SignatureVerified {
			t.Errorf("Expected a verified image, got %+v", signature)
		}
	})

	t.Run("KeepsTheRefusalOfARegistry", func(t *testing.T) {
		// Given a registry that refuses the credentials, and hides the repository from a read with none
		up := startUpstream(t)
		up.refuseFirst(t, "NAME_UNKNOWN")
		s := newListedSite(t, keyless(up.registry+"/example/", publisher))
		image, _ := up.pushImage(t, "example/app", "1.0.0")

		// When building the bundle
		_, err := s.build(image)

		// Then the error has the refusal, the repository, and no control character
		expectError(t, err, "DENIED", "windsor looked in "+up.registry+"/example/app")
		if strings.Contains(err.Error(), "no signature") || strings.Contains(err.Error(), "\x1b") {
			t.Errorf("Expected only the refusal in printable text, got %q", err)
		}
	})

	t.Run("AcceptsTheAnonymousAnswerOfAPublicRepository", func(t *testing.T) {
		// Given a registry that refuses the credentials, and tells a read with none that the tag does not exist
		up := startUpstream(t)
		up.refuseFirst(t, "MANIFEST_UNKNOWN")
		s := newListedSite(t, keyless(up.registry+"/example/", publisher))
		image, _ := up.pushImage(t, "example/app", "1.0.0")

		// When building the bundle
		_, err := s.build(image)

		// Then the image has no signature
		expectError(t, err, "has no signature")
	})

	t.Run("StopsForAnInvalidList", func(t *testing.T) {
		// Given a list with an entry that has no signer
		up := startUpstream(t)
		s := newListedSite(t, "  - prefix: "+up.registry+"/example/\n")
		image, _ := up.pushImage(t, "example/app", "1.0.0")

		// When building the bundle
		_, err := s.build(image)

		// Then the error names the entry
		expectError(t, err, up.registry+"/example/")
	})
}
