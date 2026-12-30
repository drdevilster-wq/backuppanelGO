package config

import (
	"bytes"
	"errors"
	"os"

	"sync"
	"testing"
)

func requireClean(t *testing.T, dir string) {
	t.Helper()
	files, e := os.ReadDir(dir)
	if e != nil || len(files) != 1 || files[0].Name() != "config.json" {
		t.Fatal("unexpected working files", files, e)
	}
	info, e := files[0].Info()
	if e != nil || info.Mode() != 0600 {
		t.Fatal("not 0600", e)
	}
}
func addJob(c *Config) error {
	j := weekly()
	id, e := c.AllocateID()
	if e != nil {
		return e
	}
	j.ID = id
	c.Jobs = append(c.Jobs, j)
	return nil
}
func advance(c *Config) error { _, e := c.AllocateID(); return e }
func TestPrivateStore(t *testing.T) {
	dir := t.TempDir()
	if _, e := Open(dir); !errors.Is(e, os.ErrNotExist) {
		t.Fatal(e)
	}
	s, e := Create(dir)
	if e != nil {
		t.Fatal(e)
	}
	requireClean(t, dir)
	if e = s.Update(addJob); e != nil {
		t.Fatal(e)
	}
	if _, e := Create(dir); !errors.Is(e, os.ErrExist) {
		t.Fatal("replaced existing config", e)
	}
	s, e = Open(dir)
	if e != nil {
		t.Fatal(e)
	}
	original, e := os.ReadFile(s.path)
	if e != nil {
		t.Fatal(e)
	}
	snap, e := s.Snapshot()
	if e != nil {
		t.Fatal(e)
	}
	snap.Jobs[0].Source.SMB.Login = "modified"
	*snap.Jobs[0].Schedule.TimeUTC = "03:59"
	abort := errors.New("cancel edit")
	if e = s.Update(func(c *Config) error { c.Jobs[0].Source.SMB.Login = "discard"; return abort }); !errors.Is(e, abort) {
		t.Fatal(e)
	}
	if e = s.Update(func(c *Config) error { c.Jobs[0].Name = ""; return nil }); !errors.Is(e, ErrInvalid) {
		t.Fatal(e)
	}
	if e = s.Update(func(c *Config) error { c.NextJobID = 1; return nil }); e == nil {
		t.Fatal("counter decreased")
	}
	after, e := os.ReadFile(s.path)
	if e != nil || !bytes.Equal(original, after) {
		t.Fatal("unexpected write", e)
	}
	fresh, e := s.Snapshot()
	if e != nil || fresh.Jobs[0].Source.SMB.Login != "alice" || *fresh.Jobs[0].Schedule.TimeUTC != "17:00" {
		t.Fatal("leaked edit", e)
	}
	requireClean(t, dir)
}
func TestExternalChanges(t *testing.T) {
	dir := t.TempDir()
	s, e := Create(dir)
	if e != nil {
		t.Fatal(e)
	}
	other, e := Open(dir)
	if e != nil {
		t.Fatal(e)
	}
	if e = other.Update(advance); e != nil {
		t.Fatal(e)
	}
	if e = s.Update(advance); !errors.Is(e, ErrConflict) {
		t.Fatal("stale writer", e)
	}
	bad := []byte("{broken")
	if e = os.WriteFile(s.path, bad, 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = Open(dir); !errors.Is(e, ErrInvalid) {
		t.Fatal(e)
	}
	if e = other.Update(advance); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	data, e := os.ReadFile(s.path)
	if e != nil || !bytes.Equal(data, bad) {
		t.Fatal("corrupt file overwritten")
	}
	requireClean(t, dir)
	if e = os.Remove(s.path); e != nil {
		t.Fatal(e)
	}
	if e = s.Update(advance); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	if _, e = os.Stat(s.path); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("recreated config")
	}
}
func TestUnsafeFile(t *testing.T) {
	dir := t.TempDir()
	s, e := Create(dir)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.Chmod(s.path, 0644); e != nil {
		t.Fatal(e)
	}
	if _, e = Open(dir); e == nil {
		t.Fatal("unsafe permissions")
	}
	if e = os.Chmod(s.path, 0600); e != nil {
		t.Fatal(e)
	}
	original := s.path + ".old"
	if e = os.Rename(s.path, original); e != nil {
		t.Fatal(e)
	}
	if e = os.Symlink(original, s.path); e != nil {
		t.Fatal(e)
	}
	if _, e = Open(dir); e == nil {
		t.Fatal("followed symlink")
	}
	if e = s.Update(advance); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
}
func TestConcurrentPublication(t *testing.T) {
	dir := t.TempDir()
	s, e := Create(dir)
	if e != nil {
		t.Fatal(e)
	}
	const count = 50
	done := make(chan struct{})
	ready := make(chan struct{})
	read := make(chan error, 1)
	go func() {
		for i := 0; ; i++ {
			raw, err := os.ReadFile(s.path)
			if err == nil {
				_, err = decode(raw)
			}
			if i == 0 {
				close(ready)
			}
			if err != nil {
				read <- err
				return
			}
			select {
			case <-done:
				read <- nil
				return
			default:
			}
		}
	}()
	<-ready
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.Update(advance); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	close(done)
	if err := <-read; err != nil {
		t.Fatal("partial read", err)
	}
	reopened, e := Open(dir)
	if e != nil {
		t.Fatal(e)
	}
	c, e := reopened.Snapshot()
	if e != nil || c.NextJobID != count+1 {
		t.Fatal("lost update", c.NextJobID, e)
	}
	requireClean(t, dir)
}
func TestWriteDenied(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires unprivileged user")
	}
	dir := t.TempDir()
	s, e := Create(dir)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.Chmod(dir, 0500); e != nil {
		t.Fatal(e)
	}
	defer os.Chmod(dir, 0700)
	if e = s.Update(advance); e == nil {
		t.Fatal("unexpected success")
	}
	if c, e := s.Snapshot(); e != nil || c.NextJobID != 1 {
		t.Fatal("state advanced")
	}
	requireClean(t, dir)
}
