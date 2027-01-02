package inventory

import (
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestRegistryDigests_ChartArchive(t *testing.T) {
	// serve returns the URL of a repository with the index and one archive file.
	serve := func(t *testing.T, index string) string {
		t.Helper()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/index.yaml" {
				_, _ = w.Write([]byte(index))
				return
			}
			_, _ = w.Write([]byte("archive"))
		}))
		t.Cleanup(server.Close)
		return server.URL
	}
	t.Run("DownloadsTheIndexAgainAfterAFailure", func(t *testing.T) {
		// Given a repository whose first request fails
		var requests atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if requests.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if r.URL.Path == "/index.yaml" {
				_, _ = w.Write([]byte("entries:\n  app:\n    - version: 1.0.0\n      urls: [app.tgz]\n"))
				return
			}
			_, _ = w.Write([]byte("archive"))
		}))
		t.Cleanup(server.Close)
		digests := NewRegistryDigests(nil)
		entry := Entry{Reference: server.URL, Name: "app", Version: "1.0.0"}
		if _, err := digests.ChartArchive(context.Background(), entry); err == nil {
			t.Fatal("expected the first call to fail")
		}

		// When the archive is read again
		data, err := digests.ChartArchive(context.Background(), entry)

		// Then the call passes
		if err != nil || string(data) != "archive" {
			t.Errorf("expected the archive, got %q and %v", data, err)
		}
	})

	t.Run("KeepsTheArchiveThatAServerMarksAsGzip", func(t *testing.T) {
		// Given a server that sends Content-Encoding: gzip with the archive file
		var compressed bytes.Buffer
		writer := gzip.NewWriter(&compressed)
		_, _ = writer.Write([]byte("tar"))
		_ = writer.Close()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/index.yaml" {
				_, _ = w.Write([]byte("entries:\n  app:\n    - version: 1.0.0\n      urls: [app.tgz]\n"))
				return
			}
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = w.Write(compressed.Bytes())
		}))
		t.Cleanup(server.Close)

		// When the archive is read
		data, err := NewRegistryDigests(nil).ChartArchive(context.Background(),
			Entry{Reference: server.URL, Name: "app", Version: "1.0.0"})

		// Then it has the bytes of the file
		if err != nil || !bytes.Equal(data, compressed.Bytes()) {
			t.Errorf("expected the compressed bytes, got %q and %v", data, err)
		}
	})

	const entries = "entries:\n  app:\n    - version: 1.0.0\n"
	cases := []struct {
		name  string
		index string
		want  string
	}{
		{"FailsWhenTheArchiveHasAnotherDigest", entries + "      digest: abc\n      urls: [app.tgz]\n", "the index says abc"},
		{"FailsWhenTheVersionHasNoURL", entries, "has no URL"},
		{"FailsWhenTheURLIsNotHTTP", entries + "      urls: [\"oci://example.com/app\"]\n", "not HTTP"},
		{"FailsWhenTheChartIsNotInTheIndex", "entries: {}\n", "is not in the index"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// Given a repository with this index
			entry := Entry{Reference: serve(t, c.index), Name: "app", Version: "v1.0.0"}

			// When the archive is read
			_, err := NewRegistryDigests(nil).ChartArchive(context.Background(), entry)

			// Then the error says why
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("expected an error with %q, got %v", c.want, err)
			}
		})
	}
}
