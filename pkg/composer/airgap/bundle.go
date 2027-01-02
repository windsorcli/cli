// The bundle is a directory with what an install needs on a site with no internet.
// It provides the writer of that directory, which saves the artifacts of a context and lists each file in
// bundle.cdx.json. That file is the last one that the writer writes, so a directory with it is complete.

package airgap

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer/inventory"
	"golang.org/x/sync/errgroup"
)

// =============================================================================
// Constants
// =============================================================================

// contentsFile is the name of the file that lists the contents of a bundle.
const contentsFile = "bundle.cdx.json"

// temporaryContentsFile is the name of that file until it is complete.
const temporaryContentsFile = contentsFile + ".tmp"

// layoutDirectory is the directory of the OCI image layout in a bundle.
const layoutDirectory = "oci"

// blobDirectory is the path of the blobs in a bundle. The name of each blob is its checksum.
const blobDirectory = layoutDirectory + "/blobs/sha256/"

// =============================================================================
// Types
// =============================================================================

// BundleRequest describes the bundle to write. Inventory is what the context needs.
type BundleRequest struct {
	Inventory  *inventory.Result
	Directory  string
	Choice     Choice
	Platform   string
	CLIVersion string
	Built      time.Time
}

// Bundle is a bundle that is complete on the disk. Missing has each artifact of the context that
// the bundle does not have, and Size is the size of all files in bytes.
type Bundle struct {
	Artifacts []Artifact
	Missing   []inventory.Entry
	Size      int64
}

// SaveLayout saves the artifacts of a context in an OCI image layout in directory, and returns each one.
// It must remove the directory when it fails.
type SaveLayout func(ctx context.Context, directory string) ([]Artifact, error)

// =============================================================================
// Public Methods
// =============================================================================

// CheckBundleDirectory returns an error when directory already holds a bundle or another file.
// Call it before a download, because WriteBundle downloads for minutes.
func CheckBundleDirectory(directory string) error {
	if _, err := os.Lstat(filepath.Join(directory, contentsFile)); err == nil {
		return werror.New("The directory "+directory+" already holds a bundle.", "Set -o to a new directory.", nil)
	}
	return checkEmpty(directory)
}

// WriteBundle writes a bundle with the artifacts that save saves. After an error, it removes what it wrote.
// It refuses an inventory with notes, because each note tells about an artifact that the inventory can lack.
func WriteBundle(ctx context.Context, request BundleRequest, save SaveLayout) (*Bundle, error) {
	if notes := request.Inventory.Notes; len(notes) > 0 {
		return nil, werror.New(
			"The bundle would not be complete:\n  "+strings.Join(notes, "\n  "),
			"Correct each line above, and run the command again.",
			nil,
		)
	}
	if err := CheckBundleDirectory(request.Directory); err != nil {
		return nil, err
	}
	_, statErr := os.Stat(request.Directory)
	bundle, err := writeBundle(ctx, request, save)
	if err == nil {
		return bundle, nil
	}
	cleanup := errors.Join(
		os.RemoveAll(filepath.Join(request.Directory, layoutDirectory)),
		os.RemoveAll(filepath.Join(request.Directory, temporaryContentsFile)),
	)
	if errors.Is(statErr, fs.ErrNotExist) {
		cleanup = errors.Join(cleanup, os.RemoveAll(request.Directory))
	}
	if cleanup != nil {
		return nil, errors.Join(err, werror.Wrap(cleanup, "failed to remove the incomplete bundle"))
	}
	return nil, err
}

// =============================================================================
// Helpers
// =============================================================================

// writeBundle saves the artifacts, and then lists them and each file in the contents file.
// It leaves its files after an error.
func writeBundle(ctx context.Context, request BundleRequest, save SaveLayout) (*Bundle, error) {
	artifacts, err := save(ctx, filepath.Join(request.Directory, layoutDirectory))
	if err != nil {
		return nil, err
	}
	files, size, err := listFiles(ctx, request.Directory)
	if err != nil {
		return nil, err
	}
	contents := inventory.Contents{
		Context:       request.Inventory.Inventory.Context,
		Platform:      request.Platform,
		Architectures: request.Choice.Architectures(),
		CLIVersion:    request.CLIVersion,
		Built:         request.Built,
		Files:         files,
	}
	for _, artifact := range artifacts {
		entry := artifact.Entry
		entry.Digest = artifact.Digest
		contents.Artifacts = append(contents.Artifacts, inventory.BundledArtifact{
			Entry: entry, OriginalDigest: artifact.OriginalDigest,
		})
	}
	data, err := contents.CycloneDX()
	if err != nil {
		return nil, werror.Wrap(err, "failed to list the contents of the bundle")
	}
	temporary := filepath.Join(request.Directory, temporaryContentsFile)
	// #nosec G306 -- the file has no secret, and the person who carries the bundle can be another user
	if err := os.WriteFile(temporary, data, 0o644); err != nil {
		return nil, werror.Wrap(err, "failed to write %s", contentsFile)
	}
	if err := os.Rename(temporary, filepath.Join(request.Directory, contentsFile)); err != nil {
		return nil, werror.Wrap(err, "failed to write %s", contentsFile)
	}
	return &Bundle{
		Artifacts: artifacts,
		Missing:   missingArtifacts(request.Inventory.Inventory.Artifacts, artifacts),
		Size:      size + int64(len(data)),
	}, nil
}

// listFiles returns the path and the checksum of each file in directory, sorted by path, and their total size.
// It reads each file from the disk again, so it finds a blob that the disk did not keep correctly.
// directory can be a symlink, which WalkDir does not follow.
func listFiles(ctx context.Context, directory string) ([]inventory.BundledFile, int64, error) {
	var files []inventory.BundledFile
	var size int64
	directory, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return nil, 0, werror.Wrap(err, "failed to find the bundle")
	}
	err = filepath.WalkDir(directory, func(path string, file fs.DirEntry, err error) error {
		if err != nil || file.IsDir() {
			return err
		}
		info, err := file.Info()
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(directory, path)
		if err != nil {
			return err
		}
		size += info.Size()
		files = append(files, inventory.BundledFile{Path: filepath.ToSlash(relative)})
		return nil
	})
	if err != nil {
		return nil, 0, werror.Wrap(err, "failed to list the files of the bundle")
	}
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(maxParallel)
	for i := range files {
		group.Go(func() error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			sum, err := checksum(filepath.Join(directory, filepath.FromSlash(files[i].Path)))
			if err != nil {
				return werror.Wrap(err, "failed to read %s", files[i].Path)
			}
			if name, ok := strings.CutPrefix(files[i].Path, blobDirectory); ok && name != sum {
				return werror.Errorf("the file %s is damaged, because its checksum is %s", files[i].Path, sum)
			}
			files[i].SHA256 = sum
			return nil
		})
	}
	return files, size, group.Wait()
}

// checksum returns the SHA-256 of the file at path as hexadecimal text.
func checksum(path string) (string, error) {
	file, err := os.Open(path) // #nosec G304 -- a file that this build wrote
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// missingArtifacts returns each entry that no saved artifact has. It compares no digests, because the
// build changes some of them and adds one to each blueprint. It matches a chart by name and version, because the
// layout has a chart from two places only one time.
func missingArtifacts(entries []inventory.Entry, saved []Artifact) []inventory.Entry {
	identity := func(entry inventory.Entry) [4]string {
		if entry.Kind == inventory.KindChart {
			return [4]string{string(entry.Kind), "", entry.Name, chartTag(entry.Version)}
		}
		return [4]string{string(entry.Kind), entry.Reference, entry.Name, entry.Version}
	}
	found := make(map[[4]string]bool)
	for _, artifact := range saved {
		found[identity(artifact.Entry)] = true
	}
	var missing []inventory.Entry
	for _, entry := range entries {
		if !found[identity(entry)] {
			missing = append(missing, entry)
		}
	}
	return missing
}
