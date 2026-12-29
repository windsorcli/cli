package airgap

import (
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"io"
	"os"
	"sync/atomic"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/windsorcli/cli/internal/werror"
)

// The blobFile and the rawManifest give the content of a bundle to a registry client.
// They provide the bytes as the bundle has them, so that the digest in the registry is the digest in bundle.json.

// =============================================================================
// Types
// =============================================================================

// blobFile is a blob of the bundle as a layer. It records whether the client read it.
type blobFile struct {
	path       string
	descriptor v1.Descriptor
	opened     atomic.Bool
}

// rawManifest is a manifest of the bundle.
type rawManifest struct {
	data      []byte
	mediaType types.MediaType
}

// checkedReader fails when the content does not have the digest. It holds back the last bytes of such content.
type checkedReader struct {
	file   *os.File
	path   string
	digest string
	hash   hash.Hash
	left   int64
}

// =============================================================================
// Public Methods
// =============================================================================

// Digest returns the digest of the blob.
func (b *blobFile) Digest() (v1.Hash, error) { return b.descriptor.Digest, nil }

// DiffID fails, because a bundle does not have the digest of the uncompressed content.
func (b *blobFile) DiffID() (v1.Hash, error) {
	return v1.Hash{}, werror.Errorf("%s has no diff ID", b.path)
}

// Compressed opens the blob. It refuses a file whose size is not the size in the manifest, because the client
// sends only that many bytes and can finish before it reads the rest of a longer file.
func (b *blobFile) Compressed() (io.ReadCloser, error) {
	b.opened.Store(true)
	file, err := os.Open(b.path)
	if err != nil {
		return nil, damagedError(blobPath(b.descriptor.Digest.String()), err)
	}
	info, err := file.Stat()
	if err != nil || info.Size() != b.descriptor.Size {
		_ = file.Close()
		return nil, damagedError(blobPath(b.descriptor.Digest.String()), err)
	}
	return &checkedReader{file: file, path: blobPath(b.descriptor.Digest.String()),
		digest: b.descriptor.Digest.Hex, hash: sha256.New(), left: b.descriptor.Size}, nil
}

// Uncompressed opens the blob as the bundle has it.
func (b *blobFile) Uncompressed() (io.ReadCloser, error) { return b.Compressed() }

// Size returns the size in the manifest.
func (b *blobFile) Size() (int64, error) { return b.descriptor.Size, nil }

// MediaType returns the media type in the manifest.
func (b *blobFile) MediaType() (types.MediaType, error) { return b.descriptor.MediaType, nil }

// RawManifest returns the content of the manifest.
func (m *rawManifest) RawManifest() ([]byte, error) { return m.data, nil }

// MediaType returns the media type of the manifest.
func (m *rawManifest) MediaType() (types.MediaType, error) { return m.mediaType, nil }

// Read reads the file and checks the digest as soon as it has all the bytes. The client does not read past
// the size in the manifest, so Read returns no last bytes with a wrong digest and the upload cannot finish.
func (r *checkedReader) Read(p []byte) (int, error) {
	n, err := r.file.Read(p)
	r.hash.Write(p[:n])
	r.left -= int64(n)
	if (r.left <= 0 || err == io.EOF) && hex.EncodeToString(r.hash.Sum(nil)) != r.digest {
		return 0, damagedError(r.path, nil)
	}
	return n, err
}

// Close closes the file.
func (r *checkedReader) Close() error { return r.file.Close() }
