package airgap

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dustin/go-humanize"
	"github.com/dustin/go-humanize/english"
	"golang.org/x/sync/errgroup"

	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer/inventory"
	"github.com/windsorcli/cli/pkg/constants"
	"github.com/windsorcli/cli/pkg/runtime"
	"github.com/windsorcli/cli/pkg/runtime/config"
)

// The Builder is a composer component that writes a bundle for a site with no internet connection.
// It provides one directory with every artifact of the context, the programs that install it,
// and a manifest that lists each file with its digest.

// =============================================================================
// Constants
// =============================================================================

// maxArtifacts is the number of artifacts that the build copies at the same time.
const maxArtifacts = 8

// bomName is the path of the bill of materials in a bundle.
const bomName = "bom.cdx.json"

// =============================================================================
// Types
// =============================================================================

// Builder writes bundles for the context of its runtime. Version is the version of windsor,
// ReleaseURL is the address of its releases, Now returns the build date, and HostArch is the CPU of this machine.
type Builder struct {
	Version    string
	ReleaseURL string
	Now        func() time.Time
	HostArch   string
	runtime    *runtime.Runtime
}

// Options sets where and how Build writes a bundle. Split is the largest size of one archive part in bytes,
// and zero writes one archive file. Arch is amd64, arm64 or AllArchitectures, and empty uses the default.
type Options struct {
	Output   string
	Binaries string
	Archive  bool
	Split    int64
	Arch     string
}

// Summary describes a finished bundle.
type Summary struct {
	Directory string
	Digest    string
	Size      int64
	Manifest  Manifest
	Archives  []string
}

// build holds the parts that one run of Build shares. The recorded map has the artifact of each entry, by key.
type build struct {
	files    *store
	remote   *remoteSource
	layout   *layout
	charts   *inventory.RegistryDigests
	swap     *digestSwap
	mu       sync.Mutex
	recorded map[string]Artifact
}

// pass holds the state of addArtifacts. Its entries have the digests to copy, and artifacts has the results.
type pass struct {
	build     *build
	entries   []inventory.Entry
	names     []string
	artifacts []Artifact
	done      atomic.Int64
}

// =============================================================================
// Constructor
// =============================================================================

// NewBuilder returns a Builder for the context of rt that uses the running version of windsor.
func NewBuilder(rt *runtime.Runtime) *Builder {
	return &Builder{
		Version: constants.Version, ReleaseURL: DefaultReleaseURL, Now: time.Now, HostArch: goruntime.GOARCH, runtime: rt,
	}
}

// =============================================================================
// Public Methods
// =============================================================================

// Check fails when the context or the options cannot make a bundle. It uses no network.
func (b *Builder) Check(options Options) error {
	if manager := b.runtime.ToolsManager; manager != nil && manager.GetTerraformCommand() == "tofu" {
		return werror.New("a context with the OpenTofu driver cannot make an air-gapped bundle",
			"Set terraform.driver to terraform.", nil)
	}
	if _, err := b.Architecture(options); err != nil {
		return err
	}
	if err := b.checkBinaries(options.Binaries); err != nil {
		return err
	}
	if err := b.checkSecrets(); err != nil {
		return err
	}
	if err := checkDirectory(options.Output); err != nil {
		return err
	}
	if options.Archive {
		return checkArchive(filepath.Clean(options.Output))
	}
	return nil
}

// Build writes the bundle for the artifacts of result to the output directory.
// A file that is already in the directory with the correct digest stays, so a second build copies only changes.
// Build fails when result lacks the artifacts of a source, because the bundle would be incomplete.
// When a build fails, the files of an older bundle in the directory stay as they were.
func (b *Builder) Build(ctx context.Context, result *inventory.Result, options Options) (*Summary, error) {
	if err := b.Check(options); err != nil {
		return nil, err
	}
	if len(result.Unread) > 0 {
		return nil, werror.New("the bundle would lack the artifacts of "+strings.Join(result.Unread, ", "),
			"Give each source an oci:// URL, and make sure that windsor can pull it.", nil)
	}
	root, err := filepath.Abs(options.Output)
	if err != nil {
		return nil, werror.Wrap(err, "failed to find %s", options.Output)
	}
	if err := checkOlderBundle(root, result.Inventory.Artifacts); err != nil {
		return nil, err
	}
	run, err := b.start(root, options)
	if err != nil {
		return nil, err
	}
	summary, err := b.write(ctx, run, result, options)
	if err != nil {
		if restoreErr := run.files.restoreReplaced(); restoreErr != nil {
			return nil, errors.Join(err, restoreErr)
		}
		return nil, err
	}
	if err := run.files.discardReplaced(); err != nil || !options.Archive {
		return summary, err
	}
	summary.Archives, err = writeArchive(ctx, root, run.files.list(), options.Split)
	return summary, err
}

// Digest returns the digest that the build recorded for entry. A chart from an HTTP repository has the digest
// of its archive.
func (r *build) Digest(entry inventory.Entry) (string, error) {
	added, ok := r.recorded[entryKey(entry)]
	if !ok {
		return "", werror.Errorf("the bundle does not have this artifact")
	}
	if added.ArchiveDigest != "" {
		return added.ArchiveDigest, nil
	}
	return added.Digest, nil
}

// License returns the license that the copy of entry in the bundle declares. It reads the index, each image
// manifest and each config from the OCI layout, and does not use the network.
func (r *build) License(entry inventory.Entry) (string, error) {
	added, ok := r.recorded[entryKey(entry)]
	if !ok {
		return "", werror.Errorf("the bundle does not have this artifact")
	}
	documents := make([][]byte, 0, 2+2*len(added.Manifests))
	if index, ok := r.layout.indexes[added.OriginalDigest]; ok {
		documents = append(documents, index)
	}
	for _, digest := range slices.Compact(append([]string{added.Digest}, added.Manifests...)) {
		data, err := r.layout.readBlob(digest)
		if err != nil {
			return "", err
		}
		documents = append(documents, data)
		content, err := parseManifest(data)
		if err != nil {
			return "", err
		}
		if content.Config == nil {
			continue
		}
		config, err := r.layout.readBlob(content.Config.Digest.String())
		if err != nil {
			return "", err
		}
		documents = append(documents, config)
	}
	return inventory.DeclaredLicense(documents...), nil
}

// String returns the contents, the size and the digest of the bundle, and the name of each archive file.
func (s *Summary) String() string {
	var text strings.Builder
	versions := s.Manifest.Versions
	contents := []string{}
	for _, name := range slices.Sorted(maps.Keys(versions)) {
		if name != "windsor" {
			contents = append(contents, name+" "+versions[name])
		}
	}
	for _, kind := range []inventory.Kind{inventory.KindImage, inventory.KindChart, inventory.KindFile} {
		if count := s.count(kind); count > 0 {
			contents = append(contents, english.Plural(count, string(kind), ""))
		}
	}
	fmt.Fprintf(&text, "Contents    %s\n", strings.Join(contents, ", "))
	fmt.Fprintf(&text, "Size        %s\n", humanize.Bytes(uint64(max(s.Size, 0))))
	fmt.Fprintf(&text, "Digest      %s\n", s.Digest)
	fmt.Fprintf(&text, "Directory   %s\n", s.Directory)
	for _, name := range s.Archives {
		fmt.Fprintf(&text, "Archive     %s\n", name)
	}
	return text.String()
}

// =============================================================================
// Private Methods
// =============================================================================

// count returns the number of artifacts of one kind.
func (s *Summary) count(kind inventory.Kind) int {
	count := 0
	for _, artifact := range s.Manifest.Artifacts {
		if artifact.Kind == kind {
			count++
		}
	}
	return count
}

// start prepares the parts of a build that writes to root.
func (b *Builder) start(root string, options Options) (*build, error) {
	mirrors, err := config.NewMirrors(b.runtime.ConfigHandler.GetHeader().Registries)
	if err != nil {
		return nil, werror.Wrap(err, "failed to read the registries of the context")
	}
	architecture, err := b.Architecture(options)
	if err != nil {
		return nil, err
	}
	files, remote := newStore(root), newRemoteSource(mirrors)
	return &build{
		files: files, remote: remote, layout: newLayout(files, remote, architecture.Name),
		charts:   inventory.NewRegistryDigests(),
		swap:     newDigestSwap(),
		recorded: make(map[string]Artifact),
	}, nil
}

// write adds every file of the bundle, and writes the manifest last.
func (b *Builder) write(
	ctx context.Context, run *build, result *inventory.Result, options Options,
) (*Summary, error) {
	if err := b.addProject(run.swap, result.Tree); err != nil {
		return nil, err
	}
	artifacts, err := run.addArtifacts(ctx, result.Inventory.Artifacts, result.Tree)
	if err != nil {
		return nil, err
	}
	if err := b.checkProject(run.swap, result.Inventory.Artifacts); err != nil {
		run.files.removeCreated()
		return nil, err
	}
	if err := b.checkUnlisted(run.files); err != nil {
		return nil, err
	}
	if err := b.addBinaries(ctx, run.files, run.remote, options.Binaries); err != nil {
		return nil, err
	}
	if err := b.addContextFiles(ctx, run.files); err != nil {
		return nil, err
	}
	if err := run.layout.writeIndex(ctx); err != nil {
		return nil, err
	}
	if err := run.addBOM(ctx, result.Tree); err != nil {
		return nil, err
	}
	files := run.files.list()
	manifest := Manifest{
		Version: ManifestVersion, Context: result.Inventory.Context, Created: timestamp(b.Now()),
		Development: options.Binaries != "", Versions: componentVersions(b.Version, artifacts),
		Platforms: run.layout.platforms(), Artifacts: artifacts, Files: files,
	}
	return finish(ctx, run.files, manifest)
}

// checkUnlisted fails when the directory has a file that this build does not list, such as a layer of an older
// build. It removes the new files when it fails, so an older bundle in the directory stays complete.
func (b *Builder) checkUnlisted(files *store) error {
	names, err := b.contextFiles()
	if err != nil {
		return err
	}
	listed := map[string]bool{ManifestName: true, bomName: true, layoutIndex: true, layoutVersion: true}
	for _, name := range names {
		listed["context/"+name] = true
	}
	for _, target := range binaryTargets() {
		listed[target.path()] = true
	}
	for _, file := range files.list() {
		listed[file.Path] = true
	}
	for _, path := range slices.Collect(maps.Keys(listed)) {
		listed[path+replacedSuffix] = true
	}
	if err := checkListed(files.root, listed); err != nil {
		files.removeCreated()
		return err
	}
	return nil
}

// addArtifacts copies every entry and returns its artifacts in the order of entries. It copies the images after the
// charts, because the digests in a chart decide which images stay complete. It copies the blueprints last, one at a
// time. Each one follows the blueprints that it names, to get their new digests.
func (r *build) addArtifacts(
	ctx context.Context, entries []inventory.Entry, tree inventory.SourceTree,
) ([]Artifact, error) {
	run := &pass{
		build: r, entries: slices.Clone(entries), names: bootNames(entries), artifacts: make([]Artifact, len(entries)),
	}
	cached := cachedDigests(tree)
	var charts, others, images, blueprints []int
	for i, entry := range entries {
		switch entry.Kind {
		case inventory.KindBlueprint:
			if entry.Digest == "" {
				run.entries[i].Digest = cached[entryKey(entry)]
			}
			blueprints = append(blueprints, i)
		case inventory.KindImage:
			if entry.Digest == "" {
				r.swap.tagged[imagePlace(entry)] = true
			}
			images = append(images, i)
		case inventory.KindChart:
			charts = append(charts, i)
		default:
			others = append(others, i)
		}
	}
	if err := run.add(ctx, append(slices.Clone(charts), others...), entries, maxArtifacts); err != nil {
		return nil, err
	}
	for _, i := range charts {
		if err := r.addChartDigests(run.artifacts[i]); err != nil {
			return nil, err
		}
	}
	if err := run.add(ctx, images, entries, maxArtifacts); err != nil {
		return nil, err
	}
	order := blueprintOrder(tree)
	slices.SortStableFunc(blueprints, func(x, y int) int {
		return cmp.Compare(order.position(run.entries[x].Digest), order.position(run.entries[y].Digest))
	})
	return run.artifacts, run.add(ctx, blueprints, entries, 1)
}

// add copies the entries at indexes, with no more than limit at the same time. The entries of the pass can have a
// digest that the original entry does not have, and the build records each artifact under the original.
func (p *pass) add(ctx context.Context, indexes []int, original []inventory.Entry, limit int) error {
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(limit)
	for _, i := range indexes {
		group.Go(func() error {
			if err := groupCtx.Err(); err != nil {
				return err
			}
			entry := original[i]
			added, err := p.build.addArtifact(groupCtx, p.entries[i], p.names[i])
			if err != nil {
				return werror.Wrap(err, "failed to add the %s %s", entry.Kind, describeEntry(entry))
			}
			added.Kind, added.Reference, added.Name = entry.Kind, entry.Reference, entry.Name
			added.Version, added.Destination = entry.Version, entry.Destination
			p.artifacts[i] = added
			p.build.record(entry, added)
			presenter.Progress(ctx, fmt.Sprintf("%d/%d", p.done.Add(1), len(original)))
			return nil
		})
	}
	return group.Wait()
}

// addArtifact copies one entry to oci/, or to boot/ under bootName when it is a file.
func (r *build) addArtifact(ctx context.Context, entry inventory.Entry, bootName string) (Artifact, error) {
	if _, found := cutUserInfo(entry.Reference); found {
		return Artifact{}, werror.New("the URL has a user name or a password, which a bundle must not have",
			"Remove the user name and the password from the URL.", nil)
	}
	if entry.Kind == inventory.KindFile {
		return addBootFile(ctx, r.files, r.remote, entry, bootName)
	}
	if entry.Transport == inventory.TransportGit {
		return Artifact{}, werror.New("a bundle cannot have a chart from a Git repository",
			"Use an OCI registry or an HTTP chart repository as the source.", nil)
	}
	if entry.Kind == inventory.KindChart && entry.Digest == "" && !inventory.IsExactVersion(entry.Version) {
		return Artifact{}, werror.New("a bundle needs an exact chart version", "Set one version for the chart.", nil)
	}
	if entry.Transport == inventory.TransportHTTP {
		url, digest, err := r.charts.ChartArchive(entry)
		if err != nil {
			return Artifact{}, err
		}
		return r.layout.addChart(ctx, url, digest)
	}
	if entry.Version == "" && entry.Digest == "" {
		return Artifact{}, werror.New("a bundle needs a tag or a digest", "Set the tag or the digest.", nil)
	}
	tag := entry.Version
	if entry.Kind == inventory.KindChart {
		tag = chartTag(tag)
	}
	switch entry.Kind {
	case inventory.KindBlueprint:
		return r.addBlueprint(ctx, entry)
	case inventory.KindImage:
		return r.layout.addImage(ctx, entry.Reference, tag, entry.Digest, func(digest string) bool {
			return r.swap.keeps(entry, digest)
		})
	}
	return r.layout.addReference(ctx, entry.Reference, tag, entry.Digest)
}

// record keeps the artifact of entry for the bill of materials, and its new digest for the blueprints.
func (r *build) record(entry inventory.Entry, added Artifact) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recorded[entryKey(entry)] = added
	r.swap.record(added)
}

// addBOM writes the bill of materials with the licenses and the digests that the build recorded.
func (r *build) addBOM(ctx context.Context, tree inventory.SourceTree) error {
	licensed, failed := inventory.ResolveLicenses(tree, r)
	if len(failed) > 0 {
		return errors.Join(failed...)
	}
	resolved, err := inventory.ResolveDigests(licensed, r)
	if err != nil {
		return err
	}
	data, err := inventory.CycloneDX(resolved, "", "")
	if err != nil {
		return err
	}
	data, _ = r.swap.replace(data)
	_, err = r.files.addBytes(ctx, bomName, data, 0o644)
	return err
}

// =============================================================================
// Helpers
// =============================================================================

// finish writes the manifest and returns the summary of the bundle.
func finish(ctx context.Context, files *store, manifest Manifest) (*Summary, error) {
	data, err := marshalManifest(manifest)
	if err != nil {
		return nil, err
	}
	file, err := files.addBytes(ctx, ManifestName, data, 0o644)
	if err != nil {
		return nil, err
	}
	size := file.Size
	for _, listed := range manifest.Files {
		size += listed.Size
	}
	return &Summary{Directory: files.root, Digest: file.Digest, Size: size, Manifest: manifest}, nil
}

// checkDirectory fails when the output directory has a file or a directory that a bundle does not have.
func checkDirectory(output string) error {
	if output == "" || filepath.Clean(output) == "." {
		return werror.New("an air-gapped bundle needs its own directory", "Set --output to a new directory.", nil)
	}
	if _, err := os.Stat(output); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	entries, err := os.ReadDir(output)
	if err != nil {
		return werror.Wrap(err, "failed to read %s", output)
	}
	known := []string{"bin", "boot", "context", layoutDir, bomName, ManifestName}
	for _, entry := range entries {
		if !slices.Contains(known, strings.TrimSuffix(entry.Name(), replacedSuffix)) {
			return unlistedError(output, entry.Name(), 1)
		}
	}
	return nil
}

// checkOlderBundle fails when the bundle in root has an artifact that entries lack, because its files would stay in
// the directory. It uses no network. A boot file with the same path is not an error, because the build replaces it.
// It accepts a damaged bundle.json, because the build writes that file again.
func checkOlderBundle(root string, entries []inventory.Entry) error {
	data, err := os.ReadFile(filepath.Join(root, ManifestName)) // #nosec G304 -- the output directory of the caller
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return werror.Wrap(err, "failed to read %s", ManifestName)
	}
	var older Manifest
	if json.Unmarshal(data, &older) != nil {
		return nil
	}
	names := bootNames(entries)
	for _, artifact := range older.Artifacts {
		kept := slices.ContainsFunc(names, func(name string) bool {
			return name != "" && bootPath(name) == artifact.Path
		})
		if !kept && !slices.ContainsFunc(entries, artifact.matches) {
			return werror.New(
				fmt.Sprintf("%s has an older bundle with the %s %s %s, which this context does not use",
					root, artifact.Kind, artifact.Reference, artifact.Version),
				"Set --output to a new directory, or delete the older bundle.", nil)
		}
	}
	return nil
}

// checkListed fails when the directory has a file whose path is not in listed.
func checkListed(root string, listed map[string]bool) error {
	var extra []string
	err := filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if name == root && errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || entry.IsDir() {
			return err
		}
		relative, err := filepath.Rel(root, name)
		if err == nil && !listed[filepath.ToSlash(relative)] {
			extra = append(extra, filepath.ToSlash(relative))
		}
		return err
	})
	if err != nil {
		return werror.Wrap(err, "failed to read %s", root)
	}
	if len(extra) > 0 {
		return unlistedError(root, extra[0], len(extra))
	}
	return nil
}

// unlistedError returns the error for count files that do not belong to the bundle, with the name of the first one.
func unlistedError(root, name string, count int) error {
	message := fmt.Sprintf("%s has a file that does not belong to this bundle: %s", root, name)
	if count > 1 {
		message = fmt.Sprintf("%s has %d files that do not belong to this bundle, such as %s", root, count, name)
	}
	return werror.New(message, "Set --output to a new directory, or delete the files.", nil)
}

// entryKey returns the key of entry in the recorded artifacts.
func entryKey(entry inventory.Entry) string {
	return strings.Join([]string{string(entry.Kind), entry.Reference, entry.Name, entry.Version, entry.Digest}, "\x00")
}

// cachedDigests returns the digest of each blueprint in tree, by the key of its entry with no digest.
func cachedDigests(tree inventory.SourceTree) map[string]string {
	digests := make(map[string]string)
	for _, source := range tree.Sources {
		maps.Copy(digests, cachedDigests(source))
		entry := source.Entry
		entry.Digest = ""
		digests[entryKey(entry)] = source.Entry.Digest
	}
	return digests
}

// cutUserInfo returns reference without the user name and the password of its URL, and reports whether it has them.
func cutUserInfo(reference string) (string, bool) {
	start := 0
	if i := strings.Index(reference, "://"); i >= 0 {
		start = i + len("://")
	}
	host, _, _ := strings.Cut(reference[start:], "/")
	end := strings.LastIndex(host, "@")
	if end < 0 {
		return reference, false
	}
	return reference[:start] + reference[start+end+1:], true
}

// describeEntry returns the name of entry for an error message. The name has no password.
func describeEntry(entry inventory.Entry) string {
	name, _ := cutUserInfo(entry.Reference)
	if entry.Transport == inventory.TransportHTTP && entry.Kind == inventory.KindChart {
		name = entry.Name + " of " + name
	}
	if entry.Version != "" {
		name += " " + entry.Version
	}
	return name
}
