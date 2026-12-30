// Package source exposes offline validation and read-only source operations.
package source

import (
	"context"
	"errors"
	"fmt"
)

type Protocol string

const (
	SSH Protocol = "ssh"
	SMB Protocol = "smb"
)

// Config is for private storage only. Never return it to a browser.
type Config struct {
	Protocol Protocol    `json:"protocol"`
	Host     string      `json:"host"`
	Path     string      `json:"path"`
	SSH      *SSHOptions `json:"ssh,omitempty"`
	SMB      *SMBOptions `json:"smb,omitempty"`
}
type SSHOptions struct {
	Port     int      `json:"port"`
	Login    string   `json:"login"`
	Password Password `json:"password"`
}
type SMBOptions struct {
	Share    string   `json:"share"`
	Login    string   `json:"login"`
	Password Password `json:"password"`
}
type Password string

func (Password) String() string   { return "[redacted]" }
func (Password) GoString() string { return "[redacted]" }

type Provider interface {
	Validate() error
	Check(context.Context) (Result, error)
	Preview(context.Context) (Result, error)
}

// New selects the adapter and snapshots its settings. Validate checks the
// fields offline. Check and Preview also validate before opening a connection.
func New(c Config) (Provider, error) {
	switch c.Protocol {
	case SSH:
		if c.SSH == nil || c.SMB != nil {
			return nil, errors.New("source: expected only SSH settings")
		}
		return newSSH(c), nil
	case SMB:
		if c.SMB == nil || c.SSH != nil {
			return nil, errors.New("source: expected only SMB settings")
		}
		return newSMB(c), nil
	default:
		return nil, fmt.Errorf("source: unsupported protocol %q", c.Protocol)
	}
}

type Status string

const (
	OK            Status = "ok"
	Failed        Status = "failed"
	UnknownKey    Status = "unknown_host_key"
	ChangedKey    Status = "host_key_changed"
	Authorization Status = "authorization"
	Denied        Status = "denied"
	Absent        Status = "absent"
	NotDirectory  Status = "not_directory"
	Unreachable   Status = "unreachable"
)

type EntryKind string

const (
	File      EntryKind = "file"
	Directory EntryKind = "dir"
	Link      EntryKind = "link"
	Other     EntryKind = "other"
)

type Entry struct {
	Name string    `json:"name"`
	Kind EntryKind `json:"kind"`
}

// Result is safe to return without credentials. Empty only applies to OK.
// Check leaves Entries nil. A successful Preview always supplies a list.
type Result struct {
	Status  Status       `json:"status"`
	Empty   bool         `json:"empty"`
	Entries []Entry      `json:"entries"`
	Reason  string       `json:"reason,omitempty"`
	HostKey *HostKeyInfo `json:"host_key,omitempty"`
}

func (r Result) OK() bool { return r.Status == OK }
