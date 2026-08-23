package channels

const (
	DefaultID = "chatgpt"
	UnknownID = "unknown"
)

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

func (d Descriptor) Public() map[string]any {
	return map[string]any{
		"id":                d.ID,
		"name":              d.Name,
		"icon":              d.Icon,
		"color":             d.Color,
		"is_default":        d.IsDefault,
		"credential_type":   d.CredentialType,
		"registerable":      d.Registerable,
		"capabilities":      append([]string(nil), d.Capabilities...),
		"enabled":           d.Enabled,
		"config_ns":         d.ConfigNS,
		"meter_kind":        d.MeterKind,
		"min_cost":          nil,
		"image_families":    append([]string(nil), d.ImageFamilies...),
		"video_families":    append([]string(nil), d.VideoFamilies...),
		"short_name":        firstNonEmpty(d.ShortName, d.Name),
		"owner":             firstNonEmpty(d.Owner, d.ID),
		"import_mode":       nilIfEmpty(d.ImportMode),
		"settings_panel":    firstNonEmpty(d.SettingsPanel, d.ID),
		"credential_field":  nilIfEmpty(d.CredentialField),
		"needs_turnstile":   d.NeedsTurnstile,
		"turnstile_sitekey": nilIfEmpty(d.TurnstileSitekey),
		"turnstile_action":  nilIfEmpty(d.TurnstileAction),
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
