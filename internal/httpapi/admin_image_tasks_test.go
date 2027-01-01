package httpapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image/color"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
	"github.com/jiujiu532/jovemage/internal/usage"
)

type opsP6HTTPFixture struct {
	sandbox     *testkit.Sandbox
	sqlStore    *storage.SQLStore
	execStore   *media.SQLExecutionStore
	taskReader  *media.SQLImageTaskReader
	usageDomain *usage.SQLUsageDomain
	server      *Server
	handler     http.Handler
	adminSecret string
	apiKey      string
}

func newOpsP6SQLHTTPFixture(t *testing.T, nodeDisabled func(string) bool) *opsP6HTTPFixture {
	t.Helper()
	ctx := context.Background()
	sb := testkit.NewSandbox(t)
	adminSecret := "ops-p6-admin-secret-9988"
	apiKeySecret := "sk-ops-p6-client-key-1122"

	sqlStore, err := storage.OpenSQL(ctx, storage.SQLOpenOptions{
		Backend:      storage.BackendSQLite,
		DSN:          filepath.Join(sb.DataDir, "ops_p6_http.db"),
		Mode:         storage.OpenModeInitializeFresh,
		InstanceID:   "inst-ops-p6-http",
		AppVersion:   "0.9.1",
		QueryTimeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatalf("OpenSQL: %v", err)
	}
	t.Cleanup(func() { _ = sqlStore.Close() })
	for _, dom := range storage.AllBusinessDomains {
		sqlStore.MarkDomainReady(dom)
	}

	cfgStore, err := config.LoadFromMap(map[string]any{
		"auth-key": adminSecret,
		"channels": map[string]any{
			"vivify": map[string]any{"enabled": true},
			"igly":   map[string]any{"enabled": true},
		},
	}, testkit.CleanEnv(nil))
	if err != nil {
		t.Fatalf("LoadFromMap: %v", err)
	}

	writer := storage.NewJSONWriter(storage.JSONOptions{
		AuthKeysPath: filepath.Join(sb.DataDir, "auth_keys.json"),
	})
	if err := writer.SaveAuthKeys(ctx, []map[string]any{
		testkit.SyntheticAPIKeyRecord("key-p6-owner", "P6 App", apiKeySecret, []string{"chatgpt", "vivify", "igly"}, true),
	}); err != nil {
		t.Fatalf("SaveAuthKeys: %v", err)
	}

	execStore, err := media.NewSQLExecutionStore(sqlStore)
	if err != nil {
		t.Fatalf("NewSQLExecutionStore: %v", err)
	}
	sqlCat, err := media.NewSQLCatalog(sqlStore)
	if err != nil {
		t.Fatalf("NewSQLCatalog: %v", err)
	}
	blobs, err := media.NewLazyLocalBlobStore(filepath.Join(sb.DataDir, "images"))
	if err != nil {
		t.Fatalf("NewLazyLocalBlobStore: %v", err)
	}
	usageDom, err := usage.NewSQLUsageDomain(ctx, sqlStore)
	if err != nil {
		t.Fatalf("NewSQLUsageDomain: %v", err)
	}
	taskReader, err := media.NewSQLImageTaskReader(sqlStore, media.ImageTaskReaderOptions{
		NodeDisabledChecker: nodeDisabled,
	})
	if err != nil {
		t.Fatalf("NewSQLImageTaskReader: %v", err)
	}

	reg := channels.Default()
	pool := accounts.NewPoolFromRaw([]map[string]any{
		{"id": "acc-viv-1", "source_type": "vivify", "status": "正常", "enabled": true, "remaining_credits": 100, "session_token": "tok-viv"},
	}, accounts.PoolConfig{})
	svc, err := media.NewImageService(media.ImageServiceConfig{
		ExecutionLedger: execStore,
		ResolveModel: func(modelID string) (media.ResolvedModel, bool) {
			spec, ok := reg.ResolveImageModel(modelID)
			if !ok {
				return media.ResolvedModel{}, false
			}
			return media.ResolvedModel{
				ID:             spec.ID,
				ChannelID:      spec.ChannelID,
				LineID:         spec.LineID,
				OwnedBy:        spec.OwnedBy,
				SupportsImage:  spec.SupportsImage,
				SupportsEdit:   spec.SupportsEdit,
				ChannelEnabled: true,
				ProviderWired:  true,
			}, true
		},
		Executor: media.ChannelExecutorFunc(func(_ context.Context, _ media.ProviderRequest) (media.ProviderOutput, error) {
			return media.ProviderOutput{}, nil
		}),
		Pool:      pool,
		Gallery:   media.Gallery{Catalog: sqlCat, Blobs: blobs},
		UsageRepo: usageDom,
	})
	if err != nil {
		t.Fatalf("NewImageService: %v", err)
	}

	// 准备测试 Reader，仅用于 API Key 鉴权对比（验证 API Key 访问管理端被 401 拒绝）。
	jsonReader := storage.NewJSONReader(storage.JSONOptions{DataDir: sb.DataDir})

	srv := NewServer(Options{
		Config:           cfgStore,
		Storage:          jsonReader,
		Channels:         reg,
		Accounts:         pool,
		Media:            &media.Gallery{Catalog: sqlCat, Blobs: blobs},
		UsageRepo:        usageDom,
		ImageService:     svc,
		ImageTasks:       taskReader,
		MaintenanceEpoch: sqlStore.MaintenanceEpoch,
		DataDir:          sb.DataDir,
		WebRoot:          sb.WebRoot,
	})

	return &opsP6HTTPFixture{
		sandbox:     sb,
		sqlStore:    sqlStore,
		execStore:   execStore,
		taskReader:  taskReader,
		usageDomain: usageDom,
		server:      srv,
		handler:     srv.Handler(),
		adminSecret: adminSecret,
		apiKey:      apiKeySecret,
	}
}

func TestOpsP6_HTTPImageTasks_AuthHEADValidationAndReadonly(t *testing.T) {
	fx := newOpsP6SQLHTTPFixture(t, func(nodeID string) bool { return nodeID == "node-off" })
	db := fx.sqlStore.DB()

	// 准备 CST 时间边界样本：
	// - tBefore: 2026-12-27 23:59:59 CST
	// - tStart:  2026-12-28 00:00:00 CST
	// - tEnd:    2026-12-28 23:59:59 CST
	// - tAfter:  2026-12-29 00:00:00 CST
	cst := time.FixedZone("CST", 8*3600)
	tBefore := time.Date(2026, 12, 27, 23, 59, 59, 0, cst).Unix()
	tStart := time.Date(2026, 12, 28, 0, 0, 0, 0, cst).Unix()
	tEnd := time.Date(2026, 12, 28, 23, 59, 59, 0, cst).Unix()
	tAfter := time.Date(2026, 12, 29, 0, 0, 0, 0, cst).Unix()

	for _, row := range []storage.ImageTaskRow{
		{
			TaskID: "imgtask_cst_before", CallerKind: string(media.CallerAPIKey), CallerID: "key-p6-owner",
			CallerName: "P6 App", Operation: string(media.OpGenerate), ChannelID: "vivify", Model: "vivify-gpt-image-2",
			RequestedCount: 1, SucceededCount: 1, Status: string(media.ExecStatusSucceeded), UsageRecorded: true,
			ScopeKey: "api_key:key-p6-owner:secret-idem-1", IdempotencyKey: "secret-idem-1", Fingerprint: "secret-fp-1",
			UpstreamID: "secret-up-1", ProxySource: "http://u:secretpass@1.2.3.4:8080", AccountID: "secret@mail.test",
			SavedImagesJSON: storage.JSONText(`[{"rel":"2026/12/27/b.png","revised_prompt":"secret prompt"}]`),
			Version: 1, CreatedAtS: tBefore, UpdatedAtS: tBefore,
		},
		{
			TaskID: "imgtask_cst_start", CallerKind: string(media.CallerAPIKey), CallerID: "key-p6-owner",
			CallerName: "P6 App", Operation: string(media.OpGenerate), ChannelID: "vivify", Model: "vivify-gpt-image-2",
			RequestedCount: 1, SucceededCount: 1, Status: string(media.ExecStatusSucceeded), UsageRecorded: true,
			Version: 1, CreatedAtS: tStart, UpdatedAtS: tStart,
		},
		{
			TaskID: "imgtask_cst_end", CallerKind: string(media.CallerAdminDiagnostic), CallerID: "admin",
			Operation: string(media.OpEdit), ChannelID: "chatgpt", LineID: "web", Model: "gpt-image-2.6",
			RequestedCount: 1, SucceededCount: 0, Status: string(media.ExecStatusFailed), ErrorCode: "upstream_error",
			ErrorHTTPStatus: 502, Version: 1, CreatedAtS: tEnd, UpdatedAtS: tEnd,
		},
		{
			TaskID: "imgtask_cst_after", CallerKind: string(media.CallerAPIKey), CallerID: "key-p6-owner",
			Operation: string(media.OpGenerate), ChannelID: "igly", Model: "igly-gpt-image-2",
			RequestedCount: 1, SucceededCount: 1, Status: string(media.ExecStatusSucceeded), UsageRecorded: true,
			Version: 1, CreatedAtS: tAfter, UpdatedAtS: tAfter,
		},
	} {
		if err := db.Create(&row).Error; err != nil {
			t.Fatalf("seed %s: %v", row.TaskID, err)
		}
	}
	// 孤立防重事实不应出现在 /api/image-tasks 或 /api/image-tasks/:id。
	if err := db.Create(&storage.DedupFactRow{
		TaskID: "imgtask_orphan_http", CallerKind: string(media.CallerAPIKey), CallerID: "key-p6-owner",
		ChannelID: "vivify", Status: string(media.ExecStatusPendingVerification), UsageSettled: false,
		SavedImagesJSON: storage.JSONText("[]"), ErrorMessage: storage.JSONText("orphan"),
	}).Error; err != nil {
		t.Fatalf("seed orphan: %v", err)
	}

	// 1. 匿名 & API Key 一律 401；非法方法早于鉴权返 405。
	for _, p := range []string{"/api/image-tasks", "/api/image-tasks/imgtask_cst_start"} {
		recAnon := httptest.NewRecorder()
		fx.handler.ServeHTTP(recAnon, httptest.NewRequest(http.MethodGet, p, nil))
		if recAnon.Code != http.StatusUnauthorized {
			t.Fatalf("anon GET %s = %d, want 401", p, recAnon.Code)
		}
		reqKey := httptest.NewRequest(http.MethodGet, p, nil)
		reqKey.Header.Set("Authorization", "Bearer "+fx.apiKey)
		recKey := httptest.NewRecorder()
		fx.handler.ServeHTTP(recKey, reqKey)
		if recKey.Code != http.StatusUnauthorized {
			t.Fatalf("api key GET %s = %d, want 401", p, recKey.Code)
		}
		rec405 := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec405, httptest.NewRequest(http.MethodPost, p, strings.NewReader(`{}`)))
		if rec405.Code != http.StatusMethodNotAllowed {
			t.Fatalf("anon POST %s = %d, want 405", p, rec405.Code)
		}
	}

	// 2. HEAD 200 无正文 + Cache-Control: no-store。
	for _, p := range []string{"/api/image-tasks", "/api/image-tasks/imgtask_cst_start"} {
		recHead := httptest.NewRecorder()
		fx.handler.ServeHTTP(recHead, newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodHead, p, nil))
		if recHead.Code != http.StatusOK {
			t.Fatalf("HEAD %s = %d, want 200", p, recHead.Code)
		}
		if recHead.Body.Len() != 0 {
			t.Fatalf("HEAD %s returned %d bytes, want 0", p, recHead.Body.Len())
		}
		if cc := recHead.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
			t.Fatalf("HEAD %s Cache-Control = %q, want no-store", p, cc)
		}
	}

	// 3. 严格 400 参数校验矩阵（重复键、非法值、日期倒挂、非法 task_id、page_size 枚举、page 溢出）。
	badQueries := []string{
		"/api/image-tasks?channel=firefly",
		"/api/image-tasks?channel=vivify&channel=igly",
		"/api/image-tasks?channel=vivify%0a",
		"/api/image-tasks?status=invalid_state",
		"/api/image-tasks?status=succeeded&status=failed",
		"/api/image-tasks?start_date=2026-02-30",
		"/api/image-tasks?end_date=2026/12/28",
		"/api/image-tasks?start_date=2026-12-29&end_date=2026-12-28",
		"/api/image-tasks?start_date=2026-12-28&start_date=2026-12-28",
		"/api/image-tasks?task_id=bad/slash",
		"/api/image-tasks?task_id=bad%5Cbackslash",
		"/api/image-tasks?task_id=bad%20space",
		"/api/image-tasks?task_id=bad..dots",
		"/api/image-tasks?task_id=" + strings.Repeat("a", 129),
		"/api/image-tasks?task_id=a&task_id=b",
		"/api/image-tasks?page_size=0",
		"/api/image-tasks?page_size=10",
		"/api/image-tasks?page_size=250",
		"/api/image-tasks?page_size=1000",
		"/api/image-tasks?page_size=20&page_size=50",
		"/api/image-tasks?page=0",
		"/api/image-tasks?page=-1",
		"/api/image-tasks?page=abc",
		"/api/image-tasks?page=21474837&page_size=100",
		"/api/image-tasks?page=1&page=2",
		"/api/image-tasks/bad%2Ftask",
		"/api/image-tasks/bad%20task",
		"/api/image-tasks/" + strings.Repeat("x", 129),
	}
	for _, path := range badQueries {
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodGet, path, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("GET %s = %d body=%s, want 400", path, rec.Code, rec.Body.String())
		}
	}

	// 3.5 放宽分页支持 200 与 500（向下兼容 20/50/100），非法 page_size 返回更新后的白名单提示。
	for _, path := range []string{
		"/api/image-tasks?page_size=200",
		"/api/image-tasks?page_size=500",
		"/api/diagnostics/pending-verifications?page_size=200",
		"/api/diagnostics/pending-verifications?page_size=500",
	} {
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d body=%s, want 200", path, rec.Code, rec.Body.String())
		}
		var pageResp map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &pageResp); err != nil {
			t.Fatalf("unmarshal %s: %v", path, err)
		}
		wantSize := float64(200)
		if strings.Contains(path, "page_size=500") {
			wantSize = 500
		}
		if pageResp["page_size"] != wantSize {
			t.Fatalf("GET %s page_size = %#v, want %v", path, pageResp["page_size"], wantSize)
		}
	}
	for _, invalidPath := range []string{
		"/api/image-tasks?page_size=250",
		"/api/diagnostics/pending-verifications?page_size=250",
	} {
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodGet, invalidPath, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("GET %s = %d body=%s, want 400", invalidPath, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "20、50、100、200、500") {
			t.Fatalf("GET %s error body = %s, want updated allowed list", invalidPath, rec.Body.String())
		}
	}

	// 4. CST 半开日期区间查询：2026-12-28 仅命中 imgtask_cst_start 与 imgtask_cst_end。
	dateRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(dateRec, newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodGet,
		"/api/image-tasks?start_date=2026-12-28&end_date=2026-12-28&page=1&page_size=20", nil))
	if dateRec.Code != http.StatusOK {
		t.Fatalf("CST date filter = %d body=%s", dateRec.Code, dateRec.Body.String())
	}
	var dateResp media.ImageTaskListResult
	if err := json.Unmarshal(dateRec.Body.Bytes(), &dateResp); err != nil {
		t.Fatalf("unmarshal date resp: %v", err)
	}
	if dateResp.Total != 2 || len(dateResp.Items) != 2 {
		t.Fatalf("expected 2 items in CST 2026-12-28, got total=%d items=%+v", dateResp.Total, dateResp.Items)
	}
	if dateResp.Items[0].TaskID != "imgtask_cst_end" || dateResp.Items[1].TaskID != "imgtask_cst_start" {
		t.Fatalf("unexpected CST date items: %+v", dateResp.Items)
	}

	// 5. 列表与详情绝不泄露任何敏感字段；孤立 dedup_fact 详情返 404。
	allRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(allRec, newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodGet, "/api/image-tasks", nil))
	if allRec.Code != http.StatusOK {
		t.Fatalf("GET /api/image-tasks = %d body=%s", allRec.Code, allRec.Body.String())
	}
	detailRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(detailRec, newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodGet, "/api/image-tasks/imgtask_cst_before", nil))
	if detailRec.Code != http.StatusOK {
		t.Fatalf("GET /api/image-tasks/imgtask_cst_before = %d body=%s", detailRec.Code, detailRec.Body.String())
	}
	for _, body := range []string{allRec.Body.String(), detailRec.Body.String()} {
		for _, secret := range []string{
			"secret-idem-1", "secret-fp-1", "secret-up-1", "secretpass", "secret@mail.test",
			"secret prompt", `"scope_key"`, `"idempotency_key"`, `"fingerprint"`, `"upstream_id"`, `"proxy_source"`,
			"imgtask_orphan_http",
		} {
			if strings.Contains(body, secret) {
				t.Fatalf("image tasks response leaked %q: %s", secret, body)
			}
		}
	}

	orphanDetailRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(orphanDetailRec, newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodGet, "/api/image-tasks/imgtask_orphan_http", nil))
	if orphanDetailRec.Code != http.StatusNotFound {
		t.Fatalf("orphan dedup fact detail = %d body=%s, want 404", orphanDetailRec.Code, orphanDetailRec.Body.String())
	}

	// 5.5 穿透真实 srv.Handler() 验证尾斜杠与维护态中间件门禁。
	for _, trailingPath := range []string{"/api/image-tasks/", "/api/image-tasks/imgtask_cst_start/"} {
		recTrail := httptest.NewRecorder()
		fx.handler.ServeHTTP(recTrail, newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodGet, trailingPath, nil))
		if recTrail.Code != http.StatusOK {
			t.Fatalf("trailing slash GET %s = %d body=%s, want 200", trailingPath, recTrail.Code, recTrail.Body.String())
		}
	}
	maintSrv := NewServer(Options{
		Config:           fx.server.Config,
		Storage:          fx.sqlStore,
		Channels:         fx.server.Channels,
		Accounts:         fx.server.Accounts,
		Media:            fx.server.Media,
		UsageRepo:        fx.usageDomain,
		ImageService:     fx.server.ImageService,
		ImageTasks:       fx.taskReader,
		MaintenanceEpoch: fx.sqlStore.MaintenanceEpoch,
		DataDir:          fx.sandbox.DataDir,
		WebRoot:          fx.sandbox.WebRoot,
	})
	maintHandler := maintSrv.Handler()
	fx.sqlStore.SetMaintenance(true, "restore in progress")
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/image-tasks", ""},
		{http.MethodGet, "/api/image-tasks/imgtask_cst_start", ""},
		{http.MethodGet, "/api/diagnostics/pending-verifications", ""},
		{http.MethodPost, "/api/diagnostics/pending-verifications/imgtask_cst_start/resolve", `{"action":"confirm_failed"}`},
	} {
		var bodyReader *strings.Reader
		if tc.body != "" {
			bodyReader = strings.NewReader(tc.body)
		}
		var req *http.Request
		if bodyReader != nil {
			req = newAdminAuthedRequest(t, maintHandler, fx.adminSecret, tc.method, tc.path, bodyReader)
		} else {
			req = newAdminAuthedRequest(t, maintHandler, fx.adminSecret, tc.method, tc.path, nil)
		}
		recMaint := httptest.NewRecorder()
		maintHandler.ServeHTTP(recMaint, req)
		if recMaint.Code != http.StatusServiceUnavailable || !strings.Contains(recMaint.Body.String(), "maintenance_mode") {
			t.Fatalf("maintenance %s %s = %d body=%s, want 503 maintenance_mode", tc.method, tc.path, recMaint.Code, recMaint.Body.String())
		}
	}
	fx.sqlStore.SetMaintenance(false, "")

	// 6. 域未就绪返 503 business_storage_not_ready（即使 reader/svc 非空且携带非法参数也必须先于 400 拦截）。
	unreadyStore, err := storage.OpenSQL(context.Background(), storage.SQLOpenOptions{
		Backend:    storage.BackendSQLite,
		DSN:        filepath.Join(t.TempDir(), "unready.db"),
		Mode:       storage.OpenModeInitializeFresh,
		InstanceID: "inst-unready",
		AppVersion: "0.9.1",
	})
	if err != nil {
		t.Fatalf("OpenSQL unready: %v", err)
	}
	defer unreadyStore.Close()
	// 不调用 MarkDomainReady(storage.DomainImageTasks)，但故意装配非空 ImageTasks 与 ImageService
	unreadyReader, err := media.NewSQLImageTaskReader(unreadyStore, media.ImageTaskReaderOptions{})
	if err != nil {
		t.Fatalf("NewSQLImageTaskReader unready: %v", err)
	}
	unreadySrv := NewServer(Options{
		Config:       fx.server.Config,
		Storage:      unreadyStore,
		ImageTasks:   unreadyReader,
		ImageService: fx.server.ImageService,
	})
	unreadyHandler := unreadySrv.Handler()
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/image-tasks?channel=firefly&page=0&page_size=999", ""},
		{http.MethodGet, "/api/image-tasks/bad%2Ftask", ""},
		{http.MethodGet, "/api/diagnostics/pending-verifications?channel=firefly&page_size=999", ""},
		{http.MethodPost, "/api/diagnostics/pending-verifications/bad%2Ftask/resolve", `{"action":""}`},
	} {
		var req *http.Request
		if tc.body != "" {
			req = newAdminAuthedRequest(t, unreadyHandler, fx.adminSecret, tc.method, tc.path, strings.NewReader(tc.body))
		} else {
			req = newAdminAuthedRequest(t, unreadyHandler, fx.adminSecret, tc.method, tc.path, nil)
		}
		recUnready := httptest.NewRecorder()
		unreadyHandler.ServeHTTP(recUnready, req)
		if recUnready.Code != http.StatusServiceUnavailable || !strings.Contains(recUnready.Body.String(), "business_storage_not_ready") {
			t.Fatalf("unready DomainImageTasks %s %s = %d body=%s, want 503 business_storage_not_ready", tc.method, tc.path, recUnready.Code, recUnready.Body.String())
		}
	}

	// 7. 底层数据库故障返脱敏 503（不返伪空 200，不暴露原始 SQL 错误）。
	_ = fx.sqlStore.Close()
	recClosed := httptest.NewRecorder()
	fx.handler.ServeHTTP(recClosed, newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodGet, "/api/image-tasks", nil))
	if recClosed.Code != http.StatusServiceUnavailable || !strings.Contains(recClosed.Body.String(), "image_tasks_read_failed") {
		t.Fatalf("closed DB list = %d body=%s, want 503 image_tasks_read_failed", recClosed.Code, recClosed.Body.String())
	}
	if strings.Contains(strings.ToLower(recClosed.Body.String()), "sqlite") || strings.Contains(strings.ToLower(recClosed.Body.String()), "closed") {
		t.Fatalf("503 response leaked raw DB error: %s", recClosed.Body.String())
	}
}

func TestOpsP6_HTTPPendingVerifications_T7SQLVisibleAndOrphanResolutionMatrix(t *testing.T) {
	fx := newOpsP6SQLHTTPFixture(t, nil)
	ctx := context.Background()
	db := fx.sqlStore.DB()
	nowS := time.Now().UTC().Unix()

	// 准备 3 条可见 pending_verification 任务（分别测 confirm_failed / allow_retry / confirm_succeeded）
	// + 3 条孤立 jm_dedup_facts pending 记录（分别测 confirm_failed / allow_retry / confirm_succeeded）。
	seedVisiblePending := func(taskID, idem string) {
		t.Helper()
		if err := fx.execStore.SaveSubmitting(ctx, media.ExecutionRecord{
			TaskID: taskID, CallerKind: media.CallerAPIKey, CallerID: "key-p6-owner", CallerName: "P6 App",
			IdempotencyKey: idem, Fingerprint: "fp-" + taskID, Operation: media.OpGenerate,
			ChannelID: "vivify", LineID: "vivify", Model: "vivify-gpt-image-2", ResponseFormat: "b64_json",
			AccountID: "acc-viv-1", ProxySource: "http://u:secretpass@10.0.0.1:8080", UpstreamID: "up-hidden-" + taskID,
			RequestedCount: 1, OutboundCount: 1, CreatedAt: nowS - 60, UpdatedAt: nowS - 50,
		}); err != nil {
			t.Fatalf("SaveSubmitting %s: %v", taskID, err)
		}
		if _, changed, err := fx.execStore.TransitionToPendingVerification(ctx, taskID, "up-hidden-"+taskID, "disconnect", 1, 200, nowS-30); err != nil || !changed {
			t.Fatalf("TransitionToPending %s: changed=%v err=%v", taskID, changed, err)
		}
	}
	seedOrphanPending := func(taskID, idem string) {
		t.Helper()
		sh := storage.HashKeySHA256("orphan-scope-" + idem)
		if err := db.Create(&storage.DedupFactRow{
			TaskID: taskID, ScopeHash: &sh, SettleKey: "img-" + taskID,
			CallerKind: string(media.CallerAPIKey), CallerID: "key-p6-owner",
			IdempotencyKey: idem, Fingerprint: "fp-" + taskID,
			ChannelID: "vivify", Model: "vivify-gpt-image-2", Operation: string(media.OpGenerate),
			Status: string(media.ExecStatusPendingVerification), UpstreamID: "up-orphan-" + taskID,
			OutboundCount: 1, UsageSettled: false, SavedImagesJSON: storage.JSONText("[]"),
			ErrorCode: media.ErrCodeVerificationPending, ErrorMessage: storage.JSONText("orphan pending"),
			CreatedAtS: nowS - 40, UpdatedAtS: nowS - 20,
		}).Error; err != nil {
			t.Fatalf("seed orphan %s: %v", taskID, err)
		}
	}

	seedVisiblePending("imgtask_vis_fail", "idem-vf")
	seedVisiblePending("imgtask_vis_retry", "idem-vr")
	seedVisiblePending("imgtask_vis_succ", "idem-vs")
	seedOrphanPending("imgtask_orp_fail", "idem-of")
	seedOrphanPending("imgtask_orp_retry", "idem-or")
	seedOrphanPending("imgtask_orp_succ", "idem-os")

	// 1. HEAD /api/diagnostics/pending-verifications → 200 空响应体 + Cache-Control: no-store
	headRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(headRec, newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodHead, "/api/diagnostics/pending-verifications", nil))
	if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 || !strings.Contains(headRec.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("HEAD pending = %d len=%d cc=%q", headRec.Code, headRec.Body.Len(), headRec.Header().Get("Cache-Control"))
	}

	// 2. 非法查询参数返回 400
	for _, bad := range []string{
		"/api/diagnostics/pending-verifications?channel=firefly",
		"/api/diagnostics/pending-verifications?page_size=15",
		"/api/diagnostics/pending-verifications?task_id=bad/id",
		"/api/diagnostics/pending-verifications?page=0",
		"/api/diagnostics/pending-verifications?task_id=a&task_id=b",
	} {
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodGet, bad, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("GET %s = %d body=%s, want 400", bad, rec.Code, rec.Body.String())
		}
	}

	// 3. 拉取完整待核验列表（6 条：3 visible + 3 orphan），核对 source 与零敏感字段泄露
	readTokens := func() map[string]media.PendingVerificationItem {
		t.Helper()
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodGet, "/api/diagnostics/pending-verifications?page=1&page_size=50", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET pending = %d body=%s", rec.Code, rec.Body.String())
		}
		for _, secret := range []string{`"scope_key"`, `"idempotency_key"`, `"fingerprint"`, `"upstream_id"`, `"proxy_source"`, "secretpass", "up-hidden-", "up-orphan-"} {
			if strings.Contains(rec.Body.String(), secret) {
				t.Fatalf("pending list leaked %q: %s", secret, rec.Body.String())
			}
		}
		var out media.PendingVerificationListResult
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode pending list: %v", err)
		}
		m := make(map[string]media.PendingVerificationItem, len(out.Items))
		for _, it := range out.Items {
			m[it.TaskID] = it
		}
		return m
	}

	items := readTokens()
	if len(items) != 6 {
		t.Fatalf("expected 6 pending items, got %d", len(items))
	}
	if items["imgtask_vis_fail"].Source != media.PendingSourceImageTask || items["imgtask_orp_fail"].Source != media.PendingSourceDedupFact {
		t.Fatalf("unexpected source tags: vis=%q orp=%q", items["imgtask_vis_fail"].Source, items["imgtask_orp_fail"].Source)
	}

	doResolve := func(taskID string, payload map[string]any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(payload)
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodPost,
			"/api/diagnostics/pending-verifications/"+taskID+"/resolve", bytes.NewReader(raw)))
		return rec
	}

	// 4. 负向矩阵：空动作 400、缺/假/跨任务 token 409（均 0 副作用）
	if r := doResolve("imgtask_vis_fail", map[string]any{"action": "", "resolution_token": items["imgtask_vis_fail"].ResolutionToken}); r.Code != http.StatusBadRequest {
		t.Fatalf("empty action = %d body=%s, want 400", r.Code, r.Body.String())
	}
	if r := doResolve("imgtask_vis_fail", map[string]any{"action": "confirm_failed"}); r.Code != http.StatusConflict {
		t.Fatalf("missing token = %d body=%s, want 409", r.Code, r.Body.String())
	}
	if r := doResolve("imgtask_vis_fail", map[string]any{"action": "confirm_failed", "resolution_token": "tampered.token"}); r.Code != http.StatusConflict {
		t.Fatalf("forged token = %d body=%s, want 409", r.Code, r.Body.String())
	}
	// 跨任务套用 token（拿 vis_retry 的 token 去裁决 vis_fail）→ 409
	if r := doResolve("imgtask_vis_fail", map[string]any{"action": "confirm_failed", "resolution_token": items["imgtask_vis_retry"].ResolutionToken}); r.Code != http.StatusConflict {
		t.Fatalf("cross-task token = %d body=%s, want 409", r.Code, r.Body.String())
	}

	// 5. 跨维护/恢复世代（SetMaintenance 推进 maintenanceEpoch，即使记录 version 完全相同！）旧 token 必须 409 拒绝！
	staleEpochTok := items["imgtask_vis_fail"].ResolutionToken
	fx.sqlStore.SetMaintenance(true, "simulated restore")
	fx.sqlStore.SetMaintenance(false, "")
	if r := doResolve("imgtask_vis_fail", map[string]any{"action": "confirm_failed", "resolution_token": staleEpochTok}); r.Code != http.StatusConflict || !strings.Contains(r.Body.String(), media.ErrCodeStaleResolutionToken) {
		t.Fatalf("cross-maintenance-epoch token = %d body=%s, want 409 stale_resolution_token", r.Code, r.Body.String())
	}

	// 重新读取最新世代令牌，并额外验证「同世代但记录 version / fact_digest 并发变更」必须被领域 CAS 409 拒绝。
	fresh := readTokens()

	// 同世代并发 version 变更（模拟后台恢复领取推进 version）：旧 token 必须 409 拒绝且不改写状态。
	oldVisFailTok := fresh["imgtask_vis_fail"].ResolutionToken
	if err := db.Model(&storage.ImageTaskRow{}).Where("task_id = ?", "imgtask_vis_fail").Update("version", 99).Error; err != nil {
		t.Fatalf("bump version: %v", err)
	}
	if r := doResolve("imgtask_vis_fail", map[string]any{"action": "confirm_failed", "resolution_token": oldVisFailTok}); r.Code != http.StatusConflict {
		t.Fatalf("stale version token = %d body=%s, want 409", r.Code, r.Body.String())
	}

	// 同世代并发 orphan fact_digest 变更：旧 token 必须 409 拒绝且不改写状态。
	oldOrpFailTok := fresh["imgtask_orp_fail"].ResolutionToken
	if err := db.Model(&storage.DedupFactRow{}).Where("task_id = ?", "imgtask_orp_fail").Update("updated_at_s", nowS+123).Error; err != nil {
		t.Fatalf("bump orphan updated_at_s: %v", err)
	}
	if r := doResolve("imgtask_orp_fail", map[string]any{"action": "confirm_failed", "resolution_token": oldOrpFailTok}); r.Code != http.StatusConflict {
		t.Fatalf("stale orphan fact_digest token = %d body=%s, want 409", r.Code, r.Body.String())
	}

	// 再次刷新最新令牌，完成可见任务 + 孤立防重事实的全部 6 次三动作合法裁决！
	fresh = readTokens()
	pngB64 := "data:image/png;base64," + base64.StdEncoding.EncodeToString(mustMakeTestPNG(t, 8, 8, color.RGBA{R: 20, G: 180, B: 100, A: 255}))

	// 5.1 可见 pending：confirm_failed / allow_retry / confirm_succeeded
	rVF := doResolve("imgtask_vis_fail", map[string]any{
		"action": "confirm_failed", "resolution_token": fresh["imgtask_vis_fail"].ResolutionToken, "reason": "failed upstream",
	})
	if rVF.Code != http.StatusOK || !strings.Contains(rVF.Body.String(), `"failed"`) {
		t.Fatalf("visible confirm_failed = %d %s", rVF.Code, rVF.Body.String())
	}
	rVR := doResolve("imgtask_vis_retry", map[string]any{
		"action": "allow_retry", "resolution_token": fresh["imgtask_vis_retry"].ResolutionToken, "reason": "retry allowed",
	})
	if rVR.Code != http.StatusOK {
		t.Fatalf("visible allow_retry = %d %s", rVR.Code, rVR.Body.String())
	}
	// 已删除任务再用原同世代有效 token 提交 → 404
	rVRDeleted := doResolve("imgtask_vis_retry", map[string]any{
		"action": "allow_retry", "resolution_token": fresh["imgtask_vis_retry"].ResolutionToken,
	})
	if rVRDeleted.Code != http.StatusNotFound {
		t.Fatalf("resolve already-deleted visible task = %d %s, want 404", rVRDeleted.Code, rVRDeleted.Body.String())
	}
	rVS := doResolve("imgtask_vis_succ", map[string]any{
		"action": "confirm_succeeded", "resolution_token": fresh["imgtask_vis_succ"].ResolutionToken,
		"upstream_id": "up-should-strip-1", "images": []string{pngB64},
	})
	if rVS.Code != http.StatusOK || !strings.Contains(rVS.Body.String(), `"succeeded"`) {
		t.Fatalf("visible confirm_succeeded = %d %s", rVS.Code, rVS.Body.String())
	}
	for _, secret := range []string{`"scope_key"`, `"idempotency_key"`, `"fingerprint"`, `"upstream_id"`, `"proxy_source"`, "up-should-strip-1"} {
		if strings.Contains(rVS.Body.String(), secret) {
			t.Fatalf("resolve response leaked %q: %s", secret, rVS.Body.String())
		}
	}

	// 5.2 孤立 dedup_fact：confirm_failed（不建任务、不计用量）
	rOF := doResolve("imgtask_orp_fail", map[string]any{
		"action": "confirm_failed", "resolution_token": fresh["imgtask_orp_fail"].ResolutionToken, "reason": "orphan failed",
	})
	if rOF.Code != http.StatusOK || !strings.Contains(rOF.Body.String(), `"failed"`) {
		t.Fatalf("orphan confirm_failed = %d %s", rOF.Code, rOF.Body.String())
	}
	var cnt int64
	_ = db.Model(&storage.ImageTaskRow{}).Where("task_id = ?", "imgtask_orp_fail").Count(&cnt).Error
	if cnt != 0 {
		t.Fatalf("orphan confirm_failed must not materialize jm_image_tasks row, count=%d", cnt)
	}

	// 5.3 孤立 dedup_fact：allow_retry（删除事实、不建任务、不计用量）
	rOR := doResolve("imgtask_orp_retry", map[string]any{
		"action": "allow_retry", "resolution_token": fresh["imgtask_orp_retry"].ResolutionToken,
	})
	if rOR.Code != http.StatusOK {
		t.Fatalf("orphan allow_retry = %d %s", rOR.Code, rOR.Body.String())
	}
	_ = db.Model(&storage.ImageTaskRow{}).Where("task_id = ?", "imgtask_orp_retry").Count(&cnt).Error
	if cnt != 0 {
		t.Fatalf("orphan allow_retry must not materialize jm_image_tasks row, count=%d", cnt)
	}

	// 5.4 孤立 dedup_fact：confirm_succeeded（物化可见任务、落盘图库、唯一结算 1 条用量）
	rOS := doResolve("imgtask_orp_succ", map[string]any{
		"action": "confirm_succeeded", "resolution_token": fresh["imgtask_orp_succ"].ResolutionToken,
		"images": []string{pngB64},
	})
	if rOS.Code != http.StatusOK || !strings.Contains(rOS.Body.String(), `"succeeded"`) {
		t.Fatalf("orphan confirm_succeeded = %d %s", rOS.Code, rOS.Body.String())
	}
	var usageCnt int64
	_ = db.Model(&storage.ChannelUsageRow{}).Where("entry_id_hash = ?", storage.HashKeySHA256("img-imgtask_orp_succ")).Count(&usageCnt).Error
	if usageCnt != 1 {
		t.Fatalf("orphan confirm_succeeded must settle exactly 1 usage entry, got %d", usageCnt)
	}

	// 5.5 全部处理完成后待核验列表为空；关库后 GET /api/diagnostics/pending-verifications 必须返 503 而非空 200！
	if rem := readTokens(); len(rem) != 0 {
		t.Fatalf("expected 0 remaining pending verifications, got %d", len(rem))
	}
	_ = fx.sqlStore.Close()
	recClosed := httptest.NewRecorder()
	fx.handler.ServeHTTP(recClosed, newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodGet, "/api/diagnostics/pending-verifications", nil))
	if recClosed.Code != http.StatusServiceUnavailable {
		t.Fatalf("closed DB pending list = %d body=%s, want 503", recClosed.Code, recClosed.Body.String())
	}
}
