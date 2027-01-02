package inventory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"
)

// =============================================================================
// Public Methods
// =============================================================================

// ChartArchive returns the archive of the HTTP chart e from the index of its repository.
// It fails when the archive does not have the digest that the index gives, and for a URL that is not HTTP.
func (d *RegistryDigests) ChartArchive(ctx context.Context, e Entry) ([]byte, error) {
	index := d.index(ctx, e.Reference)
	if index.err != nil {
		d.forget(e.Reference, index)
		return nil, index.err
	}
	for _, v := range index.entries[e.Name] {
		if strings.TrimPrefix(v.Version, "v") != strings.TrimPrefix(e.Version, "v") {
			continue
		}
		if len(v.URLs) == 0 {
			return nil, permanent("chart %s %s in %s has no URL", e.Name, e.Version, e.Reference)
		}
		base, err := url.Parse(e.Reference + "/")
		if err != nil {
			return nil, permanent("invalid chart repository %s: %w", e.Reference, err)
		}
		ref, err := url.Parse(v.URLs[0])
		if err != nil {
			return nil, permanent("invalid chart URL %s: %w", v.URLs[0], err)
		}
		target := base.ResolveReference(ref)
		if target.Scheme != "http" && target.Scheme != "https" {
			return nil, permanent("chart %s %s has the URL %s, which is not HTTP", e.Name, e.Version, target)
		}
		data, err := d.download(ctx, target.String())
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		got := hex.EncodeToString(sum[:])
		if want := strings.TrimPrefix(v.Digest, "sha256:"); want != "" && want != got {
			return nil, permanent("chart %s %s has the digest %s, and the index says %s", e.Name, e.Version, got, want)
		}
		return data, nil
	}
	return nil, permanent("chart %s %s is not in the index of %s", e.Name, e.Version, e.Reference)
}

// =============================================================================
// Private Methods
// =============================================================================

// forget removes a failed index of repo from the cache, so that the next call downloads it again.
func (d *RegistryDigests) forget(repo string, index *chartIndex) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.indexes[repo] == index {
		delete(d.indexes, repo)
	}
}

// =============================================================================
// Helpers
// =============================================================================

// permanent returns a PermanentError with the formatted message.
func permanent(format string, args ...any) error {
	return &PermanentError{fmt.Errorf(format, args...)}
}
