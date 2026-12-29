package airgap

import (
	"bytes"
	"errors"
	"html/template"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/windsorcli/cli/internal/werror"
)

// The trust sheet is one printable page with the digests and the key fingerprint of a signed bundle.
// It provides the values that a person at the site compares before the first use of windsor from the disk.
// The build writes it next to the bundle directory, because a sheet on the same disk proves nothing.

// =============================================================================
// Constants
// =============================================================================

// trustSheetName is the name of the trust sheet in the parent of the bundle directory.
const trustSheetName = "trust-sheet.html"

// maxTrustSheetSize is the number of bytes that the build reads of an older trust sheet.
const maxTrustSheetSize = 1 << 20

// trustSheetText is the template of the page. The windsor-bundle element names the bundle of the page.
const trustSheetText = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="windsor-bundle" content="{{.ID}}">
<title>Trust sheet for {{.Name}}</title>
<style>
body { font: 11pt/1.5 system-ui, sans-serif; color: #111; background: #fff; }
body { max-width: 46rem; margin: 2rem auto; padding: 0 1rem; }
h1 { font-size: 1.5rem; }
h2 { font-size: 1.1rem; margin: 1.5rem 0 0; break-after: avoid; }
dt { font-weight: 600; }
dd { margin: 0 0 .5rem; }
code { font: 10pt/1.6 ui-monospace, Consolas, monospace; overflow-wrap: anywhere; }
section { break-inside: avoid; }
.send { border: 2px solid #111; padding: .5rem 1rem; }
@media print { body { margin: 0; max-width: none; } }
</style>
</head>
<body>
<h1>Trust sheet for {{.Name}}</h1>
<p class="send">Do not put this sheet on the disk with the bundle. Send it to the site by a different path, such as
printed paper or a message from a person whom the site knows.</p>
<dl>
<dt>Bundle</dt><dd>{{.Name}}</dd>
<dt>Context</dt><dd>{{.Context}}</dd>
<dt>Built</dt><dd>{{.Created}}</dd>
<dt>Windsor</dt><dd>{{.Version}}{{if .Development}} (development build){{end}}</dd>
<dt>Key fingerprint</dt><dd><code>{{.Key}}</code></dd>
<dt>Bundle digest (SHA-256 of bundle.json)</dt><dd><code>{{.Digest}}</code></dd>
</dl>
<h2>1. Check windsor before you run it</h2>
<p>Open a terminal in the bundle directory. Run the command for your computer. The result must be the same as the
digest below it.</p>
{{range .Programs}}<section>
<h2>{{.Platform}}</h2>
<p><code>{{.Command}}</code></p>
<p><code>{{.Digest}}</code></p>
</section>
{{end}}<h2>2. Check the bundle</h2>
<p>Stay in the bundle directory. Run the command for your computer. The digest that windsor prints must be the same as
the bundle digest above.</p>
<dl>
{{range .Programs}}<dt>{{.Platform}}</dt><dd><code>{{.Program}} bundle inspect . --trust-key {{$.Key}}</code></dd>
{{end}}</dl>
<p>If a value is different, do not use the bundle. Tell the person who sent this sheet.</p>
</body>
</html>
`

// =============================================================================
// Types
// =============================================================================

// trustSheet holds the values of the page.
type trustSheet struct {
	ID          string
	Name        string
	Context     string
	Created     string
	Version     string
	Development bool
	Key         string
	Digest      string
	Programs    []sheetProgram
}

// sheetProgram is one windsor program of the bundle and the command that computes its digest.
type sheetProgram struct {
	Platform string
	Program  string
	Command  string
	Digest   string
}

// =============================================================================
// Helpers
// =============================================================================

// checkTrustSheet fails when the build cannot write the trust sheet for the bundle at root.
// It refuses to replace a file that is not the trust sheet of a bundle with the same directory name.
func checkTrustSheet(root string) error {
	parent := filepath.Dir(root)
	if parent == root {
		return werror.New("a signed bundle cannot be at "+root+", because its trust sheet goes in the parent directory",
			"Set --output to a directory that is not the root of a disk.", nil)
	}
	if _, err := os.Stat(parent); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err := checkOlderSheet(root); err != nil {
		return err
	}
	probe, err := os.CreateTemp(parent, "."+trustSheetName+"-*")
	if err != nil {
		return werror.New("windsor cannot write the trust sheet in "+parent,
			"Set --output to a directory whose parent directory you can write to.", err)
	}
	return werror.Wrap(errors.Join(probe.Close(), os.Remove(probe.Name())), "failed to write in %s", parent)
}

// checkOlderSheet fails when the place of the trust sheet has a file that does not name the bundle at root.
func checkOlderSheet(root string) error {
	name := filepath.Join(filepath.Dir(root), trustSheetName)
	own, err := isSheetOf(root, name)
	if own || errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return werror.New(name+" is not the trust sheet of the bundle "+filepath.Base(root),
		"Move that file, or set --output to a directory with a different parent directory.", nil)
}

// isSheetOf reports whether the file name is a trust sheet that names the bundle at root.
func isSheetOf(root, name string) (bool, error) {
	info, err := os.Lstat(name)
	if err != nil {
		return false, werror.Wrap(err, "failed to read %s", name)
	}
	if !info.Mode().IsRegular() {
		return false, nil
	}
	data, err := readStart(name, maxTrustSheetSize)
	if err != nil {
		return false, werror.Wrap(err, "failed to read %s", name)
	}
	return bytes.Contains(data, []byte(`<meta name="windsor-bundle" content="`+sheetID(root)+`">`)), nil
}

// writeTrustSheet writes the trust sheet of the bundle that summary describes, and returns its name.
// It writes a temporary file first, so a failure never leaves a part of a page.
func writeTrustSheet(summary *Summary) (string, error) {
	if err := checkOlderSheet(summary.Directory); err != nil {
		return "", err
	}
	page, err := template.New(trustSheetName).Parse(trustSheetText)
	if err != nil {
		return "", werror.Wrap(err, "failed to read the template of the trust sheet")
	}
	manifest := summary.Manifest
	var text bytes.Buffer
	if err := page.Execute(&text, trustSheet{
		ID: sheetID(summary.Directory), Name: filepath.Base(summary.Directory), Context: manifest.Context,
		Created: manifest.Created, Version: manifest.Versions["windsor"], Development: manifest.Development,
		Key: summary.Key, Digest: summary.Digest, Programs: sheetPrograms(manifest.Files),
	}); err != nil {
		return "", werror.Wrap(err, "failed to write the trust sheet")
	}
	name := filepath.Join(filepath.Dir(summary.Directory), trustSheetName)
	return name, werror.Wrap(replaceFile(name, text.Bytes()), "failed to write %s", name)
}

// sheetPrograms returns the windsor programs in files, with the command for each platform.
// The Windows command has the full path of certutil, because cmd.exe looks in the current directory
// first. The current directory is the bundle, which can have a false certutil.
func sheetPrograms(files []File) []sheetProgram {
	var programs []sheetProgram
	for _, target := range binaryTargets() {
		i := slices.IndexFunc(files, func(file File) bool { return file.Path == target.path() })
		if i < 0 {
			continue
		}
		program, command := "./"+target.path(), "sha256sum "+target.path()
		switch system, _, _ := strings.Cut(target.platform, "_"); system {
		case "darwin":
			command = "shasum -a 256 " + target.path()
		case "windows":
			program = strings.ReplaceAll(target.path(), "/", `\`)
			command = `C:\Windows\System32\certutil.exe -hashfile ` + program + " SHA256"
		}
		programs = append(programs, sheetProgram{
			Platform: strings.ReplaceAll(target.platform, "_", "/"), Program: program, Command: command,
			Digest: strings.TrimPrefix(files[i].Digest, "sha256:"),
		})
	}
	return programs
}

// sheetID returns the value that ties a trust sheet to the directory name of the bundle at root.
func sheetID(root string) string {
	return digestOf([]byte(filepath.Base(root)))
}

// replaceFile gives the file at name the content data in one step.
func replaceFile(name string, data []byte) error {
	partial := name + partialSuffix
	if err := os.WriteFile(partial, data, 0o644); err != nil { // #nosec G306 G703 -- no secret, and a constant name
		return errors.Join(err, os.Remove(partial))
	}
	if err := os.Rename(partial, name); err != nil {
		return errors.Join(err, os.Remove(partial))
	}
	return nil
}

// readStart returns the first limit bytes of the file at name.
func readStart(name string, limit int64) ([]byte, error) {
	in, err := os.Open(name) // #nosec G304 -- the caller names a file that it checked
	if err != nil {
		return nil, err
	}
	defer in.Close()
	return io.ReadAll(io.LimitReader(in, limit))
}
