// The AirGapBuild is an air gap bundle that is ready to save.
// PrepareAirGapBundle makes it, and that is the only way to get one. The steps have a fixed order: the composer must
// select the original registries before composition, or a blueprint can come from a mirror.

package project

import (
	"context"
	"strings"

	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/pkg/composer"
	"github.com/windsorcli/cli/pkg/composer/airgap"
	"github.com/windsorcli/cli/pkg/composer/inventory"
)

// =============================================================================
// Types
// =============================================================================

// AirGapBuild holds the artifacts, the directory, and the CPU type of a bundle that Save writes.
type AirGapBuild struct {
	composer  *composer.Composer
	artifacts *inventory.Result
	directory string
	choice    airgap.Choice
}

// =============================================================================
// Public Methods
// =============================================================================

// PrepareAirGapBundle checks directory, selects the CPU type, and lists the artifacts of the context.
// architecture is the value of --arch, or empty for the default of the platform. It reports the CPU type before the
// first download. It cannot stop early, because composition takes no context, so ctx only carries the presenter.
func (p *Project) PrepareAirGapBundle(ctx context.Context, directory, architecture string) (*AirGapBuild, error) {
	for _, notice := range p.Composer.UseOriginalRegistries() {
		if warning, ok := strings.CutPrefix(notice, "warning: "); ok {
			presenter.Warn(ctx, warning)
			continue
		}
		presenter.Message(ctx, notice)
	}
	if err := airgap.CheckBundleDirectory(directory); err != nil {
		return nil, err
	}
	choice, err := p.Composer.ChooseArchitecture(architecture)
	if err != nil {
		return nil, err
	}
	presenter.Message(ctx, "Building the bundle for "+strings.Join(choice.Architectures(), " and ")+", "+choice.Reason+".")

	artifacts, err := p.ListArtifacts(inventory.Options{NoDestinations: true})
	if err != nil {
		return nil, err
	}
	for _, warning := range artifacts.Warnings {
		presenter.Warn(ctx, warning)
	}
	return &AirGapBuild{composer: p.Composer, artifacts: artifacts, directory: directory, choice: choice}, nil
}

// Save downloads the artifacts and writes the bundle. When ctx ends or a step fails, it removes what it wrote.
// It reports each image that keeps every CPU type because a chart pins it, because that image makes the bundle larger.
func (b *AirGapBuild) Save(ctx context.Context) (*airgap.Bundle, error) {
	var bundle *airgap.Bundle
	err := presenter.Track(ctx, "bundle:save", "Saving the artifacts", func(ctx context.Context) error {
		var err error
		bundle, err = b.composer.BundleAirGap(ctx, b.artifacts, b.directory, b.choice)
		return err
	})
	if err != nil {
		return nil, err
	}
	for _, artifact := range bundle.Artifacts {
		if note := artifact.Note(); note != "" {
			presenter.Message(ctx, note)
		}
	}
	return bundle, nil
}
