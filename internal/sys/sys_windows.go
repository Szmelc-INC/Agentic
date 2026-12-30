package sys

import (
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"syscall"

	"golang.org/x/sys/windows"
)

// Sockets fail with this one; syscall.ECONNREFUSED is a number Go made up for Windows.
const connRefused = windows.WSAECONNREFUSED

// Windows has no such flags for os.OpenFile.
const (
	NoFollow  = 0
	NonBlock  = 0
	Directory = 0
)

func lock(f *os.File, wait bool) (bool, error) {
	how := uint32(windows.LOCKFILE_EXCLUSIVE_LOCK)
	if !wait {
		how |= windows.LOCKFILE_FAIL_IMMEDIATELY
	}
	err := windows.LockFileEx(windows.Handle(f.Fd()), how, 0, 1, 0, new(windows.Overlapped))
	if !wait && errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return false, nil
	}
	return err == nil, err
}

// FileID identifies the file behind fi; false where the system does not tell.
func FileID(os.FileInfo) (dev, ino uint64, ok bool) { return 0, 0, false }

// Detach makes cmd start without a console window and out of reach of the caller's Ctrl+C.
func Detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP}
}

// OwnGroup keeps the caller's Ctrl+C away from cmd.
func OwnGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP}
}

// KillGroup ends a started OwnGroup command at once. Its helpers have to notice the closed pipes.
func KillGroup(cmd *exec.Cmd) error { return cmd.Process.Kill() }

// Terminate ends the process pid; Windows has no signal to ask a program without a console.
func Terminate(pid int) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	defer p.Release() //nolint:errcheck
	return p.Kill()
}

func execve(path string, argv, env []string) error {
	// The child shares the console: Ctrl+C is its business and must not end the waiting parent.
	// Notify, because Windows still ends a process that uses signal.Ignore.
	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt)
	cmd := &exec.Cmd{Path: path, Args: argv, Env: env, Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}
	if err := cmd.Start(); err != nil {
		signal.Stop(c)
		return err
	}
	_ = cmd.Wait() // the exit code tells
	os.Exit(cmd.ProcessState.ExitCode())
	return nil
}
