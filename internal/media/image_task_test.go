package media

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/control"
	"github.com/jiujiu532/jovemage/internal/state"
	"github.com/jiujiu532/jovemage/internal/tasks"
)

type imageTaskDomainFlags map[string]bool

func (f imageTaskDomainFlags) DomainEnabled(domain string) bool {
	return f[domain]
}

// imageTaskDomainForTest 创建激活 DomainImageTasks owner 的图片任务域。
// owner/data 原子切换：Switch 只推进内存 active+go，这里再显式 Save 持久化，
// CanWrite 才允许数据写入。
func imageTaskDomainForTest(t *testing.T, mgr *tasks.Manager, provider ImageProvider, blobs BlobStore, catalog Catalog) *ImageTaskDomain {
	t.Helper()
	ctrl := control.NewManager([]string{control.DomainImageTasks}, imageTaskDomainFlags{control.DomainImageTasks: true})
	if err := control.NewController(ctrl, nil).Switch(control.DomainImageTasks, "image-task-test", "test"); err != nil {
		t.Fatal(err)
	}
	ctrl.SetDir(t.TempDir())
	if err := ctrl.Save(control.DomainImageTasks); err != nil {
		t.Fatal(err)
	}
	if mgr == nil {
		mgr = tasks.NewManager()
	}
	return NewImageTaskDomain(ctrl, mgr, provider, blobs, catalog)
}

func imageTaskActor(id string) ImageTaskActor {
	return ImageTaskActor{ID: id, Role: "user", RequestID: "req-1", TraceID: "trace-1"}
}

func TestFakeImageProviderLocalBytes(t *testing.T) {
	provider := &FakeImageProvider{Size: 2048}
	req := ImageGenerationRequest{Prompt: "cat", Model: "gpt-image-2", N: 2}
	results, err := provider.Generate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 {
		t.Fatalf("results = %d want 2", len(results))
	}
	for _, result := range results {
		if len(result.Bytes) != 2048 {
			t.Fatalf("bytes len = %d want 2048", len(result.Bytes))
		}
		if !strings.HasPrefix(string(result.Bytes), string(pngMagic)) {
			t.Fatalf("result does not start with PNG magic")
		}
	}
	// 确定性：同一参数再次生成必须一致。
	again, _ := provider.Generate(context.Background(), req)
	if string(again[0].Bytes) != string(results[0].Bytes) {
		t.Fatalf("fake provider output not deterministic")
	}

	// 失败注入。
	provider.FailErr = errors.New("boom")
	if _, err := provider.Generate(context.Background(), req); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("fail injection err = %v", err)
	}
}

func TestImageTaskListRedactsRunnerError(t *testing.T) {
	mgr := tasks.NewManager()
	if _, err := mgr.Restore(tasks.Snapshot{
		TaskID:       "internal-1",
		Type:         imageTaskType,
		TaskType:     imageTaskType,
		Tier:         tasks.TierLight,
		Status:       tasks.StatusFailed,
		ClientTaskID: "user-a:public-1",
		Error:        "Authorization: Bearer sk-super-secret-token-1234567890",
		CreatedAt:    time.Now().UTC(),
		UpdatedAt:    time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	domain := NewImageTaskDomain(nil, mgr, nil, nil, nil)
	list, err := domain.ListTasks(imageTaskActor("user-a"), []string{"public-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 {
		t.Fatalf("items = %#v", list.Items)
	}
	if strings.Contains(list.Items[0].Error, "sk-super-secret") || !strings.Contains(list.Items[0].Error, "[REDACTED]") {
		t.Fatalf("error not redacted: %q", list.Items[0].Error)
	}
}

func TestImageTaskSubmitRequiresOwnerGate(t *testing.T) {
	// control 为 nil → WriteNotEnabled。
	mgr := tasks.NewManager()
	domain := NewImageTaskDomain(nil, mgr, &FakeImageProvider{}, nil, nil)
	_, err := domain.SubmitGeneration(context.Background(), imageTaskActor("user-a"), ImageGenerationRequest{Prompt: "x", N: 1}, "key-1")
	var notEnabled *ImageTaskWriteNotEnabledError
	if !errors.As(err, &notEnabled) {
		t.Fatalf("nil control err = %v", err)
	}

	// owner inactive + flag off → WriteDeniedError。
	ctrl := control.NewManager([]string{control.DomainImageTasks}, imageTaskDomainFlags{})
	domain = NewImageTaskDomain(ctrl, mgr, &FakeImageProvider{}, nil, nil)
	_, err = domain.SubmitGeneration(context.Background(), imageTaskActor("user-a"), ImageGenerationRequest{Prompt: "x", N: 1}, "key-1")
	var denied *state.WriteDeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("inactive owner err = %v", err)
	}
	if len(mgr.Export()) != 0 {
		t.Fatalf("task created despite gate denial: %d", len(mgr.Export()))
	}
}

func TestImageTaskSubmitAndCompleteLoopWritesBlobAndCatalog(t *testing.T) {
	dir := t.TempDir()
	blobs, err := NewLocalBlobStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	catalog := NewMemoryCatalog()
	mgr := tasks.NewManager()
	domain := imageTaskDomainForTest(t, mgr, &FakeImageProvider{Size: 1024}, blobs, catalog)

	item, err := domain.SubmitGeneration(context.Background(), imageTaskActor("user-a"),
		ImageGenerationRequest{Prompt: "a cat", Model: "gpt-image-2", N: 1, Size: "1024x1024", Quality: "hd"},
		"client-1")
	if err != nil {
		t.Fatal(err)
	}
	if item.ID != "client-1" {
		t.Fatalf("item id = %q", item.ID)
	}
	if item.Model != "gpt-image-2" || item.N != 1 || item.Size != "1024x1024" || item.Quality != "hd" {
		t.Fatalf("item projection = %#v", item)
	}
	if item.Status != "queued" && item.Status != "running" {
		t.Fatalf("submit status = %q", item.Status)
	}

	// 轮询到 success，并检查 blob + catalog。
	deadline := time.Now().Add(3 * time.Second)
	var done ImageTaskItem
	for time.Now().Before(deadline) {
		list, err := domain.ListTasks(imageTaskActor("user-a"), []string{"client-1"})
		if err != nil {
			t.Fatal(err)
		}
		if len(list.Items) == 1 && list.Items[0].Status == "success" {
			done = list.Items[0]
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if done.Status != "success" {
		items, _ := domain.ListTasks(imageTaskActor("user-a"), nil)
		t.Fatalf("task did not succeed: %#v", items.Items)
	}
	if len(done.Data) != 1 {
		t.Fatalf("data = %#v", done.Data)
	}
	url, _ := done.Data[0]["url"].(string)
	rel, _ := done.Data[0]["rel"].(string)
	if !strings.HasPrefix(url, "/images/") || !strings.HasSuffix(url, rel) {
		t.Fatalf("url = %q rel = %q", url, rel)
	}
	if !blobs.Exists(rel) {
		t.Fatalf("blob missing at %q", rel)
	}
	payload, err := blobs.Get(rel)
	if err != nil {
		t.Fatal(err)
	}
	items := catalog.All()
	if len(items) != 1 {
		t.Fatalf("catalog entries = %d", len(items))
	}
	if items[0].Rel != rel || items[0].Size != int64(len(payload)) {
		t.Fatalf("catalog item rel=%q size=%d blob=%d", items[0].Rel, items[0].Size, len(payload))
	}
	if items[0].TaskID == "" {
		t.Fatalf("catalog task_id missing")
	}
}

func TestImageTaskSubmitIdempotentAndConflict(t *testing.T) {
	dir := t.TempDir()
	blobs, _ := NewLocalBlobStore(dir)
	catalog := NewMemoryCatalog()
	mgr := tasks.NewManager()
	domain := imageTaskDomainForTest(t, mgr, &FakeImageProvider{Size: 512}, blobs, catalog)

	req := ImageGenerationRequest{Prompt: "cat", Model: "gpt-image-2", N: 1}
	first, err := domain.SubmitGeneration(context.Background(), imageTaskActor("user-a"), req, "idem-1")
	if err != nil {
		t.Fatal(err)
	}
	// 等完成，确保后续同 key 重试不会因 tier 冲突。
	waitImageTaskItemTerminal(t, domain, imageTaskActor("user-a"), "idem-1")

	second, err := domain.SubmitGeneration(context.Background(), imageTaskActor("user-a"), req, "idem-1")
	if err != nil {
		t.Fatal(err)
	}
	if second.ID != first.ID {
		t.Fatalf("idempotent retry got different id: %s vs %s", second.ID, first.ID)
	}

	// 同 key 不同请求 → conflict。
	conflictReq := req
	conflictReq.Prompt = "dog"
	_, err = domain.SubmitGeneration(context.Background(), imageTaskActor("user-a"), conflictReq, "idem-1")
	var idem *ImageTaskIdempotencyConflictError
	if !errors.As(err, &idem) {
		t.Fatalf("conflict err = %v", err)
	}
}

func TestImageTaskOwnerIsolation(t *testing.T) {
	dir := t.TempDir()
	blobs, _ := NewLocalBlobStore(dir)
	catalog := NewMemoryCatalog()
	mgr := tasks.NewManager()
	domain := imageTaskDomainForTest(t, mgr, &FakeImageProvider{Size: 512}, blobs, catalog)

	req := ImageGenerationRequest{Prompt: "shared prompt", Model: "gpt-image-2", N: 1}
	if _, err := domain.SubmitGeneration(context.Background(), imageTaskActor("user-a"), req, "shared-key"); err != nil {
		t.Fatal(err)
	}
	waitImageTaskItemTerminal(t, domain, imageTaskActor("user-a"), "shared-key")
	// B 使用相同 client_task_id 必须能独立提交（scoped key 不同，不冲突）。
	if _, err := domain.SubmitGeneration(context.Background(), imageTaskActor("user-b"), req, "shared-key"); err != nil {
		t.Fatal(err)
	}
	waitImageTaskItemTerminal(t, domain, imageTaskActor("user-b"), "shared-key")

	listA, err := domain.ListTasks(imageTaskActor("user-a"), nil)
	if err != nil {
		t.Fatal(err)
	}
	listB, err := domain.ListTasks(imageTaskActor("user-b"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(listA.Items) != 1 || len(listB.Items) != 1 {
		t.Fatalf("A items=%d B items=%d want 1/1", len(listA.Items), len(listB.Items))
	}
	// A 查询 B 的任务 → missing。
	listARequested, _ := domain.ListTasks(imageTaskActor("user-a"), []string{"shared-key"})
	if len(listARequested.Items) != 1 || len(listARequested.MissingIDs) != 0 {
		t.Fatalf("A own task query = %#v", listARequested)
	}
}

func TestImageTaskListMissingIDs(t *testing.T) {
	dir := t.TempDir()
	blobs, _ := NewLocalBlobStore(dir)
	catalog := NewMemoryCatalog()
	mgr := tasks.NewManager()
	domain := imageTaskDomainForTest(t, mgr, &FakeImageProvider{Size: 256}, blobs, catalog)

	_, err := domain.SubmitGeneration(context.Background(), imageTaskActor("user-a"),
		ImageGenerationRequest{Prompt: "x", Model: "gpt-image-2", N: 1}, "known-1")
	if err != nil {
		t.Fatal(err)
	}
	waitImageTaskItemTerminal(t, domain, imageTaskActor("user-a"), "known-1")

	list, err := domain.ListTasks(imageTaskActor("user-a"), []string{"known-1", "missing-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 || list.Items[0].ID != "known-1" {
		t.Fatalf("items = %#v", list.Items)
	}
	if len(list.MissingIDs) != 1 || list.MissingIDs[0] != "missing-1" {
		t.Fatalf("missing_ids = %#v", list.MissingIDs)
	}
}

func TestImageTaskResumePollStub(t *testing.T) {
	dir := t.TempDir()
	blobs, _ := NewLocalBlobStore(dir)
	catalog := NewMemoryCatalog()
	mgr := tasks.NewManager()
	domain := imageTaskDomainForTest(t, mgr, &FakeImageProvider{Size: 256}, blobs, catalog)

	_, err := domain.SubmitGeneration(context.Background(), imageTaskActor("user-a"),
		ImageGenerationRequest{Prompt: "x", Model: "gpt-image-2", N: 1}, "poll-1")
	if err != nil {
		t.Fatal(err)
	}
	waitImageTaskItemTerminal(t, domain, imageTaskActor("user-a"), "poll-1")

	// 未知任务 → NotFound。
	_, err = domain.ResumePoll(context.Background(), imageTaskActor("user-a"), "nope", 30)
	var notFound *ImageTaskNotFoundError
	if !errors.As(err, &notFound) {
		t.Fatalf("unknown task err = %v", err)
	}
	// 属于 owner 的任务 → 明确 stub（400 validation）。
	_, err = domain.ResumePoll(context.Background(), imageTaskActor("user-a"), "poll-1", 30)
	var validation *ImageTaskValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("resume poll stub err = %v", err)
	}
	if !strings.Contains(err.Error(), "not supported") {
		t.Fatalf("stub message = %q", err.Error())
	}
}

func TestImageTaskFailurePath(t *testing.T) {
	dir := t.TempDir()
	blobs, _ := NewLocalBlobStore(dir)
	catalog := NewMemoryCatalog()
	mgr := tasks.NewManager()
	domain := imageTaskDomainForTest(t, mgr, &FakeImageProvider{FailErr: errors.New("upstream exploded")}, blobs, catalog)

	if _, err := domain.SubmitGeneration(context.Background(), imageTaskActor("user-a"),
		ImageGenerationRequest{Prompt: "x", Model: "gpt-image-2", N: 1}, "fail-1"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	var item ImageTaskItem
	for time.Now().Before(deadline) {
		list, _ := domain.ListTasks(imageTaskActor("user-a"), []string{"fail-1"})
		if len(list.Items) == 1 && list.Items[0].Status == "error" {
			item = list.Items[0]
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if item.Status != "error" {
		t.Fatalf("task status = %q", item.Status)
	}
	if !strings.Contains(item.Error, "upstream exploded") {
		t.Fatalf("task error = %q", item.Error)
	}
	if len(catalog.All()) != 0 {
		t.Fatalf("catalog has entries after failure: %d", len(catalog.All()))
	}
}

func TestImageTaskQuotaSummaryStub(t *testing.T) {
	domain := NewImageTaskDomain(nil, nil, nil, nil, nil)
	summary := domain.QuotaSummary()
	if summary["available"] != false || summary["total_quota"] != 0 {
		t.Fatalf("quota summary = %#v", summary)
	}
}

func waitImageTaskItemTerminal(t *testing.T, domain *ImageTaskDomain, actor ImageTaskActor, id string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		list, err := domain.ListTasks(actor, []string{id})
		if err != nil {
			t.Fatal(err)
		}
		if len(list.Items) == 1 && isTerminalImageStatus(list.Items[0].Status) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("task %q did not reach terminal state", id)
}

func isTerminalImageStatus(status string) bool {
	return status == "success" || status == "error"
}
