package tasks

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jiujiu532/jovemage/internal/jsonio"
)

const (
	TierLight Tier = "light"
	TierHeavy Tier = "heavy"

	StatusQueued    Status = "queued"
	StatusRunning   Status = "running"
	StatusCompleted Status = "completed"
	StatusFailed    Status = "failed"
	StatusCancelled Status = "cancelled"

	// 内部别名：图片任务后续可继续用 queued|running|success|error。
	StatusSuccess = StatusCompleted
	StatusError   = StatusFailed
	StatusStopped = StatusCancelled
)

type Tier string
type Status string

var (
	ErrInvalidTier        = errors.New("invalid task tier")
	ErrTierConflict       = errors.New("task tier already running")
	ErrTaskNotFound       = errors.New("task not found")
	ErrTaskNotActive      = errors.New("task is not active")
	ErrClientTaskConflict = errors.New("client_task_id already used with a different request")
	// ErrShuttingDown 表示 Manager 已进入关闭/排空流程，不再接受带 runner 的新任务。
	ErrShuttingDown = errors.New("task manager is shutting down")
	// ErrRecoverFailed 表示显式 durable checkpoint 恢复失败。此后 Manager 不得再作为
	// 可写 owner 使用（不得静默降级为内存 Manager 继续 Submit/Restore/Cancel）。
	ErrRecoverFailed = errors.New("task manager recovery failed")
	// ErrDurablePersistFailed 表示 runner 已尝试把终态写入 durable 仓库但失败。
	// Manager.run 不得再 Succeed/Fail/Stop，任务保持非终态，重启后按未完成明确终止。
	ErrDurablePersistFailed = errors.New("task durable persist failed")
)

type Snapshot struct {
	TaskID           string         `json:"task_id"`
	ProgressID       string         `json:"progress_id"`
	Type             string         `json:"type"`
	TaskType         string         `json:"task_type"`
	Tier             Tier           `json:"tier"`
	Status           Status         `json:"status"`
	Progress         int            `json:"progress"`
	Total            int            `json:"total"`
	CurrentBatchSize int            `json:"current_batch_size"`
	CurrentBatchDone int            `json:"current_batch_done"`
	BatchRemaining   int            `json:"batch_remaining"`
	CancelRequested  bool           `json:"cancel_requested"`
	Result           map[string]any `json:"result"`
	Error            string         `json:"error,omitempty"`
	CreatedAt        time.Time      `json:"created_at"`
	UpdatedAt        time.Time      `json:"updated_at"`
	// ClientTaskID 是幂等键：同一 client_task_id 重试不重复创建任务。空值表示调用方
	// 不要求跨重启幂等。
	ClientTaskID string `json:"client_task_id,omitempty"`
	// ClientFingerprint 是提交时请求指纹，用于检测同 key 不同 payload 的冲突。
	ClientFingerprint string `json:"client_fingerprint,omitempty"`
	// Payload 是提交请求的业务负载，随 checkpoint 持久化（checkpoint 恢复后仍可投影）。
	// 展示层/审计不得直接回显其原文；调用方负责在投影时只取非敏感元数据。
	Payload map[string]any `json:"payload,omitempty"`
}

func PublicAccountStatus(status Status) Status {
	switch string(status) {
	case string(StatusQueued), string(StatusRunning):
		return StatusRunning
	case string(StatusCompleted), "success":
		return StatusCompleted
	case string(StatusFailed), "error":
		return StatusFailed
	case string(StatusCancelled), "canceled", "stopped":
		return StatusCancelled
	default:
		if status == "" {
			return StatusRunning
		}
		return status
	}
}

func (s Snapshot) Active() map[string]any {
	return map[string]any{
		"task_id":          s.TaskID,
		"type":             s.Type,
		"tier":             s.Tier,
		"status":           string(PublicAccountStatus(s.Status)),
		"progress":         s.Progress,
		"total":            s.Total,
		"batch_remaining":  s.BatchRemaining,
		"cancel_requested": s.CancelRequested,
	}
}

func (s Snapshot) Terminal() bool {
	switch PublicAccountStatus(s.Status) {
	case StatusCompleted, StatusFailed, StatusCancelled:
		return true
	default:
		return false
	}
}

func (s Snapshot) BatchRemainingValue() int {
	remaining := s.CurrentBatchSize - s.CurrentBatchDone
	if remaining < 0 {
		return 0
	}
	return remaining
}

type SubmitOptions struct {
	Type  string
	Total int
	Tier  Tier
	ID    string
	// ClientTaskID 是幂等键：同一 client_task_id 重试返回既有任务快照。
	ClientTaskID string
	// ClientFingerprint 是调用方提供的请求指纹；为空时从 Type/Tier/Total/Payload 计算。
	// 用于检测同一 client_task_id 是否被不同请求复用（冲突）。
	ClientFingerprint string
	// Payload 是提交请求的业务负载，用于幂等指纹计算。
	Payload any
	// OnCommitted 是可选的原子回调：新任务已注册并持久化到 checkpoint 后、入队前
	// 调用（仍在 m.mu 内）。回调返回错误时 Submit 回滚整个新任务（含 checkpoint），
	// 保持 "先持久化、后可见" 的原子提交语义，不会留下半可见任务。
	// 用于调用方在任务对外可见前追加额外 durable 持久化（例如图片任务的
	// data/image_tasks.json）。回调内不得调用 Manager 其它会获取 m.mu 的方法
	// （否则自死锁）。
	OnCommitted func(Snapshot) error
}

type Handle struct {
	manager *Manager
	id      string
}

func (h Handle) ID() string {
	if h.manager == nil {
		return ""
	}
	return h.id
}

func (h Handle) Snapshot() Snapshot {
	if h.manager == nil {
		return Snapshot{}
	}
	snap, _ := h.manager.Get(h.id)
	return snap
}

func (h Handle) CancelRequested() bool {
	return h.Snapshot().CancelRequested
}

func (h Handle) Bump(progress int, result map[string]any) Snapshot {
	if h.manager == nil {
		return Snapshot{}
	}
	return h.manager.bump(h.id, progress, result)
}

func (h Handle) BumpBatch(size, done int) Snapshot {
	if h.manager == nil {
		return Snapshot{}
	}
	return h.manager.bumpBatch(h.id, size, done)
}

func (h Handle) Succeed(result map[string]any) Snapshot {
	if h.manager == nil {
		return Snapshot{}
	}
	return h.manager.finish(h.id, StatusCompleted, result, "")
}

func (h Handle) Fail(message string) Snapshot {
	if h.manager == nil {
		return Snapshot{}
	}
	return h.manager.finish(h.id, StatusFailed, nil, message)
}

func (h Handle) Stop(result map[string]any) Snapshot {
	if h.manager == nil {
		return Snapshot{}
	}
	return h.manager.finish(h.id, StatusCancelled, result, "")
}

type RunnerFunc func(ctx context.Context, task Handle) error

const (
	// DefaultMaxWorkers 是默认 worker 并发上限。tier 冲突已把同一 tier 的运行任务限制
	// 为至多一个（heavy/light 各一），因此默认 2 个 worker 即可覆盖既有并行语义。
	DefaultMaxWorkers = 2
	// shutdownAbortTimeout 是 Shutdown 在 ctx 取消后等待 worker 退出/任务收尾的最长时限。
	shutdownAbortTimeout = 5 * time.Second
)

// Option 配置 Manager 的可选参数。现有 NewManager() 调用保持兼容。
type Option func(*Manager)

// WithMaxWorkers 设置 worker pool 的并发上限（至少 1）。worker 固定数量 goroutine
// 从内部队列取任务执行；队列中等待的任务不占用 goroutine。
func WithMaxWorkers(n int) Option {
	return func(m *Manager) {
		if n < 1 {
			n = 1
		}
		m.maxWorkers = n
	}
}

// poolItem 是 worker pool 中的一次执行单元。每个带 runner 的任务在 Submit 时入队，
// 由固定数量的 worker goroutine 消费；per-task context 在入队时已创建，取消信号
// （RequestCancel / Shutdown 超时）通过它传递给 runner。
type poolItem struct {
	ctx    context.Context
	id     string
	runner RunnerFunc
}

type Manager struct {
	mu      sync.Mutex
	tasks   map[string]*taskState
	running map[Tier]string
	now     func() time.Time
	newID   func() string
	retain  int

	// checkpointPath 是任务持久化 checkpoint 文件路径；为空时不持久化。
	checkpointPath string
	// checkpointFn 是低层原子写边界；nil 时使用 jsonio.WriteJSON（WithBackup）。
	checkpointFn func(ctx context.Context, path string, snapshots []Snapshot) error
	// clientTasks 记录 client_task_id → task_id 幂等映射，随 checkpoint 持久化。
	clientTasks map[string]string

	// 以下字段实现 bounded worker pool / drain（Track B 最小切片）：
	// 固定数量 worker goroutine 从 poolCh 消费带 runner 的任务，替代原先每任务裸
	// goroutine；maxWorkers 是并发上限。所有字段除 workersWG 外均在 m.mu 下访问。
	maxWorkers  int
	poolCh      chan poolItem
	poolStarted bool
	shutdown    bool
	workersWG   sync.WaitGroup
	// shutdownDone 在 Shutdown 完成（worker 全部退出）后关闭；并发 Shutdown 复用它等待。
	shutdownDone chan struct{}
	// terminalSink 是任务首次进入终态时的可选脱敏投影回调。
	terminalSink TerminalSink
	// recoverErr 记录最近一次显式 Recover 的失败原因。非 nil 时 Manager 对 durable
	// checkpoint 的恢复未证明成功，Submit/Restore/RequestCancel/Persist 一律拒绝，
	// 避免把损坏/未写回的 checkpoint 静默当成可写内存 Manager。
	recoverErr error
}

type taskState struct {
	snapshot Snapshot
	cancel   context.CancelFunc
}

func NewManager(opts ...Option) *Manager {
	m := &Manager{
		tasks:       map[string]*taskState{},
		running:     map[Tier]string{},
		now:         func() time.Time { return time.Now().UTC() },
		newID:       newTaskID,
		retain:      20,
		clientTasks: map[string]string{},
		maxWorkers:  DefaultMaxWorkers,
	}
	for _, opt := range opts {
		opt(m)
	}
	return m
}

func (m *Manager) Submit(opts SubmitOptions, runner RunnerFunc) (Snapshot, error) {
	tier, err := normalizeTier(opts.Tier)
	if err != nil {
		return Snapshot{}, err
	}
	clientKey := strings.TrimSpace(opts.ClientTaskID)
	fp := opts.ClientFingerprint
	if clientKey != "" && fp == "" {
		fp = clientFingerprint(opts)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.writeUnavailableLocked(); err != nil {
		return Snapshot{}, err
	}
	if clientKey != "" {
		if existingID := m.clientTasks[clientKey]; existingID != "" {
			if existing, ok := m.tasks[existingID]; ok {
				if existing.snapshot.ClientFingerprint == fp {
					// 幂等重试：同一 client_task_id + 相同指纹返回既有任务，不重复创建。
					return cloneSnapshot(existing.snapshot), nil
				}
				return Snapshot{}, fmt.Errorf("%w: %s", ErrClientTaskConflict, clientKey)
			}
		}
	}
	if existingID := m.running[tier]; existingID != "" {
		if existing, ok := m.tasks[existingID]; ok && !existing.snapshot.Terminal() {
			return Snapshot{}, fmt.Errorf("%w: %s type=%s", ErrTierConflict, existingID, existing.snapshot.Type)
		}
	}
	id := opts.ID
	if id == "" {
		id = m.newID()
	}
	now := m.now()
	state := &taskState{
		snapshot: Snapshot{
			TaskID:            id,
			ProgressID:        id,
			Type:              opts.Type,
			TaskType:          opts.Type,
			Tier:              tier,
			Status:            StatusRunning,
			Total:             opts.Total,
			Result:            map[string]any{},
			CreatedAt:         now,
			UpdatedAt:         now,
			ClientTaskID:      clientKey,
			ClientFingerprint: fp,
			Payload:           clonePayload(opts.Payload),
		},
	}
	m.tasks[id] = state
	m.running[tier] = id
	if clientKey != "" {
		m.clientTasks[clientKey] = id
	}
	m.pruneLocked()
	if err := m.persistLocked(); err != nil {
		// fail-closed：新任务必须先可持久化再对外可见，否则重启后会因丢失而重复创建。
		// 首次 persist 失败时磁盘未提交该任务，只回滚内存，不必再写 checkpoint。
		m.forgetTaskLocked(id, tier, clientKey)
		return Snapshot{}, err
	}
	// 追加 durable 持久化：仍在 m.mu 内原子执行，失败则回滚整个新任务，避免任务
	// 已可见但额外持久化缺失的分叉状态（例如图片任务的 data/image_tasks.json）。
	if opts.OnCommitted != nil {
		if err := opts.OnCommitted(cloneSnapshot(state.snapshot)); err != nil {
			if persistErr := m.rollbackRegisteredLocked(id, tier, clientKey); persistErr != nil {
				return Snapshot{}, errors.Join(err, persistErr)
			}
			return Snapshot{}, err
		}
	}
	if runner != nil {
		ctx, cancel := context.WithCancel(context.Background())
		state.cancel = cancel
		if err := m.enqueueLocked(ctx, id, runner); err != nil {
			// fail-closed：入队失败（manager 正在关闭或任务 ctx 已取消）时回滚内存状态，
			// 并把回滚结果落盘。checkpoint 回写失败不得吞掉，否则会出现内存已回滚、
			// 磁盘仍保留半提交任务，却只对外报告入队错误。
			cancel()
			if persistErr := m.rollbackRegisteredLocked(id, tier, clientKey); persistErr != nil {
				return Snapshot{}, errors.Join(err, persistErr)
			}
			return Snapshot{}, err
		}
	}
	return cloneSnapshot(state.snapshot), nil
}

// forgetTaskLocked 从内存去掉刚注册的任务与幂等映射。调用方必须持有 m.mu。
func (m *Manager) forgetTaskLocked(id string, tier Tier, clientKey string) {
	delete(m.tasks, id)
	if m.running[tier] == id {
		delete(m.running, tier)
	}
	if clientKey != "" && m.clientTasks[clientKey] == id {
		delete(m.clientTasks, clientKey)
	}
}

// rollbackRegisteredLocked 回滚已写入 checkpoint 但尚未对外提交完成的任务，并把
// 回滚结果写回 checkpoint。调用方必须持有 m.mu。写回失败必须返回给调用方，不得吞掉。
func (m *Manager) rollbackRegisteredLocked(id string, tier Tier, clientKey string) error {
	m.forgetTaskLocked(id, tier, clientKey)
	return m.persistLocked()
}

func (m *Manager) Start(id string) (Snapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state, ok := m.tasks[id]
	if !ok {
		return Snapshot{}, ErrTaskNotFound
	}
	if PublicAccountStatus(state.snapshot.Status) == StatusRunning || state.snapshot.Status == StatusQueued {
		state.snapshot.Status = StatusRunning
		state.snapshot.UpdatedAt = m.now()
	}
	return cloneSnapshot(state.snapshot), nil
}

func (m *Manager) Get(id string) (Snapshot, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state, ok := m.tasks[id]
	if !ok {
		return Snapshot{}, false
	}
	return cloneSnapshot(state.snapshot), true
}

func (m *Manager) RequestCancel(id string) (Snapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.writeUnavailableLocked(); err != nil {
		return Snapshot{}, err
	}
	state, ok := m.tasks[id]
	if !ok {
		return Snapshot{}, ErrTaskNotFound
	}
	if state.snapshot.Terminal() {
		return Snapshot{}, ErrTaskNotActive
	}
	previousCancelRequested := state.snapshot.CancelRequested
	previousUpdatedAt := state.snapshot.UpdatedAt
	state.snapshot.CancelRequested = true
	state.snapshot.UpdatedAt = m.now()
	if err := m.persistLocked(); err != nil {
		state.snapshot.CancelRequested = previousCancelRequested
		state.snapshot.UpdatedAt = previousUpdatedAt
		return Snapshot{}, err
	}
	// checkpoint 已提交后才通知 worker，避免 API 返回失败但取消副作用已生效。
	if state.cancel != nil {
		state.cancel()
	}
	return cloneSnapshot(state.snapshot), nil
}

func (m *Manager) ActiveByTier() map[Tier]Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[Tier]Snapshot{
		TierHeavy: {},
		TierLight: {},
	}
	for _, tier := range []Tier{TierHeavy, TierLight} {
		id := m.running[tier]
		if id == "" {
			continue
		}
		state, ok := m.tasks[id]
		if !ok || state.snapshot.Terminal() {
			continue
		}
		out[tier] = cloneSnapshot(state.snapshot)
	}
	return out
}

func (m *Manager) ActiveSnapshots() map[string]any {
	active := m.ActiveByTier()
	payload := map[string]any{"heavy": nil, "light": nil}
	if snap, ok := active[TierHeavy]; ok && snap.TaskID != "" {
		payload["heavy"] = snap.Active()
	}
	if snap, ok := active[TierLight]; ok && snap.TaskID != "" {
		payload["light"] = snap.Active()
	}
	return payload
}

func (m *Manager) Restore(snapshot Snapshot) (Snapshot, error) {
	tier, err := normalizeTier(snapshot.Tier)
	if err != nil {
		return Snapshot{}, err
	}
	if snapshot.TaskID == "" {
		snapshot.TaskID = newTaskID()
	}
	if snapshot.ProgressID == "" {
		snapshot.ProgressID = snapshot.TaskID
	}
	if snapshot.Type == "" {
		snapshot.Type = snapshot.TaskType
	}
	if snapshot.TaskType == "" {
		snapshot.TaskType = snapshot.Type
	}
	if snapshot.Status == "" {
		snapshot.Status = StatusRunning
	}
	snapshot.Status = PublicAccountStatus(snapshot.Status)
	if snapshot.Result == nil {
		snapshot.Result = map[string]any{}
	}
	if snapshot.Payload == nil {
		snapshot.Payload = map[string]any{}
	}
	snapshot.Tier = tier
	snapshot.BatchRemaining = snapshot.BatchRemainingValue()
	if snapshot.CreatedAt.IsZero() {
		snapshot.CreatedAt = m.now()
	}
	if snapshot.UpdatedAt.IsZero() {
		snapshot.UpdatedAt = snapshot.CreatedAt
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.writeUnavailableLocked(); err != nil {
		return Snapshot{}, err
	}
	if !snapshot.Terminal() {
		if existingID := m.running[tier]; existingID != "" && existingID != snapshot.TaskID {
			if existing, ok := m.tasks[existingID]; ok && !existing.snapshot.Terminal() {
				return Snapshot{}, fmt.Errorf("%w: %s type=%s", ErrTierConflict, existingID, existing.snapshot.Type)
			}
		}
		m.running[tier] = snapshot.TaskID
	}
	m.tasks[snapshot.TaskID] = &taskState{snapshot: cloneSnapshot(snapshot)}
	if snapshot.ClientTaskID != "" {
		m.clientTasks[snapshot.ClientTaskID] = snapshot.TaskID
	}
	if err := m.persistLocked(); err != nil {
		delete(m.tasks, snapshot.TaskID)
		if m.running[tier] == snapshot.TaskID {
			delete(m.running, tier)
		}
		if snapshot.ClientTaskID != "" && m.clientTasks[snapshot.ClientTaskID] == snapshot.TaskID {
			delete(m.clientTasks, snapshot.ClientTaskID)
		}
		return Snapshot{}, err
	}
	return cloneSnapshot(snapshot), nil
}

func (m *Manager) Export() []Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Snapshot, 0, len(m.tasks))
	for _, state := range m.tasks {
		out = append(out, cloneSnapshot(state.snapshot))
	}
	return out
}

func MarshalSnapshot(snapshot Snapshot) ([]byte, error) {
	return json.Marshal(cloneSnapshot(snapshot))
}

func UnmarshalSnapshot(raw []byte) (Snapshot, error) {
	var snapshot Snapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return Snapshot{}, err
	}
	return normalizeSnapshot(snapshot), nil
}

// normalizeSnapshot 规整一次反序列化/恢复的 Snapshot：补齐 ProgressID、Type/TaskType
// 别名、Result 空 map、公共 status 与 BatchRemaining。不修改 Tier/TaskID/时间。
func normalizeSnapshot(snapshot Snapshot) Snapshot {
	if snapshot.ProgressID == "" {
		snapshot.ProgressID = snapshot.TaskID
	}
	if snapshot.Type == "" {
		snapshot.Type = snapshot.TaskType
	}
	if snapshot.TaskType == "" {
		snapshot.TaskType = snapshot.Type
	}
	if snapshot.Status == "" {
		snapshot.Status = StatusRunning
	}
	snapshot.Status = PublicAccountStatus(snapshot.Status)
	if snapshot.Result == nil {
		snapshot.Result = map[string]any{}
	}
	if snapshot.Payload == nil {
		snapshot.Payload = map[string]any{}
	}
	snapshot.BatchRemaining = snapshot.BatchRemainingValue()
	return snapshot
}

func (m *Manager) run(ctx context.Context, id string, runner RunnerFunc) {
	if _, err := m.Start(id); err != nil {
		return
	}
	handle := Handle{manager: m, id: id}
	err := runner(ctx, handle)
	snap := handle.Snapshot()
	if snap.Terminal() {
		return
	}
	if errors.Is(err, ErrDurablePersistFailed) {
		// durable 终态写失败：不得再 Succeed/Fail/Stop，保持非终态。
		return
	}
	if snap.CancelRequested || errors.Is(err, context.Canceled) {
		handle.Stop(map[string]any{"stopped": true})
		return
	}
	if err != nil {
		handle.Fail(err.Error())
		return
	}
	handle.Succeed(nil)
}

// enqueueLocked 把一个带 runner 的任务送入 worker pool。调用方必须持有 m.mu。
// poolCh 的缓冲容量保证在 tier 冲突（同 tier 至多一个非终态任务）约束下入队不会阻塞：
// 任一时刻至多两个非终态 pool 任务（heavy/light 各一），缓冲容量 >= 2 即可容纳。
func (m *Manager) enqueueLocked(ctx context.Context, id string, runner RunnerFunc) error {
	if m.shutdown {
		return ErrShuttingDown
	}
	m.ensureWorkersLocked()
	select {
	case m.poolCh <- poolItem{ctx: ctx, id: id, runner: runner}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ensureWorkersLocked 懒启动固定数量的 worker goroutine。调用方必须持有 m.mu。
// 未提交带 runner 任务前不启动任何 goroutine，避免只读路径（如 GET /api/tasks 兜底
// 新建的 Manager）产生泄漏。
func (m *Manager) ensureWorkersLocked() {
	if m.poolStarted {
		return
	}
	m.poolStarted = true
	buf := m.maxWorkers
	if buf < 2 {
		buf = 2
	}
	m.poolCh = make(chan poolItem, buf)
	for i := 0; i < m.maxWorkers; i++ {
		m.workersWG.Add(1)
		go m.workerLoop()
	}
}

// workerLoop 是固定 worker goroutine 的主循环：持续消费队列并执行任务，直到队列关闭。
func (m *Manager) workerLoop() {
	defer m.workersWG.Done()
	for item := range m.poolCh {
		m.runPoolItem(item)
	}
}

// runPoolItem 执行一个出队的任务。若任务在入队后被取消（RequestCancel 或 Shutdown
// 超时强制取消），不启动 runner 直接进入 cancelled 终态，加快关闭流程。
func (m *Manager) runPoolItem(item poolItem) {
	select {
	case <-item.ctx.Done():
		m.finish(item.id, StatusCancelled, map[string]any{"stopped": true}, "")
		return
	default:
	}
	m.run(item.ctx, item.id, item.runner)
}

// Shutdown 停止 worker pool 并排空队列（drain）：
//   - 调用后 Submit 带 runner 的新任务返回 ErrShuttingDown；
//   - 已排队/运行中的任务允许运行到终态；ctx 提前取消时强制取消剩余任务并尽量停止
//     worker（任务 runner 若忽略 context，最多等待 shutdownAbortTimeout 后返回 ctx.Err()）；
//   - 返回 nil 表示所有 pool 任务已到达终态且 worker goroutine 已退出。
//
// 多次调用安全：后续调用复用首次 shutdown 的完成信号。未启动 pool 的 Manager 直接返回 nil。
func (m *Manager) Shutdown(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	m.mu.Lock()
	if m.shutdown {
		done := m.shutdownDone
		m.mu.Unlock()
		return m.waitShutdown(ctx, done)
	}
	m.shutdown = true
	if !m.poolStarted {
		done := make(chan struct{})
		close(done)
		m.shutdownDone = done
		m.mu.Unlock()
		return nil
	}
	ch := m.poolCh
	done := make(chan struct{})
	m.shutdownDone = done
	m.mu.Unlock()

	// shutdown 已在 m.mu 下置位，此后 enqueueLocked 不会再把新任务送入 ch，关闭安全。
	close(ch)
	go func() {
		m.workersWG.Wait()
		close(done)
	}()
	return m.waitShutdown(ctx, done)
}

// waitShutdown 等待 shutdown 完成信号。ctx 提前取消时强制取消剩余任务并做有界等待。
func (m *Manager) waitShutdown(ctx context.Context, done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	case <-ctx.Done():
	}
	m.cancelAllActive()
	select {
	case <-done:
		return ctx.Err()
	case <-time.After(shutdownAbortTimeout):
		return ctx.Err()
	}
}

// cancelAllActive 取消所有已创建的 per-task context（含排队中与运行中任务）。
// 调用方不必持有 m.mu；内部加锁并幂等取消。
func (m *Manager) cancelAllActive() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, state := range m.tasks {
		if state.cancel != nil {
			state.cancel()
		}
	}
}

func (m *Manager) bump(id string, progress int, result map[string]any) Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	state, ok := m.tasks[id]
	if !ok {
		return Snapshot{}
	}
	if progress >= 0 {
		state.snapshot.Progress = progress
	}
	if result != nil {
		if state.snapshot.Result == nil {
			state.snapshot.Result = map[string]any{}
		}
		for key, value := range result {
			state.snapshot.Result[key] = value
		}
	}
	state.snapshot.UpdatedAt = m.now()
	return cloneSnapshot(state.snapshot)
}

func (m *Manager) bumpBatch(id string, size, done int) Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	state, ok := m.tasks[id]
	if !ok {
		return Snapshot{}
	}
	if size < 0 {
		size = 0
	}
	if done < 0 {
		done = 0
	}
	if done > size {
		done = size
	}
	state.snapshot.CurrentBatchSize = size
	state.snapshot.CurrentBatchDone = done
	state.snapshot.BatchRemaining = state.snapshot.BatchRemainingValue()
	state.snapshot.UpdatedAt = m.now()
	return cloneSnapshot(state.snapshot)
}

func (m *Manager) finish(id string, status Status, result map[string]any, message string) Snapshot {
	m.mu.Lock()
	state, ok := m.tasks[id]
	if !ok {
		m.mu.Unlock()
		return Snapshot{}
	}
	if state.snapshot.Terminal() {
		snapshot := cloneSnapshot(state.snapshot)
		m.mu.Unlock()
		return snapshot
	}
	state.snapshot.Status = PublicAccountStatus(status)
	if result != nil {
		if state.snapshot.Result == nil {
			state.snapshot.Result = map[string]any{}
		}
		for key, value := range result {
			state.snapshot.Result[key] = value
		}
	}
	if message != "" {
		state.snapshot.Error = message
	}
	state.snapshot.UpdatedAt = m.now()
	if m.running[state.snapshot.Tier] == id {
		delete(m.running, state.snapshot.Tier)
	}
	if state.cancel != nil {
		state.cancel()
	}
	// 终态必须尽力落盘；失败不阻塞任务体收尾，恢复时该任务会按非终态被明确终止。
	_ = m.persistLocked()
	snapshot := cloneSnapshot(state.snapshot)
	terminalEvent := terminalEventFromSnapshot(snapshot)
	m.mu.Unlock()
	// sink 在锁外调用，避免投影回调重入 Manager 造成死锁。
	m.emitTerminal(terminalEvent)
	return snapshot
}

func (m *Manager) pruneLocked() {
	if len(m.tasks) <= m.retain {
		return
	}
	type item struct {
		id        string
		createdAt time.Time
	}
	old := make([]item, 0)
	for id, state := range m.tasks {
		if state.snapshot.Terminal() {
			old = append(old, item{id: id, createdAt: state.snapshot.CreatedAt})
		}
	}
	for len(m.tasks) > m.retain && len(old) > 0 {
		oldest := 0
		for i := 1; i < len(old); i++ {
			if old[i].createdAt.Before(old[oldest].createdAt) {
				oldest = i
			}
		}
		delete(m.tasks, old[oldest].id)
		// 被裁剪任务的 client_task_id 映射一并清理，避免残留导致幂等误判。
		for key, taskID := range m.clientTasks {
			if taskID == old[oldest].id {
				delete(m.clientTasks, key)
			}
		}
		old = append(old[:oldest], old[oldest+1:]...)
	}
}

func cloneSnapshot(snapshot Snapshot) Snapshot {
	out := snapshot
	out.Status = PublicAccountStatus(snapshot.Status)
	if snapshot.Result != nil {
		out.Result = make(map[string]any, len(snapshot.Result))
		for key, value := range snapshot.Result {
			out.Result[key] = value
		}
	} else {
		out.Result = map[string]any{}
	}
	if snapshot.Payload != nil {
		out.Payload = clonePayload(snapshot.Payload)
	} else {
		out.Payload = map[string]any{}
	}
	out.BatchRemaining = out.BatchRemainingValue()
	return out
}

func clonePayload(payload any) map[string]any {
	if payload == nil {
		return map[string]any{}
	}
	m, ok := payload.(map[string]any)
	if !ok {
		return map[string]any{"value": payload}
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return m
	}
	var out map[string]any
	if err := jsonio.Unmarshal(raw, &out); err != nil || out == nil {
		return map[string]any{}
	}
	return out
}

func normalizeTier(tier Tier) (Tier, error) {
	switch Tier(string(tier)) {
	case "", TierHeavy:
		return TierHeavy, nil
	case TierLight:
		return TierLight, nil
	default:
		return "", fmt.Errorf("%w: %s", ErrInvalidTier, tier)
	}
}

func newTaskID() string {
	var buf [6]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UTC().UnixNano())
	}
	return hex.EncodeToString(buf[:])
}
