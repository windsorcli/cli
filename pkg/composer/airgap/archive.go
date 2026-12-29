package airgap

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/dustin/go-humanize"

	"github.com/windsorcli/cli/internal/werror"
)

// The archive code writes a finished bundle as one .tar file, or as numbered parts of it.
// It provides the same bytes for the same bundle, and a person joins the parts in the order of their names.

// =============================================================================
// Constants
// =============================================================================

// maxParts is the largest number of parts whose three-digit names sort in order.
const maxParts = 999

// =============================================================================
// Types
// =============================================================================

// partWriter writes a stream to a file, or to a row of files of limit bytes when limit is positive.
// It gives each file a temporary name until publish. The stopped function returns an error to end the write.
type partWriter struct {
	stopped func() error
	name    string
	limit   int64
	written int64
	current *os.File
	names   []string
}

// =============================================================================
// Public Methods
// =============================================================================

// Write writes data to the current part and opens the next part at the limit.
func (w *partWriter) Write(data []byte) (int, error) {
	total := 0
	for len(data) > 0 {
		if err := w.stopped(); err != nil {
			return total, err
		}
		if w.current == nil || w.limit > 0 && w.written == w.limit {
			if err := w.next(); err != nil {
				return total, err
			}
		}
		chunk := data
		if w.limit > 0 {
			chunk = data[:min(int64(len(data)), w.limit-w.written)]
		}
		n, err := w.current.Write(chunk)
		total += n
		w.written += int64(n)
		if err != nil {
			return total, err
		}
		data = data[n:]
	}
	return total, nil
}

// Close closes the current part.
func (w *partWriter) Close() error {
	if w.current == nil {
		return nil
	}
	err := w.current.Close()
	w.current = nil
	return err
}

// ParseSize returns the number of bytes in text, such as 4GB, 700MB or 2GiB. The size must be at least 1MB.
// For 4GiB it returns one byte less, which is the largest file that a FAT32 volume can hold.
func ParseSize(text string) (int64, error) {
	size, err := humanize.ParseBytes(text)
	if err != nil || size < humanize.MByte || size > math.MaxInt64 {
		return 0, werror.New("the size "+strconv.Quote(text)+" is not valid",
			"Use a size of 1MB or more, such as 4GB or 700MB.", nil)
	}
	if size == maxFileSize+1 {
		size = maxFileSize
	}
	return int64(size), nil
}

// =============================================================================
// Private Methods
// =============================================================================

// next closes the current part and creates the next one. It replaces a temporary file of an interrupted run.
func (w *partWriter) next() error {
	if err := w.Close(); err != nil {
		return err
	}
	name := w.name
	if w.limit > 0 {
		number := len(w.names) + 1
		if number > maxParts {
			return werror.New("the archive has more than "+strconv.Itoa(maxParts)+" parts",
				"Set --split to a larger size.", nil)
		}
		name += "." + strconv.Itoa(1000 + number)[1:]
	}
	flags := os.O_CREATE | os.O_TRUNC | os.O_WRONLY
	file, err := os.OpenFile(name+partialSuffix, flags, 0o644) // #nosec G302 G304 -- no secret
	if err != nil {
		return err
	}
	w.current, w.written = file, 0
	w.names = append(w.names, name)
	return nil
}

// publish gives each part its final name.
func (w *partWriter) publish() error {
	for _, name := range w.names {
		if err := os.Rename(name+partialSuffix, name); err != nil {
			return err
		}
	}
	return nil
}

// =============================================================================
// Helpers
// =============================================================================

// archiveSuffix matches the end of the name of an archive or of one part.
var archiveSuffix = regexp.MustCompile(`^(\.[0-9]{3})?$`)

// writeArchive writes files of the bundle at root to <root>.tar, or to parts of at most split bytes.
// It returns the names of the files that it wrote, and it removes them when it fails or when ctx ends.
func writeArchive(ctx context.Context, root string, files []File, split int64) ([]string, error) {
	parts := &partWriter{stopped: ctx.Err, name: root + ".tar", limit: split}
	writer := tar.NewWriter(parts)
	err := error(nil)
	for _, file := range files {
		if err = addToArchive(writer, root, file); err != nil {
			break
		}
	}
	if err == nil {
		err = writer.Close()
	}
	if closeErr := parts.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = checkArchive(root)
	}
	if err != nil {
		for _, name := range parts.names {
			_ = os.Remove(name + partialSuffix)
		}
		return nil, werror.Wrap(err, "failed to write the archive %s", parts.name)
	}
	if err := parts.publish(); err != nil {
		for _, name := range parts.names {
			_ = os.Remove(name + partialSuffix)
			_ = os.Remove(name)
		}
		return nil, werror.Wrap(err, "failed to write the archive %s", parts.name)
	}
	return parts.names, nil
}

// addToArchive adds one file under the name of the bundle directory.
func addToArchive(writer *tar.Writer, root string, file File) error {
	in, err := os.Open(filepath.Join(root, filepath.FromSlash(file.Path))) // #nosec G304 -- a file of the bundle
	if err != nil {
		return err
	}
	defer in.Close()
	mode := int64(0o644)
	if path.Dir(path.Dir(file.Path)) == "bin" {
		mode = 0o755
	}
	header := &tar.Header{
		Typeflag: tar.TypeReg, Name: path.Join(filepath.Base(root), file.Path), Size: file.Size, Mode: mode,
	}
	if err := writer.WriteHeader(header); err != nil {
		return err
	}
	_, err = io.Copy(writer, in)
	return err
}

// checkArchive fails when an archive of root already exists, because old and new parts would mix.
func checkArchive(root string) error {
	archives, err := olderArchives(root)
	if err != nil || len(archives) == 0 {
		return err
	}
	return werror.New(archives[0]+" already exists", "Move or delete the archive, then run the command again.", nil)
}

// olderArchives returns the name of each archive of root, and of each part of one, that already exists.
func olderArchives(root string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Dir(root))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, werror.Wrap(err, "failed to look for an archive of %s", root)
	}
	var archives []string
	for _, entry := range entries {
		suffix, ok := strings.CutPrefix(entry.Name(), filepath.Base(root)+".tar")
		if ok && archiveSuffix.MatchString(suffix) {
			archives = append(archives, filepath.Join(filepath.Dir(root), entry.Name()))
		}
	}
	return archives, nil
}
