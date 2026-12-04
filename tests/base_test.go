package tests

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	_ "github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/treeyh/raindrop/config"
	"github.com/treeyh/raindrop/consts"
	"github.com/treeyh/raindrop/logger"
	"os"
	"regexp"
	"strings"
	"time"
)

const (
	port = 8888

	workerLength = 4

	minWorkerId = 10

	maxWorkerId = 15
)

var (
	_mysqlDbConn *sql.DB

	_pgDbPool *pgxpool.Pool

	tableName = "soc_raindrop_worker"
)

func init() {
	ctx := getTestContext()

	dbConfig := getTestConfig()
	if strings.TrimSpace(dbConfig.DbUrl) == "" {
		return
	}
	if consts.DbTypeMySql == strings.ToLower(dbConfig.DbType) {
		_ = initTestMySqlDb(ctx)
	} else {
		_ = initTestPostgreSqlDb(ctx)
	}
}

func getTestSkipHeartbeatContext() context.Context {
	ctx := context.WithValue(context.Background(), consts.ProjectName, consts.SkipHeartbeat)
	return ctx
}

func getTestContext() context.Context {
	ctx := context.WithValue(context.Background(), consts.ProjectName, consts.ProjectName)
	return ctx
}

const defaultTestConfigFile = "test_config.local.json"

func loadTestFileConfig() config.RainDropDbConfig {
	cfgPath := strings.TrimSpace(os.Getenv("RAINDROP_TEST_CONFIG"))
	if cfgPath == "" {
		cfgPath = defaultTestConfigFile
	}
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		if !os.IsNotExist(err) {
			fmt.Fprintf(os.Stderr, "raindrop tests: failed to read %s: %v\n", cfgPath, err)
		}
		return config.RainDropDbConfig{}
	}
	var cfg config.RainDropDbConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		fmt.Fprintf(os.Stderr, "raindrop tests: failed to parse %s: %v\n", cfgPath, err)
		return config.RainDropDbConfig{}
	}
	return cfg
}

func getTestTableName() string {
	if tbl := strings.TrimSpace(os.Getenv("RAINDROP_TEST_TABLE_NAME")); tbl != "" {
		return tbl
	}
	if tbl := strings.TrimSpace(loadTestFileConfig().TableName); tbl != "" {
		return tbl
	}
	return tableName
}

func getTestConfig() config.RainDropDbConfig {
	fileCfg := loadTestFileConfig()

	dbType := strings.TrimSpace(os.Getenv("RAINDROP_TEST_DB_TYPE"))
	if dbType == "" {
		dbType = strings.TrimSpace(fileCfg.DbType)
	}
	if dbType == "" {
		dbType = consts.DbTypePostgreSQL
	}

	dbUrl := strings.TrimSpace(os.Getenv("RAINDROP_TEST_DB_URL"))
	if dbUrl == "" {
		dbUrl = strings.TrimSpace(fileCfg.DbUrl)
	}

	tbl := strings.TrimSpace(os.Getenv("RAINDROP_TEST_TABLE_NAME"))
	if tbl == "" {
		tbl = strings.TrimSpace(fileCfg.TableName)
	}
	if tbl == "" {
		tbl = tableName
	}

	return config.RainDropDbConfig{
		DbType:    dbType,
		DbUrl:     dbUrl,
		TableName: tbl,
	}
}

func getTestStdoutLogger() logger.ILogger {
	d := logger.DefaultWriter{}
	return logger.New(&d, logger.Info, true)
}

func getTestStdoutDebugLogger() logger.ILogger {
	d := logger.DefaultWriter{}
	return logger.New(&d, logger.Debug, true)
}

func getTestSecondConfig() config.RainDropConfig {
	return config.RainDropConfig{
		IdMode:                  consts.IdModeSnowflake,
		DbConfig:                getTestConfig(),
		Logger:                  getTestStdoutLogger(),
		ServicePort:             port,
		TimeUnit:                consts.TimeUnitSecond,
		StartTimeStamp:          time.Date(2023, 3, 1, 0, 0, 0, 0, time.Local),
		TimeStampLength:         31,
		PriorityEqualCodeWorkId: false,
		WorkIdLength:            workerLength,
		ServiceMinWorkId:        minWorkerId,
		ServiceMaxWorkId:        maxWorkerId,
		TimeBackBitValue:        0,
		EndBitsLength:           0,
		EndBitsValue:            0,
	}
}

func getTestMinuteConfig() config.RainDropConfig {
	return config.RainDropConfig{
		IdMode:                  consts.IdModeSnowflake,
		DbConfig:                getTestConfig(),
		Logger:                  getTestStdoutLogger(),
		ServicePort:             port,
		TimeUnit:                consts.TimeUnitMinute,
		StartTimeStamp:          time.Date(2023, 3, 1, 0, 0, 0, 0, time.Local),
		TimeStampLength:         26,
		PriorityEqualCodeWorkId: true,
		WorkIdLength:            workerLength,
		ServiceMinWorkId:        minWorkerId,
		ServiceMaxWorkId:        maxWorkerId,
		TimeBackBitValue:        0,
		EndBitsLength:           0,
		EndBitsValue:            0,
	}
}

func getTestSimpleMillisecondConfig() config.RainDropConfig {
	return config.RainDropConfig{
		IdMode:                  consts.IdModeSnowflake,
		DbConfig:                getTestConfig(),
		Logger:                  getTestStdoutDebugLogger(),
		ServicePort:             port,
		TimeUnit:                consts.TimeUnitMillisecond,
		StartTimeStamp:          time.Date(2023, 1, 1, 0, 0, 0, 0, time.Local),
		TimeStampLength:         41,
		PriorityEqualCodeWorkId: false,
		WorkIdLength:            workerLength,
		ServiceMinWorkId:        minWorkerId,
		ServiceMaxWorkId:        maxWorkerId,
		TimeBackBitValue:        0,
		EndBitsLength:           0,
		EndBitsValue:            0,
	}
}

func getTestMillisecondConfig() config.RainDropConfig {
	return config.RainDropConfig{
		IdMode:                  consts.IdModeSnowflake,
		DbConfig:                getTestConfig(),
		Logger:                  getTestStdoutLogger(),
		ServicePort:             port,
		TimeUnit:                consts.TimeUnitMillisecond,
		StartTimeStamp:          time.Date(2023, 1, 1, 0, 0, 0, 0, time.Local),
		TimeStampLength:         44,
		PriorityEqualCodeWorkId: false,
		WorkIdLength:            workerLength,
		ServiceMinWorkId:        minWorkerId,
		ServiceMaxWorkId:        maxWorkerId,
		TimeBackBitValue:        0,
		EndBitsLength:           1,
		EndBitsValue:            0,
	}
}

// initTestMySqlDb 初始化MySql
func initTestMySqlDb(ctx context.Context) error {
	dbConfig := getTestConfig()
	var err error
	_mysqlDbConn, err = sql.Open(dbConfig.DbType, dbConfig.DbUrl)
	if err != nil {
		return err
	}

	_mysqlDbConn.SetMaxOpenConns(consts.DbMaxOpenConns)
	_mysqlDbConn.SetMaxIdleConns(consts.DbMaxIdleConns)

	err = _mysqlDbConn.Ping()
	if err != nil {
		_ = _mysqlDbConn.Close()
		_mysqlDbConn = nil
		return err
	}
	return nil
}

var testLibpqKeyPrefixPattern = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*\s*=`)

// initTestPostgreSqlDb 初始化PostgreSql
func initTestPostgreSqlDb(ctx context.Context) error {
	dbConfig := getTestConfig()
	var err error
	dbUrl := strings.TrimSpace(dbConfig.DbUrl)
	lower := strings.ToLower(dbUrl)
	if strings.HasPrefix(lower, "postgres://") {
		dbUrl = "postgres://" + dbUrl[len("postgres://"):]
	} else if strings.HasPrefix(lower, "postgresql://") {
		dbUrl = "postgresql://" + dbUrl[len("postgresql://"):]
	} else if dbUrl != "" && !testLibpqKeyPrefixPattern.MatchString(dbUrl) {
		dbUrl = "postgres://" + dbUrl
	}
	_pgDbPool, err = pgxpool.New(ctx, dbUrl)
	if err != nil {
		return err
	}

	err = _pgDbPool.Ping(ctx)
	if err != nil {
		_pgDbPool.Close()
		_pgDbPool = nil
		return err
	}
	return nil
}

// dropTestWorkerTable 删除表
func dropTestWorkerTable(ctx context.Context, dbType string) error {
	tbl := getTestTableName()

	if strings.ToLower(strings.TrimSpace(dbType)) == consts.DbTypeMySql {
		if _mysqlDbConn == nil {
			return errors.New("mysql test db not initialized (set RAINDROP_TEST_DB_URL)")
		}
		_, err := _mysqlDbConn.ExecContext(ctx, "DROP TABLE IF EXISTS `"+tbl+"`;")
		return err
	}
	if _pgDbPool == nil {
		return errors.New("postgresql test db not initialized (set RAINDROP_TEST_DB_URL)")
	}
	_, err := _pgDbPool.Exec(ctx, `DROP TABLE IF EXISTS "`+tbl+`";`)
	return err
}

// updateWorker 更新 Worker
func updateWorker(ctx context.Context, id int64, code string, timeUnit int, heartbeatTime time.Time) error {
	tbl := getTestTableName()
	if _mysqlDbConn != nil {
		s := "UPDATE `" + tbl + "` SET `code` = ?, `time_unit` = ?, `heartbeat_time` = ? WHERE `id` = ? "
		_, err := _mysqlDbConn.ExecContext(ctx, s, code, timeUnit, heartbeatTime, id)
		return err
	}
	if _pgDbPool != nil {
		s := `UPDATE "` + tbl + `" SET "code" = $1, "time_unit" = $2, "heartbeat_time" = $3 WHERE "id" = $4 `
		_, err := _pgDbPool.Exec(ctx, s, code, timeUnit, heartbeatTime, id)
		return err
	}
	return errors.New("test db not initialized (set RAINDROP_TEST_DB_URL)")
}
