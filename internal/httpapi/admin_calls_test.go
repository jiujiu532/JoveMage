package httpapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image/color"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/channels/chatgpt"
	"github.com/jiujiu532/jovemage/internal/channels/igly"
	"github.com/jiujiu532/jovemage/internal/channels/vivify"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/logs"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/ops"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
	"github.com/jiujiu532/jovemage/internal/transport"
	"github.com/jiujiu532/jovemage/internal/usage"
)

type c04FuncExecutor func(ctx context.Context, req media.ProviderRequest) (media.ProviderOutput, error)

func (f c04FuncExecutor) Execute(ctx context.Context, req media.ProviderRequest) (media.ProviderOutput, error) {
	return f(ctx, req)
}

type c04CallsFixture struct {
	t           *testing.T
	adminPass   string
	dataDir     string
	cfgStore    *config.Store
	sqlStore    *storage.SQLStore
	opsStore    *ops.Store
	accDomain   *accounts.SQLAccountsDomain
	accRepo     *accounts.SQLAccountsRepository
	pool        *accounts.Pool
	keysRepo    *auth.SQLKeyRepository
	ipPolicy    *auth.SQLIPPolicyStore
	proxyReg    *proxy.GroupRegistry
	logsRepo    *logs.SQLLogsDomain
	callRecords *logs.SQLCallRecordsDomain
	usageRepo   *usage.SQLUsageDomain
	sqlCatalog  *media.SQLCatalog
	execStore   *media.SQLExecutionStore
	taskReader  *media.SQLImageTaskReader
	imgService  *media.ImageService
	logger      *observability.Logger
	srv         *Server
	handler     http.Handler
	samplePNG   []byte
}

func newC04CallsFixture(t *testing.T, exec media.ChannelExecutor) *c04CallsFixture {
	t.Helper()
	ctx := context.Background()
	adminPass := "C04AdminPass!2026"
	dataDir := t.TempDir()
	cfgPath := filepath.Join(dataDir, "config.json")

	hash, err := config.HashAdminPassword(adminPass)
	if err != nil {
		t.Fatalf("HashAdminPassword: %v", err)
	}
	if err := config.WriteBootstrapConfig(ctx, cfgPath, map[string]any{
		config.InstanceIDKey:        "inst_c04_calls_e2e",
		config.InstallStateKey:      config.InstallStateInstalled,
		config.AdminPasswordHashKey: hash,
		config.StorageConfigKey:     map[string]any{"backend": storage.BackendSQLite},
		"image_model_name":          "gpt-image-2.6",
		"log_levels":                []string{"debug", "info", "warning", "error"},
	}); err != nil {
		t.Fatalf("WriteBootstrapConfig: %v", err)
	}
	cfgStore, err := config.Load(config.LoadOptions{Path: cfgPath})
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}

	sqlStore := openP3TestSQLStore(t)

	opsStore := ops.NewStore(sqlStore)
	reg := channels.Default()
	proxyReg := proxy.NewGroupRegistry()
	pool := accounts.NewPool(accounts.NewMemoryRepository(), accounts.PoolConfig{})
	accDomain := accounts.NewSQLAccountsDomain(sqlStore, proxyReg, pool)
	accDomain.SetChannelRegistry(reg)
	accDomain.SetConfigStore(cfgStore)
	accRepo := accounts.NewSQLAccountsRepository(accDomain)

	keysRepo := auth.NewSQLKeyRepository(auth.SQLKeyRepositoryOptions{
		Store:         sqlStore,
		Registry:      reg,
		IsAdminSecret: cfgStore.VerifyAdminPassword,
	})
	ipPolicy := auth.NewSQLIPPolicyStore(sqlStore, auth.SQLIPPolicyOptions{})

	logsRepo, err := logs.NewSQLLogsDomain(ctx, sqlStore, logs.SQLLogsConfig{
		FlushInterval: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewSQLLogsDomain: %v", err)
	}
	t.Cleanup(func() { _ = logsRepo.Close(context.Background()) })

	callRecords, err := logs.NewSQLCallRecordsDomain(ctx, sqlStore, logs.SQLCallRecordsConfig{
		QueueCapacity: 1024,
		BatchSize:     50,
		FlushInterval: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewSQLCallRecordsDomain: %v", err)
	}
	t.Cleanup(func() { _ = callRecords.Close(context.Background()) })

	usageRepo, err := usage.NewSQLUsageDomain(ctx, sqlStore)
	if err != nil {
		t.Fatalf("NewSQLUsageDomain: %v", err)
	}

	blobs, err := media.NewLazyLocalBlobStore(filepath.Join(dataDir, "images"))
	if err != nil {
		t.Fatalf("NewLazyLocalBlobStore(images): %v", err)
	}
	staging, err := media.NewLazyLocalBlobStore(filepath.Join(dataDir, "staging"))
	if err != nil {
		t.Fatalf("NewLazyLocalBlobStore(staging): %v", err)
	}
	thumbs, err := media.NewThumbnailCache(filepath.Join(dataDir, "thumbnails"), media.ThumbnailCacheOptions{})
	if err != nil {
		t.Fatalf("NewThumbnailCache: %v", err)
	}
	sqlCat, err := media.NewSQLCatalog(sqlStore)
	if err != nil {
		t.Fatalf("NewSQLCatalog: %v", err)
	}
	sqlTags, err := media.NewSQLTagStore(sqlStore)
	if err != nil {
		t.Fatalf("NewSQLTagStore: %v", err)
	}
	remoteAdapter := newF4WebDAVRemoteAdapter()
	replicaMgr, err := media.NewReplicaManager(media.ReplicaManagerConfig{
		SQLStore:        sqlStore,
		Catalog:         sqlCat,
		Blobs:           blobs,
		Staging:         staging,
		Thumbnails:      thumbs,
		Remote:          remoteAdapter,
		StorageConfig:   cfgStore.ImageStorageConfig,
		MaxSyncAttempts: 1,
	})
	if err != nil {
		t.Fatalf("NewReplicaManager: %v", err)
	}
	execStore, err := media.NewSQLExecutionStore(sqlStore)
	if err != nil {
		t.Fatalf("NewSQLExecutionStore: %v", err)
	}
	taskReader, err := media.NewSQLImageTaskReader(sqlStore)
	if err != nil {
		t.Fatalf("NewSQLImageTaskReader: %v", err)
	}

	samplePNG := mustMakeTestPNG(t, 12, 12, color.RGBA{R: 40, G: 150, B: 230, A: 255})
	if exec == nil {
		exec = &c03ImmediateImageExecutor{png: samplePNG}
	}
	gallery := &media.Gallery{
		Catalog:  sqlCat,
		Tags:     sqlTags,
		Blobs:    blobs,
		Replicas: replicaMgr,
	}
	imgService, err := media.NewImageService(media.ImageServiceConfig{
		ExecutionLedger: execStore,
		ResolveModel: func(modelID string) (media.ResolvedModel, bool) {
			spec, ok := reg.ResolveImageModelWithConfig(cfgStore, modelID)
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
		Executor:         exec,
		Pool:             pool,
		Gallery:          *gallery,
		UsageRepo:        usageRepo,
		CallLogs:         logsRepo,
		ReplicaManager:   replicaMgr,
		ProxyResolver:    proxy.NewResolver(proxyReg, nil),
		Cooldown:         policy.NewCooldownTracker(policy.CooldownConfig{}),
		Circuit:          policy.NewCircuitBreaker(policy.CircuitConfig{}),
		Budget:           policy.NewRateBudget(policy.RateBudgetConfig{}),
		MaintenanceEpoch: sqlStore.MaintenanceEpoch,
	})
	if err != nil {
		t.Fatalf("NewImageService: %v", err)
	}

	logger := observability.NewLogger([]string{"debug", "info", "warning", "error"})

	srv := NewServer(Options{
		Config:           cfgStore,
		Logger:           logger,
		Calls:            observability.NewCallRecorder(),
		Storage:          sqlStore,
		OpsStore:         opsStore,
		Channels:         reg,
		Accounts:         pool,
		AccountsRepo:     accRepo,
		Keys:             keysRepo,
		IPPolicyStore:    ipPolicy,
		IPAccessPolicy:   NewSQLIPAccessPolicyProvider(ipPolicy),
		Proxy:            proxyReg,
		Media:            gallery,
		ImageService:     imgService,
		ImageTasks:       taskReader,
		MaintenanceEpoch: sqlStore.MaintenanceEpoch,
		UsageRepo:        usageRepo,
		LogsRepo:         logsRepo,
		CallRecords:      callRecords,
		DataDir:          dataDir,
	})
	return &c04CallsFixture{
		t:           t,
		adminPass:   adminPass,
		dataDir:     dataDir,
		cfgStore:    cfgStore,
		sqlStore:    sqlStore,
		opsStore:    opsStore,
		accDomain:   accDomain,
		accRepo:     accRepo,
		pool:        pool,
		keysRepo:    keysRepo,
		ipPolicy:    ipPolicy,
		proxyReg:    proxyReg,
		logsRepo:    logsRepo,
		callRecords: callRecords,
		usageRepo:   usageRepo,
		sqlCatalog:  sqlCat,
		execStore:   execStore,
		taskReader:  taskReader,
		imgService:  imgService,
		logger:      logger,
		srv:         srv,
		handler:     srv.Handler(),
		samplePNG:   samplePNG,
	}
}

func (f *c04CallsFixture) loginAdmin() (*http.Cookie, string) {
	f.t.Helper()
	body, _ := json.Marshal(map[string]string{"password": f.adminPass})
	req := httptest.NewRequest(http.MethodPost, "http://console.local/auth/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://console.local")
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		f.t.Fatalf("admin login status=%d body=%s", rec.Code, rec.Body.String())
	}
	var sessionCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.DefaultSessionCookieName {
			sessionCookie = c
			break
		}
	}
	var payload struct {
		CSRFToken string `json:"csrf_token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &payload)
	if sessionCookie == nil || payload.CSRFToken == "" {
		f.t.Fatalf("admin login missing cookie or csrf_token")
	}
	return sessionCookie, payload.CSRFToken
}

func (f *c04CallsFixture) adminRequest(method, path string, cookie *http.Cookie, csrf string, body any) *httptest.ResponseRecorder {
	f.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			f.t.Fatalf("marshal admin body: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, "http://console.local"+path, reader)
	req.Header.Set("Origin", "http://console.local")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if csrf != "" && method != http.MethodGet && method != http.MethodHead {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return rec
}

func (f *c04CallsFixture) createAPIKey(cookie *http.Cookie, csrf, name string, enabled bool, allowedRoutes []string) (string, string) {
	f.t.Helper()
	payload := map[string]any{
		"name":    name,
		"enabled": enabled,
	}
	if len(allowedRoutes) > 0 {
		payload["allowed_routes"] = allowedRoutes
	}
	rec := f.adminRequest(http.MethodPost, "/api/keys", cookie, csrf, payload)
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		f.t.Fatalf("create api key %q status=%d body=%s", name, rec.Code, rec.Body.String())
	}
	var out struct {
		Item struct {
			ID string `json:"id"`
		} `json:"item"`
		Key string `json:"key"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Item.ID == "" || out.Key == "" {
		f.t.Fatalf("decode create api key %q: err=%v body=%s", name, err, rec.Body.String())
	}
	return out.Item.ID, out.Key
}

func (f *c04CallsFixture) addAccount(cookie *http.Cookie, csrf, id, channel, line string, extra map[string]any) {
	f.t.Helper()
	sourceType := channel
	if channel == "chatgpt" && line != "" {
		sourceType = line
	}
	rec := map[string]any{
		"account_id":  id,
		"source_type": sourceType,
		"channel_id":  channel,
		"enabled":     true,
		"status":      "正常",
		"email":       id + "@example.test",
	}
	if channel == "chatgpt" {
		rec["access_token"] = "at_" + id + "_secret_token"
		rec["refresh_token"] = "rt_" + id + "_secret_refresh"
		rec["quota"] = 50
	} else {
		rec["session_token"] = "sess_" + id + "_secret_token"
		rec["credits"] = 500
	}
	for k, v := range extra {
		rec[k] = v
	}
	impRec := f.adminRequest(http.MethodPost, "/api/accounts", cookie, csrf, map[string]any{
		"accounts": []map[string]any{rec},
		"refresh":  false,
	})
	if impRec.Code != http.StatusOK {
		f.t.Fatalf("import account %s status=%d body=%s", id, impRec.Code, impRec.Body.String())
	}
}

func (f *c04CallsFixture) disableAccount(cookie *http.Cookie, csrf, id string) {
	f.t.Helper()
	rec := f.adminRequest(http.MethodPost, "/api/accounts/batch-update", cookie, csrf, map[string]any{
		"account_ids": []string{id},
		"action":      "disable",
	})
	if rec.Code != http.StatusOK {
		f.t.Fatalf("disable account %s status=%d body=%s", id, rec.Code, rec.Body.String())
	}
}

func (f *c04CallsFixture) flushAll() {
	f.t.Helper()
	if err := f.callRecords.Flush(context.Background()); err != nil {
		f.t.Fatalf("callRecords.Flush: %v", err)
	}
	if err := f.logsRepo.Flush(context.Background()); err != nil {
		f.t.Fatalf("logsRepo.Flush: %v", err)
	}
}

func makeCodexFakeJWT(accountID string) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	payload := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"client_id":%q,"https://api.openai.com/auth":{"chatgpt_account_id":%q}}`, chatgpt.CodexOAuthClientID, accountID)))
	return header + "." + payload + ".signature_placeholder"
}

func makeMultipartEditRequest(t *testing.T, model, prompt string, imgPNG []byte, maskPNG []byte) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("model", model)
	_ = mw.WriteField("prompt", prompt)
	_ = mw.WriteField("size", "1024x1024")
	_ = mw.WriteField("response_format", "url")
	fw, err := mw.CreateFormFile("image", "ref.png")
	if err != nil {
		t.Fatalf("CreateFormFile image: %v", err)
	}
	_, _ = fw.Write(imgPNG)
	if len(maskPNG) > 0 {
		mfw, err := mw.CreateFormFile("mask", "mask.png")
		if err != nil {
			t.Fatalf("CreateFormFile mask: %v", err)
		}
		_, _ = mfw.Write(maskPNG)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("multipart close: %v", err)
	}
	return &buf, mw.FormDataContentType()
}

// ============================================================================
// A14：三条 /v1 接口成功与全部早拒、幂等冲突与重放、重复 request_id、J03 同 call_id 直连
// ============================================================================
func TestC04_A14_ThreeV1RoutesSuccessEarlyRejectReplayAndDuplicateRequestID(t *testing.T) {
	var upstreamHits atomic.Int32
	samplePNG := mustMakeTestPNG(t, 10, 10, color.RGBA{R: 20, G: 200, B: 100, A: 255})
	exec := c04FuncExecutor(func(_ context.Context, req media.ProviderRequest) (media.ProviderOutput, error) {
		// 校验强制代理失败场景（PreUpstream 零直连出站）
		if req.RequireProxy && strings.Contains(req.ProxyURL, "127.0.0.1:1") {
			return media.ProviderOutput{}, &media.ProviderError{
				FeedbackKind: policy.FeedbackNetworkTemporary,
				Stage:        media.StageConnect,
				StatusCode:   http.StatusServiceUnavailable,
				Code:         media.ErrCodeProxyUnavailable,
				Message:      "mandatory proxy dial failed",
				Err:          &transport.ProxyError{Op: "connect", Reason: "proxy connect refused", PreUpstream: true},
			}
		}
		upstreamHits.Add(1)
		return media.ProviderOutput{
			UpstreamID: fmt.Sprintf("up_%d", upstreamHits.Load()),
			Images: []media.ProviderImageOutput{{
				Bytes:       samplePNG,
				ContentType: "image/png",
			}},
		}, nil
	})

	f := newC04CallsFixture(t, exec)
	cookie, csrf := f.loginAdmin()
	keyID, keySecret := f.createAPIKey(cookie, csrf, "a14-main", true, nil)
	_, disabledSecret := f.createAPIKey(cookie, csrf, "a14-disabled", false, nil)

	sendV1 := func(method, path string, headers map[string]string, body io.Reader, remoteAddr string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://console.local"+path, body)
		if remoteAddr != "" {
			req.RemoteAddr = remoteAddr
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)
		return rec
	}

	expectedRecorded := 0

	// 0. OPTIONS 预检不得落入 jm_call_records。
	if rec := sendV1(http.MethodOptions, "/v1/models", nil, nil, ""); rec.Code == http.StatusInternalServerError {
		t.Fatalf("OPTIONS /v1/models unexpected 500")
	}

	// 1. GET /v1/models & HEAD /v1/models 成功（2 行，均 has_images=false）。
	if rec := sendV1(http.MethodGet, "/v1/models", map[string]string{"Authorization": "Bearer " + keySecret}, nil, ""); rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/models = %d: %s", rec.Code, rec.Body.String())
	}
	expectedRecorded++
	if rec := sendV1(http.MethodHead, "/v1/models", map[string]string{"Authorization": "Bearer " + keySecret}, nil, ""); rec.Code != http.StatusOK {
		t.Fatalf("HEAD /v1/models = %d", rec.Code)
	}
	expectedRecorded++

	// 2. 401 无效密钥 & 401 禁用密钥（均 anonymous + 0 出站，防密钥枚举）。
	if rec := sendV1(http.MethodGet, "/v1/models", map[string]string{"Authorization": "Bearer jm_invalid_secret_abc"}, nil, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("invalid key = %d, want 401", rec.Code)
	}
	expectedRecorded++
	if rec := sendV1(http.MethodPost, "/v1/images/generations", map[string]string{
		"Authorization": "Bearer " + disabledSecret,
		"Content-Type":  "application/json",
	}, strings.NewReader(`{"model":"gpt-image-2.6","prompt":"hi"}`), ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("disabled key = %d, want 401", rec.Code)
	}
	expectedRecorded++

	// 3. 403 IP 拒绝（0 出站）。
	if rec := f.adminRequest(http.MethodPost, "/api/security/ip-policy", cookie, csrf, map[string]any{
		"ip_deny": []string{"198.51.100.42/32"},
	}); rec.Code != http.StatusOK {
		t.Fatalf("POST /api/security/ip-policy = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := sendV1(http.MethodGet, "/v1/models", map[string]string{
		"Authorization": "Bearer " + keySecret,
	}, nil, "198.51.100.42:54321"); rec.Code != http.StatusForbidden {
		t.Fatalf("denied IP = %d, want 403", rec.Code)
	}
	expectedRecorded++

	// 4. 400 未知模型（已删除历史渠道 firefly-v3）、400 vivify edit 不支持、400 JSON 畸形（均 0 出站）。
	if rec := sendV1(http.MethodPost, "/v1/images/generations", map[string]string{
		"Authorization": "Bearer " + keySecret,
		"Content-Type":  "application/json",
	}, strings.NewReader(`{"model":"firefly-v3","prompt":"nope"}`), ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown model = %d, want 400", rec.Code)
	}
	expectedRecorded++

	editBuf, editCT := makeMultipartEditRequest(t, "vivify-gpt-image-2", "edit not allowed", samplePNG, nil)
	if rec := sendV1(http.MethodPost, "/v1/images/edits", map[string]string{
		"Authorization": "Bearer " + keySecret,
		"Content-Type":  editCT,
	}, editBuf, ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("vivify edit = %d, want 400", rec.Code)
	}
	expectedRecorded++

	if rec := sendV1(http.MethodPost, "/v1/images/generations", map[string]string{
		"Authorization": "Bearer " + keySecret,
		"Content-Type":  "application/json",
	}, strings.NewReader(`{broken json`), ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad json = %d, want 400", rec.Code)
	}
	expectedRecorded++

	// 5. 503 无可用账号（0 出站）。
	if rec := sendV1(http.MethodPost, "/v1/images/generations", map[string]string{
		"Authorization": "Bearer " + keySecret,
		"Content-Type":  "application/json",
	}, strings.NewReader(`{"model":"gpt-image-2.6","prompt":"no account"}`), ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no account = %d, want 503: %s", rec.Code, rec.Body.String())
	}
	expectedRecorded++

	// 6. 503 强制代理失败（0 真实上游出站）。
	f.addAccount(cookie, csrf, "acc_bad_proxy", "chatgpt", "web", map[string]any{
		"proxy":         "http://127.0.0.1:1",
		"require_proxy": true,
	})
	if rec := sendV1(http.MethodPost, "/v1/images/generations", map[string]string{
		"Authorization": "Bearer " + keySecret,
		"Content-Type":  "application/json",
	}, strings.NewReader(`{"model":"gpt-image-2.6","prompt":"proxy fail"}`), ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("mandatory proxy fail = %d, want 503: %s", rec.Code, rec.Body.String())
	}
	expectedRecorded++

	if upstreamHits.Load() != 0 {
		t.Fatalf("all early rejects / proxy fail must cause 0 upstream hits, got %d", upstreamHits.Load())
	}

	// 停用坏代理账号并添加正常 Web 账号。
	f.disableAccount(cookie, csrf, "acc_bad_proxy")
	f.addAccount(cookie, csrf, "acc_ok_web", "chatgpt", "web", nil)

	// 7. 管理员单图诊断 POST /api/diagnostics/images 绝不进入 jm_call_records。
	diagRec := f.adminRequest(http.MethodPost, "/api/diagnostics/images", cookie, csrf, map[string]any{
		"model":                     "gpt-image-2.6",
		"prompt":                    "admin diagnostic probe",
		"confirm_quota_consumption": true,
	})
	if diagRec.Code != http.StatusOK {
		t.Fatalf("POST /api/diagnostics/images = %d: %s", diagRec.Code, diagRec.Body.String())
	}
	hitsAfterDiag := upstreamHits.Load()

	// 8. 幂等首次创建 + 幂等重放（0 额外出站、0 额外计费、独立新 call_id 共享原 task_id）+ 幂等冲突（409）。
	idemKey := "idem-a14-key-01"
	genBody := `{"model":"gpt-image-2.6","prompt":"sunlit meadow","size":"1024x1024","n":1}`
	recCreate := sendV1(http.MethodPost, "/v1/images/generations", map[string]string{
		"Authorization":   "Bearer " + keySecret,
		"Content-Type":    "application/json",
		"Idempotency-Key": idemKey,
		"X-Request-Id":    "req-a14-create",
	}, strings.NewReader(genBody), "")
	if recCreate.Code != http.StatusOK {
		t.Fatalf("idempotent create = %d: %s", recCreate.Code, recCreate.Body.String())
	}
	expectedRecorded++
	hitsAfterCreate := upstreamHits.Load()
	if hitsAfterCreate != hitsAfterDiag+1 {
		t.Fatalf("expected 1 upstream hit on create, got delta=%d", hitsAfterCreate-hitsAfterDiag)
	}

	var usageCountBeforeReplay int64
	_ = f.sqlStore.DB().Table(storage.TableChannelUsage).Count(&usageCountBeforeReplay).Error

	recReplay := sendV1(http.MethodPost, "/v1/images/generations", map[string]string{
		"Authorization":   "Bearer " + keySecret,
		"Content-Type":    "application/json",
		"Idempotency-Key": idemKey,
		"X-Request-Id":    "req-a14-replay",
	}, strings.NewReader(genBody), "")
	if recReplay.Code != http.StatusOK {
		t.Fatalf("idempotent replay = %d: %s", recReplay.Code, recReplay.Body.String())
	}
	expectedRecorded++
	if upstreamHits.Load() != hitsAfterCreate {
		t.Fatalf("idempotent replay MUST NOT hit upstream again")
	}
	var usageCountAfterReplay int64
	_ = f.sqlStore.DB().Table(storage.TableChannelUsage).Count(&usageCountAfterReplay).Error
	if usageCountAfterReplay != usageCountBeforeReplay {
		t.Fatalf("idempotent replay MUST NOT bill usage again: before=%d after=%d", usageCountBeforeReplay, usageCountAfterReplay)
	}

	recConflict := sendV1(http.MethodPost, "/v1/images/generations", map[string]string{
		"Authorization":   "Bearer " + keySecret,
		"Content-Type":    "application/json",
		"Idempotency-Key": idemKey,
		"X-Request-Id":    "req-a14-conflict",
	}, strings.NewReader(`{"model":"gpt-image-2.6","prompt":"DIFFERENT PROMPT","size":"1024x1024","n":1}`), "")
	if recConflict.Code != http.StatusConflict {
		t.Fatalf("idempotent conflict = %d, want 409: %s", recConflict.Code, recConflict.Body.String())
	}
	expectedRecorded++

	// 9. /v1/images/edits 成功（带 mask）。
	maskPNG := mustMakeTestPNG(t, 10, 10, color.RGBA{R: 0, G: 0, B: 0, A: 255})
	okEditBuf, okEditCT := makeMultipartEditRequest(t, "gpt-image-2.6", "add rainbow", samplePNG, maskPNG)
	if rec := sendV1(http.MethodPost, "/v1/images/edits", map[string]string{
		"Authorization": "Bearer " + keySecret,
		"Content-Type":  okEditCT,
		"X-Request-Id":  "req-a14-edit",
	}, okEditBuf, ""); rec.Code != http.StatusOK {
		t.Fatalf("POST /v1/images/edits = %d: %s", rec.Code, rec.Body.String())
	}
	expectedRecorded++

	// 10. 重复 X-Request-Id 发送 2 次 /v1/models，必须各自独立成行。
	for i := 0; i < 2; i++ {
		if rec := sendV1(http.MethodGet, "/v1/models", map[string]string{
			"Authorization": "Bearer " + keySecret,
			"X-Request-Id":  "dup-client-req-id-99",
		}, nil, ""); rec.Code != http.StatusOK {
			t.Fatalf("dup request_id #%d = %d", i, rec.Code)
		}
		expectedRecorded++
	}

	f.flushAll()

	// 验证总数 1 HTTP = 1 行（不含 OPTIONS 与 /api/diagnostics/images）。
	listRec := f.adminRequest(http.MethodGet, "/api/calls?page=1&page_size=100", cookie, "", nil)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /api/calls = %d: %s", listRec.Code, listRec.Body.String())
	}
	var listResp logs.CallRecordsListResponse
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode /api/calls: %v", err)
	}
	if listResp.Total != int64(expectedRecorded) {
		t.Fatalf("total calls = %d, want %d", listResp.Total, expectedRecorded)
	}

	// 验证重复 request_id 返回 2 行且 call_id 互异。
	dupRec := f.adminRequest(http.MethodGet, "/api/calls?request_id=dup-client-req-id-99", cookie, "", nil)
	var dupResp logs.CallRecordsListResponse
	_ = json.Unmarshal(dupRec.Body.Bytes(), &dupResp)
	if dupResp.Total != 2 || dupResp.Items[0].CallID == dupResp.Items[1].CallID {
		t.Fatalf("duplicate request_id must produce 2 distinct rows: %+v", dupResp.Items)
	}

	// 验证 create / replay / conflict 精确字段与任务归属。
	findByReqID := func(reqID string) logs.CallRecordSummary {
		t.Helper()
		for _, it := range listResp.Items {
			if it.RequestID == reqID {
				return it
			}
		}
		t.Fatalf("call record with request_id=%q not found", reqID)
		return logs.CallRecordSummary{}
	}
	cCreate := findByReqID("req-a14-create")
	cReplay := findByReqID("req-a14-replay")
	cConflict := findByReqID("req-a14-conflict")
	cEdit := findByReqID("req-a14-edit")

	if cCreate.APIKeyID != keyID || cCreate.IdempotencyOutcome != "created" || cCreate.OutboundAttempts != 1 || cCreate.TaskID == "" || !cCreate.HasImages {
		t.Fatalf("unexpected create row: %+v", cCreate)
	}
	if cReplay.CallID == cCreate.CallID || cReplay.IdempotencyOutcome != "replayed" || cReplay.OutboundAttempts != 0 || cReplay.TaskID != cCreate.TaskID {
		t.Fatalf("unexpected replay row: %+v (create=%+v)", cReplay, cCreate)
	}
	if cConflict.IdempotencyOutcome != "conflict" || cConflict.HTTPStatus != http.StatusConflict || cConflict.TaskID != "" || cConflict.OutboundAttempts != 0 {
		t.Fatalf("unexpected conflict row: %+v", cConflict)
	}

	// 验证 edit 详情参数安全枚举。
	editDetailRec := f.adminRequest(http.MethodGet, "/api/calls/"+url.PathEscape(cEdit.CallID), cookie, "", nil)
	if editDetailRec.Code != http.StatusOK {
		t.Fatalf("GET edit detail = %d: %s", editDetailRec.Code, editDetailRec.Body.String())
	}
	var editDetail logs.CallRecordDetailResponse
	_ = json.Unmarshal(editDetailRec.Body.Bytes(), &editDetail)
	if editDetail.Request.Params.Operation != "edit" || editDetail.Request.Params.InputImageCount != 1 || !editDetail.Request.Params.HasMask {
		t.Fatalf("unexpected edit params: %+v", editDetail.Request.Params)
	}

	// 验证 J03：实时监控 /api/monitor/realtime/:call_id 与 /api/calls/:id 共用同一 call_id！
	monRec := f.adminRequest(http.MethodGet, "/api/monitor/realtime/"+url.PathEscape(cCreate.CallID), cookie, "", nil)
	if monRec.Code != http.StatusOK {
		t.Fatalf("GET /api/monitor/realtime/%s = %d: %s", cCreate.CallID, monRec.Code, monRec.Body.String())
	}
	if !strings.Contains(monRec.Body.String(), cCreate.CallID) {
		t.Fatalf("realtime monitor response missing shared call_id %s: %s", cCreate.CallID, monRec.Body.String())
	}
}

// ============================================================================
// A15：一请求多图、HTTP 超时/断连后异步恢复（不改写原 http_status / 不增行）、关联冲突拒绝、多请求共享任务
// ============================================================================
func TestC04_A15_MultiImageAsyncRecoveryFrozenHTTPConflictAndSharedTask(t *testing.T) {
	pngA := mustMakeTestPNG(t, 10, 10, color.RGBA{R: 200, G: 50, B: 50, A: 255})
	pngB := mustMakeTestPNG(t, 10, 10, color.RGBA{R: 50, G: 50, B: 200, A: 255})

	var mode atomic.Int32 // 0=normal multi-image, 1=post-submit disconnect (pending_verification)
	exec := c04FuncExecutor(func(_ context.Context, req media.ProviderRequest) (media.ProviderOutput, error) {
		if mode.Load() == 1 {
			return media.ProviderOutput{}, &media.ProviderError{
				FeedbackKind:        policy.FeedbackNetworkTemporary,
				Stage:               media.StagePoll,
				StatusCode:          http.StatusGatewayTimeout,
				Code:                media.ErrCodeVerificationPending,
				Message:             "upstream timeout after submit accepted",
				Accepted:            true,
				UncertainAcceptance: true,
				UpstreamID:          "up_pending_01",
			}
		}
		imgs := make([]media.ProviderImageOutput, 0, req.N)
		for i := 0; i < req.N; i++ {
			if i%2 == 0 {
				imgs = append(imgs, media.ProviderImageOutput{Bytes: pngA, ContentType: "image/png"})
			} else {
				imgs = append(imgs, media.ProviderImageOutput{Bytes: pngB, ContentType: "image/png"})
			}
		}
		return media.ProviderOutput{UpstreamID: "up_multi_01", Images: imgs}, nil
	})

	f := newC04CallsFixture(t, exec)
	cookie, csrf := f.loginAdmin()
	keyA, secretA := f.createAPIKey(cookie, csrf, "a15-key-a", true, nil)
	keyB, _ := f.createAPIKey(cookie, csrf, "a15-key-b", true, nil)
	f.addAccount(cookie, csrf, "acc_a15", "chatgpt", "web", nil)

	// 1. 一请求多图（n=2）+ 幂等重放共享同一任务。
	idemMulti := "idem-a15-multi"
	multiBody := `{"model":"gpt-image-2.6","prompt":"two cats","n":2,"size":"1024x1024"}`
	sendGen := func(idem, reqID, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://console.local/v1/images/generations", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+secretA)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Request-Id", reqID)
		if idem != "" {
			req.Header.Set("Idempotency-Key", idem)
		}
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)
		return rec
	}

	if rec := sendGen(idemMulti, "req-a15-multi-1", multiBody); rec.Code != http.StatusOK {
		t.Fatalf("multi create = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := sendGen(idemMulti, "req-a15-multi-2", multiBody); rec.Code != http.StatusOK {
		t.Fatalf("multi replay = %d: %s", rec.Code, rec.Body.String())
	}

	// 2. HTTP 超时后进入 pending_verification（隧道后不确定失败，返回 504），随后后台恢复推进任务终态为 succeeded。
	mode.Store(1)
	recTimeout := sendGen("idem-a15-timeout", "req-a15-timeout", `{"model":"gpt-image-2.6","prompt":"timeout then recover","n":1}`)
	if recTimeout.Code != http.StatusGatewayTimeout && recTimeout.Code != http.StatusBadGateway {
		t.Fatalf("timeout post-submit status = %d, want 504/502: %s", recTimeout.Code, recTimeout.Body.String())
	}
	frozenHTTPStatus := recTimeout.Code
	f.flushAll()

	listBeforeRec := f.adminRequest(http.MethodGet, "/api/calls?request_id=req-a15-timeout", cookie, "", nil)
	var listBefore logs.CallRecordsListResponse
	_ = json.Unmarshal(listBeforeRec.Body.Bytes(), &listBefore)
	if listBefore.Total != 1 || listBefore.Items[0].TaskID == "" {
		t.Fatalf("expected 1 timeout call with task_id, got %+v", listBefore)
	}
	timeoutCall := listBefore.Items[0]
	if timeoutCall.HTTPStatus != frozenHTTPStatus || timeoutCall.FinalStatus != "pending_verification" {
		t.Fatalf("unexpected frozen timeout call: http=%d status=%s", timeoutCall.HTTPStatus, timeoutCall.FinalStatus)
	}

	// 模拟后台恢复两次推进并最终成功写入 1 张图库记录，绝不触碰 jm_call_records。
	recRel := "2026-06-15/recovered_a15.png"
	recoveryJSON := `{"source":"startup_recovery","events":[{"ts":"2026-06-15T10:01:00Z","source":"poll_recovery","outcome":"processing","detail":"first poll"},{"ts":"2026-06-15T10:02:00Z","source":"poll_recovery","outcome":"succeeded","detail":"asset downloaded"}]}`
	savedJSON := fmt.Sprintf(`[{"rel":%q,"url":"/images/%s","thumbnail_url":"/image-thumbnails/%s","size_bytes":128,"width":10,"height":10}]`, recRel, recRel, recRel)
	if err := f.sqlStore.DB().Model(&storage.ImageTaskRow{}).
		Where("task_id = ?", timeoutCall.TaskID).
		Updates(map[string]any{
			"status":            "succeeded",
			"succeeded_count":   1,
			"usage_recorded":    true,
			"saved_images_json": storage.JSONText(savedJSON),
			"recovery_json":     storage.JSONText(recoveryJSON),
		}).Error; err != nil {
		t.Fatalf("simulate async recovery task update: %v", err)
	}
	if err := f.sqlStore.DB().Create(&storage.GalleryItemRow{
		RelHash: storage.HashKeySHA256(recRel), Rel: recRel, Filename: "recovered_a15.png",
		TaskID: timeoutCall.TaskID, ChannelID: "chatgpt", OwnerKeyID: keyA,
		SizeBytes: 128, LocalAvailable: true, ReplicaStatus: "available", ExtraJSON: storage.JSONText("{}"),
	}).Error; err != nil {
		t.Fatalf("seed recovered gallery item: %v", err)
	}

	// 3. 播种一条疑似关联冲突记录（相同 task_id 但 api_key_id=keyB，与 task caller_id=keyA 冲突）。
	conflictRow := storage.CallRecordRow{
		CallID:             "call_a15_conflict_link",
		InstanceGeneration: 1,
		RequestID:          "req-a15-badlink",
		TraceID:            "tr-a15-badlink",
		Endpoint:           "/v1/images/generations",
		Method:             "POST",
		Operation:          "generate",
		CallerKind:         "api_key",
		APIKeyID:           keyB,
		APIKeyName:         "a15-key-b",
		ChannelID:          "chatgpt",
		LineID:             "web",
		Model:              "gpt-image-2.6",
		TaskID:             timeoutCall.TaskID,
		IdempotencyOutcome: "none",
		HTTPStatus:         200,
		FinalStatus:        "succeeded",
		StartedAtMs:        time.Now().UnixMilli(),
		EndedAtMs:          time.Now().UnixMilli() + 10,
		DurationMs:         10,
		DetailJSON:         storage.JSONText(`{"request":{"headers":{},"client_category":"other","idempotency_key_present":false,"params":{}},"response":{"http_status":200,"headers":{}},"trace":{"spans":[],"sub_events":[],"stages_truncated":false},"meta":{"source":"historical_imported","snapshot_truncated":false,"stages_truncated":false}}`),
	}
	if err := f.sqlStore.DB().Create(&conflictRow).Error; err != nil {
		t.Fatalf("seed conflict link call row: %v", err)
	}

	// 断言 A：后台恢复不新增客户行，原 http_status 保持冻结，且列表与详情分别展示 HTTP 事实与任务最终事实。
	allAfterRec := f.adminRequest(http.MethodGet, "/api/calls?page=1&page_size=20", cookie, "", nil)
	var allAfter logs.CallRecordsListResponse
	_ = json.Unmarshal(allAfterRec.Body.Bytes(), &allAfter)
	if allAfter.Total != 4 { // multi-1, multi-2, timeout, conflictRow
		t.Fatalf("expected exactly 4 call rows (recovery must not add rows), got %d", allAfter.Total)
	}

	var multi1ID, multi2ID string
	for _, it := range allAfter.Items {
		switch it.RequestID {
		case "req-a15-multi-1":
			multi1ID = it.CallID
			if it.RequestedCount != 2 || it.SucceededCount != 2 || !it.HasImages {
				t.Fatalf("multi-1 counts mismatch: %+v", it)
			}
		case "req-a15-multi-2":
			multi2ID = it.CallID
		case "req-a15-timeout":
			if it.HTTPStatus != frozenHTTPStatus {
				t.Fatalf("timeout http_status mutated after recovery: got %d want %d", it.HTTPStatus, frozenHTTPStatus)
			}
			if it.FinalStatus != "pending_verification" || it.TaskFinalStatus != "succeeded" || !it.HasImages {
				t.Fatalf("timeout row should keep final_status=pending_verification and expose task_final_status=succeeded: %+v", it)
			}
		}
	}

	// 断言 B：一请求多图详情返回 2 张产物，且 original/replay 互列 related_call_ids。
	m1DetailRec := f.adminRequest(http.MethodGet, "/api/calls/"+url.PathEscape(multi1ID), cookie, "", nil)
	var m1Detail logs.CallRecordDetailResponse
	_ = json.Unmarshal(m1DetailRec.Body.Bytes(), &m1Detail)
	if m1Detail.TaskCorrelationStatus != "linked" || m1Detail.Task == nil || len(m1Detail.Task.Images) != 2 {
		t.Fatalf("multi-1 detail should link task with 2 images: status=%q task=%+v", m1Detail.TaskCorrelationStatus, m1Detail.Task)
	}
	if len(m1Detail.RelatedCallIDs) != 1 || m1Detail.RelatedCallIDs[0] != multi2ID {
		t.Fatalf("multi-1 related_call_ids = %v, want [%s]", m1Detail.RelatedCallIDs, multi2ID)
	}

	// 断言 C：超时恢复详情展示原冻结 HTTP + 恢复后任务产物与 2 条恢复事件。
	tDetailRec := f.adminRequest(http.MethodGet, "/api/calls/"+url.PathEscape(timeoutCall.CallID), cookie, "", nil)
	var tDetail logs.CallRecordDetailResponse
	_ = json.Unmarshal(tDetailRec.Body.Bytes(), &tDetail)
	if tDetail.Call.HTTPStatus != frozenHTTPStatus || tDetail.Response.HTTPStatus != frozenHTTPStatus {
		t.Fatalf("detail mutated frozen HTTP status: call=%d resp=%d", tDetail.Call.HTTPStatus, tDetail.Response.HTTPStatus)
	}
	if tDetail.TaskCorrelationStatus != "linked" || tDetail.Task == nil || tDetail.Task.Status != "succeeded" || len(tDetail.Task.Images) != 1 || len(tDetail.Task.RecoveryEvents) != 2 {
		t.Fatalf("recovered task detail incomplete: %+v", tDetail.Task)
	}

	// 断言 D：疑似串联冲突必须被严格拒绝（task_correlation_status=conflict_rejected, task=null）。
	confDetailRec := f.adminRequest(http.MethodGet, "/api/calls/call_a15_conflict_link", cookie, "", nil)
	var confDetail logs.CallRecordDetailResponse
	_ = json.Unmarshal(confDetailRec.Body.Bytes(), &confDetail)
	if confDetail.TaskCorrelationStatus != "conflict_rejected" || confDetail.Task != nil {
		t.Fatalf("conflict call must return conflict_rejected + nil task, got status=%q task=%+v", confDetail.TaskCorrelationStatus, confDetail.Task)
	}
	if confDetail.Meta.Source != "historical_imported" {
		t.Fatalf("historical meta.source = %q, want historical_imported", confDetail.Meta.Source)
	}
}

// ============================================================================
// A16：四线路真实子事件与轮询折叠、清空内存与重启后持久化查详情、无补零、截断可见、/v1/models 无图片区
// ============================================================================
func TestC04_A16_FourLinesRealSubEventsPollCoalescingPersistenceAndTruncation(t *testing.T) {
	goTr := transport.NewGoTransport(transport.GoTransportOptions{DialTimeout: 3 * time.Second})
	t.Cleanup(func() { _ = goTr.Close() })

	outPNG := mustMakeTestPNG(t, 8, 8, color.RGBA{R: 90, G: 160, B: 240, A: 255})
	outB64 := base64.StdEncoding.EncodeToString(outPNG)

	// --- 1. ChatGPT Web + Codex 本地 MockUpstream ---
	cgUp := testkit.NewMockUpstream(t)
	var (
		cgUploadSeq   atomic.Int32
		codexUseURL   atomic.Bool
		cgUploadedMu  sync.Mutex
		cgHasUploaded bool
	)
	cgUp.Handle(http.MethodPost, chatgpt.RequirementsPath+"/prepare", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(transport.JSONBody(map[string]any{
			"arkose":        map[string]any{"required": false},
			"proofofwork":   map[string]any{"required": false},
			"turnstile":     map[string]any{"required": false},
			"prepare_token": "prep-a16",
		}))
	})
	cgUp.Handle(http.MethodPost, chatgpt.RequirementsPath+"/finalize", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(transport.JSONBody(map[string]any{"token": "sentinel-a16", "so_token": "so-a16"}))
	})
	cgUp.Handle(http.MethodPost, chatgpt.FilesPath, func(w http.ResponseWriter, _ *http.Request) {
		id := fmt.Sprintf("file_a16_%02d", cgUploadSeq.Add(1))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(transport.JSONBody(map[string]any{
			"file_id":    id,
			"upload_url": cgUp.BaseURL() + "/upload-blob/" + id,
		}))
	})
	cgUp.Handle(http.MethodPost, chatgpt.ImageConversationPath, func(w http.ResponseWriter, _ *http.Request) {
		cgUploadedMu.Lock()
		_ = cgHasUploaded
		cgUploadedMu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		frame, _ := json.Marshal(map[string]any{
			"conversation_id": "conv-a16",
			"message": map[string]any{
				"author":   map[string]any{"role": "tool"},
				"metadata": map[string]any{"async_task_type": "image_gen"},
				"content": map[string]any{
					"content_type": "multimodal_text",
					"parts": []any{
						map[string]any{"content_type": "image_asset_pointer", "asset_pointer": "sediment://file_out_a16"},
					},
				},
			},
		})
		_, _ = io.WriteString(w, "data: "+string(frame)+"\n\ndata: [DONE]\n\n")
	})
	cgUp.Handle(http.MethodPost, chatgpt.CodexResponsesPath, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		item := map[string]any{
			"id":   "ig_codex_a16",
			"type": "image_generation_call",
		}
		if codexUseURL.Load() {
			item["image_url"] = cgUp.BaseURL() + "/codex-asset/out.png"
		} else {
			item["result"] = outB64
		}
		f1, _ := json.Marshal(map[string]any{"type": "response.created", "response": map[string]any{"id": "resp_a16"}})
		f2, _ := json.Marshal(map[string]any{"type": "response.output_item.done", "item": item})
		f3, _ := json.Marshal(map[string]any{"type": "response.completed", "response": map[string]any{"id": "resp_a16", "output": []any{item}}})
		_, _ = io.WriteString(w, "data: "+string(f1)+"\n\ndata: "+string(f2)+"\n\ndata: "+string(f3)+"\n\ndata: [DONE]\n\n")
	})
	cgUp.SetFallback(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/upload-blob/"):
			cgUploadedMu.Lock()
			cgHasUploaded = true
			cgUploadedMu.Unlock()
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/uploaded"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"success"}`))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, chatgpt.FilesDownloadMetaPath):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(transport.JSONBody(map[string]any{"download_url": cgUp.BaseURL() + "/signed-web/out.png"}))
		case r.Method == http.MethodGet && (strings.HasPrefix(r.URL.Path, "/signed-web/") || strings.HasPrefix(r.URL.Path, "/codex-asset/")):
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(outPNG)
		default:
			http.NotFound(w, r)
		}
	})
	cgReqClient := chatgpt.NewRequirementsClient(goTr, nil)
	cgReqClient.BaseURL = cgUp.BaseURL()
	cgPlugin := chatgpt.Plugin{
		Transport:    goTr,
		Requirements: cgReqClient,
		BaseURL:      cgUp.BaseURL(),
	}

	// --- 2. Vivify 本地 MockUpstream（submit + 3 次 poll 折叠 + download）---
	vvUp := testkit.NewMockUpstream(t)
	var vvPollHits atomic.Int32
	vvUp.Handle(http.MethodPost, "/api/ai/generate", func(w http.ResponseWriter, _ *http.Request) {
		vvPollHits.Store(0)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": map[string]any{"id": "vv_task_a16", "status": "pending"},
		})
	})
	vvUp.Handle(http.MethodPost, "/api/ai/query", func(w http.ResponseWriter, _ *http.Request) {
		n := vvPollHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n < 3 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"id": "vv_task_a16", "status": "processing"},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": map[string]any{
				"id":     "vv_task_a16",
				"status": "completed",
				"taskResult": map[string]any{
					"results": []any{map[string]any{"url": vvUp.BaseURL() + "/vv/out.png"}},
				},
			},
		})
	})
	vvUp.Handle(http.MethodGet, "/vv/out.png", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(outPNG)
	})
	vvPlugin := vivify.NewPlugin(vivify.Config{
		BaseURL:      vvUp.BaseURL(),
		Transport:    goTr,
		PollInterval: 5 * time.Millisecond,
		PollTimeout:  3 * time.Second,
	})

	// --- 3. igly 本地 MockUpstream（sync 无 poll；queued 3 次 poll 折叠）---
	igUp := testkit.NewMockUpstream(t)
	var igPollHits atomic.Int32
	igUp.Handle(http.MethodPost, "/api/trpc/imageGeneration.generate", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `[{"result":{"data":{"json":{"id":"ig-sync-1","status":"completed","imageUrl":"%s/ig/out.png","creditsUsed":10,"newBalance":90}}}}]`, igUp.BaseURL())
	})
	igUp.Handle(http.MethodPost, "/api/trpc/imageGeneration.startQueued", func(w http.ResponseWriter, _ *http.Request) {
		igPollHits.Store(0)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[{"result":{"data":{"json":{"jobId":"ig-job-a16","status":"queued","creditsUsed":15,"newBalance":85}}}}]`)
	})
	igUp.Handle(http.MethodGet, "/api/trpc/imageGeneration.getQueuedStatus", func(w http.ResponseWriter, _ *http.Request) {
		n := igPollHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n < 3 {
			_, _ = io.WriteString(w, `[{"result":{"data":{"json":{"jobId":"ig-job-a16","status":"processing"}}}}]`)
			return
		}
		_, _ = io.WriteString(w, `[{"result":{"data":{"json":{"id":"ig-job-a16","jobId":"ig-job-a16","status":"completed","imageUrl":"/ig/out.png"}}}}]`)
	})
	igUp.Handle(http.MethodGet, "/ig/out.png", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(outPNG)
	})
	igPlugin := igly.New(goTr,
		igly.WithBaseURL(igUp.BaseURL()),
		igly.WithPollInterval(5*time.Millisecond),
		igly.WithPollTimeout(3*time.Second),
	)

	// 真实多渠道调度器（透传 OnSubStage + 额外支持一次截断压力触发）
	var injectOverflowSubEvents atomic.Bool
	realExec := c04FuncExecutor(func(ctx context.Context, req media.ProviderRequest) (media.ProviderOutput, error) {
		if injectOverflowSubEvents.Swap(false) && req.OnSubStage != nil {
			for i := 0; i < observability.DefaultPerCallSubEventsLimit+6; i++ {
				req.OnSubStage(observability.SubStageAuthRefresh, observability.StageStatusStarted, "")
				req.OnSubStage(observability.SubStageAuthRefresh, observability.StageStatusOK, "")
			}
			return media.ProviderOutput{
				UpstreamID: "up_trunc_a16",
				Images:     []media.ProviderImageOutput{{Bytes: outPNG, ContentType: "image/png"}},
			}, nil
		}
		accessToken, _ := req.AccountProviderView["access_token"].(string)
		imgReq := channels.ImageRequest{
			Model:        req.Model.ID,
			Prompt:       req.Prompt,
			Size:         req.Size,
			Quality:      req.Quality,
			N:            req.N,
			Account:      req.AccountProviderView,
			AccessToken:  accessToken,
			LineID:       req.Model.LineID,
			Proxy:        req.ProxyURL,
			RequireProxy: req.RequireProxy,
			OnSubStage:   req.OnSubStage,
		}
		var (
			res channels.MediaResult
			err error
		)
		switch req.Model.ChannelID {
		case "chatgpt":
			if req.Operation == media.OpEdit {
				editImages := make([]channels.InputImage, 0, len(req.Images))
				for _, im := range req.Images {
					editImages = append(editImages, channels.InputImage{
						FileName: im.FileName, Bytes: im.Bytes, ContentType: im.ContentType,
					})
				}
				res, err = cgPlugin.Edit(ctx, channels.EditRequest{ImageRequest: imgReq, Images: editImages})
			} else {
				res, err = cgPlugin.Generate(ctx, imgReq)
			}
		case "vivify":
			res, err = vvPlugin.Generate(ctx, imgReq)
		case "igly":
			res, err = igPlugin.Generate(ctx, imgReq)
		default:
			return media.ProviderOutput{}, fmt.Errorf("unexpected channel %q", req.Model.ChannelID)
		}
		if err != nil {
			return media.ProviderOutput{}, err
		}
		out := media.ProviderOutput{UpstreamID: res.UpstreamID}
		for _, im := range res.Images {
			out.Images = append(out.Images, media.ProviderImageOutput{Bytes: im.Bytes, ContentType: im.ContentType})
		}
		if len(out.Images) == 0 && len(res.Bytes) > 0 {
			out.Images = append(out.Images, media.ProviderImageOutput{Bytes: res.Bytes, ContentType: "image/png"})
		}
		return out, nil
	})

	f := newC04CallsFixture(t, realExec)
	cookie, csrf := f.loginAdmin()
	_, webKeySecret := f.createAPIKey(cookie, csrf, "a16-web", true, []string{"web"})
	_, codexKeySecret := f.createAPIKey(cookie, csrf, "a16-codex", true, []string{"codex"})

	f.addAccount(cookie, csrf, "acc_a16_web", "chatgpt", "web", nil)
	f.addAccount(cookie, csrf, "acc_a16_codex", "chatgpt", "codex", map[string]any{
		"access_token": makeCodexFakeJWT("acct_codex_a16"),
	})
	f.addAccount(cookie, csrf, "acc_a16_vivify", "vivify", "vivify", map[string]any{
		"session_token": "sess_vv_a16",
		"cookie":        vivify.SessionCookieName + "=sess_vv_a16",
	})
	f.addAccount(cookie, csrf, "acc_a16_igly", "igly", "igly", map[string]any{
		"session_token": "sess_ig_a16",
		"cookie":        igly.SessionCookieName + "=sess_ig_a16",
	})

	callGen := func(secret, reqID, model string) {
		t.Helper()
		body := fmt.Sprintf(`{"model":%q,"prompt":"landscape %s","size":"1024x1024","n":1}`, model, reqID)
		req := httptest.NewRequest(http.MethodPost, "http://console.local/v1/images/generations", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+secret)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Request-Id", reqID)
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("callGen %s (%s) = %d: %s", reqID, model, rec.Code, rec.Body.String())
		}
	}

	// 依次跑完四线路全部代表性路径 + /v1/models + 截断测试。
	// 1. Web Generate（无 upload）
	callGen(webKeySecret, "req-a16-web-gen", "gpt-image-2.6")
	// 2. Web Edit（有 upload + requirements + submit + stream + download）
	editBuf, editCT := makeMultipartEditRequest(t, "gpt-image-2.6", "edit sky", outPNG, nil)
	reqEdit := httptest.NewRequest(http.MethodPost, "http://console.local/v1/images/edits", editBuf)
	reqEdit.Header.Set("Authorization", "Bearer "+webKeySecret)
	reqEdit.Header.Set("Content-Type", editCT)
	reqEdit.Header.Set("X-Request-Id", "req-a16-web-edit")
	recEdit := httptest.NewRecorder()
	f.handler.ServeHTTP(recEdit, reqEdit)
	if recEdit.Code != http.StatusOK {
		t.Fatalf("web edit = %d: %s", recEdit.Code, recEdit.Body.String())
	}
	// 3. Codex inline base64（无 upload/requirements/download）
	codexUseURL.Store(false)
	callGen(codexKeySecret, "req-a16-codex-inline", "gpt-image-2.6")
	// 4. Codex URL download（submit + stream + download，无 upload/requirements）
	codexUseURL.Store(true)
	callGen(codexKeySecret, "req-a16-codex-url", "gpt-image-2.6")
	// 5. Vivify async（submit + 3x coalesced poll + download）
	callGen(webKeySecret, "req-a16-vivify-async", "vivify-gpt-image-2")
	// 6. igly sync（submit + download，无 poll）
	callGen(webKeySecret, "req-a16-igly-sync", "igly-flash")
	// 7. igly queued（submit + 3x coalesced poll + download）
	callGen(webKeySecret, "req-a16-igly-queued", "igly-gpt-image-2.5")
	// 8. /v1/models（无图片区）
	reqModels := httptest.NewRequest(http.MethodGet, "http://console.local/v1/models", nil)
	reqModels.Header.Set("Authorization", "Bearer "+webKeySecret)
	reqModels.Header.Set("X-Request-Id", "req-a16-models")
	recModels := httptest.NewRecorder()
	f.handler.ServeHTTP(recModels, reqModels)
	if recModels.Code != http.StatusOK {
		t.Fatalf("/v1/models = %d", recModels.Code)
	}
	// 9. 子事件溢出截断（stages_truncated=true）
	injectOverflowSubEvents.Store(true)
	callGen(webKeySecret, "req-a16-truncated", "gpt-image-2.6")

	f.flushAll()

	// 模拟清空进程内存与进程重启：重置 CallRecorder，关闭原 CallRecords 并基于同一 SQLite 文件重开新实例！
	f.srv.Calls.Reset()
	if err := f.callRecords.Close(context.Background()); err != nil {
		t.Fatalf("close callRecords before simulated restart: %v", err)
	}
	reopened, err := logs.NewSQLCallRecordsDomain(context.Background(), f.sqlStore, logs.SQLCallRecordsConfig{})
	if err != nil {
		t.Fatalf("reopen SQLCallRecordsDomain after restart: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close(context.Background()) })
	f.callRecords = reopened
	f.srv.CallRecords = reopened

	fetchDetailByReqID := func(reqID string) logs.CallRecordDetailResponse {
		t.Helper()
		listRec := f.adminRequest(http.MethodGet, "/api/calls?request_id="+url.QueryEscape(reqID), cookie, "", nil)
		if listRec.Code != http.StatusOK {
			t.Fatalf("list %s = %d", reqID, listRec.Code)
		}
		var lr logs.CallRecordsListResponse
		_ = json.Unmarshal(listRec.Body.Bytes(), &lr)
		if lr.Total != 1 {
			t.Fatalf("list %s total = %d, want 1", reqID, lr.Total)
		}
		dRec := f.adminRequest(http.MethodGet, "/api/calls/"+url.PathEscape(lr.Items[0].CallID), cookie, "", nil)
		if dRec.Code != http.StatusOK {
			t.Fatalf("detail %s = %d: %s", reqID, dRec.Code, dRec.Body.String())
		}
		var dr logs.CallRecordDetailResponse
		_ = json.Unmarshal(dRec.Body.Bytes(), &dr)
		return dr
	}
	subMap := func(d logs.CallRecordDetailResponse) map[string]observability.SubStageEvent {
		m := make(map[string]observability.SubStageEvent, len(d.Trace.SubEvents))
		for _, ev := range d.Trace.SubEvents {
			m[ev.SubStage] = ev
		}
		return m
	}

	// 核验 1：Web Generate -> requirements + submit + stream + download；绝无 upload / poll！
	dWebGen := fetchDetailByReqID("req-a16-web-gen")
	mWebGen := subMap(dWebGen)
	for _, want := range []string{"requirements", "submit", "stream", "download"} {
		if _, ok := mWebGen[want]; !ok {
			t.Fatalf("web generate missing sub_stage %q: %+v", want, dWebGen.Trace.SubEvents)
		}
	}
	for _, absent := range []string{"upload", "poll"} {
		if _, ok := mWebGen[absent]; ok {
			t.Fatalf("web generate MUST NOT fabricate %q: %+v", absent, dWebGen.Trace.SubEvents)
		}
	}

	// 核验 2：Web Edit -> upload + requirements + submit + stream + download！
	dWebEdit := fetchDetailByReqID("req-a16-web-edit")
	mWebEdit := subMap(dWebEdit)
	for _, want := range []string{"upload", "requirements", "submit", "stream", "download"} {
		if _, ok := mWebEdit[want]; !ok {
			t.Fatalf("web edit missing sub_stage %q: %+v", want, dWebEdit.Trace.SubEvents)
		}
	}

	// 核验 3：Codex Inline -> submit + stream；绝无 upload / requirements / download / poll！
	dCodexIn := fetchDetailByReqID("req-a16-codex-inline")
	mCodexIn := subMap(dCodexIn)
	for _, want := range []string{"submit", "stream"} {
		if _, ok := mCodexIn[want]; !ok {
			t.Fatalf("codex inline missing sub_stage %q: %+v", want, dCodexIn.Trace.SubEvents)
		}
	}
	for _, absent := range []string{"upload", "requirements", "download", "poll"} {
		if _, ok := mCodexIn[absent]; ok {
			t.Fatalf("codex inline MUST NOT fabricate %q: %+v", absent, dCodexIn.Trace.SubEvents)
		}
	}

	// 核验 4：Codex URL -> submit + stream + download；绝无 upload / requirements / poll！
	dCodexURL := fetchDetailByReqID("req-a16-codex-url")
	mCodexURL := subMap(dCodexURL)
	for _, want := range []string{"submit", "stream", "download"} {
		if _, ok := mCodexURL[want]; !ok {
			t.Fatalf("codex url missing sub_stage %q: %+v", want, dCodexURL.Trace.SubEvents)
		}
	}
	for _, absent := range []string{"upload", "requirements", "poll"} {
		if _, ok := mCodexURL[absent]; ok {
			t.Fatalf("codex url MUST NOT fabricate %q: %+v", absent, dCodexURL.Trace.SubEvents)
		}
	}

	// 核验 5：Vivify Async -> submit + 折叠 poll(count=3) + download；绝无 upload / stream！
	dVivify := fetchDetailByReqID("req-a16-vivify-async")
	mVivify := subMap(dVivify)
	if mVivify["poll"].Count != 3 {
		t.Fatalf("vivify async poll count = %d, want 3: %+v", mVivify["poll"].Count, dVivify.Trace.SubEvents)
	}
	if _, ok := mVivify["submit"]; !ok {
		t.Fatalf("vivify async missing submit")
	}
	if _, ok := mVivify["download"]; !ok {
		t.Fatalf("vivify async missing download")
	}
	for _, absent := range []string{"upload", "stream"} {
		if _, ok := mVivify[absent]; ok {
			t.Fatalf("vivify async MUST NOT fabricate %q", absent)
		}
	}

	// 核验 6：igly Sync -> submit + download；绝无 poll！
	dIglySync := fetchDetailByReqID("req-a16-igly-sync")
	mIglySync := subMap(dIglySync)
	if _, ok := mIglySync["submit"]; !ok {
		t.Fatalf("igly sync missing submit")
	}
	if _, ok := mIglySync["download"]; !ok {
		t.Fatalf("igly sync missing download")
	}
	if _, ok := mIglySync["poll"]; ok {
		t.Fatalf("igly sync MUST NOT fabricate poll: %+v", dIglySync.Trace.SubEvents)
	}

	// 核验 7：igly Queued -> submit + 折叠 poll(count=3) + download！
	dIglyQ := fetchDetailByReqID("req-a16-igly-queued")
	mIglyQ := subMap(dIglyQ)
	if mIglyQ["poll"].Count != 3 {
		t.Fatalf("igly queued poll count = %d, want 3: %+v", mIglyQ["poll"].Count, dIglyQ.Trace.SubEvents)
	}
	if _, ok := mIglyQ["submit"]; !ok || mIglyQ["download"].SubStage == "" {
		t.Fatalf("igly queued missing submit or download: %+v", dIglyQ.Trace.SubEvents)
	}

	// 核验 8：/v1/models 无图片区（has_images=false, task=nil, task_correlation_status="none"）。
	dModels := fetchDetailByReqID("req-a16-models")
	if dModels.Call.HasImages || dModels.Task != nil || dModels.TaskCorrelationStatus != "none" || dModels.Call.Operation != "models" {
		t.Fatalf("/v1/models detail unexpected: call=%+v status=%q task=%+v", dModels.Call, dModels.TaskCorrelationStatus, dModels.Task)
	}

	// 核验 9：截断标记可见。
	dTrunc := fetchDetailByReqID("req-a16-truncated")
	if !dTrunc.Call.StagesTruncated || !dTrunc.Trace.StagesTruncated || !dTrunc.Meta.StagesTruncated {
		t.Fatalf("expected stages_truncated=true across call/trace/meta: call=%v trace=%v meta=%v",
			dTrunc.Call.StagesTruncated, dTrunc.Trace.StagesTruncated, dTrunc.Meta.StagesTruncated)
	}
}

// ============================================================================
// A17：零秘密泄露（入库/列表/详情/监控/旧日志/运行日志）、白名单头、严格查询门禁、安全清理与 C03 审计隔离
// ============================================================================
func TestC04_A17_SecretZeroLeakageWhitelistAndDeleteAuditIsolation(t *testing.T) {
	const (
		secretCookie    = "SECRET_COOKIE_VAL_9988"
		secretProxyPass = "PROXY_PASS_SECRET_7766"
		secretPrompt    = "TOP_SECRET_PROMPT_NEVER_LOG_5544"
		secretSignedSig = "AMZ_SIGNATURE_SECRET_3322"
		secretIdemKey   = "IDEM_RAW_SECRET_KEY_1100"
		secretUAToken   = "SECRET_UA_TOKEN_2211"
		secretRefresh   = "rt_secret_refresh_token_abcdef123456"
	)
	pngBytes := mustMakeTestPNG(t, 8, 8, color.RGBA{R: 15, G: 15, B: 200, A: 255})
	b64Leak := base64.StdEncoding.EncodeToString(pngBytes)

	var shouldFail atomic.Bool
	exec := c04FuncExecutor(func(_ context.Context, _ media.ProviderRequest) (media.ProviderOutput, error) {
		if shouldFail.Load() {
			return media.ProviderOutput{}, &media.ProviderError{
				FeedbackKind: policy.FeedbackNetworkTemporary,
				Stage:        media.StageConnect,
				StatusCode:   http.StatusBadGateway,
				Code:         media.ErrCodeUpstreamError,
				Message:      fmt.Sprintf("upstream boom Cookie=%s http://puser:%s@127.0.0.1:8888/img?X-Amz-Signature=%s %s data:image/png;base64,%s\r\n\x00", secretCookie, secretProxyPass, secretSignedSig, secretRefresh, b64Leak),
				Err:          &transport.StatusError{Status: http.StatusBadGateway, Message: "upstream boom"},
			}
		}
		return media.ProviderOutput{
			UpstreamID: "up_a17_ok",
			Images:     []media.ProviderImageOutput{{Bytes: pngBytes, ContentType: "image/png"}},
		}, nil
	})

	f := newC04CallsFixture(t, exec)
	cookie, csrf := f.loginAdmin()
	_, keySecret := f.createAPIKey(cookie, csrf, "a17-key", true, nil)
	f.addAccount(cookie, csrf, "acc_a17", "chatgpt", "web", map[string]any{
		"proxy": fmt.Sprintf("http://puser:%s@127.0.0.1:8888", secretProxyPass),
	})

	// 1. 发送成功请求（种入图库、任务、防重、用量、旧日志）与携带全套有毒秘密的失败请求。
	sendEvil := func(reqID string, fail bool) *httptest.ResponseRecorder {
		shouldFail.Store(fail)
		body := fmt.Sprintf(`{"model":"gpt-image-2.6","prompt":%q,"size":"1024x1024","n":1}`, secretPrompt)
		req := httptest.NewRequest(http.MethodPost, "http://console.local/v1/images/generations", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+keySecret)
		req.Header.Set("Content-Type", "application/json; charset=utf-8; boundary=secret-boundary")
		req.Header.Set("Cookie", "session="+secretCookie)
		req.Header.Set("Idempotency-Key", secretIdemKey+"-"+reqID)
		req.Header.Set("User-Agent", "OpenAI/JS 4.70.0 "+secretUAToken)
		req.Header.Set("X-Evil-Long", strings.Repeat("Z", 4096))
		req.Header.Set("X-Request-Id", reqID)
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)
		return rec
	}

	if rec := sendEvil("req-a17-ok", false); rec.Code != http.StatusOK {
		t.Fatalf("a17 ok call = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := sendEvil("req-a17-fail", true); rec.Code != http.StatusBadGateway {
		t.Fatalf("a17 fail call = %d, want 502: %s", rec.Code, rec.Body.String())
	}
	f.flushAll()

	forbiddenSecrets := []string{
		keySecret, secretCookie, secretProxyPass, secretPrompt,
		secretSignedSig, secretIdemKey, secretUAToken, secretRefresh,
		b64Leak[:32], "secret-boundary",
	}

	// 检查面 1：原始 DB jm_call_records 所有列与 detail_json。
	var dbRows []storage.CallRecordRow
	if err := f.sqlStore.DB().Find(&dbRows).Error; err != nil {
		t.Fatalf("query jm_call_records: %v", err)
	}
	if len(dbRows) != 2 {
		t.Fatalf("db jm_call_records count = %d, want 2", len(dbRows))
	}
	rawDBDump, _ := json.Marshal(dbRows)
	for _, sec := range forbiddenSecrets {
		if strings.Contains(string(rawDBDump), sec) {
			t.Fatalf("jm_call_records DB leaked secret %q", sec)
		}
	}

	// 检查面 2 & 3：GET /api/calls、GET /api/calls/:id（以及白名单头、client_category、idempotency_key_present）。
	listRec := f.adminRequest(http.MethodGet, "/api/calls", cookie, "", nil)
	if listRec.Code != http.StatusOK || listRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("GET /api/calls status=%d cache-control=%q", listRec.Code, listRec.Header().Get("Cache-Control"))
	}
	for _, sec := range forbiddenSecrets {
		if strings.Contains(listRec.Body.String(), sec) {
			t.Fatalf("/api/calls leaked secret %q", sec)
		}
	}

	var listResp logs.CallRecordsListResponse
	_ = json.Unmarshal(listRec.Body.Bytes(), &listResp)
	var okCallID, failCallID string
	for _, it := range listResp.Items {
		if it.RequestID == "req-a17-ok" {
			okCallID = it.CallID
		} else if it.RequestID == "req-a17-fail" {
			failCallID = it.CallID
		}
	}

	failDetailRec := f.adminRequest(http.MethodGet, "/api/calls/"+url.PathEscape(failCallID), cookie, "", nil)
	if failDetailRec.Code != http.StatusOK || failDetailRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("GET /api/calls/:id status=%d cc=%q", failDetailRec.Code, failDetailRec.Header().Get("Cache-Control"))
	}
	for _, sec := range forbiddenSecrets {
		if strings.Contains(failDetailRec.Body.String(), sec) {
			t.Fatalf("/api/calls/:id leaked secret %q", sec)
		}
	}
	var failDetail logs.CallRecordDetailResponse
	_ = json.Unmarshal(failDetailRec.Body.Bytes(), &failDetail)
	if failDetail.Request.ClientCategory != "openai-sdk" || !failDetail.Request.IdempotencyKeyPresent {
		t.Fatalf("unexpected request snapshot metadata: %+v", failDetail.Request)
	}
	if ct := failDetail.Request.Headers["content-type"]; ct != "application/json" {
		t.Fatalf("content-type header must strip params/boundary, got %q", ct)
	}
	for badHeader := range failDetail.Request.Headers {
		switch badHeader {
		case "content-type", "accept", "content-length", "x-request-id", "x-trace-id":
		default:
			t.Fatalf("non-whitelisted request header captured: %q", badHeader)
		}
	}

	// 检查面 4 & 5：/api/monitor/realtime、/api/logs、运行日志缓冲零泄露。
	monRec := f.adminRequest(http.MethodGet, "/api/monitor/realtime", cookie, "", nil)
	oldLogsRec := f.adminRequest(http.MethodGet, "/api/logs?type=call", cookie, "", nil)
	runtimeLogRaw, _ := json.Marshal(f.logger.Records(1000))
	allSurfaces := monRec.Body.String() + "\n" + oldLogsRec.Body.String() + "\n" + string(runtimeLogRaw)
	for _, sec := range forbiddenSecrets {
		if strings.Contains(allSurfaces, sec) {
			t.Fatalf("monitor/logs/runtime logger leaked secret %q", sec)
		}
	}

	// 严格门禁：HEAD 无响应体、未知/重复/越界参数 400、未认证与 API Key 调 /api/calls 均为 401。
	headRec := f.adminRequest(http.MethodHead, "/api/calls", cookie, "", nil)
	if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 || headRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("HEAD /api/calls invalid: status=%d len=%d cc=%q", headRec.Code, headRec.Body.Len(), headRec.Header().Get("Cache-Control"))
	}
	headDetailRec := f.adminRequest(http.MethodHead, "/api/calls/"+url.PathEscape(okCallID), cookie, "", nil)
	if headDetailRec.Code != http.StatusOK || headDetailRec.Body.Len() != 0 {
		t.Fatalf("HEAD /api/calls/:id invalid: status=%d len=%d", headDetailRec.Code, headDetailRec.Body.Len())
	}
	for _, badPath := range []string{
		"/api/calls?unknown_param=1",
		"/api/calls?status=failed&status=succeeded",
		"/api/calls?page_size=501",
		"/api/calls?start_ms=2000&end_ms=1000",
		"/api/calls?operation=delete",
		"/api/calls/" + url.PathEscape(okCallID) + "?extra=1",
	} {
		rec := f.adminRequest(http.MethodGet, badPath, cookie, "", nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("GET %s = %d, want 400: %s", badPath, rec.Code, rec.Body.String())
		}
	}
	unauthReq := httptest.NewRequest(http.MethodGet, "http://console.local/api/calls", nil)
	unauthReq.Header.Set("Authorization", "Bearer "+keySecret)
	unauthRec := httptest.NewRecorder()
	f.handler.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("API Key accessing /api/calls = %d, want 401", unauthRec.Code)
	}

	// 记录清理前 6 张保护表行数。
	tableCounts := func() map[string]int64 {
		tables := []string{
			storage.TableImageTasks,
			storage.TableDedupFacts,
			storage.TableChannelUsage,
			storage.TableGalleryItems,
			storage.TableCallLogs,
		}
		out := make(map[string]int64, len(tables))
		for _, tbl := range tables {
			var cnt int64
			_ = f.sqlStore.DB().Table(tbl).Count(&cnt).Error
			out[tbl] = cnt
		}
		return out
	}
	beforeCounts := tableCounts()
	var opsBefore int64
	_ = f.sqlStore.DB().Table(storage.TableAdminOperations).Count(&opsBefore).Error

	// 空范围清理拒绝（400 validation_error）。
	if badDel := f.adminRequest(http.MethodPost, "/api/calls/delete", cookie, csrf, map[string]any{}); badDel.Code != http.StatusBadRequest {
		t.Fatalf("empty delete = %d, want 400", badDel.Code)
	}

	// 合法清理 1 条 jm_call_records 并验证 C03 审计与保护表零改动。
	delRec := f.adminRequest(http.MethodPost, "/api/calls/delete", cookie, csrf, map[string]any{
		"call_ids":        []string{okCallID},
		"idempotency_key": "a17-del-idem-1",
	})
	if delRec.Code != http.StatusOK || delRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("POST /api/calls/delete = %d: %s", delRec.Code, delRec.Body.String())
	}
	var delResp logs.CallRecordsDeleteResponse
	_ = json.Unmarshal(delRec.Body.Bytes(), &delResp)
	if delResp.Removed != 1 || len(delResp.UntouchedDomains) != 6 {
		t.Fatalf("unexpected delete response: %+v", delResp)
	}

	afterCounts := tableCounts()
	for tbl, before := range beforeCounts {
		if afterCounts[tbl] != before {
			t.Fatalf("POST /api/calls/delete modified protected table %s: before=%d after=%d", tbl, before, afterCounts[tbl])
		}
	}

	// 核查 C03 审计表确实新增了 logs.call_records_delete succeeded 记录（且先前旧审计行未被删）。
	var opsAfter int64
	_ = f.sqlStore.DB().Table(storage.TableAdminOperations).Count(&opsAfter).Error
	if opsAfter <= opsBefore {
		t.Fatalf("expected C03 audit rows to grow, before=%d after=%d", opsBefore, opsAfter)
	}
	var delAudit storage.AdminOperationRow
	if err := f.sqlStore.DB().Where("module = ? AND action = ? AND status = ?", "logs", "call_records_delete", "succeeded").First(&delAudit).Error; err != nil {
		t.Fatalf("expected C03 audit row for logs.call_records_delete: %v", err)
	}
}

// ============================================================================
// A18：孤立防重事实、过期/非法裁决令牌、已有结算/图片证据矛盾裁决拦截、allow_retry 零自动提交 + C03 审计
// ============================================================================
func TestC04_A18_PendingVerificationsOrphanDedupStaleTokenConflictAndAllowRetryNoAutoSubmit(t *testing.T) {
	var upstreamHits atomic.Int32
	exec := c04FuncExecutor(func(_ context.Context, _ media.ProviderRequest) (media.ProviderOutput, error) {
		upstreamHits.Add(1)
		return media.ProviderOutput{}, nil
	})
	f := newC04CallsFixture(t, exec)
	cookie, csrf := f.loginAdmin()
	nowS := time.Now().Unix()

	// 1. 播种孤立防重待核验事实（仅存于 jm_dedup_facts，无 jm_image_tasks 行）。
	orphanScope := storage.HashKeySHA256("a18_orphan_scope")
	if err := f.sqlStore.DB().Create(&storage.DedupFactRow{
		TaskID: "task_a18_orphan", ScopeHash: &orphanScope, SettleKey: "settle_orphan",
		CallerKind: "api_key", CallerID: "key_a18", ChannelID: "chatgpt", Model: "gpt-image-2.6",
		Operation: "generate", Status: "pending_verification", OutboundCount: 1,
		SavedImagesJSON: storage.JSONText("[]"), ErrorMessage: storage.JSONText("orphan pending"),
		CreatedAtS: nowS - 60, UpdatedAtS: nowS - 60,
	}).Error; err != nil {
		t.Fatalf("seed orphan dedup: %v", err)
	}

	// 2. 播种已有结算与图片证据的 pending_verification 任务（矛盾裁决必须 409 task_state_conflict）。
	settledScope := storage.HashKeySHA256("a18_settled_scope")
	if err := f.sqlStore.DB().Create(&storage.ImageTaskRow{
		TaskID: "task_a18_settled", ScopeHash: &settledScope, CallerKind: "api_key", CallerID: "key_a18",
		ChannelID: "chatgpt", LineID: "web", Operation: "generate", Model: "gpt-image-2.6",
		Status: "pending_verification", RequestedCount: 1, SucceededCount: 1, OutboundCount: 1,
		UsageRecorded: true, SavedImagesJSON: storage.JSONText(`[{"rel":"2026-06-15/ev.png"}]`),
		ErrorMessage: storage.JSONText("settled"), CreatedAtS: nowS - 40, UpdatedAtS: nowS - 40,
	}).Error; err != nil {
		t.Fatalf("seed settled pending task: %v", err)
	}
	if err := f.sqlStore.DB().Create(&storage.GalleryItemRow{
		RelHash: storage.HashKeySHA256("2026-06-15/ev.png"), Rel: "2026-06-15/ev.png",
		Filename: "ev.png", TaskID: "task_a18_settled", ChannelID: "chatgpt", OwnerKeyID: "key_a18",
		LocalAvailable: true, ExtraJSON: storage.JSONText("{}"),
	}).Error; err != nil {
		t.Fatalf("seed evidence gallery item: %v", err)
	}

	// 3. 播种干净的 pending_verification 任务（允许人工裁决 allow_retry 且零自动提交）。
	cleanScope := storage.HashKeySHA256("a18_clean_scope")
	if err := f.sqlStore.DB().Create(&storage.ImageTaskRow{
		TaskID: "task_a18_clean", ScopeHash: &cleanScope, CallerKind: "api_key", CallerID: "key_a18",
		ChannelID: "chatgpt", LineID: "web", Operation: "generate", Model: "gpt-image-2.6",
		Status: "pending_verification", RequestedCount: 1, SucceededCount: 0, OutboundCount: 1,
		UsageRecorded: false, SavedImagesJSON: storage.JSONText("[]"),
		ErrorMessage: storage.JSONText("timeout"), CreatedAtS: nowS - 20, UpdatedAtS: nowS - 20,
	}).Error; err != nil {
		t.Fatalf("seed clean pending task: %v", err)
	}

	// 步骤 A：GET /api/diagnostics/pending-verifications 可达且返回全部 3 条（含孤立防重项）及有效令牌。
	pvRec := f.adminRequest(http.MethodGet, "/api/diagnostics/pending-verifications", cookie, "", nil)
	if pvRec.Code != http.StatusOK {
		t.Fatalf("GET pending-verifications = %d: %s", pvRec.Code, pvRec.Body.String())
	}
	var pvResp media.PendingVerificationListResult
	if err := json.Unmarshal(pvRec.Body.Bytes(), &pvResp); err != nil {
		t.Fatalf("decode pending-verifications: %v", err)
	}
	tokens := make(map[string]string, len(pvResp.Items))
	for _, it := range pvResp.Items {
		tokens[it.TaskID] = it.ResolutionToken
	}
	for _, wantID := range []string{"task_a18_orphan", "task_a18_settled", "task_a18_clean"} {
		if tokens[wantID] == "" {
			t.Fatalf("pending-verifications missing %q or empty resolution_token: %+v", wantID, pvResp.Items)
		}
	}

	// 步骤 B：非法/过期/错任务裁决令牌必须返回 409 stale_resolution_token。
	badTokRec := f.adminRequest(http.MethodPost, "/api/diagnostics/pending-verifications/task_a18_clean/resolve", cookie, csrf, map[string]any{
		"action":           "allow_retry",
		"resolution_token": "expired-or-tampered-token",
		"reason":           "test stale",
	})
	if badTokRec.Code != http.StatusConflict || !strings.Contains(badTokRec.Body.String(), "stale_resolution_token") {
		t.Fatalf("tampered token = %d body=%s, want 409 stale_resolution_token", badTokRec.Code, badTokRec.Body.String())
	}
	mismatchTokRec := f.adminRequest(http.MethodPost, "/api/diagnostics/pending-verifications/task_a18_clean/resolve", cookie, csrf, map[string]any{
		"action":           "allow_retry",
		"resolution_token": tokens["task_a18_orphan"], // 拿别的任务的令牌
		"reason":           "test cross-task token",
	})
	if mismatchTokRec.Code != http.StatusConflict || !strings.Contains(mismatchTokRec.Body.String(), "stale_resolution_token") {
		t.Fatalf("cross-task token = %d body=%s, want 409 stale_resolution_token", mismatchTokRec.Code, mismatchTokRec.Body.String())
	}

	// 步骤 C：对已有结算与落盘图片证据的任务提交矛盾裁决 allow_retry 必须返回 409 task_state_conflict。
	conflictRec := f.adminRequest(http.MethodPost, "/api/diagnostics/pending-verifications/task_a18_settled/resolve", cookie, csrf, map[string]any{
		"action":           "allow_retry",
		"resolution_token": tokens["task_a18_settled"],
		"reason":           "contradictory negative resolve",
	})
	if conflictRec.Code != http.StatusConflict || !strings.Contains(conflictRec.Body.String(), "task_state_conflict") {
		t.Fatalf("contradictory resolve = %d body=%s, want 409 task_state_conflict", conflictRec.Code, conflictRec.Body.String())
	}

	// 步骤 D：对干净任务执行 allow_retry 裁决成功，且 0 自动出站提交 + 记录 C03 审计。
	okRec := f.adminRequest(http.MethodPost, "/api/diagnostics/pending-verifications/task_a18_clean/resolve", cookie, csrf, map[string]any{
		"action":           "allow_retry",
		"resolution_token": tokens["task_a18_clean"],
		"reason":           "confirmed upstream did not accept",
	})
	if okRec.Code != http.StatusOK {
		t.Fatalf("allow_retry resolve = %d: %s", okRec.Code, okRec.Body.String())
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("allow_retry MUST NOT auto-submit to upstream, got hits=%d", upstreamHits.Load())
	}
	var resolveAudit storage.AdminOperationRow
	if err := f.sqlStore.DB().Where("module = ? AND action = ? AND target_id = ? AND status = ?",
		"diagnostics", "pending_verification_resolve", "task_a18_clean", "succeeded").First(&resolveAudit).Error; err != nil {
		t.Fatalf("expected C03 audit row for diagnostics.pending_verification_resolve: %v", err)
	}
}

func TestC04_ReviewFixes_HTTPRegressionSuite(t *testing.T) {
	// W-5：deriveCallFinalStatus 优先确认已写出 HTTP 2xx / 4xx，仅 499 或 0/503+Canceled 标 cancelled。
	t.Run("W5_deriveCallFinalStatus_precedence", func(t *testing.T) {
		cases := []struct {
			name     string
			status   int
			errCode  string
			reqN     int
			succN    int
			ctxErr   error
			want     string
		}{
			{"200_canceled_after_write", http.StatusOK, "", 1, 1, context.Canceled, "succeeded"},
			{"200_partial_canceled", http.StatusOK, "", 2, 1, context.Canceled, "partial"},
			{"400_canceled_after_write", http.StatusBadRequest, "invalid_request", 1, 0, context.Canceled, "failed"},
			{"401_canceled_after_write", http.StatusUnauthorized, "unauthorized", 0, 0, context.Canceled, "failed"},
			{"502_canceled_after_write", http.StatusBadGateway, "upstream_error", 1, 0, context.Canceled, "failed"},
			{"499_explicit_cancelled", 499, "", 1, 0, nil, "cancelled"},
			{"0_with_canceled", 0, "", 1, 0, context.Canceled, "cancelled"},
			{"503_with_canceled", http.StatusServiceUnavailable, "upstream_error", 1, 0, context.Canceled, "cancelled"},
			{"503_without_canceled", http.StatusServiceUnavailable, "proxy_unavailable", 1, 0, nil, "failed"},
			{"pending_verification_overrides", http.StatusGatewayTimeout, media.ErrCodeVerificationPending, 1, 0, context.Canceled, "pending_verification"},
		}
		for _, tc := range cases {
			if got := deriveCallFinalStatus(tc.status, tc.errCode, tc.reqN, tc.succN, tc.ctxErr); got != tc.want {
				t.Fatalf("[%s] deriveCallFinalStatus = %q, want %q", tc.name, got, tc.want)
			}
		}
	})

	// C-1 + C-2 + W-4 + W-6 + NIT-2 端到端回归。
	t.Run("C1_C2_W4_W6_NIT2_e2e", func(t *testing.T) {
		const (
			atProxyPass = "p@ss@word_9988"
			cookieSec1  = "HTTP_QCOOKIE_SEC_1111"
			cookieSec2  = "HTTP_QCOOKIE_SEC_2222"
			cookieSec3  = "HTTP_QCOOKIE_SEC_3333"
		)
		pngBytes := mustMakeTestPNG(t, 8, 8, color.RGBA{R: 50, G: 120, B: 200, A: 255})
		var mode atomic.Int32 // 0=ok, 1=c1-secret-error, 2=pending-verification
		exec := c04FuncExecutor(func(_ context.Context, _ media.ProviderRequest) (media.ProviderOutput, error) {
			switch mode.Load() {
			case 1:
				return media.ProviderOutput{}, &media.ProviderError{
					FeedbackKind: policy.FeedbackNetworkTemporary,
					Stage:        media.StageConnect,
					StatusCode:   http.StatusBadGateway,
					Code:         media.ErrCodeUpstreamError,
					Message: fmt.Sprintf(
						`dial http://puser:%s@127.0.0.1:8888 failed Cookie="a=1; __Host-sid=%s" "Cookie": "b=2; __Host-sid=%s" Set-Cookie='c=3; sid=%s; HttpOnly'`,
						atProxyPass, cookieSec1, cookieSec2, cookieSec3,
					),
				}
			case 2:
				return media.ProviderOutput{}, &media.ProviderError{
					FeedbackKind:        policy.FeedbackNetworkTemporary,
					Stage:               media.StagePoll,
					StatusCode:          http.StatusGatewayTimeout,
					Code:                media.ErrCodeVerificationPending,
					Message:             "post-submit timeout",
					Accepted:            true,
					UncertainAcceptance: true,
					UpstreamID:          "up_w6_pending",
				}
			default:
				return media.ProviderOutput{
					UpstreamID: "up_reg_ok",
					Images:     []media.ProviderImageOutput{{Bytes: pngBytes, ContentType: "image/png"}},
				}, nil
			}
		})

		f := newC04CallsFixture(t, exec)
		cookie, csrf := f.loginAdmin()
		_, keySecret := f.createAPIKey(cookie, csrf, "reg-key", true, nil)

		sendV1Gen := func(reqID, idemKey, body string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodPost, "http://console.local/v1/images/generations", strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+keySecret)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Request-Id", reqID)
			if idemKey != "" {
				req.Header.Set("Idempotency-Key", idemKey)
			}
			rec := httptest.NewRecorder()
			f.handler.ServeHTTP(rec, req)
			return rec
		}

		// NIT-2a：unknown_model 400 早拒 -> channel_id 必须为空（绝非 "unknown"），line_id 必须为空。
		if rec := sendV1Gen("req-nit2-unknown", "", `{"model":"totally-unknown-model","prompt":"hi"}`); rec.Code != http.StatusBadRequest {
			t.Fatalf("unknown_model = %d, want 400", rec.Code)
		}
		// NIT-2b：chatgpt 无可用账号（未选号前失败）-> channel_id="chatgpt"，line_id 必须为空（绝非 "auto"）。
		if rec := sendV1Gen("req-nit2-noacct", "", `{"model":"gpt-image-2.6","prompt":"hi"}`); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("no-account chatgpt = %d, want 503", rec.Code)
		}

		f.addAccount(cookie, csrf, "acc_reg", "chatgpt", "web", nil)

		// C-1：触发含 @ 代理密码与多段引号 Cookie 的错误。
		mode.Store(1)
		if rec := sendV1Gen("req-c1-err", "", `{"model":"gpt-image-2.6","prompt":"c1 test"}`); rec.Code != http.StatusBadGateway {
			t.Fatalf("c1 error call = %d, want 502", rec.Code)
		}

		// W-6a：先制造 pending_verification，再以相同幂等键重放 -> 409，ingress 阶段必须为 failed 而非 ok！
		mode.Store(2)
		if rec := sendV1Gen("req-w6-pend-1", "idem-w6-pending", `{"model":"gpt-image-2.6","prompt":"w6 pend"}`); rec.Code != http.StatusGatewayTimeout {
			t.Fatalf("w6 pending initial = %d, want 504", rec.Code)
		}
		if rec := sendV1Gen("req-w6-pend-replay", "idem-w6-pending", `{"model":"gpt-image-2.6","prompt":"w6 pend"}`); rec.Code != http.StatusConflict {
			t.Fatalf("w6 pending replay = %d, want 409", rec.Code)
		}

		// W-6b：成功后再重放 -> 200，ingress 阶段必须为 ok！
		mode.Store(0)
		if rec := sendV1Gen("req-w6-ok-1", "idem-w6-ok", `{"model":"gpt-image-2.6","prompt":"w6 ok"}`); rec.Code != http.StatusOK {
			t.Fatalf("w6 ok initial = %d, want 200", rec.Code)
		}
		if rec := sendV1Gen("req-w6-ok-replay", "idem-w6-ok", `{"model":"gpt-image-2.6","prompt":"w6 ok"}`); rec.Code != http.StatusOK {
			t.Fatalf("w6 ok replay = %d, want 200", rec.Code)
		}

		f.flushAll()

		fetchDetail := func(reqID string) logs.CallRecordDetailResponse {
			t.Helper()
			lr := f.adminRequest(http.MethodGet, "/api/calls?request_id="+url.QueryEscape(reqID), cookie, "", nil)
			var listResp logs.CallRecordsListResponse
			_ = json.Unmarshal(lr.Body.Bytes(), &listResp)
			if listResp.Total != 1 {
				t.Fatalf("list %s total=%d, want 1", reqID, listResp.Total)
			}
			dr := f.adminRequest(http.MethodGet, "/api/calls/"+url.PathEscape(listResp.Items[0].CallID), cookie, "", nil)
			if dr.Code != http.StatusOK {
				t.Fatalf("detail %s = %d", reqID, dr.Code)
			}
			var detailResp logs.CallRecordDetailResponse
			_ = json.Unmarshal(dr.Body.Bytes(), &detailResp)
			return detailResp
		}

		// 核验 NIT-2
		dUnknown := fetchDetail("req-nit2-unknown")
		if dUnknown.Call.ChannelID != "" || dUnknown.Call.LineID != "" {
			t.Fatalf("unknown_model polluted channel/line: channel=%q line=%q", dUnknown.Call.ChannelID, dUnknown.Call.LineID)
		}
		dNoAcct := fetchDetail("req-nit2-noacct")
		if dNoAcct.Call.ChannelID != "chatgpt" || dNoAcct.Call.LineID != "" {
			t.Fatalf("pre-selection chatgpt failure polluted line_id: channel=%q line=%q", dNoAcct.Call.ChannelID, dNoAcct.Call.LineID)
		}

		// 核验 C-1 全表面零泄露
		var dbRows []storage.CallRecordRow
		_ = f.sqlStore.DB().Find(&dbRows).Error
		dbDump, _ := json.Marshal(dbRows)
		c1DetailRec := f.adminRequest(http.MethodGet, "/api/calls/"+url.PathEscape(fetchDetail("req-c1-err").Call.CallID), cookie, "", nil)
		allSurfaces := string(dbDump) + "\n" + c1DetailRec.Body.String()
		for _, sec := range []string{atProxyPass, "ss@word_9988", cookieSec1, cookieSec2, cookieSec3} {
			if strings.Contains(allSurfaces, sec) {
				t.Fatalf("C-1 HTTP regression leaked secret %q", sec)
			}
		}

		// 核验 W-6
		dW6Pend := fetchDetail("req-w6-pend-replay")
		if dW6Pend.Call.ErrorStage != observability.StageIngress {
			t.Fatalf("w6 pending replay error_stage=%q, want ingress", dW6Pend.Call.ErrorStage)
		}
		foundIngressFailed := false
		for _, sp := range dW6Pend.Trace.Spans {
			if sp.Stage == observability.StageIngress {
				if sp.Status != observability.StageStatusFailed {
					t.Fatalf("w6 pending replay ingress span status=%q, want failed", sp.Status)
				}
				foundIngressFailed = true
			}
		}
		if !foundIngressFailed {
			t.Fatalf("w6 pending replay missing ingress span: %+v", dW6Pend.Trace.Spans)
		}

		dW6Ok := fetchDetail("req-w6-ok-replay")
		foundIngressOK := false
		for _, sp := range dW6Ok.Trace.Spans {
			if sp.Stage == observability.StageIngress && sp.Status == observability.StageStatusOK {
				foundIngressOK = true
			}
		}
		if !foundIngressOK {
			t.Fatalf("w6 ok replay missing ingress=ok span: %+v", dW6Ok.Trace.Spans)
		}

		// 核验 W-4：HTTP 超大 page=math.MaxInt 返回 200 空列表且准确 total。
		hugeRec := f.adminRequest(http.MethodGet, "/api/calls?page="+strconv.Itoa(math.MaxInt)+"&page_size=50", cookie, "", nil)
		if hugeRec.Code != http.StatusOK {
			t.Fatalf("GET /api/calls huge page = %d: %s", hugeRec.Code, hugeRec.Body.String())
		}
		var hugeResp logs.CallRecordsListResponse
		_ = json.Unmarshal(hugeRec.Body.Bytes(), &hugeResp)
		if hugeResp.Total == 0 || len(hugeResp.Items) != 0 {
			t.Fatalf("huge page unexpected: total=%d items=%d", hugeResp.Total, len(hugeResp.Items))
		}

		// 核验 C-2（HTTP 端到端跨重启重放与异参 0 行 409）。
		cutoff := time.Now().UnixMilli() + 60_000
		firstDelRec := f.adminRequest(http.MethodPost, "/api/calls/delete", cookie, csrf, map[string]any{
			"before_ms":       cutoff,
			"idempotency_key": "http-c2-restart-key",
		})
		if firstDelRec.Code != http.StatusOK {
			t.Fatalf("first HTTP delete = %d: %s", firstDelRec.Code, firstDelRec.Body.String())
		}
		var firstDel logs.CallRecordsDeleteResponse
		_ = json.Unmarshal(firstDelRec.Body.Bytes(), &firstDel)
		if firstDel.Removed == 0 {
			t.Fatalf("expected initial delete to remove >0 rows")
		}

		// 模拟重启重建 SQLCallRecordsDomain（清空内存 d.idem）。
		if err := f.callRecords.Close(context.Background()); err != nil {
			t.Fatalf("close callRecords: %v", err)
		}
		reopened, err := logs.NewSQLCallRecordsDomain(context.Background(), f.sqlStore, logs.SQLCallRecordsConfig{
			FlushInterval: 20 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("reopen callRecords: %v", err)
		}
		t.Cleanup(func() { _ = reopened.Close(context.Background()) })
		f.callRecords = reopened
		f.srv.CallRecords = reopened

		// 重启后再写入一条处于 cutoff 之前的新记录。
		if rec := sendV1Gen("req-c2-post-restart", "", `{"model":"gpt-image-2.6","prompt":"after restart"}`); rec.Code != http.StatusOK {
			t.Fatalf("post-restart gen = %d", rec.Code)
		}
		f.flushAll()

		var opsBeforeReplay int64
		_ = f.sqlStore.DB().Model(&storage.AdminOperationRow{}).Count(&opsBeforeReplay).Error

		// 1) 同参重放 -> 返回原 removed，且不删除重启后的新记录、不新增审计行。
		replayDelRec := f.adminRequest(http.MethodPost, "/api/calls/delete", cookie, csrf, map[string]any{
			"before_ms":       cutoff,
			"idempotency_key": "http-c2-restart-key",
		})
		if replayDelRec.Code != http.StatusOK {
			t.Fatalf("replay HTTP delete = %d: %s", replayDelRec.Code, replayDelRec.Body.String())
		}
		var replayDel logs.CallRecordsDeleteResponse
		_ = json.Unmarshal(replayDelRec.Body.Bytes(), &replayDel)
		if replayDel.Removed != firstDel.Removed {
			t.Fatalf("replay removed=%d, want original %d", replayDel.Removed, firstDel.Removed)
		}
		var postRestartCount int64
		_ = f.sqlStore.DB().Model(&storage.CallRecordRow{}).Count(&postRestartCount).Error
		if postRestartCount != 1 {
			t.Fatalf("restart replay must not delete post-restart row, remaining=%d", postRestartCount)
		}
		var opsAfterReplay int64
		_ = f.sqlStore.DB().Model(&storage.AdminOperationRow{}).Count(&opsAfterReplay).Error
		if opsAfterReplay != opsBeforeReplay {
			t.Fatalf("restart replay created duplicate audit row: before=%d after=%d", opsBeforeReplay, opsAfterReplay)
		}

		// 2) 异参且命中 0 行复用同键 -> 409 idempotency_conflict！
		conflictDelRec := f.adminRequest(http.MethodPost, "/api/calls/delete", cookie, csrf, map[string]any{
			"call_ids":        []string{"call_not_existing_zero_rows"},
			"idempotency_key": "http-c2-restart-key",
		})
		if conflictDelRec.Code != http.StatusConflict || !strings.Contains(conflictDelRec.Body.String(), "idempotency_conflict") {
			t.Fatalf("different-params zero-hit reuse = %d body=%s, want 409 idempotency_conflict", conflictDelRec.Code, conflictDelRec.Body.String())
		}
	})

	// W-1（HTTP 端到端）：代次 1 进入的在途请求在恢复推进到代次 2 并 Resume 后收尾，必须被 Enqueue 按 dropped_paused 丢弃而非写入代次 2 库。
	t.Run("W1_inflight_gen1_request_dropped_after_restore_resume", func(t *testing.T) {
		pngBytes := mustMakeTestPNG(t, 8, 8, color.RGBA{R: 10, G: 180, B: 60, A: 255})
		started := make(chan struct{}, 1)
		release := make(chan struct{})
		exec := c04FuncExecutor(func(_ context.Context, _ media.ProviderRequest) (media.ProviderOutput, error) {
			select {
			case started <- struct{}{}:
			default:
			}
			<-release
			return media.ProviderOutput{
				UpstreamID: "up_w1_inflight",
				Images:     []media.ProviderImageOutput{{Bytes: pngBytes, ContentType: "image/png"}},
			}, nil
		})
		f := newC04CallsFixture(t, exec)
		cookie, csrf := f.loginAdmin()
		_, keySecret := f.createAPIKey(cookie, csrf, "w1-key", true, nil)
		f.addAccount(cookie, csrf, "acc_w1", "chatgpt", "web", nil)

		doneCh := make(chan int, 1)
		go func() {
			req := httptest.NewRequest(http.MethodPost, "http://console.local/v1/images/generations", strings.NewReader(`{"model":"gpt-image-2.6","prompt":"w1 inflight"}`))
			req.Header.Set("Authorization", "Bearer "+keySecret)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Request-Id", "req-w1-gen1-inflight")
			rec := httptest.NewRecorder()
			f.handler.ServeHTTP(rec, req)
			doneCh <- rec.Code
		}()

		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatalf("inflight gen-1 request did not reach executor")
		}

		// 模拟恢复流程：暂停排空 -> 推进 console_generation 至 2 -> Resume 重新开启代次 2 写队列。
		if err := f.callRecords.PauseAndDrain(context.Background()); err != nil {
			t.Fatalf("PauseAndDrain: %v", err)
		}
		if err := f.sqlStore.WithTx(context.Background(), func(tx *gorm.DB) error {
			_, bumpErr := f.sqlStore.BumpConsoleGenerationTx(tx, time.Now().UnixMilli())
			return bumpErr
		}); err != nil {
			t.Fatalf("BumpConsoleGenerationTx: %v", err)
		}
		f.callRecords.Resume()
		if f.callRecords.CurrentGeneration() != 2 {
			t.Fatalf("CurrentGeneration = %d, want 2", f.callRecords.CurrentGeneration())
		}

		// 放行原代次 1 在途请求完成。
		close(release)
		select {
		case code := <-doneCh:
			if code != http.StatusOK {
				t.Fatalf("inflight request status = %d, want 200", code)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("inflight request did not finish")
		}
		f.flushAll()

		// 代次 1 在途请求必须被 Enqueue 丢弃并计入 dropped_paused，绝不能落盘到代次 2！
		var cnt int64
		if err := f.sqlStore.DB().Model(&storage.CallRecordRow{}).Where("request_id = ?", "req-w1-gen1-inflight").Count(&cnt).Error; err != nil {
			t.Fatalf("count jm_call_records: %v", err)
		}
		if cnt != 0 {
			t.Fatalf("gen-1 inflight request leaked into DB after restore resume: count=%d", cnt)
		}
		if h := f.callRecords.CaptureHealth(); h.DroppedPaused < 1 || !h.Degraded {
			t.Fatalf("expected dropped_paused >= 1 & degraded=true, got %+v", h)
		}
	})
}
