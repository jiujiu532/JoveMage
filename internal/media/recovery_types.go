package media

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// RecoverySchemaVersion 标识 jm_image_tasks.recovery_json 当前受支持的版本结构。
	RecoverySchemaVersion = 1
	// MaxRecoveryJSONBytes 严格限制单条任务 recovery_json 长度，防止大对象写入。
	MaxRecoveryJSONBytes = 4096

	// RecoveryMode* 与 internal/channels.RecoveryMode 保持值一致，避免 internal/media 反向依赖具体渠道。
	RecoveryModeNone       = "none"
	RecoveryModeLocalOnly  = "local_only"
	RecoveryModeVivifyTask = "vivify_task"
	RecoveryModeIglyQueued = "igly_queued"

	RecoveryCapabilityNone     = "none"
	RecoveryCapabilityPollTask = "poll_task"

	// 恢复展示与内部固定原因码（禁止放入原始上游响应、URL、代理地址或凭据）。
	RecoveryStateNone              = "none"
	RecoveryStateLocalRepair       = "local_repair"
	RecoveryStatePolling           = "polling"
	RecoveryStateExhaustedManual   = "exhausted_manual"
	RecoveryStateManualRequired    = "manual_required"
	RecoveryStateRecoveredLocal    = "recovered_local"
	RecoveryStateRecoveredUpstream = "recovered_upstream"
	RecoveryStateImportedDisabled  = "imported_disabled"

	RecoverySourceCheckpoint       = "checkpoint"
	RecoverySourceStartup          = "startup"
	RecoverySourceImportedBackup   = "imported_backup"
	RecoverySourceLocalRepair      = "local_repair"
	RecoverySourceUpstreamPoll     = "upstream_poll"
	RecoverySourceStartupGallery   = "startup_gallery"
	RecoverySourceGalleryLocal     = "gallery_local"

	PendingSourceImageTask = "image_task"
	PendingSourceDedupFact = "dedup_fact"

	// 裁决与状态冲突标准领域错误码。
	ErrCodeStaleResolutionToken = "stale_resolution_token"
	ErrCodeTaskStateConflict    = "task_state_conflict"
)

// RecoveryMetadata 持久化于 jm_image_tasks.recovery_json（v4），
// 仅记录原任务受理凭据摘要、校验锚点及有界恢复预算，严禁保存凭据、提示词或签名下载链接。
type RecoveryMetadata struct {
	Version             int      `json:"v"`
	Mode                string   `json:"mode"`
	Capability          string   `json:"capability,omitempty"`
	Source              string   `json:"source,omitempty"`
	ProviderBaseURLHash string   `json:"provider_base_url_hash,omitempty"`
	AccountSubjectHash  string   `json:"account_subject_hash,omitempty"`
	RequireProxy        bool     `json:"require_proxy,omitempty"`
	ExpectedCount       int      `json:"expected_count,omitempty"`
	TaskIDs             []string `json:"task_ids,omitempty"`
	Complete            bool     `json:"complete,omitempty"`
	ExternalDisabled    bool     `json:"external_disabled,omitempty"`
	ExternalAttempts    int      `json:"external_attempts,omitempty"`
	MaxExternalAttempts int      `json:"max_external_attempts,omitempty"`
	DeadlineAtS         int64    `json:"deadline_at_s,omitempty"`
	LocalRepairNeeded   bool     `json:"local_repair_needed,omitempty"`
	LocalAttempts       int      `json:"local_attempts,omitempty"`
	MaxLocalAttempts    int      `json:"max_local_attempts,omitempty"`
	ReasonCode          string   `json:"reason_code,omitempty"`
	RecoveredVia        string   `json:"recovered_via,omitempty"`
}

func (m *RecoveryMetadata) Clone() *RecoveryMetadata {
	if m == nil {
		return nil
	}
	cp := *m
	if len(m.TaskIDs) > 0 {
		cp.TaskIDs = append([]string(nil), m.TaskIDs...)
	}
	return &cp
}

// CanAutoPollUpstream 报告当前元数据是否满足自动上游原任务查询的静态前置条件。
func (m *RecoveryMetadata) CanAutoPollUpstream() bool {
	if m == nil || m.Version != RecoverySchemaVersion {
		return false
	}
	if m.ExternalDisabled || !m.Complete {
		return false
	}
	switch m.Mode {
	case RecoveryModeVivifyTask:
		return len(m.TaskIDs) == 1 && strings.TrimSpace(m.TaskIDs[0]) != "" && m.ExpectedCount > 0
	case RecoveryModeIglyQueued:
		if m.ExpectedCount <= 0 || len(m.TaskIDs) != m.ExpectedCount {
			return false
		}
		seen := make(map[string]struct{}, len(m.TaskIDs))
		for _, id := range m.TaskIDs {
			trimmed := strings.TrimSpace(id)
			if trimmed == "" {
				return false
			}
			if _, dup := seen[trimmed]; dup {
				return false
			}
			seen[trimmed] = struct{}{}
		}
		return true
	default:
		return false
	}
}

// EncodeRecoveryMetadata 编码并校验 RecoveryMetadata 大小与版本号上限。
func EncodeRecoveryMetadata(m *RecoveryMetadata) (string, error) {
	if m == nil {
		return "", nil
	}
	cp := m.Clone()
	if cp.Version == 0 {
		cp.Version = RecoverySchemaVersion
	}
	if cp.Mode == "" {
		cp.Mode = RecoveryModeNone
	}
	raw, err := json.Marshal(cp)
	if err != nil {
		return "", fmt.Errorf("media: encode recovery metadata: %w", err)
	}
	if len(raw) > MaxRecoveryJSONBytes {
		return "", fmt.Errorf("media: recovery metadata exceeds %d bytes", MaxRecoveryJSONBytes)
	}
	return string(raw), nil
}

// DecodeRecoveryMetadata 安全解码 jm_image_tasks.recovery_json；
// 空串返回 (nil, false, nil)；损坏或未识别版本返回降级禁外查视图，绝不触发外查。
func DecodeRecoveryMetadata(raw string) (*RecoveryMetadata, bool, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, false, nil
	}
	if len(trimmed) > MaxRecoveryJSONBytes {
		return &RecoveryMetadata{
			Version:          0,
			Mode:             RecoveryModeLocalOnly,
			Capability:       RecoveryCapabilityNone,
			ExternalDisabled: true,
			ReasonCode:       "recovery_metadata_oversized",
		}, true, errors.New("media: recovery metadata exceeds max bytes")
	}
	var m RecoveryMetadata
	if err := json.Unmarshal([]byte(trimmed), &m); err != nil {
		return &RecoveryMetadata{
			Version:          0,
			Mode:             RecoveryModeLocalOnly,
			Capability:       RecoveryCapabilityNone,
			ExternalDisabled: true,
			ReasonCode:       "recovery_metadata_corrupt",
		}, true, fmt.Errorf("media: decode recovery metadata: %w", err)
	}
	if m.Version != RecoverySchemaVersion {
		m.ExternalDisabled = true
		m.Capability = RecoveryCapabilityNone
		if m.ReasonCode == "" {
			m.ReasonCode = "recovery_version_unsupported"
		}
	}
	return &m, true, nil
}

// ComputeProviderBaseURLHash 计算规范化渠道 base_url 的 SHA-256 摘要，用于检测配置改址。
func ComputeProviderBaseURLHash(baseURL string) string {
	norm := strings.TrimRight(strings.ToLower(strings.TrimSpace(baseURL)), "/")
	if norm == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("base:" + norm))
	return hex.EncodeToString(sum[:])
}

// ComputeAccountSubjectHash 基于稳定账号标识、渠道与主体指纹生成不可逆哈希，用于检测账号替换/重绑：
//   - 先收集非空稳定主体字段（user_id / account_id / email），避免短期凭据刷新或会话轮换被误判为换号；
//   - 仅当稳定主体字段全空时，才回退收集凭据指纹（chatgpt 仅 refresh_token，vivify/igly 仅 session_token/cookie）；
//   - 若稳定主体与回退凭据均为空（无法证明账号主体身份），fail-closed 直接返回 ""。
func ComputeAccountSubjectHash(channelID, accountID string, providerView map[string]any) string {
	ch := strings.ToLower(strings.TrimSpace(channelID))
	id := strings.TrimSpace(accountID)
	if id == "" || len(providerView) == 0 {
		return ""
	}

	var anchors []string
	for _, key := range []string{"user_id", "account_id", "email"} {
		if raw, ok := providerView[key].(string); ok {
			if trimmed := strings.TrimSpace(raw); trimmed != "" {
				fieldSum := sha256.Sum256([]byte(key + ":" + trimmed))
				anchors = append(anchors, key+"="+hex.EncodeToString(fieldSum[:8]))
			}
		}
	}

	if len(anchors) == 0 {
		var fallbackKeys []string
		switch ch {
		case "chatgpt":
			fallbackKeys = []string{"refresh_token"}
		case "vivify", "igly":
			fallbackKeys = []string{"session_token", "cookie"}
		default:
			fallbackKeys = []string{"session_token", "cookie", "refresh_token"}
		}
		for _, key := range fallbackKeys {
			var trimmed string
			if key == "cookie" {
				trimmed = canonicalCookieForSubjectHash(providerView["cookie"])
				if trimmed == "" {
					trimmed = canonicalCookieForSubjectHash(providerView["cookies"])
				}
			} else if raw, ok := providerView[key].(string); ok {
				trimmed = strings.TrimSpace(raw)
			}
			if trimmed != "" {
				fieldSum := sha256.Sum256([]byte(key + ":" + trimmed))
				anchors = append(anchors, key+"="+hex.EncodeToString(fieldSum[:8]))
			}
		}
	}

	if len(anchors) == 0 {
		return ""
	}

	parts := make([]string, 0, 2+len(anchors))
	parts = append(parts, "ch="+ch, "id="+id)
	parts = append(parts, anchors...)
	sum := sha256.Sum256([]byte(strings.Join(parts, "|")))
	return hex.EncodeToString(sum[:])
}

// canonicalCookieForSubjectHash 与 internal/accounts.canonicalCookie 同口径，
// 将 string / []any / map[string]any 等形态的 cookie 确定性排序序列化并忽略空项，
// 保证仅配置结构化 Cookie 的 Vivify / igly 账号也能稳定生成非空主体哈希且空容器严格 fail-closed。
func canonicalCookieForSubjectHash(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(typed)
	case []string:
		parts := make([]string, 0, len(typed))
		for _, item := range typed {
			if text := strings.TrimSpace(item); text != "" {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, "; ")
	case []any:
		parts := make([]string, 0, len(typed))
		for _, item := range typed {
			if text := canonicalCookieForSubjectHash(item); text != "" {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, "; ")
	case map[string]string:
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, key := range keys {
			if text := strings.TrimSpace(typed[key]); text != "" {
				parts = append(parts, key+"="+text)
			}
		}
		return strings.Join(parts, "; ")
	case map[string]any:
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, key := range keys {
			switch key {
			case "name", "value":
				if text := strings.TrimSpace(canonicalCookieScalar(typed[key])); text != "" {
					parts = append(parts, key+"="+text)
				}
			default:
				if text := canonicalCookieForSubjectHash(typed[key]); text != "" {
					parts = append(parts, key+"="+text)
				}
			}
		}
		return strings.Join(parts, "; ")
	default:
		return strings.TrimSpace(canonicalCookieScalar(value))
	}
}

func canonicalCookieScalar(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case int:
		return strconv.Itoa(typed)
	case int64:
		return strconv.FormatInt(typed, 10)
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case bool:
		if typed {
			return "true"
		}
		return "false"
	default:
		return ""
	}
}

// ComputeDedupFactDigest 为无 version 列的 jm_dedup_facts 孤立记录生成稳定条件摘要，供 resolution_token CAS 校验。
func ComputeDedupFactDigest(
	seqID uint64,
	taskID string,
	scopeHash string,
	status string,
	usageSettled bool,
	outboundCount int,
	updatedAtS int64,
	errorCode string,
) string {
	payload := fmt.Sprintf(
		"v1|%d|%s|%s|%s|%t|%d|%d|%s",
		seqID,
		strings.TrimSpace(taskID),
		strings.TrimSpace(scopeHash),
		strings.TrimSpace(status),
		usageSettled,
		outboundCount,
		updatedAtS,
		strings.TrimSpace(errorCode),
	)
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:16])
}

// AcceptanceReport 是执行桥接层向 ImageService 同步上报的受理检查点（与 channels.AcceptanceCheckpoint 解耦）。
type AcceptanceReport struct {
	ChannelID       string
	LineID          string
	Mode            string
	ExpectedCount   int
	TaskIDs         []string
	Complete        bool
	ProviderBaseURL string
}

// AcceptanceCallback 供执行桥接层在解析可信上游受理号后同步通知 ImageService 持久化检查点。
type AcceptanceCallback func(ctx context.Context, report AcceptanceReport) error

// UpstreamRecoveryPollStatus 是窄接口 UpstreamRecoveryExecutor 返回的只读查询语义。
type UpstreamRecoveryPollStatus string

const (
	UpstreamPollStatusPending   UpstreamRecoveryPollStatus = "pending"
	UpstreamPollStatusSucceeded UpstreamRecoveryPollStatus = "succeeded"
	UpstreamPollStatusFailed    UpstreamRecoveryPollStatus = "failed"
	UpstreamPollStatusUncertain UpstreamRecoveryPollStatus = "uncertain"
)

// UpstreamRecoveryQuery 是 ImageRecoveryWorker 发起单次只读原任务回查的入参（零 prompt/参考图）。
type UpstreamRecoveryQuery struct {
	ChannelID           string
	LineID              string
	Mode                string
	ExpectedCount       int
	TaskIDs             []string
	AccountID           string
	AccountProviderView map[string]any
	ProxyURL            string
	RequireProxy        bool
	SkipSSLVerify       bool
}

// UpstreamRecoveryOutcome 是单次只读原任务回查结果。
type UpstreamRecoveryOutcome struct {
	Status     UpstreamRecoveryPollStatus
	Images     []ProviderImageOutput
	UpstreamID string
	ReasonCode string
	RetryAfter time.Duration
	Err        error
}

// UpstreamRecoveryExecutor 是 internal/media 消费的独立窄接口（由 internal/app 桥接渠道只读查询实现）。
type UpstreamRecoveryExecutor interface {
	PollAcceptedTask(ctx context.Context, req UpstreamRecoveryQuery) (UpstreamRecoveryOutcome, error)
	CurrentProviderBaseURLHash(channelID string) string
}

// ResolutionCondition 承载经过签名校验的待核验裁决前置条件，用于并发与跨维护世代 CAS 防护。
type ResolutionCondition struct {
	RequireCondition   bool
	MaintenanceEpoch   uint64
	Source             string // PendingSourceImageTask | PendingSourceDedupFact
	TaskID             string
	CallerKind         CallerKind
	CallerID           string
	ExpectedVersion    uint64
	ExpectedFactDigest string
}

type resolutionTokenPayload struct {
	E  uint64 `json:"e"`
	S  string `json:"s"`
	T  string `json:"t"`
	CK string `json:"ck"`
	CI string `json:"ci"`
	ST string `json:"st"`
	V  uint64 `json:"v,omitempty"`
	D  string `json:"d,omitempty"`
}

// ResolutionTokenSigner 使用进程内随机密钥与 HMAC-SHA256 签发并验签不透明的 resolution_token。
// 密钥仅驻留进程内存，重启或跨维护世代后旧令牌自动作废，绝不写入配置、数据库或备份归档。
type ResolutionTokenSigner struct {
	secret []byte
}

// NewResolutionTokenSigner 构造持有进程内 32 字节随机密钥的裁决令牌签名器。
func NewResolutionTokenSigner() *ResolutionTokenSigner {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		sum := sha256.Sum256([]byte(fmt.Sprintf("jm-fallback-%d", time.Now().UnixNano())))
		copy(secret, sum[:])
	}
	return &ResolutionTokenSigner{secret: secret}
}

// Sign 生成与维护世代、来源、任务号、归属与记录版本/摘要绑定的不透明令牌。
func (s *ResolutionTokenSigner) Sign(cond ResolutionCondition) (string, error) {
	if s == nil || len(s.secret) == 0 {
		return "", errors.New("resolution token signer not initialized")
	}
	payload := resolutionTokenPayload{
		E:  cond.MaintenanceEpoch,
		S:  strings.TrimSpace(cond.Source),
		T:  strings.TrimSpace(cond.TaskID),
		CK: strings.TrimSpace(string(cond.CallerKind)),
		CI: strings.TrimSpace(cond.CallerID),
		ST: string(ExecStatusPendingVerification),
		V:  cond.ExpectedVersion,
		D:  strings.TrimSpace(cond.ExpectedFactDigest),
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	encPayload := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, s.secret)
	_, _ = mac.Write([]byte(encPayload))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return encPayload + "." + sig, nil
}

// Verify 验签并解析不透明 resolution_token；签名或结构非法返回错误。
func (s *ResolutionTokenSigner) Verify(token string) (ResolutionCondition, error) {
	if s == nil || len(s.secret) == 0 {
		return ResolutionCondition{}, errors.New("resolution token signer not initialized")
	}
	trimmed := strings.TrimSpace(token)
	encPayload, encSig, ok := strings.Cut(trimmed, ".")
	if !ok || encPayload == "" || encSig == "" || strings.Contains(encSig, ".") {
		return ResolutionCondition{}, errors.New("invalid resolution token format")
	}
	gotSig, err := base64.RawURLEncoding.DecodeString(encSig)
	if err != nil || len(gotSig) != sha256.Size {
		return ResolutionCondition{}, errors.New("invalid resolution token signature")
	}
	mac := hmac.New(sha256.New, s.secret)
	_, _ = mac.Write([]byte(encPayload))
	wantSig := mac.Sum(nil)
	if !hmac.Equal(gotSig, wantSig) {
		return ResolutionCondition{}, errors.New("resolution token signature mismatch")
	}
	raw, err := base64.RawURLEncoding.DecodeString(encPayload)
	if err != nil {
		return ResolutionCondition{}, errors.New("invalid resolution token payload")
	}
	var payload resolutionTokenPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return ResolutionCondition{}, errors.New("corrupt resolution token payload")
	}
	if payload.ST != string(ExecStatusPendingVerification) || payload.T == "" {
		return ResolutionCondition{}, errors.New("invalid resolution token state")
	}
	if payload.S != PendingSourceImageTask && payload.S != PendingSourceDedupFact {
		return ResolutionCondition{}, errors.New("invalid resolution token source")
	}
	return ResolutionCondition{
		RequireCondition:   true,
		MaintenanceEpoch:   payload.E,
		Source:             payload.S,
		TaskID:             payload.T,
		CallerKind:         CallerKind(payload.CK),
		CallerID:           payload.CI,
		ExpectedVersion:    payload.V,
		ExpectedFactDigest: payload.D,
	}, nil
}

// ============================================================================
// P6 图片任务只读查询契约与严格脱敏 DTO（包 C 实现、包 E/F 消费）
// ============================================================================

type ImageTaskListQuery struct {
	ChannelID      string
	Status         string
	TaskID         string
	StartAtS       *int64 // 含边界 >= StartAtS
	EndExclusiveS  *int64 // 半开上界 < EndExclusiveS
	Page           int
	PageSize       int
}

type ImageTaskStorageSummary struct {
	Total            int `json:"total"`
	LocalAvailable   int `json:"local_available"`
	StagingAvailable int `json:"staging_available"`
	WebDAVAvailable  int `json:"webdav_available"`
	PendingSync      int `json:"pending_sync"`
	SyncFailed       int `json:"sync_failed"`
	Expired          int `json:"expired"`
	Unavailable      int `json:"unavailable"`
}

type ImageTaskListItem struct {
	TaskID             string                  `json:"task_id"`
	CreatedAt          int64                   `json:"created_at"`
	UpdatedAt          int64                   `json:"updated_at"`
	Operation          string                  `json:"operation"`
	ChannelID          string                  `json:"channel_id"`
	LineID             string                  `json:"line_id,omitempty"`
	Model              string                  `json:"model"`
	CallerKind         string                  `json:"caller_kind"`
	CallerLabel        string                  `json:"caller_label"`
	Status             string                  `json:"status"`
	RequestedCount     int                     `json:"requested_count"`
	SucceededCount     int                     `json:"succeeded_count"`
	ElapsedMS          int64                   `json:"elapsed_ms"`
	GenerationState    string                  `json:"generation_state"`
	SettlementState    string                  `json:"settlement_state"`
	StorageSummary     ImageTaskStorageSummary `json:"storage_summary"`
	RecoveryState      string                  `json:"recovery_state"`
	RecoveryReasonCode string                  `json:"recovery_reason_code,omitempty"`
}

type ImageTaskListResult struct {
	Items    []ImageTaskListItem `json:"items"`
	Total    int64               `json:"total"`
	Page     int                 `json:"page"`
	PageSize int                 `json:"page_size"`
	AsOf     string              `json:"as_of"`
}

type ImageTaskDetailItem struct {
	ImageTaskListItem
	AccountAlias    string `json:"account_alias,omitempty"`
	ErrorCode       string `json:"error_code,omitempty"`
	ErrorHTTPStatus int    `json:"error_http_status,omitempty"`
	ResolutionToken string `json:"resolution_token,omitempty"`
}

type ImageTaskArtifactView struct {
	ImageIndex         int    `json:"image_index"`
	Rel                string `json:"rel,omitempty"`
	URL                string `json:"url,omitempty"`
	ThumbnailURL       string `json:"thumbnail_url,omitempty"`
	MIMEType           string `json:"mime_type,omitempty"`
	Size               int64  `json:"size,omitempty"`
	Width              *int   `json:"width,omitempty"`
	Height             *int   `json:"height,omitempty"`
	StorageMode        string `json:"storage_mode,omitempty"`
	ReplicaStatus      string `json:"replica_status,omitempty"`
	LocalAvailable     bool   `json:"local_available"`
	StagingAvailable   bool   `json:"staging_available"`
	WebDAVAvailable    bool   `json:"webdav_available"`
	WebDAVNodeID       string `json:"webdav_node_id,omitempty"`
	WebDAVNodeDisabled bool   `json:"webdav_node_disabled,omitempty"`
	LocalExpired       bool   `json:"local_expired"`
	RemoteExpired      bool   `json:"remote_expired"`
	Readable           bool   `json:"readable"`
	StatusCode         string `json:"status_code"`
}

type ImageTaskSettlementView struct {
	State                        string `json:"state"` // settled | pending_settlement | not_succeeded | conflict | unknown
	TaskUsageRecorded            bool   `json:"task_usage_recorded"`
	DedupUsageSettled            bool   `json:"dedup_usage_settled"`
	UsageEntryPresent            bool   `json:"usage_entry_present"`
	UsageEntryAggregatedOrPruned bool   `json:"usage_entry_aggregated_or_pruned"`
	SettledCount                 int    `json:"settled_count"`
}

type ImageTaskRecoveryView struct {
	State               string `json:"state"`
	ReasonCode          string `json:"reason_code,omitempty"`
	CanAutoRecover      bool   `json:"can_auto_recover"`
	ExternalAttempts    int    `json:"external_attempts"`
	MaxExternalAttempts int    `json:"max_external_attempts"`
	LocalAttempts       int    `json:"local_attempts"`
	NextAttemptAt       int64  `json:"next_attempt_at"`
	DeadlineAt          int64  `json:"deadline_at"`
	Source              string `json:"source,omitempty"`
}

type ImageTaskRelatedLogItem struct {
	ID           string `json:"id"`
	Time         string `json:"time"`
	StatusCode   int    `json:"status_code"`
	StatusBucket string `json:"status_bucket"`
	Endpoint     string `json:"endpoint"`
	ChannelID    string `json:"channel_id,omitempty"`
	Model        string `json:"model,omitempty"`
	ErrorCode    string `json:"error_code,omitempty"`
	Summary      string `json:"summary"`
}

type ImageTaskRelatedLogsView struct {
	Items     []ImageTaskRelatedLogItem `json:"items"`
	Truncated bool                      `json:"truncated"`
}

type ImageTaskDetailResult struct {
	Item        ImageTaskDetailItem      `json:"item"`
	Artifacts   []ImageTaskArtifactView  `json:"artifacts"`
	Settlement  ImageTaskSettlementView  `json:"settlement"`
	Recovery    ImageTaskRecoveryView    `json:"recovery"`
	RelatedLogs ImageTaskRelatedLogsView `json:"related_logs"`
	AsOf        string                   `json:"as_of"`
}

type PendingVerificationQuery struct {
	TaskID    string
	ChannelID string
	Page      int
	PageSize  int
}

type PendingVerificationItem struct {
	TaskID             string `json:"task_id"`
	Source             string `json:"source"` // image_task | dedup_fact
	CallerKind         string `json:"caller_kind"`
	CallerLabel        string `json:"caller_label"`
	Operation          string `json:"operation"`
	ChannelID          string `json:"channel_id"`
	LineID             string `json:"line_id,omitempty"`
	Model              string `json:"model"`
	AccountAlias       string `json:"account_alias,omitempty"`
	RequestedCount     int    `json:"requested_count"`
	OutboundCount      int    `json:"outbound_count"`
	SucceededCount     int    `json:"succeeded_count"`
	Status             string `json:"status"`
	UsageRecorded      bool   `json:"usage_recorded"`
	ErrorHTTPStatus    int    `json:"error_http_status,omitempty"`
	ErrorCode          string `json:"error_code,omitempty"`
	ErrorType          string `json:"error_type,omitempty"`
	ErrorMessage       string `json:"error_message,omitempty"`
	CreatedAt          int64  `json:"created_at"`
	UpdatedAt          int64  `json:"updated_at"`
	ElapsedMS          int64  `json:"elapsed_ms"`
	RecoveryState      string `json:"recovery_state"`
	RecoveryReasonCode string `json:"recovery_reason_code,omitempty"`
	ResolutionToken    string `json:"resolution_token"`
}

type PendingVerificationListResult struct {
	Items    []PendingVerificationItem `json:"items"`
	Total    int64                     `json:"total"`
	Page     int                       `json:"page"`
	PageSize int                       `json:"page_size"`
	AsOf     string                    `json:"as_of"`
}

// ImageTaskReader 是只读图片任务查询与待核验投影端口（SQL 与单测内存夹具共用契约）。
type ImageTaskReader interface {
	ListImageTasks(ctx context.Context, q ImageTaskListQuery) (ImageTaskListResult, error)
	GetImageTaskDetail(ctx context.Context, taskID string, signer *ResolutionTokenSigner, maintenanceEpoch uint64) (ImageTaskDetailResult, bool, error)
	ListPendingVerifications(ctx context.Context, q PendingVerificationQuery, signer *ResolutionTokenSigner, maintenanceEpoch uint64) (PendingVerificationListResult, error)
}
