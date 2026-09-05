package media

// 本文件实现 Phase C4 Gallery 的 owner-gated tags 写域（GalleryDomain）：
//   - 只接管 `image_tags.json` 的 admin metadata set/delete；`image_index.json` 是
//     只读授权依据，本切片绝不以「更新 metadata」为名重建、扫描或写入 index。
//   - 唯一 transaction mutex 串行全部 tags mutation；每个写操作先 reload 最新
//     catalog/tags primary/.bak，严格校验 []string 与安全 relative path，再做
//     catalog/local 授权，然后原子写 + read-back/checksum，成功后才推进 generation。
//   - 顶层写操作仅一次进入 control.Manager.WithWrite(control.DomainGallery, ...)
//     （单次 owner permit）。调用方（HTTP handler）不得再用 WithWrite 包裹本域
//     SetTags/DeleteTag，否则 WriterOwner 非可重入 mutex 会自死锁。
//   - 锁序固定为 owner.mu → GalleryDomain.mu。
//
// 安全约束：
//   - idempotency record 只保存 actor、canonical fingerprint、opaque rel/tag 与
//     scalar public result，不保存 raw 请求体、绝对路径或 credential。
//   - 真正 no-op（同 tags set、删除未出现的 tag）不写盘、不推进 generation、不占用
//     idempotency key。
//   - 主文件替换成功但 `.bak` 失败是 durable committed-degraded：以 primary
//     read-back 为准推进 generation 并标记 degraded，不得错误恢复旧快照覆盖已提交
//     primary。其它写/read-back/checksum 失败用写前快照恢复；恢复失败后本域
//     fail-closed，后续写全部拒绝。
//   - 本域不更新 index、不生成/删除 thumbnail、不写 blob、不调用 WebDAV/网络。

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jiujiu532/jovemage/internal/control"
	"github.com/jiujiu532/jovemage/internal/jsonio"
)

const (
	// galleryIdemMaxRecords 是 gallery 域 idempotency 记录的 FIFO 上界。
	galleryIdemMaxRecords = 256
	// galleryRestoreTimeout 保证请求取消后仍有一个有界窗口恢复已经被替换的主文件。
	galleryRestoreTimeout = 5 * time.Second
)

// GalleryWriteMeta 是 gallery 域写请求的控制元信息（不写入 image_tags.json）。
type GalleryWriteMeta struct {
	ExpectedGeneration *uint64
	IdempotencyKey     string
}

// GalleryActor 标识发起写操作的调用方。
type GalleryActor struct {
	ID        string
	RequestID string
	TraceID   string
}

// GalleryAuditEvent 是一次已提交 Gallery mutation 的脱敏审计投影。Fingerprint 与
// SnapshotID 均为 checksum，不含 raw rel/tag、绝对路径、请求体或 credential。
type GalleryAuditEvent struct {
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

type GalleryAuditFunc func(GalleryAuditEvent)

// GalleryTagResult 是一次 gallery tags 写的结果投影。Tags 只出现在 set 结果，
// RemovedFrom 只出现在 delete 结果；Generation 是本次/原提交的域 generation，
// CurrentGeneration 是响应时域的当前 generation（避免 replay 后把旧 generation
// 当作当前 fencing token）。
type GalleryTagResult struct {
	Tags               []string `json:"tags,omitempty"`
	RemovedFrom        int      `json:"removed_from,omitempty"`
	Generation         uint64   `json:"generation"`
	CurrentGeneration  uint64   `json:"current_generation"`
	PreviousGeneration uint64   `json:"previous_generation"`
	Idempotent         bool     `json:"idempotent"`
	Degraded           bool     `json:"degraded"`
	SnapshotID         string   `json:"snapshot_id,omitempty"`
}

// GalleryTagRepository 是 C4 组合根对 HTTP 暴露的 tags 写端口。SetTags/DeleteTag
// 已在内部应用 DomainGallery owner gate（单次 permit）；handler 不应再包裹
// control.Manager.WithWrite。
type GalleryTagRepository interface {
	Generation() uint64
	SetTags(context.Context, string, []string, GalleryWriteMeta, GalleryActor) (GalleryTagResult, error)
	DeleteTag(context.Context, string, GalleryWriteMeta, GalleryActor) (GalleryTagResult, error)
}

// GalleryGenerationConflictError 表示 expected_generation 与当前 generation 不匹配。
type GalleryGenerationConflictError struct {
	Domain   string
	Expected uint64
	Current  uint64
}

func (e *GalleryGenerationConflictError) Error() string {
	return fmt.Sprintf("gallery generation conflict: expected %d, current %d", e.Expected, e.Current)
}

// GalleryIdempotencyConflictError 表示同一 idempotency_key 已用于不同的请求。
type GalleryIdempotencyConflictError struct {
	Key string
}

func (e *GalleryIdempotencyConflictError) Error() string {
	return fmt.Sprintf("gallery idempotency conflict: key %q was already used with a different request", e.Key)
}

// GalleryNotFoundError 表示目标 catalog item 不存在或不可本地授权（对应 Python 404）。
type GalleryNotFoundError struct {
	Message string
}

func (e *GalleryNotFoundError) Error() string { return e.Message }

// GalleryValidationError 表示业务校验失败（对应 Python ValueError → 400）。
type GalleryValidationError struct {
	Message string
}

func (e *GalleryValidationError) Error() string { return e.Message }

// GalleryUnavailableError 表示 gallery 域仓库 fail-closed（恢复失败/数据损坏），
// 后续写全部拒绝，直到恢复。
type GalleryUnavailableError struct {
	Err error
}

func (e *GalleryUnavailableError) Error() string {
	return fmt.Sprintf("gallery unavailable: %v", e.Err)
}

func (e *GalleryUnavailableError) Unwrap() error { return e.Err }

// GalleryWriteNotEnabledError 表示 gallery 域未装配 owner gate（control 为 nil），
// 写入不启用。
type GalleryWriteNotEnabledError struct{}

func (e *GalleryWriteNotEnabledError) Error() string {
	return "gallery write not enabled: control plane not configured"
}

// galleryIdemRecord 记录 gallery 域 idempotency_key 的绑定信息。只保存脱敏/标量
// public result（removed_from、generation、degraded、SnapshotID），绝不保存 raw
// 请求体、rel、tag、绝对路径或 credential。set 重放的 tags 由本次请求的规范化
// tags 重建——fingerprint 命中即证明与原提交同一 rel/tags，因此无需持久化它们。
type galleryIdemRecord struct {
	Actor              string
	Fingerprint        string
	Op                 string // "set_tags" | "delete_tag"
	RemovedFrom        int
	Generation         uint64
	PreviousGeneration uint64
	Degraded           bool
	SnapshotID         string
}

// GalleryDomain 是 image_tags.json 域写的共享事务状态。组合根创建一个实例并注入
// 唯一 control.Manager（DomainGallery owner）；写先经本域 mutex 串行，成功后一次
// 推进共享 generation。
type GalleryDomain struct {
	control  *control.Manager
	tagsPath string
	catalog  Catalog
	// readTags 是 Gallery GET/list 使用的只读 cache。commit 成功后只替换其内存
	// snapshot，绝不通过它落盘，保证 GalleryDomain 仍是 image_tags.json 唯一 writer。
	readTags TagStore

	// writeFn 是 image_tags.json 的低层原子写边界；nil 时使用 jsonio.WriteJSON
	// （WithBackup + Python-compatible HTML literal encoding）。测试通过它注入写故障
	// （read-back / checksum 校验路径）。
	writeFn func(ctx context.Context, path string, value any) error

	mu             sync.Mutex
	gen            uint64
	fence          *galleryFenceMarker
	idem           map[string]galleryIdemRecord
	idemOrder      []string
	unavailableErr error
	// audit 是可选审计回调；nil 时不发事件。回调在锁外同步调用，必须快速返回，
	// 且不得再次调用本域任何方法（否则会自死锁或重入）。
	audit GalleryAuditFunc
}

// NewGalleryDomain 构造 gallery tags 事务域。tagsPath 是 image_tags.json 的实际
// 路径（与只读 reader 同源）；catalog 是只读授权依据（nil 时 SetTags 拒绝）。
// ctrl 为 nil 时所有写 fail-closed（不创建目录、不猜测路径）。
// 构造期只读地恢复 durable generation/idempotency：没有 sidecar/journal 时不写任何
// 文件；sidecar 或 journal 无法证明当前 data 时本域持久 fail-closed。
func NewGalleryDomain(ctrl *control.Manager, tagsPath string, catalog Catalog) *GalleryDomain {
	domain := &GalleryDomain{
		control:  ctrl,
		tagsPath: strings.TrimSpace(tagsPath),
		catalog:  catalog,
		idem:     map[string]galleryIdemRecord{},
	}
	domain.restoreFence()
	return domain
}

// restoreFence 在构造期恢复 durable fence。只有 marker checksum 与主文件当前内容
// 一致时才接受 generation/idempotency；否则本域 fail-closed，绝不静默重置。
func (d *GalleryDomain) restoreFence() {
	if d.tagsPath == "" {
		return
	}
	marker, err := loadGalleryFence(d.tagsPath)
	if err == nil {
		marker, err = recoverGalleryFence(d.tagsPath, marker)
	}
	if err != nil {
		d.unavailableErr = err
		return
	}
	if marker == nil {
		return
	}
	checksum, exists, err := galleryFenceChecksum(d.tagsPath)
	if err != nil || !exists || checksum != marker.Checksum {
		d.unavailableErr = errors.New("gallery: generation checksum mismatch")
		return
	}
	d.fence = marker
	d.gen = marker.Generation
	for _, rec := range marker.Idempotency {
		d.idem[rec.Key] = galleryIdemRecord{
			Actor:              rec.Actor,
			Fingerprint:        rec.Fingerprint,
			Op:                 rec.Op,
			RemovedFrom:        rec.RemovedFrom,
			Generation:         rec.Generation,
			PreviousGeneration: rec.PreviousGeneration,
			SnapshotID:         rec.SnapshotID,
		}
		d.idemOrder = append(d.idemOrder, rec.Key)
	}
}

// SetReadTagStore 绑定与 Gallery 读路径相同的 cache。它只更新内存快照；传入普通
// TagStore 也安全，但只有支持 ReplaceAll 的实现会在 commit 后更新。
func (d *GalleryDomain) SetReadTagStore(tags TagStore) {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.readTags = tags
	d.mu.Unlock()
}

// SetAuditFunc 绑定可选审计回调。每个已提交的 mutation（非 no-op、非 replay）恰好
// 触发一次回调，事件只含脱敏标量（actor/trace/request、opaque fingerprint、
// snapshot checksum、generation/count/degraded/result），不含 raw rel/tag/body/
// path/credential。回调在锁外同步调用，必须快速返回且不得再次调用本域任何方法，
// 否则会自死锁或产生重入。nil 可取消审计。
func (d *GalleryDomain) SetAuditFunc(fn GalleryAuditFunc) {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.audit = fn
	d.mu.Unlock()
}

// emitAudit 在锁外调用可选审计回调；ev 为 nil（no-op/replay/失败路径）时不发送。
func (d *GalleryDomain) emitAudit(ev *GalleryAuditEvent) {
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

// Generation 返回当前 gallery 域 generation（供错误响应与展示）。nil 返回 0。
func (d *GalleryDomain) Generation() uint64 {
	if d == nil {
		return 0
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.gen
}

// SetTags 是 POST /api/images/tags 的域入口：把 rel 的 tags 设为规范化的新值
// （set 语义，空结果删除 rel key）。内部应用 DomainGallery owner gate（单次 permit）。
func (d *GalleryDomain) SetTags(ctx context.Context, rel string, tags []string, meta GalleryWriteMeta, actor GalleryActor) (GalleryTagResult, error) {
	if d == nil || d.control == nil {
		return GalleryTagResult{}, &GalleryWriteNotEnabledError{}
	}
	if err := ctx.Err(); err != nil {
		return GalleryTagResult{}, err
	}
	var result GalleryTagResult
	var auditEv *GalleryAuditEvent
	gateErr := d.control.WithWrite(control.DomainGallery, ctx, func(ctx context.Context) error {
		var innerErr error
		result, auditEv, innerErr = d.setTagsLocked(ctx, rel, tags, meta, actor)
		return innerErr
	})
	if gateErr != nil {
		return GalleryTagResult{}, gateErr
	}
	d.emitAudit(auditEv)
	return result, nil
}

// DeleteTag 是 DELETE /api/images/tags/{tag} 的域入口：从全部合法现有记录移除
// 该 tag，返回受影响项目数。内部应用 DomainGallery owner gate（单次 permit）。
func (d *GalleryDomain) DeleteTag(ctx context.Context, tag string, meta GalleryWriteMeta, actor GalleryActor) (GalleryTagResult, error) {
	if d == nil || d.control == nil {
		return GalleryTagResult{}, &GalleryWriteNotEnabledError{}
	}
	if err := ctx.Err(); err != nil {
		return GalleryTagResult{}, err
	}
	var result GalleryTagResult
	var auditEv *GalleryAuditEvent
	gateErr := d.control.WithWrite(control.DomainGallery, ctx, func(ctx context.Context) error {
		var innerErr error
		result, auditEv, innerErr = d.deleteTagLocked(ctx, tag, meta, actor)
		return innerErr
	})
	if gateErr != nil {
		return GalleryTagResult{}, gateErr
	}
	d.emitAudit(auditEv)
	return result, nil
}

// setTagsLocked 执行 set 语义。调用方必须已持有 owner gate；本方法内取 d.mu。
// 返回的 auditEv 只在真实提交（非 no-op、非 replay）时非 nil，由外层在锁外发送。
func (d *GalleryDomain) setTagsLocked(ctx context.Context, rel string, tags []string, meta GalleryWriteMeta, actor GalleryActor) (GalleryTagResult, *GalleryAuditEvent, error) {
	if err := ctx.Err(); err != nil {
		return GalleryTagResult{}, nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return GalleryTagResult{}, nil, err
	}
	normRel, err := NormalizeRelativePath(rel)
	if err != nil {
		return GalleryTagResult{}, nil, &GalleryValidationError{Message: "invalid image path"}
	}
	current, prevExists, err := d.reloadTagsLocked()
	if err != nil {
		return GalleryTagResult{}, nil, err
	}
	prev := cloneTags(current)
	prevGen := d.gen
	normTags := NormalizeTags(tags)
	key := strings.TrimSpace(meta.IdempotencyKey)
	fp := galleryFingerprint(actor.ID, "set_tags", map[string]any{"rel": normRel, "tags": normTags})
	if rec, err := d.checkIdemLocked(key, actor.ID, fp); err != nil {
		return GalleryTagResult{}, nil, err
	} else if rec != nil {
		return d.replayIdemLocked(rec, normTags)
	}
	// 每次新 mutation 都先刷新 catalog；idempotent replay 则不依赖后来被删除或
	// 转为 WebDAV-only 的 item，保持原提交不重写、不泄露也不退化为 404。
	if err := d.reloadCatalogLocked(); err != nil {
		return GalleryTagResult{}, nil, err
	}
	if err := d.authorizeCatalogLocked(normRel); err != nil {
		return GalleryTagResult{}, nil, err
	}
	if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
		return GalleryTagResult{}, nil, &GalleryGenerationConflictError{Domain: "gallery", Expected: *meta.ExpectedGeneration, Current: prevGen}
	}
	// 仅当 key 已真实存在且非规范空条目时，空请求才是 no-op；legacy `rel: []`
	// 必须经过一次真实 mutation 删除 key，兑现“空结果移除 rel key”文件契约。
	_, relExists := current[normRel]
	if tagsEqual(current[normRel], normTags) && !(relExists && len(normTags) == 0) {
		// 真正 no-op 不写、不推进且不占 key，但仍发布刚从磁盘 reload 的 snapshot，
		// 避免迁移窗内 Python owner 的外部写使 Go 只读 cache 永久陈旧。
		d.publishTagsLocked(current)
		result := GalleryTagResult{Tags: append([]string{}, normTags...)}
		result.Generation = prevGen
		result.CurrentGeneration = prevGen
		result.PreviousGeneration = prevGen
		return result, nil, nil
	}
	next := cloneTags(current)
	if len(normTags) == 0 {
		delete(next, normRel)
	} else {
		next[normRel] = normTags
	}
	snapshotID, degraded, err := d.commitTagsLocked(ctx, next, prev, prevExists, key, actor.ID, fp, "set_tags", 0)
	if err != nil {
		return GalleryTagResult{}, nil, err
	}
	d.gen = prevGen + 1
	d.publishTagsLocked(next)
	result := GalleryTagResult{
		Tags:               append([]string{}, normTags...),
		Generation:         prevGen + 1,
		CurrentGeneration:  prevGen + 1,
		PreviousGeneration: prevGen,
		Degraded:           degraded,
		SnapshotID:         snapshotID,
	}
	auditEv := &GalleryAuditEvent{
		Domain:             "gallery",
		Action:             "set_tags",
		Actor:              actor.ID,
		Fingerprint:        fp,
		Count:              len(normTags),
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
		d.storeIdemLocked(key, galleryIdemRecord{
			Actor:              actor.ID,
			Fingerprint:        fp,
			Op:                 "set_tags",
			Generation:         prevGen + 1,
			PreviousGeneration: prevGen,
			Degraded:           degraded,
			SnapshotID:         snapshotID,
		})
	}
	return result, auditEv, nil
}

// deleteTagLocked 执行 delete 语义。调用方必须已持有 owner gate；本方法内取 d.mu。
// 返回的 auditEv 只在真实提交（非 no-op、非 replay）时非 nil，由外层在锁外发送。
func (d *GalleryDomain) deleteTagLocked(ctx context.Context, tag string, meta GalleryWriteMeta, actor GalleryActor) (GalleryTagResult, *GalleryAuditEvent, error) {
	if err := ctx.Err(); err != nil {
		return GalleryTagResult{}, nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return GalleryTagResult{}, nil, err
	}
	wanted := strings.TrimSpace(tag)
	if wanted == "" {
		return GalleryTagResult{}, nil, &GalleryValidationError{Message: "tag is required"}
	}
	current, prevExists, err := d.reloadTagsLocked()
	if err != nil {
		return GalleryTagResult{}, nil, err
	}
	prev := cloneTags(current)
	prevGen := d.gen
	key := strings.TrimSpace(meta.IdempotencyKey)
	fp := galleryFingerprint(actor.ID, "delete_tag", map[string]any{"tag": wanted})
	if rec, err := d.checkIdemLocked(key, actor.ID, fp); err != nil {
		return GalleryTagResult{}, nil, err
	} else if rec != nil {
		return d.replayIdemLocked(rec, nil)
	}
	// 每次新的 tags mutation 都先刷新 catalog（PRD：tags 事务每次 reload 最新
	// tags/catalog）。delete 不针对单一 rel 授权，但同样以严格 reload 作为健康 gate：
	// catalog 损坏/不可读时 fail-closed，不能沿用启动时过期 cache。
	if err := d.reloadCatalogLocked(); err != nil {
		return GalleryTagResult{}, nil, err
	}
	if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
		return GalleryTagResult{}, nil, &GalleryGenerationConflictError{Domain: "gallery", Expected: *meta.ExpectedGeneration, Current: prevGen}
	}
	next := cloneTags(current)
	removedFrom := 0
	for rel, tagList := range current {
		kept := make([]string, 0, len(tagList))
		hit := false
		for _, item := range tagList {
			if item == wanted {
				hit = true
				continue
			}
			kept = append(kept, item)
		}
		if !hit {
			continue
		}
		removedFrom++
		if len(kept) == 0 {
			delete(next, rel)
		} else {
			next[rel] = kept
		}
	}
	// 真正 no-op：tag 未出现在任何记录，不写盘、不推进 generation、不占用 key。
	if removedFrom == 0 {
		// 与 set no-op 相同：只同步刚 reload 的读 cache，不落盘、不推进、不占 key。
		d.publishTagsLocked(current)
		result := GalleryTagResult{RemovedFrom: 0}
		result.Generation = prevGen
		result.CurrentGeneration = prevGen
		result.PreviousGeneration = prevGen
		return result, nil, nil
	}
	snapshotID, degraded, err := d.commitTagsLocked(ctx, next, prev, prevExists, key, actor.ID, fp, "delete_tag", removedFrom)
	if err != nil {
		return GalleryTagResult{}, nil, err
	}
	d.gen = prevGen + 1
	d.publishTagsLocked(next)
	result := GalleryTagResult{
		RemovedFrom:        removedFrom,
		Generation:         prevGen + 1,
		CurrentGeneration:  prevGen + 1,
		PreviousGeneration: prevGen,
		Degraded:           degraded,
		SnapshotID:         snapshotID,
	}
	auditEv := &GalleryAuditEvent{
		Domain:             "gallery",
		Action:             "delete_tag",
		Actor:              actor.ID,
		Fingerprint:        fp,
		Count:              removedFrom,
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
		d.storeIdemLocked(key, galleryIdemRecord{
			Actor:              actor.ID,
			Fingerprint:        fp,
			Op:                 "delete_tag",
			RemovedFrom:        removedFrom,
			Generation:         prevGen + 1,
			PreviousGeneration: prevGen,
			Degraded:           degraded,
			SnapshotID:         snapshotID,
		})
	}
	return result, auditEv, nil
}

// authorizeCatalogLocked 是严格本地 catalog 授权：目标 rel 必须通过 shared safe
// path（调用方已 Normalize）并存在于 catalog 的 local 项目。webdav-only 或缺失
// 项目按 404 处理（C4 只管理本地 items）。调用方必须已持有 d.mu。
func (d *GalleryDomain) authorizeCatalogLocked(rel string) error {
	if d.catalog == nil {
		return &GalleryUnavailableError{Err: errors.New("gallery catalog not configured")}
	}
	item, ok := d.catalog.Get(rel)
	if !ok {
		return &GalleryNotFoundError{Message: "image not found"}
	}
	if !item.Local {
		return &GalleryNotFoundError{Message: "image not found"}
	}
	return nil
}

// reloadCatalogLocked 在每次新的 SetTags mutation 前刷新 JSON catalog。只有可证明
// 是本地 catalog 的项目能写 tags；刷新失败必须 fail-closed，不能沿用启动时过期 cache。
// JSONCatalog.Reload 在同一次文件读取上同时校验根形状与每个 item，避免两次读取间的
// TOCTOU；非 JSON catalog 没有 Reload 时使用调用方提供的内存 snapshot。
func (d *GalleryDomain) reloadCatalogLocked() error {
	if d.catalog == nil {
		return &GalleryUnavailableError{Err: errors.New("gallery catalog not configured")}
	}
	if strictReloader, ok := d.catalog.(interface{ ReloadStrict() error }); ok {
		if err := strictReloader.ReloadStrict(); err != nil {
			return &GalleryUnavailableError{Err: fmt.Errorf("gallery catalog reload failed: %w", err)}
		}
		return nil
	}
	if reloader, ok := d.catalog.(interface{ Reload() error }); ok {
		if err := reloader.Reload(); err != nil {
			return &GalleryUnavailableError{Err: fmt.Errorf("gallery catalog reload failed: %w", err)}
		}
	}
	return nil
}

// publishTagsLocked 同步 Gallery GET/list 所见的内存 tags snapshot。该窄接口禁止调用
// JSONTagStore.Set/DeleteTag，确保落盘仍完全由本域的原子事务拥有。
func (d *GalleryDomain) publishTagsLocked(tags map[string][]string) {
	if cache, ok := d.readTags.(interface{ ReplaceAll(map[string][]string) }); ok {
		cache.ReplaceAll(cloneTags(tags))
	}
}

// checkIdemLocked 检查幂等键：命中同 actor 同 fingerprint 返回命中记录，否则返回
// IdempotencyConflictError；key 为空返回 nil。调用方必须已持有 d.mu。
func (d *GalleryDomain) checkIdemLocked(key, actorID, fp string) (*galleryIdemRecord, error) {
	if key == "" {
		return nil, nil
	}
	if rec, ok := d.idem[key]; ok {
		if rec.Actor == actorID && rec.Fingerprint == fp {
			copy := rec
			return &copy, nil
		}
		return nil, &GalleryIdempotencyConflictError{Key: key}
	}
	return nil, nil
}

// storeIdemLocked 写入一条 idempotency 记录并按 FIFO 上界裁剪。调用方必须已持有 d.mu。
func (d *GalleryDomain) storeIdemLocked(key string, rec galleryIdemRecord) {
	if d.idem == nil {
		d.idem = map[string]galleryIdemRecord{}
	}
	d.idem[key] = rec
	d.idemOrder = append(d.idemOrder, key)
	d.trimIdem()
}

func (d *GalleryDomain) trimIdem() {
	if len(d.idem) <= galleryIdemMaxRecords {
		return
	}
	for len(d.idem) > galleryIdemMaxRecords && len(d.idemOrder) > 0 {
		oldest := d.idemOrder[0]
		d.idemOrder = d.idemOrder[1:]
		delete(d.idem, oldest)
	}
}

// replayIdemLocked 重建一次幂等重放的 public result，保留原 commit generation 与
// SnapshotID 并附加 current generation 与 idempotent 标记。replayTags 是本次请求
// 规范化后的 tags：fingerprint 命中已证明它与原提交同一 rel/tags，因此可安全用于
// set 结果投影，而无需把 tags 持久化进 sidecar。delete 重放传 nil。
// replay 不产生审计事件，因此 auditEv 恒为 nil。调用方必须已持有 d.mu。
func (d *GalleryDomain) replayIdemLocked(rec *galleryIdemRecord, replayTags []string) (GalleryTagResult, *GalleryAuditEvent, error) {
	if rec == nil {
		return GalleryTagResult{}, nil, errors.New("gallery: nil idempotency record")
	}
	result := GalleryTagResult{
		RemovedFrom:        rec.RemovedFrom,
		Generation:         rec.Generation,
		PreviousGeneration: rec.PreviousGeneration,
		Idempotent:         true,
		Degraded:           rec.Degraded,
		SnapshotID:         rec.SnapshotID,
	}
	if rec.Op == "set_tags" {
		result.Tags = append([]string{}, replayTags...)
	}
	result.CurrentGeneration = d.gen
	return result, nil, nil
}

// nextFenceLocked 构建本次即将提交的 marker：复制现存 FIFO idempotency 记录并追加
// 本次记录，裁剪到上界。marker 只含 opaque key/actor/fingerprint 与标量结果，
// 不含 rel、tag、请求体或任何路径。调用方必须已持有 d.mu。
func (d *GalleryDomain) nextFenceLocked(checksum, idemKey, actorID, fp, op string, removedFrom int) galleryFenceMarker {
	records := make([]galleryFenceIdemRecord, 0, len(d.idemOrder)+1)
	for _, key := range d.idemOrder {
		rec, ok := d.idem[key]
		if !ok {
			continue
		}
		records = append(records, galleryFenceIdemRecord{
			Key:                key,
			Actor:              rec.Actor,
			Fingerprint:        rec.Fingerprint,
			Op:                 rec.Op,
			RemovedFrom:        rec.RemovedFrom,
			Generation:         rec.Generation,
			PreviousGeneration: rec.PreviousGeneration,
			SnapshotID:         rec.SnapshotID,
		})
	}
	if idemKey != "" {
		records = append(records, galleryFenceIdemRecord{
			Key:                idemKey,
			Actor:              actorID,
			Fingerprint:        fp,
			Op:                 op,
			RemovedFrom:        removedFrom,
			Generation:         d.gen + 1,
			PreviousGeneration: d.gen,
			SnapshotID:         checksum,
		})
	}
	if len(records) > galleryIdemMaxRecords {
		records = records[len(records)-galleryIdemMaxRecords:]
	}
	return galleryFenceMarker{
		SchemaVersion: galleryFenceSchema,
		Resource:      galleryFenceResource,
		Generation:    d.gen + 1,
		Checksum:      checksum,
		Idempotency:   records,
	}
}

// commitTagsLocked 执行 image_tags.json 的 durable fence 提交：写前 checksum fencing →
// prepared journal → 原子写（含 `.bak`）+ read-back/checksum → generation sidecar →
// journal cleanup。成功后返回 (snapshotID, degraded)。snapshotID 是提交后 tags 状态的
// canonical checksum（即 read-back 对照的 candChecksum），用作结果、审计与 marker 的稳定
// 快照标识。degraded 表示 BackupError 语义（主文件替换成功但 `.bak` 失败）。其它写/
// read-back/checksum 失败用写前快照恢复并清理 journal；恢复失败或 sidecar 无法证明时
// 本域 fail-closed。调用方必须已持有 d.mu。
func (d *GalleryDomain) commitTagsLocked(ctx context.Context, next, prev map[string][]string, prevExists bool, idemKey, actorID, fp, op string, removedFrom int) (snapshotID string, degraded bool, err error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	if strings.TrimSpace(d.tagsPath) == "" {
		return "", false, &GalleryUnavailableError{Err: errors.New("gallery tags path is empty")}
	}
	if next == nil {
		next = map[string][]string{}
	}
	// 写前 fencing：主文件当前内容必须仍等于上次 Go 提交的 checksum，否则说明有
	// 外部 writer 改写过 image_tags.json，本次写必须拒绝而不是覆盖。
	prevChecksum, prevPrimaryExists, checksumErr := galleryFenceChecksum(d.tagsPath)
	if d.fence != nil && (checksumErr != nil || !prevPrimaryExists || prevChecksum != d.fence.Checksum) {
		return "", false, &StaleGalleryTagsError{}
	}
	if d.fence == nil && checksumErr != nil {
		// 尚无 durable marker 时允许主文件损坏后由 `.bak` 快照继续（既有恢复语义），
		// 但 baseline 不可证明，只能以空 baseline 起步。
		prevChecksum = ""
	}
	candChecksum, err := jsonio.Checksum(next)
	if err != nil {
		return "", false, fmt.Errorf("gallery: checksum encode: %w", err)
	}
	marker := d.nextFenceLocked(candChecksum, idemKey, actorID, fp, op, removedFrom)
	journalPath := galleryFenceJournalPath(d.tagsPath)
	if err := persistGalleryFenceJournal(ctx, d.tagsPath, prevChecksum, marker); err != nil {
		return "", false, &GalleryUnavailableError{Err: err}
	}
	// cleanupJournal 在任何未提交结局上移除 prepared journal；清理失败本身不可证明，
	// 必须持久 fail-closed。
	cleanupJournal := func() {
		if err := removeGalleryFenceJournal(journalPath); err != nil {
			d.unavailableErr = errors.New("gallery: generation journal cleanup failed")
		}
	}
	degraded = false
	err = d.writeTagsFile(ctx, d.tagsPath, next)
	if err != nil {
		var backupErr *jsonio.BackupError
		if errors.As(err, &backupErr) {
			degraded = true
		} else {
			restoreErr := d.restoreTagsLocked(d.tagsPath, prev, prevExists)
			cleanupJournal()
			return "", false, fmt.Errorf("gallery: write failed: %w (restore: %v)", err, restoreErr)
		}
	}
	failAfterCommit := func(message string, cause error) (string, bool, error) {
		if degraded {
			// BackupError 表示 primary 已经替换；此时不能再用旧 snapshot 覆盖
			// primary。无法 read-back/checksum 证明提交内容时保留现状并持久
			// fail-closed，等待人工/运维恢复，而不是伪造一次回滚成功。
			cleanupJournal()
			d.unavailableErr = fmt.Errorf("%s: %w", message, cause)
			return "", true, &GalleryUnavailableError{Err: d.unavailableErr}
		}
		restoreErr := d.restoreTagsLocked(d.tagsPath, prev, prevExists)
		cleanupJournal()
		return "", false, fmt.Errorf("%s: %w (restore: %v)", message, cause, restoreErr)
	}
	readback, readErr := readTagsPrimary(d.tagsPath)
	if readErr != nil {
		return failAfterCommit("gallery: read-back failed after write", readErr)
	}
	readChecksum, err := jsonio.Checksum(readback)
	if err != nil {
		return failAfterCommit("gallery: read-back checksum encode", err)
	}
	if candChecksum != readChecksum {
		return failAfterCommit("gallery: read-back checksum mismatch: primary changed unexpectedly", errors.New("checksum mismatch"))
	}
	// 数据已可证明提交，接下来只能向前收敛：sidecar 或 journal 清理失败都不能回滚
	// primary，只能持久 fail-closed。
	if err := persistGalleryFenceMarker(ctx, d.tagsPath, marker); err != nil {
		d.unavailableErr = errors.New("gallery: generation marker persist failed")
		return "", degraded, &GalleryUnavailableError{Err: d.unavailableErr}
	}
	if err := removeGalleryFenceJournal(journalPath); err != nil {
		d.unavailableErr = errors.New("gallery: generation journal cleanup failed")
		return "", degraded, &GalleryUnavailableError{Err: d.unavailableErr}
	}
	d.fence = &marker
	return candChecksum, degraded, nil
}

// restoreTagsLocked 使用独立的有界 context 恢复写前快照；恢复失败会持久标记仓库
// unavailable，后续写全部 fail-closed。调用方必须已持有 d.mu。
func (d *GalleryDomain) restoreTagsLocked(path string, prev map[string][]string, prevExists bool) error {
	restoreCtx, cancel := context.WithTimeout(context.Background(), galleryRestoreTimeout)
	defer cancel()
	err := d.restoreTags(restoreCtx, path, prev, prevExists)
	if err != nil {
		d.unavailableErr = fmt.Errorf("gallery snapshot restore failed: %w", err)
	}
	return err
}

// reloadTagsLocked 每次写前严格读取最新 image_tags.json（保留 unknown 字段）。
// 主文件损坏时从 `.bak` 恢复读取；两者都不存在表示首次初始化，返回空 map；
// 任一文件存在但两者均不可解码时返回 UnavailableError 并 fail-closed。调用方必须
// 已持有 d.mu。
func (d *GalleryDomain) reloadTagsLocked() (map[string][]string, bool, error) {
	if d.unavailableErr != nil {
		return nil, false, &GalleryUnavailableError{Err: fmt.Errorf("repository unavailable: %w", d.unavailableErr)}
	}
	if strings.TrimSpace(d.tagsPath) == "" {
		return nil, false, &GalleryUnavailableError{Err: errors.New("gallery tags path is empty")}
	}
	items, exists, err := readTagsSnapshot(d.tagsPath)
	if err != nil {
		return nil, false, &GalleryUnavailableError{Err: fmt.Errorf("gallery tags snapshot reload failed: %w", err)}
	}
	return items, exists, nil
}

// readTagsPrimary 只读 image_tags.json 主文件（不做 `.bak` 兜底），用于 read-back/
// checksum 校验。
func readTagsPrimary(path string) (map[string][]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var payload any
	if err := jsonio.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	return decodeTagsItems(payload)
}

// readTagsSnapshot 严格读取 image_tags.json。主文件有效时使用主文件；主文件损坏或
// JSON 可解码但域形状非法、且 `.bak` 有效时使用备份；两者都不存在表示首次初始化
// （exists=false）。任何其它错误或「两者均坏」都必须 fail-closed。
func readTagsSnapshot(path string) (map[string][]string, bool, error) {
	var payload any
	status, readErr := jsonio.ReadJSON(path, &payload)
	if readErr == nil {
		items, decodeErr := decodeTagsItems(payload)
		if decodeErr != nil {
			if status.Recovered {
				return nil, false, decodeErr
			}
			bak, bakOK, bakErr := readBackupTags(path)
			if bakErr != nil {
				return nil, false, bakErr
			}
			if bakOK {
				return bak, true, nil
			}
			return nil, false, decodeErr
		}
		return items, true, nil
	}
	if jsonio.IsReadNotExist(readErr) {
		return nil, false, nil
	}
	return nil, false, fmt.Errorf("gallery: tags snapshot failed: %w", readErr)
}

// readBackupTags 只读取 `.bak` 文件并做域形状校验；返回 ok=false 表示备份缺失/
// 不可解码/形状非法（调用方保留主文件形状错误并 fail-closed）。
func readBackupTags(path string) (map[string][]string, bool, error) {
	bakPath := jsonio.BackupPath(path)
	raw, readErr := os.ReadFile(bakPath)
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
	items, decodeErr := decodeTagsItems(payload)
	if decodeErr != nil {
		return nil, false, nil
	}
	return items, true, nil
}

// decodeTagsItems 校验并解码 image_tags.json 根为 object（rel → []tag）。
// 每个 rel 必须通过 shared safe path，每个值必须是字符串数组；任一条目损坏都
// fail-closed，禁止把损坏数据静默丢弃后覆盖。空值/null 视为空列表。
func decodeTagsItems(payload any) (map[string][]string, error) {
	raw, ok := payload.(map[string]any)
	if !ok {
		return nil, errors.New("gallery: image_tags root must be an object")
	}
	out := make(map[string][]string, len(raw))
	for rel, value := range raw {
		normalized, err := NormalizeRelativePath(rel)
		if err != nil {
			return nil, fmt.Errorf("gallery: invalid tag rel %q: %w", rel, err)
		}
		tags, err := decodeTagList(value)
		if err != nil {
			return nil, fmt.Errorf("gallery: invalid tags for %q: %w", rel, err)
		}
		out[normalized] = tags
	}
	return out, nil
}

// decodeTagList 严格解码单个 rel 的 tags 值：必须是字符串数组（null 视为空），
// 并对每条执行 trim/去空/首次出现去重（legacy stable tag normalization）。
func decodeTagList(value any) ([]string, error) {
	if value == nil {
		return []string{}, nil
	}
	raw, ok := value.([]any)
	if !ok {
		return nil, errors.New("tags value must be an array of strings")
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		text, ok := item.(string)
		if !ok {
			return nil, errors.New("tag item must be a string")
		}
		out = append(out, text)
	}
	return NormalizeTags(out), nil
}

// writeTagsFile 是 image_tags.json 的低层原子写边界；writeFn 非 nil 时使用注入的
// 写函数（测试故障注入），否则走 jsonio.WriteJSON（WithBackup，HTML 不转义）。
func (d *GalleryDomain) writeTagsFile(ctx context.Context, path string, value any) error {
	if d.writeFn != nil {
		return d.writeFn(ctx, path, value)
	}
	return jsonio.WriteJSON(ctx, path, value, jsonio.WithBackup())
}

// restoreTags 用写前快照回写 image_tags.json 主文件；prevExists=false 表示写前文件
// 与备份均不存在，恢复为不存在（删除本次写产生的主文件与 .bak）。
func (d *GalleryDomain) restoreTags(ctx context.Context, path string, prev map[string][]string, prevExists bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !prevExists {
		primaryErr := os.Remove(path)
		if primaryErr != nil && !errors.Is(primaryErr, os.ErrNotExist) {
			return fmt.Errorf("remove primary: %w", primaryErr)
		}
		backupErr := os.Remove(path + ".bak")
		if backupErr != nil && !errors.Is(backupErr, os.ErrNotExist) {
			return fmt.Errorf("remove backup: %w", backupErr)
		}
		return nil
	}
	if prev == nil {
		prev = map[string][]string{}
	}
	return d.writeTagsFile(ctx, path, prev)
}

// cloneTags 深拷贝 tags map（值为字符串切片，浅拷贝每行的底层数组）。
func cloneTags(tags map[string][]string) map[string][]string {
	out := make(map[string][]string, len(tags))
	for rel, list := range tags {
		out[rel] = append([]string{}, list...)
	}
	return out
}

// tagsEqual 比较两组已规范化 tags 是否完全一致（顺序敏感；调用方负责先 Normalize）。
func tagsEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// galleryFingerprint 计算 gallery 域写 idempotency 的 canonical fingerprint。
func galleryFingerprint(actor, op string, payload map[string]any) string {
	sum, err := jsonio.Checksum(map[string]any{"actor": actor, "op": op, "payload": payload})
	if err != nil {
		return fmt.Sprintf("%s:%s", actor, op)
	}
	return sum
}

var _ GalleryTagRepository = (*GalleryDomain)(nil)
