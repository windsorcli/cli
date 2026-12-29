package airgap

import (
	"cmp"
	"context"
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
	"golang.org/x/sync/errgroup"

	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer/inventory"
	"github.com/windsorcli/cli/pkg/composer/signers"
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
// TrustedRoot returns the certificate authorities and the logs for the signatures of image publishers.
type Builder struct {
	Version     string
	ReleaseURL  string
	Now         func() time.Time
	HostArch    string
	TrustedRoot signers.TrustedRoot
	runtime     *runtime.Runtime
}

// Options sets where and how Build writes a bundle. Split is the largest size of one archive part in bytes,
// and zero writes one archive file. Arch is amd64, arm64 or AllArchitectures, and empty uses the default.
// Signer signs the bundle, and a bundle with no Signer has no signature. AllowUnverified accepts images with no
// signature by the expected signer, and the manifest records them.
type Options struct {
	Output          string
	Binaries        string
	Archive         bool
	Split           int64
	Arch            string
	Signer          *Signer
	AllowUnverified bool
}

// Summary describes a finished bundle. Key is the fingerprint of the key that signed it, and Sheet is the name of
// its trust sheet. Both are empty when the bundle has no signature. Warnings has a text for each unverified image,
// and one for the files of an older build that are still next to the bundle.
type Summary struct {
	Directory string
	Digest    string
	Size      int64
	Manifest  Manifest
	Archives  []string
	Key       string
	Sheet     string
	Warnings  []string
}

// build holds the parts that one run of Build shares. The recorded map has the artifact of each entry, by key.
type build struct {
	files    *store
	remote   *remoteSource
	layout   *layout
	charts   *inventory.RegistryDigests
	upstream *upstream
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
		Version: constants.Version, ReleaseURL: DefaultReleaseURL, Now: time.Now, HostArch: goruntime.GOARCH,
		TrustedRoot: signers.PublicRoot, runtime: rt,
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
		if err := checkArchive(filepath.Clean(options.Output)); err != nil {
			return err
		}
	}
	if options.Signer == nil {
		return nil
	}
	root, err := filepath.Abs(options.Output)
	if err != nil {
		return werror.Wrap(err, "failed to find %s", options.Output)
	}
	return checkTrustSheet(root)
}

// Build writes the bundle for the artifacts of result to the output directory, and signs it when options has a signer.
// A file that is already there with the correct digest stays, so a second build copies only changes.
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
	run, err := b.start(root, result, options)
	if err != nil {
		return nil, err
	}
	summary, err := b.write(ctx, run, result, options)
	if err != nil {
		dropErr := run.files.dropCreated(SignatureName, PublicKeyName, ManifestName)
		if undoErr := errors.Join(dropErr, run.files.restoreReplaced()); undoErr != nil {
			return nil, errors.Join(err, undoErr)
		}
		return nil, err
	}
	for _, text := range summary.Manifest.unverified(maxRefusalLength) {
		summary.Warnings = append(summary.Warnings, "--allow-unverified accepted "+text)
	}
	summary.Warnings = append(summary.Warnings, olderFiles(root, options)...)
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

// String returns the contents, the results of the image signature checks, the size, the digest and the key
// of the bundle, and the name of each file that the build wrote outside of it. It names the images that no signer
// list has, up to maxNamedImages. For a bundle with no signature, it says how the site can check the files.
func (s *Summary) String() string {
	var text strings.Builder
	fmt.Fprintf(&text, "Contents    %s\n", strings.Join(s.Manifest.contents(), ", "))
	if counts := s.Manifest.signatures(); len(counts) > 0 {
		fmt.Fprintf(&text, "Images      %s\n", strings.Join(counts, ", "))
	}
	writeRows(&text, "No signer", s.Manifest.unlisted())
	fmt.Fprintf(&text, "Size        %s\n", humanize.Bytes(uint64(max(s.Size, 0))))
	fmt.Fprintf(&text, "Digest      %s\n", s.Digest)
	if s.Key == "" {
		text.WriteString("Signature   none, because --key is not set. The bundle does not prove who built it.\n")
		text.WriteString("            To check its files at the site, run windsor bundle inspect with --allow-unsigned.\n")
		text.WriteString("            Send the digest to the site by a different path than the disk.\n")
	} else {
		fmt.Fprintf(&text, "Key         %s\n", s.Key)
		fmt.Fprintf(&text, "Trust sheet %s\n", s.Sheet)
	}
	fmt.Fprintf(&text, "Directory   %s\n", s.Directory)
	for _, name := range s.Archives {
		fmt.Fprintf(&text, "Archive     %s\n", name)
	}
	return text.String()
}

// =============================================================================
// Private Methods
// =============================================================================

// start prepares the parts of a build that writes the artifacts of result to root.
func (b *Builder) start(root string, result *inventory.Result, options Options) (*build, error) {
	mirrors, err := config.NewMirrors(b.runtime.ConfigHandler.GetHeader().Registries)
	if err != nil {
		return nil, werror.Wrap(err, "failed to read the registries of the context")
	}
	architecture, err := b.Architecture(options)
	if err != nil {
		return nil, err
	}
	files, remote := newStore(root), newRemoteSource(mirrors)
	upstream, err := newUpstream(remote, result, b.TrustedRoot)
	if err != nil {
		return nil, err
	}
	return &build{
		files: files, remote: remote, layout: newLayout(files, remote, architecture.Name),
		charts:   inventory.NewRegistryDigests(),
		upstream: upstream,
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
	if !options.AllowUnverified {
		if err := (Manifest{Artifacts: artifacts}).checkUnverified(); err != nil {
			return nil, err
		}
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
	return finish(ctx, run.files, manifest, options.Signer)
}

// checkUnlisted fails when the directory has a file that this build does not list, such as a layer of an older
// build. It removes the new files when it fails, so an older bundle in the directory stays complete.
func (b *Builder) checkUnlisted(files *store) error {
	names, err := b.contextFiles()
	if err != nil {
		return err
	}
	listed := map[string]bool{
		ManifestName: true, SignatureName: true, PublicKeyName: true, bomName: true, layoutIndex: true, layoutVersion: true,
	}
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

// addArtifact copies one entry to oci/, or to boot/ under bootName when it is a file. It checks the signature
// of an image against the digest in the source registry, because the publisher signed that one.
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
		added, err := r.layout.addImage(ctx, entry.Reference, tag, entry.Digest, func(digest string) bool {
			return r.swap.keeps(entry, digest)
		})
		if err != nil {
			return added, err
		}
		added.Signature, err = r.upstream.check(ctx, entry.Reference, added.sourceDigest())
		return added, err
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

// finish writes the manifest, and its signature when signer is set, and returns the summary of the bundle.
// It signs before it changes a file, so a signer that fails leaves an older bundle as it was. It takes the older
// signature away before it writes the manifest, so the directory never has a signature of another manifest.
func finish(ctx context.Context, files *store, manifest Manifest, signer *Signer) (*Summary, error) {
	data, err := marshalManifest(manifest)
	if err != nil {
		return nil, err
	}
	var signed []byte
	if signer != nil {
		if signed, err = signer.signFile(ctx, data); err != nil {
			return nil, err
		}
	}
	for _, name := range []string{SignatureName, PublicKeyName} {
		if err := files.retire(name); err != nil {
			return nil, err
		}
	}
	file, err := files.addBytes(ctx, ManifestName, data, 0o644)
	if err != nil {
		return nil, err
	}
	summary := &Summary{Directory: files.root, Digest: file.Digest, Manifest: manifest}
	if signer != nil {
		if _, err := files.addBytes(ctx, PublicKeyName, signer.key.pem, 0o644); err != nil {
			return nil, err
		}
		if _, err := files.addBytes(ctx, SignatureName, signed, 0o644); err != nil {
			return nil, err
		}
		summary.Key = signer.Fingerprint()
		if summary.Sheet, err = writeTrustSheet(summary); err != nil {
			return nil, err
		}
	}
	for _, added := range files.list() {
		summary.Size += added.Size
	}
	return summary, nil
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
	known := []string{"bin", "boot", "context", layoutDir, bomName, ManifestName, SignatureName, PublicKeyName}
	for _, entry := range entries {
		if !slices.Contains(known, strings.TrimSuffix(entry.Name(), replacedSuffix)) {
			return unlistedError(output, entry.Name(), 1)
		}
	}
	return nil
}

// olderFiles returns a warning for each kind of file next to root that a build with options does not write.
// A person could send such a file with the new bundle. A file that windsor cannot read gives no warning.
func olderFiles(root string, options Options) []string {
	var warnings []string
	if archives, err := olderArchives(root); err == nil && len(archives) > 0 && !options.Archive {
		name := archives[0]
		if more := len(archives) - 1; more > 0 {
			name += fmt.Sprintf(" and %d more", more)
		}
		warnings = append(warnings, "this build did not write "+name+". Do not send an older archive with the new bundle.")
	}
	sheet := filepath.Join(filepath.Dir(root), trustSheetName)
	if own, err := isSheetOf(root, sheet); err == nil && own && options.Signer == nil {
		warnings = append(
			warnings,
			"this build did not write "+sheet+", because --key is not set. "+
				"Do not send an older trust sheet with the new bundle.",
		)
	}
	return warnings
}

// checkOlderBundle fails when the bundle in root has an artifact that entries lack, because its files would stay in
// the directory. It uses no network. A boot file with the same path is not an error, because the build replaces it.
// It accepts a damaged bundle.json, because the build writes that file again.
func checkOlderBundle(root string, entries []inventory.Entry) error {
	data, err := readStart(filepath.Join(root, ManifestName), maxManifestSize+1)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return werror.Wrap(err, "failed to read %s", ManifestName)
	}
	older, err := decodeManifest(data)
	if err != nil {
		return nil
	}
	names := bootNames(entries)
	for _, artifact := range older.Artifacts {
		kept := slices.ContainsFunc(names, func(name string) bool {
			return name != "" && bootPath(name) == artifact.Path
		})
		if !kept && !slices.ContainsFunc(entries, artifact.matches) {
			return werror.New(
				fmt.Sprintf("%s has an older bundle with the %s, which this context does not use", root,
					printable(strings.TrimSpace(strings.Join(
						[]string{string(artifact.Kind), artifact.Reference, artifact.Version}, " ")))),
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
	name = printable(name)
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
