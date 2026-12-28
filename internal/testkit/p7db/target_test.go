//go:build dbintegration

package p7db

import "testing"

func TestP7TargetFormat(t *testing.T) {
	for _, tc := range []struct {
		backend, dsn string
		valid        bool
	}{
		{"mysql", "user:temporary@tcp(127.0.0.1:3306)/jm_p7_1?parseTime=true&charset=utf8mb4", true},
		{"mysql", "user:temporary@tcp(127.0.0.1:3306)/default?parseTime=true&charset=utf8mb4", false},
		{"mysql", "user:temporary@tcp(example.invalid:3306)/jm_p7_1?parseTime=true&charset=utf8mb4", false},
		{"postgres", "postgres://user:temporary@127.0.0.1:5432/jm_p7_1?sslmode=disable", true},
		{"postgres", "postgres://user:temporary@127.0.0.1:5432/postgres?sslmode=disable", false},
		{"postgres", "postgres://user:temporary@127.0.0.1:5432/jm_p7_1?sslmode=disable&host=example.invalid", false},
	} {
		pattern := mysql
		if tc.backend == "postgres" {
			pattern = postgres
		}
		if pattern.MatchString(tc.dsn) != tc.valid {
			t.Errorf("unexpected %s temporary target validation result, want %t", tc.backend, tc.valid)
		}
	}
}
