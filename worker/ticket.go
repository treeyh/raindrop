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

// calcNowTimeSeq 计算当前时间戳流水
func calcNowTimeSeq(ctx context.Context) error {
	currentTimeSeq(ctx)
	return nil
}

// startHeartbeat 启动心跳
func startHeartbeat(ctx context.Context, cancel context.CancelFunc) {
	defer cancel()
	ticket := NewTicket(time.Duration(consts.HeartbeatTimeInterval)*time.Second, func(ctx context.Context) error {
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
		} else if deadline := workerLeaseDeadline.Load(); deadline > 0 && time.Now().UnixNano() > deadline {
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
	if updated.UpdateTime.Unix() > updated.HeartbeatTime.Unix()+consts.HeartbeatTimeInterval ||
		updated.UpdateTime.Unix() < updated.HeartbeatTime.Unix()-consts.HeartbeatTimeInterval {
		log.Error(ctx, consts.ErrMsgDatabaseServerTimeInterval.Error()+". worker:"+utils.ToJsonIgnoreError(updated))
	}
	if !workerLeaseValid.Load() {
		return consts.ErrMsgWorkerLeaseLost
	}
	currentWorker.Store(updated)
	if workerLeaseDeadline.Load() > 0 {
		workerLeaseDeadline.Store(time.Now().Add(workerLeaseDuration).UnixNano())
	}
	return nil
}
