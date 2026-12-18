package smokepod

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

type suitePaths map[string]string

// Remember each prefix and its kind so a directory spelling cannot change
// between two otherwise disjoint paths, even on a case-sensitive host.
func (paths suitePaths) add(path string) error {
	if len(path) > 1024 || strings.Count(path, "/") >= 32 {
		return fmt.Errorf("path %s exceeds length or depth limit", suiteName(path))
	}
	var prefix string
	for part := range strings.SplitSeq(path, "/") {
		if !portableComponent(part) {
			return fmt.Errorf("unsafe path %s", suiteName(path))
		}
		prefix += part
		key := strings.ToLower(prefix)
		if prefix != path {
			prefix += "/"
		}
		if other, ok := paths[key]; ok && other != prefix {
			return fmt.Errorf("path %s conflicts with %s", suiteName(path), suiteName(other))
		}
		paths[key] = prefix
	}
	return nil
}

func portableComponent(name string) bool {
	if name == "" || len(name) > 255 || strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		return false
	}
	for _, r := range name {
		// ASCII avoids normalization aliases. Tilde can name an 8.3 alias.
		if r < 32 || r > 126 || strings.ContainsRune(`<>:"/\|?*~`, r) {
			return false
		}
	}
	base, _, _ := strings.Cut(strings.ToUpper(name), ".")
	base = strings.TrimRight(base, " ")
	switch base {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$", "CLOCK$":
		return false
	}
	return !(len(base) == 4 && (base[:3] == "COM" || base[:3] == "LPT") && base[3] >= '0' && base[3] <= '9')
}

func splitSuitePath(path string) (string, []string, error) {
	if path == "" {
		return "", nil, fmt.Errorf("provide a file or directory")
	}
	// Cleaning would erase a link or missing directory before Lstat sees it.
	raw := strings.TrimPrefix(path, filepath.VolumeName(path))
	var names []string
	parents := 0
	for part := range strings.SplitSeq(filepath.ToSlash(raw), "/") {
		switch part {
		case "", ".":
		case "..":
			if len(names) != 0 {
				return "", nil, fmt.Errorf("suite path cannot backtrack over a named component")
			}
			parents++
		default:
			names = append(names, part)
		}
	}
	if runtime.GOOS != "windows" {
		if filepath.IsAbs(path) {
			return "/", names, nil
		}
		// Let the kernel resolve leading parents without consulting PWD
		// or requiring the full working directory to fit in a pathname.
		if parents > 0 {
			return strings.Repeat("../", parents), names, nil
		}
		return ".", names, nil
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", nil, err
	}
	volume := filepath.VolumeName(abs)
	if len(volume) > 2 {
		return "", nil, fmt.Errorf("expected a local suite path")
	}
	anchor := volume + string(filepath.Separator)
	return anchor, strings.Split(strings.TrimPrefix(abs, anchor), string(filepath.Separator)), nil
}

func openSuite(path string) (*os.Root, string, error) {
	root, name, err := openLocalPath(path)
	if name == "" && err == nil {
		name = "suite.json"
	}
	return root, name, err
}

// A directory returns itself with an empty leaf. Only the suite loader
// supplies a default filename.
func openLocalPath(path string) (*os.Root, string, error) {
	anchor, parts, err := splitSuitePath(path)
	if err != nil {
		return nil, "", err
	}
	root, err := os.OpenRoot(anchor)
	if err != nil {
		return nil, "", err
	}
	for i, name := range parts {
		if name == "" {
			continue
		}
		info, err := root.Lstat(name)
		if err != nil {
			_ = root.Close()
			return nil, "", err
		}
		if i == len(parts)-1 && !info.IsDir() {
			if !info.Mode().IsRegular() || suiteLink(info) {
				_ = root.Close()
				return nil, "", fmt.Errorf("%q must be a regular file or directory without links", name)
			}
			return root, name, nil
		}
		next, err := suiteDirectory(root, name, info)
		_ = root.Close()
		if err != nil {
			return nil, "", err
		}
		root = next
	}
	return root, "", nil
}

func suiteDirectory(parent *os.Root, name string, before os.FileInfo) (*os.Root, error) {
	if !before.IsDir() || suiteLink(before) {
		return nil, fmt.Errorf("%q must be a directory without links", name)
	}
	// Keep the literal /. so Unix opens name as an intermediate directory
	// with O_DIRECTORY, even if a FIFO has replaced it since Lstat.
	child, err := parent.OpenRoot(name + "/.")
	if err != nil {
		return nil, err
	}
	after, err := child.Lstat(".")
	if err != nil || suiteLink(after) || !os.SameFile(before, after) {
		_ = child.Close()
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("directory %q changed during open", name)
	}
	return child, nil
}

func readSuiteFile(root *os.Root, path string, limit int64) ([]byte, error) {
	name, rest, hasMore := strings.Cut(path, "/")
	before, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if hasMore {
		child, err := suiteDirectory(root, name, before)
		if err != nil {
			return nil, err
		}
		defer func() { _ = child.Close() }()
		return readSuiteFile(child, rest, limit)
	}
	if !before.Mode().IsRegular() || suiteLink(before) {
		return nil, fmt.Errorf("%q must be a regular file without links", path)
	}
	f, err := root.OpenFile(name, suiteReadFlags, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || suiteLink(info) || !os.SameFile(before, info) {
		return nil, fmt.Errorf("%q changed during open", path)
	}
	if err := checkSuiteLinks(f, info); err != nil {
		return nil, err
	}
	if info.Size() < 0 || info.Size() > limit {
		return nil, fmt.Errorf("%q exceeds %d byte limit", path, limit)
	}
	data := make([]byte, info.Size()+1)
	n, err := io.ReadFull(f, data)
	if err != io.ErrUnexpectedEOF && err != io.EOF && err != nil {
		return nil, err
	}
	if int64(n) != info.Size() {
		return nil, fmt.Errorf("%q changed during read", path)
	}
	return data[:n], nil
}
