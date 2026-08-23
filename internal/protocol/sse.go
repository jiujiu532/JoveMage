package protocol

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

const StreamOpenComment = ": stream-open"

type Encoder struct {
	w       io.Writer
	failed  bool
	flusher http.Flusher
}

func NewEncoder(w io.Writer) *Encoder {
	flusher, _ := w.(http.Flusher)
	return &Encoder{w: w, flusher: flusher}
}

func PrepareSSE(w http.ResponseWriter) *Encoder {
	header := w.Header()
	header.Set("Content-Type", "text/event-stream")
	header.Set("Cache-Control", "no-cache")
	header.Set("Connection", "keep-alive")
	header.Set("X-Accel-Buffering", "no")
	return NewEncoder(w)
}

func (e *Encoder) Open() error {
	return e.writeRaw(StreamOpenComment + "\n\n")
}

func (e *Encoder) Data(value any) error {
	raw, err := marshalSSE(value)
	if err != nil {
		return err
	}
	return e.writeRaw("data: " + raw + "\n\n")
}

func (e *Encoder) Event(event string, value any) error {
	if event == "" {
		event = "message"
	}
	raw, err := marshalSSE(value)
	if err != nil {
		return err
	}
	return e.writeRaw("event: " + event + "\ndata: " + raw + "\n\n")
}

func (e *Encoder) Done() error {
	if e == nil || e.failed {
		return nil
	}
	return e.writeRaw("data: [DONE]\n\n")
}

// Error 写出 OpenAI data 错误帧；中途失败不得再发 [DONE]。
func (e *Encoder) Error(value any) error {
	if e == nil {
		return nil
	}
	e.failed = true
	return e.Data(value)
}

// ErrorEvent 写出带 event 名的错误帧（Anthropic SSE）；同样不再发 [DONE]。
func (e *Encoder) ErrorEvent(event string, value any) error {
	if e == nil {
		return nil
	}
	e.failed = true
	return e.Event(event, value)
}

func (e *Encoder) Failed() bool {
	return e != nil && e.failed
}

func (e *Encoder) writeRaw(chunk string) error {
	if e == nil || e.w == nil {
		return fmt.Errorf("sse encoder is not initialized")
	}
	if _, err := io.WriteString(e.w, chunk); err != nil {
		return err
	}
	if e.flusher != nil {
		e.flusher.Flush()
	}
	return nil
}

func marshalSSE(value any) (string, error) {
	if text, ok := value.(string); ok {
		return text, nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func EncodeOpenAI(items []any, streamErr error) string {
	var b strings.Builder
	enc := NewEncoder(&b)
	_ = enc.Open()
	for _, item := range items {
		_ = enc.Data(item)
	}
	if streamErr != nil {
		_ = enc.Error(map[string]any{
			"error": map[string]any{
				"message": streamErr.Error(),
				"type":    "server_error",
			},
		})
		return b.String()
	}
	_ = enc.Done()
	return b.String()
}
