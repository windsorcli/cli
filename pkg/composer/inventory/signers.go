package inventory

import (
	"path/filepath"
	"strings"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer/signers"
)

// The signers file is the link between the inventory and the signer lists of its blueprints.
// It provides the place of each list, and the check of the lists against the images of the inventory.

// =============================================================================
// Public Methods
// =============================================================================

// CheckSigners compares the images of the inventory with the signer lists, and returns the number of images and
// the number that a list covers. It verifies no signature. It fails when List did not read a source,
// because the list of that source is not available.
func (r *Result) CheckSigners() (images, covered int, err error) {
	if len(r.Unread) > 0 {
		return 0, 0, werror.New("windsor cannot read the signer list of "+strings.Join(r.Unread, ", "),
			"Give each source an oci:// URL, and make sure that windsor can pull it.", nil)
	}
	lists, err := signers.Read(r.Signers)
	if err != nil {
		return 0, 0, err
	}
	repositories := r.imageRepositories()
	covered, err = lists.Check(repositories)
	return len(repositories), covered, err
}

// =============================================================================
// Private Methods
// =============================================================================

// imageRepositories returns each image repository of the inventory once, in the order of the inventory.
// A repository is local when a file of the project names one of its images.
func (r *Result) imageRepositories() []signers.Image {
	var images []signers.Image
	positions := make(map[string]int)
	for _, entry := range r.Inventory.Artifacts {
		if entry.Kind != KindImage {
			continue
		}
		position, found := positions[entry.Reference]
		if !found {
			position = len(images)
			positions[entry.Reference] = position
			images = append(images, signers.Image{Repository: entry.Reference})
		}
		images[position].Local = images[position].Local || entry.Local
	}
	return images
}

// =============================================================================
// Helpers
// =============================================================================

// signerFiles returns the place of the signer list of each root. The first root is the project, which has its
// template in contexts/. The other roots are published artifacts.
func signerFiles(roots []sourceRoot) []signers.File {
	files := make([]signers.File, 0, len(roots))
	for i, root := range roots {
		dir := filepath.Join(root.dir, "_template")
		if i == 0 {
			dir = filepath.Join(root.dir, "contexts", "_template")
		}
		files = append(files, signers.File{Blueprint: root.name, Path: filepath.Join(dir, signers.FileName)})
	}
	return files
}
