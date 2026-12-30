package sshsource

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestReplacementAcrossAlgorithms(t *testing.T) {
	f := newFakeSystem()
	opt := testOptions(t)
	s := testSource()
	old := s.Host + " " + lineD + "\n"
	record(t, opt.KnownHosts, old)
	f.scanOut.Stdout = []byte(s.Host + " " + lineA + "\n")
	c := consentFor(s.Host, keysOf("ssh-ed25519", fpA))
	r, err := checkWith(context.Background(), s, c, opt, f)
	data, readErr := os.ReadFile(opt.KnownHosts)
	if err != nil || r.Status != ChangedKey || len(f.calls) != 1 || readErr != nil || string(data) != old {
		t.Fatalf("status %v, calls %v, errors %v %v", r.Status, f.calls, err, readErr)
	}
}
func TestReviewSource(t *testing.T) {
	s := testSource()
	data, err := json.Marshal(s)
	if err != nil || strings.Contains(string(data), secret) {
		t.Fatal("unsafe JSON")
	}
	s.Host = "::ffff:192.168.0.234"
	if _, _, err := normalize(s); err == nil {
		t.Fatal("mapped IPv6 accepted")
	}
	r := describe(Result{}, utilityOutput{Status: sshFailure, Stderr: strings.Repeat("x", 195) + secret}, "tester", secret, "")
	if strings.Contains(r.Reason, "hunte") {
		t.Fatal("partial password in truncated error")
	}
}
func TestConcurrentConfirmation(t *testing.T) {
	p := testOptions(t).KnownHosts
	record(t, p, allRecorded)
	if saveConsent(context.Background(), p, testSource().Host, nil, nil) == nil {
		t.Fatal("unexpected trust change accepted")
	}
}
