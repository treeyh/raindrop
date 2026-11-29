package config

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/treeyh/raindrop/consts"
)

func baseValidConfig() RainDropConfig {
	return RainDropConfig{
		IdMode: consts.IdModeSnowflake,
		DbConfig: RainDropDbConfig{
			DbType: consts.DbTypeMySql,
			DbUrl:  "user:pass@(127.0.0.1:3306)/test",
		},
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

func TestCheckConfigValidAndNormalization(t *testing.T) {
	ctx := context.Background()

	conf := baseValidConfig()
	conf.IdMode = ""
	conf.DbConfig.DbType = ""
	if err := CheckConfig(ctx, &conf); err != nil {
		t.Fatalf("expected empty IdMode/DbType to default cleanly, got error: %v", err)
	}
	if conf.IdMode != consts.IdModeSnowflake {
		t.Fatalf("expected default IdMode=%q, got %q", consts.IdModeSnowflake, conf.IdMode)
	}
	if conf.DbConfig.DbType != consts.DbTypeMySql {
		t.Fatalf("expected default DbType=%q, got %q", consts.DbTypeMySql, conf.DbConfig.DbType)
	}

	conf2 := baseValidConfig()
	conf2.IdMode = "Snowflake"
	conf2.DbConfig.DbType = "PostgreSQL"
	if err := CheckConfig(ctx, &conf2); err != nil {
		t.Fatalf("expected case-insensitive Snowflake/PostgreSQL to pass, got error: %v", err)
	}
	if conf2.IdMode != consts.IdModeSnowflake || conf2.DbConfig.DbType != consts.DbTypePostgreSQL {
		t.Fatalf("expected normalized lowercase mode/dbType, got mode=%q dbType=%q", conf2.IdMode, conf2.DbConfig.DbType)
	}
}

func TestCheckConfigRejectsNegativeEndBitsValue(t *testing.T) {
	conf := baseValidConfig()
	conf.EndBitsLength = 2
	conf.EndBitsValue = -1

	if err := CheckConfig(context.Background(), &conf); err == nil {
		t.Fatal("expected error for negative EndBitsValue (-1), got nil")
	}
}

func TestCheckConfigRejectsInvalidTimeUnit(t *testing.T) {
	for _, invalid := range []consts.TimeUnit{0, -1, 6, 99} {
		conf := baseValidConfig()
		conf.TimeUnit = invalid
		if err := CheckConfig(context.Background(), &conf); err == nil {
			t.Fatalf("expected error for invalid TimeUnit=%d, got nil", invalid)
		}
	}
}

func TestCheckConfigRejectsUnsupportedDbType(t *testing.T) {
	for _, invalid := range []string{"oracle", "sqlite", "redis"} {
		conf := baseValidConfig()
		conf.DbConfig.DbType = invalid
		if err := CheckConfig(context.Background(), &conf); err == nil {
			t.Fatalf("expected error for unsupported DbType=%q, got nil", invalid)
		}
	}
}

func TestCheckConfigRejectsUnsupportedIdMode(t *testing.T) {
	for _, invalid := range []string{consts.IdModeNumberSection, "NumberSection", "uuid"} {
		conf := baseValidConfig()
		conf.IdMode = invalid
		if err := CheckConfig(context.Background(), &conf); err == nil {
			t.Fatalf("expected error for unsupported IdMode=%q, got nil", invalid)
		}
	}
}

func TestCheckConfigServicePortBoundaries(t *testing.T) {
	ctx := context.Background()
	for _, port := range []int{0, 8080, 65535} {
		conf := baseValidConfig()
		conf.ServicePort = port
		if err := CheckConfig(ctx, &conf); err != nil {
			t.Fatalf("expected ServicePort=%d valid, got %v", port, err)
		}
	}
	for _, port := range []int{-1, 65536} {
		conf := baseValidConfig()
		conf.ServicePort = port
		if err := CheckConfig(ctx, &conf); err == nil {
			t.Fatalf("expected error for ServicePort=%d, got nil", port)
		}
	}
}

func TestCheckConfigTimeUnitBoundaries(t *testing.T) {
	ctx := context.Background()
	units := []struct {
		unit   consts.TimeUnit
		minLen int
		maxLen int
	}{
		{consts.TimeUnitMillisecond, 41, 55},
		{consts.TimeUnitSecond, 31, 55},
		{consts.TimeUnitMinute, 25, 50},
		{consts.TimeUnitHour, 19, 45},
		{consts.TimeUnitDay, 15, 40},
	}

	for _, u := range units {
		// 低于下界失败
		conf := baseValidConfig()
		conf.TimeUnit = u.unit
		conf.TimeStampLength = u.minLen - 1
		if err := CheckConfig(ctx, &conf); err == nil {
			t.Fatalf("unit=%d TimeStampLength=%d should fail", u.unit, conf.TimeStampLength)
		}

		// 高于上界失败
		conf = baseValidConfig()
		conf.TimeUnit = u.unit
		conf.TimeStampLength = u.maxLen + 1
		if err := CheckConfig(ctx, &conf); err == nil {
			t.Fatalf("unit=%d TimeStampLength=%d should fail", u.unit, conf.TimeStampLength)
		}

		// 合法下界与合法上界（保留足够流水号位：WorkIdLength=3, EndBitsLength=0）
		for _, validLen := range []int{u.minLen, u.maxLen} {
			conf = baseValidConfig()
			conf.TimeUnit = u.unit
			conf.TimeStampLength = validLen
			conf.WorkIdLength = 3
			conf.ServiceMinWorkId = 0
			conf.ServiceMaxWorkId = 7
			conf.EndBitsLength = 0
			conf.EndBitsValue = 0
			if err := CheckConfig(ctx, &conf); err != nil {
				t.Fatalf("unit=%d TimeStampLength=%d should pass, got %v", u.unit, validLen, err)
			}
		}
	}
}

func TestCheckConfigWorkIdBoundaries(t *testing.T) {
	ctx := context.Background()

	// WorkIdLength 越界
	for _, invalidLen := range []int{0, 2, 11} {
		conf := baseValidConfig()
		conf.WorkIdLength = invalidLen
		if err := CheckConfig(ctx, &conf); err == nil {
			t.Fatalf("WorkIdLength=%d should fail", invalidLen)
		}
	}

	// ServiceMinWorkId > ServiceMaxWorkId
	conf := baseValidConfig()
	conf.ServiceMinWorkId = 10
	conf.ServiceMaxWorkId = 5
	if err := CheckConfig(ctx, &conf); err == nil {
		t.Fatal("ServiceMinWorkId > ServiceMaxWorkId should fail")
	}

	// 逐一校验 WorkIdLength = 3..10 的上下界与越界
	for wLen := 3; wLen <= 10; wLen++ {
		maxId := int64((1 << wLen) - 1)

		// 合法完整区间 [0, maxId]
		c := baseValidConfig()
		c.WorkIdLength = wLen
		c.ServiceMinWorkId = 0
		c.ServiceMaxWorkId = maxId
		if err := CheckConfig(ctx, &c); err != nil {
			t.Fatalf("WorkIdLength=%d [0,%d] should pass, got %v", wLen, maxId, err)
		}

		// ServiceMinWorkId < 0 失败
		c = baseValidConfig()
		c.WorkIdLength = wLen
		c.ServiceMinWorkId = -1
		c.ServiceMaxWorkId = maxId
		if err := CheckConfig(ctx, &c); err == nil {
			t.Fatalf("WorkIdLength=%d Min=-1 should fail", wLen)
		}

		// ServiceMaxWorkId > maxId 失败
		c = baseValidConfig()
		c.WorkIdLength = wLen
		c.ServiceMinWorkId = 0
		c.ServiceMaxWorkId = maxId + 1
		if err := CheckConfig(ctx, &c); err == nil {
			t.Fatalf("WorkIdLength=%d Max=%d should fail", wLen, maxId+1)
		}
	}
}

func TestCheckConfigMiscConstraints(t *testing.T) {
	ctx := context.Background()

	// StartTimeStamp 在未来
	conf := baseValidConfig()
	conf.StartTimeStamp = time.Now().Add(time.Hour)
	if err := CheckConfig(ctx, &conf); err != consts.ErrMsgStartTimeStampError {
		t.Fatalf("expected ErrMsgStartTimeStampError, got %v", err)
	}

	// TimeBackBitValue 非法值
	for _, val := range []int{-1, 2} {
		conf = baseValidConfig()
		conf.TimeBackBitValue = val
		if err := CheckConfig(ctx, &conf); err == nil {
			t.Fatalf("TimeBackBitValue=%d should fail", val)
		}
	}
	conf = baseValidConfig()
	conf.TimeBackBitValue = 1
	if err := CheckConfig(ctx, &conf); err != nil {
		t.Fatalf("TimeBackBitValue=1 should pass, got %v", err)
	}

	// EndBitsLength 越界与归零重置 EndBitsValue
	for _, val := range []int{-1, 6} {
		conf = baseValidConfig()
		conf.EndBitsLength = val
		if err := CheckConfig(ctx, &conf); err == nil {
			t.Fatalf("EndBitsLength=%d should fail", val)
		}
	}
	conf = baseValidConfig()
	conf.EndBitsLength = 2
	conf.EndBitsValue = 4 // max is 3
	if err := CheckConfig(ctx, &conf); err == nil {
		t.Fatal("EndBitsValue exceeding EndBitsLength range should fail")
	}
	conf = baseValidConfig()
	conf.EndBitsLength = 0
	conf.EndBitsValue = 3
	if err := CheckConfig(ctx, &conf); err != nil {
		t.Fatalf("EndBitsLength=0 should pass and reset EndBitsValue, got %v", err)
	}
	if conf.EndBitsValue != 0 {
		t.Fatalf("expected EndBitsValue reset to 0 when EndBitsLength=0, got %d", conf.EndBitsValue)
	}

	// seqLength < 1：TimeStampLength(55) + WorkIdLength(8) + TimeBack(1) = 64 > 63
	conf = baseValidConfig()
	conf.TimeUnit = consts.TimeUnitMillisecond
	conf.TimeStampLength = 55
	conf.WorkIdLength = 8
	conf.ServiceMinWorkId = 1
	conf.ServiceMaxWorkId = 255
	conf.EndBitsLength = 0
	conf.EndBitsValue = 0
	if err := CheckConfig(ctx, &conf); err == nil {
		t.Fatal("expected error when remaining sequence bit length < 1")
	}
}

func TestCheckConfigStartTimeStampBoundaries(t *testing.T) {
	ctx := context.Background()

	// 1. 拒绝零值 StartTimeStamp（防止用户漏填按公元 1 年起算导致溢出负数）
	zeroConf := baseValidConfig()
	zeroConf.StartTimeStamp = time.Time{}
	if err := CheckConfig(ctx, &zeroConf); !errors.Is(err, consts.ErrMsgStartTimeStampError) {
		t.Fatalf("expected ErrMsgStartTimeStampError for zero StartTimeStamp, got %v", err)
	}

	// 2. 毫秒模式下：同秒但晚于当前时刻 100ms 必须拒绝
	now := time.Now()
	if now.Nanosecond() > 800_000_000 {
		time.Sleep(250 * time.Millisecond)
		now = time.Now()
	}
	subSecFutureConf := baseValidConfig()
	subSecFutureConf.TimeUnit = consts.TimeUnitMillisecond
	subSecFutureConf.TimeStampLength = 41
	subSecFutureConf.StartTimeStamp = now.Add(100 * time.Millisecond)
	if err := CheckConfig(ctx, &subSecFutureConf); !errors.Is(err, consts.ErrMsgStartTimeStampError) {
		t.Fatalf("expected ErrMsgStartTimeStampError for sub-second future StartTimeStamp (same unix sec), got %v", err)
	}

	// 3. 启动当下即超出 TimeStampLength 位宽上限（1900 年至今超过 41-bit 毫秒约 69.7 年上限）
	overflowConf := baseValidConfig()
	overflowConf.TimeUnit = consts.TimeUnitMillisecond
	overflowConf.TimeStampLength = 41
	overflowConf.StartTimeStamp = time.Date(1900, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := CheckConfig(ctx, &overflowConf); !errors.Is(err, consts.ErrMsgTimeStampOutOfRangeError) {
		t.Fatalf("expected ErrMsgTimeStampOutOfRangeError for overly old StartTimeStamp, got %v", err)
	}
}

func TestCheckConfigWorkerActivateRetryFields(t *testing.T) {
	ctx := context.Background()

	conf := baseValidConfig()
	conf.WorkerActivateTimeout = -time.Second
	if err := CheckConfig(ctx, &conf); err == nil {
		t.Fatal("expected error for negative WorkerActivateTimeout")
	}

	conf = baseValidConfig()
	conf.WorkerActivateRetryInterval = -time.Millisecond
	if err := CheckConfig(ctx, &conf); err == nil {
		t.Fatal("expected error for negative WorkerActivateRetryInterval")
	}

	conf = baseValidConfig()
	conf.WorkerActivateTimeout = 30 * time.Second
	conf.WorkerActivateRetryInterval = 2 * time.Second
	if err := CheckConfig(ctx, &conf); err != nil {
		t.Fatalf("expected valid activate retry config to pass, got %v", err)
	}
}

func TestCheckConfigTableNameValidation(t *testing.T) {
	ctx := context.Background()

	validNames := []string{"", "soc_raindrop_worker", "_custom_tbl_1", "WorkerTable99", strings.Repeat("a", 51)}
	for _, name := range validNames {
		conf := baseValidConfig()
		conf.DbConfig.TableName = name
		if err := CheckConfig(ctx, &conf); err != nil {
			t.Fatalf("expected valid TableName=%q to pass, got %v", name, err)
		}
	}

	invalidNames := []string{
		"123_starts_with_digit",
		"table-with-dash",
		"table with space",
		"t; DROP TABLE users;--",
		"tbl`inject",
		`tbl"inject`,
		strings.Repeat("a", 52),
		strings.Repeat("a", 65),
	}
	for _, name := range invalidNames {
		conf := baseValidConfig()
		conf.DbConfig.TableName = name
		if err := CheckConfig(ctx, &conf); err == nil {
			t.Fatalf("expected invalid TableName=%q to be rejected, got nil", name)
		}
	}
}

func TestRainDropConfigEndBitsValueJsonTag(t *testing.T) {
	raw := `{"endBitsLength":2,"endBitsValue":3}`
	var conf RainDropConfig
	if err := json.Unmarshal([]byte(raw), &conf); err != nil {
		t.Fatalf("json.Unmarshal failed: %v", err)
	}
	if conf.EndBitsLength != 2 || conf.EndBitsValue != 3 {
		t.Fatalf("expected EndBitsLength=2 EndBitsValue=3, got length=%d value=%d", conf.EndBitsLength, conf.EndBitsValue)
	}
}




