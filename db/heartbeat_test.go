package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/treeyh/raindrop/consts"
	"github.com/treeyh/raindrop/logger"
	"github.com/treeyh/raindrop/model"
)

type fakeSQLBehavior struct {
	execErr      error
	rowsAffected int64
	rowsAffErr   error
	queryRow     []driver.Value
	queryErr     error
	queryCalls   int
	execCalls    int
	pingErr      error
	beginErr     error
	commitErr    error
	committed    bool
	rolledBack   bool
	execFn       func(query string, args []driver.NamedValue) (driver.Result, error)
	queryFn      func(query string, args []driver.NamedValue) (driver.Rows, error)
	mu           sync.Mutex
}

var (
	fakeDriverOnce sync.Once
	fakeBehaviorMu sync.Mutex
	fakeBehavior   *fakeSQLBehavior
)

type fakeSQLDriver struct{}

func (fakeSQLDriver) Open(string) (driver.Conn, error) {
	return &fakeSQLConn{}, nil
}

type fakeSQLConn struct{}

func (c *fakeSQLConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not implemented") }
func (c *fakeSQLConn) Close() error                        { return nil }
func (c *fakeSQLConn) Ping(context.Context) error {
	fakeBehaviorMu.Lock()
	b := fakeBehavior
	fakeBehaviorMu.Unlock()
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.pingErr
}
func (c *fakeSQLConn) Begin() (driver.Tx, error) {
	fakeBehaviorMu.Lock()
	b := fakeBehavior
	fakeBehaviorMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.beginErr != nil {
		return nil, b.beginErr
	}
	return &fakeSQLTx{b: b}, nil
}

type fakeSQLTx struct {
	b *fakeSQLBehavior
}

func (tx *fakeSQLTx) Commit() error {
	tx.b.mu.Lock()
	defer tx.b.mu.Unlock()
	if tx.b.commitErr != nil {
		return tx.b.commitErr
	}
	tx.b.committed = true
	return nil
}

func (tx *fakeSQLTx) Rollback() error {
	tx.b.mu.Lock()
	defer tx.b.mu.Unlock()
	tx.b.rolledBack = true
	return nil
}

func (c *fakeSQLConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	fakeBehaviorMu.Lock()
	b := fakeBehavior
	fakeBehaviorMu.Unlock()

	b.mu.Lock()
	b.execCalls++
	fn := b.execFn
	execErr := b.execErr
	rowsAff := b.rowsAffected
	rowsAffErr := b.rowsAffErr
	b.mu.Unlock()

	if fn != nil {
		return fn(query, args)
	}
	if execErr != nil {
		return nil, execErr
	}
	return fakeSQLResult{rows: rowsAff, err: rowsAffErr}, nil
}

func (c *fakeSQLConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	fakeBehaviorMu.Lock()
	b := fakeBehavior
	fakeBehaviorMu.Unlock()

	b.mu.Lock()
	b.queryCalls++
	fn := b.queryFn
	queryErr := b.queryErr
	row := b.queryRow
	b.mu.Unlock()

	if fn != nil {
		return fn(query, args)
	}
	if queryErr != nil {
		return nil, queryErr
	}
	if row == nil {
		return nil, sql.ErrNoRows
	}
	return &fakeSQLRows{row: row}, nil
}

type fakeSQLResult struct {
	rows int64
	err  error
}

func (r fakeSQLResult) LastInsertId() (int64, error) { return 0, nil }
func (r fakeSQLResult) RowsAffected() (int64, error) { return r.rows, r.err }

type fakeSQLRows struct {
	row  []driver.Value
	done bool
}

func (r *fakeSQLRows) Columns() []string {
	return []string{"id", "code", "time_unit", "heartbeat_time", "create_time", "update_time", "version", "del_flag"}
}
func (r *fakeSQLRows) Close() error { return nil }
func (r *fakeSQLRows) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	copy(dest, r.row)
	return nil
}

type silentWriter struct{}

func (silentWriter) Printf(context.Context, string, ...interface{}) {}

func setupFakeMySqlDb(t *testing.T, behavior *fakeSQLBehavior) *MySqlDb {
	t.Helper()
	fakeDriverOnce.Do(func() {
		sql.Register("raindrop_fake_mysql", fakeSQLDriver{})
	})

	fakeBehaviorMu.Lock()
	fakeBehavior = behavior
	fakeBehaviorMu.Unlock()

	conn, err := sql.Open("raindrop_fake_mysql", "")
	if err != nil {
		t.Fatalf("open fake sql db failed: %v", err)
	}

	prevMysql := _mysqlDb
	prevLog := log
	_mysqlDb = conn
	log = logger.New(silentWriter{}, logger.Error, false)
	t.Cleanup(func() {
		_mysqlDb = prevMysql
		log = prevLog
		_ = conn.Close()
	})

	m := &MySqlDb{}
	m.InitSql("soc_raindrop_worker")
	return m
}

func TestMySqlHeartbeatWorkerExecErrorNoPanic(t *testing.T) {
	execErr := errors.New("mysql connection lost")
	behavior := &fakeSQLBehavior{execErr: execErr}
	m := setupFakeMySqlDb(t, behavior)

	w := &model.RaindropWorker{Id: 1, Code: "node-a", Version: 5, DelFlag: 2}
	got, err := m.HeartbeatWorker(context.Background(), w)
	if !errors.Is(err, execErr) {
		t.Fatalf("expected exec error %v, got err=%v, worker=%v", execErr, err, got)
	}
	if got != nil {
		t.Fatalf("expected nil worker on exec error, got %+v", got)
	}
	if w.Version != 5 {
		t.Fatalf("expected input worker version unchanged (5), got %d", w.Version)
	}
}

func TestMySqlHeartbeatWorkerVersionMismatchReturnsLeaseLost(t *testing.T) {
	now := time.Now()
	behavior := &fakeSQLBehavior{
		rowsAffected: 0,
		queryRow: []driver.Value{
			int64(1), "other-node", int64(2), now, now, now, int64(99), int64(2),
		},
	}
	m := setupFakeMySqlDb(t, behavior)

	w := &model.RaindropWorker{Id: 1, Code: "node-a", Version: 5, DelFlag: 2}
	got, err := m.HeartbeatWorker(context.Background(), w)
	if !errors.Is(err, consts.ErrMsgWorkerLeaseLost) {
		t.Fatalf("expected ErrMsgWorkerLeaseLost on rowsAffected=0, got err=%v, worker=%+v", err, got)
	}
	if got != nil {
		t.Fatalf("expected nil worker on lease lost, got %+v", got)
	}
	if behavior.queryCalls != 0 {
		t.Fatalf("should not query back overwritten worker on version mismatch, queryCalls=%d", behavior.queryCalls)
	}
}

func TestMySqlHeartbeatWorkerSuccess(t *testing.T) {
	now := time.Now()
	behavior := &fakeSQLBehavior{
		rowsAffected: 1,
		queryRow: []driver.Value{
			int64(1), "node-a", int64(2), now, now, now, int64(6), int64(2),
		},
	}
	m := setupFakeMySqlDb(t, behavior)

	w := &model.RaindropWorker{Id: 1, Code: "node-a", Version: 5, DelFlag: 2}
	got, err := m.HeartbeatWorker(context.Background(), w)
	if err != nil {
		t.Fatalf("expected nil error on heartbeat success, got %v", err)
	}
	if got == nil || got.Version != 6 {
		t.Fatalf("expected updated worker with version=6, got %+v", got)
	}
}

type fakePgRow struct {
	worker *model.RaindropWorker
	err    error
}

func (r fakePgRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*(dest[0].(*int64)) = r.worker.Id
	*(dest[1].(*string)) = r.worker.Code
	*(dest[2].(*consts.TimeUnit)) = r.worker.TimeUnit
	*(dest[3].(*time.Time)) = r.worker.HeartbeatTime
	*(dest[4].(*time.Time)) = r.worker.CreateTime
	*(dest[5].(*time.Time)) = r.worker.UpdateTime
	*(dest[6].(*int64)) = r.worker.Version
	*(dest[7].(*int)) = r.worker.DelFlag
	return nil
}

type fakePgClient struct {
	tag        pgconn.CommandTag
	execErr    error
	row        fakePgRow
	queryCalls int
	queryRows  pgx.Rows
	queryErr   error
	tx         pgx.Tx
	beginErr   error
}

func (c *fakePgClient) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	return c.tag, c.execErr
}

func (c *fakePgClient) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	return c.queryRows, c.queryErr
}

func (c *fakePgClient) QueryRow(_ context.Context, _ string, _ ...any) pgx.Row {
	c.queryCalls++
	return c.row
}

func (c *fakePgClient) Begin(_ context.Context) (pgx.Tx, error) {
	return c.tx, c.beginErr
}

func setupFakePgDb(t *testing.T, client *fakePgClient) *PostgreSqlDb {
	t.Helper()
	prevLog := log
	log = logger.New(silentWriter{}, logger.Error, false)
	t.Cleanup(func() {
		log = prevLog
	})
	pg := &PostgreSqlDb{conn: client}
	pg.InitSql("soc_raindrop_worker")
	return pg
}

func TestPostgreSqlHeartbeatWorkerExecError(t *testing.T) {
	execErr := errors.New("pg connection reset")
	client := &fakePgClient{execErr: execErr}
	pg := setupFakePgDb(t, client)

	w := &model.RaindropWorker{Id: 2, Code: "node-a", Version: 10, DelFlag: 2}
	got, err := pg.HeartbeatWorker(context.Background(), w)
	if !errors.Is(err, execErr) {
		t.Fatalf("expected exec error %v, got err=%v, worker=%+v", execErr, err, got)
	}
	if got != nil {
		t.Fatalf("expected nil worker on exec error, got %+v", got)
	}
	if client.queryCalls != 0 {
		t.Fatalf("should not query worker after exec error, queryCalls=%d", client.queryCalls)
	}
	if w.Version != 10 {
		t.Fatalf("expected input worker version unchanged (10), got %d", w.Version)
	}
}

func TestPostgreSqlHeartbeatWorkerVersionMismatchReturnsLeaseLost(t *testing.T) {
	now := time.Now()
	client := &fakePgClient{
		tag: pgconn.NewCommandTag("UPDATE 0"),
		row: fakePgRow{
			worker: &model.RaindropWorker{
				Id: 2, Code: "other-node", TimeUnit: consts.TimeUnitSecond,
				HeartbeatTime: now, CreateTime: now, UpdateTime: now, Version: 88, DelFlag: 2,
			},
		},
	}
	pg := setupFakePgDb(t, client)

	w := &model.RaindropWorker{Id: 2, Code: "node-a", Version: 10, DelFlag: 2}
	got, err := pg.HeartbeatWorker(context.Background(), w)
	if !errors.Is(err, consts.ErrMsgWorkerLeaseLost) {
		t.Fatalf("expected ErrMsgWorkerLeaseLost on UPDATE 0, got err=%v, worker=%+v", err, got)
	}
	if got != nil {
		t.Fatalf("expected nil worker on lease lost, got %+v", got)
	}
	if client.queryCalls != 0 {
		t.Fatalf("should not query back worker on version mismatch, queryCalls=%d", client.queryCalls)
	}
}

func TestPostgreSqlHeartbeatWorkerSuccess(t *testing.T) {
	now := time.Now()
	client := &fakePgClient{
		tag: pgconn.NewCommandTag("UPDATE 1"),
		row: fakePgRow{
			worker: &model.RaindropWorker{
				Id: 2, Code: "node-a", TimeUnit: consts.TimeUnitSecond,
				HeartbeatTime: now, CreateTime: now, UpdateTime: now, Version: 11, DelFlag: 2,
			},
		},
	}
	pg := setupFakePgDb(t, client)

	w := &model.RaindropWorker{Id: 2, Code: "node-a", Version: 10, DelFlag: 2}
	got, err := pg.HeartbeatWorker(context.Background(), w)
	if err != nil {
		t.Fatalf("expected nil error on UPDATE 1, got %v", err)
	}
	if got == nil || got.Version != 11 {
		t.Fatalf("expected updated worker version=11, got %+v", got)
	}
}

func TestHeartbeatWorkerEnforcesDelFlag(t *testing.T) {
	ctx := context.Background()

	// MySQL HeartbeatWorker SQL 必须限定 del_flag = 2
	var mysqlSQL string
	b := &fakeSQLBehavior{
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			mysqlSQL = q
			return fakeSQLResult{rows: 0}, nil
		},
	}
	m := setupFakeMySqlDb(t, b)
	if _, err := m.HeartbeatWorker(ctx, &model.RaindropWorker{Id: 1, Version: 2}); !errors.Is(err, consts.ErrMsgWorkerLeaseLost) {
		t.Fatalf("expected ErrMsgWorkerLeaseLost, got %v", err)
	}
	if !strings.Contains(mysqlSQL, "`del_flag` = 2") {
		t.Fatalf("MySQL HeartbeatWorker SQL must enforce del_flag = 2, got: %s", mysqlSQL)
	}

	// PostgreSQL HeartbeatWorker SQL 必须限定 del_flag = 2
	var pgSQL string
	pgClient := &dynamicPgClient{
		execFn: func(q string) (pgconn.CommandTag, error) {
			pgSQL = q
			return pgconn.NewCommandTag("UPDATE 0"), nil
		},
	}
	pg := &PostgreSqlDb{conn: pgClient}
	prevLog := log
	log = logger.New(silentWriter{}, logger.Error, false)
	t.Cleanup(func() { log = prevLog })
	pg.InitSql("soc_raindrop_worker")
	if _, err := pg.HeartbeatWorker(ctx, &model.RaindropWorker{Id: 1, Version: 2}); !errors.Is(err, consts.ErrMsgWorkerLeaseLost) {
		t.Fatalf("expected ErrMsgWorkerLeaseLost, got %v", err)
	}
	if !strings.Contains(pgSQL, `"del_flag" = 2`) {
		t.Fatalf("PG HeartbeatWorker SQL must enforce del_flag = 2, got: %s", pgSQL)
	}
}


