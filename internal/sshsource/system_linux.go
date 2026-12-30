//go:build linux

package sshsource

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	// outputLimit is what a utility may write before its output is cut:
	// a diagnosis, not a transcript.
	outputLimit = 64 * 1024
	// waitDelay bounds how long a utility may take to go once it is asked
	// to: sshpass forwards the signal to ssh, and os/exec kills it after
	// that.
	waitDelay = 3 * time.Second
)

// hostSystem is the Linux layer, with the utilities of the host and the
// home directory of the service user.
func hostSystem(opt Options) (system, error) {
	ssh, err := tool(opt.SSH, "ssh")
	if err != nil {
		return nil, err
	}
	keyscan, err := tool(opt.KeyScan, "ssh-keyscan")
	if err != nil {
		return nil, err
	}
	sshpass, err := tool(opt.SshPass, "sshpass")
	if err != nil {
		return nil, err
	}
	home, err := homeDir()
	if err != nil {
		return nil, fmt.Errorf("sshsource: %w", err)
	}
	return linuxSystem{ssh: ssh, keyscan: keyscan, sshpass: sshpass, home: home}, nil
}

// tool is the path of a utility: it is looked up once, and what runs is
// that path.
func tool(name, what string) (string, error) {
	if name == "" {
		name = what
	}
	path, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("%s not found in PATH; the SSH check needs openssh-client and sshpass", what)
	}
	return path, nil
}

type linuxSystem struct {
	ssh, keyscan, sshpass, home string
}

func (linuxSystem) supported() error { return nil }

// environment is all the utilities get: no agent socket, no askpass
// program, nothing else of the service's environment, and the C locale so
// that what ssh writes is what the check reads.
func (s linuxSystem) environment() []string {
	return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + s.home, "LC_ALL=C"}
}

func (s linuxSystem) scan(ctx context.Context, host string, port int, timeout time.Duration) (utilityOutput, error) {
	return run(ctx, s.keyscan, []string{"-T", seconds(timeout), "-p", strconv.Itoa(port), host}, s.environment(), nil, "")
}

func (s linuxSystem) connect(ctx context.Context, req connectRequest) (utilityOutput, error) {
	reader, writer, err := os.Pipe()
	if err != nil {
		return utilityOutput{}, fmt.Errorf("cannot create the pipe for the password: %w", err)
	}
	// The password is in the pipe before the utility starts. It is within
	// MaxPasswordLen, so the write never waits for a reader; it lives in
	// the kernel alone, and it is gone when both ends are closed.
	_, err = writer.WriteString(req.Password + "\n")
	writer.Close()
	if err != nil {
		reader.Close()
		return utilityOutput{}, fmt.Errorf("cannot write the password into the pipe: %w", err)
	}
	out, runErr := run(ctx, s.sshpass, sshpassArgs(s.ssh, req), s.environment(), []*os.File{reader}, req.Stdin)
	reader.Close()
	return out, runErr
}

// run starts a utility with the given environment and inherited files,
// waits for it, and returns how it ended. input is what the utility reads
// from the standard input before it ends: data for the remote command,
// written ahead into a pipe, as the password is, and never a command. When
// the context ends first, the utility is asked to stop with SIGTERM and
// killed after waitDelay, and the error of the context is returned.
func run(ctx context.Context, path string, args, env []string, extra []*os.File, input string) (utilityOutput, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = env
	cmd.ExtraFiles = extra
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = waitDelay
	var out, errOut cappedBuffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	cmd.Stdin = strings.NewReader(input)
	err := cmd.Run()
	if ctx.Err() != nil {
		return utilityOutput{}, ctx.Err()
	}
	if err == nil {
		return utilityOutput{Stdout: out.Bytes(), Stderr: errOut.String()}, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return utilityOutput{Status: exit.ExitCode(), Stdout: out.Bytes(), Stderr: errOut.String()}, nil
	}
	return utilityOutput{}, fmt.Errorf("cannot run %s: %w", path, err)
}

// cappedBuffer keeps the first outputLimit bytes of what a utility writes.
type cappedBuffer struct {
	data []byte
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if room := outputLimit - len(b.data); room > 0 {
		if len(p) > room {
			p = p[:room]
		}
		b.data = append(b.data, p...)
	}
	return n, nil // what is cut is not reported as unwritten: the writer would take it for a failure
}

func (b *cappedBuffer) Bytes() []byte  { return b.data }
func (b *cappedBuffer) String() string { return string(b.data) }
