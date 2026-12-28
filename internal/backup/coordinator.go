package backup

import "sync"

// SnapshotCoordinator 协调常规业务写盘与在线备份一致性快照之间的并发访问。
//
// 锁语义（基于 sync.RWMutex）：
//   - 常规业务状态写盘（如生图结算同时落盘 channel_usage.json、image_tasks.json、
//     image_index.json 与图片文件）通过 RLockBusinessWrite / BeginMutation /
//     RunUnderBusinessWrite 持有共享读锁，常规并发业务之间互不阻塞；
//   - 在线备份（backup.Create）通过 LockSnapshot / SnapshotLocker 持有独占写锁，
//     等待所有进行中的跨文件业务结算完成并短暂阻塞新写入进入，在冻结一致性业务文件快照
//     后立即释放锁，再在锁外流式打包 ZIP，避免「1 条成功图片任务、0 条用量」等跨文件撕裂。
type SnapshotCoordinator struct {
	mu sync.RWMutex
}

// NewSnapshotCoordinator 创建一个可供各业务域与备份服务共享的跨业务一致性协调器。
func NewSnapshotCoordinator() *SnapshotCoordinator {
	return &SnapshotCoordinator{}
}

// RLockBusinessWrite 获取业务写共享锁，返回幂等的释放函数。
// receiver 为 nil 时为无操作，便于调用方在不启用备份协调时零分支使用。
func (c *SnapshotCoordinator) RLockBusinessWrite() func() {
	if c == nil {
		return func() {}
	}
	c.mu.RLock()
	var once sync.Once
	return func() {
		once.Do(c.mu.RUnlock)
	}
}

// BeginMutation 是 RLockBusinessWrite 的语义别名，用于在跨文件业务变更（如结算落盘）前获取共享锁。
func (c *SnapshotCoordinator) BeginMutation() func() {
	return c.RLockBusinessWrite()
}

// RunUnderBusinessWrite 在业务写共享锁保护下执行 fn，返回 fn 的错误。
func (c *SnapshotCoordinator) RunUnderBusinessWrite(fn func() error) error {
	if fn == nil {
		return nil
	}
	unlock := c.RLockBusinessWrite()
	defer unlock()
	return fn()
}

// LockSnapshot 获取在线备份独占快照锁，返回幂等的释放函数。
// receiver 为 nil 时为无操作。
func (c *SnapshotCoordinator) LockSnapshot() func() {
	if c == nil {
		return func() {}
	}
	c.mu.Lock()
	var once sync.Once
	return func() {
		once.Do(c.mu.Unlock)
	}
}

// SnapshotLocker 返回独占快照锁对应的 sync.Locker 适配器，可直接赋给 CreateOptions.SnapshotLock。
// receiver 为 nil 时返回 nil。
func (c *SnapshotCoordinator) SnapshotLocker() sync.Locker {
	if c == nil {
		return nil
	}
	return &c.mu
}
