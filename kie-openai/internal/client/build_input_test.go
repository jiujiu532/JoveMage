package client

import (
	"testing"

	"github.com/jiujiu532/kie-openai/internal/models"
)

func TestBuildInputGPT2T2I(t *testing.T) {
	s, _ := models.Resolve("gpt-image-2")
	in, err := BuildInput(s, "hello", "1:1", "2K", "png", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if in["prompt"] != "hello" || in["aspect_ratio"] != "1:1" || in["resolution"] != "2K" {
		t.Fatalf("%v", in)
	}
	if _, ok := in["input_urls"]; ok {
		t.Fatal("t2i should not set input_urls")
	}
}

func TestBuildInputGPT2I2I(t *testing.T) {
	s, _ := models.Resolve("gpt-image-2")
	in, err := BuildInput(s, "edit", "16:9", "1K", "", []string{"https://a.png"}, true)
	if err != nil {
		t.Fatal(err)
	}
	urls, ok := in["input_urls"].([]string)
	if !ok || len(urls) != 1 {
		t.Fatalf("%v", in)
	}
}

func TestBuildInputNanoBanana(t *testing.T) {
	s, _ := models.Resolve("nano-banana-2")
	in, err := BuildInput(s, "banana", "1:1", "1K", "png", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if in["output_format"] != "png" {
		t.Fatalf("output_format=%v", in["output_format"])
	}
	if _, ok := in["image_input"]; !ok {
		t.Fatal("expected image_input array")
	}
	in2, err := BuildInput(s, "edit", "1:1", "1K", "jpg", []string{"https://a.png"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := in2["image_input"]; !ok {
		t.Fatal("i2i needs image_input")
	}
	if _, ok := in2["input_urls"]; ok {
		t.Fatal("nano should not use input_urls")
	}
}

func TestBuildInputFluxClamp(t *testing.T) {
	s, _ := models.Resolve("flux-2")
	in, err := BuildInput(s, "flux", "1:1", "4K", "", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if in["resolution"] != "2K" {
		t.Fatalf("flux max 2K, got %v", in["resolution"])
	}
	if in["nsfw_checker"] != false {
		t.Fatalf("nsfw_checker=%v", in["nsfw_checker"])
	}
}
