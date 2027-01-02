package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/jiujiu532/jovemage/internal/backup"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/ops"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// 本文件实现管理端备份与恢复 HTTP 接口：
//   - SQL 模式下（LogicBackup != nil）支持 P3 jovemage-v3 跨库逻辑备份（Q1–Q5）：
//     * GET|HEAD /api/backups               列出脱敏逻辑备份摘要
//     * POST     /api/backups               创建逻辑备份（支持 include_images 与可选 age 密码加密）
//     * GET|HEAD /api/backups/:id/download  管理员受保护下载 .zip / .zip.age 归档
//     * POST     /api/backups/upload        独立有界流式上传归档至私有备份目录（不放宽通用 JSON 限额）
//     * POST     /api/backups/inspect       隔离暂存区只读预检（返回摘要、目标空白态与风险提示）
//     * POST     /api/backups/restore       执行空白导入或二次确认绑定后的原地覆盖恢复
//   - JSON 兼容测试模式下（LogicBackup == nil）保留原有 jovemage-v2 隔离恢复能力。

const (
	backupBodyLimit           = 1 << 20
	maxLogicBackupUploadBytes = 512 << 20 // 512 MiB 有界流式上传上限，与通用 JSON 4 MiB 上限解耦
)

var errBackupBodyTooLarge = errors.New("请求体超过 1 MiB 限制")

// LogicRestoreRequest 描述 SQL 模式下 POST /api/backups/restore 的请求入参。
type LogicRestoreRequest struct {
	IDOrFileName          string
	Passphrase            string
	ConfirmOverwrite      bool
	ExpectedArchiveSHA256 string
	ExpectedInstanceID    string
}

// LogicBackupController 由组合根（internal/app）装配，桥接 SQL 逻辑备份导出、上传、下载、预检与恢复。
type LogicBackupController interface {
	BackupDir() string
	List(ctx context.Context) ([]backup.LogicBackupSummary, error)
	Create(ctx context.Context, includeImages bool, passphrase string) (backup.LogicBackupSummary, error)
	ResolveDownloadPath(idOrFileName string) (fullPath string, fileName string, err error)
	SaveUploaded(ctx context.Context, r io.Reader, originalName string, maxBytes int64) (backup.LogicBackupSummary, error)
	Inspect(ctx context.Context, idOrFileName string, passphrase string) (*backup.LogicRestorePreview, error)
	Restore(ctx context.Context, req LogicRestoreRequest) (backup.LogicRestoreResult, error)
}

func (s *Server) logicBackup() LogicBackupController {
	if s == nil {
		return nil
	}
	s.runtimeMu.RLock()
	ctrl := s.LogicBackup
	s.runtimeMu.RUnlock()
	return ctrl
}

// handleAPIBackups 路由 GET|HEAD|POST /api/backups。
func (s *Server) handleAPIBackups(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		s.handleAPIBackupsList(w, r)
	case http.MethodPost:
		s.handleAPIBackupCreate(w, r)
	default:
		s.methodNotAllowed(w, r)
	}
}

// handleAPIBackupsList 处理 GET|HEAD /api/backups。
func (s *Server) handleAPIBackupsList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	if ctrl := s.logicBackup(); ctrl != nil {
		items, err := ctrl.List(r.Context())
		if err != nil {
			s.logBackupFailure("logic_backup_list_failed", err)
			s.writeBackupError(w, r, http.StatusInternalServerError, "backup_list_failed", "备份列表读取失败，请稍后重试")
			return
		}
		if items == nil {
			items = []backup.LogicBackupSummary{}
		}
		protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
			"items":          items,
			"total":          len(items),
			"format_version": backup.LogicFormatVersion,
			"mode":           "logic",
		})
		return
	}

	backupDir := s.effectiveBackupDir()
	if backupDir == "" {
		if s.domainNotReady(storage.DomainBackup) {
			s.writeBusinessStorageNotReady(w, r, storage.DomainBackup)
			return
		}
		s.writeBackupError(w, r, http.StatusServiceUnavailable, "backup_not_configured", "备份目录未配置")
		return
	}
	items, err := backup.List(backupDir)
	if err != nil {
		s.logBackupFailure("backup_list_failed", err)
		s.writeBackupError(w, r, http.StatusInternalServerError, "backup_list_failed", "备份列表读取失败，请稍后重试")
		return
	}
	if items == nil {
		items = []backup.BackupSummary{}
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
		"items":          items,
		"total":          len(items),
		"format_version": backup.FormatVersion,
	})
}

// handleAPIBackupCreate 处理 POST /api/backups。
func (s *Server) handleAPIBackupCreate(w http.ResponseWriter, r *http.Request) {
	identity, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	raw, parseErr := readOptionalBackupJSONObject(r)
	if parseErr != nil {
		s.recordRejectedSyncAudit(r, identity, "backups", "backup_create", "backup", "", "创建备份", "invalid_request", "创建备份请求格式错误")
		s.writeBackupParseError(w, r, parseErr)
		return
	}
	if ctrl := s.logicBackup(); ctrl != nil {
		includeImages, err := strictBoolField(raw, "include_images", false)
		if err != nil {
			s.recordRejectedSyncAudit(r, identity, "backups", "backup_create", "backup", "", "创建备份", "invalid_request", "创建备份参数类型无效")
			s.writeBackupError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		encrypt, err := strictBoolField(raw, "encrypt", false)
		if err != nil {
			s.recordRejectedSyncAudit(r, identity, "backups", "backup_create", "backup", "", "创建备份", "invalid_request", "创建备份参数类型无效")
			s.writeBackupError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		passphrase, err := strictRawPasswordField(raw, "passphrase")
		if err != nil {
			s.recordRejectedSyncAudit(r, identity, "backups", "backup_create", "backup", "", "创建备份", "invalid_request", "创建备份密码字段类型无效")
			s.writeBackupError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		confirmPass, hasConfirm, err := strictOptionalRawPasswordField(raw, "confirm_passphrase")
		if err != nil {
			s.recordRejectedSyncAudit(r, identity, "backups", "backup_create", "backup", "", "创建备份", "invalid_request", "创建备份确认密码字段类型无效")
			s.writeBackupError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		if !encrypt && passphrase != "" {
			s.recordRejectedSyncAudit(r, identity, "backups", "backup_create", "backup", "", "创建备份", "validation_error", "未开启加密开关时不可提交备份密码")
			s.writeBackupError(w, r, http.StatusBadRequest, "validation_error", "未开启加密开关时不可提交备份密码")
			return
		}
		if encrypt {
			if strings.TrimSpace(passphrase) == "" {
				s.recordRejectedSyncAudit(r, identity, "backups", "backup_create", "backup", "", "创建备份", "validation_error", "开启加密备份缺少非空密码")
				s.writeBackupError(w, r, http.StatusBadRequest, "validation_error", "开启加密备份时必须填写非空备份密码")
				return
			}
			if hasConfirm && passphrase != confirmPass {
				s.recordRejectedSyncAudit(r, identity, "backups", "backup_create", "backup", "", "创建备份", "validation_error", "两次输入的备份密码不一致")
				s.writeBackupError(w, r, http.StatusBadRequest, "validation_error", "两次输入的备份密码不一致")
				return
			}
		}
		auditSess, auditOK := s.beginStrictSyncAudit(w, r, identity, ops.SyncOperationInput{
			Module:      "backups",
			Action:      "backup_create",
			TargetType:  "backup",
			TargetLabel: "创建逻辑备份",
			ScopeKind:   ops.ScopeKindGlobal,
			Scope: map[string]any{
				"include_images": includeImages,
				"encrypted":      encrypt,
				"mode":           "logic",
			},
			Summary: "正在创建 jovemage-v3 逻辑备份",
		})
		if !auditOK {
			return
		}
		summary, createErr := ctrl.Create(r.Context(), includeImages, passphrase)
		if createErr != nil {
			st, code := classifyBackupDomainErr("backup_create_failed", createErr)
			auditSess.Finalize(nil, r, ops.FinalizeSyncInput{
				Status:     st,
				ReasonCode: code,
				Summary:    "创建逻辑备份未完成",
			})
			s.writeBackupDomainError(w, r, "backup_create_failed", "逻辑备份创建失败，请稍后重试", createErr)
			return
		}
		auditSess.Finalize(w, r, ops.FinalizeSyncInput{
			Status:      ops.OpStatusSucceeded,
			TargetID:    summary.ID,
			TargetLabel: firstNonEmptyAuditStr(summary.FileName, summary.ID),
			Diff: map[string]any{
				"file_name":      summary.FileName,
				"size_bytes":     summary.SizeBytes,
				"include_images": summary.IncludeImages,
				"encrypted":      summary.Encrypted,
				"format_version": summary.FormatVersion,
			},
			Summary: fmt.Sprintf("创建逻辑备份 %s（encrypted=%v, include_images=%v）", summary.FileName, summary.Encrypted, summary.IncludeImages),
		})
		resp := map[string]any{
			"ok":             true,
			"format_version": backup.LogicFormatVersion,
			"item":           summary,
		}
		if opID := auditSess.OperationID(); opID != "" {
			resp["operation_id"] = opID
		}
		protocol.WriteJSONFor(w, r.Method, http.StatusOK, resp)
		return
	}

	backupDir := s.effectiveBackupDir()
	if backupDir == "" {
		if s.domainNotReady(storage.DomainBackup) {
			s.writeBusinessStorageNotReady(w, r, storage.DomainBackup)
			return
		}
		s.writeBackupError(w, r, http.StatusServiceUnavailable, "backup_not_configured", "备份目录未配置")
		return
	}
	dataDir := s.effectiveDataDir()
	configPath := s.effectiveConfigPath()
	if dataDir == "" && configPath == "" {
		s.writeBackupError(w, r, http.StatusServiceUnavailable, "backup_not_configured", "备份源数据目录与配置路径未配置")
		return
	}
	auditSess, auditOK := s.beginStrictSyncAudit(w, r, identity, ops.SyncOperationInput{
		Module:      "backups",
		Action:      "backup_create",
		TargetType:  "backup",
		TargetLabel: "创建实例备份",
		ScopeKind:   ops.ScopeKindGlobal,
		Summary:     "正在创建同版本备份归档",
	})
	if !auditOK {
		return
	}
	summary, err := backup.Create(r.Context(), backup.CreateOptions{
		BackupDir:   backupDir,
		DataDir:     dataDir,
		ConfigPath:  configPath,
		AppVersion:  s.version(),
		Coordinator: s.SnapshotCoordinator,
	})
	if err != nil {
		st, code := classifyBackupDomainErr("backup_create_failed", err)
		auditSess.Finalize(nil, r, ops.FinalizeSyncInput{
			Status:     st,
			ReasonCode: code,
			Summary:    "创建备份未完成",
		})
		s.writeBackupDomainError(w, r, "backup_create_failed", "备份创建失败，请稍后重试", err)
		return
	}
	auditSess.Finalize(w, r, ops.FinalizeSyncInput{
		Status:      ops.OpStatusSucceeded,
		TargetID:    summary.ID,
		TargetLabel: firstNonEmptyAuditStr(summary.FileName, summary.ID),
		Diff: map[string]any{
			"file_name":  summary.FileName,
			"size_bytes": summary.SizeBytes,
		},
		Summary: "已创建备份归档 " + firstNonEmptyAuditStr(summary.FileName, summary.ID),
	})
	resp := map[string]any{
		"ok":   true,
		"item": summary,
	}
	if opID := auditSess.OperationID(); opID != "" {
		resp["operation_id"] = opID
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, resp)
}

// handleAPIBackupDownload 处理 GET|HEAD /api/backups/:id/download：
// 严格校验管理员会话 Cookie，禁止从静态目录直接暴露敏感归档，流式下载并附加 no-store 安全头。
// 仅对 GET 实际数据传输记 backups.backup_download 审计（不含 HEAD），且严格只证实服务端传输结果。
func (s *Server) handleAPIBackupDownload(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	identity, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	ctrl := s.logicBackup()
	if ctrl == nil {
		if s.domainNotReady(storage.DomainBackup) {
			s.writeBusinessStorageNotReady(w, r, storage.DomainBackup)
			return
		}
		s.writeBackupError(w, r, http.StatusServiceUnavailable, "backup_not_configured", "逻辑备份服务未配置")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	fullPath, fileName, err := ctrl.ResolveDownloadPath(id)
	if err != nil {
		if r.Method == http.MethodGet {
			if errors.Is(err, os.ErrNotExist) {
				s.recordRejectedSyncAudit(r, identity, "backups", "backup_download", "backup", id, id, "backup_not_found", "下载备份归档不存在")
			} else {
				st, code := classifyBackupDomainErr("backup_download_failed", err)
				summary := "下载备份归档失败"
				if st == ops.OpStatusRejected {
					summary = "下载备份归档参数无效"
				}
				s.recordSyncOutcomeAudit(r, identity, "backups", "backup_download", "backup", id, id, st, code, summary)
			}
		}
		if errors.Is(err, os.ErrNotExist) {
			s.writeBackupError(w, r, http.StatusNotFound, "backup_not_found", "指定的备份文件不存在")
			return
		}
		s.writeBackupDomainError(w, r, "backup_download_failed", "读取备份文件失败", err)
		return
	}
	f, err := os.Open(fullPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if r.Method == http.MethodGet {
				s.recordRejectedSyncAudit(r, identity, "backups", "backup_download", "backup", id, fileName, "backup_not_found", "指定的备份归档不存在")
			}
			s.writeBackupError(w, r, http.StatusNotFound, "backup_not_found", "指定的备份文件不存在")
			return
		}
		if r.Method == http.MethodGet {
			s.recordSyncOutcomeAudit(r, identity, "backups", "backup_download", "backup", id, fileName, ops.OpStatusFailed, "backup_download_failed", "打开备份归档发生 I/O 错误")
		}
		s.writeBackupError(w, r, http.StatusInternalServerError, "backup_download_failed", "打开备份文件失败")
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if r.Method == http.MethodGet {
				s.recordRejectedSyncAudit(r, identity, "backups", "backup_download", "backup", id, fileName, "backup_not_found", "指定的备份归档不存在")
			}
			s.writeBackupError(w, r, http.StatusNotFound, "backup_not_found", "指定的备份文件不存在")
			return
		}
		if r.Method == http.MethodGet {
			s.recordSyncOutcomeAudit(r, identity, "backups", "backup_download", "backup", id, fileName, ops.OpStatusFailed, "backup_download_failed", "读取备份归档元信息发生 I/O 错误")
		}
		s.writeBackupError(w, r, http.StatusInternalServerError, "backup_download_failed", "打开备份文件失败")
		return
	}
	if !info.Mode().IsRegular() {
		if r.Method == http.MethodGet {
			s.recordRejectedSyncAudit(r, identity, "backups", "backup_download", "backup", id, fileName, "backup_not_found", "指定的备份归档不是常规文件")
		}
		s.writeBackupError(w, r, http.StatusNotFound, "backup_not_found", "指定的备份文件不存在")
		return
	}

	var auditSess *syncAuditSession
	if r.Method == http.MethodGet {
		var auditOK bool
		auditSess, auditOK = s.beginStrictSyncAudit(w, r, identity, ops.SyncOperationInput{
			Module:      "backups",
			Action:      "backup_download",
			TargetType:  "backup",
			TargetID:    id,
			TargetLabel: fileName,
			ScopeKind:   ops.ScopeKindSingle,
			Scope: map[string]any{
				"file_name":       fileName,
				"file_size_bytes": info.Size(),
			},
			Summary: "开始传输备份归档 " + fileName,
		})
		if !auditOK {
			return
		}
	}

	contentType := "application/octet-stream"
	if strings.HasSuffix(strings.ToLower(fileName), ".zip") {
		contentType = "application/zip"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": fileName}))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")

	if r.Method == http.MethodHead {
		http.ServeContent(w, r, fileName, info.ModTime(), f)
		return
	}

	cw := &auditCountingResponseWriter{ResponseWriter: w}
	http.ServeContent(cw, r, fileName, info.ModTime(), f)

	httpStatus := cw.statusCode
	if httpStatus == 0 {
		httpStatus = http.StatusOK
	}
	complete := cw.writeErr == nil && ((httpStatus == http.StatusOK && cw.bytesSent == info.Size()) || httpStatus == http.StatusNotModified)
	finStatus := ops.OpStatusSucceeded
	finReason := ""
	switch {
	case cw.writeErr != nil:
		if cw.bytesSent > 0 {
			finStatus = ops.OpStatusPartial
		} else {
			finStatus = ops.OpStatusFailed
		}
		finReason = "transfer_interrupted"
	case httpStatus >= 400:
		finStatus = ops.OpStatusRejected
		finReason = fmt.Sprintf("http_%d", httpStatus)
	case httpStatus == http.StatusPartialContent:
		finStatus = ops.OpStatusSucceeded
		finReason = "range_transfer"
	case httpStatus == http.StatusOK && cw.bytesSent != info.Size():
		finStatus = ops.OpStatusPartial
		finReason = "transfer_incomplete"
	}
	auditSess.Finalize(nil, r, ops.FinalizeSyncInput{
		Status:     finStatus,
		ReasonCode: finReason,
		Diff: map[string]any{
			"file_name":                fileName,
			"file_size_bytes":          info.Size(),
			"bytes_sent":               cw.bytesSent,
			"http_status":              httpStatus,
			"server_transfer_complete": complete,
			"verification_scope":       "server_transfer_only",
		},
		Summary: fmt.Sprintf("备份归档服务端传输结束 %s（发送 %d / %d 字节，HTTP %d）", fileName, cw.bytesSent, info.Size(), httpStatus),
	})
}

// handleAPIBackupUpload 处理 POST /api/backups/upload：
// 独立有界流式接收 multipart/form-data 中的 file 字段并保存至私有备份目录（0600），绝不整包缓冲到内存。
func (s *Server) handleAPIBackupUpload(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	identity, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	ctrl := s.logicBackup()
	if ctrl == nil {
		if s.domainNotReady(storage.DomainBackup) {
			s.writeBusinessStorageNotReady(w, r, storage.DomainBackup)
			return
		}
		s.writeBackupError(w, r, http.StatusServiceUnavailable, "backup_not_configured", "逻辑备份服务未配置")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxLogicBackupUploadBytes+1<<20)
	mr, err := r.MultipartReader()
	if err != nil {
		s.recordRejectedSyncAudit(r, identity, "backups", "backup_upload", "backup", "", "上传备份", "invalid_request", "上传备份表单格式错误")
		s.writeBackupError(w, r, http.StatusBadRequest, "invalid_request", "请使用 multipart/form-data 上传备份归档文件（字段名 file）")
		return
	}
	for {
		part, nextErr := mr.NextPart()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			var maxBytesErr *http.MaxBytesError
			if errors.As(nextErr, &maxBytesErr) {
				s.recordRejectedSyncAudit(r, identity, "backups", "backup_upload", "backup", "", "上传备份", "request_too_large", "上传备份超过允许大小上限")
				s.writeBackupError(w, r, http.StatusRequestEntityTooLarge, "request_too_large", "上传备份文件超过允许大小上限")
				return
			}
			s.recordRejectedSyncAudit(r, identity, "backups", "backup_upload", "backup", "", "上传备份", "invalid_request", "解析上传备份表单失败")
			s.writeBackupError(w, r, http.StatusBadRequest, "invalid_request", "解析上传表单失败")
			return
		}
		if part.FormName() != "file" {
			_ = part.Close()
			continue
		}
		origName := strings.TrimSpace(part.FileName())
		auditSess, auditOK := s.beginStrictSyncAudit(w, r, identity, ops.SyncOperationInput{
			Module:      "backups",
			Action:      "backup_upload",
			TargetType:  "backup",
			TargetLabel: firstNonEmptyAuditStr(origName, "上传备份归档"),
			ScopeKind:   ops.ScopeKindSingle,
			Summary:     "正在上传逻辑备份归档 " + firstNonEmptyAuditStr(origName, "backup"),
		})
		if !auditOK {
			_ = part.Close()
			return
		}
		summary, saveErr := ctrl.SaveUploaded(r.Context(), part, origName, maxLogicBackupUploadBytes)
		_ = part.Close()
		if saveErr != nil {
			var maxBytesErr *http.MaxBytesError
			if errors.As(saveErr, &maxBytesErr) {
				auditSess.Finalize(nil, r, ops.FinalizeSyncInput{
					Status:     ops.OpStatusRejected,
					ReasonCode: "request_too_large",
					Summary:    "上传备份文件超过允许大小上限",
				})
				s.writeBackupError(w, r, http.StatusRequestEntityTooLarge, "request_too_large", "上传备份文件超过允许大小上限")
				return
			}
			st, code := classifyBackupDomainErr("backup_upload_failed", saveErr)
			auditSess.Finalize(nil, r, ops.FinalizeSyncInput{
				Status:     st,
				ReasonCode: code,
				Summary:    "上传备份保存未完成",
			})
			s.writeBackupDomainError(w, r, "backup_upload_failed", "上传备份保存失败，请确认文件为合法的 jovemage-v3 归档", saveErr)
			return
		}
		auditSess.Finalize(w, r, ops.FinalizeSyncInput{
			Status:      ops.OpStatusSucceeded,
			TargetID:    summary.ID,
			TargetLabel: firstNonEmptyAuditStr(summary.FileName, summary.ID),
			Diff: map[string]any{
				"file_name":  summary.FileName,
				"size_bytes": summary.SizeBytes,
				"encrypted":  summary.Encrypted,
				"sha256":     summary.SHA256,
			},
			Summary: "已上传逻辑备份归档 " + firstNonEmptyAuditStr(summary.FileName, summary.ID),
		})
		resp := map[string]any{
			"ok":   true,
			"item": summary,
		}
		if opID := auditSess.OperationID(); opID != "" {
			resp["operation_id"] = opID
		}
		protocol.WriteJSONFor(w, r.Method, http.StatusOK, resp)
		return
	}
	s.recordRejectedSyncAudit(r, identity, "backups", "backup_upload", "backup", "", "上传备份", "invalid_request", "上传备份缺少 file 字段")
	s.writeBackupError(w, r, http.StatusBadRequest, "invalid_request", "缺少备份文件字段 file")
}

// handleAPIBackupInspect 处理 POST /api/backups/inspect：
// 在隔离暂存区执行解密（若加密）、格式/版本/SHA-256 与配置白名单校验，返回脱敏预检摘要与风险提示。
func (s *Server) handleAPIBackupInspect(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	identity, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	raw, parseErr := readOptionalBackupJSONObject(r)
	if parseErr != nil {
		s.recordRejectedSyncAudit(r, identity, "backups", "backup_inspect", "backup", "", "备份预检", "invalid_request", "备份预检请求格式错误")
		s.writeBackupParseError(w, r, parseErr)
		return
	}
	ctrl := s.logicBackup()
	if ctrl == nil {
		if s.domainNotReady(storage.DomainBackup) {
			s.writeBusinessStorageNotReady(w, r, storage.DomainBackup)
			return
		}
		s.writeBackupError(w, r, http.StatusServiceUnavailable, "backup_not_configured", "逻辑备份服务未配置")
		return
	}
	idOrFile, passphrase, err := extractLogicBackupIdentifierAndPassphrase(raw)
	if err != nil {
		s.recordRejectedSyncAudit(r, identity, "backups", "backup_inspect", "backup", "", "备份预检", "invalid_request", "备份预检参数无效")
		s.writeBackupError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	auditSess, auditOK := s.beginStrictSyncAudit(w, r, identity, ops.SyncOperationInput{
		Module:      "backups",
		Action:      "backup_inspect",
		TargetType:  "backup",
		TargetID:    idOrFile,
		TargetLabel: idOrFile,
		ScopeKind:   ops.ScopeKindSingle,
		Summary:     "正在预检备份归档 " + idOrFile,
	})
	if !auditOK {
		return
	}
	preview, inspectErr := ctrl.Inspect(r.Context(), idOrFile, passphrase)
	if inspectErr != nil {
		if errors.Is(inspectErr, os.ErrNotExist) {
			auditSess.Finalize(nil, r, ops.FinalizeSyncInput{
				Status:     ops.OpStatusRejected,
				ReasonCode: "backup_not_found",
				Summary:    "备份预检未找到指定归档 " + idOrFile,
			})
			s.writeBackupError(w, r, http.StatusNotFound, "backup_not_found", "指定的备份不存在")
			return
		}
		st, code := classifyBackupDomainErr("backup_inspect_failed", inspectErr)
		auditSess.Finalize(nil, r, ops.FinalizeSyncInput{
			Status:     st,
			ReasonCode: code,
			Summary:    "备份预检未通过 " + idOrFile,
		})
		s.writeBackupDomainError(w, r, "backup_inspect_failed", "备份预检失败，请确认归档完整性或密码", inspectErr)
		return
	}
	auditSess.Finalize(w, r, ops.FinalizeSyncInput{
		Status: ops.OpStatusSucceeded,
		Diff: map[string]any{
			"archive_sha256":  preview.ArchiveSHA256,
			"target_is_blank": preview.TargetIsBlank,
			"encrypted":       preview.Encrypted,
			"warning_count":   len(preview.Warnings),
		},
		Summary: "备份预检完成 " + idOrFile,
	})
	resp := map[string]any{
		"ok":                 true,
		"archive_sha256":     preview.ArchiveSHA256,
		"target_instance_id": preview.TargetInstanceID,
		"target_is_blank":    preview.TargetIsBlank,
		"encrypted":          preview.Encrypted,
		"manifest":           preview.Manifest,
		"warnings":           preview.Warnings,
		"impact_summary":     preview.ImpactSummary,
		"preview":            preview,
	}
	if opID := auditSess.OperationID(); opID != "" {
		resp["operation_id"] = opID
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, resp)
}

type parsedBackupRestoreInput struct {
	ID               string
	FileName         string
	TargetDataDir    string
	TargetConfigPath string
}

// handleAPIBackupRestore 处理 POST /api/backups/restore。
func (s *Server) handleAPIBackupRestore(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	identity, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	raw, parseErr := readOptionalBackupJSONObject(r)
	if parseErr != nil {
		s.recordRejectedSyncAudit(r, identity, "backups", "backup_restore", "backup", "", "备份恢复", "invalid_request", "备份恢复请求格式错误")
		s.writeBackupParseError(w, r, parseErr)
		return
	}
	if ctrl := s.logicBackup(); ctrl != nil {
		idOrFile, passphrase, fieldErr := extractLogicBackupIdentifierAndPassphrase(raw)
		if fieldErr != nil {
			s.recordRejectedSyncAudit(r, identity, "backups", "backup_restore", "backup", "", "备份恢复", "invalid_request", "备份恢复参数无效")
			s.writeBackupError(w, r, http.StatusBadRequest, "invalid_request", fieldErr.Error())
			return
		}
		confirmOverwrite, err := strictBoolField(raw, "confirm_overwrite", false)
		if err != nil {
			s.recordRejectedSyncAudit(r, identity, "backups", "backup_restore", "backup", idOrFile, idOrFile, "invalid_request", "备份恢复参数无效")
			s.writeBackupError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		expectedSHA, err := strictStringField(raw, "expected_archive_sha256")
		if err != nil {
			s.recordRejectedSyncAudit(r, identity, "backups", "backup_restore", "backup", idOrFile, idOrFile, "invalid_request", "备份恢复参数无效")
			s.writeBackupError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		expectedInstanceID, err := strictStringField(raw, "expected_instance_id")
		if err != nil {
			s.recordRejectedSyncAudit(r, identity, "backups", "backup_restore", "backup", idOrFile, idOrFile, "invalid_request", "备份恢复参数无效")
			s.writeBackupError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		auditSess, auditOK := s.beginStrictSyncAudit(w, r, identity, ops.SyncOperationInput{
			Module:      "backups",
			Action:      "backup_restore",
			TargetType:  "backup",
			TargetID:    idOrFile,
			TargetLabel: idOrFile,
			ScopeKind:   ops.ScopeKindGlobal,
			Scope: map[string]any{
				"confirm_overwrite":       confirmOverwrite,
				"expected_archive_sha256": expectedSHA,
				"expected_instance_id":    expectedInstanceID,
			},
			Summary: "正在执行逻辑备份恢复 " + idOrFile,
		})
		if !auditOK {
			return
		}
		restoreCtx := ops.WithExcludeInterruptOpID(r.Context(), auditSess.OperationID())
		res, restoreErr := ctrl.Restore(restoreCtx, LogicRestoreRequest{
			IDOrFileName:          idOrFile,
			Passphrase:            passphrase,
			ConfirmOverwrite:      confirmOverwrite,
			ExpectedArchiveSHA256: expectedSHA,
			ExpectedInstanceID:    expectedInstanceID,
		})
		if restoreErr != nil {
			if errors.Is(restoreErr, os.ErrNotExist) {
				auditSess.FinalizeAndLinkOnGenerationChange(w, r, ops.FinalizeSyncInput{
					Status:     ops.OpStatusRejected,
					ReasonCode: "backup_not_found",
					Summary:    "备份恢复未找到指定归档 " + idOrFile,
				})
				s.writeBackupError(w, r, http.StatusNotFound, "backup_not_found", "指定的备份不存在")
				return
			}
			st, code := classifyBackupDomainErr("backup_restore_failed", restoreErr)
			auditSess.FinalizeAndLinkOnGenerationChange(w, r, ops.FinalizeSyncInput{
				Status:     st,
				ReasonCode: code,
				Summary:    "逻辑备份恢复未成功完成 " + idOrFile,
			})
			s.writeBackupDomainError(w, r, "backup_restore_failed", "备份恢复失败，请检查状态后重试", restoreErr)
			return
		}
		linkedOpID := auditSess.FinalizeAndLinkOnGenerationChange(w, r, ops.FinalizeSyncInput{
			Status:      ops.OpStatusSucceeded,
			TargetID:    firstNonEmptyAuditStr(res.BackupID, idOrFile),
			TargetLabel: idOrFile,
			Diff: map[string]any{
				"mode":                   res.Mode,
				"include_images":         res.IncludeImages,
				"encrypted":              res.Encrypted,
				"source_backend":         res.SourceBackend,
				"target_backend":         res.TargetBackend,
				"was_blank_target":       res.WasBlankTarget,
				"archive_sha256":         res.ArchiveSHA256,
				"safety_snapshot_id":     res.SafetySnapshotID,
				"local_images_available": res.LocalImagesAvailable,
				"local_images_missing":   res.LocalImagesMissing,
			},
			Summary: fmt.Sprintf("逻辑备份恢复完成 %s（mode=%s）", firstNonEmptyAuditStr(res.BackupID, idOrFile), res.Mode),
		})
		resp := map[string]any{
			"ok":                     true,
			"backup_id":              res.BackupID,
			"format_version":         res.FormatVersion,
			"created_at":             res.CreatedAt,
			"app_version":            res.AppVersion,
			"mode":                   res.Mode,
			"include_images":         res.IncludeImages,
			"encrypted":              res.Encrypted,
			"source_backend":         res.SourceBackend,
			"target_backend":         res.TargetBackend,
			"target_instance_id":     res.TargetInstanceID,
			"was_blank_target":       res.WasBlankTarget,
			"archive_sha256":         res.ArchiveSHA256,
			"safety_snapshot_id":     res.SafetySnapshotID,
			"safety_snapshot_file":   res.SafetySnapshotFile,
			"restored_counts":        res.RestoredCounts,
			"local_images_available": res.LocalImagesAvailable,
			"local_images_missing":   res.LocalImagesMissing,
			"result":                 res,
		}
		if linkedOpID != "" {
			resp["operation_id"] = linkedOpID
		}
		protocol.WriteJSONFor(w, r.Method, http.StatusOK, resp)
		return
	}

	backupDir := s.effectiveBackupDir()
	if backupDir == "" {
		if s.domainNotReady(storage.DomainBackup) {
			s.writeBusinessStorageNotReady(w, r, storage.DomainBackup)
			return
		}
		s.writeBackupError(w, r, http.StatusServiceUnavailable, "backup_not_configured", "备份目录未配置")
		return
	}
	input, fieldErr := extractBackupRestoreFields(raw)
	if fieldErr != nil {
		s.recordRejectedSyncAudit(r, identity, "backups", "backup_restore", "backup", "", "备份恢复", "invalid_request", "备份恢复参数无效")
		s.writeBackupError(w, r, http.StatusBadRequest, "invalid_request", fieldErr.Error())
		return
	}
	archivePath, status, code, msg := resolveBackupArchiveInDir(backupDir, input.ID, input.FileName)
	if status != 0 {
		s.recordRejectedSyncAudit(r, identity, "backups", "backup_restore", "backup", firstNonEmptyAuditStr(input.ID, input.FileName), firstNonEmptyAuditStr(input.FileName, input.ID), code, msg)
		s.writeBackupError(w, r, status, code, msg)
		return
	}

	targetDataDir := input.TargetDataDir
	targetConfigPath := input.TargetConfigPath
	if targetConfigPath == "" {
		targetConfigPath = filepath.Join(targetDataDir, "config.json")
	}
	if conflictMsg := s.checkRestoreTargetProtection(backupDir, targetDataDir, targetConfigPath); conflictMsg != "" {
		s.recordRejectedSyncAudit(r, identity, "backups", "backup_restore", "backup", firstNonEmptyAuditStr(input.ID, input.FileName), firstNonEmptyAuditStr(input.FileName, input.ID), "target_in_use", conflictMsg)
		s.writeBackupError(w, r, http.StatusConflict, "target_in_use", conflictMsg)
		return
	}

	auditSess, auditOK := s.beginStrictSyncAudit(w, r, identity, ops.SyncOperationInput{
		Module:      "backups",
		Action:      "backup_restore",
		TargetType:  "backup",
		TargetID:    firstNonEmptyAuditStr(input.ID, input.FileName),
		TargetLabel: firstNonEmptyAuditStr(input.FileName, input.ID),
		ScopeKind:   ops.ScopeKindGlobal,
		Summary:     "正在执行备份恢复 " + firstNonEmptyAuditStr(input.FileName, input.ID),
	})
	if !auditOK {
		return
	}

	res, err := backup.Restore(r.Context(), backup.RestoreOptions{
		ArchivePath:      archivePath,
		TargetDataDir:    targetDataDir,
		TargetConfigPath: targetConfigPath,
	})
	if err != nil {
		st, errCode := classifyBackupDomainErr("backup_restore_failed", err)
		auditSess.Finalize(nil, r, ops.FinalizeSyncInput{
			Status:     st,
			ReasonCode: errCode,
			Summary:    "备份恢复未完成",
		})
		s.writeBackupDomainError(w, r, "backup_restore_failed", "备份恢复失败，请稍后重试", err)
		return
	}
	auditSess.Finalize(w, r, ops.FinalizeSyncInput{
		Status:      ops.OpStatusSucceeded,
		TargetID:    res.BackupID,
		TargetLabel: firstNonEmptyAuditStr(input.FileName, res.BackupID),
		Diff: map[string]any{
			"format_version": res.FormatVersion,
			"domains":        res.Domains,
		},
		Summary: "备份恢复完成 " + res.BackupID,
	})
	resp := map[string]any{
		"ok":             true,
		"backup_id":      res.BackupID,
		"format_version": res.FormatVersion,
		"created_at":     res.CreatedAt,
		"app_version":    res.AppVersion,
		"restored_files": res.RestoredFiles,
		"domains":        res.Domains,
		"result":         res,
	}
	if opID := auditSess.OperationID(); opID != "" {
		resp["operation_id"] = opID
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, resp)
}

func classifyBackupDomainErr(fallbackCode string, err error) (status, code string) {
	switch {
	case errors.Is(err, backup.ErrPasswordRequired):
		return ops.OpStatusRejected, "password_required"
	case errors.Is(err, backup.ErrInvalidPassword):
		return ops.OpStatusRejected, "invalid_password"
	case errors.Is(err, backup.ErrConfirmationMismatch):
		return ops.OpStatusRejected, "confirmation_mismatch"
	case errors.Is(err, backup.ErrRestoreInProgress):
		return ops.OpStatusRejected, "restore_in_progress"
	case errors.Is(err, backup.ErrDrainTimeout):
		return ops.OpStatusFailed, "drain_timeout"
	case errors.Is(err, backup.ErrSafetySnapshotFailed):
		return ops.OpStatusFailed, "safety_snapshot_failed"
	case errors.Is(err, backup.ErrRollbackFailed):
		return ops.OpStatusFailed, "rollback_failed"
	case errors.Is(err, backup.ErrIncompatibleFormat):
		return ops.OpStatusRejected, "incompatible_format"
	case errors.Is(err, backup.ErrIntegrityCheck):
		return ops.OpStatusRejected, "integrity_check_failed"
	case errors.Is(err, backup.ErrArchiveSecurity):
		return ops.OpStatusRejected, "archive_security_violation"
	case errors.Is(err, backup.ErrTargetNotEmpty):
		return ops.OpStatusRejected, "target_not_empty"
	case errors.Is(err, backup.ErrLegacySource):
		return ops.OpStatusRejected, "legacy_source_rejected"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return ops.OpStatusFailed, "cancelled"
	default:
		return ops.OpStatusFailed, fallbackCode
	}
}

func extractLogicBackupIdentifierAndPassphrase(raw map[string]any) (idOrFile string, passphrase string, err error) {
	id, err := strictStringField(raw, "id")
	if err != nil {
		return "", "", err
	}
	backupID, err := strictStringField(raw, "backup_id")
	if err != nil {
		return "", "", err
	}
	if id != "" && backupID != "" && id != backupID {
		return "", "", errors.New("id 与 backup_id 不一致")
	}
	if id == "" {
		id = backupID
	}
	fileName, err := strictStringField(raw, "file_name")
	if err != nil {
		return "", "", err
	}
	idOrFile = fileName
	if idOrFile == "" {
		idOrFile = id
	}
	if idOrFile == "" {
		return "", "", errors.New("id 或 file_name 不能为空")
	}
	passphrase, err = strictRawPasswordField(raw, "passphrase")
	if err != nil {
		return "", "", err
	}
	return idOrFile, passphrase, nil
}

// strictRawPasswordField 保留密码原始字符（不 TrimSpace），缺失或 null 返回 ""。
func strictRawPasswordField(raw map[string]any, field string) (string, error) {
	v, _, err := strictOptionalRawPasswordField(raw, field)
	return v, err
}

func strictOptionalRawPasswordField(raw map[string]any, field string) (string, bool, error) {
	val, exists := raw[field]
	if !exists || val == nil {
		return "", false, nil
	}
	text, ok := val.(string)
	if !ok {
		return "", false, fmt.Errorf("%s 必须是字符串", field)
	}
	return text, true, nil
}

func (s *Server) effectiveBackupDir() string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(s.BackupDir)
}

func (s *Server) effectiveDataDir() string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(s.DataDir)
}

func (s *Server) effectiveConfigPath() string {
	if s == nil {
		return ""
	}
	if p := strings.TrimSpace(s.configPath()); p != "" {
		return p
	}
	if cfg := s.config(); cfg != nil {
		return strings.TrimSpace(cfg.Path())
	}
	return ""
}

func readOptionalBackupJSONObject(r *http.Request) (map[string]any, error) {
	if r == nil || r.Body == nil {
		return map[string]any{}, nil
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, backupBodyLimit+1))
	if err != nil {
		return nil, errors.New("读取请求体失败")
	}
	if len(body) > backupBodyLimit {
		return nil, errBackupBodyTooLarge
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return map[string]any{}, nil
	}
	var raw map[string]any
	if err := jsonio.Unmarshal(body, &raw); err != nil || raw == nil {
		return nil, errors.New("请求体必须是合法的 JSON 对象")
	}
	return raw, nil
}

func extractBackupRestoreFields(raw map[string]any) (parsedBackupRestoreInput, error) {
	var out parsedBackupRestoreInput
	if len(raw) == 0 {
		return out, errors.New("请求体不能为空")
	}
	id, err := strictStringField(raw, "id")
	if err != nil {
		return out, err
	}
	backupID, err := strictStringField(raw, "backup_id")
	if err != nil {
		return out, err
	}
	if id != "" && backupID != "" && id != backupID {
		return out, errors.New("id 与 backup_id 不一致")
	}
	if id == "" {
		id = backupID
	}
	fileName, err := strictStringField(raw, "file_name")
	if err != nil {
		return out, err
	}
	if id == "" && fileName == "" {
		return out, errors.New("id 或 file_name 不能为空")
	}
	targetDataDir, err := strictStringField(raw, "target_data_dir")
	if err != nil {
		return out, err
	}
	if targetDataDir == "" || strings.ContainsRune(targetDataDir, 0) {
		return out, errors.New("target_data_dir 不能为空")
	}
	targetConfigPath, err := strictStringField(raw, "target_config_path")
	if err != nil {
		return out, err
	}
	if strings.ContainsRune(targetConfigPath, 0) {
		return out, errors.New("target_config_path 非法")
	}
	out.ID = id
	out.FileName = fileName
	out.TargetDataDir = targetDataDir
	out.TargetConfigPath = targetConfigPath
	return out, nil
}

// resolveBackupArchiveInDir 严格在 backupDir 直接子级内解析并校验备份归档路径，
// 拒绝任何路径穿越、绝对路径、子目录、非 .zip 文件或符号链接。
func resolveBackupArchiveInDir(backupDir, id, fileName string) (archivePath string, status int, code, message string) {
	if fileName != "" {
		if !isSafeBackupArchiveName(fileName) {
			return "", http.StatusBadRequest, "archive_security_violation", "备份文件名不合法或包含非法路径字符"
		}
		if id != "" {
			if !isSafeBackupIdentifier(id) {
				return "", http.StatusBadRequest, "archive_security_violation", "备份标识不合法或包含非法路径字符"
			}
			stem := strings.TrimSuffix(fileName, filepath.Ext(fileName))
			if id != stem && id != fileName {
				// 允许通过 manifest.backup_id 与实际文件名核对，否则拒绝混指。
				matched := false
				if items, err := backup.List(backupDir); err == nil {
					for _, item := range items {
						if item.FileName == fileName && item.ID == id {
							matched = true
							break
						}
					}
				}
				if !matched {
					return "", http.StatusBadRequest, "invalid_request", "id 与 file_name 不匹配"
				}
			}
		}
	} else {
		if !isSafeBackupIdentifier(id) {
			return "", http.StatusBadRequest, "archive_security_violation", "备份标识不合法或包含非法路径字符"
		}
		if strings.HasSuffix(strings.ToLower(id), ".zip") {
			if !isSafeBackupArchiveName(id) {
				return "", http.StatusBadRequest, "archive_security_violation", "备份文件名不合法"
			}
			fileName = id
		} else {
			directName := id + ".zip"
			if isSafeBackupArchiveName(directName) {
				if _, statErr := os.Lstat(filepath.Join(backupDir, directName)); statErr == nil {
					fileName = directName
				}
			}
			if fileName == "" {
				if items, err := backup.List(backupDir); err == nil {
					for _, item := range items {
						if item.ID == id && isSafeBackupArchiveName(item.FileName) {
							fileName = item.FileName
							break
						}
					}
				}
			}
			if fileName == "" {
				fileName = directName
			}
		}
	}

	candidate := filepath.Join(backupDir, fileName)
	if !isDirectChildOfDir(backupDir, candidate) {
		return "", http.StatusBadRequest, "archive_security_violation", "备份归档路径越界"
	}
	info, err := os.Lstat(candidate)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", http.StatusNotFound, "backup_not_found", "指定的备份不存在"
		}
		return "", http.StatusInternalServerError, "backup_restore_failed", "读取备份归档失败，请稍后重试"
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", http.StatusBadRequest, "archive_security_violation", "备份归档必须是普通文件"
	}
	return candidate, 0, "", ""
}

func isSafeBackupIdentifier(value string) bool {
	if value == "" || value == "." || value == ".." || strings.HasPrefix(value, ".") {
		return false
	}
	if strings.ContainsAny(value, `/\:`) || strings.ContainsRune(value, 0) || strings.Contains(value, "..") {
		return false
	}
	return filepath.Base(value) == value
}

func isSafeBackupArchiveName(fileName string) bool {
	if !isSafeBackupIdentifier(fileName) {
		return false
	}
	lower := strings.ToLower(fileName)
	return strings.HasSuffix(lower, ".zip") && len(fileName) > len(".zip")
}

func isDirectChildOfDir(dir, child string) bool {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	absChild, err := filepath.Abs(child)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(absDir, absChild)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return false
	}
	return !strings.Contains(rel, string(os.PathSeparator))
}

// checkRestoreTargetProtection 禁止恢复目标覆盖或侵入当前运行中的 DataDir、BackupDir 或 ConfigPath。
func (s *Server) checkRestoreTargetProtection(backupDir, targetDataDir, targetConfigPath string) string {
	activeDataDir := s.effectiveDataDir()
	if activeDataDir != "" && pathsOverlapOrEqual(targetDataDir, activeDataDir) {
		return "禁止恢复到当前运行的数据目录或其关联路径"
	}
	if backupDir != "" && pathsOverlapOrEqual(targetDataDir, backupDir) {
		return "禁止恢复到备份目录或其关联路径"
	}
	activeConfig := s.effectiveConfigPath()
	if activeConfig != "" {
		if pathsEqualNormalized(targetConfigPath, activeConfig) || pathIsWithin(activeConfig, targetDataDir) {
			return "禁止覆盖当前运行的配置文件"
		}
	}
	if activeDataDir != "" && targetConfigPath != "" && pathIsWithin(targetConfigPath, activeDataDir) {
		return "禁止将恢复配置文件写入当前运行的数据目录"
	}
	if backupDir != "" && targetConfigPath != "" && pathIsWithin(targetConfigPath, backupDir) {
		return "禁止将恢复配置文件写入当前备份目录"
	}
	return ""
}

func canonicalComparePath(p string) (string, bool) {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return "", false
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", false
	}
	abs = resolveExistingAncestorSymlinks(abs)
	if runtime.GOOS == "windows" {
		abs = strings.ToLower(abs)
	}
	return abs, true
}

func resolveExistingAncestorSymlinks(abs string) string {
	curr := filepath.Clean(abs)
	var tail []string
	for {
		if resolved, err := filepath.EvalSymlinks(curr); err == nil {
			parts := append([]string{resolved}, tail...)
			return filepath.Clean(filepath.Join(parts...))
		}
		parent := filepath.Dir(curr)
		if parent == curr {
			return filepath.Clean(abs)
		}
		tail = append([]string{filepath.Base(curr)}, tail...)
		curr = parent
	}
}

func pathsEqualNormalized(a, b string) bool {
	ca, okA := canonicalComparePath(a)
	cb, okB := canonicalComparePath(b)
	return okA && okB && ca == cb
}

func pathIsWithin(target, dir string) bool {
	cTarget, okT := canonicalComparePath(target)
	cDir, okD := canonicalComparePath(dir)
	if !okT || !okD {
		return false
	}
	if cTarget == cDir {
		return true
	}
	rel, err := filepath.Rel(cDir, cTarget)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

func pathsOverlapOrEqual(a, b string) bool {
	return pathIsWithin(a, b) || pathIsWithin(b, a)
}

func (s *Server) writeBackupParseError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, errBackupBodyTooLarge) {
		s.writeBackupError(w, r, http.StatusRequestEntityTooLarge, "request_too_large", err.Error())
		return
	}
	s.writeBackupError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
}

func (s *Server) writeBackupDomainError(w http.ResponseWriter, r *http.Request, fallbackCode, fallbackMsg string, err error) {
	switch {
	case errors.Is(err, backup.ErrPasswordRequired):
		s.writeBackupError(w, r, http.StatusBadRequest, "password_required", "该备份已加密，请输入备份密码")
	case errors.Is(err, backup.ErrInvalidPassword):
		s.writeBackupError(w, r, http.StatusBadRequest, "invalid_password", "备份密码错误，无法解密归档")
	case errors.Is(err, backup.ErrConfirmationMismatch):
		s.writeBackupError(w, r, http.StatusConflict, "confirmation_mismatch", "覆盖确认参数与备份摘要或当前实例标识不匹配，请重新预检并确认")
	case errors.Is(err, backup.ErrRestoreInProgress):
		s.writeBackupError(w, r, http.StatusConflict, "restore_in_progress", "已有另一项备份恢复任务正在执行中，请勿并发操作")
	case errors.Is(err, backup.ErrDrainTimeout):
		s.writeBackupError(w, r, http.StatusServiceUnavailable, "drain_timeout", "等待在途生图任务或异步日志排空超时，已安全中止恢复且未修改原数据")
	case errors.Is(err, backup.ErrSafetySnapshotFailed):
		s.writeBackupError(w, r, http.StatusInternalServerError, "safety_snapshot_failed", "恢复前安全快照创建或校验失败，已安全中止恢复且未修改原数据")
	case errors.Is(err, backup.ErrRollbackFailed):
		s.logBackupFailure("backup_rollback_failed", err)
		s.writeBackupError(w, r, http.StatusInternalServerError, "rollback_failed", "恢复失败且自动回滚未能确认完整，系统已锁定维护模式，请使用安全快照恢复或人工介入")
	case errors.Is(err, backup.ErrIncompatibleFormat):
		s.writeBackupError(w, r, http.StatusBadRequest, "incompatible_format", "备份格式不兼容或非当前版本备份")
	case errors.Is(err, backup.ErrIntegrityCheck):
		s.writeBackupError(w, r, http.StatusBadRequest, "integrity_check_failed", "备份归档完整性或数据结构校验失败")
	case errors.Is(err, backup.ErrArchiveSecurity):
		s.writeBackupError(w, r, http.StatusBadRequest, "archive_security_violation", "备份归档违反安全限制")
	case errors.Is(err, backup.ErrTargetNotEmpty):
		s.writeBackupError(w, r, http.StatusConflict, "target_not_empty", "恢复目标数据目录非空或目标配置文件已存在")
	case errors.Is(err, backup.ErrLegacySource):
		s.writeBackupError(w, r, http.StatusConflict, "legacy_source_rejected", "源数据目录含旧版遗留文件，拒绝导出备份")
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		s.writeBackupError(w, r, http.StatusServiceUnavailable, "cancelled", "备份操作已取消")
	default:
		s.logBackupFailure(fallbackCode, err)
		s.writeBackupError(w, r, http.StatusInternalServerError, fallbackCode, fallbackMsg)
	}
}

func (s *Server) logBackupFailure(event string, err error) {
	if s == nil || s.Logger == nil || err == nil {
		return
	}
	s.Logger.Error(map[string]any{
		"event": event,
		"error": observability.RedactAuth(err.Error(), 500),
	})
}

func (s *Server) writeBackupError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	protocol.WriteJSONFor(w, r.Method, status, map[string]any{
		"detail": map[string]any{
			"error": message,
			"code":  code,
		},
	})
}
