// The export test file lets the tests of an apply set its poll interval and its clock.

package directory

import (
	"context"
	"time"

	outcomev1 "github.com/windsorcli/cli/api/outcome/v1"
)

// ApplyWith is Apply with another poll interval and another clock.
func ApplyWith(ctx context.Context, options Options, poll time.Duration, now func() time.Time) error {
	e := start(options)
	e.poll = poll
	e.now = now
	return e.run(ctx, outcomev1.CommandApply)
}
