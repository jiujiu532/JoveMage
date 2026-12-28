package storage

import (
	"context"
	"database/sql"
	"fmt"

	gormmysql "gorm.io/driver/mysql"
	"gorm.io/gorm"
)

func openMySQLDialector(ctx context.Context, dsn string) (gorm.Dialector, *sql.DB, error) {
	normalized, err := validateExternalDSN(BackendMySQL, dsn)
	if err != nil {
		return nil, nil, err
	}
	secrets := ExtractDSNSecrets(BackendMySQL, dsn)
	secrets = append(secrets, normalized)
	sqlDB, err := sql.Open("mysql", normalized)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: 打开 MySQL 驱动失败: %s", ErrDatabaseUnavailable, SanitizeDBError(err, secrets...))
	}
	if err := sqlDB.PingContext(ctx); err != nil {
		_ = sqlDB.Close()
		return nil, nil, fmt.Errorf("%w: 连接 MySQL 失败: %s", ErrDatabaseUnavailable, SanitizeDBError(err, secrets...))
	}
	dialector := gormmysql.New(gormmysql.Config{
		Conn:                      sqlDB,
		DefaultStringSize:         255,
		SkipInitializeWithVersion: false,
	})
	return dialector, sqlDB, nil
}
