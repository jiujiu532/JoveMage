package observability

import (
	"encoding/json"
	"log"
	"os"
	"sync"
	"time"
)

type Record struct {
	ID      string `json:"id"`
	Time    string `json:"time"`
	Level   string `json:"level"`
	Message string `json:"message"`
	Source  string `json:"source"`
}

type Logger struct {
	mu       sync.Mutex
	levels   map[string]struct{}
	records  []Record
	capacity int
	sequence int
	std      *log.Logger
	now      func() time.Time
}

var beijing = time.FixedZone("CST", 8*3600)

func NewLogger(levels []string) *Logger {
	logger := &Logger{
		capacity: 1000,
		std:      log.New(os.Stderr, "", 0),
		now:      func() time.Time { return time.Now().In(beijing) },
	}
	logger.SetLevels(levels)
	return logger
}

func (l *Logger) SetLevels(levels []string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	next := map[string]struct{}{}
	for _, level := range levels {
		switch level {
		case "debug", "info", "warning", "error":
			next[level] = struct{}{}
		}
	}
	if len(next) == 0 {
		next = map[string]struct{}{"info": {}, "warning": {}, "error": {}}
	}
	l.levels = next
}

func (l *Logger) Debug(message any) { l.log("debug", message) }
func (l *Logger) Info(message any)  { l.log("info", message) }
func (l *Logger) Warning(message any) {
	l.log("warning", message)
}
func (l *Logger) Error(message any) { l.log("error", message) }

func (l *Logger) Records(limit int) []Record {
	if l == nil {
		return nil
	}
	if limit <= 0 {
		limit = 200
	}
	if limit > 1000 {
		limit = 1000
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	n := len(l.records)
	if n == 0 {
		return nil
	}
	if limit > n {
		limit = n
	}
	out := make([]Record, 0, limit)
	for i := n - 1; i >= n-limit; i-- {
		out = append(out, l.records[i])
	}
	return out
}

func (l *Logger) log(level string, message any) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.levels[level]; !ok {
		return
	}
	formatted := formatMessage(message)
	l.sequence++
	record := Record{
		ID:      "runtime-" + itoa(l.sequence),
		Time:    l.now().Format("2006-01-02 15:04:05"),
		Level:   level,
		Message: formatted,
		Source:  "memory",
	}
	if l.capacity > 0 && len(l.records) >= l.capacity {
		copy(l.records, l.records[1:])
		l.records[len(l.records)-1] = record
	} else {
		l.records = append(l.records, record)
	}
	if l.std != nil {
		l.std.Printf("[%s] %s", level, formatted)
	}
}

func formatMessage(message any) string {
	sanitized := SanitizeValue(message)
	switch typed := sanitized.(type) {
	case string:
		return typed
	default:
		raw, err := json.Marshal(typed)
		if err != nil {
			return RedactAuth(asLogString(message), 4000)
		}
		return string(raw)
	}
}

func asLogString(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	default:
		raw, err := json.Marshal(value)
		if err != nil {
			return ""
		}
		return string(raw)
	}
}
