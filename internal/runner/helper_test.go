package runner_test

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// helperEnv makes the test binary act as a small test program instead of
// running tests, so the tests need nothing but /bin/sh.
const helperEnv = "RUNNER_TEST_HELPER"

func TestMain(m *testing.M) {
	if os.Getenv(helperEnv) == "1" {
		os.Exit(runHelper(os.Args[1:]))
	}
	os.Exit(m.Run())
}

// Helpers sleep for a bounded time so that a failed test leaks nothing for long.
const helperSleep = 60 * time.Second

func runHelper(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "helper: no mode")
		return 2
	}
	switch mode, args := args[0], args[1:]; mode {
	case "sleep":
		time.Sleep(helperSleep)
	case "exit":
		n, _ := strconv.Atoi(args[0])
		return n
	case "report-signal":
		// Notify also takes over a signal ignored at startup, so this works
		// however the test binary was launched.
		c := make(chan os.Signal, 1)
		signal.Notify(c, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGUSR1)
		writePid(args[0], os.Getpid())
		select {
		case sig := <-c:
			fmt.Print(int(sig.(syscall.Signal)))
		case <-time.After(helperSleep):
		}
	case "ignore-term":
		signal.Ignore(syscall.SIGTERM)
		writePid(args[0], os.Getpid())
		time.Sleep(helperSleep)
	case "spawn-grandchild":
		// args: pidfile, then "sleep" or "exit" for what the leader does next.
		child := exec.Command(os.Args[0], "sleep")
		if err := child.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		writePid(args[0], child.Process.Pid)
		if args[1] == "sleep" {
			time.Sleep(helperSleep)
		}
	case "hold-stdout":
		// args: pidfile, then "same" to stay in the group or "setsid" to
		// leave it, so that only WaitDelay can unblock Wait.
		fmt.Println("hello from leader")
		child := exec.Command(os.Args[0], "sleep")
		child.Stdout = os.Stdout
		if args[1] == "setsid" {
			child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		}
		if err := child.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		writePid(args[0], child.Process.Pid)
	default:
		fmt.Fprintln(os.Stderr, "helper: unknown mode", mode)
		return 2
	}
	return 0
}

// writePid writes atomically so a polling test never reads a partial file.
func writePid(path string, pid int) {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(strconv.Itoa(pid)), 0o644); err != nil {
		panic(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		panic(err)
	}
}

// helperCommand returns shell source that runs the helper with args.
func helperCommand(t *testing.T, args ...string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	words := []string{shellQuote(exe)}
	for _, a := range args {
		words = append(words, shellQuote(a))
	}
	return strings.Join(words, " ")
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// waitPid polls for a pid file written by a helper.
func waitPid(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(path); err == nil {
			pid, err := strconv.Atoi(string(b))
			if err != nil {
				t.Fatalf("bad pid file %s: %q", path, b)
			}
			t.Cleanup(func() { syscall.Kill(pid, syscall.SIGKILL) })
			return pid
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("pid file %s not written within 5s", path)
	return 0
}

func pidFile(t *testing.T) string {
	return filepath.Join(t.TempDir(), "pid")
}

func gone(pid int) bool {
	return syscall.Kill(pid, 0) == syscall.ESRCH
}

// waitGone allows for the asynchronous reaping of a reparented grandchild.
func waitGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !gone(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("pid %d still exists after 5s", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
