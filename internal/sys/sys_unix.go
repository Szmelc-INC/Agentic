//go:build unix

package sys

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

const connRefused = syscall.ECONNREFUSED

// Flags for os.OpenFile: fail on a symlink, do not wait for a pipe or device, accept only a directory.
const (
	NoFollow  = syscall.O_NOFOLLOW
	NonBlock  = syscall.O_NONBLOCK
	Directory = syscall.O_DIRECTORY
)

func lock(f *os.File, wait bool) (bool, error) {
	how := syscall.LOCK_EX
	if !wait {
		how |= syscall.LOCK_NB
	}
	err := syscall.Flock(int(f.Fd()), how)
	if !wait && errors.Is(err, syscall.EWOULDBLOCK) {
		return false, nil
	}
	return err == nil, err
}

// FileID identifies the file behind fi; false where the system does not tell.
func FileID(fi os.FileInfo) (dev, ino uint64, ok bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return uint64(st.Dev), uint64(st.Ino), true //nolint:unconvert // types differ per OS
}

// Detach makes cmd start in a session of its own, so it outlives the caller and its terminal.
func Detach(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }

// OwnGroup makes cmd start in its own process group, so KillGroup also ends its helpers.
func OwnGroup(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

// KillGroup ends a started OwnGroup command at once.
func KillGroup(cmd *exec.Cmd) error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }

// Terminate asks the process pid to end.
func Terminate(pid int) error { return syscall.Kill(pid, syscall.SIGTERM) }

func execve(path string, argv, env []string) error { return syscall.Exec(path, argv, env) }
