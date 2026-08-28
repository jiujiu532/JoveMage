package storage

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"os"
	"strings"

	"github.com/jiujiu532/jovemage/internal/jsonio"
)

// ReadJSONLLogs 只读读取 Python LogService 的 logs.jsonl。
// 返回 present=true 表示 primary 文件存在，即使文件为空或只包含坏行；
// 调用方据此决定是否使用文件优先，而不是把损坏/空文件误当成缺失而回退到内存。
// 每行必须是完整 JSON 对象；坏行和尾部未换行的半行会被跳过，不修复文件。
func ReadJSONLLogs(path string) (items []map[string]any, present bool) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	present = true
	for lineNo, part := range bytes.SplitAfter(raw, []byte{'\n'}) {
		if len(part) == 0 {
			continue
		}
		if part[len(part)-1] != '\n' {
			// 追加中断留下的尾部半行只读时跳过，绝不在 GET 路径修复文件。
			continue
		}
		line := bytes.TrimSuffix(part, []byte{'\n'})
		line = bytes.TrimSuffix(line, []byte{'\r'})
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var item map[string]any
		if err := jsonio.Unmarshal(line, &item); err != nil || item == nil {
			continue
		}
		if id, ok := item["id"].(string); !ok || strings.TrimSpace(id) == "" {
			item["id"] = legacyLogID(lineNo+1, line)
		}
		items = append(items, item)
	}
	return items, present
}

func legacyLogID(lineNo int, line []byte) string {
	sum := sha1.Sum([]byte(fmt.Sprintf("%d:%s", lineNo, line)))
	return hex.EncodeToString(sum[:])[:24]
}
