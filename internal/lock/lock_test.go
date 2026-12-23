package lock

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// helperEnv switches the test binary into a child-process mode; see TestMain.
const helperEnv = "LOCK_TEST_HELPER"

// block waits to be killed. A bare select{} would be reported by the runtime
// as a deadlock and end the helper early.
func block() {
	time.Sleep(time.Hour)
}

func TestMain(m *testing.M) {
	switch os.Getenv(helperEnv) {
	case "hold":
		l, err := Acquire(os.Args[len(os.Args)-1])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println("ready")
		block()
		// Keeps the lock's file from being finalized, which would close it
		// and drop the lock while the parent still expects it held.
		runtime.KeepAlive(l)
	case "sleep":
		fmt.Println("ready")
		block()
	}
	os.Exit(m.Run())
}

func TestAcquireTwiceInProcess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "dir", "daemon.lock")
	l, err := Acquire(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release()

	info, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o700 {
		t.Errorf("parent dir mode = %o, want 700", perm)
	}

	_, err = Acquire(path)
	if !errors.Is(err, ErrLocked) {
		t.Fatalf("second Acquire error = %v, want ErrLocked", err)
	}
	if want := fmt.Sprintf("pid %d", os.Getpid()); !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not mention %q", err, want)
	}
}

func TestHolderAndRelease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.lock")

	pid, running, err := Holder(path)
	if err != nil || running || pid != 0 {
		t.Fatalf("Holder on missing file = (%d, %v, %v), want (0, false, nil)", pid, running, err)
	}

	l, err := Acquire(path)
	if err != nil {
		t.Fatal(err)
	}
	pid, running, err = Holder(path)
	if err != nil || !running || pid != os.Getpid() {
		t.Fatalf("Holder while held = (%d, %v, %v), want (%d, true, nil)", pid, running, err, os.Getpid())
	}
	// Holder's probe must not leave a shared lock behind.
	if _, err := Acquire(path); !errors.Is(err, ErrLocked) {
		t.Fatalf("Acquire while held error = %v, want ErrLocked", err)
	}

	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	if err := l.Release(); err != nil {
		t.Fatalf("second Release = %v, want nil", err)
	}
	pid, running, err = Holder(path)
	if err != nil || running || pid != 0 {
		t.Fatalf("Holder after release = (%d, %v, %v), want (0, false, nil)", pid, running, err)
	}

	l2, err := Acquire(path)
	if err != nil {
		t.Fatalf("Acquire after release: %v", err)
	}
	l2.Release()
}

func TestAcquireOverwritesOldPID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.lock")
	if err := os.WriteFile(path, []byte("999999999999\nleftover junk\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := Acquire(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(b), fmt.Sprintf("%d\n", os.Getpid()); got != want {
		t.Errorf("lock file contents = %q, want %q", got, want)
	}
}

// startHelper re-executes the test binary in the given helper mode and waits
// until it reports readiness.
func startHelper(t *testing.T, mode, path string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$", path)
	cmd.Env = append(os.Environ(), helperEnv+"="+mode)
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})
	ready := make(chan error, 1)
	go func() {
		line, err := bufio.NewReader(out).ReadString('\n')
		if err == nil && line != "ready\n" {
			err = fmt.Errorf("unexpected helper output %q", line)
		}
		ready <- err
	}()
	select {
	case err := <-ready:
		if err != nil {
			t.Fatalf("helper %s: %v", mode, err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("helper %s did not become ready", mode)
	}
	return cmd
}

func TestLockFreedWhenHolderDies(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.lock")
	cmd := startHelper(t, "hold", path)

	pid, running, err := Holder(path)
	if err != nil || !running || pid != cmd.Process.Pid {
		t.Fatalf("Holder = (%d, %v, %v), want (%d, true, nil)", pid, running, err, cmd.Process.Pid)
	}
	if _, err := Acquire(path); !errors.Is(err, ErrLocked) {
		t.Fatalf("Acquire while child holds lock: %v, want ErrLocked", err)
	}

	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	cmd.Wait()

	if _, running, err := Holder(path); err != nil || running {
		t.Fatalf("Holder after kill = (running %v, %v), want free", running, err)
	}
	l, err := Acquire(path)
	if err != nil {
		t.Fatalf("Acquire after child died: %v", err)
	}
	l.Release()
}

func TestChildDoesNotInheritLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.lock")
	l, err := Acquire(path)
	if err != nil {
		t.Fatal(err)
	}
	startHelper(t, "sleep", filepath.Join(t.TempDir(), "unused"))
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	// If the child had inherited the descriptor, the lock would still be held.
	if _, running, err := Holder(path); err != nil || running {
		t.Fatalf("Holder with child alive = (running %v, %v), want free", running, err)
	}
}
