package media

// 本文件实现 Track B 图片任务跨重启持久化闭环的 durable 仓库：Python 兼容的
// `data/image_tasks.json`。
//
// 形状与 Python services/image_task_service.py 完全对齐：
//   - 根对象 `{"tasks": [...]}`，items 按 updated_at 降序（Python _save_locked）。
//   - 每条任务记录含 Python 兼容字段：id/owner_id/status/mode/model/n/size/quality/
//     resolution/created_at/updated_at/created_ts/updated_ts/duration_ms/data/usage/
//     error；Go 额外写入 prompt/client_fingerprint/progress 三个附加字段（仅用于
//     checkpoint/指纹与进度恢复，Python _load_locked 会忽略它们，不影响互操作）。
//   - status 使用 Python 投影：queued|running|success|error。
//
// 恢复语义对齐 Python __init__ 的 _recover_unfinished_locked()：queued/running 的
// 未完成任务在重启后统一标记为 error，文案为 "服务已重启，未完成的图片任务已中断"，
// 实现 PRD 的「安全恢复或明确终止」。
//
// 安全约束与 usage/domain.go 一致：
//   - 每次写前 strict reload 最新文件（主文件坏走 `.bak`；主备都不存在才初始化为
//     空；任一存在但主备均不可解码时 fail-closed，禁止用空列表覆盖损坏数据）。
//   - 原子写（jsonio.WriteJSON WithBackup）+ read-back/checksum 校验；BackupError
//     视为 committed-degraded，以 primary read-back 为准推进，不得错误恢复旧快照。
//   - 其它写/read-back/checksum 失败用写前快照恢复；恢复失败后仓库 fail-closed，
//     后续写全部拒绝。
//   - 本仓库只做文件 IO，不访问真实网络、WebDAV/R2、数据库，也不创建生产 data/
//     路径；路径由调用方显式注入（测试使用 TempDir）。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/tasks"
)

const (
	// imageTaskStoreRestoreTimeout 保证写失败后的快照恢复有界。
	imageTaskStoreRestoreTimeout = 5 * time.Second
	// imageTaskInterruptedMessage 是重启中断任务的错误文案，与 Python
	// _recover_unfinished_locked 完全一致。
	imageTaskInterruptedMessage = "服务已重启，未完成的图片任务已中断"
)

// ImageTaskRecoverResult 描述一次 durable 恢复的结果。
type ImageTaskRecoverResult struct {
	Path        string
	Loaded      int  // 从文件中恢复的任务记录数
	Interrupted int  // 因重启被明确终止（queued/running → error）的任务数
	Degraded    bool // 主文件损坏，改读了 `.bak`
}

// ImageTaskStore 是 `data/image_tasks.json` 的 durable 仓库。所有写经 mu 串行，
// 每次写先 strict reload 最新文件再原子重写，保证 unknown 字段与外部并发写入
// （Python 进程）不丢。
type ImageTaskStore struct {
	path string

	// writeFn 是低层原子写边界；nil 时使用 writeImageTaskAtomic（primary + `.bak`）。
	// 测试通过它注入写故障（BackupError / read-back / checksum 校验路径）。
	writeFn func(ctx context.Context, path string, records []map[string]any) error

	mu             sync.Mutex
	records        map[string]map[string]any // key = owner:task_id
	unavailableErr error
}

// NewImageTaskStore 构造 durable 仓库。path 为空时不执行任何 IO（Upsert 返回
// UnavailableError）。调用方需显式 Recover 加载既有数据。
func NewImageTaskStore(path string) (*ImageTaskStore, error) {
	return &ImageTaskStore{
		path:    strings.TrimSpace(path),
		records: map[string]map[string]any{},
	}, nil
}

// Path 返回仓库文件路径（空串表示未启用持久化）。
func (s *ImageTaskStore) Path() string {
	if s == nil {
		return ""
	}
	return s.path
}

// Recover 从磁盘加载任务记录并执行 Python 对齐的重启恢复：queued/running 任务标记
// 为 error（文案 imageTaskInterruptedMessage）。文件缺失视为首次初始化；主文件损坏
// 但 `.bak` 有效时从备份恢复并标记 Degraded；两者均坏 fail-closed 返回错误。若有
// 中断任务，会立即把纠正结果写回文件，避免每次重启重复解释旧 running 状态。
func (s *ImageTaskStore) Recover() (ImageTaskRecoverResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	path := s.path
	result := ImageTaskRecoverResult{Path: path}
	if path == "" {
		return result, nil
	}
	if s.unavailableErr != nil {
		return result, &ImageTaskUnavailableError{Err: fmt.Errorf("image task store unavailable: %w", s.unavailableErr)}
	}
	records, exists, status, err := readImageTaskSnapshot(path)
	if err != nil {
		s.unavailableErr = err
		return result, &ImageTaskUnavailableError{Err: fmt.Errorf("image task store recovery failed: %w", err)}
	}
	if !exists {
		s.records = map[string]map[string]any{}
		return result, nil
	}
	result.Loaded = len(records)
	result.Degraded = status.Recovered
	// 保存写前快照：纠正中断状态前先克隆原记录，写失败时恢复原样而不是把半纠正
	// 结果当作"恢复成功"落盘。
	prev := cloneImageTaskRecords(records)
	now := time.Now().UTC()
	changed := false
	for _, rec := range records {
		statusText := asString(rec["status"])
		if statusText != "queued" && statusText != "running" {
			continue
		}
		// 与 Python _recover_unfinished_locked 对齐：明确终止而不是留在半活状态。
		rec["status"] = "error"
		rec["error"] = imageTaskInterruptedMessage
		rec["updated_at"] = FormatCreatedAt(now)
		rec["updated_ts"] = unixFloat(now)
		changed = true
		result.Interrupted++
	}
	s.records = indexImageTaskRecords(records)
	if changed {
		if err := s.commitLocked(context.Background(), records, prev, true); err != nil {
			return result, err
		}
	}
	return result, nil
}

// All 返回当前全部记录（按 updated_at 降序，对齐 Python _save_locked）。返回副本，
// 调用方修改不影响仓库。
func (s *ImageTaskStore) All() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return sortedImageTaskRecords(s.records)
}

// Get 返回指定 owner:task_id 的记录副本；不存在返回 (nil, false)。
func (s *ImageTaskStore) Get(owner, taskID string) (map[string]any, bool) {
	key := ownerID(owner) + ":" + strings.TrimSpace(taskID)
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.records[key]
	if !ok {
		return nil, false
	}
	return cloneImageTaskMap(rec), true
}

// Upsert 合并（按 owner:task_id 键）一条任务记录并原子写回文件。合并语义：新记录
// 覆盖既有记录的已知字段，同时保留既有记录中的 unknown 字段（例如 Python 写入的
// conversation_id / failure_* 诊断字段）。写前 strict reload 最新文件，避免覆盖
// 外部并发写入。
func (s *ImageTaskStore) Upsert(record map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unavailableErr != nil {
		return &ImageTaskUnavailableError{Err: fmt.Errorf("image task store unavailable: %w", s.unavailableErr)}
	}
	path := s.path
	if path == "" {
		return &ImageTaskUnavailableError{Err: errors.New("image task store path is empty")}
	}
	if record == nil {
		return &ImageTaskValidationError{Message: "image task record is nil"}
	}
	owner := asString(record["owner_id"])
	taskID := asString(record["id"])
	if owner == "" || taskID == "" {
		return &ImageTaskValidationError{Message: "image task record must carry owner_id and id"}
	}
	records, prevExists, _, err := readImageTaskSnapshot(path)
	if err != nil {
		s.unavailableErr = err
		return &ImageTaskUnavailableError{Err: fmt.Errorf("image task store reload failed: %w", err)}
	}
	prev := cloneImageTaskRecords(records)
	next := mergeImageTaskRecord(records, record)
	if err := s.commitLocked(context.Background(), next, prev, prevExists); err != nil {
		return err
	}
	s.records = indexImageTaskRecords(next)
	return nil
}

// commitLocked 原子写记录列表并 read-back/checksum 校验。语义与 usage 域
// commitUsageLocked 对齐：BackupError 视为 committed-degraded（以 primary read-back
// 为准推进），其它失败用写前快照恢复；恢复失败则仓库 fail-closed。调用方必须持有
// s.mu。
func (s *ImageTaskStore) commitLocked(ctx context.Context, next, prev []map[string]any, prevExists bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	path := s.path
	if path == "" {
		return &ImageTaskUnavailableError{Err: errors.New("image task store path is empty")}
	}
	degraded := false
	err := s.writeImageTaskFile(ctx, path, next)
	if err != nil {
		var backupErr *jsonio.BackupError
		if errors.As(err, &backupErr) {
			degraded = true
		} else {
			restoreErr := s.restoreLocked(path, prev, prevExists)
			return fmt.Errorf("image task store: write failed: %w (restore: %v)", err, restoreErr)
		}
	}
	failAfterCommit := func(message string, cause error) error {
		if degraded {
			// BackupError 表示 primary 已经替换；此时不能再用旧快照覆盖 primary。
			// 无法 read-back/checksum 证明提交内容时保留现状并持久 fail-closed。
			s.unavailableErr = fmt.Errorf("%s: %w", message, cause)
			return &ImageTaskUnavailableError{Err: s.unavailableErr}
		}
		restoreErr := s.restoreLocked(path, prev, prevExists)
		return fmt.Errorf("%s: %w (restore: %v)", message, cause, restoreErr)
	}
	readback, readErr := readImageTaskPrimary(path)
	if readErr != nil {
		return failAfterCommit("image task store: read-back failed after write", readErr)
	}
	candChecksum, err := jsonio.Checksum(next)
	if err != nil {
		return failAfterCommit("image task store: checksum encode", err)
	}
	readChecksum, err := jsonio.Checksum(readback)
	if err != nil {
		return failAfterCommit("image task store: read-back checksum encode", err)
	}
	if candChecksum != readChecksum {
		return failAfterCommit("image task store: read-back checksum mismatch after write", errors.New("content mismatch"))
	}
	return nil
}

// restoreLocked 使用独立的有界 context 恢复写前快照；恢复失败持久标记仓库
// unavailable。调用方必须持有 s.mu。
func (s *ImageTaskStore) restoreLocked(path string, prev []map[string]any, prevExists bool) error {
	restoreCtx, cancel := context.WithTimeout(context.Background(), imageTaskStoreRestoreTimeout)
	defer cancel()
	err := restoreImageTaskSnapshot(restoreCtx, path, prev, prevExists)
	if err != nil {
		s.unavailableErr = fmt.Errorf("image task store snapshot restore failed: %w", err)
	}
	return err
}

// writeImageTaskFile 是低层原子写边界；writeFn 非 nil 时使用注入的写函数（测试
// 故障注入），否则走 writeImageTaskAtomic（primary + `.bak`）。
func (s *ImageTaskStore) writeImageTaskFile(ctx context.Context, path string, records []map[string]any) error {
	if s.writeFn != nil {
		return s.writeFn(ctx, path, records)
	}
	return writeImageTaskAtomic(ctx, path, records)
}

// writeImageTaskAtomic 以原子 primary + `.bak` 重写 `data/image_tasks.json`（根对象
// `{"tasks": [...]}`）。主文件替换成功但 `.bak` 失败返回 *BackupError，调用方据此
// 报告 committed-degraded。
func writeImageTaskAtomic(ctx context.Context, path string, records []map[string]any) error {
	if records == nil {
		records = []map[string]any{}
	}
	envelope := map[string]any{"tasks": records}
	return jsonio.WriteJSON(ctx, path, envelope, jsonio.WithBackup())
}

// restoreImageTaskSnapshot 用写前快照回写 image_tasks 主文件；prevExists=false 表示
// 写前文件与备份均不存在，恢复为不存在（删除本次写产生的主文件与 .bak）。
func restoreImageTaskSnapshot(ctx context.Context, path string, prev []map[string]any, prevExists bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !prevExists {
		primaryErr := os.Remove(path)
		if primaryErr != nil && !errors.Is(primaryErr, os.ErrNotExist) {
			return fmt.Errorf("remove primary: %w", primaryErr)
		}
		backupErr := os.Remove(jsonio.BackupPath(path))
		if backupErr != nil && !errors.Is(backupErr, os.ErrNotExist) {
			return fmt.Errorf("remove backup: %w", backupErr)
		}
		return nil
	}
	if prev == nil {
		prev = []map[string]any{}
	}
	return writeImageTaskAtomic(ctx, path, prev)
}

// readImageTaskSnapshot 严格读取 image_tasks.json。主文件有效时使用主文件；主文件
// 损坏或形状非法且 `.bak` 有效时使用备份（Recovered=true）；两者都不存在表示首次
// 初始化（exists=false）。任何其它错误或「两者均坏」必须 fail-closed。
// 返回的 ReadStatus 供调用方观察是否走了 `.bak` 恢复。
func readImageTaskSnapshot(path string) ([]map[string]any, bool, jsonio.ReadStatus, error) {
	var payload any
	status, readErr := jsonio.ReadJSON(path, &payload)
	if readErr == nil {
		items, decodeErr := decodeImageTaskEnvelope(payload)
		if decodeErr != nil {
			if status.Recovered {
				return nil, false, status, decodeErr
			}
			bak, bakOK, bakErr := readImageTaskBackup(path)
			if bakErr != nil {
				return nil, false, status, bakErr
			}
			if bakOK {
				return bak, true, jsonio.ReadStatus{Recovered: true, Path: jsonio.BackupPath(path), Primary: path}, nil
			}
			return nil, false, status, decodeErr
		}
		return items, true, status, nil
	}
	if jsonio.IsReadNotExist(readErr) {
		return nil, false, jsonio.ReadStatus{Primary: path}, nil
	}
	return nil, false, jsonio.ReadStatus{Primary: path}, fmt.Errorf("image task store: snapshot failed: %w", readErr)
}

// readImageTaskBackup 只读 `.bak` 文件并做域形状校验；返回 ok=false 表示备份缺失/
// 不可解码/形状非法（调用方保留主文件形状错误并 fail-closed）。
func readImageTaskBackup(path string) ([]map[string]any, bool, error) {
	raw, readErr := os.ReadFile(jsonio.BackupPath(path))
	if readErr != nil {
		if errors.Is(readErr, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, readErr
	}
	var payload any
	if err := jsonio.Unmarshal(raw, &payload); err != nil {
		return nil, false, nil
	}
	items, decodeErr := decodeImageTaskEnvelope(payload)
	if decodeErr != nil {
		return nil, false, nil
	}
	return items, true, nil
}

// readImageTaskPrimary 只读主文件（不做 `.bak` 兜底），用于 read-back/checksum 校验。
func readImageTaskPrimary(path string) ([]map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var payload any
	if err := jsonio.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	return decodeImageTaskEnvelope(payload)
}

// decodeImageTaskEnvelope 校验并解码 image_tasks 根：根对象 `{"tasks": [...]}` 或
// Python 历史遗留的裸 JSON list。非对象元素跳过（对齐 Python _load_locked 的
// `if not isinstance(item, dict): continue`）。
func decodeImageTaskEnvelope(payload any) ([]map[string]any, error) {
	switch typed := payload.(type) {
	case []any:
		out := make([]map[string]any, 0, len(typed))
		for _, item := range typed {
			if object, ok := item.(map[string]any); ok && object != nil {
				out = append(out, cloneImageTaskMap(object))
			}
		}
		return out, nil
	case map[string]any:
		raw, ok := typed["tasks"].([]any)
		if !ok {
			return nil, errors.New("image task store: root object must contain a tasks array")
		}
		out := make([]map[string]any, 0, len(raw))
		for _, item := range raw {
			if object, ok := item.(map[string]any); ok && object != nil {
				out = append(out, cloneImageTaskMap(object))
			}
		}
		return out, nil
	default:
		return nil, errors.New("image task store: root must be an object with tasks array or a bare array")
	}
}

// indexImageTaskRecords 建立 owner:task_id → record 的索引（去重，后写覆盖先写）。
func indexImageTaskRecords(records []map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, rec := range records {
		owner := asString(rec["owner_id"])
		taskID := asString(rec["id"])
		if owner == "" || taskID == "" {
			continue
		}
		out[ownerID(owner)+":"+taskID] = rec
	}
	return out
}

// sortedImageTaskRecords 返回按 updated_at 降序的记录列表（对齐 Python _save_locked
// 的排序），updated_at 相同/缺失时以 owner:task_id 稳定排序。
func sortedImageTaskRecords(records map[string]map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(records))
	for _, rec := range records {
		out = append(out, cloneImageTaskMap(rec))
	}
	sort.SliceStable(out, func(i, j int) bool {
		ui := asString(out[i]["updated_at"])
		uj := asString(out[j]["updated_at"])
		if ui != uj {
			return ui > uj
		}
		return asString(out[i]["owner_id"])+":"+asString(out[i]["id"]) <
			asString(out[j]["owner_id"])+":"+asString(out[j]["id"])
	})
	return out
}

// mergeImageTaskRecord 把新记录合并进已有列表：按 owner:task_id 键匹配，命中则从
// 既有记录出发覆盖已知字段（保留 unknown 字段），未命中则追加。返回新的记录列表。
func mergeImageTaskRecord(records []map[string]any, record map[string]any) []map[string]any {
	key := ownerID(asString(record["owner_id"])) + ":" + asString(record["id"])
	out := make([]map[string]any, 0, len(records)+1)
	merged := false
	for _, existing := range records {
		existingKey := ownerID(asString(existing["owner_id"])) + ":" + asString(existing["id"])
		if existingKey == key {
			out = append(out, mergeImageTaskMap(existing, record))
			merged = true
			continue
		}
		out = append(out, cloneImageTaskMap(existing))
	}
	if !merged {
		out = append(out, cloneImageTaskMap(record))
	}
	return out
}

// mergeImageTaskMap 从 base 出发覆盖 overlay 的全部字段，保留 base 中 overlay 未
// 覆盖的 unknown 字段。
func mergeImageTaskMap(base, overlay map[string]any) map[string]any {
	out := cloneImageTaskMap(base)
	for key, value := range overlay {
		out[key] = value
	}
	return out
}

// cloneImageTaskMap 深拷贝单条记录 map（保留 unknown 字段与 json.Number 精度）。
func cloneImageTaskMap(value map[string]any) map[string]any {
	if value == nil {
		return map[string]any{}
	}
	raw, err := json.Marshal(value)
	if err != nil {
		out := make(map[string]any, len(value))
		for key, item := range value {
			out[key] = item
		}
		return out
	}
	var out map[string]any
	if err := jsonio.Unmarshal(raw, &out); err != nil || out == nil {
		return map[string]any{}
	}
	return out
}

func cloneImageTaskRecords(records []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(records))
	for _, rec := range records {
		out = append(out, cloneImageTaskMap(rec))
	}
	return out
}

// recordFromSnapshot 把 tasks.Snapshot 投影为 Python 兼容的 durable image_tasks
// 记录。错误已 redact（observability.RedactAuth），确保落库文件不含凭据。
func recordFromSnapshot(owner string, snap tasks.Snapshot) map[string]any {
	payload := snap.Payload
	if payload == nil {
		payload = map[string]any{}
	}
	rec := map[string]any{
		"id":         publicImageTaskID(owner, snap),
		"owner_id":   ownerID(owner),
		"status":     pythonImageTaskStatus(snap.Status),
		"mode":       "generate",
		"model":      cleanString(payload["model"], "gpt-image-2"),
		"n":          clampInt(asInt(payload["n"]), 1, 4),
		"size":       cleanString(payload["size"], ""),
		"quality":    cleanString(payload["quality"], "auto"),
		"resolution": cleanString(payload["resolution"], ""),
		"created_at": formatTaskTime(snap.CreatedAt),
		"updated_at": formatTaskTime(snap.UpdatedAt),
	}
	if !snap.CreatedAt.IsZero() {
		rec["created_ts"] = unixFloat(snap.CreatedAt)
	}
	if !snap.UpdatedAt.IsZero() {
		rec["updated_ts"] = unixFloat(snap.UpdatedAt)
	}
	if snap.Progress > 0 {
		rec["progress"] = snap.Progress
	}
	if snap.Terminal() && !snap.CreatedAt.IsZero() {
		rec["duration_ms"] = int64(snap.UpdatedAt.Sub(snap.CreatedAt).Milliseconds())
	}
	if data := taskResultData(snap.Result); len(data) > 0 {
		rec["data"] = data
	}
	if usage, ok := snap.Result["usage"]; ok && usage != nil {
		rec["usage"] = usage
	}
	if text := strings.TrimSpace(snap.Error); text != "" {
		rec["error"] = observability.RedactAuth(text, 1000)
	}
	// 附加 checkpoint 字段：Python _load_locked 忽略，Go 恢复时用于跨重启幂等与请求投影。
	if prompt, ok := payload["prompt"]; ok && prompt != nil {
		rec["prompt"] = prompt
	}
	if fp := strings.TrimSpace(snap.ClientFingerprint); fp != "" {
		rec["client_fingerprint"] = fp
	}
	return rec
}

// snapshotFromImageTaskRecord 把 durable 记录还原为 tasks.Snapshot（重启恢复用）。
// 记录应已通过 Recover 的纠正（status 为 success/error）；queued/running 也会映射
// 为对应 Go 状态（防御性）。
func snapshotFromImageTaskRecord(rec map[string]any) tasks.Snapshot {
	owner := ownerID(asString(rec["owner_id"]))
	taskID := strings.TrimSpace(asString(rec["id"]))
	scoped := owner + ":" + taskID
	createdAt := parseImageTaskTime(rec)
	snap := tasks.Snapshot{
		TaskID:            scoped,
		ProgressID:        scoped,
		Type:              imageTaskType,
		TaskType:          imageTaskType,
		Tier:              tasks.TierLight,
		Status:            imageTaskPythonStatusToGo(asString(rec["status"])),
		Total:             1,
		Result:            map[string]any{},
		CreatedAt:         createdAt,
		UpdatedAt:         parseImageTaskUpdatedAt(rec, createdAt),
		ClientTaskID:      scoped,
		ClientFingerprint: asString(rec["client_fingerprint"]),
		Payload: map[string]any{
			"prompt":     asString(rec["prompt"]),
			"model":      cleanString(rec["model"], "gpt-image-2"),
			"n":          clampInt(asInt(rec["n"]), 1, 4),
			"size":       asString(rec["size"]),
			"quality":    cleanString(rec["quality"], "auto"),
			"resolution": asString(rec["resolution"]),
		},
	}
	if data, ok := rec["data"].([]any); ok && len(data) > 0 {
		snap.Result["data"] = data
	} else if data, ok := rec["data"].([]map[string]any); ok && len(data) > 0 {
		snap.Result["data"] = data
	}
	if usage, ok := rec["usage"].(map[string]any); ok && len(usage) > 0 {
		snap.Result["usage"] = usage
	}
	if text := strings.TrimSpace(asString(rec["error"])); text != "" {
		snap.Error = text
	}
	if progress := asInt(rec["progress"]); progress > 0 {
		snap.Progress = progress
	} else if snap.Terminal() {
		snap.Progress = 100
	}
	return snap
}

// imageTaskPythonStatusToGo 把 Python image task status 映射为 tasks.Status。
func imageTaskPythonStatusToGo(status string) tasks.Status {
	switch status {
	case "success":
		return tasks.StatusCompleted
	case "error":
		return tasks.StatusFailed
	case "queued":
		return tasks.StatusQueued
	case "running":
		return tasks.StatusRunning
	default:
		return tasks.StatusFailed
	}
}

// publicImageTaskID 从快照还原该 owner 视角下的公开任务 id（即提交时的
// client_task_id）。
func publicImageTaskID(owner string, snap tasks.Snapshot) string {
	if snap.ClientTaskID != "" {
		prefix := ownerID(owner) + ":"
		if strings.HasPrefix(snap.ClientTaskID, prefix) {
			return strings.TrimPrefix(snap.ClientTaskID, prefix)
		}
	}
	return snap.TaskID
}

// parseImageTaskTime 解析 durable 记录的 created_at（北京时区），失败时回退到
// created_ts（unix float）；两者均缺失返回零值。
func parseImageTaskTime(rec map[string]any) time.Time {
	if t := parseTaskTimeString(asString(rec["created_at"])); !t.IsZero() {
		return t
	}
	if ts := asFloat(rec["created_ts"]); ts > 0 {
		return timeFromUnixFloat(ts)
	}
	return time.Time{}
}

// parseImageTaskUpdatedAt 解析 updated_at；失败回退 created_ts/updated_ts，再回退
// created。
func parseImageTaskUpdatedAt(rec map[string]any, fallback time.Time) time.Time {
	if t := parseTaskTimeString(asString(rec["updated_at"])); !t.IsZero() {
		return t
	}
	if ts := asFloat(rec["updated_ts"]); ts > 0 {
		return timeFromUnixFloat(ts)
	}
	return fallback
}

// parseTaskTimeString 解析北京时区 `2006-01-02 15:04:05`（与 formatTaskTime 对齐），
// 其次尝试 RFC3339。解析失败返回零值。
func parseTaskTimeString(value string) time.Time {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}
	}
	if t, err := time.ParseInLocation("2006-01-02 15:04:05", value, beijing); err == nil {
		return t
	}
	if t, err := time.Parse(time.RFC3339, value); err == nil {
		return t
	}
	return time.Time{}
}

// timeFromUnixFloat 把 unix float 秒转为 time.Time。
func timeFromUnixFloat(ts float64) time.Time {
	sec := int64(ts)
	nsec := int64((ts - float64(sec)) * 1e9)
	return time.Unix(sec, nsec).UTC()
}

// unixFloat 返回时间的 unix float 秒表示（对齐 Python time.time()）。
func unixFloat(t time.Time) float64 {
	return float64(t.UnixNano()) / 1e9
}

// asFloat 返回值的 float64 表示；无法解析时返回 0。
func asFloat(value any) float64 {
	switch typed := value.(type) {
	case nil:
		return 0
	case float64:
		return typed
	case float32:
		return float64(typed)
	case int:
		return float64(typed)
	case int64:
		return float64(typed)
	case json.Number:
		n, err := typed.Float64()
		if err != nil {
			return 0
		}
		return n
	case string:
		n, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		if err != nil {
			return 0
		}
		return n
	default:
		return 0
	}
}
