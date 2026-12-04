package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/treeyh/raindrop/config"
	"github.com/treeyh/raindrop/consts"
	"github.com/treeyh/raindrop/logger"
	"github.com/treeyh/raindrop/model"
)

type multiSQLRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *multiSQLRows) Columns() []string { return r.cols }
func (r *multiSQLRows) Close() error      { return nil }
func (r *multiSQLRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func TestInitMySqlDbAndTableWorkers(t *testing.T) {
	ctx := context.Background()
	fakeDriverOnce.Do(func() {
		sql.Register("raindrop_fake_mysql", fakeSQLDriver{})
	})

	prevMysql := _mysqlDb
	prevDb := Db
	prevLog := log
	prevTable := tableName
	t.Cleanup(func() {
		if _mysqlDb != nil && _mysqlDb != prevMysql {
			_ = _mysqlDb.Close()
		}
		_mysqlDb = prevMysql
		Db = prevDb
		log = prevLog
		tableName = prevTable
	})

	silent := logger.New(silentWriter{}, logger.Error, false)

	// 1. sql.Open 失败（未知驱动名）
	if err := InitMySqlDb(ctx, config.RainDropDbConfig{
		DbType: "unknown_driver_xyz",
		DbUrl:  "dsn",
	}, silent); err == nil {
		t.Fatal("expected InitMySqlDb to fail for unknown driver")
	}

	// 2. Ping 失败
	fakeBehaviorMu.Lock()
	fakeBehavior = &fakeSQLBehavior{pingErr: errors.New("ping refused")}
	fakeBehaviorMu.Unlock()
	if err := InitMySqlDb(ctx, config.RainDropDbConfig{
		DbType:    "raindrop_fake_mysql",
		DbUrl:     "dsn",
		TableName: "custom_mysql_tbl",
	}, silent); err == nil {
		t.Fatal("expected InitMySqlDb to fail when Ping returns error")
	}

	// 3. 成功连接并设置自定义表名
	behavior := &fakeSQLBehavior{}
	fakeBehaviorMu.Lock()
	fakeBehavior = behavior
	fakeBehaviorMu.Unlock()
	if err := InitMySqlDb(ctx, config.RainDropDbConfig{
		DbType:    "raindrop_fake_mysql",
		DbUrl:     "dsn",
		TableName: "custom_mysql_tbl",
	}, silent); err != nil {
		t.Fatalf("InitMySqlDb failed: %v", err)
	}
	if Db == nil || tableName != "custom_mysql_tbl" {
		t.Fatalf("unexpected Db=%v tableName=%q", Db, tableName)
	}

	// 4. db.InitTableWorkers：ExistTable 报错
	behavior.queryFn = func(q string, _ []driver.NamedValue) (driver.Rows, error) {
		if strings.Contains(q, "DATABASE()") {
			return &multiSQLRows{cols: []string{"db"}, rows: [][]driver.Value{{"testdb"}}}, nil
		}
		return nil, errors.New("information_schema error")
	}
	if err := InitTableWorkers(ctx, 1, 3); err == nil {
		t.Fatal("expected InitTableWorkers to propagate ExistTable error")
	}

	// 5. db.InitTableWorkers：表已存在直接跳过
	behavior.queryFn = func(q string, _ []driver.NamedValue) (driver.Rows, error) {
		if strings.Contains(q, "DATABASE()") {
			return &multiSQLRows{cols: []string{"db"}, rows: [][]driver.Value{{"testdb"}}}, nil
		}
		return &multiSQLRows{cols: []string{"cnt"}, rows: [][]driver.Value{{int64(1)}}}, nil
	}
	if err := InitTableWorkers(ctx, 1, 3); err != nil {
		t.Fatalf("expected nil when table already exists, got %v", err)
	}

	// 6. db.InitTableWorkers：表不存在时创建并初始化，且错误透传
	behavior.queryFn = func(q string, _ []driver.NamedValue) (driver.Rows, error) {
		if strings.Contains(q, "DATABASE()") {
			return &multiSQLRows{cols: []string{"db"}, rows: [][]driver.Value{{"testdb"}}}, nil
		}
		return &multiSQLRows{cols: []string{"cnt"}, rows: [][]driver.Value{{int64(0)}}}, nil
	}
	behavior.execFn = func(_ string, _ []driver.NamedValue) (driver.Result, error) {
		return fakeSQLResult{rows: 1}, nil
	}
	if err := InitTableWorkers(ctx, 1, 3); err != nil {
		t.Fatalf("expected InitTableWorkers to create and seed table, got %v", err)
	}
	if err := InitTableWorkers(ctx, 5, 1); err == nil {
		t.Fatal("expected InitTableWorkers to fail when beginId > endId")
	}
}

func TestMySqlDbCRUDPaths(t *testing.T) {
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)

	// GetNowTime：成功 & 失败
	b := &fakeSQLBehavior{
		queryFn: func(_ string, _ []driver.NamedValue) (driver.Rows, error) {
			return &multiSQLRows{cols: []string{"now"}, rows: [][]driver.Value{{now}}}, nil
		},
	}
	m := setupFakeMySqlDb(t, b)
	gotNow, err := m.GetNowTime(ctx)
	if err != nil || !gotNow.Equal(now) {
		t.Fatalf("GetNowTime = (%v, %v), want (%v, nil)", gotNow, err, now)
	}
	b.queryFn = func(_ string, _ []driver.NamedValue) (driver.Rows, error) {
		return nil, errors.New("now failed")
	}
	if _, err := m.GetNowTime(ctx); err == nil {
		t.Fatal("expected GetNowTime error")
	}

	// InitTableWorkers：beginId > endId、ExistTable 失败、countWorkersInRange 失败、建表失败、插数据失败、成功
	if err := m.InitTableWorkers(ctx, 5, 2); err == nil {
		t.Fatal("expected error when beginId > endId")
	}

	// 表存在但区间计数查询失败
	b.queryFn = func(q string, _ []driver.NamedValue) (driver.Rows, error) {
		if strings.Contains(q, "DATABASE()") {
			return &multiSQLRows{cols: []string{"db"}, rows: [][]driver.Value{{"testdb"}}}, nil
		}
		if strings.Contains(q, "information_schema.tables") {
			return &multiSQLRows{cols: []string{"cnt"}, rows: [][]driver.Value{{int64(1)}}}, nil
		}
		return nil, errors.New("count range error")
	}
	if err := m.InitTableWorkers(ctx, 1, 2); err == nil {
		t.Fatal("expected error when countWorkersInRange fails")
	}

	// 表不存在时：建表 Exec 失败
	b.queryFn = func(q string, _ []driver.NamedValue) (driver.Rows, error) {
		if strings.Contains(q, "DATABASE()") {
			return &multiSQLRows{cols: []string{"db"}, rows: [][]driver.Value{{"testdb"}}}, nil
		}
		return &multiSQLRows{cols: []string{"cnt"}, rows: [][]driver.Value{{int64(0)}}}, nil
	}
	b.execFn = func(q string, _ []driver.NamedValue) (driver.Result, error) {
		if strings.Contains(q, "CREATE TABLE") {
			return nil, errors.New("ddl error")
		}
		return fakeSQLResult{rows: 1}, nil
	}
	if err := m.InitTableWorkers(ctx, 1, 2); err == nil {
		t.Fatal("expected ddl error")
	}

	// 表不存在时：插入 Exec 失败
	b.execFn = func(q string, _ []driver.NamedValue) (driver.Result, error) {
		if strings.Contains(q, "INSERT IGNORE") {
			return nil, errors.New("insert error")
		}
		return fakeSQLResult{rows: 1}, nil
	}
	if err := m.InitTableWorkers(ctx, 1, 2); err == nil {
		t.Fatal("expected insert error")
	}

	// 表不存在时：成功建表并幂等插入
	b.execFn = func(_ string, _ []driver.NamedValue) (driver.Result, error) {
		return fakeSQLResult{rows: 3}, nil
	}
	if err := m.InitTableWorkers(ctx, 1, 3); err != nil {
		t.Fatalf("expected InitTableWorkers success, got %v", err)
	}

	// GetBeforeWorker：命中、无行、报错
	workerCols := []string{"id", "code", "time_unit", "heartbeat_time", "create_time", "update_time", "version", "del_flag"}
	rowVal := []driver.Value{int64(3), "node-1", int64(2), now, now, now, int64(4), int64(2)}

	b.queryFn = func(_ string, _ []driver.NamedValue) (driver.Rows, error) {
		return &multiSQLRows{cols: workerCols, rows: [][]driver.Value{rowVal}}, nil
	}
	bw, err := m.GetBeforeWorker(ctx, "node-1")
	if err != nil || bw == nil || bw.Id != 3 || bw.Version != 4 {
		t.Fatalf("GetBeforeWorker = (%+v, %v), want id=3 ver=4", bw, err)
	}
	b.queryFn = func(_ string, _ []driver.NamedValue) (driver.Rows, error) {
		return &multiSQLRows{cols: workerCols}, nil
	}
	bw, err = m.GetBeforeWorker(ctx, "missing")
	if err != nil || bw != nil {
		t.Fatalf("GetBeforeWorker missing = (%+v, %v), want (nil, nil)", bw, err)
	}
	b.queryFn = func(_ string, _ []driver.NamedValue) (driver.Rows, error) {
		return nil, errors.New("query before fail")
	}
	if _, err := m.GetBeforeWorker(ctx, "node-1"); err == nil {
		t.Fatal("expected GetBeforeWorker DB error")
	}

	// QueryFreeWorkers：多行、查询报错、扫描类型不匹配报错
	b.queryFn = func(_ string, _ []driver.NamedValue) (driver.Rows, error) {
		return &multiSQLRows{
			cols: workerCols,
			rows: [][]driver.Value{
				{int64(1), "", int64(2), now, now, now, int64(1), int64(2)},
				{int64(2), "", int64(2), now, now, now, int64(1), int64(2)},
			},
		}, nil
	}
	free, err := m.QueryFreeWorkers(ctx, now)
	if err != nil || len(free) != 2 {
		t.Fatalf("QueryFreeWorkers = (%d, %v), want 2", len(free), err)
	}
	b.queryFn = func(_ string, _ []driver.NamedValue) (driver.Rows, error) {
		return nil, errors.New("query free fail")
	}
	if _, err := m.QueryFreeWorkers(ctx, now); err == nil {
		t.Fatal("expected QueryFreeWorkers query error")
	}
	b.queryFn = func(_ string, _ []driver.NamedValue) (driver.Rows, error) {
		return &multiSQLRows{
			cols: workerCols,
			rows: [][]driver.Value{{"bad-int64", "", int64(2), now, now, now, int64(1), int64(2)}},
		}, nil
	}
	if _, err := m.QueryFreeWorkers(ctx, now); err == nil {
		t.Fatal("expected QueryFreeWorkers scan error")
	}

	// ActivateWorker：Exec 报错、RowsAffected 报错、count!=1、成功回查、成功但回查失败降级构造
	b.execFn = func(_ string, _ []driver.NamedValue) (driver.Result, error) {
		return nil, errors.New("activate exec fail")
	}
	if _, err := m.ActivateWorker(ctx, 1, "c", 2, 1); err == nil {
		t.Fatal("expected ActivateWorker exec error")
	}
	b.execFn = func(_ string, _ []driver.NamedValue) (driver.Result, error) {
		return fakeSQLResult{err: errors.New("rows affected fail")}, nil
	}
	if _, err := m.ActivateWorker(ctx, 1, "c", 2, 1); err == nil {
		t.Fatal("expected ActivateWorker RowsAffected error")
	}
	b.execFn = func(_ string, _ []driver.NamedValue) (driver.Result, error) {
		return fakeSQLResult{rows: 0}, nil
	}
	if aw, err := m.ActivateWorker(ctx, 1, "c", 2, 1); aw != nil || err != nil {
		t.Fatalf("expected (nil, nil) on ActivateWorker CAS miss, got (%+v, %v)", aw, err)
	}
	b.execFn = func(_ string, _ []driver.NamedValue) (driver.Result, error) {
		return fakeSQLResult{rows: 1}, nil
	}
	b.queryFn = func(_ string, _ []driver.NamedValue) (driver.Rows, error) {
		return &multiSQLRows{cols: workerCols, rows: [][]driver.Value{rowVal}}, nil
	}
	if aw, err := m.ActivateWorker(ctx, 3, "node-1", 2, 3); err != nil || aw == nil || aw.Id != 3 {
		t.Fatalf("ActivateWorker success = (%+v, %v)", aw, err)
	}
	b.queryFn = func(_ string, _ []driver.NamedValue) (driver.Rows, error) {
		return nil, errors.New("readback fail")
	}
	if aw, err := m.ActivateWorker(ctx, 3, "node-1", 2, 3); err != nil || aw == nil || aw.Version != 4 {
		t.Fatalf("ActivateWorker readback fail = (%+v, %v), want fallback worker version=4 and nil error", aw, err)
	}

	// HeartbeatWorker：nil worker、RowsAffected 报错、成功但回查失败返回拷贝
	if _, err := m.HeartbeatWorker(ctx, nil); !errors.Is(err, consts.ErrMsgWorkerLeaseLost) {
		t.Fatalf("expected ErrMsgWorkerLeaseLost for nil worker, got %v", err)
	}
	b.execFn = func(_ string, _ []driver.NamedValue) (driver.Result, error) {
		return fakeSQLResult{err: errors.New("ra err")}, nil
	}
	if _, err := m.HeartbeatWorker(ctx, &model.RaindropWorker{Id: 3, Version: 4}); err == nil {
		t.Fatal("expected HeartbeatWorker RowsAffected error")
	}
	b.execFn = func(_ string, _ []driver.NamedValue) (driver.Result, error) {
		return fakeSQLResult{rows: 1}, nil
	}
	b.queryFn = func(_ string, _ []driver.NamedValue) (driver.Rows, error) {
		return nil, errors.New("readback fail")
	}
	orig := &model.RaindropWorker{Id: 3, Code: "node-1", Version: 4, DelFlag: 2}
	hb, err := m.HeartbeatWorker(ctx, orig)
	if err != nil || hb == nil || hb.Version != 5 || orig.Version != 4 {
		t.Fatalf("HeartbeatWorker readback fallback = (%+v, %v), orig.Version=%d", hb, err, orig.Version)
	}
}

func TestMySqlInitTableWorkersIdempotentAndEmptyTableRecovery(t *testing.T) {
	ctx := context.Background()

	// 1. 首次冷启动（表不存在）：必须执行 CREATE TABLE + INSERT IGNORE（带反引号表名）
	var executedSQLs []string
	b := &fakeSQLBehavior{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			if strings.Contains(q, "DATABASE()") {
				return &multiSQLRows{cols: []string{"db"}, rows: [][]driver.Value{{"testdb"}}}, nil
			}
			return &multiSQLRows{cols: []string{"cnt"}, rows: [][]driver.Value{{int64(0)}}}, nil
		},
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			executedSQLs = append(executedSQLs, q)
			return fakeSQLResult{rows: 1}, nil
		},
	}
	m := setupFakeMySqlDb(t, b)
	prevDb := Db
	Db = m
	t.Cleanup(func() { Db = prevDb })

	if err := InitTableWorkers(ctx, 1, 3); err != nil {
		t.Fatalf("cold start InitTableWorkers failed: %v", err)
	}
	var sawInsertIgnore bool
	for _, s := range executedSQLs {
		if strings.Contains(strings.ToUpper(s), "INSERT IGNORE INTO `SOC_RAINDROP_WORKER`") {
			sawInsertIgnore = true
		}
	}
	if !sawInsertIgnore {
		t.Fatalf("expected idempotent INSERT IGNORE INTO `soc_raindrop_worker`, got SQLs: %v", executedSQLs)
	}

	// 2. 空表自愈（模拟 MySQL DDL 隐式提交后残留 0 行空表）：表存在但区间内 0 行，必须跳过建表并补齐数据
	executedSQLs = nil
	b.queryFn = func(q string, _ []driver.NamedValue) (driver.Rows, error) {
		if strings.Contains(q, "DATABASE()") {
			return &multiSQLRows{cols: []string{"db"}, rows: [][]driver.Value{{"testdb"}}}, nil
		}
		if strings.Contains(q, "information_schema.tables") {
			return &multiSQLRows{cols: []string{"cnt"}, rows: [][]driver.Value{{int64(1)}}}, nil
		}
		// 区间 worker 数量查询返回 0
		return &multiSQLRows{cols: []string{"cnt"}, rows: [][]driver.Value{{int64(0)}}}, nil
	}
	if err := InitTableWorkers(ctx, 1, 3); err != nil {
		t.Fatalf("empty table recovery failed: %v", err)
	}
	if len(executedSQLs) != 1 || !strings.Contains(strings.ToUpper(executedSQLs[0]), "INSERT IGNORE") {
		t.Fatalf("expected only INSERT IGNORE for empty table recovery, got SQLs: %v", executedSQLs)
	}

	// 3. 已有非空表：表存在且区间已有记录，必须既不建表也不插入
	executedSQLs = nil
	b.queryFn = func(q string, _ []driver.NamedValue) (driver.Rows, error) {
		if strings.Contains(q, "DATABASE()") {
			return &multiSQLRows{cols: []string{"db"}, rows: [][]driver.Value{{"testdb"}}}, nil
		}
		if strings.Contains(q, "information_schema.tables") {
			return &multiSQLRows{cols: []string{"cnt"}, rows: [][]driver.Value{{int64(1)}}}, nil
		}
		return &multiSQLRows{cols: []string{"cnt"}, rows: [][]driver.Value{{int64(3)}}}, nil
	}
	if err := InitTableWorkers(ctx, 1, 3); err != nil {
		t.Fatalf("non-empty table skip failed: %v", err)
	}
	if len(executedSQLs) != 0 {
		t.Fatalf("expected no DDL/DML when table already seeded, got SQLs: %v", executedSQLs)
	}
}

func TestMySqlReleaseWorkerAndDbClose(t *testing.T) {
	ctx := context.Background()
	var lastSQL string
	b := &fakeSQLBehavior{
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			lastSQL = q
			return fakeSQLResult{rows: 1}, nil
		},
	}
	m := setupFakeMySqlDb(t, b)

	// nil worker 幂等返回 nil
	if err := m.ReleaseWorker(ctx, nil); err != nil {
		t.Fatalf("ReleaseWorker(nil) should return nil, got %v", err)
	}

	// 正常释放：校验带乐观锁 version 且使用安全冷却时间（不写死 2023-01-01 避免异机插队）
	if err := m.ReleaseWorker(ctx, &model.RaindropWorker{Id: 3, Version: 9}); err != nil {
		t.Fatalf("ReleaseWorker failed: %v", err)
	}
	if !strings.Contains(lastSQL, "DATE_SUB(NOW(), INTERVAL 50 SECOND)") ||
		!strings.Contains(lastSQL, "`update_time` = NOW()") ||
		!strings.Contains(lastSQL, "`version` = ?") {
		t.Fatalf("unexpected MySQL release SQL: %s", lastSQL)
	}

	// Exec 失败透传错误
	b.execFn = func(string, []driver.NamedValue) (driver.Result, error) {
		return nil, errors.New("release exec fail")
	}
	if err := m.ReleaseWorker(ctx, &model.RaindropWorker{Id: 3, Version: 9}); err == nil {
		t.Fatal("expected ReleaseWorker exec error")
	}

	// db.Close 幂等关闭连接池
	if err := Close(); err != nil {
		t.Fatalf("db.Close failed: %v", err)
	}
	if _mysqlDb != nil {
		t.Fatal("expected _mysqlDb nil after Close")
	}
	if err := Close(); err != nil {
		t.Fatalf("second db.Close should be idempotent, got %v", err)
	}
}

func TestInitDbTableNameValidationResetAndPoolCleanup(t *testing.T) {
	ctx := context.Background()
	fakeDriverOnce.Do(func() {
		sql.Register("raindrop_fake_mysql", fakeSQLDriver{})
	})

	prevMysql := _mysqlDb
	prevPg := _pgDbPool
	prevDb := Db
	prevLog := log
	prevTable := tableName
	t.Cleanup(func() {
		_ = Close()
		_mysqlDb = prevMysql
		_pgDbPool = prevPg
		Db = prevDb
		log = prevLog
		tableName = prevTable
	})
	_mysqlDb = nil
	_pgDbPool = nil

	silent := logger.New(silentWriter{}, logger.Error, false)

	// 1. 非法 TableName 必须被 InitMySqlDb 与 InitPostgreSqlDb 直接拒绝
	if err := InitMySqlDb(ctx, config.RainDropDbConfig{
		DbType:    "raindrop_fake_mysql",
		DbUrl:     "dsn",
		TableName: "bad; DROP TABLE users",
	}, silent); err == nil {
		t.Fatal("expected InitMySqlDb to reject invalid TableName")
	}
	if err := InitPostgreSqlDb(ctx, config.RainDropDbConfig{
		DbType:    consts.DbTypePostgreSQL,
		DbUrl:     "postgres://u:p@127.0.0.1:1/db",
		TableName: "bad; DROP TABLE users",
	}, silent); err == nil {
		t.Fatal("expected InitPostgreSqlDb to reject invalid TableName")
	}

	// 2. Ping 失败时不得将损坏/未关的连接池残留到全局 _mysqlDb
	fakeBehaviorMu.Lock()
	fakeBehavior = &fakeSQLBehavior{pingErr: errors.New("ping fail")}
	fakeBehaviorMu.Unlock()
	if err := InitMySqlDb(ctx, config.RainDropDbConfig{
		DbType:    "raindrop_fake_mysql",
		DbUrl:     "dsn",
		TableName: "custom_tbl_a",
	}, silent); err == nil {
		t.Fatal("expected InitMySqlDb ping failure")
	}
	if _mysqlDb != nil {
		t.Fatal("expected _mysqlDb to stay nil (and failed pool closed) when Ping fails")
	}

	// 3. 首次使用自定义表名成功初始化 -> 再次使用空 TableName 重新初始化时：
	//    (a) 旧连接池 pool1 必须被关闭
	//    (b) tableName 必须重置回默认 "soc_raindrop_worker"（不得残留 "custom_tbl_a"）
	fakeBehaviorMu.Lock()
	fakeBehavior = &fakeSQLBehavior{}
	fakeBehaviorMu.Unlock()
	if err := InitMySqlDb(ctx, config.RainDropDbConfig{
		DbType:    "raindrop_fake_mysql",
		DbUrl:     "dsn",
		TableName: "custom_tbl_a",
	}, silent); err != nil {
		t.Fatalf("first InitMySqlDb failed: %v", err)
	}
	pool1 := _mysqlDb
	if tableName != "custom_tbl_a" {
		t.Fatalf("expected tableName=custom_tbl_a, got %q", tableName)
	}

	if err := InitMySqlDb(ctx, config.RainDropDbConfig{
		DbType:    "raindrop_fake_mysql",
		DbUrl:     "dsn",
		TableName: "",
	}, silent); err != nil {
		t.Fatalf("second InitMySqlDb with default tableName failed: %v", err)
	}
	if tableName != "soc_raindrop_worker" {
		t.Fatalf("expected tableName reset to default soc_raindrop_worker, got stale %q", tableName)
	}
	if err := pool1.Ping(); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("expected old pool1 closed on re-init, got ping err=%v", err)
	}
}

func TestMySqlActivateWorkerDelFlagAndReadbackContract(t *testing.T) {
	ctx := context.Background()
	var capturedSQL string
	b := &fakeSQLBehavior{
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			capturedSQL = q
			return fakeSQLResult{rows: 1}, nil
		},
		queryFn: func(string, []driver.NamedValue) (driver.Rows, error) {
			return nil, errors.New("transient readback error")
		},
	}
	m := setupFakeMySqlDb(t, b)

	aw, err := m.ActivateWorker(ctx, 3, "node-1", int(consts.TimeUnitSecond), 4)
	if !strings.Contains(capturedSQL, "`del_flag` = 2") {
		t.Fatalf("ActivateWorker SQL must enforce del_flag = 2, got: %s", capturedSQL)
	}
	if err != nil {
		t.Fatalf("ActivateWorker should return nil error when UPDATE succeeded despite readback error, got %v", err)
	}
	if aw == nil || aw.Id != 3 || aw.Version != 5 {
		t.Fatalf("expected fallback activated worker (id=3, version=5), got %+v", aw)
	}
}

type errAfterOneRowSQLRows struct {
	returned bool
	nextErr  error
}

func (r *errAfterOneRowSQLRows) Columns() []string {
	return []string{"id", "code", "time_unit", "heartbeat_time", "create_time", "update_time", "version", "del_flag"}
}
func (r *errAfterOneRowSQLRows) Close() error { return nil }
func (r *errAfterOneRowSQLRows) Next(dest []driver.Value) error {
	if !r.returned {
		r.returned = true
		now := time.Now()
		copy(dest, []driver.Value{int64(1), "c", int64(2), now, now, now, int64(1), int64(2)})
		return nil
	}
	return r.nextErr
}

func TestMySqlUsesDbNowAndDelFlagAndRowsErrAndPoolBinding(t *testing.T) {
	ctx := context.Background()
	var execSQLs []string
	rowsIterErr := errors.New("mysql stream broken")

	b := &fakeSQLBehavior{
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			execSQLs = append(execSQLs, q)
			return fakeSQLResult{rows: 1}, nil
		},
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			if strings.Contains(q, "`heartbeat_time` < ?") {
				return &errAfterOneRowSQLRows{nextErr: rowsIterErr}, nil
			}
			return nil, errors.New("skip readback")
		},
	}

	fakeDriverOnce.Do(func() {
		sql.Register("raindrop_fake_mysql", fakeSQLDriver{})
	})
	fakeBehaviorMu.Lock()
	fakeBehavior = b
	fakeBehaviorMu.Unlock()

	prevMysql := _mysqlDb
	prevPg := _pgDbPool
	prevDb := Db
	prevLog := log
	prevTable := tableName
	t.Cleanup(func() {
		_ = Close()
		_mysqlDb = prevMysql
		_pgDbPool = prevPg
		Db = prevDb
		log = prevLog
		tableName = prevTable
	})

	silent := logger.New(silentWriter{}, logger.Error, false)
	if err := InitMySqlDb(ctx, config.RainDropDbConfig{
		DbType: "raindrop_fake_mysql",
		DbUrl:  "dsn",
	}, silent); err != nil {
		t.Fatalf("InitMySqlDb failed: %v", err)
	}
	m, ok := Db.(*MySqlDb)
	if !ok {
		t.Fatalf("expected *MySqlDb, got %T", Db)
	}

	// 验证 MySqlDb 实例绑定了自己的 *sql.DB，不依赖全局 _mysqlDb（全局被置 nil 也不应空指针 panic）
	boundPool := _mysqlDb
	_mysqlDb = nil
	t.Cleanup(func() { _ = boundPool.Close() })

	if _, err := m.ActivateWorker(ctx, 3, "node-1", int(consts.TimeUnitSecond), 4); err != nil {
		t.Fatalf("ActivateWorker failed: %v", err)
	}
	if _, err := m.HeartbeatWorker(ctx, &model.RaindropWorker{Id: 3, Version: 5}); err != nil {
		t.Fatalf("HeartbeatWorker failed: %v", err)
	}
	if err := m.ReleaseWorker(ctx, &model.RaindropWorker{Id: 3, Version: 6}); err != nil {
		t.Fatalf("ReleaseWorker failed: %v", err)
	}
	if len(execSQLs) != 3 {
		t.Fatalf("expected 3 UPDATE statements, got %d", len(execSQLs))
	}
	if !strings.Contains(execSQLs[0], "`heartbeat_time` = NOW()") {
		t.Fatalf("MySQL ActivateWorker must use DB NOW() for heartbeat_time, got: %s", execSQLs[0])
	}
	if !strings.Contains(execSQLs[1], "`heartbeat_time` = NOW()") {
		t.Fatalf("MySQL HeartbeatWorker must use DB NOW() for heartbeat_time, got: %s", execSQLs[1])
	}
	if !strings.Contains(execSQLs[2], "`del_flag` = 2") {
		t.Fatalf("MySQL ReleaseWorker must enforce del_flag = 2, got: %s", execSQLs[2])
	}

	if _, err := m.QueryFreeWorkers(ctx, time.Now()); !errors.Is(err, rowsIterErr) {
		t.Fatalf("MySQL QueryFreeWorkers must return rows.Err(), got: %v", err)
	}

	// 验证 InitMySqlDb 使用 PingContext(ctx) 尊重已取消的上下文
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := InitMySqlDb(canceledCtx, config.RainDropDbConfig{
		DbType: "raindrop_fake_mysql",
		DbUrl:  "dsn",
	}, silent); !errors.Is(err, context.Canceled) {
		t.Fatalf("InitMySqlDb must honor canceled ctx via PingContext, got: %v", err)
	}

	// 验证直接调用 InitMySqlDb / InitPostgreSqlDb 传 nil logger 且失败时不 panic，也不污染全局 db.log
	prevSavedLog := log
	if err := InitMySqlDb(ctx, config.RainDropDbConfig{
		DbType:    "raindrop_fake_mysql",
		DbUrl:     "dsn",
		TableName: "bad;table",
	}, nil); err == nil {
		t.Fatal("expected invalid TableName error from InitMySqlDb with nil logger")
	}
	if err := InitPostgreSqlDb(ctx, config.RainDropDbConfig{
		DbType:    consts.DbTypePostgreSQL,
		DbUrl:     "postgres://u:p@127.0.0.1:1/db",
		TableName: "bad;table",
	}, nil); err == nil {
		t.Fatal("expected invalid TableName error from InitPostgreSqlDb with nil logger")
	}
	if log != prevSavedLog {
		t.Fatal("failed InitMySqlDb/InitPostgreSqlDb must not overwrite global db.log")
	}
}




