package logs

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
)

func TestAppendCallRedactsSecretsAndImagesInPureJSONL(t *testing.T) {
	t.Parallel()
	domain, path := newLogsDomain(t, "")

	rawAPIKey := "sk-live-app-secret-key-9876543210abcdef"
	rawAccessToken := "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiJhY2MtMSJ9.sig_secret_123"
	rawShortToken := "tok-short"
	rawCookie := "__Secure-next-auth.session-token=super_secret_cookie_val"
	rawPassword := "AdminPass!2026"
	rawProxyUser := "proxyuser:proxypass123"
	rawImageBytes := bytes.Repeat([]byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}, 32)
	rawB64 := base64.StdEncoding.EncodeToString(rawImageBytes)
	rawDataURL := "data:image/png;base64," + rawB64

	err := domain.AppendCall(context.Background(), map[string]any{
		"id":      "call-test-1",
		"summary": "POST /v1/images/generations Authorization: Bearer " + rawAPIKey + " via http://" + rawProxyUser + "@127.0.0.1:8080",
		"detail": map[string]any{
			"endpoint":       "/v1/images/generations",
			"api_key_id":     "key-alpha",
			"key_name":       "Alpha App",
			"account_id":     "token:1234567890",
			"channel":        "chatgpt",
			"line":           "web",
			"model":          "gpt-image-2",
			"status":         "success",
			"api_key":        rawAPIKey,
			"access_token":   rawAccessToken,
			"token":          rawShortToken,
			"cookie":         rawCookie,
			"password":       rawPassword,
			"proxy_url":      "http://" + rawProxyUser + "@127.0.0.1:8080",
			"proxy_source":   "account",
			"b64_json":       rawB64,
			"inline_preview": "got image " + rawDataURL,
			"bare_b64":       rawB64,
			"raw_bytes":      rawImageBytes,
		},
	})
	if err != nil {
		t.Fatalf("AppendCall error: %v", err)
	}

	persisted := string(mustReadBytes(t, path))
	if !strings.HasSuffix(persisted, "\n") {
		t.Fatalf("expected trailing newline in logs.jsonl, got %q", persisted)
	}
	lines := strings.Split(strings.TrimSuffix(persisted, "\n"), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected exactly 1 JSONL line, got %d: %q", len(lines), persisted)
	}

	testkit.AssertNoSecrets(t, "logs.jsonl persisted call", persisted,
		rawAPIKey,
		rawAccessToken,
		rawShortToken,
		rawCookie,
		rawPassword,
		rawProxyUser,
		"proxypass123",
		rawB64,
	)

	items, present := storage.ReadJSONLLogs(path)
	if !present || len(items) != 1 {
		t.Fatalf("ReadJSONLLogs items=%d present=%v", len(items), present)
	}
	detail, _ := items[0]["detail"].(map[string]any)
	if detail["api_key_id"] != "key-alpha" || detail["account_id"] != "token:1234567890" || detail["model"] != "gpt-image-2" {
		t.Fatalf("safe metadata fields must be preserved, got %#v", detail)
	}
}

func TestAppendCallAndDeleteConcurrentNoRace(t *testing.T) {
	t.Parallel()
	domain, path := newLogsDomain(t, "")

	const writers = 6
	const perWriter = 5
	var wg sync.WaitGroup
	errCh := make(chan error, writers*perWriter+writers)

	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < perWriter; i++ {
				id := fmt.Sprintf("call-w%d-i%d", worker, i)
				if err := domain.AppendCall(context.Background(), map[string]any{
					"id":      id,
					"summary": "image call",
					"detail": map[string]any{
						"status": "success",
						"model":  "gpt-image-2",
					},
				}); err != nil {
					errCh <- err
					return
				}
				if i%2 == 0 {
					if _, err := domain.Delete(context.Background(), []string{id}, WriteMeta{}, Actor{ID: "admin"}); err != nil {
						errCh <- err
						return
					}
				}
			}
		}(w)
	}
	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Fatalf("concurrent AppendCall/Delete failed: %v", err)
	}

	items, present := storage.ReadJSONLLogs(path)
	if !present {
		t.Fatal("expected logs.jsonl to exist")
	}
	// 每个 worker 写入 5 条，其中 i=0,2,4 共 3 条被删除，剩余 2 * 6 = 12 条。
	if len(items) != writers*2 {
		t.Fatalf("expected %d remaining log lines, got %d", writers*2, len(items))
	}
}

func TestAppendCallValidationAndDisabledErrors(t *testing.T) {
	t.Parallel()
	var nilDomain *LogsDomain
	var notEnabled *LogsWriteNotEnabledError
	if err := nilDomain.AppendCall(context.Background(), map[string]any{"id": "1"}); !errors.As(err, &notEnabled) {
		t.Fatalf("expected LogsWriteNotEnabledError, got %v", err)
	}

	domain, _ := newLogsDomain(t, "")
	var valErr *LogsValidationError
	if err := domain.AppendCall(context.Background(), nil); !errors.As(err, &valErr) {
		t.Fatalf("expected LogsValidationError on nil record, got %v", err)
	}
}
