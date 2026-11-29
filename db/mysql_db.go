package db

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/treeyh/raindrop/consts"
	"github.com/treeyh/raindrop/model"
)

type MySqlDb struct {
	tableName      string
	preSelectSql   string
	createTableSql string
	db             *sql.DB
}

func (m *MySqlDb) sqlDb() *sql.DB {
	if m.db != nil {
		return m.db
	}
	return _mysqlDb
}

func (m *MySqlDb) InitSql(tableName string) {
	m.tableName = tableName
	m.preSelectSql = "SELECT `id`, `code`, `time_unit`, `heartbeat_time`, `create_time`, `update_time`, `version`, `del_flag` FROM `" + m.tableName + "` WHERE `del_flag` = 2 "
	m.createTableSql = "CREATE TABLE IF NOT EXISTS `" + m.tableName + "` (\n" +
		"\t`id` bigint NOT NULL,\n" +
		"\t`code` varchar(128) COLLATE utf8mb4_general_ci NOT NULL DEFAULT '',\n" +
		"\t`time_unit` tinyint NOT NULL DEFAULT '2',\n" +
		"\t`heartbeat_time` datetime NOT NULL DEFAULT CURRENT_TIMESTAMP,\n" +
		"\t`create_time` datetime NOT NULL DEFAULT CURRENT_TIMESTAMP,\n" +
		"\t`update_time` datetime NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,\n" +
		"\t`version` bigint NOT NULL DEFAULT '1',\n" +
		"\t`del_flag` tinyint NOT NULL DEFAULT '2',\n" +
		"\tPRIMARY KEY (`id`),\n" +
		"\tKEY `idx_soc_raindrop_worker_heartbeat_time` (`heartbeat_time`),\n" +
		"\tKEY `idx_soc_raindrop_worker_code` (`code`)\n" +
		"\t) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci;"
}

// GetNowTime 获取数据库当前时间
func (m *MySqlDb) GetNowTime(ctx context.Context) (time.Time, error) {
	var now time.Time
	err := m.sqlDb().QueryRowContext(ctx, "SELECT NOW() as now;").Scan(&now)

	if err != nil {
		log.Error(ctx, consts.ErrMsgDatabaseGetNowTimeFail.Error(), err)
		return time.Now(), err
	}
	return now, err
}

func (m *MySqlDb) getDatabaseName(ctx context.Context) string {
	var dbName string
	m.sqlDb().QueryRowContext(ctx, "SELECT DATABASE();").Scan(&dbName)
	return dbName
}

// ExistTable 表是否存在
func (m *MySqlDb) ExistTable(ctx context.Context) (bool, error) {
	dbName := m.getDatabaseName(ctx)

	var count int
	err := m.sqlDb().QueryRowContext(ctx, "SELECT count(*) FROM information_schema.tables WHERE table_schema = ? AND table_name = ? AND table_type = ?", dbName, m.tableName, "BASE TABLE").Scan(&count)

	if err != nil {
		log.Error(ctx, err.Error(), err)
		return false, err
	}

	return count == 1, nil
}

// InitTableWorkers 初始化表与数据（幂等，支持多副本并发冷启动及空表自愈）
func (m *MySqlDb) InitTableWorkers(ctx context.Context, beginId int64, endId int64) error {
	if beginId > endId {
		err := errors.New("endId must be greater than beginId")
		log.Error(ctx, err.Error(), err)
		return err
	}

	exist, err := m.ExistTable(ctx)
	if err != nil {
		return err
	}
	if exist {
		count, err := m.countWorkersInRange(ctx, beginId, endId)
		if err != nil {
			return err
		}
		if count > 0 {
			return nil
		}
	} else {
		if _, err = m.sqlDb().ExecContext(ctx, m.createTableSql); err != nil {
			log.Error(ctx, err.Error(), err)
			return err
		}
	}

	values := make([]string, 0, endId-beginId+1)
	for i := beginId; i <= endId; i++ {
		values = append(values, "("+strconv.FormatInt(i, 10)+", '2023-01-01 00:00:00')")
	}

	rowsSql := "INSERT IGNORE INTO `" + m.tableName + "` (`id`, `heartbeat_time`) VALUES " + strings.Join(values, ",") + ";"
	if _, err = m.sqlDb().ExecContext(ctx, rowsSql); err != nil {
		log.Error(ctx, err.Error(), err)
		return err
	}
	return nil
}

func (m *MySqlDb) countWorkersInRange(ctx context.Context, beginId int64, endId int64) (int64, error) {
	var count int64
	s := "SELECT count(*) FROM `" + m.tableName + "` WHERE `del_flag` = 2 AND `id` >= ? AND `id` <= ?"
	if err := m.sqlDb().QueryRowContext(ctx, s, beginId, endId).Scan(&count); err != nil {
		log.Error(ctx, err.Error(), err)
		return 0, err
	}
	return count, nil
}

// GetBeforeWorker 找到该节点之前的worker
func (m *MySqlDb) GetBeforeWorker(ctx context.Context, code string) (*model.RaindropWorker, error) {
	var worker model.RaindropWorker
	s := m.preSelectSql + "AND `code` = ? ORDER BY `id` asc LIMIT 1 "
	err := m.sqlDb().QueryRowContext(ctx, s, code).Scan(&worker.Id, &worker.Code,
		&worker.TimeUnit, &worker.HeartbeatTime, &worker.CreateTime, &worker.UpdateTime, &worker.Version, &worker.DelFlag)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		log.Error(ctx, "find before worker fail: "+err.Error(), err)
		return nil, err
	}

	return &worker, nil
}

// QueryFreeWorkers 获取空闲的worker列表
func (m *MySqlDb) QueryFreeWorkers(ctx context.Context, heartbeatTime time.Time) ([]model.RaindropWorker, error) {
	workers := make([]model.RaindropWorker, 0)
	s := m.preSelectSql + " AND `heartbeat_time` < ? ORDER BY `heartbeat_time` ASC "
	rows, err := m.sqlDb().QueryContext(ctx, s, heartbeatTime)
	if err != nil {
		log.Error(ctx, "query workers fail: "+err.Error(), err)
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var worker model.RaindropWorker
		e := rows.Scan(&worker.Id, &worker.Code, &worker.TimeUnit, &worker.HeartbeatTime, &worker.CreateTime, &worker.UpdateTime, &worker.Version, &worker.DelFlag)
		if e != nil {
			log.Error(ctx, "query workers fail: "+e.Error(), e)
			return nil, e
		}
		workers = append(workers, worker)
	}
	if err = rows.Err(); err != nil {
		log.Error(ctx, "query workers fail: "+err.Error(), err)
		return nil, err
	}

	return workers, nil
}

// ActivateWorker 激活启用worker（heartbeat_time 统一由数据库 NOW() 生成，消除跨节点时钟偏差叠加）
func (m *MySqlDb) ActivateWorker(ctx context.Context, id int64, code string, timeUnit int, version int64) (*model.RaindropWorker, error) {
	sqlStr := "UPDATE `" + m.tableName + "` SET `code` = ?, `time_unit` = ?, `version` = `version` + 1, `heartbeat_time` = NOW(), `update_time` = NOW() WHERE `id` = ? AND `version` = ? AND `del_flag` = 2 "
	now := time.Now()

	result, err := m.sqlDb().ExecContext(ctx, sqlStr, code, timeUnit, id, version)
	if err != nil {
		log.Error(ctx, "activate worker fail: "+err.Error(), err)
		return nil, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		log.Error(ctx, "activate worker fail: "+err.Error(), err)
		return nil, err
	}
	if count != 1 {
		log.Error(ctx, "activate worker fail, rows affected: "+strconv.FormatInt(count, 10))
		return nil, nil
	}

	worker, err := m.GetWorkerById(ctx, id)
	if err != nil {
		log.Error(ctx, "activate worker readback fail: "+err.Error(), err)
		return &model.RaindropWorker{
			Id:            id,
			Code:          code,
			TimeUnit:      consts.TimeUnit(timeUnit),
			HeartbeatTime: now,
			CreateTime:    now,
			UpdateTime:    now,
			Version:       version + 1,
			DelFlag:       2,
		}, nil
	}

	return worker, nil
}

// HeartbeatWorker 心跳（heartbeat_time 统一由数据库 NOW() 生成）
func (m *MySqlDb) HeartbeatWorker(ctx context.Context, worker *model.RaindropWorker) (*model.RaindropWorker, error) {
	if worker == nil {
		return nil, consts.ErrMsgWorkerLeaseLost
	}
	sqlStr := "UPDATE `" + m.tableName + "` SET `version` = `version` + 1, `heartbeat_time` = NOW(), `update_time` = NOW() WHERE `id` = ? AND `version` = ? AND `del_flag` = 2 "
	now := time.Now()

	result, err := m.sqlDb().ExecContext(ctx, sqlStr, worker.Id, worker.Version)
	if err != nil {
		log.Error(ctx, "heartbeat worker fail!!!: "+err.Error(), err)
		return nil, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		log.Error(ctx, "heartbeat worker fail!!!: "+err.Error(), err)
		return nil, err
	}
	if count != 1 {
		log.Error(ctx, "heartbeat worker fail!!! id:"+strconv.FormatInt(worker.Id, 10)+" result: "+strconv.FormatInt(count, 10))
		return nil, consts.ErrMsgWorkerLeaseLost
	}

	w, _ := m.GetWorkerById(ctx, worker.Id)
	if w != nil {
		return w, nil
	}
	updated := *worker
	updated.Version += 1
	updated.HeartbeatTime = now
	updated.UpdateTime = now
	return &updated, nil
}

// ReleaseWorker 优雅释放worker（仅在版本号匹配且未删除时将heartbeat_time回退50秒并更新update_time：
// 1. 保留70秒跨机时钟偏差安全冷却期（相对60秒极限跨机偏差留10秒余量），且避免插队到长期冷槽位之前；
// 2. 通过 update_time - heartbeat_time = 50s 标记优雅释放，供同机同 code 重启安全复用）
func (m *MySqlDb) ReleaseWorker(ctx context.Context, worker *model.RaindropWorker) error {
	if worker == nil {
		return nil
	}
	sqlStr := "UPDATE `" + m.tableName + "` SET `version` = `version` + 1, `heartbeat_time` = DATE_SUB(NOW(), INTERVAL 50 SECOND), `update_time` = NOW() WHERE `id` = ? AND `version` = ? AND `del_flag` = 2 "
	if _, err := m.sqlDb().ExecContext(ctx, sqlStr, worker.Id, worker.Version); err != nil {
		log.Error(ctx, "release worker fail: "+err.Error(), err)
		return err
	}
	return nil
}

// GetWorkerById 根据id获取worker
func (m *MySqlDb) GetWorkerById(ctx context.Context, id int64) (*model.RaindropWorker, error) {
	s := m.preSelectSql + " AND `id` = ? "
	var worker model.RaindropWorker

	err := m.sqlDb().QueryRowContext(ctx, s, id).Scan(&worker.Id, &worker.Code, &worker.TimeUnit, &worker.HeartbeatTime,
		&worker.CreateTime, &worker.UpdateTime, &worker.Version, &worker.DelFlag)

	if err != nil {
		log.Error(ctx, "get worker by id fail. id: "+strconv.FormatInt(id, 10)+", error: "+err.Error(), err)
		return nil, err
	}

	return &worker, nil
}
