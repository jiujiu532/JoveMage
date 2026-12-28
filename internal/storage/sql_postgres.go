package storage

import (
	"context"
	"database/sql"
	"fmt"

	gormpostgres "gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func openPostgresDialector(ctx context.Context, dsn string) (gorm.Dialector, *sql.DB, error) {
	normalized, err := validateExternalDSN(BackendPostgres, dsn)
	if err != nil {
		return nil, nil, err
	}
	secrets := ExtractDSNSecrets(BackendPostgres, dsn)
	secrets = append(secrets, normalized)
	sqlDB, err := sql.Open("pgx", normalized)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: 打开 PostgreSQL 驱动失败: %s", ErrDatabaseUnavailable, SanitizeDBError(err, secrets...))
	}
	if err := sqlDB.PingContext(ctx); err != nil {
		_ = sqlDB.Close()
		return nil, nil, fmt.Errorf("%w: 连接 PostgreSQL 失败: %s", ErrDatabaseUnavailable, SanitizeDBError(err, secrets...))
	}
	dialector := gormpostgres.New(gormpostgres.Config{
		Conn:                 sqlDB,
		PreferSimpleProtocol: false,
	})
	return dialector, sqlDB, nil
}
