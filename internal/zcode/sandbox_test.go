package zcode

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSandboxArgv(t *testing.T) {
	info := map[string]string{"node": "/usr/bin/node", "cjs": "/h/opt/z.cjs", "root": "/h/opt", "ZCODE_RG_BINARY": "/h/opt/rg"}
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, ".git"), nil, 0o644)
	a, err := sandboxArgv(info, "/h", dir)
	if err != nil {
		t.Fatal(err)
	}
	s := strings.Join(a, " ")
	for _, want := range []string{"--clearenv", "--tmpfs /h --ro-bind /h/opt /h/opt", "--bind " + dir + " " + dir + " --ro-bind " + dir + "/.git",
		"--setenv ZCODE_RG_BINARY /h/opt/rg", "-- /usr/bin/node /h/opt/z.cjs app-server"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in %s", want, s)
		}
	}
	for _, bad := range []string{"/", "/h", "/h/.."} {
		if _, err := sandboxArgv(info, "/h", filepath.Clean(bad)); err == nil {
			t.Errorf("workspace %s accepted", bad)
		}
	}
	if _, err := sandboxArgv(map[string]string{}, "/h", dir); err == nil {
		t.Error("empty wrapper info accepted")
	}
}
