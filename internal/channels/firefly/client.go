package firefly

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
)

type JobKind string

const (
	JobImage JobKind = "image"
	JobEdit  JobKind = "edit"
	JobVideo JobKind = "video"
)

type JobStatus string

const (
	JobPending JobStatus = "pending"
	JobSuccess JobStatus = "success"
	JobFail    JobStatus = "fail"
)

type JobHandle struct {
	ID      string
	PollURL string
	Kind    JobKind
}

type PollResult struct {
	Status     JobStatus
	URL        string
	Ext        string
	UpstreamID string
}

type Client struct {
	Transport Transport
	Timeout   time.Duration
	PollEvery time.Duration
}

func (c Client) Submit(ctx context.Context, token string, kind JobKind, payload map[string]any) (JobHandle, error) {
	if c.Transport == nil {
		return JobHandle{}, TemporaryError("firefly transport is required", 0)
	}
	if strings.TrimSpace(token) == "" {
		return JobHandle{}, AuthError("empty access token", 401)
	}
	target := ImageGenerateURL
	if kind == JobVideo {
		target = VideoGenerateURL
	}
	resp, err := c.Transport.Do(ctx, Request{
		Method:  "POST",
		URL:     target,
		Headers: AuthHeaders(token, GenerateAPIKey, "application/json"),
		Body:    JSONBody(payload),
	})
	if err != nil {
		if mapped := mapContextError(ctx, err, ""); mapped != nil {
			return JobHandle{}, mapped
		}
		return JobHandle{}, TemporaryError("submit network error: "+err.Error(), 0)
	}
	if resp.Status != 200 {
		return JobHandle{}, ClassifyHTTP(resp.Status, resp.Headers, resp.Text(), string(kind)+" submit failed")
	}
	var body map[string]any
	_ = resp.JSON(&body)
	pollURL := extractResultLink(resp.Headers, body)
	if pollURL == "" {
		return JobHandle{}, RequestError(string(kind)+" submit succeeded but no poll url returned", 0)
	}
	if kind == JobVideo {
		pollURL = NormalizeVideoPollURL(pollURL)
	}
	id := extractUpstreamJobID(pollURL, body)
	if id == "" {
		return JobHandle{}, RequestError(string(kind)+" submit succeeded but no upstream job id", 0)
	}
	return JobHandle{ID: id, PollURL: pollURL, Kind: kind}, nil
}

func (c Client) Poll(ctx context.Context, token string, handle JobHandle) (PollResult, error) {
	if c.Transport == nil {
		return PollResult{}, TemporaryError("firefly transport is required", 0)
	}
	if strings.TrimSpace(token) == "" {
		return PollResult{}, AuthError("empty access token", 401).WithUpstreamID(handle.ID)
	}
	resp, err := c.Transport.Do(ctx, Request{
		Method:  "GET",
		URL:     handle.PollURL,
		Headers: AuthHeaders(token, GenerateAPIKey, "application/json"),
	})
	if err != nil {
		if mapped := mapContextError(ctx, err, handle.ID); mapped != nil {
			return PollResult{}, mapped
		}
		return PollResult{}, TemporaryError("poll network error: "+err.Error(), 0).WithUpstreamID(handle.ID)
	}
	if resp.Status != 200 {
		return PollResult{}, ClassifyHTTP(resp.Status, resp.Headers, resp.Text(), string(handle.Kind)+" poll failed").WithUpstreamID(handle.ID)
	}
	var body map[string]any
	_ = resp.JSON(&body)
	upstreamID := firstNonEmpty(handle.ID, extractUpstreamJobID(handle.PollURL, body))
	status := strings.ToUpper(firstNonEmpty(asString(body["status"]), HeaderGet(resp.Headers, "x-task-status")))
	mediaKey := "image"
	if handle.Kind == JobVideo {
		mediaKey = "video"
	}
	outputs, _ := body["outputs"].([]any)
	hasOutputs := len(outputs) > 0
	link, ext := mediaURL(body, mediaKey)
	finished := status == "SUCCEEDED" || status == "SUCCESS" || status == "COMPLETED" || hasOutputs
	if link != "" {
		return PollResult{Status: JobSuccess, URL: link, Ext: ext, UpstreamID: upstreamID}, nil
	}
	if finished {
		msg := mediaKey + " job finished without " + mediaKey + " url"
		if mediaKey == "image" {
			msg = "job finished without image url"
		}
		return PollResult{Status: JobFail, UpstreamID: upstreamID}, RequestError(msg, 0).WithUpstreamID(upstreamID)
	}
	switch status {
	case "FAILED", "CANCELLED", "ERROR":
		return PollResult{Status: JobFail, UpstreamID: upstreamID}, RequestError(mediaKey+" job failed", 0).WithUpstreamID(upstreamID)
	default:
		return PollResult{Status: JobPending, UpstreamID: upstreamID}, nil
	}
}

func (c Client) Download(ctx context.Context, resultURL string) ([]byte, error) {
	if c.Transport == nil {
		return nil, TemporaryError("firefly transport is required", 0)
	}
	if strings.TrimSpace(resultURL) == "" {
		return nil, RequestError("download url is required", 0)
	}
	resp, err := c.Transport.Do(ctx, Request{Method: "GET", URL: resultURL})
	if err != nil {
		if mapped := mapContextError(ctx, err, ""); mapped != nil {
			return nil, mapped
		}
		return nil, TemporaryError("download network error: "+err.Error(), 0)
	}
	if resp.Status != 200 {
		return nil, ClassifyHTTP(resp.Status, resp.Headers, resp.Text(), "download failed")
	}
	return append([]byte(nil), resp.Body...), nil
}

func (c Client) Upload(ctx context.Context, token string, image []byte, contentType string) (string, error) {
	if strings.TrimSpace(token) == "" {
		return "", AuthError("empty access token", 401)
	}
	if len(image) == 0 {
		return "", ValidationError("image is empty")
	}
	if len(image) > MaxUploadBytes {
		return "", ValidationError("image exceeds upload limit")
	}
	mime := strings.ToLower(strings.TrimSpace(contentType))
	if mime == "" {
		mime = "image/png"
	}
	switch mime {
	case "image/png", "image/jpeg", "image/webp":
	default:
		return "", ValidationError("unsupported upload mime")
	}
	headers := AuthHeaders(token, GenerateAPIKey, mime)
	resp, err := c.Transport.Do(ctx, Request{
		Method:  "POST",
		URL:     UploadURL,
		Headers: headers,
		Body:    image,
	})
	if err != nil {
		if mapped := mapContextError(ctx, err, ""); mapped != nil {
			return "", mapped
		}
		return "", TemporaryError("upload network error: "+err.Error(), 0)
	}
	if resp.Status != 200 {
		return "", ClassifyHTTP(resp.Status, resp.Headers, resp.Text(), "upload failed")
	}
	var body map[string]any
	_ = resp.JSON(&body)
	if images, ok := body["images"].([]any); ok && len(images) > 0 {
		if first, ok := images[0].(map[string]any); ok {
			if id := strings.TrimSpace(asString(first["id"])); id != "" {
				return id, nil
			}
		}
	}
	if id := strings.TrimSpace(asString(body["id"])); id != "" {
		return id, nil
	}
	return "", RequestError("upload succeeded but no image id", 0)
}

func (c Client) GenerateImage(ctx context.Context, req channels.ImageRequest) (channels.MediaResult, error) {
	if err := ValidateImageRequest(req); err != nil {
		return channels.MediaResult{}, err
	}
	model, err := ResolveImageModel(req.Model, req.Size)
	if err != nil {
		return channels.MediaResult{}, err
	}
	payload, err := BuildText2ImagePayload(model, req.Prompt, req.N, req.Quality, req.Seeds)
	if err != nil {
		return channels.MediaResult{}, err
	}
	return c.run(ctx, req.AccessToken, JobImage, payload, model.FullID, "image")
}

func (c Client) Edit(ctx context.Context, req channels.EditRequest) (channels.MediaResult, error) {
	if err := ValidateEditRequest(req); err != nil {
		return channels.MediaResult{}, err
	}
	model, err := ResolveImageModel(req.Model, req.Size)
	if err != nil {
		return channels.MediaResult{}, err
	}
	ids := cleanIDs(req.ReferenceIDs)
	if len(ids) == 0 {
		uploaded, err := c.Upload(ctx, req.AccessToken, req.ImageBytes, req.ContentType)
		if err != nil {
			return channels.MediaResult{}, err
		}
		ids = []string{uploaded}
	}
	payload, err := BuildImage2ImagePayload(model, req.Prompt, ids, req.N, req.Quality, req.Seeds)
	if err != nil {
		return channels.MediaResult{}, err
	}
	return c.run(ctx, req.AccessToken, JobEdit, payload, model.FullID, "edit")
}

func (c Client) GenerateVideo(ctx context.Context, req channels.VideoRequest) (channels.MediaResult, error) {
	if err := ValidateVideoRequest(req); err != nil {
		return channels.MediaResult{}, err
	}
	model, err := ResolveVideoModel(req.Model, req.Size)
	if err != nil {
		return channels.MediaResult{}, err
	}
	payload, err := BuildVideoPayload(model, req.Prompt, req.ReferenceIDs, req.Negative)
	if err != nil {
		return channels.MediaResult{}, err
	}
	return c.run(ctx, req.AccessToken, JobVideo, payload, model.FullID, "video")
}

func (c Client) run(ctx context.Context, token string, kind JobKind, payload map[string]any, model, operation string) (channels.MediaResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	workCtx, cancel := withJobDeadline(ctx, kind, c.Timeout)
	defer cancel()
	handle, err := c.Submit(workCtx, token, kind, payload)
	if err != nil {
		if mapped := mapContextError(workCtx, err, ""); mapped != nil {
			return channels.MediaResult{}, mapped
		}
		return channels.MediaResult{}, err
	}
	interval := c.PollEvery
	if interval < MinPollInterval {
		interval = MinPollInterval
	}
	for {
		if err := workCtx.Err(); err != nil {
			return channels.MediaResult{}, mapContextError(workCtx, err, handle.ID)
		}
		polled, err := c.Poll(workCtx, token, handle)
		if err != nil {
			if mapped := mapContextError(workCtx, err, handle.ID); mapped != nil {
				return channels.MediaResult{}, mapped
			}
			return channels.MediaResult{}, err
		}
		switch polled.Status {
		case JobPending:
			timer := time.NewTimer(interval)
			select {
			case <-workCtx.Done():
				timer.Stop()
				return channels.MediaResult{}, mapContextError(workCtx, workCtx.Err(), handle.ID)
			case <-timer.C:
				continue
			}
		case JobSuccess:
			data, err := c.Download(workCtx, polled.URL)
			if err != nil {
				if mapped := mapContextError(workCtx, err, handle.ID); mapped != nil {
					return channels.MediaResult{}, mapped
				}
				return channels.MediaResult{}, err
			}
			ext := polled.Ext
			if ext == "" {
				ext = "png"
				if kind == JobVideo {
					ext = "mp4"
				}
			}
			return channels.MediaResult{
				Bytes:      data,
				URL:        polled.URL,
				Ext:        ext,
				UpstreamID: firstNonEmpty(polled.UpstreamID, handle.ID),
				Model:      model,
				Operation:  operation,
				ChannelID:  ChannelID,
			}, nil
		default:
			return channels.MediaResult{}, RequestError(string(kind)+" job failed", 0).WithUpstreamID(handle.ID)
		}
	}
}

func withJobDeadline(ctx context.Context, kind JobKind, override time.Duration) (context.Context, context.CancelFunc) {
	timeout := DefaultImageTimeout
	if kind == JobVideo {
		timeout = DefaultVideoTimeout
	}
	if override > 0 && override < timeout {
		timeout = override
	}
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return context.WithCancel(ctx)
		}
		if remaining < timeout {
			return context.WithCancel(ctx)
		}
	}
	return context.WithTimeout(ctx, timeout)
}

func mapContextError(ctx context.Context, err error, upstreamID string) error {
	cause := err
	if ctx != nil && ctx.Err() != nil {
		cause = ctx.Err()
	}
	if cause == nil {
		return nil
	}
	switch {
	case errors.Is(cause, context.Canceled):
		return cause
	case errors.Is(cause, context.DeadlineExceeded):
		return TemporaryError("generation timed out", 0).WithUpstreamID(upstreamID)
	default:
		return nil
	}
}

func extractResultLink(headers map[string]string, body map[string]any) string {
	if link := HeaderGet(headers, "x-override-status-link"); link != "" {
		return link
	}
	links := asObject(body["links"])
	switch typed := links["result"].(type) {
	case string:
		return strings.TrimSpace(typed)
	case map[string]any:
		return strings.TrimSpace(asString(typed["href"]))
	default:
		return ""
	}
}

func extractUpstreamJobID(pollURL string, body map[string]any) string {
	for _, key := range []string{"jobId", "job_id", "taskId", "task_id", "id"} {
		value := strings.TrimSpace(asString(body[key]))
		if value != "" && !strings.Contains(value, "://") && !strings.Contains(value, "/") {
			return value
		}
	}
	for _, nestedKey := range []string{"job", "task", "result"} {
		nested := asObject(body[nestedKey])
		for _, key := range []string{"id", "jobId", "job_id", "taskId", "task_id"} {
			value := strings.TrimSpace(asString(nested[key]))
			if value != "" && !strings.Contains(value, "://") && !strings.Contains(value, "/") {
				return value
			}
		}
	}
	raw := strings.TrimSpace(pollURL)
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(parts) == 0 {
		return ""
	}
	candidate := strings.TrimSpace(parts[len(parts)-1])
	switch strings.ToLower(candidate) {
	case "", "result", "results", "jobs", "status", "v1", "v2", "v3":
		return ""
	}
	return candidate
}

func NormalizeVideoPollURL(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Host == "" {
		return raw
	}
	if !strings.HasPrefix(parsed.Host, "firefly-epo") {
		return raw
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(parts) == 0 {
		return raw
	}
	jobID := parts[len(parts)-1]
	if jobID == "" {
		return raw
	}
	hostSuffix := strings.SplitN(strings.TrimPrefix(parsed.Host, "firefly-epo"), ".", 2)[0]
	shard := hostSuffix
	if len(shard) > 4 {
		shard = shard[:4]
	}
	if len(shard) != 4 {
		return raw
	}
	for _, r := range shard {
		if r < '0' || r > '9' {
			return raw
		}
	}
	return "https://bks-epo" + shard + ".adobe.io/v2/jobs/result/" + jobID + "?host=" + parsed.Host + "/"
}

func mediaURL(body map[string]any, mediaKey string) (string, string) {
	outputs, _ := body["outputs"].([]any)
	if len(outputs) == 0 {
		return "", ""
	}
	first, _ := outputs[0].(map[string]any)
	media, _ := first[mediaKey].(map[string]any)
	link := strings.TrimSpace(asString(media["presignedUrl"]))
	if link == "" {
		return "", ""
	}
	ext := "png"
	if mediaKey == "video" {
		ext = "mp4"
		ct := strings.ToLower(asString(media["contentType"]))
		if strings.Contains(ct, "webm") {
			ext = "webm"
		}
	}
	return link, ext
}
