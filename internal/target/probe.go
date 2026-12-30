package target

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/drdevilster-wq/backuppanelGO/internal/disks"
)

// ProbeWriteSize is the size of the random block written during the probe:
// larger than a page-cache glitch, small for any disk.
const ProbeWriteSize = 4 << 20

// ErrUnsupported is returned where the probe cannot be made safe: on every
// system but Linux, and on filesystems without O_TMPFILE.
var ErrUnsupported = errors.New("target: the write test needs Linux and O_TMPFILE")

// ProbeWriteResult reports one controlled write test.
type ProbeWriteResult struct {
	OK     bool   `json:"ok"`
	Method string `json:"method"` // "O_TMPFILE": how the temporary file was made
	// Bytes is the size of the random block that was written, synced, read
	// back and compared. Zero when the test was refused.
	Bytes int `json:"bytes"`
	// FreeBytes is the space available to unprivileged users on the target
	// filesystem, measured before the write. Zero when it is not reported.
	FreeBytes uint64 `json:"free_bytes"`
	// Reasons are why the target is not writable when OK is false.
	Reasons []string `json:"reasons,omitempty"`
}

// ProbeWrite checks on the live host whether req.Path may hold a backup.
//
// It repeats every check of Check on the current state right before the
// write, then proves that the target directory accepts a write: a random
// block goes into an unnamed temporary file that the kernel removes when its
// descriptor closes, is synced, read back and compared. Nothing else is
// created and the target directory is never made: when it does not exist
// the result is a safe refusal.
//
// A nil error means the test ran and ProbeWriteResult.OK is the verdict. An
// error means it could not be run or could not be finished safely; the
// target is then to be treated as unwritable. Like Check, it is a snapshot:
// the host may change right after it returns.
func ProbeWrite(ctx context.Context, req Request) (ProbeWriteResult, error) {
	if ctx == nil {
		return ProbeWriteResult{}, errors.New("target: nil context")
	}
	if err := ctx.Err(); err != nil {
		return ProbeWriteResult{}, err
	}
	// The operating-system layer comes first: where the test cannot be made
	// safe, nothing is read and nothing is touched.
	system := hostProbe()
	if err := system.supported(); err != nil {
		return ProbeWriteResult{}, err
	}
	// The shape of the path is validated before any descriptor is held.
	if _, _, ok := splitTarget(req.Path); !ok {
		return refusal(fmt.Sprintf("%q is not a strict /mnt/<disk>/<target> path", req.Path)), nil
	}
	listed, err := disks.List(ctx)
	if err != nil {
		return ProbeWriteResult{}, fmt.Errorf("target: %w", err)
	}
	src := liveSources()
	src.disks = listed
	mounts, err := readMounts(src.mountInfoPath)
	if err != nil {
		return ProbeWriteResult{}, err
	}
	datastores, err := readDatastores(src.pbsConfigPath)
	if err != nil {
		return ProbeWriteResult{}, err
	}
	src.mounts, src.datastores = mounts, datastores

	// The directory is bound before the read-only checks run, so that they
	// and the write see one and the same directory.
	dir, err := system.openDirectory(req.Path)
	if err != nil {
		return refusal(fmt.Sprintf("cannot open the target directory %s: %v", req.Path, err)), nil
	}
	defer dir.close()
	return probeWrite(req, system, dir, src)
}

// liveSources is the host state for the probe, read the way Check reads it.
func liveSources() sources {
	return sources{
		fs: osFS{}, deviceID: deviceID, stat: statDevice,
		mountInfoPath: MountInfoPath, pbsConfigPath: PBSConfigPath,
	}
}

// probeOS is the operating-system layer of the write test. Every operation
// goes through one open directory descriptor, so the directory under test
// cannot be swapped for another one between the steps.
type probeOS interface {
	// supported reports why the test cannot run here, or nil.
	supported() error
	// openDirectory opens an existing directory component by component from
	// the root, each time without following a symbolic link, and never
	// follows one as the last component either.
	openDirectory(path string) (probeDirectory, error)
	// random fills the probe block.
	random(buf []byte) error
}

// probeDirectory is a directory bound to a descriptor.
type probeDirectory interface {
	// identity is the device and inode of the open directory itself.
	identity() (devID, uint64, error)
	// freeBytes is the space available to unprivileged users on the
	// filesystem the directory is on.
	freeBytes() (uint64, error)
	// createTemporary makes a new unnamed file with mode 0600 that belongs
	// to the probe alone and has no name at all.
	createTemporary() (probeFile, error)
	// stillName reports whether name, opened component by component without
	// following symbolic links, is this very directory by device and inode.
	stillName(name string) (bool, error)
	close() error
}

// probeFile is the unnamed temporary file of the probe.
type probeFile interface {
	writeAll(data []byte) error
	sync() error
	readBack(size int) ([]byte, error)
	close() error
}

// probeWrite is the probe on a prepared host state with the target
// directory already bound to a descriptor.
func probeWrite(req Request, system probeOS, dir probeDirectory, src sources) (ProbeWriteResult, error) {
	// Every check of Check, on the state as it is right now, before the write.
	report, err := evaluate(req, src)
	if err != nil {
		return ProbeWriteResult{}, err
	}
	if !report.Safe {
		return refusal(report.Reasons...), nil
	}
	found, _ := diskByUUID(req, src)

	// The bound directory must be the very filesystem the job was saved with.
	device, _, err := dir.identity()
	if err != nil {
		return ProbeWriteResult{}, fmt.Errorf("target: cannot identify %s: %w", req.Path, err)
	}
	expected, err := src.deviceID(found.Partition)
	if err != nil {
		return ProbeWriteResult{}, fmt.Errorf("target: %w", err)
	}
	if device.String() != expected {
		return refusal(fmt.Sprintf("the target directory is on device %s, the disk with UUID %s is device %s",
			device, req.UUID, expected)), nil
	}
	free, err := dir.freeBytes()
	if err != nil {
		return ProbeWriteResult{}, fmt.Errorf("target: cannot measure the free space of %s: %w", req.Path, err)
	}
	if free < ProbeWriteSize {
		return refusal(fmt.Sprintf("only %d bytes are available on %s, the write test needs %d",
			free, req.Path, ProbeWriteSize)), nil
	}

	// The name must still be the bound directory before anything is written.
	same, err := dir.stillName(req.Path)
	if err != nil {
		return ProbeWriteResult{}, fmt.Errorf("target: cannot re-check %s before the write: %w", req.Path, err)
	}
	if !same {
		return refusal(fmt.Sprintf("%s is no longer the directory that was opened: it was replaced before the write test",
			req.Path)), nil
	}

	// Prove the write with a file that belongs to the probe alone.
	if err := roundTrip(dir, system.random); err != nil {
		return refusal(fmt.Sprintf("write test failed: %v", err)), nil
	}

	// And the name must still be the bound directory after the write.
	same, err = dir.stillName(req.Path)
	if err != nil {
		return ProbeWriteResult{}, fmt.Errorf("target: cannot re-check %s after the write: %w", req.Path, err)
	}
	if !same {
		return refusal(fmt.Sprintf("%s is no longer the directory that was tested: it was replaced during the write test",
			req.Path)), nil
	}
	return ProbeWriteResult{OK: true, Method: "O_TMPFILE", Bytes: ProbeWriteSize, FreeBytes: free}, nil
}

// roundTrip writes, syncs, reads back and compares the probe block. The
// temporary file is unnamed: closing its only descriptor removes it. The
// descriptor is closed exactly once, on every path, and a failed close is
// reported because the file then survives until the process ends.
func roundTrip(dir probeDirectory, random func([]byte) error) error {
	var data [ProbeWriteSize]byte
	file, err := dir.createTemporary()
	if err != nil {
		return fmt.Errorf("cannot create the temporary file: %w", err)
	}
	result := func() error {
		if err := random(data[:]); err != nil {
			return fmt.Errorf("cannot generate the probe block: %w", err)
		}
		if err := file.writeAll(data[:]); err != nil {
			return fmt.Errorf("cannot write the probe block: %w", err)
		}
		if err := file.sync(); err != nil {
			return fmt.Errorf("cannot sync the temporary file: %w", err)
		}
		got, err := file.readBack(ProbeWriteSize)
		if err != nil {
			return fmt.Errorf("cannot read the temporary file back: %w", err)
		}
		if !slices.Equal(data[:], got) {
			return errors.New("the probe block was read back distorted")
		}
		return nil
	}()
	// The one and only close; its error is not hidden: while the descriptor
	// is open the unnamed file still occupies space on the disk.
	if closeErr := file.close(); closeErr != nil {
		closeErr = fmt.Errorf("cannot close the temporary file: %w", closeErr)
		result = errors.Join(result, closeErr)
	}
	return result
}

func refusal(reasons ...string) ProbeWriteResult {
	return ProbeWriteResult{Reasons: reasons}
}
