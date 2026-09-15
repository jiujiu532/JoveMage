package media

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/tasks"
)

// blockingImageProvider 阻塞在 Generate 直到 release 关闭或 ctx 取消，
// 用于模拟进程在任务运行中被重启的中间态。
type blockingImageProvider struct {
	release chan struct{}
}

func (p *blockingImageProvider) Generate(ctx context.Context, req ImageGenerationRequest) ([]ImageResult, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-p.release:
	}
	return []ImageResult{{Bytes: fakeMediaPayload(128), Format: "png"}}, nil
}

// durableImageTaskDomain 创建启用 Python 兼容 data/image_tasks.json 持久化的域。
func durableImageTaskDomain(t *testing.T, path string, provider ImageProvider) (*ImageTaskDomain, *tasks.Manager, BlobStore, Catalog) {
	t.Helper()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	blobs, err := NewLocalBlobStore(filepath.Join(t.TempDir(), "blobs"))
	if err != nil {
		t.Fatal(err)
	}
	catalog := NewMemoryCatalog()
	mgr := tasks.NewManager()
	domain := imageTaskDomainForTest(t, mgr, provider, blobs, catalog)
	if _, err := domain.EnableDurable(path); err != nil {
		t.Fatal(err)
	}
	return domain, mgr, blobs, catalog
}

// TestImageTaskCrossRestartPersistsCompletedTask 验证：提交 → 完成 → 模拟重启 →
// 新域恢复出 success 任务，且同一 client_task_id 重试仍幂等返回既有任务。
func TestImageTaskCrossRestartPersistsCompletedTask(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data", "image_tasks.json")

	// 第一次生命周期：提交并等待完成。
	domain1, _, blobs1, _ := durableImageTaskDomain(t, path, &FakeImageProvider{Size: 512})
	item, err := domain1.SubmitGeneration(context.Background(), imageTaskActor("user-a"),
		ImageGenerationRequest{Prompt: "a red cat", Model: "gpt-image-2", N: 1, Size: "1024x1024", Quality: "hd"},
		"client-1")
	if err != nil {
		t.Fatal(err)
	}
	if item.ID != "client-1" {
		t.Fatalf("submit id = %q", item.ID)
	}
	waitImageTaskItemTerminal(t, domain1, imageTaskActor("user-a"), "client-1")
	list, _ := domain1.ListTasks(imageTaskActor("user-a"), []string{"client-1"})
	if len(list.Items) != 1 || list.Items[0].Status != "success" || len(list.Items[0].Data) != 1 {
		t.Fatalf("pre-restart list = %#v", list.Items)
	}
	rel, _ := list.Items[0].Data[0]["rel"].(string)
	if !blobs1.Exists(rel) {
		t.Fatalf("pre-restart blob missing: %q", rel)
	}

	// durable 文件必须已落盘 success 记录。
	store, _ := NewImageTaskStore(path)
	if _, err := store.Recover(); err != nil {
		t.Fatal(err)
	}
	rec, ok := store.Get("user-a", "client-1")
	if !ok || rec["status"] != "success" {
		t.Fatalf("durable record = %#v ok=%v", rec, ok)
	}
	if rec["client_fingerprint"] == "" {
		t.Fatalf("durable record missing fingerprint: %#v", rec)
	}

	// 第二次生命周期：模拟重启，同一路径恢复。
	domain2, mgr2, blobs2, _ := durableImageTaskDomain(t, path, &FakeImageProvider{Size: 512})
	restarted, err := domain2.ListTasks(imageTaskActor("user-a"), []string{"client-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(restarted.Items) != 1 {
		t.Fatalf("restart items = %#v", restarted.Items)
	}
	got := restarted.Items[0]
	if got.ID != "client-1" || got.Status != "success" {
		t.Fatalf("restarted item = %#v", got)
	}
	if got.Model != "gpt-image-2" || got.N != 1 || got.Size != "1024x1024" || got.Quality != "hd" {
		t.Fatalf("restarted projection = %#v", got)
	}
	if len(got.Data) != 1 {
		t.Fatalf("restarted data = %#v", got.Data)
	}
	restartedRel, _ := got.Data[0]["rel"].(string)
	if restartedRel != rel {
		t.Fatalf("restarted rel %q != %q", restartedRel, rel)
	}

	// 同一 client_task_id 重试相同请求 → 幂等返回既有任务，不重复创建。
	replayed, err := domain2.SubmitGeneration(context.Background(), imageTaskActor("user-a"),
		ImageGenerationRequest{Prompt: "a red cat", Model: "gpt-image-2", N: 1, Size: "1024x1024", Quality: "hd"},
		"client-1")
	if err != nil {
		t.Fatal(err)
	}
	if replayed.ID != "client-1" || replayed.Status != "success" {
		t.Fatalf("replay = %#v", replayed)
	}
	if n := len(mgr2.Export()); n != 1 {
		t.Fatalf("mgr2 has %d tasks after replay, want 1", n)
	}
	_ = blobs2
}

// TestImageTaskCrossRestartRecoversRunningAsError 验证：提交后任务仍在运行、进程被
// 重启（新域用同一路径恢复）时，未完成任务被明确标记为 error，文案与 Python 一致。
func TestImageTaskCrossRestartRecoversRunningAsError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data", "image_tasks.json")
	provider := &blockingImageProvider{release: make(chan struct{})}

	domain1, mgr1, _, _ := durableImageTaskDomain(t, path, provider)
	if _, err := domain1.SubmitGeneration(context.Background(), imageTaskActor("user-a"),
		ImageGenerationRequest{Prompt: "cat", Model: "gpt-image-2", N: 1}, "running-1"); err != nil {
		t.Fatal(err)
	}
	// 提交已把 durable 记录落盘为 running；稍等让 worker 进入 Generate（阻塞）。
	time.Sleep(20 * time.Millisecond)
	// 直接读文件（不要调用 store.Recover，那会触发恢复改写），确认预重启状态为 running。
	records, exists, _, err := readImageTaskSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	if !exists || len(records) != 1 {
		t.Fatalf("pre-restart file records = %#v exists=%v", records, exists)
	}
	if records[0]["status"] != "running" {
		t.Fatalf("pre-restart durable status = %v, want running", records[0]["status"])
	}

	// 模拟重启：新域同一路径恢复，未完成任务 → error。
	domain2, _, _, _ := durableImageTaskDomain(t, path, &FakeImageProvider{Size: 128})
	items, err := domain2.ListTasks(imageTaskActor("user-a"), []string{"running-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(items.Items) != 1 {
		t.Fatalf("restarted items = %#v", items.Items)
	}
	got := items.Items[0]
	if got.Status != "error" {
		t.Fatalf("restarted status = %q, want error", got.Status)
	}
	if !strings.Contains(got.Error, imageTaskInterruptedMessage) {
		t.Fatalf("restarted error = %q, want interrupted message", got.Error)
	}

	// 清理：释放第一个域的阻塞 provider 并排空其 manager。
	close(provider.release)
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := mgr1.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("shutdown first manager: %v", err)
	}
}

// TestImageTaskCrossRestartRecoversFailedTask 验证：failed 任务重启后保持 error。
func TestImageTaskCrossRestartRecoversFailedTask(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data", "image_tasks.json")
	domain1, _, _, _ := durableImageTaskDomain(t, path, &FakeImageProvider{FailErr: context.DeadlineExceeded})
	if _, err := domain1.SubmitGeneration(context.Background(), imageTaskActor("user-a"),
		ImageGenerationRequest{Prompt: "cat", Model: "gpt-image-2", N: 1}, "fail-1"); err != nil {
		t.Fatal(err)
	}
	waitImageTaskItemTerminal(t, domain1, imageTaskActor("user-a"), "fail-1")

	domain2, _, _, _ := durableImageTaskDomain(t, path, &FakeImageProvider{Size: 128})
	items, err := domain2.ListTasks(imageTaskActor("user-a"), []string{"fail-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(items.Items) != 1 || items.Items[0].Status != "error" {
		t.Fatalf("restarted failed = %#v", items.Items)
	}
}

// TestImageTaskTerminalPersistFailureDoesNotFinish 验证：终态 durable Upsert 失败时
// 不得 Succeed/Fail/Stop，任务保持非终态，重启后按未完成被明确终止。
func TestImageTaskTerminalPersistFailureDoesNotFinish(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data", "image_tasks.json")
	provider := &blockingImageProvider{release: make(chan struct{})}
	domain, mgr, _, _ := durableImageTaskDomain(t, path, provider)
	if domain.durable == nil {
		t.Fatal("durable store not enabled")
	}

	failTerminal := false
	domain.durable.writeFn = func(ctx context.Context, writePath string, records []map[string]any) error {
		if failTerminal {
			return errors.New("disk full")
		}
		return writeImageTaskAtomic(ctx, writePath, records)
	}

	if _, err := domain.SubmitGeneration(context.Background(), imageTaskActor("user-a"),
		ImageGenerationRequest{Prompt: "cat", Model: "gpt-image-2", N: 1}, "term-1"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		records, exists, _, err := readImageTaskSnapshot(path)
		if err == nil && exists && len(records) == 1 && records[0]["status"] == "running" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	failTerminal = true
	close(provider.release)

	deadline = time.Now().Add(2 * time.Second)
	var list ImageTaskListResult
	for time.Now().Before(deadline) {
		var err error
		list, err = domain.ListTasks(imageTaskActor("user-a"), []string{"term-1"})
		if err != nil {
			t.Fatal(err)
		}
		if len(list.Items) == 1 && list.Items[0].Progress == "100" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if len(list.Items) != 1 {
		t.Fatalf("items = %#v", list.Items)
	}
	if isTerminalImageStatus(list.Items[0].Status) {
		t.Fatalf("task reached terminal status after durable persist failure: %#v", list.Items[0])
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := mgr.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	snaps := mgr.Export()
	if len(snaps) != 1 || snaps[0].Terminal() {
		t.Fatalf("manager snapshot after persist failure = %#v", snaps)
	}
	if list.Items[0].Status == "success" || list.Items[0].Status == "error" || list.Items[0].Status == "cancelled" {
		t.Fatalf("public status must not enter success/error/cancelled: %#v", list.Items[0])
	}

	// 磁盘仍是 running：重启按未完成明确终止，不得把失败落盘伪装成已完成。
	domain2, _, _, _ := durableImageTaskDomain(t, path, &FakeImageProvider{Size: 128})
	restarted, err := domain2.ListTasks(imageTaskActor("user-a"), []string{"term-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(restarted.Items) != 1 || restarted.Items[0].Status != "error" {
		t.Fatalf("restart after persist failure = %#v", restarted.Items)
	}
	if !strings.Contains(restarted.Items[0].Error, imageTaskInterruptedMessage) {
		t.Fatalf("restart error = %q, want interrupted message", restarted.Items[0].Error)
	}
}
