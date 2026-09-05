// Package logs 实现 Phase C5b Logs 的 owner-gated 管理写域（LogsDomain）。
//
// 本切片只接管 `logs.jsonl` 的 admin 管理删除（POST /api/logs/delete）：
//   - 按 id 删除完整 JSONL raw line；保留其它行的原始字节（含坏行、空行、CRLF、
//     尾部未换行半行、unknown 字段与大整数），绝不把 JSONL 改写成 JSON array，
//     也绝不重排或重序列化未删除的行。
//   - 唯一 transaction mutex 串行全部删除；每次写先 reload 最新 raw 内容，按行
//     解析 id（缺失 id 用与只读 reader 一致的 LegacyLogID），再做原子重写 + `.bak`，
//     read-back/checksum 对照后才推进 generation。
//   - 顶层删除仅一次进入 control.Manager.WithWrite(control.DomainLogs, ...)
//     （单次 owner permit）。调用方（HTTP handler）不得再用 WithWrite 包裹本域
//     Delete，否则 WriterOwner 非可重入 mutex 会自死锁。
//   - 锁序固定为 owner.mu → LogsDomain.mu。
//
// 安全约束：
//   - idempotency record 只保存 actor、canonical fingerprint、removed 计数与 scalar
//     public result，不保存 raw ids/请求体、绝对路径或 credential。
//   - 真正 no-op（空 ids、文件缺失、无匹配行）不写盘、不推进 generation、不占用
//     idempotency key。
//   - 主文件替换成功但 `.bak` 失败是 durable committed-degraded：以 primary
//     read-back 为准推进 generation 并标记 degraded，不得错误恢复旧快照覆盖已提交
//     primary。其它写/read-back/checksum 失败用写前快照恢复；恢复失败后本域
//     fail-closed，后续写全部拒绝。
//   - Python 仍是生产 type=call writer；本域不做 append、retention、runtime 日志
//     文件来源或 scheduler。Usage/聚合行不在本切片。
package logs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jiujiu532/jovemage/internal/control"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/storage"
)

const (
	// logsIdemMaxRecords 是 logs 域 idempotency 记录的 FIFO 上界。
	logsIdemMaxRecords = 256
	// logsRestoreTimeout 保证请求取消后仍有一个有界窗口恢复已经被替换的主文件。
	logsRestoreTimeout = 5 * time.Second
)

// WriteMeta 是 logs 域写请求的控制元信息（不写入 logs.jsonl）。
type WriteMeta struct {
	ExpectedGeneration *uint64
	IdempotencyKey     string
}

// Actor 标识发起写操作的调用方。
type Actor struct {
	ID        string
	RequestID string
	TraceID   string
}

// AuditEvent 是一次已提交 Logs mutation 的脱敏审计投影。Fingerprint 与 SnapshotID
// 均为 checksum，不含 raw ids、绝对路径、请求体或 credential。
type AuditEvent struct {
	Domain             string
	Action             string
	Actor              string
	Fingerprint        string
	Count              int
	Generation         uint64
	CurrentGeneration  uint64
	PreviousGeneration uint64
	SnapshotID         string
	RequestID          string
	TraceID            string
	Degraded           bool
	Result             string
}

// AuditFunc 是可选的审计回调；nil 时不发送事件。
type AuditFunc func(AuditEvent)

// DeleteResult 是一次 logs 删除的结果投影。Generation 是本次/原提交的域 generation，
// CurrentGeneration 是响应时域的当前 generation（避免 replay 后把旧 generation
// 当作当前 fencing token）。
type DeleteResult struct {
	Removed            int    `json:"removed"`
	Generation         uint64 `json:"generation"`
	CurrentGeneration  uint64 `json:"current_generation"`
	PreviousGeneration uint64 `json:"previous_generation"`
	Idempotent         bool   `json:"idempotent"`
	Degraded           bool   `json:"degraded"`
	SnapshotID         string `json:"snapshot_id,omitempty"`
}

// LogRepository 是 C5b 组合根对 HTTP 暴露的日志管理写端口。Delete 已在内部应用
// DomainLogs owner gate（单次 permit）；handler 不应再包裹 control.Manager.WithWrite。
type LogRepository interface {
	Generation() uint64
	Delete(context.Context, []string, WriteMeta, Actor) (DeleteResult, error)
}

// LogsGenerationConflictError 表示 expected_generation 与当前 generation 不匹配。
type LogsGenerationConflictError struct {
	Domain   string
	Expected uint64
	Current  uint64
}

func (e *LogsGenerationConflictError) Error() string {
	return fmt.Sprintf("logs generation conflict: expected %d, current %d", e.Expected, e.Current)
}

// LogsIdempotencyConflictError 表示同一 idempotency_key 已用于不同的请求。
type LogsIdempotencyConflictError struct {
	Key string
}

func (e *LogsIdempotencyConflictError) Error() string {
	return fmt.Sprintf("logs idempotency conflict: key %q was already used with a different request", e.Key)
}

// LogsValidationError 表示业务校验失败（对应 Python 400）。
type LogsValidationError struct {
	Message string
}

func (e *LogsValidationError) Error() string { return e.Message }

// LogsUnavailableError 表示 logs 域仓库 fail-closed（恢复失败/数据损坏），后续写
// 全部拒绝，直到恢复。
type LogsUnavailableError struct {
	Err error
}

func (e *LogsUnavailableError) Error() string {
	return fmt.Sprintf("logs unavailable: %v", e.Err)
}

func (e *LogsUnavailableError) Unwrap() error { return e.Err }

// LogsWriteNotEnabledError 表示 logs 域未装配 owner gate（control 为 nil），写入不启用。
type LogsWriteNotEnabledError struct{}

func (e *LogsWriteNotEnabledError) Error() string {
	return "logs write not enabled: control plane not configured"
}

// logsIdemRecord 记录 logs 域 idempotency_key 的绑定信息。只保存脱敏/标量 public
// result（removed、generation、degraded、SnapshotID），绝不保存 raw ids、请求体、
// 绝对路径或 credential。
type logsIdemRecord struct {
	Actor              string
	Fingerprint        string
	Op                 string // "delete_logs"
	Removed            int
	Generation         uint64
	PreviousGeneration uint64
	Degraded           bool
	SnapshotID         string
}

// LogsDomain 是 logs.jsonl 域写的共享事务状态。组合根创建一个实例并注入唯一
// control.Manager（DomainLogs owner）；写先经本域 mutex 串行，成功后一次推进共享
// generation。
type LogsDomain struct {
	control *control.Manager
	path    string

	// writeFn 是 logs.jsonl 的低层原子写边界；nil 时使用 writeLogsAtomic
	// （primary + `.bak`）。测试通过它注入写故障（BackupError / read-back /
	// checksum 校验路径）。
	writeFn func(ctx context.Context, path string, content []byte) error

	mu             sync.Mutex
	gen            uint64
	idem           map[string]logsIdemRecord
	idemOrder      []string
	unavailableErr error
	fence          *logsFenceMarker
	// audit 是可选审计回调；nil 时不发事件。回调在锁外同步调用，必须快速返回，
	// 且不得再次调用本域任何方法（否则会自死锁或重入）。
	audit AuditFunc
}

// NewLogsDomain 构造 logs 删除事务域。path 是 logs.jsonl 的实际路径（与只读 reader
// 同源）；ctrl 为 nil 时所有写 fail-closed（不创建目录、不猜测路径）。
func NewLogsDomain(ctrl *control.Manager, path string) *LogsDomain {
	domain := &LogsDomain{
		control: ctrl,
		path:    strings.TrimSpace(path),
		idem:    map[string]logsIdemRecord{},
	}
	domain.restoreFence()
	return domain
}

func (d *LogsDomain) restoreFence() {
	if d.path == "" {
		return
	}
	marker, err := loadLogsFence(d.path)
	if err == nil {
		marker, err = recoverLogsFence(d.path, marker)
	}
	if err != nil {
		d.unavailableErr = err
		return
	}
	if marker == nil {
		return
	}
	sum, exists, err := logsFenceChecksum(d.path)
	if err != nil || !exists || sum != marker.Checksum {
		d.unavailableErr = errors.New("logs: generation checksum mismatch")
		return
	}
	d.fence, d.gen = marker, marker.Generation
	for _, rec := range marker.Idempotency {
		d.idem[rec.Key] = logsIdemRecord{Actor: rec.Actor, Fingerprint: rec.Fingerprint, Op: rec.Op, Removed: rec.Removed, Generation: rec.Generation, PreviousGeneration: rec.PreviousGeneration, SnapshotID: rec.SnapshotID}
		d.idemOrder = append(d.idemOrder, rec.Key)
	}
}

// SetAuditFunc 绑定可选审计回调。每个已提交的 mutation（非 no-op、非 replay）恰好
// 触发一次回调，事件只含脱敏标量（actor/trace/request、opaque fingerprint、snapshot
// checksum、generation/count/degraded/result），不含 raw ids/body/path/credential。
// 回调在锁外同步调用，必须快速返回且不得再次调用本域任何方法。nil 可取消审计。
func (d *LogsDomain) SetAuditFunc(fn AuditFunc) {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.audit = fn
	d.mu.Unlock()
}

// emitAudit 在锁外调用可选审计回调；ev 为 nil（no-op/replay/失败路径）时不发送。
func (d *LogsDomain) emitAudit(ev *AuditEvent) {
	if d == nil || ev == nil {
		return
	}
	d.mu.Lock()
	fn := d.audit
	current := d.gen
	d.mu.Unlock()
	if fn != nil {
		emitted := *ev
		emitted.CurrentGeneration = current
		fn(emitted)
	}
}

// Generation 返回当前 logs 域 generation（供错误响应与展示）。nil 返回 0。
func (d *LogsDomain) Generation() uint64 {
	if d == nil {
		return 0
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.gen
}

// Delete 是 POST /api/logs/delete 的域入口：删除 ids 命中的 JSONL raw line，返回
// 删除数量。内部应用 DomainLogs owner gate（单次 permit）。
// 空 ids 是纯 no-op：不要求 owner gate，直接返回 removed=0（Python 兼容）。
// 文件缺失 / 无匹配行同样是 no-op（不写盘、不推进 generation、不占用 idempotency
// key），但非空 ids 仍先经过 owner gate；owner 未激活或 flag 关闭时返回 503
// write_not_enabled，符合写路由默认只读语义。
func (d *LogsDomain) Delete(ctx context.Context, ids []string, meta WriteMeta, actor Actor) (DeleteResult, error) {
	if d == nil {
		return DeleteResult{}, &LogsWriteNotEnabledError{}
	}
	if err := ctx.Err(); err != nil {
		return DeleteResult{}, err
	}
	targets := normalizeLogIDs(ids)
	if len(targets) == 0 {
		gen := d.Generation()
		return DeleteResult{Removed: 0, Generation: gen, CurrentGeneration: gen, PreviousGeneration: gen}, nil
	}
	if d.control == nil {
		return DeleteResult{}, &LogsWriteNotEnabledError{}
	}
	var result DeleteResult
	var auditEv *AuditEvent
	gateErr := d.control.WithWrite(control.DomainLogs, ctx, func(ctx context.Context) error {
		var innerErr error
		result, auditEv, innerErr = d.deleteLocked(ctx, targets, meta, actor)
		return innerErr
	})
	if gateErr != nil {
		return DeleteResult{}, gateErr
	}
	d.emitAudit(auditEv)
	return result, nil
}

// deleteLocked 执行删除语义。调用方必须已持有 owner gate；本方法内取 d.mu。
// 返回的 auditEv 只在真实提交（非 no-op、非 replay）时非 nil，由外层在锁外发送。
// targets 已由 normalizeLogIDs 去重。
func (d *LogsDomain) deleteLocked(ctx context.Context, targets map[string]struct{}, meta WriteMeta, actor Actor) (DeleteResult, *AuditEvent, error) {
	if err := ctx.Err(); err != nil {
		return DeleteResult{}, nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return DeleteResult{}, nil, err
	}
	if d.unavailableErr != nil {
		return DeleteResult{}, nil, &LogsUnavailableError{Err: fmt.Errorf("repository unavailable: %w", d.unavailableErr)}
	}
	path := strings.TrimSpace(d.path)
	if path == "" {
		return DeleteResult{}, nil, &LogsUnavailableError{Err: errors.New("logs path is empty")}
	}
	raw, present, err := readRawLogs(path)
	if err != nil {
		return DeleteResult{}, nil, &LogsUnavailableError{Err: fmt.Errorf("logs read failed: %w", err)}
	}
	prevGen := d.gen
	key := strings.TrimSpace(meta.IdempotencyKey)
	fp := logsFingerprint(actor.ID, "delete_logs", map[string]any{"ids": idsMapToList(targets)})
	if rec, err := d.checkIdemLocked(key, actor.ID, fp); err != nil {
		return DeleteResult{}, nil, err
	} else if rec != nil {
		return d.replayIdemLocked(rec)
	}
	if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
		return DeleteResult{}, nil, &LogsGenerationConflictError{Domain: "logs", Expected: *meta.ExpectedGeneration, Current: prevGen}
	}
	content, removed := filterLogLines(raw, present, targets)
	// 真正 no-op：文件缺失、空文件或没有匹配 id，不写盘、不推进 generation、不占 key。
	if removed == 0 {
		result := DeleteResult{Removed: 0, Generation: prevGen, CurrentGeneration: prevGen, PreviousGeneration: prevGen}
		return result, nil, nil
	}
	snapshotID, degraded, err := d.commitLogsLocked(ctx, content, raw, present, key, actor.ID, fp)
	if err != nil {
		return DeleteResult{}, nil, err
	}
	d.gen = prevGen + 1
	result := DeleteResult{
		Removed:            removed,
		Generation:         prevGen + 1,
		CurrentGeneration:  prevGen + 1,
		PreviousGeneration: prevGen,
		Degraded:           degraded,
		SnapshotID:         snapshotID,
	}
	auditEv := &AuditEvent{
		Domain:             "logs",
		Action:             "delete_logs",
		Actor:              actor.ID,
		Fingerprint:        fp,
		Count:              removed,
		Generation:         prevGen + 1,
		CurrentGeneration:  prevGen + 1,
		PreviousGeneration: prevGen,
		SnapshotID:         snapshotID,
		RequestID:          actor.RequestID,
		TraceID:            actor.TraceID,
		Degraded:           degraded,
		Result:             "ok",
	}
	if key != "" {
		d.storeIdemLocked(key, logsIdemRecord{
			Actor:              actor.ID,
			Fingerprint:        fp,
			Op:                 "delete_logs",
			Removed:            removed,
			Generation:         prevGen + 1,
			PreviousGeneration: prevGen,
			Degraded:           degraded,
			SnapshotID:         snapshotID,
		})
	}
	return result, auditEv, nil
}

// commitLogsLocked 执行 logs.jsonl 原子重写（含 `.bak`）并 read-back/checksum 校验，
// 成功后返回 (snapshotID, degraded)。snapshotID 是提交后内容的 SHA-256 checksum
// （即 read-back 对照的 candidate checksum），用作结果与审计的稳定快照标识。
// degraded 表示 BackupError 语义（主文件替换成功但 `.bak` 失败）。其它写/read-back/
// checksum 失败用写前快照恢复，恢复失败则本域 fail-closed。调用方必须已持有 d.mu。
func (d *LogsDomain) commitLogsLocked(ctx context.Context, content, prev []byte, prevExists bool, idemKey, actorID, fp string) (snapshotID string, degraded bool, err error) {
	path := strings.TrimSpace(d.path)
	if path == "" {
		return "", false, &LogsUnavailableError{Err: errors.New("logs path is empty")}
	}
	base, exists, ce := logsFenceChecksum(path)
	if d.fence != nil && (ce != nil || !exists || base != d.fence.Checksum) {
		return "", false, &StaleLogsError{}
	}
	if d.fence == nil && ce != nil {
		base = ""
	}
	s := sha256.Sum256(content)
	cand := hex.EncodeToString(s[:])
	next := logsFenceMarker{SchemaVersion: logsFenceSchema, Resource: logsFenceResource, Generation: d.gen + 1, Checksum: cand}
	if idemKey != "" {
		next.Idempotency = append(next.Idempotency, logsFenceIdemRecord{Key: idemKey, Actor: actorID, Fingerprint: fp, Op: "delete_logs", Generation: d.gen + 1, PreviousGeneration: d.gen, SnapshotID: cand})
	}
	if err = persistLogsFenceJournal(ctx, path, base, next); err != nil {
		return "", false, &LogsUnavailableError{Err: err}
	}
	journal := logsFenceJournalPath(path)
	err = d.writeLogsFile(ctx, path, content)
	if err != nil {
		var be *jsonio.BackupError
		if errors.As(err, &be) {
			degraded = true
		} else {
			re := d.restoreLogsLocked(path, prev, prevExists)
			removeLogsFenceJournal(journal)
			return "", false, fmt.Errorf("logs: write failed: %w (restore: %v)", err, re)
		}
	}
	readback, e := os.ReadFile(path)
	if e != nil {
		if !degraded {
			d.restoreLogsLocked(path, prev, prevExists)
		}
		d.unavailableErr = e
		return "", degraded, &LogsUnavailableError{Err: e}
	}
	if !bytes.Equal(readback, content) {
		if !degraded {
			d.restoreLogsLocked(path, prev, prevExists)
		}
		_ = removeLogsFenceJournal(journal)
		return "", degraded, errors.New("logs: read-back mismatch")
	}
	if e = persistLogsFenceMarker(ctx, path, next); e != nil {
		d.unavailableErr = e
		return "", degraded, &LogsUnavailableError{Err: e}
	}
	if e = removeLogsFenceJournal(journal); e != nil {
		d.unavailableErr = e
		return "", degraded, &LogsUnavailableError{Err: e}
	}
	d.fence = &next
	return cand, degraded, nil
}

// restoreLogsLocked 使用独立的有界 context 恢复写前快照；恢复失败会持久标记仓库
// unavailable，后续写全部 fail-closed。调用方必须已持有 d.mu。
func (d *LogsDomain) restoreLogsLocked(path string, prev []byte, prevExists bool) error {
	restoreCtx, cancel := context.WithTimeout(context.Background(), logsRestoreTimeout)
	defer cancel()
	err := d.restoreLogs(restoreCtx, path, prev, prevExists)
	if err != nil {
		d.unavailableErr = fmt.Errorf("logs snapshot restore failed: %w", err)
	}
	return err
}

// writeLogsFile 是 logs.jsonl 的低层原子写边界；writeFn 非 nil 时使用注入的写函数
// （测试故障注入），否则走 writeLogsAtomic（primary + `.bak`）。
func (d *LogsDomain) writeLogsFile(ctx context.Context, path string, content []byte) error {
	if d.writeFn != nil {
		return d.writeFn(ctx, path, content)
	}
	return writeLogsAtomic(ctx, path, content)
}

// writeLogsAtomic 以原子 primary + `.bak` 重写 logs.jsonl 的原始字节内容。
// 与 jsonio.WriteJSON 的语义对齐：primary 替换成功但 `.bak` 失败返回 *BackupError，
// 调用方据此报告 committed-degraded，而不是假装整体写失败。
func writeLogsAtomic(ctx context.Context, path string, content []byte) error {
	if err := jsonio.WriteFileAtomic(ctx, path, content, jsonio.WriteFileOptions{}); err != nil {
		return err
	}
	if err := jsonio.WriteFileAtomic(ctx, jsonio.BackupPath(path), content, jsonio.WriteFileOptions{}); err != nil {
		return &jsonio.BackupError{Path: path, Backup: jsonio.BackupPath(path), Err: err}
	}
	return nil
}

// restoreLogs 用写前快照回写 logs.jsonl 主文件；prevExists=false 表示写前文件与备份
// 均不存在，恢复为不存在（删除本次写产生的主文件与 .bak）。
func (d *LogsDomain) restoreLogs(ctx context.Context, path string, prev []byte, prevExists bool) error {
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
	return writeLogsAtomic(ctx, path, prev)
}

// checkIdemLocked 检查幂等键：命中同 actor 同 fingerprint 返回命中记录，否则返回
// IdempotencyConflictError；key 为空返回 nil。调用方必须已持有 d.mu。
func (d *LogsDomain) checkIdemLocked(key, actorID, fp string) (*logsIdemRecord, error) {
	if key == "" {
		return nil, nil
	}
	if rec, ok := d.idem[key]; ok {
		if rec.Actor == actorID && rec.Fingerprint == fp {
			copy := rec
			return &copy, nil
		}
		return nil, &LogsIdempotencyConflictError{Key: key}
	}
	return nil, nil
}

// storeIdemLocked 写入一条 idempotency 记录并按 FIFO 上界裁剪。调用方必须已持有 d.mu。
func (d *LogsDomain) storeIdemLocked(key string, rec logsIdemRecord) {
	if d.idem == nil {
		d.idem = map[string]logsIdemRecord{}
	}
	d.idem[key] = rec
	d.idemOrder = append(d.idemOrder, key)
	d.trimIdem()
}

func (d *LogsDomain) trimIdem() {
	if len(d.idem) <= logsIdemMaxRecords {
		return
	}
	for len(d.idem) > logsIdemMaxRecords && len(d.idemOrder) > 0 {
		oldest := d.idemOrder[0]
		d.idemOrder = d.idemOrder[1:]
		delete(d.idem, oldest)
	}
}

// replayIdemLocked 重建一次幂等重放的 public result，保留原 commit generation 与
// SnapshotID 并附加 current generation 与 idempotent 标记。replay 不产生审计事件。
// 调用方必须已持有 d.mu。
func (d *LogsDomain) replayIdemLocked(rec *logsIdemRecord) (DeleteResult, *AuditEvent, error) {
	if rec == nil {
		return DeleteResult{}, nil, errors.New("logs: nil idempotency record")
	}
	result := DeleteResult{
		Removed:            rec.Removed,
		Generation:         rec.Generation,
		PreviousGeneration: rec.PreviousGeneration,
		Idempotent:         true,
		Degraded:           rec.Degraded,
		SnapshotID:         rec.SnapshotID,
	}
	result.CurrentGeneration = d.gen
	return result, nil, nil
}

// readRawLogs 读取 logs.jsonl 的原始字节。present=false 表示主文件不存在（Python
// delete 对缺失文件返回 removed=0，不创建文件）；其它读错误原样返回由调用方
// fail-closed。空文件视为 present=true（content 为空，删除必然 no-op）。
func readRawLogs(path string) ([]byte, bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return raw, true, nil
}

// filterLogLines 按 id 过滤完整 JSONL 行。不匹配的行以原始字节保留（含行尾换行/
// 空行/坏行/尾部半行），只有 id 命中 target 的完整行被删除。
// present=false 时返回空内容与 removed=0。
func filterLogLines(raw []byte, present bool, targets map[string]struct{}) (kept []byte, removed int) {
	if !present || len(raw) == 0 {
		return nil, 0
	}
	var out bytes.Buffer
	out.Grow(len(raw))
	lineNo := 0
	for _, part := range bytes.SplitAfter(raw, []byte{'\n'}) {
		if len(part) == 0 {
			continue
		}
		lineNo++
		if id, ok := logLineID(part, lineNo); ok {
			if _, hit := targets[id]; hit {
				removed++
				continue
			}
		}
		out.Write(part)
	}
	return out.Bytes(), removed
}

// logLineID 解析单个 raw line（可能含行尾 '\n'/'\r'）为对象并返回其 id。坏行/
// 空白行返回 ok=false（保留 raw，不参与删除）。缺失/空白 id 使用与只读 reader
// 一致的 LegacyLogID（lineNo 从 1 开始）。
func logLineID(part []byte, lineNo int) (string, bool) {
	line := bytes.TrimSuffix(part, []byte{'\n'})
	line = bytes.TrimSuffix(line, []byte{'\r'})
	if len(bytes.TrimSpace(line)) == 0 {
		return "", false
	}
	var item map[string]any
	if err := jsonio.Unmarshal(line, &item); err != nil || item == nil {
		return "", false
	}
	if id, ok := item["id"].(string); ok && strings.TrimSpace(id) != "" {
		return strings.TrimSpace(id), true
	}
	return storage.LegacyLogID(lineNo, line), true
}

// normalizeLogIDs 清理并去重请求中的 id：trim、丢弃空串。返回的 map 同时作为
// 幂等 fingerprint 的规范化输入，保证同批不同顺序得到同一 fingerprint。
func normalizeLogIDs(ids []string) map[string]struct{} {
	out := make(map[string]struct{})
	for _, item := range ids {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		out[item] = struct{}{}
	}
	return out
}

func idsMapToList(targets map[string]struct{}) []string {
	out := make([]string, 0, len(targets))
	for id := range targets {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// logsFingerprint 计算 logs 域写 idempotency 的 canonical fingerprint。
func logsFingerprint(actor, op string, payload map[string]any) string {
	sum, err := jsonio.Checksum(map[string]any{"actor": actor, "op": op, "payload": payload})
	if err != nil {
		return fmt.Sprintf("%s:%s", actor, op)
	}
	return sum
}

var _ LogRepository = (*LogsDomain)(nil)
