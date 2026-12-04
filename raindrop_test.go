package raindrop

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/treeyh/raindrop/config"
	"github.com/treeyh/raindrop/consts"
	"github.com/treeyh/raindrop/db"
	"github.com/treeyh/raindrop/logger"
	"github.com/treeyh/raindrop/model"
	"github.com/treeyh/raindrop/worker"
)

type stubRaindropDb struct {
	worker        *model.RaindropWorker
	nowTime       time.Time
	getNowErr     error
	existTable    bool
	initTableErr  error
	queryFreeList []model.RaindropWorker
	useFreeList   bool
	releaseFn     func(context.Context, *model.RaindropWorker) error
}

func (s *stubRaindropDb) InitSql(string) {}
func (s *stubRaindropDb) GetNowTime(context.Context) (time.Time, error) {
	if s.getNowErr != nil {
		return time.Time{}, s.getNowErr
	}
	if !s.nowTime.IsZero() {
		return s.nowTime, nil
	}
	return time.Now(), nil
}
func (s *stubRaindropDb) ExistTable(context.Context) (bool, error) {
	if s.initTableErr != nil {
		return false, nil
	}
	return true, nil
}
func (s *stubRaindropDb) InitTableWorkers(context.Context, int64, int64) error {
	return s.initTableErr
}
func (s *stubRaindropDb) GetBeforeWorker(context.Context, string) (*model.RaindropWorker, error) {
	return nil, nil
}
func (s *stubRaindropDb) QueryFreeWorkers(context.Context, time.Time) ([]model.RaindropWorker, error) {
	if s.useFreeList {
		return s.queryFreeList, nil
	}
	if s.worker == nil {
		return nil, nil
	}
	return []model.RaindropWorker{*s.worker}, nil
}
func (s *stubRaindropDb) ActivateWorker(_ context.Context, id int64, code string, timeUnit int, version int64) (*model.RaindropWorker, error) {
	now := time.Now()
	s.worker = &model.RaindropWorker{
		Id:            id,
		Code:          code,
		TimeUnit:      consts.TimeUnit(timeUnit),
		HeartbeatTime: now,
		CreateTime:    now,
		UpdateTime:    now,
		Version:       version + 1,
		DelFlag:       2,
	}
	return s.worker, nil
}
func (s *stubRaindropDb) HeartbeatWorker(_ context.Context, w *model.RaindropWorker) (*model.RaindropWorker, error) {
	cp := *w
	cp.Version++
	return &cp, nil
}
func (s *stubRaindropDb) ReleaseWorker(ctx context.Context, w *model.RaindropWorker) error {
	if s.releaseFn != nil {
		return s.releaseFn(ctx, w)
	}
	return nil
}
func (s *stubRaindropDb) GetWorkerById(context.Context, int64) (*model.RaindropWorker, error) {
	cp := *s.worker
	return &cp, nil
}

func TestInitWithNilLoggerPropagatesDefaultLogger(t *testing.T) {
	prevDb := db.Db
	db.Db = &stubRaindropDb{worker: &model.RaindropWorker{Id: 4, Version: 1, DelFlag: 2}}
	t.Cleanup(func() {
		db.Db = prevDb
	})

	ctx := context.WithValue(context.Background(), consts.ProjectName, consts.SkipHeartbeat)
	conf := config.RainDropConfig{
		IdMode:           consts.IdModeSnowflake,
		Logger:           nil,
		ServicePort:      8080,
		TimeUnit:         consts.TimeUnitSecond,
		StartTimeStamp:   time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC),
		TimeStampLength:  31,
		WorkIdLength:     4,
		ServiceMinWorkId: 1,
		ServiceMaxWorkId: 15,
		TimeBackBitValue: 0,
		EndBitsLength:    1,
		EndBitsValue:     0,
	}

	initLogger(ctx, &conf)
	if conf.Logger == nil {
		t.Fatal("expected initLogger to populate default conf.Logger when nil")
	}
	if err := initRaindrop(ctx, conf); err != nil {
		t.Fatalf("initRaindrop failed with default logger: %v", err)
	}
	id, err := NewIdContext(ctx)
	if err != nil {
		t.Fatalf("NewIdContext failed: %v", err)
	}
	if id <= 0 {
		t.Fatalf("expected positive id, got %d", id)
	}
}

func TestInitDbRejectsUnsupportedDbType(t *testing.T) {
	ctx := context.Background()
	conf := config.RainDropConfig{
		DbConfig: config.RainDropDbConfig{
			DbType: "sqlite",
			DbUrl:  "file:test.db",
		},
	}
	initLogger(ctx, &conf)
	err := initDb(ctx, conf)
	if err == nil {
		t.Fatal("expected initDb to fail for unsupported DbType, got nil")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "unsupported") {
		t.Fatalf("expected explicit unsupported DbType error (not postgres fallback error), got: %v", err)
	}
}

type noopLogWriter struct{}

func (noopLogWriter) Printf(context.Context, string, ...interface{}) {}

func newSilentLogger() logger.ILogger {
	return logger.New(noopLogWriter{}, logger.Error, false)
}

func baseRaindropConf() config.RainDropConfig {
	return config.RainDropConfig{
		IdMode: consts.IdModeSnowflake,
		DbConfig: config.RainDropDbConfig{
			DbType: consts.DbTypeMySql,
			DbUrl:  "user:pass@(127.0.0.1:1)/test?timeout=50ms",
		},
		Logger:           newSilentLogger(),
		ServicePort:      8080,
		TimeUnit:         consts.TimeUnitSecond,
		StartTimeStamp:   time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC),
		TimeStampLength:  31,
		WorkIdLength:     4,
		ServiceMinWorkId: 1,
		ServiceMaxWorkId: 15,
		TimeBackBitValue: 0,
		EndBitsLength:    1,
		EndBitsValue:     0,
	}
}

func TestFacadeNewIdAndByCodeAndCustomLogger(t *testing.T) {
	prevDb := db.Db
	db.Db = &stubRaindropDb{worker: &model.RaindropWorker{Id: 5, Version: 1, DelFlag: 2}}
	t.Cleanup(func() { db.Db = prevDb })

	ctx := context.WithValue(context.Background(), consts.ProjectName, consts.SkipHeartbeat)
	conf := baseRaindropConf()
	customLog := newSilentLogger()
	conf.Logger = customLog

	initLogger(ctx, &conf)
	if log != customLog {
		t.Fatal("expected initLogger to keep provided custom logger")
	}
	if err := initRaindrop(ctx, conf); err != nil {
		t.Fatalf("initRaindrop failed: %v", err)
	}

	id1, err := NewId()
	if err != nil || id1 <= 0 {
		t.Fatalf("NewId = (%d, %v)", id1, err)
	}
	id2, err := NewIdByCode("order")
	if err != nil || id2 <= 0 {
		t.Fatalf("NewIdByCode = (%d, %v)", id2, err)
	}
	id3, err := NewIdContextByCode(ctx, "order")
	if err != nil || id3 <= id2 {
		t.Fatalf("NewIdContextByCode = (%d, %v), want > %d", id3, err, id2)
	}
}

func TestInitDbMySqlAndPostgresErrorPaths(t *testing.T) {
	ctx := context.Background()
	conf := baseRaindropConf()
	initLogger(ctx, &conf)

	conf.DbConfig.DbType = consts.DbTypeMySql
	conf.DbConfig.DbUrl = "user:pass@tcp(127.0.0.1:1)/test?timeout=50ms"
	if err := initDb(ctx, conf); err == nil {
		t.Fatal("expected mysql initDb to fail on unreachable port")
	}

	conf.DbConfig.DbType = consts.DbTypePostgreSQL
	conf.DbConfig.DbUrl = "postgres://user:pass@127.0.0.1:1/test?connect_timeout=1"
	if err := initDb(ctx, conf); err == nil {
		t.Fatal("expected postgresql initDb to fail on unreachable port")
	}
}

func TestInitRaindropErrorAndTimeIntervalPaths(t *testing.T) {
	prevDb := db.Db
	t.Cleanup(func() { db.Db = prevDb })

	ctx := context.WithValue(context.Background(), consts.ProjectName, consts.SkipHeartbeat)
	conf := baseRaindropConf()
	initLogger(ctx, &conf)

	// 1. GetNowTime 失败
	nowErr := errors.New("db now fail")
	db.Db = &stubRaindropDb{getNowErr: nowErr}
	if err := initRaindrop(ctx, conf); !errors.Is(err, nowErr) {
		t.Fatalf("expected GetNowTime error, got %v", err)
	}

	// 2. 数据库时间偏差超过 ±30s 触发 panic
	for _, offset := range []time.Duration{
		time.Duration(consts.DatabaseTimeInterval+10) * time.Second,
		-time.Duration(consts.DatabaseTimeInterval+10) * time.Second,
	} {
		db.Db = &stubRaindropDb{nowTime: time.Now().Add(offset)}
		var recovered any
		func() {
			defer func() { recovered = recover() }()
			_ = initRaindrop(ctx, conf)
		}()
		if recovered == nil {
			t.Fatalf("expected panic for DB time offset %v", offset)
		}
	}

	// 3. InitTableWorkers 失败
	tblErr := errors.New("create table fail")
	db.Db = &stubRaindropDb{initTableErr: tblErr}
	if err := initRaindrop(ctx, conf); !errors.Is(err, tblErr) {
		t.Fatalf("expected InitTableWorkers error, got %v", err)
	}

	// 4. worker.Init 失败（无可用 worker）
	db.Db = &stubRaindropDb{useFreeList: true, queryFreeList: nil}
	if err := initRaindrop(ctx, conf); !errors.Is(err, consts.ErrMsgWorkersNotAvailable) {
		t.Fatalf("expected ErrMsgWorkersNotAvailable, got %v", err)
	}
}

func TestInitFatalOnBadConfigOrDbFailure(t *testing.T) {
	ctx := context.Background()

	// 1. 配置非法触发 Fatal panic
	badConf := baseRaindropConf()
	badConf.TimeUnit = 0
	var rec any
	func() {
		defer func() { rec = recover() }()
		Init(ctx, badConf)
	}()
	if rec == nil {
		t.Fatal("expected Init to panic via Fatal on invalid config")
	}

	// 2. initDb 失败触发 Fatal panic
	dbFailConf := baseRaindropConf()
	dbFailConf.DbConfig.DbUrl = "user:pass@tcp(127.0.0.1:1)/test?timeout=50ms"
	rec = nil
	func() {
		defer func() { rec = recover() }()
		Init(ctx, dbFailConf)
	}()
	if rec == nil {
		t.Fatal("expected Init to panic via Fatal on DB connection failure")
	}
}

func TestRaindropClose(t *testing.T) {
	prevDb := db.Db
	released := false
	sdb := &stubRaindropDb{
		worker: &model.RaindropWorker{Id: 6, Version: 1, DelFlag: 2},
	}
	sdb.releaseFn = func(context.Context, *model.RaindropWorker) error {
		released = true
		return nil
	}
	db.Db = sdb
	t.Cleanup(func() { db.Db = prevDb })

	ctx := context.WithValue(context.Background(), consts.ProjectName, consts.SkipHeartbeat)
	conf := baseRaindropConf()
	conf.TimeUnit = consts.TimeUnitMillisecond
	conf.TimeStampLength = 44
	initLogger(ctx, &conf)
	if err := initRaindrop(ctx, conf); err != nil {
		t.Fatalf("initRaindrop failed: %v", err)
	}
	if err := Close(context.Background()); err != nil {
		t.Fatalf("raindrop.Close failed: %v", err)
	}
	if !released {
		t.Fatal("expected raindrop.Close to invoke db.ReleaseWorker")
	}
	if _, err := NewId(); !errors.Is(err, consts.ErrMsgWorkerLeaseLost) {
		t.Fatalf("expected ErrMsgWorkerLeaseLost after raindrop.Close, got %v", err)
	}
}

type captureLogWriter struct {
	lines []string
}

func (w *captureLogWriter) Printf(_ context.Context, msg string, _ ...interface{}) {
	w.lines = append(w.lines, msg)
}

func TestInitMasksDbPasswordInLogs(t *testing.T) {
	secrets := []struct {
		name   string
		dbType string
		url    string
		secret string
	}{
		{
			name:   "mysql dsn",
			dbType: consts.DbTypeMySql,
			url:    "dev_user:MySuperSecret123!@tcp(127.0.0.1:1)/testdb?timeout=50ms",
			secret: "MySuperSecret123!",
		},
		{
			name:   "postgres uri",
			dbType: consts.DbTypePostgreSQL,
			url:    "postgres://pg_user:PgSecret@Pass!@127.0.0.1:1/testdb?connect_timeout=1",
			secret: "PgSecret@Pass!",
		},
		{
			name:   "postgres libpq key-value",
			dbType: consts.DbTypePostgreSQL,
			url:    "host=127.0.0.1 port=1 user=pg_user password=LibpqSecret99 dbname=testdb connect_timeout=1",
			secret: "LibpqSecret99",
		},
	}

	for _, tc := range secrets {
		t.Run(tc.name, func(t *testing.T) {
			cw := &captureLogWriter{}
			conf := baseRaindropConf()
			conf.Logger = logger.New(cw, logger.Info, false)
			conf.DbConfig.DbType = tc.dbType
			conf.DbConfig.DbUrl = tc.url

			func() {
				defer func() { _ = recover() }()
				Init(context.Background(), conf)
			}()

			if len(cw.lines) == 0 {
				t.Fatal("expected init info log written")
			}
			for _, line := range cw.lines {
				if strings.Contains(line, tc.secret) {
					t.Fatalf("init log leaked plaintext DB password %q in line: %s", tc.secret, line)
				}
			}
			if !strings.Contains(cw.lines[0], "******") {
				t.Fatalf("expected masked password placeholder in init log, got: %s", cw.lines[0])
			}
		})
	}
}

func TestMaskDbUrl(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "empty",
			in:   "  ",
			want: "",
		},
		{
			name: "mysql without tcp wrapper",
			in:   "root:s3cr3t@(127.0.0.1:3306)/test?charset=utf8mb4",
			want: "root:******@(127.0.0.1:3306)/test?charset=utf8mb4",
		},
		{
			name: "postgres without password",
			in:   "postgres://readonly@127.0.0.1:5432/testdb",
			want: "postgres://readonly@127.0.0.1:5432/testdb",
		},
		{
			name: "libpq quoted password with spaces",
			in:   "host=127.0.0.1 user=proot password='my secret pass' dbname=test",
			want: "host=127.0.0.1 user=proot password=****** dbname=test",
		},
		{
			name: "query parameter password",
			in:   "postgres://user@127.0.0.1:5432/db?password=qsecret&sslmode=disable",
			want: "postgres://user@127.0.0.1:5432/db?password=******&sslmode=disable",
		},
		{
			name: "mysql password containing question mark",
			in:   "dev_user:Abc?1234@tcp(127.0.0.1:3306)/testdb?charset=utf8mb4",
			want: "dev_user:******@tcp(127.0.0.1:3306)/testdb?charset=utf8mb4",
		},
		{
			name: "postgres password containing question mark and at-sign with email in query",
			in:   "postgres://pg_user:Pg?Sec@ret!@127.0.0.1:5432/testdb?email=a@b.com&loc=Asia/Shanghai",
			want: "postgres://pg_user:******@127.0.0.1:5432/testdb?email=a@b.com&loc=Asia/Shanghai",
		},
		{
			name: "mysql password containing at-sign before question mark",
			in:   "dev_user:a@b?c@tcp(127.0.0.1:3306)/testdb?charset=utf8mb4",
			want: "dev_user:******@tcp(127.0.0.1:3306)/testdb?charset=utf8mb4",
		},
		{
			name: "postgres without userinfo but with email in query",
			in:   "postgres://127.0.0.1:5432/testdb?email=a@b.com&loc=Asia/Shanghai",
			want: "postgres://127.0.0.1:5432/testdb?email=a@b.com&loc=Asia/Shanghai",
		},
		{
			name: "postgres without query string but question mark in password",
			in:   "postgres://pg_user:Pg?123@127.0.0.1:5432/testdb",
			want: "postgres://pg_user:******@127.0.0.1:5432/testdb",
		},
		{
			name: "postgres without db path and query with email",
			in:   "postgres://pg_user:secret@127.0.0.1:5432?email=a@b.com",
			want: "postgres://pg_user:******@127.0.0.1:5432?email=a@b.com",
		},
		{
			name: "mysql password containing multiple question marks",
			in:   "dev_user:p??w@tcp(127.0.0.1:3306)/testdb?charset=utf8mb4",
			want: "dev_user:******@tcp(127.0.0.1:3306)/testdb?charset=utf8mb4",
		},
		{
			name: "mysql password containing slash before question mark",
			in:   "dev_user:a/b?c@tcp(127.0.0.1:3306)/testdb?charset=utf8mb4",
			want: "dev_user:******@tcp(127.0.0.1:3306)/testdb?charset=utf8mb4",
		},
		{
			name: "mysql password containing at-sign slash and multiple question marks with query email and slash",
			in:   "dev_user:a@b?c/d?e@tcp(127.0.0.1:3306)/testdb?email=a@b.com&loc=Asia/Shanghai",
			want: "dev_user:******@tcp(127.0.0.1:3306)/testdb?email=a@b.com&loc=Asia/Shanghai",
		},
		{
			name: "mysql password containing at-sign before question mark without query string",
			in:   "dev_user:a@b?c@tcp(127.0.0.1:3306)/testdb",
			want: "dev_user:******@tcp(127.0.0.1:3306)/testdb",
		},
		{
			name: "libpq key-value with ipv6 host and at-sign in password",
			in:   "host=::1 port=5432 user=proot password=p@ssword dbname=test sslmode=disable",
			want: "host=::1 port=5432 user=proot password=****** dbname=test sslmode=disable",
		},
		{
			name: "libpq key-value with ampersand in password",
			in:   "host=127.0.0.1 port=5432 user=pg_user password=My&Secret99 dbname=testdb",
			want: "host=127.0.0.1 port=5432 user=pg_user password=****** dbname=testdb",
		},
		{
			name: "libpq key-value with backslash-escaped space in password",
			in:   `host=127.0.0.1 user=pg_user password=my\ secret dbname=testdb`,
			want: "host=127.0.0.1 user=pg_user password=****** dbname=testdb",
		},
		{
			name: "query-less mysql dsn with slash and key-value in password",
			in:   "dev_user:a/b?k=v@tcp(127.0.0.1:3306)/testdb",
			want: "dev_user:******@tcp(127.0.0.1:3306)/testdb",
		},
		{
			name: "query-less mysql dsn with at-sign and key-value in password",
			in:   "dev_user:a@b?k=v@tcp(127.0.0.1:3306)/testdb",
			want: "dev_user:******@tcp(127.0.0.1:3306)/testdb",
		},
		{
			name: "query-less postgres url with slash and key-value in password",
			in:   "postgres://pg_user:a/b?k=v@127.0.0.1:5432/testdb",
			want: "postgres://pg_user:******@127.0.0.1:5432/testdb",
		},
		{
			name: "mysql dsn password containing scheme separator",
			in:   "dev_user:p://w@tcp(127.0.0.1:3306)/testdb?charset=utf8mb4",
			want: "dev_user:******@tcp(127.0.0.1:3306)/testdb?charset=utf8mb4",
		},
		{
			name: "libpq dsn with url in application_name and ampersand in password",
			in:   "host=127.0.0.1 user=pg password=My&Secret dbname=test application_name=https://svc",
			want: "host=127.0.0.1 user=pg password=****** dbname=test application_name=https://svc",
		},
		{
			name: "libpq dsn with spaces around equals and ampersand in password",
			in:   "host = 127.0.0.1 user = pg password = My&Secret dbname = test",
			want: "host = 127.0.0.1 user = pg password = ****** dbname = test",
		},
		{
			name: "default-addr mysql dsn with multi-param-like password",
			in:   "dev_user:a/b?k=v&m=n@/testdb",
			want: "dev_user:******@/testdb",
		},
		{
			name: "query-less postgres url with multi-param-like password",
			in:   "postgres://pg_user:a/b?k=v&m=n@127.0.0.1:5432/testdb",
			want: "postgres://pg_user:******@127.0.0.1:5432/testdb",
		},
		{
			name: "postgres url query password containing single quotes",
			in:   "postgres://pg_user@127.0.0.1:5432/testdb?password='a'SuperSecret&sslmode=disable",
			want: "postgres://pg_user@127.0.0.1:5432/testdb?password=******&sslmode=disable",
		},
		{
			name: "postgres url query password with empty leading quotes",
			in:   "postgres://pg_user@127.0.0.1:5432/testdb?password=''SuperSecret&sslmode=disable",
			want: "postgres://pg_user@127.0.0.1:5432/testdb?password=******&sslmode=disable",
		},
		{
			name: "postgres url query sslpassword",
			in:   "postgres://pg_user:pass@127.0.0.1:5432/testdb?sslmode=verify-full&sslpassword=keypass123",
			want: "postgres://pg_user:******@127.0.0.1:5432/testdb?sslmode=verify-full&sslpassword=******",
		},
		{
			name: "libpq sslpassword unquoted and quoted",
			in:   "host=127.0.0.1 user=pg password=My&Secret sslpassword='my key pass' dbname=test",
			want: "host=127.0.0.1 user=pg password=****** sslpassword=****** dbname=test",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := maskDbUrl(tc.in); got != tc.want {
				t.Fatalf("maskDbUrl(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestInitStopsRunningHeartbeatBeforeInitDb(t *testing.T) {
	prevDb := db.Db
	prevLog := log
	t.Cleanup(func() {
		_ = worker.Close(context.Background())
		db.Db = prevDb
		log = prevLog
	})

	db.Db = &stubRaindropDb{worker: &model.RaindropWorker{Id: 5, Version: 1, DelFlag: 2}}
	conf := config.RainDropConfig{
		IdMode:           consts.IdModeSnowflake,
		DbConfig:         config.RainDropDbConfig{DbType: consts.DbTypeMySql, DbUrl: "user:pass@tcp(127.0.0.1:1)/db?timeout=50ms"},
		Logger:           logger.New(noopLogWriter{}, logger.Error, false),
		ServicePort:      8080,
		TimeUnit:         consts.TimeUnitSecond,
		StartTimeStamp:   time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC),
		TimeStampLength:  31,
		WorkIdLength:     4,
		ServiceMinWorkId: 1,
		ServiceMaxWorkId: 15,
	}
	// 先启动一个带活跃后台心跳的 worker
	if err := worker.Init(context.Background(), conf); err != nil {
		t.Fatalf("worker.Init failed: %v", err)
	}
	if _, err := NewId(); err != nil {
		t.Fatalf("NewId should succeed before re-Init, got %v", err)
	}

	// 再次调用 raindrop.Init（连不上端口 1 会在 initDb 触发 Fatal/panic），
	// 但在此之前必须已经调用 worker.StopHeartbeat() 停止旧心跳协程并使旧租约失效
	didPanic := false
	func() {
		defer func() {
			if recover() != nil {
				didPanic = true
			}
		}()
		Init(context.Background(), conf)
	}()
	if !didPanic {
		t.Fatal("expected Init to panic on unreachable DB port")
	}
	if _, err := NewId(); !errors.Is(err, consts.ErrMsgWorkerLeaseLost) {
		t.Fatalf("expected NewId to fail with ErrMsgWorkerLeaseLost after StopHeartbeat, got %v", err)
	}
}





