package source

import (
	"context"
	"errors"
	"github.com/drdevilster-wq/backuppanelGO/internal/smbsource"
)

type smbProvider struct {
	src  smbsource.Source
	path string
}

func newSMB(c Config) smbProvider {
	return smbProvider{smbsource.Source{Host: c.Host, Share: c.SMB.Share, Login: c.SMB.Login, Password: string(c.SMB.Password)}, c.Path}
}
func (p smbProvider) Validate() error { return smbsource.ValidateDirectory(p.src, p.path) }
func (p smbProvider) Check(ctx context.Context) (Result, error) {
	r, err := smbsource.CheckDirectory(ctx, p.src, p.path)
	return smbResult(r, err)
}
func (p smbProvider) Preview(ctx context.Context) (Result, error) {
	r, err := smbsource.PreviewDirectory(ctx, p.src, p.path)
	out, err := smbResult(r.DirResult, err)
	if err == nil && out.OK() {
		out.Entries = make([]Entry, len(r.Entries))
		for i, e := range r.Entries {
			out.Entries[i] = Entry{e.Name, EntryKind(e.Kind)}
		}
	}
	return out, err
}
func smbResult(r smbsource.DirResult, err error) (Result, error) {
	if err != nil {
		// Preserve cancellation, host errors and any cleanup failure for the caller.
		f, ok := err.(*smbsource.Failure)
		if !ok || len(f.Left) > 0 || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return Result{}, err
		}
		var status Status
		switch f.Kind {
		case smbsource.KindAuthorization:
			status = Authorization
		case smbsource.KindUnreachable:
			status = Unreachable
		case smbsource.KindNotFound:
			status = Absent
		default:
			return Result{}, err
		}
		return Result{Status: status, Reason: f.Reason}, nil
	}
	out := Result{Status: Failed, Reason: r.Reason}
	switch r.Status {
	case smbsource.DirOK:
		out.Status = OK
		out.Empty = r.Empty
	case smbsource.DirAbsent:
		out.Status = Absent
	case smbsource.DirDenied:
		out.Status = Denied
	case smbsource.DirNotADirectory:
		out.Status = NotDirectory
	}
	return out, nil
}

func (p smbProvider) String() string   { return p.src.String() }
func (p smbProvider) GoString() string { return p.String() }
