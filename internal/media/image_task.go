package media

// 本文件实现 Track B/Track A 图片任务的最小完整本地闭环：
//   - ImageProvider 是图片任务的上游执行端口；FakeImageProvider 只产出确定性本地
//     bytes（PNG 魔数 + 固定填充），绝不访问真实网络、WebDAV/R2、账号池或上游渠道。
//   - ImageTaskDomain 是专用 image task 域：把 tasks.Manager（生命周期/幂等）、
//     ImageProvider（生成）、BlobStore（产出 blob）与 Catalog（元数据）组合为单个
//     owner-gated 写端口。提交/取消顶层只调用一次 control.Manager.WithWrite(
//     DomainImageTasks)，HTTP handler 不得再次包裹 WithWrite。
//   - owner 隔离：client_task_id 以 `owner:client_task_id` 作用域键存入 manager，
//     不同用户即使使用相同 client_task_id 也不会互相冲突或串读；任务列表/轮询只
//     返回属于该 owner 的任务。
//   - 结果提交顺序为 blob-before-catalog：先原子写 blob，再 upsert catalog，catalog
//     条目永远指向已存在且 Size 一致的真实 blob；catalog 提交失败或提交前取消时
//     best-effort 清理已写 blob，不留孤儿结果。
//   - 投影兼容 Python api/image_task_service._public_task：返回
//     id/status/mode/model/n/size/quality/resolution/created_at/updated_at 及可选
//     data/error/duration_ms/elapsed_secs；status 映射 success|error|queued|running。
//   - quota 与 resume-poll 是明确 stub：本地闭环没有账号池与真实轮询，quota 返回
//     全零，resume-poll 恒返回 400（本地 fake provider 不会产生 image_poll_timeout）。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/control"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/tasks"
)

// imageTaskType 是 ImageTaskDomain 提交到 tasks.Manager 的任务类型。
const imageTaskType = "image_generation"

// ImageGenerationRequest 是一次文生图任务的规范化输入。
type ImageGenerationRequest struct {
	Prompt     string
	Model      string
	N          int
	Size       string
	Quality    string
	Resolution string
}

// ImageResult 是 ImageProvider 产出的一张本地图片字节。
type ImageResult struct {
	Bytes  []byte
	Format string // png | jpeg | webp；空时按 png 处理
}

// ImageProvider 是图片任务的上游执行端口。实现必须只做本地计算/固定字节产出，
// 禁止访问真实网络、WebDAV/R2、账号池或上游渠道。
type ImageProvider interface {
	Generate(ctx context.Context, req ImageGenerationRequest) ([]ImageResult, error)
}

// FakeImageProvider 是本地 fake ImageProvider：仅产出确定性字节，不联网。
// Size <= 0 时使用默认 1024；Delay > 0 时模拟耗时；FailErr 非 nil 时模拟一次失败。
type FakeImageProvider struct {
	Size    int64
	Delay   time.Duration
	FailErr error
}

// Generate 产出 n 张确定性本地图片字节。n 由调用方保证在 [1,4]；<=0 视为 1。
// 每张结果使用 fakeMediaPayload 的确定字节，保证同参数产出完全一致，便于测试断言。
func (p *FakeImageProvider) Generate(ctx context.Context, req ImageGenerationRequest) ([]ImageResult, error) {
	if p == nil {
		return nil, errors.New("fake image provider: nil provider")
	}
	if p.FailErr != nil {
		return nil, p.FailErr
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if p.Delay > 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(p.Delay):
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	n := req.N
	if n <= 0 {
		n = 1
	}
	size := p.Size
	if size <= 0 {
		size = 1024
	}
	results := make([]ImageResult, 0, n)
	for i := 0; i < n; i++ {
		payload := fakeMediaPayload(size)
		// 让每张结果的字节略不同（末字节随索引变化），避免同秒内同 md5 导致 rel 冲突。
		if len(payload) > 0 {
			payload[len(payload)-1] = byte(i)
		}
		results = append(results, ImageResult{Bytes: payload, Format: "png"})
	}
	return results, nil
}

// ImageTaskActor 标识发起图片任务操作的调用方（脱敏标量，不含 credential）。
type ImageTaskActor struct {
	ID        string
	Role      string
	RequestID string
	TraceID   string
}

// ImageTaskItem 是一次图片任务的 Python 兼容 public 投影。
type ImageTaskItem struct {
	ID          string           `json:"id"`
	Status      string           `json:"status"`
	Mode        string           `json:"mode"`
	Model       string           `json:"model"`
	N           int              `json:"n"`
	Size        string           `json:"size"`
	Quality     string           `json:"quality"`
	Resolution  string           `json:"resolution"`
	CreatedAt   string           `json:"created_at"`
	UpdatedAt   string           `json:"updated_at"`
	Data        []map[string]any `json:"data,omitempty"`
	Usage       map[string]any   `json:"usage,omitempty"`
	Error       string           `json:"error,omitempty"`
	Progress    string           `json:"progress,omitempty"`
	DurationMs  int64            `json:"duration_ms,omitempty"`
	ElapsedSecs float64          `json:"elapsed_secs,omitempty"`
}

// ImageTaskListResult 是 GET /api/image-tasks 的列表投影（quota_summary 由 HTTP 层合并）。
type ImageTaskListResult struct {
	Items      []ImageTaskItem `json:"items"`
	MissingIDs []string        `json:"missing_ids"`
}

// ImageTaskRepository 是组合根对 HTTP 暴露的图片任务写/查端口。SubmitGeneration 与
// ResumePoll 内部应用 DomainImageTasks owner gate（单次 permit）；handler 不应再包裹
// control.Manager.WithWrite。
type ImageTaskRepository interface {
	SubmitGeneration(ctx context.Context, actor ImageTaskActor, req ImageGenerationRequest, clientTaskID string) (ImageTaskItem, error)
	ListTasks(actor ImageTaskActor, ids []string) (ImageTaskListResult, error)
	QuotaSummary() map[string]any
	ResumePoll(ctx context.Context, actor ImageTaskActor, taskID string, extraTimeoutSecs float64) (ImageTaskItem, error)
}

// ImageTaskValidationError 表示业务校验失败（对应 Python ValueError → 400）。
type ImageTaskValidationError struct {
	Message string
}

func (e *ImageTaskValidationError) Error() string { return e.Message }

// ImageTaskNotFoundError 表示任务不存在或不属于该 owner（对应 Python 404）。
type ImageTaskNotFoundError struct {
	Message string
}

func (e *ImageTaskNotFoundError) Error() string { return e.Message }

// ImageTaskIdempotencyConflictError 表示同一 client_task_id 已用于不同的请求（409）。
type ImageTaskIdempotencyConflictError struct {
	Key string
}

func (e *ImageTaskIdempotencyConflictError) Error() string {
	return fmt.Sprintf("image task idempotency conflict: client_task_id %q already used with a different request", e.Key)
}

// ImageTaskWriteNotEnabledError 表示图片任务域未装配（control/tasks nil），写入不启用。
type ImageTaskWriteNotEnabledError struct{}

func (e *ImageTaskWriteNotEnabledError) Error() string {
	return "image task write not enabled: control plane or task manager not configured"
}

// ImageTaskUnavailableError 表示图片任务域 fail-closed（provider/blob/catalog 缺失）。
type ImageTaskUnavailableError struct {
	Err error
}

func (e *ImageTaskUnavailableError) Error() string {
	return fmt.Sprintf("image task unavailable: %v", e.Err)
}

func (e *ImageTaskUnavailableError) Unwrap() error { return e.Err }

// ImageTaskDomain 是图片任务域的共享事务状态。组合根创建一个实例并注入唯一
// control.Manager（DomainImageTasks owner）；提交/取消写先经 owner gate，成功后由
// tasks.Manager 异步执行 runner（provider 生成 → blob → catalog）。
type ImageTaskDomain struct {
	control  *control.Manager
	tasks    *tasks.Manager
	provider ImageProvider
	blobs    BlobStore
	catalog  Catalog

	// durable 是 Python 兼容的 `data/image_tasks.json` 持久化仓库；nil 表示未启用
	// 跨重启持久化（保持 Track B 既有纯内存行为）。由 EnableDurable 注入。
	durable *ImageTaskStore
}

// NewImageTaskDomain 构造图片任务域。ctrl/tasks 为 nil 时提交 fail-closed（不创建
// 目录、不猜测路径）；provider/blob/catalog 为 nil 时 runner 执行失败。
func NewImageTaskDomain(ctrl *control.Manager, taskManager *tasks.Manager, provider ImageProvider, blobs BlobStore, catalog Catalog) *ImageTaskDomain {
	return &ImageTaskDomain{
		control:  ctrl,
		tasks:    taskManager,
		provider: provider,
		blobs:    blobs,
		catalog:  catalog,
	}
}

// EnableDurable 启用 Python 兼容的 `data/image_tasks.json` 跨重启持久化并执行重启
// 恢复：加载既有任务 → 未完成任务标记为 error（文案 "服务已重启，未完成的图片任务
// 已中断"，与 Python 对齐）→ 全部任务恢复进 tasks.Manager（Restore）。恢复后对同一
// client_task_id 的重试仍幂等返回既有任务。
//
// 调用时机：组合根在创建域后、对外提供 HTTP 前调用一次；path 为空串时 no-op 返回
// 空结果。该路径不创建生产 data/ 目录，也不访问真实网络/数据库；路径由调用方注入。
func (d *ImageTaskDomain) EnableDurable(path string) (ImageTaskRecoverResult, error) {
	if d == nil {
		return ImageTaskRecoverResult{}, &ImageTaskWriteNotEnabledError{}
	}
	path = strings.TrimSpace(path)
	if path == "" {
		return ImageTaskRecoverResult{}, nil
	}
	if d.tasks == nil {
		return ImageTaskRecoverResult{}, &ImageTaskWriteNotEnabledError{}
	}
	store, err := NewImageTaskStore(path)
	if err != nil {
		return ImageTaskRecoverResult{}, err
	}
	result, err := store.Recover()
	if err != nil {
		return ImageTaskRecoverResult{}, err
	}
	d.durable = store
	for _, record := range store.All() {
		snap := snapshotFromImageTaskRecord(record)
		if _, err := d.tasks.Restore(snap); err != nil {
			return result, &ImageTaskUnavailableError{Err: fmt.Errorf("image task restore failed: %w", err)}
		}
	}
	return result, nil
}

// persistDurable 把快照投影为 durable 记录并写入持久化仓库。runner 在 owner gate
// 之外执行，因此写前复查 owner gate（CanWrite）。durable 已启用时，gate 失效或
// Upsert 失败都必须返回错误，调用方不得再 Succeed/Fail/Stop。durable 未启用时 no-op。
func (d *ImageTaskDomain) persistDurable(owner string, snap tasks.Snapshot) error {
	if d == nil || d.durable == nil {
		return nil
	}
	if d.control == nil || !d.control.CanWrite(control.DomainImageTasks) {
		return &ImageTaskWriteNotEnabledError{}
	}
	record := recordFromSnapshot(owner, snap)
	if err := d.durable.Upsert(record); err != nil {
		return err
	}
	return nil
}

// SubmitGeneration 提交一个文生图任务。client_task_id 是必填幂等键；同一 owner 重复
// 提交相同请求返回既有任务（idempotent replay），同 key 不同请求返回 409。
// 内部应用 DomainImageTasks owner gate。
func (d *ImageTaskDomain) SubmitGeneration(ctx context.Context, actor ImageTaskActor, req ImageGenerationRequest, clientTaskID string) (ImageTaskItem, error) {
	if d == nil || d.control == nil || d.tasks == nil {
		return ImageTaskItem{}, &ImageTaskWriteNotEnabledError{}
	}
	if err := ctx.Err(); err != nil {
		return ImageTaskItem{}, err
	}
	clientKey := strings.TrimSpace(clientTaskID)
	if clientKey == "" {
		return ImageTaskItem{}, &ImageTaskValidationError{Message: "client_task_id is required"}
	}
	normReq, err := d.normalizeRequest(req)
	if err != nil {
		return ImageTaskItem{}, err
	}
	owner := ownerID(actor.ID)
	scopedKey := d.scopedClientKey(owner, clientKey)
	opts := tasks.SubmitOptions{
		Type:              imageTaskType,
		Tier:              tasks.TierLight,
		Total:             1,
		ClientTaskID:      scopedKey,
		ClientFingerprint: imageTaskFingerprint(owner, normReq),
		Payload:           requestPayload(normReq),
	}
	if d.durable != nil {
		// 在 manager 锁内、任务入队前原子持久化 durable 记录；失败则整个 submit
		// 回滚，保证 "先持久化、后可见" 的跨重启闭环。
		opts.OnCommitted = func(snap tasks.Snapshot) error {
			return d.durable.Upsert(recordFromSnapshot(owner, snap))
		}
	}
	runner := d.newRunner(owner, normReq)
	var snapshot tasks.Snapshot
	gateErr := d.control.WithWrite(control.DomainImageTasks, ctx, func(ctx context.Context) error {
		var innerErr error
		snapshot, innerErr = d.tasks.Submit(opts, runner)
		return innerErr
	})
	if gateErr != nil {
		if errors.Is(gateErr, tasks.ErrClientTaskConflict) {
			return ImageTaskItem{}, &ImageTaskIdempotencyConflictError{Key: clientKey}
		}
		return ImageTaskItem{}, gateErr
	}
	return d.itemFromSnapshot(owner, snapshot), nil
}

// ListTasks 返回属于该 owner 的任务列表。ids 非空时按指定顺序返回并计算 missing_ids；
// ids 为空时返回该 owner 全部任务（按 updated_at 降序）。只读，不取得写 permit。
func (d *ImageTaskDomain) ListTasks(actor ImageTaskActor, ids []string) (ImageTaskListResult, error) {
	owner := ownerID(actor.ID)
	prefix := d.scopedClientKey(owner, "")
	var snapshots []tasks.Snapshot
	if d.tasks != nil {
		snapshots = d.tasks.Export()
	}
	requested := make([]string, 0, len(ids))
	for _, id := range ids {
		if t := strings.TrimSpace(id); t != "" {
			requested = append(requested, t)
		}
	}
	if len(requested) > 0 {
		items := []ImageTaskItem{}
		missing := []string{}
		for _, id := range requested {
			found := false
			for _, snap := range snapshots {
				if !strings.HasPrefix(snap.ClientTaskID, prefix) {
					continue
				}
				if d.publicTaskID(owner, snap) != id {
					continue
				}
				items = append(items, d.itemFromSnapshot(owner, snap))
				found = true
				break
			}
			if !found {
				missing = append(missing, id)
			}
		}
		return ImageTaskListResult{Items: items, MissingIDs: missing}, nil
	}
	items := []ImageTaskItem{}
	for _, snap := range snapshots {
		if strings.HasPrefix(snap.ClientTaskID, prefix) {
			items = append(items, d.itemFromSnapshot(owner, snap))
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		return items[i].UpdatedAt > items[j].UpdatedAt
	})
	return ImageTaskListResult{Items: items, MissingIDs: []string{}}, nil
}

// QuotaSummary 是本地闭环的 quota stub：没有账号池，返回全零与 available=false。
func (d *ImageTaskDomain) QuotaSummary() map[string]any {
	return map[string]any{
		"total_quota":           0,
		"unlimited_quota_count": 0,
		"unknown_quota_count":   0,
		"active_accounts":       0,
		"limited_accounts":      0,
		"abnormal_accounts":     0,
		"disabled_accounts":     0,
		"available":             false,
	}
}

// ResumePoll 是本地闭环的明确 stub：fake provider 不会产生 image_poll_timeout，
// 因此续轮询恒返回 400。仅校验任务存在且属于该 owner，避免暴露他人任务。
func (d *ImageTaskDomain) ResumePoll(ctx context.Context, actor ImageTaskActor, taskID string, extraTimeoutSecs float64) (ImageTaskItem, error) {
	if err := ctx.Err(); err != nil {
		return ImageTaskItem{}, err
	}
	owner := ownerID(actor.ID)
	prefix := d.scopedClientKey(owner, "")
	wanted := strings.TrimSpace(taskID)
	if wanted == "" {
		return ImageTaskItem{}, &ImageTaskValidationError{Message: "task id is required"}
	}
	if d.tasks == nil {
		return ImageTaskItem{}, &ImageTaskWriteNotEnabledError{}
	}
	for _, snap := range d.tasks.Export() {
		if !strings.HasPrefix(snap.ClientTaskID, prefix) {
			continue
		}
		if d.publicTaskID(owner, snap) != wanted {
			continue
		}
		return ImageTaskItem{}, &ImageTaskValidationError{
			Message: "resume-poll is not supported in the local Go image task loop",
		}
	}
	return ImageTaskItem{}, &ImageTaskNotFoundError{Message: "task not found"}
}

// normalizeRequest 校验并规范化文生图请求。prompt 必填；model 缺省 gpt-image-2；
// n 限制在 [1,4]；quality 缺省 auto。
func (d *ImageTaskDomain) normalizeRequest(req ImageGenerationRequest) (ImageGenerationRequest, error) {
	out := req
	out.Prompt = strings.TrimSpace(req.Prompt)
	if out.Prompt == "" {
		return ImageGenerationRequest{}, &ImageTaskValidationError{Message: "prompt is required"}
	}
	out.Model = strings.TrimSpace(req.Model)
	if out.Model == "" {
		out.Model = "gpt-image-2"
	}
	if out.N < 1 || out.N > 4 {
		return ImageGenerationRequest{}, &ImageTaskValidationError{Message: "n must be between 1 and 4"}
	}
	out.Size = strings.TrimSpace(req.Size)
	out.Quality = strings.TrimSpace(req.Quality)
	if out.Quality == "" {
		out.Quality = "auto"
	}
	out.Resolution = strings.TrimSpace(req.Resolution)
	return out, nil
}

// newRunner 返回绑定本次请求与 owner 的 tasks.RunnerFunc。runner 在 manager 后台
// goroutine 中执行：provider 生成 → 逐张 blob-before-catalog → 结果写入任务 Result。
// 每个终态路径（成功/失败/取消）都先写 durable 记录（write-ahead）再进入 manager
// 终态，保证跨重启闭环：崩溃发生在 durable 写之后、manager 终态之前时，重启仍能
// 从 durable 文件恢复出终态；反之（写之前崩溃）按未完成任务被明确终止。
func (d *ImageTaskDomain) newRunner(owner string, req ImageGenerationRequest) tasks.RunnerFunc {
	return func(ctx context.Context, task tasks.Handle) error {
		finish := func(status tasks.Status, result map[string]any, message string, terminal func()) error {
			if err := d.persistTerminal(owner, task, status, result, message); err != nil {
				return fmt.Errorf("%w: %v", tasks.ErrDurablePersistFailed, err)
			}
			terminal()
			return nil
		}
		provider := d.provider
		if provider == nil {
			message := "image task provider is not configured"
			return finish(tasks.StatusFailed, nil, message, func() { task.Fail(message) })
		}
		if err := ctx.Err(); err != nil {
			return finish(tasks.StatusCancelled, map[string]any{"stopped": true}, "", func() {
				task.Stop(map[string]any{"stopped": true})
			})
		}
		task.Bump(10, nil)
		results, err := provider.Generate(ctx, req)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return finish(tasks.StatusCancelled, map[string]any{"stopped": true}, "", func() {
					task.Stop(map[string]any{"stopped": true})
				})
			}
			return finish(tasks.StatusFailed, nil, err.Error(), func() { task.Fail(err.Error()) })
		}
		if err := ctx.Err(); err != nil {
			return finish(tasks.StatusCancelled, map[string]any{"stopped": true}, "", func() {
				task.Stop(map[string]any{"stopped": true})
			})
		}
		task.Bump(60, nil)
		data := make([]map[string]any, 0, len(results))
		for _, result := range results {
			rel, size, err := d.writeResult(ctx, task.ID(), req, result)
			if err != nil {
				if errors.Is(err, context.Canceled) {
					return finish(tasks.StatusCancelled, map[string]any{"stopped": true}, "", func() {
						task.Stop(map[string]any{"stopped": true})
					})
				}
				return finish(tasks.StatusFailed, nil, err.Error(), func() { task.Fail(err.Error()) })
			}
			data = append(data, map[string]any{
				"url":  "/images/" + rel,
				"rel":  rel,
				"size": size,
			})
		}
		result := map[string]any{"data": data, "produced": true, "count": len(data)}
		task.Bump(100, result)
		return finish(tasks.StatusCompleted, result, "", func() { task.Succeed(result) })
	}
}

// persistTerminal 在任务进入终态前，先把构造的终态快照投影为 durable 记录写入
// 持久化仓库（write-ahead：先持久化、后对 manager 可见）。任务快照来自 Handle，
// 仅本地修改（handle.Snapshot 返回克隆，不改动 manager 状态）。失败时调用方不得
// 再 Succeed/Fail/Stop。
func (d *ImageTaskDomain) persistTerminal(owner string, task tasks.Handle, status tasks.Status, result map[string]any, message string) error {
	snap := task.Snapshot()
	snap.Status = status
	if result != nil {
		snap.Result = result
	}
	snap.Error = message
	snap.UpdatedAt = time.Now().UTC()
	return d.persistDurable(owner, snap)
}

// writeResult 执行单张结果的 blob-before-catalog 提交，返回 (rel, size)。
// catalog 失败或提交前取消时 best-effort 删除已写 blob，不留孤儿结果。
func (d *ImageTaskDomain) writeResult(ctx context.Context, taskID string, req ImageGenerationRequest, result ImageResult) (string, int64, error) {
	if d.control == nil || !d.control.CanWrite(control.DomainImageTasks) {
		return "", 0, &ImageTaskWriteNotEnabledError{}
	}
	if d.blobs == nil {
		return "", 0, &ImageTaskUnavailableError{Err: errors.New("image task blob store is not configured")}
	}
	if d.catalog == nil {
		return "", 0, &ImageTaskUnavailableError{Err: errors.New("image task catalog is not configured")}
	}
	if len(result.Bytes) == 0 {
		return "", 0, &ImageTaskValidationError{Message: "image provider returned empty bytes"}
	}
	ext := strings.ToLower(strings.TrimSpace(result.Format))
	if ext == "" {
		ext = "png"
	}
	if !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	now := time.Now()
	rel := StableRelativePath(result.Bytes, now, ext)
	for i := 1; d.blobs.Exists(rel); i++ {
		rel = insertSuffix(rel, fmt.Sprintf("_%d", i))
	}
	// blob 先写、catalog 后写：catalog 条目永远指向已存在且 Size 一致的 blob。
	if err := d.blobs.Save(rel, result.Bytes); err != nil {
		return "", 0, fmt.Errorf("image task blob save: %w", err)
	}
	if err := ctx.Err(); err != nil {
		_ = d.blobs.Delete(rel)
		return "", 0, err
	}
	size := int64(len(result.Bytes))
	item := MediaMetadata{
		Rel:       rel,
		Path:      rel,
		Name:      path.Base(rel),
		Filename:  path.Base(rel),
		Size:      size,
		CreatedAt: FormatCreatedAt(now),
		MTime:     now.Unix(),
		Date:      FormatDate(now),
		Type:      TypeImage,
		Storage:   "local",
		Local:     true,
		Width:     intPtr(1024),
		Height:    intPtr(1024),
		Model:     req.Model,
		Operation: "image_generation",
		TaskID:    taskID,
	}
	if err := d.catalog.Upsert(item); err != nil {
		if cleanErr := d.blobs.Delete(rel); cleanErr != nil && !errors.Is(cleanErr, ErrNotFound) {
			return "", 0, fmt.Errorf("image task catalog upsert: %w (blob cleanup failed: %v)", err, cleanErr)
		}
		return "", 0, fmt.Errorf("image task catalog upsert: %w", err)
	}
	return rel, size, nil
}

// itemFromSnapshot 把 tasks.Snapshot 投影为 Python 兼容的 ImageTaskItem。
func (d *ImageTaskDomain) itemFromSnapshot(owner string, snap tasks.Snapshot) ImageTaskItem {
	item := ImageTaskItem{
		ID:        d.publicTaskID(owner, snap),
		Status:    pythonImageTaskStatus(snap.Status),
		Mode:      "generate",
		CreatedAt: formatTaskTime(snap.CreatedAt),
		UpdatedAt: formatTaskTime(snap.UpdatedAt),
	}
	if payload := snap.Payload; payload != nil {
		item.Model = cleanString(payload["model"], "gpt-image-2")
		item.N = clampInt(asInt(payload["n"]), 1, 4)
		item.Size = cleanString(payload["size"], "")
		item.Quality = cleanString(payload["quality"], "auto")
		item.Resolution = cleanString(payload["resolution"], "")
	}
	item.Data = taskResultData(snap.Result)
	if text := strings.TrimSpace(snap.Error); text != "" {
		item.Error = observability.RedactAuth(text, 1000)
	}
	if snap.Progress > 0 {
		item.Progress = strconv.Itoa(snap.Progress)
	}
	if snap.Terminal() {
		item.DurationMs = int64(snap.UpdatedAt.Sub(snap.CreatedAt).Milliseconds())
	} else if !snap.CreatedAt.IsZero() {
		item.ElapsedSecs = round1(time.Since(snap.CreatedAt).Seconds())
	}
	return item
}

// scopedClientKey 生成 owner 作用域的幂等键，实现 owner 隔离的 client_task_id。
func (d *ImageTaskDomain) scopedClientKey(owner string, clientTaskID string) string {
	return ownerID(owner) + ":" + strings.TrimSpace(clientTaskID)
}

// publicTaskID 从快照还原该 owner 视角下的公开任务 id（即提交时的 client_task_id）。
func (d *ImageTaskDomain) publicTaskID(owner string, snap tasks.Snapshot) string {
	if snap.ClientTaskID != "" {
		prefix := d.scopedClientKey(owner, "")
		if strings.HasPrefix(snap.ClientTaskID, prefix) {
			return strings.TrimPrefix(snap.ClientTaskID, prefix)
		}
	}
	return snap.TaskID
}

// pythonImageTaskStatus 把 tasks.Status 映射为 Python image task 的 public status。
func pythonImageTaskStatus(status tasks.Status) string {
	switch status {
	case tasks.StatusQueued, tasks.StatusRunning:
		return string(status)
	case tasks.StatusCompleted:
		return "success"
	case tasks.StatusFailed, tasks.StatusCancelled:
		return "error"
	default:
		if status == "" {
			return "running"
		}
		return string(status)
	}
}

// taskResultData 从任务 Result 提取 data 列表，兼容内存 `[]map[string]any` 与
// checkpoint 反序列化后的 `[]any`。
func taskResultData(result map[string]any) []map[string]any {
	if result == nil {
		return nil
	}
	switch typed := result["data"].(type) {
	case []map[string]any:
		return typed
	case []any:
		out := make([]map[string]any, 0, len(typed))
		for _, item := range typed {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	default:
		return nil
	}
}

// requestPayload 生成随快照持久化的请求负载（含 prompt；展示层不得直接回显）。
func requestPayload(req ImageGenerationRequest) map[string]any {
	return map[string]any{
		"prompt":     req.Prompt,
		"model":      req.Model,
		"n":          req.N,
		"size":       req.Size,
		"quality":    req.Quality,
		"resolution": req.Resolution,
	}
}

// imageTaskFingerprint 计算图片任务提交的 canonical 幂等指纹：绑定 owner 与规范化
// 请求，使同一 scoped client_task_id 重试相同请求可幂等、不同请求判冲突。
func imageTaskFingerprint(owner string, req ImageGenerationRequest) string {
	sum, err := jsonio.Checksum(map[string]any{
		"actor":      owner,
		"prompt":     req.Prompt,
		"model":      req.Model,
		"n":          req.N,
		"size":       req.Size,
		"quality":    req.Quality,
		"resolution": req.Resolution,
	})
	if err != nil {
		return fmt.Sprintf("%s:%s:%d", owner, req.Model, req.N)
	}
	return sum
}

// insertSuffix 在相对路径扩展名前插入后缀（如 `2026/08/29/1_ab.png` → `1_ab_1.png`）。
func insertSuffix(rel, suffix string) string {
	ext := path.Ext(rel)
	return strings.TrimSuffix(rel, ext) + suffix + ext
}

func ownerID(id string) string {
	owner := strings.TrimSpace(id)
	if owner == "" {
		return "anonymous"
	}
	return owner
}

func formatTaskTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return FormatCreatedAt(t)
}

func cleanString(value any, fallback string) string {
	text := strings.TrimSpace(asString(value))
	if text == "" {
		return fallback
	}
	return text
}

func asInt(value any) int {
	switch typed := value.(type) {
	case nil:
		return 0
	case int:
		return typed
	case int64:
		return int(typed)
	case float64:
		return int(typed)
	case json.Number:
		n, _ := typed.Int64()
		return int(n)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(typed))
		return n
	default:
		return 0
	}
}

func clampInt(value, min, max int) int {
	if value < min {
		return min
	}
	if value > max {
		return max
	}
	return value
}

func round1(value float64) float64 {
	return float64(int(value*10)) / 10
}

var _ ImageTaskRepository = (*ImageTaskDomain)(nil)
