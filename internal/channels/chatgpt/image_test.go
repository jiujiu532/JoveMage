package chatgpt

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/testkit"
	"github.com/jiujiu532/jovemage/internal/transport"
)

// makeSolidPNG 生成指定尺寸与统一颜色的合法 PNG 字节，供参考图、输出图与蒙版测试使用。
func makeSolidPNG(tb testing.TB, w, h int, c color.NRGBA) []byte {
	tb.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		tb.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

// makeSolidJPEG 生成指定尺寸的合法 JPEG 字节，验证非 PNG 参考图与 Mask 合成后转为带透明通道 PNG。
func makeSolidJPEG(tb testing.TB, w, h int, c color.RGBA) []byte {
	tb.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		tb.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

// makeHalfGrayMaskPNG 生成左半黑（编辑区 alpha->0）、右半白（保留区 alpha->255）的合法灰度蒙版 PNG。
func makeHalfGrayMaskPNG(tb testing.TB, w, h int) []byte {
	tb.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if x < w/2 {
				img.SetNRGBA(x, y, color.NRGBA{R: 0, G: 0, B: 0, A: 255})
			} else {
				img.SetNRGBA(x, y, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		tb.Fatalf("encode mask png: %v", err)
	}
	return buf.Bytes()
}

func writeSSEFrames(w http.ResponseWriter, frames ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	for _, frame := range frames {
		_, _ = io.WriteString(w, "data: "+frame+"\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}
}

// latestUpstreamBody 从 testkit.MockUpstream 已捕获的记录中读取当前请求体
// （MockUpstream 在分发 HandlerFunc 前已消费 r.Body 并存入 Records）。
func latestUpstreamBody(u *testkit.MockUpstream) []byte {
	recs := u.Records()
	if len(recs) == 0 {
		return nil
	}
	return recs[len(recs)-1].Body
}

// TestWebGenerateAndMultiRefMaskEditViaGoTransport 验证 Web 线路文生图与多参考图 + Mask 合成编辑。
func TestWebGenerateAndMultiRefMaskEditViaGoTransport(t *testing.T) {
	t.Parallel()
	goTr := transport.NewGoTransport()
	defer goTr.Close()

	upstream := testkit.NewMockUpstream(t)
	proxySrv := testkit.NewMockProxy(t, "web-proxy-user", "web-proxy-pass-secret")

	expectedGenPNG := makeSolidPNG(t, 8, 8, color.NRGBA{R: 12, G: 180, B: 90, A: 255})
	expectedEditPNG := makeSolidPNG(t, 8, 8, color.NRGBA{R: 220, G: 90, B: 40, A: 255})

	var (
		mu             sync.Mutex
		uploadCounter  int
		uploadedBlobs  = make(map[string][]byte)
		uploadedDone   = make(map[string]bool)
		lastConvBody   map[string]any
		lastConvHeader http.Header
	)

	// 1. Sentinel requirements (prepare + finalize)
	upstream.Handle("POST", RequirementsPath+"/prepare", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(transport.JSONBody(map[string]any{
			"arkose":        map[string]any{"required": false},
			"proofofwork":   map[string]any{"required": true, "seed": "web-seed", "difficulty": "0fff"},
			"turnstile":     map[string]any{"required": false},
			"prepare_token": "prep-web-1",
		}))
	})
	upstream.Handle("POST", RequirementsPath+"/finalize", func(w http.ResponseWriter, r *http.Request) {
		raw := latestUpstreamBody(upstream)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		if !strings.HasPrefix(asString(body["proof_token"]), proofTokenPrefix) {
			http.Error(w, `{"error":"invalid proof"}`, http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(transport.JSONBody(map[string]any{
			"token":    "sentinel-web-tok",
			"so_token": "so-web-tok",
		}))
	})

	// 2. Web 三步文件上传
	upstream.Handle("POST", FilesPath, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		uploadCounter++
		fileID := fmt.Sprintf("file_00000000000000000000000%d", uploadCounter)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(transport.JSONBody(map[string]any{
			"file_id":    fileID,
			"upload_url": upstream.BaseURL() + "/upload-blob/" + fileID,
		}))
	})

	// 3. Web 生图/编辑会话流
	upstream.Handle("POST", ImageConversationPath, func(w http.ResponseWriter, r *http.Request) {
		raw := latestUpstreamBody(upstream)
		var payload map[string]any
		_ = json.Unmarshal(raw, &payload)

		mu.Lock()
		lastConvBody = payload
		lastConvHeader = r.Header.Clone()
		hasUploads := len(uploadedBlobs) > 0
		mu.Unlock()

		outFileID := "file_000000001111111111111111"
		convID := "conv-web-gen"
		var frames []string
		frames = append(frames, mustJSON(map[string]any{
			"conversation_id": convID,
			"type":            "server_ste_metadata",
			"metadata":        map[string]any{"tool_invoked": true, "turn_use_case": "image gen"},
		}))
		if hasUploads {
			outFileID = "file_000000002222222222222222"
			convID = "conv-web-edit"
			// 模拟上游回显 user 上传的附件指针，确保客户端绝不把用户上传图误当作输出图下载
			frames = append(frames, mustJSON(map[string]any{
				"conversation_id": convID,
				"message": map[string]any{
					"author": map[string]any{"role": "user"},
					"content": map[string]any{
						"content_type": "multimodal_text",
						"parts": []any{
							map[string]any{"content_type": "image_asset_pointer", "asset_pointer": "sediment://file_000000000000000000000001"},
						},
					},
				},
			}))
		}
		frames = append(frames,
			mustJSON(map[string]any{
				"conversation_id": convID,
				"message": map[string]any{
					"author":   map[string]any{"role": "tool"},
					"metadata": map[string]any{"async_task_type": "image_gen"},
					"content": map[string]any{
						"content_type": "multimodal_text",
						"parts": []any{
							map[string]any{"content_type": "image_asset_pointer", "asset_pointer": "sediment://" + outFileID},
						},
					},
				},
			}),
			"[DONE]",
		)
		writeSSEFrames(w, frames...)
	})

	// 4. 动态路由（PUT /upload-blob/*, POST /backend-api/files/*/uploaded, GET 下载元数据 + GET 二进制文件）
	upstream.SetFallback(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/upload-blob/"):
			id := strings.TrimPrefix(r.URL.Path, "/upload-blob/")
			raw := latestUpstreamBody(upstream)
			mu.Lock()
			uploadedBlobs[id] = raw
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)

		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, FilesPath+"/") && strings.HasSuffix(r.URL.Path, "/uploaded"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, FilesPath+"/"), "/uploaded")
			mu.Lock()
			uploadedDone[id] = true
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"success"}`))

		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, FilesDownloadMetaPath):
			id := strings.TrimPrefix(r.URL.Path, FilesDownloadMetaPath)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(transport.JSONBody(map[string]any{
				"download_url": upstream.BaseURL() + "/signed-asset/" + id,
			}))

		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/signed-asset/"):
			id := strings.TrimPrefix(r.URL.Path, "/signed-asset/")
			w.Header().Set("Content-Type", "image/png")
			if strings.HasSuffix(id, "2222") {
				_, _ = w.Write(expectedEditPNG)
			} else {
				_, _ = w.Write(expectedGenPNG)
			}

		default:
			http.NotFound(w, r)
		}
	})

	reqClient := NewRequirementsClient(goTr, nil)
	reqClient.BaseURL = upstream.BaseURL()
	plugin := Plugin{
		Transport:    goTr,
		Requirements: reqClient,
		BaseURL:      upstream.BaseURL(),
	}

	// --- 阶段 A：验证 Web 文生图 ---
	genRes, err := plugin.Generate(context.Background(), channels.ImageRequest{
		AccessToken:  "web-secret-access-token",
		LineID:       "web",
		Model:        "gpt-image-2",
		Prompt:       "a serene mountain lake at dawn",
		Size:         "1792x1024",
		Quality:      "hd",
		N:            1,
		Proxy:        proxySrv.ProxyURL(),
		RequireProxy: true,
	})
	if err != nil {
		t.Fatalf("Web Generate failed: %v", err)
	}
	if genRes.ChannelID != "chatgpt" || genRes.LineID != "web" || genRes.Model != "gpt-image-2" || genRes.Operation != "generate" {
		t.Fatalf("unexpected Web Generate metadata: %+v", genRes)
	}
	if !bytes.Equal(genRes.Bytes, expectedGenPNG) || len(genRes.Images) != 1 || !bytes.Equal(genRes.Images[0].Bytes, expectedGenPNG) {
		t.Fatalf("Web Generate returned unexpected image bytes")
	}

	mu.Lock()
	if lastConvHeader.Get("OpenAI-Sentinel-Chat-Requirements-Token") != "sentinel-web-tok" {
		t.Fatalf("missing sentinel token header: %v", lastConvHeader)
	}
	if lastConvBody["model"] != DefaultWebUpstreamModel {
		t.Fatalf("web upstream model = %v, want %q", lastConvBody["model"], DefaultWebUpstreamModel)
	}
	msgs, _ := lastConvBody["messages"].([]any)
	msg0, _ := msgs[0].(map[string]any)
	meta0, _ := msg0["metadata"].(map[string]any)
	settings0, _ := meta0["image_generation_settings"].(map[string]any)
	if settings0["aspect_ratio"] != "16:9" {
		t.Fatalf("expected 1792x1024 -> aspect_ratio 16:9 on web line, got %#v", settings0)
	}
	content0, _ := msg0["content"].(map[string]any)
	parts0, _ := content0["parts"].([]any)
	if len(parts0) != 1 || !strings.Contains(asString(parts0[0]), "hd") {
		t.Fatalf("expected web quality hint in prompt part, got %#v", parts0)
	}
	mu.Unlock()

	// 确认 prepare + finalize + f/conversation + download meta + signed download 全部经由代理转发
	if gotHits := len(proxySrv.Records()); gotHits != 5 {
		t.Fatalf("expected 5 proxy hits for Web Generate, got %d", gotHits)
	}

	// --- 阶段 B：验证 Web 多参考图 + Mask 灰度合成编辑 ---
	proxySrv.Reset()
	refJPEG := makeSolidJPEG(t, 6, 4, color.RGBA{R: 200, G: 100, B: 50, A: 255})
	refPNG2 := makeSolidPNG(t, 4, 4, color.NRGBA{R: 10, G: 20, B: 200, A: 255})
	maskPNG := makeHalfGrayMaskPNG(t, 6, 4) // 左半黑(alpha=0)，右半白(alpha=255)

	editRes, err := plugin.Edit(context.Background(), channels.EditRequest{
		ImageRequest: channels.ImageRequest{
			AccessToken:  "web-secret-access-token",
			LineID:       "web",
			Model:        "gpt-image-1.5",
			Prompt:       "replace left half with starry sky",
			Size:         "1024x1024",
			Proxy:        proxySrv.ProxyURL(),
			RequireProxy: true,
		},
		Images: []channels.InputImage{
			{Bytes: refJPEG, ContentType: "image/jpeg", FileName: "primary.jpg"},
			{Bytes: refPNG2, ContentType: "image/png", FileName: "style.png"},
		},
		Mask: &channels.InputImage{
			Bytes:       maskPNG,
			ContentType: "image/png",
			FileName:    "mask.png",
		},
	})
	if err != nil {
		t.Fatalf("Web Edit failed: %v", err)
	}
	if editRes.LineID != "web" || editRes.Model != "gpt-image-1.5" || editRes.Operation != "edit" {
		t.Fatalf("unexpected Web Edit metadata: %+v", editRes)
	}
	if !bytes.Equal(editRes.Bytes, expectedEditPNG) {
		t.Fatalf("Web Edit returned unexpected image bytes")
	}

	// 核验模拟上游确实收到了 2 张上传图片，且第 1 张已合成 Mask 透明通道并编码为 PNG！
	mu.Lock()
	blob1 := uploadedBlobs["file_000000000000000000000001"]
	blob2 := uploadedBlobs["file_000000000000000000000002"]
	done1 := uploadedDone["file_000000000000000000000001"]
	done2 := uploadedDone["file_000000000000000000000002"]
	editConv := lastConvBody
	mu.Unlock()

	if !done1 || !done2 || len(blob1) == 0 || !bytes.Equal(blob2, refPNG2) {
		t.Fatalf("expected both reference images uploaded & confirmed (done1=%v done2=%v)", done1, done2)
	}
	decodedComposited, err := png.Decode(bytes.NewReader(blob1))
	if err != nil {
		t.Fatalf("uploaded primary image must be valid composited PNG: %v", err)
	}
	leftPixel := color.NRGBAModel.Convert(decodedComposited.At(0, 0)).(color.NRGBA)
	rightPixel := color.NRGBAModel.Convert(decodedComposited.At(5, 0)).(color.NRGBA)
	if leftPixel.A != 0 || rightPixel.A != 255 {
		t.Fatalf("mask alpha compositing mismatch: leftA=%d (want 0), rightA=%d (want 255)", leftPixel.A, rightPixel.A)
	}

	// 核验会话载荷确实携带了 multimodal_text 与两张上传附件指针
	editMsgs, _ := editConv["messages"].([]any)
	editMsg0, _ := editMsgs[0].(map[string]any)
	editContent, _ := editMsg0["content"].(map[string]any)
	if editContent["content_type"] != "multimodal_text" {
		t.Fatalf("expected multimodal_text content_type, got %v", editContent["content_type"])
	}
	editParts, _ := editContent["parts"].([]any)
	if len(editParts) != 3 {
		t.Fatalf("expected 2 image_asset_pointers + 1 text prompt, got %d parts", len(editParts))
	}
	editMeta, _ := editMsg0["metadata"].(map[string]any)
	atts, _ := editMeta["attachments"].([]any)
	if len(atts) != 2 {
		t.Fatalf("expected 2 metadata attachments, got %#v", atts)
	}

	// prepare(1)+finalize(1) + 2*3上传(6) + conversation(1) + downloadMeta(1)+signedDownload(1) = 11 次全部走代理
	if gotHits := len(proxySrv.Records()); gotHits != 11 {
		t.Fatalf("expected 11 proxy hits for Web Edit, got %d", gotHits)
	}
}

// TestCodexGenerateAndMaskEditViaGoTransport 验证 Codex 线路文生图与参考图 + Mask 编辑（Responses 协议区分）。
func TestCodexGenerateAndMaskEditViaGoTransport(t *testing.T) {
	t.Parallel()
	goTr := transport.NewGoTransport()
	defer goTr.Close()

	upstream := testkit.NewMockUpstream(t)
	proxySrv := testkit.NewMockProxy(t, "codex-puser", "codex-ppass-secret")

	codexOutPNG := makeSolidPNG(t, 6, 6, color.NRGBA{R: 60, G: 120, B: 240, A: 255})
	codexOutB64 := base64.StdEncoding.EncodeToString(codexOutPNG)

	var (
		mu              sync.Mutex
		lastCodexBody   map[string]any
		lastCodexHeader http.Header
	)

	upstream.Handle("POST", CodexResponsesPath, func(w http.ResponseWriter, r *http.Request) {
		raw := latestUpstreamBody(upstream)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		lastCodexBody = body
		lastCodexHeader = r.Header.Clone()
		mu.Unlock()

		item := map[string]any{
			"id":             "ig_call_codex_1",
			"type":           "image_generation_call",
			"result":         codexOutB64,
			"revised_prompt": "codex revised prompt",
		}
		writeSSEFrames(w,
			mustJSON(map[string]any{
				"type":     "response.created",
				"response": map[string]any{"id": "resp_codex_99"},
			}),
			mustJSON(map[string]any{
				"type": "response.output_item.done",
				"item": item,
			}),
			mustJSON(map[string]any{
				"type": "response.completed",
				"response": map[string]any{
					"id":     "resp_codex_99",
					"output": []any{item},
				},
			}),
			"[DONE]",
		)
	})

	plugin := Plugin{
		Transport: goTr,
		BaseURL:   upstream.BaseURL(),
	}

	// 1. Codex 文生图（支持 N=2 验证批量且同一响应内 item.id 去重不翻倍）
	genRes, err := plugin.Generate(context.Background(), channels.ImageRequest{
		AccessToken:  "codex-secret-token",
		Account:      map[string]any{"account_id": "org-acct-uuid-1", "source_type": "codex"},
		Model:        "codex-gpt-image-2",
		Prompt:       "cyberpunk neon alley",
		Size:         "1536x1024",
		Quality:      "high",
		N:            2,
		Proxy:        proxySrv.ProxyURL(),
		RequireProxy: true,
	})
	if err != nil {
		t.Fatalf("Codex Generate failed: %v", err)
	}
	if genRes.LineID != "codex" || genRes.Model != "codex-gpt-image-2" || genRes.UpstreamID != "resp_codex_99" {
		t.Fatalf("unexpected Codex Generate result: %+v", genRes)
	}
	if len(genRes.Images) != 2 || !bytes.Equal(genRes.Images[0].Bytes, codexOutPNG) || !bytes.Equal(genRes.Images[1].Bytes, codexOutPNG) {
		t.Fatalf("expected 2 valid PNG outputs, got %d", len(genRes.Images))
	}
	if genRes.Images[0].RevisedPrompt != "codex revised prompt" {
		t.Fatalf("revised_prompt = %q", genRes.Images[0].RevisedPrompt)
	}

	mu.Lock()
	if lastCodexHeader.Get("originator") != "codex_cli_rs" || lastCodexHeader.Get("OpenAI-Beta") != "responses=experimental" {
		t.Fatalf("missing codex protocol headers: %v", lastCodexHeader)
	}
	if lastCodexHeader.Get("ChatGPT-Account-ID") != "org-acct-uuid-1" {
		t.Fatalf("missing ChatGPT-Account-ID header: %v", lastCodexHeader)
	}
	if lastCodexBody["model"] != DefaultCodexModel {
		t.Fatalf("codex top-level model = %v, want %q", lastCodexBody["model"], DefaultCodexModel)
	}
	tools, _ := lastCodexBody["tools"].([]any)
	tool0, _ := tools[0].(map[string]any)
	if tool0["model"] != DefaultCodexImageModel || tool0["action"] != "generate" || tool0["size"] != "1536x1024" || tool0["quality"] != "high" {
		t.Fatalf("unexpected codex tool spec: %#v", tool0)
	}
	mu.Unlock()

	// 确认绝未请求 Web 端点 /backend-api/f/conversation 或 /backend-api/files
	for _, rec := range upstream.Records() {
		if rec.Path != CodexResponsesPath {
			t.Fatalf("Codex line unexpectedly hit path %s", rec.Path)
		}
	}

	// 2. Codex 参考图 + Mask 编辑
	srcPNG := makeSolidPNG(t, 4, 4, color.NRGBA{R: 255, G: 0, B: 0, A: 255})
	maskPNG := makeHalfGrayMaskPNG(t, 4, 4)
	editRes, err := plugin.Edit(context.Background(), channels.EditRequest{
		ImageRequest: channels.ImageRequest{
			AccessToken:  "codex-secret-token",
			LineID:       "codex",
			Model:        "codex-gpt-image-1",
			Prompt:       "edit left side",
			Proxy:        proxySrv.ProxyURL(),
			RequireProxy: true,
		},
		Images: []channels.InputImage{{Bytes: srcPNG, ContentType: "image/png", FileName: "src.png"}},
		Mask:   &channels.InputImage{Bytes: maskPNG, ContentType: "image/png", FileName: "mask.png"},
	})
	if err != nil {
		t.Fatalf("Codex Edit failed: %v", err)
	}
	if editRes.LineID != "codex" || editRes.Model != "codex-gpt-image-1" || editRes.Operation != "edit" {
		t.Fatalf("unexpected Codex Edit metadata: %+v", editRes)
	}

	mu.Lock()
	editTools, _ := lastCodexBody["tools"].([]any)
	editTool0, _ := editTools[0].(map[string]any)
	if editTool0["action"] != "edit" || editTool0["model"] != DefaultCodexImageModel {
		t.Fatalf("expected codex edit action & %q tool model, got %#v", DefaultCodexImageModel, editTool0)
	}
	inputs, _ := lastCodexBody["input"].([]any)
	in0, _ := inputs[0].(map[string]any)
	inContent, _ := in0["content"].([]any)
	if len(inContent) != 2 {
		t.Fatalf("expected input_text + input_image in codex edit payload, got %#v", inContent)
	}
	imgPart, _ := inContent[1].(map[string]any)
	dataURI := asString(imgPart["image_url"])
	if !strings.HasPrefix(dataURI, "data:image/png;base64,") {
		t.Fatalf("expected data:image/png;base64 URI, got prefix %q", dataURI[:min(30, len(dataURI))])
	}
	rawInPNG, decErr := base64.StdEncoding.DecodeString(strings.TrimPrefix(dataURI, "data:image/png;base64,"))
	mu.Unlock()
	if decErr != nil {
		t.Fatalf("decode codex input_image base64: %v", decErr)
	}
	decodedCodexIn, err := png.Decode(bytes.NewReader(rawInPNG))
	if err != nil {
		t.Fatalf("decode codex composited png: %v", err)
	}
	if color.NRGBAModel.Convert(decodedCodexIn.At(0, 0)).(color.NRGBA).A != 0 ||
		color.NRGBAModel.Convert(decodedCodexIn.At(3, 0)).(color.NRGBA).A != 255 {
		t.Fatalf("codex input_image did not carry composited mask alpha")
	}
}

// TestEditPreOutboundValidationZeroRequests 验证编辑缺图、损坏图像、尺寸不匹配 Mask 及非法线路/模型均在出站前 400/403 拒绝（0 出站）。
func TestEditPreOutboundValidationZeroRequests(t *testing.T) {
	t.Parallel()
	goTr := transport.NewGoTransport()
	defer goTr.Close()

	upstream := testkit.NewMockUpstream(t)
	plugin := Plugin{
		Transport: goTr,
		BaseURL:   upstream.BaseURL(),
	}

	valid4x4 := makeSolidPNG(t, 4, 4, color.NRGBA{R: 100, G: 100, B: 100, A: 255})
	mismatch8x4 := makeSolidPNG(t, 8, 4, color.NRGBA{R: 255, G: 255, B: 255, A: 255})

	t.Run("missing_reference_image", func(t *testing.T) {
		_, err := plugin.Edit(context.Background(), channels.EditRequest{
			ImageRequest: channels.ImageRequest{AccessToken: "tok", Model: "gpt-image-2", Prompt: "edit"},
		})
		assertServiceError(t, err, http.StatusBadRequest, media.ErrCodeMissingImage)
	})

	t.Run("corrupted_mask_bytes", func(t *testing.T) {
		_, err := plugin.Edit(context.Background(), channels.EditRequest{
			ImageRequest: channels.ImageRequest{AccessToken: "tok", Model: "gpt-image-2", Prompt: "edit"},
			Images:       []channels.InputImage{{Bytes: valid4x4, ContentType: "image/png"}},
			Mask:         &channels.InputImage{Bytes: []byte("not-a-valid-png-mask"), ContentType: "image/png"},
		})
		assertServiceError(t, err, http.StatusBadRequest, media.ErrCodeInvalidImage)
	})

	t.Run("mismatched_mask_dimensions", func(t *testing.T) {
		_, err := plugin.Edit(context.Background(), channels.EditRequest{
			ImageRequest: channels.ImageRequest{AccessToken: "tok", Model: "codex-gpt-image-2", Prompt: "edit"},
			Images:       []channels.InputImage{{Bytes: valid4x4, ContentType: "image/png"}},
			Mask:         &channels.InputImage{Bytes: mismatch8x4, ContentType: "image/png"},
		})
		assertServiceError(t, err, http.StatusBadRequest, media.ErrCodeInvalidImage)
	})

	t.Run("corrupted_reference_image", func(t *testing.T) {
		_, err := plugin.Edit(context.Background(), channels.EditRequest{
			ImageRequest: channels.ImageRequest{AccessToken: "tok", Model: "gpt-image-2", Prompt: "edit"},
			Images:       []channels.InputImage{{Bytes: []byte("corrupted-bytes")}},
		})
		assertServiceError(t, err, http.StatusBadRequest, media.ErrCodeInvalidImage)
	})

	t.Run("unknown_or_deleted_channel_model", func(t *testing.T) {
		_, err := plugin.Generate(context.Background(), channels.ImageRequest{
			AccessToken: "tok",
			Model:       "firefly-gpt-image-2",
			Prompt:      "cat",
		})
		assertServiceError(t, err, http.StatusBadRequest, media.ErrCodeUnknownModel)
	})

	t.Run("cross_line_model_mismatch", func(t *testing.T) {
		_, err := plugin.Generate(context.Background(), channels.ImageRequest{
			AccessToken: "tok",
			LineID:      "web",
			Model:       "codex-gpt-image-2",
			Prompt:      "cat",
		})
		assertServiceError(t, err, http.StatusBadRequest, media.ErrCodeInvalidRequest)
	})

	t.Run("cross_line_account_source_forbidden", func(t *testing.T) {
		_, err := plugin.Generate(context.Background(), channels.ImageRequest{
			AccessToken: "tok",
			Account:     map[string]any{"source_type": "web"},
			Model:       "codex-gpt-image-2",
			Prompt:      "cat",
		})
		assertServiceError(t, err, http.StatusForbidden, media.ErrCodePermissionDenied)
	})

	if upstream.Count() != 0 {
		t.Fatalf("expected 0 outbound requests on pre-validation failures, got %d", upstream.Count())
	}
}

// TestMandatoryProxyOutageNeverFallsBackDirect 验证强制代理故障时所有阶段（Generate/Edit/Refresh/QuotaProbe）均绝不回退直连且零凭据泄露。
func TestMandatoryProxyOutageNeverFallsBackDirect(t *testing.T) {
	t.Parallel()
	goTr := transport.NewGoTransport()
	defer goTr.Close()

	upstream := testkit.NewMockUpstream(t)
	proxySecret := "super-secret-proxy-pass-7788"
	tokenSecret := "super-secret-access-token-9900"
	refreshSecret := "super-secret-refresh-token-1122"
	proxySrv := testkit.NewMockProxy(t, "proxy-admin", proxySecret)
	proxySrv.SetAvailable(false) // 模拟代理故障断网

	reqClient := NewRequirementsClient(goTr, nil)
	reqClient.BaseURL = upstream.BaseURL()
	plugin := Plugin{
		Transport:     goTr,
		Requirements:  reqClient,
		BaseURL:       upstream.BaseURL(),
		OAuthTokenURL: upstream.BaseURL() + "/oauth/token",
	}
	refImg := makeSolidPNG(t, 4, 4, color.NRGBA{R: 50, G: 60, B: 70, A: 255})

	// 1. Web Generate 失败且绝不直连
	_, err := plugin.Generate(context.Background(), channels.ImageRequest{
		AccessToken:  tokenSecret,
		Model:        "gpt-image-2",
		Prompt:       "cat",
		Proxy:        proxySrv.ProxyURL(),
		RequireProxy: true,
	})
	if err == nil || !errors.Is(err, transport.ErrProxyUnavailable) {
		t.Fatalf("expected ErrProxyUnavailable on Web Generate, got %v", err)
	}
	var pe *media.ProviderError
	if errors.As(err, &pe) && pe.UncertainAcceptance {
		t.Fatalf("proxy failure before reaching upstream must NOT set UncertainAcceptance")
	}
	testkit.AssertNoSecrets(t, "Web Generate proxy error", err.Error(), proxySecret, tokenSecret)

	// 2. Web Edit（上传阶段）失败且绝不直连
	_, err = plugin.Edit(context.Background(), channels.EditRequest{
		ImageRequest: channels.ImageRequest{
			AccessToken:  tokenSecret,
			Model:        "gpt-image-2",
			Prompt:       "edit cat",
			Proxy:        proxySrv.ProxyURL(),
			RequireProxy: true,
		},
		Images: []channels.InputImage{{Bytes: refImg, ContentType: "image/png"}},
	})
	if err == nil || !errors.Is(err, transport.ErrProxyUnavailable) {
		t.Fatalf("expected ErrProxyUnavailable on Web Edit, got %v", err)
	}
	testkit.AssertNoSecrets(t, "Web Edit proxy error", err.Error(), proxySecret, tokenSecret)

	// 3. Codex Generate 失败且绝不直连
	_, err = plugin.Generate(context.Background(), channels.ImageRequest{
		AccessToken:  tokenSecret,
		Model:        "codex-gpt-image-2",
		Prompt:       "cat",
		Proxy:        proxySrv.ProxyURL(),
		RequireProxy: true,
	})
	if err == nil || !errors.Is(err, transport.ErrProxyUnavailable) {
		t.Fatalf("expected ErrProxyUnavailable on Codex Generate, got %v", err)
	}
	testkit.AssertNoSecrets(t, "Codex Generate proxy error", err.Error(), proxySecret, tokenSecret)

	// 4. Refresher.Refresh 失败且绝不直连
	_, err = plugin.Refresher().Refresh(context.Background(), map[string]any{
		"access_token":  tokenSecret,
		"refresh_token": refreshSecret,
		"proxy":         proxySrv.ProxyURL(),
		"require_proxy": true,
	})
	if err == nil || !errors.Is(err, transport.ErrProxyUnavailable) {
		t.Fatalf("expected ErrProxyUnavailable on Refresher.Refresh, got %v", err)
	}
	testkit.AssertNoSecrets(t, "Refresher proxy error", err.Error(), proxySecret, tokenSecret, refreshSecret)

	// 5. MeQuotaProbe.Probe 失败且绝不直连
	probeRes, err := plugin.MeProbe().Probe(context.Background(), map[string]any{
		"access_token":  tokenSecret,
		"proxy":         proxySrv.ProxyURL(),
		"require_proxy": true,
	})
	if err == nil || probeRes.Outcome != channels.ProbeUnreachable {
		t.Fatalf("expected ProbeUnreachable on MeQuotaProbe proxy outage, got res=%+v err=%v", probeRes, err)
	}
	testkit.AssertNoSecrets(t, "MeQuotaProbe proxy error", err.Error(), proxySecret, tokenSecret)

	// 6. RequireProxy=true 且 Proxy="" 时立即返回 ErrProxyRequired
	_, err = plugin.Generate(context.Background(), channels.ImageRequest{
		AccessToken:  tokenSecret,
		Model:        "gpt-image-2",
		Prompt:       "cat",
		Proxy:        "",
		RequireProxy: true,
	})
	if err == nil || !errors.Is(err, transport.ErrProxyRequired) {
		t.Fatalf("expected ErrProxyRequired when proxy is missing, got %v", err)
	}

	// 核心红线断言：模拟上游收到的直连请求数严格为 0！
	if upstream.Count() != 0 {
		t.Fatalf("proxy outage leaked %d direct request(s) to upstream!", upstream.Count())
	}
}

// TestRiskFeedbackFiveCategoriesAndUncertainDisconnect 验证上传 429 vs 生图 429、额度耗尽、审核/无图拒绝、要求验证与中途断连待核验。
func TestRiskFeedbackFiveCategoriesAndUncertainDisconnect(t *testing.T) {
	t.Parallel()
	goTr := transport.NewGoTransport()
	defer goTr.Close()

	refPNG := makeSolidPNG(t, 4, 4, color.NRGBA{R: 80, G: 90, B: 100, A: 255})

	t.Run("upload_429_maps_to_StageUpload_RateLimited", func(t *testing.T) {
		upstream := testkit.NewMockUpstream(t)
		upstream.Handle("POST", FilesPath, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "45")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"detail":{"code":"upload_protection_limit_exceeded","message":"file upload limit reached"}}`))
		})
		plugin := Plugin{Transport: goTr, BaseURL: upstream.BaseURL()}
		_, err := plugin.Edit(context.Background(), channels.EditRequest{
			ImageRequest: channels.ImageRequest{AccessToken: "tok", Model: "gpt-image-2", Prompt: "edit"},
			Images:       []channels.InputImage{{Bytes: refPNG, ContentType: "image/png"}},
		})
		pe := requireProviderError(t, err)
		if pe.Stage != media.StageUpload || pe.FeedbackKind != policy.FeedbackRateLimited || pe.StatusCode != 429 {
			t.Fatalf("expected StageUpload + FeedbackRateLimited, got %+v", pe)
		}
		if pe.RetryAfter < 44*time.Second || pe.RetryAfter > 46*time.Second {
			t.Fatalf("expected RetryAfter ~45s, got %v", pe.RetryAfter)
		}
		if upstream.Count() != 1 {
			t.Fatalf("must abort before conversation submit on upload 429, upstream count=%d", upstream.Count())
		}
	})

	t.Run("submit_429_parses_reset_after_to_StageSubmit_RateLimited", func(t *testing.T) {
		upstream := testkit.NewMockUpstream(t)
		upstream.Handle("POST", ImageConversationPath, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":"rate_limit_exceeded","message":"too many requests","resets_in_seconds":90}}`))
		})
		plugin := Plugin{Transport: goTr, BaseURL: upstream.BaseURL()}
		_, err := plugin.Generate(context.Background(), channels.ImageRequest{
			AccessToken: "tok",
			Model:       "gpt-image-2",
			Prompt:      "draw",
		})
		pe := requireProviderError(t, err)
		if pe.Stage != media.StageSubmit || pe.FeedbackKind != policy.FeedbackRateLimited || pe.StatusCode != 429 {
			t.Fatalf("expected StageSubmit + FeedbackRateLimited, got %+v", pe)
		}
		if pe.RetryAfter < 89*time.Second || pe.RetryAfter > 91*time.Second {
			t.Fatalf("expected RetryAfter ~90s from resets_in_seconds, got %v", pe.RetryAfter)
		}
	})

	t.Run("quota_exhausted_http_and_codex_stream", func(t *testing.T) {
		upstream := testkit.NewMockUpstream(t)
		upstream.Handle("POST", ImageConversationPath, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":"insufficient_quota","message":"You have reached your image generation quota"}}`))
		})
		upstream.Handle("POST", CodexResponsesPath, func(w http.ResponseWriter, r *http.Request) {
			writeSSEFrames(w, mustJSON(map[string]any{
				"type":  "error",
				"error": map[string]any{"code": "insufficient_quota", "message": "out of image generation credits"},
			}))
		})
		plugin := Plugin{Transport: goTr, BaseURL: upstream.BaseURL()}

		_, webErr := plugin.Generate(context.Background(), channels.ImageRequest{AccessToken: "tok", Model: "gpt-image-2", Prompt: "cat"})
		if pe := requireProviderError(t, webErr); pe.FeedbackKind != policy.FeedbackQuotaExhausted {
			t.Fatalf("web quota err = %+v", pe)
		}
		_, codexErr := plugin.Generate(context.Background(), channels.ImageRequest{AccessToken: "tok", Model: "codex-gpt-image-2", Prompt: "cat"})
		if pe := requireProviderError(t, codexErr); pe.FeedbackKind != policy.FeedbackQuotaExhausted {
			t.Fatalf("codex quota err = %+v", pe)
		}
	})

	t.Run("moderation_blocked_and_text_only_refusal_never_succeed", func(t *testing.T) {
		upstream := testkit.NewMockUpstream(t)
		var callIdx atomic.Int32
		upstream.Handle("POST", ImageConversationPath, func(w http.ResponseWriter, r *http.Request) {
			if callIdx.Add(1) == 1 {
				writeSSEFrames(w,
					mustJSON(map[string]any{
						"conversation_id":     "conv-mod-1",
						"type":                "moderation",
						"moderation_response": map[string]any{"blocked": true},
					}),
					"[DONE]",
				)
				return
			}
			// 第 2 次：纯文本无图回复，绝不能当作生图成功
			writeSSEFrames(w,
				mustJSON(map[string]any{
					"conversation_id": "conv-text-only",
					"message": map[string]any{
						"author":  map[string]any{"role": "assistant"},
						"content": map[string]any{"content_type": "text", "parts": []any{"I cannot generate that image due to our content policy."}},
					},
				}),
				"[DONE]",
			)
		})
		plugin := Plugin{Transport: goTr, BaseURL: upstream.BaseURL()}

		_, err1 := plugin.Generate(context.Background(), channels.ImageRequest{AccessToken: "tok", Model: "gpt-image-2", Prompt: "bad"})
		if pe := requireProviderError(t, err1); pe.FeedbackKind != policy.FeedbackExplicitReject {
			t.Fatalf("expected FeedbackExplicitReject on moderation block, got %+v", pe)
		}

		_, err2 := plugin.Generate(context.Background(), channels.ImageRequest{AccessToken: "tok", Model: "gpt-image-2", Prompt: "refusal"})
		if pe := requireProviderError(t, err2); pe.FeedbackKind != policy.FeedbackExplicitReject {
			t.Fatalf("expected FeedbackExplicitReject on text-only refusal, got %+v", pe)
		}
	})

	t.Run("verification_required_403_challenge_and_arkose", func(t *testing.T) {
		upstream := testkit.NewMockUpstream(t)
		upstream.Handle("POST", ImageConversationPath, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("cf-mitigated", "challenge")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`<html>Just a moment... turnstile challenge_required</html>`))
		})
		plugin := Plugin{Transport: goTr, BaseURL: upstream.BaseURL()}
		_, err := plugin.Generate(context.Background(), channels.ImageRequest{AccessToken: "tok", Model: "gpt-image-2", Prompt: "cat"})
		if pe := requireProviderError(t, err); pe.FeedbackKind != policy.FeedbackVerificationRequired {
			t.Fatalf("expected FeedbackVerificationRequired on 403 challenge, got %+v", pe)
		}

		// Arkose required in RequirementsPort
		arkosePlugin := Plugin{Transport: goTr, Requirements: arkoseResolver{}, BaseURL: upstream.BaseURL()}
		_, err2 := arkosePlugin.Generate(context.Background(), channels.ImageRequest{AccessToken: "tok", Model: "gpt-image-2", Prompt: "cat"})
		if pe := requireProviderError(t, err2); pe.FeedbackKind != policy.FeedbackVerificationRequired {
			t.Fatalf("expected FeedbackVerificationRequired on arkose requirement, got %+v", pe)
		}
	})

	t.Run("mid_stream_disconnect_sets_UncertainAcceptance_without_retry", func(t *testing.T) {
		upstream := testkit.NewMockUpstream(t)
		var webSubmits atomic.Int32
		var codexSubmits atomic.Int32

		upstream.Handle("POST", ImageConversationPath, func(w http.ResponseWriter, r *http.Request) {
			webSubmits.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `data: {"conversation_id":"conv-half-open"}`+"\n\n")
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			// 模拟未发 [DONE] 且未产出图片时连接突然断开
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
					return
				}
			}
		})

		upstream.Handle("POST", CodexResponsesPath, func(w http.ResponseWriter, r *http.Request) {
			codexSubmits.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `data: {"type":"response.created","response":{"id":"resp-half-open"}}`+"\n\n")
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
					return
				}
			}
		})

		plugin := Plugin{Transport: goTr, BaseURL: upstream.BaseURL()}

		_, webErr := plugin.Generate(context.Background(), channels.ImageRequest{AccessToken: "tok", Model: "gpt-image-2", Prompt: "cat"})
		webPE := requireProviderError(t, webErr)
		if !webPE.UncertainAcceptance || !errors.Is(webErr, media.ErrUncertainUpstreamAcceptance) {
			t.Fatalf("expected UncertainAcceptance=true on Web mid-stream disconnect, got %+v", webPE)
		}
		if webPE.UpstreamID != "conv-half-open" {
			t.Fatalf("expected preserved UpstreamID conv-half-open, got %q", webPE.UpstreamID)
		}
		if webSubmits.Load() != 1 {
			t.Fatalf("must NOT auto-retry uncertain Web submission, submits=%d", webSubmits.Load())
		}

		_, codexErr := plugin.Generate(context.Background(), channels.ImageRequest{AccessToken: "tok", Model: "codex-gpt-image-2", Prompt: "cat"})
		codexPE := requireProviderError(t, codexErr)
		if !codexPE.UncertainAcceptance || !errors.Is(codexErr, media.ErrUncertainUpstreamAcceptance) {
			t.Fatalf("expected UncertainAcceptance=true on Codex mid-stream disconnect, got %+v", codexPE)
		}
		if codexPE.UpstreamID != "resp-half-open" {
			t.Fatalf("expected preserved UpstreamID resp-half-open, got %q", codexPE.UpstreamID)
		}
		if codexSubmits.Load() != 1 {
			t.Fatalf("must NOT auto-retry uncertain Codex submission, submits=%d", codexSubmits.Load())
		}
	})
}

// TestMeQuotaProbeAndRefresherViaProxyAndSecretRedaction 验证 QuotaProbe 三态（正数/已知零/未知）及续期全程走代理且零凭据泄露。
func TestMeQuotaProbeAndRefresherViaProxyAndSecretRedaction(t *testing.T) {
	t.Parallel()
	goTr := transport.NewGoTransport()
	defer goTr.Close()

	upstream := testkit.NewMockUpstream(t)
	proxySecret := "probe-proxy-pass-6677"
	proxySrv := testkit.NewMockProxy(t, "probe-user", proxySecret)

	var mode atomic.Int32
	secretToken := "eyJhbGciOiJub25lIn0.eyJ1c2VyX2lkIjoidS0xIn0.secret_sig_9988"
	secretRefresh := "rt_live_secret_token_5544"

	upstream.Handle("GET", UserInfoPath, func(w http.ResponseWriter, r *http.Request) {
		if mode.Load() == 4 {
			w.WriteHeader(http.StatusUnauthorized)
			// 故意在上游错误响应中回显 token，验证客户端错误绝不泄露敏感凭据
			_, _ = w.Write([]byte(`{"error":"invalid token ` + secretToken + `"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"user-1","email":"u1@example.com"}`))
	})

	upstream.Handle("POST", ConversationInitPath, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch mode.Load() {
		case 1: // 已知正数余额
			_, _ = w.Write([]byte(`{"limits_progress":[{"feature_name":"image_gen","remaining":15,"reset_after":"2026-12-23T00:00:00Z"}]}`))
		case 2: // 已知零值
			_, _ = w.Write([]byte(`{"limits_progress":[{"feature_name":"image_gen","remaining":0,"reset_after":"2026-12-23T01:00:00Z"}]}`))
		case 3: // 额度未知
			_, _ = w.Write([]byte(`{"limits_progress":[{"feature_name":"other_feature","remaining":10}]}`))
		}
	})

	upstream.Handle("POST", "/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(transport.JSONBody(map[string]any{
			"access_token":  "new-access-tok",
			"refresh_token": "new-refresh-tok",
			"expires_in":    3600,
		}))
	})

	plugin := Plugin{
		Transport:     goTr,
		BaseURL:       upstream.BaseURL(),
		OAuthTokenURL: upstream.BaseURL() + "/oauth/token",
	}
	probe := plugin.MeProbe()
	account := map[string]any{
		"access_token":  secretToken,
		"refresh_token": secretRefresh,
		"proxy":         proxySrv.ProxyURL(),
		"require_proxy": true,
	}

	// 1. 已知正数余额
	mode.Store(1)
	res1, err := probe.Probe(context.Background(), account)
	if err != nil || res1.Outcome != channels.ProbeOK || res1.Quota == nil || *res1.Quota != 15 || res1.ImageQuotaUnknown == nil || *res1.ImageQuotaUnknown {
		t.Fatalf("known positive quota mismatch: res=%+v err=%v", res1, err)
	}

	// 2. 已知零值
	mode.Store(2)
	res2, err := probe.Probe(context.Background(), account)
	if err != nil || res2.Outcome != channels.ProbeExhausted || res2.Quota == nil || *res2.Quota != 0 || res2.ImageQuotaUnknown == nil || *res2.ImageQuotaUnknown {
		t.Fatalf("known zero quota mismatch: res=%+v err=%v", res2, err)
	}

	// 3. 未知额度
	mode.Store(3)
	res3, err := probe.Probe(context.Background(), account)
	if err != nil || res3.Outcome != channels.ProbeOK || res3.ImageQuotaUnknown == nil || !*res3.ImageQuotaUnknown {
		t.Fatalf("unknown quota mismatch: res=%+v err=%v", res3, err)
	}

	// 4. 鉴权失败 + 脱敏校验
	mode.Store(4)
	res4, err4 := probe.Probe(context.Background(), account)
	if err4 == nil || res4.Outcome != channels.ProbeInvalid {
		t.Fatalf("expected ProbeInvalid on 401, got res=%+v err=%v", res4, err4)
	}
	testkit.AssertNoSecrets(t, "MeQuotaProbe 401 error", err4.Error(), secretToken, secretRefresh, proxySecret)

	// 5. OAuth Refresh 经由代理成功
	refRes, refErr := plugin.Refresher().Refresh(context.Background(), account)
	if refErr != nil || refRes.AccessToken != "new-access-tok" {
		t.Fatalf("Refresher via proxy failed: res=%+v err=%v", refRes, refErr)
	}

	// 3 次完整探活(6 hits) + 1 次 401 me(1 hit) + 1 次 OAuth refresh(1 hit) = 8 次全部经由代理且鉴权通过
	recs := proxySrv.Records()
	if len(recs) != 8 {
		t.Fatalf("expected 8 proxy hits across probe & refresh, got %d", len(recs))
	}
	for i, r := range recs {
		if !r.HasProxyAuth || !r.AuthAccepted {
			t.Fatalf("proxy record[%d] missing or failed auth: %+v", i, r)
		}
	}
}

func assertServiceError(tb testing.TB, err error, wantStatus int, wantCode string) {
	tb.Helper()
	if err == nil {
		tb.Fatalf("expected *media.ServiceError(%d, %s), got nil", wantStatus, wantCode)
	}
	var se *media.ServiceError
	if !errors.As(err, &se) {
		tb.Fatalf("expected *media.ServiceError, got %T: %v", err, err)
	}
	if se.HTTPStatus != wantStatus || se.Code != wantCode {
		tb.Fatalf("ServiceError = (%d, %s, %q), want (%d, %s)", se.HTTPStatus, se.Code, se.Message, wantStatus, wantCode)
	}
}

func requireProviderError(tb testing.TB, err error) *media.ProviderError {
	tb.Helper()
	if err == nil {
		tb.Fatalf("expected *media.ProviderError, got nil")
	}
	var pe *media.ProviderError
	if !errors.As(err, &pe) {
		tb.Fatalf("expected *media.ProviderError, got %T: %v", err, err)
	}
	return pe
}

// TestP9_WebDownload401ReturnsRecoverableAuthErrorAndRecoversWithoutResubmit
// 验证 Web 生图 POST 成功拿到资产 ID 后，取图元数据返回 401 时：
//   - 返回 *AssetDownloadAuthError（Accepted=true 且携带资产 ID）；
//   - 调用 DownloadRecoveredAssets 使用新 token 恢复拉取元数据与图片字节；
//   - 全程生成 POST 次数严格等于 1，元数据 GET 次数等于 2。
func TestP9_WebDownload401ReturnsRecoverableAuthErrorAndRecoversWithoutResubmit(t *testing.T) {
	t.Parallel()
	goTr := transport.NewGoTransport()
	defer goTr.Close()

	upstream := testkit.NewMockUpstream(t)
	expectedPNG := makeSolidPNG(t, 8, 8, color.NRGBA{R: 40, G: 210, B: 130, A: 255})
	oldToken := "tok_web_expiring_p9"
	freshToken := "tok_web_refreshed_p9"
	assetID := "file_00000000aaaa1111bbbb2222"

	var convPosts atomic.Int32
	var metaGets atomic.Int32
	var blobGets atomic.Int32

	upstream.Handle("POST", ImageConversationPath, func(w http.ResponseWriter, r *http.Request) {
		convPosts.Add(1)
		writeSSEFrames(w,
			mustJSON(map[string]any{
				"conversation_id": "conv-p9-dl401",
				"message": map[string]any{
					"author":   map[string]any{"role": "tool"},
					"metadata": map[string]any{"async_task_type": "image_gen"},
					"content": map[string]any{
						"content_type": "multimodal_text",
						"parts": []any{
							map[string]any{"content_type": "image_asset_pointer", "asset_pointer": "sediment://" + assetID},
						},
					},
				},
			}),
			"[DONE]",
		)
	})
	upstream.SetFallback(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, FilesDownloadMetaPath):
			metaGets.Add(1)
			if r.Header.Get("Authorization") != "Bearer "+freshToken {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"detail":"token expired during asset metadata fetch"}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(transport.JSONBody(map[string]any{
				"download_url": upstream.BaseURL() + "/signed-p9/" + assetID,
			}))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/signed-p9/"):
			blobGets.Add(1)
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(expectedPNG)
		default:
			http.NotFound(w, r)
		}
	})

	plugin := Plugin{
		Transport:    goTr,
		Requirements: StaticRequirements{},
		BaseURL:      upstream.BaseURL(),
	}

	_, err := plugin.Generate(context.Background(), channels.ImageRequest{
		AccessToken: oldToken,
		LineID:      LineWeb,
		Model:       "gpt-image-2",
		Prompt:      "draw a sunset",
		N:           1,
	})
	var dlAuthErr *AssetDownloadAuthError
	if !errors.As(err, &dlAuthErr) || dlAuthErr == nil {
		t.Fatalf("expected *AssetDownloadAuthError, got %T: %v", err, err)
	}
	if !dlAuthErr.Accepted || len(dlAuthErr.PendingAssets) != 1 || dlAuthErr.PendingAssets[0].AssetID != assetID {
		t.Fatalf("unexpected AssetDownloadAuthError payload: %+v", dlAuthErr)
	}

	recovered, recErr := plugin.DownloadRecoveredAssets(context.Background(), channels.ImageRequest{
		AccessToken: freshToken,
		LineID:      LineWeb,
		Model:       "gpt-image-2",
		N:           1,
	}, dlAuthErr)
	if recErr != nil {
		t.Fatalf("DownloadRecoveredAssets failed: %v", recErr)
	}
	if !bytes.Equal(recovered.Bytes, expectedPNG) {
		t.Fatalf("recovered PNG bytes mismatch")
	}
	if convPosts.Load() != 1 || metaGets.Load() != 2 || blobGets.Load() != 1 {
		t.Fatalf("unexpected call counts: convPosts=%d (want 1) metaGets=%d (want 2) blobGets=%d (want 1)",
			convPosts.Load(), metaGets.Load(), blobGets.Load())
	}
}

// TestP9_CodexLargeOver4MiBPNGAndRetryAfter600 验证 chatgpt 层支持 >4 MiB 的合法 PNG 校验并完整保留 600s Retry-After。
func TestP9_CodexLargeOver4MiBPNGAndRetryAfter600(t *testing.T) {
	t.Parallel()

	// 1. 构造 > 4.2 MiB 的合法 PNG（带无压缩或大尺寸随机纹理，但尺寸远低于 8192 与 36M 像素上限）
	w, h := 1400, 1100
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	var state uint32 = 0x12345678
	for i := 0; i < len(img.Pix); i += 4 {
		state ^= state << 13
		state ^= state >> 17
		state ^= state << 5
		img.Pix[i] = byte(state)
		img.Pix[i+1] = byte(state >> 8)
		img.Pix[i+2] = byte(state >> 16)
		img.Pix[i+3] = 255
	}
	var pngBuf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.NoCompression}
	if err := enc.Encode(&pngBuf, img); err != nil {
		t.Fatalf("encode large png: %v", err)
	}
	largePNG := pngBuf.Bytes()
	if len(largePNG) <= 4<<20 {
		t.Fatalf("expected > 4 MiB test PNG, got %d bytes", len(largePNG))
	}

	b64Large := base64.StdEncoding.EncodeToString(largePNG)
	ssePayload := "data: " + mustJSON(map[string]any{
		"type": "response.completed",
		"response": map[string]any{
			"id": "resp-p9-large-png",
			"output": []any{
				map[string]any{
					"type":   "image_generation_call",
					"id":     "img-large-1",
					"result": b64Large,
				},
			},
		},
	}) + "\n\ndata: [DONE]\n\n"

	fakeTr := transport.RoundTripFunc(func(ctx context.Context, req transport.Request) (transport.Response, error) {
		return transport.Response{
			Status: http.StatusOK,
			Body:   []byte(ssePayload),
		}, nil
	})
	plugin := Plugin{Transport: fakeTr, BaseURL: "https://chatgpt.test"}
	res, err := plugin.Generate(context.Background(), channels.ImageRequest{
		AccessToken: "tok-codex-large",
		LineID:      LineCodex,
		Model:       "codex-gpt-image-2",
		Prompt:      "4.2MB large png test",
		N:           1,
	})
	if err != nil {
		t.Fatalf("Codex >4MiB PNG failed in chatgpt layer: %v", err)
	}
	if len(res.Bytes) != len(largePNG) {
		t.Fatalf("Codex large PNG length = %d, want %d", len(res.Bytes), len(largePNG))
	}

	// 2. 验证 429 响应头 Retry-After: 600（含流式 *transport.StatusError 路径）精确透传为 600s
	pe := classifyStageHTTPError(
		media.StageSubmit,
		http.StatusTooManyRequests,
		map[string]string{"Retry-After": "600"},
		`{"error":{"message":"slow down"}}`,
		"",
		time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC),
	)
	if pe.FeedbackKind != policy.FeedbackRateLimited || pe.RetryAfter != 600*time.Second {
		t.Fatalf("expected RateLimited with 600s RetryAfter, got kind=%s retryAfter=%v", pe.FeedbackKind, pe.RetryAfter)
	}

	// 3. 验证经由真实 GoTransport.Stream 收到 HTTP 429 + Retry-After: 600 时完整透传 600s
	goTr := transport.NewGoTransport()
	defer goTr.Close()
	up429 := testkit.NewMockUpstream(t)
	up429.Handle("POST", CodexResponsesPath, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "600")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"too many requests"}}`))
	})
	plugin429 := Plugin{Transport: goTr, BaseURL: up429.BaseURL()}
	_, err429 := plugin429.Generate(context.Background(), channels.ImageRequest{
		AccessToken: "tok-codex-429",
		LineID:      LineCodex,
		Model:       "codex-gpt-image-2",
		Prompt:      "stream 429 retry-after 600",
		N:           1,
	})
	pe429 := requireProviderError(t, err429)
	if pe429.FeedbackKind != policy.FeedbackRateLimited || pe429.RetryAfter != 600*time.Second {
		t.Fatalf("GoTransport stream 429 Retry-After lost: kind=%s retryAfter=%v", pe429.FeedbackKind, pe429.RetryAfter)
	}
}

// TestConfigurableImageModelsAndCustomRouting 验证自定义 ImageModelName / WebUpstreamModel /
// CodexModel / CodexImageModel / CodexTimeout 配置时，Web 与 Codex 两条线均可正确映射并执行，
// 且未知模型与已删/其他渠道模型仍严格返回 400 unknown_model。
func TestConfigurableImageModelsAndCustomRouting(t *testing.T) {
	t.Parallel()
	samplePNG := makeSolidPNG(t, 6, 6, color.NRGBA{R: 30, G: 160, B: 220, A: 255})
	sampleB64 := base64.StdEncoding.EncodeToString(samplePNG)

	var (
		mu             sync.Mutex
		lastWebModel   string
		lastCodexTop   string
		lastCodexTool  string
		lastCodexTO    time.Duration
		outboundCounts int
	)

	fakeTr := transport.RoundTripFunc(func(ctx context.Context, req transport.Request) (transport.Response, error) {
		mu.Lock()
		outboundCounts++
		mu.Unlock()

		switch {
		case strings.HasSuffix(req.URL, ImageConversationPath):
			var body map[string]any
			_ = json.Unmarshal(req.Body, &body)
			mu.Lock()
			lastWebModel = asString(body["model"])
			mu.Unlock()
			sse := "data: " + mustJSON(map[string]any{
				"conversation_id": "conv-custom-web",
				"message": map[string]any{
					"author":   map[string]any{"role": "tool"},
					"metadata": map[string]any{"async_task_type": "image_gen"},
					"content": map[string]any{
						"content_type": "multimodal_text",
						"parts": []any{
							map[string]any{"content_type": "image_asset_pointer", "asset_pointer": "sediment://file_custom_web_1"},
						},
					},
				},
			}) + "\n\ndata: [DONE]\n\n"
			return transport.Response{Status: http.StatusOK, Body: []byte(sse)}, nil

		case strings.Contains(req.URL, FilesDownloadMetaPath):
			return transport.Response{Status: http.StatusOK, Body: samplePNG}, nil

		case strings.HasSuffix(req.URL, CodexResponsesPath):
			var body map[string]any
			_ = json.Unmarshal(req.Body, &body)
			tools, _ := body["tools"].([]any)
			tool0, _ := tools[0].(map[string]any)
			mu.Lock()
			lastCodexTop = asString(body["model"])
			lastCodexTool = asString(tool0["model"])
			lastCodexTO = req.Timeout
			mu.Unlock()
			sse := "data: " + mustJSON(map[string]any{
				"type": "response.completed",
				"response": map[string]any{
					"id": "resp-custom-codex",
					"output": []any{
						map[string]any{
							"type":   "image_generation_call",
							"id":     "img-custom-1",
							"result": sampleB64,
						},
					},
				},
			}) + "\n\ndata: [DONE]\n\n"
			return transport.Response{Status: http.StatusOK, Body: []byte(sse)}, nil

		default:
			return transport.Response{Status: http.StatusNotFound, Body: []byte(`{"error":"not found"}`)}, nil
		}
	})

	plugin := Plugin{
		Transport:        fakeTr,
		Requirements:     StaticRequirements{},
		BaseURL:          "https://chatgpt.test",
		ImageModelName:   "gpt-image-3",
		WebUpstreamModel: "auto",
		CodexModel:       "gpt-6-luna",
		CodexImageModel:  "gpt-image-2.6",
		CodexTimeout:     900 * time.Second,
	}

	// 1. Web 线路接受自定义对外模型名 gpt-image-3，并映射上游模型为 auto
	webRes, err := plugin.Generate(context.Background(), channels.ImageRequest{
		AccessToken: "tok-web-custom",
		LineID:      LineWeb,
		Model:       "gpt-image-3",
		Prompt:      "custom model on web line",
		N:           1,
	})
	if err != nil {
		t.Fatalf("custom model Web Generate failed: %v", err)
	}
	if webRes.LineID != LineWeb || webRes.Model != "gpt-image-3" || !bytes.Equal(webRes.Bytes, samplePNG) {
		t.Fatalf("unexpected web result: line=%q model=%q bytes=%d", webRes.LineID, webRes.Model, len(webRes.Bytes))
	}
	mu.Lock()
	if lastWebModel != "auto" {
		t.Fatalf("web upstream model = %q, want auto", lastWebModel)
	}
	mu.Unlock()

	// 2. Codex 线路同样接受同一对外模型名 gpt-image-3，映射顶层 gpt-6-luna、工具 gpt-image-2.6 与自定义超时 900s
	codexRes, err := plugin.Generate(context.Background(), channels.ImageRequest{
		AccessToken: "tok-codex-custom",
		LineID:      LineCodex,
		Model:       "gpt-image-3",
		Prompt:      "custom model on codex line",
		N:           1,
	})
	if err != nil {
		t.Fatalf("custom model Codex Generate failed: %v", err)
	}
	if codexRes.LineID != LineCodex || codexRes.Model != "gpt-image-3" || !bytes.Equal(codexRes.Bytes, samplePNG) {
		t.Fatalf("unexpected codex result: line=%q model=%q bytes=%d", codexRes.LineID, codexRes.Model, len(codexRes.Bytes))
	}
	mu.Lock()
	if lastCodexTop != "gpt-6-luna" || lastCodexTool != "gpt-image-2.6" || lastCodexTO != 900*time.Second {
		t.Fatalf("codex mapping mismatch: top=%q tool=%q timeout=%v", lastCodexTop, lastCodexTool, lastCodexTO)
	}
	mu.Unlock()

	// 3. 验证全自定义非默认上游参数及默认 1200s Codex 超时回落
	customUpstreamPlugin := Plugin{
		Transport:        fakeTr,
		Requirements:     StaticRequirements{},
		BaseURL:          "https://chatgpt.test",
		ImageModelName:   "gpt-image-3",
		WebUpstreamModel: "gpt-5-image-upstream",
		CodexModel:       "gpt-6-custom-codex",
		CodexImageModel:  "gpt-image-custom-tool",
	}
	if _, err := customUpstreamPlugin.Generate(context.Background(), channels.ImageRequest{
		AccessToken: "tok-web-custom-2",
		LineID:      LineWeb,
		Model:       "gpt-image-3",
		Prompt:      "custom web upstream",
	}); err != nil {
		t.Fatalf("custom web upstream failed: %v", err)
	}
	if _, err := customUpstreamPlugin.Generate(context.Background(), channels.ImageRequest{
		AccessToken: "tok-codex-custom-2",
		LineID:      LineCodex,
		Model:       "gpt-image-3",
		Prompt:      "custom codex upstream",
	}); err != nil {
		t.Fatalf("custom codex upstream failed: %v", err)
	}
	mu.Lock()
	if lastWebModel != "gpt-5-image-upstream" {
		t.Fatalf("custom web upstream model = %q, want gpt-5-image-upstream", lastWebModel)
	}
	if lastCodexTop != "gpt-6-custom-codex" || lastCodexTool != "gpt-image-custom-tool" {
		t.Fatalf("custom codex upstream mismatch: top=%q tool=%q", lastCodexTop, lastCodexTool)
	}
	if lastCodexTO != time.Duration(DefaultCodexTimeoutSeconds)*time.Second {
		t.Fatalf("default codex timeout = %v, want %ds", lastCodexTO, DefaultCodexTimeoutSeconds)
	}
	beforeInvalid := outboundCounts
	mu.Unlock()

	// 4. 未知模型与已删四渠道 / 其他渠道前缀仍严格返回 400 unknown_model 且 0 出站
	for _, invalidModel := range []string{
		"gpt-image-999",
		"firefly-gpt-image-2",
		"gptimage2-pro",
		"elss-image-1",
		"tokshub-image-1",
		"vivify-gpt-image-2",
		"igly-pro",
	} {
		_, err := plugin.Generate(context.Background(), channels.ImageRequest{
			AccessToken: "tok-invalid",
			LineID:      "auto",
			Model:       invalidModel,
			Prompt:      "reject me",
		})
		assertServiceError(t, err, http.StatusBadRequest, media.ErrCodeUnknownModel)
	}
	mu.Lock()
	if outboundCounts != beforeInvalid {
		t.Fatalf("invalid models triggered %d unexpected outbound request(s)", outboundCounts-beforeInvalid)
	}
	mu.Unlock()
}

// TestAutoLineRoutingByCodexJWTAndAccountHints 验证 LineID="auto"（及 ""）时，
// 携带 Codex JWT client_id / is_codex / source_type="codex" 的账号自动分流至 Codex 线路，
// 普通账号自动分流至 Web 线路。
func TestAutoLineRoutingByCodexJWTAndAccountHints(t *testing.T) {
	t.Parallel()
	samplePNG := makeSolidPNG(t, 4, 4, color.NRGBA{R: 120, G: 80, B: 200, A: 255})
	sampleB64 := base64.StdEncoding.EncodeToString(samplePNG)

	var (
		mu       sync.Mutex
		hitPaths []string
	)

	fakeTr := transport.RoundTripFunc(func(ctx context.Context, req transport.Request) (transport.Response, error) {
		mu.Lock()
		hitPaths = append(hitPaths, req.URL)
		mu.Unlock()

		switch {
		case strings.HasSuffix(req.URL, ImageConversationPath):
			sse := "data: " + mustJSON(map[string]any{
				"conversation_id": "conv-auto-web",
				"message": map[string]any{
					"author":   map[string]any{"role": "tool"},
					"metadata": map[string]any{"async_task_type": "image_gen"},
					"content": map[string]any{
						"content_type": "multimodal_text",
						"parts": []any{
							map[string]any{"content_type": "image_asset_pointer", "asset_pointer": "sediment://file_auto_web_1"},
						},
					},
				},
			}) + "\n\ndata: [DONE]\n\n"
			return transport.Response{Status: http.StatusOK, Body: []byte(sse)}, nil

		case strings.Contains(req.URL, FilesDownloadMetaPath):
			return transport.Response{Status: http.StatusOK, Body: samplePNG}, nil

		case strings.HasSuffix(req.URL, CodexResponsesPath):
			sse := "data: " + mustJSON(map[string]any{
				"type": "response.completed",
				"response": map[string]any{
					"id": "resp-auto-codex",
					"output": []any{
						map[string]any{
							"type":   "image_generation_call",
							"id":     "img-auto-1",
							"result": sampleB64,
						},
					},
				},
			}) + "\n\ndata: [DONE]\n\n"
			return transport.Response{Status: http.StatusOK, Body: []byte(sse)}, nil

		default:
			return transport.Response{Status: http.StatusNotFound, Body: []byte(`{"error":"not found"}`)}, nil
		}
	})

	plugin := Plugin{
		Transport:    fakeTr,
		Requirements: StaticRequirements{},
		BaseURL:      "https://chatgpt.test",
	}

	codexJWT := fakeJWT(map[string]any{"client_id": CodexOAuthClientID, "user_id": "user-codex-auto"})
	webJWT := fakeJWT(map[string]any{"client_id": OAuthClientID, "user_id": "user-web-auto"})

	cases := []struct {
		name         string
		lineID       string
		token        string
		account      map[string]any
		wantLine     string
		wantEndpoint string
	}{
		{
			name:         "auto_codex_jwt_with_default_web_source_type",
			lineID:       "auto",
			token:        codexJWT,
			account:      map[string]any{"source_type": "web"},
			wantLine:     LineCodex,
			wantEndpoint: CodexResponsesPath,
		},
		{
			name:         "auto_normal_web_jwt",
			lineID:       "auto",
			token:        webJWT,
			account:      map[string]any{"source_type": "web"},
			wantLine:     LineWeb,
			wantEndpoint: ImageConversationPath,
		},
		{
			name:         "auto_is_codex_flag",
			lineID:       "auto",
			token:        "opaque-codex-token",
			account:      map[string]any{"is_codex": true},
			wantLine:     LineCodex,
			wantEndpoint: CodexResponsesPath,
		},
		{
			name:         "auto_source_type_codex",
			lineID:       "auto",
			token:        "opaque-codex-token-2",
			account:      map[string]any{"source_type": "codex"},
			wantLine:     LineCodex,
			wantEndpoint: CodexResponsesPath,
		},
		{
			name:         "empty_line_codex_jwt_nil_account",
			lineID:       "",
			token:        codexJWT,
			account:      nil,
			wantLine:     LineCodex,
			wantEndpoint: CodexResponsesPath,
		},
		{
			name:         "empty_line_normal_token_nil_account",
			lineID:       "",
			token:        "plain-web-token",
			account:      nil,
			wantLine:     LineWeb,
			wantEndpoint: ImageConversationPath,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			startIdx := len(hitPaths)
			mu.Unlock()

			res, err := plugin.Generate(context.Background(), channels.ImageRequest{
				AccessToken: tc.token,
				LineID:      tc.lineID,
				Account:     tc.account,
				Model:       DefaultImageModelName,
				Prompt:      "auto line routing check",
				N:           1,
			})
			if err != nil {
				t.Fatalf("Generate(%s) failed: %v", tc.name, err)
			}
			if res.LineID != tc.wantLine || res.Model != DefaultImageModelName {
				t.Fatalf("result line=%q model=%q, want line=%q model=%q", res.LineID, res.Model, tc.wantLine, DefaultImageModelName)
			}
			if !bytes.Equal(res.Bytes, samplePNG) {
				t.Fatalf("unexpected PNG bytes for %s", tc.name)
			}

			mu.Lock()
			recent := append([]string(nil), hitPaths[startIdx:]...)
			mu.Unlock()
			matched := false
			for _, u := range recent {
				if strings.HasSuffix(u, tc.wantEndpoint) {
					matched = true
					break
				}
			}
			if !matched {
				t.Fatalf("expected endpoint %s in hits %v", tc.wantEndpoint, recent)
			}
		})
	}

	// 验证 source_type="codex" 未显式固定 line="codex" 时允许走 Web 线路；显式 line="codex" 仍严格 403 拒绝走 Web。
	webFromCodexSrc, err := plugin.Generate(context.Background(), channels.ImageRequest{
		AccessToken: "opaque-codex-compat-web",
		LineID:      LineWeb,
		Account:     map[string]any{"source_type": "codex"},
		Model:       DefaultImageModelName,
		Prompt:      "codex source_type compatible with web",
		N:           1,
	})
	if err != nil || webFromCodexSrc.LineID != LineWeb {
		t.Fatalf("source_type=codex without explicit line should succeed on web line, got res=%+v err=%v", webFromCodexSrc, err)
	}

	_, pinnedErr := plugin.Generate(context.Background(), channels.ImageRequest{
		AccessToken: "opaque-codex-pinned",
		LineID:      LineWeb,
		Account:     map[string]any{"source_type": "codex", "line": "codex"},
		Model:       DefaultImageModelName,
		Prompt:      "explicit line=codex forbidden on web",
		N:           1,
	})
	assertServiceError(t, pinnedErr, http.StatusForbidden, media.ErrCodePermissionDenied)
}

// TestPersonalJWTWorkspaceHeaderGuardAndCustomModelRouting 验证 Major #1 与 Minor #2：
//  1. 个人 free/plus/pro JWT 即使携带 auth.chatgpt_account_id，经 SnapshotFromRaw -> ProviderView -> Client 发出请求时绝不携带 ChatGPT-Account-ID 头，
//     而 team JWT 正常提取并发送 ChatGPT-Account-ID 请求头；
//  2. Client.conversationURL 识别自定义 ImageModelName；
//  3. 自定义 ImageModelName 以 "codex-" 开头且 rawLine=="auto" 时，按账号能力而非强判前缀分流。
func TestPersonalJWTWorkspaceHeaderGuardAndCustomModelRouting(t *testing.T) {
	t.Parallel()
	samplePNG := makeSolidPNG(t, 4, 4, color.NRGBA{R: 30, G: 190, B: 110, A: 255})
	sampleB64 := base64.StdEncoding.EncodeToString(samplePNG)

	var (
		mu              sync.Mutex
		capturedHeaders []http.Header
	)
	fakeTr := transport.RoundTripFunc(func(ctx context.Context, req transport.Request) (transport.Response, error) {
		hdr := make(http.Header, len(req.Headers))
		for k, v := range req.Headers {
			hdr.Set(k, v)
		}
		if strings.HasSuffix(req.URL, CodexResponsesPath) {
			mu.Lock()
			capturedHeaders = append(capturedHeaders, hdr)
			mu.Unlock()
			sse := "data: " + mustJSON(map[string]any{
				"type": "response.completed",
				"response": map[string]any{
					"id": "resp-ws-guard",
					"output": []any{
						map[string]any{"type": "image_generation_call", "id": "img-ws-1", "result": sampleB64},
					},
				},
			}) + "\n\ndata: [DONE]\n\n"
			return transport.Response{Status: http.StatusOK, Body: []byte(sse)}, nil
		}
		return transport.Response{Status: http.StatusNotFound, Body: []byte(`{"error":"not found"}`)}, nil
	})

	plugin := Plugin{
		Transport:    fakeTr,
		Requirements: StaticRequirements{},
		BaseURL:      "https://chatgpt.test",
	}

	// 1. 个人 plus JWT（携带 auth.chatgpt_account_id）绝不发送 ChatGPT-Account-ID 请求头
	plusJWT := fakeJWT(map[string]any{
		"client_id": CodexOAuthClientID,
		"https://api.openai.com/auth": map[string]any{
			"user_id":            "user-plus-personal-1",
			"chatgpt_plan_type":  "plus",
			"chatgpt_account_id": "acct-personal-should-not-send",
		},
	})
	plusSnap, ok := accounts.SnapshotFromRaw(map[string]any{
		"access_token": plusJWT,
		"source_type":  "web",
	})
	if !ok {
		t.Fatal("SnapshotFromRaw(plusJWT) failed")
	}
	if _, err := plugin.Generate(context.Background(), channels.ImageRequest{
		AccessToken: plusSnap.AccessToken,
		Account:     plusSnap.ProviderView(),
		LineID:      "auto",
		Model:       DefaultImageModelName,
		Prompt:      "personal plus must not send workspace header",
	}); err != nil {
		t.Fatalf("plus Generate failed: %v", err)
	}

	// 2. Team 工作区 JWT 正常提取并发送 ChatGPT-Account-ID 请求头
	teamJWT := fakeJWT(map[string]any{
		"client_id": CodexOAuthClientID,
		"https://api.openai.com/auth": map[string]any{
			"user_id":            "user-team-member-1",
			"chatgpt_plan_type":  "team",
			"chatgpt_account_id": "ws-team-should-send",
		},
	})
	teamSnap, ok := accounts.SnapshotFromRaw(map[string]any{
		"access_token": teamJWT,
		"source_type":  "web",
	})
	if !ok {
		t.Fatal("SnapshotFromRaw(teamJWT) failed")
	}
	if _, err := plugin.Generate(context.Background(), channels.ImageRequest{
		AccessToken: teamSnap.AccessToken,
		Account:     teamSnap.ProviderView(),
		LineID:      "auto",
		Model:       DefaultImageModelName,
		Prompt:      "team workspace must send workspace header",
	}); err != nil {
		t.Fatalf("team Generate failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(capturedHeaders) != 2 {
		t.Fatalf("expected 2 codex requests, got %d", len(capturedHeaders))
	}
	if got := capturedHeaders[0].Get("ChatGPT-Account-ID"); got != "" {
		t.Fatalf("personal plus JWT must NOT send ChatGPT-Account-ID header, got %q", got)
	}
	if got := capturedHeaders[1].Get("ChatGPT-Account-ID"); got != "ws-team-should-send" {
		t.Fatalf("team JWT must send ChatGPT-Account-ID=%q, got %q", "ws-team-should-send", got)
	}

	// 3. Minor #2：Client.conversationURL 识别自定义 ImageModelName
	customClient := Client{
		BaseURL:        "https://chatgpt.test",
		ImageModelName: "codex-custom-studio",
	}
	if gotURL := customClient.conversationURL(channels.ChatRequest{Model: "codex-custom-studio"}); gotURL != "https://chatgpt.test"+ImageConversationPath {
		t.Fatalf("conversationURL(custom image model) = %q, want %q", gotURL, "https://chatgpt.test"+ImageConversationPath)
	}
	if gotURL := customClient.conversationURL(channels.ChatRequest{Model: "gpt-5"}); gotURL != "https://chatgpt.test"+TextConversationPath {
		t.Fatalf("conversationURL(text model) = %q, want %q", gotURL, "https://chatgpt.test"+TextConversationPath)
	}

	// 4. Minor #2：自定义对外模型名以 "codex-" 开头且 rawLine=="auto" 时，按账号能力分流而非强判前缀
	webLine, webModel, err := customClient.resolveImageLineAndModel("auto", "codex-custom-studio", map[string]any{"source_type": "web"}, "plain-web-tok")
	if err != nil || webLine != LineWeb || webModel != "codex-custom-studio" {
		t.Fatalf("custom codex-* model with web account expected LineWeb, got line=%q model=%q err=%v", webLine, webModel, err)
	}
	codexLine, codexModel, err := customClient.resolveImageLineAndModel("auto", "codex-custom-studio", map[string]any{"source_type": "web", "is_codex": true}, "plain-codex-tok")
	if err != nil || codexLine != LineCodex || codexModel != "codex-custom-studio" {
		t.Fatalf("custom codex-* model with codex account expected LineCodex, got line=%q model=%q err=%v", codexLine, codexModel, err)
	}
}

func TestC04_NIT1_PrematureSSEEOFEmitsStreamFailedReason(t *testing.T) {
	t.Parallel()

	type subStageCall struct {
		subStage string
		status   string
		reason   string
	}

	t.Run("web_premature_eof", func(t *testing.T) {
		t.Parallel()
		// 返回一段非终态 SSE 后立即 EOF（缺少 [DONE]）。
		sse := "data: " + mustJSON(map[string]any{
			"conversation_id": "conv-web-eof",
			"message": map[string]any{
				"author":  map[string]any{"role": "assistant"},
				"content": map[string]any{"content_type": "text", "parts": []any{"generating..."}},
			},
		}) + "\n\n"
		fakeTr := transport.RoundTripFunc(func(_ context.Context, _ transport.Request) (transport.Response, error) {
			return transport.Response{Status: http.StatusOK, Body: []byte(sse)}, nil
		})
		var recorded []subStageCall
		plugin := Plugin{Transport: fakeTr, Requirements: StaticRequirements{}, BaseURL: "https://chatgpt.test"}
		_, err := plugin.Generate(context.Background(), channels.ImageRequest{
			AccessToken: "tok-web-eof",
			LineID:      LineWeb,
			Model:       DefaultImageModelName,
			Prompt:      "draw a star",
			N:           1,
			OnSubStage: func(subStage, status, reason string) {
				recorded = append(recorded, subStageCall{subStage: subStage, status: status, reason: reason})
			},
		})
		var pe *media.ProviderError
		if !errors.As(err, &pe) || pe.Code != media.ErrCodeVerificationPending || !pe.UncertainAcceptance {
			t.Fatalf("web premature EOF expected verification_pending, got %v", err)
		}
		foundFailed := false
		for _, ev := range recorded {
			if ev.subStage == observability.SubStageStream && ev.status == observability.StageStatusOK {
				t.Fatalf("web premature EOF must NOT emit stream=ok: %+v", recorded)
			}
			if ev.subStage == observability.SubStageStream && ev.status == observability.StageStatusFailed && ev.reason == "premature_eof" {
				foundFailed = true
			}
		}
		if !foundFailed {
			t.Fatalf("web premature EOF missing stream=failed(premature_eof): %+v", recorded)
		}
	})

	t.Run("codex_premature_eof", func(t *testing.T) {
		t.Parallel()
		// 返回 response.created 后立即 EOF（缺少 response.completed / [DONE]）。
		sse := "data: " + mustJSON(map[string]any{
			"type":     "response.created",
			"response": map[string]any{"id": "resp-codex-eof"},
		}) + "\n\n"
		fakeTr := transport.RoundTripFunc(func(_ context.Context, _ transport.Request) (transport.Response, error) {
			return transport.Response{Status: http.StatusOK, Body: []byte(sse)}, nil
		})
		var recorded []subStageCall
		plugin := Plugin{Transport: fakeTr, BaseURL: "https://chatgpt.test"}
		_, err := plugin.Generate(context.Background(), channels.ImageRequest{
			AccessToken: "tok-codex-eof",
			LineID:      LineCodex,
			Model:       DefaultImageModelName,
			Prompt:      "draw a star",
			N:           1,
			OnSubStage: func(subStage, status, reason string) {
				recorded = append(recorded, subStageCall{subStage: subStage, status: status, reason: reason})
			},
		})
		var pe *media.ProviderError
		if !errors.As(err, &pe) || pe.Code != media.ErrCodeVerificationPending || !pe.UncertainAcceptance {
			t.Fatalf("codex premature EOF expected verification_pending, got %v", err)
		}
		foundFailed := false
		for _, ev := range recorded {
			if ev.subStage == observability.SubStageStream && ev.status == observability.StageStatusOK {
				t.Fatalf("codex premature EOF must NOT emit stream=ok: %+v", recorded)
			}
			if ev.subStage == observability.SubStageStream && ev.status == observability.StageStatusFailed && ev.reason == "premature_eof" {
				foundFailed = true
			}
		}
		if !foundFailed {
			t.Fatalf("codex premature EOF missing stream=failed(premature_eof): %+v", recorded)
		}
	})
}
