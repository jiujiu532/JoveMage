package client

import "testing"

func TestEstimateCredits(t *testing.T) {
	if EstimateCredits(5, 1, "medium", "1K") != 5 {
		t.Fatal("base")
	}
	if EstimateCredits(5, 2, "medium", "1K") != 10 {
		t.Fatal("n")
	}
	if EstimateCredits(5, 1, "high", "1K") != 10 {
		t.Fatal("high")
	}
	if EstimateCredits(5, 1, "medium", "4K") != 10 {
		t.Fatal("4k")
	}
	if EstimateCredits(5, 2, "high", "4K") != 40 {
		t.Fatal("combo")
	}
}
