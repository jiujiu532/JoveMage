package firefly

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/url"
	"strings"
	"sync"
)

type Request struct {
	Method  string
	URL     string
	Headers map[string]string
	Body    []byte
	Form    url.Values
}

type Response struct {
	Status  int
	Headers map[string]string
	Body    []byte
}

func (r Response) JSON(dest any) error {
	if len(bytes.TrimSpace(r.Body)) == 0 {
		return json.Unmarshal([]byte("{}"), dest)
	}
	return json.Unmarshal(r.Body, dest)
}

func (r Response) Text() string {
	return string(r.Body)
}

// Transport 是 Firefly 上游传输端口。实现可以是 fake、后续 Go HTTP 或 curl_cffi adapter。
type Transport interface {
	Do(ctx context.Context, req Request) (Response, error)
}

type RoundTripFunc func(ctx context.Context, req Request) (Response, error)

func (f RoundTripFunc) Do(ctx context.Context, req Request) (Response, error) {
	return f(ctx, req)
}

type FakeTransport struct {
	mu      sync.Mutex
	Handler RoundTripFunc
	Calls   []Request
}

func NewFakeTransport(handler RoundTripFunc) *FakeTransport {
	return &FakeTransport{Handler: handler}
}

func (f *FakeTransport) Do(ctx context.Context, req Request) (Response, error) {
	cloned := cloneRequest(req)
	f.mu.Lock()
	f.Calls = append(f.Calls, cloned)
	handler := f.Handler
	f.mu.Unlock()
	if handler == nil {
		return Response{Status: 599, Body: []byte(`{"error":"no fake handler"}`)}, nil
	}
	return handler(ctx, cloned)
}

func (f *FakeTransport) Snapshot() []Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Request, 0, len(f.Calls))
	for _, item := range f.Calls {
		out = append(out, cloneRequest(item))
	}
	return out
}

func cloneRequest(req Request) Request {
	out := req
	if req.Headers != nil {
		out.Headers = map[string]string{}
		for key, value := range req.Headers {
			out.Headers[key] = value
		}
	}
	if req.Body != nil {
		out.Body = append([]byte(nil), req.Body...)
	}
	if req.Form != nil {
		out.Form = url.Values{}
		for key, values := range req.Form {
			out.Form[key] = append([]string(nil), values...)
		}
	}
	return out
}

func JSONBody(value any) []byte {
	raw, _ := json.Marshal(value)
	return raw
}

func HeaderMap(headers map[string]string) map[string]string {
	if headers == nil {
		return map[string]string{}
	}
	out := make(map[string]string, len(headers))
	for key, value := range headers {
		out[key] = value
	}
	return out
}

func ReadAll(r io.Reader) []byte {
	if r == nil {
		return nil
	}
	raw, _ := io.ReadAll(r)
	return raw
}

func HasHeader(headers map[string]string, name, needle string) bool {
	value := HeaderGet(headers, name)
	return strings.Contains(strings.ToLower(value), strings.ToLower(needle))
}
