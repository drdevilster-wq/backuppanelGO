package transfer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"

	"github.com/drdevilster-wq/backuppanelGO/internal/smbsource"
	"github.com/drdevilster-wq/backuppanelGO/internal/source"
	"github.com/drdevilster-wq/backuppanelGO/internal/target"
)

type endpoint struct {
	resume   bool
	basis    string
	path     string
	shell    string
	password source.Password
	local    *os.File
}

func sshEndpoint(src source.Config) (endpoint, error) {
	// rsync expands remote wildcards even with secluded arguments.
	if strings.ContainsAny(src.Path, "*?[]\\") {
		return endpoint{}, errors.New("unsupported SSH path wildcard")
	}
	port := src.SSH.Port
	if port == 0 {
		port = 22
	}
	// Only the validated numeric port is interpolated into the transport command.
	shell := "sshpass -d 3 ssh -T -F /dev/null -o StrictHostKeyChecking=yes -o GlobalKnownHostsFile=/dev/null -o UserKnownHostsFile=~/.ssh/known_hosts -o UpdateHostKeys=no -o IdentityAgent=none -o PubkeyAuthentication=no -o PreferredAuthentications=password,keyboard-interactive -o ConnectTimeout=10 -o ServerAliveInterval=30 -o ServerAliveCountMax=10 -p " + strconv.Itoa(port)
	return endpoint{path: src.SSH.Login + "@" + src.Host + ":" + strings.TrimRight(src.Path, "/") + "/", shell: shell, password: src.SSH.Password}, nil
}

func copySource(ctx context.Context, r Request, mirror bool) (result Result, err error) {
	dst, err := target.BindTransfer(ctx, r.Destination)
	if err != nil {
		return result, err
	}
	defer dst.Close()
	run := func(src endpoint) error {
		var e error
		result, e = synchronize(ctx, src, dst, mirror, func() error { return target.VerifyTransfer(ctx, r.Destination, dst) })
		return e
	}
	err = withSource(ctx, r, run)
	return result, err
}
func withSource(ctx context.Context, r Request, run func(endpoint) error) error {
	if a := r.Source.SMB; a != nil {
		opened := false
		err := smbsource.WithDirectory(ctx, smbsource.Source{Host: r.Source.Host, Share: a.Share, Login: a.Login, Password: string(a.Password)}, r.Source.Path, func(dir *os.File) error {
			opened = true
			return run(endpoint{path: "/proc/self/fd/3/", local: dir})
		})
		if err != nil && !opened {
			return errors.Join(ErrSMBSource, err)
		}
		return err
	}
	src, e := sshEndpoint(r.Source)
	if e != nil {
		return e
	}
	return run(src)
}

func passes(ctx context.Context, src endpoint, dst *os.File, verify func() error) (Result, error) {
	return synchronize(ctx, src, dst, false, verify)
}

func synchronize(ctx context.Context, src endpoint, dst *os.File, mirror bool, verify func() error) (Result, error) {
	var result Result
	plan, err := invoke(ctx, src, dst, true)
	if err != nil {
		return result, err
	}
	if plan.files == 0 && plan.dirs == 1 {
		result.Empty = true
		return result, nil
	}
	result.PlannedBytes = plan.bytes
	if err = verify(); err != nil {
		return result, err
	}
	var fs syscall.Statfs_t
	if err = syscall.Fstatfs(int(dst.Fd()), &fs); err != nil {
		return result, err
	}
	if fs.Bavail*uint64(fs.Bsize) < plan.bytes {
		return result, ErrSpace
	}
	var inventory *manifest
	if mirror {
		inventory = newManifest()
	}
	if src.resume {
		if err = detachShared(ctx, dst); err != nil {
			return result, err
		}
		if err = verify(); err != nil {
			return result, err
		}
	}
	actual, err := runRsync(ctx, src, dst, false, inventory)
	if err != nil {
		return result, err
	}
	result.TransferredBytes = actual.bytes
	if actual.files == 0 && actual.dirs == 1 {
		return result, errors.New("source became empty during transfer")
	}
	if mirror {
		if err = inventory.validate(actual); err != nil {
			return result, err
		}
		if err = verify(); err != nil {
			return result, err
		}
		result.Removed, err = inventory.prune(ctx, dst)
		if err != nil {
			return result, err
		}
	}
	return result, verify()
}

// Suppress filenames and capture only bounded statistics. Neither stderr
// nor remote output is ever echoed to the browser or log.
type summary struct{ strings.Builder }

func (s *summary) Write(p []byte) (int, error) {
	if s.Len()+len(p) > 65536 {
		return 0, ErrStats
	}
	return s.Builder.Write(p)
}

func invoke(ctx context.Context, src endpoint, dst *os.File, plan bool) (stats, error) {
	return runRsync(ctx, src, dst, plan, nil)
}
func runRsync(ctx context.Context, src endpoint, dst *os.File, plan bool, inventory *manifest) (stats, error) {
	args := []string{
		"--recursive", "--times", "--omit-dir-times", "--no-links",
		"--no-perms", "--no-owner", "--no-group", "--chmod=Du=rwx,Dgo=,Fu=rw,Fgo=",
		"--stats", "--no-human-readable", "--info=nonreg0", "--timeout=300",
	}
	if inventory != nil && inventory.compare {
		if !plan {
			return stats{}, errManifest
		}
		args = append(args, "--checksum")
	}
	if !plan {
		args = append(args, "--fsync")
	}
	if src.basis != "" {
		args = append(args, "--link-dest=../"+src.basis)
	}
	if inventory != nil {
		args = append(args, "-ii", "--out-format=%i %n")
	}
	phase := "copy"
	if plan {
		phase = "plan"
		args = append(args, "--dry-run")
	}
	input := src.local
	if src.shell != "" {
		args = append(args, "--secluded-args", "--rsh="+src.shell)
		reader, writer, err := os.Pipe()
		if err != nil {
			return stats{}, err
		}
		defer reader.Close()
		_, err = writer.WriteString(string(src.password) + "\n")
		writer.Close()
		if err != nil {
			return stats{}, err
		}
		input = reader
	}
	if input == nil {
		return stats{}, errors.New("missing source descriptor")
	}
	args = append(args, "--", src.path, "./")
	cmd := exec.CommandContext(ctx, "rsync", args...)
	// chdir happens before exec and before the child's file descriptor remap.
	cmd.Dir = fmt.Sprintf("/proc/self/fd/%d", dst.Fd())
	cmd.ExtraFiles = []*os.File{input}
	cmd.Env = []string{"LC_ALL=C", "PATH=/usr/bin:/bin"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	var out summary
	cmd.Stdout = &out
	if inventory != nil {
		inventory.summary = &out
		cmd.Stdout = inventory
	}
	err := cmd.Run()
	if ctx.Err() != nil {
		return stats{}, ctx.Err()
	}
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return stats{}, &Failure{Phase: phase, Code: exit.ExitCode()}
		}
		return stats{}, err
	}
	return parseStats(out.String())
}
