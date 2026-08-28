package media

import (
	"sort"
	"strings"
	"sync"

	"github.com/jiujiu532/jovemage/internal/jsonio"
)

type TagStore interface {
	Get(rel string) []string
	Set(rel string, tags []string) ([]string, error)
	Add(rel string, tags ...string) ([]string, error)
	Remove(rel string, tags ...string) ([]string, error)
	Delete(rel string) error
	DeleteTag(tag string) (int, error)
	List() []string
	All() map[string][]string
}

type MemoryTagStore struct {
	mu   sync.RWMutex
	data map[string][]string
}

func NewMemoryTagStore() *MemoryTagStore {
	return &MemoryTagStore{data: map[string][]string{}}
}

func (s *MemoryTagStore) Get(rel string) []string {
	normalized, err := NormalizeRelativePath(rel)
	if err != nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]string{}, s.data[normalized]...)
}

func (s *MemoryTagStore) Set(rel string, tags []string) ([]string, error) {
	normalized, err := NormalizeRelativePath(rel)
	if err != nil {
		return nil, err
	}
	cleaned := NormalizeTags(tags)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data == nil {
		s.data = map[string][]string{}
	}
	if len(cleaned) == 0 {
		delete(s.data, normalized)
		return []string{}, nil
	}
	s.data[normalized] = append([]string{}, cleaned...)
	return append([]string{}, cleaned...), nil
}

func (s *MemoryTagStore) Add(rel string, tags ...string) ([]string, error) {
	current := s.Get(rel)
	return s.Set(rel, append(current, tags...))
}

func (s *MemoryTagStore) Remove(rel string, tags ...string) ([]string, error) {
	drop := map[string]struct{}{}
	for _, tag := range NormalizeTags(tags) {
		drop[tag] = struct{}{}
	}
	current := s.Get(rel)
	kept := make([]string, 0, len(current))
	for _, tag := range current {
		if _, ok := drop[tag]; !ok {
			kept = append(kept, tag)
		}
	}
	return s.Set(rel, kept)
}

func (s *MemoryTagStore) Delete(rel string) error {
	_, err := s.Set(rel, nil)
	return err
}

func (s *MemoryTagStore) DeleteTag(tag string) (int, error) {
	wanted := strings.TrimSpace(tag)
	if wanted == "" {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	count := 0
	for rel, tags := range s.data {
		kept := make([]string, 0, len(tags))
		hit := false
		for _, item := range tags {
			if item == wanted {
				hit = true
				continue
			}
			kept = append(kept, item)
		}
		if !hit {
			continue
		}
		count++
		if len(kept) == 0 {
			delete(s.data, rel)
		} else {
			s.data[rel] = kept
		}
	}
	return count, nil
}

func (s *MemoryTagStore) List() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	seen := map[string]struct{}{}
	out := make([]string, 0)
	for _, tags := range s.data {
		for _, tag := range tags {
			if _, ok := seen[tag]; ok {
				continue
			}
			seen[tag] = struct{}{}
			out = append(out, tag)
		}
	}
	sort.Strings(out)
	return out
}

func (s *MemoryTagStore) All() map[string][]string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string][]string, len(s.data))
	for rel, tags := range s.data {
		out[rel] = append([]string{}, tags...)
	}
	return out
}

// ReplaceAll 以完整快照替换内存标签。GalleryDomain 在原子写/read-back 成功后用它
// 同步只读 Gallery cache；该方法不触及磁盘，避免再开一条 writer 路径。
func (s *MemoryTagStore) ReplaceAll(tags map[string][]string) {
	next := make(map[string][]string, len(tags))
	for rel, values := range tags {
		normalized, err := NormalizeRelativePath(rel)
		if err != nil {
			continue
		}
		if cleaned := NormalizeTags(values); len(cleaned) > 0 {
			next[normalized] = cleaned
		}
	}
	s.mu.Lock()
	s.data = next
	s.mu.Unlock()
}

// JSONTagStore 兼容旧 image_tags.json map[rel][]tag。
type JSONTagStore struct {
	path string
	mu   sync.Mutex
	mem  *MemoryTagStore
}

func OpenJSONTagStore(path string) (*JSONTagStore, error) {
	s := &JSONTagStore{path: path, mem: NewMemoryTagStore()}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

// Path 返回此 store 绑定的 image_tags.json 路径；组合根只以此路径装配写域，
// 不得从外部 DataDir 猜测。
func (s *JSONTagStore) Path() string { return s.path }

func (s *JSONTagStore) Get(rel string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mem.Get(rel)
}

func (s *JSONTagStore) List() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mem.List()
}

func (s *JSONTagStore) All() map[string][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mem.All()
}

// ReplaceAll 只更新读 cache；实际 image_tags.json 写入必须由 GalleryDomain 唯一完成。
func (s *JSONTagStore) ReplaceAll(tags map[string][]string) {
	s.mu.Lock()
	s.mem.ReplaceAll(tags)
	s.mu.Unlock()
}

// Reload 从主/备文件建立新快照。读取失败时保留既有 cache，供调用方决定是否 fail-closed。
func (s *JSONTagStore) Reload() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadLocked()
}

func (s *JSONTagStore) Set(rel string, tags []string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out, err := s.mem.Set(rel, tags)
	if err != nil {
		return nil, err
	}
	if err := s.persistLocked(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *JSONTagStore) Add(rel string, tags ...string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out, err := s.mem.Add(rel, tags...)
	if err != nil {
		return nil, err
	}
	if err := s.persistLocked(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *JSONTagStore) Remove(rel string, tags ...string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out, err := s.mem.Remove(rel, tags...)
	if err != nil {
		return nil, err
	}
	if err := s.persistLocked(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *JSONTagStore) Delete(rel string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.mem.Delete(rel); err != nil {
		return err
	}
	return s.persistLocked()
}

func (s *JSONTagStore) DeleteTag(tag string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	count, err := s.mem.DeleteTag(tag)
	if err != nil {
		return 0, err
	}
	if count == 0 {
		return 0, nil
	}
	if err := s.persistLocked(); err != nil {
		return 0, err
	}
	return count, nil
}

func (s *JSONTagStore) load() error {
	return s.loadLocked()
}

// loadLocked 替换完整 cache，不能把外部删除的 tag 残留在内存；调用方已持有 s.mu
// 或仍处于构造阶段。
func (s *JSONTagStore) loadLocked() error {
	var payload map[string]any
	err := ReadJSONFile(s.path, &payload)
	if err != nil {
		if jsonio.IsReadNotExist(err) {
			s.mem = NewMemoryTagStore()
			return nil
		}
		return err
	}
	next := NewMemoryTagStore()
	for rel, value := range payload {
		normalized, err := NormalizeRelativePath(rel)
		if err != nil {
			continue
		}
		if _, err := next.Set(normalized, asStringSlice(value)); err != nil {
			continue
		}
	}
	s.mem = next
	return nil
}

func (s *JSONTagStore) persistLocked() error {
	payload := map[string]any{}
	for rel, tags := range s.mem.All() {
		if len(tags) == 0 {
			continue
		}
		copied := make([]any, 0, len(tags))
		for _, tag := range tags {
			copied = append(copied, tag)
		}
		payload[rel] = copied
	}
	return WriteJSONFile(s.path, payload)
}

func NormalizeTags(tags []string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(tags))
	for _, tag := range tags {
		cleaned := strings.TrimSpace(tag)
		if cleaned == "" {
			continue
		}
		if _, ok := seen[cleaned]; ok {
			continue
		}
		seen[cleaned] = struct{}{}
		out = append(out, cleaned)
	}
	return out
}
