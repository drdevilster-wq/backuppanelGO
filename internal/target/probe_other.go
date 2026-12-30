//go:build !linux

package target

// hostProbe refuses the write test on every system but Linux: the test
// depends on Linux descriptors and open flags and cannot be made safe
// elsewhere.
func hostProbe() probeOS { return unsupportedProbe{} }

type unsupportedProbe struct{}

func (unsupportedProbe) supported() error { return ErrUnsupported }

func (unsupportedProbe) openDirectory(string) (probeDirectory, error) {
	return nil, ErrUnsupported
}

func (unsupportedProbe) random([]byte) error { return ErrUnsupported }

var _ probeOS = unsupportedProbe{}
