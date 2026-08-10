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

	"github.com/jiujiu532/gptimage2-openai/internal/client"
	"github.com/jiujiu532/gptimage2-openai/internal/config"
	"github.com/jiujiu532/gptimage2-openai/internal/openai"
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
		"name":    "gptimage2-openai",
		"version": "0.1.0",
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
			{ID: "gpt-image-2", Object: "model", Created: now, OwnedBy: "gptimage2/evolink"},
			{ID: "gpt-image-1.5-lite", Object: "model", Created: now, OwnedBy: "gptimage2/evolink"},
			{ID: "gpt-4o-image", Object: "model", Created: now, OwnedBy: "gptimage2/evolink"},
			{ID: "dall-e-3", Object: "model", Created: now, OwnedBy: "gptimage2-compat"},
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
	if n > 10 {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "n must be 1..10", "", "n")
		return
	}

	model := normalizeModel(req.Model, s.cfg.DefaultModel)
	provider := first(req.Provider, s.cfg.DefaultProvider)
	size := mapSize(req.Size, s.cfg.DefaultSize)
	quality := mapQuality(req.Quality, s.cfg.DefaultQuality)
	resolution := mapResolution(req.Resolution, s.cfg.DefaultResolution)
	respFmt := strings.ToLower(first(req.ResponseFormat, "url"))

	credits := client.EstimateCredits(5, n, quality, resolution)
	genReq := client.GenerateRequest{
		MediaType: "image",
		Scene:     "text-to-image",
		Provider:  provider,
		Model:     model,
		Prompt:    req.Prompt,
		Options: client.GenerateOptions{
			Size:       size,
			Resolution: resolution,
			Quality:    quality,
			N:          n,
		},
		Credits: credits,
	}

	log.Printf("generations model=%s size=%s res=%s quality=%s n=%d credits=%d", model, size, resolution, quality, n, credits)

	ctx := r.Context()
	task, err := s.cli.Generate(ctx, genReq)
	if err != nil {
		s.writeUpstreamErr(w, err)
		return
	}
	final, err := s.finishTask(ctx, task)
	if err != nil {
		s.writeUpstreamErr(w, err)
		return
	}
	s.respondImages(w, ctx, final, respFmt)
}

func (s *Server) handleEdits(w http.ResponseWriter, r *http.Request) {
	ct := r.Header.Get("Content-Type")
	// JSON mode with image_urls (extension) for convenience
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
	if n < 1 || n > 10 {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "n must be 1..10", "", "n")
		return
	}

	model := normalizeModel(r.FormValue("model"), s.cfg.DefaultModel)
	provider := first(r.FormValue("provider"), s.cfg.DefaultProvider)
	size := mapSize(first(r.FormValue("size"), "auto"), "auto")
	quality := mapQuality(r.FormValue("quality"), s.cfg.DefaultQuality)
	resolution := mapResolution(r.FormValue("resolution"), s.cfg.DefaultResolution)
	respFmt := strings.ToLower(first(r.FormValue("response_format"), "url"))

	ctx := r.Context()
	var urls []string

	// multipart files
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
		name := hdr.Filename
		if name == "" {
			name = "image.png"
		}
		u, err := s.cli.UploadImage(ctx, name, f)
		f.Close()
		if err != nil {
			s.writeUpstreamErr(w, err)
			return
		}
		urls = append(urls, u)
	}
	if len(urls) == 0 {
		if f, hdr, err := r.FormFile("image"); err == nil {
			defer f.Close()
			name := "image.png"
			if hdr != nil && hdr.Filename != "" {
				name = hdr.Filename
			}
			u, err := s.cli.UploadImage(ctx, name, f)
			if err != nil {
				s.writeUpstreamErr(w, err)
				return
			}
			urls = append(urls, u)
		}
	}
	if v := strings.TrimSpace(r.FormValue("image_url")); v != "" {
		urls = append(urls, v)
	}
	if len(urls) == 0 {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "image file or image_url is required", "", "image")
		return
	}

	s.runI2I(w, ctx, prompt, model, provider, size, quality, resolution, n, respFmt, urls)
}

type editsJSONRequest struct {
	Prompt         string   `json:"prompt"`
	Model          string   `json:"model"`
	N              int      `json:"n"`
	Size           string   `json:"size"`
	Quality        string   `json:"quality"`
	ResponseFormat string   `json:"response_format"`
	Resolution     string   `json:"resolution"`
	Provider       string   `json:"provider"`
	ImageURL       string   `json:"image_url"`
	ImageURLs      []string `json:"image_urls"`
}

func (s *Server) handleEditsJSON(w http.ResponseWriter, r *http.Request) {
	var req editsJSONRequest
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
	urls := append([]string{}, req.ImageURLs...)
	if req.ImageURL != "" {
		urls = append(urls, req.ImageURL)
	}
	if len(urls) == 0 {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "image_url or image_urls is required")
		return
	}
	model := normalizeModel(req.Model, s.cfg.DefaultModel)
	provider := first(req.Provider, s.cfg.DefaultProvider)
	size := mapSize(first(req.Size, "auto"), "auto")
	quality := mapQuality(req.Quality, s.cfg.DefaultQuality)
	resolution := mapResolution(req.Resolution, s.cfg.DefaultResolution)
	respFmt := strings.ToLower(first(req.ResponseFormat, "url"))
	s.runI2I(w, r.Context(), req.Prompt, model, provider, size, quality, resolution, n, respFmt, urls)
}

func (s *Server) runI2I(w http.ResponseWriter, ctx context.Context, prompt, model, provider, size, quality, resolution string, n int, respFmt string, urls []string) {
	credits := client.EstimateCredits(5, n, quality, resolution)
	genReq := client.GenerateRequest{
		MediaType: "image",
		Scene:     "image-to-image",
		Provider:  provider,
		Model:     model,
		Prompt:    prompt,
		Options: client.GenerateOptions{
			Size:       size,
			Resolution: resolution,
			Quality:    quality,
			N:          n,
			ImageURLs:  urls,
		},
		Credits: credits,
	}
	log.Printf("edits model=%s size=%s res=%s quality=%s n=%d images=%d credits=%d", model, size, resolution, quality, n, len(urls), credits)

	task, err := s.cli.Generate(ctx, genReq)
	if err != nil {
		s.writeUpstreamErr(w, err)
		return
	}
	final, err := s.finishTask(ctx, task)
	if err != nil {
		s.writeUpstreamErr(w, err)
		return
	}
	s.respondImages(w, ctx, final, respFmt)
}

func (s *Server) finishTask(ctx context.Context, task *client.Task) (*client.Task, error) {
	if task == nil {
		return nil, fmt.Errorf("empty task")
	}
	if strings.EqualFold(task.Status, "success") {
		return task, nil
	}
	if strings.EqualFold(task.Status, "failed") || strings.EqualFold(task.Status, "canceled") {
		return task, fmt.Errorf("generation %s", task.Status)
	}
	final, err := s.cli.WaitTask(ctx, task.ID)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(final.Status, "success") {
		return final, fmt.Errorf("generation %s", final.Status)
	}
	return final, nil
}

func (s *Server) respondImages(w http.ResponseWriter, ctx context.Context, task *client.Task, respFmt string) {
	urls := client.ExtractImageURLs(task)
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
	var be *client.BizError
	if errors.As(err, &be) {
		msg := be.Message
		code := "upstream_error"
		status := http.StatusBadGateway
		low := strings.ToLower(msg)
		switch {
		case strings.Contains(low, "no auth"), strings.Contains(low, "sign in"):
			status = http.StatusUnauthorized
			code = "authentication_error"
		case strings.Contains(low, "insufficient credits"):
			status = http.StatusPaymentRequired
			code = "billing_error"
		case strings.Contains(low, "invalid"):
			status = http.StatusBadRequest
			code = "invalid_request_error"
		}
		writeErr(w, status, code, msg, code)
		return
	}
	writeErr(w, http.StatusBadGateway, "upstream_error", err.Error())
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
