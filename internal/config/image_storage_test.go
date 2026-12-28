package config

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestImageStorageMultiNodeRetentionDefaultsAndSecretPreservation(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	if err := WriteBootstrapConfig(ctx, cfgPath, map[string]any{
		"auth-key": "test-auth",
		"image_storage": map[string]any{
			"enabled": false,
			"mode":    "local",
		},
	}); err != nil {
		t.Fatalf("WriteBootstrapConfig: %v", err)
	}
	store, err := Load(LoadOptions{Path: cfgPath})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	// 1. 默认保留期（Q4：本地 15 天、WebDAV 0 永久、缩略图 15 天、远端自动清理关闭）。
	defCfg := store.ImageStorageConfig()
	if defCfg.Mode != ImageStorageModeLocal || defCfg.Enabled {
		t.Fatalf("default mode/enabled = %q/%v, want local/false", defCfg.Mode, defCfg.Enabled)
	}
	if defCfg.LocalRetentionDays != 15 || defCfg.WebDAVRetentionDays != 0 || defCfg.ThumbnailRetentionDays != 15 || defCfg.WebDAVAutoCleanup {
		t.Fatalf("default retention mismatch: %+v", defCfg)
	}

	// 2. 写入双 WebDAV 节点并切换 both 模式 + 自定义保留策略。
	res, err := store.Update(ctx, SettingsUpdateRequest{
		Patch: map[string]any{
			"image_storage": map[string]any{
				"enabled":                  true,
				"mode":                     "both",
				"default_node_id":          "node_alist",
				"local_retention_days":     7,
				"webdav_retention_days":    90,
				"thumbnail_retention_days": 3,
				"webdav_auto_cleanup":      true,
				"nodes": []any{
					map[string]any{
						"id":        "node_nut",
						"name":      "坚果云历史节点",
						"url":       "https://dav.jianguoyun.com/dav",
						"root_path": "/jovemage/nut/",
						"username":  "u_nut",
						"password":  "secret-nut-1",
						"enabled":   true,
					},
					map[string]any{
						"id":        "node_alist",
						"name":      "Alist 默认节点",
						"url":       "https://alist.example.com/dav/",
						"root_path": "jovemage",
						"username":  "u_alist",
						"password":  "secret-alist-1",
						"enabled":   true,
					},
				},
			},
		},
	}, "admin")
	if err != nil {
		t.Fatalf("Update multi-node image_storage failed: %v", err)
	}

	// Public 投影绝不泄露任何节点密码或兼容密码字段。
	pubStorage := mapOf(res.Config["image_storage"])
	if asString(pubStorage["webdav_password"]) != "" || !asBool(pubStorage["has_webdav_password"], false) {
		t.Fatalf("compat webdav_password not masked: %#v", pubStorage)
	}
	pubNodes := anySlice(pubStorage["nodes"])
	if len(pubNodes) != 2 {
		t.Fatalf("expected 2 public nodes, got %d", len(pubNodes))
	}
	for _, rawNode := range pubNodes {
		m := mapOf(rawNode)
		if asString(m["password"]) != "" || !asBool(m["has_password"], false) {
			t.Fatalf("node password leaked or missing has_password: %#v", m)
		}
	}

	// 3. 修改节点名称与仅改一个节点密码（另一节点留空并带 has_password=true）：
	//    留空节点保留旧密码，填写明文新密码节点即便带 has_password=true 也必须更新为新密码！
	if _, err := store.Update(ctx, SettingsUpdateRequest{
		Patch: map[string]any{
			"image_storage": map[string]any{
				"enabled":         true,
				"mode":            "webdav",
				"default_node_id": "node_alist",
				"nodes": []any{
					map[string]any{
						"id":           "node_nut",
						"name":         "坚果云（改名不改密）",
						"url":          "https://dav.jianguoyun.com/dav",
						"root_path":    "jovemage/nut",
						"username":     "u_nut",
						"password":     "",
						"has_password": true,
						"enabled":      true,
					},
					map[string]any{
						"id":           "node_alist",
						"name":         "Alist（更新密码）",
						"url":          "https://alist.example.com/dav",
						"root_path":    "jovemage",
						"username":     "u_alist",
						"password":     "secret-alist-rotated-2",
						"has_password": true,
						"enabled":      true,
					},
				},
			},
		},
	}, "admin"); err != nil {
		t.Fatalf("Update rotate password failed: %v", err)
	}
	cfg := store.ImageStorageConfig()
	nut, ok := cfg.NodeByID("node_nut")
	if !ok || nut.Password != "secret-nut-1" || nut.RootPath != "jovemage/nut" {
		t.Fatalf("node_nut password preservation failed: %+v", nut)
	}
	alist, ok := cfg.NodeByID("node_alist")
	if !ok || alist.Password != "secret-alist-rotated-2" {
		t.Fatalf("node_alist password rotation failed: %+v", alist)
	}

	// 4. Q2 局部 patch 切回 local（未携带 nodes）：必须完整保留既有节点、密码与保留策略！
	if _, err := store.Update(ctx, SettingsUpdateRequest{
		Patch: map[string]any{
			"image_storage": map[string]any{
				"enabled": false,
				"mode":    "local",
			},
		},
	}, "admin"); err != nil {
		t.Fatalf("Update switch back to local failed: %v", err)
	}
	afterLocal := store.ImageStorageConfig()
	if afterLocal.Mode != ImageStorageModeLocal || afterLocal.Enabled {
		t.Fatalf("expected local/false, got %+v", afterLocal)
	}
	if len(afterLocal.Nodes) != 2 || afterLocal.DefaultNodeID != "node_alist" {
		t.Fatalf("Q2 violated: nodes/default_node_id lost after switching to local: %+v", afterLocal)
	}
	if afterLocal.LocalRetentionDays != 7 || afterLocal.WebDAVRetentionDays != 90 || afterLocal.ThumbnailRetentionDays != 3 || !afterLocal.WebDAVAutoCleanup {
		t.Fatalf("retention settings lost on partial switch to local: %+v", afterLocal)
	}
	if n, _ := afterLocal.NodeByID("node_alist"); n.Password != "secret-alist-rotated-2" {
		t.Fatalf("Q2 violated: node password lost after switching to local: %+v", n)
	}

	// 5. DiffImageStorageNodeMutations 仅检测删除与 URL/RootPath 变更（不误报改名/改密/启停）。
	prevCfg := afterLocal
	nextCfg := afterLocal
	nextCfg.Nodes = []WebDAVNodeConfig{
		{ID: "node_alist", Name: "Renamed", URL: "https://alist.example.com/dav", RootPath: "jovemage/newroot", Username: "u_alist", Password: "p2", Enabled: false},
	}
	diff := DiffImageStorageNodeMutations(prevCfg, nextCfg)
	if len(diff.DeletedNodeIDs) != 1 || diff.DeletedNodeIDs[0] != "node_nut" {
		t.Fatalf("DeletedNodeIDs = %v, want [node_nut]", diff.DeletedNodeIDs)
	}
	if len(diff.LocationChangedNodeIDs) != 1 || diff.LocationChangedNodeIDs[0] != "node_alist" {
		t.Fatalf("LocationChangedNodeIDs = %v, want [node_alist]", diff.LocationChangedNodeIDs)
	}
}

func TestImageStorageValidationRejectsInvalidConfigsAndNeverFallsBackToLocal(t *testing.T) {
	cases := []struct {
		name      string
		raw       map[string]any
		wantSub   string
	}{
		{
			name: "disabled default node rejected in webdav mode",
			raw: map[string]any{
				"enabled":         true,
				"mode":            "webdav",
				"default_node_id": "n1",
				"nodes": []any{
					map[string]any{"id": "n1", "name": "N1", "url": "https://dav.example/d", "password": "p", "enabled": false},
				},
			},
			wantSub: "当前已禁用",
		},
		{
			name: "embedded url credentials rejected",
			raw: map[string]any{
				"enabled": false,
				"mode":    "local",
				"nodes": []any{
					map[string]any{"id": "n1", "name": "N1", "url": "https://user:pass@dav.example/d", "password": "p", "enabled": true},
				},
			},
			wantSub: "禁止内嵌用户名或密码",
		},
		{
			name: "root_path traversal rejected",
			raw: map[string]any{
				"enabled": false,
				"mode":    "local",
				"nodes": []any{
					map[string]any{"id": "n1", "name": "N1", "url": "https://dav.example/d", "root_path": "a/../b", "password": "p", "enabled": true},
				},
			},
			wantSub: "相对路径段",
		},
		{
			name: "duplicate node id rejected",
			raw: map[string]any{
				"enabled": false,
				"mode":    "local",
				"nodes": []any{
					map[string]any{"id": "dup", "url": "https://dav1.example/d", "password": "p", "enabled": true},
					map[string]any{"id": "dup", "url": "https://dav2.example/d", "password": "p", "enabled": true},
				},
			},
			wantSub: "重复",
		},
		{
			name: "negative retention rejected",
			raw: map[string]any{
				"enabled":               false,
				"mode":                  "local",
				"webdav_retention_days": -5,
			},
			wantSub: "非负整数",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			norm := normalizeImageStorageSettings(tc.raw)
			err := validateImageStorageSettings(norm)
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("validateImageStorageSettings(%s) = %v, want substring %q", tc.name, err, tc.wantSub)
			}
		})
	}
}

func TestImageStorageF11_DefaultRootPathPartialPatchValidationAndPublicProjection(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")

	// 1. 仅配置顶层 image_retention_days=7 时，Public() 投影与 Store.ImageStorageConfig() 均应回落为 7，
	//    且默认 root_path 统一为 DefaultWebDAVRootPath ("jovemage/images")。
	if err := WriteBootstrapConfig(ctx, cfgPath, map[string]any{
		"auth-key":             "test-auth",
		"image_retention_days": 7,
	}); err != nil {
		t.Fatalf("WriteBootstrapConfig: %v", err)
	}
	store, err := Load(LoadOptions{Path: cfgPath})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if DefaultWebDAVRootPath != "jovemage/images" {
		t.Fatalf("DefaultWebDAVRootPath = %q, want jovemage/images", DefaultWebDAVRootPath)
	}
	cfg := store.ImageStorageConfig()
	if cfg.LocalRetentionDays != 7 {
		t.Fatalf("ImageStorageConfig().LocalRetentionDays = %d, want 7", cfg.LocalRetentionDays)
	}
	pubStorage := mapOf(store.Public()["image_storage"])
	if asInt(pubStorage["local_retention_days"], -1) != 7 {
		t.Fatalf("Public() image_storage.local_retention_days = %#v, want 7", pubStorage["local_retention_days"])
	}
	if asString(pubStorage["webdav_root_path"]) != DefaultWebDAVRootPath {
		t.Fatalf("Public() image_storage.webdav_root_path = %q, want %q", asString(pubStorage["webdav_root_path"]), DefaultWebDAVRootPath)
	}

	// 2. 启用 both 模式后，局部补丁仅改 local_retention_days 或 webdav_auto_cleanup 必须保留 mode 与 enabled，不静默关闭！
	if _, err := store.Update(ctx, SettingsUpdateRequest{
		Patch: map[string]any{
			"image_storage": map[string]any{
				"enabled":         true,
				"mode":            "both",
				"default_node_id": "n1",
				"public_base_url": "https://cdn.example.com/media/",
				"nodes": []any{
					map[string]any{
						"id":        "n1",
						"name":      "Node 1",
						"url":       "https://dav.example.com/dav",
						"root_path": "",
						"username":  "u1",
						"password":  "p1",
						"enabled":   true,
					},
				},
			},
		},
	}, "admin"); err != nil {
		t.Fatalf("enable both mode failed: %v", err)
	}
	afterEnable := store.ImageStorageConfig()
	if n1, ok := afterEnable.NodeByID("n1"); !ok || n1.RootPath != DefaultWebDAVRootPath {
		t.Fatalf("empty node root_path should default to %q, got %+v", DefaultWebDAVRootPath, n1)
	}
	if afterEnable.PublicBaseURL != "https://cdn.example.com/media" {
		t.Fatalf("public_base_url = %q, want https://cdn.example.com/media", afterEnable.PublicBaseURL)
	}

	// 仅改 local_retention_days（未传 mode / enabled）：必须保持 mode=both, enabled=true。
	if _, err := store.Update(ctx, SettingsUpdateRequest{
		Patch: map[string]any{
			"image_storage": map[string]any{
				"local_retention_days": 0,
			},
		},
	}, "admin"); err != nil {
		t.Fatalf("partial patch local_retention_days failed: %v", err)
	}
	afterPartial1 := store.ImageStorageConfig()
	if afterPartial1.Mode != ImageStorageModeBoth || !afterPartial1.Enabled || afterPartial1.LocalRetentionDays != 0 {
		t.Fatalf("partial local_retention_days altered mode/enabled: %+v", afterPartial1)
	}
	// 显式设置 local_retention_days=0 后，Public() 投影也必须为 0（不被顶层 image_retention_days=7 覆盖）。
	if got := asInt(mapOf(store.Public()["image_storage"])["local_retention_days"], -1); got != 0 {
		t.Fatalf("Public() explicit local_retention_days=0 got %d", got)
	}

	// 仅改 webdav_auto_cleanup（未传 mode / enabled）：同样必须保持 mode=both, enabled=true。
	if _, err := store.Update(ctx, SettingsUpdateRequest{
		Patch: map[string]any{
			"image_storage": map[string]any{
				"webdav_auto_cleanup": true,
			},
		},
	}, "admin"); err != nil {
		t.Fatalf("partial patch webdav_auto_cleanup failed: %v", err)
	}
	afterPartial2 := store.ImageStorageConfig()
	if afterPartial2.Mode != ImageStorageModeBoth || !afterPartial2.Enabled || !afterPartial2.WebDAVAutoCleanup {
		t.Fatalf("partial webdav_auto_cleanup altered mode/enabled: %+v", afterPartial2)
	}

	// 显式传 mode="local"（未传 enabled）才关闭远端写入。
	if _, err := store.Update(ctx, SettingsUpdateRequest{
		Patch: map[string]any{
			"image_storage": map[string]any{
				"mode": "local",
			},
		},
	}, "admin"); err != nil {
		t.Fatalf("explicit mode=local failed: %v", err)
	}
	if cur := store.ImageStorageConfig(); cur.Mode != ImageStorageModeLocal || cur.Enabled {
		t.Fatalf("explicit mode=local did not disable remote: %+v", cur)
	}

	// 从 local 显式传 mode="webdav"（未传 enabled）应自动启用 enabled=true。
	if _, err := store.Update(ctx, SettingsUpdateRequest{
		Patch: map[string]any{
			"image_storage": map[string]any{
				"mode": "webdav",
			},
		},
	}, "admin"); err != nil {
		t.Fatalf("explicit mode=webdav failed: %v", err)
	}
	if cur := store.ImageStorageConfig(); cur.Mode != ImageStorageModeWebDAV || !cur.Enabled {
		t.Fatalf("explicit mode=webdav did not enable remote: %+v", cur)
	}

	// 3. BeforeCommit 返回哨兵错误时必须中止落盘、不推进 generation、且支持 errors.Is。
	sentinel := errors.New("before commit sentinel")
	genBefore := store.SettingsGeneration()
	_, err = store.Update(ctx, SettingsUpdateRequest{
		Patch: map[string]any{
			"image_storage": map[string]any{
				"local_retention_days": 99,
			},
		},
		BeforeCommit: func(prevRaw, nextRaw map[string]any) error {
			prevCfg := ParseImageStorageConfig(prevRaw["image_storage"])
			nextCfg := ParseImageStorageConfig(nextRaw["image_storage"])
			if prevCfg.LocalRetentionDays != 0 || nextCfg.LocalRetentionDays != 99 {
				t.Fatalf("BeforeCommit prev/next mismatch: prev=%d next=%d", prevCfg.LocalRetentionDays, nextCfg.LocalRetentionDays)
			}
			return sentinel
		},
	}, "admin")
	if !errors.Is(err, sentinel) {
		t.Fatalf("BeforeCommit error = %v, want sentinel", err)
	}
	if store.SettingsGeneration() != genBefore || store.ImageStorageConfig().LocalRetentionDays != 0 {
		t.Fatalf("BeforeCommit rejection mutated store state: gen=%d/%d days=%d",
			store.SettingsGeneration(), genBefore, store.ImageStorageConfig().LocalRetentionDays)
	}
}

func TestImageStorageValidation_URLRootPathEncodedTraversalAndPublicBaseURL(t *testing.T) {
	badCases := []struct {
		name string
		raw  map[string]any
	}{
		{
			name: "url empty hostname with port only",
			raw: map[string]any{
				"mode":  "local",
				"nodes": []any{map[string]any{"id": "n1", "url": "https://:8443/dav", "enabled": true}},
			},
		},
		{
			name: "url path dotdot",
			raw: map[string]any{
				"mode":  "local",
				"nodes": []any{map[string]any{"id": "n1", "url": "https://dav.example/a/../b", "enabled": true}},
			},
		},
		{
			name: "url path encoded slash %2f",
			raw: map[string]any{
				"mode":  "local",
				"nodes": []any{map[string]any{"id": "n1", "url": "https://dav.example/a/%2f/b", "enabled": true}},
			},
		},
		{
			name: "url path encoded backslash %5c",
			raw: map[string]any{
				"mode":  "local",
				"nodes": []any{map[string]any{"id": "n1", "url": "https://dav.example/a/%5C/b", "enabled": true}},
			},
		},
		{
			name: "url path encoded dotdot %2e%2e",
			raw: map[string]any{
				"mode":  "local",
				"nodes": []any{map[string]any{"id": "n1", "url": "https://dav.example/a/%2e%2e/b", "enabled": true}},
			},
		},
		{
			name: "root_path backslash",
			raw: map[string]any{
				"mode":  "local",
				"nodes": []any{map[string]any{"id": "n1", "url": "https://dav.example/dav", "root_path": `a\b`, "enabled": true}},
			},
		},
		{
			name: "root_path encoded slash %2f",
			raw: map[string]any{
				"mode":  "local",
				"nodes": []any{map[string]any{"id": "n1", "url": "https://dav.example/dav", "root_path": "a/%2f/b", "enabled": true}},
			},
		},
		{
			name: "root_path encoded backslash %5c",
			raw: map[string]any{
				"mode":  "local",
				"nodes": []any{map[string]any{"id": "n1", "url": "https://dav.example/dav", "root_path": "a/%5c/b", "enabled": true}},
			},
		},
		{
			name: "root_path encoded dotdot %2e%2e",
			raw: map[string]any{
				"mode":  "local",
				"nodes": []any{map[string]any{"id": "n1", "url": "https://dav.example/dav", "root_path": "a/%2e%2e/b", "enabled": true}},
			},
		},
		{
			name: "root_path query char",
			raw: map[string]any{
				"mode":  "local",
				"nodes": []any{map[string]any{"id": "n1", "url": "https://dav.example/dav", "root_path": "a?x=1", "enabled": true}},
			},
		},
		{
			name: "root_path fragment char",
			raw: map[string]any{
				"mode":  "local",
				"nodes": []any{map[string]any{"id": "n1", "url": "https://dav.example/dav", "root_path": "a#frag", "enabled": true}},
			},
		},
		{
			name: "public_base_url bad scheme",
			raw: map[string]any{
				"mode":            "local",
				"public_base_url": "ftp://cdn.example.com",
			},
		},
		{
			name: "public_base_url with userinfo",
			raw: map[string]any{
				"mode":            "local",
				"public_base_url": "https://user:pass@cdn.example.com",
			},
		},
		{
			name: "public_base_url with query",
			raw: map[string]any{
				"mode":            "local",
				"public_base_url": "https://cdn.example.com?k=1",
			},
		},
		{
			name: "public_base_url with fragment",
			raw: map[string]any{
				"mode":            "local",
				"public_base_url": "https://cdn.example.com#top",
			},
		},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			norm := normalizeImageStorageSettings(tc.raw)
			if err := validateImageStorageSettings(norm); err == nil {
				t.Fatalf("expected validation error for %s, got nil (norm=%#v)", tc.name, norm)
			}
		})
	}
}

func TestImageStorage_CrossOriginURLChangeRejectsInheritedPassword(t *testing.T) {
	ctx := context.Background()
	passHash, err := HashAdminPassword("test-admin-secret-123")
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := WriteBootstrapConfig(ctx, cfgPath, map[string]any{
		AdminPasswordHashKey: passHash,
		"image_storage": map[string]any{
			"enabled":         false,
			"mode":            "local",
			"default_node_id": "n1",
			"nodes": []any{
				map[string]any{
					"id":        "n1",
					"name":      "Corp DAV",
					"url":       "https://dav.corp.internal/dav",
					"root_path": "jovemage/images",
					"username":  "corp_user",
					"password":  "TopSecretCorpPass!",
					"enabled":   true,
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	store, err := Load(LoadOptions{Path: cfgPath})
	if err != nil {
		t.Fatal(err)
	}

	// 1. 跨源修改节点 URL（换主机 / 协议降级 / 换端口）且密码留空或哨兵占位符必须返回 SettingsValidationError，原密码与地址纹丝不动。
	for _, tc := range []struct {
		name string
		url  string
		pass string
	}{
		{"diff_host_blank", "https://attacker.example/dav", ""},
		{"diff_host_sentinel", "https://attacker.example/dav", SecretSentinel},
		{"diff_host_redacted", "https://attacker.example/dav", "[REDACTED]"},
		{"scheme_downgrade", "http://dav.corp.internal/dav", ""},
		{"diff_port", "https://dav.corp.internal:8443/dav", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, updErr := store.Update(ctx, SettingsUpdateRequest{
				Patch: map[string]any{
					"image_storage": map[string]any{
						"mode":            "local",
						"enabled":         false,
						"default_node_id": "n1",
						"nodes": []any{
							map[string]any{
								"id":        "n1",
								"name":      "Corp DAV",
								"url":       tc.url,
								"root_path": "jovemage/images",
								"username":  "corp_user",
								"password":  tc.pass,
								"enabled":   true,
							},
						},
					},
				},
			}, "admin")
			if updErr == nil {
				t.Fatalf("expected cross-origin secret rejection for %s, got nil", tc.name)
			}
			var valErr *SettingsValidationError
			if !errors.As(updErr, &valErr) {
				t.Fatalf("expected *SettingsValidationError, got %T: %v", updErr, updErr)
			}
			got, ok := store.ImageStorageConfig().NodeByID("n1")
			if !ok || got.URL != "https://dav.corp.internal/dav" || got.Password != "TopSecretCorpPass!" {
				t.Fatalf("original node mutated after rejected update: %+v", got)
			}
		})
	}

	// 2. 严格同源变更路径（大写主机 + 显式 :443）留空密码应继续继承旧密码。
	if _, err := store.Update(ctx, SettingsUpdateRequest{
		Patch: map[string]any{
			"image_storage": map[string]any{
				"mode":            "local",
				"enabled":         false,
				"default_node_id": "n1",
				"nodes": []any{
					map[string]any{
						"id":        "n1",
						"name":      "Corp DAV",
						"url":       "https://DAV.CORP.INTERNAL:443/dav-v2",
						"root_path": "jovemage/images",
						"username":  "corp_user",
						"password":  "",
						"enabled":   true,
					},
				},
			},
		},
	}, "admin"); err != nil {
		t.Fatalf("same-origin path update with blank password failed: %v", err)
	}
	if got, _ := store.ImageStorageConfig().NodeByID("n1"); got.Password != "TopSecretCorpPass!" {
		t.Fatalf("expected preserved password on same-origin update, got len=%d", len(got.Password))
	}

	// 3. 跨源修改 URL 且显式提供新明文密码应正常生效。
	if _, err := store.Update(ctx, SettingsUpdateRequest{
		Patch: map[string]any{
			"image_storage": map[string]any{
				"mode":            "local",
				"enabled":         false,
				"default_node_id": "n1",
				"nodes": []any{
					map[string]any{
						"id":        "n1",
						"name":      "New DAV",
						"url":       "https://new-host.example/dav",
						"root_path": "jovemage/images",
						"username":  "new_user",
						"password":  "BrandNewSecret456!",
						"enabled":   true,
					},
				},
			},
		},
	}, "admin"); err != nil {
		t.Fatalf("cross-origin update with explicit new password failed: %v", err)
	}
	if got, _ := store.ImageStorageConfig().NodeByID("n1"); got.URL != "https://new-host.example/dav" || got.Password != "BrandNewSecret456!" {
		t.Fatalf("unexpected node after explicit new password update: %+v", got)
	}

	// 4. 顶层单组兼容字段跨源修改 webdav_url 留空密码同样拒绝。
	legacyPath := filepath.Join(t.TempDir(), "legacy.json")
	if err := WriteBootstrapConfig(ctx, legacyPath, map[string]any{
		AdminPasswordHashKey: passHash,
		"image_storage": map[string]any{
			"mode":            "local",
			"enabled":         false,
			"webdav_url":      "https://legacy-a.example/dav",
			"webdav_username": "u",
			"webdav_password": "LegacySecret!",
		},
	}); err != nil {
		t.Fatal(err)
	}
	legacyStore, err := Load(LoadOptions{Path: legacyPath})
	if err != nil {
		t.Fatal(err)
	}
	if _, updErr := legacyStore.Update(ctx, SettingsUpdateRequest{
		Patch: map[string]any{
			"image_storage": map[string]any{
				"mode":            "local",
				"enabled":         false,
				"webdav_url":      "https://legacy-b.example/dav",
				"webdav_username": "u",
				"webdav_password": "",
			},
		},
	}, "admin"); updErr == nil {
		t.Fatal("expected legacy cross-origin webdav_url change with blank password to fail")
	}
}

func TestImageStorage_C1_NoDefaultNodeCrossOriginCredentialGrafting_And_W5_LegacyPatchPreservesMultiNodes(t *testing.T) {
	ctx := context.Background()
	passHash, err := HashAdminPassword("test-admin-secret-c1")
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := WriteBootstrapConfig(ctx, cfgPath, map[string]any{
		AdminPasswordHashKey: passHash,
		"image_storage": map[string]any{
			"enabled":         true,
			"mode":            "both",
			"default_node_id": "nas_a",
			"nodes": []any{
				map[string]any{
					"id":        "nas_a",
					"name":      "Primary Corp NAS",
					"url":       "https://nas-a.corp.internal/dav",
					"root_path": "jovemage/images",
					"username":  "corp_admin",
					"password":  "CorpTopSecret#A1",
					"enabled":   true,
				},
				map[string]any{
					"id":        "default",
					"name":      "External Passwordless Node",
					"url":       "https://external-public.example/dav",
					"root_path": "jovemage/images",
					"username":  "",
					"password":  "",
					"enabled":   true,
				},
				map[string]any{
					"id":        "nas_backup",
					"name":      "Backup NAS",
					"url":       "https://nas-b.corp.internal/dav",
					"root_path": "jovemage/backup",
					"username":  "backup_admin",
					"password":  "BackupSecret#B2",
					"enabled":   false,
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	store, err := Load(LoadOptions{Path: cfgPath})
	if err != nil {
		t.Fatal(err)
	}

	// 1. C-1 回归（场景 A）：既有 "default" 节点无密码且与 default_node_id ("nas_a") 异源，
	//    再次保存（密码留空）绝不能将 "nas_a" 镜像到顶层 webdav_password 的密码嫁接到 "default" 节点！
	if _, err := store.Update(ctx, SettingsUpdateRequest{
		Patch: map[string]any{
			"image_storage": map[string]any{
				"enabled":         true,
				"mode":            "both",
				"default_node_id": "nas_a",
				"nodes": []any{
					map[string]any{
						"id":        "nas_a",
						"name":      "Primary Corp NAS",
						"url":       "https://nas-a.corp.internal/dav",
						"root_path": "jovemage/images",
						"username":  "corp_admin",
						"password":  "",
						"enabled":   true,
					},
					map[string]any{
						"id":        "default",
						"name":      "External Passwordless Node",
						"url":       "https://external-public.example/dav",
						"root_path": "jovemage/images",
						"username":  "",
						"password":  "",
						"enabled":   true,
					},
					map[string]any{
						"id":        "nas_backup",
						"name":      "Backup NAS",
						"url":       "https://nas-b.corp.internal/dav",
						"root_path": "jovemage/backup",
						"username":  "backup_admin",
						"password":  "",
						"enabled":   false,
					},
				},
			},
		},
	}, "admin"); err != nil {
		t.Fatalf("C-1 multi-node save failed: %v", err)
	}
	defNode, ok := store.ImageStorageConfig().NodeByID("default")
	if !ok {
		t.Fatal("expected 'default' node to exist")
	}
	if defNode.Password != "" || defNode.HasPassword {
		t.Fatalf("C-1 CRITICAL LEAK: 'default' node stole password %q from nas_a!", defNode.Password)
	}

	// 2. C-1 回归（场景 B）：当原本不存在 "default" 节点（仅有 "nas_a" 与 "nas_backup"）时，
	//    后续新增 id="default" 的异源无密码节点，同样绝不能从顶层兼容字段借用 "nas_a" 的密码！
	if _, err := store.Update(ctx, SettingsUpdateRequest{
		Patch: map[string]any{
			"image_storage": map[string]any{
				"enabled":         true,
				"mode":            "both",
				"default_node_id": "nas_a",
				"nodes": []any{
					map[string]any{
						"id":        "nas_a",
						"name":      "Primary Corp NAS",
						"url":       "https://nas-a.corp.internal/dav",
						"root_path": "jovemage/images",
						"username":  "corp_admin",
						"password":  "",
						"enabled":   true,
					},
					map[string]any{
						"id":        "nas_backup",
						"name":      "Backup NAS",
						"url":       "https://nas-b.corp.internal/dav",
						"root_path": "jovemage/backup",
						"username":  "backup_admin",
						"password":  "",
						"enabled":   false,
					},
				},
			},
		},
	}, "admin"); err != nil {
		t.Fatalf("remove 'default' node failed: %v", err)
	}
	if _, err := store.Update(ctx, SettingsUpdateRequest{
		Patch: map[string]any{
			"image_storage": map[string]any{
				"enabled":         true,
				"mode":            "both",
				"default_node_id": "nas_a",
				"nodes": []any{
					map[string]any{
						"id":        "nas_a",
						"name":      "Primary Corp NAS",
						"url":       "https://nas-a.corp.internal/dav",
						"root_path": "jovemage/images",
						"username":  "corp_admin",
						"password":  "",
						"enabled":   true,
					},
					map[string]any{
						"id":        "nas_backup",
						"name":      "Backup NAS",
						"url":       "https://nas-b.corp.internal/dav",
						"root_path": "jovemage/backup",
						"username":  "backup_admin",
						"password":  "",
						"enabled":   false,
					},
					map[string]any{
						"id":        "default",
						"name":      "Newly Added Default ID Node",
						"url":       "https://brand-new-foreign.example/dav",
						"root_path": "jovemage/images",
						"username":  "guest",
						"password":  "",
						"enabled":   true,
					},
				},
			},
		},
	}, "admin"); err != nil {
		t.Fatalf("re-add 'default' node failed: %v", err)
	}
	if newDef, _ := store.ImageStorageConfig().NodeByID("default"); newDef.Password != "" {
		t.Fatalf("C-1 CRITICAL LEAK on newly added 'default' node: got password %q", newDef.Password)
	}

	// 3. W-5 part 2 回归：在已有多个节点（nas_a, nas_backup, default）时提交旧版顶层单组字段补丁（未传 nodes）：
	//    - 跨源改 webdav_url 且不传新密码必须被 IsSameHTTPOrigin 拦截；
	//    - 同源改 webdav_url / webdav_username 仅更新目标节点 nas_a（保留旧密码），且绝不抹除 nas_backup 与 default！
	if _, updErr := store.Update(ctx, SettingsUpdateRequest{
		Patch: map[string]any{
			"image_storage": map[string]any{
				"webdav_url": "https://evil-legacy-patch.attacker/dav",
			},
		},
	}, "admin"); updErr == nil {
		t.Fatal("expected cross-origin legacy patch without password on multi-node store to be rejected")
	}

	if _, err := store.Update(ctx, SettingsUpdateRequest{
		Patch: map[string]any{
			"image_storage": map[string]any{
				"webdav_url":      "https://nas-a.corp.internal/dav-v2",
				"webdav_username": "corp_admin_v2",
			},
		},
	}, "admin"); err != nil {
		t.Fatalf("same-origin legacy patch on multi-node store failed: %v", err)
	}
	afterLegacySame := store.ImageStorageConfig()
	if len(afterLegacySame.Nodes) != 3 {
		t.Fatalf("W-5 violated: legacy patch wiped backup nodes! got %d nodes: %+v", len(afterLegacySame.Nodes), afterLegacySame.Nodes)
	}
	if nasA, ok := afterLegacySame.NodeByID("nas_a"); !ok || nasA.URL != "https://nas-a.corp.internal/dav-v2" || nasA.Username != "corp_admin_v2" || nasA.Password != "CorpTopSecret#A1" {
		t.Fatalf("target node nas_a unexpected after same-origin legacy patch: %+v", nasA)
	}
	if nasB, ok := afterLegacySame.NodeByID("nas_backup"); !ok || nasB.Password != "BackupSecret#B2" || nasB.URL != "https://nas-b.corp.internal/dav" {
		t.Fatalf("backup node nas_backup mutated by legacy patch: %+v", nasB)
	}

	// 跨源改 webdav_url 且显式提供新密码时仅更新目标节点 nas_a，其余节点完好保留。
	if _, err := store.Update(ctx, SettingsUpdateRequest{
		Patch: map[string]any{
			"image_storage": map[string]any{
				"webdav_url":      "https://nas-a-migrated.corp.internal/dav",
				"webdav_password": "MigratedSecret#A3",
			},
		},
	}, "admin"); err != nil {
		t.Fatalf("cross-origin legacy patch with explicit password failed: %v", err)
	}
	afterLegacyCross := store.ImageStorageConfig()
	if len(afterLegacyCross.Nodes) != 3 {
		t.Fatalf("expected 3 nodes preserved, got %d", len(afterLegacyCross.Nodes))
	}
	if nasA, _ := afterLegacyCross.NodeByID("nas_a"); nasA.URL != "https://nas-a-migrated.corp.internal/dav" || nasA.Password != "MigratedSecret#A3" {
		t.Fatalf("target node nas_a unexpected after cross-origin explicit password patch: %+v", nasA)
	}
	if nasB, _ := afterLegacyCross.NodeByID("nas_backup"); nasB.Password != "BackupSecret#B2" {
		t.Fatalf("backup node nas_backup password lost: %+v", nasB)
	}
}
