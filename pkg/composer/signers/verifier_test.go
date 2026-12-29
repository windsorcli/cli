package signers_test

import (
	"context"
	"crypto"
	"errors"
	"fmt"
	"iter"
	"strings"
	"testing"

	"github.com/sigstore/sigstore-go/pkg/root"

	"github.com/windsorcli/cli/pkg/composer/signers"
	"github.com/windsorcli/cli/pkg/composer/signers/signertest"
)

// The Verifier test suite covers the check of image signatures.
// It provides checks of each kind of rule against correct, incorrect and changed signatures.
// The signatures come from a signing service in the test process.

// =============================================================================
// Test Setup
// =============================================================================

const (
	identity = "https://example.com/org/app/release.yaml@refs/tags/v1"
	issuer   = "https://issuer.example.com"
)

// imageDigest and otherDigest are the digests of two images.
var (
	imageDigest = "sha256:" + strings.Repeat("a1", 32)
	otherDigest = "sha256:" + strings.Repeat("b2", 32)
)

// ruleOf returns the rule of an entry with the fields.
func ruleOf(t *testing.T, fields string) *signers.Rule {
	t.Helper()
	rule, err := mustRead(t, []string{"{prefix: example.com/a/, " + fields + "}"}).Find("example.com/a/app")
	if err != nil || rule == nil {
		t.Fatalf("Expected a rule, got %v", err)
	}
	return rule
}

// identityRule returns the rule that expects identity.
func identityRule(t *testing.T) *signers.Rule {
	return ruleOf(t, "identity: '"+identity+"', issuer: '"+issuer+"'")
}

// quoted returns a public key as one YAML string.
func quoted(key string) string {
	return `"` + strings.ReplaceAll(key, "\n", `\n`) + `"`
}

// all returns the candidates one after the other.
func all(candidates ...signers.Candidate) iter.Seq2[signers.Candidate, error] {
	return func(yield func(signers.Candidate, error) bool) {
		for _, candidate := range candidates {
			if !yield(candidate, nil) {
				return
			}
		}
	}
}

// expectRefusal fails the test when err is a Refusal and want is false, or the reverse.
func expectRefusal(t *testing.T, err error, want bool) {
	t.Helper()
	var refused *signers.Refusal
	if got := errors.As(err, &refused); got != want {
		t.Errorf("Expected a refusal to be %t, got %T: %v", want, err, err)
	}
}

// noRoot fails the test when a check reads the trusted root.
func noRoot(t *testing.T) signers.TrustedRoot {
	return func(context.Context) (root.TrustedMaterial, error) {
		t.Error("Expected no read of the trusted root")
		return nil, errors.New("no trusted root")
	}
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestVerifier_Verify_Keyless(t *testing.T) {
	sigstore := signertest.New(t)
	verifier := signers.NewVerifier(sigstore.TrustedRoot)
	layer := func(identity, issuer, digest string) signers.Candidate {
		return sigstore.Layer(t, identity, issuer, digest)
	}
	bundle := func(identity, issuer, digest string) signers.Candidate {
		return sigstore.Bundle(t, identity, issuer, digest, signertest.SignPredicate)
	}

	for format, signature := range map[string]func(identity, issuer, digest string) signers.Candidate{
		"Layer": layer, "Bundle": bundle,
	} {
		t.Run(format+"AcceptsTheSigner", func(t *testing.T) {
			// Given a signature of the expected signer after one of another signer
			candidates := all(signature("ci@example.com", issuer, imageDigest), signature(identity, issuer, imageDigest))

			// When windsor verifies it with the identity and with a pattern
			for _, rule := range []*signers.Rule{
				identityRule(t), ruleOf(t, `identityRegexp: 'https://example\.com/org/.+', issuer: '`+issuer+`'`),
			} {
				signer, err := verifier.Verify(context.Background(), rule, imageDigest, candidates)

				// Then the result names the signer
				if err != nil {
					t.Fatalf("Expected no error, got %v", err)
				}
				if signer.Identity != identity || signer.Issuer != issuer || signer.Key != "" {
					t.Errorf("Expected %s from %s, got %v", identity, issuer, signer)
				}
			}
		})

		t.Run(format+"RejectsAnotherSigner", func(t *testing.T) {
			// Given a valid signature by an identity or an issuer that the rule does not expect
			for _, candidate := range []signers.Candidate{
				signature("ci@example.com", issuer, imageDigest),
				signature(identity, "https://example.org", imageDigest),
				signature(identity+"-rc1", issuer, imageDigest),
			} {
				for _, rule := range []*signers.Rule{
					identityRule(t), ruleOf(t, `identityRegexp: 'https://.+@refs/tags/v1', issuer: '`+issuer+`'`),
				} {
					// When windsor verifies it
					_, err := verifier.Verify(context.Background(), rule, imageDigest, all(candidate))

					// Then the message says that the signer is different
					expectError(t, err, "the image has a different signer")
				}
			}
		})

		t.Run(format+"RejectsAChangedDigest", func(t *testing.T) {
			// Given a signature of another image by the expected signer
			_, err := verifier.Verify(context.Background(), identityRule(t), imageDigest,
				all(signature(identity, issuer, otherDigest)))

			// Then windsor does not accept it
			expectError(t, err, "no signature of the image is valid")
		})

		t.Run(format+"RejectsAnUnknownAuthority", func(t *testing.T) {
			// Given a signature with the expected names from another signing service
			_, err := signers.NewVerifier(signertest.New(t).TrustedRoot).Verify(
				context.Background(), identityRule(t), imageDigest, all(signature(identity, issuer, imageDigest)))

			// Then windsor does not accept it
			expectError(t, err, "no signature of the image is valid")
		})
	}

	t.Run("RejectsALayerWithChangedContent", func(t *testing.T) {
		// Given a layer whose content names the image, with the signature of another layer
		candidate := layer(identity, issuer, otherDigest)
		candidate.Payload = layer(identity, issuer, imageDigest).Payload

		// When windsor verifies it, then the signature does not match
		_, err := verifier.Verify(context.Background(), identityRule(t), imageDigest, all(candidate))
		expectError(t, err, "the signature is not valid")
	})

	t.Run("RejectsALayerWithNoCertificateOrLogEntry", func(t *testing.T) {
		// Given a layer that lacks an annotation, or has one that windsor cannot read
		for annotation, text := range map[string]string{
			"dev.sigstore.cosign/certificate": "no certificate",
			"dev.sigstore.cosign/bundle":      "no transparency log entry",
		} {
			candidate := layer(identity, issuer, imageDigest)
			delete(candidate.Annotations, annotation)

			// When windsor verifies it, then the message says what is missing
			_, err := verifier.Verify(context.Background(), identityRule(t), imageDigest, all(candidate))
			expectError(t, err, text)
		}
		candidate := layer(identity, issuer, imageDigest)
		candidate.Annotations["dev.sigstore.cosign/bundle"] = "{"
		_, err := verifier.Verify(context.Background(), identityRule(t), imageDigest, all(candidate))
		expectError(t, err, "failed to read the transparency log entry")
	})

	t.Run("IgnoresAnAttestation", func(t *testing.T) {
		// Given a statement of the expected signer that is not an image signature
		_, err := verifier.Verify(context.Background(), identityRule(t), imageDigest,
			all(sigstore.Bundle(t, identity, issuer, imageDigest, "https://slsa.dev/provenance/v1")))

		// Then windsor reports no signature
		expectError(t, err, "the image has no signature")
		expectRefusal(t, err, true)
	})

	t.Run("RejectsABundleThatIsNotJSON", func(t *testing.T) {
		// Given a bundle that windsor cannot parse, when windsor verifies it, then the check fails
		_, err := verifier.Verify(context.Background(), identityRule(t), imageDigest,
			all(signers.Candidate{Bundle: []byte("{")}))
		expectError(t, err, "failed to read a Sigstore bundle")
	})
}

func TestVerifier_Verify_Key(t *testing.T) {
	key, other := signertest.NewKey(t), signertest.NewKey(t)
	field := "key: " + quoted(signertest.PublicKey(t, key))

	t.Run("AcceptsTheKey", func(t *testing.T) {
		// Given a signature with the key in each format
		for _, c := range []struct {
			fields    string
			candidate signers.Candidate
		}{
			{field, signertest.KeyLayer(t, key, crypto.SHA256, imageDigest)},
			{field + ", digestAlgorithm: sha512", signertest.KeyLayer(t, key, crypto.SHA512, imageDigest)},
			{field, signertest.KeyBundle(t, key, imageDigest)},
		} {
			// When windsor verifies it
			signer, err := signers.NewVerifier(noRoot(t)).Verify(
				context.Background(), ruleOf(t, c.fields), imageDigest, all(c.candidate))

			// Then the result has the fingerprint of the key, and windsor reads no trusted root
			if err != nil {
				t.Fatalf("Expected no error, got %v", err)
			}
			if signer.Key != signers.Fingerprint(key.Public()) || signer.Identity != "" {
				t.Errorf("Expected the key %s, got %v", signers.Fingerprint(key.Public()), signer)
			}
		}
	})

	t.Run("RejectsAnotherKeyDigestOrAlgorithm", func(t *testing.T) {
		// Given a signature with another key, for another image, or with another digest algorithm
		for _, candidate := range []signers.Candidate{
			signertest.KeyLayer(t, other, crypto.SHA256, imageDigest),
			signertest.KeyBundle(t, other, imageDigest),
			signertest.KeyLayer(t, key, crypto.SHA256, otherDigest),
			signertest.KeyBundle(t, key, otherDigest),
			signertest.KeyLayer(t, key, crypto.SHA512, imageDigest),
		} {
			// When windsor verifies it
			_, err := signers.NewVerifier(noRoot(t)).Verify(
				context.Background(), ruleOf(t, field), imageDigest, all(candidate))

			// Then the check fails
			expectError(t, err, "no signature of the image is valid")
		}
	})
}

func TestVerifier_Verify(t *testing.T) {
	t.Run("RejectsAMissingSignature", func(t *testing.T) {
		// Given an image with no signature, when windsor verifies it, then the check fails
		_, err := signers.NewVerifier(signertest.New(t).TrustedRoot).Verify(
			context.Background(), identityRule(t), imageDigest, all())
		expectError(t, err, "the image has no signature")
		expectRefusal(t, err, true)
	})

	t.Run("StopsWhenItCannotReadTheSignatures", func(t *testing.T) {
		// Given a registry that fails
		failure := errors.New("registry failure")
		candidates := func(yield func(signers.Candidate, error) bool) { yield(signers.Candidate{}, failure) }

		// When windsor verifies the image
		_, err := signers.NewVerifier(signertest.New(t).TrustedRoot).Verify(
			context.Background(), identityRule(t), imageDigest, candidates)

		// Then the error is the one of the registry
		if !errors.Is(err, failure) {
			t.Errorf("Expected the registry failure, got %v", err)
		}
		expectRefusal(t, err, false)
	})

	t.Run("GivesNoRefusalWhenItReadOnlySomeSignatures", func(t *testing.T) {
		// Given a signature of another signer, and then a registry that fails
		sigstore, failure := signertest.New(t), errors.New("registry failure")
		candidates := func(yield func(signers.Candidate, error) bool) {
			if yield(sigstore.Layer(t, "https://example.com/other", issuer, imageDigest), nil) {
				yield(signers.Candidate{}, failure)
			}
		}

		// When windsor verifies the image
		_, err := signers.NewVerifier(sigstore.TrustedRoot).Verify(
			context.Background(), identityRule(t), imageDigest, candidates)

		// Then the error is not a refusal, because the expected signature can be one that windsor did not read
		expectError(t, err, "different signer", "registry failure")
		expectRefusal(t, err, false)
	})

	t.Run("GivesNoRefusalWhenTheUserCancels", func(t *testing.T) {
		// Given a user who cancels while windsor reads the signatures
		sigstore := signertest.New(t)
		ctx, cancel := context.WithCancel(context.Background())
		candidates := func(yield func(signers.Candidate, error) bool) {
			cancel()
			yield(sigstore.Layer(t, "https://example.com/other", issuer, imageDigest), nil)
		}

		// When windsor verifies the image
		_, err := signers.NewVerifier(sigstore.TrustedRoot).Verify(ctx, identityRule(t), imageDigest, candidates)

		// Then the error is the cancellation
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Expected a canceled check, got %v", err)
		}
		expectRefusal(t, err, false)
	})

	t.Run("LimitsTheFaultsInTheError", func(t *testing.T) {
		// Given many signatures by other signers, and many that are not valid
		sigstore := signertest.New(t)
		verifier := signers.NewVerifier(sigstore.TrustedRoot)
		var candidates []signers.Candidate
		for i := range 10 {
			other := fmt.Sprintf("https://example.com/%d", i)
			candidates = append(candidates, sigstore.Layer(t, other, issuer, imageDigest),
				sigstore.Layer(t, identity, issuer, strings.Repeat("x", 1000)+other))
		}

		// When windsor verifies the image
		_, err := verifier.Verify(context.Background(), identityRule(t), imageDigest, all(candidates...))

		// Then the error has both kinds of fault, and only the first ones
		expectError(t, err, "different signer", "https://example.com/0", "another signature is not valid")
		expectRefusal(t, err, true)
		if strings.Contains(err.Error(), "https://example.com/9") || len(err.Error()) > 5000 {
			t.Errorf("Expected a short error, got %d characters", len(err.Error()))
		}
	})

	t.Run("StopsAWaitingCheckWhenTheUserCancels", func(t *testing.T) {
		// Given a trusted root that does not arrive, and two checks that need it
		ctx, cancel := context.WithCancel(context.Background())
		started, results := make(chan struct{}, 2), make(chan error, 2)
		verifier := signers.NewVerifier(func(ctx context.Context) (root.TrustedMaterial, error) {
			started <- struct{}{}
			<-ctx.Done()
			return nil, ctx.Err()
		})
		for range 2 {
			go func() {
				_, err := verifier.Verify(ctx, identityRule(t), imageDigest, all())
				results <- err
			}()
		}
		<-started

		// When the user cancels
		cancel()

		// Then both checks stop, and only one read the root
		for range 2 {
			if err := <-results; !errors.Is(err, context.Canceled) {
				t.Errorf("Expected a canceled check, got %v", err)
			}
		}
		if len(started) != 0 {
			t.Error("Expected no second read of the trusted root")
		}
	})

	t.Run("ReadsTheTrustedRootOnce", func(t *testing.T) {
		// Given a trusted root that fails on the first read
		sigstore := signertest.New(t)
		reads := 0
		verifier := signers.NewVerifier(func(ctx context.Context) (root.TrustedMaterial, error) {
			reads++
			if reads == 1 {
				return nil, errors.New("no network")
			}
			return sigstore.TrustedRoot(ctx)
		})
		candidate := sigstore.Layer(t, identity, issuer, imageDigest)

		// When windsor verifies three images
		_, first := verifier.Verify(context.Background(), identityRule(t), imageDigest, all(candidate))
		_, second := verifier.Verify(context.Background(), identityRule(t), imageDigest, all(candidate))
		_, third := verifier.Verify(context.Background(), identityRule(t), imageDigest, all(candidate))

		// Then the first check fails, and the other two share one read
		expectError(t, first, "trusted root")
		if second != nil || third != nil || reads != 2 {
			t.Errorf("Expected two passed checks and 2 reads, got %v, %v and %d", second, third, reads)
		}
	})
}

// =============================================================================
// Test Helpers
// =============================================================================

func TestPublicRoot(t *testing.T) {
	t.Run("StopsForACanceledContext", func(t *testing.T) {
		// Given a canceled context
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		// When windsor reads the trusted root
		_, err := signers.PublicRoot(ctx)

		// Then it does not use the network
		if err == nil || !strings.Contains(err.Error(), context.Canceled.Error()) {
			t.Errorf("Expected a canceled read, got %v", err)
		}
	})
}

func TestIsSignature(t *testing.T) {
	t.Run("RejectsOnlyAnotherPredicate", func(t *testing.T) {
		// Given the annotations of a manifest, when windsor reads them, then only another predicate is excluded
		for predicate, want := range map[string]bool{
			"": true, signertest.SignPredicate: true, "https://slsa.dev/provenance/v1": false,
		} {
			annotations := map[string]string{}
			if predicate != "" {
				annotations["dev.sigstore.bundle.predicateType"] = predicate
			}
			if got := signers.IsSignature(annotations); got != want {
				t.Errorf("%q: expected %v, got %v", predicate, want, got)
			}
		}
	})
}
