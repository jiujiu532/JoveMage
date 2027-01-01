package httpapi

import (
	"errors"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/storage"
)

const (
	adminImageTasksDefaultPageSize = 20
	adminPendingDefaultPageSize    = 50
	adminImageTaskMaxIDLen         = 128
)

var (
	adminCSTZone = time.FixedZone("CST", 8*3600)

	errDuplicateQueryKey   = errors.New("duplicate query parameter")
	errInvalidQueryControl = errors.New("invalid query parameter characters")
	errInvalidQueryEscape  = errors.New("invalid query escape")
)

var imageTasksWatchedQueryKeys = map[string]struct{}{
	"channel":    {},
	"status":     {},
	"start_date": {},
	"end_date":   {},
	"task_id":    {},
	"page":       {},
	"page_size":  {},
}

var pendingVerificationsWatchedQueryKeys = map[string]struct{}{
	"channel":   {},
	"task_id":   {},
	"page":      {},
	"page_size": {},
}

func (s *Server) imageTaskReader() media.ImageTaskReader {
	if s == nil {
		return nil
	}
	s.runtimeMu.RLock()
	reader := s.ImageTasks
	s.runtimeMu.RUnlock()
	return reader
}

func (s *Server) imageService() *media.ImageService {
	if s == nil {
		return nil
	}
	s.runtimeMu.RLock()
	svc := s.ImageService
	s.runtimeMu.RUnlock()
	return svc
}

// handleAPIImageTasks 实现管理员只读图片任务列表接口（GET|HEAD /api/image-tasks）：
//   - 单管理员会话鉴权，Cache-Control: no-store；
//   - 严格校验 channel / status / start_date / end_date / task_id / page / page_size（禁重复键与非法字符，非法 400）；
//   - 仅查询可见 jm_image_tasks（绝不并入孤立 jm_dedup_facts），无 N+1、无本地文件读取、无上游请求；
//   - 域未就绪返回 503 business_storage_not_ready，底层查询故障返回脱敏 503。
func (s *Server) handleAPIImageTasks(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	if s.domainNotReady(storage.DomainImageTasks) {
		s.writeBusinessStorageNotReady(w, r, storage.DomainImageTasks)
		return
	}

	q, errCode, errMsg := parseImageTasksListQuery(r.URL)
	if errCode != "" {
		s.writeImageTasksError(w, r, http.StatusBadRequest, errCode, errMsg)
		return
	}

	reader := s.imageTaskReader()
	if isNilInterface(reader) {
		s.writeImageTasksError(w, r, http.StatusServiceUnavailable, "image_tasks_not_ready", "图片任务查询服务尚未装配")
		return
	}

	res, err := reader.ListImageTasks(r.Context(), q)
	if err != nil {
		s.writeImageTasksError(w, r, http.StatusServiceUnavailable, "image_tasks_read_failed", "图片任务查询失败，请检查数据库连接后重试")
		return
	}
	if res.Items == nil {
		res.Items = []media.ImageTaskListItem{}
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, res)
}

// handleAPIImageTaskByID 实现管理员只读图片任务详情接口（GET|HEAD /api/image-tasks/:id）：
//   - 单管理员会话鉴权，Cache-Control: no-store；
//   - 精确大小写匹配可见 jm_image_tasks（不存在返 404，非法 ID 返 400，故障返脱敏 503）；
//   - 返回严格脱敏的 item、artifacts、settlement、recovery 与已核验 related_logs。
func (s *Server) handleAPIImageTaskByID(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	if s.domainNotReady(storage.DomainImageTasks) {
		s.writeBusinessStorageNotReady(w, r, storage.DomainImageTasks)
		return
	}

	taskID, err := validateImageTaskIDParam(r.PathValue("id"), true)
	if err != nil {
		s.writeImageTasksError(w, r, http.StatusBadRequest, "invalid_task_id", "无效的 task_id 参数，仅允许 1~128 位字母、数字及 _ . : -")
		return
	}

	reader := s.imageTaskReader()
	if isNilInterface(reader) {
		s.writeImageTasksError(w, r, http.StatusServiceUnavailable, "image_tasks_not_ready", "图片任务查询服务尚未装配")
		return
	}

	detail, found, err := reader.GetImageTaskDetail(r.Context(), taskID, s.resolutionTokenSigner(), s.currentMaintenanceEpoch())
	if err != nil {
		s.writeImageTasksError(w, r, http.StatusServiceUnavailable, "image_tasks_read_failed", "图片任务详情查询失败，请检查数据库连接后重试")
		return
	}
	if !found {
		s.writeImageTasksError(w, r, http.StatusNotFound, "task_not_found", "未找到对应的图片任务记录")
		return
	}
	if detail.Artifacts == nil {
		detail.Artifacts = []media.ImageTaskArtifactView{}
	}
	if detail.RelatedLogs.Items == nil {
		detail.RelatedLogs.Items = []media.ImageTaskRelatedLogItem{}
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, detail)
}

func (s *Server) writeImageTasksError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	protocol.WriteJSONFor(w, r.Method, status, map[string]any{
		"detail": map[string]any{
			"error": message,
			"code":  code,
		},
	})
}

func parseImageTasksListQuery(rawURL *url.URL) (media.ImageTaskListQuery, string, string) {
	vals, badKey, err := parseStrictRawQuery(rawURL, imageTasksWatchedQueryKeys)
	if err != nil {
		if errors.Is(err, errDuplicateQueryKey) {
			return media.ImageTaskListQuery{}, "invalid_request", "查询参数 " + badKey + " 不允许重复提供"
		}
		return media.ImageTaskListQuery{}, "invalid_request", "查询参数格式或字符非法"
	}

	channel, chErr := parseOptionalAdminChannelFilter(rawURL)
	if chErr != nil {
		return media.ImageTaskListQuery{}, "invalid_channel", channelFilterErrorMessage(chErr)
	}

	status, stErr := parseImageTaskStatusFilter(vals["status"])
	if stErr != nil {
		return media.ImageTaskListQuery{}, "invalid_status", "无效的 status 参数，仅支持 all、submitting、pending_verification、result_saved、succeeded、failed"
	}

	startAtS, endExclusiveS, dateCode, dateMsg := parseAdminDateRangeCST(vals["start_date"], vals["end_date"])
	if dateCode != "" {
		return media.ImageTaskListQuery{}, dateCode, dateMsg
	}

	taskID, idErr := validateImageTaskIDParam(vals["task_id"], false)
	if idErr != nil {
		return media.ImageTaskListQuery{}, "invalid_task_id", "无效的 task_id 参数，仅允许长度不超过 128 位的字母、数字及 _ . : -"
	}

	pageSize, psErr := parseStrictAllowedPageSize(vals["page_size"], adminImageTasksDefaultPageSize)
	if psErr != nil {
		return media.ImageTaskListQuery{}, "invalid_page_size", "无效的 page_size 参数，仅支持 20、50、100、200、500"
	}

	page, pErr := parseStrictPositivePage(vals["page"], pageSize)
	if pErr != nil {
		return media.ImageTaskListQuery{}, "invalid_page", "无效的 page 参数，必须为正整数且未超出分页上限"
	}

	return media.ImageTaskListQuery{
		ChannelID:     channel,
		Status:        status,
		TaskID:        taskID,
		StartAtS:      startAtS,
		EndExclusiveS: endExclusiveS,
		Page:          page,
		PageSize:      pageSize,
	}, "", ""
}

func parsePendingVerificationsQuery(rawURL *url.URL) (media.PendingVerificationQuery, string, string) {
	vals, badKey, err := parseStrictRawQuery(rawURL, pendingVerificationsWatchedQueryKeys)
	if err != nil {
		if errors.Is(err, errDuplicateQueryKey) {
			return media.PendingVerificationQuery{}, "invalid_request", "查询参数 " + badKey + " 不允许重复提供"
		}
		return media.PendingVerificationQuery{}, "invalid_request", "查询参数格式或字符非法"
	}

	channel, chErr := parseOptionalAdminChannelFilter(rawURL)
	if chErr != nil {
		return media.PendingVerificationQuery{}, "invalid_channel", channelFilterErrorMessage(chErr)
	}

	taskID, idErr := validateImageTaskIDParam(vals["task_id"], false)
	if idErr != nil {
		return media.PendingVerificationQuery{}, "invalid_task_id", "无效的 task_id 参数，仅允许长度不超过 128 位的字母、数字及 _ . : -"
	}

	pageSize, psErr := parseStrictAllowedPageSize(vals["page_size"], adminPendingDefaultPageSize)
	if psErr != nil {
		return media.PendingVerificationQuery{}, "invalid_page_size", "无效的 page_size 参数，仅支持 20、50、100、200、500"
	}

	page, pErr := parseStrictPositivePage(vals["page"], pageSize)
	if pErr != nil {
		return media.PendingVerificationQuery{}, "invalid_page", "无效的 page 参数，必须为正整数且未超出分页上限"
	}

	return media.PendingVerificationQuery{
		TaskID:    taskID,
		ChannelID: channel,
		Page:      page,
		PageSize:  pageSize,
	}, "", ""
}

func parseStrictRawQuery(rawURL *url.URL, watched map[string]struct{}) (map[string]string, string, error) {
	out := make(map[string]string, len(watched))
	if rawURL == nil || rawURL.RawQuery == "" {
		return out, "", nil
	}
	seen := make(map[string]bool, len(watched))
	rest := rawURL.RawQuery
	for rest != "" {
		part, next, _ := strings.Cut(rest, "&")
		rest = next
		if part == "" {
			continue
		}
		rawKey, rawVal, hasEq := strings.Cut(part, "=")
		key, err := url.QueryUnescape(rawKey)
		if err != nil {
			return nil, "", errInvalidQueryEscape
		}
		if _, ok := watched[key]; !ok {
			continue
		}
		if seen[key] {
			return nil, key, errDuplicateQueryKey
		}
		seen[key] = true
		if !hasEq {
			out[key] = ""
			continue
		}
		val, err := url.QueryUnescape(rawVal)
		if err != nil {
			return nil, key, errInvalidQueryEscape
		}
		for i := 0; i < len(val); i++ {
			if val[i] < 0x20 || val[i] >= 0x7f {
				return nil, key, errInvalidQueryControl
			}
		}
		out[key] = val
	}
	return out, "", nil
}

func parseImageTaskStatusFilter(raw string) (string, error) {
	normalized := asciiToLower(strings.Trim(raw, " "))
	if normalized == "" || normalized == "all" {
		return "", nil
	}
	switch media.ExecutionStatus(normalized) {
	case media.ExecStatusSubmitting,
		media.ExecStatusPendingVerification,
		media.ExecStatusResultSaved,
		media.ExecStatusSucceeded,
		media.ExecStatusFailed:
		return normalized, nil
	default:
		return "", errors.New("invalid status")
	}
}

func parseAdminDateRangeCST(startRaw, endRaw string) (startAtS *int64, endExclusiveS *int64, errCode, errMsg string) {
	startT, hasStart, err := parseStrictCalendarDateCST(startRaw)
	if err != nil {
		return nil, nil, "invalid_date", "无效的 start_date 参数，格式必须为合法 YYYY-MM-DD"
	}
	endT, hasEnd, err := parseStrictCalendarDateCST(endRaw)
	if err != nil {
		return nil, nil, "invalid_date", "无效的 end_date 参数，格式必须为合法 YYYY-MM-DD"
	}
	if hasStart && hasEnd && startT.After(endT) {
		return nil, nil, "invalid_date_range", "start_date 不能晚于 end_date"
	}
	if hasStart {
		s := startT.Unix()
		startAtS = &s
	}
	if hasEnd {
		e := endT.AddDate(0, 0, 1).Unix()
		endExclusiveS = &e
	}
	return startAtS, endExclusiveS, "", ""
}

func parseStrictCalendarDateCST(raw string) (time.Time, bool, error) {
	trimmed := strings.Trim(raw, " ")
	if trimmed == "" {
		return time.Time{}, false, nil
	}
	if len(trimmed) != 10 || trimmed[4] != '-' || trimmed[7] != '-' {
		return time.Time{}, false, errors.New("invalid date format")
	}
	for i := 0; i < len(trimmed); i++ {
		if i == 4 || i == 7 {
			continue
		}
		if trimmed[i] < '0' || trimmed[i] > '9' {
			return time.Time{}, false, errors.New("invalid date digits")
		}
	}
	parsed, err := time.ParseInLocation("2006-01-02", trimmed, adminCSTZone)
	if err != nil || parsed.Format("2006-01-02") != trimmed {
		return time.Time{}, false, errors.New("invalid calendar date")
	}
	return parsed, true, nil
}

func validateImageTaskIDParam(raw string, required bool) (string, error) {
	if raw == "" {
		if required {
			return "", errors.New("task_id is required")
		}
		return "", nil
	}
	if len(raw) > adminImageTaskMaxIDLen {
		return "", errors.New("task_id exceeds max length")
	}
	if raw == "." || raw == ".." || strings.Contains(raw, "..") {
		return "", errors.New("invalid task_id path segment")
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		ok := (c >= 'A' && c <= 'Z') ||
			(c >= 'a' && c <= 'z') ||
			(c >= '0' && c <= '9') ||
			c == '_' || c == '.' || c == ':' || c == '-'
		if !ok {
			return "", errors.New("invalid task_id character")
		}
	}
	return raw, nil
}

func parseStrictAllowedPageSize(raw string, defaultSize int) (int, error) {
	if raw == "" {
		return defaultSize, nil
	}
	if !isPureASCIIDigits(raw) || len(raw) > 10 {
		return 0, errors.New("invalid page_size")
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, err
	}
	switch n {
	case 20, 50, 100, 200, 500:
		return n, nil
	default:
		return 0, errors.New("unsupported page_size")
	}
}

func parseStrictPositivePage(raw string, pageSize int) (int, error) {
	if raw == "" {
		return 1, nil
	}
	if !isPureASCIIDigits(raw) || len(raw) > 12 {
		return 0, errors.New("invalid page")
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 1 {
		return 0, errors.New("page must be >= 1")
	}
	if pageSize <= 0 || n > int64(math.MaxInt32)/int64(pageSize) {
		return 0, errors.New("page overflows int32 offset")
	}
	return int(n), nil
}

func isPureASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
