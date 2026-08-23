package transport

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"
)

func TestFakeTransportRecordsAndCancels(t *testing.T) {
	t.Parallel()
	fake := NewFakeTransport(func(ctx context.Context, req Request) (Response, error) {
		if req.URL != "https://example/chat" {
			t.Fatalf("url = %s", req.URL)
		}
		return Response{Status: 200, Stream: NewPayloadStream([]string{`{"ok":true}`, "[DONE]"})}, nil
	})
	stream, err := fake.Stream(context.Background(), Request{Method: "POST", URL: "https://example/chat"})
	if err != nil {
		t.Fatal(err)
	}
	first, err := stream.Recv(context.Background())
	if err != nil || first != `{"ok":true}` {
		t.Fatalf("first = %q err=%v", first, err)
	}
	second, err := stream.Recv(context.Background())
	if err != nil || second != "[DONE]" {
		t.Fatalf("second = %q err=%v", second, err)
	}
	if _, err := stream.Recv(context.Background()); !errors.Is(err, io.EOF) {
		t.Fatalf("eof = %v", err)
	}
	if len(fake.Snapshot()) != 1 {
		t.Fatalf("calls = %+v", fake.Snapshot())
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := fake.Do(ctx, Request{URL: "https://example/x"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled do = %v", err)
	}
}

func TestSplitSSEPayloadsIgnoresComments(t *testing.T) {
	t.Parallel()
	raw := EncodeSSEPayloads([]string{`{"a":1}`, "[DONE]"})
	got := SplitSSEPayloads(raw)
	if len(got) != 2 || got[0] != `{"a":1}` || got[1] != "[DONE]" {
		t.Fatalf("payloads = %#v", got)
	}
}

func TestDeferredTransportsStayUnimplemented(t *testing.T) {
	t.Parallel()
	if _, err := (UnimplementedCurlAdapter{}).Do(context.Background(), Request{}); !errors.Is(err, ErrCurlAdapterDeferred) {
		t.Fatalf("curl = %v", err)
	}
	if _, err := (UnimplementedGoTLS{}).Stream(context.Background(), Request{}); !errors.Is(err, ErrGoTLSDeferred) {
		t.Fatalf("tls = %v", err)
	}
}

func TestPayloadStreamHonorsDelayCancel(t *testing.T) {
	t.Parallel()
	stream := NewPayloadStreamWithDelay(time.Second, []string{"slow"})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := stream.Recv(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("delay cancel = %v", err)
	}
}
