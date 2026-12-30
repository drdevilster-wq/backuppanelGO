package target

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// fakeProbeOS is the operating-system layer of the write test. It records
// every step so that tests can fail each one and check what was left behind.
type fakeProbeOS struct {
	device  devID
	free    uint64
	freeErr error

	openErr   error // openDirectory fails
	createErr error // createTemporary fails
	randomErr error
	writeErr  error
	syncErr   error
	readErr   error
	distort   bool  // readBack returns other data
	closeErr  error // close of the temporary file fails

	// stillName answers: the first call is made before the write, the
	// second one after it.
	nameErr       error
	nameErrSecond error // fails only the second call
	replacedAt    int   // 1: replaced before the write, 2: replaced after it, 0: never

	nameCalls  int
	created    int // temporary files created
	fileClosed int // temporary files closed
}

type fakeProbeFile struct {
	os     *fakeProbeOS
	closed bool
}

func newFakeProbeOS() *fakeProbeOS {
	return &fakeProbeOS{device: devID{8, 17}, free: 1 << 40}
}

func (o *fakeProbeOS) supported() error { return nil }

func (o *fakeProbeOS) openDirectory(string) (probeDirectory, error) {
	if o.openErr != nil {
		return nil, o.openErr
	}
	return &fakeProbeDirectory{os: o}, nil
}

func (o *fakeProbeOS) random(buf []byte) error {
	if o.randomErr != nil {
		return o.randomErr
	}
	for i := range buf {
		buf[i] = probeByte(i)
	}
	return nil
}

// probeByte is the test pattern; never all zero, so a lost write is seen.
func probeByte(i int) byte { return byte(i%251 + 1) }

type fakeProbeDirectory struct{ os *fakeProbeOS }

func (d *fakeProbeDirectory) identity() (devID, uint64, error) { return d.os.device, 42, nil }

func (d *fakeProbeDirectory) freeBytes() (uint64, error) {
	if d.os.freeErr != nil {
		return 0, d.os.freeErr
	}
	return d.os.free, nil
}

func (d *fakeProbeDirectory) createTemporary() (probeFile, error) {
	if d.os.createErr != nil {
		return nil, d.os.createErr
	}
	d.os.created++
	return &fakeProbeFile{os: d.os}, nil
}

func (d *fakeProbeDirectory) stillName(string) (bool, error) {
	d.os.nameCalls++
	if d.os.nameCalls == 2 && d.os.nameErrSecond != nil {
		return false, d.os.nameErrSecond
	}
	if d.os.nameErr != nil {
		return false, d.os.nameErr
	}
	return d.os.replacedAt != d.os.nameCalls, nil
}

func (d *fakeProbeDirectory) close() error { return nil }

func (f *fakeProbeFile) writeAll(data []byte) error {
	if f.os.writeErr != nil {
		return f.os.writeErr
	}
	return nil
}

func (f *fakeProbeFile) sync() error { return f.os.syncErr }

func (f *fakeProbeFile) readBack(size int) ([]byte, error) {
	if f.os.readErr != nil {
		return nil, f.os.readErr
	}
	got := make([]byte, size)
	for i := range got {
		got[i] = probeByte(i)
	}
	if f.os.distort {
		got[size/2]++
	}
	return got, nil
}

func (f *fakeProbeFile) close() error {
	f.closed = true
	f.os.fileClosed++
	return f.os.closeErr
}

// probeStand is the reviewed layout with an existing, empty target.
func probeStand(t *testing.T) (sources, Request) {
	t.Helper()
	src, req := standAt(t)
	tree(&src).dirs["/mnt/test"] = append(tree(&src).dirs["/mnt/test"], "git")
	tree(&src).dirs["/mnt/test/git"] = nil
	return src, req
}

func TestProbeWrite(t *testing.T) {
	// Every case that gets as far as the write has created and closed
	// exactly one temporary file and consulted the name twice.
	const written = ", created 1, closed 1, names 2"
	tests := []struct {
		name                    string
		change                  func(o *fakeProbeOS, src *sources, req *Request)
		wantOK                  bool
		wantReason, wantErr     string
		wantCreated, wantClosed int
		wantNames               int
	}{
		{name: "success", wantOK: true, wantCreated: 1, wantClosed: 1, wantNames: 2},
		{name: "existing files in the target are left alone" + written, wantOK: true, wantCreated: 1, wantClosed: 1, wantNames: 2,
			change: func(_ *fakeProbeOS, src *sources, _ *Request) {
				tree(src).dirs["/mnt/test/git"] = []string{"2026-02-15_0300"}
			}},

		{name: "target is a symbolic link", wantReason: "/mnt/test/git is a symbolic link",
			change: func(_ *fakeProbeOS, src *sources, _ *Request) { tree(src).link("/mnt/test/git") }},
		{name: "Check refuses: PBS datastore sign", wantReason: "it may be a PBS datastore",
			change: func(_ *fakeProbeOS, src *sources, _ *Request) { tree(src).dirs["/mnt/test/git"] = []string{"vm"} }},
		{name: "Check refuses: disk not mounted", wantReason: "is not mounted at /mnt/test",
			change: func(_ *fakeProbeOS, src *sources, _ *Request) { src.disks.Disks[0].MountPoint = nil }},
		{name: "Check refuses: nested mount", wantReason: "is mounted inside /mnt/test",
			change: func(_ *fakeProbeOS, src *sources, _ *Request) {
				src.mounts = mustMounts(t, rootLine, mountLine("36", "25", "8:17", "/", "/mnt/test", "ext4", "/dev/sdb1"),
					mountLine("40", "25", "0:45", "/", "/mnt/test/git/data", "tmpfs", "tmpfs"))
			}},

		{name: "bound directory is on another device", wantReason: "the target directory is on device 8:33, the disk with UUID",
			change: func(o *fakeProbeOS, _ *sources, _ *Request) { o.device = devID{8, 33} }},
		{name: "device node cannot be read", wantErr: "no device number",
			change: func(_ *fakeProbeOS, src *sources, _ *Request) {
				src.deviceID = func(string) (string, error) { return "", errors.New("no device number for /dev/sdb1") }
			}},
		{name: "not enough free space", wantReason: "only 4096 bytes are available on /mnt/test/git",
			change: func(o *fakeProbeOS, _ *sources, _ *Request) { o.free = 4096 }},
		{name: "free space cannot be measured", wantErr: "cannot measure the free space",
			change: func(o *fakeProbeOS, _ *sources, _ *Request) { o.freeErr = errors.New("input/output error") }},

		{name: "directory replaced before the write", wantReason: "it was replaced before the write test", wantNames: 1,
			change: func(o *fakeProbeOS, _ *sources, _ *Request) { o.replacedAt = 1 }},
		{name: "name cannot be re-checked before the write", wantErr: "cannot re-check /mnt/test/git before the write", wantNames: 1,
			change: func(o *fakeProbeOS, _ *sources, _ *Request) { o.nameErr = errors.New("permission denied") }},

		{name: "temporary file cannot be created", wantReason: "cannot create the temporary file: operation not supported", wantNames: 1,
			change: func(o *fakeProbeOS, _ *sources, _ *Request) { o.createErr = errors.New("operation not supported") }},
		{name: "random block cannot be generated", wantReason: "cannot generate the probe block", wantCreated: 1, wantClosed: 1, wantNames: 1,
			change: func(o *fakeProbeOS, _ *sources, _ *Request) { o.randomErr = errors.New("entropy failure") }},
		{name: "write fails", wantReason: "cannot write the probe block: input/output error", wantCreated: 1, wantClosed: 1, wantNames: 1,
			change: func(o *fakeProbeOS, _ *sources, _ *Request) { o.writeErr = errors.New("input/output error") }},
		{name: "sync fails", wantReason: "cannot sync the temporary file: input/output error", wantCreated: 1, wantClosed: 1, wantNames: 1,
			change: func(o *fakeProbeOS, _ *sources, _ *Request) { o.syncErr = errors.New("input/output error") }},
		{name: "read back fails", wantReason: "cannot read the temporary file back", wantCreated: 1, wantClosed: 1, wantNames: 1,
			change: func(o *fakeProbeOS, _ *sources, _ *Request) { o.readErr = errors.New("input/output error") }},
		{name: "data comes back distorted", wantReason: "the probe block was read back distorted", wantCreated: 1, wantClosed: 1, wantNames: 1,
			change: func(o *fakeProbeOS, _ *sources, _ *Request) { o.distort = true }},
		{name: "temporary file cannot be closed", wantReason: "cannot close the temporary file", wantCreated: 1, wantClosed: 1, wantNames: 1,
			change: func(o *fakeProbeOS, _ *sources, _ *Request) { o.closeErr = errors.New("input/output error") }},
		{name: "write fails and the file cannot be closed: both errors are kept", wantReason: "close failed",
			wantCreated: 1, wantClosed: 1, wantNames: 1,
			change: func(o *fakeProbeOS, _ *sources, _ *Request) {
				o.writeErr = errors.New("input/output error")
				o.closeErr = errors.New("close failed")
			}},
		{name: "write fails and the file cannot be closed: the write error is kept", wantReason: "cannot write the probe block",
			wantCreated: 1, wantClosed: 1, wantNames: 1,
			change: func(o *fakeProbeOS, _ *sources, _ *Request) {
				o.writeErr = errors.New("input/output error")
				o.closeErr = errors.New("close failed")
			}},

		{name: "directory replaced after the write", wantReason: "it was replaced during the write test", wantCreated: 1, wantClosed: 1, wantNames: 2,
			change: func(o *fakeProbeOS, _ *sources, _ *Request) { o.replacedAt = 2 }},
		{name: "name cannot be re-checked after the write", wantErr: "cannot re-check /mnt/test/git after the write", wantCreated: 1, wantClosed: 1, wantNames: 2,
			change: func(o *fakeProbeOS, _ *sources, _ *Request) { o.nameErrSecond = errors.New("permission denied") }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			o := newFakeProbeOS()
			src, req := probeStand(t)
			if test.change != nil {
				test.change(o, &src, &req)
			}
			dir, err := o.openDirectory(req.Path)
			if err != nil {
				t.Fatalf("openDirectory: %v", err)
			}
			defer dir.close()
			result, err := probeWrite(req, o, dir, src)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("error = %v, want it to contain %q", err, test.wantErr)
				}
			} else if err != nil {
				t.Fatalf("probeWrite: %v", err)
			}
			if result.OK != test.wantOK {
				t.Fatalf("OK = %v, want %v; reasons %q", result.OK, test.wantOK, result.Reasons)
			}
			if result.OK && (result.Bytes != ProbeWriteSize || result.FreeBytes != o.free || result.Method != "O_TMPFILE") {
				t.Errorf("result = %+v; want %d bytes, %d free, O_TMPFILE", result, ProbeWriteSize, o.free)
			}
			if !result.OK && (result.Bytes != 0 || result.FreeBytes != 0) {
				t.Errorf("a refused probe reports %+v; want zero measurements", result)
			}
			if test.wantReason != "" && !strings.Contains(strings.Join(result.Reasons, "\n"), test.wantReason) {
				t.Errorf("reasons %q, want one to contain %q", result.Reasons, test.wantReason)
			}
			if o.created != test.wantCreated || o.fileClosed != test.wantClosed {
				t.Errorf("%d temporary files created, %d closed; want %d, %d", o.created, o.fileClosed, test.wantCreated, test.wantClosed)
			}
			if o.nameCalls != test.wantNames {
				t.Errorf("stillName consulted %d times; want %d", o.nameCalls, test.wantNames)
			}
		})
	}
}

func TestProbePublicRefusesBeforeReadingTheHost(t *testing.T) {
	if _, err := ProbeWrite(nil, Request{Path: "/mnt/x/y", UUID: "u"}); err == nil {
		t.Fatalf("ProbeWrite(nil) returned no error")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ProbeWrite(ctx, Request{Path: "/mnt/x/y", UUID: "u"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("ProbeWrite(cancelled) error = %v, want context.Canceled", err)
	}
}

func TestLiveSourcesUsesTheHostPaths(t *testing.T) {
	src := liveSources()
	if src.mountInfoPath != MountInfoPath || src.pbsConfigPath != PBSConfigPath {
		t.Errorf("paths = %q, %q; want %q, %q", src.mountInfoPath, src.pbsConfigPath, MountInfoPath, PBSConfigPath)
	}
	if src.deviceID == nil || src.stat == nil || src.fs == nil {
		t.Errorf("the live sources must provide the device, the stat and the filesystem readers")
	}
}
