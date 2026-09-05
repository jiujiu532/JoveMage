// Package lifecycle 提供 JoveMage Go 后端的最小本地生命周期 runtime。
//
// # 背景
//
// Python FastAPI 的 lifespan（api/app.py）在启动/关闭时管理账号巡检、图片清理、
// 日志清理、channel usage retention、Firefly 刷新 daemon 与备份调度等后台线程。
// Go 组合根（internal/app）目前只管理 HTTP server 生命周期（App.Run），尚未提供
// 后台调度骨架。本包提供与 Python 对应但默认不触网、不改生产路径的本地 runtime：
//
//   - 可注入的时钟（Clock）与提供者（Job.Run），便于离线 fake 测试；
//   - 每个 Job 独立运行，错误/panic 被隔离并记录，单次失败不会终止后续调度；
//   - bounded shutdown：Shutdown(ctx) 停止接收新周期并等待在飞任务，ctx 超时返回；
//   - 默认空 runtime：不注册任何 Job 时不启动任何 goroutine，也不创建文件或访问网络。
//
// # 使用
//
//	rt := lifecycle.New(lifecycle.Options{Logger: logger, Clock: lifecycle.RealClock{}})
//	_ = rt.Add(lifecycle.Job{
//		Name:       "logs-retention",
//		Interval:   time.Hour,
//		RunOnStart: true,
//		Run: func(ctx context.Context, now time.Time) error {
//			return runLogRetention(ctx, now)
//		},
//	})
//	rt.Start()
//	defer rt.Shutdown(ctx)
//
// 组合根在 internal/app 装配 Runtime 并注入 Job；默认不注册任何任务，保持
// Python owner 与 flag-off 行为。跨进程 fencing 未完成前不得把 Job 指向 live path。
package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jiujiu532/jovemage/internal/observability"
)

// DefaultShutdownTimeout 是 Shutdown 在调用方 ctx 无超时时的兜底上限。
const DefaultShutdownTimeout = 10 * time.Second

// ErrAlreadyStarted 表示在 Runtime.Start 之后仍调用 Add（任务注册必须在启动前完成）。
var ErrAlreadyStarted = errors.New("lifecycle: runtime already started")

// Job 是一个后台生命周期任务。Name 是稳定任务名（用于日志/观测）；Run 是实际提供者
// 逻辑，每次触发时收到当前时钟时间。Interval <= 0 且 RunOnStart 为 false 时不启动
// goroutine；Interval <= 0 且 RunOnStart 为 true 时只在启动时运行一次。
//
// 安全边界：Job.Run 的调用方负责自身 owner gate（例如写入经
// control.Manager.WithWrite 包裹）与脱敏；本 runtime 只负责调度、错误/panic 隔离
// 与 bounded shutdown，不访问网络、不创建文件。
type Job struct {
	Name string
	// Interval 是两次周期运行之间的最小间隔；<=0 表示不做周期调度。
	Interval time.Duration
	// RunOnStart 为 true 时，Start 后会先立即执行一次 Run。
	RunOnStart bool
	// Run 在每次到期时执行。ctx 在 Shutdown 时被取消，长任务应观察 ctx 以便尽早退出。
	// now 来自注入的 Clock，可用于 retention cutoff 等时间敏感逻辑。
	Run func(ctx context.Context, now time.Time) error
}

// Options 配置 Runtime。
type Options struct {
	// Logger 用于记录任务错误/panic；nil 时静默跳过日志。
	Logger *observability.Logger
	// Clock 是任务时间源；nil 时使用 RealClock。
	Clock Clock
}

// jobState 是注册后的单个任务内部状态。
type jobState struct {
	job  Job
	stop chan struct{}
	once sync.Once
}

func (s *jobState) stopOnce() { s.once.Do(func() { close(s.stop) }) }

// Runtime 是一个后台生命周期 runtime：注册 Job → Start → Shutdown。
//
// 并发语义：
//   - Add 只能在 Start 之前调用，否则返回 ErrAlreadyStarted；
//   - Start 幂等；空 runtime（无任何 Job）调用 Start 不启动任何 goroutine；
//   - Shutdown 幂等；对未 Start 的 runtime 直接返回 nil；
//   - Shutdown 关闭各任务的停止信号并取消任务 ctx，等待在飞任务结束；调用方 ctx
//     超时时返回 ctx.Err()（任务可能仍在收尾，但不会再调度新周期）。
type Runtime struct {
	logger *observability.Logger
	clock  Clock

	mu      sync.Mutex
	jobs    []*jobState
	started bool
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

// New 构造一个空 Runtime。未注册任何 Job 时，Start/Shutdown 均为无副作用 no-op。
func New(opts Options) *Runtime {
	clock := opts.Clock
	if clock == nil {
		clock = RealClock{}
	}
	return &Runtime{
		logger: opts.Logger,
		clock:  clock,
	}
}

// Add 注册一个后台任务。必须在 Start 之前调用。
func (r *Runtime) Add(job Job) error {
	if job.Run == nil {
		return errors.New("lifecycle: job Run must not be nil")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.started {
		return ErrAlreadyStarted
	}
	if strings.TrimSpace(job.Name) == "" {
		job.Name = fmt.Sprintf("job-%d", len(r.jobs))
	}
	r.jobs = append(r.jobs, &jobState{job: job, stop: make(chan struct{})})
	return nil
}

// Jobs 返回已注册任务名（稳定顺序）。用于组合根观测与日志，不启动任何 goroutine。
func (r *Runtime) Jobs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.jobs))
	for _, js := range r.jobs {
		out = append(out, js.job.Name)
	}
	return out
}

// Start 启动所有已注册 Job。幂等；空 runtime 不启动任何 goroutine。
func (r *Runtime) Start() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.started {
		return
	}
	r.started = true
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	for _, js := range r.jobs {
		if !js.job.RunOnStart && js.job.Interval <= 0 {
			continue
		}
		r.wg.Add(1)
		go r.runJob(ctx, js)
	}
}

// Shutdown 停止所有任务：关闭各任务的停止信号并取消任务 ctx，等待在飞任务结束。
// 返回 nil 表示全部任务 goroutine 已退出；ctx 提前取消时返回 ctx.Err()，表示部分
// 任务仍在收尾（此后不会再调度新周期）。对未 Start 的 runtime 直接返回 nil。
//
// 有界性：若调用方 ctx 未设置 deadline，则用 DefaultShutdownTimeout 作为兜底上限，
// 保证阻塞任务不会让进程退出无限期等待。
func (r *Runtime) Shutdown(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultShutdownTimeout)
		defer cancel()
	}
	r.mu.Lock()
	if !r.started {
		r.mu.Unlock()
		return nil
	}
	for _, js := range r.jobs {
		js.stopOnce()
	}
	if r.cancel != nil {
		r.cancel()
	}
	r.mu.Unlock()

	done := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// runJob 是单个任务的主循环：可选启动时运行一次，之后按固定间隔周期运行，
// 直到 Shutdown 关闭停止信号。每个任务独立 goroutine，任务之间不共享状态。
func (r *Runtime) runJob(ctx context.Context, js *jobState) {
	defer r.wg.Done()
	if js.job.RunOnStart {
		r.runOnce(ctx, js)
	}
	if js.job.Interval <= 0 {
		return
	}
	timer := time.NewTimer(js.job.Interval)
	defer timer.Stop()
	for {
		select {
		case <-js.stop:
			return
		case <-timer.C:
			r.runOnce(ctx, js)
			timer.Reset(js.job.Interval)
		}
	}
}

// runOnce 执行一次任务 Run，隔离错误与 panic：Run 返回错误记录 warning，panic
// 被恢复并记录 error；两种情况都不会终止后续调度。
func (r *Runtime) runOnce(ctx context.Context, js *jobState) {
	defer func() {
		if recovered := recover(); recovered != nil {
			r.logError(map[string]any{
				"event": "lifecycle_job_panic",
				"job":   js.job.Name,
				"panic": fmt.Sprintf("%v", recovered),
			})
		}
	}()
	now := r.clock.Now()
	if err := js.job.Run(ctx, now); err != nil {
		r.logWarning(map[string]any{
			"event": "lifecycle_job_error",
			"job":   js.job.Name,
			"error": err.Error(),
		})
	}
}

// logWarning 在 logger 存在时记录结构化 warning；logger 为 nil 时静默跳过。
func (r *Runtime) logWarning(event map[string]any) {
	if r.logger != nil {
		r.logger.Warning(event)
	}
}

// logError 在 logger 存在时记录结构化 error；logger 为 nil 时静默跳过。
func (r *Runtime) logError(event map[string]any) {
	if r.logger != nil {
		r.logger.Error(event)
	}
}
