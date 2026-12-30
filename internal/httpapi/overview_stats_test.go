package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/logs"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
)

type stubOverviewStatsProvider struct {
	fn func(ctx context.Context, req logs.OverviewStatsRequest) (logs.OverviewStatsResponse, error)
}

func (s stubOverviewStatsProvider) QueryOverviewStats(ctx context.Context, req logs.OverviewStatsRequest) (logs.OverviewStatsResponse, error) {
	return s.fn(ctx, req)
}

func TestParseOverviewStatsQuery_ValidationMatrix(t *testing.T) {
	t.Parallel()
	utc8 := time.FixedZone("Asia/Shanghai", 8*3600)
	// 固定基准时间：2026-03-10 15:20:00 +08:00
	now := time.Date(2026, 3, 10, 15, 20, 0, 0, utc8)

	// 合法用例：24h、单日今日、历史单日、恰好 365 个自然日（2025-03-11 .. 2026-03-10）
	validCases := []struct {
		name      string
		rawQuery  string
		wantMode  string
		wantStart string
		wantEnd   string
	}{
		{name: "24h", rawQuery: "range=24h", wantMode: logs.OverviewRangeMode24h},
		{name: "today_single_day", rawQuery: "start_date=2026-03-10&end_date=2026-03-10", wantMode: logs.OverviewRangeModeDates, wantStart: "2026-03-10", wantEnd: "2026-03-10"},
		{name: "past_multi_day", rawQuery: "start_date=2026-02-28&end_date=2026-03-01", wantMode: logs.OverviewRangeModeDates, wantStart: "2026-02-28", wantEnd: "2026-03-01"},
		{name: "exact_365_days", rawQuery: "start_date=2025-03-11&end_date=2026-03-10", wantMode: logs.OverviewRangeModeDates, wantStart: "2025-03-11", wantEnd: "2026-03-10"},
	}
	for _, tc := range validCases {
		tc := tc
		t.Run("valid_"+tc.name, func(t *testing.T) {
			t.Parallel()
			values, err := url.ParseQuery(tc.rawQuery)
			if err != nil {
				t.Fatalf("url.ParseQuery(%q): %v", tc.rawQuery, err)
			}
			got, err := ParseOverviewStatsQuery(values, now)
			if err != nil {
				t.Fatalf("ParseOverviewStatsQuery(%q) unexpected error: %v", tc.rawQuery, err)
			}
			if got.RangeMode != tc.wantMode || got.StartDate != tc.wantStart || got.EndDate != tc.wantEnd {
				t.Fatalf("got %+v, want mode=%s start=%s end=%s", got, tc.wantMode, tc.wantStart, tc.wantEnd)
			}
		})
	}

	// 非法用例：全部返回 400 OverviewStatsQueryError
	invalidCases := []struct {
		name     string
		rawQuery string
		wantCode string
	}{
		{name: "empty_query", rawQuery: "", wantCode: "missing_range"},
		{name: "unknown_param", rawQuery: "range=24h&foo=bar", wantCode: "unknown_query_param"},
		{name: "invalid_range_7d", rawQuery: "range=7d", wantCode: "invalid_range"},
		{name: "empty_range", rawQuery: "range=", wantCode: "invalid_range"},
		{name: "conflict_range_and_start", rawQuery: "range=24h&start_date=2026-03-01", wantCode: "conflicting_range_params"},
		{name: "conflict_range_and_dates", rawQuery: "range=24h&start_date=2026-03-01&end_date=2026-03-02", wantCode: "conflicting_range_params"},
		{name: "conflict_range_and_empty_end", rawQuery: "range=24h&end_date=", wantCode: "conflicting_range_params"},
		{name: "missing_end_date", rawQuery: "start_date=2026-03-01", wantCode: "missing_date_range"},
		{name: "missing_start_date", rawQuery: "end_date=2026-03-01", wantCode: "missing_date_range"},
		{name: "duplicate_range", rawQuery: "range=24h&range=24h", wantCode: "duplicate_query_param"},
		{name: "duplicate_start_date", rawQuery: "start_date=2026-03-01&start_date=2026-03-02&end_date=2026-03-03", wantCode: "duplicate_query_param"},
		{name: "duplicate_end_date", rawQuery: "start_date=2026-03-01&end_date=2026-03-02&end_date=2026-03-03", wantCode: "duplicate_query_param"},
		{name: "bad_date_format_short", rawQuery: "start_date=2026-3-1&end_date=2026-03-10", wantCode: "invalid_date"},
		{name: "bad_date_feb30", rawQuery: "start_date=2026-02-30&end_date=2026-03-01", wantCode: "invalid_date"},
		{name: "bad_end_date", rawQuery: "start_date=2026-03-01&end_date=not-a-date", wantCode: "invalid_date"},
		{name: "reversed_dates", rawQuery: "start_date=2026-03-10&end_date=2026-03-09", wantCode: "invalid_date_order"},
		{name: "future_end_date", rawQuery: "start_date=2026-03-01&end_date=2026-03-11", wantCode: "future_date_not_allowed"},
		{name: "future_both_dates", rawQuery: "start_date=2026-03-11&end_date=2026-03-12", wantCode: "future_date_not_allowed"},
		{name: "exceeds_365_days_366", rawQuery: "start_date=2025-03-10&end_date=2026-03-10", wantCode: "date_range_too_large"},
		{name: "control_char_in_value", rawQuery: "range=24h%0a", wantCode: "invalid_query_param"},
		{name: "non_ascii_in_value", rawQuery: "range=24h%C2%A0", wantCode: "invalid_query_param"},
	}
	for _, tc := range invalidCases {
		tc := tc
		t.Run("invalid_"+tc.name, func(t *testing.T) {
			t.Parallel()
			values, err := url.ParseQuery(tc.rawQuery)
			if err != nil {
				t.Fatalf("url.ParseQuery(%q): %v", tc.rawQuery, err)
			}
			_, err = ParseOverviewStatsQuery(values, now)
			if err == nil {
				t.Fatalf("ParseOverviewStatsQuery(%q) expected error %q, got nil", tc.rawQuery, tc.wantCode)
			}
			var qErr *OverviewStatsQueryError
			if !errors.As(err, &qErr) {
				t.Fatalf("expected *OverviewStatsQueryError, got %T: %v", err, err)
			}
			if qErr.Code != tc.wantCode {
				t.Fatalf("code = %q, want %q (msg=%q)", qErr.Code, tc.wantCode, qErr.Message)
			}
		})
	}
}

func TestServeOverviewStats_HTTPContractErrorsAndHEAD(t *testing.T) {
	t.Parallel()
	utc8 := time.FixedZone("Asia/Shanghai", 8*3600)
	now := time.Date(2026, 3, 10, 15, 20, 0, 0, utc8)

	// 1. 非法百分号编码 -> 400
	reqBadEnc := httptest.NewRequest(http.MethodGet, "/api/overview/stats?range=%ZZ", nil)
	recBadEnc := httptest.NewRecorder()
	ServeOverviewStats(recBadEnc, reqBadEnc, nil, now)
	if recBadEnc.Code != http.StatusBadRequest {
		t.Fatalf("bad encoding status = %d, want 400", recBadEnc.Code)
	}
	if recBadEnc.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", recBadEnc.Header().Get("Cache-Control"))
	}

	// 2. 不支持的方法 POST -> 405
	reqPost := httptest.NewRequest(http.MethodPost, "/api/overview/stats?range=24h", nil)
	recPost := httptest.NewRecorder()
	ServeOverviewStats(recPost, reqPost, nil, now)
	if recPost.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status = %d, want 405", recPost.Code)
	}

	// 3. 503 错误映射与敏感信息脱敏（绝不回显原始 SQL/凭据）
	errCases := []struct {
		name     string
		provider OverviewStatsProvider
		wantCode string
	}{
		{name: "nil_provider", provider: nil, wantCode: "overview_stats_unavailable"},
		{name: "not_ready", provider: stubOverviewStatsProvider{fn: func(context.Context, logs.OverviewStatsRequest) (logs.OverviewStatsResponse, error) {
			return logs.OverviewStatsResponse{}, logs.ErrCallStatsNotReady
		}}, wantCode: "overview_stats_not_ready"},
		{name: "paused", provider: stubOverviewStatsProvider{fn: func(context.Context, logs.OverviewStatsRequest) (logs.OverviewStatsResponse, error) {
			return logs.OverviewStatsResponse{}, logs.ErrCallStatsPaused
		}}, wantCode: "overview_stats_paused"},
		{name: "busy", provider: stubOverviewStatsProvider{fn: func(context.Context, logs.OverviewStatsRequest) (logs.OverviewStatsResponse, error) {
			return logs.OverviewStatsResponse{}, logs.ErrCallStatsBusy
		}}, wantCode: "overview_stats_busy"},
		{name: "timeout", provider: stubOverviewStatsProvider{fn: func(context.Context, logs.OverviewStatsRequest) (logs.OverviewStatsResponse, error) {
			return logs.OverviewStatsResponse{}, context.DeadlineExceeded
		}}, wantCode: "overview_stats_timeout"},
		{name: "db_secret_error_redacted", provider: stubOverviewStatsProvider{fn: func(context.Context, logs.OverviewStatsRequest) (logs.OverviewStatsResponse, error) {
			return logs.OverviewStatsResponse{}, fmt.Errorf("%w: mysql://root:supersecretpass@127.0.0.1:3306/jm SELECT * FROM jm_call_stats", storage.ErrDatabaseUnavailable)
		}}, wantCode: "overview_stats_unavailable"},
	}

	for _, tc := range errCases {
		tc := tc
		t.Run("err_"+tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(http.MethodGet, "/api/overview/stats?range=24h", nil)
			rec := httptest.NewRecorder()
			ServeOverviewStats(rec, req, tc.provider, now)
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, want 503", rec.Code)
			}
			if rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("Cache-Control = %q, want no-store", rec.Header().Get("Cache-Control"))
			}
			body := rec.Body.String()
			if strings.Contains(body, "supersecretpass") || strings.Contains(body, "SELECT *") {
				t.Fatalf("error body leaked internal SQL/credential: %s", body)
			}
			var payload struct {
				Detail struct {
					Code  string `json:"code"`
					Error string `json:"error"`
				} `json:"detail"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
				t.Fatalf("unmarshal error detail: %v (%s)", err, body)
			}
			if payload.Detail.Code != tc.wantCode || payload.Detail.Error == "" {
				t.Fatalf("detail = %+v, want code=%q non-empty error", payload.Detail, tc.wantCode)
			}
		})
	}

	// 4. 200 GET 正常响应与 HEAD 无响应体
	sampleResp := logs.OverviewStatsResponse{
		Scope:       logs.OverviewStatsScopeDerived,
		RangeMode:   logs.OverviewRangeMode24h,
		Granularity: logs.OverviewGranularityHour,
		Timezone:    logs.OverviewStatsTimezone,
		From:        "2026-03-09T15:20:00+08:00",
		ToExclusive: "2026-03-10T15:20:00+08:00",
		AsOf:        "2026-03-10T15:20:00+08:00",
		Coverage:    logs.OverviewStatsCoverage{Status: storage.CallStatsStatusReady, Complete: true, Generation: 1, BackfillDone: true},
		Totals:      logs.OverviewStatsTotals{Total: 10, Success: 9, Failed: 1},
		Buckets:     []logs.OverviewStatsBucket{},
		Channels:    []logs.OverviewStatsChannelItem{},
		Models:      []logs.OverviewStatsModelItem{},
		ModelSeries: []logs.OverviewStatsModelSeries{},
	}
	okProvider := stubOverviewStatsProvider{
		fn: func(_ context.Context, gotReq logs.OverviewStatsRequest) (logs.OverviewStatsResponse, error) {
			if gotReq.RangeMode != logs.OverviewRangeMode24h {
				t.Errorf("unexpected req passed to provider: %+v", gotReq)
			}
			return sampleResp, nil
		},
	}

	recGet := httptest.NewRecorder()
	ServeOverviewStats(recGet, httptest.NewRequest(http.MethodGet, "/api/overview/stats?range=24h", nil), okProvider, now)
	if recGet.Code != http.StatusOK {
		t.Fatalf("GET status = %d, want 200", recGet.Code)
	}
	if recGet.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("GET Cache-Control = %q, want no-store", recGet.Header().Get("Cache-Control"))
	}
	var gotResp logs.OverviewStatsResponse
	if err := json.Unmarshal(recGet.Body.Bytes(), &gotResp); err != nil {
		t.Fatalf("unmarshal 200 body: %v", err)
	}
	if gotResp.Scope != "derived" || gotResp.Totals.Total != 10 {
		t.Fatalf("unexpected 200 payload: %+v", gotResp)
	}

	recHead := httptest.NewRecorder()
	ServeOverviewStats(recHead, httptest.NewRequest(http.MethodHead, "/api/overview/stats?range=24h", nil), okProvider, now)
	if recHead.Code != http.StatusOK {
		t.Fatalf("HEAD status = %d, want 200", recHead.Code)
	}
	if recHead.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("HEAD Cache-Control = %q, want no-store", recHead.Header().Get("Cache-Control"))
	}
	if recHead.Body.Len() != 0 {
		t.Fatalf("HEAD body must be empty, got %d bytes", recHead.Body.Len())
	}
}

func TestHandleAPIOverviewStatsWithProvider_AdminAuthAndEndToEndEngine(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sb := testkit.NewSandbox(t)

	sqlStore, err := storage.OpenSQL(ctx, storage.SQLOpenOptions{
		Backend:    storage.BackendSQLite,
		SQLitePath: filepath.Join(sb.DataDir, storage.DefaultSQLiteFileName),
		Mode:       storage.OpenModeInitializeFresh,
		InstanceID: "jm_http_overview_stats_01",
		AppVersion: "1.0.0",
	})
	if err != nil {
		t.Fatalf("OpenSQL: %v", err)
	}
	defer func() { _ = sqlStore.Close() }()

	utc8 := time.FixedZone("Asia/Shanghai", 8*3600)
	now := time.Now().In(utc8)
	logTime := now.Add(-15 * time.Minute)

	logsDom, err := logs.NewSQLLogsDomain(ctx, sqlStore, logs.SQLLogsConfig{})
	if err != nil {
		t.Fatalf("NewSQLLogsDomain: %v", err)
	}
	defer func() { _ = logsDom.Close(context.Background()) }()

	if err := logsDom.AppendCall(ctx, map[string]any{
		"id":   "http-e2e-1",
		"time": logTime.Format("2006-01-02 15:04:05"),
		"detail": map[string]any{
			"channel":     "chatgpt",
			"model":       "gpt-image-2.6",
			"status":      "success",
			"duration_ms": 1250,
		},
	}); err != nil {
		t.Fatalf("AppendCall: %v", err)
	}
	if err := logsDom.Flush(ctx); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	engine, err := logs.NewCallStatsEngine(sqlStore, logsDom, logs.CallStatsConfig{})
	if err != nil {
		t.Fatalf("NewCallStatsEngine: %v", err)
	}
	if err := engine.RunOnce(ctx); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	cfgStore, err := config.LoadFromMap(map[string]any{
		"auth-key": "admin-secret-overview-test",
	}, testkit.CleanEnv(nil))
	if err != nil {
		t.Fatalf("LoadFromMap: %v", err)
	}
	srv := NewServer(Options{
		Config:  cfgStore,
		Storage: sqlStore,
	})
	sess, err := srv.sessions().CreateSession()
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// 1. 匿名访问必须 401
	recAnon := httptest.NewRecorder()
	handleAPIOverviewStatsWithProvider(srv, recAnon, httptest.NewRequest(http.MethodGet, "/api/overview/stats?range=24h", nil), engine)
	if recAnon.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous status = %d, want 401", recAnon.Code)
	}

	// 2. 应用 API Key Bearer 头必须 401（身份严格隔离）
	reqBearer := httptest.NewRequest(http.MethodGet, "/api/overview/stats?range=24h", nil)
	reqBearer.Header.Set("Authorization", "Bearer sk-app-key-must-not-access-admin")
	recBearer := httptest.NewRecorder()
	handleAPIOverviewStatsWithProvider(srv, recBearer, reqBearer, engine)
	if recBearer.Code != http.StatusUnauthorized {
		t.Fatalf("bearer API key status = %d, want 401", recBearer.Code)
	}

	// 2.5. 当仅 DomainLogs 未就绪时，即使 OverviewStatsProvider 非空，也必须优先返回 503 business_storage_not_ready。
	reqNotReady := httptest.NewRequest(http.MethodGet, "/api/overview/stats?range=24h", nil)
	reqNotReady.AddCookie(&http.Cookie{Name: auth.DefaultSessionCookieName, Value: sess.ID})
	recNotReady := httptest.NewRecorder()
	handleAPIOverviewStatsWithProvider(srv, recNotReady, reqNotReady, engine)
	if recNotReady.Code != http.StatusServiceUnavailable {
		t.Fatalf("unready DomainLogs status = %d, want 503 (body=%s)", recNotReady.Code, recNotReady.Body.String())
	}
	var notReadyPayload struct {
		Detail struct {
			Code   string `json:"code"`
			Domain string `json:"domain"`
		} `json:"detail"`
	}
	if err := json.Unmarshal(recNotReady.Body.Bytes(), &notReadyPayload); err != nil {
		t.Fatalf("unmarshal not ready body: %v (%s)", err, recNotReady.Body.String())
	}
	if notReadyPayload.Detail.Code != "business_storage_not_ready" || notReadyPayload.Detail.Domain != storage.DomainLogs {
		t.Fatalf("unready DomainLogs detail = %+v, want code=business_storage_not_ready domain=logs", notReadyPayload.Detail)
	}

	// 标记 DomainLogs 就绪后恢复正常 200 查询。
	sqlStore.MarkDomainReady(storage.DomainLogs)

	// 3. 合法管理员 Cookie 返回 200 并准确汇总真实派生统计
	reqAdmin := httptest.NewRequest(http.MethodGet, "/api/overview/stats?range=24h", nil)
	reqAdmin.AddCookie(&http.Cookie{Name: auth.DefaultSessionCookieName, Value: sess.ID})
	recAdmin := httptest.NewRecorder()
	handleAPIOverviewStatsWithProvider(srv, recAdmin, reqAdmin, engine)
	if recAdmin.Code != http.StatusOK {
		t.Fatalf("admin status = %d, want 200 (body=%s)", recAdmin.Code, recAdmin.Body.String())
	}
	if recAdmin.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", recAdmin.Header().Get("Cache-Control"))
	}
	var resp logs.OverviewStatsResponse
	if err := json.Unmarshal(recAdmin.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if resp.Scope != "derived" || !resp.Coverage.Complete || resp.Totals.Total != 1 || resp.Totals.Success != 1 {
		t.Fatalf("unexpected end-to-end overview stats: %+v", resp)
	}
	if resp.Totals.AvgDurationMs == nil || *resp.Totals.AvgDurationMs != 1250.0 {
		t.Fatalf("avg_duration_ms = %v, want 1250.0", resp.Totals.AvgDurationMs)
	}

	// 4. 合法管理员 HEAD 请求返回 200 且空响应体
	reqHead := httptest.NewRequest(http.MethodHead, "/api/overview/stats?range=24h", nil)
	reqHead.AddCookie(&http.Cookie{Name: auth.DefaultSessionCookieName, Value: sess.ID})
	recHead := httptest.NewRecorder()
	handleAPIOverviewStatsWithProvider(srv, recHead, reqHead, engine)
	if recHead.Code != http.StatusOK || recHead.Body.Len() != 0 {
		t.Fatalf("admin HEAD status=%d bodyLen=%d, want 200 / 0", recHead.Code, recHead.Body.Len())
	}
}
