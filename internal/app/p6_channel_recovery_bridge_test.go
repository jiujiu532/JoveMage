package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image/color"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/channels/chatgpt"
	"github.com/jiujiu532/jovemage/internal/channels/igly"
	"github.com/jiujiu532/jovemage/internal/channels/vivify"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/testkit"
	"github.com/jiujiu532/jovemage/internal/transport"
)

func openTestConfigStoreForP6(t *testing.T, vivBaseURL, iglyBaseURL string) *config.Store {
	t.Helper()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	raw := map[string]any{
		"channels": map[string]any{
			vivify.ChannelID: map[string]any{
				"enabled":           true,
				"base_url":          vivBaseURL,
				"poll_interval_sec": 0.005,
			},
			igly.ChannelID: map[string]any{
				"enabled":           true,
				"base_url":          iglyBaseURL,
				"poll_interval_sec": 0.005,
			},
		},
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	if err := os.WriteFile(cfgPath, encoded, 0o600); err != nil {
		t.Fatalf("write config.json: %v", err)
	}
	store, err := config.Load(config.LoadOptions{
		Path: cfgPath,
		Env: func(key string) (string, bool) {
			if key == config.AdminPasswordEnv {
				return "p6-test-admin-pass-1234", true
			}
			return "", false
		},
	})
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	return store
}

func TestOpsP6_ProviderMapExecutorBridgesOnAcceptedCallback(t *testing.T) {
	t.Parallel()

	vivUpstream := testkit.NewMockUpstream(t)
	iglyUpstream := testkit.NewMockUpstream(t)
	tr := transport.NewGoTransport()
	t.Cleanup(func() { _ = tr.Close() })

	pngA := makeP6PNG(t, 2, 2, color.NRGBA{R: 200, G: 40, B: 40, A: 255})
	pngB := makeP6PNG(t, 3, 3, color.NRGBA{R: 40, G: 200, B: 40, A: 255})

	vivUpstream.Handle(http.MethodPost, "/api/ai/generate", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{"id":"viv-bridge-1","status":"pending"}}`))
	})
	vivUpstream.Handle(http.MethodPost, "/api/ai/query", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{"id":"viv-bridge-1","status":"completed","taskResult":{"results":["/cdn/a.png"]}}}`))
	})
	vivUpstream.Handle(http.MethodGet, "/cdn/a.png", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngA)
	})

	var iglySeq atomic.Int32
	iglyUpstream.Handle(http.MethodPost, "/api/trpc/imageGeneration.startQueued", func(w http.ResponseWriter, _ *http.Request) {
		seq := iglySeq.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `[{"result":{"data":{"json":{"jobId":"igly-bridge-%d","status":"queued"}}}}]`, seq)
	})
	iglyUpstream.Handle(http.MethodGet, "/api/trpc/imageGeneration.getQueuedStatus", func(w http.ResponseWriter, r *http.Request) {
		rawInput, _ := url.QueryUnescape(r.URL.Query().Get("input"))
		var parsed map[string]map[string]map[string]any
		_ = json.Unmarshal([]byte(rawInput), &parsed)
		jobID, _ := parsed["0"]["json"]["jobId"].(string)
		imgPath := "/cdn/a.png"
		if jobID == "igly-bridge-2" {
			imgPath = "/cdn/b.png"
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `[{"result":{"data":{"json":{"id":"term-%s","jobId":%q,"status":"completed","imageUrl":%q}}}}]`, jobID, jobID, imgPath)
	})
	iglyUpstream.Handle(http.MethodGet, "/cdn/a.png", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngA)
	})
	iglyUpstream.Handle(http.MethodGet, "/cdn/b.png", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngB)
	})

	store := openTestConfigStoreForP6(t, vivUpstream.BaseURL(), iglyUpstream.BaseURL())
	providers := defaultChannelImageProviders(tr, store)
	exec := NewProviderMapExecutor(providers)

	// 1. Vivify 检查点透传
	var (
		mu         sync.Mutex
		vivReports []media.AcceptanceReport
	)
	vivOut, err := exec.Execute(context.Background(), media.ProviderRequest{
		Operation:           media.OpGenerate,
		Model:               media.ResolvedModel{ID: "vivify-gpt-image-2", ChannelID: vivify.ChannelID, LineID: vivify.LineID},
		AccountProviderView: map[string]any{"source_type": "vivify", "session_token": "viv_sess_1"},
		Prompt:              "bridge vivify checkpoint",
		N:                   1,
		OnAccepted: func(_ context.Context, report media.AcceptanceReport) error {
			mu.Lock()
			vivReports = append(vivReports, report)
			mu.Unlock()
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Vivify Execute failed: %v", err)
	}
	if len(vivOut.Images) != 1 || !bytes.Equal(vivOut.Images[0].Bytes, pngA) {
		t.Fatalf("unexpected Vivify output images: len=%d", len(vivOut.Images))
	}
	if len(vivReports) != 1 {
		t.Fatalf("expected 1 Vivify AcceptanceReport, got %d", len(vivReports))
	}
	if vivReports[0].ChannelID != vivify.ChannelID ||
		vivReports[0].Mode != media.RecoveryModeVivifyTask ||
		!vivReports[0].Complete ||
		!reflect.DeepEqual(vivReports[0].TaskIDs, []string{"viv-bridge-1"}) ||
		media.ComputeProviderBaseURLHash(vivReports[0].ProviderBaseURL) != media.ComputeProviderBaseURLHash(vivUpstream.BaseURL()) {
		t.Fatalf("unexpected Vivify AcceptanceReport: %+v", vivReports[0])
	}

	// 2. igly 排队双图按序检查点透传
	var iglyReports []media.AcceptanceReport
	iglyOut, err := exec.Execute(context.Background(), media.ProviderRequest{
		Operation:           media.OpGenerate,
		Model:               media.ResolvedModel{ID: "igly-gpt-image-2.5", ChannelID: igly.ChannelID, LineID: igly.LineID},
		AccountProviderView: map[string]any{"session_token": "igly_sess_1"},
		Prompt:              "bridge igly checkpoint",
		N:                   2,
		OnAccepted: func(_ context.Context, report media.AcceptanceReport) error {
			mu.Lock()
			iglyReports = append(iglyReports, report)
			mu.Unlock()
			return nil
		},
	})
	if err != nil {
		t.Fatalf("igly Execute failed: %v", err)
	}
	if len(iglyOut.Images) != 2 || !bytes.Equal(iglyOut.Images[0].Bytes, pngA) || !bytes.Equal(iglyOut.Images[1].Bytes, pngB) {
		t.Fatalf("unexpected igly output images")
	}
	if len(iglyReports) != 2 {
		t.Fatalf("expected 2 igly AcceptanceReports, got %d", len(iglyReports))
	}
	if iglyReports[0].Complete || !reflect.DeepEqual(iglyReports[0].TaskIDs, []string{"igly-bridge-1"}) {
		t.Fatalf("unexpected first igly report: %+v", iglyReports[0])
	}
	if !iglyReports[1].Complete || !reflect.DeepEqual(iglyReports[1].TaskIDs, []string{"igly-bridge-1", "igly-bridge-2"}) ||
		iglyReports[1].Mode != media.RecoveryModeIglyQueued ||
		media.ComputeProviderBaseURLHash(iglyReports[1].ProviderBaseURL) != media.ComputeProviderBaseURLHash(iglyUpstream.BaseURL()) {
		t.Fatalf("unexpected second igly report: %+v", iglyReports[1])
	}
}

func TestOpsP6_ProviderMapRecoveryExecutorReadOnlyAndBaseURLHash(t *testing.T) {
	t.Parallel()

	vivUpstreamA := testkit.NewMockUpstream(t)
	vivUpstreamB := testkit.NewMockUpstream(t)
	iglyUpstream := testkit.NewMockUpstream(t)
	tr := transport.NewGoTransport()
	t.Cleanup(func() { _ = tr.Close() })

	pngA := makeP6PNG(t, 2, 2, color.NRGBA{R: 15, G: 85, B: 205, A: 255})
	pngB := makeP6PNG(t, 3, 3, color.NRGBA{R: 205, G: 85, B: 15, A: 255})

	var vivGenA, vivQueryA, vivQueryB atomic.Int32
	vivUpstreamA.Handle(http.MethodPost, "/api/ai/generate", func(w http.ResponseWriter, _ *http.Request) {
		vivGenA.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	})
	vivUpstreamA.Handle(http.MethodPost, "/api/ai/query", func(w http.ResponseWriter, _ *http.Request) {
		vivQueryA.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{"id":"viv-rec-a","status":"completed","taskResult":{"results":["/cdn/a.png"]}}}`))
	})
	vivUpstreamA.Handle(http.MethodGet, "/cdn/a.png", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngA)
	})

	vivUpstreamB.Handle(http.MethodPost, "/api/ai/query", func(w http.ResponseWriter, _ *http.Request) {
		vivQueryB.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{"id":"viv-rec-b","status":"processing"}}`))
	})

	var iglyStartQueued, iglyGen, iglyStatus atomic.Int32
	iglyUpstream.Handle(http.MethodPost, "/api/trpc/imageGeneration.startQueued", func(w http.ResponseWriter, _ *http.Request) {
		iglyStartQueued.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	})
	iglyUpstream.Handle(http.MethodPost, "/api/trpc/imageGeneration.generate", func(w http.ResponseWriter, _ *http.Request) {
		iglyGen.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	})
	iglyUpstream.Handle(http.MethodGet, "/api/trpc/imageGeneration.getQueuedStatus", func(w http.ResponseWriter, r *http.Request) {
		iglyStatus.Add(1)
		rawInput, _ := url.QueryUnescape(r.URL.Query().Get("input"))
		var parsed map[string]map[string]map[string]any
		_ = json.Unmarshal([]byte(rawInput), &parsed)
		jobID, _ := parsed["0"]["json"]["jobId"].(string)
		imgPath := "/cdn/a.png"
		if jobID == "igly-rec-2" {
			imgPath = "/cdn/b.png"
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `[{"result":{"data":{"json":{"id":"img-%s","jobId":%q,"status":"completed","imageUrl":%q}}}}]`, jobID, jobID, imgPath)
	})
	iglyUpstream.Handle(http.MethodGet, "/cdn/a.png", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngA)
	})
	iglyUpstream.Handle(http.MethodGet, "/cdn/b.png", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngB)
	})

	store := openTestConfigStoreForP6(t, vivUpstreamA.BaseURL(), iglyUpstream.BaseURL())
	providers := defaultChannelImageProviders(tr, store)

	// 验证动态适配器能力边界：Vivify/igly 支持 UpstreamTaskRecoveryProvider，ChatGPT 不支持
	if _, ok := providers[vivify.ChannelID].(channels.UpstreamTaskRecoveryProvider); !ok {
		t.Fatal("dynamicVivifyProvider must implement UpstreamTaskRecoveryProvider")
	}
	if _, ok := providers[igly.ChannelID].(channels.UpstreamTaskRecoveryProvider); !ok {
		t.Fatal("dynamicIglyProvider must implement UpstreamTaskRecoveryProvider")
	}
	if _, ok := providers[chatgpt.ChannelID].(channels.UpstreamTaskRecoveryProvider); ok {
		t.Fatal("dynamicChatGPTProvider must NOT implement UpstreamTaskRecoveryProvider")
	}

	recExec := NewProviderMapRecoveryExecutor(providers, store)

	// 1. Vivify 只读查询成功且 0 次 /api/ai/generate
	vivRes, err := recExec.PollAcceptedTask(context.Background(), media.UpstreamRecoveryQuery{
		ChannelID:           vivify.ChannelID,
		LineID:              vivify.LineID,
		Mode:                media.RecoveryModeVivifyTask,
		ExpectedCount:       1,
		TaskIDs:             []string{"viv-rec-a"},
		AccountProviderView: map[string]any{"source_type": "vivify", "session_token": "viv_tok"},
	})
	if err != nil {
		t.Fatalf("Vivify PollAcceptedTask err: %v", err)
	}
	if vivRes.Status != media.UpstreamPollStatusSucceeded || len(vivRes.Images) != 1 || !bytes.Equal(vivRes.Images[0].Bytes, pngA) {
		t.Fatalf("unexpected Vivify recovery outcome: %+v", vivRes)
	}
	if vivGenA.Load() != 0 || vivQueryA.Load() != 1 {
		t.Fatalf("Vivify recovery counts mismatch: gen=%d query=%d", vivGenA.Load(), vivQueryA.Load())
	}

	// 2. igly 只读查询双图按序成功且 0 次 startQueued / generate
	iglyRes, err := recExec.PollAcceptedTask(context.Background(), media.UpstreamRecoveryQuery{
		ChannelID:           igly.ChannelID,
		LineID:              igly.LineID,
		Mode:                media.RecoveryModeIglyQueued,
		ExpectedCount:       2,
		TaskIDs:             []string{"igly-rec-1", "igly-rec-2"},
		AccountProviderView: map[string]any{"session_token": "igly_tok"},
	})
	if err != nil {
		t.Fatalf("igly PollAcceptedTask err: %v", err)
	}
	if iglyRes.Status != media.UpstreamPollStatusSucceeded || len(iglyRes.Images) != 2 ||
		!bytes.Equal(iglyRes.Images[0].Bytes, pngA) || !bytes.Equal(iglyRes.Images[1].Bytes, pngB) {
		t.Fatalf("unexpected igly recovery outcome: %+v", iglyRes)
	}
	if iglyStartQueued.Load() != 0 || iglyGen.Load() != 0 || iglyStatus.Load() != 2 {
		t.Fatalf("igly recovery counts mismatch: startQueued=%d gen=%d status=%d",
			iglyStartQueued.Load(), iglyGen.Load(), iglyStatus.Load())
	}

	// 3. ChatGPT 路由返回 recovery_provider_unavailable，0 出站
	chatRes, err := recExec.PollAcceptedTask(context.Background(), media.UpstreamRecoveryQuery{
		ChannelID:     chatgpt.ChannelID,
		LineID:        chatgpt.LineWeb,
		Mode:          media.RecoveryModeLocalOnly,
		ExpectedCount: 1,
		TaskIDs:       []string{"conv-123"},
	})
	if err != nil {
		t.Fatalf("ChatGPT PollAcceptedTask err: %v", err)
	}
	if chatRes.Status != media.UpstreamPollStatusUncertain || chatRes.ReasonCode != "recovery_provider_unavailable" {
		t.Fatalf("expected recovery_provider_unavailable for chatgpt, got %+v", chatRes)
	}

	// 4. CurrentProviderBaseURLHash 改址热更新检测与动态配置路由生效
	hashBefore := recExec.CurrentProviderBaseURLHash(vivify.ChannelID)
	wantHashA := media.ComputeProviderBaseURLHash(vivUpstreamA.BaseURL())
	if hashBefore != wantHashA {
		t.Fatalf("hashBefore = %q, want %q", hashBefore, wantHashA)
	}
	iglyHash := recExec.CurrentProviderBaseURLHash(igly.ChannelID)
	if iglyHash != media.ComputeProviderBaseURLHash(iglyUpstream.BaseURL()) {
		t.Fatalf("iglyHash = %q, want %q", iglyHash, media.ComputeProviderBaseURLHash(iglyUpstream.BaseURL()))
	}

	// 热更新 channels.vivify.base_url 至 B 地址（故意附带尾部斜杠检验规范化一致）
	_, err = store.Update(context.Background(), config.SettingsUpdateRequest{
		Patch: map[string]any{
			"channels": map[string]any{
				vivify.ChannelID: map[string]any{
					"base_url": vivUpstreamB.BaseURL() + "/",
				},
			},
		},
	}, "admin")
	if err != nil {
		t.Fatalf("store.Update vivify base_url failed: %v", err)
	}

	hashAfter := recExec.CurrentProviderBaseURLHash(vivify.ChannelID)
	wantHashB := media.ComputeProviderBaseURLHash(vivUpstreamB.BaseURL())
	if hashAfter != wantHashB || hashAfter == hashBefore {
		t.Fatalf("hashAfter = %q, want %q (different from %q)", hashAfter, wantHashB, hashBefore)
	}

	// 热更新后动态 provider 立即路由至新地址 B
	vivResB, err := recExec.PollAcceptedTask(context.Background(), media.UpstreamRecoveryQuery{
		ChannelID:           vivify.ChannelID,
		LineID:              vivify.LineID,
		Mode:                media.RecoveryModeVivifyTask,
		ExpectedCount:       1,
		TaskIDs:             []string{"viv-rec-b"},
		AccountProviderView: map[string]any{"source_type": "vivify", "session_token": "viv_tok"},
	})
	if err != nil {
		t.Fatalf("Vivify hot-reloaded PollAcceptedTask err: %v", err)
	}
	if vivResB.Status != media.UpstreamPollStatusPending || vivQueryB.Load() != 1 || vivQueryA.Load() != 1 {
		t.Fatalf("expected hot-reloaded poll to hit upstream B: res=%+v queryA=%d queryB=%d",
			vivResB, vivQueryA.Load(), vivQueryB.Load())
	}
}

func TestOpsP6_StaticPluginBaseURLPrecedenceOverStore(t *testing.T) {
	t.Parallel()

	store := openTestConfigStoreForP6(t, "https://store-vivify.example", "https://store-igly.example")

	// 1. 静态插件显式配置 BaseURL 时优先于 e.store
	staticPtrExec := NewProviderMapRecoveryExecutor(map[string]channels.ImageProvider{
		vivify.ChannelID: &vivify.Plugin{BaseURL: "https://static-vivify-ptr.example/"},
		igly.ChannelID:   &igly.Plugin{BaseURL: "https://static-igly-ptr.example/"},
	}, store)
	if got := staticPtrExec.CurrentProviderBaseURLHash(vivify.ChannelID); got != media.ComputeProviderBaseURLHash("https://static-vivify-ptr.example") {
		t.Fatalf("static *vivify.Plugin BaseURL hash mismatch: got %q", got)
	}
	if got := staticPtrExec.CurrentProviderBaseURLHash(igly.ChannelID); got != media.ComputeProviderBaseURLHash("https://static-igly-ptr.example") {
		t.Fatalf("static *igly.Plugin BaseURL hash mismatch: got %q", got)
	}

	staticValExec := NewProviderMapRecoveryExecutor(map[string]channels.ImageProvider{
		vivify.ChannelID: vivify.Plugin{BaseURL: "https://static-vivify-val.example/"},
		igly.ChannelID:   igly.Plugin{BaseURL: "https://static-igly-val.example/"},
	}, store)
	if got := staticValExec.CurrentProviderBaseURLHash(vivify.ChannelID); got != media.ComputeProviderBaseURLHash("https://static-vivify-val.example") {
		t.Fatalf("static vivify.Plugin BaseURL hash mismatch: got %q", got)
	}
	if got := staticValExec.CurrentProviderBaseURLHash(igly.ChannelID); got != media.ComputeProviderBaseURLHash("https://static-igly-val.example") {
		t.Fatalf("static igly.Plugin BaseURL hash mismatch: got %q", got)
	}

	// 2. 静态插件 BaseURL 为空时回退读取 e.store
	emptyBaseExec := NewProviderMapRecoveryExecutor(map[string]channels.ImageProvider{
		vivify.ChannelID: &vivify.Plugin{},
		igly.ChannelID:   igly.Plugin{},
	}, store)
	if got := emptyBaseExec.CurrentProviderBaseURLHash(vivify.ChannelID); got != media.ComputeProviderBaseURLHash("https://store-vivify.example") {
		t.Fatalf("empty static vivify BaseURL must fallback to store: got %q", got)
	}
	if got := emptyBaseExec.CurrentProviderBaseURLHash(igly.ChannelID); got != media.ComputeProviderBaseURLHash("https://store-igly.example") {
		t.Fatalf("empty static igly BaseURL must fallback to store: got %q", got)
	}

	// 3. B-N3: 兼容按 ch+":"+line 键注册与查询静态插件 BaseURL
	lineKeyExec := NewProviderMapRecoveryExecutor(map[string]channels.ImageProvider{
		vivify.ChannelID + ":" + vivify.LineID: &vivify.Plugin{BaseURL: "https://line-vivify.example/"},
		igly.ChannelID + ":queued":            &igly.Plugin{BaseURL: "https://line-igly-queued.example/"},
	}, store)
	if got := lineKeyExec.CurrentProviderBaseURLHash(vivify.ChannelID); got != media.ComputeProviderBaseURLHash("https://line-vivify.example") {
		t.Fatalf("channel lookup with ch:line key mismatch: got %q", got)
	}
	if got := lineKeyExec.CurrentProviderBaseURLHash(vivify.ChannelID + ":" + vivify.LineID); got != media.ComputeProviderBaseURLHash("https://line-vivify.example") {
		t.Fatalf("ch:line lookup mismatch: got %q", got)
	}
	if got := lineKeyExec.CurrentProviderBaseURLHash(igly.ChannelID); got != media.ComputeProviderBaseURLHash("https://line-igly-queued.example") {
		t.Fatalf("channel fallback to ch:custom line key mismatch: got %q", got)
	}
	if got := lineKeyExec.CurrentProviderBaseURLHash(igly.ChannelID + ":queued"); got != media.ComputeProviderBaseURLHash("https://line-igly-queued.example") {
		t.Fatalf("explicit ch:custom line lookup mismatch: got %q", got)
	}

	emptyLineExec := NewProviderMapRecoveryExecutor(map[string]channels.ImageProvider{
		vivify.ChannelID + ":custom": &vivify.Plugin{},
	}, store)
	if got := emptyLineExec.CurrentProviderBaseURLHash(vivify.ChannelID + ":custom"); got != media.ComputeProviderBaseURLHash("https://store-vivify.example") {
		t.Fatalf("empty ch:line BaseURL must fallback to store using channel ID: got %q", got)
	}
}
