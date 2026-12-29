package airgap

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"

	"github.com/windsorcli/cli/internal/werror"
)

// The store writes the files of a bundle and records the size and the SHA-256 digest of each one.
// It provides atomic writes with a digest check and it keeps a file that is already correct,
// so that a second build of the same bundle downloads nothing twice.

// =============================================================================
// Constants
// =============================================================================

// maxFileSize is the largest file that a FAT32 volume can hold.
const maxFileSize = 1<<32 - 1

// maxAttempts is the number of times that the store reads a source before it fails.
const maxAttempts = 3

// partialSuffix marks a file that the store has not verified.
const partialSuffix = ".partial"

// replacedSuffix marks the older content of a file that the build replaced.
const replacedSuffix = ".old"

// =============================================================================
// Types
// =============================================================================

// source describes one file to add. An empty digest means that the caller does not know it.
type source struct {
	path   string
	digest string
	mode   os.FileMode
	open   func(ctx context.Context) (io.ReadCloser, error)
}

// store holds the files that one build added, by slash-separated path under root.
// The created list has the full name of each file that was not there before. The replaced list has the full name of
// each file whose older content the store keeps until the build ends.
type store struct {
	root     string
	mu       sync.Mutex
	files    map[string]*storedFile
	created  []string
	replaced []string
}

// storedFile is the result of one add. The once field makes concurrent adds of one path share the work.
type storedFile struct {
	once sync.Once
	file File
	err  error
}

// =============================================================================
// Constructor
// =============================================================================

// newStore returns a store that writes under root.
func newStore(root string) *store {
	return &store{root: root, files: make(map[string]*storedFile)}
}

// =============================================================================
// Private Methods
// =============================================================================

// add writes the file that src describes and returns its record. It keeps a file that already has the digest.
// A second add of the same path returns the first record, and it fails when the digests differ.
func (s *store) add(ctx context.Context, src source) (File, error) {
	s.mu.Lock()
	entry, ok := s.files[src.path]
	if !ok {
		entry = &storedFile{}
		s.files[src.path] = entry
	}
	s.mu.Unlock()
	entry.once.Do(func() { entry.file, entry.err = s.write(ctx, src) })
	if entry.err != nil {
		return File{}, entry.err
	}
	if src.digest != "" && entry.file.Digest != src.digest {
		return File{}, werror.Errorf("%s has two different contents: %s and %s", src.path, entry.file.Digest, src.digest)
	}
	return entry.file, nil
}

// addBytes writes data to path and returns its record.
func (s *store) addBytes(ctx context.Context, path string, data []byte, mode os.FileMode) (File, error) {
	return s.add(ctx, source{path: path, digest: digestOf(data), mode: mode, open: openBytes(data)})
}

// addLocal copies the file at name to path and returns its record.
func (s *store) addLocal(ctx context.Context, path, name string, mode os.FileMode) (File, error) {
	_, digest, err := hashFile(name)
	if err != nil {
		return File{}, err
	}
	return s.add(ctx, source{path: path, digest: digest, mode: mode, open: func(context.Context) (io.ReadCloser, error) {
		return os.Open(name) // #nosec G304 -- the caller names a file of the project or of --bin
	}})
}

// list returns the records of all files, sorted by path.
func (s *store) list() []File {
	s.mu.Lock()
	defer s.mu.Unlock()
	files := make([]File, 0, len(s.files))
	for _, entry := range s.files {
		if entry.err == nil {
			files = append(files, entry.file)
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files
}

// removeCreated deletes each file that the store created, and keeps each file that was there before.
func (s *store) removeCreated() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, name := range s.created {
		_ = os.Remove(name)
	}
	s.created = nil
}

// retire takes the file at path out of the bundle, and keeps its content until the build ends.
// Content that a stopped build left is older than the file, so retire keeps that and deletes the file.
func (s *store) retire(path string) error {
	target := filepath.Join(s.root, filepath.FromSlash(path))
	s.adoptReplaced(target)
	s.mu.Lock()
	defer s.mu.Unlock()
	var err error
	if slices.Contains(s.replaced, target) {
		err = os.Remove(target)
	} else if err = os.Rename(target, target+replacedSuffix); err == nil {
		s.replaced = append(s.replaced, target)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return werror.Wrap(err, "failed to replace %s", path)
	}
	return nil
}

// dropCreated deletes the file at each path that the store created.
func (s *store) dropCreated(paths ...string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var failed error
	for _, path := range paths {
		target := filepath.Join(s.root, filepath.FromSlash(path))
		if !slices.Contains(s.created, target) {
			continue
		}
		if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
			failed = errors.Join(failed, werror.Wrap(err, "failed to delete %s", path))
		}
	}
	return failed
}

// restoreReplaced gives each replaced file its older content again. It starts with the last file, so that
// an older manifest is back before its signature.
func (s *store) restoreReplaced() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var failed error
	for _, name := range slices.Backward(s.replaced) {
		if err := os.Rename(name+replacedSuffix, name); err != nil {
			failed = errors.Join(failed, werror.Wrap(err, "failed to restore %s", name))
		}
	}
	s.replaced = nil
	return failed
}

// discardReplaced deletes the older content of each replaced file.
func (s *store) discardReplaced() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var failed error
	for _, name := range s.replaced {
		if err := os.Remove(name + replacedSuffix); err != nil {
			failed = errors.Join(failed, werror.Wrap(err, "failed to delete the older content of %s", name))
		}
	}
	s.replaced = nil
	return failed
}

// publish renames the verified file at partial to target, and keeps the older content of target. Content that a
// stopped build left is older than the content of target, so publish keeps that.
func (s *store) publish(partial, target string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if slices.Contains(s.replaced, target) {
		return os.Rename(partial, target)
	}
	err := os.Rename(target, target+replacedSuffix)
	switch {
	case err == nil:
		s.replaced = append(s.replaced, target)
	case errors.Is(err, os.ErrNotExist):
		s.created = append(s.created, target)
	default:
		return err
	}
	return os.Rename(partial, target)
}

// adoptReplaced records the older content of target that a stopped build left.
func (s *store) adoptReplaced(target string) {
	if _, err := os.Lstat(target + replacedSuffix); err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.Contains(s.replaced, target) {
		s.replaced = append(s.replaced, target)
	}
}

// write returns the record of the existing file when its digest is correct. Otherwise it downloads the file,
// and it tries again when a read fails or a digest is wrong.
func (s *store) write(ctx context.Context, src source) (File, error) {
	target := filepath.Join(s.root, filepath.FromSlash(src.path))
	s.adoptReplaced(target)
	if src.digest != "" {
		size, digest, err := hashFile(target)
		if err == nil && digest == src.digest {
			return newFile(src.path, size, digest), os.Chmod(target, src.mode)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return File{}, err
		}
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil { // #nosec G301 -- a bundle has no secret
		return File{}, werror.Wrap(err, "failed to create the directory of %s", src.path)
	}
	var err error
	for range maxAttempts {
		var file File
		if file, err = s.download(ctx, src, target); err == nil {
			return file, nil
		}
		if ctx.Err() != nil || errors.Is(err, errPermanent) {
			break
		}
	}
	return File{}, err
}

// download copies the content of src to a partial file, checks its digest and size, and publishes it as target.
func (s *store) download(ctx context.Context, src source, target string) (File, error) {
	reader, err := src.open(ctx)
	if err != nil {
		return File{}, err
	}
	defer reader.Close()
	partial := target + partialSuffix
	size, digest, err := copyToFile(partial, reader, src.mode)
	if err == nil && src.digest != "" && digest != src.digest {
		err = werror.Errorf("%s has the digest %s instead of %s", src.path, digest, src.digest)
	}
	if err == nil && size > maxFileSize {
		err = errors.Join(errPermanent, werror.Errorf("%s is larger than 4 GB, which a FAT32 volume cannot hold", src.path))
	}
	if err != nil {
		_ = os.Remove(partial)
		return File{}, err
	}
	if err := s.publish(partial, target); err != nil {
		return File{}, werror.Wrap(err, "failed to write %s", src.path)
	}
	return newFile(src.path, size, digest), nil
}

// =============================================================================
// Helpers
// =============================================================================

// errPermanent marks an error that a second attempt cannot repair.
var errPermanent = errors.New("the bundle cannot hold this file")

// newFile returns the record of a file.
func newFile(path string, size int64, digest string) File {
	return File{Path: path, Size: size, Digest: digest}
}

// copyToFile writes reader to a new file at name with mode, and returns the size and the digest of the content.
// It stops one byte after maxFileSize, so that an endless source cannot fill the disk.
func copyToFile(name string, reader io.Reader, mode os.FileMode) (int64, string, error) {
	out, err := os.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode) // #nosec G304 -- a path in the bundle
	if err != nil {
		return 0, "", werror.Wrap(err, "failed to create %s", name)
	}
	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(out, hash), io.LimitReader(reader, maxFileSize+1))
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return 0, "", werror.Wrap(err, "failed to write %s", name)
	}
	return size, "sha256:" + hex.EncodeToString(hash.Sum(nil)), nil
}

// hashFile returns the size and the digest of the file at name.
func hashFile(name string) (int64, string, error) {
	in, err := os.Open(name) // #nosec G304 -- a path in the bundle, in the project, or in --bin
	if err != nil {
		return 0, "", werror.Wrap(err, "failed to open %s", name)
	}
	defer in.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, in)
	if err != nil {
		return 0, "", werror.Wrap(err, "failed to read %s", name)
	}
	return size, "sha256:" + hex.EncodeToString(hash.Sum(nil)), nil
}

// digestOf returns the sha256 digest of data.
func digestOf(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}
