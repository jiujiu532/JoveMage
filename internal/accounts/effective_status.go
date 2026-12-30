package accounts

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
)

const (
	// EffectiveStatus* 是互斥 4 态运维展示与筛选口径（绝不回写持久化状态或改变选号调度算法）。
	EffectiveStatusNormal   = "normal"
	EffectiveStatusLimited  = "limited"
	EffectiveStatusAbnormal = "abnormal"
	EffectiveStatusDisabled = "disabled"

	// QuotaState* 是对外显式计量状态分类，消除无限/未知/未确认零值与已确认耗尽的歧义。
	QuotaStateUnlimited = "unlimited"
	QuotaStateKnown     = "known"
	QuotaStateUnknown   = "unknown"

	// Reason* 是有效状态子原因码；账号人工验证暂停固定使用 account_verification_required，
	// 严禁与图片任务的 pending_verification 混用命名。
	ReasonAccountDisabled             = "account_disabled"
	ReasonAccountIncomplete           = "account_incomplete"
	ReasonAccountAbnormal             = "account_abnormal"
	ReasonAccountInvalid              = "account_invalid"
	ReasonSNLM0ERefreshFailed         = "snlm0e_refresh_failed"
	ReasonParseFailure                = "parse_failure"
	ReasonUpstreamError               = "upstream_error"
	ReasonAccountVerificationRequired = "account_verification_required"
	ReasonImageCooldown               = "image_cooldown"
	ReasonUploadCooldown              = "upload_cooldown"
	ReasonLaneBackoff                 = "lane_backoff"
	ReasonRateLimited                 = "rate_limited"
	ReasonImageQuotaExhausted         = "image_quota_exhausted"
	ReasonImageGenerationUnavailable  = "image_generation_unavailable"
	ReasonCreditsInsufficient         = "credits_insufficient"
	ReasonQuotaExhausted              = "quota_exhausted"
	ReasonNormal                      = "normal"

	// VivifyMinCreditCost 对齐 internal/channels/vivify/catalog.go minRegisteredCreditCost()
	//（vivify-wan-2.7-image 单图最低 5 积分）。
	VivifyMinCreditCost = 5
	// IglyMinCreditCost 对齐 internal/channels/igly/constants.go MinGenerateCredits
	//（igly-flash / igly-seedream-5-lite 单图最低 10 积分）。
	IglyMinCreditCost = 10
)

// EffectiveClassification 描述单个账号在固定采样时刻 asOf 的只读有效状态分类与计量摘要。
type EffectiveClassification struct {
	EffectiveStatus string `json:"effective_status"`
	ReasonCode      string `json:"reason_code"`
	ChannelID       string `json:"channel_id"`
	MeterKind       string `json:"meter_kind"`
	QuotaKnown      bool   `json:"-"`
	QuotaUnlimited  bool   `json:"-"`
	QuotaValue      int    `json:"-"`
	QuotaUnknown    bool   `json:"-"`
}

// QuotaState 返回显式计量状态："unlimited"（无限额）、"known"（已确认非负数值，含确认 0）或 "unknown"（未知/未确认）。
func (c EffectiveClassification) QuotaState() string {
	if c.QuotaUnlimited {
		return QuotaStateUnlimited
	}
	if c.QuotaKnown {
		return QuotaStateKnown
	}
	return QuotaStateUnknown
}

// QuotaValuePtr 仅在已确认有限计量（QuotaKnown && !QuotaUnlimited）时返回非负整数指针（含确认 0），其余返回 nil。
func (c EffectiveClassification) QuotaValuePtr() *int {
	if !c.QuotaKnown || c.QuotaUnlimited {
		return nil
	}
	val := c.QuotaValue
	if val < 0 {
		val = 0
	}
	return &val
}

// StatusCounts 是互斥 4 态账号数量统计。
type StatusCounts struct {
	Normal   int `json:"normal"`
	Limited  int `json:"limited"`
	Abnormal int `json:"abnormal"`
	Disabled int `json:"disabled"`
}

// ChannelAccountSummary 是单渠道有效状态与计量汇总（不含任何账号凭据、邮箱或代理信息）。
type ChannelAccountSummary struct {
	ChannelID           string       `json:"channel_id"`
	Meter               string       `json:"meter"`
	Total               int          `json:"total"`
	ByStatus            StatusCounts `json:"by_status"`
	QuotaTotal          *int         `json:"quota_total,omitempty"`
	CreditsTotal        *int         `json:"credits_total,omitempty"`
	UnlimitedQuotaCount *int         `json:"unlimited_quota_count,omitempty"`
	UnknownQuotaCount   int          `json:"unknown_quota_count"`
	ZeroQuotaCount      int          `json:"zero_quota_count"`
}

// AccountPoolSummary 是管理台概览使用的全池有效状态与计量汇总（零凭据投影）。
type AccountPoolSummary struct {
	AsOf                string                           `json:"as_of"`
	Total               int                              `json:"total"`
	ByStatus            StatusCounts                     `json:"by_status"`
	ByChannel           map[string]ChannelAccountSummary `json:"by_channel"`
	TotalQuota          int                              `json:"total_quota"`
	TotalCredits        int                              `json:"total_credits"`
	UnlimitedQuotaCount int                              `json:"unlimited_quota_count"`
	UnknownQuotaCount   int                              `json:"unknown_quota_count"`
	ZeroQuotaCount      int                              `json:"zero_quota_count"`
}

// IsValidEffectiveStatus 报告字符串是否为四个合法有效状态之一。
func IsValidEffectiveStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case EffectiveStatusNormal, EffectiveStatusLimited, EffectiveStatusAbnormal, EffectiveStatusDisabled:
		return true
	default:
		return false
	}
}

// LookupRuntimeSnapshot 按稳定账号身份从轻量运行态映射中 O(1) 查找对应运行态副本。
func LookupRuntimeSnapshot(raw map[string]any, runtimeByID map[string]AccountSnapshot) *AccountSnapshot {
	if raw == nil || len(runtimeByID) == 0 {
		return nil
	}
	if snap, ok := SnapshotFromRaw(raw); ok {
		if id := snap.Identity(); id != "" {
			if found, exists := runtimeByID[id]; exists {
				copySnap := found
				return &copySnap
			}
		}
	}
	if rawID := strings.TrimSpace(asString(raw["id"])); rawID != "" {
		if found, exists := runtimeByID[rawID]; exists {
			copySnap := found
			return &copySnap
		}
	}
	if tok := strings.TrimSpace(asString(raw["access_token"])); tok != "" {
		if found, exists := runtimeByID[opaqueAccountID(tok)]; exists {
			copySnap := found
			return &copySnap
		}
	}
	if sess := rawSessionToken(raw); sess != "" {
		if found, exists := runtimeByID[opaqueAccountID(sess)]; exists {
			copySnap := found
			return &copySnap
		}
	}
	if cookie := rawCookie(raw); cookie != nil && nonEmptyCredentialValue(cookie) {
		if found, exists := runtimeByID[opaqueCookieID(cookie)]; exists {
			copySnap := found
			return &copySnap
		}
	}
	return nil
}

// ClassifyEffectiveAccount 按冻结契约的严格互斥优先级（disabled → abnormal → limited → normal）
// 在固定时刻 asOf 对单条账号执行只读有效状态分类。
// 绝不修改传入的 raw / runtimeSnap，绝不发起 DB 查询或网络探测。
func ClassifyEffectiveAccount(
	raw map[string]any,
	runtimeSnap *AccountSnapshot,
	reg *channels.Registry,
	asOf time.Time,
) EffectiveClassification {
	if asOf.IsZero() {
		asOf = time.Now().UTC()
	} else {
		asOf = asOf.UTC()
	}
	if reg == nil {
		reg = channels.Default()
	}
	if raw == nil && runtimeSnap != nil {
		raw = runtimeSnap.Fields
	}

	rawSource := strings.TrimSpace(asString(mapValue(raw, "source_type")))
	rawChannel := strings.TrimSpace(asString(mapValue(raw, "channel_id")))
	if runtimeSnap != nil {
		if rawSource == "" {
			rawSource = strings.TrimSpace(runtimeSnap.SourceType)
		}
		if rawChannel == "" {
			rawChannel = strings.TrimSpace(runtimeSnap.ChannelID)
		}
	}
	_, channelID, channelOK := ResolveAccountSourceAndChannel(rawSource, rawChannel)
	if !channelOK {
		channelID = ""
	}
	meterKind := meterKindForChannel(reg, channelID)

	cls := EffectiveClassification{
		EffectiveStatus: EffectiveStatusNormal,
		ReasonCode:      ReasonNormal,
		ChannelID:       channelID,
		MeterKind:       meterKind,
	}

	rawStatus := NormalizeStatus(asString(mapValue(raw, "status")))
	effectiveStatusText := rawStatus
	if runtimeSnap != nil && NormalizeStatus(runtimeSnap.Status) != "" {
		effectiveStatusText = NormalizeStatus(runtimeSnap.Status)
	}

	// 预先计算计量摘要（保持 quota 与 credits 单位分离，且识别无限额与未知额度）
	meterState := resolveAccountMeterState(raw, runtimeSnap, channelID, meterKind)
	cls.QuotaKnown = meterState.known
	cls.QuotaUnlimited = meterState.unlimited
	cls.QuotaValue = meterState.value
	cls.QuotaUnknown = meterState.unknown

	// 1. disabled（最高优先级）：显式 enabled=false 或原始/运行态 status 为禁用/disabled
	if isRawExplicitlyDisabled(raw) || isDisabledStatusText(rawStatus) || isDisabledStatusText(effectiveStatusText) ||
		(runtimeSnap != nil && IsDisabledAccount(*runtimeSnap)) {
		cls.EffectiveStatus = EffectiveStatusDisabled
		cls.ReasonCode = ReasonAccountDisabled
		return cls
	}

	// 2. abnormal：incomplete / 缺失必需凭据，或异常/无效状态与异常错误码
	hasCred := rawHasAnyCredential(raw) || (runtimeSnap != nil && accountHasCredential(*runtimeSnap))
	if strings.EqualFold(rawStatus, "incomplete") || strings.EqualFold(effectiveStatusText, "incomplete") || !hasCred {
		cls.EffectiveStatus = EffectiveStatusAbnormal
		cls.ReasonCode = ReasonAccountIncomplete
		return cls
	}

	statusReasonCode := strings.ToLower(strings.TrimSpace(firstAccountFieldString(raw, runtimeSnap, "status_reason_code")))
	lastErrorKind := strings.ToLower(strings.TrimSpace(firstAccountFieldString(raw, runtimeSnap, "last_error_kind")))

	if abnormalReason, isAbnormal := classifyAbnormal(effectiveStatusText, statusReasonCode, lastErrorKind); isAbnormal {
		cls.EffectiveStatus = EffectiveStatusAbnormal
		cls.ReasonCode = abnormalReason
		return cls
	}

	// 3. limited：按固定子优先级依次判定人工验证暂停、生图冷却、上传冷却、线路避让、显式限流、已知积分不足/已确认额度耗尽
	if isAccountVerificationPaused(raw, runtimeSnap) {
		cls.EffectiveStatus = EffectiveStatusLimited
		cls.ReasonCode = ReasonAccountVerificationRequired
		return cls
	}
	if isInImageCooldownAt(raw, runtimeSnap, asOf) {
		cls.EffectiveStatus = EffectiveStatusLimited
		cls.ReasonCode = ReasonImageCooldown
		return cls
	}
	if isInUploadCooldownAt(raw, runtimeSnap, asOf) {
		cls.EffectiveStatus = EffectiveStatusLimited
		cls.ReasonCode = ReasonUploadCooldown
		return cls
	}
	if statusReasonCode == ReasonLaneBackoff || hasActiveLaneBackoff(raw, runtimeSnap) {
		cls.EffectiveStatus = EffectiveStatusLimited
		cls.ReasonCode = ReasonLaneBackoff
		return cls
	}
	if limitedReason, isLimited := classifyExplicitLimited(effectiveStatusText, statusReasonCode, lastErrorKind); isLimited {
		cls.EffectiveStatus = EffectiveStatusLimited
		cls.ReasonCode = limitedReason
		return cls
	}

	// 不变量：image_quota_unknown==true（无明确余额）、未确认本地零值、quota<0（无限额度）绝不归类为 limited
	if !meterState.unlimited && !meterState.unknown && meterState.known {
		if meterKind == "credits" {
			minCost := minCreditsCostForChannel(channelID)
			if meterState.value < minCost {
				cls.EffectiveStatus = EffectiveStatusLimited
				cls.ReasonCode = ReasonCreditsInsufficient
				return cls
			}
		} else if meterState.value == 0 && meterState.confirmedZero {
			cls.EffectiveStatus = EffectiveStatusLimited
			cls.ReasonCode = ReasonQuotaExhausted
			return cls
		}
	}

	// 4. normal
	cls.EffectiveStatus = EffectiveStatusNormal
	cls.ReasonCode = ReasonNormal
	return cls
}

// SummarizeAccounts 在固定时刻 asOf 与轻量运行态映射下，对全量持久化账号执行一次线性遍历，
// 产出按互斥 4 态与保留渠道拆分的零凭据汇总投影（ChatGPT 聚合 Web/Codex，quota 与 credits 单位严格分离）。
func SummarizeAccounts(
	rawAccounts []map[string]any,
	runtimeByID map[string]AccountSnapshot,
	reg *channels.Registry,
	asOf time.Time,
) AccountPoolSummary {
	if asOf.IsZero() {
		asOf = time.Now().UTC()
	} else {
		asOf = asOf.UTC()
	}
	if reg == nil {
		reg = channels.Default()
	}

	byChannel := make(map[string]ChannelAccountSummary, len(reg.List()))
	for _, desc := range reg.List() {
		byChannel[desc.ID] = newChannelAccountSummary(desc.ID, desc.MeterKind)
	}

	summary := AccountPoolSummary{
		AsOf:      asOf.Format(time.RFC3339),
		ByChannel: byChannel,
	}

	for _, raw := range rawAccounts {
		if raw == nil {
			continue
		}
		runtimeSnap := LookupRuntimeSnapshot(raw, runtimeByID)
		cls := ClassifyEffectiveAccount(raw, runtimeSnap, reg, asOf)

		summary.Total++
		addStatusCount(&summary.ByStatus, cls.EffectiveStatus)

		if cls.ChannelID == "" {
			continue
		}
		chSummary, exists := summary.ByChannel[cls.ChannelID]
		if !exists {
			chSummary = newChannelAccountSummary(cls.ChannelID, cls.MeterKind)
		}
		chSummary.Total++
		addStatusCount(&chSummary.ByStatus, cls.EffectiveStatus)

		// 禁用账号不计入有效可用配额/积分/无限额/未知额度/已确认零额汇总（仍计入总数与 disabled 计数）
		if cls.EffectiveStatus != EffectiveStatusDisabled {
			if cls.MeterKind == "credits" {
				switch cls.QuotaState() {
				case QuotaStateUnknown:
					chSummary.UnknownQuotaCount++
					summary.UnknownQuotaCount++
				case QuotaStateKnown:
					if cls.QuotaValue > 0 {
						*chSummary.CreditsTotal += cls.QuotaValue
						summary.TotalCredits += cls.QuotaValue
					} else if cls.QuotaValue == 0 {
						chSummary.ZeroQuotaCount++
						summary.ZeroQuotaCount++
					}
				}
			} else {
				switch cls.QuotaState() {
				case QuotaStateUnlimited:
					*chSummary.UnlimitedQuotaCount++
					summary.UnlimitedQuotaCount++
				case QuotaStateUnknown:
					chSummary.UnknownQuotaCount++
					summary.UnknownQuotaCount++
				case QuotaStateKnown:
					if cls.QuotaValue > 0 {
						*chSummary.QuotaTotal += cls.QuotaValue
						summary.TotalQuota += cls.QuotaValue
					} else if cls.QuotaValue == 0 {
						chSummary.ZeroQuotaCount++
						summary.ZeroQuotaCount++
					}
				}
			}
		}

		summary.ByChannel[cls.ChannelID] = chSummary
	}

	return summary
}

func newChannelAccountSummary(channelID, meterKind string) ChannelAccountSummary {
	if meterKind != "credits" {
		meterKind = "quota"
	}
	entry := ChannelAccountSummary{
		ChannelID: channelID,
		Meter:     meterKind,
	}
	if meterKind == "credits" {
		zero := 0
		entry.CreditsTotal = &zero
	} else {
		zeroQuota := 0
		zeroUnlimited := 0
		entry.QuotaTotal = &zeroQuota
		entry.UnlimitedQuotaCount = &zeroUnlimited
	}
	return entry
}

func addStatusCount(counts *StatusCounts, effectiveStatus string) {
	switch effectiveStatus {
	case EffectiveStatusNormal:
		counts.Normal++
	case EffectiveStatusLimited:
		counts.Limited++
	case EffectiveStatusAbnormal:
		counts.Abnormal++
	case EffectiveStatusDisabled:
		counts.Disabled++
	}
}

func meterKindForChannel(reg *channels.Registry, channelID string) string {
	if channelID == "" {
		return "quota"
	}
	if reg != nil {
		if desc, ok := reg.Get(channelID); ok && desc.MeterKind != "" {
			return desc.MeterKind
		}
	}
	if channelID == "vivify" || channelID == "igly" {
		return "credits"
	}
	return "quota"
}

func minCreditsCostForChannel(channelID string) int {
	switch strings.ToLower(strings.TrimSpace(channelID)) {
	case "vivify":
		return VivifyMinCreditCost
	case "igly":
		return IglyMinCreditCost
	default:
		return 1
	}
}

func mapValue(m map[string]any, key string) any {
	if m == nil {
		return nil
	}
	return m[key]
}

func isRawExplicitlyDisabled(raw map[string]any) bool {
	if raw == nil {
		return false
	}
	if enabled, exists := raw["enabled"]; exists && enabled != nil {
		return !asBoolWithDefault(enabled, true)
	}
	return false
}

func isDisabledStatusText(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case StatusDisabled, StatusDisabledEN:
		return true
	default:
		return false
	}
}

func rawHasAnyCredential(raw map[string]any) bool {
	if raw == nil {
		return false
	}
	for _, key := range []string{"access_token", "accessToken", "session_token", "sessionToken", "cookie", "cookies"} {
		if val, ok := raw[key]; ok && nonEmptyCredentialValue(val) {
			return true
		}
	}
	return false
}

func firstAccountFieldString(raw map[string]any, runtimeSnap *AccountSnapshot, key string) string {
	if runtimeSnap != nil && runtimeSnap.Fields != nil {
		if val := strings.TrimSpace(asString(runtimeSnap.Fields[key])); val != "" {
			return val
		}
	}
	if raw != nil {
		if val := strings.TrimSpace(asString(raw[key])); val != "" {
			return val
		}
	}
	return ""
}

func classifyAbnormal(statusText, statusReasonCode, lastErrorKind string) (string, bool) {
	switch statusReasonCode {
	case ReasonAccountInvalid, ReasonSNLM0ERefreshFailed, ReasonParseFailure, ReasonUpstreamError:
		return statusReasonCode, true
	}
	switch lastErrorKind {
	case "auth_invalid":
		return ReasonAccountInvalid, true
	case ReasonParseFailure, ReasonUpstreamError:
		return lastErrorKind, true
	}
	lower := strings.ToLower(strings.TrimSpace(statusText))
	switch lower {
	case StatusAbnormal, "abnormal", StatusDeleted:
		return ReasonAccountAbnormal, true
	case StatusInvalid:
		return ReasonAccountInvalid, true
	}
	return "", false
}

func isAccountVerificationPaused(raw map[string]any, runtimeSnap *AccountSnapshot) bool {
	if runtimeSnap != nil {
		return runtimeSnap.IsVerificationPaused()
	}
	return asBool(mapValue(raw, "verification_required"))
}

func isInImageCooldownAt(raw map[string]any, runtimeSnap *AccountSnapshot, asOf time.Time) bool {
	if runtimeSnap != nil {
		return runtimeSnap.InImageCooldown(asOf)
	}
	return rawCooldownActiveAt(mapValue(raw, "image_cooldown_until"), asOf)
}

func isInUploadCooldownAt(raw map[string]any, runtimeSnap *AccountSnapshot, asOf time.Time) bool {
	if runtimeSnap != nil {
		return runtimeSnap.InUploadCooldown(asOf)
	}
	return rawCooldownActiveAt(mapValue(raw, "upload_cooldown_until"), asOf)
}

func rawCooldownActiveAt(rawVal any, asOf time.Time) bool {
	if rawVal == nil || asOf.IsZero() {
		return false
	}
	if until, ok := ParseTime(rawVal); ok {
		return asOf.UTC().Before(until)
	}
	if num, ok := parseSignedFloat(rawVal); ok && num > 0 {
		var until time.Time
		if num > 1e12 {
			until = time.UnixMilli(int64(num)).UTC()
		} else {
			until = time.Unix(int64(num), 0).UTC()
		}
		return asOf.UTC().Before(until)
	}
	return false
}

func hasActiveLaneBackoff(raw map[string]any, runtimeSnap *AccountSnapshot) bool {
	checkSummary := func(val any) bool {
		obj, ok := val.(map[string]any)
		if !ok || obj == nil {
			return false
		}
		if activeVal, exists := obj["active"]; exists && activeVal != nil && !asBoolWithDefault(activeVal, true) {
			return false
		}
		switch lanes := obj["lanes"].(type) {
		case []string:
			for _, lane := range lanes {
				if strings.TrimSpace(lane) != "" {
					return true
				}
			}
		case []any:
			for _, lane := range lanes {
				if strings.TrimSpace(asString(lane)) != "" {
					return true
				}
			}
		}
		return false
	}
	if runtimeSnap != nil && runtimeSnap.Fields != nil {
		if checkSummary(runtimeSnap.Fields["lane_backoff_summary"]) {
			return true
		}
	}
	if raw != nil {
		if checkSummary(raw["lane_backoff_summary"]) {
			return true
		}
	}
	return false
}

func classifyExplicitLimited(statusText, statusReasonCode, lastErrorKind string) (string, bool) {
	switch statusReasonCode {
	case ReasonImageQuotaExhausted, ReasonImageGenerationUnavailable:
		return statusReasonCode, true
	}
	switch lastErrorKind {
	case "quota_exhausted":
		return ReasonQuotaExhausted, true
	case "media_generation_unavailable":
		return ReasonImageGenerationUnavailable, true
	}
	lower := strings.ToLower(strings.TrimSpace(statusText))
	if lower == StatusLimited || lower == "limited" {
		return ReasonRateLimited, true
	}
	return "", false
}

type accountMeterState struct {
	known         bool
	unlimited     bool
	unknown       bool
	confirmedZero bool
	value         int
}

func resolveAccountMeterState(
	raw map[string]any,
	runtimeSnap *AccountSnapshot,
	channelID string,
	meterKind string,
) accountMeterState {
	imageQuotaUnknown := asBool(mapValue(raw, "image_quota_unknown"))
	if runtimeSnap != nil {
		imageQuotaUnknown = runtimeSnap.ImageQuotaUnknown
	}

	rawCheckedAt, hasRawCheckedAt := ParseTime(mapValue(raw, "last_remote_checked_at"))
	hasRawCheckedMS := hasPositiveNumber(mapValue(raw, "last_remote_checked_ms"))
	hasRuntimeChecked := runtimeSnap != nil && !runtimeSnap.LastRemoteChecked.IsZero()
	runtimeProbeNewer := hasRuntimeChecked && (!hasRawCheckedAt || runtimeSnap.LastRemoteChecked.After(rawCheckedAt))
	hasRemoteCheck := hasRuntimeChecked || hasRawCheckedAt || hasRawCheckedMS
	lastProbeResult := strings.ToLower(strings.TrimSpace(firstAccountFieldString(raw, runtimeSnap, "last_probe_result")))
	confirmedZero := hasRemoteCheck || lastProbeResult == "exhausted"

	if meterKind == "credits" {
		if runtimeProbeNewer {
			if runtimeSnap.ImageQuotaUnknown {
				return accountMeterState{unknown: true}
			}
			val := runtimeSnap.Quota
			if val < 0 {
				val = 0
			}
			return accountMeterState{
				known:         true,
				confirmedZero: val == 0,
				value:         val,
			}
		}

		if imageQuotaUnknown {
			return accountMeterState{unknown: true}
		}

		explicitCredits, hasExplicit := extractExplicitCredits(raw, runtimeSnap)
		if hasExplicit {
			return accountMeterState{
				known:         true,
				confirmedZero: explicitCredits == 0,
				value:         explicitCredits,
			}
		}

		if hasRuntimeChecked {
			val := runtimeSnap.Quota
			if val < 0 {
				val = 0
			}
			return accountMeterState{
				known:         true,
				confirmedZero: val == 0,
				value:         val,
			}
		}

		rawQuota, hasRawQuota := parseSignedInt(mapValue(raw, "quota"))
		if runtimeSnap != nil && runtimeSnap.Quota > 0 {
			return accountMeterState{
				known: true,
				value: runtimeSnap.Quota,
			}
		}
		if hasRawQuota {
			if rawQuota > 0 {
				return accountMeterState{
					known: true,
					value: rawQuota,
				}
			}
			if rawQuota == 0 && confirmedZero {
				return accountMeterState{
					known:         true,
					confirmedZero: true,
					value:         0,
				}
			}
			// 未经远程探活确认的本地零值：不归类为 credits_insufficient
			return accountMeterState{known: false, unknown: false}
		}
		return accountMeterState{unknown: true}
	}

	// quota 计量渠道（ChatGPT）
	rawQuota, hasRawQuota := parseSignedInt(mapValue(raw, "quota"))
	if hasRawQuota && rawQuota < 0 {
		runtimeOverwrote := runtimeSnap != nil && (runtimeProbeNewer || runtimeSnap.ImageQuotaUnknown || runtimeSnap.Quota > 0)
		if !runtimeOverwrote {
			return accountMeterState{unlimited: true}
		}
	}

	if imageQuotaUnknown {
		return accountMeterState{unknown: true}
	}

	val := 0
	hasVal := false
	if runtimeSnap != nil {
		val = runtimeSnap.Quota
		if val < 0 {
			val = 0
		}
		hasVal = true
	} else if hasRawQuota {
		val = rawQuota
		if val < 0 {
			val = 0
		}
		hasVal = true
	}

	if hasVal && val > 0 {
		return accountMeterState{
			known: true,
			value: val,
		}
	}
	if confirmedZero {
		return accountMeterState{
			known:         true,
			confirmedZero: true,
			value:         0,
		}
	}
	return accountMeterState{known: false}
}

func extractExplicitCredits(raw map[string]any, runtimeSnap *AccountSnapshot) (int, bool) {
	readFrom := func(m map[string]any) (int, bool) {
		if m == nil {
			return 0, false
		}
		if val, ok := parseNonNegativeIntStrict(m["remaining_credits"]); ok {
			return val, true
		}
		for _, key := range []string{"credits", "credits_balance"} {
			obj, ok := m[key].(map[string]any)
			if !ok || obj == nil {
				continue
			}
			if val, ok := parseNonNegativeIntStrict(obj["remaining"]); ok {
				return val, true
			}
			if val, ok := parseNonNegativeIntStrict(obj["available"]); ok {
				return val, true
			}
			total, hasTotal := parseSignedFloat(obj["total"])
			used, hasUsed := parseSignedFloat(obj["used"])
			if hasTotal && hasUsed {
				diff := int(math.Trunc(total - used))
				if diff < 0 {
					diff = 0
				}
				return diff, true
			}
			if hasTotal && total >= 0 {
				return int(math.Trunc(total)), true
			}
		}
		return 0, false
	}
	if runtimeSnap != nil && runtimeSnap.Fields != nil {
		if val, ok := readFrom(runtimeSnap.Fields); ok {
			return val, true
		}
	}
	return readFrom(raw)
}

func parseNonNegativeIntStrict(value any) (int, bool) {
	n, ok := parseSignedInt(value)
	if !ok || n < 0 {
		return 0, false
	}
	return n, true
}

func parseSignedInt(value any) (int, bool) {
	f, ok := parseSignedFloat(value)
	if !ok {
		return 0, false
	}
	return int(math.Trunc(f)), true
}

func parseSignedFloat(value any) (float64, bool) {
	switch typed := value.(type) {
	case nil, bool:
		return 0, false
	case int:
		return float64(typed), true
	case int8:
		return float64(typed), true
	case int16:
		return float64(typed), true
	case int32:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case uint:
		return float64(typed), true
	case uint64:
		return float64(typed), true
	case float32:
		f := float64(typed)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) {
			return 0, false
		}
		return typed, true
	case json.Number:
		f, err := typed.Float64()
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	case string:
		trimmed := strings.TrimSpace(typed)
		if trimmed == "" {
			return 0, false
		}
		f, err := strconv.ParseFloat(trimmed, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	default:
		return 0, false
	}
}

func hasPositiveNumber(value any) bool {
	f, ok := parseSignedFloat(value)
	return ok && f > 0
}
