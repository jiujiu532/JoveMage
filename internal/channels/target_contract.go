package channels

// 本文件定义纯 Go 图片网关重构（12-21-2api-only）的目标产品契约常量。
// 作为路由、渠道能力、删除清单与验收测试的单一事实源，避免跨包重复维护常量。

// TargetRouteSpec 描述一条对外公开的 /v1 业务接口契约。
type TargetRouteSpec struct {
	Method      string
	Path        string
	Description string
}

// TargetLineSpec 描述渠道内部的一条图片执行线路能力契约。
type TargetLineSpec struct {
	ChannelID      string
	LineID         string
	SupportsImage  bool
	SupportsEdit   bool
	SupportsQuota  bool
	Registerable   bool
}

// TargetRemovedRouteProbe 描述一条已移除、访问时必须返回 404（且禁止回落 SPA HTML）的旧路由探针。
type TargetRemovedRouteProbe struct {
	Method   string
	Path     string
	Category string
}

// TargetV1Routes 是首版唯一允许对外暴露的三条 /v1 业务接口（R2）。
var TargetV1Routes = []TargetRouteSpec{
	{Method: "GET", Path: "/v1/models", Description: "按 API Key 渠道权限列出已实现的图片模型"},
	{Method: "POST", Path: "/v1/images/generations", Description: "文生图（同步返回 OpenAI 图片结果）"},
	{Method: "POST", Path: "/v1/images/edits", Description: "参考图生成与图片编辑（同步返回 OpenAI 图片结果）"},
}

// TargetRetainedChannelIDs 是首版唯一保留的三个渠道 ID（R12、R13）。
var TargetRetainedChannelIDs = []string{
	"chatgpt",
	"vivify",
	"igly",
}

// TargetDeletedChannelIDs 是必须从产品与源码中彻底删除的四个旧渠道 ID（R11）。
var TargetDeletedChannelIDs = []string{
	"firefly",
	"gptimage2",
	"elss",
	"tokshub",
}

// TargetForbiddenCapabilities 是首版渠道与目录禁止声明或暴露的非图片能力（R1、R2）。
var TargetForbiddenCapabilities = []string{
	"chat",
	"video",
	"search",
}

// TargetChannelLines 是三渠道四线路的目标能力矩阵（R12、R13）。
var TargetChannelLines = []TargetLineSpec{
	{
		ChannelID:     "chatgpt",
		LineID:        "web",
		SupportsImage: true,
		SupportsEdit:  true,
		SupportsQuota: true,
		Registerable:  false,
	},
	{
		ChannelID:     "chatgpt",
		LineID:        "codex",
		SupportsImage: true,
		SupportsEdit:  true,
		SupportsQuota: true,
		Registerable:  false,
	},
	{
		ChannelID:     "vivify",
		LineID:        "vivify",
		SupportsImage: true,
		SupportsEdit:  false,
		SupportsQuota: true,
		Registerable:  false,
	},
	{
		ChannelID:     "igly",
		LineID:        "igly",
		SupportsImage: true,
		SupportsEdit:  false,
		SupportsQuota: true,
		Registerable:  false,
	},
}

// TargetRemovedRouteProbes 汇总所有必须移除且不得回退到前端首页的旧接口路径（AC1、AC3、AC8、AC10）。
var TargetRemovedRouteProbes = []TargetRemovedRouteProbe{
	// 已移除的 /v1 非图片或旧协议入口（AC3）
	{Method: "POST", Path: "/v1/chat/completions", Category: "removed_v1_chat"},
	{Method: "POST", Path: "/v1/responses", Category: "removed_v1_responses"},
	{Method: "POST", Path: "/v1/messages", Category: "removed_v1_messages"},
	{Method: "POST", Path: "/v1/search", Category: "removed_v1_search"},
	{Method: "POST", Path: "/v1/videos", Category: "removed_v1_video"},
	{Method: "GET", Path: "/v1/videos/task-p1-probe", Category: "removed_v1_video"},
	{Method: "GET", Path: "/v1/videos/task-p1-probe/content", Category: "removed_v1_video"},
	{Method: "POST", Path: "/v1/videos/generations", Category: "removed_v1_video"},
	{Method: "POST", Path: "/v1/ppt/generations", Category: "removed_v1_file_task"},
	{Method: "POST", Path: "/v1/psd/generations", Category: "removed_v1_file_task"},
	{Method: "GET", Path: "/v1/editable-file-tasks/task-p1-probe", Category: "removed_v1_file_task"},

	// 已移除的上游注册与打码入口（AC1）
	{Method: "GET", Path: "/api/register", Category: "removed_register"},
	{Method: "POST", Path: "/api/register/start", Category: "removed_register"},
	{Method: "GET", Path: "/api/register/events", Category: "removed_register"},
	{Method: "GET", Path: "/api/register/domain-blacklist", Category: "removed_register"},
	{Method: "GET", Path: "/api/solver/health", Category: "removed_solver"},
	{Method: "POST", Path: "/api/solver/test-solve", Category: "removed_solver"},

	// 已移除的旧多用户密钥与双后端迁移控制面入口（AC2、AC8）
	{Method: "GET", Path: "/api/auth/users", Category: "removed_legacy_users"},
	{Method: "POST", Path: "/api/auth/users", Category: "removed_legacy_users"},
	{Method: "DELETE", Path: "/api/auth/users/key-p1-probe", Category: "removed_legacy_users"},
	{Method: "GET", Path: "/api/admin/control/status", Category: "removed_migration_control"},

	// 已移除的匿名版本与公开状态/日志入口（AC10）
	{Method: "GET", Path: "/version", Category: "removed_public"},
	{Method: "GET", Path: "/public/uptime", Category: "removed_public"},
	{Method: "GET", Path: "/public/log", Category: "removed_public"},
	{Method: "GET", Path: "/public/logs", Category: "removed_public"},
	{Method: "GET", Path: "/public/stats", Category: "removed_public"},
	{Method: "GET", Path: "/public/display", Category: "removed_public"},
}
