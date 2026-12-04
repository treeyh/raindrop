package db

import (
	"context"
	"database/sql"
	"github.com/jackc/pgx/v5/pgxpool"
	"regexp"
	"strings"
	"sync"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"github.com/treeyh/raindrop/config"
	"github.com/treeyh/raindrop/consts"
	"github.com/treeyh/raindrop/logger"
	"github.com/treeyh/raindrop/model"
)

const defaultTableName = "soc_raindrop_worker"

var (
	Db IDb

	// Db  *MySqlDb

	dbPoolMu sync.Mutex

	_mysqlDb *sql.DB

	_pgDbPool *pgxpool.Pool

	log logger.ILogger

	tableName = defaultTableName
)

type IDb interface {
	// InitSql 初始化
	InitSql(tableName string)

	// GetNowTime 获取数据库当前时间
	GetNowTime(ctx context.Context) (time.Time, error)

	// ExistTable 表是否存在
	ExistTable(ctx context.Context) (bool, error)

	// InitTableWorkers 初始化workers
	InitTableWorkers(ctx context.Context, beginId int64, endId int64) error

	// GetBeforeWorker 找到该节点之前的worker
	GetBeforeWorker(ctx context.Context, code string) (*model.RaindropWorker, error)

	// QueryFreeWorkers 查询空闲的workers
	QueryFreeWorkers(ctx context.Context, heartbeatTime time.Time) ([]model.RaindropWorker, error)

	// ActivateWorker 激活启用worker
	ActivateWorker(ctx context.Context, id int64, code string, timeUnit int, version int64) (*model.RaindropWorker, error)

	// HeartbeatWorker 心跳
	HeartbeatWorker(ctx context.Context, worker *model.RaindropWorker) (*model.RaindropWorker, error)

	// ReleaseWorker 优雅释放worker槽位
	ReleaseWorker(ctx context.Context, worker *model.RaindropWorker) error

	// GetWorkerById 根据id获取worker
	GetWorkerById(ctx context.Context, id int64) (*model.RaindropWorker, error)
}

func resolveTableName(name string) (string, error) {
	if err := config.ValidateTableName(name); err != nil {
		return "", err
	}
	if name == "" {
		return defaultTableName, nil
	}
	return name, nil
}

// InitMySqlDb 初始化MySql
func InitMySqlDb(ctx context.Context, dbConfig config.RainDropDbConfig, l logger.ILogger) error {
	if l == nil {
		l = logger.NewDefault()
	}

	targetTable, err := resolveTableName(dbConfig.TableName)
	if err != nil {
		l.Error(ctx, err.Error(), err)
		return err
	}

	newDb, err := sql.Open(dbConfig.DbType, dbConfig.DbUrl)
	if err != nil {
		l.Error(ctx, consts.ErrMsgDatabaseInitFail.Error(), err)
		return err
	}

	newDb.SetMaxOpenConns(consts.DbMaxOpenConns)
	newDb.SetMaxIdleConns(consts.DbMaxIdleConns)

	if err = newDb.PingContext(ctx); err != nil {
		_ = newDb.Close()
		l.Error(ctx, consts.ErrMsgDatabaseInitFail.Error(), err)
		return err
	}

	newImpl := &MySqlDb{db: newDb}
	newImpl.InitSql(targetTable)

	dbPoolMu.Lock()
	_ = closePoolsLocked()
	_mysqlDb = newDb
	tableName = targetTable
	log = l
	Db = newImpl
	dbPoolMu.Unlock()
	return nil
}

// InitPostgreSqlDb 初始化PostgreSql
func InitPostgreSqlDb(ctx context.Context, dbConfig config.RainDropDbConfig, l logger.ILogger) error {
	if l == nil {
		l = logger.NewDefault()
	}

	targetTable, err := resolveTableName(dbConfig.TableName)
	if err != nil {
		l.Error(ctx, err.Error(), err)
		return err
	}

	dbUrl := normalizePostgresURL(dbConfig.DbUrl)
	newPool, err := pgxpool.New(ctx, dbUrl)
	if err != nil {
		l.Error(ctx, consts.ErrMsgDatabaseInitFail.Error(), err)
		return err
	}

	if err = newPool.Ping(ctx); err != nil {
		newPool.Close()
		l.Error(ctx, consts.ErrMsgDatabaseInitFail.Error(), err)
		return err
	}

	newImpl := &PostgreSqlDb{conn: newPool}
	newImpl.InitSql(targetTable)

	dbPoolMu.Lock()
	_ = closePoolsLocked()
	_pgDbPool = newPool
	tableName = targetTable
	log = l
	Db = newImpl
	dbPoolMu.Unlock()
	return nil
}

var libpqKeyPrefixPattern = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*\s*=`)

func normalizePostgresURL(raw string) string {
	dbUrl := strings.TrimSpace(raw)
	if dbUrl == "" {
		return ""
	}
	lower := strings.ToLower(dbUrl)
	// pgx/v5 对 scheme 大小写敏感，必须归一化为小写 postgres:// 或 postgresql://
	if strings.HasPrefix(lower, "postgres://") {
		return "postgres://" + dbUrl[len("postgres://"):]
	}
	if strings.HasPrefix(lower, "postgresql://") {
		return "postgresql://" + dbUrl[len("postgresql://"):]
	}
	// libpq key=value 格式（以合法参数名=开头，兼容等号前空白及密码含 @）原样透传；其余兼容无 scheme 前缀的历史写法
	if libpqKeyPrefixPattern.MatchString(dbUrl) {
		return dbUrl
	}
	return "postgres://" + dbUrl
}

func InitTableWorkers(ctx context.Context, beginId int64, endId int64) error {
	return Db.InitTableWorkers(ctx, beginId, endId)
}

// Close 关闭数据库连接池（幂等、并发安全）
func Close() error {
	dbPoolMu.Lock()
	defer dbPoolMu.Unlock()
	return closePoolsLocked()
}

func closePoolsLocked() error {
	var err error
	if _mysqlDb != nil {
		err = _mysqlDb.Close()
		_mysqlDb = nil
	}
	if _pgDbPool != nil {
		_pgDbPool.Close()
		_pgDbPool = nil
	}
	return err
}
