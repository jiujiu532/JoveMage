package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/url"
	"strings"
	"time"
)

// Kind 区分真实 Go TLS、临时 curl_cffi 桥和测试 fake。
// Go TLS 与 curl_cffi adapter 的对照/替换留到 Slice 7。
type Kind string

const (
	KindFake          Kind = "fake"
	KindCurlCFFI      Kind = "curl_cffi"
	KindGoTLS         Kind = "go_tls"
	KindUnimplemented Kind = "unimplemented"
)

// Request 是渠道无关的上游传输请求。
type Request struct {
	Method  string
	URL     string
	Headers map[string]string
	Body    []byte
	Form    url.Values
	Proxy   string
	Timeout time.Duration
	Stream  bool
}

// Response 是一次非流式或流式起始响应。
type Response struct {
	Status  int
	Headers map[string]string
	Body    []byte
	Stream  Stream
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

// Stream 是可取消的上游字节/SSE 流。Recv 返回一块 SSE data payload。
type Stream interface {
	Recv(ctx context.Context) (string, error)
	Close() error
}

// Transport 是统一上游传输端口。
// curl_cffi adapter 与 Go TLS 实现都走同一接口，本 slice 只提供 Fake。
type Transport interface {
	Kind() Kind
	Do(ctx context.Context, req Request) (Response, error)
	Stream(ctx context.Context, req Request) (Stream, error)
	Upload(ctx context.Context, req Request) (Response, error)
	Download(ctx context.Context, req Request) (Response, error)
}

type RoundTripFunc func(ctx context.Context, req Request) (Response, error)

func (f RoundTripFunc) Kind() Kind { return KindFake }

func (f RoundTripFunc) Do(ctx context.Context, req Request) (Response, error) {
	return f(ctx, req)
}

func (f RoundTripFunc) Stream(ctx context.Context, req Request) (Stream, error) {
	req.Stream = true
	resp, err := f(ctx, req)
	if err != nil {
		return nil, err
	}
	if resp.Stream != nil {
		return resp.Stream, nil
	}
	return NewSSEStream(string(resp.Body)), nil
}

func (f RoundTripFunc) Upload(ctx context.Context, req Request) (Response, error) {
	if req.Method == "" {
		req.Method = "POST"
	}
	return f(ctx, req)
}

func (f RoundTripFunc) Download(ctx context.Context, req Request) (Response, error) {
	if req.Method == "" {
		req.Method = "GET"
	}
	return f(ctx, req)
}

func JSONBody(value any) []byte {
	raw, _ := json.Marshal(value)
	return raw
}

func HeaderGet(headers map[string]string, names ...string) string {
	if headers == nil {
		return ""
	}
	lookup := map[string]string{}
	for key, value := range headers {
		lookup[strings.ToLower(strings.TrimSpace(key))] = strings.TrimSpace(value)
	}
	for _, name := range names {
		if value := lookup[strings.ToLower(strings.TrimSpace(name))]; value != "" {
			return value
		}
	}
	return ""
}

func ReadAll(r io.Reader) []byte {
	if r == nil {
		return nil
	}
	raw, _ := io.ReadAll(r)
	return raw
}
