package raindrop

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/treeyh/raindrop/config"
	"github.com/treeyh/raindrop/consts"
	"github.com/treeyh/raindrop/db"
	"github.com/treeyh/raindrop/logger"
	"github.com/treeyh/raindrop/utils"
	"github.com/treeyh/raindrop/worker"
)

var (
	log logger.ILogger

	dsnPasswordPattern    = regexp.MustCompile(`(?i)(\bpassword\s*=\s*)('(?:[^'\\]|\\.)*'|[^\s&]+)`)
	libpqPasswordPattern  = regexp.MustCompile(`(?i)(\bpassword\s*=\s*)('(?:[^'\\]|\\.)*'|(?:\\.|[^\s])+)`)
	libpqKeyPrefixPattern = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*=`)
	urlQueryKeyPattern    = regexp.MustCompile(`^[a-zA-Z0-9_.-]+=`)
	mysqlHostAddrPattern  = regexp.MustCompile(`@[a-zA-Z0-9_-]*\([^)]*\)/`)
)

// Init 初始化
func Init(ctx context.Context, conf config.RainDropConfig) {

	initLogger(ctx, &conf)
	log.Info(ctx, "raindrop init. config: "+utils.ToJsonIgnoreError(sanitizeConfigForLog(conf)))

	err := config.CheckConfig(ctx, &conf)
	if err != nil {
		log.Fatal(ctx, "config check fail: "+err.Error(), err)
	}
	log.Debug(ctx, "check config over.")
	// 重复 Init 切换连接池前先停止已有后台心跳协程，避免旧心跳与 initDb 并发读写全局 DB 连接池
	worker.StopHeartbeat()
	err = initDb(ctx, conf)
	if err != nil {
		log.Fatal(ctx, "init db fail: "+err.Error(), err)
	}

	log.Debug(ctx, "init db over.")
	err = initRaindrop(ctx, conf)
	if err != nil {
		log.Fatal(ctx, "init raindrop fail: "+err.Error(), err)
	}
}

// NewId 获取新id
func NewId() (int64, error) {
	ctx := context.Background()
	return NewIdContext(ctx)
}

// NewIdContext 获取新id
func NewIdContext(ctx context.Context) (int64, error) {
	return worker.NewId(ctx)
}

// NewIdByCode 基于code获取新id
func NewIdByCode(code string) (int64, error) {
	ctx := context.Background()
	return NewIdContextByCode(ctx, code)
}

// NewIdContextByCode 基于code获取新id
func NewIdContextByCode(ctx context.Context, code string) (int64, error) {
	return worker.NewIdByCode(ctx, code)
}

// Close 优雅关闭雨滴发号器：停止发号与心跳、主动释放 worker 槽位并关闭数据库连接池
func Close(ctx context.Context) error {
	workerErr := worker.Close(ctx)
	dbErr := db.Close()
	if workerErr != nil {
		return workerErr
	}
	return dbErr
}

// initLogger 初始化日志
func initLogger(ctx context.Context, conf *config.RainDropConfig) {
	if conf.Logger != nil {
		log = conf.Logger
	} else {
		log = logger.New(&logger.DefaultWriter{}, logger.Info, true)
		conf.Logger = log
	}
}

func sanitizeConfigForLog(conf config.RainDropConfig) config.RainDropConfig {
	conf.DbConfig.DbUrl = maskDbUrl(conf.DbConfig.DbUrl)
	conf.Logger = nil
	return conf
}

func maskDbUrl(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	prefix := ""
	rest := s
	if schemeIdx := strings.Index(s, "://"); schemeIdx >= 0 {
		prefix = s[:schemeIdx+3]
		rest = s[schemeIdx+3:]
	} else if libpqKeyPrefixPattern.MatchString(s) {
		// PostgreSQL libpq key=value 格式：未加引号的值仅按空白截断，不被 '&' 分隔，且支持反斜杠转义空格
		return libpqPasswordPattern.ReplaceAllString(s, "${1}******")
	}

	atIdx := -1
	if prefix == "" {
		// MySQL DSN 协议包装形式（@tcp(...)/、@unix(...)/、@(...)/）可直接精准定位主机分隔符 '@'
		if locs := mysqlHostAddrPattern.FindAllStringIndex(rest, -1); len(locs) > 0 {
			atIdx = locs[len(locs)-1][0]
		}
	}
	if atIdx < 0 {
		authority := rest
		if lastQ := strings.LastIndex(rest, "?"); lastQ >= 0 {
			beforeQ := rest[:lastQ]
			afterQ := rest[lastQ+1:]
			if isUrlQueryBoundary(beforeQ, afterQ) {
				authority = beforeQ
			}
		}
		atIdx = strings.LastIndex(authority, "@")
	}
	if atIdx >= 0 {
		userInfo := rest[:atIdx]
		if colonIdx := strings.Index(userInfo, ":"); colonIdx >= 0 {
			rest = userInfo[:colonIdx+1] + "******" + rest[atIdx:]
		}
	}
	return dsnPasswordPattern.ReplaceAllString(prefix+rest, "${1}******")
}

func isUrlQueryBoundary(beforeQ, afterQ string) bool {
	if !strings.Contains(beforeQ, "@") && !strings.Contains(beforeQ, "/") {
		return false
	}
	if afterQ == "" {
		return true
	}
	if !urlQueryKeyPattern.MatchString(afterQ) {
		return false
	}
	// 若首个参数内出现 "@.../"（如无 query 的密码含 "?k=v@host/db"），说明 '?' 位于密码内部而非 query 边界
	firstParam := afterQ
	if ampIdx := strings.Index(firstParam, "&"); ampIdx >= 0 {
		firstParam = firstParam[:ampIdx]
	}
	if atIdx := strings.Index(firstParam, "@"); atIdx >= 0 && strings.Contains(firstParam[atIdx+1:], "/") {
		return false
	}
	return true
}

// initDb 初始化数据库
func initDb(ctx context.Context, conf config.RainDropConfig) error {
	var err error
	dbType := strings.ToLower(strings.TrimSpace(conf.DbConfig.DbType))
	if consts.DbTypeMySql == dbType {
		err = db.InitMySqlDb(ctx, conf.DbConfig, log)
	} else if consts.DbTypePostgreSQL == dbType {
		err = db.InitPostgreSqlDb(ctx, conf.DbConfig, log)
	} else {
		err = errors.New("unsupported DbType: " + conf.DbConfig.DbType)
	}
	if err != nil {
		log.Error(ctx, err.Error(), err)
		return err
	}

	log.Debug(ctx, "raindrop database initialization completed.")
	return nil
}

// initRaindrop 初始化雨滴
func initRaindrop(ctx context.Context, conf config.RainDropConfig) error {
	err := checkDbTimeInterval(ctx)
	if err != nil {
		return err
	}
	err = db.InitTableWorkers(ctx, conf.ServiceMinWorkId, conf.ServiceMaxWorkId)
	if err != nil {
		log.Error(ctx, err.Error(), err)
		return err
	}
	if conf.Logger == nil {
		conf.Logger = log
	}
	err = worker.Init(ctx, conf)
	if err != nil {
		log.Error(ctx, err.Error(), err)
		return err
	}
	return nil
}

// checkDbTimeInterval 校验服务器时间和db时间间隔
func checkDbTimeInterval(ctx context.Context) error {
	now := time.Now()
	dbNow, err := db.Db.GetNowTime(ctx)

	if err != nil {
		log.Error(ctx, "get database now time fail: "+err.Error(), err)
		return err
	}

	if now.Unix() > (dbNow.Unix()+consts.DatabaseTimeInterval) || now.Unix() < (dbNow.Unix()-consts.DatabaseTimeInterval) {
		log.Error(ctx, consts.ErrMsgDatabaseServerTimeInterval.Error()+". system now time:"+now.String()+"; system now unix: "+strconv.FormatInt(now.Unix(), 10)+" ; db now time:"+dbNow.String()+"; db now unix: "+strconv.FormatInt(dbNow.Unix(), 10))
		panic(consts.ErrMsgDatabaseServerTimeInterval.Error())
		// return consts.ErrMsgDatabaseServerTimeInterval
	}
	return nil
}
