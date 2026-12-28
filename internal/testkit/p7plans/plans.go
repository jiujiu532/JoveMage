//go:build dbintegration

// Package p7plans 仅供 P7 隔离数据库集成测试使用。
package p7plans

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit/p7db"
)

const Rows = 4099

// Channel 交错模拟已归一化、历史混合大小写、其他渠道和未归属记录。
func Channel(i int) string {
	return [...]string{"ChatGPT", "igly", "CHATGPT", "", "chatgpt", "Vivify", "igly", "vivify"}[i%8]
}

type Plans struct {
	Store            *storage.SQLStore
	table, statement string
	args             []any
	limit, offset    int
}

func Run(t *testing.T, test func(*testing.T, *Plans)) {
	backend := os.Getenv("JOVEMAGE_TEST_BACKEND")
	opts := storage.SQLOpenOptions{Backend: backend, Mode: storage.OpenModeInitializeFresh, InstanceID: "p7-plans", AppVersion: "p7"}
	switch backend {
	case storage.BackendSQLite:
		opts.SQLitePath = filepath.Join(t.TempDir(), "plans.db")
	case storage.BackendMySQL, storage.BackendPostgres:
		opts.DSN = p7db.Require(t, backend, false)
	default:
		t.Fatal("unsupported test backend")
	}
	t.Run(backend, func(t *testing.T) {
		// InitializeFresh 在任何建表前拒绝非空目标，绝不清表。
		store, err := storage.OpenSQL(t.Context(), opts)
		if err != nil {
			t.Fatal("fresh database initialization failed")
		}
		defer store.Close()
		p := &Plans{Store: store}
		// 从独立连接池的仓储查询复制实际方言和参数，不用手写近似 SQL 代替。
		err = store.DB().Callback().Query().After("gorm:query").Register("p7:page", func(tx *gorm.DB) {
			s := tx.Statement
			if page, ok := s.Clauses["LIMIT"].Expression.(clause.Limit); ok && page.Limit != nil {
				p.table, p.statement, p.args = s.Table, s.SQL.String(), slices.Clone(s.Vars)
				p.limit, p.offset = *page.Limit, page.Offset
			}
		})
		if err != nil {
			t.Fatal("query capture registration failed")
		}
		test(t, p)
	})
}

func (p *Plans) Seed(t *testing.T, table string, rows any) {
	t.Helper()
	if res := p.Store.DB().WithContext(t.Context()).CreateInBatches(rows, 100); res.Error != nil || res.RowsAffected != Rows {
		t.Fatal("sample insert failed")
	}
	analyze := "ANALYZE "
	if p.Store.BackendName() == storage.BackendMySQL {
		analyze = "ANALYZE TABLE "
	}
	if p.Store.DB().WithContext(t.Context()).Exec(analyze+table).Error != nil {
		t.Fatal("sample statistics refresh failed")
	}
}

// Report 记录优化器实际选择，扫描或额外排序不是跨库统一的失败条件。
func (p *Plans) Report(t *testing.T, name, table string, limit, offset int) {
	t.Helper()
	if p.table != table || p.limit != limit || p.offset != offset || !strings.Contains(p.statement, "ORDER BY") {
		t.Fatalf("missing bounded query: %s", name)
	}
	backend := p.Store.BackendName()
	prefix := map[string]string{"sqlite": "EXPLAIN QUERY PLAN ", "postgres": "EXPLAIN ", "mysql": "EXPLAIN FORMAT=JSON "}[backend]
	rows, err := p.Store.SQLDB().QueryContext(t.Context(), prefix+p.statement, p.args...)
	if err != nil {
		t.Fatalf("explain failed: %s", name)
	}
	defer rows.Close()
	var scan, index string
	var sort bool
	for rows.Next() {
		var detail string
		switch backend {
		case storage.BackendSQLite:
			var id, parent, unused int
			if rows.Scan(&id, &parent, &unused, &detail) != nil {
				t.Fatal("invalid sqlite plan")
			}
			if strings.HasPrefix(detail, "SCAN "+table) || strings.HasPrefix(detail, "SEARCH "+table) {
				scan = strings.ToLower(strings.Fields(detail)[0])
				if _, rest, ok := strings.Cut(detail, "INDEX "); ok {
					index = strings.Fields(rest)[0]
				}
			}
			sort = sort || strings.Contains(detail, "TEMP B-TREE")
		case storage.BackendPostgres:
			if rows.Scan(&detail) != nil {
				t.Fatal("invalid postgres plan")
			}
			if m := pgScan.FindStringSubmatch(detail); m != nil && m[3] == table {
				scan, index = strings.ToLower(strings.ReplaceAll(m[1], " ", "_")), m[2]
			}
			if _, rest, ok := strings.Cut(detail, "Bitmap Index Scan on "); ok {
				index = strings.Fields(rest)[0]
			}
			sort = sort || strings.Contains(detail, "Sort  (")
		case storage.BackendMySQL:
			var doc struct {
				Block mysqlBlock `json:"query_block"`
			}
			if rows.Scan(&detail) != nil || json.Unmarshal([]byte(detail), &doc) != nil {
				t.Fatal("invalid mysql plan")
			}
			block := doc.Block
			if block.Order != nil {
				block = *block.Order
			}
			if block.Table.Name == table {
				scan, index, sort = strings.ToLower(block.Table.Access), block.Table.Key, block.Filesort
			}
		}
	}
	if rows.Err() != nil || !regexp.MustCompile(`^[a-z_]+$`).MatchString(scan) || (index != "" && !regexp.MustCompile(`^(idx_jm_[a-z0-9_]+|PRIMARY)$`).MatchString(index)) {
		t.Fatalf("unrecognized access plan: %s", name)
	}
	if index == "" {
		index = "none"
	}
	t.Logf("P7_METRIC backend=%s query=%s rows=%d scan=%s index=%s sort=%t limit=%d offset=%d", backend, name, Rows, scan, index, sort, limit, offset)
	p.table = ""
}

var pgScan = regexp.MustCompile(`(Seq Scan|Index Scan|Index Only Scan|Bitmap Heap Scan)(?: Backward)?(?: using (\w+))? on (\w+)`)

type mysqlBlock struct {
	Order    *mysqlBlock `json:"ordering_operation"`
	Filesort bool        `json:"using_filesort"`
	Table    struct {
		Name   string `json:"table_name"`
		Access string `json:"access_type"`
		Key    string `json:"key"`
	} `json:"table"`
}
