package media

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

var (
	ErrInvalidPath = errors.New("invalid media path")
	ErrPathEscape  = errors.New("media path escapes root")
	ErrNotFound    = errors.New("media not found")
)

// NormalizeRelativePath 统一相对路径：正斜杠、去掉首部斜杠，拒绝绝对路径、
// 空段、`.`/`..`、盘符和分隔符逃逸。返回 POSIX 相对路径。
func NormalizeRelativePath(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", ErrInvalidPath
	}
	value = strings.ReplaceAll(value, "\\", "/")
	if looksAbsolute(value) {
		return "", ErrInvalidPath
	}
	value = strings.TrimLeft(value, "/")
	if value == "" {
		return "", ErrInvalidPath
	}
	parts := strings.Split(value, "/")
	clean := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return "", ErrInvalidPath
		}
		if strings.ContainsRune(part, 0) {
			return "", ErrInvalidPath
		}
		if isWindowsReserved(part) {
			return "", ErrInvalidPath
		}
		clean = append(clean, part)
	}
	if len(clean) == 0 {
		return "", ErrInvalidPath
	}
	return strings.Join(clean, "/"), nil
}

// ResolveUnderRoot 把相对路径解析到 root 下的绝对路径，并拒绝 symlink/root 逃逸。
// 允许目标尚不存在（供 save 使用），但已存在的每一级若是 symlink，解析后必须仍在 root 内。
func ResolveUnderRoot(root, rel string) (string, error) {
	normalized, err := NormalizeRelativePath(rel)
	if err != nil {
		return "", err
	}
	absRoot, err := absCleanRoot(root)
	if err != nil {
		return "", err
	}
	current := absRoot
	for _, part := range strings.Split(normalized, "/") {
		next := filepath.Join(current, part)
		info, err := os.Lstat(next)
		if err != nil {
			if os.IsNotExist(err) {
				current = next
				continue
			}
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := filepath.EvalSymlinks(next)
			if err != nil {
				return "", ErrPathEscape
			}
			target, err = filepath.Abs(target)
			if err != nil {
				return "", err
			}
			target = filepath.Clean(target)
			if !isInside(absRoot, target) {
				return "", ErrPathEscape
			}
			current = target
			continue
		}
		current = next
		if !isInside(absRoot, current) {
			return "", ErrPathEscape
		}
	}
	if !isInside(absRoot, current) {
		return "", ErrPathEscape
	}
	return current, nil
}

func absCleanRoot(root string) (string, error) {
	if strings.TrimSpace(root) == "" {
		return "", ErrInvalidPath
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	absRoot = filepath.Clean(absRoot)
	if resolved, err := filepath.EvalSymlinks(absRoot); err == nil && resolved != "" {
		absRoot = filepath.Clean(resolved)
	} else if parentResolved, perr := filepath.EvalSymlinks(filepath.Dir(absRoot)); perr == nil && parentResolved != "" {
		absRoot = filepath.Clean(filepath.Join(parentResolved, filepath.Base(absRoot)))
	}
	return absRoot, nil
}

func isInside(root, path string) bool {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	pathAbs, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	rootAbs = filepath.Clean(rootAbs)
	pathAbs = filepath.Clean(pathAbs)
	if runtimeGOOSWindows() {
		rootAbs = strings.ToLower(rootAbs)
		pathAbs = strings.ToLower(pathAbs)
	}
	rel, err := filepath.Rel(rootAbs, pathAbs)
	if err != nil {
		return false
	}
	relSlash := filepath.ToSlash(rel)
	if relSlash == "." {
		return true
	}
	if relSlash == ".." || strings.HasPrefix(relSlash, "../") {
		return false
	}
	return true
}

func runtimeGOOSWindows() bool {
	return filepath.Separator == '\\'
}

func looksAbsolute(value string) bool {
	if filepath.IsAbs(value) {
		return true
	}
	if strings.HasPrefix(value, "/") || strings.HasPrefix(value, "\\") {
		return true
	}
	if strings.HasPrefix(value, "//") {
		return true
	}
	if len(value) >= 2 && unicode.IsLetter(rune(value[0])) && value[1] == ':' {
		return true
	}
	return false
}

func isWindowsReserved(part string) bool {
	name := part
	if i := strings.LastIndex(part, "."); i > 0 {
		name = part[:i]
	}
	switch strings.ToUpper(name) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	default:
		return false
	}
}
