// The runs of plan and apply from a directory
// Each run writes one outcome document, also when it fails or a signal stops it.

package directory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	outcomev1 "github.com/windsorcli/cli/api/outcome/v1"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/constants"
	"github.com/windsorcli/cli/pkg/provisioner/kubernetes/client"
	"k8s.io/klog/v2"
)

// =============================================================================
// Constants
// =============================================================================

// maxMessageLength is the longest message in the outcome document, in bytes.
const maxMessageLength = 4096

// maxVersionLength is the longest windsor version in the outcome document.
const maxVersionLength = 64

// versionGaps matches the characters that a version in the outcome document cannot have.
var versionGaps = regexp.MustCompile(`[^0-9A-Za-z.+-]+`)

// =============================================================================
// Types
// =============================================================================

// Options are the files of one run and the writer of its progress.
type Options struct {
	Dir         string
	PlanFile    string
	OutcomeFile string
	Out         io.Writer
}

// engine does one run.
type engine struct {
	options   Options
	mask      *masker
	out       *maskedWriter
	request   *request
	cluster   *cluster
	survey    *survey
	newClient func(kubeconfig string) client.KubernetesClient
	now       func() time.Time
	poll      time.Duration
}

// =============================================================================
// Constructor
// =============================================================================

// newEngine returns the engine of one run.
func newEngine(options Options) *engine {
	if options.Out == nil {
		options.Out = io.Discard
	}
	mask := newMasker()
	return &engine{
		options: options,
		mask:    mask,
		out:     newMaskedWriter(options.Out, mask),
		newClient: func(kubeconfig string) client.KubernetesClient {
			return client.NewDynamicKubernetesClientForFile(kubeconfig)
		},
		now:  time.Now,
		poll: constants.DefaultKustomizationWaitPollInterval,
	}
}

// =============================================================================
// Public Methods
// =============================================================================

// Plan plans the input directory and writes the outcome document. It returns an error when the plan
// fails. It writes that error to the progress first.
func Plan(ctx context.Context, options Options) error {
	return start(options).run(ctx, outcomev1.CommandPlan)
}

// Apply applies the input directory when the plan file still agrees with the cluster, and writes the
// outcome document. It returns an error when the apply fails. It writes that error to the progress first.
func Apply(ctx context.Context, options Options) error {
	return start(options).run(ctx, outcomev1.CommandApply)
}

// =============================================================================
// Private Methods
// =============================================================================

// run does one command and writes its document.
func (e *engine) run(ctx context.Context, command string) error {
	if err := e.removeOldOutcome(); err != nil {
		_, _ = fmt.Fprintf(e.out, "windsor: %s\n", err)
		return err
	}
	document := &outcomev1.Document{
		SchemaVersion:  outcomev1.SchemaVersion,
		Command:        command,
		WindsorVersion: outcomeVersion(constants.Version, moduleVersion()),
		StartedAt:      e.now().UTC().Format(time.RFC3339),
	}
	failed := e.work(ctx, command)
	if failed != nil && ctx.Err() != nil && stopExplains(failed.class) {
		failed = fail(outcomev1.ClassStopped, stoppedMessage)
	}
	if err := e.fill(document); err != nil && failed == nil {
		failed = asFailure(err)
	}
	e.finish(document, failed)
	if failed != nil {
		_, _ = fmt.Fprintf(e.out, "windsor: %s: %s\n", failed.class, document.Error.Message)
	}
	_ = e.out.Flush()
	if err := writeDocument(e.options.OutcomeFile, document); err != nil {
		err = werror.Errorf("windsor cannot write the outcome file: %w", err)
		_, _ = fmt.Fprintf(e.out, "windsor: %s\n", err)
		return err
	}
	if failed != nil {
		return werror.Errorf("%s", document.Error.Message)
	}
	return nil
}

// work reads the input and does the command. It turns a panic into a failure, so the run still writes
// its document.
func (e *engine) work(ctx context.Context, command string) (failed *failure) {
	defer func() {
		if cause := recover(); cause != nil {
			failed = fail(outcomev1.ClassInternal, "windsor stopped because of an internal error: %v", cause)
			_, _ = e.out.Write(debug.Stack())
		}
	}()
	e.request, failed = readRequest(e.options.Dir, e.mask)
	if failed != nil {
		return failed
	}
	var approved *outcomev1.Document
	if command == outcomev1.CommandApply {
		if approved, failed = e.readPlan(); failed != nil {
			return failed
		}
	}
	e.cluster = newCluster(e.newClient(e.request.kubeconfig))
	if command == outcomev1.CommandApply {
		return e.apply(ctx, approved)
	}
	e.survey, failed = e.plan(ctx)
	return failed
}

// fill copies the results of the run into the document. An apply has the plan fields only after its
// checks pass, and then it has all of them.
func (e *engine) fill(document *outcomev1.Document) error {
	applies := document.Command == outcomev1.CommandApply
	if applies {
		changed := e.cluster != nil && e.cluster.client.wrote.Load()
		document.ClusterChanged = &changed
	}
	if e.request == nil || (applies && e.survey == nil) {
		return nil
	}
	document.Context = &outcomev1.Context{Name: e.request.input.Context.Name, ID: e.request.input.Context.ID}
	document.InputDigest = e.request.digest
	document.Sources = e.request.outcomeSources()
	if e.survey == nil {
		return nil
	}
	return e.survey.fill(document)
}

// finish sets the result and the finish time, and masks each text that comes from the cluster or an error.
func (e *engine) finish(document *outcomev1.Document, failed *failure) {
	document.Result = outcomev1.ResultSucceeded
	if failed != nil {
		document.Result = outcomev1.ResultFailed
		document.Error = &outcomev1.Error{
			Class:     failed.class,
			Message:   e.message(failed.message),
			Retryable: outcomev1.Retryable(failed.class),
			Object:    failed.object,
		}
	}
	for i := range document.Kustomizations {
		if health := document.Kustomizations[i].Health; health != nil {
			health.Reason, health.Message = e.mask.text(health.Reason), e.message(health.Message)
		}
	}
	document.FinishedAt = e.now().UTC().Format(time.RFC3339)
}

// message masks a message and limits its length.
func (e *engine) message(text string) string {
	text = e.mask.text(text)
	if len(text) <= maxMessageLength {
		return text
	}
	cut := maxMessageLength
	for !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut]
}

// progress writes one line for a person.
func (e *engine) progress(format string, args ...any) {
	_, _ = fmt.Fprintf(e.out, format+"\n", args...)
}

// warn writes one warning for a person.
func (e *engine) warn(format string, args ...any) {
	e.progress("Warning: "+format, args...)
}

// warnForce names the Kustomizations that Flux applies with force.
func (e *engine) warnForce(names []string) {
	if len(names) > 0 {
		e.warn(
			"Flux can delete and create the objects of these Kustomizations again, because they use force: %s",
			strings.Join(names, ", "),
		)
	}
}

// removeOldOutcome deletes the outcome of an earlier run. It refuses a path that is a file of the
// input, or that is not a regular file.
func (e *engine) removeOldOutcome() error {
	info, err := os.Stat(e.options.OutcomeFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return werror.Errorf("windsor cannot use the outcome file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return werror.Errorf("the outcome path %s is not a file", e.options.OutcomeFile)
	}
	inputs := []string{
		filepath.Join(e.options.Dir, outcomev1.InputFile),
		filepath.Join(e.options.Dir, outcomev1.SecretsFile),
		filepath.Join(e.options.Dir, outcomev1.KubeconfigFile),
	}
	if e.options.PlanFile != "" {
		inputs = append(inputs, e.options.PlanFile)
	}
	for _, input := range inputs {
		if other, err := os.Stat(input); err == nil && os.SameFile(info, other) {
			return werror.Errorf("the outcome file %s is also an input of the run", e.options.OutcomeFile)
		}
	}
	if err := os.Remove(e.options.OutcomeFile); err != nil {
		return werror.Errorf("windsor cannot delete the old outcome file: %w", err)
	}
	return nil
}

// =============================================================================
// Helpers
// =============================================================================

// stopExplains reports whether a stop signal can be the cause of a failure of the class.
func stopExplains(class string) bool {
	return slices.Contains(
		[]string{outcomev1.ClassInternal, outcomev1.ClassClusterUnavailable, outcomev1.ClassRegistryUnavailable},
		class,
	)
}

// writeDocument writes the document to a temporary file in the same folder and renames it, so a reader
// never sees a part of it. Only the user can read the file.
func writeDocument(path string, document *outcomev1.Document) (err error) {
	data, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".outcome-")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = file.Close()
			_ = os.Remove(file.Name())
		}
	}()
	if _, err = file.Write(append(data, '\n')); err != nil {
		return err
	}
	if err = file.Sync(); err != nil {
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

// start returns the engine of one run and sends the log lines of the Kubernetes client through its mask.
func start(options Options) *engine {
	e := newEngine(options)
	klog.SetSlogLogger(slog.New(slog.NewTextHandler(e.out, nil)))
	return e
}

// moduleVersion returns the version that "go install" recorded in the binary.
func moduleVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		return info.Main.Version
	}
	return ""
}

// outcomeVersion returns the version of the release. A binary without one uses the module version.
func outcomeVersion(release, module string) string {
	version := release
	if version == "" || version == "dev" {
		version = module
	}
	version = strings.TrimLeft(versionGaps.ReplaceAllString(version, "-"), ".+-")
	if version == "" || version == "devel-" {
		return "dev"
	}
	return version[:min(len(version), maxVersionLength)]
}
