// Package control 的 C6.1 跨进程停止证明部署 gate。
//
// 停止证明（stop proof）证明 Python 进程已为某数据域停止，不会与 Go writer 并发写
// 同一数据文件。Python 停机钩子（后续 C6 实现写入端）在 Python 为该域完成优雅停机后
// 写入一个每域 marker 文件；本阶段只读取并校验该 marker。
//
// gate 收敛在 control.Manager.CanWrite/WithWrite：owner 必须 active+go、该域 flag
// 开启、且存在有效未过期的停止证明，三者缺一即拒写。nil StopProof 提供者表示
// permissive（跳过停止证明检查），仅测试/兼容路径使用；生产组合根必须安装
// FileStopProof。
package control

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// StopProofSchemaVersion 是停止证明 marker 文件的 schema 版本。
const StopProofSchemaVersion = 1

// StopProofStatus 是停止证明校验结果的只读状态。
type StopProofStatus string

const (
	// StopProofValid 表示该域存在有效、未过期的停止证明，允许 Go 写入。
	StopProofValid StopProofStatus = "valid"
	// StopProofMissing 表示该域没有停止证明（Python 未确认停止）。
	StopProofMissing StopProofStatus = "missing"
	// StopProofInvalid 表示停止证明损坏/字段不合法（fail-closed）。
	StopProofInvalid StopProofStatus = "invalid"
	// StopProofExpired 表示停止证明已超过 TTL 失效（fail-closed）。
	StopProofExpired StopProofStatus = "expired"
	// StopProofPermissive 表示未安装停止证明提供者（跳过检查）。仅测试/兼容路径。
	StopProofPermissive StopProofStatus = "permissive"
)

// StopProofResult 是一次停止证明校验的只读结果。Status 必须为 StopProofValid 才允许
// 写入；其它状态一律 fail-closed。Reason 只含脱敏诊断文本，不包含文件内容/路径细节。
type StopProofResult struct {
	Status StopProofStatus `json:"status"`
	Reason string          `json:"reason,omitempty"`
}

// OK 报告停止证明是否有效（permissive 提供者视为有效）。
func (r StopProofResult) OK() bool { return r.Status == StopProofValid }

// StopProof 报告某数据域的跨进程停止证明。
//
// nil 提供者表示 permissive（跳过停止证明检查），仅用于测试/兼容路径；生产组合根
// 必须安装 FileStopProof。
type StopProof interface {
	// Check 校验该域是否存在有效、未过期的停止证明。
	Check(domain string) StopProofResult
}

// StopProofMarker 是 Python 停机钩子写入的停止证明文件形状（C6 实现写入端；
// C6.1 只读取校验）。每域一个文件 <dir>/<domain>.json：
//
//	{
//	  "schema_version": 1,
//	  "domain": "settings",
//	  "stopped_at": "2026-08-28T12:00:00Z",
//	  "ttl_seconds": 3600
//	}
type StopProofMarker struct {
	SchemaVersion int    `json:"schema_version"`
	Domain        string `json:"domain"`
	// StoppedAt 是 Python 停止时刻，RFC3339 UTC。
	StoppedAt string `json:"stopped_at"`
	// TTLSeconds 是停止证明有效窗口：now - stopped_at 超过该值视为过期。
	TTLSeconds int64 `json:"ttl_seconds"`
}

// FileStopProof 从 <dir>/<domain>.json 读取停止证明 marker 并校验
// schema/domain/stopped_at/TTL。缺失、损坏、过期、stopped_at 在未来或目录缺失一律
// fail-closed（返回非 valid 状态）。只读，不创建目录或文件，不触网。
type FileStopProof struct {
	dir string
	now func() time.Time
}

// NewFileStopProof 构造基于文件的停止证明校验器。dir 为空时任何域都返回
// StopProofMissing（fail-closed）。
func NewFileStopProof(dir string) *FileStopProof {
	return &FileStopProof{
		dir: strings.TrimSpace(dir),
		now: time.Now,
	}
}

// SetNow 注入时钟（测试用）；now 为 nil 时恢复默认 time.Now。
func (p *FileStopProof) SetNow(now func() time.Time) {
	if now == nil {
		now = time.Now
	}
	p.now = now
}

// Dir 返回 marker 目录。
func (p *FileStopProof) Dir() string {
	if p == nil {
		return ""
	}
	return p.dir
}

// Path 返回指定域 marker 文件的完整路径；未配置目录时返回空字符串。
func (p *FileStopProof) Path(domain string) string {
	if p == nil || p.dir == "" {
		return ""
	}
	return filepath.Join(p.dir, strings.TrimSpace(domain)+".json")
}

// Check 实现 StopProof：读取并校验该域 marker。
func (p *FileStopProof) Check(domain string) StopProofResult {
	domain = strings.TrimSpace(domain)
	if domain == "" {
		return StopProofResult{Status: StopProofInvalid, Reason: "empty domain"}
	}
	if p == nil || p.dir == "" {
		return StopProofResult{Status: StopProofMissing, Reason: "stop proof dir not configured"}
	}
	path := p.Path(domain)
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return StopProofResult{Status: StopProofMissing, Reason: fmt.Sprintf("stop proof missing for domain %q", domain)}
		}
		return StopProofResult{Status: StopProofInvalid, Reason: fmt.Sprintf("read stop proof: %v", err)}
	}
	var marker StopProofMarker
	if err := json.Unmarshal(raw, &marker); err != nil {
		return StopProofResult{Status: StopProofInvalid, Reason: fmt.Sprintf("parse stop proof: %v", err)}
	}
	if marker.SchemaVersion != StopProofSchemaVersion {
		return StopProofResult{Status: StopProofInvalid, Reason: fmt.Sprintf("unsupported stop proof schema_version %d", marker.SchemaVersion)}
	}
	if strings.TrimSpace(marker.Domain) != domain {
		return StopProofResult{Status: StopProofInvalid, Reason: fmt.Sprintf("stop proof domain %q does not match %q", marker.Domain, domain)}
	}
	stoppedAt, err := time.Parse(time.RFC3339, strings.TrimSpace(marker.StoppedAt))
	if err != nil {
		return StopProofResult{Status: StopProofInvalid, Reason: fmt.Sprintf("invalid stopped_at: %v", err)}
	}
	if marker.TTLSeconds <= 0 {
		return StopProofResult{Status: StopProofInvalid, Reason: "stop proof ttl_seconds must be positive"}
	}
	now := p.now()
	if stoppedAt.After(now) {
		return StopProofResult{Status: StopProofInvalid, Reason: "stop proof stopped_at is in the future"}
	}
	ttl := time.Duration(marker.TTLSeconds) * time.Second
	if now.Sub(stoppedAt) > ttl {
		return StopProofResult{Status: StopProofExpired, Reason: fmt.Sprintf("stop proof expired for domain %q", domain)}
	}
	return StopProofResult{Status: StopProofValid}
}
