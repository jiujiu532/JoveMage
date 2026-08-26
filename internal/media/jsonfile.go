package media

import (
	"context"

	"github.com/jiujiu532/jovemage/internal/jsonio"
)

// ReadJSONFile 读取 UTF-8 JSON；主文件损坏或缺失时回退到 `<path>.bak`。
// 数字字段经 jsonio UseNumber 解码为 json.Number，保留 >2^53 大整数精度。
// 主文件与 .bak 都不可用时返回 *jsonio.ReadError；调用方应通过
// jsonio.IsReadNotExist(err) 区分"首次初始化（可返回空）"与"数据损坏（fail-closed）"。
func ReadJSONFile(path string, dest any) error {
	_, err := jsonio.ReadJSON(path, dest)
	return err
}

// WriteJSONFile 经 jsonio.WriteJSON 原子替换主文件并同步写 `.bak` 恢复副本。
// 同一 path 的写入由 jsonio 按路径串行化，主文件与 `.bak` 始终来自同一次写入，
// 不存在两个 writer 交叉写一半的窗口。序列化保持媒体既有格式：两个空格缩进 +
// 默认 HTML 转义（与 json.MarshalIndent 行为一致）。
func WriteJSONFile(path string, value any) error {
	return jsonio.WriteJSON(context.Background(), path, value,
		jsonio.WithBackup(), jsonio.WithEscapeHTML(true))
}
