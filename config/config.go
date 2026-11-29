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

	// TimeStampLength 时间戳位数
	/*
	  - timeUnit 为 1 时，取值范围 41-50 位，值越大每毫秒支持生成的 id 数就越少；
	    - 41: 约 69.7 年，默认；
	    - 42：约 139.4 年；
	    - 43：约 278.9 年；
	    - 44：约 557.8 年；
	    - 45：约 1115.6 年；
	    - 46：约 2231.3 年；
	    - 47：约 4462.7 年；
	    - 48：约 8925.5 年；
	    - 49：约 17851 年；
	    - 50：约 35702 年；
	  - timeUnit 为 2 时，取值范围 31-40 位，值越大每毫秒支持生成的 id 数就越少；
	    - 31：约 68 年；
	    - 32：约 136.1 年；
	    - 33：约 272.3 年，默认；
	    - 34：约 544.7 年；
	    - 35：约 1089.5 年；
	    - 36：约 2179 年；
	    - 37：约 4358.1 年；
	    - 38：约 8716.3 年；
	    - 39：约 17432.6 年；
	    - 40：约 34865.2 年；
	  - timeUnit 为 3 时，取值范围 25-34 位，值越大每毫秒支持生成的 id 数就越少；
	    - 25：约 63.8 年；
	    - 26：约 127.6 年；
	    - 27：约 255.3 年，默认；
	    - 28：约 510.7 年；
	    - 29：约 1021.4 年；
	    - 30：约 2042.8 年；
	    - 31：约 4085.7 年；
	    - 32：约 8171.5 年；
	    - 33：约 16343.1 年；
	    - 34：约 32686.2 年；
	  - timeUnit 为 4 时，取值范围 19-28 位，值越大每毫秒支持生成的 id 数就越少；
	    - 19：约 59.8 年；
	    - 20：约 119.7 年；
	    - 21：约 239.4 年，默认；
	    - 22：约 478.8 年；
	    - 23：约 957.6 年；
	    - 24：约 1915.2 年；
	    - 25：约 3830.4 年；
	    - 26：约 7660.8 年；
	    - 27：约 15321.6 年；
	    - 28：约 30643.3 年；
	  - timeUnit 为 5 时，取值范围 15-24 位，值越大每毫秒支持生成的 id 数就越少；
	    - 15：约 89.7 年；
	    - 16：约 179.5 年；
	    - 17：约 359 年，默认；
	    - 18：约 718.2 年；
	    - 19：约 1436.4 年；
	    - 20：约 2872.8 年；
	    - 21：约 5745.6 年；
	    - 22：约 11491.2 年；
	    - 23：约 22982.4 年；
	    - 24：约 45964.9 年；
	*/
	TimeStampLength int `json:"timeStampLength"`

	// PriorityEqualCodeWorkId 优先相同code的workerId(毫秒，秒单位场景下生效)，默认：false。code格式为：{内网ip}:{ServicePort}#{Mac地址}
	PriorityEqualCodeWorkId bool `json:"priorityEqualCodeWorkId"`

	// WorkIdLength 工作节点 id 长度，取值范围 4 - 10 位.
	/*
	  - 4：支持 15 个工作节点，默认，取值范围：1-15；
	  - 5：支持 31 个工作节点，取值范围：1-31；
	  - 6：支持 63 个工作节点，取值范围：1-63；
	  - 7：支持 127 个工作节点，取值范围：1-127；
	  - 8：支持 255 个工作节点，取值范围：1-255；
	  - 9：支持 511 个工作节点，取值范围：1-511；
	  - 10：支持 1023 个工作节点，1-1023；
	*/
	WorkIdLength int `json:"workIdLength"`

	// ServiceMinWorkId 服务的最小工作节点 id，默认 1，需在 workIdLength 的定义范围内，最大值最小值用于不同数据中心的隔离。
	ServiceMinWorkId int64 `json:"serviceMinWorkId"`

	// ServiceMaxWorkId 服务的最大工作节点 id，默认 workIdLength 的最大值，需在 workIdLength 的定义范围内。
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
