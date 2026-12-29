// The failures of a run from a directory
// They carry the error class of the outcome document.
// The errors of the API server and of a registry map to those classes.

package directory

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"strings"

	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"

	outcomev1 "github.com/windsorcli/cli/api/outcome/v1"
)

// =============================================================================
// Constants
// =============================================================================

// stoppedMessage is the message of a run that a signal stopped.
const stoppedMessage = "windsor received a signal and stopped."

// =============================================================================
// Types
// =============================================================================

// failure is an error with the class and the object that the outcome document reports.
type failure struct {
	class   string
	message string
	object  *outcomev1.Object
	cause   error
}

// =============================================================================
// Public Methods
// =============================================================================

// Error returns the message of the failure.
func (f *failure) Error() string {
	return f.message
}

// =============================================================================
// Helpers
// =============================================================================

// fail builds a failure of the given class.
func fail(class, format string, args ...any) *failure {
	return &failure{class: class, message: fmt.Sprintf(format, args...)}
}

// on sets the object that the failure is about.
func (f *failure) on(object outcomev1.Object) *failure {
	f.object = &object
	return f
}

// asFailure returns the failure in err. An error without a class gets the class Internal.
func asFailure(err error) *failure {
	if found, ok := errors.AsType[*failure](err); ok {
		return found
	}
	if errors.Is(err, context.Canceled) {
		return fail(outcomev1.ClassStopped, stoppedMessage)
	}
	return fail(outcomev1.ClassInternal, "%s", oneLine(err))
}

// readFailure classifies an error of a read from the API server.
func readFailure(err error, object outcomev1.Object) *failure {
	if errors.Is(err, context.Canceled) {
		return fail(outcomev1.ClassStopped, stoppedMessage)
	}
	name := objectText(object)
	switch {
	case apierrors.IsUnauthorized(err), apierrors.IsForbidden(err):
		return fail(
			outcomev1.ClassClusterForbidden,
			"The API server does not permit windsor to read %s: %s",
			name,
			oneLine(err),
		).on(object)
	case isUnavailable(err):
		return fail(outcomev1.ClassClusterUnavailable, "The API server did not answer the read of %s: %s", name, oneLine(err))
	}
	return fail(outcomev1.ClassInternal, "windsor cannot read %s: %s", name, oneLine(err)).on(object)
}

// writeFailure classifies an error of a write to the API server. The API server says "cannot" when
// the account has no right to the verb. Each other refusal comes from admission or validation.
func writeFailure(err error, object outcomev1.Object) *failure {
	if errors.Is(err, context.Canceled) {
		return fail(outcomev1.ClassStopped, stoppedMessage)
	}
	name := objectText(object)
	switch {
	case apierrors.IsUnauthorized(err), apierrors.IsForbidden(err) && strings.Contains(err.Error(), " cannot "):
		return fail(
			outcomev1.ClassClusterForbidden,
			"The API server does not permit windsor to write %s: %s",
			name,
			oneLine(err),
		).on(object)
	case isUnavailable(err):
		return fail(
			outcomev1.ClassClusterUnavailable,
			"The API server did not answer the write of %s: %s",
			name,
			oneLine(err),
		).on(object)
	}
	return fail(outcomev1.ClassWriteRefused, "The API server refused the write of %s: %s", name, oneLine(err)).on(object)
}

// registryFailure classifies an error of a pull from a registry.
func registryFailure(err error, source string) *failure {
	if errors.Is(err, context.Canceled) {
		return fail(outcomev1.ClassStopped, stoppedMessage)
	}
	if errors.Is(err, errPlainHTTP) {
		return fail(outcomev1.ClassRegistryDenied, "windsor cannot pull the source %s: %s", source, oneLine(err))
	}
	if answer, ok := errors.AsType[*transport.Error](err); ok {
		switch {
		case answer.StatusCode == http.StatusUnauthorized, answer.StatusCode == http.StatusForbidden:
			return fail(
				outcomev1.ClassRegistryDenied,
				"The registry refused the pull of the source %s: %s",
				source,
				oneLine(err),
			)
		case answer.StatusCode == http.StatusNotFound:
			return fail(
				outcomev1.ClassSourceNotFound,
				"The registry does not have the artifact of the source %s: %s",
				source,
				oneLine(err),
			)
		}
	}
	if _, ok := errors.AsType[*fs.PathError](err); ok {
		return fail(outcomev1.ClassInternal, "windsor cannot store the artifact of the source %s: %s", source, oneLine(err))
	}
	return fail(outcomev1.ClassRegistryUnavailable, "The registry did not serve the source %s: %s", source, oneLine(err))
}

// isUnavailable reports whether the API server gave no usable answer, so a retry can succeed.
func isUnavailable(err error) bool {
	if meta.IsNoMatchError(err) {
		return false
	}
	var status apierrors.APIStatus
	if errors.As(err, &status) {
		if code := status.Status().Code; code >= http.StatusBadGateway && code <= http.StatusGatewayTimeout {
			return true
		}
		return apierrors.IsServerTimeout(err) || apierrors.IsTimeout(err) || apierrors.IsServiceUnavailable(err) ||
			apierrors.IsTooManyRequests(err)
	}
	return true
}

// objectText names an object for a message.
func objectText(object outcomev1.Object) string {
	if object.Name == "" {
		return "the " + object.Kind + " objects"
	}
	if object.Namespace == "" {
		return object.Kind + " " + object.Name
	}
	return object.Kind + " " + object.Namespace + "/" + object.Name
}

// oneLine returns the text of an error on one line.
func oneLine(err error) string {
	return strings.Join(strings.Fields(err.Error()), " ")
}
