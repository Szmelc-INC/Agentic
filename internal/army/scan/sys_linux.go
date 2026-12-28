package scan

import "syscall"

// lowerPriority sets nice 19 and the idle I/O class on the calling thread and
// says what worked. The caller must own the thread (runtime.LockOSThread).
func lowerPriority() string {
	tid := syscall.Gettid()
	out := "nice 19"
	if err := syscall.Setpriority(syscall.PRIO_PROCESS, tid, 19); err != nil {
		out = "nice failed"
	}
	const whoProcess, classIdle, classShift = 1, 3, 13
	if _, _, e := syscall.Syscall(syscall.SYS_IOPRIO_SET, whoProcess, uintptr(tid), classIdle<<classShift); e != 0 {
		return out + ", ionice failed"
	}
	return out + ", ionice idle"
}

// usage returns the files (0 where the filesystem does not count them) and
// bytes in use.
func usage(path string) (files, bytes int64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	return int64(st.Files - st.Ffree), int64(st.Blocks-st.Bfree) * int64(st.Bsize), nil
}
