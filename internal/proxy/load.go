package proxy

// LoadGroupRegistry 从 config raw map 装载唯一 GroupRegistry。
// RegistryFromConfig 是 C2 的唯一归一化实现；该别名保留 loader 的语义名称，
// 避免组合根或迁移调用方自行复制配置解析逻辑。
func LoadGroupRegistry(raw map[string]any) *GroupRegistry {
	return RegistryFromConfig(raw)
}
