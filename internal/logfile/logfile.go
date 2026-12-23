// Package logfile manages per-unit log files.
//
// A unit's stdout and stderr are pointed directly at an O_APPEND descriptor of
// its log file, so the daemon never sits between the child and the file. That
// rules out rename-based rotation (the child would keep writing to the renamed
// file); rotation is copy-and-truncate instead.
package logfile

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Path returns the log file path for unit inside dir.
func Path(dir, unit string) string {
	return filepath.Join(dir, unit+".log")
}

// Open opens the unit's log file for appending, creating it and dir if needed.
func Open(dir, unit string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return os.OpenFile(Path(dir, unit), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
}

// Rotate rotates path if it is larger than maxBytes. Older copies are shifted
// (path.1 -> path.2 ... up to path.keep), the current contents are copied to
// path.1, and path is truncated to zero. Copies numbered above keep are
// removed; keep == 0 only truncates. A missing file is not an error.
//
// Anything written between the copy and the truncate is lost; that window is
// inherent to copy-and-truncate and is kept as short as possible.
func Rotate(path string, maxBytes int64, keep int) (rotated bool, err error) {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if info.Size() <= maxBytes {
		return false, nil
	}
	if keep < 0 {
		keep = 0
	}
	if err := pruneBeyond(path, keep); err != nil {
		return false, err
	}
	for i := keep - 1; i >= 1; i-- {
		err := os.Rename(numbered(path, i), numbered(path, i+1))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	if keep > 0 {
		if err := copyFile(path, numbered(path, 1)); err != nil {
			return false, err
		}
	}
	if err := os.Truncate(path, 0); err != nil {
		return false, err
	}
	return true, nil
}

func numbered(path string, i int) string {
	return path + "." + strconv.Itoa(i)
}

// pruneBeyond removes path.N for every N > keep.
func pruneBeyond(path string, keep int) error {
	dir, base := filepath.Split(path)
	if dir == "" {
		dir = "."
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	prefix := base + "."
	for _, e := range entries {
		suffix, ok := strings.CutPrefix(e.Name(), prefix)
		if !ok {
			continue
		}
		n, err := strconv.Atoi(suffix)
		// Atoi accepts "+1"; requiring a canonical form leaves foreign files alone.
		if err != nil || n <= keep || strconv.Itoa(n) != suffix {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// Marker writes "--- <RFC3339 time> <message> ---\n" to w in a single Write
// call, so it cannot interleave with output from a child sharing the file.
func Marker(w io.Writer, now time.Time, format string, args ...any) {
	line := fmt.Sprintf("--- %s %s ---\n", now.Format(time.RFC3339), fmt.Sprintf(format, args...))
	w.Write([]byte(line))
}

// tailChunk is the read size used by Tail when scanning backwards.
const tailChunk = 8192

// Tail returns the last n lines of path, reading backwards from the end so
// large files are not loaded whole. A missing file yields empty output.
func Tail(path string, n int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	return tail(f, info.Size(), n, tailChunk)
}

func tail(r io.ReaderAt, size int64, n, chunk int) ([]byte, error) {
	if n <= 0 || size == 0 {
		return nil, nil
	}
	buf := make([]byte, chunk)
	end := size
	// A trailing newline terminates the last line rather than starting a new one.
	if _, err := r.ReadAt(buf[:1], size-1); err != nil {
		return nil, err
	}
	if buf[0] == '\n' {
		end--
	}
	start := int64(0)
	found := 0
scan:
	for pos := end; pos > 0; {
		m := int64(chunk)
		if pos < m {
			m = pos
		}
		pos -= m
		if _, err := r.ReadAt(buf[:m], pos); err != nil && err != io.EOF {
			return nil, err
		}
		for i := m - 1; i >= 0; i-- {
			if buf[i] != '\n' {
				continue
			}
			found++
			if found == n {
				start = pos + i + 1
				break scan
			}
		}
	}
	out := make([]byte, size-start)
	if _, err := r.ReadAt(out, start); err != nil && err != io.EOF {
		return nil, err
	}
	return out, nil
}

// pollInterval is how often Follow checks the file for changes.
const pollInterval = 250 * time.Millisecond

// Follow writes data appended to path after the call starts to w until ctx is
// cancelled, then returns nil. It copes with the file not existing yet, with
// truncation (it restarts from offset 0) and with the file being replaced.
// It returns early only on a read or write error.
func Follow(ctx context.Context, path string, w io.Writer) error {
	return follow(ctx, path, w, pollInterval, nil)
}

func follow(ctx context.Context, path string, w io.Writer, interval time.Duration, started func()) error {
	var offset int64
	prev, err := os.Stat(path)
	switch {
	case err == nil:
		offset = prev.Size()
	case errors.Is(err, os.ErrNotExist):
		prev = nil
	default:
		return err
	}
	if started != nil {
		started()
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		info, err := os.Stat(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				prev, offset = nil, 0
				continue
			}
			return err
		}
		// A truncate followed by regrowth past offset within one interval is
		// indistinguishable from an append; rotation makes that unlikely.
		if info.Size() < offset || (prev != nil && !os.SameFile(prev, info)) {
			offset = 0
		}
		prev = info
		if info.Size() == offset {
			continue
		}
		n, err := copyFrom(path, offset, w)
		offset += n
		if err != nil {
			return err
		}
	}
}

func copyFrom(path string, offset int64, w io.Writer) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	defer f.Close()
	return io.Copy(w, io.NewSectionReader(f, offset, 1<<62))
}
