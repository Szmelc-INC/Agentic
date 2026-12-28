package zcode

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// SandboxArgv is a bubblewrap command that runs `zcode app-server` on workspace
// dir with nothing else of the host in reach: the home directory is empty but
// for the CLI itself (read-only) and ZCode's request log (the quota meter reads
// it), the environment is cleared, and dir is the only writable tree. dir's
// .git stays read-only. bin must understand `--wrapper-info` (the zcode wrapper).
func SandboxArgv(ctx context.Context, bin, dir string) ([]string, error) {
	if _, err := exec.LookPath("bwrap"); err != nil {
		return nil, errors.New("bwrap (bubblewrap) not found: no sandbox, no run")
	}
	out, err := exec.CommandContext(ctx, bin, "--wrapper-info").Output()
	if err != nil {
		return nil, fmt.Errorf("%s --wrapper-info: %w", bin, err)
	}
	info := map[string]string{}
	for _, l := range strings.Split(string(out), "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			info[k] = v
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return nil, err
	}
	return sandboxArgv(info, home, dir)
}

func sandboxArgv(info map[string]string, home, dir string) ([]string, error) {
	node, cjs, root := info["node"], info["cjs"], info["root"]
	if node == "" || cjs == "" || root == "" {
		return nil, errors.New("zcode --wrapper-info lacks node, cjs or root")
	}
	if dir == "/" || dir == home || strings.HasPrefix(home, dir+"/") {
		return nil, fmt.Errorf("sandbox: %s is no workspace", dir)
	}
	db := filepath.Join(home, ".zcode", "cli", "db")
	a := []string{"bwrap", "--die-with-parent", "--new-session", "--unshare-all", "--share-net", "--clearenv",
		"--ro-bind", "/usr", "/usr", "--symlink", "usr/bin", "/bin", "--symlink", "usr/bin", "/sbin",
		"--symlink", "usr/lib", "/lib", "--symlink", "usr/lib", "/lib64", "--ro-bind", "/etc", "/etc",
		"--ro-bind-try", "/run/systemd/resolve", "/run/systemd/resolve",
		"--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp", "--tmpfs", home,
		"--ro-bind", root, root, "--ro-bind", node, node, "--bind-try", db, db, "--bind", dir, dir}
	if git := filepath.Join(dir, ".git"); exists(git) {
		a = append(a, "--ro-bind", git, git)
	}
	a = append(a, "--chdir", dir, "--setenv", "HOME", home, "--setenv", "PATH", "/usr/bin", "--setenv", "LANG", "C.UTF-8")
	for _, k := range []string{"ZCODE_BUILTIN_PROVIDER_CONFIG_FILE", "ZCODE_RG_BINARY", "ZCODE_BFS_BINARY", "ZCODE_UGREP_BINARY"} {
		if v := info[k]; v != "" {
			a = append(a, "--setenv", k, v)
		}
	}
	return append(a, "--", node, cjs, "app-server"), nil
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }
