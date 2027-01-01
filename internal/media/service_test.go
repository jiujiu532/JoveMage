package media

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/logs"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
	"github.com/jiujiu532/jovemage/internal/usage"
)

type serviceHarness struct {
	sandbox   *testkit.Sandbox
	clock     *testkit.ManualClock
	pool      *accounts.Pool
	cooldown  *policy.CooldownTracker
	circuit   *policy.CircuitBreaker
	proxyReg  *proxy.GroupRegistry
	proxySel  *proxy.Selector
	proxyRes  *proxy.Resolver
	gallery   Gallery
	usageRepo *usage.UsageDomain
	logsRepo  *logs.LogsDomain
	tasksPath string
	usagePath string
	logsPath  string
	indexPath string
}

func newServiceHarness(t *testing.T, rawAccounts []map[string]any) *serviceHarness {
	t.Helper()
	sb := testkit.NewSandbox(t)
	clock := testkit.NewManualClock(time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC))

	repo := accounts.NewMemoryRepository()
	pool := accounts.NewPool(repo, accounts.PoolConfig{
		Freshness:   5 * time.Minute,
		Concurrency: 2,
		Now:         clock.Now,
	})
	if len(rawAccounts) > 0 {
		if err := pool.Reconcile(context.Background(), rawAccounts, 1); err != nil {
			t.Fatalf("reconcile accounts: %v", err)
		}
	}

	cooldown := policy.NewCooldownTracker(policy.CooldownConfig{
		DefaultRateLimitWait: 30 * time.Second,
		Now:                  clock.Now,
	})
	circuit := policy.NewCircuitBreaker(policy.CircuitConfig{
		FailureThreshold: 3,
		Cooldown:         2 * time.Minute,
		Now:              clock.Now,
	})

	proxyReg := proxy.NewGroupRegistry()
	proxySel := proxy.NewSelector(nil, clock.Now)
	proxyRes := proxy.NewResolver(proxyReg, proxySel)

	blobs, err := NewLocalBlobStore(filepath.Join(sb.DataDir, "images"))
	if err != nil {
		t.Fatalf("NewLocalBlobStore: %v", err)
	}
	indexPath := filepath.Join(sb.DataDir, "image_index.json")
	catalog, err := OpenJSONCatalog(indexPath)
	if err != nil {
		t.Fatalf("OpenJSONCatalog: %v", err)
	}

	usagePath := filepath.Join(sb.DataDir, "channel_usage.json")
	usageRepo := usage.NewUsageDomain(usagePath)

	logsPath := filepath.Join(sb.DataDir, "logs.jsonl")
	logsRepo := logs.NewLogsDomain(logsPath)

	tasksPath := filepath.Join(sb.DataDir, "image_tasks.json")

	return &serviceHarness{
		sandbox:   sb,
		clock:     clock,
		pool:      pool,
		cooldown:  cooldown,
		circuit:   circuit,
		proxyReg:  proxyReg,
		proxySel:  proxySel,
		proxyRes:  proxyRes,
		gallery:   Gallery{Blobs: blobs, Catalog: catalog},
		usageRepo: usageRepo,
		logsRepo:  logsRepo,
		tasksPath: tasksPath,
		usagePath: usagePath,
		logsPath:  logsPath,
		indexPath: indexPath,
	}
}

func (h *serviceHarness) newService(t *testing.T, resolver ModelResolver, exec ChannelExecutor) *ImageService {
	t.Helper()
	if resolver == nil {
		resolver = defaultTestModelResolver()
	}
	svc, err := NewImageService(ImageServiceConfig{
		ExecutionStorePath: h.tasksPath,
		ResolveModel:       resolver,
		Executor:           exec,
		Pool:               h.pool,
		ProxyResolver:      h.proxyRes,
		Cooldown:           h.cooldown,
		Circuit:            h.circuit,
		Gallery:            h.gallery,
		UsageRepo:          h.usageRepo,
		CallLogs:           h.logsRepo,
		Now:                h.clock.Now,
	})
	if err != nil {
		t.Fatalf("NewImageService: %v", err)
	}
	return svc
}

func defaultTestModelResolver() ModelResolver {
	models := map[string]ResolvedModel{
		"gpt-image-2": {
			ID:             "gpt-image-2",
			ChannelID:      "chatgpt",
			LineID:         "web",
			OwnedBy:        "chatgpt",
			SupportsImage:  true,
			SupportsEdit:   true,
			ChannelEnabled: true,
			ProviderWired:  true,
		},
		"codex-gpt-image-2": {
			ID:             "codex-gpt-image-2",
			ChannelID:      "chatgpt",
			LineID:         "codex",
			OwnedBy:        "chatgpt",
			SupportsImage:  true,
			SupportsEdit:   true,
			ChannelEnabled: true,
			ProviderWired:  true,
		},
		"vivify-gpt-image-2": {
			ID:             "vivify-gpt-image-2",
			ChannelID:      "vivify",
			LineID:         "vivify",
			OwnedBy:        "vivify",
			SupportsImage:  true,
			SupportsEdit:   false,
			ChannelEnabled: true,
			ProviderWired:  true,
		},
		"igly-flux-1": {
			ID:             "igly-flux-1",
			ChannelID:      "igly",
			LineID:         "igly",
			OwnedBy:        "igly",
			SupportsImage:  true,
			SupportsEdit:   false,
			ChannelEnabled: true,
			ProviderWired:  true,
		},
		"disabled-model": {
			ID:             "disabled-model",
			ChannelID:      "vivify",
			LineID:         "vivify",
			SupportsImage:  true,
			ChannelEnabled: false,
			ProviderWired:  true,
		},
		"unwired-model": {
			ID:             "unwired-model",
			ChannelID:      "igly",
			LineID:         "igly",
			SupportsImage:  true,
			ChannelEnabled: true,
			ProviderWired:  false,
		},
	}
	return func(modelID string) (ResolvedModel, bool) {
		m, ok := models[modelID]
		return m, ok
	}
}

func makeValidPNG(t *testing.T, w, h int, fill color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, fill)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func makeValidJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.SetRGBA(0, 0, color.RGBA{R: 120, G: 200, B: 80, A: 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	return buf.Bytes()
}

func makeValidGIF(t *testing.T, w, h int) []byte {
	t.Helper()
	pal := color.Palette{color.Black, color.White}
	img := image.NewPaletted(image.Rect(0, 0, w, h), pal)
	var buf bytes.Buffer
	if err := gif.Encode(&buf, img, nil); err != nil {
		t.Fatalf("gif.Encode: %v", err)
	}
	return buf.Bytes()
}

// makeMinimalVP8LWebP 构造合法的无损 RIFF+WEBP 容器头与 VP8L 帧。
func makeMinimalVP8LWebP(w, h int) []byte {
	bits := uint32((w-1)&0x3fff) | (uint32((h-1)&0x3fff) << 14)
	vp8lPayload := make([]byte, 8)
	vp8lPayload[0] = 0x2f // VP8L signature
	binary.LittleEndian.PutUint32(vp8lPayload[1:5], bits)
	vp8lPayload[5] = 0x00

	var buf bytes.Buffer
	buf.WriteString("RIFF")
	var riffSize [4]byte
	binary.LittleEndian.PutUint32(riffSize[:], uint32(4+8+len(vp8lPayload)))
	buf.Write(riffSize[:])
	buf.WriteString("WEBP")
	buf.WriteString("VP8L")
	var chunkSize [4]byte
	binary.LittleEndian.PutUint32(chunkSize[:], uint32(len(vp8lPayload)))
	buf.Write(chunkSize[:])
	buf.Write(vp8lPayload)
	return buf.Bytes()
}

// makeDecompressionBombPNGHeader 构造仅含合法 PNG 魔数 + 20000x20000 IHDR 块的图像炸弹头部。
func makeDecompressionBombPNGHeader(width, height uint32) []byte {
	var buf bytes.Buffer
	buf.Write([]byte("\x89PNG\r\n\x1a\n"))
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], 13)
	buf.Write(length[:])
	buf.WriteString("IHDR")
	var ihdr [13]byte
	binary.BigEndian.PutUint32(ihdr[0:4], width)
	binary.BigEndian.PutUint32(ihdr[4:8], height)
	ihdr[8] = 8  // bit depth
	ihdr[9] = 6  // RGBA
	ihdr[10] = 0 // compression
	ihdr[11] = 0 // filter
	ihdr[12] = 0 // interlace
	buf.Write(ihdr[:])
	// CRC 占位（image.DecodeConfig 读取 IHDR 后不强校 CRC 或直接报尺寸超限）
	buf.Write([]byte{0x00, 0x00, 0x00, 0x00})
	return buf.Bytes()
}

func assertServiceErr(t *testing.T, err error, wantStatus int, wantCode string) *ServiceError {
	t.Helper()
	if err == nil {
		t.Fatalf("expected *ServiceError(%d, %s), got nil", wantStatus, wantCode)
	}
	var svcErr *ServiceError
	if !errors.As(err, &svcErr) {
		t.Fatalf("expected *ServiceError, got %T: %v", err, err)
	}
	if svcErr.HTTPStatus != wantStatus || svcErr.Code != wantCode {
		t.Fatalf("got ServiceError(status=%d, code=%q, type=%q, msg=%q), want (status=%d, code=%q)",
			svcErr.HTTPStatus, svcErr.Code, svcErr.Type, svcErr.Message, wantStatus, wantCode)
	}
	return svcErr
}

func (h *serviceHarness) usageCount(t *testing.T) int {
	t.Helper()
	items, err := h.usageRepo.Query(context.Background(), storage.UsageQuery{Limit: 100})
	if err != nil {
		t.Fatalf("usageRepo.Query: %v", err)
	}
	return len(items)
}

func TestPreValidationRejectsBeforeAccountOrOutboundOrUsage(t *testing.T) {
	t.Parallel()
	h := newServiceHarness(t, []map[string]any{
		{"id": "acc-web", "source_type": "web", "channel_id": "chatgpt", "access_token": "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJ1IjoxfQ.sig1"},
		{"id": "acc-viv", "source_type": "vivify", "channel_id": "vivify", "access_token": "viv-secret-token-111"},
		{"id": "acc-igl", "source_type": "igly", "channel_id": "igly", "cookie": "igly_sess=secret_cookie_222"},
	})

	var outboundCalls atomic.Int32
	svc := h.newService(t, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
		outboundCalls.Add(1)
		return ProviderOutput{}, errors.New("must not reach executor")
	}))

	validPNG := makeValidPNG(t, 4, 4, color.RGBA{R: 10, G: 20, B: 30, A: 255})

	cases := []struct {
		name       string
		req        ExecuteRequest
		wantStatus int
		wantCode   string
	}{
		{
			name: "unknown_model_deleted_firefly_prefix",
			req: ExecuteRequest{
				CallerKind: CallerAPIKey,
				CallerID:   "key-1",
				Operation:  OpGenerate,
				Model:      "firefly-image-3",
				Prompt:     "a cat",
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   ErrCodeUnknownModel,
		},
		{
			name: "api_key_channel_not_in_allowed_list",
			req: ExecuteRequest{
				CallerKind:      CallerAPIKey,
				CallerID:        "key-vivify-only",
				AllowedChannels: []string{"vivify"},
				Operation:       OpGenerate,
				Model:           "gpt-image-2",
				Prompt:          "a cat",
			},
			wantStatus: http.StatusForbidden,
			wantCode:   ErrCodePermissionDenied,
		},
		{
			name: "api_key_empty_non_nil_allowed_channels_denies_all",
			req: ExecuteRequest{
				CallerKind:      CallerAPIKey,
				CallerID:        "key-zero-channels",
				AllowedChannels: []string{},
				Operation:       OpGenerate,
				Model:           "vivify-gpt-image-2",
				Prompt:          "a cat",
			},
			wantStatus: http.StatusForbidden,
			wantCode:   ErrCodePermissionDenied,
		},
		{
			name: "disabled_channel_rejected",
			req: ExecuteRequest{
				CallerKind: CallerAPIKey,
				CallerID:   "key-all",
				Operation:  OpGenerate,
				Model:      "disabled-model",
				Prompt:     "a cat",
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   ErrCodeChannelDisabled,
		},
		{
			name: "unwired_provider_rejected",
			req: ExecuteRequest{
				CallerKind: CallerAPIKey,
				CallerID:   "key-all",
				Operation:  OpGenerate,
				Model:      "unwired-model",
				Prompt:     "a cat",
			},
			wantStatus: http.StatusServiceUnavailable,
			wantCode:   ErrCodeChannelUnavailable,
		},
		{
			name: "vivify_rejects_edit_operation",
			req: ExecuteRequest{
				CallerKind: CallerAPIKey,
				CallerID:   "key-all",
				Operation:  OpEdit,
				Model:      "vivify-gpt-image-2",
				Prompt:     "edit background",
				Images:     []ImageInput{{Bytes: validPNG, FileName: "ref.png"}},
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   ErrCodeUnsupportedOperation,
		},
		{
			name: "igly_rejects_edit_even_without_image",
			req: ExecuteRequest{
				CallerKind: CallerAPIKey,
				CallerID:   "key-all",
				Operation:  OpEdit,
				Model:      "igly-flux-1",
				Prompt:     "edit background",
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   ErrCodeUnsupportedOperation,
		},
		{
			name: "generate_rejects_reference_images_on_any_channel",
			req: ExecuteRequest{
				CallerKind: CallerAPIKey,
				CallerID:   "key-all",
				Operation:  OpGenerate,
				Model:      "gpt-image-2",
				Prompt:     "generate with sneaky image",
				Images:     []ImageInput{{Bytes: validPNG, FileName: "ref.png"}},
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   ErrCodeUnsupportedOperation,
		},
		{
			name: "edit_missing_reference_image",
			req: ExecuteRequest{
				CallerKind: CallerAPIKey,
				CallerID:   "key-all",
				Operation:  OpEdit,
				Model:      "gpt-image-2",
				Prompt:     "make it sunset",
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   ErrCodeMissingImage,
		},
		{
			name: "fake_text_disguised_as_png",
			req: ExecuteRequest{
				CallerKind: CallerAPIKey,
				CallerID:   "key-all",
				Operation:  OpEdit,
				Model:      "gpt-image-2",
				Prompt:     "edit fake png",
				Images:     []ImageInput{{Bytes: []byte("not an image at all"), FileName: "fake.png", ContentType: "image/png"}},
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   ErrCodeInvalidImage,
		},
		{
			name: "truncated_png_header_without_valid_body",
			req: ExecuteRequest{
				CallerKind: CallerAPIKey,
				CallerID:   "key-all",
				Operation:  OpEdit,
				Model:      "gpt-image-2",
				Prompt:     "edit truncated png",
				Images:     []ImageInput{{Bytes: validPNG[:28], FileName: "trunc.png"}},
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   ErrCodeInvalidImage,
		},
		{
			name: "decompression_bomb_dimensions_rejected",
			req: ExecuteRequest{
				CallerKind: CallerAPIKey,
				CallerID:   "key-all",
				Operation:  OpEdit,
				Model:      "gpt-image-2",
				Prompt:     "bomb png",
				Images:     []ImageInput{{Bytes: makeDecompressionBombPNGHeader(20000, 20000), FileName: "bomb.png"}},
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   ErrCodeInvalidImage,
		},
		{
			name: "admin_diagnostic_rejects_n_greater_than_1",
			req: ExecuteRequest{
				CallerKind: CallerAdminDiagnostic,
				Operation:  OpGenerate,
				Model:      "gpt-image-2",
				Prompt:     "admin test",
				N:          2,
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   ErrCodeInvalidRequest,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := svc.Execute(context.Background(), tc.req)
			assertServiceErr(t, err, tc.wantStatus, tc.wantCode)
		})
	}

	if got := outboundCalls.Load(); got != 0 {
		t.Fatalf("expected 0 outbound calls on pre-validation rejections, got %d", got)
	}
	if got := len(h.pool.Slots()); got != 0 {
		t.Fatalf("expected 0 in-flight account reservations, got %d", got)
	}
	if got := h.usageCount(t); got != 0 {
		t.Fatalf("expected 0 usage entries, got %d", got)
	}
}

func TestValidImageFormatsAcceptedAndCorruptProviderOutputsRejected502(t *testing.T) {
	t.Parallel()
	h := newServiceHarness(t, []map[string]any{
		{"id": "acc-web", "source_type": "web", "channel_id": "chatgpt", "access_token": "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJ1IjoyfQ.sig2"},
	})

	jpegRef := makeValidJPEG(t, 8, 6)
	gifRef := makeValidGIF(t, 6, 6)
	webpMask := makeMinimalVP8LWebP(8, 6)

	var mode atomic.Int32
	svc := h.newService(t, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
		switch mode.Load() {
		case 0:
			// 返回 HTML 错误页伪装成功
			return ProviderOutput{
				Images: []ProviderImageOutput{{Bytes: []byte("<!DOCTYPE html><html><body>502 Bad Gateway</body></html>")}},
			}, nil
		case 1:
			// 返回截断损坏字节
			return ProviderOutput{
				Images: []ProviderImageOutput{{Bytes: []byte("\x89PNG\r\n\x1a\ncorrupt")}},
			}, nil
		default:
			// 返回真实合法 WebP
			return ProviderOutput{
				Images:        []ProviderImageOutput{{Bytes: makeMinimalVP8LWebP(16, 16)}},
				RevisedPrompt: "edited with jpeg+gif+webp",
				UpstreamID:    "up-ok-1",
			}, nil
		}
	}))

	// 1) 上游返回 HTML 文本 → 502 upstream_error，0 用量，0 图库文件
	mode.Store(0)
	_, err := svc.Execute(context.Background(), ExecuteRequest{
		CallerKind: CallerAPIKey,
		CallerID:   "key-1",
		Operation:  OpEdit,
		Model:      "gpt-image-2",
		Prompt:     "edit formats",
		Images:     []ImageInput{{Bytes: jpegRef}, {Bytes: gifRef}},
		Mask:       &ImageInput{Bytes: webpMask},
	})
	assertServiceErr(t, err, http.StatusBadGateway, ErrCodeUpstreamError)

	// 2) 上游返回损坏 PNG 字节 → 502 upstream_error，0 用量
	mode.Store(1)
	_, err = svc.Execute(context.Background(), ExecuteRequest{
		CallerKind: CallerAPIKey,
		CallerID:   "key-1",
		Operation:  OpEdit,
		Model:      "gpt-image-2",
		Prompt:     "edit formats",
		Images:     []ImageInput{{Bytes: jpegRef}, {Bytes: gifRef}},
		Mask:       &ImageInput{Bytes: webpMask},
	})
	assertServiceErr(t, err, http.StatusBadGateway, ErrCodeUpstreamError)
	if got := h.usageCount(t); got != 0 {
		t.Fatalf("corrupt upstream output must record 0 usage, got %d", got)
	}
	if items := h.gallery.Catalog.All(); len(items) != 0 {
		t.Fatalf("corrupt upstream output must not pollute gallery catalog, got %d", len(items))
	}

	// 3) 上游返回真实合法 WebP → 200 入库并记账 1 次
	mode.Store(2)
	res, err := svc.Execute(context.Background(), ExecuteRequest{
		CallerKind:     CallerAPIKey,
		CallerID:       "key-1",
		Operation:      OpEdit,
		Model:          "gpt-image-2",
		Prompt:         "edit formats",
		ResponseFormat: "url",
		BaseURL:        "https://gw.example.com",
		Images:         []ImageInput{{Bytes: jpegRef}, {Bytes: gifRef}},
		Mask:           &ImageInput{Bytes: webpMask},
	})
	if err != nil {
		t.Fatalf("expected valid WebP edit to succeed, got %v", err)
	}
	if len(res.Data) != 1 || res.Data[0].URL == "" || res.Data[0].RevisedPrompt != "edited with jpeg+gif+webp" {
		t.Fatalf("unexpected ExecuteResult: %+v", res)
	}
	if got := h.usageCount(t); got != 1 {
		t.Fatalf("expected 1 usage entry after valid image, got %d", got)
	}
}

func TestIdempotencyReplayConflictConcurrencyAndCallerIsolation(t *testing.T) {
	t.Parallel()
	h := newServiceHarness(t, []map[string]any{
		{"id": "acc-web-1", "source_type": "web", "channel_id": "chatgpt", "access_token": "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJ1IjoxMDF9.s1"},
		{"id": "acc-web-2", "source_type": "web", "channel_id": "chatgpt", "access_token": "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJ1IjoxMDJ9.s2"},
	})

	refImgA := makeValidPNG(t, 4, 4, color.RGBA{R: 255, G: 0, B: 0, A: 255})
	refImgB := makeValidPNG(t, 4, 4, color.RGBA{R: 0, G: 255, B: 0, A: 255})

	var upstreamCalls atomic.Int32
	blockConcurrent := atomic.Bool{}
	startedCh := make(chan struct{})
	releaseCh := make(chan struct{})

	svc := h.newService(t, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
		seq := upstreamCalls.Add(1)
		if blockConcurrent.Load() {
			close(startedCh)
			<-releaseCh
		}
		outPNG := makeValidPNG(t, 8, 8, color.RGBA{R: uint8(seq * 40), G: 100, B: 150, A: 255})
		return ProviderOutput{
			Images:        []ProviderImageOutput{{Bytes: outPNG}},
			RevisedPrompt: fmt.Sprintf("call-%d", seq),
			UpstreamID:    fmt.Sprintf("up-%d", seq),
		}, nil
	}))

	// 1. 同一 API Key + 同 IdempotencyKey 同参重放：200 复用原结果，上游仅调用 1 次，用量仅记 1 次。
	baseReq := ExecuteRequest{
		CallerKind:      CallerAPIKey,
		CallerID:        "key-alpha",
		AllowedChannels: []string{"chatgpt"},
		IdempotencyKey:  "shared-idem-001",
		Operation:       OpEdit,
		Model:           "gpt-image-2",
		Prompt:          "turn into watercolor",
		Images:          []ImageInput{{Bytes: refImgA, FileName: "a.png"}},
	}
	first, err := svc.Execute(context.Background(), baseReq)
	if err != nil {
		t.Fatalf("first execute: %v", err)
	}
	if first.Replayed || len(first.Data) != 1 || first.Data[0].B64JSON == "" {
		t.Fatalf("unexpected first result: %+v", first)
	}

	replay, err := svc.Execute(context.Background(), baseReq)
	if err != nil {
		t.Fatalf("replay execute: %v", err)
	}
	if !replay.Replayed || replay.TaskID != first.TaskID || replay.Data[0].B64JSON != first.Data[0].B64JSON {
		t.Fatalf("replay mismatch: first=%+v replay=%+v", first, replay)
	}
	if got := upstreamCalls.Load(); got != 1 {
		t.Fatalf("expected 1 upstream call after replay, got %d", got)
	}
	if got := h.usageCount(t); got != 1 {
		t.Fatalf("expected 1 usage entry after replay, got %d", got)
	}

	// 2. 同键改 Prompt 或改参考图 → 409 idempotency_conflict
	changedPromptReq := baseReq
	changedPromptReq.Prompt = "different prompt"
	_, err = svc.Execute(context.Background(), changedPromptReq)
	assertServiceErr(t, err, http.StatusConflict, ErrCodeIdempotencyConflict)

	changedImageReq := baseReq
	changedImageReq.Images = []ImageInput{{Bytes: refImgB, FileName: "a.png"}}
	_, err = svc.Execute(context.Background(), changedImageReq)
	assertServiceErr(t, err, http.StatusConflict, ErrCodeIdempotencyConflict)

	// 3. 权限先验原则：key-alpha 事后被收回 chatgpt 渠道权限，重放已有成功幂等键同样返回 403！
	revokedReq := baseReq
	revokedReq.AllowedChannels = []string{"vivify"}
	_, err = svc.Execute(context.Background(), revokedReq)
	assertServiceErr(t, err, http.StatusForbidden, ErrCodePermissionDenied)

	// 4. 另一把 API Key (key-beta) 使用完全相同的 IdempotencyKey "shared-idem-001"：完全隔离！
	betaReq := baseReq
	betaReq.CallerID = "key-beta"
	betaReq.Prompt = "beta independent request"
	betaRes, err := svc.Execute(context.Background(), betaReq)
	if err != nil {
		t.Fatalf("key-beta with same idempotency key should succeed independently: %v", err)
	}
	if betaRes.Replayed || betaRes.TaskID == first.TaskID || betaRes.Data[0].B64JSON == first.Data[0].B64JSON {
		t.Fatalf("key-beta result must be isolated from key-alpha: alpha=%s beta=%s", first.TaskID, betaRes.TaskID)
	}
	if got := upstreamCalls.Load(); got != 2 {
		t.Fatalf("expected 2 upstream calls (alpha + beta), got %d", got)
	}
	if got := h.usageCount(t); got != 2 {
		t.Fatalf("expected 2 isolated usage records, got %d", got)
	}

	// 5. 并发同键请求：第一个在执行中时，第二个立即返回 409 request_in_progress，上游仅调用 1 次！
	blockConcurrent.Store(true)
	concReq := ExecuteRequest{
		CallerKind:      CallerAPIKey,
		CallerID:        "key-alpha",
		AllowedChannels: []string{"chatgpt"},
		IdempotencyKey:  "concurrent-idem-002",
		Operation:       OpGenerate,
		Model:           "gpt-image-2",
		Prompt:          "concurrent test",
	}

	var firstConcRes ExecuteResult
	var firstConcErr error
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		firstConcRes, firstConcErr = svc.Execute(context.Background(), concReq)
	}()

	<-startedCh
	_, secondErr := svc.Execute(context.Background(), concReq)
	assertServiceErr(t, secondErr, http.StatusConflict, ErrCodeRequestInProgress)

	close(releaseCh)
	wg.Wait()
	if firstConcErr != nil {
		t.Fatalf("first concurrent request failed: %v", firstConcErr)
	}
	if firstConcRes.TaskID == "" {
		t.Fatal("expected valid TaskID for first concurrent request")
	}
	if got := upstreamCalls.Load(); got != 3 {
		t.Fatalf("concurrent duplicate must not trigger extra upstream call: got %d, want 3", got)
	}
}

func TestDisconnectPendingVerificationAndStartupRecovery(t *testing.T) {
	t.Parallel()
	rawAccounts := []map[string]any{
		{"id": "acc-web", "source_type": "web", "channel_id": "chatgpt", "access_token": "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJ1IjoyMDF9.s201"},
	}
	h := newServiceHarness(t, rawAccounts)

	var upstreamCalls atomic.Int32
	shouldDisconnect := atomic.Bool{}
	shouldDisconnect.Store(true)

	svc := h.newService(t, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
		upstreamCalls.Add(1)
		if shouldDisconnect.Load() {
			return ProviderOutput{}, &ProviderError{
				Stage:               StageSubmit,
				UncertainAcceptance: true,
				UpstreamID:          "up-uncertain-1",
				Message:             "read tcp 127.0.0.1:1234->upstream: unexpected EOF after request sent",
				Err:                 ErrUncertainUpstreamAcceptance,
			}
		}
		return ProviderOutput{
			Images:     []ProviderImageOutput{{Bytes: makeValidPNG(t, 6, 6, color.RGBA{R: 50, G: 60, B: 70, A: 255})}},
			UpstreamID: "up-clean-2",
		}, nil
	}))

	// 1) 提交后连接断开进入 pending_verification → 返回 502 verification_pending，0 用量
	pendingReq := ExecuteRequest{
		CallerKind:     CallerAPIKey,
		CallerID:       "key-1",
		IdempotencyKey: "idem-disconnect-1",
		Operation:      OpGenerate,
		Model:          "gpt-image-2",
		Prompt:         "sunset mountains",
	}
	_, err := svc.Execute(context.Background(), pendingReq)
	assertServiceErr(t, err, http.StatusBadGateway, ErrCodeVerificationPending)
	if got := h.usageCount(t); got != 0 {
		t.Fatalf("pending_verification must not record usage, got %d", got)
	}

	pendingList := svc.ListPendingVerifications()
	if len(pendingList) != 1 {
		t.Fatalf("expected 1 pending_verification record, got %d", len(pendingList))
	}
	pendingTaskID := pendingList[0].TaskID

	// 人工核验前重放同一幂等键 → 409 verification_pending，绝不再次调用上游！
	shouldDisconnect.Store(false)
	_, err = svc.Execute(context.Background(), pendingReq)
	assertServiceErr(t, err, http.StatusConflict, ErrCodeVerificationPending)
	if got := upstreamCalls.Load(); got != 1 {
		t.Fatalf("must not re-invoke upstream while pending_verification, calls=%d", got)
	}

	// 管理员人工核验：确认上游已生成并注入找回图片 → 唯一补记 1 次用量并转为 succeeded！
	recoveredPNG := makeValidPNG(t, 6, 6, color.RGBA{R: 88, G: 99, B: 111, A: 255})
	resolvedRec, err := svc.ResolvePendingVerification(context.Background(), ResolvePendingInput{
		TaskID:           pendingTaskID,
		Action:           ResolutionConfirmSucceeded,
		UpstreamID:       "up-uncertain-1",
		RecoveredOutputs: []ProviderImageOutput{{Bytes: recoveredPNG}},
	})
	if err != nil {
		t.Fatalf("ResolvePendingVerification: %v", err)
	}
	if resolvedRec.Status != ExecStatusSucceeded {
		t.Fatalf("expected status succeeded after manual confirm, got %s", resolvedRec.Status)
	}
	if got := h.usageCount(t); got != 1 {
		t.Fatalf("expected 1 usage entry after manual confirm_succeeded, got %d", got)
	}
	// 此后客户端同键重放正常 200 返回已核验结果，0 额外调用，0 额外用量
	replayedAfterResolve, err := svc.Execute(context.Background(), pendingReq)
	if err != nil || !replayedAfterResolve.Replayed {
		t.Fatalf("expected replay after manual confirm_succeeded, res=%+v err=%v", replayedAfterResolve, err)
	}
	if got := h.usageCount(t); got != 1 {
		t.Fatalf("replay must not double count usage, got %d", got)
	}

	// 2) 模拟进程在 result_saved（图片已写入 Gallery 但记账前崩溃）以及另一条 submitting 崩溃，验证 RecoverOnStartup！
	svc.afterResultSavedHook = func(taskID string) error {
		return errors.New("simulated crash right after result_saved before usage append")
	}
	crashReq := ExecuteRequest{
		CallerKind:     CallerAPIKey,
		CallerID:       "key-1",
		IdempotencyKey: "idem-crash-after-save",
		Operation:      OpGenerate,
		Model:          "gpt-image-2",
		Prompt:         "crash test image",
	}
	_, err = svc.Execute(context.Background(), crashReq)
	if err == nil {
		t.Fatal("expected simulated crash error")
	}
	// 此时用量仍为之前的 1 条（新任务尚未记账），且持久化记录中同时手工注入一条崩溃在 submitting 窗口的任务
	if got := h.usageCount(t); got != 1 {
		t.Fatalf("usage must not be recorded before crash, got %d", got)
	}
	if err := svc.store.SaveSubmitting(context.Background(), ExecutionRecord{
		TaskID:         "imgtask_crashed_submitting",
		CallerKind:     CallerAPIKey,
		CallerID:       "key-1",
		IdempotencyKey: "idem-crashed-submitting",
		Fingerprint:    "fp-crashed-submitting",
		Operation:      OpGenerate,
		ChannelID:      "chatgpt",
		LineID:         "web",
		Model:          "gpt-image-2",
		ResponseFormat: "b64_json",
		AccountID:      "acc-web",
		ProxySource:    "direct",
		RequestedCount: 1,
		OutboundCount:  1,
		CreatedAt:      h.clock.Now().Unix(),
		UpdatedAt:      h.clock.Now().Unix(),
	}); err != nil {
		t.Fatalf("SaveSubmitting: %v", err)
	}

	// 模拟进程重启：构造全新 ImageService 实例并调用 RecoverOnStartup
	callsBeforeRestart := upstreamCalls.Load()
	restartedSvc := h.newService(t, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
		upstreamCalls.Add(1)
		return ProviderOutput{}, errors.New("must not re-send on startup recovery")
	}))
	summary, err := restartedSvc.RecoverOnStartup(context.Background())
	if err != nil {
		t.Fatalf("RecoverOnStartup: %v", err)
	}
	if summary.TransitionedToPending != 1 || summary.FinalizedSucceeded != 1 {
		t.Fatalf("unexpected RecoverySummary: %+v", summary)
	}
	if upstreamCalls.Load() != callsBeforeRestart {
		t.Fatal("RecoverOnStartup must never re-send submitting requests to upstream")
	}
	if got := h.usageCount(t); got != 2 {
		t.Fatalf("expected result_saved record to be settled once on startup (total 2), got %d", got)
	}

	// 再次执行 RecoverOnStartup 与同键重放，验证确定性 ID "img-"+taskID 彻底幂等去重！
	summary2, err := restartedSvc.RecoverOnStartup(context.Background())
	if err != nil {
		t.Fatalf("second RecoverOnStartup: %v", err)
	}
	if summary2.FinalizedSucceeded != 0 || summary2.TransitionedToPending != 0 {
		t.Fatalf("second RecoverOnStartup should be no-op, got %+v", summary2)
	}
	recoveredReplay, err := restartedSvc.Execute(context.Background(), crashReq)
	if err != nil || !recoveredReplay.Replayed {
		t.Fatalf("expected replay of recovered task to succeed, res=%+v err=%v", recoveredReplay, err)
	}
	if got := h.usageCount(t); got != 2 {
		t.Fatalf("usage count must stay 2 without duplicate billing, got %d", got)
	}

	crashedSubRec, ok := restartedSvc.GetExecution("imgtask_crashed_submitting")
	if !ok || crashedSubRec.Status != ExecStatusPendingVerification {
		t.Fatalf("crashed submitting task must transition to pending_verification, got %+v", crashedSubRec)
	}
}

func TestConcurrentSettlementCASOnlyBillsOnce(t *testing.T) {
	t.Parallel()
	h := newServiceHarness(t, []map[string]any{
		{"id": "acc-web", "source_type": "web", "channel_id": "chatgpt", "access_token": "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJ1IjozMDF9.s301"},
	})
	svc := h.newService(t, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
		return ProviderOutput{
			Images: []ProviderImageOutput{{Bytes: makeValidPNG(t, 4, 4, color.RGBA{R: 1, G: 2, B: 3, A: 255})}},
		}, nil
	}))
	svc.afterResultSavedHook = func(taskID string) error {
		return errors.New("pause at result_saved")
	}

	_, _ = svc.Execute(context.Background(), ExecuteRequest{
		CallerKind:     CallerAPIKey,
		CallerID:       "key-cas",
		IdempotencyKey: "idem-cas",
		Operation:      OpGenerate,
		Model:          "gpt-image-2",
		Prompt:         "cas race test",
	})
	savedList := svc.store.ListByStatus(ExecStatusResultSaved)
	if len(savedList) != 1 {
		t.Fatalf("expected 1 result_saved task, got %d", len(savedList))
	}
	taskID := savedList[0].TaskID

	const workers = 12
	var wins atomic.Int32
	var wg sync.WaitGroup
	startGate := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startGate
			won, err := svc.settleResultSavedRecord(context.Background(), taskID, false)
			if err != nil {
				t.Errorf("settleResultSavedRecord error: %v", err)
				return
			}
			if won {
				wins.Add(1)
			}
		}()
	}
	close(startGate)
	wg.Wait()

	if got := wins.Load(); got != 1 {
		t.Fatalf("expected exactly 1 CAS winner across %d concurrent workers, got %d", workers, got)
	}
	if got := h.usageCount(t); got != 1 {
		t.Fatalf("expected 1 usage record, got %d", got)
	}
}

func TestProxyEgressFailureAndRiskProtectionAndLineIsolation(t *testing.T) {
	t.Parallel()
	rawProxyUser := "proxyadmin:SuperSecretProxyPass999"
	webToken := "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJsaW5lIjoid2ViIn0.secret_web_tok"
	codexToken := "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJsaW5lIjoiY29kZXgifQ.secret_codex_tok"
	vivifyToken := "vivify-secret-bearer-token-8888"

	h := newServiceHarness(t, []map[string]any{
		{
			"id":           "acc-chatgpt-web",
			"source_type":  "web",
			"channel_id":   "chatgpt",
			"access_token": webToken,
		},
		{
			"id":           "acc-chatgpt-codex",
			"source_type":  "codex",
			"channel_id":   "chatgpt",
			"access_token": codexToken,
		},
		{
			"id":           "acc-vivify-1",
			"source_type":  "vivify",
			"channel_id":   "vivify",
			"access_token": vivifyToken,
		},
	})

	// 1. 强制代理出口失效：开启 single_proxy 但未配置有效代理 URL → 503 proxy_unavailable，释放账号租约，0 出站！
	h.proxyReg.SetRuntime(proxy.RuntimeSettings{
		Enabled:    true,
		EgressMode: proxy.EgressModeSingleProxy,
		ProxyURL:   "",
	})

	var outboundCalls atomic.Int32
	var lastProviderReq ProviderRequest
	var providerErr error
	svc := h.newService(t, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
		outboundCalls.Add(1)
		lastProviderReq = req
		if providerErr != nil {
			return ProviderOutput{}, providerErr
		}
		return ProviderOutput{
			Images: []ProviderImageOutput{{Bytes: makeValidPNG(t, 4, 4, color.RGBA{R: 9, G: 9, B: 9, A: 255})}},
		}, nil
	}))

	_, err := svc.Execute(context.Background(), ExecuteRequest{
		CallerKind: CallerAPIKey,
		CallerID:   "key-1",
		Operation:  OpGenerate,
		Model:      "gpt-image-2",
		Prompt:     "test proxy required",
	})
	assertServiceErr(t, err, http.StatusServiceUnavailable, ErrCodeProxyUnavailable)
	if outboundCalls.Load() != 0 {
		t.Fatal("proxy unavailable must block before any outbound call")
	}
	if len(h.pool.Slots()) != 0 {
		t.Fatal("account lease must be released immediately on proxy failure")
	}

	// 配置含认证凭据的有效出口代理：验证 ProxyURL + RequireProxy=true 传入执行器，且凭据永不进日志！
	validProxyURL := "http://" + rawProxyUser + "@127.0.0.1:18080"
	h.proxyReg.SetRuntime(proxy.RuntimeSettings{
		Enabled:    true,
		EgressMode: proxy.EgressModeSingleProxy,
		ProxyURL:   validProxyURL,
	})

	// 2. ChatGPT Web 与 Codex 线路严格隔离：Codex 模型只能选 Codex 账号，Web 模型只能选 Web 账号！
	_, err = svc.Execute(context.Background(), ExecuteRequest{
		CallerKind: CallerAPIKey,
		CallerID:   "key-1",
		Operation:  OpGenerate,
		Model:      "codex-gpt-image-2",
		Prompt:     "codex line generation",
	})
	if err != nil {
		t.Fatalf("codex generation failed: %v", err)
	}
	if lastProviderReq.AccountID != "acc-chatgpt-codex" || lastProviderReq.AccountSourceType != "codex" {
		t.Fatalf("codex model selected wrong account: id=%s source=%s", lastProviderReq.AccountID, lastProviderReq.AccountSourceType)
	}
	if !lastProviderReq.RequireProxy || lastProviderReq.ProxyURL != validProxyURL {
		t.Fatalf("expected required proxy %q, got require=%v url=%q", validProxyURL, lastProviderReq.RequireProxy, lastProviderReq.ProxyURL)
	}

	// 3. Codex 线路遭遇 403 verification_required → 暂停 Codex 账号，绝不跨线路改投 Web 账号！
	callsBeforeVerify := outboundCalls.Load()
	providerErr = &ProviderError{
		FeedbackKind: policy.FeedbackVerificationRequired,
		StatusCode:   http.StatusForbidden,
		Message:      "Arkose challenge required for Bearer " + codexToken + " via " + validProxyURL,
	}
	_, err = svc.Execute(context.Background(), ExecuteRequest{
		CallerKind: CallerAPIKey,
		CallerID:   "key-1",
		Operation:  OpGenerate,
		Model:      "codex-gpt-image-2",
		Prompt:     "codex challenge",
	})
	verErr := assertServiceErr(t, err, http.StatusForbidden, ErrCodeVerificationRequired)
	testkit.AssertNoSecrets(t, "verification_required error message", verErr.Message, codexToken, rawProxyUser)
	if outboundCalls.Load() != callsBeforeVerify+1 {
		t.Fatalf("verification_required must not retry or switch lines: calls=%d", outboundCalls.Load()-callsBeforeVerify)
	}

	// 即使推进时钟 1 小时，人工验证暂停也绝不自动解除，且不会借用健康的 Web 账号！
	h.clock.Advance(1 * time.Hour)
	providerErr = nil
	_, err = svc.Execute(context.Background(), ExecuteRequest{
		CallerKind: CallerAPIKey,
		CallerID:   "key-1",
		Operation:  OpGenerate,
		Model:      "codex-gpt-image-2",
		Prompt:     "codex while paused",
	})
	assertServiceErr(t, err, http.StatusForbidden, ErrCodeVerificationRequired)

	// 与此同时，Web 线路丝毫不受 Codex 暂停影响，仍正常生图！
	_, err = svc.Execute(context.Background(), ExecuteRequest{
		CallerKind: CallerAPIKey,
		CallerID:   "key-1",
		Operation:  OpGenerate,
		Model:      "gpt-image-2",
		Prompt:     "web unaffected by codex pause",
	})
	if err != nil {
		t.Fatalf("web line must remain unaffected by codex pause: %v", err)
	}

	// 4. Web 线路在 StageUpload（编辑上传阶段）遇到 429 Retry-After=45s：
	//    仅触发 UploadCooldown（拦截后续 OpEdit），而该账号的纯文生图 OpGenerate 仍正常可用！
	refPNG := makeValidPNG(t, 4, 4, color.RGBA{R: 20, G: 30, B: 40, A: 255})
	providerErr = &ProviderError{
		FeedbackKind: policy.FeedbackRateLimited,
		Stage:        StageUpload,
		StatusCode:   http.StatusTooManyRequests,
		Headers:      map[string]string{"Retry-After": "45"},
		Message:      "upload rate limit exceeded",
	}
	_, err = svc.Execute(context.Background(), ExecuteRequest{
		CallerKind: CallerAPIKey,
		CallerID:   "key-1",
		Operation:  OpEdit,
		Model:      "gpt-image-2",
		Prompt:     "edit upload 429",
		Images:     []ImageInput{{Bytes: refPNG}},
	})
	rlErr := assertServiceErr(t, err, http.StatusTooManyRequests, ErrCodeRateLimitExceeded)
	if rlErr.RetryAfterSecs != 45 {
		t.Fatalf("expected RetryAfterSecs=45, got %d", rlErr.RetryAfterSecs)
	}

	// 10 秒后再次发起 OpEdit → 仍在上传冷却窗口内，0 出站返回 429 (RetryAfterSecs=35)！
	providerErr = nil
	h.clock.Advance(10 * time.Second)
	callsBeforeBlockedEdit := outboundCalls.Load()
	_, err = svc.Execute(context.Background(), ExecuteRequest{
		CallerKind: CallerAPIKey,
		CallerID:   "key-1",
		Operation:  OpEdit,
		Model:      "gpt-image-2",
		Prompt:     "edit during upload cooldown",
		Images:     []ImageInput{{Bytes: refPNG}},
	})
	rlErr2 := assertServiceErr(t, err, http.StatusTooManyRequests, ErrCodeRateLimitExceeded)
	if rlErr2.RetryAfterSecs != 35 || outboundCalls.Load() != callsBeforeBlockedEdit {
		t.Fatalf("expected 0 outbound and RetryAfterSecs=35 during upload cooldown, got secs=%d callsDiff=%d",
			rlErr2.RetryAfterSecs, outboundCalls.Load()-callsBeforeBlockedEdit)
	}

	// 但同一时刻同一 Web 账号发起纯文生图 OpGenerate → 不受 UploadCooldown 阻塞，200 成功！
	if _, err := svc.Execute(context.Background(), ExecuteRequest{
		CallerKind: CallerAPIKey,
		CallerID:   "key-1",
		Operation:  OpGenerate,
		Model:      "gpt-image-2",
		Prompt:     "text-to-image unaffected by upload cooldown",
	}); err != nil {
		t.Fatalf("OpGenerate must not be blocked by UploadCooldown: %v", err)
	}

	// 5. Vivify 渠道返回已知零额度 429 insufficient_quota → 记录 Quota=0，后续选号直接拦截返回 429 insufficient_quota（0 出站）！
	providerErr = &ProviderError{
		FeedbackKind: policy.FeedbackQuotaExhausted,
		StatusCode:   http.StatusTooManyRequests,
		Message:      "no remaining credits for token " + vivifyToken,
	}
	_, err = svc.Execute(context.Background(), ExecuteRequest{
		CallerKind: CallerAPIKey,
		CallerID:   "key-1",
		Operation:  OpGenerate,
		Model:      "vivify-gpt-image-2",
		Prompt:     "vivify quota zero",
	})
	qErr := assertServiceErr(t, err, http.StatusTooManyRequests, ErrCodeInsufficientQuota)
	testkit.AssertNoSecrets(t, "quota error message", qErr.Message, vivifyToken)

	providerErr = nil
	callsBeforeZeroSelect := outboundCalls.Load()
	_, err = svc.Execute(context.Background(), ExecuteRequest{
		CallerKind: CallerAPIKey,
		CallerID:   "key-1",
		Operation:  OpGenerate,
		Model:      "vivify-gpt-image-2",
		Prompt:     "vivify second call with known zero quota",
	})
	assertServiceErr(t, err, http.StatusTooManyRequests, ErrCodeInsufficientQuota)
	if outboundCalls.Load() != callsBeforeZeroSelect {
		t.Fatal("known-zero quota account must be rejected before outbound call")
	}
}

func TestAdminDiagnosticVsAPIKeySharedEngineSeparateUsageAndZeroSecretLeak(t *testing.T) {
	t.Parallel()
	rawAPIKeySecret := "sk-live-external-application-secret-key-000111222"
	rawAccessToken := "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJhY2MiOiJpZ2x5In0.super_secret_jwt_sig"
	rawSessionToken := "sess_tok_ultra_secret_987654321"
	rawCookie := "igly_auth=cookie_secret_value_abcdef123456"
	rawProxyCred := "egressuser:EgressPass!Secret777"

	h := newServiceHarness(t, []map[string]any{
		{
			"source_type":   "igly",
			"channel_id":    "igly",
			"access_token":  rawAccessToken,
			"session_token": rawSessionToken,
			"cookie":        rawCookie,
			"proxy":         "http://" + rawProxyCred + "@127.0.0.1:19090",
		},
	})

	svc := h.newService(t, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
		return ProviderOutput{
			Images: []ProviderImageOutput{
				{Bytes: makeValidPNG(t, 8, 8, color.RGBA{R: 12, G: 34, B: 56, A: 255})},
			},
			RevisedPrompt: "clean prompt",
			UpstreamID:    "igly-up-1",
		}, nil
	}))

	// 1. 外部应用 API Key 调用
	apiRes, err := svc.Execute(context.Background(), ExecuteRequest{
		CallerKind:      CallerAPIKey,
		CallerID:        "key-app-prod",
		CallerName:      "Prod App",
		AllowedChannels: []string{"igly"},
		IdempotencyKey:  "diag-vs-api-1",
		RequestID:       "req-api-1",
		TraceID:         "tr-api-1",
		Operation:       OpGenerate,
		Model:           "igly-flux-1",
		Prompt:          "cyberpunk skyline",
	})
	if err != nil {
		t.Fatalf("API key execute failed: %v", err)
	}

	// 2. 管理员控制台单图检测调用（无需 API Key，哪怕用相同 IdempotencyKey 也与 API Key 完全隔离）
	adminRes, err := svc.Execute(context.Background(), ExecuteRequest{
		CallerKind:     CallerAdminDiagnostic,
		CallerID:       "admin",
		IdempotencyKey: "diag-vs-api-1",
		RequestID:      "req-admin-1",
		TraceID:        "tr-admin-1",
		Operation:      OpGenerate,
		Model:          "igly-flux-1",
		Prompt:         "admin single image check",
	})
	if err != nil {
		t.Fatalf("admin diagnostic execute failed: %v", err)
	}
	if adminRes.Replayed || adminRes.TaskID == apiRes.TaskID {
		t.Fatalf("admin diagnostic must be isolated from api_key idempotency scope")
	}

	// 核验 Gallery.Catalog 元数据归属隔离：API Key 图片带 api_key_id，管理员检测图片不带 api_key_id
	apiMeta, ok := h.gallery.Catalog.Get(apiRes.SavedRels[0])
	if !ok || apiMeta.Extra["api_key_id"] != "key-app-prod" || apiMeta.Extra["caller_kind"] != "api_key" {
		t.Fatalf("unexpected API key catalog metadata: %#v", apiMeta.Extra)
	}
	adminMeta, ok := h.gallery.Catalog.Get(adminRes.SavedRels[0])
	if !ok || adminMeta.Extra["caller_kind"] != "admin_diagnostic" {
		t.Fatalf("unexpected admin diagnostic catalog metadata: %#v", adminMeta.Extra)
	}
	if _, hasKeyID := adminMeta.Extra["api_key_id"]; hasKeyID {
		t.Fatalf("admin diagnostic image must not carry api_key_id: %#v", adminMeta.Extra)
	}

	// 核验 UsageRepo 分开统计外部应用 API Key 与管理员单图检测用量
	usageItems, err := h.usageRepo.Query(context.Background(), storage.UsageQuery{Channel: "igly", Limit: 10})
	if err != nil || len(usageItems) != 2 {
		t.Fatalf("expected 2 usage entries, got len=%d err=%v", len(usageItems), err)
	}
	var apiKeyUsageCount, adminDiagUsageCount int
	for _, item := range usageItems {
		extra, _ := item["extra"].(map[string]any)
		switch extra["caller_kind"] {
		case "api_key":
			if extra["api_key_id"] == "key-app-prod" {
				apiKeyUsageCount++
			}
		case "admin_diagnostic":
			if _, exists := extra["api_key_id"]; !exists {
				adminDiagUsageCount++
			}
		}
	}
	if apiKeyUsageCount != 1 || adminDiagUsageCount != 1 {
		t.Fatalf("usage must separate api_key (%d) vs admin_diagnostic (%d)", apiKeyUsageCount, adminDiagUsageCount)
	}

	// 全量读取落盘文件执行 AssertNoSecrets 零凭据与原图 base64 泄露扫描！
	for label, filePath := range map[string]string{
		"image_tasks.json":   h.tasksPath,
		"image_index.json":   h.indexPath,
		"channel_usage.json": h.usagePath,
		"logs.jsonl":         h.logsPath,
	} {
		rawBytes, readErr := os.ReadFile(filePath)
		if readErr != nil {
			t.Fatalf("read %s: %v", label, readErr)
		}
		testkit.AssertNoSecrets(t, label, string(rawBytes),
			rawAPIKeySecret,
			rawAccessToken,
			rawSessionToken,
			rawCookie,
			rawProxyCred,
			"EgressPass!Secret777",
			apiRes.Data[0].B64JSON,
			adminRes.Data[0].B64JSON,
		)
	}
}

// TestP9_ConcurrentPendingConfirmSucceededPreservesGalleryAndSettlesOnce
// 验证两个并发人工裁决同时 confirm_succeeded 同一 pending_verification 任务时：
// 1 个成功、1 个 409 拒绝、任务状态 succeeded、成功用量 = 1、图库索引存在且图片文件完整可读。
func TestP9_ConcurrentPendingConfirmSucceededPreservesGalleryAndSettlesOnce(t *testing.T) {
	pngA := makeValidPNG(t, 8, 8, color.RGBA{R: 15, G: 190, B: 85, A: 255})
	pngB := makeValidPNG(t, 8, 8, color.RGBA{R: 220, G: 60, B: 45, A: 255})

	// 子场景 1：同实例双协程并发裁决（验证任务级互斥锁串行化保护）
	t.Run("same_service_concurrent_resolve", func(t *testing.T) {
		h := newServiceHarness(t, []map[string]any{
			{"id": "acc-p9-pend-1", "source_type": "web", "channel_id": "chatgpt", "access_token": "tok-p9-pend-1", "status": "active", "quota": 5},
		})
		svc := h.newService(t, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
			return ProviderOutput{}, &ProviderError{
				Stage:               StageSubmit,
				StatusCode:          http.StatusBadGateway,
				UncertainAcceptance: true,
				UpstreamID:          "conv-p9-pend-1",
				Err:                 ErrUncertainUpstreamAcceptance,
			}
		}))

		_, execErr := svc.Execute(context.Background(), ExecuteRequest{
			CallerKind:     CallerAPIKey,
			CallerID:       "key-p9-pend",
			IdempotencyKey: "idem-p9-pend-1",
			Operation:      OpGenerate,
			Model:          "gpt-image-2",
			Prompt:         "concurrent manual confirm",
		})
		if execErr == nil {
			t.Fatalf("expected verification_pending error")
		}
		pending := svc.ListPendingVerifications()
		if len(pending) != 1 {
			t.Fatalf("expected 1 pending verification, got %d", len(pending))
		}
		taskID := pending[0].TaskID

		startCh := make(chan struct{})
		type resolveResult struct {
			rec ExecutionRecord
			err error
		}
		resCh := make(chan resolveResult, 2)
		for i, imgBytes := range [][]byte{pngA, pngB} {
			imgCopy := imgBytes
			idx := i
			go func() {
				<-startCh
				rec, err := svc.ResolvePendingVerification(context.Background(), ResolvePendingInput{
					TaskID:     taskID,
					Action:     ResolutionConfirmSucceeded,
					UpstreamID: fmt.Sprintf("conv-manual-%d", idx),
					RecoveredOutputs: []ProviderImageOutput{
						{Bytes: imgCopy, ContentType: "image/png"},
					},
				})
				resCh <- resolveResult{rec: rec, err: err}
			}()
		}
		close(startCh)

		var wins int
		var conflicts int
		var wonRec ExecutionRecord
		for i := 0; i < 2; i++ {
			r := <-resCh
			if r.err == nil {
				wins++
				wonRec = r.rec
				continue
			}
			var se *ServiceError
			if errors.As(r.err, &se) && se.HTTPStatus == http.StatusConflict {
				conflicts++
			} else {
				t.Fatalf("unexpected non-409 error from losing resolver: %v", r.err)
			}
		}
		if wins != 1 || conflicts != 1 {
			t.Fatalf("expected 1 win and 1 conflict, got wins=%d conflicts=%d", wins, conflicts)
		}
		if wonRec.Status != ExecStatusSucceeded || len(wonRec.SavedImages) != 1 {
			t.Fatalf("unexpected winning record: %+v", wonRec)
		}

		// 验证图库索引与本地图片文件完整可读（绝未被竞争失败方删除）
		rel := wonRec.SavedImages[0].Rel
		if _, ok := h.gallery.Catalog.Get(rel); !ok {
			t.Fatalf("winning gallery catalog entry %q was deleted!", rel)
		}
		rawBlob, err := h.gallery.Blobs.Get(rel)
		if err != nil || len(rawBlob) == 0 {
			t.Fatalf("winning gallery image blob %q missing or unreadable: %v", rel, err)
		}
		if _, valErr := ValidateImageBytes(rawBlob, DefaultMaxOutputSingleImageBytes, DefaultMaxImageDimension, DefaultMaxImagePixels); valErr != nil {
			t.Fatalf("winning gallery image blob %q corrupt: %v", rel, valErr)
		}

		// 验证成功用量严格为 1
		usageItems, err := h.usageRepo.Query(context.Background(), storage.UsageQuery{Channel: "chatgpt", Limit: 10})
		if err != nil || len(usageItems) != 1 {
			t.Fatalf("expected exactly 1 usage entry, got len=%d err=%v", len(usageItems), err)
		}
	})

	// 子场景 2：双独立实例共享同一 ExecutionStore + Gallery 且用 hook 制造「双方同时写完图库后竞争 TransitionToResultSaved」
	// 验证文件命名唯一不覆盖 + 清理前保护已胜出记录，绝不删掉获胜方图片！
	t.Run("cross_instance_race_after_gallery_write", func(t *testing.T) {
		h := newServiceHarness(t, []map[string]any{
			{"id": "acc-p9-pend-2", "source_type": "web", "channel_id": "chatgpt", "access_token": "tok-p9-pend-2", "status": "active", "quota": 5},
		})
		sharedStore, err := NewExecutionStore(h.tasksPath)
		if err != nil {
			t.Fatalf("NewExecutionStore: %v", err)
		}
		mkSvc := func() *ImageService {
			svc, svcErr := NewImageService(ImageServiceConfig{
				ExecutionStore: sharedStore,
				ResolveModel:   defaultTestModelResolver(),
				Executor: ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
					return ProviderOutput{}, &ProviderError{
						Stage:               StageSubmit,
						StatusCode:          http.StatusBadGateway,
						UncertainAcceptance: true,
						UpstreamID:          "conv-p9-pend-2",
						Err:                 ErrUncertainUpstreamAcceptance,
					}
				}),
				Pool:          h.pool,
				ProxyResolver: h.proxyRes,
				Cooldown:      h.cooldown,
				Circuit:       h.circuit,
				Gallery:       h.gallery,
				UsageRepo:     h.usageRepo,
				CallLogs:      h.logsRepo,
				Now:           h.clock.Now,
			})
			if svcErr != nil {
				t.Fatalf("NewImageService: %v", svcErr)
			}
			return svc
		}

		svc1 := mkSvc()
		svc2 := mkSvc()
		_, _ = svc1.Execute(context.Background(), ExecuteRequest{
			CallerKind:     CallerAPIKey,
			CallerID:       "key-p9-race",
			IdempotencyKey: "idem-p9-race-2",
			Operation:      OpGenerate,
			Model:          "gpt-image-2",
			Prompt:         "cross-instance confirm race",
		})
		taskID := svc1.ListPendingVerifications()[0].TaskID

		// 屏障确保 svc1 与 svc2 都完成了 persistImagesToGallery，随后才同时进入 TransitionToResultSaved
		var arrived atomic.Int32
		bothReady := make(chan struct{})
		barrier := func(_ string) {
			if arrived.Add(1) == 2 {
				close(bothReady)
			}
			<-bothReady
		}
		svc1.beforePendingTransitionHook = barrier
		svc2.beforePendingTransitionHook = barrier

		type res struct {
			rec ExecutionRecord
			err error
		}
		ch := make(chan res, 2)
		go func() {
			r, e := svc1.ResolvePendingVerification(context.Background(), ResolvePendingInput{
				TaskID:           taskID,
				Action:           ResolutionConfirmSucceeded,
				UpstreamID:       "up-win-a",
				RecoveredOutputs: []ProviderImageOutput{{Bytes: pngA, ContentType: "image/png"}},
			})
			ch <- res{r, e}
		}()
		go func() {
			r, e := svc2.ResolvePendingVerification(context.Background(), ResolvePendingInput{
				TaskID:           taskID,
				Action:           ResolutionConfirmSucceeded,
				UpstreamID:       "up-win-b",
				RecoveredOutputs: []ProviderImageOutput{{Bytes: pngB, ContentType: "image/png"}},
			})
			ch <- res{r, e}
		}()

		var wins, conflicts int
		var won ExecutionRecord
		for i := 0; i < 2; i++ {
			out := <-ch
			if out.err == nil {
				wins++
				won = out.rec
			} else {
				var se *ServiceError
				if errors.As(out.err, &se) && se.HTTPStatus == http.StatusConflict {
					conflicts++
				} else {
					t.Fatalf("unexpected error: %v", out.err)
				}
			}
		}
		if wins != 1 || conflicts != 1 {
			t.Fatalf("expected 1 win + 1 conflict, got wins=%d conflicts=%d", wins, conflicts)
		}
		rel := won.SavedImages[0].Rel
		if _, ok := h.gallery.Catalog.Get(rel); !ok {
			t.Fatalf("winning gallery catalog entry %q disappeared after race!", rel)
		}
		raw, getErr := h.gallery.Blobs.Get(rel)
		if getErr != nil || len(raw) == 0 {
			t.Fatalf("winning gallery blob %q disappeared after race: %v", rel, getErr)
		}
		usageItems, err := h.usageRepo.Query(context.Background(), storage.UsageQuery{Channel: "chatgpt", Limit: 10})
		if err != nil || len(usageItems) != 1 {
			t.Fatalf("expected 1 usage entry after race, got len=%d err=%v", len(usageItems), err)
		}
	})
}

// TestP9_ResultSavedCheckpointFailurePreservesGalleryAndRecoversOnStartup
// 注入一次短暂的 TransitionToResultSaved 持久化失败：
//   - 验证故障后图片文件与图库索引依然完好可读、任务不被标为 failed；
//   - 重启恢复 RecoverOnStartup 后任务推进为 succeeded、FinalizedSucceeded = 1、成功用量 = 1、图片可读。
func TestP9_ResultSavedCheckpointFailurePreservesGalleryAndRecoversOnStartup(t *testing.T) {
	h := newServiceHarness(t, []map[string]any{
		{"id": "acc-p9-ckpt", "source_type": "web", "channel_id": "chatgpt", "access_token": "tok-p9-ckpt", "status": "active", "quota": 5},
	})
	outPNG := makeValidPNG(t, 12, 12, color.RGBA{R: 30, G: 150, B: 240, A: 255})

	store, err := NewExecutionStore(h.tasksPath)
	if err != nil {
		t.Fatalf("NewExecutionStore: %v", err)
	}

	// 放行 submitting 写入，但拦截所有 result_saved 检查点写入，模拟短暂磁盘故障。
	var failResultSaved atomic.Bool
	failResultSaved.Store(true)
	var failedCheckpointAttempts atomic.Int32
	store.writeFn = func(ctx context.Context, p string, records []ExecutionRecord) error {
		if failResultSaved.Load() {
			for _, rec := range records {
				if rec.Status == ExecStatusResultSaved {
					failedCheckpointAttempts.Add(1)
					return errors.New("injected transient disk failure on result_saved")
				}
			}
		}
		return writeExecutionAtomic(ctx, p, records)
	}

	svc, err := NewImageService(ImageServiceConfig{
		ExecutionStore: store,
		ResolveModel:   defaultTestModelResolver(),
		Executor: ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
			return ProviderOutput{
				Images:     []ProviderImageOutput{{Bytes: outPNG, ContentType: "image/png"}},
				UpstreamID: "up-p9-ckpt-1",
			}, nil
		}),
		Pool:          h.pool,
		ProxyResolver: h.proxyRes,
		Cooldown:      h.cooldown,
		Circuit:       h.circuit,
		Gallery:       h.gallery,
		UsageRepo:     h.usageRepo,
		CallLogs:      h.logsRepo,
		Now:           h.clock.Now,
	})
	if err != nil {
		t.Fatalf("NewImageService: %v", err)
	}
	svc.resultSavedRetryDelay = time.Millisecond

	_, execErr := svc.Execute(context.Background(), ExecuteRequest{
		CallerKind:     CallerAPIKey,
		CallerID:       "key-p9-ckpt",
		IdempotencyKey: "idem-p9-ckpt-1",
		Operation:      OpGenerate,
		Model:          "gpt-image-2",
		Prompt:         "preserve image when checkpoint fails",
	})
	if execErr == nil {
		t.Fatalf("expected 503 error when result_saved checkpoint fails")
	}
	var svcErr *ServiceError
	if !errors.As(execErr, &svcErr) || svcErr.HTTPStatus != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 ServiceError, got %v", execErr)
	}
	if failedCheckpointAttempts.Load() < 2 {
		t.Fatalf("expected bounded retries on result_saved failure, got %d attempts", failedCheckpointAttempts.Load())
	}

	// 核验：任务未标为 failed（仍为 submitting 待恢复），且图库索引和本地图片完好可读！
	submittingList := store.ListByStatus(ExecStatusSubmitting)
	if len(submittingList) != 1 {
		t.Fatalf("expected task preserved in submitting status, got submitting=%d failed=%d",
			len(submittingList), len(store.ListByStatus(ExecStatusFailed)))
	}
	taskID := submittingList[0].TaskID

	catalogItems := h.gallery.Catalog.All()
	if len(catalogItems) != 1 || catalogItems[0].TaskID != taskID {
		t.Fatalf("expected 1 preserved gallery item bound to task %q, got %+v", taskID, catalogItems)
	}
	preservedRel := catalogItems[0].Rel
	preservedBytes, readErr := h.gallery.Blobs.Get(preservedRel)
	if readErr != nil || !bytes.Equal(preservedBytes, outPNG) {
		t.Fatalf("preserved gallery image %q unreadable or altered: err=%v len=%d", preservedRel, readErr, len(preservedBytes))
	}

	// 模拟进程重启（磁盘故障已恢复）：新建 ImageService 并执行 RecoverOnStartup
	restartedCatalog, err := OpenJSONCatalog(h.indexPath)
	if err != nil {
		t.Fatalf("reopen catalog: %v", err)
	}
	restartedSvc, err := NewImageService(ImageServiceConfig{
		ExecutionStorePath: h.tasksPath,
		ResolveModel:       defaultTestModelResolver(),
		Executor: ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
			t.Fatalf("startup recovery must never re-invoke upstream executor")
			return ProviderOutput{}, nil
		}),
		Pool:          h.pool,
		ProxyResolver: h.proxyRes,
		Cooldown:      h.cooldown,
		Circuit:       h.circuit,
		Gallery:       Gallery{Blobs: h.gallery.Blobs, Catalog: restartedCatalog},
		UsageRepo:     h.usageRepo,
		CallLogs:      h.logsRepo,
		Now:           h.clock.Now,
	})
	if err != nil {
		t.Fatalf("NewImageService restarted: %v", err)
	}

	summary, recErr := restartedSvc.RecoverOnStartup(context.Background())
	if recErr != nil {
		t.Fatalf("RecoverOnStartup failed: %v", recErr)
	}
	if summary.FinalizedSucceeded != 1 || summary.TransitionedToPending != 0 {
		t.Fatalf("unexpected recovery summary: %+v", summary)
	}

	recoveredRec, ok := restartedSvc.GetExecution(taskID)
	if !ok || recoveredRec.Status != ExecStatusSucceeded || !recoveredRec.UsageRecorded || len(recoveredRec.SavedImages) != 1 {
		t.Fatalf("expected task recovered to succeeded with saved image, got ok=%v rec=%+v", ok, recoveredRec)
	}
	if recoveredRec.UpstreamID != "up-p9-ckpt-1" {
		t.Fatalf("expected recovered upstream_id up-p9-ckpt-1, got %q", recoveredRec.UpstreamID)
	}
	usageItems, err := h.usageRepo.Query(context.Background(), storage.UsageQuery{Channel: "chatgpt", Limit: 10})
	if err != nil || len(usageItems) != 1 {
		t.Fatalf("expected exactly 1 usage entry after startup recovery, got len=%d err=%v", len(usageItems), err)
	}
	finalBytes, err := h.gallery.Blobs.Get(recoveredRec.SavedImages[0].Rel)
	if err != nil || !bytes.Equal(finalBytes, outPNG) {
		t.Fatalf("recovered image unreadable: err=%v", err)
	}
}

// TestP9_ProxyLeaseManagerEnforcesNodeConcurrencyLimitAcrossAccounts
// 验证 ImageService 真正接入 proxy.LeaseManager：
// 当代理组单节点最大并发 = 1 时，两个不同账号同时发起生图请求，同一时刻进入执行器的并发数严格最大为 1；
// 节点持续满载超时时返回 429 代理繁忙错误，绝不超限放行或回退直连。
func TestP9_ProxyLeaseManagerEnforcesNodeConcurrencyLimitAcrossAccounts(t *testing.T) {
	outPNG := makeValidPNG(t, 8, 8, color.RGBA{R: 90, G: 200, B: 110, A: 255})

	setup := func(t *testing.T, waitTimeout time.Duration, exec ChannelExecutor) (*serviceHarness, *ImageService, *proxy.LeaseManager) {
		t.Helper()
		h := newServiceHarness(t, []map[string]any{
			{"id": "acc-lease-1", "source_type": "web", "channel_id": "chatgpt", "access_token": "tok-lease-1", "status": "active", "quota": 10, "proxy": "group:strict-pool"},
			{"id": "acc-lease-2", "source_type": "web", "channel_id": "chatgpt", "access_token": "tok-lease-2", "status": "active", "quota": 10, "proxy": "group:strict-pool"},
		})
		if _, err := h.proxyReg.UpsertGroup(proxy.Group{
			ID:       "strict-pool",
			Name:     "Strict Pool",
			Strategy: proxy.StrategyRoundRobin,
			Nodes: []proxy.Node{
				{
					ID:                    "node-only",
					Name:                  "Single Slot Node",
					URL:                   "http://127.0.0.1:18080",
					ImageConcurrencyLimit: 1,
					ImageConcurrencySet:   true,
				},
			},
		}); err != nil {
			t.Fatalf("UpsertGroup: %v", err)
		}
		leaseMgr := proxy.NewLeaseManager(h.proxyRes, h.clock.Now)
		svc, err := NewImageService(ImageServiceConfig{
			ExecutionStorePath:    h.tasksPath,
			ResolveModel:          defaultTestModelResolver(),
			Executor:              exec,
			Pool:                  h.pool,
			ProxyResolver:         h.proxyRes,
			ProxyLeaseManager:     leaseMgr,
			ProxyLeaseWaitTimeout: waitTimeout,
			Cooldown:              h.cooldown,
			Circuit:               h.circuit,
			Gallery:               h.gallery,
			UsageRepo:             h.usageRepo,
			CallLogs:              h.logsRepo,
			Now:                   h.clock.Now,
		})
		if err != nil {
			t.Fatalf("NewImageService: %v", err)
		}
		return h, svc, leaseMgr
	}

	// 子场景 1：两个不同账号并发发起生图，均在执行器内停留 60ms，验证同一时刻执行器最大并发 = 1 且最终全部成功
	t.Run("serializes_two_accounts_on_limit_1_node", func(t *testing.T) {
		var curActive atomic.Int32
		var maxActive atomic.Int32
		var seenAccounts sync.Map

		_, svc, leaseMgr := setup(t, 5*time.Second, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
			if req.ProxyURL != "http://127.0.0.1:18080" || !req.RequireProxy {
				t.Errorf("unexpected proxy in executor: url=%q require=%v", req.ProxyURL, req.RequireProxy)
			}
			seenAccounts.Store(req.AccountID, true)
			now := curActive.Add(1)
			for {
				prev := maxActive.Load()
				if now <= prev || maxActive.CompareAndSwap(prev, now) {
					break
				}
			}
			time.Sleep(60 * time.Millisecond)
			curActive.Add(-1)
			return ProviderOutput{
				Images:     []ProviderImageOutput{{Bytes: outPNG, ContentType: "image/png"}},
				UpstreamID: "up-" + req.TaskID,
			}, nil
		}))

		startCh := make(chan struct{})
		errCh := make(chan error, 2)
		for i := 0; i < 2; i++ {
			idx := i
			go func() {
				<-startCh
				_, err := svc.Execute(context.Background(), ExecuteRequest{
					CallerKind:     CallerAPIKey,
					CallerID:       "key-lease",
					IdempotencyKey: fmt.Sprintf("idem-lease-serial-%d", idx),
					Operation:      OpGenerate,
					Model:          "gpt-image-2",
					Prompt:         fmt.Sprintf("lease test %d", idx),
				})
				errCh <- err
			}()
		}
		close(startCh)

		for i := 0; i < 2; i++ {
			if err := <-errCh; err != nil {
				t.Fatalf("concurrent request %d failed: %v", i, err)
			}
		}
		if maxActive.Load() != 1 {
			t.Fatalf("proxy node concurrency limit=1 was violated! max concurrent in executor = %d", maxActive.Load())
		}
		if inflight := leaseMgr.InFlight("group:strict-pool:node-only"); inflight != 0 {
			t.Fatalf("proxy lease leaked after completion: inflight=%d", inflight)
		}
	})

	// 子场景 2：第一个账号持续占满 limit=1 节点时，第二个账号等待超时返回 429 代理繁忙且 0 次进入执行器（绝不直连）
	t.Run("busy_node_returns_429_without_bypass_or_direct", func(t *testing.T) {
		enteredFirst := make(chan struct{})
		releaseFirst := make(chan struct{})
		var execCalls atomic.Int32

		_, svc, leaseMgr := setup(t, 40*time.Millisecond, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
			if execCalls.Add(1) == 1 {
				close(enteredFirst)
				<-releaseFirst
			}
			return ProviderOutput{
				Images:     []ProviderImageOutput{{Bytes: outPNG, ContentType: "image/png"}},
				UpstreamID: "up-busy-1",
			}, nil
		}))

		firstDone := make(chan error, 1)
		go func() {
			_, err := svc.Execute(context.Background(), ExecuteRequest{
				CallerKind:     CallerAPIKey,
				CallerID:       "key-lease",
				IdempotencyKey: "idem-lease-busy-1",
				Operation:      OpGenerate,
				Model:          "gpt-image-2",
				Prompt:         "hold proxy slot",
			})
			firstDone <- err
		}()

		<-enteredFirst
		_, secondErr := svc.Execute(context.Background(), ExecuteRequest{
			CallerKind:     CallerAPIKey,
			CallerID:       "key-lease",
			IdempotencyKey: "idem-lease-busy-2",
			Operation:      OpGenerate,
			Model:          "gpt-image-2",
			Prompt:         "should hit proxy busy",
		})
		close(releaseFirst)
		if err := <-firstDone; err != nil {
			t.Fatalf("first request failed: %v", err)
		}
		if secondErr == nil {
			t.Fatalf("expected 429 busy error for second request while node slot is held")
		}
		var se *ServiceError
		if !errors.As(secondErr, &se) || (se.HTTPStatus != http.StatusTooManyRequests && se.HTTPStatus != http.StatusServiceUnavailable) {
			t.Fatalf("expected 429/503 ServiceError, got %v", secondErr)
		}
		if execCalls.Load() != 1 {
			t.Fatalf("second request must never enter executor while node is full, execCalls=%d", execCalls.Load())
		}
		if inflight := leaseMgr.InFlight("group:strict-pool:node-only"); inflight != 0 {
			t.Fatalf("proxy lease leaked: inflight=%d", inflight)
		}
	})
}

// TestP9_RetryAfter600sNotFlattenedTo30s 验证上游返回 600s Retry-After 时 ImageService 完整透传，不压平为默认 30s。
func TestP9_RetryAfter600sNotFlattenedTo30s(t *testing.T) {
	h := newServiceHarness(t, []map[string]any{
		{"id": "acc-p9-ra600", "source_type": "web", "channel_id": "chatgpt", "access_token": "tok-p9-ra600", "status": "active", "quota": 5},
	})
	svc := h.newService(t, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
		return ProviderOutput{}, &ProviderError{
			FeedbackKind: policy.FeedbackRateLimited,
			Stage:        StageSubmit,
			StatusCode:   http.StatusTooManyRequests,
			Headers:      map[string]string{"Retry-After": "600"},
			RetryAfter:   600 * time.Second,
			Code:         ErrCodeRateLimitExceeded,
			Message:      "rate limited for 600s",
		}
	}))

	_, err := svc.Execute(context.Background(), ExecuteRequest{
		CallerKind:     CallerAPIKey,
		CallerID:       "key-p9-ra",
		IdempotencyKey: "idem-p9-ra-600",
		Operation:      OpGenerate,
		Model:          "gpt-image-2",
		Prompt:         "test retry-after 600s",
	})
	var se *ServiceError
	if !errors.As(err, &se) || se.HTTPStatus != http.StatusTooManyRequests {
		t.Fatalf("expected 429 ServiceError, got %v", err)
	}
	if se.RetryAfterSecs != 600 {
		t.Fatalf("RetryAfterSecs = %d, want 600 (must not be flattened to 30s)", se.RetryAfterSecs)
	}
}

// TestP9_AcceptedDownloadErrorsTransitionToPendingVerification 验证 Major-1：
// 已受理（Accepted: true）后下载阶段返回 429 / 403 验证挑战等非 401 错误时，
// 任务状态必须转入 pending_verification（绝不标为确定性 failed），同时风控冷却/人工验证暂停照常生效。
func TestP9_AcceptedDownloadErrorsTransitionToPendingVerification(t *testing.T) {
	t.Run("accepted download 429 enters pending_verification and applies cooldown", func(t *testing.T) {
		h := newServiceHarness(t, []map[string]any{
			{"id": "acc-dl-429", "source_type": "web", "channel_id": "chatgpt", "access_token": "tok-dl-429", "status": "active", "quota": 5},
		})
		svc := h.newService(t, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
			return ProviderOutput{}, &ProviderError{
				FeedbackKind: policy.FeedbackRateLimited,
				Stage:        StageDownload,
				StatusCode:   http.StatusTooManyRequests,
				RetryAfter:   120 * time.Second,
				Code:         ErrCodeRateLimitExceeded,
				Message:      "cdn download rate limited after acceptance",
				Accepted:     true,
				UpstreamID:   "conv-accepted-429",
			}
		}))

		_, err := svc.Execute(context.Background(), ExecuteRequest{
			CallerKind:     CallerAPIKey,
			CallerID:       "key-dl-429",
			IdempotencyKey: "idem-dl-429",
			Operation:      OpGenerate,
			Model:          "gpt-image-2",
			Prompt:         "sunset mountain",
		})
		var se *ServiceError
		if !errors.As(err, &se) {
			t.Fatalf("expected ServiceError, got %v", err)
		}
		if se.Code != ErrCodeVerificationPending || se.HTTPStatus != http.StatusTooManyRequests || se.RetryAfterSecs != 120 {
			t.Fatalf("unexpected ServiceError: %+v", se)
		}

		pending := svc.ListPendingVerifications()
		if len(pending) != 1 || pending[0].Status != ExecStatusPendingVerification || pending[0].UpstreamID != "conv-accepted-429" {
			t.Fatalf("expected 1 pending_verification task, got %+v", pending)
		}

		acc, ok := h.pool.GetAccount("tok-dl-429")
		if !ok || !acc.InImageCooldown(h.clock.Now()) {
			t.Fatalf("expected account image cooldown to remain active, got %+v", acc)
		}
	})

	t.Run("accepted download 403 verification enters pending_verification and pauses account", func(t *testing.T) {
		h := newServiceHarness(t, []map[string]any{
			{"id": "acc-dl-403", "source_type": "web", "channel_id": "chatgpt", "access_token": "tok-dl-403", "status": "active", "quota": 5},
		})
		svc := h.newService(t, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
			return ProviderOutput{}, &ProviderError{
				FeedbackKind: policy.FeedbackVerificationRequired,
				Stage:        StageDownload,
				StatusCode:   http.StatusForbidden,
				Code:         ErrCodeVerificationRequired,
				Message:      "cloudflare challenge during asset download",
				Accepted:     true,
				UpstreamID:   "conv-accepted-403",
			}
		}))

		_, err := svc.Execute(context.Background(), ExecuteRequest{
			CallerKind:     CallerAPIKey,
			CallerID:       "key-dl-403",
			IdempotencyKey: "idem-dl-403",
			Operation:      OpGenerate,
			Model:          "gpt-image-2",
			Prompt:         "starry lake",
		})
		var se *ServiceError
		if !errors.As(err, &se) {
			t.Fatalf("expected ServiceError, got %v", err)
		}
		if se.Code != ErrCodeVerificationPending || se.HTTPStatus != http.StatusForbidden {
			t.Fatalf("unexpected ServiceError: %+v", se)
		}

		pending := svc.ListPendingVerifications()
		if len(pending) != 1 || pending[0].Status != ExecStatusPendingVerification || pending[0].UpstreamID != "conv-accepted-403" {
			t.Fatalf("expected 1 pending_verification task, got %+v", pending)
		}

		acc, ok := h.pool.GetAccount("tok-dl-403")
		if !ok || !acc.IsVerificationPaused() {
			t.Fatalf("expected account verification pause to remain active, got %+v", acc)
		}
	})
}

// TestP9_AccountRequireProxyRejectsDirectEgress 验证 Major-3：
// 账号显式标记 require_proxy / requireProxy 为 true 但无可用代理（无论是否装配 ProxyResolver 或显式设为 direct）时，
// 必须返回 503 proxy_unavailable 且执行器调用次数严格为 0，绝不静默直连。
func TestP9_AccountRequireProxyRejectsDirectEgress(t *testing.T) {
	cases := []struct {
		name        string
		account     map[string]any
		nilResolver bool
	}{
		{
			name: "with resolver and require_proxy true without proxy",
			account: map[string]any{
				"id":            "acc-reqp-1",
				"source_type":   "web",
				"channel_id":    "chatgpt",
				"access_token":  "tok-reqp-1",
				"status":        "active",
				"quota":         5,
				"require_proxy": true,
			},
			nilResolver: false,
		},
		{
			name: "without resolver and requireProxy true",
			account: map[string]any{
				"id":           "acc-reqp-2",
				"source_type":  "web",
				"channel_id":   "chatgpt",
				"access_token": "tok-reqp-2",
				"status":       "active",
				"quota":        5,
				"requireProxy": true,
			},
			nilResolver: true,
		},
		{
			name: "with resolver and direct proxy plus require_proxy true",
			account: map[string]any{
				"id":            "acc-reqp-3",
				"source_type":   "web",
				"channel_id":    "chatgpt",
				"access_token":  "tok-reqp-3",
				"status":        "active",
				"quota":         5,
				"proxy":         "direct",
				"require_proxy": true,
			},
			nilResolver: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newServiceHarness(t, []map[string]any{tc.account})
			if tc.nilResolver {
				h.proxyRes = nil
			}
			var execCalls atomic.Int32
			svc := h.newService(t, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
				execCalls.Add(1)
				return ProviderOutput{Images: []ProviderImageOutput{{Bytes: makeValidPNG(t, 4, 4, color.RGBA{R: 10, G: 20, B: 30, A: 255})}}}, nil
			}))

			_, err := svc.Execute(context.Background(), ExecuteRequest{
				CallerKind:     CallerAPIKey,
				CallerID:       "key-reqp",
				IdempotencyKey: "idem-" + tc.name,
				Operation:      OpGenerate,
				Model:          "gpt-image-2",
				Prompt:         "require proxy test",
			})
			var se *ServiceError
			if !errors.As(err, &se) || se.HTTPStatus != http.StatusServiceUnavailable || se.Code != ErrCodeProxyUnavailable {
				t.Fatalf("expected 503 proxy_unavailable, got %v", err)
			}
			if execCalls.Load() != 0 {
				t.Fatalf("executor must not be called when require_proxy cannot be satisfied, calls=%d", execCalls.Load())
			}
		})
	}
}

// TestP9_ExecutePanicReleasesHalfOpenCircuitProbe 验证 Major-6(a)：
// 半开探针期间执行器发生 panic 时，Execute 的 defer 必须释放 probeHeld，防止熔断器永久卡死。
func TestP9_ExecutePanicReleasesHalfOpenCircuitProbe(t *testing.T) {
	h := newServiceHarness(t, []map[string]any{
		{"id": "acc-panic", "source_type": "web", "channel_id": "chatgpt", "access_token": "tok-panic", "status": "active", "quota": 5},
	})
	// 先把熔断器打到 Open，再推进时钟进入 HalfOpen。
	for i := 0; i < 3; i++ {
		h.circuit.RecordFailure("chatgpt", "image:web")
	}
	h.clock.Advance(3 * time.Minute)

	shouldPanic := true
	svc := h.newService(t, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
		if shouldPanic {
			panic("simulated executor panic")
		}
		return ProviderOutput{Images: []ProviderImageOutput{{Bytes: makeValidPNG(t, 4, 4, color.RGBA{R: 10, G: 20, B: 30, A: 255})}}}, nil
	}))

	panicked := false
	func() {
		defer func() {
			if r := recover(); r != nil {
				panicked = true
			}
		}()
		_, _ = svc.Execute(context.Background(), ExecuteRequest{
			CallerKind:     CallerAPIKey,
			CallerID:       "key-panic",
			IdempotencyKey: "idem-panic-1",
			Operation:      OpGenerate,
			Model:          "gpt-image-2",
			Prompt:         "panic test",
		})
	}()
	if !panicked {
		t.Fatal("expected panic from executor")
	}

	snap := h.circuit.Status("chatgpt", "image:web")
	if snap.ProbeHeld {
		t.Fatalf("probeHeld leaked after panic: %+v", snap)
	}

	// 后续正常请求应能顺利拿到半开探针并将熔断器恢复为 Closed。
	shouldPanic = false
	res, err := svc.Execute(context.Background(), ExecuteRequest{
		CallerKind:     CallerAPIKey,
		CallerID:       "key-panic",
		IdempotencyKey: "idem-panic-2",
		Operation:      OpGenerate,
		Model:          "gpt-image-2",
		Prompt:         "recovery after panic",
	})
	if err != nil || len(res.Data) != 1 {
		t.Fatalf("recovery request failed after panic release: res=%+v err=%v", res, err)
	}
	if closed := h.circuit.Status("chatgpt", "image:web"); closed.State != policy.StateClosed {
		t.Fatalf("expected circuit StateClosed after recovery probe, got %+v", closed)
	}
}

// TestP9_ResultSavedConcurrentSettlementChecksTerminalStatus 验证 Major-6(b)：
// 当任务处于 result_saved 且另一协程持有结算权（尚未落盘 succeeded）时，
// 重放请求在 settleResultSavedRecord 返回 won=false 后必须校验终态并返回 409 request_in_progress，绝不提前返回 200。
func TestP9_ResultSavedConcurrentSettlementChecksTerminalStatus(t *testing.T) {
	h := newServiceHarness(t, []map[string]any{
		{"id": "acc-settle", "source_type": "web", "channel_id": "chatgpt", "access_token": "tok-settle", "status": "active", "quota": 5},
	})
	svc := h.newService(t, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
		return ProviderOutput{Images: []ProviderImageOutput{{Bytes: makeValidPNG(t, 4, 4, color.RGBA{R: 10, G: 20, B: 30, A: 255})}}}, nil
	}))

	// 注入钩子：保存 result_saved 后中断，使记录停留在 ExecStatusResultSaved。
	svc.afterResultSavedHook = func(taskID string) error {
		return errors.New("simulated crash after result_saved")
	}
	req := ExecuteRequest{
		CallerKind:     CallerAPIKey,
		CallerID:       "key-settle",
		IdempotencyKey: "idem-settle-race",
		Operation:      OpGenerate,
		Model:          "gpt-image-2",
		Prompt:         "settlement race check",
	}
	if _, err := svc.Execute(context.Background(), req); err == nil {
		t.Fatal("expected simulated crash error")
	}
	svc.afterResultSavedHook = nil

	savedList := svc.store.ListByStatus(ExecStatusResultSaved)
	if len(savedList) != 1 {
		t.Fatalf("expected 1 result_saved record, got %d", len(savedList))
	}
	taskID := savedList[0].TaskID

	// 模拟另一协程正抢占结算权但尚未推进至 succeeded。
	_, releaseClaim, claimed := svc.store.TryClaimSettlement(taskID)
	if !claimed {
		t.Fatal("expected to claim settlement")
	}
	defer releaseClaim()

	_, err := svc.Execute(context.Background(), req)
	var se *ServiceError
	if !errors.As(err, &se) || se.HTTPStatus != http.StatusConflict || se.Code != ErrCodeRequestInProgress {
		t.Fatalf("expected 409 request_in_progress while settlement is not terminal, got %v", err)
	}
}

// TestP9_DiscoverPreservedGalleryRefsDeduplicatesByImageIndex 验证 Minor：
// 图库中同一 task_id + 同一 image_index 存在多份历史与最新可读条目时，
// discoverPreservedGalleryRefs 必须按 image_index 去重并保留最新可读条目，防止重复统计。
func TestP9_DiscoverPreservedGalleryRefsDeduplicatesByImageIndex(t *testing.T) {
	h := newServiceHarness(t, nil)
	svc := h.newService(t, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
		return ProviderOutput{}, nil
	}))

	pngOld := makeValidPNG(t, 4, 4, color.RGBA{R: 10, G: 20, B: 30, A: 255})
	pngNew := makeValidPNG(t, 8, 8, color.RGBA{R: 200, G: 200, B: 200, A: 255})
	relOld := "2026/12/22/task-dedup-0-old.png"
	relNew := "2026/12/22/task-dedup-0-new.png"
	if err := h.gallery.Blobs.Save(relOld, pngOld); err != nil {
		t.Fatal(err)
	}
	if err := h.gallery.Blobs.Save(relNew, pngNew); err != nil {
		t.Fatal(err)
	}
	if err := h.gallery.Catalog.Upsert(MediaMetadata{
		Rel:       relOld,
		Path:      relOld,
		Name:      "task-dedup-0-old.png",
		TaskID:    "task-dedup",
		MTime:     1000,
		CreatedAt: "2026-12-22 10:00:00",
		Type:      TypeImage,
		Extra:     map[string]any{"task_id": "task-dedup", "image_index": 0, "upstream_id": "up-old"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.gallery.Catalog.Upsert(MediaMetadata{
		Rel:       relNew,
		Path:      relNew,
		Name:      "task-dedup-0-new.png",
		TaskID:    "task-dedup",
		MTime:     2000,
		CreatedAt: "2026-12-22 10:01:00",
		Type:      TypeImage,
		Extra:     map[string]any{"task_id": "task-dedup", "image_index": 0, "upstream_id": "up-new"},
	}); err != nil {
		t.Fatal(err)
	}

	refs, upstreamID := svc.discoverPreservedGalleryRefs(ExecutionRecord{TaskID: "task-dedup", RequestedCount: 1})
	if len(refs) != 1 {
		t.Fatalf("expected 1 deduplicated ref for image_index=0, got %d (%+v)", len(refs), refs)
	}
	if refs[0].Rel != relNew || refs[0].Width != 8 || upstreamID != "up-new" {
		t.Fatalf("expected newest readable entry %q (width=8, upstream=up-new), got ref=%+v upstream=%q", relNew, refs[0], upstreamID)
	}
}

// TestCodexEditCooldownScopeSymmetryAndRecovery 验证 Major 1：
// Codex Edit 触发 429 冷却时统一写入 CooldownTracker 的 scope="image"（与预检/回收/诊断完全对称），
// 后续同账号 Codex 文生图与编辑均命中冷却且 0 出站，到期后编辑成功正常回收不留残留 "edit" 条目。
func TestCodexEditCooldownScopeSymmetryAndRecovery(t *testing.T) {
	t.Parallel()
	h := newServiceHarness(t, []map[string]any{
		{
			"id":           "acc-codex-edit-1",
			"source_type":  "codex",
			"channel_id":   "chatgpt",
			"is_codex":     true,
			"status":       accounts.StatusNormal,
			"quota":        5,
			"access_token": "tok-codex-edit-secret",
		},
	})

	refPNG := makeValidPNG(t, 4, 4, color.RGBA{R: 20, G: 80, B: 180, A: 255})
	outPNG := makeValidPNG(t, 4, 4, color.RGBA{R: 180, G: 80, B: 20, A: 255})

	var outbound atomic.Int32
	var injectErr error
	autoResolver := func(modelID string) (ResolvedModel, bool) {
		if modelID == "gpt-image-2.6" {
			return ResolvedModel{
				ID:             "gpt-image-2.6",
				ChannelID:      "chatgpt",
				LineID:         "auto",
				OwnedBy:        "chatgpt2api",
				SupportsImage:  true,
				SupportsEdit:   true,
				ChannelEnabled: true,
				ProviderWired:  true,
			}, true
		}
		return ResolvedModel{}, false
	}
	svc := h.newService(t, autoResolver, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
		outbound.Add(1)
		if injectErr != nil {
			return ProviderOutput{}, injectErr
		}
		return ProviderOutput{
			Images:     []ProviderImageOutput{{Bytes: outPNG, ContentType: "image/png"}},
			UpstreamID: "up-codex-ok",
		}, nil
	}))

	// 1. Codex Edit 遭遇 429 Retry-After=30s
	injectErr = &ProviderError{
		FeedbackKind: policy.FeedbackRateLimited,
		Stage:        StageSubmit,
		StatusCode:   http.StatusTooManyRequests,
		Headers:      map[string]string{"Retry-After": "30"},
		Message:      "codex edit rate limit",
	}
	_, err := svc.Execute(context.Background(), ExecuteRequest{
		CallerKind:    CallerAPIKey,
		CallerID:      "key-codex",
		AllowedRoutes: []string{"codex"},
		Operation:     OpEdit,
		Model:         "gpt-image-2.6",
		Prompt:        "edit triggers 429",
		Images:        []ImageInput{{Bytes: refPNG}},
	})
	rlErr := assertServiceErr(t, err, http.StatusTooManyRequests, ErrCodeRateLimitExceeded)
	if rlErr.RetryAfterSecs != 30 {
		t.Fatalf("expected RetryAfterSecs=30, got %d", rlErr.RetryAfterSecs)
	}
	// 核验 CooldownTracker 写入的是 scope="image"（Codex 文生图检查 image 轨道可立即命中）
	if gateImg := h.cooldown.Check("chatgpt", "acc-codex-edit-1", "image"); gateImg.Allowed || gateImg.RetryAfter != 30*time.Second {
		t.Fatalf("expected CooldownTracker image scope blocked for 30s after codex edit 429, got %+v", gateImg)
	}

	// 2. 10 秒后同账号发起 Codex 文生图与 Codex 编辑均应 0 出站被 429 拦截
	injectErr = nil
	h.clock.Advance(10 * time.Second)
	callsBefore := outbound.Load()
	_, err = svc.Execute(context.Background(), ExecuteRequest{
		CallerKind:    CallerAPIKey,
		CallerID:      "key-codex",
		AllowedRoutes: []string{"codex"},
		Operation:     OpGenerate,
		Model:         "gpt-image-2.6",
		Prompt:        "codex gen during cooldown",
	})
	assertServiceErr(t, err, http.StatusTooManyRequests, ErrCodeRateLimitExceeded)
	_, err = svc.Execute(context.Background(), ExecuteRequest{
		CallerKind:    CallerAPIKey,
		CallerID:      "key-codex",
		AllowedRoutes: []string{"codex"},
		Operation:     OpEdit,
		Model:         "gpt-image-2.6",
		Prompt:        "codex edit during cooldown",
		Images:        []ImageInput{{Bytes: refPNG}},
	})
	assertServiceErr(t, err, http.StatusTooManyRequests, ErrCodeRateLimitExceeded)
	if outbound.Load() != callsBefore {
		t.Fatalf("expected 0 outbound during codex cooldown, got diff=%d", outbound.Load()-callsBefore)
	}

	// 3. 冷却窗口到期后，执行 Codex Edit 成功并回收 CooldownTracker 的 image 冷却状态
	h.clock.Advance(25 * time.Second)
	if _, err := svc.Execute(context.Background(), ExecuteRequest{
		CallerKind:    CallerAPIKey,
		CallerID:      "key-codex",
		AllowedRoutes: []string{"codex"},
		Operation:     OpEdit,
		Model:         "gpt-image-2.6",
		Prompt:        "codex edit after cooldown",
		Images:        []ImageInput{{Bytes: refPNG}},
	}); err != nil {
		t.Fatalf("codex edit after cooldown failed: %v", err)
	}
	if !h.cooldown.Allow("chatgpt", "acc-codex-edit-1", "image") || !h.cooldown.Allow("chatgpt", "acc-codex-edit-1", "edit") {
		t.Fatal("expected both image and edit scopes allowed after codex edit recovery")
	}

	// 4. 再验证触发 verification_required 时统一写入整号级 scope=""（无残留 scope="edit" 或 scope="image" 条目）：
	//    ResolveVerification("edit") 与 ResolveVerification("image") 均返回 false，ResolveVerification("") 返回 true 并彻底清空条目。
	injectErr = &ProviderError{
		FeedbackKind: policy.FeedbackVerificationRequired,
		Stage:        StageSubmit,
		StatusCode:   http.StatusForbidden,
		Message:      "codex edit verification required",
	}
	_, err = svc.Execute(context.Background(), ExecuteRequest{
		CallerKind:    CallerAPIKey,
		CallerID:      "key-codex",
		AllowedRoutes: []string{"codex"},
		Operation:     OpEdit,
		Model:         "gpt-image-2.6",
		Prompt:        "codex edit triggers verification",
		Images:        []ImageInput{{Bytes: refPNG}},
	})
	assertServiceErr(t, err, http.StatusForbidden, ErrCodeVerificationRequired)
	if h.cooldown.ResolveVerification("chatgpt", "acc-codex-edit-1", "edit") {
		t.Fatal("expected no edit-scoped verification entry")
	}
	if h.cooldown.ResolveVerification("chatgpt", "acc-codex-edit-1", "image") {
		t.Fatal("expected verification entry on whole-account scope=\"\", not image scope")
	}
	if !h.cooldown.ResolveVerification("chatgpt", "acc-codex-edit-1", "") {
		t.Fatal("expected whole-account scope=\"\" verification entry to be resolved")
	}
	if h.cooldown.ClearAccount("chatgpt", "acc-codex-edit-1") {
		t.Fatal("expected CooldownTracker to have zero leftover entries after resolving whole-account scope")
	}
}

// TestWebEditSubmitRateLimitWritesImageScopeNoFloatingEditTrack 验证 Minor #1：
// Web 线路 OpEdit 在 StageSubmit 触发限流时写入 "image" 轨（而非游离第三轨 "edit"），
// 后续同账号纯文生图立即命中冷却且 0 出站；StageUpload 限流写入 "upload" 轨不影响纯文生图。
func TestWebEditSubmitRateLimitWritesImageScopeNoFloatingEditTrack(t *testing.T) {
	t.Parallel()
	h := newServiceHarness(t, []map[string]any{
		{
			"id":           "acc-web-edit-1",
			"source_type":  "web",
			"channel_id":   "chatgpt",
			"status":       accounts.StatusNormal,
			"quota":        5,
			"access_token": "tok-web-edit-1",
		},
	})
	refPNG := makeValidPNG(t, 4, 4, color.RGBA{R: 20, G: 80, B: 180, A: 255})
	var injectErr error
	svc := h.newService(t, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
		return ProviderOutput{}, injectErr
	}))

	injectErr = &ProviderError{
		FeedbackKind: policy.FeedbackRateLimited,
		Stage:        StageSubmit,
		StatusCode:   http.StatusTooManyRequests,
		Headers:      map[string]string{"Retry-After": "45"},
		Message:      "web edit submit 429",
	}
	_, err := svc.Execute(context.Background(), ExecuteRequest{
		CallerKind: CallerAPIKey,
		CallerID:   "key-web-edit",
		Operation:  OpEdit,
		Model:      "gpt-image-2",
		Prompt:     "web edit submit triggers image cooldown",
		Images:     []ImageInput{{Bytes: refPNG}},
	})
	assertServiceErr(t, err, http.StatusTooManyRequests, ErrCodeRateLimitExceeded)

	// 核验写入的是 "image" 轨，纯文生图直接命中冷却，且不存在游离 "edit" 轨
	if gate := h.cooldown.Check("chatgpt", "acc-web-edit-1", "image"); gate.Allowed || gate.RetryAfter != 45*time.Second {
		t.Fatalf("expected image scope blocked for 45s after web edit StageSubmit 429, got %+v", gate)
	}
	if !h.cooldown.Allow("chatgpt", "acc-web-edit-1", "upload") {
		t.Fatal("StageSubmit 429 must not pollute upload scope")
	}
}

// TestSelectAccountDefenseRejectsUnauthorizedRouteAndReleasesLease 验证 Blocker 2 防御校验：
// 当密钥显式限定 allowedRoutes 时，若模型解析出的最终线路不在 allowedRoutes 中，
// selectAccountForModel 必须立即释放并发租约并返回 403 permission_denied（0 出站）。
func TestSelectAccountDefenseRejectsUnauthorizedRouteAndReleasesLease(t *testing.T) {
	t.Parallel()
	h := newServiceHarness(t, []map[string]any{
		{
			"id":           "acc-web-only",
			"source_type":  "web",
			"channel_id":   "chatgpt",
			"status":       accounts.StatusNormal,
			"quota":        5,
			"access_token": "tok-web-only",
		},
	})
	var outbound atomic.Int32
	svc := h.newService(t, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
		outbound.Add(1)
		return ProviderOutput{}, nil
	}))

	// 显式 web 模型（LineID="web"）配上仅授权 codex 的密钥，必须在选号后防御校验中被 403 拦截并释放租约
	_, err := svc.Execute(context.Background(), ExecuteRequest{
		CallerKind:    CallerAPIKey,
		CallerID:      "key-codex-only",
		AllowedRoutes: []string{"codex"},
		Operation:     OpGenerate,
		Model:         "gpt-image-2",
		Prompt:        "unauthorized cross-line attempt",
	})
	assertServiceErr(t, err, http.StatusForbidden, ErrCodePermissionDenied)
	if outbound.Load() != 0 {
		t.Fatalf("unauthorized route must block with 0 outbound, got %d", outbound.Load())
	}
	if len(h.pool.Slots()) != 0 {
		t.Fatalf("account lease must be released on unauthorized route rejection, slots=%+v", h.pool.Slots())
	}
}

// TestMixedPoolDisabledFreshKnownZeroAndDailyLimitReturns429 验证 Minor：
// 混合池包含禁用账号、新鲜已知零余额账号与已达日上限（或冷却中）账号时，
// 精准返回 429 而非 503 no_available_account。
func TestMixedPoolDisabledFreshKnownZeroAndDailyLimitReturns429(t *testing.T) {
	t.Parallel()
	h := newServiceHarness(t, nil)
	now := h.clock.Now()
	today := accounts.DailyImageDateInShanghai(now)
	if err := h.pool.Reconcile(context.Background(), []map[string]any{
		{
			"id":                     "acc-disabled",
			"source_type":            "web",
			"channel_id":             "chatgpt",
			"status":                 accounts.StatusDisabled,
			"quota":                  10,
			"access_token":           "tok-dis",
			"last_remote_checked_at": now.Format(time.RFC3339Nano),
		},
		{
			"id":                     "acc-fresh-zero",
			"source_type":            "web",
			"channel_id":             "chatgpt",
			"status":                 accounts.StatusNormal,
			"quota":                  0,
			"image_quota_unknown":    false,
			"access_token":           "tok-zero",
			"last_remote_checked_at": now.Format(time.RFC3339Nano),
		},
		{
			"id":                     "acc-daily-capped",
			"source_type":            "web",
			"channel_id":             "chatgpt",
			"status":                 accounts.StatusNormal,
			"quota":                  10,
			"access_token":           "tok-capped",
			"last_remote_checked_at": now.Format(time.RFC3339Nano),
			"daily_image_date":       today,
			"daily_image_count":      2,
		},
	}, 2); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	svc, err := NewImageService(ImageServiceConfig{
		ExecutionStorePath: h.tasksPath,
		ResolveModel:       defaultTestModelResolver(),
		Executor: ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
			return ProviderOutput{}, nil
		}),
		Pool:               h.pool,
		Cooldown:           h.cooldown,
		Gallery:            h.gallery,
		DailyLimitProvider: func() int { return 2 },
		Now:                h.clock.Now,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 场景 A：禁用 + freshKnownZero + 达日上限 -> 429 rate_limit_exceeded（而非 503）
	_, err = svc.Execute(context.Background(), ExecuteRequest{
		CallerKind: CallerAPIKey,
		CallerID:   "key-mixed",
		Operation:  OpGenerate,
		Model:      "gpt-image-2",
		Prompt:     "mixed daily limit",
	})
	assertServiceErr(t, err, http.StatusTooManyRequests, ErrCodeRateLimitExceeded)

	// 场景 B：禁用 + freshKnownZero + 处于 ImageCooldown -> diagnoseBlockedLineCandidates 跳过 freshKnownZero 返回 429
	h.pool.RecordImageCooldown("acc-daily-capped", 20*time.Second, "temp 429")
	rlErr := func() *ServiceError {
		_, e := svc.Execute(context.Background(), ExecuteRequest{
			CallerKind: CallerAPIKey,
			CallerID:   "key-mixed",
			Operation:  OpGenerate,
			Model:      "gpt-image-2",
			Prompt:     "mixed cooldown",
		})
		return assertServiceErr(t, e, http.StatusTooManyRequests, ErrCodeRateLimitExceeded)
	}()
	if rlErr.RetryAfterSecs != 20 {
		t.Fatalf("expected RetryAfterSecs=20 when freshKnownZero is skipped in diagnosis, got %d", rlErr.RetryAfterSecs)
	}
}

type routeAssignmentEvent struct {
	channelID string
	lineID    string
}

func testAutoRouteModelResolver() ModelResolver {
	base := defaultTestModelResolver()
	return func(modelID string) (ResolvedModel, bool) {
		if modelID == "gpt-image-auto" {
			return ResolvedModel{
				ID:             "gpt-image-auto",
				ChannelID:      "chatgpt",
				LineID:         "auto",
				OwnedBy:        "chatgpt",
				SupportsImage:  true,
				SupportsEdit:   true,
				ChannelEnabled: true,
				ProviderWired:  true,
			}, true
		}
		return base(modelID)
	}
}

func TestOnRouteAssignedSuccessPaths(t *testing.T) {
	t.Parallel()
	h := newServiceHarness(t, []map[string]any{
		{"id": "acc-web-1", "source_type": "web", "channel_id": "chatgpt", "status": accounts.StatusNormal, "quota": 10, "access_token": "tok-route-web"},
		{"id": "acc-codex-1", "source_type": "codex", "channel_id": "chatgpt", "status": accounts.StatusNormal, "quota": 10, "access_token": "tok-route-codex"},
		{"id": "acc-vivify-1", "source_type": "vivify", "channel_id": "vivify", "status": accounts.StatusNormal, "quota": 10, "access_token": "tok-route-vivify"},
		{"id": "acc-igly-1", "source_type": "igly", "channel_id": "igly", "status": accounts.StatusNormal, "quota": 10, "cookie": "igly_sess=tok-route-igly"},
	})

	svc := h.newService(t, testAutoRouteModelResolver(), ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
		return ProviderOutput{
			Images: []ProviderImageOutput{{Bytes: makeValidPNG(t, 4, 4, color.RGBA{R: 12, G: 34, B: 56, A: 255})}},
		}, nil
	}))

	cases := []struct {
		name          string
		model         string
		allowedRoutes []string
		wantChannel   string
		wantLine      string
	}{
		{
			name:        "chatgpt_web_explicit",
			model:       "gpt-image-2",
			wantChannel: "chatgpt",
			wantLine:    "web",
		},
		{
			name:          "chatgpt_web_auto_resolved",
			model:         "gpt-image-auto",
			allowedRoutes: []string{"web"},
			wantChannel:   "chatgpt",
			wantLine:      "web",
		},
		{
			name:        "chatgpt_codex_explicit",
			model:       "codex-gpt-image-2",
			wantChannel: "chatgpt",
			wantLine:    "codex",
		},
		{
			name:          "chatgpt_codex_auto_resolved",
			model:         "gpt-image-auto",
			allowedRoutes: []string{"codex"},
			wantChannel:   "chatgpt",
			wantLine:      "codex",
		},
		{
			name:        "vivify",
			model:       "vivify-gpt-image-2",
			wantChannel: "vivify",
			wantLine:    "vivify",
		},
		{
			name:        "igly",
			model:       "igly-flux-1",
			wantChannel: "igly",
			wantLine:    "igly",
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			var got []routeAssignmentEvent
			res, err := svc.Execute(context.Background(), ExecuteRequest{
				CallerKind:    CallerAPIKey,
				CallerID:      "key-route-ok",
				AllowedRoutes: tc.allowedRoutes,
				Operation:     OpGenerate,
				Model:         tc.model,
				Prompt:        "route assign " + tc.name,
				OnRouteAssigned: func(channelID, lineID string) {
					got = append(got, routeAssignmentEvent{channelID: channelID, lineID: lineID})
				},
			})
			if err != nil {
				t.Fatalf("Execute(%s) failed: %v", tc.name, err)
			}
			if res.ChannelID != tc.wantChannel || res.LineID != tc.wantLine {
				t.Fatalf("ExecuteResult route mismatch: got (%q,%q), want (%q,%q)", res.ChannelID, res.LineID, tc.wantChannel, tc.wantLine)
			}
			if len(got) != 1 {
				t.Fatalf("OnRouteAssigned count = %d, want 1; events=%+v", len(got), got)
			}
			if got[0].channelID != tc.wantChannel || got[0].lineID != tc.wantLine {
				t.Fatalf("OnRouteAssigned = (%q,%q), want (%q,%q)", got[0].channelID, got[0].lineID, tc.wantChannel, tc.wantLine)
			}
		})
	}

	// nil 回调安全校验
	if _, err := svc.Execute(context.Background(), ExecuteRequest{
		CallerKind:      CallerAPIKey,
		CallerID:        "key-route-nil",
		Operation:       OpGenerate,
		Model:           "gpt-image-2",
		Prompt:          "nil callback check",
		OnRouteAssigned: nil,
	}); err != nil {
		t.Fatalf("Execute with nil OnRouteAssigned failed: %v", err)
	}
}

func TestOnRouteAssignedPostSelectionRiskBlocksStillRecordOnce(t *testing.T) {
	t.Parallel()

	t.Run("line_cooldown_after_auto_resolution", func(t *testing.T) {
		t.Parallel()
		h := newServiceHarness(t, []map[string]any{
			{"id": "acc-codex-1", "source_type": "codex", "channel_id": "chatgpt", "status": accounts.StatusNormal, "quota": 10, "access_token": "tok-cd-codex"},
		})
		h.cooldown.Record(policy.UpstreamFeedback{
			Channel:    "chatgpt",
			Scope:      "codex",
			Kind:       policy.FeedbackRateLimited,
			RetryAfter: 30 * time.Second,
			Reason:     "codex line cooldown",
		})
		var outbound atomic.Int32
		svc := h.newService(t, testAutoRouteModelResolver(), ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
			outbound.Add(1)
			return ProviderOutput{}, errors.New("must not execute")
		}))

		var got []routeAssignmentEvent
		_, err := svc.Execute(context.Background(), ExecuteRequest{
			CallerKind:    CallerAPIKey,
			CallerID:      "key-cd-line",
			AllowedRoutes: []string{"codex"},
			Operation:     OpGenerate,
			Model:         "gpt-image-auto",
			Prompt:        "blocked by line cooldown",
			OnRouteAssigned: func(channelID, lineID string) {
				got = append(got, routeAssignmentEvent{channelID: channelID, lineID: lineID})
			},
		})
		assertServiceErr(t, err, http.StatusTooManyRequests, ErrCodeRateLimitExceeded)
		if outbound.Load() != 0 {
			t.Fatalf("expected 0 outbound, got %d", outbound.Load())
		}
		if len(h.pool.Slots()) != 0 {
			t.Fatalf("account lease must be released, slots=%+v", h.pool.Slots())
		}
		if len(got) != 1 || got[0] != (routeAssignmentEvent{channelID: "chatgpt", lineID: "codex"}) {
			t.Fatalf("OnRouteAssigned = %+v, want 1 event (chatgpt, codex)", got)
		}
	})

	t.Run("account_cooldown", func(t *testing.T) {
		t.Parallel()
		h := newServiceHarness(t, []map[string]any{
			{"id": "acc-web-1", "source_type": "web", "channel_id": "chatgpt", "status": accounts.StatusNormal, "quota": 10, "access_token": "tok-cd-web"},
		})
		h.cooldown.Record(policy.UpstreamFeedback{
			Channel:    "chatgpt",
			AccountID:  "acc-web-1",
			Scope:      "image",
			Kind:       policy.FeedbackRateLimited,
			RetryAfter: 30 * time.Second,
			Reason:     "account cooldown",
		})
		var outbound atomic.Int32
		svc := h.newService(t, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
			outbound.Add(1)
			return ProviderOutput{}, errors.New("must not execute")
		}))

		var got []routeAssignmentEvent
		_, err := svc.Execute(context.Background(), ExecuteRequest{
			CallerKind: CallerAPIKey,
			CallerID:   "key-cd-acc",
			Operation:  OpGenerate,
			Model:      "gpt-image-2",
			Prompt:     "blocked by account cooldown",
			OnRouteAssigned: func(channelID, lineID string) {
				got = append(got, routeAssignmentEvent{channelID: channelID, lineID: lineID})
			},
		})
		assertServiceErr(t, err, http.StatusTooManyRequests, ErrCodeRateLimitExceeded)
		if outbound.Load() != 0 {
			t.Fatalf("expected 0 outbound, got %d", outbound.Load())
		}
		if len(h.pool.Slots()) != 0 {
			t.Fatalf("account lease must be released, slots=%+v", h.pool.Slots())
		}
		if len(got) != 1 || got[0] != (routeAssignmentEvent{channelID: "chatgpt", lineID: "web"}) {
			t.Fatalf("OnRouteAssigned = %+v, want 1 event (chatgpt, web)", got)
		}
	})

	t.Run("circuit_breaker_open", func(t *testing.T) {
		t.Parallel()
		h := newServiceHarness(t, []map[string]any{
			{"id": "acc-web-1", "source_type": "web", "channel_id": "chatgpt", "status": accounts.StatusNormal, "quota": 10, "access_token": "tok-cb-web"},
		})
		for i := 0; i < 3; i++ {
			h.circuit.RecordFailure("chatgpt", circuitResourceKey("web"))
		}
		var outbound atomic.Int32
		svc := h.newService(t, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
			outbound.Add(1)
			return ProviderOutput{}, errors.New("must not execute")
		}))

		var got []routeAssignmentEvent
		_, err := svc.Execute(context.Background(), ExecuteRequest{
			CallerKind: CallerAPIKey,
			CallerID:   "key-cb",
			Operation:  OpGenerate,
			Model:      "gpt-image-2",
			Prompt:     "blocked by circuit breaker",
			OnRouteAssigned: func(channelID, lineID string) {
				got = append(got, routeAssignmentEvent{channelID: channelID, lineID: lineID})
			},
		})
		assertServiceErr(t, err, http.StatusServiceUnavailable, ErrCodeCircuitOpen)
		if outbound.Load() != 0 {
			t.Fatalf("expected 0 outbound, got %d", outbound.Load())
		}
		if len(h.pool.Slots()) != 0 {
			t.Fatalf("account lease must be released, slots=%+v", h.pool.Slots())
		}
		if len(got) != 1 || got[0] != (routeAssignmentEvent{channelID: "chatgpt", lineID: "web"}) {
			t.Fatalf("OnRouteAssigned = %+v, want 1 event (chatgpt, web)", got)
		}
	})

	t.Run("rate_budget_exceeded", func(t *testing.T) {
		t.Parallel()
		h := newServiceHarness(t, []map[string]any{
			{"id": "acc-web-1", "source_type": "web", "channel_id": "chatgpt", "status": accounts.StatusNormal, "quota": 10, "access_token": "tok-rb-web"},
		})
		budget := policy.NewRateBudget(policy.RateBudgetConfig{
			PerSec:   1,
			Capacity: 1,
			Now:      h.clock.Now,
		})
		heldLease, ok := budget.TryAcquire("chatgpt", circuitResourceKey("web"))
		if !ok {
			t.Fatal("failed to pre-exhaust rate budget token")
		}
		defer heldLease.Release()

		var outbound atomic.Int32
		svc, err := NewImageService(ImageServiceConfig{
			ExecutionStorePath: h.tasksPath,
			ResolveModel:       defaultTestModelResolver(),
			Executor: ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
				outbound.Add(1)
				return ProviderOutput{}, errors.New("must not execute")
			}),
			Pool:          h.pool,
			ProxyResolver: h.proxyRes,
			Cooldown:      h.cooldown,
			Circuit:       h.circuit,
			Budget:        budget,
			Gallery:       h.gallery,
			UsageRepo:     h.usageRepo,
			CallLogs:      h.logsRepo,
			Now:           h.clock.Now,
		})
		if err != nil {
			t.Fatalf("NewImageService: %v", err)
		}

		var got []routeAssignmentEvent
		_, err = svc.Execute(context.Background(), ExecuteRequest{
			CallerKind: CallerAPIKey,
			CallerID:   "key-rb",
			Operation:  OpGenerate,
			Model:      "gpt-image-2",
			Prompt:     "blocked by rate budget",
			OnRouteAssigned: func(channelID, lineID string) {
				got = append(got, routeAssignmentEvent{channelID: channelID, lineID: lineID})
			},
		})
		assertServiceErr(t, err, http.StatusTooManyRequests, ErrCodeRateLimitExceeded)
		if outbound.Load() != 0 {
			t.Fatalf("expected 0 outbound, got %d", outbound.Load())
		}
		if len(h.pool.Slots()) != 0 {
			t.Fatalf("account lease must be released, slots=%+v", h.pool.Slots())
		}
		if len(got) != 1 || got[0] != (routeAssignmentEvent{channelID: "chatgpt", lineID: "web"}) {
			t.Fatalf("OnRouteAssigned = %+v, want 1 event (chatgpt, web)", got)
		}
	})

	t.Run("proxy_resolution_failed", func(t *testing.T) {
		t.Parallel()
		h := newServiceHarness(t, []map[string]any{
			{"id": "acc-web-1", "source_type": "web", "channel_id": "chatgpt", "status": accounts.StatusNormal, "quota": 10, "access_token": "tok-px-web"},
		})
		h.proxyReg.SetRuntime(proxy.RuntimeSettings{
			Enabled:    true,
			EgressMode: proxy.EgressModeSingleProxy,
			ProxyURL:   "",
		})
		var outbound atomic.Int32
		svc := h.newService(t, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
			outbound.Add(1)
			return ProviderOutput{}, errors.New("must not execute")
		}))

		var got []routeAssignmentEvent
		_, err := svc.Execute(context.Background(), ExecuteRequest{
			CallerKind: CallerAPIKey,
			CallerID:   "key-px",
			Operation:  OpGenerate,
			Model:      "gpt-image-2",
			Prompt:     "blocked by proxy resolution",
			OnRouteAssigned: func(channelID, lineID string) {
				got = append(got, routeAssignmentEvent{channelID: channelID, lineID: lineID})
			},
		})
		assertServiceErr(t, err, http.StatusServiceUnavailable, ErrCodeProxyUnavailable)
		if outbound.Load() != 0 {
			t.Fatalf("expected 0 outbound, got %d", outbound.Load())
		}
		if len(h.pool.Slots()) != 0 {
			t.Fatalf("account lease must be released, slots=%+v", h.pool.Slots())
		}
		if len(got) != 1 || got[0] != (routeAssignmentEvent{channelID: "chatgpt", lineID: "web"}) {
			t.Fatalf("OnRouteAssigned = %+v, want 1 event (chatgpt, web)", got)
		}
	})
}

func TestOnRouteAssignedPreSelectionFailuresAndIdempotencyReplayNeverEmit(t *testing.T) {
	t.Parallel()
	h := newServiceHarness(t, []map[string]any{
		{"id": "acc-web-1", "source_type": "web", "channel_id": "chatgpt", "status": accounts.StatusNormal, "quota": 10, "access_token": "tok-pre-web"},
	})
	var outbound atomic.Int32
	svc := h.newService(t, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
		outbound.Add(1)
		return ProviderOutput{
			Images: []ProviderImageOutput{{Bytes: makeValidPNG(t, 4, 4, color.RGBA{R: 77, G: 88, B: 99, A: 255})}},
		}, nil
	}))

	// 1. 选号前校验失败与选号失败：均严禁触发 OnRouteAssigned（0 次）
	t.Run("unknown_model", func(t *testing.T) {
		var calls int
		_, err := svc.Execute(context.Background(), ExecuteRequest{
			CallerKind: CallerAPIKey,
			CallerID:   "key-pre",
			Operation:  OpGenerate,
			Model:      "unknown-model-xyz",
			Prompt:     "test",
			OnRouteAssigned: func(channelID, lineID string) {
				calls++
			},
		})
		assertServiceErr(t, err, http.StatusBadRequest, ErrCodeUnknownModel)
		if calls != 0 {
			t.Fatalf("unknown model must trigger 0 OnRouteAssigned calls, got %d", calls)
		}
	})

	t.Run("permission_denied_channel", func(t *testing.T) {
		var calls int
		_, err := svc.Execute(context.Background(), ExecuteRequest{
			CallerKind:      CallerAPIKey,
			CallerID:        "key-pre",
			AllowedChannels: []string{"vivify"},
			Operation:       OpGenerate,
			Model:           "gpt-image-2",
			Prompt:          "test",
			OnRouteAssigned: func(channelID, lineID string) {
				calls++
			},
		})
		assertServiceErr(t, err, http.StatusForbidden, ErrCodePermissionDenied)
		if calls != 0 {
			t.Fatalf("permission denied must trigger 0 OnRouteAssigned calls, got %d", calls)
		}
	})

	t.Run("channel_disabled", func(t *testing.T) {
		var calls int
		_, err := svc.Execute(context.Background(), ExecuteRequest{
			CallerKind: CallerAPIKey,
			CallerID:   "key-pre",
			Operation:  OpGenerate,
			Model:      "disabled-model",
			Prompt:     "test",
			OnRouteAssigned: func(channelID, lineID string) {
				calls++
			},
		})
		assertServiceErr(t, err, http.StatusBadRequest, ErrCodeChannelDisabled)
		if calls != 0 {
			t.Fatalf("channel disabled must trigger 0 OnRouteAssigned calls, got %d", calls)
		}
	})

	t.Run("canceled_context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var calls int
		_, err := svc.Execute(ctx, ExecuteRequest{
			CallerKind: CallerAPIKey,
			CallerID:   "key-pre",
			Operation:  OpGenerate,
			Model:      "gpt-image-2",
			Prompt:     "test",
			OnRouteAssigned: func(channelID, lineID string) {
				calls++
			},
		})
		if err == nil {
			t.Fatal("expected canceled context error")
		}
		if calls != 0 {
			t.Fatalf("canceled context must trigger 0 OnRouteAssigned calls, got %d", calls)
		}
	})

	t.Run("no_available_account", func(t *testing.T) {
		var calls int
		_, err := svc.Execute(context.Background(), ExecuteRequest{
			CallerKind: CallerAPIKey,
			CallerID:   "key-pre",
			Operation:  OpGenerate,
			Model:      "igly-flux-1",
			Prompt:     "test",
			OnRouteAssigned: func(channelID, lineID string) {
				calls++
			},
		})
		assertServiceErr(t, err, http.StatusServiceUnavailable, ErrCodeNoAvailableAccount)
		if calls != 0 {
			t.Fatalf("no available account must trigger 0 OnRouteAssigned calls, got %d", calls)
		}
	})

	t.Run("unauthorized_route_defense_in_select", func(t *testing.T) {
		var calls int
		_, err := svc.Execute(context.Background(), ExecuteRequest{
			CallerKind:    CallerAPIKey,
			CallerID:      "key-pre",
			AllowedRoutes: []string{"codex"},
			Operation:     OpGenerate,
			Model:         "gpt-image-2",
			Prompt:        "test",
			OnRouteAssigned: func(channelID, lineID string) {
				calls++
			},
		})
		assertServiceErr(t, err, http.StatusForbidden, ErrCodePermissionDenied)
		if calls != 0 {
			t.Fatalf("unauthorized route rejection must trigger 0 OnRouteAssigned calls, got %d", calls)
		}
	})

	t.Run("pre_selection_channel_cooldown", func(t *testing.T) {
		chHarness := newServiceHarness(t, []map[string]any{
			{"id": "acc-web-cd", "source_type": "web", "channel_id": "chatgpt", "status": accounts.StatusNormal, "quota": 10, "access_token": "tok-pre-cd"},
		})
		chHarness.cooldown.Record(policy.UpstreamFeedback{
			Channel:    "chatgpt",
			Scope:      "image",
			Kind:       policy.FeedbackRateLimited,
			RetryAfter: 30 * time.Second,
			Reason:     "channel cooldown",
		})
		chSvc := chHarness.newService(t, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
			return ProviderOutput{}, errors.New("must not execute")
		}))
		var calls int
		_, err := chSvc.Execute(context.Background(), ExecuteRequest{
			CallerKind: CallerAPIKey,
			CallerID:   "key-pre-cd",
			Operation:  OpGenerate,
			Model:      "gpt-image-2",
			Prompt:     "test",
			OnRouteAssigned: func(channelID, lineID string) {
				calls++
			},
		})
		assertServiceErr(t, err, http.StatusTooManyRequests, ErrCodeRateLimitExceeded)
		if calls != 0 {
			t.Fatalf("pre-selection channel cooldown must trigger 0 OnRouteAssigned calls, got %d", calls)
		}
	})

	// 2. 幂等重放命中（Replayed == true）与幂等冲突（409）均严禁触发 OnRouteAssigned（0 次）
	t.Run("idempotency_replay_and_conflict", func(t *testing.T) {
		var firstEvents []routeAssignmentEvent
		idemReq := ExecuteRequest{
			CallerKind:     CallerAPIKey,
			CallerID:       "key-idem-route",
			IdempotencyKey: "idem-route-001",
			Operation:      OpGenerate,
			Model:          "gpt-image-2",
			Prompt:         "idempotent route callback test",
			OnRouteAssigned: func(channelID, lineID string) {
				firstEvents = append(firstEvents, routeAssignmentEvent{channelID: channelID, lineID: lineID})
			},
		}
		firstRes, err := svc.Execute(context.Background(), idemReq)
		if err != nil {
			t.Fatalf("first execute failed: %v", err)
		}
		if firstRes.Replayed {
			t.Fatal("first execute must not be marked replayed")
		}
		if len(firstEvents) != 1 || firstEvents[0] != (routeAssignmentEvent{channelID: "chatgpt", lineID: "web"}) {
			t.Fatalf("first execute OnRouteAssigned = %+v, want 1 event (chatgpt, web)", firstEvents)
		}
		callsAfterFirst := outbound.Load()

		var replayCalls int
		replayReq := idemReq
		replayReq.OnRouteAssigned = func(channelID, lineID string) {
			replayCalls++
		}
		replayRes, err := svc.Execute(context.Background(), replayReq)
		if err != nil {
			t.Fatalf("replay execute failed: %v", err)
		}
		if !replayRes.Replayed || replayRes.TaskID != firstRes.TaskID {
			t.Fatalf("expected Replayed=true with same TaskID=%s, got %+v", firstRes.TaskID, replayRes)
		}
		if replayCalls != 0 {
			t.Fatalf("idempotency replay must trigger 0 OnRouteAssigned calls, got %d", replayCalls)
		}
		if outbound.Load() != callsAfterFirst {
			t.Fatalf("idempotency replay must not trigger extra outbound calls: before=%d after=%d", callsAfterFirst, outbound.Load())
		}

		var conflictCalls int
		conflictReq := idemReq
		conflictReq.Prompt = "conflicting prompt"
		conflictReq.OnRouteAssigned = func(channelID, lineID string) {
			conflictCalls++
		}
		_, err = svc.Execute(context.Background(), conflictReq)
		assertServiceErr(t, err, http.StatusConflict, ErrCodeIdempotencyConflict)
		if conflictCalls != 0 {
			t.Fatalf("idempotency conflict must trigger 0 OnRouteAssigned calls, got %d", conflictCalls)
		}
	})
}
