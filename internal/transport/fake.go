package transport

import (
	"context"
	"net/url"
	"sync"
	"time"
)

// FakeTransport 记录请求并用注入 handler 返回响应。不发真实网络。
type FakeTransport struct {
	mu      sync.Mutex
	Handler RoundTripFunc
	Calls   []Request
	Delay   time.Duration
}

func NewFakeTransport(handler RoundTripFunc) *FakeTransport {
	return &FakeTransport{Handler: handler}
}

func (f *FakeTransport) Kind() Kind { return KindFake }

func (f *FakeTransport) Do(ctx context.Context, req Request) (Response, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}
	cloned := cloneRequest(req)
	f.mu.Lock()
	f.Calls = append(f.Calls, cloned)
	handler := f.Handler
	delay := f.Delay
	f.mu.Unlock()
	if delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return Response{}, ctx.Err()
		case <-timer.C:
		}
	}
	if handler == nil {
		return Response{Status: 599, Body: []byte(`{"error":"no fake handler"}`)}, nil
	}
	return handler(ctx, cloned)
}

func (f *FakeTransport) Stream(ctx context.Context, req Request) (Stream, error) {
	req.Stream = true
	resp, err := f.Do(ctx, req)
	if err != nil {
		return nil, err
	}
	if resp.Stream != nil {
		return resp.Stream, nil
	}
	return NewSSEStream(string(resp.Body)), nil
}

func (f *FakeTransport) Upload(ctx context.Context, req Request) (Response, error) {
	if req.Method == "" {
		req.Method = "POST"
	}
	return f.Do(ctx, req)
}

func (f *FakeTransport) Download(ctx context.Context, req Request) (Response, error) {
	if req.Method == "" {
		req.Method = "GET"
	}
	return f.Do(ctx, req)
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

// UnimplementedCurlAdapter 明确 curl_cffi 桥尚未接线。
type UnimplementedCurlAdapter struct{}

func (UnimplementedCurlAdapter) Kind() Kind { return KindCurlCFFI }

func (UnimplementedCurlAdapter) Do(context.Context, Request) (Response, error) {
	return Response{}, ErrCurlAdapterDeferred
}

func (UnimplementedCurlAdapter) Stream(context.Context, Request) (Stream, error) {
	return nil, ErrCurlAdapterDeferred
}

func (UnimplementedCurlAdapter) Upload(context.Context, Request) (Response, error) {
	return Response{}, ErrCurlAdapterDeferred
}

func (UnimplementedCurlAdapter) Download(context.Context, Request) (Response, error) {
	return Response{}, ErrCurlAdapterDeferred
}

// UnimplementedGoTLS 明确 Go TLS/HTTP2 留到 Slice 7。
type UnimplementedGoTLS struct{}

func (UnimplementedGoTLS) Kind() Kind { return KindGoTLS }

func (UnimplementedGoTLS) Do(context.Context, Request) (Response, error) {
	return Response{}, ErrGoTLSDeferred
}

func (UnimplementedGoTLS) Stream(context.Context, Request) (Stream, error) {
	return nil, ErrGoTLSDeferred
}

func (UnimplementedGoTLS) Upload(context.Context, Request) (Response, error) {
	return Response{}, ErrGoTLSDeferred
}

func (UnimplementedGoTLS) Download(context.Context, Request) (Response, error) {
	return Response{}, ErrGoTLSDeferred
}
