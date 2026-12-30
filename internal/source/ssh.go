package source

import (
	"context"
	"errors"
	"github.com/drdevilster-wq/backuppanelGO/internal/sshsource"
)

type Key struct {
	Type   string `json:"type"`
	SHA256 string `json:"sha256"`
}
type HostKeyInfo struct {
	Address       string `json:"address"`
	Keys          []Key  `json:"keys"`
	Recorded      []Key  `json:"recorded,omitempty"`
	RemoveCommand string `json:"remove_command,omitempty"`
}

// SSHConfirmation is deliberately separate from saved settings. The caller
// passes back the exact address and fingerprints the administrator accepted.
type SSHConfirmation struct {
	Address string `json:"address"`
	Keys    []Key  `json:"keys"`
}
type SSHProvider interface {
	Provider
	PreviewConfirmed(context.Context, SSHConfirmation) (Result, error)
}
type sshProvider struct {
	src  sshsource.Source
	path string
}

func newSSH(c Config) SSHProvider {
	return sshProvider{sshsource.Source{Host: c.Host, Port: c.SSH.Port, Login: c.SSH.Login, Password: string(c.SSH.Password)}, c.Path}
}
func (p sshProvider) Validate() error { return sshsource.ValidateDirectory(p.src, p.path) }
func (p sshProvider) Check(ctx context.Context) (Result, error) {
	r, err := sshsource.CheckDirectory(ctx, p.src, p.path, nil)
	if err != nil {
		return Result{}, err
	}
	return sshResult(r), nil
}
func (p sshProvider) Preview(ctx context.Context) (Result, error) { return p.preview(ctx, nil) }
func (p sshProvider) PreviewConfirmed(ctx context.Context, c SSHConfirmation) (Result, error) {
	if c.Address == "" || len(c.Keys) == 0 {
		return Result{}, errors.New("source: missing SSH key confirmation")
	}
	consent := &sshsource.Consent{Address: c.Address}
	for _, k := range c.Keys {
		consent.Keys = append(consent.Keys, sshsource.Key(k))
	}
	return p.preview(ctx, consent)
}
func (p sshProvider) preview(ctx context.Context, c *sshsource.Consent) (Result, error) {
	r, err := sshsource.PreviewDirectory(ctx, p.src, p.path, c)
	if err != nil {
		return Result{}, err
	}
	out := sshResult(r.Result)
	if out.OK() {
		out.Entries = make([]Entry, len(r.Entries))
		for i, e := range r.Entries {
			out.Entries[i] = Entry{e.Name, EntryKind(e.Kind)}
		}
	}
	return out, nil
}
func sshResult(r sshsource.Result) Result {
	out := Result{Status: Failed, Reason: r.Reason}
	switch r.Status {
	case sshsource.OK:
		out.Status = OK
		out.Empty = r.Empty
	case sshsource.UnknownKey, sshsource.ChangedKey:
		out.Status = Status(r.Status)
		info := &HostKeyInfo{Address: r.Address, RemoveCommand: r.RemoveCommand}
		for _, k := range r.Keys {
			info.Keys = append(info.Keys, Key(k))
		}
		for _, k := range r.Recorded {
			info.Recorded = append(info.Recorded, Key(k))
		}
		out.HostKey = info
	case sshsource.Failed:
		switch r.Failure {
		case sshsource.FailureAuth:
			out.Status = Authorization
		case sshsource.FailureAbsent:
			out.Status = Absent
		case sshsource.FailureNotDirectory:
			out.Status = NotDirectory
		case sshsource.FailureDenied:
			out.Status = Denied
		}
	}
	return out
}

func (p sshProvider) String() string   { return p.src.String() }
func (p sshProvider) GoString() string { return p.String() }
