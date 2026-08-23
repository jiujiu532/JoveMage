package version

import (
	"os"
	"path/filepath"
	"strings"
)

const Fallback = "0.0.0"

// Read 读取 VERSION 文件；缺失或空内容时返回 0.0.0，与 Python ConfigStore.app_version 一致。
func Read(path string) string {
	if strings.TrimSpace(path) == "" {
		return Fallback
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return Fallback
	}
	value := strings.TrimSpace(string(raw))
	if value == "" {
		return Fallback
	}
	return value
}

// Resolve 解析 VERSION 路径。
//
// 绝对路径或显式相对路径（含分隔符 / 当前目录 / 上级目录）尊重调用方传入值，
// 用于 -version-file。裸文件名（默认 VERSION）会按可执行文件目录、其上级、
// 当前工作目录依次查找，避免从其他 cwd 启动读不到仓库 VERSION。
func Resolve(path string) string {
	return resolveFrom(path, searchRoots())
}

func resolveFrom(path string, roots []string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		path = "VERSION"
	}
	if filepath.IsAbs(path) || isExplicitRelative(path) {
		return path
	}
	if found := firstExisting(roots, path); found != "" {
		return found
	}
	return path
}

func isExplicitRelative(path string) bool {
	cleaned := filepath.ToSlash(path)
	return strings.Contains(cleaned, "/") || strings.HasPrefix(cleaned, ".")
}

func searchRoots() []string {
	roots := make([]string, 0, 4)
	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		roots = append(roots, exeDir, filepath.Dir(exeDir))
	}
	if cwd, err := os.Getwd(); err == nil {
		roots = append(roots, cwd)
	}
	return uniqueExisting(roots)
}

func firstExisting(roots []string, name string) string {
	for _, root := range roots {
		candidate := filepath.Join(root, name)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	return ""
}

func uniqueExisting(paths []string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(paths))
	for _, path := range paths {
		abs, err := filepath.Abs(path)
		if err != nil {
			continue
		}
		if _, ok := seen[abs]; ok {
			continue
		}
		seen[abs] = struct{}{}
		out = append(out, abs)
	}
	return out
}
