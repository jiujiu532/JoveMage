package storage

// Memory 是测试用只读快照，不落盘、不写入。
type Memory struct {
	Accounts []map[string]any
	AuthKeys []map[string]any
	Usage    []map[string]any
}

func (m Memory) LoadAccounts() []map[string]any {
	return cloneRecords(m.Accounts)
}

func (m Memory) LoadAuthKeys() []map[string]any {
	return cloneRecords(m.AuthKeys)
}

func (m Memory) LoadChannelUsage() []map[string]any {
	return cloneRecords(m.Usage)
}

func (m Memory) QueryChannelUsage(query UsageQuery) []map[string]any {
	return FilterUsage(m.LoadChannelUsage(), query)
}

func (m Memory) Backend() BackendInfo {
	return BackendInfo{Type: BackendMemory, OK: true, Status: "healthy"}
}

func cloneRecords(items []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if item == nil {
			continue
		}
		out = append(out, cloneMap(item))
	}
	return out
}

var _ Reader = Memory{}
