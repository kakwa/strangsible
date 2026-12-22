package cfg

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// CheckedProjectPath resolves a path against base, verifying it stays inside the project checkout and rejecting escapes, ".."
// and escaping symlinks (missing trailing components allowed). Callers should still confine the open (see api.PlaybookFile).
func CheckedProjectPath(root, base, configured, field string) (string, error) {
	if configured == "" {
		return "", fmt.Errorf("%s: empty path", field)
	}
	if strings.ContainsRune(configured, 0) {
		return "", fmt.Errorf("%s: path contains a NUL byte", field)
	}
	// Clean resolves ".." lexically, unlike the OS when a symlink precedes it, so reject ".." outright
	// instead of checking a different path than the one that will be opened.
	for _, part := range strings.Split(filepath.ToSlash(configured), "/") {
		if part == ".." {
			return "", fmt.Errorf("%s: path %q must not contain '..'", field, configured)
		}
	}

	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("%s: project checkout: %w", field, err)
	}
	if _, err := os.Stat(rootAbs); err != nil {
		return "", fmt.Errorf("%s: project checkout %q: %w", field, rootAbs, err)
	}

	var candidate string
	if filepath.IsAbs(configured) {
		candidate = filepath.Clean(configured)
	} else {
		baseAbs := base
		if baseAbs == "" {
			baseAbs = rootAbs
		}
		baseAbs, err = filepath.Abs(baseAbs)
		if err != nil {
			return "", fmt.Errorf("%s: base directory: %w", field, err)
		}
		candidate = filepath.Join(baseAbs, configured)
	}
	if !pathWithin(rootAbs, candidate) {
		return "", fmt.Errorf("%s: path %q escapes project checkout %q", field, configured, rootAbs)
	}

	rootReal, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		return "", fmt.Errorf("%s: resolve project checkout %q: %w", field, rootAbs, err)
	}
	canonical, err := canonicalExistingPrefix(candidate)
	if err != nil {
		return "", fmt.Errorf("%s: resolve path %q: %w", field, configured, err)
	}
	if !pathWithin(rootReal, canonical) {
		return "", fmt.Errorf("%s: path %q escapes project checkout through a symlink", field, configured)
	}
	// os.Root refuses absolute symlinks even when they point back inside, so reject them at load time:
	// the configuration cannot pass validation but fail at read time.
	if err := checkNoAbsoluteSymlink(rootAbs, candidate); err != nil {
		return "", fmt.Errorf("%s: path %q: %w", field, configured, err)
	}
	return candidate, nil
}

// checkNoAbsoluteSymlink rejects absolute symlink targets along path. Root is
// trusted and is not inspected; missing components cannot be symlinks yet.
func checkNoAbsoluteSymlink(root, path string) error {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return nil
	}
	current := root
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if part == "" || part == "." {
			continue
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			continue
		}
		target, err := os.Readlink(current)
		if err != nil {
			return err
		}
		if filepath.IsAbs(target) {
			return fmt.Errorf("absolute symlink %q", current)
		}
	}
	return nil
}

// canonicalExistingPrefix resolves symlinks in path's longest existing prefix and appends the missing tail lexically, validating
// paths whose files do not exist yet without letting a symlinked parent escape.
func canonicalExistingPrefix(path string) (string, error) {
	current := filepath.Clean(path)
	var tail []string
	for {
		if _, err := os.Lstat(current); err == nil {
			resolved, err := filepath.EvalSymlinks(current)
			if err != nil {
				return "", err
			}
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return resolved, nil
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", os.ErrNotExist
		}
		tail = append(tail, filepath.Base(current))
		current = parent
	}
}

// pathWithin reports whether path is root or one of its descendants.
func pathWithin(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel != ".." &&
		!strings.HasPrefix(rel, ".."+string(filepath.Separator)) &&
		!filepath.IsAbs(rel)
}
