//go:build dbintegration

// Package p7db 只校验隔离库目标，不打开连接。独立于 storage，便于包内迁移测试共用。
package p7db

import (
	"os"
	"regexp"
	"testing"
)

// 只允许固定的回环协议、临时库名和连接选项，不解析或转发额外参数。
var (
	mysql    = regexp.MustCompile(`^([a-zA-Z0-9_]+):([a-zA-Z0-9_.~-]+)@tcp\(127\.0\.0\.1:3306\)/(jm_p7_[a-z0-9_]{1,57})\?parseTime=true&charset=utf8mb4$`)
	postgres = regexp.MustCompile(`^postgres://([a-zA-Z0-9_]+):([a-zA-Z0-9_.~-]+)@127\.0\.0\.1:5432/(jm_p7_[a-z0-9_]{1,57})\?sslmode=disable$`)
)

// Require 在连接前检查 DSN；网页安装和容量测试还要逐项比对结构化字段。
func Require(t *testing.T, backend string, structured bool) string {
	t.Helper()
	pattern, key, prefix, port, tls := mysql, "MYSQL", "MYSQL", "3306", "false"
	switch backend {
	case "mysql":
	case "postgres":
		pattern, key, prefix, port, tls = postgres, "POSTGRES", "PG", "5432", "disable"
		if os.Getenv("PGSERVICE") != "" || os.Getenv("PGSERVICEFILE") != "" {
			t.Fatal("PostgreSQL service overrides not allowed in integration tests")
		}
	default:
		t.Fatal("unexpected external database backend")
	}
	dsn := os.Getenv("JOVEMAGE_TEST_" + key + "_DSN")
	parts := pattern.FindStringSubmatch(dsn)
	if parts == nil {
		t.Fatal("expected an isolated jm_p7_ loopback database with fixed options")
	}
	if structured {
		for k, want := range map[string]string{"HOST": "127.0.0.1", "PORT": port, "USER": parts[1], "PASS": parts[2], "DB": parts[3], "TLS": tls} {
			if os.Getenv("JOVEMAGE_TEST_"+prefix+"_"+k) != want {
				t.Fatalf("test database %s does not match DSN", k)
			}
		}
	}
	return dsn
}
