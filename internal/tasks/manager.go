package tasks

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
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
	ErrInvalidTier   = errors.New("invalid task tier")
	ErrTierConflict  = errors.New("task tier already running")
	ErrTaskNotFound  = errors.New("task not found")
	ErrTaskNotActive = errors.New("task is not active")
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

type Manager struct {
	mu      sync.Mutex
	tasks   map[string]*taskState
	running map[Tier]string
	now     func() time.Time
	newID   func() string
	retain  int
}

type taskState struct {
	snapshot Snapshot
	cancel   context.CancelFunc
}

func NewManager() *Manager {
	return &Manager{
		tasks:   map[string]*taskState{},
		running: map[Tier]string{},
		now:     func() time.Time { return time.Now().UTC() },
		newID:   newTaskID,
		retain:  20,
	}
}

func (m *Manager) Submit(opts SubmitOptions, runner RunnerFunc) (Snapshot, error) {
	tier, err := normalizeTier(opts.Tier)
	if err != nil {
		return Snapshot{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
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
			TaskID:     id,
			ProgressID: id,
			Type:       opts.Type,
			TaskType:   opts.Type,
			Tier:       tier,
			Status:     StatusRunning,
			Total:      opts.Total,
			Result:     map[string]any{},
			CreatedAt:  now,
			UpdatedAt:  now,
		},
	}
	m.tasks[id] = state
	m.running[tier] = id
	m.pruneLocked()
	if runner != nil {
		ctx, cancel := context.WithCancel(context.Background())
		state.cancel = cancel
		go m.run(ctx, id, runner)
	}
	return cloneSnapshot(state.snapshot), nil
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
	state, ok := m.tasks[id]
	if !ok {
		return Snapshot{}, ErrTaskNotFound
	}
	if state.snapshot.Terminal() {
		return Snapshot{}, ErrTaskNotActive
	}
	state.snapshot.CancelRequested = true
	state.snapshot.UpdatedAt = m.now()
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
	if !snapshot.Terminal() {
		if existingID := m.running[tier]; existingID != "" && existingID != snapshot.TaskID {
			if existing, ok := m.tasks[existingID]; ok && !existing.snapshot.Terminal() {
				return Snapshot{}, fmt.Errorf("%w: %s type=%s", ErrTierConflict, existingID, existing.snapshot.Type)
			}
		}
		m.running[tier] = snapshot.TaskID
	}
	m.tasks[snapshot.TaskID] = &taskState{snapshot: cloneSnapshot(snapshot)}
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
	if snapshot.ProgressID == "" {
		snapshot.ProgressID = snapshot.TaskID
	}
	if snapshot.Type == "" {
		snapshot.Type = snapshot.TaskType
	}
	if snapshot.TaskType == "" {
		snapshot.TaskType = snapshot.Type
	}
	if snapshot.Result == nil {
		snapshot.Result = map[string]any{}
	}
	snapshot.Status = PublicAccountStatus(snapshot.Status)
	snapshot.BatchRemaining = snapshot.BatchRemainingValue()
	return snapshot, nil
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
	defer m.mu.Unlock()
	state, ok := m.tasks[id]
	if !ok {
		return Snapshot{}
	}
	if state.snapshot.Terminal() {
		return cloneSnapshot(state.snapshot)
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
	return cloneSnapshot(state.snapshot)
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
	out.BatchRemaining = out.BatchRemainingValue()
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
