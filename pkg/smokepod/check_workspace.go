package smokepod

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const maxExecutableBytes = 256 << 20

type executable struct {
	TargetIdentity
	info os.FileInfo
}

func digest(data []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

// Preserve the physical working directory and check the original components
// before any cleanup can hide a missing component or a link.
func localPath(path string) (string, error) {
	if path == "" || !utf8.ValidString(path) || strings.IndexByte(path, 0) >= 0 {
		return "", fmt.Errorf("invalid local path")
	}
	if runtime.GOOS == "windows" {
		if (filepath.VolumeName(path) != "" || os.IsPathSeparator(path[0])) && !filepath.IsAbs(path) {
			return "", fmt.Errorf("ambiguous Windows path")
		}
		for component := range strings.SplitSeq(filepath.ToSlash(strings.TrimPrefix(path, filepath.VolumeName(path))), "/") {
			if component != "" && component != "." && component != ".." && (strings.TrimRight(component, " .") != component || strings.ContainsAny(component, ":~") || !filepath.IsLocal(component)) {
				return "", fmt.Errorf("ambiguous Windows path component %s", suiteName(component))
			}
		}
	}
	anchor, names, err := splitSuitePath(path)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(anchor) {
		dir, err := os.Getwd()
		if err != nil {
			return "", err
		}
		dir, err = filepath.EvalSymlinks(dir)
		if err != nil {
			return "", err
		}
		anchor = filepath.Join(dir, anchor)
	}
	return filepath.Join(append([]string{anchor}, names...)...), nil
}

func openExecutable(path string, copyTo *os.File) (executable, error) {
	var exe executable
	if path == "" || !strings.Contains(filepath.ToSlash(path), "/") || filepath.Base(path) == "." ||
		strings.HasSuffix(filepath.ToSlash(path), "/") || strings.HasSuffix(filepath.ToSlash(path), "/.") {
		return exe, fmt.Errorf("provide an explicit executable path with a directory")
	}
	ext := strings.ToLower(filepath.Ext(path))
	if ext == ".bat" || ext == ".cmd" || runtime.GOOS == "windows" && ext != ".exe" {
		return exe, fmt.Errorf("provide a native executable (include .exe on Windows)")
	}
	path, err := localPath(path)
	if err != nil {
		return exe, err
	}
	root, name, err := openLocalPath(path)
	if err != nil {
		return exe, err
	}
	defer func() { _ = root.Close() }()
	if name != filepath.Base(path) {
		return exe, fmt.Errorf("expected a regular executable")
	}
	before, err := root.Lstat(name)
	if err != nil {
		return exe, err
	}
	if !before.Mode().IsRegular() || suiteLink(before) || before.Size() == 0 || before.Size() > maxExecutableBytes {
		return exe, fmt.Errorf("expected a regular file (1 to %d bytes)", maxExecutableBytes)
	}
	if !canExecute(path) {
		return exe, fmt.Errorf("cannot execute %s (check file permissions and whether the directory or temporary directory disallows execution)", suiteName(path))
	}
	file, err := root.OpenFile(name, suiteReadFlags, 0)
	if err != nil {
		return exe, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return exe, err
	}
	if !os.SameFile(before, info) || !info.Mode().IsRegular() || suiteLink(info) {
		return exe, fmt.Errorf("target changed during open")
	}
	if err := checkSuiteLinks(file, info); err != nil {
		return exe, err
	}
	h := sha256.New()
	var w io.Writer = h
	if copyTo != nil {
		w = io.MultiWriter(h, copyTo)
	}
	n, err := io.Copy(w, io.LimitReader(file, maxExecutableBytes+1))
	if err != nil {
		return exe, err
	}
	if n != before.Size() {
		return exe, fmt.Errorf("target changed during read")
	}
	return executable{TargetIdentity{Path: path, SHA256: fmt.Sprintf("%x", h.Sum(nil))}, info}, nil
}

func (e executable) verify(copyTo *os.File) error {
	now, err := openExecutable(e.Path, copyTo)
	if err != nil {
		return err
	}
	if !os.SameFile(e.info, now.info) || e.SHA256 != now.SHA256 {
		return fmt.Errorf("executable changed")
	}
	return nil
}

type workspace struct {
	base, dir, home, tmp string
	root                 *os.Root
	info, original       os.FileInfo
	homeInfo, tmpInfo    os.FileInfo
}

func cleanupWorkspaces(work []*workspace, deadline time.Time) error {
	var all error
	for _, w := range work {
		if w.root != nil {
			all = errors.Join(all, w.root.Close())
		}
		if err := w.remove(deadline); err != nil {
			all = errors.Join(all, fmt.Errorf("workspace cleanup incomplete at %s: %w", suiteName(w.base), err))
		}
		if !time.Now().Before(deadline) {
			return errors.Join(all, fmt.Errorf("workspace cleanup timeout: %w", context.DeadlineExceeded))
		}
	}
	return all
}

func (w *workspace) remove(deadline time.Time) (err error) {
	if !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	parent, err := os.OpenRoot(filepath.Dir(w.base))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, parent.Close()) }()
	name := filepath.Base(w.base)
	current, err := parent.Lstat(name)
	if err != nil || w.info == nil || !os.SameFile(w.info, current) || suiteLink(current) {
		return errors.Join(fmt.Errorf("workspace replaced"), err)
	}
	if err := emptyWorkspace(parent, name, current, deadline); err != nil {
		return err
	}
	if !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return parent.Remove(name)
}

func emptyWorkspace(parent *os.Root, name string, info os.FileInfo, deadline time.Time) (err error) {
	root, err := suiteDirectory(parent, name, info)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	// Deletions can reorder a directory. Reopen it for each bounded batch.
	for time.Now().Before(deadline) {
		dir, err := root.Open(".")
		if err != nil {
			return err
		}
		names, err := dir.Readdirnames(128)
		if err == io.EOF {
			return dir.Close()
		}
		if err = errors.Join(err, dir.Close()); err != nil {
			return err
		}
		for _, child := range names {
			if !time.Now().Before(deadline) {
				return context.DeadlineExceeded
			}
			removeErr := removeWorkspaceEntry(root, child, deadline)
			if removeErr == nil {
				continue
			}
			entry, err := root.Lstat(child)
			if err != nil || !entry.IsDir() || suiteLink(entry) {
				return errors.Join(removeErr, err)
			}
			if err := emptyWorkspace(root, child, entry, deadline); err != nil {
				return err
			}
			if !time.Now().Before(deadline) {
				return context.DeadlineExceeded
			}
			if err := root.Remove(child); err != nil {
				return err
			}
		}
	}
	return context.DeadlineExceeded
}

func prepareWorkspace(ctx context.Context, c resolvedCase) (w *workspace, err error) {
	parent, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return nil, err
	}
	parent, err = filepath.Abs(parent)
	if err != nil {
		return nil, err
	}
	base, err := os.MkdirTemp(parent, "smokepod-")
	if err != nil {
		return nil, err
	}
	// Return partially prepared work to the caller's shared cleanup budget.
	w = &workspace{base: base, dir: filepath.Join(base, "work"), home: filepath.Join(base, "home"), tmp: filepath.Join(base, "tmp")}
	w.info, err = os.Lstat(base)
	if err != nil {
		return w, err
	}
	for _, d := range []string{w.dir, w.home, w.tmp, filepath.Join(base, "probe")} {
		if err = os.Mkdir(d, 0700); err != nil {
			return w, err
		}
	}
	w.homeInfo, err = os.Lstat(w.home)
	if err != nil {
		return w, err
	}
	w.tmpInfo, err = os.Lstat(w.tmp)
	if err != nil {
		return w, err
	}
	root, err := os.OpenRoot(w.dir)
	if err != nil {
		return w, err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	w.original, err = root.Lstat(".")
	if err != nil {
		return w, err
	}
	// Prove that all output paths can coexist without creating them in work.
	probe, err := os.OpenRoot(filepath.Join(base, "probe"))
	if err != nil {
		return w, err
	}
	defer func() { err = errors.Join(err, probe.Close()) }()
	paths := maps.Clone(c.Files)
	for _, step := range c.Steps {
		maps.Copy(paths, step.Files)
	}
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		if err = ctx.Err(); err != nil {
			return w, err
		}
		if err = writeExclusive(probe, path, nil); err != nil {
			return w, fmt.Errorf("file %s: %w", suiteName(path), err)
		}
		if data, ok := c.Input[path]; ok {
			if err = writeExclusive(root, path, data); err != nil {
				return w, err
			}
		}
	}
	return w, nil
}

func writeExclusive(root *os.Root, path string, data []byte) error {
	if dir := filepath.Dir(path); dir != "." {
		if err := root.MkdirAll(dir, 0700); err != nil {
			return err
		}
	}
	f, err := root.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}

func (w *workspace) verify() error {
	info, err := os.Lstat(w.base)
	if err != nil || suiteLink(info) || !os.SameFile(info, w.info) {
		return fmt.Errorf("workspace changed")
	}
	info, err = os.Lstat(w.dir)
	if err != nil || suiteLink(info) || !os.SameFile(w.original, info) {
		return fmt.Errorf("work directory changed")
	}
	return nil
}

func (w *workspace) executablePath(target executable) string {
	return filepath.Join(w.base, "bin", filepath.Base(target.Path))
}

func (w *workspace) stage(target executable, c resolvedCase) (executable, error) {
	var zero executable
	if err := w.verify(); err != nil {
		return zero, err
	}
	root, err := os.OpenRoot(w.dir)
	if err != nil {
		return zero, err
	}
	w.root = root
	info, err := root.Lstat(".")
	if err != nil || !os.SameFile(w.original, info) {
		return zero, fmt.Errorf("work directory changed")
	}
	for path, want := range c.Input {
		got, err := readSuiteFile(w.root, path, maxReferenceBytes)
		if err != nil || !bytes.Equal(got, want) {
			return zero, fmt.Errorf("input %s changed", suiteName(path))
		}
	}
	path := w.executablePath(target)
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
		return zero, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0700)
	if err != nil {
		return zero, err
	}
	if err := errors.Join(target.verify(f), f.Close()); err != nil {
		return zero, err
	}
	staged, err := openExecutable(path, nil)
	if err != nil {
		return zero, err
	}
	if staged.SHA256 != target.SHA256 {
		return zero, fmt.Errorf("staged executable changed")
	}
	return staged, nil
}

func (w *workspace) environment() []string {
	env := []string{"HOME=" + w.home, "LANG=C", "LC_ALL=C", "TEMP=" + w.tmp, "TMP=" + w.tmp, "TMPDIR=" + w.tmp}
	if runtime.GOOS == "windows" {
		env = append(env, "SystemRoot="+os.Getenv("SystemRoot"), "USERPROFILE="+w.home)
	}
	return env
}

// Keep each verified parent open for a group of files after the command
// has stopped. Confirm it still names the same directory on the way out.
func inspectParent(root *os.Root, dir string, inspect func(*os.Root, string)) error {
	if dir == "" {
		inspect(root, "")
		return nil
	}
	name, rest, _ := strings.Cut(dir, "/")
	before, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		inspect(root, dir)
		return nil
	}
	if err != nil {
		return err
	}
	child, err := suiteDirectory(root, name, before)
	if err != nil {
		return err
	}
	err = inspectParent(child, rest, inspect)
	after, statErr := root.Lstat(name)
	if statErr != nil || suiteLink(after) || !os.SameFile(before, after) {
		err = errors.Join(err, fmt.Errorf("directory %q changed during inspection", name))
	}
	return errors.Join(err, child.Close())
}

func observeFile(root *os.Root, path string, limit int64) (string, []byte, error) {
	name, rest, more := strings.Cut(path, "/")
	before, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return "absent", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	if suiteLink(before) {
		return "", nil, fmt.Errorf("link or reparse point %q", name)
	}
	if more {
		child, err := suiteDirectory(root, name, before)
		if err != nil {
			return "", nil, err
		}
		defer func() { _ = child.Close() }()
		return observeFile(child, rest, limit)
	}
	if before.IsDir() {
		return "directory", nil, nil
	}
	if !before.Mode().IsRegular() {
		return "special", nil, nil
	}
	data, err := readSuiteFile(root, name, limit)
	if err != nil {
		return "", nil, err
	}
	after, err := root.Lstat(name)
	if err != nil || suiteLink(after) || !os.SameFile(before, after) {
		return "", nil, fmt.Errorf("file changed during inspection")
	}
	return "file", data, nil
}
