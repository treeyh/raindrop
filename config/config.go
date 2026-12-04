package config

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/treeyh/raindrop/consts"
	"github.com/treeyh/raindrop/logger"
)

// 表名上限 51 字符，确保 PostgreSQL 自动创建的 idx_<tableName>_hb_time 索引名不超过 63 字节 NAMEDATALEN 上限
var validTableNamePattern = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,50}$`)

// ValidateTableName 校验自定义表名是否为合法 SQL 标识符（空值表示使用默认表名）
func ValidateTableName(tableName string) error {
	if tableName == "" {
		return nil
	}
	if !validTableNamePattern.MatchString(tableName) {
		return errors.New("invalid TableName: must match ^[a-zA-Z_][a-zA-Z0-9_]{0,50}$")
	}
	return nil
}

type RainDropDbConfig struct {
	// DbType 数据库类型，mysql、postgresql
	DbType string `json:"dbType"`

	// postgres://username:password@localhost:5432/database_name
	// 数据库连接，{user}:{password}@({host}:{port})/{dbName}?charset=utf8mb4&parseTime=True&loc={Asia%2FShanghai}
	DbUrl string `json:"dbUrl"`

	// 数据库表名，默认为 soc_raindrop_worker
	TableName string `json:"tableName"`
}

type RainDropConfig struct {

	// IdMode Id生成模式， Snowflake：雪花算法；NumberSection：号段模式，目前仅支持Snowflake
	IdMode string `json:"idMode"`

	// DbConfig 数据库配置
	DbConfig RainDropDbConfig `json:"dbConfig"`

	// Logger 日志
	Logger logger.ILogger `json:"logger"`

	// ServicePort 服务端口
	ServicePort int `json:"servicePort"`

	// TimeUnit 时间戳单位, 1：毫秒（可能会有闰秒问题）；2：秒，默认；3：分钟；4：小时，间隔过大不建议选择；5：天，间隔过大不建议选择；
	TimeUnit consts.TimeUnit `json:"timeUnit"`

	// StartTimeStamp 起始时间，时间戳从该时间开始计时
	StartTimeStamp time.Time `json:"startTimeStamp"`

	// TimeStampLength 时间戳位数（值越大单时间片可生成的流水号越少，允许范围随 TimeUnit 变化）
	/*
	  - timeUnit 为 1（毫秒）：允许 41-55 位（41 位约 69.7 年，50 位及以上可在约 34.8 年内兼容 JS 53-bit 安全整数）；
	  - timeUnit 为 2（秒）：允许 31-55 位（31 位约 68 年，40 位及以上可在约 34 年内兼容 JS 53-bit 安全整数）；
	  - timeUnit 为 3（分钟）：允许 25-50 位（25 位约 63.8 年）；
	  - timeUnit 为 4（小时）：允许 19-45 位（19 位约 59.8 年）；
	  - timeUnit 为 5（天）：允许 15-40 位（15 位约 89.7 年）。
	*/
	TimeStampLength int `json:"timeStampLength"`

	// PriorityEqualCodeWorkId 优先复用相同 code 的 workerId（毫秒/秒粒度下生效），默认：false。code 格式为：{内网ip}#{ServicePort}#{TimeUnit}#{首个Mac地址}
	PriorityEqualCodeWorkId bool `json:"priorityEqualCodeWorkId"`

	// WorkIdLength 工作节点 id 位宽，取值范围 3 - 10 位（允许节点 ID 区间 0 ~ (1<<WorkIdLength)-1）。
	/*
	  - 3：支持 0-7（从 1 起为 1-7，最多 7 个节点）；
	  - 4：支持 0-15（从 1 起为 1-15，最多 15 个节点）；
	  - 5：支持 0-31（从 1 起为 1-31，最多 31 个节点）；
	  - 6：支持 0-63（从 1 起为 1-63，最多 63 个节点）；
	  - 7：支持 0-127（从 1 起为 1-127，最多 127 个节点）；
	  - 8：支持 0-255（从 1 起为 1-255，最多 255 个节点）；
	  - 9：支持 0-511（从 1 起为 1-511，最多 511 个节点）；
	  - 10：支持 0-1023（从 1 起为 1-1023，最多 1023 个节点）。
	*/
	WorkIdLength int `json:"workIdLength"`

	// ServiceMinWorkId 服务的最小工作节点 id（Go 零值为 0，生产环境请显式配置），须满足 0 <= ServiceMinWorkId <= ServiceMaxWorkId <= (1<<WorkIdLength)-1，可用于不同数据中心隔离。
	ServiceMinWorkId int64 `json:"serviceMinWorkId"`

	// ServiceMaxWorkId 服务的最大工作节点 id（Go 零值为 0，生产环境请显式配置），须在 WorkIdLength 定义范围内。
	ServiceMaxWorkId int64 `json:"serviceMaxWorkId"`

	// TimeBackBitValue 时间回拨位初始值，支持 `0` 或 `1`，默认： `0`；
	TimeBackBitValue int `json:"timeBackBitValue"`

	// EndBitsLength 可选预留位长度，支持`0`-`5`, 如果不需要可以设置为 `0`, 建议设置为 `1`
	EndBitsLength int `json:"endBitsLength"`

	// EndBitsValue 可选预留位的值，默认： `0`
	EndBitsValue int `json:"endBitsValue"`

	// WorkerActivateTimeout 启动获取空闲 worker 时的最大等待重试时长；<= 0 表示不额外配置超时（若 ctx 带 deadline 则按 ctx 截止时间重试）
	WorkerActivateTimeout time.Duration `json:"workerActivateTimeout"`

	// WorkerActivateRetryInterval 启动无空闲 worker 时的重试轮询间隔，默认 2 秒
	WorkerActivateRetryInterval time.Duration `json:"workerActivateRetryInterval"`
}

func CheckConfig(ctx context.Context, conf *RainDropConfig) error {
	idMode := strings.ToLower(strings.TrimSpace(conf.IdMode))
	if idMode == "" {
		idMode = consts.IdModeSnowflake
	}
	if idMode != consts.IdModeSnowflake {
		return errors.New("unsupported IdMode: " + conf.IdMode + " (only snowflake is currently supported)")
	}
	conf.IdMode = idMode

	dbType := strings.ToLower(strings.TrimSpace(conf.DbConfig.DbType))
	if dbType == "" {
		dbType = consts.DbTypeMySql
	}
	if dbType != consts.DbTypeMySql && dbType != consts.DbTypePostgreSQL {
		return errors.New("unsupported DbType: " + conf.DbConfig.DbType)
	}
	conf.DbConfig.DbType = dbType

	if err := ValidateTableName(conf.DbConfig.TableName); err != nil {
		return err
	}

	if conf.ServicePort < 0 || conf.ServicePort > 65535 {
		return errors.New("ServicePort range between 0 and 65535")
	}
	if conf.WorkerActivateTimeout < 0 {
		return errors.New("WorkerActivateTimeout must not be negative")
	}
	if conf.WorkerActivateRetryInterval < 0 {
		return errors.New("WorkerActivateRetryInterval must not be negative")
	}

	err := checkTimeUnitConfig(ctx, conf)
	if err != nil {
		return err
	}

	err = checkWorkIdConfig(ctx, conf)
	if err != nil {
		return err
	}

	if conf.StartTimeStamp.IsZero() {
		return consts.ErrMsgStartTimeStampError
	}

	now := time.Now()
	if now.Before(conf.StartTimeStamp) {
		return consts.ErrMsgStartTimeStampError
	}

	nowSeq := conf.TimeUnit.FromUnixMilli(now.UnixMilli())
	startSeq := conf.TimeUnit.FromUnixMilli(conf.StartTimeStamp.UnixMilli())
	maxTimeStamp := (int64(1) << conf.TimeStampLength) - 1
	if delta := nowSeq - startSeq; delta < 0 || delta > maxTimeStamp {
		return consts.ErrMsgTimeStampOutOfRangeError
	}

	if conf.TimeBackBitValue != 0 && conf.TimeBackBitValue != 1 {
		return errors.New("TimeBackBitValue value is 0 or 1")
	}

	if conf.EndBitsLength < 0 || conf.EndBitsLength > 5 {
		return errors.New("EndBitsLength needs to be between 0 and 5")
	} else if conf.EndBitsLength > 0 {
		maxEndBitsValue := (1 << conf.EndBitsLength) - 1
		if conf.EndBitsValue < 0 || conf.EndBitsValue > maxEndBitsValue {
			return errors.New("EndBitsValue The value range is not in the EndBitsLength range")
		}
	} else {
		conf.EndBitsValue = 0
	}

	seqLength := consts.IdBitLength - conf.TimeStampLength - conf.WorkIdLength - consts.TimeBackBitLength - conf.EndBitsLength
	if seqLength < 1 {
		return errors.New("Sequence number occupies at least 1 bit")
	}
	return nil
}

func checkTimeUnitConfig(ctx context.Context, conf *RainDropConfig) error {

	switch conf.TimeUnit {
	case consts.TimeUnitMillisecond:
		if conf.TimeStampLength < 41 || conf.TimeStampLength > 55 {
			return errors.New("When TimeUnit is millisecond, TimeLength must be between 41 and 55")
		}
	case consts.TimeUnitSecond:
		if conf.TimeStampLength < 31 || conf.TimeStampLength > 55 {
			return errors.New("When TimeUnit is second, TimeLength must be between 31 and 55")
		}
	case consts.TimeUnitMinute:
		if conf.TimeStampLength < 25 || conf.TimeStampLength > 50 {
			return errors.New("When TimeUnit is minute, TimeLength must be between 25 and 50")
		}
	case consts.TimeUnitHour:
		if conf.TimeStampLength < 19 || conf.TimeStampLength > 45 {
			return errors.New("When TimeUnit is hour, TimeLength must be between 19 and 45")
		}
	case consts.TimeUnitDay:
		if conf.TimeStampLength < 15 || conf.TimeStampLength > 40 {
			return errors.New("When TimeUnit is day, TimeLength must be between 15 and 40")
		}
	default:
		return errors.New("TimeUnit must be between 1 and 5")
	}
	return nil
}

func checkWorkIdConfig(ctx context.Context, conf *RainDropConfig) error {

	if conf.WorkIdLength < 3 || conf.WorkIdLength > 10 {
		return errors.New("WorkIdLength takes values between 3 and 10")
	}

	if conf.ServiceMinWorkId > conf.ServiceMaxWorkId {
		return errors.New("ServiceMaxWorkId must be greater than ServiceMinWorkId")
	}

	switch conf.WorkIdLength {
	case 3:
		if conf.ServiceMinWorkId < 0 || conf.ServiceMaxWorkId > 7 {
			return errors.New("When WorkIdLength is 3, ServiceMinWorkId and ServiceMaxWorkId take values in the range of 0 to 7")
		}
	case 4:
		if conf.ServiceMinWorkId < 0 || conf.ServiceMaxWorkId > 15 {
			return errors.New("When WorkIdLength is 4, ServiceMinWorkId and ServiceMaxWorkId take values in the range of 0 to 15")
		}
	case 5:
		if conf.ServiceMinWorkId < 0 || conf.ServiceMaxWorkId > 31 {
			return errors.New("When WorkIdLength is 5, ServiceMinWorkId and ServiceMaxWorkId take values in the range of 0 to 31")
		}
	case 6:
		if conf.ServiceMinWorkId < 0 || conf.ServiceMaxWorkId > 63 {
			return errors.New("When WorkIdLength is 6, ServiceMinWorkId and ServiceMaxWorkId take values in the range of 0 to 63")
		}
	case 7:
		if conf.ServiceMinWorkId < 0 || conf.ServiceMaxWorkId > 127 {
			return errors.New("When WorkIdLength is 7, ServiceMinWorkId and ServiceMaxWorkId take values in the range of 0 to 127")
		}
	case 8:
		if conf.ServiceMinWorkId < 0 || conf.ServiceMaxWorkId > 255 {
			return errors.New("When WorkIdLength is 8, ServiceMinWorkId and ServiceMaxWorkId take values in the range of 0 to 255")
		}
	case 9:
		if conf.ServiceMinWorkId < 0 || conf.ServiceMaxWorkId > 511 {
			return errors.New("When WorkIdLength is 9, ServiceMinWorkId and ServiceMaxWorkId take values in the range of 0 to 511")
		}
	case 10:
		if conf.ServiceMinWorkId < 0 || conf.ServiceMaxWorkId > 1023 {
			return errors.New("When WorkIdLength is 10, ServiceMinWorkId and ServiceMaxWorkId take values in the range of 0 to 1023")
		}
	}
	return nil
}
