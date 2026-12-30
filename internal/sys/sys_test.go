package sys

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func open(t *testing.T, p string) *os.File {
	t.Helper()
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func TestLock(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.lock")
	a, b := open(t, p), open(t, p)
	if err := Lock(a); err != nil {
		t.Fatal(err)
	}
	if ok, err := TryLock(b); ok || err != nil {
		t.Fatalf("second lock: %v, %v; want held by someone else", ok, err)
	}
	got := make(chan error, 1)
	go func() { got <- Lock(b) }()
	select {
	case err := <-got:
		t.Fatalf("Lock did not wait (%v)", err)
	case <-time.After(100 * time.Millisecond):
	}
	a.Close()
	select {
	case err := <-got:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("closing the file did not release the lock")
	}
}

func TestRefused(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	addr := l.Addr().String()
	l.Close()
	c, err := net.Dial("tcp", addr)
	if err == nil {
		c.Close()
		t.Skip("someone took the port")
	}
	if !Refused(err) {
		t.Fatalf("Refused(%v) = false", err)
	}
	if Refused(nil) || Refused(os.ErrNotExist) {
		t.Fatal("Refused is true for other errors")
	}
}

// TestExec runs this binary, which Execs itself, which reports what it got.
func TestExec(t *testing.T) {
	const key = "SYS_TEST_EXEC"
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args := []string{self, "-test.run=^TestExec$", "--", `a b "c"`}
	switch os.Getenv(key) {
	case "caller":
		os.Setenv(key, "program") // execve keeps duplicates, so do not append
		err := Exec(self, args, os.Environ())
		fmt.Println("Exec returned:", err)
		os.Exit(1)
	case "program":
		in, _ := io.ReadAll(os.Stdin)
		fmt.Printf("in=%s arg=%s", in, os.Args[len(os.Args)-1])
		fmt.Fprint(os.Stderr, "to stderr")
		os.Exit(7)
	}

	cmd := exec.Command(self, args[1:]...)
	cmd.Env = append(os.Environ(), key+"=caller")
	cmd.Stdin = strings.NewReader("hello")
	var out, errb strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errb
	err = cmd.Run()
	if code := cmd.ProcessState.ExitCode(); code != 7 {
		t.Errorf("exit code %d (%v), want 7", code, err)
	}
	if want := `in=hello arg=a b "c"`; out.String() != want {
		t.Errorf("stdout %q, want %q", out.String(), want)
	}
	if !strings.Contains(errb.String(), "to stderr") {
		t.Errorf("stderr %q", errb.String())
	}

	none := filepath.Join(t.TempDir(), "none.exe")
	if err := Exec(none, []string{none}, os.Environ()); err == nil {
		t.Error("no error for a missing program")
	}
}
