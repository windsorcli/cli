package airgap

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/Masterminds/semver/v3"

	"github.com/windsorcli/cli/internal/werror"
)

// The binaries code adds windsor to bin/ for each operating system that a site can use.
// It provides the programs of the release that runs the build, or the programs of a directory
// for a build that has no release.

// =============================================================================
// Constants
// =============================================================================

// DefaultReleaseURL is the address of the releases of windsor.
const DefaultReleaseURL = "https://github.com/windsorcli/cli/releases/download"

// maxReleaseSize is the largest release archive that the build reads.
const maxReleaseSize = 512 << 20

// maxChecksumsSize is the largest checksums file that the build reads.
const maxChecksumsSize = 1 << 20

// =============================================================================
// Types
// =============================================================================

// binaryTarget is one platform of bin/. Archive is the suffix of its release archive.
type binaryTarget struct {
	platform string
	program  string
	archive  string
}

// =============================================================================
// Private Methods
// =============================================================================

// addBinaries writes windsor for each platform, from the directory bin when it is set
// and from the release of the running version otherwise.
func (b *Builder) addBinaries(ctx context.Context, files *store, source *remoteSource, bin string) error {
	if bin != "" {
		for _, target := range binaryTargets() {
			local := filepath.Join(bin, target.platform, target.program)
			if _, err := files.addLocal(ctx, target.path(), local, 0o755); err != nil {
				return err
			}
		}
		return nil
	}
	version := strings.TrimPrefix(b.Version, "v")
	base := b.ReleaseURL + "/v" + version + "/"
	list, err := source.fileBytes(ctx, base+"windsor_"+version+"_checksums.txt", maxChecksumsSize)
	if err != nil {
		return err
	}
	checksums := parseChecksums(string(list))
	for _, target := range binaryTargets() {
		archive := "windsor_" + version + "_" + target.platform + target.archive
		data, err := source.fileBytes(ctx, base+archive, maxReleaseSize)
		if err != nil {
			return err
		}
		if expected, ok := checksums[archive]; !ok || digestOf(data) != "sha256:"+expected {
			return werror.Errorf("%s does not match the checksums file of the release", archive)
		}
		program, err := extractProgram(data, target)
		if err != nil {
			return werror.Wrap(err, "failed to read %s", archive)
		}
		if _, err := files.addBytes(ctx, target.path(), program, 0o755); err != nil {
			return err
		}
	}
	return nil
}

// checkBinaries fails when bin does not have each program, or when a build with no release has no bin.
func (b *Builder) checkBinaries(bin string) error {
	if bin == "" {
		if _, err := semver.StrictNewVersion(strings.TrimPrefix(b.Version, "v")); err != nil {
			return werror.New(
				"this is a development build of windsor, which has no release to copy the programs from",
				"Set --bin to a directory that has "+strings.Join(programPaths(), ", ")+".", nil)
		}
		return nil
	}
	var missing []string
	for _, name := range programPaths() {
		info, err := os.Stat(filepath.Join(bin, filepath.FromSlash(name)))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return werror.Wrap(err, "failed to read %s", bin)
		}
		if err != nil || !info.Mode().IsRegular() {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return werror.New(bin+" does not have "+strings.Join(missing, ", "),
			"Build windsor for each missing platform and copy it there.", nil)
	}
	return nil
}

// path returns the path of the program in a bundle.
func (t binaryTarget) path() string {
	return "bin/" + t.platform + "/" + t.program
}

// =============================================================================
// Helpers
// =============================================================================

// binaryTargets returns the platforms that a person at a site can run windsor on.
func binaryTargets() []binaryTarget {
	return []binaryTarget{
		{platform: "darwin_arm64", program: "windsor", archive: ".tar.gz"},
		{platform: "linux_amd64", program: "windsor", archive: ".tar.gz"},
		{platform: "windows_amd64", program: "windsor.exe", archive: ".zip"},
	}
}

// programPaths returns the path of each program under --bin.
func programPaths() []string {
	var paths []string
	for _, target := range binaryTargets() {
		paths = append(paths, target.platform+"/"+target.program)
	}
	return paths
}

// parseChecksums returns the hexadecimal SHA-256 digest of each file that a checksums file lists.
func parseChecksums(list string) map[string]string {
	checksums := make(map[string]string)
	for line := range strings.Lines(list) {
		if fields := strings.Fields(line); len(fields) == 2 {
			checksums[strings.TrimPrefix(fields[1], "*")] = fields[0]
		}
	}
	return checksums
}

// extractProgram returns the program of target from its release archive.
func extractProgram(data []byte, target binaryTarget) ([]byte, error) {
	if target.archive == ".zip" {
		reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return nil, err
		}
		in, err := reader.Open(target.program)
		if err != nil {
			return nil, err
		}
		defer in.Close()
		return io.ReadAll(io.LimitReader(in, maxReleaseSize))
	}
	unzipped, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	reader := tar.NewReader(unzipped)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return nil, werror.Errorf("the archive has no %s", target.program)
		}
		if err != nil {
			return nil, err
		}
		if path.Clean(header.Name) == target.program {
			return io.ReadAll(io.LimitReader(reader, maxReleaseSize))
		}
	}
}
