// Package lock provides a single-instance lock based on flock(2).
//
// The kernel drops a flock when the last descriptor for the open file goes
// away, including when the process dies, so a crashed daemon never leaves a
// stale lock behind. The pid written into the file is informational only.
package lock

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ErrLocked is wrapped by Acquire when another open file holds the lock.
var ErrLocked = errors.New("already locked")

// Lock is a held lock. The zero value is not usable; obtain one from Acquire.
type Lock struct {
	f *os.File
}

const (
	acquireRetries = 5
	acquirePause   = 20 * time.Millisecond
)

// Acquire takes an exclusive, non-blocking lock on path, creating the file
// and its parent directories as needed, and records the current pid in it.
// If the lock is held elsewhere the error wraps ErrLocked and names the
// holder's pid when it can be read.
func Acquire(path string) (*Lock, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	// os.OpenFile sets O_CLOEXEC, so child processes never inherit the lock.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	err = flock(f, syscall.LOCK_EX|syscall.LOCK_NB)
	// Holder probes with a shared lock for an instant; without a short retry
	// a status command running at the wrong moment would make the daemon
	// believe another instance is running.
	for try := 0; try < acquireRetries && errors.Is(err, syscall.EWOULDBLOCK); try++ {
		time.Sleep(acquirePause)
		err = flock(f, syscall.LOCK_EX|syscall.LOCK_NB)
	}
	if err != nil {
		defer f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			if pid, perr := readPID(f); perr == nil && pid > 0 {
				return nil, fmt.Errorf("%s: %w by pid %d", path, ErrLocked, pid)
			}
			return nil, fmt.Errorf("%s: %w", path, ErrLocked)
		}
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	if err := writePID(f); err != nil {
		f.Close()
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	return &Lock{f: f}, nil
}

// Release unlocks and closes the lock file. The file itself is left in place:
// removing it would let a racing process lock an unlinked inode.
func (l *Lock) Release() error {
	if l == nil || l.f == nil {
		return nil
	}
	f := l.f
	l.f = nil
	uerr := flock(f, syscall.LOCK_UN)
	cerr := f.Close()
	if uerr != nil {
		return uerr
	}
	return cerr
}

// Holder reports whether the lock at path is currently held and, if so, the
// pid recorded by the holder. running is false when the file does not exist
// or the lock is free, in which case pid is 0. pid may also be 0 while
// running if the holder has not written it yet.
func Holder(path string) (pid int, running bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, false, nil
		}
		return 0, false, err
	}
	defer f.Close()
	err = flock(f, syscall.LOCK_SH|syscall.LOCK_NB)
	if err == nil {
		return 0, false, flock(f, syscall.LOCK_UN)
	}
	if !errors.Is(err, syscall.EWOULDBLOCK) {
		return 0, false, fmt.Errorf("probe lock %s: %w", path, err)
	}
	pid, _ = readPID(f)
	return pid, true, nil
}

func flock(f *os.File, how int) error {
	for {
		err := syscall.Flock(int(f.Fd()), how)
		if err != syscall.EINTR {
			return err
		}
	}
}

func writePID(f *os.File) error {
	if err := f.Truncate(0); err != nil {
		return err
	}
	_, err := f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
	return err
}

func readPID(f *os.File) (int, error) {
	b, err := io.ReadAll(io.NewSectionReader(f, 0, 64))
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(b)))
}
