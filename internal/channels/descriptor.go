package channels

const (
	DefaultID = "chatgpt"
	UnknownID = "unknown"
)

// Descriptor 描述一个上游图片渠道的静态元数据与运行期启用投影。
// 保留旧结构体字段以维持编译期兼容，但 Public() 严格只暴露首版纯图片网关契约字段。
type Descriptor struct {
	ID               string
	Name             string
	Icon             string
	Color            any
	IsDefault        bool
	CredentialType   string
	Registerable     bool
	Capabilities     []string
	Enabled          bool
	ConfigNS         string
	MeterKind        string
	ImageFamilies    []string
	VideoFamilies    []string
	ShortName        string
	Owner            string
	ImportMode       string
	SettingsPanel    string
	CredentialField  string
	NeedsTurnstile   bool
	TurnstileSitekey string
	TurnstileAction  string
	ImageModels      []string
	VideoModels      []string
}

func (d Descriptor) clone() Descriptor {
	out := d
	out.Capabilities = append([]string(nil), d.Capabilities...)
	out.ImageFamilies = append([]string(nil), d.ImageFamilies...)
	out.VideoFamilies = append([]string(nil), d.VideoFamilies...)
	out.ImageModels = append([]string(nil), d.ImageModels...)
	out.VideoModels = append([]string(nil), d.VideoModels...)
	return out
}

// Public 生成管理端渠道列表的公开载荷。
// 首版彻底移除上游注册、Turnstile 打码与视频能力，固定 registerable=false、needs_turnstile=false，
// 且不暴露任何 Turnstile 密钥或视频字段（R1、R2）。
func (d Descriptor) Public() map[string]any {
	return map[string]any{
		"id":               d.ID,
		"name":             d.Name,
		"icon":             d.Icon,
		"color":            d.Color,
		"is_default":       d.IsDefault,
		"credential_type":  d.CredentialType,
		"registerable":     false,
		"capabilities":     append([]string(nil), d.Capabilities...),
		"enabled":          d.Enabled,
		"config_ns":        d.ConfigNS,
		"meter_kind":       d.MeterKind,
		"min_cost":         nil,
		"image_families":   append([]string(nil), d.ImageFamilies...),
		"image_models":     append([]string(nil), d.ImageModels...),
		"short_name":       firstNonEmpty(d.ShortName, d.Name),
		"owner":            firstNonEmpty(d.Owner, d.ID),
		"import_mode":      nilIfEmpty(d.ImportMode),
		"settings_panel":   firstNonEmpty(d.SettingsPanel, d.ID),
		"credential_field": nilIfEmpty(d.CredentialField),
		"needs_turnstile":  false,
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func nilIfEmpty(value string) any {
	if value == "" {
		return nil
	}
	return value
}
