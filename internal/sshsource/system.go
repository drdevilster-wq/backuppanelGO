package sshsource

import (
	"context"
	"errors"
	"strconv"
	"time"
)

// ErrUnsupported is returned where the check cannot be made: it depends on
// OpenSSH, sshpass and a descriptor a child inherits.
var ErrUnsupported = errors.New("sshsource: the SSH check is available on Linux only")

// system is the operating-system layer: the two utilities, run. The rules
// live in checkWithCommand.
type system interface {
	// supported reports why the check cannot run here, or nil.
	supported() error
	// scan reads the server keys with ssh-keyscan and returns what it wrote.
	scan(ctx context.Context, host string, port int, timeout time.Duration) (utilityOutput, error)
	// connect runs sshpass with ssh and the remote command of the request:
	// the fixed true, or a fixed script that reads its input from the
	// standard input of the connection. The password goes through a
	// descriptor the utility inherits, never through arguments or the
	// environment.
	connect(ctx context.Context, req connectRequest) (utilityOutput, error)
}

// connectRequest is what connect has to know.
type connectRequest struct {
	Host       string
	Port       int
	Login      string
	Password   string // a secret
	KnownHosts string // the file ssh verifies the server keys against
	Timeout    time.Duration
	Command    string // the remote command; true when empty
	Stdin      string // what it reads from the standard input first; data, never a command
	NoTTY      bool   // no terminal on the server: the command reads its input
}

// utilityOutput is how a utility ended: its exit status, negative when a
// signal ended it, and what it wrote.
type utilityOutput struct {
	Status int
	Stdout []byte
	Stderr string
}

// Exit statuses of sshpass. It passes the status of ssh through, which is
// sshFailure for every failure of its own, and uses 1 to 7 for its own
// outcomes.
const (
	sshpassWrongPassword  = 5
	sshpassHostKeyUnknown = 6
	sshpassHostKeyChanged = 7
	sshFailure            = 255
)

// passwordFD is the descriptor sshpass reads the password from: the first
// after the standard ones, a pipe this process hands down.
const passwordFD = 3

// sshpassArgs is the command of sshpass: the password descriptor, then ssh
// with every setting given here, since ssh reads no configuration file.
// The remote command is one argument, after the server: the fixed true, or
// a fixed script that takes its data from the standard input.
func sshpassArgs(ssh string, req connectRequest) []string {
	options := []string{
		"UserKnownHostsFile=" + req.KnownHosts, // the service user's regular record, and the only one
		"GlobalKnownHostsFile=/dev/null",
		"StrictHostKeyChecking=yes", // an unknown or changed key ends the connection: nothing is asked, nothing is added
		"UpdateHostKeys=no",
		"VerifyHostKeyDNS=no",
		"IdentityAgent=none", // no agent
		"IdentityFile=none",  // no key for authorization
		"PubkeyAuthentication=no",
		"PreferredAuthentications=password,keyboard-interactive",
		"ControlPath=none", // no multiplexing
		"LogLevel=ERROR",
		"ConnectTimeout=" + seconds(req.Timeout),
	}
	args := []string{"-d", strconv.Itoa(passwordFD), ssh, "-F", "/dev/null"}
	if req.NoTTY {
		args = append(args, "-T")
	}
	for _, option := range options {
		args = append(args, "-o", option)
	}
	return append(args, "-l", req.Login, "-p", strconv.Itoa(req.Port), req.Host, remoteCommandOf(req))
}

// remoteCommandOf is the remote command of the request: the fixed true, or
// the script of the request. What the script reads from the standard input
// is not part of it.
func remoteCommandOf(req connectRequest) string {
	if req.Command == "" {
		return "true"
	}
	return req.Command
}

// seconds is a duration as the utilities take it: whole seconds, one at least.
func seconds(duration time.Duration) string {
	if whole := int(duration / time.Second); whole > 0 {
		return strconv.Itoa(whole)
	}
	return "1"
}
