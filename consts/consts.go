package consts

type TimeUnit int

const (
	TimeUnitMillisecond TimeUnit = iota + 1
	TimeUnitSecond
	TimeUnitMinute
	TimeUnitHour
	TimeUnitDay
)

// FromUnixMilli 将毫秒时间戳按当前时间单位换算为对应时间片
func (u TimeUnit) FromUnixMilli(timestampMilli int64) int64 {
	switch u {
	case TimeUnitSecond:
		return timestampMilli / 1000
	case TimeUnitMinute:
		return timestampMilli / (1000 * 60)
	case TimeUnitHour:
		return timestampMilli / (1000 * 60 * 60)
	case TimeUnitDay:
		return timestampMilli / (1000 * 60 * 60 * 24)
	default:
		return timestampMilli
	}
}

const (
	ProjectName = "raindrop"

	SkipHeartbeat = "skip_heartbeat"
)

const (
	IdModeSnowflake     = "snowflake"
	IdModeNumberSection = "numbersection"

	IdBitLength       = 63
	TimeBackBitLength = 1
)

const (
	DbTypeMySql = "mysql"

	DbTypePostgreSQL = "postgresql"

	DbMaxOpenConns = 3
	DbMaxIdleConns = 2
)

const (
	// DatabaseTimeInterval 服务器与DB时间允许间隔，秒
	DatabaseTimeInterval = 30

	// HeartbeatTimeInterval 数据库心跳时间间隔，秒
	HeartbeatTimeInterval = 30
)
