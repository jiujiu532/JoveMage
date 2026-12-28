// Package jsonio 提供 UTF-8 JSON 的原子写入与恢复读取原语。
//
// 它与 Python services/json_file.py 的语义对齐：临时文件 + 原子替换、可选
// `<path>.bak` 恢复副本、HTML 不转义、缩进两个空格、写入失败不遗留 tmp。
// 读取使用 json.Decoder + UseNumber，unknown 字段中的大整数保留为 json.Number，
// 避免 round-trip 丢精度。本包只处理裸 payload（live 文件），不把数据包进
// snapshot envelope —— envelope 属于 internal/state 的职责。
package jsonio

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
)

const (
	// BackupSuffix 是恢复副本后缀，与 Python write_json_file 的 `.bak` 一致。
	BackupSuffix = ".bak"
	// DefaultIndent 与 Python json.dumps(..., indent=2) 对齐。
	DefaultIndent = "  "
	// DefaultPerm 是写出的 JSON 文件默认权限。
	DefaultPerm os.FileMode = 0o644
)

var (
	writeSeq  atomic.Uint64
	pathLocks sync.Map // map[string]*sync.Mutex，WriteJSON 按路径互斥

	// renameFile / removeFile / syncFile 是底层文件操作的间接层，供故障注入测试
	// 在 replaceFile 的 Windows 回退或单文件挂载回退路径上模拟失败。
	renameFile = os.Rename
	removeFile = os.Remove
	syncFile   = func(f *os.File) error { return f.Sync() }
	// windowsReplaceFallback 控制 replaceFile 的"先移开旧文件再替换"回退。仅
	// Windows 默认开启（rename-over-existing 可能因目标被短暂占用失败）；测试可
	// 显式开启以在任何平台验证故障注入。
	windowsReplaceFallback = runtime.GOOS == "windows"
)

// BackupPath 返回 `<path>.bak` 恢复副本路径。
func BackupPath(path string) string {
	return path + BackupSuffix
}

// WriteOption 控制 WriteJSON 的行为。
type WriteOption func(*writeOptions)

type writeOptions struct {
	indent     string
	perm       os.FileMode
	backup     bool
	sync       bool
	escapeHTML bool
}

// WithIndent 设置 JSON 缩进，默认两个空格。
func WithIndent(indent string) WriteOption {
	return func(o *writeOptions) { o.indent = indent }
}

// WithBackup 在替换主文件后同步写一份 `<path>.bak` 恢复副本。
func WithBackup() WriteOption {
	return func(o *writeOptions) { o.backup = true }
}

// WithSync 在 rename 前 fsync 临时文件，提高断电持久性；Windows 上尽力而为。
func WithSync() WriteOption {
	return func(o *writeOptions) { o.sync = true }
}

// WithPerm 设置写出的文件权限，默认 0o644。
func WithPerm(perm os.FileMode) WriteOption {
	return func(o *writeOptions) { o.perm = perm }
}

// WithEscapeHTML 控制 JSON 字符串中的 HTML 字符（<、>、& 等）是否转义。默认
// 不转义（与 Python write_json_file 的 HTML 不转义对齐）；需要兼容 Go
// json.MarshalIndent 默认转义的调用方（如 internal/media 的媒体索引）显式传入
// true，保持既有文件格式不漂移。
func WithEscapeHTML(escape bool) WriteOption {
	return func(o *writeOptions) { o.escapeHTML = escape }
}

// WriteJSON 把 value 序列化为 UTF-8、HTML 不转义、带缩进的 JSON，并通过同目录
// 临时文件 + 原子替换写入 path；成功后可选的写一份 `.bak` 恢复副本。
// 同一 path 的写入在进程内按路径互斥，避免主文件与 `.bak` 交叉。
// 出错时不遗留 tmp 文件，也不破坏已有主文件。ctx 在写入前与替换前被检查。
// 若启用 WithBackup 而 `.bak` 写入失败，返回 *BackupError（主文件可能已替换
// 成功），调用方可用 errors.As 区分主文件成功但恢复副本缺失的 degraded 状态。
func WriteJSON(ctx context.Context, path string, value any, options ...WriteOption) error {
	unlock := lockPath(path)
	defer unlock()
	if err := checkContext(ctx); err != nil {
		return err
	}
	opts := writeOptions{indent: DefaultIndent, perm: DefaultPerm}
	for _, opt := range options {
		opt(&opts)
	}
	payload, err := marshal(value, opts.indent, opts.escapeHTML)
	if err != nil {
		return fmt.Errorf("jsonio: encode %s: %w", path, err)
	}
	fileOpts := WriteFileOptions{Perm: opts.perm, Sync: opts.sync}
	if err := WriteFileAtomic(ctx, path, payload, fileOpts); err != nil {
		return err
	}
	if !opts.backup {
		return nil
	}
	if err := WriteFileAtomic(ctx, BackupPath(path), payload, fileOpts); err != nil {
		return &BackupError{Path: path, Backup: BackupPath(path), Err: err}
	}
	return nil
}

// BackupError 表示主文件已成功替换，但 `.bak` 恢复副本写入失败。
type BackupError struct {
	Path   string
	Backup string
	Err    error
}

func (e *BackupError) Error() string {
	return fmt.Sprintf("jsonio: primary %s replaced but backup %s failed: %v", e.Path, e.Backup, e.Err)
}

func (e *BackupError) Unwrap() error { return e.Err }

// WriteFileOptions 控制 WriteFileAtomic 的行为。
type WriteFileOptions struct {
	// Perm 是文件权限，0 表示使用 DefaultPerm。
	Perm os.FileMode
	// Sync 在 rename 前 fsync 临时文件。
	Sync bool
}

// WriteFileAtomic 把 payload 通过同目录临时文件原子替换 path。写入失败会清理
// 临时文件；Windows 上 rename 因目标被短暂占用而失败时，replaceFile 会先把旧
// 文件移开再替换，保证失败不丢失旧文件。
// 注意：WriteFileAtomic 不参与 WriteJSON 的按路径互斥，直接并发调用同一 path
// 的调用方需自行加锁。
func WriteFileAtomic(ctx context.Context, path string, payload []byte, opts WriteFileOptions) error {
	if err := checkContext(ctx); err != nil {
		return err
	}
	if opts.Perm == 0 {
		opts.Perm = DefaultPerm
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("jsonio: mkdir %s: %w", dir, err)
	}
	tmp := filepath.Join(dir, "."+filepath.Base(path)+"."+
		strconv.Itoa(os.Getpid())+"."+
		strconv.FormatUint(writeSeq.Add(1), 10)+".tmp")
	file, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, opts.Perm)
	if err != nil {
		return fmt.Errorf("jsonio: create tmp %s: %w", tmp, err)
	}
	_, werr := file.Write(payload)
	if werr == nil && opts.Sync {
		werr = file.Sync()
	}
	cerr := file.Close()
	if werr != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("jsonio: write tmp %s: %w", tmp, werr)
	}
	if cerr != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("jsonio: close tmp %s: %w", tmp, cerr)
	}
	if err := checkContext(ctx); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := replaceFile(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// ReplaceError 表示临时文件无法替换到目标路径。
type ReplaceError struct {
	Temp   string
	Target string
	Err    error
}

func (e *ReplaceError) Error() string {
	return fmt.Sprintf("jsonio: replace %s onto %s: %v", e.Temp, e.Target, e.Err)
}

func (e *ReplaceError) Unwrap() error { return e.Err }

// replaceFile 优先直接 rename（Unix 上为原子替换）。Windows 上 rename 可能因
// 目标文件被短暂占用（AV/读取器/索引器）而失败：此时绝不能先删除唯一旧目标，
// 而是先把旧文件移到一个 aside 路径（内容保留），再把临时文件 rename 到目标；
// 若第二次 rename 仍失败，则把 aside 移回目标恢复旧主文件。这样任何失败路径
// 都不会丢失旧文件。目标为目录时不走该回退（目录是配置错误，不应被文件替换）。
func replaceFile(tmp, target string) error {
	renameErr := renameFile(tmp, target)
	if renameErr == nil {
		return nil
	}
	// Linux Docker 单文件挂载（如 - ./config.json:/app/config.json）下目标路径本身是 VFS 挂载点，
	// rename(tmp, target) 会返回 EBUSY 或 EXDEV。若目标确认为已存在的普通文件，回退为原地截断写入 + fsync，
	// 避免配置更新/改密失败触发 Store 永久 503 fail-closed；若回退写入或 fsync 失败，必须返回真实错误不得静默吞掉。
	if isBindMountRenameError(renameErr) {
		if info, statErr := os.Lstat(target); statErr == nil && info.Mode().IsRegular() {
			if copyErr := overwriteMountedRegularFile(tmp, target, info.Mode().Perm()); copyErr == nil {
				_ = removeFile(tmp)
				return nil
			} else {
				return &ReplaceError{
					Temp:   tmp,
					Target: target,
					Err:    fmt.Errorf("bind-mount overwrite fallback failed after %v: %w", renameErr, copyErr),
				}
			}
		}
	}
	if !windowsReplaceFallback {
		return &ReplaceError{Temp: tmp, Target: target, Err: renameErr}
	}
	if info, statErr := os.Lstat(target); statErr == nil && info.IsDir() {
		// 目标为目录：保持原状，不做移开-替换，避免用文件覆盖目录。
		return &ReplaceError{Temp: tmp, Target: target, Err: renameErr}
	}
	aside := filepath.Join(filepath.Dir(target), "."+filepath.Base(target)+".old")
	// 清理上次崩溃遗留的 stale aside；失败时 rename(target, aside) 会因目标已存在
	// 而失败，此时保持 target 原状（fail-closed）。
	_ = removeFile(aside)
	if moveErr := renameFile(target, aside); moveErr != nil {
		// 连旧文件都无法移开：什么都不删，target 保持原状。
		return &ReplaceError{Temp: tmp, Target: target, Err: renameErr}
	}
	if retryErr := renameFile(tmp, target); retryErr != nil {
		if restoreErr := renameFile(aside, target); restoreErr != nil {
			// 极罕见：两侧都失败。旧文件保留在 aside，错误信息给出 aside 路径以便
			// 人工恢复；tmp 仍持有新数据，调用方决定是否清理。
			return &ReplaceError{Temp: tmp, Target: target, Err: fmt.Errorf(
				"replace %s -> %s failed (%v) and restoring old file %s -> %s failed (%v); old file kept at %s",
				tmp, target, retryErr, aside, target, restoreErr, aside)}
		}
		return &ReplaceError{Temp: tmp, Target: target, Err: retryErr}
	}
	// 成功替换：移除 aside。失败只留下孤立 aside，不丢新主文件。
	_ = removeFile(aside)
	return nil
}

func isBindMountRenameError(err error) bool {
	return errors.Is(err, syscall.EBUSY) || errors.Is(err, syscall.EXDEV)
}

func overwriteMountedRegularFile(tmp, target string, perm os.FileMode) error {
	payload, err := os.ReadFile(tmp)
	if err != nil {
		return err
	}
	if perm == 0 {
		perm = DefaultPerm
	}
	f, err := os.OpenFile(target, os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	n, werr := f.Write(payload)
	if werr == nil && n != len(payload) {
		werr = io.ErrShortWrite
	}
	if werr == nil {
		if syncErr := syncFile(f); syncErr != nil {
			werr = syncErr
		}
	}
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}

func lockPath(path string) func() {
	actual, _ := pathLocks.LoadOrStore(path, &sync.Mutex{})
	mu := actual.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func marshal(value any, indent string, escapeHTML bool) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(escapeHTML)
	enc.SetIndent("", indent)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// decodeJSON 使用 json.Decoder + UseNumber 解码，unknown 字段中的数字保留为
// json.Number；同时拒绝第一个值之后的尾部内容，与 json.Unmarshal 行为一致。
func decodeJSON(raw []byte, dest any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(dest); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		if err == nil {
			return errors.New("jsonio: trailing data after JSON value")
		}
		return err
	}
	return nil
}

// Unmarshal 解码 UTF-8 JSON 到 dest，与 json.Unmarshal 行为对齐，但数字字段
// 解码为 json.Number，保留 >2^53 的大整数精度。存储/配置读取路径统一复用它。
func Unmarshal(raw []byte, dest any) error {
	return decodeJSON(raw, dest)
}

// compactJSON 返回 value 的 canonical 紧凑 JSON（HTML 不转义、无末尾换行），
// 用于 checksum。encoding/json 会按 key 排序 map，因此同一值在任何迭代顺序
// 下输出都稳定；json.Number 按其字面量编码，大整数 round-trip 不丢精度。
func compactJSON(value any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	raw := buf.Bytes()
	if n := len(raw); n > 0 && raw[n-1] == '\n' {
		raw = raw[:n-1]
	}
	return raw, nil
}

// Checksum 返回 value 的 canonical 紧凑 JSON 的 SHA-256 hex 摘要。
func Checksum(value any) (string, error) {
	raw, err := compactJSON(value)
	if err != nil {
		return "", err
	}
	return checksumBytes(raw), nil
}

// ChecksumFile 返回文件内容的 SHA-256 hex 摘要。
func ChecksumFile(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return checksumBytes(raw), nil
}

func checksumBytes(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ReadStatus 描述一次读取的来源与恢复情况。
type ReadStatus struct {
	Recovered bool   // true 表示主文件不可用，改读了 `.bak`
	Path      string // 实际读取的文件
	Primary   string // 主文件路径
	UsedBak   bool   // 是否读取了备份文件
}

// ReadError 表示主文件与 `.bak` 都不可用时收集到的错误。
type ReadError struct {
	Path       string
	PrimaryErr error
	BackupErr  error
}

func (e *ReadError) Error() string {
	var parts []string
	if e.PrimaryErr != nil {
		parts = append(parts, fmt.Sprintf("primary %s: %v", e.Path, e.PrimaryErr))
	}
	if e.BackupErr != nil {
		parts = append(parts, fmt.Sprintf("backup %s: %v", BackupPath(e.Path), e.BackupErr))
	}
	return "jsonio: cannot read JSON: " + strings.Join(parts, "; ")
}

// Unwrap 允许 errors.Is(err, os.ErrNotExist) 判断主文件缺失。
func (e *ReadError) Unwrap() error { return e.PrimaryErr }

// IsReadNotExist 报告 err 是否表示主文件与 `.bak` 都不存在（数据域尚未写入过），
// 而非其中一个存在但损坏。调用方用于区分"首次初始化可返回空数据"与"数据损坏
// 必须 fail-closed"。非 *ReadError 的 error 直接按 errors.Is(err, os.ErrNotExist)
// 判断。
func IsReadNotExist(err error) bool {
	if err == nil {
		return false
	}
	var readErr *ReadError
	if !errors.As(err, &readErr) {
		return errors.Is(err, os.ErrNotExist)
	}
	return errors.Is(readErr.PrimaryErr, os.ErrNotExist) &&
		errors.Is(readErr.BackupErr, os.ErrNotExist)
}

// ReadJSON 读取 UTF-8 JSON 到 dest。主文件缺失/损坏/为目录时回退 `<path>.bak`；
// 两者都不可用时返回 *ReadError，此时 dest 的内容不可依赖，调用方必须丢弃。
// 数字字段解码为 json.Number（UseNumber），保留大整数精度。返回的 ReadStatus
// 用于观察本次是否发生了恢复（Recovered）。
func ReadJSON(path string, dest any) (ReadStatus, error) {
	status := ReadStatus{Primary: path}
	readErr := &ReadError{Path: path}
	primaryRaw, primaryErr := os.ReadFile(path)
	if primaryErr == nil {
		if err := decodeJSON(primaryRaw, dest); err == nil {
			status.Path = path
			return status, nil
		} else {
			readErr.PrimaryErr = fmt.Errorf("%s corrupt: %w", path, err)
		}
	} else {
		readErr.PrimaryErr = primaryErr
	}
	bak := BackupPath(path)
	backupRaw, backupErr := os.ReadFile(bak)
	if backupErr == nil {
		if err := decodeJSON(backupRaw, dest); err == nil {
			status.Recovered = true
			status.UsedBak = true
			status.Path = bak
			return status, nil
		} else {
			readErr.BackupErr = fmt.Errorf("%s corrupt: %w", bak, err)
		}
	} else {
		readErr.BackupErr = backupErr
	}
	return status, readErr
}

// ReadJSONObject 读取 JSON 对象；主文件为对象失败时回退 `.bak`。
func ReadJSONObject(path string) (map[string]any, ReadStatus, error) {
	var out map[string]any
	status, err := ReadJSON(path, &out)
	if err != nil {
		return nil, status, err
	}
	if out == nil {
		out = map[string]any{}
	}
	return out, status, nil
}

// ReadJSONList 读取 JSON 数组；主文件为数组失败时回退 `.bak`。
func ReadJSONList(path string) ([]any, ReadStatus, error) {
	var out []any
	status, err := ReadJSON(path, &out)
	if err != nil {
		return nil, status, err
	}
	if out == nil {
		out = []any{}
	}
	return out, status, nil
}

func checkContext(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
		return nil
	}
}
