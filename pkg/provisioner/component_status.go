// The component_status file reads the readiness of each blueprint component from the cluster.
// It adds the CRD layers that apply adds, and gives the read a time limit.
// It removes sensitive values and control characters from the messages of the cluster.

package provisioner

import (
	"cmp"
	"context"
	"encoding/base64"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/provisioner/kubernetes"
	"github.com/windsorcli/cli/pkg/runtime/config"
)

// =============================================================================
// Constants
// =============================================================================

// componentMessageLimit is the maximum length of a status message, in bytes.
const componentMessageLimit = 512

// componentSensitiveValueMinLength is the shortest sensitive value that the command hides.
// A shorter value would also match ordinary words of a message.
const componentSensitiveValueMinLength = 4

// =============================================================================
// Public Methods
// =============================================================================

// ComponentStatuses returns the status of each flux component of the blueprint, CRD layers
// included. It only reads the cluster. It returns an error when the cluster does not answer before
// ctx ends. Each reason and message is one line without control characters, a message is at most
// 512 bytes. A marker replaces the sensitive values of the context and of the facets, and the secrets
// that the shell holds.
func (i *Provisioner) ComponentStatuses(ctx context.Context, bp *blueprintv1alpha1.Blueprint) ([]kubernetes.ComponentStatus, error) {
	if bp == nil {
		return nil, fmt.Errorf("blueprint not provided")
	}
	if i.KubernetesManager == nil {
		return nil, fmt.Errorf("kubernetes manager not configured")
	}
	hidden, err := i.sensitiveForms()
	if err != nil {
		return nil, err
	}
	kustomizations := withCrdLayer(bp).AllKustomizations()

	type result struct {
		statuses []kubernetes.ComponentStatus
		err      error
	}
	done := make(chan result, 1)
	go func() {
		statuses, err := i.KubernetesManager.GetComponentStatuses(kustomizations)
		done <- result{statuses, err}
	}()

	var read result
	select {
	case <-ctx.Done():
		read.err = ctx.Err()
	case read = <-done:
	}
	if read.err != nil {
		return nil, werror.New("cannot read the cluster of this context", "Check that the cluster runs and that this computer can reach it.", read.err)
	}

	for n := range read.statuses {
		read.statuses[n].Reason = i.cleanStatusText(read.statuses[n].Reason, hidden)
		read.statuses[n].Message = i.cleanStatusText(read.statuses[n].Message, hidden)
	}
	return read.statuses, nil
}

// =============================================================================
// Private Methods
// =============================================================================

// sensitiveForms returns each sensitive value of the context and of the composed facet scope, as it is,
// on one line and as base64, longest first. It returns an error when it cannot read the values, so that
// no message prints unfiltered.
func (i *Provisioner) sensitiveForms() ([]string, error) {
	paths := i.configHandler.GetSensitivePaths()
	if len(paths) == 0 {
		return nil, nil
	}
	values, err := i.configHandler.GetContextValues()
	if err != nil {
		return nil, werror.Wrap(err, "failed to get context values")
	}
	var forms []string
	sensitive := append(config.SensitiveValues(values, paths), config.SensitiveValues(i.blueprintHandler.GetConfigScope(), paths)...)
	for _, value := range sensitive {
		if len(value) < componentSensitiveValueMinLength {
			continue
		}
		forms = append(forms, value, strings.Join(strings.Fields(value), " "), base64.StdEncoding.EncodeToString([]byte(value)))
	}
	slices.SortFunc(forms, func(a, b string) int { return cmp.Or(len(b)-len(a), strings.Compare(a, b)) })
	return slices.Compact(forms), nil
}

// cleanStatusText puts text on one line, removes control and format characters, replaces each
// hidden value and each shell secret with the redaction marker and cuts the result to
// componentMessageLimit bytes. It redacts before and after it changes the whitespace, because a
// multi-line secret matches only the first text and a split secret matches only the second.
func (i *Provisioner) cleanStatusText(text string, hidden []string) string {
	text = i.redactStatusText(text, hidden)
	text = strings.Join(strings.Fields(text), " ")
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, text)
	text = i.redactStatusText(text, hidden)
	if len(text) <= componentMessageLimit {
		return text
	}
	cut := componentMessageLimit - len("...")
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + "..."
}

// redactStatusText replaces each hidden value, then each shell secret, with the redaction marker.
func (i *Provisioner) redactStatusText(text string, hidden []string) string {
	for _, value := range hidden {
		text = strings.ReplaceAll(text, value, config.SensitiveRedactionMarker)
	}
	if scrubbed := i.shell.ScrubSecrets(text); scrubbed != text {
		text = strings.ReplaceAll(scrubbed, "********", config.SensitiveRedactionMarker)
	}
	return text
}
