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

	"github.com/jiujiu532/kie-openai/internal/client"
	"github.com/jiujiu532/kie-openai/internal/config"
	"github.com/jiujiu532/kie-openai/internal/models"
	"github.com/jiujiu532/kie-openai/internal/openai"
	"github.com/jiujiu532/kie-openai/internal/pool"
)

type Server struct {
	cfg  config.Config
	pool *pool.Pool
	mux  *http.ServeMux
}

func New(cfg config.Config, p *pool.Pool) *Server {
	s := &Server{cfg: cfg, pool: p, mux: http.NewServeMux()}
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
		"name":    "kie-openai",
		"version": "0.1.0",
		"upstream": s.cfg.BaseURL,
		"keys":    s.pool.Len(),
		"endpoints": []string{
			"GET  /healthz",
			"GET  /v1/models",
			"POST /v1/images/generations",
			"POST /v1/images/edits",
		},
		"models": []string{"gpt-image-2", "nano-banana-2", "nano-banana-pro", "flux-2"},
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	detail := r.URL.Query().Get("detail") == "1" || r.URL.Query().Get("detail") == "true"
	out := map[string]any{"status": "ok", "keys": s.pool.Len()}
	if detail {
		s.pool.RefreshAll(r.Context())
		out["pool"] = s.pool.Snapshot()
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	now := time.Now().Unix()
	list := models.AllPublic()
	data := make([]openai.ModelEntry, 0, len(list)+1)
	for _, m := range list {
		data = append(data, openai.ModelEntry{
			ID: m.PublicID, Object: "model", Created: now, OwnedBy: m.OwnedBy,
		})
	}
	// OpenAI-compat alias
	data = append(data, openai.ModelEntry{
		ID: "dall-e-3", Object: "model", Created: now, OwnedBy: "kie-compat",
	})
	writeJSON(w, http.StatusOK, openai.ModelsList{Object: "list", Data: data})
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
	if n > 4 {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "n must be 1..4 (kie single-task)", "", "n")
		return
	}

	spec, err := models.ResolveOrDefault(req.Model, s.cfg.DefaultModel)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", err.Error(), "", "model")
		return
	}
	aspect := first(req.AspectRatio, mapSize(req.Size, s.cfg.DefaultSize))
	resolution := models.ClampResolution(mapResolution(req.Resolution, s.cfg.DefaultResolution), spec.MaxResolution)
	// quality=hd soft-bump empty resolution is already defaulted
	if strings.EqualFold(req.Quality, "hd") && req.Resolution == "" && resolution == "1K" {
		resolution = models.ClampResolution("2K", spec.MaxResolution)
	}
	outputFmt := first(req.OutputFormat, s.cfg.DefaultOutputFmt)
	respFmt := strings.ToLower(first(req.ResponseFormat, "url"))

	log.Printf("generations model=%s runtime=%s aspect=%s res=%s n=%d",
		spec.PublicID, spec.RuntimeModel(false), aspect, resolution, n)

	// kie tasks are 1 image each; loop n times
	var allURLs []string
	for i := 0; i < n; i++ {
		urls, err := s.runOnce(r.Context(), spec, req.Prompt, aspect, resolution, outputFmt, nil, false)
		if err != nil {
			s.writeUpstreamErr(w, err)
			return
		}
		allURLs = append(allURLs, urls...)
	}
	s.respondImages(w, r.Context(), allURLs, respFmt)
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

	spec, err := models.ResolveOrDefault(r.FormValue("model"), s.cfg.DefaultModel)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", err.Error(), "", "model")
		return
	}
	aspect := first(r.FormValue("aspect_ratio"), mapSize(first(r.FormValue("size"), "auto"), s.cfg.DefaultSize))
	if aspect == "auto" {
		aspect = s.cfg.DefaultSize
	}
	resolution := models.ClampResolution(
		mapResolution(r.FormValue("resolution"), s.cfg.DefaultResolution),
		spec.MaxResolution,
	)
	outputFmt := first(r.FormValue("output_format"), s.cfg.DefaultOutputFmt)
	respFmt := strings.ToLower(first(r.FormValue("response_format"), "url"))

	ctx := r.Context()
	cli, _, acqErr := s.pool.Acquire(ctx, estimateCredits(resolution, 1))
	if acqErr != nil {
		s.writeUpstreamErr(w, acqErr)
		return
	}

	var urls []string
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
		raw, err := io.ReadAll(io.LimitReader(f, 30<<20))
		f.Close()
		if err != nil {
			writeErr(w, http.StatusBadRequest, "invalid_request_error", "read image: "+err.Error())
			return
		}
		name := hdr.Filename
		if name == "" {
			name = "image.png"
		}
		u, err := cli.UploadBase64(ctx, name, raw)
		if err != nil {
			s.pool.MarkFailure(cli.APIKey(), err)
			s.writeUpstreamErr(w, err)
			return
		}
		urls = append(urls, u)
	}
	if len(urls) == 0 {
		if f, hdr, err := r.FormFile("image"); err == nil {
			raw, rerr := io.ReadAll(io.LimitReader(f, 30<<20))
			f.Close()
			if rerr != nil {
				writeErr(w, http.StatusBadRequest, "invalid_request_error", "read image: "+rerr.Error())
				return
			}
			name := "image.png"
			if hdr != nil && hdr.Filename != "" {
				name = hdr.Filename
			}
			u, uerr := cli.UploadBase64(ctx, name, raw)
			if uerr != nil {
				s.pool.MarkFailure(cli.APIKey(), uerr)
				s.writeUpstreamErr(w, uerr)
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

	log.Printf("edits model=%s runtime=%s aspect=%s res=%s images=%d n=%d",
		spec.PublicID, spec.RuntimeModel(true), aspect, resolution, len(urls), n)

	var allURLs []string
	for i := 0; i < n; i++ {
		out, err := s.runOnce(ctx, spec, prompt, aspect, resolution, outputFmt, urls, true)
		if err != nil {
			s.writeUpstreamErr(w, err)
			return
		}
		allURLs = append(allURLs, out...)
	}
	s.respondImages(w, ctx, allURLs, respFmt)
}

type editsJSONRequest struct {
	Prompt         string   `json:"prompt"`
	Model          string   `json:"model"`
	N              int      `json:"n"`
	Size           string   `json:"size"`
	Quality        string   `json:"quality"`
	ResponseFormat string   `json:"response_format"`
	Resolution     string   `json:"resolution"`
	OutputFormat   string   `json:"output_format"`
	AspectRatio    string   `json:"aspect_ratio"`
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
	if n > 4 {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "n must be 1..4", "", "n")
		return
	}
	urls := append([]string{}, req.ImageURLs...)
	if req.ImageURL != "" {
		urls = append(urls, req.ImageURL)
	}
	if len(urls) == 0 {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "image_url or image_urls is required")
		return
	}

	spec, err := models.ResolveOrDefault(req.Model, s.cfg.DefaultModel)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", err.Error(), "", "model")
		return
	}
	aspect := first(req.AspectRatio, mapSize(first(req.Size, "auto"), s.cfg.DefaultSize))
	if aspect == "auto" {
		aspect = s.cfg.DefaultSize
	}
	resolution := models.ClampResolution(mapResolution(req.Resolution, s.cfg.DefaultResolution), spec.MaxResolution)
	outputFmt := first(req.OutputFormat, s.cfg.DefaultOutputFmt)
	respFmt := strings.ToLower(first(req.ResponseFormat, "url"))

	var allURLs []string
	for i := 0; i < n; i++ {
		out, err := s.runOnce(r.Context(), spec, req.Prompt, aspect, resolution, outputFmt, urls, true)
		if err != nil {
			s.writeUpstreamErr(w, err)
			return
		}
		allURLs = append(allURLs, out...)
	}
	s.respondImages(w, r.Context(), allURLs, respFmt)
}

func (s *Server) runOnce(
	ctx context.Context,
	spec models.Spec,
	prompt, aspect, resolution, outputFmt string,
	imageURLs []string,
	i2i bool,
) ([]string, error) {
	cost := estimateCredits(resolution, 1)
	cli, ks, err := s.pool.Acquire(ctx, cost)
	if err != nil {
		return nil, err
	}
	input, err := client.BuildInput(spec, prompt, aspect, resolution, outputFmt, imageURLs, i2i)
	if err != nil {
		return nil, err
	}
	runtime := spec.RuntimeModel(i2i)
	taskID, err := cli.CreateTask(ctx, runtime, input)
	if err != nil {
		s.pool.MarkFailure(cli.APIKey(), err)
		// one retry with another key on credit/auth
		if be, ok := err.(*client.BizError); ok && (be.Code == 402 || be.Code == 401 || be.Code == 429) {
			cli2, _, err2 := s.pool.Acquire(ctx, cost)
			if err2 == nil && cli2.APIKey() != cli.APIKey() {
				taskID, err = cli2.CreateTask(ctx, runtime, input)
				if err == nil {
					cli = cli2
					goto wait
				}
				s.pool.MarkFailure(cli2.APIKey(), err)
			}
		}
		return nil, err
	}
wait:
	s.pool.Debit(cli.APIKey(), cost)
	log.Printf("task created id=%s model=%s key=...%s", taskID, runtime, tail(cli.APIKey(), 6))

	rec, err := cli.WaitTask(ctx, taskID)
	if err != nil {
		s.pool.MarkFailure(cli.APIKey(), err)
		return nil, err
	}
	if !strings.EqualFold(rec.State, "success") {
		msg := first(rec.FailMsg, "generation failed")
		code := 500
		if strings.Contains(strings.ToLower(msg), "credit") {
			code = 402
		}
		be := &client.BizError{Code: code, Message: fmt.Sprintf("%s (failCode=%s taskId=%s)", msg, rec.FailCode, taskID)}
		s.pool.MarkFailure(cli.APIKey(), be)
		return nil, be
	}
	urls := client.ResultURLs(rec)
	if len(urls) == 0 {
		return nil, fmt.Errorf("no result urls (taskId=%s)", taskID)
	}
	_ = ks
	// best-effort refresh credits after success
	if n, e := cli.GetCredits(ctx); e == nil {
		s.pool.MarkSuccess(cli.APIKey(), n)
	} else {
		s.pool.MarkSuccess(cli.APIKey(), -1)
	}
	return urls, nil
}

func (s *Server) respondImages(w http.ResponseWriter, ctx context.Context, urls []string, respFmt string) {
	if len(urls) == 0 {
		writeErr(w, http.StatusBadGateway, "upstream_error", "no images returned")
		return
	}
	// need a client for b64 download — any key works for public CDN
	cli, _, err := s.pool.Acquire(ctx, 0)
	if err != nil {
		// fall back: only url mode
		if respFmt == "b64_json" {
			writeErr(w, http.StatusBadGateway, "upstream_error", "no key available to download image")
			return
		}
	}
	out := openai.ImagesResponse{
		Created: time.Now().Unix(),
		Data:    make([]openai.ImageData, 0, len(urls)),
	}
	for _, u := range urls {
		item := openai.ImageData{}
		if respFmt == "b64_json" {
			raw, err := cli.FetchBytes(ctx, u)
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
		switch be.Code {
		case 401:
			status = http.StatusUnauthorized
			code = "authentication_error"
		case 402:
			status = http.StatusPaymentRequired
			code = "billing_error"
		case 422:
			status = http.StatusBadRequest
			code = "invalid_request_error"
		case 429:
			status = http.StatusTooManyRequests
			code = "rate_limit_error"
		case 455:
			status = http.StatusServiceUnavailable
			code = "upstream_error"
		}
		low := strings.ToLower(msg)
		if strings.Contains(low, "insufficient") || strings.Contains(low, "credit") {
			status = http.StatusPaymentRequired
			code = "billing_error"
		}
		writeErr(w, status, code, msg, code)
		return
	}
	low := strings.ToLower(err.Error())
	switch {
	case strings.Contains(low, "no available kie key"), strings.Contains(low, "no kie api keys"):
		writeErr(w, http.StatusPaymentRequired, "billing_error", err.Error(), "billing_error")
	case strings.Contains(low, "unsupported model"):
		writeErr(w, http.StatusBadRequest, "invalid_request_error", err.Error(), "invalid_request_error", "model")
	default:
		writeErr(w, http.StatusBadGateway, "upstream_error", err.Error())
	}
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

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}
