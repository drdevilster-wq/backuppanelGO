package sshsource

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestSizeScript(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(dir+"/sub ' dir", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir+"/sub ' dir/.hidden", []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir, dir+"/loop"); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", sizeScript)
	cmd.Stdin = strings.NewReader(packDirectoryPath(dir))
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatal(err, string(raw))
	}
	result, err := parseTotals(raw)
	if err != nil || result.Bytes != 5 || result.Files != 1 || result.Directories != 1 {
		t.Fatal(string(raw), err)
	}
	for _, bad := range []string{"1 2", "1 2 3", "1 2 3 4\n", "-1 0 0\n"} {
		if _, err = parseTotals([]byte(bad)); err == nil {
			t.Fatal(bad)
		}
	}
}
