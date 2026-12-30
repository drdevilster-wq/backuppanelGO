//go:build !linux

package target

import "context"

// hostPreparer refuses Prepare on every system but Linux: the operation
// depends on Linux descriptors, mkdirat(2) and O_NOFOLLOW, and ends in the
// write test; none of it can be made safe elsewhere.
func hostPreparer() preparer { return unsupportedPreparer{} }

type unsupportedPreparer struct{}

func (unsupportedPreparer) supported() error { return ErrUnsupported }

func (unsupportedPreparer) read(context.Context) (sources, error) { return sources{}, ErrUnsupported }

func (unsupportedPreparer) openParent(string) (prepareDirectory, error) {
	return nil, ErrUnsupported
}

func (unsupportedPreparer) probe() probeOS { return unsupportedProbe{} }

var _ preparer = unsupportedPreparer{}
