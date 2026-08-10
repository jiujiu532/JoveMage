package server

import "testing"

func TestMapSize(t *testing.T) {
	if got := mapSize("1024x1024", "1:1"); got != "1:1" {
		t.Fatal(got)
	}
	if got := mapSize("16:9", "1:1"); got != "16:9" {
		t.Fatal(got)
	}
	if got := mapSize("1792x1024", "1:1"); got != "16:9" {
		t.Fatal(got)
	}
	if got := mapSize("", "3:2"); got != "3:2" {
		t.Fatal(got)
	}
}

func TestMapResolution(t *testing.T) {
	if got := mapResolution("4k", "1K"); got != "4K" {
		t.Fatal(got)
	}
	if got := mapResolution("2048", "1K"); got != "2K" {
		t.Fatal(got)
	}
}

func TestEstimateCredits(t *testing.T) {
	if estimateCredits("1K", 1) != 6 {
		t.Fatal(estimateCredits("1K", 1))
	}
	if estimateCredits("2K", 1) != 10 {
		t.Fatal(estimateCredits("2K", 1))
	}
	if estimateCredits("4K", 2) != 32 {
		t.Fatal(estimateCredits("4K", 2))
	}
}
