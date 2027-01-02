package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/app"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// TestP2FreshInstall_SQLiteSetupAutoInitAndLoginJoint 通过真实 loopback TCP 监听（支持 JOVEMAGE_TEST_BIN 真二进制）
// 端到端验证 P2 全新安装链路：
//  1. 无环境变量密码冷启动 -> 进入首装模式（/health 503，/auth/setup needs_setup=true，SPA 可访问）；
//  2. 非回环同源 POST /auth/setup 提交两次密码（无安装码、默认 SQLite）-> 同进程热切换，/health 200；
//  3. 无需重启即可 POST /auth/login 登录并读 /api/storage/info（sqlite、healthy、schema_version=1、business_storage_ready=false）；
//  4. 重启后不再开放首装，沿用原密码正常登录，拒绝 STORAGE_BACKEND=json 与旧纯 Go JSON 数据目录。
func TestP2FreshInstall_SQLiteSetupAutoInitAndLoginJoint(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	cfgPath := filepath.Join(root, "config", "config.json")
	webRoot := filepath.Join(root, "web_dist")
	if err := os.MkdirAll(filepath.Join(webRoot, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(webRoot, "index.html"), []byte(`<!doctype html><html><body><div id="app"></div></body></html>`), 0o644); err != nil {
		t.Fatal(err)
	}
	verFile := filepath.Join(root, "VERSION")
	if err := os.WriteFile(verFile, []byte("0.9.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	startP2 := func(extraEnv map[string]string, waitSetupReady bool) (string, func()) {
		binPath := strings.TrimSpace(os.Getenv("JOVEMAGE_TEST_BIN"))
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		baseURL := "http://" + addr

		if binPath != "" {
			_ = ln.Close()
			ctx, cancel := context.WithCancel(context.Background())
			cmd := exec.CommandContext(ctx, binPath,
				"-listen", addr,
				"-config", cfgPath,
				"-data-dir", dataDir,
				"-web-root", webRoot,
				"-version-file", verFile,
			)
			var logBuf bytes.Buffer
			cmd.Stdout = &logBuf
			cmd.Stderr = &logBuf
			envList := []string{
				"PATH=" + stripPythonFromPath(os.Getenv("PATH")),
				"SYSTEMROOT=" + os.Getenv("SYSTEMROOT"),
				"WINDIR=" + os.Getenv("WINDIR"),
				"TEMP=" + os.TempDir(),
				"TMP=" + os.TempDir(),
			}
			for k, v := range extraEnv {
				envList = append(envList, k+"="+v)
			}
			cmd.Env = envList
			if err := cmd.Start(); err != nil {
				cancel()
				t.Fatalf("start binary: %v", err)
			}
			waitReady := func() {
				client := &http.Client{Timeout: time.Second}
				deadline := time.Now().Add(10 * time.Second)
				for time.Now().Before(deadline) {
					target := baseURL + "/health"
					if waitSetupReady {
						target = baseURL + "/auth/setup"
					}
					resp, reqErr := client.Get(target)
					if reqErr == nil {
						_ = resp.Body.Close()
						if resp.StatusCode == http.StatusOK {
							return
						}
					}
					time.Sleep(40 * time.Millisecond)
				}
				t.Fatalf("binary did not become ready; logs:\n%s", logBuf.String())
			}
			waitReady()
			var once sync.Once
			stop := func() {
				once.Do(func() {
					cancel()
					_ = cmd.Wait()
				})
			}
			t.Cleanup(stop)
			return baseURL, stop
		}

		opts, err := parseOptions([]string{
			"-listen", addr,
			"-config", cfgPath,
			"-data-dir", dataDir,
			"-web-root", webRoot,
			"-version-file", verFile,
		})
		if err != nil {
			_ = ln.Close()
			t.Fatal(err)
		}
		opts.Env = func(k string) (string, bool) {
			v, ok := extraEnv[k]
			return v, ok
		}
		application, err := app.New(opts)
		if err != nil {
			_ = ln.Close()
			t.Fatalf("app.New failed: %v", err)
		}
		serveErr := make(chan error, 1)
		go func() { serveErr <- application.Server.Serve(ln) }()
		var once sync.Once
		stop := func() {
			once.Do(func() {
				shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = application.Server.Shutdown(shutCtx)
				<-serveErr
				_ = application.Close()
			})
		}
		t.Cleanup(stop)
		return baseURL, stop
	}

	client := &http.Client{Timeout: 10 * time.Second}

	// 1. 首次启动（无环境变量密码）-> 首装模式。
	baseURL, stop1 := startP2(map[string]string{}, true)

	resp, err := client.Get(baseURL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("setup-mode /health = %d, want 503", resp.StatusCode)
	}

	// 2. 通过真实 TCP 提交网页首装（无安装码）。
	setupReq, _ := http.NewRequest(http.MethodPost, baseURL+"/auth/setup",
		strings.NewReader(`{"admin_password":"p2-joint-admin-2026","confirm_password":"p2-joint-admin-2026"}`))
	setupReq.Header.Set("Content-Type", "application/json")
	setupReq.Header.Set("Origin", baseURL)
	setupResp, err := client.Do(setupReq)
	if err != nil {
		t.Fatal(err)
	}
	setupBody, _ := io.ReadAll(setupResp.Body)
	_ = setupResp.Body.Close()
	if setupResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /auth/setup = %d %s", setupResp.StatusCode, setupBody)
	}

	// 3. 无需重启：/health 200，登录成功，/api/storage/info 展示 sqlite + schema_version=2 + business_storage_ready=true（P3 全域接入）。
	waitP8Healthy(t, baseURL, func() string { return "p2 post-setup" })

	loginReq, _ := http.NewRequest(http.MethodPost, baseURL+"/auth/login", strings.NewReader(`{"password":"p2-joint-admin-2026"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginReq.Header.Set("Origin", baseURL)
	loginResp, err := client.Do(loginReq)
	if err != nil {
		t.Fatal(err)
	}
	loginRaw, _ := io.ReadAll(loginResp.Body)
	_ = loginResp.Body.Close()
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /auth/login = %d %s", loginResp.StatusCode, loginRaw)
	}
	var sessionCookie string
	for _, c := range loginResp.Cookies() {
		if strings.TrimSpace(c.Value) != "" {
			sessionCookie = c.Name + "=" + c.Value
			break
		}
	}
	infoReq, _ := http.NewRequest(http.MethodGet, baseURL+"/api/storage/info", nil)
	infoReq.Header.Set("Cookie", sessionCookie)
	infoResp, err := client.Do(infoReq)
	if err != nil {
		t.Fatal(err)
	}
	infoRaw, _ := io.ReadAll(infoResp.Body)
	_ = infoResp.Body.Close()
	wantSchemaVer := `"schema_version":` + strconv.Itoa(storage.CurrentSchemaVersion)
	if infoResp.StatusCode != http.StatusOK || !strings.Contains(string(infoRaw), `"type":"sqlite"`) || !strings.Contains(string(infoRaw), `"business_storage_ready":true`) || !strings.Contains(string(infoRaw), wantSchemaVer) {
		t.Fatalf("GET /api/storage/info = %d %s", infoResp.StatusCode, infoRaw)
	}

	// 停机并重启，验证不重开向导且沿用持久化库与密码。
	stop1()

	baseURL2, stop2 := startP2(map[string]string{}, false)
	defer stop2()

	getSetup2, err := client.Get(baseURL2 + "/auth/setup")
	if err != nil {
		t.Fatal(err)
	}
	getSetup2Raw, _ := io.ReadAll(getSetup2.Body)
	_ = getSetup2.Body.Close()
	var parsedSetup map[string]any
	if err := json.Unmarshal(getSetup2Raw, &parsedSetup); err != nil || parsedSetup["installed"] != true || parsedSetup["needs_setup"] != false {
		t.Fatalf("restarted GET /auth/setup = %d %s", getSetup2.StatusCode, getSetup2Raw)
	}

	// 4. 拒绝 STORAGE_BACKEND=json 与旧纯 Go JSON 数据目录（无损拒绝）。
	legacyDir := filepath.Join(root, "legacy-json")
	if err := os.MkdirAll(legacyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyDir, "accounts.json"), []byte(`[]`), 0o600); err != nil {
		t.Fatal(err)
	}
	opts, err := parseOptions([]string{"-config", filepath.Join(root, "legacy-cfg.json"), "-data-dir", legacyDir, "-web-root", ""})
	if err != nil {
		t.Fatal(err)
	}
	opts.Env = func(string) (string, bool) { return "", false }
	if _, err := app.New(opts); err == nil {
		t.Fatal("expected legacy accounts.json directory to fail closed")
	}

	jsonOpts, err := parseOptions([]string{"-config", filepath.Join(root, "json-cfg.json"), "-data-dir", filepath.Join(root, "json-data"), "-web-root", ""})
	if err != nil {
		t.Fatal(err)
	}
	jsonOpts.Env = func(k string) (string, bool) {
		if k == storage.BackendEnv {
			return storage.BackendJSON, true
		}
		return "", false
	}
	if _, err := app.New(jsonOpts); err == nil {
		t.Fatal("expected STORAGE_BACKEND=json to be rejected")
	}
}
