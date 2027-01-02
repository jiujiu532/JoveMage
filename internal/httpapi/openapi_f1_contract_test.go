package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/logs"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
)

const (
	f1ExpectedAdminPaths      = 74
	f1ExpectedAdminOperations = 128
	f1ExpectedCoveredPaths    = 74
	f1ExpectedCoveredOps      = 128
	f1ExpectedCoveredF1Ops    = 18
	f1ExpectedCoveredF2Ops    = 30
	f1ExpectedCoveredF3Ops    = 23
	f1ExpectedCoveredF4Ops    = 27
	f1ExpectedCoveredC02Ops   = 9
	f1ExpectedCoveredC04Ops   = 5
	f1ExpectedCoveredC05Ops   = 5
	f1ExpectedCoveredC06Ops   = 3
	f1ExpectedCoveredC07Ops   = 8
	f1ExpectedCoveredHeadOps  = 40
	f1ExpectedPendingOps      = 0
)

type openAPIOperationKey struct {
	Method string
	Path   string
}

func (k openAPIOperationKey) String() string {
	return k.Method + " " + k.Path
}

type f1CoveredOperation struct {
	Method string `json:"method"`
	Path   string `json:"path"`
}

type f1PendingOperation struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Phase  string `json:"phase"`
}

type f1PendingManifest struct {
	SchemaVersion          int                             `json:"schema_version"`
	BaselineAdminPaths     int                             `json:"baseline_admin_paths"`
	BaselineAdminOps       int                             `json:"baseline_admin_operations"`
	CoveredOperationsCount int                             `json:"covered_operations_count"`
	PendingOperationsCount int                             `json:"pending_operations_count"`
	CoveredPhases          map[string][]f1CoveredOperation `json:"covered_phases"`
	Pending                []f1PendingOperation            `json:"pending"`
}

var f1ValidPendingPhases = map[string]bool{
	"F5": true,
}

var f1ValidUpperHTTPMethods = map[string]bool{
	http.MethodGet:    true,
	http.MethodHead:   true,
	http.MethodPost:   true,
	http.MethodPut:    true,
	http.MethodPatch:  true,
	http.MethodDelete: true,
}

var f1OpenAPIMethodMap = map[string]string{
	"get":     http.MethodGet,
	"head":    http.MethodHead,
	"post":    http.MethodPost,
	"put":     http.MethodPut,
	"patch":   http.MethodPatch,
	"delete":  http.MethodDelete,
	"options": http.MethodOptions,
	"trace":   http.MethodTrace,
}

var f1OpenAPIPathItemMeta = map[string]bool{
	"$ref":        true,
	"summary":     true,
	"description": true,
	"servers":     true,
	"parameters":  true,
}

// TestF1OpenAPIAdminRouteParityAndPartition 校验真实 Gin 管理端路由表与 frontend/openapi/{admin,pending}.json
// 的完整划分一致性（74 路径 / 128 操作，F1 18 + F2 30 + F3 23 + F4 27 + C02 9 + C04 5 + C05 5 + C06 3 + C07 8 = 128 已迁 / 0 待迁，
// 零交叠、零遗漏、零虚构、尾斜杠按组配对、禁止已迁覆盖退回 pending 且 pending 仅允许 F5），
// 并对校验函数本身执行负向内存变异单测确保每条不变量均可捕获漂移。
func TestF1OpenAPIAdminRouteParityAndPartition(t *testing.T) {
	srv := NewServer(Options{})
	actualOps, actualPaths, err := extractCanonicalAdminRoutes(srv.buildEngine().Routes())
	if err != nil {
		t.Fatalf("extractCanonicalAdminRoutes failed: %v", err)
	}

	// 1. 核对真实 Gin 管理端路由基线：74 路径、128 操作（GET 40 / HEAD 40 / POST 41 / PATCH 1 / DELETE 6）。
	if len(actualPaths) != f1ExpectedAdminPaths {
		t.Fatalf("actual admin path count = %d, want %d", len(actualPaths), f1ExpectedAdminPaths)
	}
	if len(actualOps) != f1ExpectedAdminOperations {
		t.Fatalf("actual admin operation count = %d, want %d", len(actualOps), f1ExpectedAdminOperations)
	}
	methodCounts := make(map[string]int)
	for op := range actualOps {
		methodCounts[op.Method]++
	}
	wantMethodCounts := map[string]int{
		http.MethodGet:    40,
		http.MethodHead:   40,
		http.MethodPost:   41,
		http.MethodPatch:  1,
		http.MethodDelete: 6,
	}
	if len(methodCounts) != len(wantMethodCounts) {
		t.Fatalf("actual admin HTTP method set = %v, want %v", methodCounts, wantMethodCounts)
	}
	for method, want := range wantMethodCounts {
		if got := methodCounts[method]; got != want {
			t.Fatalf("actual admin %s count = %d, want %d", method, got, want)
		}
	}

	// 2. 读取仓根 frontend/openapi/admin.json 与 pending.json 并执行正向全量契约校验。
	adminPath := filepath.Join("..", "..", "frontend", "openapi", "admin.json")
	pendingPath := filepath.Join("..", "..", "frontend", "openapi", "pending.json")

	adminRaw, err := os.ReadFile(adminPath)
	if err != nil {
		t.Fatalf("read %s failed: %v", adminPath, err)
	}
	pendingRaw, err := os.ReadFile(pendingPath)
	if err != nil {
		t.Fatalf("read %s failed: %v", pendingPath, err)
	}

	if err := validateF1OpenAPIContract(actualOps, adminRaw, pendingRaw); err != nil {
		t.Fatalf("validateF1OpenAPIContract failed on real openapi artifacts: %v", err)
	}

	// 3. 负向校验单测：仅在内存中变异副本，断言各类契约漂移均能明确返回错误。
	t.Run("negative_mutations/delete_one_method", func(t *testing.T) {
		adminDoc := mustUnmarshalMap(t, adminRaw)
		pendingDoc := mustUnmarshalMap(t, pendingRaw)

		paths := adminDoc["paths"].(map[string]any)
		logsPathItem := paths["/api/logs"].(map[string]any)
		delete(logsPathItem, "head")

		// 同步从 covered_phases.F1 移除该项，确保触发「遗漏操作」而非仅由回归校验拦截。
		coveredPhases := pendingDoc["covered_phases"].(map[string]any)
		coveredPhases["F1"] = removeOpFromJSONList(coveredPhases["F1"].([]any), http.MethodHead, "/api/logs")
		pendingDoc["covered_operations_count"] = float64(f1ExpectedCoveredOps - 1)

		err := validateF1OpenAPIContract(actualOps, mustMarshalJSON(t, adminDoc), mustMarshalJSON(t, pendingDoc))
		if err == nil || !strings.Contains(err.Error(), "missing") {
			t.Fatalf("expected missing operation error after deleting HEAD /api/logs, got: %v", err)
		}
	})

	t.Run("negative_mutations/add_fabricated_admin_operation", func(t *testing.T) {
		adminDoc := mustUnmarshalMap(t, adminRaw)
		paths := adminDoc["paths"].(map[string]any)
		paths["/api/fabricated-ghost"] = map[string]any{
			"get": map[string]any{
				"responses": map[string]any{
					"200": map[string]any{"description": "ghost"},
				},
			},
		}

		err := validateF1OpenAPIContract(actualOps, mustMarshalJSON(t, adminDoc), pendingRaw)
		if err == nil || !strings.Contains(err.Error(), "fabricated") {
			t.Fatalf("expected fabricated operation error for extra admin path, got: %v", err)
		}
	})

	t.Run("negative_mutations/add_fabricated_pending_operation", func(t *testing.T) {
		pendingDoc := mustUnmarshalMap(t, pendingRaw)
		pendingList := pendingDoc["pending"].([]any)
		pendingDoc["pending"] = append(pendingList, map[string]any{
			"method": http.MethodPost,
			"path":   "/api/fabricated-ghost",
			"phase":  "F5",
		})

		err := validateF1OpenAPIContract(actualOps, adminRaw, mustMarshalJSON(t, pendingDoc))
		if err == nil || !strings.Contains(err.Error(), "fabricated") {
			t.Fatalf("expected fabricated operation error for extra pending entry, got: %v", err)
		}
	})

	t.Run("negative_mutations/create_overlap", func(t *testing.T) {
		pendingDoc := mustUnmarshalMap(t, pendingRaw)
		pendingList := pendingDoc["pending"].([]any)
		pendingDoc["pending"] = append(pendingList, map[string]any{
			"method": http.MethodGet,
			"path":   "/api/logs",
			"phase":  "F5",
		})

		err := validateF1OpenAPIContract(actualOps, adminRaw, mustMarshalJSON(t, pendingDoc))
		if err == nil || !strings.Contains(err.Error(), "overlap") {
			t.Fatalf("expected overlap error when GET /api/logs is in both admin and pending, got: %v", err)
		}
	})

	t.Run("negative_mutations/regress_f1_op_to_pending", func(t *testing.T) {
		adminDoc := mustUnmarshalMap(t, adminRaw)
		pendingDoc := mustUnmarshalMap(t, pendingRaw)

		// 把 GET /api/channels 从 admin.json 静默退回 pending，同时维持并集=111、交集=空，
		// 保留 covered_phases.F1 中的既有覆盖记录，验证禁止既有 F1 覆盖退回 pending。
		paths := adminDoc["paths"].(map[string]any)
		channelsItem := paths["/api/channels"].(map[string]any)
		delete(channelsItem, "get")

		pendingList := pendingDoc["pending"].([]any)
		pendingDoc["pending"] = append(pendingList, map[string]any{
			"method": http.MethodGet,
			"path":   "/api/channels",
			"phase":  "F5",
		})
		pendingDoc["covered_operations_count"] = float64(f1ExpectedCoveredOps - 1)
		pendingDoc["pending_operations_count"] = float64(f1ExpectedPendingOps + 1)

		err := validateF1OpenAPIContract(actualOps, mustMarshalJSON(t, adminDoc), mustMarshalJSON(t, pendingDoc))
		if err == nil || !strings.Contains(err.Error(), "covered_phases.F1") {
			t.Fatalf("expected covered_phases.F1 regression error, got: %v", err)
		}
	})

	t.Run("negative_mutations/regress_f2_op_to_pending", func(t *testing.T) {
		adminDoc := mustUnmarshalMap(t, adminRaw)
		pendingDoc := mustUnmarshalMap(t, pendingRaw)

		// 把 GET /api/overview/stats 从 admin.json 静默退回 pending，同时维持并集=111、交集=空，
		// 验证禁止 F2 覆盖操作退回 pending。
		paths := adminDoc["paths"].(map[string]any)
		overviewItem := paths["/api/overview/stats"].(map[string]any)
		delete(overviewItem, "get")

		pendingList := pendingDoc["pending"].([]any)
		pendingDoc["pending"] = append(pendingList, map[string]any{
			"method": http.MethodGet,
			"path":   "/api/overview/stats",
			"phase":  "F5",
		})
		pendingDoc["covered_operations_count"] = float64(f1ExpectedCoveredOps - 1)
		pendingDoc["pending_operations_count"] = float64(f1ExpectedPendingOps + 1)

		err := validateF1OpenAPIContract(actualOps, mustMarshalJSON(t, adminDoc), mustMarshalJSON(t, pendingDoc))
		if err == nil || !strings.Contains(err.Error(), "covered_phases.F2") {
			t.Fatalf("expected covered_phases.F2 regression error, got: %v", err)
		}
	})

	t.Run("negative_mutations/regress_f3_op_to_pending", func(t *testing.T) {
		adminDoc := mustUnmarshalMap(t, adminRaw)
		pendingDoc := mustUnmarshalMap(t, pendingRaw)

		// 把 GET /api/keys 从 admin.json 静默退回 pending，同时维持并集=111、交集=空，
		// 验证禁止 F3 覆盖操作退回 pending。
		paths := adminDoc["paths"].(map[string]any)
		keysItem := paths["/api/keys"].(map[string]any)
		delete(keysItem, "get")

		pendingList := pendingDoc["pending"].([]any)
		pendingDoc["pending"] = append(pendingList, map[string]any{
			"method": http.MethodGet,
			"path":   "/api/keys",
			"phase":  "F5",
		})
		pendingDoc["covered_operations_count"] = float64(f1ExpectedCoveredOps - 1)
		pendingDoc["pending_operations_count"] = float64(f1ExpectedPendingOps + 1)

		err := validateF1OpenAPIContract(actualOps, mustMarshalJSON(t, adminDoc), mustMarshalJSON(t, pendingDoc))
		if err == nil || !strings.Contains(err.Error(), "covered_phases.F3") {
			t.Fatalf("expected covered_phases.F3 regression error, got: %v", err)
		}
	})

	t.Run("negative_mutations/regress_f4_op_to_pending", func(t *testing.T) {
		adminDoc := mustUnmarshalMap(t, adminRaw)
		pendingDoc := mustUnmarshalMap(t, pendingRaw)

		// 把 GET /api/image-tasks 从 admin.json 静默退回 pending，同时维持并集=111、交集=空，
		// 验证禁止 F4 覆盖操作退回 pending。
		paths := adminDoc["paths"].(map[string]any)
		tasksItem := paths["/api/image-tasks"].(map[string]any)
		delete(tasksItem, "get")

		pendingList := pendingDoc["pending"].([]any)
		pendingDoc["pending"] = append(pendingList, map[string]any{
			"method": http.MethodGet,
			"path":   "/api/image-tasks",
			"phase":  "F5",
		})
		pendingDoc["covered_operations_count"] = float64(f1ExpectedCoveredOps - 1)
		pendingDoc["pending_operations_count"] = float64(f1ExpectedPendingOps + 1)

		err := validateF1OpenAPIContract(actualOps, mustMarshalJSON(t, adminDoc), mustMarshalJSON(t, pendingDoc))
		if err == nil || !strings.Contains(err.Error(), "covered_phases.F4") {
			t.Fatalf("expected covered_phases.F4 regression error, got: %v", err)
		}
	})

	t.Run("negative_mutations/regress_c02_op_to_pending", func(t *testing.T) {
		adminDoc := mustUnmarshalMap(t, adminRaw)
		pendingDoc := mustUnmarshalMap(t, pendingRaw)

		// 把 POST /api/account-jobs 从 admin.json 静默退回 pending，验证禁止 C02 覆盖操作退回 pending。
		paths := adminDoc["paths"].(map[string]any)
		jobsItem := paths["/api/account-jobs"].(map[string]any)
		delete(jobsItem, "post")
		if len(jobsItem) == 0 {
			delete(paths, "/api/account-jobs")
		}

		pendingList := pendingDoc["pending"].([]any)
		pendingDoc["pending"] = append(pendingList, map[string]any{
			"method": http.MethodPost,
			"path":   "/api/account-jobs",
			"phase":  "F5",
		})
		pendingDoc["covered_operations_count"] = float64(f1ExpectedCoveredOps - 1)
		pendingDoc["pending_operations_count"] = float64(f1ExpectedPendingOps + 1)

		err := validateF1OpenAPIContract(actualOps, mustMarshalJSON(t, adminDoc), mustMarshalJSON(t, pendingDoc))
		if err == nil || !strings.Contains(err.Error(), "covered_phases.C02") {
			t.Fatalf("expected covered_phases.C02 regression error, got: %v", err)
		}
	})

	t.Run("negative_mutations/regress_c04_op_to_pending", func(t *testing.T) {
		adminDoc := mustUnmarshalMap(t, adminRaw)
		pendingDoc := mustUnmarshalMap(t, pendingRaw)

		// 把 GET /api/calls 从 admin.json 静默退回 pending，验证禁止 C04 覆盖操作退回 pending。
		paths := adminDoc["paths"].(map[string]any)
		callsItem := paths["/api/calls"].(map[string]any)
		delete(callsItem, "get")

		pendingList := pendingDoc["pending"].([]any)
		pendingDoc["pending"] = append(pendingList, map[string]any{
			"method": http.MethodGet,
			"path":   "/api/calls",
			"phase":  "F5",
		})
		pendingDoc["covered_operations_count"] = float64(f1ExpectedCoveredOps - 1)
		pendingDoc["pending_operations_count"] = float64(f1ExpectedPendingOps + 1)

		err := validateF1OpenAPIContract(actualOps, mustMarshalJSON(t, adminDoc), mustMarshalJSON(t, pendingDoc))
		if err == nil || !strings.Contains(err.Error(), "covered_phases.C04") {
			t.Fatalf("expected covered_phases.C04 regression error, got: %v", err)
		}
	})

	t.Run("negative_mutations/regress_c05_op_to_pending", func(t *testing.T) {
		adminDoc := mustUnmarshalMap(t, adminRaw)
		pendingDoc := mustUnmarshalMap(t, pendingRaw)

		// 把 GET /api/images/sync/jobs 从 admin.json 静默退回 pending，验证禁止 C05 覆盖操作退回 pending。
		paths := adminDoc["paths"].(map[string]any)
		jobsItem := paths["/api/images/sync/jobs"].(map[string]any)
		delete(jobsItem, "get")

		pendingList := pendingDoc["pending"].([]any)
		pendingDoc["pending"] = append(pendingList, map[string]any{
			"method": http.MethodGet,
			"path":   "/api/images/sync/jobs",
			"phase":  "F5",
		})
		pendingDoc["covered_operations_count"] = float64(f1ExpectedCoveredOps - 1)
		pendingDoc["pending_operations_count"] = float64(f1ExpectedPendingOps + 1)

		err := validateF1OpenAPIContract(actualOps, mustMarshalJSON(t, adminDoc), mustMarshalJSON(t, pendingDoc))
		if err == nil || !strings.Contains(err.Error(), "covered_phases.C05") {
			t.Fatalf("expected covered_phases.C05 regression error, got: %v", err)
		}
	})

	t.Run("negative_mutations/regress_c06_op_to_pending", func(t *testing.T) {
		adminDoc := mustUnmarshalMap(t, adminRaw)
		pendingDoc := mustUnmarshalMap(t, pendingRaw)

		// 把 GET /api/security/ip-policy 从 admin.json 静默退回 pending，验证禁止 C06 覆盖操作退回 pending。
		paths := adminDoc["paths"].(map[string]any)
		ipPolicyItem := paths["/api/security/ip-policy"].(map[string]any)
		delete(ipPolicyItem, "get")

		pendingList := pendingDoc["pending"].([]any)
		pendingDoc["pending"] = append(pendingList, map[string]any{
			"method": http.MethodGet,
			"path":   "/api/security/ip-policy",
			"phase":  "F5",
		})
		pendingDoc["covered_operations_count"] = float64(f1ExpectedCoveredOps - 1)
		pendingDoc["pending_operations_count"] = float64(f1ExpectedPendingOps + 1)

		err := validateF1OpenAPIContract(actualOps, mustMarshalJSON(t, adminDoc), mustMarshalJSON(t, pendingDoc))
		if err == nil || !strings.Contains(err.Error(), "covered_phases.C06") {
			t.Fatalf("expected covered_phases.C06 regression error, got: %v", err)
		}
	})

	t.Run("negative_mutations/regress_c07_op_to_pending", func(t *testing.T) {
		adminDoc := mustUnmarshalMap(t, adminRaw)
		pendingDoc := mustUnmarshalMap(t, pendingRaw)

		// 把 GET /api/backups 从 admin.json 静默退回 pending，验证禁止 C07 覆盖操作退回 pending。
		paths := adminDoc["paths"].(map[string]any)
		backupsItem := paths["/api/backups"].(map[string]any)
		delete(backupsItem, "get")

		pendingList := pendingDoc["pending"].([]any)
		pendingDoc["pending"] = append(pendingList, map[string]any{
			"method": http.MethodGet,
			"path":   "/api/backups",
			"phase":  "F5",
		})
		pendingDoc["covered_operations_count"] = float64(f1ExpectedCoveredOps - 1)
		pendingDoc["pending_operations_count"] = float64(f1ExpectedPendingOps + 1)

		err := validateF1OpenAPIContract(actualOps, mustMarshalJSON(t, adminDoc), mustMarshalJSON(t, pendingDoc))
		if err == nil || !strings.Contains(err.Error(), "covered_phases.C07") {
			t.Fatalf("expected covered_phases.C07 regression error, got: %v", err)
		}
	})

	t.Run("negative_mutations/pending_with_f2_phase", func(t *testing.T) {
		pendingDoc := mustUnmarshalMap(t, pendingRaw)
		pendingList := pendingDoc["pending"].([]any)
		pendingDoc["pending"] = append(pendingList, map[string]any{
			"method": http.MethodGet,
			"path":   "/api/legacy-probe",
			"phase":  "F2",
		})

		err := validateF1OpenAPIContract(actualOps, adminRaw, mustMarshalJSON(t, pendingDoc))
		if err == nil || !strings.Contains(err.Error(), "invalid phase") {
			t.Fatalf("expected invalid phase error when pending.json contains F2, got: %v", err)
		}
	})

	t.Run("negative_mutations/pending_with_f3_phase", func(t *testing.T) {
		pendingDoc := mustUnmarshalMap(t, pendingRaw)
		pendingList := pendingDoc["pending"].([]any)
		pendingDoc["pending"] = append(pendingList, map[string]any{
			"method": http.MethodGet,
			"path":   "/api/legacy-probe",
			"phase":  "F3",
		})

		err := validateF1OpenAPIContract(actualOps, adminRaw, mustMarshalJSON(t, pendingDoc))
		if err == nil || !strings.Contains(err.Error(), "invalid phase") {
			t.Fatalf("expected invalid phase error when pending.json contains F3, got: %v", err)
		}
	})

	t.Run("negative_mutations/pending_with_f4_phase", func(t *testing.T) {
		pendingDoc := mustUnmarshalMap(t, pendingRaw)
		pendingList := pendingDoc["pending"].([]any)
		pendingDoc["pending"] = append(pendingList, map[string]any{
			"method": http.MethodGet,
			"path":   "/api/legacy-probe",
			"phase":  "F4",
		})

		err := validateF1OpenAPIContract(actualOps, adminRaw, mustMarshalJSON(t, pendingDoc))
		if err == nil || !strings.Contains(err.Error(), "invalid phase") {
			t.Fatalf("expected invalid phase error when pending.json contains F4, got: %v", err)
		}
	})

	t.Run("negative_mutations/head_with_response_content", func(t *testing.T) {
		adminDoc := mustUnmarshalMap(t, adminRaw)
		paths := adminDoc["paths"].(map[string]any)
		statusItem := paths["/auth/status"].(map[string]any)
		headOp := statusItem["head"].(map[string]any)
		responses := headOp["responses"].(map[string]any)
		responses["200"] = map[string]any{
			"description": "illegal head body",
			"content": map[string]any{
				"application/json": map[string]any{
					"schema": map[string]any{"type": "object"},
				},
			},
		}

		err := validateF1OpenAPIContract(actualOps, mustMarshalJSON(t, adminDoc), pendingRaw)
		if err == nil || !strings.Contains(err.Error(), "HEAD") || !strings.Contains(err.Error(), "content") {
			t.Fatalf("expected HEAD response content error, got: %v", err)
		}
	})

	t.Run("negative_mutations/head_with_ref_response_content", func(t *testing.T) {
		adminDoc := mustUnmarshalMap(t, adminRaw)
		comps, ok := adminDoc["components"].(map[string]any)
		if !ok {
			t.Skip("admin.json has no components")
		}
		compResps, ok := comps["responses"].(map[string]any)
		if !ok {
			t.Skip("admin.json has no components.responses")
		}
		// 查找 /auth/status HEAD 200 的本地 $ref 目标并向其注入非法 content 字段。
		paths := adminDoc["paths"].(map[string]any)
		headResp200 := paths["/auth/status"].(map[string]any)["head"].(map[string]any)["responses"].(map[string]any)["200"].(map[string]any)
		ref, _ := headResp200["$ref"].(string)
		const prefix = "#/components/responses/"
		if !strings.HasPrefix(ref, prefix) {
			t.Skip("HEAD /auth/status 200 does not use components.responses $ref")
		}
		target := compResps[strings.TrimPrefix(ref, prefix)].(map[string]any)
		target["content"] = map[string]any{
			"application/json": map[string]any{"schema": map[string]any{"type": "object"}},
		}

		err := validateF1OpenAPIContract(actualOps, mustMarshalJSON(t, adminDoc), pendingRaw)
		if err == nil || !strings.Contains(err.Error(), "HEAD") || !strings.Contains(err.Error(), "content") {
			t.Fatalf("expected HEAD $ref response content error, got: %v", err)
		}
	})

	t.Run("negative_mutations/duplicate_pending_entry", func(t *testing.T) {
		pendingDoc := mustUnmarshalMap(t, pendingRaw)
		pendingList, _ := pendingDoc["pending"].([]any)
		// C07 收口后 pending 清单已为空（0 条），注入两条相同的合成条目验证重复检测仍有效。
		dupEntry := map[string]any{
			"method": "GET",
			"path":   "/api/dup-pending-synthetic",
			"phase":  "F5",
			"reason": "synthetic duplicate test entry",
		}
		pendingDoc["pending"] = append(pendingList, dupEntry, dupEntry)

		err := validateF1OpenAPIContract(actualOps, adminRaw, mustMarshalJSON(t, pendingDoc))
		if err == nil || !strings.Contains(err.Error(), "duplicate") {
			t.Fatalf("expected duplicate pending entry error, got: %v", err)
		}
	})

	t.Run("negative_mutations/duplicate_json_key_in_admin", func(t *testing.T) {
		// 在 raw JSON 顶层注入重复 "openapi" 键，验证流式 JSON 键重复检测器拦截。
		dupRaw := bytes.Replace(adminRaw, []byte(`"openapi":`), []byte(`"openapi": "3.1.0", "openapi":`), 1)
		err := validateF1OpenAPIContract(actualOps, dupRaw, pendingRaw)
		if err == nil || !strings.Contains(err.Error(), "duplicate") {
			t.Fatalf("expected duplicate JSON key error in admin.json, got: %v", err)
		}
	})

	t.Run("negative_mutations/dangling_local_ref", func(t *testing.T) {
		adminDoc := mustUnmarshalMap(t, adminRaw)
		comps := adminDoc["components"].(map[string]any)
		schemas := comps["schemas"].(map[string]any)
		schemas["OkResponse"] = map[string]any{
			"$ref": "#/components/schemas/NonExistentTargetSchema",
		}
		err := validateF1OpenAPIContract(actualOps, mustMarshalJSON(t, adminDoc), pendingRaw)
		if err == nil || !strings.Contains(err.Error(), "unresolvable") {
			t.Fatalf("expected unresolvable local $ref error, got: %v", err)
		}
	})
}

func extractCanonicalAdminRoutes(routes gin.RoutesInfo) (map[openAPIOperationKey]struct{}, map[string]struct{}, error) {
	authCanonical := make(map[openAPIOperationKey]struct{})
	apiCanonical := make(map[openAPIOperationKey]struct{})
	apiAliases := make(map[openAPIOperationKey]struct{})

	for _, r := range routes {
		if r.Method == http.MethodOptions {
			continue
		}
		p := r.Path
		switch {
		case p == "/auth" || strings.HasPrefix(p, "/auth/"):
			if strings.HasSuffix(p, "/") {
				return nil, nil, fmt.Errorf("/auth route must not register trailing-slash alias: %s %s", r.Method, p)
			}
			key := openAPIOperationKey{Method: r.Method, Path: normalizeGinPathParams(p)}
			if _, dup := authCanonical[key]; dup {
				return nil, nil, fmt.Errorf("duplicate /auth route: %s", key)
			}
			authCanonical[key] = struct{}{}

		case p == "/api" || strings.HasPrefix(p, "/api/"):
			if strings.HasSuffix(p, "//") {
				return nil, nil, fmt.Errorf("/api route has double trailing slash: %s %s", r.Method, p)
			}
			if strings.HasSuffix(p, "/") {
				base := strings.TrimSuffix(p, "/")
				key := openAPIOperationKey{Method: r.Method, Path: normalizeGinPathParams(base)}
				if _, dup := apiAliases[key]; dup {
					return nil, nil, fmt.Errorf("duplicate /api trailing-slash alias: %s/", key)
				}
				apiAliases[key] = struct{}{}
			} else {
				key := openAPIOperationKey{Method: r.Method, Path: normalizeGinPathParams(p)}
				if _, dup := apiCanonical[key]; dup {
					return nil, nil, fmt.Errorf("duplicate /api canonical route: %s", key)
				}
				apiCanonical[key] = struct{}{}
			}
		}
	}

	// /api/* 每条规范路由都必须与单尾斜杠别名精确 1:1 配对。
	for key := range apiCanonical {
		if _, ok := apiAliases[key]; !ok {
			return nil, nil, fmt.Errorf("/api canonical route missing trailing-slash alias: %s/", key)
		}
	}
	for key := range apiAliases {
		if _, ok := apiCanonical[key]; !ok {
			return nil, nil, fmt.Errorf("/api trailing-slash alias missing canonical route: %s", key)
		}
	}

	ops := make(map[openAPIOperationKey]struct{}, len(authCanonical)+len(apiCanonical))
	paths := make(map[string]struct{})
	for key := range authCanonical {
		ops[key] = struct{}{}
		paths[key.Path] = struct{}{}
	}
	for key := range apiCanonical {
		ops[key] = struct{}{}
		paths[key.Path] = struct{}{}
	}
	return ops, paths, nil
}

func normalizeGinPathParams(ginPath string) string {
	parts := strings.Split(ginPath, "/")
	for i, seg := range parts {
		if strings.HasPrefix(seg, ":") && len(seg) > 1 {
			parts[i] = "{" + seg[1:] + "}"
		}
	}
	return strings.Join(parts, "/")
}

func validateF1OpenAPIContract(actualOps map[openAPIOperationKey]struct{}, adminRaw, pendingRaw []byte) error {
	if err := checkNoDuplicateJSONKeys(adminRaw); err != nil {
		return fmt.Errorf("admin.json invalid or duplicate keys: %w", err)
	}
	if err := checkNoDuplicateJSONKeys(pendingRaw); err != nil {
		return fmt.Errorf("pending.json invalid or duplicate keys: %w", err)
	}

	var adminDoc map[string]any
	if err := json.Unmarshal(adminRaw, &adminDoc); err != nil {
		return fmt.Errorf("unmarshal admin.json: %w", err)
	}
	version, _ := adminDoc["openapi"].(string)
	if !strings.HasPrefix(version, "3.1.") {
		return fmt.Errorf("admin.json openapi version = %q, want 3.1.x", version)
	}
	if err := checkNoRemoteRefs(adminDoc, adminDoc, "$"); err != nil {
		return fmt.Errorf("admin.json ref policy violation: %w", err)
	}

	rawPaths, ok := adminDoc["paths"].(map[string]any)
	if !ok || len(rawPaths) == 0 {
		return fmt.Errorf("admin.json missing non-empty paths object")
	}

	adminOps := make(map[openAPIOperationKey]struct{})
	adminPaths := make(map[string]struct{})
	headCount := 0
	for pathKey, rawItem := range rawPaths {
		if err := validateCanonicalAdminPath(pathKey); err != nil {
			return fmt.Errorf("admin.json invalid path %q: %w", pathKey, err)
		}
		pathItem, ok := rawItem.(map[string]any)
		if !ok {
			return fmt.Errorf("admin.json path %q must be an object", pathKey)
		}
		adminPaths[pathKey] = struct{}{}
		methodFound := 0
		for key, rawOp := range pathItem {
			if f1OpenAPIPathItemMeta[key] || strings.HasPrefix(key, "x-") {
				continue
			}
			upperMethod, isMethod := f1OpenAPIMethodMap[key]
			if !isMethod {
				return fmt.Errorf("admin.json path %q has unsupported or non-lowercase method key %q", pathKey, key)
			}
			opObj, ok := rawOp.(map[string]any)
			if !ok {
				return fmt.Errorf("admin.json %s %s must be an object", upperMethod, pathKey)
			}
			responses, ok := opObj["responses"].(map[string]any)
			if !ok || len(responses) == 0 {
				return fmt.Errorf("admin.json %s %s missing non-empty responses", upperMethod, pathKey)
			}
			if upperMethod == http.MethodHead {
				headCount++
				if err := checkHeadOperationHasNoContent(adminDoc, pathKey, opObj); err != nil {
					return err
				}
			}
			opKey := openAPIOperationKey{Method: upperMethod, Path: pathKey}
			if _, dup := adminOps[opKey]; dup {
				return fmt.Errorf("admin.json duplicate operation %s", opKey)
			}
			adminOps[opKey] = struct{}{}
			methodFound++
		}
		if methodFound == 0 {
			return fmt.Errorf("admin.json path %q defines zero HTTP operations", pathKey)
		}
	}

	var manifest f1PendingManifest
	if err := json.Unmarshal(pendingRaw, &manifest); err != nil {
		return fmt.Errorf("unmarshal pending.json: %w", err)
	}
	if manifest.SchemaVersion != 1 {
		return fmt.Errorf("pending.json schema_version = %d, want 1", manifest.SchemaVersion)
	}

	pendingOps := make(map[openAPIOperationKey]struct{}, len(manifest.Pending))
	for i, item := range manifest.Pending {
		if !f1ValidUpperHTTPMethods[item.Method] {
			return fmt.Errorf("pending.json pending[%d] invalid method %q", i, item.Method)
		}
		if err := validateCanonicalAdminPath(item.Path); err != nil {
			return fmt.Errorf("pending.json pending[%d] invalid path %q: %w", i, item.Path, err)
		}
		if !f1ValidPendingPhases[item.Phase] {
			return fmt.Errorf("pending.json pending[%d] (%s %s) invalid phase %q, want F5", i, item.Method, item.Path, item.Phase)
		}
		key := openAPIOperationKey{Method: item.Method, Path: item.Path}
		if _, dup := pendingOps[key]; dup {
			return fmt.Errorf("pending.json duplicate pending operation %s", key)
		}
		pendingOps[key] = struct{}{}
	}

	requiredCoveredPhases := []struct {
		name      string
		wantCount int
	}{
		{name: "F1", wantCount: f1ExpectedCoveredF1Ops},
		{name: "F2", wantCount: f1ExpectedCoveredF2Ops},
		{name: "F3", wantCount: f1ExpectedCoveredF3Ops},
		{name: "F4", wantCount: f1ExpectedCoveredF4Ops},
		{name: "C02", wantCount: f1ExpectedCoveredC02Ops},
		{name: "C04", wantCount: f1ExpectedCoveredC04Ops},
		{name: "C05", wantCount: f1ExpectedCoveredC05Ops},
		{name: "C06", wantCount: f1ExpectedCoveredC06Ops},
		{name: "C07", wantCount: f1ExpectedCoveredC07Ops},
	}
	coveredAll := make(map[openAPIOperationKey]struct{}, f1ExpectedCoveredOps)
	coveredByPhase := make(map[string]map[openAPIOperationKey]struct{}, len(requiredCoveredPhases))

	for _, phaseSpec := range requiredCoveredPhases {
		list, hasPhase := manifest.CoveredPhases[phaseSpec.name]
		if !hasPhase || len(list) == 0 {
			return fmt.Errorf("pending.json missing non-empty covered_phases.%s", phaseSpec.name)
		}
		phaseSet := make(map[openAPIOperationKey]struct{}, len(list))
		for i, item := range list {
			if !f1ValidUpperHTTPMethods[item.Method] {
				return fmt.Errorf("pending.json covered_phases.%s[%d] invalid method %q", phaseSpec.name, i, item.Method)
			}
			if err := validateCanonicalAdminPath(item.Path); err != nil {
				return fmt.Errorf("pending.json covered_phases.%s[%d] invalid path %q: %w", phaseSpec.name, i, item.Path, err)
			}
			key := openAPIOperationKey{Method: item.Method, Path: item.Path}
			if _, dup := phaseSet[key]; dup {
				return fmt.Errorf("pending.json duplicate covered_phases.%s operation %s", phaseSpec.name, key)
			}
			if _, dupAcross := coveredAll[key]; dupAcross {
				return fmt.Errorf("pending.json duplicate covered operation across covered_phases: %s", key)
			}
			phaseSet[key] = struct{}{}
			coveredAll[key] = struct{}{}
		}
		coveredByPhase[phaseSpec.name] = phaseSet
	}

	// 1. 零交叠校验：admin ∩ pending == ∅。
	var overlaps []string
	for key := range adminOps {
		if _, inPending := pendingOps[key]; inPending {
			overlaps = append(overlaps, key.String())
		}
	}
	if len(overlaps) > 0 {
		sort.Strings(overlaps)
		return fmt.Errorf("admin and pending overlap (%d): %s", len(overlaps), strings.Join(overlaps, ", "))
	}

	// 2. 防回归校验：covered_phases.F1 / F2 / F3 / F4 全部操作均必须存在于 admin.json，禁止退回 pending。
	for _, phaseSpec := range requiredCoveredPhases {
		var regressed []string
		for key := range coveredByPhase[phaseSpec.name] {
			if _, inAdmin := adminOps[key]; !inAdmin {
				if _, inPending := pendingOps[key]; inPending {
					regressed = append(regressed, key.String()+" (regressed to pending)")
				} else {
					regressed = append(regressed, key.String()+" (missing from admin.json)")
				}
			}
		}
		if len(regressed) > 0 {
			sort.Strings(regressed)
			return fmt.Errorf("covered_phases.%s regression detected (%d): %s", phaseSpec.name, len(regressed), strings.Join(regressed, ", "))
		}
	}

	// 3. 并集完整性校验：admin ∪ pending == 实际 Gin 管理端规范操作集合。
	unionOps := make(map[openAPIOperationKey]struct{}, len(adminOps)+len(pendingOps))
	for key := range adminOps {
		unionOps[key] = struct{}{}
	}
	for key := range pendingOps {
		unionOps[key] = struct{}{}
	}

	var missing []string
	for key := range actualOps {
		if _, ok := unionOps[key]; !ok {
			missing = append(missing, key.String())
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("actual Gin admin routes missing from admin+pending (%d): %s", len(missing), strings.Join(missing, ", "))
	}

	var fabricated []string
	for key := range unionOps {
		if _, ok := actualOps[key]; !ok {
			fabricated = append(fabricated, key.String())
		}
	}
	if len(fabricated) > 0 {
		sort.Strings(fabricated)
		return fmt.Errorf("fabricated/unknown operations not in Gin admin routes (%d): %s", len(fabricated), strings.Join(fabricated, ", "))
	}

	// 4. 校验 admin.json 与 covered_phases 精确双向一致，防止未登记的已覆盖操作漂移。
	for key := range adminOps {
		if _, tracked := coveredAll[key]; !tracked {
			return fmt.Errorf("admin.json operation %s is not tracked in pending.json covered_phases", key)
		}
	}

	// 5. 校验 F1 + F2 + F3 + F4 精确基线规模与元数据字段一致。
	if len(adminPaths) != f1ExpectedCoveredPaths {
		return fmt.Errorf("admin.json path count = %d, want %d", len(adminPaths), f1ExpectedCoveredPaths)
	}
	if len(adminOps) != f1ExpectedCoveredOps {
		return fmt.Errorf("admin.json operation count = %d, want %d", len(adminOps), f1ExpectedCoveredOps)
	}
	if headCount != f1ExpectedCoveredHeadOps {
		return fmt.Errorf("admin.json HEAD operation count = %d, want %d", headCount, f1ExpectedCoveredHeadOps)
	}
	if len(pendingOps) != f1ExpectedPendingOps {
		return fmt.Errorf("pending.json pending operation count = %d, want %d", len(pendingOps), f1ExpectedPendingOps)
	}
	for _, phaseSpec := range requiredCoveredPhases {
		if got := len(coveredByPhase[phaseSpec.name]); got != phaseSpec.wantCount {
			return fmt.Errorf("pending.json covered_phases.%s count = %d, want %d", phaseSpec.name, got, phaseSpec.wantCount)
		}
	}
	if manifest.BaselineAdminPaths != f1ExpectedAdminPaths {
		return fmt.Errorf("pending.json baseline_admin_paths = %d, want %d", manifest.BaselineAdminPaths, f1ExpectedAdminPaths)
	}
	if manifest.BaselineAdminOps != f1ExpectedAdminOperations {
		return fmt.Errorf("pending.json baseline_admin_operations = %d, want %d", manifest.BaselineAdminOps, f1ExpectedAdminOperations)
	}
	if manifest.CoveredOperationsCount != len(adminOps) {
		return fmt.Errorf("pending.json covered_operations_count = %d, want %d", manifest.CoveredOperationsCount, len(adminOps))
	}
	if manifest.PendingOperationsCount != len(pendingOps) {
		return fmt.Errorf("pending.json pending_operations_count = %d, want %d", manifest.PendingOperationsCount, len(pendingOps))
	}
	return nil
}

func validateCanonicalAdminPath(p string) error {
	if !strings.HasPrefix(p, "/auth/") && !strings.HasPrefix(p, "/api/") {
		return fmt.Errorf("must start with /auth/ or /api/")
	}
	if strings.HasSuffix(p, "/") {
		return fmt.Errorf("must not have trailing slash")
	}
	for _, seg := range strings.Split(p, "/") {
		if strings.HasPrefix(seg, ":") {
			return fmt.Errorf("must normalize Gin param %q to {param}", seg)
		}
	}
	return nil
}

func checkHeadOperationHasNoContent(doc map[string]any, pathKey string, opObj map[string]any) error {
	rawResponses, ok := opObj["responses"].(map[string]any)
	if !ok || len(rawResponses) == 0 {
		return fmt.Errorf("HEAD %s missing responses object", pathKey)
	}
	var compResponses map[string]any
	if comps, ok := doc["components"].(map[string]any); ok {
		compResponses, _ = comps["responses"].(map[string]any)
	}
	for statusCode, rawResp := range rawResponses {
		respObj, ok := rawResp.(map[string]any)
		if !ok {
			return fmt.Errorf("HEAD %s response %s must be an object", pathKey, statusCode)
		}
		if _, hasContent := respObj["content"]; hasContent {
			return fmt.Errorf("HEAD %s response %s must not declare content", pathKey, statusCode)
		}
		if ref, ok := respObj["$ref"].(string); ok {
			const prefix = "#/components/responses/"
			if !strings.HasPrefix(ref, prefix) {
				return fmt.Errorf("HEAD %s response %s uses unsupported $ref %q", pathKey, statusCode, ref)
			}
			name := strings.TrimPrefix(ref, prefix)
			target, ok := compResponses[name].(map[string]any)
			if !ok {
				return fmt.Errorf("HEAD %s response %s references missing component %q", pathKey, statusCode, ref)
			}
			if _, hasContent := target["content"]; hasContent {
				return fmt.Errorf("HEAD %s response %s ($ref %s) must not declare content", pathKey, statusCode, ref)
			}
		}
	}
	return nil
}

func checkNoRemoteRefs(root map[string]any, v any, loc string) error {
	switch typed := v.(type) {
	case map[string]any:
		for k, val := range typed {
			childLoc := loc + "." + k
			if k == "$ref" {
				refStr, ok := val.(string)
				if !ok || !strings.HasPrefix(refStr, "#/") {
					return fmt.Errorf("non-local $ref %v at %s", val, childLoc)
				}
				if err := resolveLocalJSONPointer(root, refStr); err != nil {
					return fmt.Errorf("unresolvable local $ref %q at %s: %w", refStr, childLoc, err)
				}
				continue
			}
			if k == "externalValue" {
				return fmt.Errorf("externalValue is forbidden at %s", childLoc)
			}
			if err := checkNoRemoteRefs(root, val, childLoc); err != nil {
				return err
			}
		}
	case []any:
		for i, item := range typed {
			if err := checkNoRemoteRefs(root, item, fmt.Sprintf("%s[%d]", loc, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

func resolveLocalJSONPointer(root map[string]any, pointer string) error {
	if !strings.HasPrefix(pointer, "#/") {
		return fmt.Errorf("pointer must start with #/")
	}
	segs := strings.Split(pointer[2:], "/")
	var cursor any = root
	for _, rawSeg := range segs {
		seg := strings.ReplaceAll(strings.ReplaceAll(rawSeg, "~1", "/"), "~0", "~")
		switch node := cursor.(type) {
		case map[string]any:
			next, ok := node[seg]
			if !ok {
				return fmt.Errorf("missing segment %q", seg)
			}
			cursor = next
		case []any:
			idx, err := strconv.Atoi(seg)
			if err != nil || idx < 0 || idx >= len(node) {
				return fmt.Errorf("array index %q out of range", seg)
			}
			cursor = node[idx]
		default:
			return fmt.Errorf("cannot traverse segment %q on %T", seg, cursor)
		}
	}
	return nil
}

func checkNoDuplicateJSONKeys(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := walkJSONNoDuplicateKeys(dec); err != nil {
		return err
	}
	if tok, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("unexpected trailing JSON token %v (err=%v)", tok, err)
	}
	return nil
}

func walkJSONNoDuplicateKeys(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	return walkJSONToken(dec, tok)
}

func walkJSONToken(dec *json.Decoder, tok json.Token) error {
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := make(map[string]struct{})
		for dec.More() {
			keyTok, err := dec.Token()
			if err != nil {
				return err
			}
			key, ok := keyTok.(string)
			if !ok {
				return fmt.Errorf("expected JSON object key string, got %T", keyTok)
			}
			if _, dup := seen[key]; dup {
				return fmt.Errorf("duplicate JSON key %q", key)
			}
			seen[key] = struct{}{}
			if err := walkJSONNoDuplicateKeys(dec); err != nil {
				return err
			}
		}
		endTok, err := dec.Token()
		if err != nil {
			return err
		}
		if endTok != json.Delim('}') {
			return fmt.Errorf("expected '}', got %v", endTok)
		}
	case '[':
		for dec.More() {
			if err := walkJSONNoDuplicateKeys(dec); err != nil {
				return err
			}
		}
		endTok, err := dec.Token()
		if err != nil {
			return err
		}
		if endTok != json.Delim(']') {
			return fmt.Errorf("expected ']', got %v", endTok)
		}
	}
	return nil
}

func mustUnmarshalMap(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal JSON map: %v", err)
	}
	return out
}

func mustMarshalJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal JSON: %v", err)
	}
	return b
}

func removeOpFromJSONList(list []any, method, path string) []any {
	out := make([]any, 0, len(list))
	for _, entry := range list {
		m, ok := entry.(map[string]any)
		if ok && m["method"] == method && m["path"] == path {
			continue
		}
		out = append(out, entry)
	}
	return out
}

// ============================================================================
// Wire-format contract tests for all 18 F1 operations
// ============================================================================

type f1StubSetupController struct {
	needsSetup  atomic.Bool
	interrupted atomic.Bool
	inProgress  atomic.Bool
	completeFn  func(ctx context.Context, req SetupSubmitRequest) error
}

func (c *f1StubSetupController) Status() SetupStatus {
	if c.interrupted.Load() {
		return SetupStatus{
			Installed:   false,
			NeedsSetup:  false,
			Interrupted: true,
		}
	}
	if !c.needsSetup.Load() {
		return SetupStatus{
			Installed:  true,
			NeedsSetup: false,
		}
	}
	return SetupStatus{
		Installed:  false,
		NeedsSetup: true,
		Database: &SetupDatabaseView{
			Backend:             storage.BackendSQLite,
			BackendManagedByEnv: false,
			DSNManagedByEnv:     false,
			SupportedBackends:   []string{storage.BackendSQLite, storage.BackendMySQL, storage.BackendPostgres},
		},
	}
}

func (c *f1StubSetupController) Complete(ctx context.Context, req SetupSubmitRequest) error {
	if c.interrupted.Load() {
		return &SetupError{Status: http.StatusConflict, Code: "setup_interrupted", Message: "首次安装在中途中断"}
	}
	if c.inProgress.Load() {
		return &SetupError{Status: http.StatusConflict, Code: "setup_in_progress", Message: "已有安装请求正在进行，请勿重复提交"}
	}
	if c.completeFn != nil {
		return c.completeFn(ctx, req)
	}
	c.needsSetup.Store(false)
	return nil
}

type f1StubSQLLogsRepo struct {
	lastQuery logs.LogQuery
	result    logs.LogPageResult
	err       error
}

func (r *f1StubSQLLogsRepo) Generation() uint64 { return 0 }

func (r *f1StubSQLLogsRepo) Delete(context.Context, []string, logs.WriteMeta, logs.Actor) (logs.DeleteResult, error) {
	return logs.DeleteResult{}, nil
}

func (r *f1StubSQLLogsRepo) QueryLogs(_ context.Context, q logs.LogQuery) (logs.LogPageResult, error) {
	r.lastQuery = q
	if r.err != nil {
		return logs.LogPageResult{}, r.err
	}
	return r.result, nil
}

// TestF1OpenAPIWireFormatAll18Operations 通过隔离 httptest.NewRecorder() + 真实 Server.Handler()
// 逐一实测 F1 全部 18 个操作的成功与代表性失败响应，核对状态码、响应头、JSON 字段/类型、错误 detail 信封，
// 以及全部 7 个 HEAD 响应体长度严格为 0。
func TestF1OpenAPIWireFormatAll18Operations(t *testing.T) {
	t.Run("setup_get_head_post_and_uninstalled_status", func(t *testing.T) {
		sb := testkit.NewSandbox(t)
		ctrl := &f1StubSetupController{}
		ctrl.needsSetup.Store(true)

		var srv *Server
		ctrl.completeFn = func(_ context.Context, req SetupSubmitRequest) error {
			store, err := config.LoadFromMap(map[string]any{
				"auth-key": req.AdminPassword,
			}, testkit.CleanEnv(nil))
			if err != nil {
				return err
			}
			ctrl.needsSetup.Store(false)
			srv.ActivateInstalledRuntime(store, storage.Memory{}, nil, "")
			return nil
		}

		srv = NewServer(Options{
			Setup:   ctrl,
			Storage: storage.Unsupported{Kind: storage.BackendSQLite, Reason: "setup_required"},
			WebRoot: sb.WebRoot,
		})
		h := srv.Handler()

		// 1. 待安装态 GET /auth/setup：installed=false, needs_setup=true, database 字段完整，Cache-Control: no-store。
		getRec := httptest.NewRecorder()
		h.ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, "/auth/setup", nil))
		assertStatusAndJSONContentType(t, getRec, http.StatusOK)
		assertHeaderEquals(t, getRec, "Cache-Control", "no-store")
		pendingBody := decodeJSONObject(t, getRec)
		assertBoolField(t, pendingBody, "installed", false)
		assertBoolField(t, pendingBody, "needs_setup", true)
		assertKeyAbsent(t, pendingBody, "interrupted")
		dbView := assertObjectField(t, pendingBody, "database")
		assertStringField(t, dbView, "backend", storage.BackendSQLite)
		assertBoolField(t, dbView, "backend_managed_by_env", false)
		assertBoolField(t, dbView, "dsn_managed_by_env", false)
		backends := assertStringSliceField(t, dbView, "supported_backends")
		if len(backends) != 3 || backends[0] != "sqlite" || backends[1] != "mysql" || backends[2] != "postgres" {
			t.Fatalf("supported_backends = %v, want [sqlite mysql postgres]", backends)
		}

		// 2. 待安装态 HEAD /auth/setup：200，Cache-Control: no-store，响应体严格为 0 字节。
		headRec := httptest.NewRecorder()
		h.ServeHTTP(headRec, httptest.NewRequest(http.MethodHead, "/auth/setup", nil))
		assertHeadEmpty(t, headRec, http.StatusOK)
		assertHeaderEquals(t, headRec, "Cache-Control", "no-store")

		// 3. 未安装态 GET/HEAD /auth/status：503 setup_required（HEAD 0 字节）。
		statusUninstRec := httptest.NewRecorder()
		h.ServeHTTP(statusUninstRec, httptest.NewRequest(http.MethodGet, "/auth/status", nil))
		assertDetailError(t, statusUninstRec, http.StatusServiceUnavailable, "setup_required")

		statusUninstHead := httptest.NewRecorder()
		h.ServeHTTP(statusUninstHead, httptest.NewRequest(http.MethodHead, "/auth/status", nil))
		assertHeadEmpty(t, statusUninstHead, http.StatusServiceUnavailable)

		// 4. POST /auth/setup 缺参 / 未知字段 / 密码过短 / 密码不匹配 -> 400。
		badBodies := []struct {
			name     string
			body     string
			wantCode string
		}{
			{"empty_body", ``, "invalid_request"},
			{"unknown_field_dsn", `{"admin_password":"admin-pass-1234","confirm_password":"admin-pass-1234","database":{"backend":"sqlite","dsn":"sqlite:///tmp/x.db"}}`, "invalid_request"},
			{"short_password", `{"admin_password":"short","confirm_password":"short","database":{"backend":"sqlite"}}`, "validation_error"},
			{"password_mismatch", `{"admin_password":"admin-pass-1234","confirm_password":"other-pass-5678","database":{"backend":"sqlite"}}`, "validation_error"},
		}
		for _, tc := range badBodies {
			req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8000/auth/setup", strings.NewReader(tc.body))
			req.Host = "127.0.0.1:8000"
			req.Header.Set("Origin", "http://127.0.0.1:8000")
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			assertDetailError(t, rec, http.StatusBadRequest, tc.wantCode)
			assertHeaderEquals(t, rec, "Cache-Control", "no-store")
		}

		// 5. POST /auth/setup 跨源 -> 403 origin_forbidden。
		crossReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8000/auth/setup",
			strings.NewReader(`{"admin_password":"admin-pass-1234","confirm_password":"admin-pass-1234","database":{"backend":"sqlite"}}`))
		crossReq.Host = "127.0.0.1:8000"
		crossReq.Header.Set("Origin", "https://evil.example.test")
		crossReq.Header.Set("Content-Type", "application/json")
		crossRec := httptest.NewRecorder()
		h.ServeHTTP(crossRec, crossReq)
		assertDetailError(t, crossRec, http.StatusForbidden, "origin_forbidden")
		assertHeaderEquals(t, crossRec, "Cache-Control", "no-store")

		// 6. POST /auth/setup 安装中并发冲突 -> 409 setup_in_progress。
		ctrl.inProgress.Store(true)
		inProgReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8000/auth/setup",
			strings.NewReader(`{"admin_password":"admin-pass-1234","confirm_password":"admin-pass-1234","database":{"backend":"sqlite"}}`))
		inProgReq.Host = "127.0.0.1:8000"
		inProgReq.Header.Set("Origin", "http://127.0.0.1:8000")
		inProgReq.Header.Set("Content-Type", "application/json")
		inProgRec := httptest.NewRecorder()
		h.ServeHTTP(inProgRec, inProgReq)
		assertDetailError(t, inProgRec, http.StatusConflict, "setup_in_progress")
		assertHeaderEquals(t, inProgRec, "Cache-Control", "no-store")
		ctrl.inProgress.Store(false)

		// 7. POST /auth/setup 成功 -> 200 {ok:true, installed:true, needs_setup:false} 且不签发会话 Cookie。
		okReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8000/auth/setup",
			strings.NewReader(`{"admin_password":"admin-pass-1234","confirm_password":"admin-pass-1234","database":{"backend":"sqlite"}}`))
		okReq.Host = "127.0.0.1:8000"
		okReq.Header.Set("Origin", "http://127.0.0.1:8000")
		okReq.Header.Set("Content-Type", "application/json")
		okRec := httptest.NewRecorder()
		h.ServeHTTP(okRec, okReq)
		assertStatusAndJSONContentType(t, okRec, http.StatusOK)
		assertHeaderEquals(t, okRec, "Cache-Control", "no-store")
		if len(okRec.Result().Cookies()) != 0 {
			t.Fatalf("POST /auth/setup must not issue login cookies, got %d", len(okRec.Result().Cookies()))
		}
		okBody := decodeJSONObject(t, okRec)
		assertBoolField(t, okBody, "ok", true)
		assertBoolField(t, okBody, "installed", true)
		assertBoolField(t, okBody, "needs_setup", false)

		// 8. 已安装后 GET /auth/setup 隐藏 database，HEAD 无正文，POST 返回 409 already_installed。
		installedGetRec := httptest.NewRecorder()
		h.ServeHTTP(installedGetRec, httptest.NewRequest(http.MethodGet, "/auth/setup", nil))
		assertStatusAndJSONContentType(t, installedGetRec, http.StatusOK)
		assertHeaderEquals(t, installedGetRec, "Cache-Control", "no-store")
		installedBody := decodeJSONObject(t, installedGetRec)
		assertBoolField(t, installedBody, "installed", true)
		assertBoolField(t, installedBody, "needs_setup", false)
		assertKeyAbsent(t, installedBody, "database")
		assertKeyAbsent(t, installedBody, "interrupted")

		installedHeadRec := httptest.NewRecorder()
		h.ServeHTTP(installedHeadRec, httptest.NewRequest(http.MethodHead, "/auth/setup", nil))
		assertHeadEmpty(t, installedHeadRec, http.StatusOK)
		assertHeaderEquals(t, installedHeadRec, "Cache-Control", "no-store")

		alreadyPostReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8000/auth/setup",
			strings.NewReader(`{"admin_password":"admin-pass-1234","confirm_password":"admin-pass-1234","database":{"backend":"sqlite"}}`))
		alreadyPostReq.Host = "127.0.0.1:8000"
		alreadyPostReq.Header.Set("Origin", "http://127.0.0.1:8000")
		alreadyPostReq.Header.Set("Content-Type", "application/json")
		alreadyPostRec := httptest.NewRecorder()
		h.ServeHTTP(alreadyPostRec, alreadyPostReq)
		assertDetailError(t, alreadyPostRec, http.StatusConflict, "already_installed")
		assertHeaderEquals(t, alreadyPostRec, "Cache-Control", "no-store")

		// 9. 中断态 GET/HEAD/POST /auth/setup：installed=false, needs_setup=false, interrupted=true；POST 返回 409 setup_interrupted。
		intCtrl := &f1StubSetupController{}
		intCtrl.interrupted.Store(true)
		intSrv := NewServer(Options{
			Setup:   intCtrl,
			Storage: storage.Unsupported{Kind: storage.BackendSQLite, Reason: "setup_interrupted"},
			WebRoot: sb.WebRoot,
		})
		intH := intSrv.Handler()

		intGetRec := httptest.NewRecorder()
		intH.ServeHTTP(intGetRec, httptest.NewRequest(http.MethodGet, "/auth/setup", nil))
		assertStatusAndJSONContentType(t, intGetRec, http.StatusOK)
		assertHeaderEquals(t, intGetRec, "Cache-Control", "no-store")
		intBody := decodeJSONObject(t, intGetRec)
		assertBoolField(t, intBody, "installed", false)
		assertBoolField(t, intBody, "needs_setup", false)
		assertBoolField(t, intBody, "interrupted", true)
		assertKeyAbsent(t, intBody, "database")

		intHeadRec := httptest.NewRecorder()
		intH.ServeHTTP(intHeadRec, httptest.NewRequest(http.MethodHead, "/auth/setup", nil))
		assertHeadEmpty(t, intHeadRec, http.StatusOK)
		assertHeaderEquals(t, intHeadRec, "Cache-Control", "no-store")

		intPostReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8000/auth/setup", strings.NewReader(`{}`))
		intPostReq.Host = "127.0.0.1:8000"
		intPostReq.Header.Set("Origin", "http://127.0.0.1:8000")
		intPostRec := httptest.NewRecorder()
		intH.ServeHTTP(intPostRec, intPostReq)
		assertDetailError(t, intPostRec, http.StatusConflict, "setup_interrupted")
		assertHeaderEquals(t, intPostRec, "Cache-Control", "no-store")
	})

	t.Run("auth_status_login_logout_and_password_reset", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "config.json")
		const initialPassword = "initial-admin-pass-123"
		const rotatedPassword = "rotated-admin-pass-456"
		if err := os.WriteFile(cfgPath, []byte(`{"auth-key":"`+initialPassword+`"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		store, err := config.Load(config.LoadOptions{
			Path:    cfgPath,
			Version: "3.1.0-f1test",
			Env:     testkit.CleanEnv(nil),
		})
		if err != nil {
			t.Fatal(err)
		}
		sessions := auth.NewSessionManager(auth.SessionOptions{
			MaxLoginFailures: 3,
			LockoutWindow:    30 * time.Second,
		})
		h := NewServer(Options{
			Config:   store,
			Sessions: sessions,
			Logger:   observability.NewLogger(nil),
			Storage:  storage.Memory{},
		}).Handler()

		// 1. 未登录 GET/HEAD /auth/status：200 {ok:false, authenticated:false} 且不含 version/csrf_token；HEAD 0 字节。
		unauthStatusRec := httptest.NewRecorder()
		h.ServeHTTP(unauthStatusRec, httptest.NewRequest(http.MethodGet, "/auth/status", nil))
		assertStatusAndJSONContentType(t, unauthStatusRec, http.StatusOK)
		unauthStatus := decodeJSONObject(t, unauthStatusRec)
		assertBoolField(t, unauthStatus, "ok", false)
		assertBoolField(t, unauthStatus, "authenticated", false)
		assertKeyAbsent(t, unauthStatus, "version")
		assertKeyAbsent(t, unauthStatus, "csrf_token")

		unauthStatusHead := httptest.NewRecorder()
		h.ServeHTTP(unauthStatusHead, httptest.NewRequest(http.MethodHead, "/auth/status", nil))
		assertHeadEmpty(t, unauthStatusHead, http.StatusOK)

		// 2. POST /auth/login 错误密码 -> 401 invalid_credentials；连续失败触发 429 rate_limited 且带正整数 Retry-After。
		for attempt := 1; attempt <= 3; attempt++ {
			req := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(`{"password":"wrong-password"}`))
			req.Header.Set("Content-Type", "application/json")
			req.RemoteAddr = "10.99.0.1:41000"
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			assertDetailError(t, rec, http.StatusUnauthorized, "invalid_credentials")
		}
		rateReq := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(`{"password":"`+initialPassword+`"}`))
		rateReq.Header.Set("Content-Type", "application/json")
		rateReq.RemoteAddr = "10.99.0.1:41000"
		rateRec := httptest.NewRecorder()
		h.ServeHTTP(rateRec, rateReq)
		assertDetailError(t, rateRec, http.StatusTooManyRequests, "rate_limited")
		retryAfterRaw := strings.TrimSpace(rateRec.Header().Get("Retry-After"))
		retryAfterSecs, convErr := strconv.Atoi(retryAfterRaw)
		if convErr != nil || retryAfterSecs <= 0 {
			t.Fatalf("429 Retry-After = %q, want positive integer seconds", retryAfterRaw)
		}

		// 3. POST /auth/login 成功 -> 200 {ok:true, authenticated:true, csrf_token, version} + HttpOnly Set-Cookie。
		cookie1, csrf1, loginPayload := performF1AdminLogin(t, h, initialPassword, "10.99.0.2:41001")
		assertBoolField(t, loginPayload, "ok", true)
		assertBoolField(t, loginPayload, "authenticated", true)
		assertStringField(t, loginPayload, "version", "3.1.0-f1test")
		if csrf1 == "" {
			t.Fatalf("login csrf_token must be non-empty")
		}
		if !cookie1.HttpOnly || strings.TrimSpace(cookie1.Value) == "" {
			t.Fatalf("login Set-Cookie must be HttpOnly with non-empty value: %+v", cookie1)
		}

		// 4. 已登录 GET/HEAD /auth/status：200 {ok:true, authenticated:true, csrf_token, version}；HEAD 0 字节。
		authStatusReq := httptest.NewRequest(http.MethodGet, "/auth/status", nil)
		authStatusReq.AddCookie(cookie1)
		authStatusRec := httptest.NewRecorder()
		h.ServeHTTP(authStatusRec, authStatusReq)
		assertStatusAndJSONContentType(t, authStatusRec, http.StatusOK)
		authStatus := decodeJSONObject(t, authStatusRec)
		assertBoolField(t, authStatus, "ok", true)
		assertBoolField(t, authStatus, "authenticated", true)
		assertStringField(t, authStatus, "csrf_token", csrf1)
		assertStringField(t, authStatus, "version", "3.1.0-f1test")

		authStatusHeadReq := httptest.NewRequest(http.MethodHead, "/auth/status", nil)
		authStatusHeadReq.AddCookie(cookie1)
		authStatusHeadRec := httptest.NewRecorder()
		h.ServeHTTP(authStatusHeadRec, authStatusHeadReq)
		assertHeadEmpty(t, authStatusHeadRec, http.StatusOK)

		// 5. POST /auth/logout：缺 CSRF 403 csrf_missing、错 CSRF 403 csrf_invalid、跨 Origin 403 origin_forbidden。
		logoutNoCSRF := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8000/auth/logout", nil)
		logoutNoCSRF.Host = "127.0.0.1:8000"
		logoutNoCSRF.Header.Set("Origin", "http://127.0.0.1:8000")
		logoutNoCSRF.AddCookie(cookie1)
		recNoCSRF := httptest.NewRecorder()
		h.ServeHTTP(recNoCSRF, logoutNoCSRF)
		assertDetailError(t, recNoCSRF, http.StatusForbidden, "csrf_missing")

		logoutBadCSRF := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8000/auth/logout", nil)
		logoutBadCSRF.Host = "127.0.0.1:8000"
		logoutBadCSRF.Header.Set("Origin", "http://127.0.0.1:8000")
		logoutBadCSRF.Header.Set(auth.CSRFHeaderName, "wrong-csrf-token")
		logoutBadCSRF.AddCookie(cookie1)
		recBadCSRF := httptest.NewRecorder()
		h.ServeHTTP(recBadCSRF, logoutBadCSRF)
		assertDetailError(t, recBadCSRF, http.StatusForbidden, "csrf_invalid")

		logoutCrossOrigin := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8000/auth/logout", nil)
		logoutCrossOrigin.Host = "127.0.0.1:8000"
		logoutCrossOrigin.Header.Set("Origin", "https://evil.example.test")
		logoutCrossOrigin.Header.Set(auth.CSRFHeaderName, csrf1)
		logoutCrossOrigin.AddCookie(cookie1)
		recCrossOrigin := httptest.NewRecorder()
		h.ServeHTTP(recCrossOrigin, logoutCrossOrigin)
		assertDetailError(t, recCrossOrigin, http.StatusForbidden, "origin_forbidden")

		// 6. POST /auth/logout 成功 -> 200 {ok:true} 且撤销会话（再查 status 返回 authenticated:false）。
		logoutOK := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8000/auth/logout", nil)
		logoutOK.Host = "127.0.0.1:8000"
		logoutOK.Header.Set("Origin", "http://127.0.0.1:8000")
		logoutOK.Header.Set(auth.CSRFHeaderName, csrf1)
		logoutOK.AddCookie(cookie1)
		recLogoutOK := httptest.NewRecorder()
		h.ServeHTTP(recLogoutOK, logoutOK)
		assertStatusAndJSONContentType(t, recLogoutOK, http.StatusOK)
		assertBoolField(t, decodeJSONObject(t, recLogoutOK), "ok", true)

		afterLogoutStatusReq := httptest.NewRequest(http.MethodGet, "/auth/status", nil)
		afterLogoutStatusReq.AddCookie(cookie1)
		afterLogoutStatusRec := httptest.NewRecorder()
		h.ServeHTTP(afterLogoutStatusRec, afterLogoutStatusReq)
		assertStatusAndJSONContentType(t, afterLogoutStatusRec, http.StatusOK)
		assertBoolField(t, decodeJSONObject(t, afterLogoutStatusRec), "authenticated", false)

		// 7. POST /api/auth/password：建立两条并发会话，验证缺 CSRF 403、当前密码错误 401、正确改密 200 并撤销全部既有会话。
		sessA, csrfA, _ := performF1AdminLogin(t, h, initialPassword, "10.99.0.3:41002")
		sessB, _, _ := performF1AdminLogin(t, h, initialPassword, "10.99.0.4:41003")

		pwNoCSRF := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8000/api/auth/password",
			strings.NewReader(`{"current_password":"`+initialPassword+`","new_password":"`+rotatedPassword+`"}`))
		pwNoCSRF.Host = "127.0.0.1:8000"
		pwNoCSRF.Header.Set("Origin", "http://127.0.0.1:8000")
		pwNoCSRF.Header.Set("Content-Type", "application/json")
		pwNoCSRF.AddCookie(sessA)
		recPwNoCSRF := httptest.NewRecorder()
		h.ServeHTTP(recPwNoCSRF, pwNoCSRF)
		assertDetailError(t, recPwNoCSRF, http.StatusForbidden, "csrf_missing")

		pwWrongCur := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8000/api/auth/password",
			strings.NewReader(`{"current_password":"wrong-current-pass","new_password":"`+rotatedPassword+`"}`))
		pwWrongCur.Host = "127.0.0.1:8000"
		pwWrongCur.Header.Set("Origin", "http://127.0.0.1:8000")
		pwWrongCur.Header.Set("Content-Type", "application/json")
		pwWrongCur.Header.Set(auth.CSRFHeaderName, csrfA)
		pwWrongCur.AddCookie(sessA)
		recPwWrongCur := httptest.NewRecorder()
		h.ServeHTTP(recPwWrongCur, pwWrongCur)
		assertDetailError(t, recPwWrongCur, http.StatusUnauthorized, "invalid_credentials")

		pwOK := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8000/api/auth/password",
			strings.NewReader(`{"current_password":"`+initialPassword+`","new_password":"`+rotatedPassword+`"}`))
		pwOK.Host = "127.0.0.1:8000"
		pwOK.Header.Set("Origin", "http://127.0.0.1:8000")
		pwOK.Header.Set("Content-Type", "application/json")
		pwOK.Header.Set(auth.CSRFHeaderName, csrfA)
		pwOK.AddCookie(sessA)
		recPwOK := httptest.NewRecorder()
		h.ServeHTTP(recPwOK, pwOK)
		assertStatusAndJSONContentType(t, recPwOK, http.StatusOK)
		assertBoolField(t, decodeJSONObject(t, recPwOK), "ok", true)

		// 确认全部既有会话（sessA 与 sessB）均已被撤销。
		for name, ck := range map[string]*http.Cookie{"sessionA": sessA, "sessionB": sessB} {
			stReq := httptest.NewRequest(http.MethodGet, "/auth/status", nil)
			stReq.AddCookie(ck)
			stRec := httptest.NewRecorder()
			h.ServeHTTP(stRec, stReq)
			assertStatusAndJSONContentType(t, stRec, http.StatusOK)
			if authed, _ := decodeJSONObject(t, stRec)["authenticated"].(bool); authed {
				t.Fatalf("%s must be revoked after password reset", name)
			}
		}

		// 旧密码失效，新密码可正常登录。
		oldPwLogin := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(`{"password":"`+initialPassword+`"}`))
		oldPwLogin.Header.Set("Content-Type", "application/json")
		oldPwLogin.RemoteAddr = "10.99.0.5:41004"
		oldPwRec := httptest.NewRecorder()
		h.ServeHTTP(oldPwRec, oldPwLogin)
		assertDetailError(t, oldPwRec, http.StatusUnauthorized, "invalid_credentials")

		_, _, _ = performF1AdminLogin(t, h, rotatedPassword, "10.99.0.6:41005")
	})

	t.Run("channels_accounts_groups_and_logs_get_head", func(t *testing.T) {
		fixedNow := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
		setAdminAccountsTestClock(t, func() time.Time { return fixedNow })

		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "config.json")
		const adminPass = "f1-read-admin-pass-123"
		cfgJSON := `{
			"auth-key": "` + adminPass + `",
			"account_groups": [
				{"id": "grp-prod", "name": "Prod Pool", "proxy": "http://u:secretpass@proxy.internal:8080", "enabled": true, "notes": "primary"},
				{"id": "grp-backup", "name": "Backup Pool", "proxy": "group:pg-east", "enabled": true, "notes": ""}
			],
			"proxy_groups": [
				{"id": "pg-east", "name": "East", "strategy": "request_random", "enabled": true, "nodes": []}
			]
		}`
		if err := os.WriteFile(cfgPath, []byte(cfgJSON), 0o644); err != nil {
			t.Fatal(err)
		}
		store, err := config.Load(config.LoadOptions{
			Path:    cfgPath,
			Version: "3.1.0-f1read",
			Env:     testkit.CleanEnv(nil),
		})
		if err != nil {
			t.Fatal(err)
		}

		rawAccounts := []map[string]any{
			{
				"id": "acc-cg-web-normal", "access_token": "tok-cg-1",
				"source_type": "web", "channel_id": "chatgpt", "group_id": "grp-prod",
				"status": "正常", "quota": 10,
			},
			{
				"id": "acc-cg-codex-unlimited", "access_token": "tok-cg-2",
				"source_type": "codex", "channel_id": "chatgpt", "is_codex": true, "group_id": "grp-prod",
				"status": "正常", "quota": -1,
			},
			{
				"id": "acc-cg-web-cooldown", "access_token": "tok-cg-3",
				"source_type": "web", "channel_id": "chatgpt",
				"status": "正常", "quota": 5,
			},
			{
				"id": "acc-cg-web-unknown", "access_token": "tok-cg-4",
				"source_type": "web", "channel_id": "chatgpt",
				"status": "正常", "quota": 0, "image_quota_unknown": true,
			},
			{
				"id": "acc-viv-limited", "session_token": "sess-viv-1",
				"source_type": "vivify", "channel_id": "vivify", "group_id": "grp-backup",
				"status": "正常", "remaining_credits": 4,
			},
			{
				"id": "acc-viv-normal", "session_token": "sess-viv-2",
				"source_type": "vivify", "channel_id": "vivify",
				"status": "正常", "remaining_credits": 25,
			},
			{
				"id": "acc-igly-normal", "cookie": "igly_c=1",
				"source_type": "igly", "channel_id": "igly",
				"status": "正常", "remaining_credits": 40,
			},
			{
				"id": "acc-igly-disabled", "cookie": "igly_c=2",
				"source_type": "igly", "channel_id": "igly",
				"status": "禁用", "remaining_credits": 99,
			},
			{
				"id": "acc-igly-abnormal", "cookie": "igly_c=3",
				"source_type": "igly", "channel_id": "igly",
				"status": "异常", "image_quota_unknown": true,
			},
		}

		pool := accounts.NewPoolFromRaw(rawAccounts, accounts.PoolConfig{
			Concurrency: 2,
			Now:         func() time.Time { return fixedNow },
		})
		// 为 acc-cg-web-cooldown 同时记录生图冷却与上传冷却，验证双轨冷却时间戳字段。
		pool.RecordImageCooldown("acc-cg-web-cooldown", 5*time.Minute, "429 image")
		pool.RecordUploadCooldown("acc-cg-web-cooldown", 2*time.Minute, "429 upload")

		sqlLogsStub := &f1StubSQLLogsRepo{
			result: logs.LogPageResult{
				Items: []map[string]any{
					{
						"id":       "log-1",
						"type":     "call",
						"channel":  "chatgpt",
						"model":    "gpt-image-2.6",
						"endpoint": "/v1/images/generations",
						"status":   "success",
						"date":     "2026-12-28",
					},
				},
				Total:   3,
				HasMore: true,
				Facets: map[string]map[string]int{
					"statuses":  {"success": 2, "limited": 1},
					"endpoints": {"/v1/images/generations": 3},
					"models":    {"gpt-image-2.6": 2, "vivify-flux": 1},
					"accounts":  {"acc-cg-web-normal": 2, "acc-viv-limited": 1},
				},
				Stats: map[string]int{
					"total":   3,
					"success": 2,
					"failed":  0,
					"limited": 1,
					"image":   3,
				},
			},
		}

		h := NewServer(Options{
			Config:   store,
			Logger:   observability.NewLogger(nil),
			Calls:    observability.NewCallRecorder(),
			Storage:  storage.Memory{Accounts: rawAccounts},
			Channels: channels.Default(),
			Accounts: pool,
			LogsRepo: sqlLogsStub,
		}).Handler()

		cookie, _, _ := performF1AdminLogin(t, h, adminPass, "10.99.0.10:41010")

		// --- GET/HEAD /api/channels ---
		assertUnauthenticatedGetAndHead(t, h, "/api/channels")

		chReq := httptest.NewRequest(http.MethodGet, "/api/channels", nil)
		chReq.AddCookie(cookie)
		chRec := httptest.NewRecorder()
		h.ServeHTTP(chRec, chReq)
		assertStatusAndJSONContentType(t, chRec, http.StatusOK)
		chPayload := decodeJSONObject(t, chRec)
		chArr := assertArrayField(t, chPayload, "channels")
		if len(chArr) != 3 {
			t.Fatalf("/api/channels len = %d, want 3", len(chArr))
		}
		channelsByID := make(map[string]map[string]any, 3)
		for _, elem := range chArr {
			entry, ok := elem.(map[string]any)
			if !ok {
				t.Fatalf("channel entry must be object, got %T", elem)
			}
			id := assertNonEmptyStringField(t, entry, "id")
			assertNonEmptyStringField(t, entry, "name")
			assertBoolPresent(t, entry, "enabled")
			meterKind := assertNonEmptyStringField(t, entry, "meter_kind")
			assertNumberPresent(t, entry, "account_count")
			assertNumberPresent(t, entry, "healthy_count")
			assertNumberPresent(t, entry, "normal_count")
			assertArrayField(t, entry, "capabilities")
			assertArrayField(t, entry, "image_models")
			assertObjectField(t, entry, "circuit")
			assertBoolField(t, entry, "registerable", false)
			assertBoolField(t, entry, "needs_turnstile", false)
			if meterKind == "credits" {
				assertNumberPresent(t, entry, "credits_total")
			}
			channelsByID[id] = entry
		}
		assertNumberField(t, channelsByID["chatgpt"], "account_count", 4)
		assertNumberField(t, channelsByID["vivify"], "account_count", 2)
		assertNumberField(t, channelsByID["igly"], "account_count", 3)

		chHeadReq := httptest.NewRequest(http.MethodHead, "/api/channels", nil)
		chHeadReq.AddCookie(cookie)
		chHeadRec := httptest.NewRecorder()
		h.ServeHTTP(chHeadRec, chHeadReq)
		assertHeadEmpty(t, chHeadRec, http.StatusOK)

		// --- GET/HEAD /api/accounts/summary ---
		assertUnauthenticatedGetAndHead(t, h, "/api/accounts/summary")

		sumReq := httptest.NewRequest(http.MethodGet, "/api/accounts/summary", nil)
		sumReq.AddCookie(cookie)
		sumRec := httptest.NewRecorder()
		h.ServeHTTP(sumRec, sumReq)
		assertStatusAndJSONContentType(t, sumRec, http.StatusOK)
		assertHeaderEquals(t, sumRec, "Cache-Control", "no-store")
		sumPayload := decodeJSONObject(t, sumRec)
		assertRFC3339Field(t, sumPayload, "as_of", fixedNow)
		assertNumberField(t, sumPayload, "total", 9)
		assertNumberField(t, sumPayload, "total_quota", 15)
		assertNumberField(t, sumPayload, "total_credits", 69)
		assertNumberField(t, sumPayload, "unlimited_quota_count", 1)
		assertNumberField(t, sumPayload, "unknown_quota_count", 2)
		assertNumberField(t, sumPayload, "zero_quota_count", 0)

		byStatus := assertObjectField(t, sumPayload, "by_status")
		assertNumberField(t, byStatus, "normal", 5)
		assertNumberField(t, byStatus, "limited", 2)
		assertNumberField(t, byStatus, "abnormal", 1)
		assertNumberField(t, byStatus, "disabled", 1)

		byChannel := assertObjectField(t, sumPayload, "by_channel")
		cgSummary := assertObjectField(t, byChannel, "chatgpt")
		assertStringField(t, cgSummary, "channel_id", "chatgpt")
		assertStringField(t, cgSummary, "meter", "quota")
		assertNumberField(t, cgSummary, "total", 4)
		assertNumberField(t, cgSummary, "quota_total", 15)
		assertNumberField(t, cgSummary, "unlimited_quota_count", 1)
		assertNumberField(t, cgSummary, "unknown_quota_count", 1)
		assertNumberField(t, cgSummary, "zero_quota_count", 0)
		assertKeyAbsent(t, cgSummary, "credits_total")

		vivSummary := assertObjectField(t, byChannel, "vivify")
		assertStringField(t, vivSummary, "channel_id", "vivify")
		assertStringField(t, vivSummary, "meter", "credits")
		assertNumberField(t, vivSummary, "total", 2)
		assertNumberField(t, vivSummary, "credits_total", 29)
		assertNumberField(t, vivSummary, "unknown_quota_count", 0)
		assertNumberField(t, vivSummary, "zero_quota_count", 0)
		assertKeyAbsent(t, vivSummary, "quota_total")
		assertKeyAbsent(t, vivSummary, "unlimited_quota_count")

		iglySummary := assertObjectField(t, byChannel, "igly")
		assertStringField(t, iglySummary, "channel_id", "igly")
		assertStringField(t, iglySummary, "meter", "credits")
		assertNumberField(t, iglySummary, "total", 3)
		assertNumberField(t, iglySummary, "credits_total", 40)
		assertNumberField(t, iglySummary, "unknown_quota_count", 1)
		assertNumberField(t, iglySummary, "zero_quota_count", 0)
		assertKeyAbsent(t, iglySummary, "quota_total")
		assertKeyAbsent(t, iglySummary, "unlimited_quota_count")

		sumHeadReq := httptest.NewRequest(http.MethodHead, "/api/accounts/summary", nil)
		sumHeadReq.AddCookie(cookie)
		sumHeadRec := httptest.NewRecorder()
		h.ServeHTTP(sumHeadRec, sumHeadReq)
		assertHeadEmpty(t, sumHeadRec, http.StatusOK)
		assertHeaderEquals(t, sumHeadRec, "Cache-Control", "no-store")

		// --- GET/HEAD /api/accounts ---
		assertUnauthenticatedGetAndHead(t, h, "/api/accounts?status_mode=effective")

		// 非法 status_mode 返回 400 invalid_request。
		badModeReq := httptest.NewRequest(http.MethodGet, "/api/accounts?status_mode=bogus", nil)
		badModeReq.AddCookie(cookie)
		badModeRec := httptest.NewRecorder()
		h.ServeHTTP(badModeRec, badModeReq)
		assertDetailError(t, badModeRec, http.StatusBadRequest, "invalid_request")

		// 正常分页 + 渠道筛选。
		accPageReq := httptest.NewRequest(http.MethodGet, "/api/accounts?status_mode=effective&channel=chatgpt&page=1&page_size=2", nil)
		accPageReq.AddCookie(cookie)
		accPageRec := httptest.NewRecorder()
		h.ServeHTTP(accPageRec, accPageReq)
		assertStatusAndJSONContentType(t, accPageRec, http.StatusOK)
		assertHeaderEquals(t, accPageRec, "Cache-Control", "no-store")
		accPagePayload := decodeJSONObject(t, accPageRec)
		accItems := assertArrayField(t, accPagePayload, "items")
		if len(accItems) != 2 {
			t.Fatalf("/api/accounts page items len = %d, want 2", len(accItems))
		}
		assertNumberField(t, accPagePayload, "total", 4)
		assertNumberField(t, accPagePayload, "all_total", 9)
		assertNumberField(t, accPagePayload, "page", 1)
		assertNumberField(t, accPagePayload, "page_size", 2)
		assertRFC3339Field(t, accPagePayload, "as_of", fixedNow)

		// 有效状态筛选 status=limited，核对双轨冷却字段与 effective_status/reason_code。
		limitedReq := httptest.NewRequest(http.MethodGet, "/api/accounts?status_mode=effective&status=limited&page=1&page_size=10", nil)
		limitedReq.AddCookie(cookie)
		limitedRec := httptest.NewRecorder()
		h.ServeHTTP(limitedRec, limitedReq)
		assertStatusAndJSONContentType(t, limitedRec, http.StatusOK)
		limitedPayload := decodeJSONObject(t, limitedRec)
		assertNumberField(t, limitedPayload, "total", 2)
		assertNumberField(t, limitedPayload, "all_total", 9)
		limitedItems := assertArrayField(t, limitedPayload, "items")
		var cooldownRow map[string]any
		for _, elem := range limitedItems {
			row := elem.(map[string]any)
			assertStringField(t, row, "effective_status", "limited")
			assertNonEmptyStringField(t, row, "reason_code")
			assertNonEmptyStringField(t, row, "meter_kind")
			assertNonEmptyStringField(t, row, "quota_state")
			if _, exists := row["quota_value"]; !exists {
				t.Fatalf("missing required key %q in account row %#v", "quota_value", row)
			}
			assertBoolPresent(t, row, "is_codex")
			assertNumberPresent(t, row, "daily_image_count")
			if row["id"] == "acc-cg-web-cooldown" {
				cooldownRow = row
			}
		}
		if cooldownRow == nil {
			t.Fatalf("expected acc-cg-web-cooldown in status_mode=effective&status=limited items")
		}
		assertRFC3339Field(t, cooldownRow, "image_cooldown_until", fixedNow.Add(5*time.Minute))
		assertRFC3339Field(t, cooldownRow, "upload_cooldown_until", fixedNow.Add(2*time.Minute))

		accHeadReq := httptest.NewRequest(http.MethodHead, "/api/accounts?status_mode=effective", nil)
		accHeadReq.AddCookie(cookie)
		accHeadRec := httptest.NewRecorder()
		h.ServeHTTP(accHeadRec, accHeadReq)
		assertHeadEmpty(t, accHeadRec, http.StatusOK)
		assertHeaderEquals(t, accHeadRec, "Cache-Control", "no-store")

		// --- GET/HEAD /api/account-groups ---
		assertUnauthenticatedGetAndHead(t, h, "/api/account-groups")

		grpReq := httptest.NewRequest(http.MethodGet, "/api/account-groups", nil)
		grpReq.AddCookie(cookie)
		grpRec := httptest.NewRecorder()
		h.ServeHTTP(grpRec, grpReq)
		assertStatusAndJSONContentType(t, grpRec, http.StatusOK)
		if strings.Contains(grpRec.Body.String(), "secretpass") {
			t.Fatalf("/api/account-groups must mask proxy credentials, body=%s", grpRec.Body.String())
		}
		grpPayload := decodeJSONObject(t, grpRec)
		groupsArr := assertArrayField(t, grpPayload, "groups")
		if len(groupsArr) != 2 {
			t.Fatalf("/api/account-groups len = %d, want 2", len(groupsArr))
		}
		groupsByID := make(map[string]map[string]any, 2)
		for _, elem := range groupsArr {
			entry := elem.(map[string]any)
			id := assertNonEmptyStringField(t, entry, "id")
			assertNonEmptyStringField(t, entry, "name")
			assertNumberPresent(t, entry, "account_count")
			assertBoolPresent(t, entry, "enabled")
			groupsByID[id] = entry
		}
		assertNumberField(t, groupsByID["grp-prod"], "account_count", 2)
		assertNumberField(t, groupsByID["grp-backup"], "account_count", 1)
		proxyGroupsArr := assertArrayField(t, grpPayload, "proxy_groups")
		if len(proxyGroupsArr) != 1 {
			t.Fatalf("/api/account-groups proxy_groups len = %d, want 1", len(proxyGroupsArr))
		}

		grpHeadReq := httptest.NewRequest(http.MethodHead, "/api/account-groups", nil)
		grpHeadReq.AddCookie(cookie)
		grpHeadRec := httptest.NewRecorder()
		h.ServeHTTP(grpHeadRec, grpHeadReq)
		assertHeadEmpty(t, grpHeadRec, http.StatusOK)

		// --- GET/HEAD /api/logs ---
		const logsQueryURL = "/api/logs?type=call&start_date=2026-12-28&end_date=2026-12-28&limit=1&offset=0"
		assertUnauthenticatedGetAndHead(t, h, logsQueryURL)

		// 非法 channel 返回 400 invalid_channel。
		badChLogsReq := httptest.NewRequest(http.MethodGet, "/api/logs?channel=firefly", nil)
		badChLogsReq.AddCookie(cookie)
		badChLogsRec := httptest.NewRecorder()
		h.ServeHTTP(badChLogsRec, badChLogsReq)
		assertDetailError(t, badChLogsRec, http.StatusBadRequest, "invalid_channel")

		// SQL 模式查询返回 sql scope 与完整 items/total/limit/offset/has_more/facets/stats。
		logsReq := httptest.NewRequest(http.MethodGet, logsQueryURL, nil)
		logsReq.AddCookie(cookie)
		logsRec := httptest.NewRecorder()
		h.ServeHTTP(logsRec, logsReq)
		assertStatusAndJSONContentType(t, logsRec, http.StatusOK)
		if sqlLogsStub.lastQuery.Type != "call" ||
			sqlLogsStub.lastQuery.StartDate != "2026-12-28" ||
			sqlLogsStub.lastQuery.EndDate != "2026-12-28" ||
			sqlLogsStub.lastQuery.Limit != 1 ||
			sqlLogsStub.lastQuery.Offset != 0 {
			t.Fatalf("unexpected LogQuery forwarded to SQL repo: %+v", sqlLogsStub.lastQuery)
		}
		logsPayload := decodeJSONObject(t, logsRec)
		logItems := assertArrayField(t, logsPayload, "items")
		if len(logItems) != 1 {
			t.Fatalf("/api/logs items len = %d, want 1", len(logItems))
		}
		assertNumberField(t, logsPayload, "total", 3)
		assertNumberField(t, logsPayload, "limit", 1)
		assertNumberField(t, logsPayload, "offset", 0)
		assertBoolField(t, logsPayload, "has_more", true)
		assertStringField(t, logsPayload, "facets_scope", "sql")
		assertStringField(t, logsPayload, "stats_scope", "sql")
		assertStringField(t, logsPayload, "total_scope", "sql")
		assertLogsFacetsAndStatsShape(t, logsPayload)

		logsHeadReq := httptest.NewRequest(http.MethodHead, logsQueryURL, nil)
		logsHeadReq.AddCookie(cookie)
		logsHeadRec := httptest.NewRecorder()
		h.ServeHTTP(logsHeadRec, logsHeadReq)
		assertHeadEmpty(t, logsHeadRec, http.StatusOK)

		// 补充验证 window（JSONL/内存）模式下的 /api/logs 线格式与 scope="window"。
		jsonlPath := filepath.Join(dir, "logs.jsonl")
		jsonlContent := `{"id":"w1","type":"call","time":"2026-12-28T10:00:00+08:00","detail":{"channel":"chatgpt","status":"success","endpoint":"/v1/images/generations","model":"gpt-image-2.6","account":"acc-1"}}` + "\n" +
			`{"id":"w2","type":"call","time":"2026-12-28T11:00:00+08:00","detail":{"channel":"vivify","status":"failed","endpoint":"/v1/images/generations","model":"vivify-flux","account":"acc-2"}}` + "\n"
		if err := os.WriteFile(jsonlPath, []byte(jsonlContent), 0o600); err != nil {
			t.Fatal(err)
		}
		winH := NewServer(Options{
			Config:   store,
			Logger:   observability.NewLogger(nil),
			Storage:  storage.Memory{},
			LogsPath: jsonlPath,
		}).Handler()
		winCookie, _, _ := performF1AdminLogin(t, winH, adminPass, "10.99.0.11:41011")
		winReq := httptest.NewRequest(http.MethodGet, logsQueryURL, nil)
		winReq.AddCookie(winCookie)
		winRec := httptest.NewRecorder()
		winH.ServeHTTP(winRec, winReq)
		assertStatusAndJSONContentType(t, winRec, http.StatusOK)
		winPayload := decodeJSONObject(t, winRec)
		assertStringField(t, winPayload, "facets_scope", "window")
		assertStringField(t, winPayload, "stats_scope", "window")
		assertStringField(t, winPayload, "total_scope", "window")
		assertNumberField(t, winPayload, "total", 2)
		assertNumberField(t, winPayload, "limit", 1)
		assertNumberField(t, winPayload, "offset", 0)
		assertBoolField(t, winPayload, "has_more", true)
		assertLogsFacetsAndStatsShape(t, winPayload)
	})
}

func performF1AdminLogin(t *testing.T, h http.Handler, password, remoteAddr string) (*http.Cookie, string, map[string]any) {
	t.Helper()
	body, err := json.Marshal(map[string]string{"password": password})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/auth/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = remoteAddr
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assertStatusAndJSONContentType(t, rec, http.StatusOK)

	var sessionCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.DefaultSessionCookieName {
			sessionCookie = c
			break
		}
	}
	if sessionCookie == nil {
		t.Fatalf("POST /auth/login missing %s cookie", auth.DefaultSessionCookieName)
	}
	payload := decodeJSONObject(t, rec)
	csrfToken, _ := payload["csrf_token"].(string)
	return sessionCookie, csrfToken, payload
}

func assertUnauthenticatedGetAndHead(t *testing.T, h http.Handler, target string) {
	t.Helper()
	getRec := httptest.NewRecorder()
	h.ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, target, nil))
	assertDetailError(t, getRec, http.StatusUnauthorized, "unauthorized")

	headRec := httptest.NewRecorder()
	h.ServeHTTP(headRec, httptest.NewRequest(http.MethodHead, target, nil))
	assertHeadEmpty(t, headRec, http.StatusUnauthorized)
}

func assertStatusAndJSONContentType(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int) {
	t.Helper()
	if rec.Code != wantStatus {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, wantStatus, rec.Body.String())
	}
	ct := rec.Header().Get("Content-Type")
	if !strings.Contains(strings.ToLower(ct), "application/json") {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}
}

func assertHeadEmpty(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int) {
	t.Helper()
	if rec.Code != wantStatus {
		t.Fatalf("HEAD status = %d, want %d; body=%q", rec.Code, wantStatus, rec.Body.String())
	}
	if got := len(rec.Body.Bytes()); got != 0 {
		t.Fatalf("HEAD response body length = %d, want 0; body=%q", got, rec.Body.String())
	}
}

func assertHeaderEquals(t *testing.T, rec *httptest.ResponseRecorder, key, want string) {
	t.Helper()
	if got := rec.Header().Get(key); got != want {
		t.Fatalf("header %s = %q, want %q", key, got, want)
	}
}

func decodeJSONObject(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode JSON object failed (status=%d body=%q): %v", rec.Code, rec.Body.String(), err)
	}
	if payload == nil {
		t.Fatalf("decoded JSON object is nil (status=%d body=%q)", rec.Code, rec.Body.String())
	}
	return payload
}

func assertDetailError(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int, wantCode string) {
	t.Helper()
	assertStatusAndJSONContentType(t, rec, wantStatus)
	payload := decodeJSONObject(t, rec)
	detail := assertObjectField(t, payload, "detail")
	assertStringField(t, detail, "code", wantCode)
	assertNonEmptyStringField(t, detail, "error")
}

func assertBoolField(t *testing.T, obj map[string]any, key string, want bool) {
	t.Helper()
	val, exists := obj[key]
	if !exists {
		t.Fatalf("missing required bool key %q in %#v", key, obj)
	}
	b, ok := val.(bool)
	if !ok || b != want {
		t.Fatalf("field %q = %#v (%T), want bool %v", key, val, val, want)
	}
}

func assertBoolPresent(t *testing.T, obj map[string]any, key string) {
	t.Helper()
	val, exists := obj[key]
	if !exists {
		t.Fatalf("missing required bool key %q in %#v", key, obj)
	}
	if _, ok := val.(bool); !ok {
		t.Fatalf("field %q = %#v (%T), want bool", key, val, val)
	}
}

func assertStringField(t *testing.T, obj map[string]any, key, want string) {
	t.Helper()
	val, exists := obj[key]
	if !exists {
		t.Fatalf("missing required string key %q in %#v", key, obj)
	}
	s, ok := val.(string)
	if !ok || s != want {
		t.Fatalf("field %q = %#v (%T), want string %q", key, val, val, want)
	}
}

func assertNonEmptyStringField(t *testing.T, obj map[string]any, key string) string {
	t.Helper()
	val, exists := obj[key]
	if !exists {
		t.Fatalf("missing required string key %q in %#v", key, obj)
	}
	s, ok := val.(string)
	if !ok || strings.TrimSpace(s) == "" {
		t.Fatalf("field %q = %#v (%T), want non-empty string", key, val, val)
	}
	return s
}

func assertNumberField(t *testing.T, obj map[string]any, key string, want float64) {
	t.Helper()
	val, exists := obj[key]
	if !exists {
		t.Fatalf("missing required number key %q in %#v", key, obj)
	}
	n, ok := val.(float64)
	if !ok || n != want {
		t.Fatalf("field %q = %#v (%T), want number %v", key, val, val, want)
	}
}

func assertNumberPresent(t *testing.T, obj map[string]any, key string) float64 {
	t.Helper()
	val, exists := obj[key]
	if !exists {
		t.Fatalf("missing required number key %q in %#v", key, obj)
	}
	n, ok := val.(float64)
	if !ok {
		t.Fatalf("field %q = %#v (%T), want number", key, val, val)
	}
	return n
}

func assertObjectField(t *testing.T, obj map[string]any, key string) map[string]any {
	t.Helper()
	val, exists := obj[key]
	if !exists {
		t.Fatalf("missing required object key %q in %#v", key, obj)
	}
	m, ok := val.(map[string]any)
	if !ok {
		t.Fatalf("field %q = %#v (%T), want JSON object", key, val, val)
	}
	return m
}

func assertArrayField(t *testing.T, obj map[string]any, key string) []any {
	t.Helper()
	val, exists := obj[key]
	if !exists {
		t.Fatalf("missing required array key %q in %#v", key, obj)
	}
	arr, ok := val.([]any)
	if !ok {
		t.Fatalf("field %q = %#v (%T), want JSON array", key, val, val)
	}
	return arr
}

func assertStringSliceField(t *testing.T, obj map[string]any, key string) []string {
	t.Helper()
	arr := assertArrayField(t, obj, key)
	out := make([]string, len(arr))
	for i, item := range arr {
		s, ok := item.(string)
		if !ok {
			t.Fatalf("field %q[%d] = %#v (%T), want string", key, i, item, item)
		}
		out[i] = s
	}
	return out
}

func assertKeyAbsent(t *testing.T, obj map[string]any, key string) {
	t.Helper()
	if val, exists := obj[key]; exists {
		t.Fatalf("key %q must be absent, got %#v", key, val)
	}
}

func assertRFC3339Field(t *testing.T, obj map[string]any, key string, want time.Time) {
	t.Helper()
	raw := assertNonEmptyStringField(t, obj, key)
	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		t.Fatalf("field %q = %q is not valid RFC3339: %v", key, raw, err)
	}
	if !parsed.UTC().Equal(want.UTC()) {
		t.Fatalf("field %q = %s, want %s", key, parsed.UTC().Format(time.RFC3339), want.UTC().Format(time.RFC3339))
	}
}

func assertLogsFacetsAndStatsShape(t *testing.T, payload map[string]any) {
	t.Helper()
	facets := assertObjectField(t, payload, "facets")
	for _, bucket := range []string{"statuses", "endpoints", "models", "accounts"} {
		m := assertObjectField(t, facets, bucket)
		for k, v := range m {
			if _, ok := v.(float64); !ok {
				t.Fatalf("facets.%s[%q] = %#v (%T), want number", bucket, k, v, v)
			}
		}
	}
	stats := assertObjectField(t, payload, "stats")
	for _, metric := range []string{"total", "success", "failed", "limited", "image"} {
		assertNumberPresent(t, stats, metric)
	}
}

// ============================================================================
// Wire-format contract tests for F2 additions & extensions
// ============================================================================

// TestF2OpenAPIWireFormatExtensions 通过隔离 httptest.NewRecorder() + 真实 Server.Handler()
// 实测 F2 关键新增与扩展接口的响应头、状态码、JSON 线格式与 HEAD 零字节不变量：
//   - GET|HEAD /api/overview/stats（401/400/503/200 完整派生统计结构）
//   - GET|HEAD /api/monitor/realtime 与 GET|HEAD /api/monitor/realtime/{call_id}（在途/完成/慢请求/阶段/P95/404）
//   - GET|HEAD /api/accounts/ids?id_mode=opaque（与 legacy 及 400 校验，零凭据/无 tokens 键）
//   - GET /api/accounts/summary（含全池与分渠道 zero_quota_count）与 GET /api/accounts（meter_kind/quota_state/quota_value）
func TestF2OpenAPIWireFormatExtensions(t *testing.T) {
	t.Run("overview_stats_get_head_wire_format", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "config.json")
		const adminPass = "f2-overview-admin-pass-123"
		if err := os.WriteFile(cfgPath, []byte(`{"auth-key":"`+adminPass+`"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		store, err := config.Load(config.LoadOptions{
			Path:    cfgPath,
			Version: "3.1.0-f2test",
			Env:     testkit.CleanEnv(nil),
		})
		if err != nil {
			t.Fatal(err)
		}

		// 1. Provider 未装配时返回 503 overview_stats_unavailable + Cache-Control: no-store，HEAD 0 字节。
		unavailHandler := NewServer(Options{
			Config:  store,
			Logger:  observability.NewLogger(nil),
			Storage: storage.Memory{},
		}).Handler()
		unavailCookie, _, _ := performF1AdminLogin(t, unavailHandler, adminPass, "10.88.0.1:42001")

		assertUnauthenticatedGetAndHead(t, unavailHandler, "/api/overview/stats?range=24h")

		unavailReq := httptest.NewRequest(http.MethodGet, "/api/overview/stats?range=24h", nil)
		unavailReq.AddCookie(unavailCookie)
		unavailRec := httptest.NewRecorder()
		unavailHandler.ServeHTTP(unavailRec, unavailReq)
		assertDetailError(t, unavailRec, http.StatusServiceUnavailable, "overview_stats_unavailable")
		assertHeaderEquals(t, unavailRec, "Cache-Control", "no-store")

		unavailHead := httptest.NewRequest(http.MethodHead, "/api/overview/stats?range=24h", nil)
		unavailHead.AddCookie(unavailCookie)
		unavailHeadRec := httptest.NewRecorder()
		unavailHandler.ServeHTTP(unavailHeadRec, unavailHead)
		assertHeadEmpty(t, unavailHeadRec, http.StatusServiceUnavailable)
		assertHeaderEquals(t, unavailHeadRec, "Cache-Control", "no-store")

		// 2. 注入受控 OverviewStatsProvider 验证 400 参数校验与 200 完整线格式。
		pct100 := 100.0
		rate80 := 80.0
		avg1250 := 1250.5
		wm := "2026-12-28T18:00:00+08:00"
		covFrom := "2026-12-27T18:00:00+08:00"
		covTo := "2026-12-28T18:00:00+08:00"
		stubProvider := stubOverviewStatsProvider{
			fn: func(_ context.Context, req logs.OverviewStatsRequest) (logs.OverviewStatsResponse, error) {
				if req.RangeMode != logs.OverviewRangeMode24h {
					return logs.OverviewStatsResponse{}, fmt.Errorf("unexpected range mode %q", req.RangeMode)
				}
				return logs.OverviewStatsResponse{
					Scope:       logs.OverviewStatsScopeDerived,
					RangeMode:   logs.OverviewRangeMode24h,
					Granularity: logs.OverviewGranularityHour,
					Timezone:    logs.OverviewStatsTimezone,
					From:        covFrom,
					ToExclusive: covTo,
					AsOf:        "2026-12-28T18:00:12+08:00",
					Coverage: logs.OverviewStatsCoverage{
						Status:              storage.CallStatsStatusReady,
						Complete:            true,
						Generation:          2,
						BackfillDone:        true,
						BackfillProgressPct: &pct100,
						WatermarkAt:         &wm,
						CoveredFrom:         &covFrom,
						CoveredToExclusive:  &covTo,
						LogDroppedCount:     0,
						LogUncertainCount:   0,
						Notice:              "",
					},
					Totals: logs.OverviewStatsTotals{
						Total:                    5,
						Success:                  4,
						Failed:                   1,
						Limited:                  0,
						Unknown:                  0,
						SuccessRate:              &rate80,
						AvgDurationMs:            &avg1250,
						DurationSampleCount:      4,
						ActiveModelCount:         1,
						NamedModelCallsTotal:     5,
						UnnamedModelCallsTotal:   0,
						NamedChannelCallsTotal:   5,
						UnnamedChannelCallsTotal: 0,
					},
					Buckets: []logs.OverviewStatsBucket{
						{
							Start:               "2026-12-28T17:00:00+08:00",
							EndExclusive:        covTo,
							Label:               "17:00",
							Covered:             true,
							Total:               5,
							Success:             4,
							Failed:              1,
							Limited:             0,
							Unknown:             0,
							SuccessRate:         &rate80,
							AvgDurationMs:       &avg1250,
							DurationSampleCount: 4,
							ByChannel: []logs.OverviewStatsBucketChannel{
								{
									ChannelID:           "chatgpt",
									Present:             true,
									Total:               5,
									Success:             4,
									Failed:              1,
									Limited:             0,
									Unknown:             0,
									SuccessRate:         &rate80,
									AvgDurationMs:       &avg1250,
									DurationSampleCount: 4,
								},
							},
						},
					},
					Channels: []logs.OverviewStatsChannelItem{
						{
							ChannelID:           "chatgpt",
							Present:             true,
							Total:               5,
							Success:             4,
							Failed:              1,
							Limited:             0,
							Unknown:             0,
							SuccessRate:         &rate80,
							AvgDurationMs:       &avg1250,
							DurationSampleCount: 4,
							SharePercent:        100.0,
						},
					},
					Models: []logs.OverviewStatsModelItem{
						{
							Model:               "gpt-image-2.6",
							Present:             true,
							IsOther:             false,
							Total:               5,
							Success:             4,
							Failed:              1,
							Limited:             0,
							Unknown:             0,
							SuccessRate:         &rate80,
							AvgDurationMs:       &avg1250,
							DurationSampleCount: 4,
							SharePercent:        100.0,
						},
					},
					ModelSeries: []logs.OverviewStatsModelSeries{
						{
							Model:   "gpt-image-2.6",
							Present: true,
							IsOther: false,
							Total:   5,
							Points:  []int64{5},
						},
					},
				}, nil
			},
		}

		h := NewServer(Options{
			Config:        store,
			Logger:        observability.NewLogger(nil),
			Storage:       storage.Memory{},
			OverviewStats: stubProvider,
		}).Handler()
		cookie, _, _ := performF1AdminLogin(t, h, adminPass, "10.88.0.2:42002")

		// 非法查询参数（缺失 / 互斥冲突）均返回 400 + no-store，HEAD 0 字节。
		for _, tc := range []struct {
			path     string
			wantCode string
		}{
			{"/api/overview/stats", "missing_range"},
			{"/api/overview/stats?range=7d", "invalid_range"},
			{"/api/overview/stats?range=24h&start_date=2026-12-28&end_date=2026-12-28", "conflicting_range_params"},
		} {
			badReq := httptest.NewRequest(http.MethodGet, tc.path, nil)
			badReq.AddCookie(cookie)
			badRec := httptest.NewRecorder()
			h.ServeHTTP(badRec, badReq)
			assertDetailError(t, badRec, http.StatusBadRequest, tc.wantCode)
			assertHeaderEquals(t, badRec, "Cache-Control", "no-store")

			badHead := httptest.NewRequest(http.MethodHead, tc.path, nil)
			badHead.AddCookie(cookie)
			badHeadRec := httptest.NewRecorder()
			h.ServeHTTP(badHeadRec, badHead)
			assertHeadEmpty(t, badHeadRec, http.StatusBadRequest)
			assertHeaderEquals(t, badHeadRec, "Cache-Control", "no-store")
		}

		// 合法 GET /api/overview/stats?range=24h 核对全部契约字段。
		okReq := httptest.NewRequest(http.MethodGet, "/api/overview/stats?range=24h", nil)
		okReq.AddCookie(cookie)
		okRec := httptest.NewRecorder()
		h.ServeHTTP(okRec, okReq)
		assertStatusAndJSONContentType(t, okRec, http.StatusOK)
		assertHeaderEquals(t, okRec, "Cache-Control", "no-store")

		payload := decodeJSONObject(t, okRec)
		assertStringField(t, payload, "scope", "derived")
		assertStringField(t, payload, "range_mode", "24h")
		assertStringField(t, payload, "granularity", "hour")
		assertStringField(t, payload, "timezone", "Asia/Shanghai")
		assertNonEmptyStringField(t, payload, "from")
		assertNonEmptyStringField(t, payload, "to_exclusive")
		assertNonEmptyStringField(t, payload, "as_of")

		cov := assertObjectField(t, payload, "coverage")
		assertStringField(t, cov, "status", "ready")
		assertBoolField(t, cov, "complete", true)
		assertNumberField(t, cov, "generation", 2)
		assertBoolField(t, cov, "backfill_done", true)
		assertNumberField(t, cov, "backfill_progress_pct", 100)
		assertStringField(t, cov, "watermark_at", wm)
		assertStringField(t, cov, "covered_from", covFrom)
		assertStringField(t, cov, "covered_to_exclusive", covTo)
		assertNumberField(t, cov, "log_dropped_count", 0)
		assertNumberField(t, cov, "log_uncertain_count", 0)
		if _, exists := cov["notice"]; !exists {
			t.Fatalf("coverage missing required key notice")
		}

		totals := assertObjectField(t, payload, "totals")
		assertNumberField(t, totals, "total", 5)
		assertNumberField(t, totals, "success", 4)
		assertNumberField(t, totals, "failed", 1)
		assertNumberField(t, totals, "limited", 0)
		assertNumberField(t, totals, "unknown", 0)
		assertNumberField(t, totals, "success_rate", 80)
		assertNumberField(t, totals, "avg_duration_ms", 1250.5)
		assertNumberField(t, totals, "duration_sample_count", 4)
		assertNumberField(t, totals, "active_model_count", 1)
		assertNumberField(t, totals, "named_model_calls_total", 5)
		assertNumberField(t, totals, "unnamed_model_calls_total", 0)
		assertNumberField(t, totals, "named_channel_calls_total", 5)
		assertNumberField(t, totals, "unnamed_channel_calls_total", 0)

		buckets := assertArrayField(t, payload, "buckets")
		if len(buckets) != 1 {
			t.Fatalf("buckets len = %d, want 1", len(buckets))
		}
		b0 := buckets[0].(map[string]any)
		assertBoolField(t, b0, "covered", true)
		assertArrayField(t, b0, "by_channel")
		assertArrayField(t, payload, "channels")
		assertArrayField(t, payload, "models")
		series := assertArrayField(t, payload, "model_series")
		if len(series) != 1 {
			t.Fatalf("model_series len = %d, want 1", len(series))
		}

		// HEAD /api/overview/stats?range=24h -> 200 无响应体 + Cache-Control: no-store。
		okHead := httptest.NewRequest(http.MethodHead, "/api/overview/stats?range=24h", nil)
		okHead.AddCookie(cookie)
		okHeadRec := httptest.NewRecorder()
		h.ServeHTTP(okHeadRec, okHead)
		assertHeadEmpty(t, okHeadRec, http.StatusOK)
		assertHeaderEquals(t, okHeadRec, "Cache-Control", "no-store")
	})

	t.Run("monitor_realtime_list_and_detail_get_head", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "config.json")
		const adminPass = "f2-monitor-admin-pass-123"
		if err := os.WriteFile(cfgPath, []byte(`{"auth-key":"`+adminPass+`"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		store, err := config.Load(config.LoadOptions{
			Path:    cfgPath,
			Version: "3.1.0-f2mon",
			Env:     testkit.CleanEnv(nil),
		})
		if err != nil {
			t.Fatal(err)
		}

		recorder := observability.NewCallRecorder()
		now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
		recorder.SetClock(func() time.Time { return now })

		// 1 条在途调用（含权威线路与 2 条受控阶段事件）。
		activeHandle, _ := recorder.Start(context.Background(), observability.CallInfo{
			CallID:    "call-active-1",
			TraceID:   "trace-active-1",
			RequestID: "req-active-1",
			Endpoint:  "/v1/images/generations",
			Model:     "gpt-image-2.6",
			ChannelID: "chatgpt",
			Operation: "image_generate",
		})
		activeHandle.AssignRoute("chatgpt", "web")
		activeHandle.RecordStage(observability.StageIngress, observability.StageStatusOK)
		activeHandle.RecordStage(observability.StageUpstreamExecute, observability.StageStatusStarted)

		// 3 条已完成调用：慢成功(16000ms)、快失败(500ms)、限流(800ms)。
		durSlow := int64(16000)
		durFastFail := int64(500)
		durLimited := int64(800)
		recorder.RecordCompleted(observability.CallInfo{
			CallID:     "call-slow-ok",
			TraceID:    "trace-slow-ok",
			RequestID:  "req-slow-ok",
			Endpoint:   "/v1/images/generations",
			Model:      "gpt-image-2.6",
			ChannelID:  "chatgpt",
			Operation:  "image_generate",
			Status:     http.StatusOK,
			DurationMs: &durSlow,
		})
		recorder.RecordCompleted(observability.CallInfo{
			CallID:     "call-fast-fail",
			TraceID:    "trace-fast-fail",
			RequestID:  "req-fast-fail",
			Endpoint:   "/v1/images/generations",
			Model:      "vivify-wan-2.7-image",
			ChannelID:  "vivify",
			Operation:  "image_generate",
			Status:     http.StatusInternalServerError,
			DurationMs: &durFastFail,
			Error:      "upstream failed",
		})
		recorder.RecordCompleted(observability.CallInfo{
			CallID:     "call-rate-limited",
			TraceID:    "trace-rate-limited",
			RequestID:  "req-rate-limited",
			Endpoint:   "/v1/images/generations",
			Model:      "igly-flash",
			ChannelID:  "igly",
			Operation:  "image_generate",
			Status:     http.StatusTooManyRequests,
			DurationMs: &durLimited,
		})

		h := NewServer(Options{
			Config:  store,
			Logger:  observability.NewLogger(nil),
			Calls:   recorder,
			Storage: storage.Memory{},
		}).Handler()
		cookie, _, _ := performF1AdminLogin(t, h, adminPass, "10.88.0.3:42003")

		assertUnauthenticatedGetAndHead(t, h, "/api/monitor/realtime")
		assertUnauthenticatedGetAndHead(t, h, "/api/monitor/realtime/call-active-1")

		// GET /api/monitor/realtime
		listReq := httptest.NewRequest(http.MethodGet, "/api/monitor/realtime?limit=2&offset=0", nil)
		listReq.AddCookie(cookie)
		listRec := httptest.NewRecorder()
		h.ServeHTTP(listRec, listReq)
		assertStatusAndJSONContentType(t, listRec, http.StatusOK)
		assertHeaderEquals(t, listRec, "Cache-Control", "no-store")

		monPayload := decodeJSONObject(t, listRec)
		assertNonEmptyStringField(t, monPayload, "updated_at")
		assertNumberField(t, monPayload, "total", 3)
		assertNumberField(t, monPayload, "limit", 2)
		assertNumberField(t, monPayload, "offset", 0)

		caps := assertObjectField(t, monPayload, "capabilities")
		assertBoolField(t, caps, "active_tracking", true)
		assertBoolField(t, caps, "duration_tracking", true)
		assertBoolField(t, caps, "stage_events", true)
		assertBoolField(t, caps, "p95_latency", true)
		assertNumberField(t, caps, "slow_threshold_ms", float64(observability.DefaultSlowDurationThresholdMs))

		win := assertObjectField(t, monPayload, "window")
		assertNumberField(t, win, "completed", 3)
		assertNumberField(t, win, "completed_capacity", float64(observability.DefaultCallCompletedCapacity))
		assertNumberField(t, win, "active", 1)
		assertNumberField(t, win, "active_capacity", float64(observability.DefaultCallActiveCapacity))
		assertBoolField(t, win, "active_truncated", false)
		assertNumberField(t, win, "events", 2)
		assertNumberField(t, win, "events_capacity", float64(observability.DefaultStageEventCapacity))

		summary := assertObjectField(t, monPayload, "summary")
		assertNumberField(t, summary, "total", 3)
		assertNumberField(t, summary, "active", 1)
		assertNumberField(t, summary, "completed", 3)
		assertNumberField(t, summary, "success", 1)
		assertNumberField(t, summary, "failed", 1)
		assertNumberField(t, summary, "rate_limited", 1)
		assertNumberField(t, summary, "unknown", 0)
		assertNumberPresent(t, summary, "success_rate")
		assertNumberPresent(t, summary, "avg_duration_ms")
		assertNumberField(t, summary, "p95_duration_ms", 16000)
		assertNumberField(t, summary, "duration_sample_count", 3)
		assertNumberField(t, summary, "slow_count", 1)
		assertNumberField(t, summary, "very_slow_count", 0)
		for _, mapKey := range []string{"by_channel", "by_operation", "by_status", "by_endpoint", "by_model"} {
			assertObjectField(t, summary, mapKey)
		}

		activeArr := assertArrayField(t, monPayload, "active")
		if len(activeArr) != 1 {
			t.Fatalf("active len = %d, want 1", len(activeArr))
		}
		recentArr := assertArrayField(t, monPayload, "recent")
		if len(recentArr) != 2 {
			t.Fatalf("recent len = %d, want 2 (limit=2)", len(recentArr))
		}
		slowArr := assertArrayField(t, monPayload, "slow")
		if len(slowArr) != 1 {
			t.Fatalf("slow len = %d, want 1 (fast failure must not be slow)", len(slowArr))
		}
		eventsArr := assertArrayField(t, monPayload, "events")
		if len(eventsArr) != 2 {
			t.Fatalf("events len = %d, want 2", len(eventsArr))
		}

		// HEAD /api/monitor/realtime
		listHead := httptest.NewRequest(http.MethodHead, "/api/monitor/realtime", nil)
		listHead.AddCookie(cookie)
		listHeadRec := httptest.NewRecorder()
		h.ServeHTTP(listHeadRec, listHead)
		assertHeadEmpty(t, listHeadRec, http.StatusOK)
		assertHeaderEquals(t, listHeadRec, "Cache-Control", "no-store")

		// GET|HEAD /api/monitor/realtime/{call_id}（在途命中 + 404 已淘汰）
		detailReq := httptest.NewRequest(http.MethodGet, "/api/monitor/realtime/call-active-1", nil)
		detailReq.AddCookie(cookie)
		detailRec := httptest.NewRecorder()
		h.ServeHTTP(detailRec, detailReq)
		assertStatusAndJSONContentType(t, detailRec, http.StatusOK)
		assertHeaderEquals(t, detailRec, "Cache-Control", "no-store")
		detailPayload := decodeJSONObject(t, detailRec)
		detailObj := assertObjectField(t, detailPayload, "detail")
		assertStringField(t, detailObj, "call_id", "call-active-1")
		assertBoolField(t, detailObj, "active", true)
		assertStringField(t, detailObj, "current_stage", observability.StageUpstreamExecute)
		if stages := assertArrayField(t, detailObj, "stages"); len(stages) != 2 {
			t.Fatalf("detail stages len = %d, want 2", len(stages))
		}

		detailHead := httptest.NewRequest(http.MethodHead, "/api/monitor/realtime/call-active-1", nil)
		detailHead.AddCookie(cookie)
		detailHeadRec := httptest.NewRecorder()
		h.ServeHTTP(detailHeadRec, detailHead)
		assertHeadEmpty(t, detailHeadRec, http.StatusOK)
		assertHeaderEquals(t, detailHeadRec, "Cache-Control", "no-store")

		missingReq := httptest.NewRequest(http.MethodGet, "/api/monitor/realtime/evicted-call-999", nil)
		missingReq.AddCookie(cookie)
		missingRec := httptest.NewRecorder()
		h.ServeHTTP(missingRec, missingReq)
		assertStatusAndJSONContentType(t, missingRec, http.StatusNotFound)
		assertHeaderEquals(t, missingRec, "Cache-Control", "no-store")
		missingBody := decodeJSONObject(t, missingRec)
		assertObjectField(t, missingBody, "detail")

		missingHead := httptest.NewRequest(http.MethodHead, "/api/monitor/realtime/evicted-call-999", nil)
		missingHead.AddCookie(cookie)
		missingHeadRec := httptest.NewRecorder()
		h.ServeHTTP(missingHeadRec, missingHead)
		assertHeadEmpty(t, missingHeadRec, http.StatusNotFound)
		assertHeaderEquals(t, missingHeadRec, "Cache-Control", "no-store")

		// 校验旧模式绝不附加 dashboard / epoch / as_of / stage_breakdown，且完全符合 admin.json 封闭契约。
		if _, hasDash := monPayload["dashboard"]; hasDash {
			t.Fatalf("legacy GET /api/monitor/realtime must not attach dashboard")
		}
		for _, extra := range []string{"epoch", "as_of", "stage_breakdown"} {
			if _, exists := detailPayload[extra]; exists {
				t.Fatalf("legacy GET /api/monitor/realtime/{call_id} must not attach %q", extra)
			}
		}

		adminRaw, err := os.ReadFile(filepath.Join("..", "..", "frontend", "openapi", "admin.json"))
		if err != nil {
			t.Fatalf("read admin.json: %v", err)
		}
		adminDoc := mustUnmarshalMap(t, adminRaw)
		validateAgainstOpenAPISchema(t, adminDoc, "MonitorRealtimeResponse", monPayload, "legacy:/api/monitor/realtime")
		validateAgainstOpenAPISchema(t, adminDoc, "MonitorRealtimeDetailResponse", detailPayload, "legacy:/api/monitor/realtime/{call_id}")

		// GET|HEAD /api/monitor/realtime?view=dashboard&range_seconds=300|900 严格逐字段匹配 admin.json 封闭契约。
		for _, tc := range []struct {
			path       string
			wantRange  float64
			wantSeries int
		}{
			{"/api/monitor/realtime?view=dashboard&range_seconds=300", 300, 61},
			{"/api/monitor/realtime?view=dashboard&range_seconds=900", 900, 181},
		} {
			dashReq := httptest.NewRequest(http.MethodGet, tc.path, nil)
			dashReq.AddCookie(cookie)
			dashRec := httptest.NewRecorder()
			h.ServeHTTP(dashRec, dashReq)
			assertStatusAndJSONContentType(t, dashRec, http.StatusOK)
			assertHeaderEquals(t, dashRec, "Cache-Control", "no-store")
			dashResp := decodeJSONObject(t, dashRec)
			validateAgainstOpenAPISchema(t, adminDoc, "MonitorRealtimeResponse", dashResp, "dashboard:"+tc.path)

			dashObj := assertObjectField(t, dashResp, "dashboard")
			assertNonEmptyStringField(t, dashObj, "epoch")
			assertNonEmptyStringField(t, dashObj, "as_of")
			assertNumberField(t, dashObj, "range_seconds", tc.wantRange)
			if lines := assertArrayField(t, dashObj, "lines"); len(lines) != 4 {
				t.Fatalf("GET %s dashboard.lines len=%d, want 4", tc.path, len(lines))
			}
			if series := assertArrayField(t, dashObj, "series"); len(series) != tc.wantSeries {
				t.Fatalf("GET %s dashboard.series len=%d, want %d", tc.path, len(series), tc.wantSeries)
			}
			if ex := assertArrayField(t, dashObj, "exceptions"); len(ex) != 2 {
				t.Fatalf("GET %s dashboard.exceptions len=%d, want 2 (1 failed + 1 429)", tc.path, len(ex))
			}

			dashHead := httptest.NewRequest(http.MethodHead, tc.path, nil)
			dashHead.AddCookie(cookie)
			dashHeadRec := httptest.NewRecorder()
			h.ServeHTTP(dashHeadRec, dashHead)
			assertHeadEmpty(t, dashHeadRec, http.StatusOK)
			assertHeaderEquals(t, dashHeadRec, "Cache-Control", "no-store")
		}

		// GET|HEAD /api/monitor/realtime/{call_id}?view=dashboard 返回 epoch + as_of + stage_breakdown。
		dashDetailReq := httptest.NewRequest(http.MethodGet, "/api/monitor/realtime/call-active-1?view=dashboard", nil)
		dashDetailReq.AddCookie(cookie)
		dashDetailRec := httptest.NewRecorder()
		h.ServeHTTP(dashDetailRec, dashDetailReq)
		assertStatusAndJSONContentType(t, dashDetailRec, http.StatusOK)
		assertHeaderEquals(t, dashDetailRec, "Cache-Control", "no-store")
		dashDetailPayload := decodeJSONObject(t, dashDetailRec)
		validateAgainstOpenAPISchema(t, adminDoc, "MonitorRealtimeDetailResponse", dashDetailPayload, "dashboard:/api/monitor/realtime/{call_id}")
		assertNonEmptyStringField(t, dashDetailPayload, "epoch")
		assertNonEmptyStringField(t, dashDetailPayload, "as_of")
		if spans := assertArrayField(t, dashDetailPayload, "stage_breakdown"); len(spans) != 2 {
			t.Fatalf("dashboard detail stage_breakdown len=%d, want 2", len(spans))
		}

		dashDetailHead := httptest.NewRequest(http.MethodHead, "/api/monitor/realtime/call-active-1?view=dashboard", nil)
		dashDetailHead.AddCookie(cookie)
		dashDetailHeadRec := httptest.NewRecorder()
		h.ServeHTTP(dashDetailHeadRec, dashDetailHead)
		assertHeadEmpty(t, dashDetailHeadRec, http.StatusOK)
		assertHeaderEquals(t, dashDetailHeadRec, "Cache-Control", "no-store")

		// 非法 view / range_seconds 返回 400 ErrorDetailEnvelope + no-store，HEAD 无体。
		for _, bad := range []struct {
			path string
			code string
		}{
			{"/api/monitor/realtime?view=invalid", "invalid_monitor_view"},
			{"/api/monitor/realtime?view=dashboard&range_seconds=600", "invalid_monitor_range"},
			{"/api/monitor/realtime/call-active-1?view=invalid", "invalid_monitor_view"},
		} {
			badReq := httptest.NewRequest(http.MethodGet, bad.path, nil)
			badReq.AddCookie(cookie)
			badRec := httptest.NewRecorder()
			h.ServeHTTP(badRec, badReq)
			assertDetailError(t, badRec, http.StatusBadRequest, bad.code)
			assertHeaderEquals(t, badRec, "Cache-Control", "no-store")

			badHead := httptest.NewRequest(http.MethodHead, bad.path, nil)
			badHead.AddCookie(cookie)
			badHeadRec := httptest.NewRecorder()
			h.ServeHTTP(badHeadRec, badHead)
			assertHeadEmpty(t, badHeadRec, http.StatusBadRequest)
			assertHeaderEquals(t, badHeadRec, "Cache-Control", "no-store")
		}
	})

	t.Run("accounts_ids_opaque_and_zero_quota_summary_wire_format", func(t *testing.T) {
		fixedNow := time.Date(2026, 12, 28, 14, 0, 0, 0, time.UTC)
		setAdminAccountsTestClock(t, func() time.Time { return fixedNow })

		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "config.json")
		const adminPass = "f2-accounts-admin-pass-123"
		if err := os.WriteFile(cfgPath, []byte(`{"auth-key":"`+adminPass+`"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		store, err := config.Load(config.LoadOptions{
			Path:    cfgPath,
			Version: "3.1.0-f2acc",
			Env:     testkit.CleanEnv(nil),
		})
		if err != nil {
			t.Fatal(err)
		}

		const secretToken = "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJmMi1zZWNyZXQifQ.secretSigXYZ"
		const secretSession = "sess_f2_secret_never_in_opaque_ids"
		rawAccounts := []map[string]any{
			{
				"id":                     "acc-f2-zero-confirmed",
				"access_token":           secretToken,
				"source_type":            "web",
				"channel_id":             "chatgpt",
				"status":                 "正常",
				"quota":                  0,
				"last_remote_checked_at": fixedNow.Add(-5 * time.Minute).Format(time.RFC3339),
			},
			{
				"id":           "acc-f2-unlimited",
				"access_token": "tok-f2-unlimited-secret",
				"source_type":  "codex",
				"channel_id":   "chatgpt",
				"is_codex":     true,
				"status":       "正常",
				"quota":        -1,
			},
			{
				"id":                  "acc-f2-unknown",
				"access_token":        "tok-f2-unknown-secret",
				"source_type":         "web",
				"channel_id":          "chatgpt",
				"status":              "正常",
				"quota":               0,
				"image_quota_unknown": true,
			},
			{
				"id":                "acc-f2-viv-zero",
				"session_token":     secretSession,
				"source_type":       "vivify",
				"channel_id":        "vivify",
				"status":            "正常",
				"remaining_credits": 0,
			},
			{
				"id":           "acc-f2-demo-skip",
				"access_token": "tok-f2-demo-secret",
				"source_type":  "web",
				"channel_id":   "chatgpt",
				"status":       "正常",
				"quota":        10,
				"is_demo":      true,
			},
		}

		pool := accounts.NewPoolFromRaw(rawAccounts, accounts.PoolConfig{
			Concurrency: 2,
			Now:         func() time.Time { return fixedNow },
		})

		h := NewServer(Options{
			Config:   store,
			Logger:   observability.NewLogger(nil),
			Storage:  storage.Memory{Accounts: rawAccounts},
			Channels: channels.Default(),
			Accounts: pool,
		}).Handler()
		cookie, _, _ := performF1AdminLogin(t, h, adminPass, "10.88.0.4:42004")

		// 1. GET /api/accounts/summary 核对全池及分渠道 zero_quota_count。
		sumReq := httptest.NewRequest(http.MethodGet, "/api/accounts/summary", nil)
		sumReq.AddCookie(cookie)
		sumRec := httptest.NewRecorder()
		h.ServeHTTP(sumRec, sumReq)
		assertStatusAndJSONContentType(t, sumRec, http.StatusOK)
		assertHeaderEquals(t, sumRec, "Cache-Control", "no-store")
		sumPayload := decodeJSONObject(t, sumRec)
		assertNumberField(t, sumPayload, "zero_quota_count", 2)
		byCh := assertObjectField(t, sumPayload, "by_channel")
		assertNumberField(t, assertObjectField(t, byCh, "chatgpt"), "zero_quota_count", 1)
		assertNumberField(t, assertObjectField(t, byCh, "vivify"), "zero_quota_count", 1)

		// 2. GET /api/accounts?status_mode=effective 核对显式 meter_kind / quota_state / quota_value。
		listReq := httptest.NewRequest(http.MethodGet, "/api/accounts?status_mode=effective&page=1&page_size=20", nil)
		listReq.AddCookie(cookie)
		listRec := httptest.NewRecorder()
		h.ServeHTTP(listRec, listReq)
		assertStatusAndJSONContentType(t, listRec, http.StatusOK)
		listPayload := decodeJSONObject(t, listRec)
		byID := make(map[string]map[string]any)
		for _, elem := range assertArrayField(t, listPayload, "items") {
			row := elem.(map[string]any)
			byID[assertNonEmptyStringField(t, row, "id")] = row
		}
		assertStringField(t, byID["acc-f2-zero-confirmed"], "meter_kind", "quota")
		assertStringField(t, byID["acc-f2-zero-confirmed"], "quota_state", "known")
		assertNumberField(t, byID["acc-f2-zero-confirmed"], "quota_value", 0)

		assertStringField(t, byID["acc-f2-unlimited"], "meter_kind", "quota")
		assertStringField(t, byID["acc-f2-unlimited"], "quota_state", "unlimited")
		if val, exists := byID["acc-f2-unlimited"]["quota_value"]; !exists || val != nil {
			t.Fatalf("unlimited account quota_value = %#v (exists=%v), want explicit null", val, exists)
		}

		assertStringField(t, byID["acc-f2-unknown"], "meter_kind", "quota")
		assertStringField(t, byID["acc-f2-unknown"], "quota_state", "unknown")
		if val, exists := byID["acc-f2-unknown"]["quota_value"]; !exists || val != nil {
			t.Fatalf("unknown account quota_value = %#v (exists=%v), want explicit null", val, exists)
		}

		assertStringField(t, byID["acc-f2-viv-zero"], "meter_kind", "credits")
		assertStringField(t, byID["acc-f2-viv-zero"], "quota_state", "known")
		assertNumberField(t, byID["acc-f2-viv-zero"], "quota_value", 0)

		// 3. GET|HEAD /api/accounts/ids?id_mode=opaque（未认证 401、非法 id_mode 400、成功 200 无 tokens 零凭据、HEAD 0 字节）。
		assertUnauthenticatedGetAndHead(t, h, "/api/accounts/ids?id_mode=opaque")

		badIDModeReq := httptest.NewRequest(http.MethodGet, "/api/accounts/ids?id_mode=bogus", nil)
		badIDModeReq.AddCookie(cookie)
		badIDModeRec := httptest.NewRecorder()
		h.ServeHTTP(badIDModeRec, badIDModeReq)
		assertDetailError(t, badIDModeRec, http.StatusBadRequest, "invalid_request")
		assertHeaderEquals(t, badIDModeRec, "Cache-Control", "no-store")

		badIDModeHead := httptest.NewRequest(http.MethodHead, "/api/accounts/ids?id_mode=bogus", nil)
		badIDModeHead.AddCookie(cookie)
		badIDModeHeadRec := httptest.NewRecorder()
		h.ServeHTTP(badIDModeHeadRec, badIDModeHead)
		assertHeadEmpty(t, badIDModeHeadRec, http.StatusBadRequest)
		assertHeaderEquals(t, badIDModeHeadRec, "Cache-Control", "no-store")

		opaqueReq := httptest.NewRequest(http.MethodGet, "/api/accounts/ids?status_mode=effective&id_mode=opaque", nil)
		opaqueReq.AddCookie(cookie)
		opaqueRec := httptest.NewRecorder()
		h.ServeHTTP(opaqueRec, opaqueReq)
		assertStatusAndJSONContentType(t, opaqueRec, http.StatusOK)
		assertHeaderEquals(t, opaqueRec, "Cache-Control", "no-store")
		rawOpaqueBody := opaqueRec.Body.String()
		if strings.Contains(rawOpaqueBody, secretToken) || strings.Contains(rawOpaqueBody, secretSession) {
			t.Fatalf("opaque /api/accounts/ids leaked credentials: %s", rawOpaqueBody)
		}
		opaquePayload := decodeJSONObject(t, opaqueRec)
		assertStringField(t, opaquePayload, "id_mode", "opaque")
		assertKeyAbsent(t, opaquePayload, "tokens")
		assertNumberField(t, opaquePayload, "total", 4)
		assertRFC3339Field(t, opaquePayload, "as_of", fixedNow)
		ids := assertStringSliceField(t, opaquePayload, "account_ids")
		if len(ids) != 4 {
			t.Fatalf("opaque account_ids len = %d, want 4 (demo excluded): %v", len(ids), ids)
		}

		opaqueHead := httptest.NewRequest(http.MethodHead, "/api/accounts/ids?status_mode=effective&id_mode=opaque", nil)
		opaqueHead.AddCookie(cookie)
		opaqueHeadRec := httptest.NewRecorder()
		h.ServeHTTP(opaqueHeadRec, opaqueHead)
		assertHeadEmpty(t, opaqueHeadRec, http.StatusOK)
		assertHeaderEquals(t, opaqueHeadRec, "Cache-Control", "no-store")

		// 兼容验证 legacy 模式返回 {tokens, total, as_of} 且不含 id_mode / account_ids。
		legacyReq := httptest.NewRequest(http.MethodGet, "/api/accounts/ids?status_mode=effective&id_mode=legacy", nil)
		legacyReq.AddCookie(cookie)
		legacyRec := httptest.NewRecorder()
		h.ServeHTTP(legacyRec, legacyReq)
		assertStatusAndJSONContentType(t, legacyRec, http.StatusOK)
		legacyPayload := decodeJSONObject(t, legacyRec)
		assertKeyAbsent(t, legacyPayload, "id_mode")
		assertKeyAbsent(t, legacyPayload, "account_ids")
		assertNumberField(t, legacyPayload, "total", 4)
		assertStringSliceField(t, legacyPayload, "tokens")
	})
}

// ============================================================================
// Wire-format contract tests for all 22 F3 operations (Keys 7 + Proxy 12 + Settings 3)
// ============================================================================

// TestF3OpenAPIRealHandlerWireContract 通过隔离 httptest.NewRecorder() + 真实 Server.Handler()
// 实测 F3 全部 22 个管理端操作（应用密钥 7、代理池 12、共享设置 3）：
//   - 未认证（401）与外部应用 API Key Bearer（401/403 拒绝）边界；
//   - 全部 6 个新增 HEAD 操作响应体严格为空（认证 200 / 未认证 401）；
//   - /api/keys 全生命周期（Cache-Control: no-store、首次明文 key、PATCH/POST 兼容更新、
//     动态 ID 单段编码防走私、轮换、DELETE 可选 JSON 控制体与 409 冲突）；
//   - /api/proxy、/api/proxy/runtime、/api/proxy/profiles、/api/proxy/groups
//     （同快照 generation、密码脱敏 [REDACTED]@、POST upsert、DELETE JSON 控制体与 reference_conflict）；
//   - /api/settings（GET config+generation、HEAD 空体、POST 结构化 patch+expected_generation+idempotency_key）。
func TestF3OpenAPIRealHandlerWireContract(t *testing.T) {
	const (
		adminPass      = "f3-contract-admin-pass-123"
		profileSecret  = "f3-profile-secret-pwd-999"
		groupSecret    = "f3-group-node-secret-888"
		settingsSecret = "f3-settings-proxy-secret-777"
		originURL      = "http://127.0.0.1:8000"
	)

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	authKeysPath := filepath.Join(dir, "auth_keys.json")
	accountsPath := filepath.Join(dir, "accounts.json")
	usagePath := filepath.Join(dir, "channel_usage.json")

	initialCfg := `{
		"auth-key": "` + adminPass + `",
		"proxy": "http://u:` + settingsSecret + `@127.0.0.1:18080",
		"fallback_proxy": "",
		"proxy_profiles": [
			{
				"id": "init-prof",
				"name": "Init Profile",
				"proxy": "socks5://alice:` + profileSecret + `@127.0.0.1:11080",
				"no_proxy": "localhost",
				"enabled": true,
				"notes": "seeded"
			}
		],
		"proxy_groups": [
			{
				"id": "init-group",
				"name": "Init Group",
				"strategy": "round_robin",
				"rotation_interval_minutes": 15,
				"enabled": true,
				"notes": "seeded-group",
				"nodes": [
					{
						"id": "n1",
						"name": "Node 1",
						"url": "http://bob:` + groupSecret + `@127.0.0.1:18081",
						"enabled": true,
						"image_concurrency_limit": 30,
						"notes": "primary"
					}
				]
			}
		]
	}`
	if err := os.WriteFile(cfgPath, []byte(initialCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(authKeysPath, []byte(`[]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(accountsPath, []byte(`[]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(usagePath, []byte(`[]`), 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := config.Load(config.LoadOptions{
		Path:    cfgPath,
		Version: "3.1.0-f3contract",
		Env:     testkit.CleanEnv(nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	reader := storage.NewJSONReader(storage.JSONOptions{
		AccountsPath: accountsPath,
		AuthKeysPath: authKeysPath,
		UsagePath:    usagePath,
	})
	writer := storage.NewJSONWriter(storage.JSONOptions{
		AuthKeysPath: authKeysPath,
	})
	reg := channels.Default()
	keysRepo := auth.NewKeyRepository(writer, reader, authKeysPath, reg, store.VerifyAdminPassword)
	proxyReg := proxy.LoadGroupRegistry(store.Raw())

	h := NewServer(Options{
		Config:   store,
		Logger:   observability.NewLogger(nil),
		Storage:  reader,
		Channels: reg,
		Proxy:    proxyReg,
		Keys:     keysRepo,
	}).Handler()

	cookie, csrf, _ := performF1AdminLogin(t, h, adminPass, "10.77.0.1:43001")

	adminReq := func(method, target, body string) *httptest.ResponseRecorder {
		var bodyReader io.Reader
		if body != "" {
			bodyReader = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, originURL+target, bodyReader)
		req.Host = "127.0.0.1:8000"
		req.AddCookie(cookie)
		if method == http.MethodPost || method == http.MethodPatch || method == http.MethodDelete || method == http.MethodPut {
			req.Header.Set("Origin", originURL)
			req.Header.Set(auth.CSRFHeaderName, csrf)
			if body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. 先创建一把真实应用 API Key，用于验证外部 API Key Bearer 绝不能访问任何管理端 F3 路由。
	createRec := adminReq(http.MethodPost, "/api/keys", `{
		"name": "f3-wire-key",
		"enabled": true,
		"allowed_channels": ["chatgpt"],
		"allowed_routes": ["web"],
		"ip_allow": ["203.0.113.10"],
		"ip_deny": ["198.51.100.0/24"],
		"expected_generation": 0,
		"idempotency_key": "idem-f3-create-1"
	}`)
	assertStatusAndJSONContentType(t, createRec, http.StatusOK)
	assertHeaderEquals(t, createRec, "Cache-Control", "no-store")
	createBody := decodeJSONObject(t, createRec)
	rawKey := assertNonEmptyStringField(t, createBody, "key")
	if !strings.HasPrefix(rawKey, "sk-") {
		t.Fatalf("created key = %q, want sk-... prefix", rawKey)
	}
	assertNumberField(t, createBody, "generation", 1)
	assertNumberField(t, createBody, "current_generation", 1)
	assertNumberField(t, createBody, "previous_generation", 0)
	assertBoolField(t, createBody, "idempotent", false)
	assertBoolField(t, createBody, "degraded", false)
	createdItem := assertObjectField(t, createBody, "item")
	keyID := assertNonEmptyStringField(t, createdItem, "id")
	assertStringField(t, createdItem, "name", "f3-wire-key")
	assertBoolField(t, createdItem, "enabled", true)
	assertNonEmptyStringField(t, createdItem, "key_prefix")
	assertObjectField(t, createdItem, "usage_summary")
	if len(assertArrayField(t, createBody, "items")) != 1 {
		t.Fatalf("POST /api/keys items len = %d, want 1", len(assertArrayField(t, createBody, "items")))
	}

	// 同幂等键重放 POST /api/keys 必须返回 409 secret_replay_unavailable + Cache-Control: no-store。
	replayCreateRec := adminReq(http.MethodPost, "/api/keys", `{
		"name": "f3-wire-key",
		"enabled": true,
		"allowed_channels": ["chatgpt"],
		"allowed_routes": ["web"],
		"ip_allow": ["203.0.113.10"],
		"ip_deny": ["198.51.100.0/24"],
		"expected_generation": 0,
		"idempotency_key": "idem-f3-create-1"
	}`)
	assertDetailError(t, replayCreateRec, http.StatusConflict, "secret_replay_unavailable")
	assertHeaderEquals(t, replayCreateRec, "Cache-Control", "no-store")
	if strings.Contains(replayCreateRec.Body.String(), rawKey) {
		t.Fatalf("secret_replay_unavailable response must not leak raw key")
	}

	// 2. 校验全部 6 个 F3 GET/HEAD 路径的未认证 401、应用 API Key Bearer 拒绝（401/403）与认证后 HEAD 空体 200。
	f3ReadPaths := []string{
		"/api/keys",
		"/api/proxy",
		"/api/proxy/profiles",
		"/api/proxy/groups",
		"/api/proxy/runtime",
		"/api/settings",
	}
	for _, p := range f3ReadPaths {
		assertUnauthenticatedGetAndHead(t, h, p)

		// 应用 API Key Bearer 绝不可访问管理端 GET/HEAD。
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			apiKeyReq := httptest.NewRequest(method, originURL+p, nil)
			apiKeyReq.Host = "127.0.0.1:8000"
			apiKeyReq.Header.Set("Authorization", "Bearer "+rawKey)
			apiKeyRec := httptest.NewRecorder()
			h.ServeHTTP(apiKeyRec, apiKeyReq)
			if apiKeyRec.Code != http.StatusUnauthorized && apiKeyRec.Code != http.StatusForbidden {
				t.Fatalf("API Key Bearer %s %s = %d, want 401 or 403; body=%s", method, p, apiKeyRec.Code, apiKeyRec.Body.String())
			}
			if method == http.MethodHead && apiKeyRec.Body.Len() != 0 {
				t.Fatalf("API Key Bearer HEAD %s must be empty, got %q", p, apiKeyRec.Body.String())
			}
		}

		// 管理员会话 HEAD 必须返回 200 且响应体严格为 0 字节。
		headRec := adminReq(http.MethodHead, p, "")
		assertHeadEmpty(t, headRec, http.StatusOK)
	}

	// API Key Bearer 同样不得调用管理端写接口（POST/PATCH/DELETE）。
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/keys", `{"name":"forbidden"}`},
		{http.MethodPatch, "/api/keys/" + url.PathEscape(keyID), `{"name":"forbidden"}`},
		{http.MethodPost, "/api/keys/" + url.PathEscape(keyID) + "/rotate", `{}`},
		{http.MethodDelete, "/api/keys/" + url.PathEscape(keyID), `{}`},
		{http.MethodPost, "/api/proxy/profiles", `{"id":"x","proxy":"http://127.0.0.1:8080"}`},
		{http.MethodPost, "/api/proxy/groups", `{"id":"x","nodes":[]}`},
		{http.MethodPost, "/api/settings", `{"patch":{"fallback_proxy":""}}`},
	} {
		req := httptest.NewRequest(tc.method, originURL+tc.path, strings.NewReader(tc.body))
		req.Host = "127.0.0.1:8000"
		req.Header.Set("Origin", originURL)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+rawKey)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
			t.Fatalf("API Key Bearer %s %s = %d, want 401 or 403; body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// 3. /api/keys 完整线格式：GET、PATCH & 兼容 POST、动态 ID 编码防走私、POST rotate、DELETE JSON 控制体。
	keysGetRec := adminReq(http.MethodGet, "/api/keys", "")
	assertStatusAndJSONContentType(t, keysGetRec, http.StatusOK)
	keysGetBody := decodeJSONObject(t, keysGetRec)
	assertNumberField(t, keysGetBody, "generation", 1)
	if len(assertArrayField(t, keysGetBody, "items")) != 1 {
		t.Fatalf("GET /api/keys items len = %d, want 1", len(assertArrayField(t, keysGetBody, "items")))
	}
	if strings.Contains(keysGetRec.Body.String(), rawKey) {
		t.Fatalf("GET /api/keys must not expose raw key plaintext")
	}

	// PATCH /api/keys/{id} 局部更新
	patchRec := adminReq(http.MethodPatch, "/api/keys/"+url.PathEscape(keyID), `{
		"name": "f3-wire-key-patched",
		"allowed_routes": ["codex"],
		"ip_allow": [],
		"expected_generation": 1,
		"idempotency_key": "idem-f3-patch-1"
	}`)
	assertStatusAndJSONContentType(t, patchRec, http.StatusOK)
	patchBody := decodeJSONObject(t, patchRec)
	assertNumberField(t, patchBody, "generation", 2)
	assertNumberField(t, patchBody, "current_generation", 2)
	assertNumberField(t, patchBody, "previous_generation", 1)
	assertBoolField(t, patchBody, "idempotent", false)
	assertBoolField(t, patchBody, "degraded", false)
	patchedItem := assertObjectField(t, patchBody, "item")
	assertStringField(t, patchedItem, "name", "f3-wire-key-patched")
	assertKeyAbsent(t, patchBody, "key")

	// 兼容 POST /api/keys/{id} 局部更新
	postUpdateRec := adminReq(http.MethodPost, "/api/keys/"+url.PathEscape(keyID), `{
		"enabled": false,
		"expected_generation": 2,
		"idempotency_key": "idem-f3-post-update-1"
	}`)
	assertStatusAndJSONContentType(t, postUpdateRec, http.StatusOK)
	postUpdateBody := decodeJSONObject(t, postUpdateRec)
	assertNumberField(t, postUpdateBody, "generation", 3)
	assertBoolField(t, assertObjectField(t, postUpdateBody, "item"), "enabled", false)

	// 动态 ID 含 %2F 防跨子路由走私：POST /api/keys/<id>%2Frotate 必须按单段 ID 命中更新返回 404，绝不触发轮换！
	smugglePath := "/api/keys/" + url.PathEscape(keyID+"/rotate")
	smuggleReq := httptest.NewRequest(http.MethodPost, originURL+smugglePath, strings.NewReader(`{"name":"smuggle-attempt"}`))
	smuggleReq.Host = "127.0.0.1:8000"
	smuggleReq.Header.Set("Origin", originURL)
	smuggleReq.Header.Set(auth.CSRFHeaderName, csrf)
	smuggleReq.Header.Set("Content-Type", "application/json")
	smuggleReq.AddCookie(cookie)
	smuggleRec := httptest.NewRecorder()
	h.ServeHTTP(smuggleRec, smuggleReq)
	assertDetailError(t, smuggleRec, http.StatusNotFound, "not_found")

	// POST /api/keys/{id}/rotate 返回 Cache-Control: no-store 与一次性新明文 key；同幂等键重放 409 secret_replay_unavailable。
	rotateRec := adminReq(http.MethodPost, "/api/keys/"+url.PathEscape(keyID)+"/rotate", `{
		"expected_generation": 3,
		"idempotency_key": "idem-f3-rotate-1"
	}`)
	assertStatusAndJSONContentType(t, rotateRec, http.StatusOK)
	assertHeaderEquals(t, rotateRec, "Cache-Control", "no-store")
	rotateBody := decodeJSONObject(t, rotateRec)
	rotatedKey := assertNonEmptyStringField(t, rotateBody, "key")
	if rotatedKey == rawKey {
		t.Fatalf("rotated key must differ from original key")
	}
	assertNumberField(t, rotateBody, "generation", 4)
	assertNumberField(t, rotateBody, "current_generation", 4)
	assertNumberField(t, rotateBody, "previous_generation", 3)
	assertStringField(t, assertObjectField(t, rotateBody, "item"), "id", keyID)

	replayRotateRec := adminReq(http.MethodPost, "/api/keys/"+url.PathEscape(keyID)+"/rotate", `{
		"expected_generation": 3,
		"idempotency_key": "idem-f3-rotate-1"
	}`)
	assertDetailError(t, replayRotateRec, http.StatusConflict, "secret_replay_unavailable")
	assertHeaderEquals(t, replayRotateRec, "Cache-Control", "no-store")

	// DELETE /api/keys/{id} 支持可选 JSON 控制体：错版本 409，正确版本 200 返回 deleted + items。
	badDelKeyRec := adminReq(http.MethodDelete, "/api/keys/"+url.PathEscape(keyID), `{"expected_generation":1}`)
	assertDetailError(t, badDelKeyRec, http.StatusConflict, "generation_conflict")

	delKeyRec := adminReq(http.MethodDelete, "/api/keys/"+url.PathEscape(keyID), `{
		"expected_generation": 4,
		"idempotency_key": "idem-f3-del-key-1"
	}`)
	assertStatusAndJSONContentType(t, delKeyRec, http.StatusOK)
	delKeyBody := decodeJSONObject(t, delKeyRec)
	assertStringField(t, delKeyBody, "deleted", keyID)
	assertNumberField(t, delKeyBody, "generation", 5)
	assertNumberField(t, delKeyBody, "current_generation", 5)
	assertNumberField(t, delKeyBody, "previous_generation", 4)
	assertBoolField(t, delKeyBody, "idempotent", false)
	assertBoolField(t, delKeyBody, "degraded", false)
	if len(assertArrayField(t, delKeyBody, "items")) != 0 {
		t.Fatalf("DELETE /api/keys/{id} remaining items = %d, want 0", len(assertArrayField(t, delKeyBody, "items")))
	}

	// 4. /api/proxy 与 /api/proxy/runtime 只读脱敏投影线格式验证。
	proxyAggRec := adminReq(http.MethodGet, "/api/proxy", "")
	assertStatusAndJSONContentType(t, proxyAggRec, http.StatusOK)
	testkit.AssertNoSecrets(t, "GET /api/proxy", proxyAggRec.Body.String(), profileSecret, groupSecret, settingsSecret)
	proxyAggBody := decodeJSONObject(t, proxyAggRec)
	assertArrayField(t, proxyAggBody, "groups")
	assertArrayField(t, proxyAggBody, "named_profiles")
	assertArrayField(t, proxyAggBody, "account_groups")
	assertStringField(t, proxyAggBody, "default_ref", "http://[REDACTED]@127.0.0.1:18080")
	assertStringField(t, proxyAggBody, "fallback_ref", "")
	assertObjectField(t, proxyAggBody, "runtime")

	proxyRtRec := adminReq(http.MethodGet, "/api/proxy/runtime", "")
	assertStatusAndJSONContentType(t, proxyRtRec, http.StatusOK)
	testkit.AssertNoSecrets(t, "GET /api/proxy/runtime", proxyRtRec.Body.String(), profileSecret, groupSecret, settingsSecret)
	proxyRtBody := decodeJSONObject(t, proxyRtRec)
	assertObjectField(t, proxyRtBody, "runtime")
	rtStatus := assertObjectField(t, proxyRtBody, "status")
	assertNonEmptyStringField(t, rtStatus, "egress_mode")
	assertNonEmptyStringField(t, rtStatus, "proxy_source")
	assertArrayField(t, rtStatus, "cached_clearance_hosts")

	// 5. /api/proxy/profiles GET(generation + masked) / POST / DELETE(JSON control body)。
	profListRec := adminReq(http.MethodGet, "/api/proxy/profiles", "")
	assertStatusAndJSONContentType(t, profListRec, http.StatusOK)
	testkit.AssertNoSecrets(t, "GET /api/proxy/profiles", profListRec.Body.String(), profileSecret)
	profListBody := decodeJSONObject(t, profListRec)
	assertNumberField(t, profListBody, "generation", 0)
	profItems := assertArrayField(t, profListBody, "profiles")
	if len(profItems) != 1 || profItems[0].(map[string]any)["proxy"] != "socks5://[REDACTED]@127.0.0.1:11080" {
		t.Fatalf("GET /api/proxy/profiles unexpected masked item: %#v", profItems)
	}

	const newProfSecret = "f3-new-profile-pw-555"
	profPostRec := adminReq(http.MethodPost, "/api/proxy/profiles", `{
		"id": "branch-prof",
		"name": "Branch Profile",
		"proxy": "http://u:`+newProfSecret+`@127.0.0.1:19090",
		"no_proxy": "127.0.0.1",
		"enabled": true,
		"notes": "temp",
		"create_only": true,
		"expected_generation": 0,
		"idempotency_key": "idem-f3-prof-1"
	}`)
	assertStatusAndJSONContentType(t, profPostRec, http.StatusOK)
	testkit.AssertNoSecrets(t, "POST /api/proxy/profiles", profPostRec.Body.String(), profileSecret, newProfSecret)
	profPostBody := decodeJSONObject(t, profPostRec)
	assertNumberField(t, profPostBody, "generation", 1)
	assertNumberField(t, profPostBody, "previous_generation", 0)
	assertBoolField(t, profPostBody, "idempotent", false)
	assertBoolField(t, profPostBody, "degraded", false)
	assertStringField(t, assertObjectField(t, profPostBody, "profile"), "proxy", "http://[REDACTED]@127.0.0.1:19090")
	assertArrayField(t, profPostBody, "profiles")
	assertArrayField(t, profPostBody, "groups")

	// DELETE /api/proxy/profiles/{profile_id} 带 JSON 控制体（先测版本冲突 409，再正常删除 200）。
	badDelProfRec := adminReq(http.MethodDelete, "/api/proxy/profiles/branch-prof", `{"expected_generation":0}`)
	assertDetailError(t, badDelProfRec, http.StatusConflict, "generation_conflict")

	delProfRec := adminReq(http.MethodDelete, "/api/proxy/profiles/branch-prof", `{
		"expected_generation": 1,
		"idempotency_key": "idem-f3-del-prof-1"
	}`)
	assertStatusAndJSONContentType(t, delProfRec, http.StatusOK)
	delProfBody := decodeJSONObject(t, delProfRec)
	assertStringField(t, delProfBody, "deleted", "branch-prof")
	assertNumberField(t, delProfBody, "generation", 2)
	assertNumberField(t, delProfBody, "previous_generation", 1)
	assertArrayField(t, delProfBody, "profiles")
	assertArrayField(t, delProfBody, "groups")

	// 6. /api/proxy/groups GET(generation + masked) / POST / DELETE(JSON control body + reference_conflict)。
	grpListRec := adminReq(http.MethodGet, "/api/proxy/groups", "")
	assertStatusAndJSONContentType(t, grpListRec, http.StatusOK)
	testkit.AssertNoSecrets(t, "GET /api/proxy/groups", grpListRec.Body.String(), groupSecret)
	grpListBody := decodeJSONObject(t, grpListRec)
	assertNumberField(t, grpListBody, "generation", 2)
	grpItems := assertArrayField(t, grpListBody, "groups")
	if len(grpItems) != 1 {
		t.Fatalf("GET /api/proxy/groups len = %d, want 1", len(grpItems))
	}

	const newNodeSecret = "f3-new-node-pw-666"
	grpPostRec := adminReq(http.MethodPost, "/api/proxy/groups", `{
		"id": "west-pool",
		"name": "West Pool",
		"strategy": "time_window",
		"rotation_interval_minutes": 20,
		"enabled": true,
		"notes": "west",
		"create_only": true,
		"expected_generation": 2,
		"idempotency_key": "idem-f3-grp-1",
		"nodes": [
			{
				"id": "w1",
				"name": "West 1",
				"url": "socks5://wuser:`+newNodeSecret+`@127.0.0.1:19100",
				"enabled": true,
				"image_concurrency_limit": 0,
				"notes": "unlimited"
			}
		]
	}`)
	assertStatusAndJSONContentType(t, grpPostRec, http.StatusOK)
	testkit.AssertNoSecrets(t, "POST /api/proxy/groups", grpPostRec.Body.String(), groupSecret, newNodeSecret)
	grpPostBody := decodeJSONObject(t, grpPostRec)
	assertNumberField(t, grpPostBody, "generation", 3)
	assertNumberField(t, grpPostBody, "previous_generation", 2)
	assertBoolField(t, grpPostBody, "idempotent", false)
	assertBoolField(t, grpPostBody, "degraded", false)
	createdGrp := assertObjectField(t, grpPostBody, "group")
	assertStringField(t, createdGrp, "id", "west-pool")
	assertStringField(t, createdGrp, "strategy", "time_window")
	createdNodes := assertArrayField(t, createdGrp, "nodes")
	if len(createdNodes) != 1 ||
		createdNodes[0].(map[string]any)["url"] != "socks5h://[REDACTED]@127.0.0.1:19100" ||
		createdNodes[0].(map[string]any)["image_concurrency_limit"] != float64(0) {
		t.Fatalf("POST /api/proxy/groups unexpected nodes: %#v", createdNodes)
	}

	// 7. /api/settings GET / POST（把 default/fallback 绑定到 west-pool，验证 reference_conflict 与 settings 独立 generation）。
	settingsGetRec := adminReq(http.MethodGet, "/api/settings", "")
	assertStatusAndJSONContentType(t, settingsGetRec, http.StatusOK)
	testkit.AssertNoSecrets(t, "GET /api/settings", settingsGetRec.Body.String(), settingsSecret)
	settingsGetBody := decodeJSONObject(t, settingsGetRec)
	assertNumberField(t, settingsGetBody, "generation", 0)
	settingsCfg := assertObjectField(t, settingsGetBody, "config")
	assertStringField(t, settingsCfg, "proxy", "http://[REDACTED]@127.0.0.1:18080")
	assertStringField(t, settingsCfg, "fallback_proxy", "")
	assertObjectField(t, settingsCfg, "proxy_runtime")

	settingsPostRec := adminReq(http.MethodPost, "/api/settings", `{
		"patch": {
			"proxy": "direct",
			"fallback_proxy": "group:west-pool"
		},
		"expected_generation": 0,
		"idempotency_key": "idem-f3-settings-1"
	}`)
	assertStatusAndJSONContentType(t, settingsPostRec, http.StatusOK)
	settingsPostBody := decodeJSONObject(t, settingsPostRec)
	assertNumberField(t, settingsPostBody, "generation", 1)
	assertNumberField(t, settingsPostBody, "previous_generation", 0)
	assertStringField(t, settingsPostBody, "apply_mode", config.ApplyModeHot)
	assertBoolField(t, settingsPostBody, "idempotent", false)
	assertBoolField(t, settingsPostBody, "degraded", false)
	updatedSettingsCfg := assertObjectField(t, settingsPostBody, "config")
	assertStringField(t, updatedSettingsCfg, "proxy", "direct")
	assertStringField(t, updatedSettingsCfg, "fallback_proxy", "group:west-pool")

	// settings 错版本返回 409 generation_conflict。
	badSettingsPostRec := adminReq(http.MethodPost, "/api/settings", `{
		"patch": {"fallback_proxy": ""},
		"expected_generation": 0
	}`)
	assertDetailError(t, badSettingsPostRec, http.StatusConflict, "generation_conflict")

	// west-pool 正被 fallback_proxy 引用，DELETE /api/proxy/groups/west-pool 必须返回 409 reference_conflict！
	refConflictRec := adminReq(http.MethodDelete, "/api/proxy/groups/west-pool", `{
		"expected_generation": 3,
		"idempotency_key": "idem-f3-del-grp-ref"
	}`)
	assertDetailError(t, refConflictRec, http.StatusConflict, "reference_conflict")

	// 解除 fallback_proxy 引用（settings generation 1 -> 2），再删除 west-pool（proxy generation 3 -> 4）。
	clearRefRec := adminReq(http.MethodPost, "/api/settings", `{
		"patch": {"fallback_proxy": ""},
		"expected_generation": 1,
		"idempotency_key": "idem-f3-settings-2"
	}`)
	assertStatusAndJSONContentType(t, clearRefRec, http.StatusOK)
	assertNumberField(t, decodeJSONObject(t, clearRefRec), "generation", 2)

	delGrpRec := adminReq(http.MethodDelete, "/api/proxy/groups/west-pool", `{
		"expected_generation": 3,
		"idempotency_key": "idem-f3-del-grp-ok"
	}`)
	assertStatusAndJSONContentType(t, delGrpRec, http.StatusOK)
	delGrpBody := decodeJSONObject(t, delGrpRec)
	assertStringField(t, delGrpBody, "deleted", "west-pool")
	assertNumberField(t, delGrpBody, "generation", 4)
	assertNumberField(t, delGrpBody, "previous_generation", 3)
	assertBoolField(t, delGrpBody, "idempotent", false)
	assertBoolField(t, delGrpBody, "degraded", false)
	assertArrayField(t, delGrpBody, "profiles")
	assertArrayField(t, delGrpBody, "groups")
}

// validateAgainstOpenAPISchema 直接按 frontend/openapi/admin.json 的 schema 定义递归校验实际 JSON 响应，
// 覆盖 $ref、required、additionalProperties: false、type（含可空数组类型）、enum、minimum/maximum 与数组项。
func validateAgainstOpenAPISchema(t *testing.T, adminDoc map[string]any, schemaName string, value any, path string) {
	t.Helper()
	components, _ := adminDoc["components"].(map[string]any)
	schemas, _ := components["schemas"].(map[string]any)
	schema, ok := schemas[schemaName].(map[string]any)
	if !ok {
		t.Fatalf("OpenAPI schema %q not found in admin.json", schemaName)
	}
	validateOpenAPISchemaNode(t, schemas, schema, value, path)
}

func validateOpenAPISchemaNode(t *testing.T, schemas map[string]any, schema map[string]any, value any, path string) {
	t.Helper()
	if ref, ok := schema["$ref"].(string); ok && ref != "" {
		const prefix = "#/components/schemas/"
		if !strings.HasPrefix(ref, prefix) {
			t.Fatalf("%s: unsupported $ref %q", path, ref)
		}
		targetName := strings.TrimPrefix(ref, prefix)
		target, ok := schemas[targetName].(map[string]any)
		if !ok {
			t.Fatalf("%s: $ref target %q not found", path, targetName)
		}
		validateOpenAPISchemaNode(t, schemas, target, value, path)
		return
	}

	allowedTypes := map[string]bool{}
	switch rawType := schema["type"].(type) {
	case string:
		allowedTypes[rawType] = true
	case []any:
		for _, item := range rawType {
			if s, ok := item.(string); ok {
				allowedTypes[s] = true
			}
		}
	}

	if value == nil {
		if !allowedTypes["null"] {
			t.Fatalf("%s: got null, allowed types=%v", path, allowedTypes)
		}
		return
	}

	if rawEnum, hasEnum := schema["enum"].([]any); hasEnum {
		matched := false
		for _, candidate := range rawEnum {
			if candidate == value {
				matched = true
				break
			}
		}
		if !matched {
			t.Fatalf("%s: value %#v not in enum %v", path, value, rawEnum)
		}
	}

	switch v := value.(type) {
	case map[string]any:
		if len(allowedTypes) > 0 && !allowedTypes["object"] {
			t.Fatalf("%s: got object, allowed types=%v", path, allowedTypes)
		}
		props, _ := schema["properties"].(map[string]any)
		if reqList, ok := schema["required"].([]any); ok {
			for _, rawReq := range reqList {
				reqKey, _ := rawReq.(string)
				if _, exists := v[reqKey]; !exists {
					t.Fatalf("%s: missing required property %q", path, reqKey)
				}
			}
		}
		addlProp, hasAddl := schema["additionalProperties"]
		for k, childVal := range v {
			if childSchema, known := props[k].(map[string]any); known {
				validateOpenAPISchemaNode(t, schemas, childSchema, childVal, path+"."+k)
				continue
			}
			if hasAddl {
				switch ap := addlProp.(type) {
				case bool:
					if !ap {
						t.Fatalf("%s: unexpected extra property %q (additionalProperties: false)", path, k)
					}
				case map[string]any:
					validateOpenAPISchemaNode(t, schemas, ap, childVal, path+"."+k)
				}
			}
		}
	case []any:
		if len(allowedTypes) > 0 && !allowedTypes["array"] {
			t.Fatalf("%s: got array, allowed types=%v", path, allowedTypes)
		}
		if itemSchema, ok := schema["items"].(map[string]any); ok {
			for i, elem := range v {
				validateOpenAPISchemaNode(t, schemas, itemSchema, elem, fmt.Sprintf("%s[%d]", path, i))
			}
		}
	case string:
		if len(allowedTypes) > 0 && !allowedTypes["string"] {
			t.Fatalf("%s: got string %q, allowed types=%v", path, v, allowedTypes)
		}
		if minLen, ok := schema["minLength"].(float64); ok && float64(len(v)) < minLen {
			t.Fatalf("%s: string %q shorter than minLength %v", path, v, minLen)
		}
	case float64:
		if len(allowedTypes) > 0 && !allowedTypes["number"] && !allowedTypes["integer"] {
			t.Fatalf("%s: got number %v, allowed types=%v", path, v, allowedTypes)
		}
		if allowedTypes["integer"] && !allowedTypes["number"] && v != float64(int64(v)) {
			t.Fatalf("%s: expected integer, got non-integer %v", path, v)
		}
		if minVal, ok := schema["minimum"].(float64); ok && v < minVal {
			t.Fatalf("%s: number %v < minimum %v", path, v, minVal)
		}
		if maxVal, ok := schema["maximum"].(float64); ok && v > maxVal {
			t.Fatalf("%s: number %v > maximum %v", path, v, maxVal)
		}
	case bool:
		if len(allowedTypes) > 0 && !allowedTypes["boolean"] {
			t.Fatalf("%s: got boolean %v, allowed types=%v", path, v, allowedTypes)
		}
	default:
		t.Fatalf("%s: unexpected JSON type %T", path, value)
	}
}
