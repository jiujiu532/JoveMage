package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

// openSQLiteDialector 打开 SQLite 底层连接：
//   - readOnly=true：强制以 mode=ro + query_only(1) 打开，不注入 journal_mode=WAL 或任何写 PRAGMA，
//     保证探测陌生/旧库或在核验归属前绝不改写文件头字节、绝不生成 -wal/-shm 伴生文件（C1 / AC6）。
//   - readOnly=false：仅在确认目标为空或归属匹配后启用 WAL、busy_timeout、foreign_keys 等运行期参数。
func openSQLiteDialector(ctx context.Context, sqlitePath string, createIfMissing bool, readOnly bool) (gorm.Dialector, *sql.DB, error) {
	cleaned := filepath.Clean(strings.TrimSpace(sqlitePath))
	if cleaned == "" || cleaned == "." || cleaned == ":memory:" {
		return nil, nil, fmt.Errorf("%w: SQLite 路径不能为空或内存模式", ErrInvalidStorageConfig)
	}

	info, statErr := os.Stat(cleaned)
	if statErr == nil {
		if info.IsDir() {
			return nil, nil, fmt.Errorf("%w: SQLite 目标路径是一个目录", ErrInvalidStorageConfig)
		}
	} else if errors.Is(statErr, os.ErrNotExist) {
		if readOnly || !createIfMissing {
			return nil, nil, fmt.Errorf("%w: 已安装 SQLite 数据库文件不存在，拒绝自动新建空库", ErrTargetNotInitialized)
		}
		parent := filepath.Dir(cleaned)
		if parent != "" && parent != "." {
			if err := os.MkdirAll(parent, 0o755); err != nil {
				return nil, nil, fmt.Errorf("%w: 创建 SQLite 数据目录失败: %v", ErrDatabaseUnavailable, err)
			}
		}
	} else {
		return nil, nil, fmt.Errorf("%w: 检查 SQLite 文件状态失败: %v", ErrDatabaseUnavailable, statErr)
	}

	dsn := buildSQLiteDriverDSN(cleaned, readOnly)
	sqlDB, err := sql.Open(sqlite.DriverName, dsn)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: 打开 SQLite 驱动失败: %s", ErrDatabaseUnavailable, SanitizeDBError(err, cleaned))
	}
	if err := sqlDB.PingContext(ctx); err != nil {
		_ = sqlDB.Close()
		return nil, nil, fmt.Errorf("%w: 连接 SQLite 失败: %s", ErrDatabaseUnavailable, SanitizeDBError(err, cleaned))
	}
	return &sqlite.Dialector{
		DriverName: sqlite.DriverName,
		DSN:        dsn,
		Conn:       sqlDB,
	}, sqlDB, nil
}

// buildSQLiteDriverDSN 为 glebarez/go-sqlite 构造跨平台安全的 file: URI 连接串。
// readOnly=true 时启用 mode=ro 与 query_only(1) 避免任何磁盘写入；
// readOnly=false 时在驱动建连期一次性注入 WAL / busy_timeout / foreign_keys / synchronous / temp_store。
func buildSQLiteDriverDSN(path string, readOnly bool) string {
	slashPath := filepath.ToSlash(path)
	query := "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=temp_store(MEMORY)"
	if readOnly {
		query = "mode=ro&_pragma=busy_timeout(5000)&_pragma=query_only(1)"
	}
	parts := strings.Split(slashPath, "/")
	for i, p := range parts {
		// 保留 Windows 盘符（如 C:）不被转义为 C%3A。
		if i == 0 && len(p) == 2 && p[1] == ':' {
			continue
		}
		parts[i] = url.PathEscape(p)
	}
	return "file:" + strings.Join(parts, "/") + "?" + query
}

func osStatNotExist(path string) (os.FileInfo, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return info, os.ErrExist
}

func checkSQLiteParentWritable(path string) error {
	cleaned := filepath.Clean(path)
	for parent := filepath.Dir(cleaned); parent != "" && parent != "." && parent != filepath.Dir(parent); parent = filepath.Dir(parent) {
		info, err := os.Stat(parent)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return fmt.Errorf("%w: 无法访问 SQLite 数据目录: %v", ErrDatabaseUnavailable, err)
		}
		if !info.IsDir() {
			return fmt.Errorf("%w: SQLite 上级路径不是目录", ErrInvalidStorageConfig)
		}
		return nil
	}
	return nil
}
