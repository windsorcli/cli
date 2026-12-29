// The export test file lets the tests of an apply set its poll interval and its clock.

package directory

import (
	"context"
	"net/http"
	"time"

	outcomev1 "github.com/windsorcli/cli/api/outcome/v1"
)

// Await is the function that waits for a request to the cluster.
func Await(ctx context.Context, request func() (int, error)) (int, error) {
	return await(ctx, 0, request)
}

// LoginTransport is the transport of a pull with a login.
func LoginTransport(next http.RoundTripper) http.RoundTripper {
	return loginTransport{next}
}

// RegistryClass is the class of a failure of a pull.
func RegistryClass(err error) string {
	return registryFailure(err, "core").class
}

// ApplyWith is Apply with another poll interval and another clock.
func ApplyWith(ctx context.Context, options Options, poll time.Duration, now func() time.Time) error {
	e := start(options)
	e.poll = poll
	e.now = now
	return e.run(ctx, outcomev1.CommandApply)
}
