package airgap

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/goccy/go-yaml"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer/inventory"
	"github.com/windsorcli/cli/pkg/runtime/config"
)

// The files code adds the boot files and the context files to a bundle.
// It provides the hash check of each boot file, and it refuses context files with a secret that it can find.

// =============================================================================
// Private Methods
// =============================================================================

// addBootFile downloads the file of entry to boot/ under name and checks it against the digest of the entry.
func addBootFile(
	ctx context.Context, files *store, remote *remoteSource, entry inventory.Entry, name string,
) (Artifact, error) {
	file, err := files.add(ctx, source{path: bootPath(name), digest: entry.Digest, mode: 0o644,
		open: func(ctx context.Context) (io.ReadCloser, error) { return remote.file(ctx, entry.Reference) }})
	return Artifact{Digest: file.Digest, Path: file.Path}, err
}

// addContextFiles copies the blueprint and the values of the context to context/. A context may have neither file.
func (b *Builder) addContextFiles(ctx context.Context, files *store) error {
	root, err := b.runtime.ConfigHandler.GetConfigRoot()
	if err != nil {
		return werror.Wrap(err, "failed to find the context")
	}
	names, err := b.contextFiles()
	if err != nil {
		return err
	}
	for _, name := range names {
		if _, err := files.addLocal(ctx, "context/"+name, filepath.Join(root, name), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// contextFiles returns the names of the files that a bundle copies from the context.
func (b *Builder) contextFiles() ([]string, error) {
	root, err := b.runtime.ConfigHandler.GetConfigRoot()
	if err != nil {
		return nil, werror.Wrap(err, "failed to find the context")
	}
	var names []string
	for _, name := range []string{"blueprint.yaml", "values.yaml"} {
		_, err := os.Stat(filepath.Join(root, name))
		if err == nil {
			names = append(names, name)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return nil, werror.Wrap(err, "failed to read %s", name)
		}
	}
	return names, nil
}

// checkSecrets fails when values.yaml has a sensitive value in plain text, or when a context file has a URL with a
// password. It cannot find another secret in blueprint.yaml, because no schema marks the inputs of a blueprint.
func (b *Builder) checkSecrets() error {
	root, err := b.runtime.ConfigHandler.GetConfigRoot()
	if err != nil {
		return werror.Wrap(err, "failed to find the context")
	}
	names, err := b.contextFiles()
	if err != nil {
		return err
	}
	for _, name := range names {
		if err := checkURLs(root, name); err != nil {
			return err
		}
	}
	data, err := os.ReadFile(filepath.Join(root, "values.yaml")) // #nosec G304 -- a file of the context
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return werror.Wrap(err, "failed to read values.yaml")
	}
	var values map[string]any
	if err := yaml.Unmarshal(data, &values); err != nil {
		return werror.Errorf("failed to parse values.yaml of the context %s", b.runtime.ConfigHandler.GetContext())
	}
	plain := config.PlainSensitivePaths(values, b.runtime.ConfigHandler.GetSensitivePaths())
	if len(plain) > 0 {
		return werror.New("values.yaml has a secret in plain text at "+strings.Join(plain, ", "),
			"Replace the value with a secret() expression. A bundle must not have a secret.", nil)
	}
	return nil
}

// =============================================================================
// Helpers
// =============================================================================

// inlineExpression matches one ${} expression in a context file.
var inlineExpression = regexp.MustCompile(`\$\{[^}]*\}`)

// urlPassword matches a URL with a password, or an http URL with a user name, which can be a token.
// It does not match a URL such as ssh://git@example.com, whose user name is not a secret.
var urlPassword = regexp.MustCompile(`://[^/\s:@]*:[^/\s@]+@|(?i:https?)://[^/\s:@]+@`)

// unsafeNameCharacters matches each character that a file name in boot/ cannot have.
var unsafeNameCharacters = regexp.MustCompile(`[^A-Za-z0-9._-]`)

// checkURLs fails when the file at name in root has a URL with a password in plain text, also in a comment.
// The error gives the line and does not repeat the URL.
func checkURLs(root, name string) error {
	data, err := os.ReadFile(filepath.Join(root, name)) // #nosec G304 -- a file of the context
	if err != nil {
		return werror.Wrap(err, "failed to read %s", name)
	}
	for i, line := range strings.Split(string(data), "\n") {
		if urlPassword.MatchString(inlineExpression.ReplaceAllString(line, "")) {
			return werror.New(fmt.Sprintf("%s has a URL with a user name or a password on line %d", name, i+1),
				"Remove the user name and the password from the URL. A bundle must not have a secret.", nil)
		}
	}
	return nil
}

// bootPath returns the path in a bundle of the boot file with name.
func bootPath(name string) string {
	return "boot/" + name
}

// bootNames returns the name in boot/ for each file of entries, and an empty name for each other entry.
// It puts the start of the digest before a name that a file with other content has. It ignores the case of names.
func bootNames(entries []inventory.Entry) []string {
	names, taken := make([]string, len(entries)), make(map[string]string)
	for i, entry := range entries {
		if entry.Kind != inventory.KindFile {
			continue
		}
		name := bootName(entry.Reference)
		if owner, ok := taken[strings.ToLower(name)]; ok && owner != entry.Digest {
			name = strings.TrimPrefix(entry.Digest, "sha256:")[:12] + "-" + name
		}
		taken[strings.ToLower(name)] = entry.Digest
		names[i] = name
	}
	return names
}

// bootName returns the last segment of the path of address as a file name that every file system accepts.
func bootName(address string) string {
	segment := address
	if parsed, err := url.Parse(address); err == nil {
		segment = parsed.Path
	}
	base := strings.TrimLeft(unsafeNameCharacters.ReplaceAllString(path.Base(segment), "_"), ".")
	if base == "" || base == "_" {
		return "file"
	}
	return base
}
