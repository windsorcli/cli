// The registry_test file tests the login, the pull, and the extraction of an artifact.
// It uses the plan command because only a plan pulls an artifact.

package directory_test

import (
	"archive/tar"
	"bytes"
	"encoding/base64"
	"testing"

	outcomev1 "github.com/windsorcli/cli/api/outcome/v1"
	"github.com/windsorcli/cli/integration/fakes"
)

// =============================================================================
// Test Setup
// =============================================================================

// login puts the login Secret of the source core in the cluster.
func (s *setup) login(t *testing.T, content string) {
	t.Helper()
	s.source().SecretName = "login"
	s.cluster.Put(t, "v1", "Secret", fluxNamespace, "login", map[string]any{"data": map[string]any{
		".dockerconfigjson": base64.StdEncoding.EncodeToString([]byte(content)),
	}})
}

// archive returns a tar archive with the given headers and no content.
func archive(t *testing.T, headers ...tar.Header) []byte {
	t.Helper()
	var content bytes.Buffer
	writer := tar.NewWriter(&content)
	for _, header := range headers {
		if err := writer.WriteHeader(&header); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return content.Bytes()
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestPlan_RegistryLogin(t *testing.T) {
	good := `{"username":"windsor","password":"invented-password"}`
	bad := `{"username":"windsor","password":"invented-other"}`
	auth := base64.StdEncoding.EncodeToString([]byte("windsor:invented-password"))
	accepted := map[string]func(host string) string{
		"Host":          func(host string) string { return `{"auths":{"` + host + `":` + good + `}}` },
		"AuthField":     func(host string) string { return `{"auths":{"` + host + `":{"auth":"` + auth + `"}}}` },
		"URLOfTheHost":  func(host string) string { return `{"auths":{"https://` + host + `/v2/":` + good + `}}` },
		"URLOfVersion1": func(host string) string { return `{"auths":{"https://` + host + `/v1/":` + good + `}}` },
		"LongestKey": func(host string) string {
			return `{"auths":{"` + host + `":` + bad + `,"` + host + `/core":` + good + `}}`
		},
		"NoPartOfAName": func(host string) string {
			return `{"auths":{"` + host + `/cor":` + bad + `,"` + host + `":` + good + `}}`
		},
	}
	for name, content := range accepted {
		t.Run("Accepts"+name, func(t *testing.T) {
			// Given a registry with a password and a Secret with the login
			s := newSetup(t)
			s.registry.Protect("invented-password")
			s.login(t, content(s.registry.Host))

			// When a plan runs
			document := s.plan(t)

			// Then the pull succeeds and the plan does not show the password
			if document.Result != outcomev1.ResultSucceeded || s.registry.Pulls() == 0 {
				t.Errorf("expected a pull, got %+v", document)
			}
			expectNoText(t, s, document, nil, "invented-password", "invented-other", auth)
		})
	}

	refused := map[string]struct{ content, text string }{
		"AnotherHost": {`{"auths":{"r.example.test":` + good + `}}`, "The registry refused the pull of the source core"},
		"DockerHub":   {`{"auths":{"https://index.docker.io/v1/":` + good + `}}`, "The registry refused the pull"},
		"NoJSON":      {`invented-password`, "its registry login does not have the format that Docker uses"},
		"NoBase64": {
			`{"auths":{"r.example.test":{"auth":"%%"}}}`,
			"its registry login does not have the format that Docker uses",
		},
		"NoLoginInSecret": {`{}`, "The registry refused the pull of the source core"},
	}
	for name, c := range refused {
		t.Run("Refuses"+name, func(t *testing.T) {
			// Given a registry with a password and a Secret without a login for it
			s := newSetup(t)
			s.registry.Protect("invented-password")
			s.login(t, c.content)

			// When a plan runs
			document, err := s.tryPlan(t)

			// Then the plan fails and does not show the content of the Secret
			expectFailure(t, document, err, outcomev1.ClassRegistryDenied, c.text)
			expectNoText(t, s, document, err, "invented-password")
		})
	}
}

func TestPlan_Artifact(t *testing.T) {
	broken := map[string]struct {
		content []byte
		text    string
	}{
		"NoLayer":   {nil, "it has no layer"},
		"NoArchive": {bytes.Repeat([]byte("this is not a tar archive\n"), 100), "its first layer is not a tar archive"},
		"PathOutside": {
			archive(t, tar.Header{Name: "../outside.yaml", Mode: 0o644, Typeflag: tar.TypeReg}),
			"it has a path that leaves its directory",
		},
		"NoDirectory": {
			archive(t, tar.Header{Name: "kustomize/", Mode: 0o755, Typeflag: tar.TypeDir}),
			"the artifact does not have the directory",
		},
	}
	for name, c := range broken {
		t.Run("ReportsUnknownDeletesFor"+name, func(t *testing.T) {
			// Given an installed blueprint and a new artifact that windsor cannot use
			s := newInstalled(t)
			s.source().Digest = s.registry.PushLayer(t, "core", c.content)

			// When a plan runs
			document := s.plan(t)

			// Then the deletes are unknown and the output gives the cause
			deletes := layerOf(t, document, "apps").Deletes
			if deletes.Status != outcomev1.DeletesUnknown || deletes.Reason != outcomev1.ReasonBuildFailed {
				t.Errorf("expected unknown deletes, got %+v", deletes)
			}
			if !bytes.Contains(s.out.Bytes(), []byte(c.text)) {
				t.Errorf("expected %q in the output, got %s", c.text, s.out.String())
			}
		})
	}

	t.Run("IgnoresALinkInTheArtifact", func(t *testing.T) {
		// Given an artifact with a symbolic link to a file outside it
		s := newInstalled(t)
		s.source().Digest = s.registry.PushLayer(t, "core", archive(t,
			tar.Header{Name: "kustomize/apps/", Mode: 0o755, Typeflag: tar.TypeDir},
			tar.Header{Name: "kustomize/apps/kustomization.yaml", Linkname: "/etc/hosts", Typeflag: tar.TypeSymlink}))

		// When a plan runs
		document := s.plan(t)

		// Then windsor does not read the file, and an empty layer deletes the objects
		expectChanges(t, document,
			"delete flux ConfigMap apps/settings",
			"delete flux Deployment apps/web",
			"change windsor OCIRepository system-gitops/core")
	})

	t.Run("LeavesOutTheFilesThatFluxIgnores", func(t *testing.T) {
		// Given an artifact without a kustomization file whose ignore file names one manifest
		s := newInstalled(t)
		s.pushFiles(t,
			fakes.File{Name: ".sourceignore", Content: "web.yaml\n"},
			fakes.File{Name: "kustomize/apps/settings.yaml", Content: settings},
			fakes.File{Name: "kustomize/apps/web.yaml", Content: web})

		// When a plan runs
		document := s.plan(t)

		// Then the plan lists the delete of the object in the ignored file
		expectChanges(t, document,
			"delete flux Deployment apps/web",
			"change windsor OCIRepository system-gitops/core")
	})
}
