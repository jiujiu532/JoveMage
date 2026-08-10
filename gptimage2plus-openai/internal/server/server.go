package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jiujiu532/gptimage2plus-openai/internal/client"
	"github.com/jiujiu532/gptimage2plus-openai/internal/config"
	"github.com/jiujiu532/gptimage2plus-openai/internal/openai"
)

type Server struct {
	cfg config.Config
	cli *client.Client
	mux *http.ServeMux
}

func New(cfg config.Config, cli *client.Client) *Server {
	s := &Server{cfg: cfg, cli: cli, mux: http.NewServeMux()}
	s.routes()
	return s
}

func (s *Server) Handler() http.Handler {
	return s.withCORS(s.withAuth(s.mux))
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealth)
	s.mux.HandleFunc("GET /v1/models", s.handleModels)
	s.mux.HandleFunc("POST /v1/images/generations", s.handleGenerations)
	s.mux.HandleFunc("POST /v1/images/edits", s.handleEdits)
	s.mux.HandleFunc("POST /images/generations", s.handleGenerations)
	s.mux.HandleFunc("POST /images/edits", s.handleEdits)
	s.mux.HandleFunc("GET /", s.handleRoot)
}

func (s *Server) withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, OpenAI-Beta")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" || r.URL.Path == "/" {
			next.ServeHTTP(w, r)
			return
		}
		if s.cfg.APIKey == "" {
			next.ServeHTTP(w, r)
			return
		}
		token := bearerToken(r.Header.Get("Authorization"))
		if token == "" {
			token = r.Header.Get("X-API-Key")
		}
		if token == "" {
			token = r.URL.Query().Get("api_key")
		}
		if token != s.cfg.APIKey {
			writeErr(w, http.StatusUnauthorized, "invalid_request_error", "invalid api key", "invalid_api_key")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleRoot(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		writeErr(w, http.StatusNotFound, "invalid_request_error", "not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"name":    "gptimage2plus-openai",
		"version": "0.1.0",
		"upstream": s.cfg.BaseURL,
		"endpoints": []string{
			"GET  /healthz",
			"GET  /v1/models",
			"POST /v1/images/generations",
			"POST /v1/images/edits",
		},
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	now := time.Now().Unix()
	writeJSON(w, http.StatusOK, openai.ModelsList{
		Object: "list",
		Data: []openai.ModelEntry{
			{ID: "gpt-image-2", Object: "model", Created: now, OwnedBy: "gptimage2.plus"},
			{ID: "dall-e-3", Object: "model", Created: now, OwnedBy: "gptimage2plus-compat"},
			{ID: "dall-e-2", Object: "model", Created: now, OwnedBy: "gptimage2plus-compat"},
		},
	})
}

func (s *Server) handleGenerations(w http.ResponseWriter, r *http.Request) {
	var req openai.ImagesGenerationsRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "invalid json body")
		return
	}
	if strings.TrimSpace(req.Prompt) == "" {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "prompt is required", "", "prompt")
		return
	}
	n := req.N
	if n <= 0 {
		n = 1
	}
	// plus Zod: n 1..4；n=4 或 high 通常要求登录
	if n > 4 {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "n must be 1..4", "", "n")
		return
	}

	model := normalizeModel(req.Model, s.cfg.DefaultModel)
	size := mapSize(req.Size, s.cfg.DefaultSize)
	quality := mapQuality(req.Quality, s.cfg.DefaultQuality)
	toolSlug := mapToolSlug(req.ToolSlug, s.cfg.DefaultToolSlug, false)
	respFmt := strings.ToLower(first(req.ResponseFormat, "url"))

	genReq := client.GenerateRequest{
		Prompt:     req.Prompt,
		Type:       "text2img",
		Size:       size,
		Quality:    quality,
		N:          n,
		ToolSlug:   toolSlug,
		Background: req.Background,
	}

	log.Printf("generations model=%s size=%s quality=%s n=%d tool=%s", model, size, quality, n, toolSlug)

	ctx := r.Context()
	gen, err := s.cli.Generate(ctx, genReq)
	if err != nil {
		s.writeUpstreamErr(w, err)
		return
	}
	final, err := s.finishGeneration(ctx, gen)
	if err != nil {
		s.writeUpstreamErr(w, err)
		return
	}
	s.respondImages(w, ctx, final, respFmt)
}

func (s *Server) handleEdits(w http.ResponseWriter, r *http.Request) {
	ct := r.Header.Get("Content-Type")
	if strings.Contains(ct, "application/json") {
		s.handleEditsJSON(w, r)
		return
	}
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "expected multipart form: "+err.Error())
		return
	}
	prompt := strings.TrimSpace(r.FormValue("prompt"))
	if prompt == "" {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "prompt is required", "", "prompt")
		return
	}
	n := 1
	if v := r.FormValue("n"); v != "" {
		if x, err := strconv.Atoi(v); err == nil {
			n = x
		}
	}
	if n < 1 || n > 4 {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "n must be 1..4", "", "n")
		return
	}

	size := mapSize(first(r.FormValue("size"), "auto"), "auto")
	quality := mapQuality(r.FormValue("quality"), s.cfg.DefaultQuality)
	toolSlug := mapToolSlug(r.FormValue("tool_slug"), "ai-image-editor", true)
	respFmt := strings.ToLower(first(r.FormValue("response_format"), "url"))
	background := strings.TrimSpace(r.FormValue("background"))

	ctx := r.Context()
	var keys []string

	// multipart image files
	files := r.MultipartForm.File["image"]
	if len(files) == 0 {
		files = r.MultipartForm.File["image[]"]
	}
	for _, hdr := range files {
		f, err := hdr.Open()
		if err != nil {
			writeErr(w, http.StatusBadRequest, "invalid_request_error", "open image: "+err.Error())
			return
		}
		data, err := io.ReadAll(io.LimitReader(f, 20<<20))
		f.Close()
		if err != nil {
			writeErr(w, http.StatusBadRequest, "invalid_request_error", "read image: "+err.Error())
			return
		}
		name := hdr.Filename
		if name == "" {
			name = "image.png"
		}
		key, err := s.cli.UploadImage(ctx, name, hdr.Header.Get("Content-Type"), data)
		if err != nil {
			s.writeUpstreamErr(w, err)
			return
		}
		keys = append(keys, key)
	}
	if len(keys) == 0 {
		if f, hdr, err := r.FormFile("image"); err == nil {
			data, rerr := io.ReadAll(io.LimitReader(f, 20<<20))
			f.Close()
			if rerr != nil {
				writeErr(w, http.StatusBadRequest, "invalid_request_error", "read image: "+rerr.Error())
				return
			}
			name := "image.png"
			ct := ""
			if hdr != nil {
				if hdr.Filename != "" {
					name = hdr.Filename
				}
				ct = hdr.Header.Get("Content-Type")
			}
			key, err := s.cli.UploadImage(ctx, name, ct, data)
			if err != nil {
				s.writeUpstreamErr(w, err)
				return
			}
			keys = append(keys, key)
		}
	}

	// optional mask
	var maskKey string
	if f, hdr, err := r.FormFile("mask"); err == nil {
		data, rerr := io.ReadAll(io.LimitReader(f, 20<<20))
		f.Close()
		if rerr == nil {
			name := "mask.png"
			ct := ""
			if hdr != nil {
				if hdr.Filename != "" {
					name = hdr.Filename
				}
				ct = hdr.Header.Get("Content-Type")
			}
			mk, uerr := s.cli.UploadImage(ctx, name, ct, data)
			if uerr != nil {
				s.writeUpstreamErr(w, uerr)
				return
			}
			maskKey = mk
		}
	}

	// allow image_url that is already a storage key (rare) — not supported as remote CDN;
	// plus edit requires inputImageKeys from /api/upload.
	if v := strings.TrimSpace(r.FormValue("input_image_key")); v != "" {
		keys = append(keys, v)
	}
	if len(keys) == 0 {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "image file is required (plus needs upload key)", "", "image")
		return
	}

	s.runEdit(w, ctx, prompt, size, quality, toolSlug, background, n, respFmt, keys, maskKey)
}

type editsJSONRequest struct {
	Prompt         string   `json:"prompt"`
	Model          string   `json:"model"`
	N              int      `json:"n"`
	Size           string   `json:"size"`
	Quality        string   `json:"quality"`
	ResponseFormat string   `json:"response_format"`
	ToolSlug       string   `json:"tool_slug"`
	Background     string   `json:"background"`
	// storage keys already uploaded via plus /api/upload
	InputImageKeys []string `json:"input_image_keys"`
	InputImageKey  string   `json:"input_image_key"`
	MaskKey        string   `json:"mask_key"`
	// convenience: raw base64 images (data URL or plain b64) — uploaded for you
	ImageB64  string   `json:"image_b64"`
	ImageB64s []string `json:"image_b64s"`
}

func (s *Server) handleEditsJSON(w http.ResponseWriter, r *http.Request) {
	var req editsJSONRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 32<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "invalid json body")
		return
	}
	if strings.TrimSpace(req.Prompt) == "" {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "prompt is required", "", "prompt")
		return
	}
	n := req.N
	if n <= 0 {
		n = 1
	}
	if n > 4 {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "n must be 1..4", "", "n")
		return
	}

	ctx := r.Context()
	keys := append([]string{}, req.InputImageKeys...)
	if req.InputImageKey != "" {
		keys = append(keys, req.InputImageKey)
	}

	// upload base64 images
	b64s := append([]string{}, req.ImageB64s...)
	if req.ImageB64 != "" {
		b64s = append(b64s, req.ImageB64)
	}
	for i, raw := range b64s {
		data, ct, err := decodeImageB64(raw)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "invalid_request_error", "image_b64: "+err.Error())
			return
		}
		name := fmt.Sprintf("image-%d.png", i)
		if strings.Contains(ct, "jpeg") {
			name = fmt.Sprintf("image-%d.jpg", i)
		}
		key, err := s.cli.UploadImage(ctx, name, ct, data)
		if err != nil {
			s.writeUpstreamErr(w, err)
			return
		}
		keys = append(keys, key)
	}

	if len(keys) == 0 {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "input_image_keys or image_b64 is required")
		return
	}

	size := mapSize(first(req.Size, "auto"), "auto")
	quality := mapQuality(req.Quality, s.cfg.DefaultQuality)
	toolSlug := mapToolSlug(req.ToolSlug, "ai-image-editor", true)
	respFmt := strings.ToLower(first(req.ResponseFormat, "url"))
	s.runEdit(w, ctx, req.Prompt, size, quality, toolSlug, req.Background, n, respFmt, keys, req.MaskKey)
}

func (s *Server) runEdit(w http.ResponseWriter, ctx context.Context, prompt, size, quality, toolSlug, background string, n int, respFmt string, keys []string, maskKey string) {
	genReq := client.GenerateRequest{
		Prompt:         prompt,
		Type:           "edit",
		Size:           size,
		Quality:        quality,
		N:              n,
		ToolSlug:       toolSlug,
		InputImageKeys: keys,
		MaskKey:        maskKey,
		Background:     background,
	}
	log.Printf("edits size=%s quality=%s n=%d tool=%s images=%d", size, quality, n, toolSlug, len(keys))

	gen, err := s.cli.Generate(ctx, genReq)
	if err != nil {
		s.writeUpstreamErr(w, err)
		return
	}
	final, err := s.finishGeneration(ctx, gen)
	if err != nil {
		s.writeUpstreamErr(w, err)
		return
	}
	s.respondImages(w, ctx, final, respFmt)
}

func (s *Server) finishGeneration(ctx context.Context, gen *client.Generation) (*client.Generation, error) {
	if gen == nil {
		return nil, fmt.Errorf("empty generation")
	}
	st := strings.ToLower(gen.Status)
	switch st {
	case "succeeded", "success", "completed":
		return gen, nil
	case "failed", "error", "canceled", "cancelled":
		return gen, &client.UpstreamError{Status: 502, Message: gen.ErrorText(), Code: "generation_failed"}
	}
	id := gen.TaskID()
	if id == "" {
		// create response may already include outputs without id in edge cases
		if urls := gen.ImageURLs(); len(urls) > 0 {
			return gen, nil
		}
		return nil, fmt.Errorf("missing generation id")
	}
	final, err := s.cli.WaitGeneration(ctx, id)
	if err != nil {
		return nil, err
	}
	st = strings.ToLower(final.Status)
	if st != "succeeded" && st != "success" && st != "completed" {
		return final, &client.UpstreamError{Status: 502, Message: final.ErrorText(), Code: "generation_failed"}
	}
	return final, nil
}

func (s *Server) respondImages(w http.ResponseWriter, ctx context.Context, gen *client.Generation, respFmt string) {
	urls := gen.ImageURLs()
	if len(urls) == 0 {
		writeErr(w, http.StatusBadGateway, "upstream_error", "no images returned")
		return
	}
	out := openai.ImagesResponse{
		Created: time.Now().Unix(),
		Data:    make([]openai.ImageData, 0, len(urls)),
	}
	for _, u := range urls {
		item := openai.ImageData{}
		if respFmt == "b64_json" {
			raw, err := s.cli.FetchBytes(ctx, u)
			if err != nil {
				writeErr(w, http.StatusBadGateway, "upstream_error", "download image failed: "+err.Error())
				return
			}
			item.B64JSON = base64.StdEncoding.EncodeToString(raw)
		} else {
			item.URL = u
		}
		out.Data = append(out.Data, item)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) writeUpstreamErr(w http.ResponseWriter, err error) {
	log.Printf("upstream error: %v", err)
	var ue *client.UpstreamError
	if errors.As(err, &ue) {
		msg := ue.Message
		code := "upstream_error"
		status := ue.Status
		if status == 0 {
			status = http.StatusBadGateway
		}
		low := strings.ToLower(msg)
		switch {
		case status == 401 || strings.Contains(low, "sign in") || strings.Contains(low, "unauthorized") || strings.Contains(low, "credentials"):
			status = http.StatusUnauthorized
			code = "authentication_error"
		case status == 402 || strings.Contains(low, "credit") || strings.Contains(low, "billing") || strings.Contains(low, "payment"):
			status = http.StatusPaymentRequired
			code = "billing_error"
		case status == 429 || strings.Contains(low, "rate") || strings.Contains(low, "trial") || strings.Contains(low, "too many"):
			status = http.StatusTooManyRequests
			code = "rate_limit_error"
		case status == 400 || strings.Contains(low, "invalid") || strings.Contains(low, "validation"):
			status = http.StatusBadRequest
			code = "invalid_request_error"
		case status >= 500:
			status = http.StatusBadGateway
			code = "upstream_error"
		}
		if ue.Code != "" {
			code = ue.Code
		}
		writeErr(w, status, code, msg, code)
		return
	}
	low := strings.ToLower(err.Error())
	switch {
	case strings.Contains(low, "not authenticated"), strings.Contains(low, "login"):
		writeErr(w, http.StatusUnauthorized, "authentication_error", err.Error())
	default:
		writeErr(w, http.StatusBadGateway, "upstream_error", err.Error())
	}
}

func decodeImageB64(raw string) ([]byte, string, error) {
	raw = strings.TrimSpace(raw)
	ct := "image/png"
	if i := strings.Index(raw, ","); i >= 0 && strings.HasPrefix(raw, "data:") {
		meta := raw[:i]
		raw = raw[i+1:]
		if strings.Contains(meta, "image/jpeg") || strings.Contains(meta, "image/jpg") {
			ct = "image/jpeg"
		} else if strings.Contains(meta, "image/webp") {
			ct = "image/webp"
		} else if strings.Contains(meta, "image/gif") {
			ct = "image/gif"
		}
	}
	// strip whitespace/newlines
	raw = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == ' ' || r == '\t' {
			return -1
		}
		return r
	}, raw)
	data, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		// try raw std without padding issues
		data, err = base64.RawStdEncoding.DecodeString(raw)
		if err != nil {
			return nil, "", err
		}
	}
	if len(data) == 0 {
		return nil, "", fmt.Errorf("empty image data")
	}
	return data, ct, nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func writeErr(w http.ResponseWriter, status int, typ, msg string, codeAndParam ...string) {
	detail := openai.ErrorDetail{Message: msg, Type: typ}
	if len(codeAndParam) > 0 {
		detail.Code = codeAndParam[0]
	}
	if len(codeAndParam) > 1 {
		detail.Param = codeAndParam[1]
	}
	writeJSON(w, status, openai.ErrorBody{Error: detail})
}

func first(vs ...string) string {
	for _, v := range vs {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func bearerToken(auth string) string {
	auth = strings.TrimSpace(auth)
	if auth == "" {
		return ""
	}
	const p = "bearer "
	if len(auth) > len(p) && strings.EqualFold(auth[:len(p)], p) {
		return strings.TrimSpace(auth[len(p):])
	}
	return auth
}
