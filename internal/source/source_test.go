package source

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/drdevilster-wq/backuppanelGO/internal/smbsource"
	"github.com/drdevilster-wq/backuppanelGO/internal/sshsource"
)

func TestConfig(t *testing.T) {
	ssh := &SSHOptions{Login: "alice", Password: "secret-marker"}
	smb := &SMBOptions{Login: "alice", Password: "secret-marker", Share: "home"}
	for _, v := range []struct {
		protocol Protocol
		ssh      *SSHOptions
		smb      *SMBOptions
		path     string
		valid    bool
	}{
		{SSH, ssh, nil, "/home", true}, {SMB, nil, smb, "", true}, {SMB, nil, smb, "a/b", true},
		{SSH, nil, smb, "/", false}, {SSH, ssh, smb, "/", false}, {SMB, ssh, smb, "", false},
		{"nfs", nil, nil, "/", false}, {SSH, ssh, nil, "relative", false}, {SMB, nil, smb, "../x", false},
		{SSH, &SSHOptions{Port: 65536, Login: "alice", Password: "secret-marker"}, nil, "/", false},
	} {
		c := Config{Protocol: v.protocol, Host: "192.168.0.1", Path: v.path, SSH: v.ssh, SMB: v.smb}
		p, e := New(c)
		if e == nil {
			e = p.Validate()
		}
		if (e == nil) != v.valid {
			t.Fatalf("%v: %v", c, e)
		}
		if !v.valid {
			continue
		}
		if _, ok := p.(SSHProvider); ok != (c.Protocol == SSH) {
			t.Fatal("SSH capability")
		}
		raw, e := json.Marshal(c)
		if e != nil {
			t.Fatal(e)
		}
		var copy Config
		if e = json.Unmarshal(raw, &copy); e != nil {
			t.Fatal(e)
		}
		q, e := New(copy)
		if e != nil || q.Validate() != nil {
			t.Fatal("private config round trip")
		}
		for _, obj := range []any{p, c.SSH, c.SMB} {
			if strings.Contains(fmt.Sprintf("%v %+v %#v", obj, obj, obj), "secret-marker") {
				t.Fatal("credential in log")
			}
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		for _, fn := range []func(context.Context) (Result, error){p.Check, p.Preview} {
			if _, e := fn(ctx); !errors.Is(e, context.Canceled) {
				t.Fatal(e)
			}
		}
	}
}
func TestOutcomes(t *testing.T) {
	for code, want := range map[sshsource.FailureKind]Status{sshsource.FailureAbsent: Absent, sshsource.FailureDenied: Denied, sshsource.FailureNotDirectory: NotDirectory, sshsource.FailureAuth: Authorization} {
		if r := sshResult(sshsource.Result{Status: sshsource.Failed, Failure: code}); r.Status != want || r.OK() {
			t.Fatal(r)
		}
	}
	for code, want := range map[smbsource.DirStatus]Status{smbsource.DirDenied: Denied, smbsource.DirAbsent: Absent, smbsource.DirNotADirectory: NotDirectory, smbsource.DirError: Failed} {
		if r, e := smbResult(smbsource.DirResult{Status: code}, nil); e != nil || r.Status != want || r.OK() {
			t.Fatal(r, e)
		}
	}
	for kind, want := range map[smbsource.Kind]Status{smbsource.KindAuthorization: Authorization, smbsource.KindNotFound: Absent, smbsource.KindUnreachable: Unreachable} {
		f := &smbsource.Failure{Kind: kind}
		if r, e := smbResult(smbsource.DirResult{}, f); e != nil || r.Status != want {
			t.Fatal(r, e)
		}
		f.Left = []string{"cleanup failed"}
		if _, e := smbResult(smbsource.DirResult{}, f); e != f {
			t.Fatal("lost cleanup error")
		}
	}
	a := sshResult(sshsource.Result{Status: sshsource.OK, OK: true, Empty: true})
	b, e := smbResult(smbsource.DirResult{Status: smbsource.DirOK, OK: true, Empty: true}, nil)
	if e != nil || !a.OK() || !b.OK() || !a.Empty || !b.Empty {
		t.Fatal(a, b, e)
	}
	r := sshResult(sshsource.Result{Status: sshsource.ChangedKey, Keys: []sshsource.Key{{Type: "test"}}, Recorded: []sshsource.Key{{Type: "old"}}, RemoveCommand: "remove"})
	if r.Status != ChangedKey || r.HostKey.RemoveCommand != "remove" || r.HostKey.Recorded[0].Type != "old" || r.HostKey.Keys[0].Type != "test" {
		t.Fatal(r)
	}
}
