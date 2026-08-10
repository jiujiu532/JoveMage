package models

import (
	"fmt"
	"strings"
)

// Family identifies a kie market model family.
type Family string

const (
	FamilyGPTImage2     Family = "gpt-image-2"
	FamilyNanoBanana2   Family = "nano-banana-2"
	FamilyNanoBananaPro Family = "nano-banana-pro"
	FamilyFlux2         Family = "flux-2"
)

// ImageField is the createTask input key for reference images.
type ImageField string

const (
	FieldInputURLs ImageField = "input_urls"
	FieldImageInput ImageField = "image_input"
)

// Spec describes how a public model maps to kie runtime IDs.
type Spec struct {
	// PublicID is what clients pass as "model"
	PublicID string
	Family   Family
	// T2I / I2I are kie market model IDs
	T2I string
	I2I string
	// ImageField: input_urls (gpt/flux) or image_input (nano banana)
	ImageField ImageField
	// MaxResolution: 2K or 4K
	MaxResolution string
	// MaxImages for i2i
	MaxImages int
	// SupportsOutputFormat: nano banana family
	SupportsOutputFormat bool
	// SupportsNSFWChecker: flux
	SupportsNSFWChecker bool
	// OwnedBy for /v1/models
	OwnedBy string
}

var catalog = []Spec{
	{
		PublicID:      "gpt-image-2",
		Family:        FamilyGPTImage2,
		T2I:           "gpt-image-2-text-to-image",
		I2I:           "gpt-image-2-image-to-image",
		ImageField:    FieldInputURLs,
		MaxResolution: "4K",
		MaxImages:     16,
		OwnedBy:       "kie/gpt",
	},
	{
		PublicID:             "nano-banana-2",
		Family:               FamilyNanoBanana2,
		T2I:                  "nano-banana-2",
		I2I:                  "nano-banana-2",
		ImageField:           FieldImageInput,
		MaxResolution:        "4K",
		MaxImages:            14,
		SupportsOutputFormat: true,
		OwnedBy:              "kie/google",
	},
	{
		PublicID:             "nano-banana-pro",
		Family:               FamilyNanoBananaPro,
		T2I:                  "nano-banana-pro",
		I2I:                  "nano-banana-pro",
		ImageField:           FieldImageInput,
		MaxResolution:        "4K",
		MaxImages:            14,
		SupportsOutputFormat: true,
		OwnedBy:              "kie/google",
	},
	// aliases
	{
		PublicID:             "nano-banana",
		Family:               FamilyNanoBanana2,
		T2I:                  "nano-banana-2",
		I2I:                  "nano-banana-2",
		ImageField:           FieldImageInput,
		MaxResolution:        "4K",
		MaxImages:            14,
		SupportsOutputFormat: true,
		OwnedBy:              "kie/google",
	},
	{
		PublicID:            "flux-2",
		Family:              FamilyFlux2,
		T2I:                 "flux-2/flex-text-to-image",
		I2I:                 "flux-2/flex-image-to-image",
		ImageField:          FieldInputURLs,
		MaxResolution:       "2K",
		MaxImages:           8,
		SupportsNSFWChecker: true,
		OwnedBy:             "kie/flux",
	},
	{
		PublicID:            "flux-2-flex",
		Family:              FamilyFlux2,
		T2I:                 "flux-2/flex-text-to-image",
		I2I:                 "flux-2/flex-image-to-image",
		ImageField:          FieldInputURLs,
		MaxResolution:       "2K",
		MaxImages:           8,
		SupportsNSFWChecker: true,
		OwnedBy:             "kie/flux",
	},
}

// AllPublic returns unique public model entries (aliases collapsed to primary).
func AllPublic() []Spec {
	// Prefer primary ids for listing
	primaries := []string{"gpt-image-2", "nano-banana-2", "nano-banana-pro", "flux-2"}
	out := make([]Spec, 0, len(primaries))
	for _, id := range primaries {
		if s, ok := Resolve(id); ok {
			out = append(out, s)
		}
	}
	return out
}

// Resolve maps a client model name to Spec.
func Resolve(name string) (Spec, bool) {
	m := normalize(name)
	if m == "" {
		return Spec{}, false
	}
	// OpenAI aliases → gpt-image-2
	switch m {
	case "dall-e-2", "dall-e-3", "gpt-image-1", "gpt-image-1.5", "gpt-image-1.5-lite", "gpt-4o-image":
		m = "gpt-image-2"
	}
	for _, s := range catalog {
		if s.PublicID == m {
			return s, true
		}
	}
	// allow raw kie runtime IDs
	for _, s := range catalog {
		if s.T2I == name || s.I2I == name || s.T2I == m || s.I2I == m {
			return s, true
		}
	}
	return Spec{}, false
}

// ResolveOrDefault uses def when name empty/unknown? No — empty falls back to def; unknown returns error via ok=false.
func ResolveOrDefault(name, def string) (Spec, error) {
	if strings.TrimSpace(name) == "" {
		name = def
	}
	s, ok := Resolve(name)
	if !ok {
		// try default
		if name != def {
			if s2, ok2 := Resolve(def); ok2 {
				return s2, nil
			}
		}
		return Spec{}, fmt.Errorf("unsupported model %q (supported: gpt-image-2, nano-banana-2, nano-banana-pro, flux-2)", name)
	}
	return s, nil
}

func normalize(name string) string {
	m := strings.TrimSpace(strings.ToLower(name))
	// strip provider prefix "kie/gpt-image-2"
	if i := strings.LastIndex(m, "/"); i >= 0 {
		// keep flux-2/flex-* intact if full path matches catalog
		for _, s := range catalog {
			if strings.EqualFold(s.T2I, name) || strings.EqualFold(s.I2I, name) {
				return s.PublicID
			}
		}
		// otherwise take last segment unless it looks like flex-text-to-image
		tail := m[i+1:]
		if strings.Contains(m, "flux") {
			return "flux-2"
		}
		m = tail
	}
	return m
}

// ClampResolution enforces model max (flux=2K).
func ClampResolution(res, max string) string {
	order := map[string]int{"1K": 1, "2K": 2, "4K": 3}
	r := strings.ToUpper(strings.TrimSpace(res))
	m := strings.ToUpper(strings.TrimSpace(max))
	if r == "" {
		return "1K"
	}
	if order[r] == 0 {
		return "1K"
	}
	if order[m] > 0 && order[r] > order[m] {
		return m
	}
	return r
}

// RuntimeModel picks t2i or i2i id.
func (s Spec) RuntimeModel(i2i bool) string {
	if i2i {
		return s.I2I
	}
	return s.T2I
}
