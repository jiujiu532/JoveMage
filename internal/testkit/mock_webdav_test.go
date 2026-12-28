package testkit

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMockWebDAV_CRUDAuthCountersAndHelpers(t *testing.T) {
	srv := NewMockWebDAV(t)
	srv.SetAuth("dav-user", "dav-pass-123")

	client := &http.Client{Timeout: 3 * time.Second}

	// 未携带鉴权应返回 401。
	req, _ := http.NewRequest(http.MethodOptions, srv.URL()+"/", nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("unauthenticated OPTIONS failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", resp.StatusCode)
	}
	if srv.OptionsCount() != 1 || srv.RequestCount() != 1 {
		t.Fatalf("unexpected counters: req=%d opt=%d", srv.RequestCount(), srv.OptionsCount())
	}

	// 正确 Basic Auth 执行 OPTIONS。
	req, _ = http.NewRequest(http.MethodOptions, srv.URL()+"/", nil)
	req.SetBasicAuth("dav-user", "dav-pass-123")
	resp, err = client.Do(req)
	if err != nil {
		t.Fatalf("authenticated OPTIONS failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	// 严格父目录模式下，直接建二级目录应返 409。
	req, _ = http.NewRequest("MKCOL", srv.URL()+"/root/sub/", nil)
	req.SetBasicAuth("dav-user", "dav-pass-123")
	resp, err = client.Do(req)
	if err != nil {
		t.Fatalf("MKCOL without parent failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 for missing parent dir, got %d", resp.StatusCode)
	}

	// 逐级建目录并上传对象。
	for _, dir := range []string{"/root/", "/root/sub/"} {
		req, _ = http.NewRequest("MKCOL", srv.URL()+dir, nil)
		req.SetBasicAuth("dav-user", "dav-pass-123")
		resp, err = client.Do(req)
		if err != nil {
			t.Fatalf("MKCOL %s failed: %v", dir, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("expected 201 for MKCOL %s, got %d", dir, resp.StatusCode)
		}
	}

	// 重复 MKCOL 返回 405。
	req, _ = http.NewRequest("MKCOL", srv.URL()+"/root/sub/", nil)
	req.SetBasicAuth("dav-user", "dav-pass-123")
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for duplicate MKCOL, got %d", resp.StatusCode)
	}

	payload := []byte("hello-webdav-image-bytes")
	req, _ = http.NewRequest(http.MethodPut, srv.URL()+"/root/sub/a.png", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "image/png")
	req.SetBasicAuth("dav-user", "dav-pass-123")
	resp, err = client.Do(req)
	if err != nil {
		t.Fatalf("PUT failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201, got %d", resp.StatusCode)
	}

	if !srv.HasObject("/root/sub/a.png") || !srv.HasObject("root/sub/a.png") {
		t.Fatalf("expected HasObject=true")
	}
	gotBytes, ok := srv.ObjectBytes("/root/sub/a.png")
	if !ok || !bytes.Equal(gotBytes, payload) {
		t.Fatalf("unexpected ObjectBytes: ok=%v data=%q", ok, string(gotBytes))
	}

	// HEAD & PROPFIND Depth: 0。
	req, _ = http.NewRequest(http.MethodHead, srv.URL()+"/root/sub/a.png", nil)
	req.SetBasicAuth("dav-user", "dav-pass-123")
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/png" {
		t.Fatalf("unexpected HEAD response: status=%d ct=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}

	req, _ = http.NewRequest("PROPFIND", srv.URL()+"/root/sub/a.png", nil)
	req.Header.Set("Depth", "0")
	req.SetBasicAuth("dav-user", "dav-pass-123")
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	xmlBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMultiStatus ||
		!strings.Contains(string(xmlBody), "<d:getcontentlength>") ||
		!strings.Contains(string(xmlBody), "<d:getetag>") ||
		!strings.Contains(string(xmlBody), "<d:getcontenttype>image/png</d:getcontenttype>") {
		t.Fatalf("unexpected PROPFIND response: status=%d body=%s", resp.StatusCode, string(xmlBody))
	}

	// GET 与 SeedObject / ListObjects。
	srv.SeedObject("/root/sub/b.jpg", []byte("seed-b"), "image/jpeg")
	listed := srv.ListObjects()
	if len(listed) != 2 || listed[0] != "/root/sub/a.png" || listed[1] != "/root/sub/b.jpg" {
		t.Fatalf("unexpected ListObjects: %v", listed)
	}

	req, _ = http.NewRequest(http.MethodGet, srv.URL()+"/root/sub/a.png", nil)
	req.SetBasicAuth("dav-user", "dav-pass-123")
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, payload) {
		t.Fatalf("unexpected GET response: status=%d body=%q", resp.StatusCode, string(body))
	}

	// DELETE。
	req, _ = http.NewRequest(http.MethodDelete, srv.URL()+"/root/sub/a.png", nil)
	req.SetBasicAuth("dav-user", "dav-pass-123")
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent || srv.HasObject("/root/sub/a.png") {
		t.Fatalf("expected object deleted, status=%d", resp.StatusCode)
	}

	if srv.PutCount() != 1 || srv.GetCount() != 1 || srv.HeadCount() != 1 ||
		srv.DeleteCount() != 1 || srv.MkcolCount() != 4 || srv.OptionsCount() != 2 ||
		srv.PropfindCount() != 1 {
		t.Fatalf("unexpected method counts: put=%d get=%d head=%d del=%d mkcol=%d opt=%d prop=%d",
			srv.PutCount(), srv.GetCount(), srv.HeadCount(), srv.DeleteCount(),
			srv.MkcolCount(), srv.OptionsCount(), srv.PropfindCount())
	}

	srv.ResetCounters()
	if srv.RequestCount() != 0 || srv.PutCount() != 0 || srv.GetCount() != 0 ||
		srv.HeadCount() != 0 || srv.DeleteCount() != 0 || srv.MkcolCount() != 0 ||
		srv.OptionsCount() != 0 || srv.PropfindCount() != 0 {
		t.Fatalf("ResetCounters did not clear all counters")
	}
}

func TestMockWebDAV_FaultInjectionsAndDualInstances(t *testing.T) {
	srvA := NewMockWebDAV(t)
	srvB := NewMockWebDAV(t)
	srvA.SeedDir("/data")
	srvB.SeedDir("/data")

	client := &http.Client{Timeout: 3 * time.Second}

	// 1. DropResponseAfterWrite：写入内存树后断开连接。
	srvA.SetDropResponseAfterWrite(true)
	req, _ := http.NewRequest(http.MethodPut, srvA.URL()+"/data/drop.bin", bytes.NewReader([]byte("persisted-before-drop")))
	if resp, err := client.Do(req); err == nil {
		_ = resp.Body.Close()
		t.Fatalf("expected EOF/connection drop on PUT, got status %d", resp.StatusCode)
	}
	if !srvA.HasObject("/data/drop.bin") {
		t.Fatalf("expected object written before response drop")
	}
	if srvB.HasObject("/data/drop.bin") {
		t.Fatalf("node B must be isolated from node A")
	}
	srvA.SetDropResponseAfterWrite(false)

	// 2. CorruptOnGet：GET 翻转 1 字节，但不改写底层存储。
	srvA.SetCorruptOnGet(true)
	resp, err := client.Get(srvA.URL() + "/data/drop.bin")
	if err != nil {
		t.Fatalf("corrupted GET failed unexpectedly: %v", err)
	}
	corrupted, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	orig, _ := srvA.ObjectBytes("/data/drop.bin")
	if len(corrupted) != len(orig) || bytes.Equal(corrupted, orig) {
		t.Fatalf("expected single-byte corruption on GET: orig=%x got=%x", orig, corrupted)
	}
	srvA.SetCorruptOnGet(false)

	// 3. FailPutStatus / FailGetStatus / FailDeleteStatus / Offline。
	srvA.SetFailPutStatus(http.StatusInsufficientStorage)
	req, _ = http.NewRequest(http.MethodPut, srvA.URL()+"/data/fail.bin", bytes.NewReader([]byte("x")))
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusInsufficientStorage || srvA.HasObject("/data/fail.bin") {
		t.Fatalf("expected 507 without persisting object, status=%d", resp.StatusCode)
	}
	srvA.SetFailPutStatus(0)

	srvA.SetFailGetStatus(http.StatusBadGateway)
	resp, err = client.Get(srvA.URL() + "/data/drop.bin")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("expected 502 on GET, got %d", resp.StatusCode)
	}
	srvA.SetFailGetStatus(0)

	srvA.SetFailDeleteStatus(http.StatusInternalServerError)
	req, _ = http.NewRequest(http.MethodDelete, srvA.URL()+"/data/drop.bin", nil)
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError || !srvA.HasObject("/data/drop.bin") {
		t.Fatalf("expected failed delete to keep object, status=%d", resp.StatusCode)
	}
	srvA.SetFailDeleteStatus(0)

	// 4. DropResponseAfterDelete：删除已发生但连接被切断。
	srvA.SetDropResponseAfterDelete(true)
	req, _ = http.NewRequest(http.MethodDelete, srvA.URL()+"/data/drop.bin", nil)
	if resp, err := client.Do(req); err == nil {
		_ = resp.Body.Close()
		t.Fatalf("expected connection drop on DELETE, got status %d", resp.StatusCode)
	}
	if srvA.HasObject("/data/drop.bin") {
		t.Fatalf("expected object deleted before response drop")
	}
	srvA.SetDropResponseAfterDelete(false)

	// 5. Offline 返回 503，同时不影响另一模拟节点 srvB。
	srvA.SetOffline(true)
	resp, err = client.Get(srvA.URL() + "/data/any")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when offline, got %d", resp.StatusCode)
	}
	srvA.SetOffline(false)

	// 6. SetBlockPut 与 SetPutDelay 支持并发控制和 ctx 取消。
	gate := make(chan struct{})
	srvB.SetBlockPut(gate)
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	req, _ = http.NewRequestWithContext(ctx, http.MethodPut, srvB.URL()+"/data/blocked.bin", bytes.NewReader([]byte("wait")))
	if resp, err := client.Do(req); err == nil {
		_ = resp.Body.Close()
		t.Fatalf("expected blocked PUT to time out, got status %d", resp.StatusCode)
	}
	close(gate)
	srvB.SetBlockPut(nil)

	srvB.SetPutDelay(30 * time.Millisecond)
	start := time.Now()
	req, _ = http.NewRequest(http.MethodPut, srvB.URL()+"/data/delayed.bin", bytes.NewReader([]byte("ok")))
	resp, err = client.Do(req)
	if err != nil {
		t.Fatalf("delayed PUT failed: %v", err)
	}
	_ = resp.Body.Close()
	if time.Since(start) < 25*time.Millisecond || resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected delayed 201 PUT, elapsed=%v status=%d", time.Since(start), resp.StatusCode)
	}
	srvB.SetPutDelay(0)

	// 7. 并发读写安全性。
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			p := "/data/concurrent-" + string(rune('a'+idx)) + ".bin"
			srvB.SeedObject(p, []byte("payload"), "application/octet-stream")
			_ = srvB.HasObject(p)
			_, _ = srvB.ObjectBytes(p)
			_ = srvB.ListObjects()
		}(i)
	}
	wg.Wait()
}
