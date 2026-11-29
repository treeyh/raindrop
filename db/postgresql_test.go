package db

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/treeyh/raindrop/config"
	"github.com/treeyh/raindrop/consts"
	"github.com/treeyh/raindrop/logger"
	"github.com/treeyh/raindrop/model"
)

type fakeCountRow struct {
	count int
	err   error
}

func (r fakeCountRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*(dest[0].(*int)) = r.count
	return nil
}

type capturingPgClient struct {
	fakePgClient
	lastQuerySQL  string
	lastQueryArgs []any
	countRow      *fakeCountRow
}

func (c *capturingPgClient) QueryRow(_ context.Context, sqlStr string, args ...any) pgx.Row {
	c.queryCalls++
	c.lastQuerySQL = sqlStr
	c.lastQueryArgs = args
	if c.countRow != nil {
		return *c.countRow
	}
	return c.row
}

func TestPostgreSqlGetBeforeWorkerNoRowsReturnsNil(t *testing.T) {
	client := &capturingPgClient{
		fakePgClient: fakePgClient{
			row: fakePgRow{err: pgx.ErrNoRows},
		},
	}
	pg := &PostgreSqlDb{conn: client}
	prevLog := log
	log = logger.New(silentWriter{}, logger.Error, false)
	t.Cleanup(func() { log = prevLog })
	pg.InitSql("soc_raindrop_worker")

	w, err := pg.GetBeforeWorker(context.Background(), "127.0.0.1#8080#2#aa:bb")
	if err != nil {
		t.Fatalf("expected nil error on pgx.ErrNoRows, got %v", err)
	}
	if w != nil {
		t.Fatalf("expected nil worker on pgx.ErrNoRows, got %+v", w)
	}
}

func TestPostgreSqlExistTableChecksCurrentSchema(t *testing.T) {
	client := &capturingPgClient{
		countRow: &fakeCountRow{count: 1},
	}
	pg := &PostgreSqlDb{conn: client}
	prevLog := log
	log = logger.New(silentWriter{}, logger.Error, false)
	t.Cleanup(func() { log = prevLog })
	pg.InitSql("custom_worker")

	exist, err := pg.ExistTable(context.Background())
	if err != nil {
		t.Fatalf("ExistTable failed: %v", err)
	}
	if !exist {
		t.Fatal("expected ExistTable to return true when count == 1")
	}
	if !strings.Contains(strings.ToLower(client.lastQuerySQL), "current_schema()") {
		t.Fatalf("ExistTable SQL must filter by current_schema(), got: %s", client.lastQuerySQL)
	}
}

func TestPostgreSqlInitSqlUsesTableScopedIndexes(t *testing.T) {
	pg := &PostgreSqlDb{}
	pg.InitSql("custom_worker_tbl")

	if !strings.Contains(pg.createTableSql, `CREATE INDEX IF NOT EXISTS "idx_custom_worker_tbl_hb_time"`) {
		t.Fatalf("expected table-scoped IF NOT EXISTS hb_time index, got:\n%s", pg.createTableSql)
	}
	if !strings.Contains(pg.createTableSql, `CREATE INDEX IF NOT EXISTS "idx_custom_worker_tbl_code"`) {
		t.Fatalf("expected table-scoped IF NOT EXISTS code index, got:\n%s", pg.createTableSql)
	}
	if strings.Contains(pg.createTableSql, "idx_soc_raindrop_worker_") {
		t.Fatalf("custom table DDL must not hardcode default table index names:\n%s", pg.createTableSql)
	}
}

func TestInitPostgreSqlDbAcceptsPrefixedURL(t *testing.T) {
	prevPool := _pgDbPool
	prevDb := Db
	prevLog := log
	prevTable := tableName
	t.Cleanup(func() {
		if _pgDbPool != nil && _pgDbPool != prevPool {
			_pgDbPool.Close()
		}
		_pgDbPool = prevPool
		Db = prevDb
		log = prevLog
		tableName = prevTable
	})

	rawURL := "postgres://user:pass@127.0.0.1:1/testdb?connect_timeout=1"
	cfg, parseErr := pgxpool.ParseConfig(normalizePostgresURL(rawURL))
	if parseErr != nil {
		t.Fatalf("ParseConfig failed on normalized postgres:// URL: %v", parseErr)
	}
	cc := cfg.ConnConfig
	if cc.User != "user" || cc.Password != "pass" || cc.Host != "127.0.0.1" || cc.Port != 1 || cc.Database != "testdb" {
		t.Fatalf("unexpected parsed ConnConfig (possible duplicated postgres:// prefix): user=%q pass=%q host=%q port=%d db=%q",
			cc.User, cc.Password, cc.Host, cc.Port, cc.Database)
	}

	_pgDbPool = nil
	err := InitPostgreSqlDb(context.Background(), config.RainDropDbConfig{
		DbType: consts.DbTypePostgreSQL,
		DbUrl:  rawURL,
	}, logger.New(silentWriter{}, logger.Error, false))
	if err == nil {
		t.Fatal("expected connection error against closed port 1, got nil")
	}
	if _pgDbPool != nil {
		t.Fatal("expected _pgDbPool to stay nil (closed without leaking) when Ping fails")
	}
}

func TestNormalizePostgresURL(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "postgres scheme preserved",
			in:   "postgres://user:pass@localhost:5432/mydb",
			want: "postgres://user:pass@localhost:5432/mydb",
		},
		{
			name: "postgresql scheme preserved",
			in:   "postgresql://user:pass@localhost:5432/mydb?sslmode=disable",
			want: "postgresql://user:pass@localhost:5432/mydb?sslmode=disable",
		},
		{
			name: "uppercase postgres scheme normalized to lowercase for pgx",
			in:   "  POSTGRES://user:pass@localhost:5432/mydb  ",
			want: "postgres://user:pass@localhost:5432/mydb",
		},
		{
			name: "mixed-case postgresql scheme normalized to lowercase for pgx",
			in:   "  PostgreSQL://user:pass@localhost:5432/mydb?sslmode=disable  ",
			want: "postgresql://user:pass@localhost:5432/mydb?sslmode=disable",
		},
		{
			name: "legacy scheme-less URL gets postgres prefix",
			in:   "user:pass@127.0.0.1:5432/mydb",
			want: "postgres://user:pass@127.0.0.1:5432/mydb",
		},
		{
			name: "legacy scheme-less URL with query params gets postgres prefix",
			in:   "user:pass@127.0.0.1:5432/mydb?sslmode=disable",
			want: "postgres://user:pass@127.0.0.1:5432/mydb?sslmode=disable",
		},
		{
			name: "libpq key-value DSN preserved",
			in:   "host=127.0.0.1 port=5432 user=proot dbname=test sslmode=disable",
			want: "host=127.0.0.1 port=5432 user=proot dbname=test sslmode=disable",
		},
		{
			name: "libpq key-value DSN with at-sign in password preserved",
			in:   "host=127.0.0.1 port=5432 user=proot password=p@ssword dbname=test sslmode=disable",
			want: "host=127.0.0.1 port=5432 user=proot password=p@ssword dbname=test sslmode=disable",
		},
		{
			name: "libpq key-value DSN with spaces around equals preserved",
			in:   "host = 127.0.0.1 port = 5432 user = proot password = p@ssword dbname = test",
			want: "host = 127.0.0.1 port = 5432 user = proot password = p@ssword dbname = test",
		},
		{
			name: "empty string",
			in:   "   ",
			want: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := normalizePostgresURL(tc.in)
			if got != tc.want {
				t.Fatalf("normalizePostgresURL(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if got != "" {
				if _, err := pgxpool.ParseConfig(got); err != nil {
					t.Fatalf("pgxpool.ParseConfig(%q) failed: %v", got, err)
				}
			}
		})
	}
}

func TestInitPostgreSqlScriptSchemaConsistency(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "sql", "init_postgresql.sql"))
	if err != nil {
		t.Fatalf("failed to read init_postgresql.sql: %v", err)
	}
	content := strings.ToLower(string(data))
	if strings.Contains(content, `"del_flag"`) && strings.Contains(content, "bool") {
		t.Fatalf("init_postgresql.sql del_flag must be smallint default 2 (not bool) to match code queries:\n%s", string(data))
	}
	if !strings.Contains(content, "create index if not exists") {
		t.Fatalf("init_postgresql.sql indexes should use IF NOT EXISTS:\n%s", string(data))
	}
}

type fakeScalarRow struct {
	val any
	err error
}

func (r fakeScalarRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	switch d := dest[0].(type) {
	case *time.Time:
		*d = r.val.(time.Time)
	case *string:
		*d = r.val.(string)
	case *int:
		*d = r.val.(int)
	case *int64:
		switch v := r.val.(type) {
		case int64:
			*d = v
		case int:
			*d = int64(v)
		}
	}
	return nil
}

type fakePgRows struct {
	pgx.Rows
	workers []model.RaindropWorker
	idx     int
	scanErr error
	rowsErr error
	closed  bool
}

func (r *fakePgRows) Next() bool {
	if r.idx < len(r.workers) {
		r.idx++
		return true
	}
	return false
}

func (r *fakePgRows) Scan(dest ...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	w := r.workers[r.idx-1]
	*(dest[0].(*int64)) = w.Id
	*(dest[1].(*string)) = w.Code
	*(dest[2].(*consts.TimeUnit)) = w.TimeUnit
	*(dest[3].(*time.Time)) = w.HeartbeatTime
	*(dest[4].(*time.Time)) = w.CreateTime
	*(dest[5].(*time.Time)) = w.UpdateTime
	*(dest[6].(*int64)) = w.Version
	*(dest[7].(*int)) = w.DelFlag
	return nil
}

func (r *fakePgRows) Close() { r.closed = true }

func (r *fakePgRows) Err() error { return r.rowsErr }

type fakePgTx struct {
	pgx.Tx
	execFn     func(sql string) (pgconn.CommandTag, error)
	commitErr  error
	committed  bool
	rolledBack bool
}

func (tx *fakePgTx) Exec(_ context.Context, sqlStr string, _ ...any) (pgconn.CommandTag, error) {
	if tx.execFn != nil {
		return tx.execFn(sqlStr)
	}
	return pgconn.NewCommandTag("OK"), nil
}

func (tx *fakePgTx) Commit(context.Context) error {
	if tx.commitErr != nil {
		return tx.commitErr
	}
	tx.committed = true
	return nil
}

func (tx *fakePgTx) Rollback(context.Context) error {
	tx.rolledBack = true
	return nil
}

type dynamicPgClient struct {
	execFn     func(sql string) (pgconn.CommandTag, error)
	queryFn    func(sql string) (pgx.Rows, error)
	queryRowFn func(sql string) pgx.Row
	beginFn    func() (pgx.Tx, error)
}

func (c *dynamicPgClient) Exec(_ context.Context, sqlStr string, _ ...any) (pgconn.CommandTag, error) {
	return c.execFn(sqlStr)
}
func (c *dynamicPgClient) Query(_ context.Context, sqlStr string, _ ...any) (pgx.Rows, error) {
	return c.queryFn(sqlStr)
}
func (c *dynamicPgClient) QueryRow(_ context.Context, sqlStr string, _ ...any) pgx.Row {
	return c.queryRowFn(sqlStr)
}
func (c *dynamicPgClient) Begin(context.Context) (pgx.Tx, error) {
	return c.beginFn()
}

func TestPostgreSqlDbCRUDPaths(t *testing.T) {
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)

	prevLog := log
	log = logger.New(silentWriter{}, logger.Error, false)
	t.Cleanup(func() { log = prevLog })

	client := &dynamicPgClient{}
	pg := &PostgreSqlDb{conn: client}
	pg.InitSql("soc_raindrop_worker")

	// GetNowTime：成功 & 失败
	client.queryRowFn = func(string) pgx.Row { return fakeScalarRow{val: now} }
	gotNow, err := pg.GetNowTime(ctx)
	if err != nil || !gotNow.Equal(now) {
		t.Fatalf("GetNowTime = (%v, %v), want (%v, nil)", gotNow, err, now)
	}
	client.queryRowFn = func(string) pgx.Row { return fakeScalarRow{err: errors.New("pg now fail")} }
	if _, err := pg.GetNowTime(ctx); err == nil {
		t.Fatal("expected GetNowTime error")
	}

	// getDatabaseName：成功 & 失败
	client.queryRowFn = func(string) pgx.Row { return fakeScalarRow{val: "raindrop_db"} }
	if name := pg.getDatabaseName(ctx); name != "raindrop_db" {
		t.Fatalf("getDatabaseName = %q, want raindrop_db", name)
	}
	client.queryRowFn = func(string) pgx.Row { return fakeScalarRow{err: errors.New("db name fail")} }
	if name := pg.getDatabaseName(ctx); name != "" {
		t.Fatalf("getDatabaseName on err = %q, want empty", name)
	}

	// ExistTable 报错路径
	client.queryRowFn = func(string) pgx.Row { return fakeScalarRow{err: errors.New("pg_tables fail")} }
	if _, err := pg.ExistTable(ctx); err == nil {
		t.Fatal("expected ExistTable error")
	}

	// InitTableWorkers：beginId > endId、ExistTable 失败、countWorkersInRange 失败、DDL 普通报错、DDL 并发冲突但二次 ExistTable=false、Insert 失败、成功
	if err := pg.InitTableWorkers(ctx, 5, 1); err == nil {
		t.Fatal("expected error when beginId > endId")
	}

	client.queryRowFn = func(string) pgx.Row { return fakeScalarRow{err: errors.New("exist err")} }
	if err := pg.InitTableWorkers(ctx, 1, 2); err == nil {
		t.Fatal("expected error when ExistTable fails")
	}

	// 表存在但区间计数查询失败
	client.queryRowFn = func(s string) pgx.Row {
		if strings.Contains(s, "pg_tables") {
			return fakeScalarRow{val: 1}
		}
		return fakeScalarRow{err: errors.New("count range err")}
	}
	if err := pg.InitTableWorkers(ctx, 1, 2); err == nil {
		t.Fatal("expected error when countWorkersInRange fails")
	}

	// 表不存在：DDL 普通报错（非 23505/42P07）直接返回
	client.queryRowFn = func(string) pgx.Row { return fakeScalarRow{val: 0} }
	client.execFn = func(s string) (pgconn.CommandTag, error) {
		if strings.Contains(s, "CREATE TABLE") {
			return pgconn.CommandTag{}, errors.New("ddl err")
		}
		return pgconn.NewCommandTag("OK"), nil
	}
	if err := pg.InitTableWorkers(ctx, 1, 2); err == nil {
		t.Fatal("expected DDL error")
	}

	// 表不存在：DDL 返回 42P07 但二次 ExistTable 仍返回 false，不得吞错
	client.execFn = func(s string) (pgconn.CommandTag, error) {
		if strings.Contains(s, "CREATE TABLE") {
			return pgconn.CommandTag{}, &pgconn.PgError{Code: "42P07", Message: "duplicate table"}
		}
		return pgconn.NewCommandTag("OK"), nil
	}
	if err := pg.InitTableWorkers(ctx, 1, 2); err == nil {
		t.Fatal("expected error when concurrent create conflict still has ExistTable=false")
	}

	// 表不存在：INSERT 报错
	client.execFn = func(s string) (pgconn.CommandTag, error) {
		if strings.Contains(s, "INSERT INTO") {
			return pgconn.CommandTag{}, errors.New("insert err")
		}
		return pgconn.NewCommandTag("OK"), nil
	}
	if err := pg.InitTableWorkers(ctx, 1, 2); err == nil {
		t.Fatal("expected INSERT error")
	}

	// 表不存在：成功建表并幂等插入
	client.execFn = func(string) (pgconn.CommandTag, error) { return pgconn.NewCommandTag("INSERT 0 3"), nil }
	if err := pg.InitTableWorkers(ctx, 1, 3); err != nil {
		t.Fatalf("expected InitTableWorkers success, got %v", err)
	}

	// GetBeforeWorker：命中 & 非 NoRows 报错
	sample := &model.RaindropWorker{
		Id: 4, Code: "pg-node", TimeUnit: consts.TimeUnitSecond,
		HeartbeatTime: now, CreateTime: now, UpdateTime: now, Version: 7, DelFlag: 2,
	}
	client.queryRowFn = func(string) pgx.Row { return fakePgRow{worker: sample} }
	bw, err := pg.GetBeforeWorker(ctx, "pg-node")
	if err != nil || bw == nil || bw.Id != 4 {
		t.Fatalf("GetBeforeWorker hit = (%+v, %v)", bw, err)
	}
	client.queryRowFn = func(string) pgx.Row { return fakePgRow{err: errors.New("pg io err")} }
	if _, err := pg.GetBeforeWorker(ctx, "pg-node"); err == nil {
		t.Fatal("expected GetBeforeWorker IO error")
	}

	// QueryFreeWorkers：多行成功、Query 报错、Scan 报错
	pgRows := &fakePgRows{workers: []model.RaindropWorker{*sample}}
	client.queryFn = func(string) (pgx.Rows, error) { return pgRows, nil }
	list, err := pg.QueryFreeWorkers(ctx, now)
	if err != nil || len(list) != 1 || !pgRows.closed {
		t.Fatalf("QueryFreeWorkers = (%d, %v, closed=%v)", len(list), err, pgRows.closed)
	}
	client.queryFn = func(string) (pgx.Rows, error) { return nil, errors.New("query err") }
	if _, err := pg.QueryFreeWorkers(ctx, now); err == nil {
		t.Fatal("expected QueryFreeWorkers query error")
	}
	errRows := &fakePgRows{workers: []model.RaindropWorker{*sample}, scanErr: errors.New("scan err")}
	client.queryFn = func(string) (pgx.Rows, error) { return errRows, nil }
	if _, err := pg.QueryFreeWorkers(ctx, now); err == nil || !errRows.closed {
		t.Fatalf("expected QueryFreeWorkers scan error with rows closed, err=%v closed=%v", err, errRows.closed)
	}

	// ActivateWorker：Exec 报错、count!=1、成功、成功但回查失败降级
	client.execFn = func(string) (pgconn.CommandTag, error) { return pgconn.CommandTag{}, errors.New("exec fail") }
	if _, err := pg.ActivateWorker(ctx, 4, "pg-node", 2, 6); err == nil {
		t.Fatal("expected ActivateWorker exec error")
	}
	client.execFn = func(string) (pgconn.CommandTag, error) { return pgconn.NewCommandTag("UPDATE 0"), nil }
	if aw, err := pg.ActivateWorker(ctx, 4, "pg-node", 2, 6); aw != nil || err != nil {
		t.Fatalf("expected (nil, nil) on ActivateWorker CAS miss, got (%+v, %v)", aw, err)
	}
	client.execFn = func(string) (pgconn.CommandTag, error) { return pgconn.NewCommandTag("UPDATE 1"), nil }
	client.queryRowFn = func(string) pgx.Row { return fakePgRow{worker: sample} }
	if aw, err := pg.ActivateWorker(ctx, 4, "pg-node", 2, 6); err != nil || aw == nil || aw.Id != 4 {
		t.Fatalf("ActivateWorker success = (%+v, %v)", aw, err)
	}
	client.queryRowFn = func(string) pgx.Row { return fakePgRow{err: errors.New("readback fail")} }
	if aw, err := pg.ActivateWorker(ctx, 4, "pg-node", 2, 6); err != nil || aw == nil || aw.Version != 7 {
		t.Fatalf("ActivateWorker fallback = (%+v, %v), want fallback worker version=7 and nil error", aw, err)
	}

	// HeartbeatWorker：nil worker & 成功但回查失败返回拷贝
	if _, err := pg.HeartbeatWorker(ctx, nil); !errors.Is(err, consts.ErrMsgWorkerLeaseLost) {
		t.Fatalf("expected ErrMsgWorkerLeaseLost on nil worker, got %v", err)
	}
	client.execFn = func(string) (pgconn.CommandTag, error) { return pgconn.NewCommandTag("UPDATE 1"), nil }
	client.queryRowFn = func(string) pgx.Row { return fakePgRow{err: errors.New("readback fail")} }
	orig := &model.RaindropWorker{Id: 4, Code: "pg-node", Version: 7, DelFlag: 2}
	hb, err := pg.HeartbeatWorker(ctx, orig)
	if err != nil || hb == nil || hb.Version != 8 || orig.Version != 7 {
		t.Fatalf("HeartbeatWorker fallback = (%+v, %v), orig.Version=%d", hb, err, orig.Version)
	}
}

func TestPostgreSqlInitTableWorkersIdempotentAndConcurrentCreate(t *testing.T) {
	ctx := context.Background()
	prevLog := log
	log = logger.New(silentWriter{}, logger.Error, false)
	t.Cleanup(func() { log = prevLog })

	// 1. 首次冷启动：必须使用 ON CONFLICT ("id") DO NOTHING
	var executedSQLs []string
	client := &dynamicPgClient{
		queryRowFn: func(string) pgx.Row { return fakeScalarRow{val: 0} },
		execFn: func(s string) (pgconn.CommandTag, error) {
			executedSQLs = append(executedSQLs, s)
			return pgconn.NewCommandTag("OK"), nil
		},
		beginFn: func() (pgx.Tx, error) {
			return &fakePgTx{
				execFn: func(s string) (pgconn.CommandTag, error) {
					executedSQLs = append(executedSQLs, s)
					return pgconn.NewCommandTag("OK"), nil
				},
			}, nil
		},
	}
	pg := &PostgreSqlDb{conn: client}
	pg.InitSql("soc_raindrop_worker")
	prevDb := Db
	Db = pg
	t.Cleanup(func() { Db = prevDb })

	if err := InitTableWorkers(ctx, 1, 3); err != nil {
		t.Fatalf("pg cold start InitTableWorkers failed: %v", err)
	}
	var sawOnConflict bool
	for _, s := range executedSQLs {
		if strings.Contains(strings.ToUpper(s), `ON CONFLICT ("ID") DO NOTHING`) {
			sawOnConflict = true
		}
	}
	if !sawOnConflict {
		t.Fatalf("expected idempotent ON CONFLICT (\"id\") DO NOTHING, got SQLs: %v", executedSQLs)
	}

	// 2. 并发建表冲突（pg_type 23505）：首次 ExistTable=false，建表撞 23505 后二次 ExistTable=true，应放行继续幂等插入
	executedSQLs = nil
	existCalls := 0
	client.queryRowFn = func(s string) pgx.Row {
		if strings.Contains(s, "pg_tables") {
			existCalls++
			if existCalls == 1 {
				return fakeScalarRow{val: 0}
			}
			return fakeScalarRow{val: 1}
		}
		return fakeScalarRow{val: 0}
	}
	client.execFn = func(s string) (pgconn.CommandTag, error) {
		executedSQLs = append(executedSQLs, s)
		if strings.Contains(s, "CREATE TABLE") {
			return pgconn.CommandTag{}, &pgconn.PgError{Code: "23505", Message: "duplicate key value violates unique constraint pg_type_typname_nsp_index"}
		}
		return pgconn.NewCommandTag("INSERT 0 0"), nil
	}
	if err := InitTableWorkers(ctx, 1, 3); err != nil {
		t.Fatalf("concurrent CREATE TABLE 23505 should recover via idempotent insert, got: %v", err)
	}
	if len(executedSQLs) != 2 || !strings.Contains(strings.ToUpper(executedSQLs[1]), "ON CONFLICT") {
		t.Fatalf("expected CREATE TABLE then ON CONFLICT insert after 23505 recovery, got SQLs: %v", executedSQLs)
	}

	// 3. 空表自愈：表存在但区间 0 行，跳过建表直接幂等插入
	executedSQLs = nil
	client.queryRowFn = func(s string) pgx.Row {
		if strings.Contains(s, "pg_tables") {
			return fakeScalarRow{val: 1}
		}
		return fakeScalarRow{val: 0}
	}
	client.execFn = func(s string) (pgconn.CommandTag, error) {
		executedSQLs = append(executedSQLs, s)
		return pgconn.NewCommandTag("INSERT 0 3"), nil
	}
	if err := InitTableWorkers(ctx, 1, 3); err != nil {
		t.Fatalf("pg empty table recovery failed: %v", err)
	}
	if len(executedSQLs) != 1 || !strings.Contains(strings.ToUpper(executedSQLs[0]), "ON CONFLICT") {
		t.Fatalf("expected only ON CONFLICT insert for empty table recovery, got SQLs: %v", executedSQLs)
	}

	// 4. 非空表跳过：表存在且区间已有记录，不发 DDL 也不发 INSERT
	executedSQLs = nil
	client.queryRowFn = func(s string) pgx.Row {
		if strings.Contains(s, "pg_tables") {
			return fakeScalarRow{val: 1}
		}
		return fakeScalarRow{val: 3}
	}
	if err := InitTableWorkers(ctx, 1, 3); err != nil {
		t.Fatalf("pg non-empty table skip failed: %v", err)
	}
	if len(executedSQLs) != 0 {
		t.Fatalf("expected no DDL/DML when table already seeded, got SQLs: %v", executedSQLs)
	}
}

func TestPostgreSqlReleaseWorker(t *testing.T) {
	ctx := context.Background()
	prevLog := log
	log = logger.New(silentWriter{}, logger.Error, false)
	t.Cleanup(func() { log = prevLog })

	var lastSQL string
	client := &dynamicPgClient{
		execFn: func(s string) (pgconn.CommandTag, error) {
			lastSQL = s
			return pgconn.NewCommandTag("UPDATE 1"), nil
		},
	}
	pg := &PostgreSqlDb{conn: client}
	pg.InitSql("soc_raindrop_worker")

	if err := pg.ReleaseWorker(ctx, nil); err != nil {
		t.Fatalf("ReleaseWorker(nil) should return nil, got %v", err)
	}
	if err := pg.ReleaseWorker(ctx, &model.RaindropWorker{Id: 4, Version: 7}); err != nil {
		t.Fatalf("ReleaseWorker failed: %v", err)
	}
	if !strings.Contains(lastSQL, "NOW() - INTERVAL '50 seconds'") ||
		!strings.Contains(lastSQL, `"update_time" = NOW()`) ||
		!strings.Contains(lastSQL, `"version" = $2`) {
		t.Fatalf("unexpected PG release SQL: %s", lastSQL)
	}

	client.execFn = func(string) (pgconn.CommandTag, error) {
		return pgconn.CommandTag{}, errors.New("pg release err")
	}
	if err := pg.ReleaseWorker(ctx, &model.RaindropWorker{Id: 4, Version: 7}); err == nil {
		t.Fatal("expected PG ReleaseWorker error")
	}
}

func TestPostgreSqlActivateWorkerDelFlagAndReadbackContract(t *testing.T) {
	ctx := context.Background()
	prevLog := log
	log = logger.New(silentWriter{}, logger.Error, false)
	t.Cleanup(func() { log = prevLog })

	var capturedSQL string
	client := &dynamicPgClient{
		execFn: func(s string) (pgconn.CommandTag, error) {
			capturedSQL = s
			return pgconn.NewCommandTag("UPDATE 1"), nil
		},
		queryRowFn: func(string) pgx.Row {
			return fakePgRow{err: errors.New("transient readback error")}
		},
	}
	pg := &PostgreSqlDb{conn: client}
	pg.InitSql("soc_raindrop_worker")

	aw, err := pg.ActivateWorker(ctx, 4, "pg-node", int(consts.TimeUnitSecond), 6)
	if !strings.Contains(capturedSQL, `"del_flag" = 2`) {
		t.Fatalf("PG ActivateWorker SQL must enforce del_flag = 2, got: %s", capturedSQL)
	}
	if err != nil {
		t.Fatalf("PG ActivateWorker should return nil error when UPDATE succeeded despite readback error, got %v", err)
	}
	if aw == nil || aw.Id != 4 || aw.Version != 7 {
		t.Fatalf("expected fallback activated worker (id=4, version=7), got %+v", aw)
	}
}

func TestPostgreSqlUsesDbNowAndDelFlagAndRowsErr(t *testing.T) {
	ctx := context.Background()
	var execSQLs []string
	rowsIterErr := errors.New("stream interrupted")

	client := &dynamicPgClient{
		execFn: func(q string) (pgconn.CommandTag, error) {
			execSQLs = append(execSQLs, q)
			return pgconn.NewCommandTag("UPDATE 1"), nil
		},
		queryFn: func(string) (pgx.Rows, error) {
			return &fakePgRows{
				workers: []model.RaindropWorker{{Id: 1, Version: 1, DelFlag: 2}},
				rowsErr: rowsIterErr,
			}, nil
		},
		queryRowFn: func(string) pgx.Row {
			return fakePgRow{err: errors.New("skip readback")}
		},
	}
	pg := &PostgreSqlDb{conn: client}
	prevLog := log
	log = logger.New(silentWriter{}, logger.Error, false)
	t.Cleanup(func() { log = prevLog })
	pg.InitSql("soc_raindrop_worker")

	if _, err := pg.ActivateWorker(ctx, 4, "pg-node", int(consts.TimeUnitSecond), 6); err != nil {
		t.Fatalf("ActivateWorker failed: %v", err)
	}
	if _, err := pg.HeartbeatWorker(ctx, &model.RaindropWorker{Id: 4, Version: 7}); err != nil {
		t.Fatalf("HeartbeatWorker failed: %v", err)
	}
	if err := pg.ReleaseWorker(ctx, &model.RaindropWorker{Id: 4, Version: 8}); err != nil {
		t.Fatalf("ReleaseWorker failed: %v", err)
	}
	if len(execSQLs) != 3 {
		t.Fatalf("expected 3 UPDATE statements, got %d", len(execSQLs))
	}
	if !strings.Contains(execSQLs[0], `"heartbeat_time" = NOW()`) {
		t.Fatalf("PG ActivateWorker must use DB NOW() for heartbeat_time, got: %s", execSQLs[0])
	}
	if !strings.Contains(execSQLs[1], `"heartbeat_time" = NOW()`) {
		t.Fatalf("PG HeartbeatWorker must use DB NOW() for heartbeat_time, got: %s", execSQLs[1])
	}
	if !strings.Contains(execSQLs[2], `"del_flag" = 2`) {
		t.Fatalf("PG ReleaseWorker must enforce del_flag = 2, got: %s", execSQLs[2])
	}

	if _, err := pg.QueryFreeWorkers(ctx, time.Now()); !errors.Is(err, rowsIterErr) {
		t.Fatalf("PG QueryFreeWorkers must return rows.Err(), got: %v", err)
	}
}




