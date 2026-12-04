package tests

import (
	"github.com/stretchr/testify/assert"
	"github.com/treeyh/raindrop"
	"github.com/treeyh/raindrop/consts"
	"github.com/treeyh/raindrop/db"
	"github.com/treeyh/raindrop/logger"
	"strings"
	"testing"
	"time"
)

func TestMySqlDb_GetNowTime(t *testing.T) {
	dbConf := getTestConfig()
	if strings.TrimSpace(dbConf.DbUrl) == "" {
		t.Skip("RAINDROP_TEST_DB_URL not set")
	}
	ctx := getTestContext()
	l := logger.NewDefault()
	var err error
	if strings.ToLower(strings.TrimSpace(dbConf.DbType)) == consts.DbTypeMySql {
		err = db.InitMySqlDb(ctx, dbConf, l)
	} else {
		err = db.InitPostgreSqlDb(ctx, dbConf, l)
	}
	if err != nil {
		t.Fatalf("init db failed: %v", err)
	}
	defer db.Close()

	now, err := db.Db.GetNowTime(ctx)

	assert.NoError(t, err)
	t.Log(now)
	t.Log(now.Unix())
}

func TestMySqlDb_QueryFreeWorkers(t *testing.T) {

	ctx := getTestContext()

	conf := getTestSecondConfig()

	raindrop.Init(ctx, conf)

	workers, err := db.Db.QueryFreeWorkers(ctx, time.Now())
	assert.NoError(t, err)
	t.Log(workers)
}
