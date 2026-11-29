package worker

import (
	"context"
	"errors"
	"github.com/treeyh/raindrop/consts"
	"github.com/treeyh/raindrop/db"
	"github.com/treeyh/raindrop/logger"
	"github.com/treeyh/raindrop/utils"
	"strconv"
	"time"
)

type Fun func(ctx context.Context) error

type Ticket struct {
	ticket *time.Ticker

	runner Fun
}

func NewTicket(dur time.Duration, f Fun) *Ticket {
	return &Ticket{
		ticket: time.NewTicker(dur),
		runner: f,
	}
}

// Start 启动定时器需要执行的任务
func (t *Ticket) Start(ctx context.Context) {
	defer t.ticket.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.ticket.C:
			t.runner(ctx)
		}
	}
}

var heartbeatInterval = time.Duration(consts.HeartbeatTimeInterval) * time.Second

// startHeartbeat 启动心跳
func startHeartbeat(ctx context.Context, cancel context.CancelFunc) {
	defer cancel()
	ticket := NewTicket(heartbeatInterval, func(ctx context.Context) error {
		err := heartbeat(ctx)
		if errors.Is(err, consts.ErrMsgWorkerLeaseLost) {
			cancel()
		}
		return err
	})
	ticket.Start(ctx)
}

func heartbeat(ctx context.Context) error {
	if err := checkWorkerLease(); err != nil {
		return err
	}
	w := currentWorker.Load()
	if w == nil {
		workerLeaseValid.Store(false)
		return consts.ErrMsgWorkerLeaseLost
	}

	log.Info(ctx, "worker heartbeat. workerId: "+strconv.FormatInt(w.Id, 10))
	updated, err := db.Db.HeartbeatWorker(ctx, w)
	if err != nil {
		log.Error(ctx, err.Error(), err)
		if errors.Is(err, consts.ErrMsgWorkerLeaseLost) {
			workerLeaseValid.Store(false)
		} else if isLeaseExpired() {
			workerLeaseValid.Store(false)
		}
		return err
	}
	if updated == nil {
		log.Error(ctx, consts.ErrMsgWorkerLeaseLost.Error()+". worker heartbeat returned nil")
		workerLeaseValid.Store(false)
		return consts.ErrMsgWorkerLeaseLost
	}

	if logLevel <= logger.Debug {
		log.Debug(ctx, "worker heartbeat worker: "+utils.ToJsonIgnoreError(updated))
	}
	dbTime := updated.HeartbeatTime
	if !updated.UpdateTime.IsZero() {
		dbTime = updated.UpdateTime
	}
	nowUnix := time.Now().Unix()
	if dbTime.Unix() > nowUnix+consts.HeartbeatTimeInterval ||
		dbTime.Unix() < nowUnix-consts.HeartbeatTimeInterval {
		log.Error(ctx, consts.ErrMsgDatabaseServerTimeInterval.Error()+". worker:"+utils.ToJsonIgnoreError(updated))
	}
	// DB 心跳已成功递增 version，先同步最新实体给 currentWorker，避免并发 Close 时拿着旧 version 释放失败
	currentWorker.Store(updated)
	if !workerLeaseValid.Load() {
		return consts.ErrMsgWorkerLeaseLost
	}
	if workerLeaseDeadline.Load() != nil {
		setLeaseDeadline(workerLeaseDuration)
	}
	return nil
}
