package config

import (
	"errors"
	"strings"
	"testing"
)

func TestCodec(t *testing.T) {
	c := New()
	c.NextJobID = 3
	a, b := job(), weekly()
	b.ID = 2
	b.Destination.Path = "/mnt/test/buh"
	b.Blocked = true
	c.Jobs = []Job{a, b}
	raw, err := encode(c)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := decode(raw)
	if err != nil || len(loaded.Jobs) != 2 || !loaded.Jobs[1].Blocked || loaded.Jobs[1].Source.SMB.Password != "example" {
		t.Fatal("round trip", err)
	}
	for _, bad := range []string{
		strings.Replace(string(raw), "\"blocked\": true,", "", 1),
		strings.Replace(string(raw), "\"blocked\": true", "\"blocked\": null", 1),
		strings.Replace(string(raw), "\"enabled\": true,", "", 1),
		"", "null", "{}", "[]", "{", string(raw) + "{}",
		strings.Replace(string(raw), `"version": 1`, `"version": 1, "version": 2`, 1),
		strings.Replace(string(raw), `"blocked": true`, `"blocked": true, "blocked": false`, 1),
		strings.Replace(string(raw), `"blocked": true`, `"blocked": true, "Blocked": false`, 1),
		strings.Replace(string(raw), `"blocked": true`, `"secret-marker": true`, 1),
		strings.Replace(string(raw), `"password": "example"`, `"password": {"secret-marker":true}`, 1),
		strings.Replace(string(raw), `"version": 1`, `"version": 999`, 1),
	} {
		if _, err := decode([]byte(bad)); !errors.Is(err, ErrInvalid) || strings.Contains(err.Error(), "secret-marker") {
			t.Fatal("bad input handling", err)
		}
	}
	if _, err := Open("relative"); err == nil {
		t.Fatal("relative config path")
	}
	if _, err := ExecutableDir(); err != nil {
		t.Fatal(err)
	}
}
