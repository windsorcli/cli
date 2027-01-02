// The container runtime for platform docker. Terraform or compose create the containers, so this only
// checks the daemon before an apply and cleans up the context's resources on the way down. It talks to
// whatever Docker daemon is configured, with or without a VM.

package virt

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"strings"

	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/pkg/runtime"
)

// =============================================================================
// Constants
// =============================================================================

// WindsorNetworkPrefix plus the context name is the context's Docker network, e.g. windsor-local.
const WindsorNetworkPrefix = "windsor-"

// DockerComposeProjectPrefix plus the context name is the context's compose project label value.
const DockerComposeProjectPrefix = "workstation-windsor-"

// dockerProjectLabel is the label compose puts on resources to name the owning project.
const dockerProjectLabel = "com.docker.compose.project"

// talosVolumePattern matches Talos node volumes like controlplane_1_var, which carry no context name.
var talosVolumePattern = regexp.MustCompile(`^(controlplane|worker)_[0-9]+_`)

// =============================================================================
// Types
// =============================================================================

// DockerVirt is the ContainerRuntime backed by a Docker daemon.
type DockerVirt struct {
	*BaseVirt
}

// =============================================================================
// Constructor
// =============================================================================

// NewDockerVirt returns a DockerVirt for rt. It panics if rt is nil or incomplete.
func NewDockerVirt(rt *runtime.Runtime) *DockerVirt {
	if rt == nil {
		panic("runtime is required")
	}
	return &DockerVirt{
		BaseVirt: NewBaseVirt(rt),
	}
}

// =============================================================================
// Public Methods
// =============================================================================

// Up starts nothing. It fails if the Docker daemon doesn't answer, or if Talos volumes or a network
// that this context would reuse belong to another project.
func (v *DockerVirt) Up(ctx context.Context) error {
	if _, err := v.shell.ExecSilent("docker", "version", "--format", "{{.Server.Version}}"); err != nil {
		return fmt.Errorf("Docker isn't running%s. Start Docker and run windsor up again", v.daemonEndpointHint())
	}
	return v.checkForeignResources()
}

// WriteConfig does nothing, since there's no config to generate for Docker.
func (v *DockerVirt) WriteConfig() error {
	return nil
}

// AnnotateApplyError adds a recovery hint to a failed workstation/docker apply when the context's
// network exists. It only suggests the fix, since Terraform may own the network. Other errors come
// back unchanged.
func (v *DockerVirt) AnnotateApplyError(err error) error {
	if err == nil || !strings.Contains(err.Error(), "terraform apply for workstation/docker") {
		return err
	}
	netName := WindsorNetworkPrefix + v.configHandler.GetContext()
	out, listErr := v.shell.ExecSilent("docker", "network", "ls", "--format", "{{.Name}}")
	if listErr != nil {
		return err
	}
	for _, name := range strings.Split(strings.TrimSpace(out), "\n") {
		if strings.TrimSpace(name) == netName {
			return fmt.Errorf("%w\nThe Docker network %s exists. If a failed run left it behind, run windsor down, then run windsor up again", err, netName)
		}
	}
	return err
}

// Down removes the context's containers and volumes by compose project label, and its network by
// name. It always returns nil, and only failures to list are warned about. It does nothing if
// DOCKER_HOST points at a missing unix socket.
func (v *DockerVirt) Down(ctx context.Context) error {
	if v.daemonSocketMissing() {
		return nil
	}
	return presenter.Track(ctx, "runtime:docker", "Cleaning up Docker resources", func(ctx context.Context) error {
		contextName := v.configHandler.GetContext()
		projectLabelValue := DockerComposeProjectPrefix + contextName
		netName := WindsorNetworkPrefix + contextName

		v.cleanProjectContainers(ctx, projectLabelValue)
		v.removeVolumes(ctx, projectLabelValue)
		v.removeNetworkIfExists(ctx, netName)
		return nil
	})
}

// =============================================================================
// Private Methods
// =============================================================================

// checkForeignResources fails if a Talos volume or the context's network has another project label,
// or none. Docker would silently reuse it by name, along with its state. If listing fails the check
// passes, and the apply surfaces the real problem.
func (v *DockerVirt) checkForeignResources() error {
	contextName := v.configHandler.GetContext()
	projectLabelValue := DockerComposeProjectPrefix + contextName
	netName := WindsorNetworkPrefix + contextName

	var found []string
	var removals []string
	volumeRows, err := v.listWithProjects("volume")
	if err != nil {
		return nil
	}
	for _, row := range volumeRows {
		if talosVolumePattern.MatchString(row[0]) && row[1] != projectLabelValue {
			found = append(found, describeForeign("volume", row[0], row[1]))
			removals = append(removals, "docker volume rm "+row[0])
		}
	}
	networkRows, err := v.listWithProjects("network")
	if err != nil {
		return nil
	}
	for _, row := range networkRows {
		if row[0] == netName && row[1] != projectLabelValue {
			found = append(found, describeForeign("network", row[0], row[1]))
			removals = append(removals, "docker network rm "+row[0])
		}
	}
	if len(found) == 0 {
		return nil
	}
	return fmt.Errorf("Another project owns Docker resources that windsor up would reuse:\n  %s\nRun windsor down in the project that owns them, or remove them:\n  %s",
		strings.Join(found, "\n  "), strings.Join(removals, "\n  "))
}

// listWithProjects returns {name, compose project} pairs for "volume" or "network". The project is
// empty for unlabeled resources.
func (v *DockerVirt) listWithProjects(kind string) ([][2]string, error) {
	out, err := v.shell.ExecSilent("docker", kind, "ls", "--format", `{{.Name}}|{{.Label "`+dockerProjectLabel+`"}}`)
	if err != nil {
		return nil, err
	}
	var rows [][2]string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		name, project, ok := strings.Cut(strings.TrimSpace(line), "|")
		if !ok {
			continue
		}
		rows = append(rows, [2]string{name, project})
	}
	return rows, nil
}

// describeForeign formats one foreign resource and its owner for the error message.
func describeForeign(kind, name, project string) string {
	if project == "" {
		return fmt.Sprintf("%s %s (no project label)", kind, name)
	}
	return fmt.Sprintf("%s %s (project %s)", kind, name, project)
}

// daemonSocketMissing reports whether DOCKER_HOST is a unix socket that's gone. Anything less certain
// is false so cleanup still runs, and the docker context isn't consulted.
func (v *DockerVirt) daemonSocketMissing() bool {
	path, ok := strings.CutPrefix(v.shims.Getenv("DOCKER_HOST"), "unix://")
	if !ok || path == "" {
		return false
	}
	_, err := v.shims.Stat(path)
	return errors.Is(err, fs.ErrNotExist)
}

// daemonEndpointHint returns " (<endpoint>)" for error messages, from DOCKER_HOST or else the current
// docker context. It's empty if neither gives one.
func (v *DockerVirt) daemonEndpointHint() string {
	host := strings.TrimSpace(v.shims.Getenv("DOCKER_HOST"))
	if host == "" {
		out, err := v.shell.ExecSilent("docker", "context", "inspect", "--format", "{{.Endpoints.docker.Host}}")
		if err == nil {
			host = strings.TrimSpace(out)
		}
	}
	if host == "" {
		return ""
	}
	return " (" + host + ")"
}

// cleanProjectContainers stops and force-removes the project's containers, including never started
// ones, along with their anonymous volumes. Per-container errors are ignored.
func (v *DockerVirt) cleanProjectContainers(ctx context.Context, projectLabelValue string) {
	out, err := v.shell.ExecSilent("docker", "ps", "-a", "-q", "--filter", "label=com.docker.compose.project="+projectLabelValue)
	if err != nil {
		presenter.Warn(ctx, fmt.Sprintf("could not list containers for project %s: %v", projectLabelValue, err))
		return
	}
	ids := strings.Fields(strings.TrimSpace(out))
	for _, id := range ids {
		if id == "" {
			continue
		}
		_, _ = v.shell.ExecSilent("docker", "stop", id)
		_, _ = v.shell.ExecSilent("docker", "rm", "-f", "-v", id)
	}
}

// removeVolumes removes the project's labeled volumes. A volume that can't be removed is skipped
// silently.
func (v *DockerVirt) removeVolumes(ctx context.Context, projectLabelValue string) {
	out, err := v.shell.ExecSilent("docker", "volume", "ls", "-q", "--filter", "label=com.docker.compose.project="+projectLabelValue)
	if err != nil {
		presenter.Warn(ctx, fmt.Sprintf("could not list volumes for project %s: %v", projectLabelValue, err))
		return
	}
	for _, name := range strings.Fields(strings.TrimSpace(out)) {
		if name == "" {
			continue
		}
		_, _ = v.shell.ExecSilent("docker", "volume", "rm", name)
	}
}

// removeNetworkIfExists removes the network called netName, whatever its labels. A failed removal is
// ignored.
func (v *DockerVirt) removeNetworkIfExists(ctx context.Context, netName string) {
	out, err := v.shell.ExecSilent("docker", "network", "ls", "--format", "{{.Name}}")
	if err != nil {
		presenter.Warn(ctx, fmt.Sprintf("could not list Docker networks: %v", err))
		return
	}
	for _, name := range strings.Split(strings.TrimSpace(out), "\n") {
		if strings.TrimSpace(name) == netName {
			_, _ = v.shell.ExecSilent("docker", "network", "rm", netName)
			return
		}
	}
}

// =============================================================================
// Interface Compliance
// =============================================================================

// Compile-time interface check.
var _ ContainerRuntime = (*DockerVirt)(nil)
