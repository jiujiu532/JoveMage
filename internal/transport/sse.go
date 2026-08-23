package transport

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"time"
)

var (
	ErrCurlAdapterDeferred = errors.New("curl_cffi transport adapter is deferred to a later slice")
	ErrGoTLSDeferred       = errors.New("go tls/http2 transport is deferred to slice 7")
)

// PayloadStream 按序吐出 SSE data payload，供 FakeTransport 使用。
type PayloadStream struct {
	mu       sync.Mutex
	payloads []string
	index    int
	delay    time.Duration
	closed   bool
}

func NewPayloadStream(payloads []string) *PayloadStream {
	return &PayloadStream{payloads: append([]string(nil), payloads...)}
}

func NewPayloadStreamWithDelay(delay time.Duration, payloads []string) *PayloadStream {
	return &PayloadStream{payloads: append([]string(nil), payloads...), delay: delay}
}

// FailingStream 先吐出若干 payload，再返回注入错误，供中途失败契约测试。
type FailingStream struct {
	mu       sync.Mutex
	payloads []string
	index    int
	fail     error
	closed   bool
}

func NewFailingStream(fail error, payloads ...string) *FailingStream {
	return &FailingStream{payloads: append([]string(nil), payloads...), fail: fail}
}

func (s *FailingStream) Recv(ctx context.Context) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return "", io.EOF
	}
	if s.index < len(s.payloads) {
		payload := s.payloads[s.index]
		s.index++
		return payload, nil
	}
	if s.fail != nil {
		return "", s.fail
	}
	return "", io.EOF
}

func (s *FailingStream) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return nil
}

func (s *PayloadStream) Recv(ctx context.Context) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if s.delay > 0 {
		timer := time.NewTimer(s.delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-timer.C:
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return "", io.EOF
	}
	if s.index >= len(s.payloads) {
		return "", io.EOF
	}
	payload := s.payloads[s.index]
	s.index++
	return payload, nil
}

func (s *PayloadStream) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return nil
}

// NewSSEStream 从完整 SSE 文本拆出 data payload。注释行（: stream-open）被忽略。
func NewSSEStream(raw string) *PayloadStream {
	return NewPayloadStream(SplitSSEPayloads(raw))
}

func SplitSSEPayloads(raw string) []string {
	text := strings.ReplaceAll(raw, "\r\n", "\n")
	blocks := strings.Split(text, "\n\n")
	out := make([]string, 0, len(blocks))
	for _, block := range blocks {
		block = strings.TrimRight(block, "\n")
		if strings.TrimSpace(block) == "" {
			continue
		}
		var data []string
		for _, line := range strings.Split(block, "\n") {
			if strings.HasPrefix(line, ":") {
				continue
			}
			if rest, ok := strings.CutPrefix(line, "data:"); ok {
				data = append(data, strings.TrimPrefix(rest, " "))
			}
		}
		if len(data) == 0 {
			continue
		}
		out = append(out, strings.Join(data, "\n"))
	}
	return out
}

func EncodeSSEPayloads(payloads []string) string {
	var b strings.Builder
	b.WriteString(": stream-open\n\n")
	for _, payload := range payloads {
		b.WriteString("data: ")
		b.WriteString(payload)
		b.WriteString("\n\n")
	}
	return b.String()
}
