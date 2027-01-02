package artifact_test

import (
	"context"
	"encoding/pem"
	"io"
	"log"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer/artifact"
	"github.com/windsorcli/cli/pkg/runtime/config"
)

// =============================================================================
// Test Setup
// =============================================================================

// startTLSRegistry starts a registry with a private CA that holds example/app:1.0.0.
// It returns the reference of the image, its digest, and the PEM certificate of the CA.
func startTLSRegistry(t *testing.T) (ref name.Reference, digest, caPEM string) {
	t.Helper()
	server := httptest.NewUnstartedServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	t.Cleanup(server.Close)
	ref, err := name.ParseReference(server.Listener.Addr().String() + "/example/app:1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	img, err := random.Image(64, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(ref, img, remote.WithTransport(server.Client().Transport)); err != nil {
		t.Fatal(err)
	}
	hash, err := img.Digest()
	if err != nil {
		t.Fatal(err)
	}
	block := &pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}
	return ref, hash.String(), string(pem.EncodeToMemory(block))
}

// newClientWithCAs returns a client whose settings trust cas.
func newClientWithCAs(cas ...string) *artifact.RegistryClient {
	client := artifact.NewRegistryClient(nil)
	client.UseSettings(config.RegistrySettings{TrustedCAs: cas})
	return client
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestRegistryClient_TrustedCAs(t *testing.T) {
	t.Setenv("DOCKER_CONFIG", t.TempDir())

	t.Run("ReadsARegistryWithAPrivateCA", func(t *testing.T) {
		// Given a registry with a private CA, and a client that trusts it
		ref, digest, caPEM := startTLSRegistry(t)
		client := newClientWithCAs(caPEM)

		// When the client reads the image
		desc, err := client.Head(context.Background(), ref)

		// Then it gets the digest
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if desc.Digest.String() != digest {
			t.Errorf("expected %s, got %s", digest, desc.Digest)
		}
	})

	t.Run("UsesTheNewCAsWhenTheSettingsChange", func(t *testing.T) {
		// Given a client that read one registry with a private CA
		first, _, firstCA := startTLSRegistry(t)
		client := newClientWithCAs(firstCA)
		if _, err := client.Get(context.Background(), first); err != nil {
			t.Fatalf("expected no error, got %v", err)
		}

		// When the settings lose the CA
		client.UseSettings(config.RegistrySettings{})
		_, err := client.Get(context.Background(), first)

		// Then the client does not trust the registry
		if err == nil {
			t.Error("expected an error")
		}
	})

	t.Run("SkipsAnExpression", func(t *testing.T) {
		// Given a client whose CAs have an expression before the certificate
		ref, _, caPEM := startTLSRegistry(t)
		client := newClientWithCAs(`${file("ca.pem")}`, caPEM)

		// When the client reads the image
		_, err := client.Get(context.Background(), ref)

		// Then the certificate applies
		if err != nil {
			t.Errorf("expected no error, got %v", err)
		}
	})

	t.Run("ReturnsErrorForAnEntryWithNoCertificate", func(t *testing.T) {
		// Given a client whose second CA is not a certificate
		ref, _, caPEM := startTLSRegistry(t)
		client := newClientWithCAs(caPEM, "not a certificate")

		// When the client reads the image
		_, err := client.Get(context.Background(), ref)

		// Then the error names the entry and gives a hint
		if err == nil || !strings.Contains(err.Error(), "Entry 2 of pki.trusted_cas") {
			t.Fatalf("expected an error that names entry 2, got %v", err)
		}
		if werr := werror.Find(err); werr == nil || werr.Remediation == "" {
			t.Errorf("expected a hint, got %+v", werr)
		}
	})
}

func TestRegistryClient_Settings(t *testing.T) {
	failing := func() (config.RegistrySettings, error) {
		return config.RegistrySettings{}, werror.Errorf("settings failed")
	}
	ref, err := name.ParseReference("registry.example.com/example/app:1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	for title, call := range map[string]func(*artifact.RegistryClient) error{
		"ReadReference": func(c *artifact.RegistryClient) error {
			_, err := c.ReadReference(ref.String())
			return err
		},
		"ListTags": func(c *artifact.RegistryClient) error {
			_, err := c.ListTags("registry.example.com/example/app")
			return err
		},
		"Get": func(c *artifact.RegistryClient) error {
			_, err := c.Get(context.Background(), ref)
			return err
		},
	} {
		t.Run(title+"ReturnsTheSettingsError", func(t *testing.T) {
			// Given a client whose settings fail
			client := artifact.NewRegistryClient(failing)

			// When the client is called
			err := call(client)

			// Then it returns the error
			if err == nil || !strings.Contains(err.Error(), "settings failed") {
				t.Errorf("expected the settings error, got %v", err)
			}
		})
	}
}

func TestRegistryClient_Transport(t *testing.T) {
	t.Run("ReturnsTheDefaultTransportWithNoPrivateCA", func(t *testing.T) {
		// Given a client with no settings
		client := artifact.NewRegistryClient(nil)

		// When the transport is read
		transport, err := client.Transport()

		// Then it is the default one
		if err != nil || transport != remote.DefaultTransport {
			t.Errorf("expected the default transport, got %v and %v", transport, err)
		}
	})

	t.Run("RejectsAnEntryWithNoCertificate", func(t *testing.T) {
		// Given a client whose settings have a trusted CA that is not a certificate
		client := artifact.NewRegistryClient(nil)
		client.UseSettings(config.RegistrySettings{TrustedCAs: []string{"not a certificate"}})

		// When the transport is read
		_, err := client.Transport()

		// Then it returns an error
		if err == nil {
			t.Error("expected an error")
		}
	})
}
