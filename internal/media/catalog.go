package media

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jiujiu532/jovemage/internal/jsonio"
)

// Catalog 是媒体元数据端口。本切片的 JSON 实现只在调用方传入的 temp 路径上读写，
// 不绑定生产 data/image_index.json。
type Catalog interface {
	Get(rel string) (MediaMetadata, bool)
	Upsert(item MediaMetadata) error
	Delete(rel string) error
	All() []MediaMetadata
}

type MemoryCatalog struct {
	mu    sync.RWMutex
	items map[string]MediaMetadata
}

func NewMemoryCatalog() *MemoryCatalog {
	return &MemoryCatalog{items: map[string]MediaMetadata{}}
}

func (c *MemoryCatalog) Get(rel string) (MediaMetadata, bool) {
	normalized, err := NormalizeRelativePath(rel)
	if err != nil {
		return MediaMetadata{}, false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	item, ok := c.items[normalized]
	if !ok {
		return MediaMetadata{}, false
	}
	return cloneMetadata(item), true
}

func (c *MemoryCatalog) Upsert(item MediaMetadata) error {
	normalized, prepared, err := prepareMetadata(item)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items == nil {
		c.items = map[string]MediaMetadata{}
	}
	c.items[normalized] = prepared
	return nil
}

func (c *MemoryCatalog) Delete(rel string) error {
	normalized, err := NormalizeRelativePath(rel)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.items, normalized)
	return nil
}

func (c *MemoryCatalog) All() []MediaMetadata {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]MediaMetadata, 0, len(c.items))
	for _, item := range c.items {
		out = append(out, cloneMetadata(item))
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].CreatedAt == out[j].CreatedAt {
			return out[i].Rel > out[j].Rel
		}
		return out[i].CreatedAt > out[j].CreatedAt
	})
	return out
}

// JSONCatalog 兼容旧 image_index.json：`{"items":{rel:meta}}`，未知字段原样保留。
type JSONCatalog struct {
	path string
	mu   sync.Mutex
	mem  *MemoryCatalog
}

func OpenJSONCatalog(path string) (*JSONCatalog, error) {
	c := &JSONCatalog{path: path, mem: NewMemoryCatalog()}
	if err := c.load(); err != nil {
		return nil, err
	}
	return c, nil
}

// Path 返回此 catalog 绑定的 image_index.json 路径；组合根只以此路径装配写域，
// 不得从外部 DataDir 猜测。
func (c *JSONCatalog) Path() string { return c.path }

func (c *JSONCatalog) Get(rel string) (MediaMetadata, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mem.Get(rel)
}

func (c *JSONCatalog) All() []MediaMetadata {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mem.All()
}

// ReloadStrict 从主/备文件建立新的 catalog snapshot，并要求根 `items` 和每个 item
// 都合法。GalleryDomain 写授权使用严格模式；普通只读 Gallery 继续使用宽容 Reload，
// 单个坏 item 只被跳过，不因 legacy 脏行使整个列表不可用。
func (c *JSONCatalog) ReloadStrict() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.loadLocked(true)
}

func (c *JSONCatalog) Reload() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.loadLocked(false)
}

func (c *JSONCatalog) Upsert(item MediaMetadata) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	previous := cloneMemoryCatalog(c.mem)
	if err := c.mem.Upsert(item); err != nil {
		return err
	}
	if err := c.persistLocked(); err != nil {
		restoreCatalogMemory(c, previous, err)
		return err
	}
	return nil
}

func (c *JSONCatalog) Delete(rel string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	previous := cloneMemoryCatalog(c.mem)
	if err := c.mem.Delete(rel); err != nil {
		return err
	}
	if err := c.persistLocked(); err != nil {
		restoreCatalogMemory(c, previous, err)
		return err
	}
	return nil
}

func (c *JSONCatalog) load() error {
	return c.loadLocked(false)
}

// loadLocked 建立完整新快照，避免 reload 后保留已删除的旧 catalog item；strict=true
// 时任一坏 item 都拒绝 publish，供 GalleryDomain 写授权 fail-closed。
func (c *JSONCatalog) loadLocked(strict bool) error {
	var payload map[string]any
	err := ReadJSONFile(c.path, &payload)
	if err != nil {
		if jsonio.IsReadNotExist(err) {
			if strict {
				return fmt.Errorf("media catalog is not configured")
			}
			c.mem = NewMemoryCatalog()
			return nil
		}
		return err
	}
	next := NewMemoryCatalog()
	rawItems, ok := payload["items"].(map[string]any)
	if !ok {
		if strict {
			return fmt.Errorf("media catalog items must be an object")
		}
		rawItems = map[string]any{}
	}
	for rel, value := range rawItems {
		object, ok := value.(map[string]any)
		if !ok || object == nil {
			if strict {
				return fmt.Errorf("media catalog item %q must be an object", rel)
			}
			continue
		}
		item, err := metadataFromRaw(rel, object)
		if err != nil {
			if strict {
				return fmt.Errorf("media catalog item %q is invalid: %w", rel, err)
			}
			continue
		}
		if err := next.Upsert(item); err != nil {
			if strict {
				return fmt.Errorf("media catalog item %q cannot be loaded: %w", rel, err)
			}
			continue
		}
	}
	c.mem = next
	return nil
}

func (c *JSONCatalog) persistLocked() error {
	items := map[string]any{}
	for _, item := range c.mem.All() {
		items[item.Rel] = metadataToRaw(item)
	}
	return WriteJSONFile(c.path, map[string]any{"items": items})
}

func prepareMetadata(item MediaMetadata) (string, MediaMetadata, error) {
	rel := strings.TrimSpace(item.Rel)
	if rel == "" {
		rel = item.Path
	}
	normalized, err := NormalizeRelativePath(rel)
	if err != nil {
		return "", MediaMetadata{}, err
	}
	item.Rel = normalized
	item.Path = normalized
	name := strings.TrimSpace(item.Name)
	if name == "" {
		name = strings.TrimSpace(item.Filename)
	}
	if name == "" {
		name = path.Base(normalized)
	}
	item.Name = name
	item.Filename = name
	if item.Storage == "" {
		item.Storage = "local"
	}
	if !item.Local && !item.WebDAV && !item.StagingAvailable &&
		!item.LocalExpired && !item.RemoteExpired &&
		item.Storage != "webdav" &&
		item.ReplicaStatus != ReplicaStatusMissingLocal &&
		item.ReplicaStatus != ReplicaStatusPendingSync &&
		item.ReplicaStatus != ReplicaStatusSyncFailed &&
		item.ReplicaStatus != ReplicaStatusExpired {
		item.Local = true
	}
	if item.FirstVerifiedAtS != nil && *item.FirstVerifiedAtS > 0 {
		if strings.TrimSpace(item.FirstVerifiedAt) == "" {
			item.FirstVerifiedAt = time.Unix(*item.FirstVerifiedAtS, 0).UTC().Format(time.RFC3339)
		}
	} else if trimmed := strings.TrimSpace(item.FirstVerifiedAt); trimmed != "" {
		if parsed, parseErr := time.Parse(time.RFC3339, trimmed); parseErr == nil {
			sec := parsed.UTC().Unix()
			item.FirstVerifiedAtS = &sec
			item.FirstVerifiedAt = parsed.UTC().Format(time.RFC3339)
		}
	}
	item.Type = DetectMediaType(string(item.Type), normalized)
	if item.Date == "" {
		item.Date = DateFromRel(normalized, "")
	}
	syncProvenance(&item)
	item.Tags = NormalizeTags(item.Tags)
	item.Extra = cloneMap(item.Extra)
	return normalized, item, nil
}

func metadataFromRaw(rel string, raw map[string]any) (MediaMetadata, error) {
	itemRel := firstNonEmpty(asString(raw["rel"]), asString(raw["path"]), rel)
	local := asBoolDefault(raw["local"], true)
	webdav := asBool(raw["webdav"])
	storage := strings.ToLower(strings.TrimSpace(asString(raw["storage"])))
	if _, explicitLocal := raw["local"]; !explicitLocal && (webdav || storage == "webdav") {
		local = false
	}
	item := MediaMetadata{
		Rel:          itemRel,
		Path:         firstNonEmpty(asString(raw["path"]), itemRel),
		Name:         firstNonEmpty(asString(raw["name"]), asString(raw["filename"])),
		Filename:     firstNonEmpty(asString(raw["filename"]), asString(raw["name"])),
		URL:          asString(raw["url"]),
		ThumbnailURL: asString(raw["thumbnail_url"]),
		Size:         asInt64(raw["size"]),
		CreatedAt:    asString(raw["created_at"]),
		MTime:        asInt64(raw["mtime"]),
		Date:         asString(raw["date"]),
		Type:         MediaType(asString(raw["type"])),
		Expired:      asBool(raw["expired"]),
		Tags:         asStringSlice(raw["tags"]),
		Storage:      asString(raw["storage"]),
		Local:        local,
		WebDAV:       asBool(raw["webdav"]),
		RemoteURL:    asString(raw["remote_url"]),
		ChannelID:    firstNonEmpty(asString(raw["channel_id"]), asString(raw["channel"])),
		Model:        asString(raw["model"]),
		Operation:    asString(raw["operation"]),
		CallID:       asString(raw["call_id"]),
		TraceID:      asString(raw["trace_id"]),
		TaskID:       asString(raw["task_id"]),
		Extra:        map[string]any{},
	}
	item.Provenance = Provenance{
		ChannelID: item.ChannelID,
		Model:     item.Model,
		Operation: item.Operation,
		CallID:    item.CallID,
		TraceID:   item.TraceID,
		TaskID:    item.TaskID,
	}
	if raw["expires_in_seconds"] != nil {
		value := asInt64(raw["expires_in_seconds"])
		item.ExpiresInSeconds = &value
	}
	if raw["width"] != nil {
		value := int(asInt64(raw["width"]))
		item.Width = &value
	}
	if raw["height"] != nil {
		value := int(asInt64(raw["height"]))
		item.Height = &value
	}
	for key, value := range raw {
		if isKnownMediaField(key) {
			continue
		}
		item.Extra[key] = value
	}
	_, prepared, err := prepareMetadata(item)
	return prepared, err
}

func metadataToRaw(item MediaMetadata) map[string]any {
	out := cloneMap(item.Extra)
	if out == nil {
		out = map[string]any{}
	}
	out["rel"] = item.Rel
	out["path"] = item.Path
	out["name"] = item.Name
	out["filename"] = item.Filename
	out["size"] = item.Size
	out["created_at"] = item.CreatedAt
	out["mtime"] = item.MTime
	out["date"] = item.Date
	out["type"] = string(item.Type)
	out["expired"] = item.Expired
	out["tags"] = append([]string{}, item.Tags...)
	out["storage"] = item.Storage
	out["local"] = item.Local
	out["webdav"] = item.WebDAV
	if item.URL != "" {
		out["url"] = item.URL
	}
	if item.ThumbnailURL != "" {
		out["thumbnail_url"] = item.ThumbnailURL
	}
	if item.RemoteURL != "" {
		out["remote_url"] = item.RemoteURL
	}
	if item.ExpiresInSeconds != nil {
		out["expires_in_seconds"] = *item.ExpiresInSeconds
	}
	if item.Width != nil {
		out["width"] = *item.Width
	}
	if item.Height != nil {
		out["height"] = *item.Height
	}
	putIf(out, "channel_id", item.ChannelID)
	putIf(out, "model", item.Model)
	putIf(out, "operation", item.Operation)
	putIf(out, "call_id", item.CallID)
	putIf(out, "trace_id", item.TraceID)
	putIf(out, "task_id", item.TaskID)
	return out
}

func restoreCatalogMemory(c *JSONCatalog, previous *MemoryCatalog, err error) {
	var backup *jsonio.BackupError
	if errors.As(err, &backup) {
		// 主文件已提交：保留内存快照，避免 Gallery 读到比磁盘更旧的条目。
		return
	}
	c.mem = previous
}

func cloneMemoryCatalog(src *MemoryCatalog) *MemoryCatalog {
	out := NewMemoryCatalog()
	if src == nil {
		return out
	}
	src.mu.RLock()
	defer src.mu.RUnlock()
	if len(src.items) == 0 {
		return out
	}
	out.items = make(map[string]MediaMetadata, len(src.items))
	for rel, item := range src.items {
		out.items[rel] = cloneMetadata(item)
	}
	return out
}

func cloneMetadata(item MediaMetadata) MediaMetadata {
	item.Tags = append([]string{}, item.Tags...)
	item.Extra = cloneMap(item.Extra)
	if item.ExpiresInSeconds != nil {
		value := *item.ExpiresInSeconds
		item.ExpiresInSeconds = &value
	}
	if item.FirstVerifiedAtS != nil {
		value := *item.FirstVerifiedAtS
		item.FirstVerifiedAtS = &value
	}
	if item.RemoteExpiresInSeconds != nil {
		value := *item.RemoteExpiresInSeconds
		item.RemoteExpiresInSeconds = &value
	}
	if item.Width != nil {
		value := *item.Width
		item.Width = &value
	}
	if item.Height != nil {
		value := *item.Height
		item.Height = &value
	}
	return item
}

func cloneMap(value map[string]any) map[string]any {
	if value == nil {
		return map[string]any{}
	}
	raw, err := json.Marshal(value)
	if err != nil {
		out := make(map[string]any, len(value))
		for key, item := range value {
			out[key] = item
		}
		return out
	}
	var out map[string]any
	if err := jsonio.Unmarshal(raw, &out); err != nil || out == nil {
		return map[string]any{}
	}
	return out
}

func isKnownMediaField(key string) bool {
	switch key {
	case "rel", "path", "name", "filename", "url", "thumbnail_url", "size",
		"created_at", "mtime", "date", "type", "expired", "expires_in_seconds",
		"tags", "storage", "local", "webdav", "remote_url", "width", "height",
		"channel_id", "model", "operation", "call_id", "trace_id", "task_id":
		return true
	default:
		return false
	}
}

func putIf(out map[string]any, key, value string) {
	if strings.TrimSpace(value) != "" {
		out[key] = value
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func asString(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(typed)
	default:
		text := strings.TrimSpace(asRawString(typed))
		if text == "<nil>" {
			return ""
		}
		return text
	}
}

func asRawString(value any) string {
	raw, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	return strings.Trim(string(raw), `"`)
}

func asInt64(value any) int64 {
	switch typed := value.(type) {
	case nil:
		return 0
	case int:
		return int64(typed)
	case int64:
		return typed
	case float64:
		return int64(typed)
	case json.Number:
		n, _ := typed.Int64()
		return n
	case string:
		n := json.Number(strings.TrimSpace(typed))
		out, _ := n.Int64()
		return out
	default:
		return 0
	}
}

func asBool(value any) bool {
	return asBoolDefault(value, false)
}

func asBoolDefault(value any, fallback bool) bool {
	switch typed := value.(type) {
	case nil:
		return fallback
	case bool:
		return typed
	case float64:
		return typed != 0
	case int:
		return typed != 0
	case string:
		switch strings.ToLower(strings.TrimSpace(typed)) {
		case "1", "true", "yes", "on":
			return true
		case "0", "false", "no", "off":
			return false
		default:
			return fallback
		}
	default:
		return fallback
	}
}

func asStringSlice(value any) []string {
	switch typed := value.(type) {
	case nil:
		return nil
	case []string:
		return append([]string{}, typed...)
	case []any:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			out = append(out, asString(item))
		}
		return out
	default:
		return nil
	}
}

func syncProvenance(item *MediaMetadata) {
	if item == nil {
		return
	}
	item.ChannelID = firstNonEmpty(item.ChannelID, item.Provenance.ChannelID)
	item.Model = firstNonEmpty(item.Model, item.Provenance.Model)
	item.Operation = firstNonEmpty(item.Operation, item.Provenance.Operation)
	item.CallID = firstNonEmpty(item.CallID, item.Provenance.CallID)
	item.TraceID = firstNonEmpty(item.TraceID, item.Provenance.TraceID)
	item.TaskID = firstNonEmpty(item.TaskID, item.Provenance.TaskID)
	item.Provenance = Provenance{
		ChannelID: item.ChannelID,
		Model:     item.Model,
		Operation: item.Operation,
		CallID:    item.CallID,
		TraceID:   item.TraceID,
		TaskID:    item.TaskID,
	}
}
