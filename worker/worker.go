package worker

import (
	"context"
	"fmt"
	"github.com/treeyh/raindrop/config"
	"github.com/treeyh/raindrop/consts"
	"github.com/treeyh/raindrop/db"
	"github.com/treeyh/raindrop/logger"
	"github.com/treeyh/raindrop/model"
	"github.com/treeyh/raindrop/utils"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// workerLeaseDuration 节点租约安全有效期（空闲回收阈值 4 个心跳周期扣除 1 个时钟误差周期）
	workerLeaseDuration = time.Duration(consts.HeartbeatTimeInterval*3) * time.Second
)

var (
	workerCode    string
	timeUnit      consts.TimeUnit
	logLevel      logger.LogLevel
	log           logger.ILogger
	currentWorker atomic.Pointer[model.RaindropWorker]

	// nowUnixMilli 当前毫秒时间获取函数（默认直读系统时钟，测试可替换）
	nowUnixMilli = func() int64 { return time.Now().UnixMilli() }

	// bgTasksLock 保护后台心跳协程取消函数，避免重复 Init 泄漏 goroutine
	bgTasksLock sync.Mutex
	bgCancel    context.CancelFunc

	// workerLeaseValid 标记当前 worker 租约是否有效
	workerLeaseValid atomic.Bool
	// workerLeaseDeadline 租约截止时间（UnixNano），0 表示不限期（如 SkipHeartbeat 模式）
	workerLeaseDeadline atomic.Int64

	// idMode id模式
	idMode   string
	workerId int64
	// timeBackInitValue 时间回拨初始值
	timeBackInitValue int64

	// endBitsValue 最后预留位bit值
	endBitsValue int64

	// timeStampShift 时间戳位移位数
	timeStampShift int
	// workerIdShift 位移位数
	workerIdShift int
	// timeBackShift 时间回拨位移位数
	timeBackShift int
	// seqShift 流水号移位数
	seqShift int

	// maxIdSeq 最大的id序列值
	maxIdSeq int64
	// maxTimeStamp 时间戳位允许的最大差值 (1<<TimeStampLength)-1
	maxTimeStamp int64
	// startTime 开始计算时间戳，换算到目标时间单位
	startTime int64

	// nowTimeSeq 当前时间流水，当前时刻毫秒 - startTime,换算时间单位取整
	nowTimeSeq atomic.Int64

	// newIdLock 获取新id的锁
	newIdLock sync.Mutex
	// newIdLastTimeSeq 上次的获取新id时间序列
	newIdLastTimeSeq atomic.Int64
	// timeBackBitValue 时间回拨值
	timeBackBitValue atomic.Int64
	// newIdSeq 获取新id同一时间的自增序列
	newIdSeq atomic.Int64

	// codeStates 基于code存储各业务独立的锁、上次时间序列、回拨位与流水号 (*codeState)
	codeStates sync.Map
)

type codeState struct {
	mu            sync.Mutex
	lastTimeSeq   int64
	timeBackValue int64
	seq           int64
}

// Init 初始化worker
func Init(ctx context.Context, conf config.RainDropConfig) error {
	if conf.Logger != nil {
		log = conf.Logger
	} else {
		log = logger.NewDefault()
	}
	logLevel = log.GetLogLevel()

	w, err := activateWorker(ctx, conf)
	if w == nil {
		if err != nil {
			return err
		}
		log.Error(ctx, consts.ErrMsgWorkersNotAvailable.Error())
		return consts.ErrMsgWorkersNotAvailable
	}
	currentWorker.Store(w)

	initParams(ctx, conf)

	err = calcNowTimeSeq(ctx)
	if err != nil {
		workerLeaseValid.Store(false)
		workerLeaseDeadline.Store(0)
		return err
	}

	workerLeaseValid.Store(true)
	stopBackgroundTasks()

	if v := ctx.Value(consts.ProjectName); v != nil {
		// 支持单元测试，跳过启动心跳线程
		if consts.SkipHeartbeat == v.(string) {
			workerLeaseDeadline.Store(0)
			return nil
		}
	}

	workerLeaseDeadline.Store(time.Now().Add(workerLeaseDuration).UnixNano())
	hbCtx, cancel := context.WithCancel(ctx)
	bgTasksLock.Lock()
	bgCancel = cancel
	bgTasksLock.Unlock()
	go startHeartbeat(hbCtx, cancel)

	return nil
}

func stopBackgroundTasks() {
	bgTasksLock.Lock()
	defer bgTasksLock.Unlock()
	if bgCancel != nil {
		bgCancel()
		bgCancel = nil
	}
}

// GetWorkerId 获得WorkerId
func GetWorkerId(ctx context.Context) int64 {
	if w := currentWorker.Load(); w != nil {
		return w.Id
	}
	return 0
}

func checkWorkerLease() error {
	if !workerLeaseValid.Load() {
		return consts.ErrMsgWorkerLeaseLost
	}
	if deadline := workerLeaseDeadline.Load(); deadline > 0 && time.Now().UnixNano() > deadline {
		workerLeaseValid.Store(false)
		return consts.ErrMsgWorkerLeaseLost
	}
	return nil
}

// GetNowTimeSeq 获得NowTimeSeq
func GetNowTimeSeq(ctx context.Context) int64 {
	if timeUnit != 0 {
		return currentTimeSeq(ctx)
	}
	return nowTimeSeq.Load()
}

func currentTimeSeq(ctx context.Context) int64 {
	seq := calcTimestamp(ctx, nowUnixMilli(), timeUnit)
	nowTimeSeq.Store(seq)
	return seq
}

// calcTimestamp 计算时间戳
func calcTimestamp(ctx context.Context, timestampMilli int64, timeUnit consts.TimeUnit) int64 {
	return timeUnit.FromUnixMilli(timestampMilli)
}

func calcTimeDelta(timestamp int64) (int64, error) {
	delta := timestamp - startTime
	if delta < 0 || delta > maxTimeStamp {
		return 0, consts.ErrMsgTimeStampOutOfRangeError
	}
	return delta, nil
}

// initParams 初始化参数
func initParams(ctx context.Context, conf config.RainDropConfig) {
	idMode = strings.ToLower(conf.IdMode)
	if w := currentWorker.Load(); w != nil {
		workerId = w.Id
	}
	timeUnit = conf.TimeUnit

	timeBackInitValue = int64(conf.TimeBackBitValue)
	timeBackBitValue.Store(timeBackInitValue)
	newIdLastTimeSeq.Store(0)
	newIdSeq.Store(0)
	codeStates.Clear()
	endBitsValue = int64(conf.EndBitsValue)

	startTime = calcTimestamp(ctx, conf.StartTimeStamp.UnixMilli(), conf.TimeUnit)
	maxTimeStamp = (int64(1) << conf.TimeStampLength) - 1

	seqLength := consts.IdBitLength - conf.TimeStampLength - conf.WorkIdLength - consts.TimeBackBitLength - conf.EndBitsLength

	// 计算同一时刻最大流水号
	maxIdSeq = (1 << seqLength) - 1

	seqShift = conf.EndBitsLength
	timeBackShift = seqLength + seqShift
	workerIdShift = timeBackShift + consts.TimeBackBitLength
	timeStampShift = workerIdShift + conf.WorkIdLength

	log.Info(ctx, fmt.Sprintf("idMode:%s, timeBackBitValue:%d, endBitsValue:%d, workerId:%d, seqLength:%d, "+
		"workerLength:%d, timeLength:%d, maxIdSeq:%d, seqShift: %d, timeBackShift: %d, workerIdShift: %d, timeStampShift:%d",
		idMode, timeBackBitValue.Load(), endBitsValue, workerId, seqLength,
		conf.WorkIdLength, conf.TimeStampLength, maxIdSeq, seqShift, timeBackShift, workerIdShift, timeStampShift))
}

// activateWorker 激活worker
func activateWorker(ctx context.Context, conf config.RainDropConfig) (*model.RaindropWorker, error) {

	ip, err := utils.GetLocalIP()
	if err != nil {
		log.Error(ctx, "get local ip fail: "+err.Error(), err)
		return nil, err
	}
	timeUnit = conf.TimeUnit
	workerCode = ip + "#" + strconv.Itoa(conf.ServicePort) + "#" + strconv.Itoa(int(timeUnit)) + "#" + utils.GetFirstMacAddr()

	if conf.PriorityEqualCodeWorkId && (timeUnit == consts.TimeUnitMillisecond || timeUnit == consts.TimeUnitSecond) {
		w, e := db.Db.GetBeforeWorker(ctx, workerCode)

		if e != nil {
			return nil, e
		}
		if w != nil {
			w, e = db.Db.ActivateWorker(ctx, w.Id, workerCode, int(timeUnit), w.Version)
			if w != nil {
				return w, nil
			}
		}
	}

	heartbeatMaxTime := time.Now().Add(time.Duration(consts.HeartbeatTimeInterval*-4) * time.Second)

	if timeUnit == consts.TimeUnitMinute {
		heartbeatMaxTime = heartbeatMaxTime.Add(time.Duration(-1) * time.Minute)
	} else if timeUnit == consts.TimeUnitHour {
		heartbeatMaxTime = heartbeatMaxTime.Add(time.Duration(-1) * time.Hour)
	} else if timeUnit == consts.TimeUnitDay {
		heartbeatMaxTime = heartbeatMaxTime.Add(time.Duration(-24) * time.Hour)
	}

	workers, err := db.Db.QueryFreeWorkers(ctx, heartbeatMaxTime)

	if err != nil {
		log.Error(ctx, err.Error(), err)
		return nil, err
	}
	if len(workers) <= 0 {
		log.Error(ctx, consts.ErrMsgWorkersNotAvailable.Error())
		return nil, consts.ErrMsgWorkersNotAvailable
	}

	for _, w := range workers {
		w2, e := db.Db.ActivateWorker(ctx, w.Id, workerCode, int(timeUnit), w.Version)
		if w2 != nil {
			return w2, e
		}
	}
	return nil, nil
}

func waitNextTimeSeq(ctx context.Context, lastTimeSeq int64, code string, seq int64) (int64, error) {
	if timeUnit != consts.TimeUnitMillisecond && timeUnit != consts.TimeUnitSecond {
		if code != "" {
			log.Error(ctx, fmt.Sprintf("code:%s, timeUnit: %d, timeSeq: %d, seq: %d, maxIdSeq: %d",
				code, int(timeUnit), lastTimeSeq, seq, maxIdSeq))
		} else {
			log.Error(ctx, fmt.Sprintf("timeUnit: %d, timeSeq: %d, seq: %d, maxIdSeq: %d",
				int(timeUnit), lastTimeSeq, seq, maxIdSeq))
		}
		return 0, consts.ErrMsgIdSeqReachesMaxValueError
	}

	sleepInterval := 100 * time.Microsecond
	if timeUnit == consts.TimeUnitSecond {
		sleepInterval = 10 * time.Millisecond
	}
	if logLevel <= logger.Debug {
		log.Debug(ctx, fmt.Sprintf("code:%s, timeUnit:%d wait next timeSeq %d, seq: %d, maxIdSeq: %d",
			code, int(timeUnit), lastTimeSeq, seq, maxIdSeq))
	}

	timer := time.NewTimer(sleepInterval)
	defer timer.Stop()
	for {
		if err := checkWorkerLease(); err != nil {
			return 0, err
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-timer.C:
		}
		timestamp := currentTimeSeq(ctx)
		if timestamp != lastTimeSeq {
			return timestamp, nil
		}
		timer.Reset(sleepInterval)
	}
}

func NewId(ctx context.Context) (int64, error) {
	if err := checkWorkerLease(); err != nil {
		return 0, err
	}
	newIdLock.Lock()
	defer newIdLock.Unlock()

	timeBackValue := timeBackBitValue.Load()
	timestamp := currentTimeSeq(ctx)
	delta, err := calcTimeDelta(timestamp)
	if err != nil {
		log.Error(ctx, fmt.Sprintf("timestamp out of range: timeUnit:%d, timestamp:%d, startTime:%d, maxTimeStamp:%d",
			int(timeUnit), timestamp, startTime, maxTimeStamp), err)
		return 0, err
	}
	lastTimeSeq := newIdLastTimeSeq.Load()

	var seq int64
	if lastTimeSeq == timestamp {
		// 时间戳未发生变化，需要增加newIdSeq
		nextSeq := newIdSeq.Load() + 1
		if nextSeq > maxIdSeq {
			// 超过了序列最大值
			timestamp, err = waitNextTimeSeq(ctx, lastTimeSeq, "", nextSeq)
			if err != nil {
				return 0, err
			}
			delta, err = calcTimeDelta(timestamp)
			if err != nil {
				log.Error(ctx, fmt.Sprintf("timestamp out of range after wait: timeUnit:%d, timestamp:%d, startTime:%d, maxTimeStamp:%d",
					int(timeUnit), timestamp, startTime, maxTimeStamp), err)
				return 0, err
			}
			seq = 0
		} else {
			seq = nextSeq
		}
	} else {
		seq = 0
	}

	newIdSeq.Store(seq)
	if lastTimeSeq > timestamp {
		log.Error(ctx, fmt.Sprintf("timeUnit:%d, lastTimeSeq: %d, timestamp: %d ", int(timeUnit), lastTimeSeq, timestamp),
			consts.ErrMsgServerClockBackwardsError)
		// timeBackValue 取反，避免重复
		timeBackValue = timeBackValue ^ 1
		timeBackBitValue.Store(timeBackValue)
	}
	if lastTimeSeq != timestamp {
		newIdLastTimeSeq.Store(timestamp)
	}

	return (delta << timeStampShift) |
		(workerId << workerIdShift) |
		(timeBackValue << timeBackShift) |
		(seq << seqShift) |
		endBitsValue, nil
}

func NewIdByCode(ctx context.Context, code string) (int64, error) {
	if err := checkWorkerLease(); err != nil {
		return 0, err
	}
	st := getCodeState(code)
	st.mu.Lock()
	defer st.mu.Unlock()

	timeBackValue := st.timeBackValue
	timestamp := currentTimeSeq(ctx)
	delta, err := calcTimeDelta(timestamp)
	if err != nil {
		log.Error(ctx, fmt.Sprintf("code:%s timestamp out of range: timeUnit:%d, timestamp:%d, startTime:%d, maxTimeStamp:%d",
			code, int(timeUnit), timestamp, startTime, maxTimeStamp), err)
		return 0, err
	}
	lastTimeSeq := st.lastTimeSeq

	var seq int64
	if lastTimeSeq == timestamp {
		// 时间戳未发生变化，需要增加seq
		nextSeq := st.seq + 1
		if nextSeq > maxIdSeq {
			// 超过了序列最大值
			timestamp, err = waitNextTimeSeq(ctx, lastTimeSeq, code, nextSeq)
			if err != nil {
				return 0, err
			}
			delta, err = calcTimeDelta(timestamp)
			if err != nil {
				log.Error(ctx, fmt.Sprintf("code:%s timestamp out of range after wait: timeUnit:%d, timestamp:%d, startTime:%d, maxTimeStamp:%d",
					code, int(timeUnit), timestamp, startTime, maxTimeStamp), err)
				return 0, err
			}
			seq = 0
		} else {
			seq = nextSeq
		}
	} else {
		seq = 0
	}

	st.seq = seq
	if lastTimeSeq > timestamp {
		log.Error(ctx, fmt.Sprintf("timeUnit:%d, lastTimeSeq: %d, timestamp: %d ", int(timeUnit), lastTimeSeq, timestamp),
			consts.ErrMsgServerClockBackwardsError)
		// timeBackValue 取反，避免重复
		timeBackValue = timeBackValue ^ 1
		st.timeBackValue = timeBackValue
	}
	if lastTimeSeq != timestamp {
		st.lastTimeSeq = timestamp
	}

	return (delta << timeStampShift) |
		(workerId << workerIdShift) |
		(timeBackValue << timeBackShift) |
		(seq << seqShift) |
		endBitsValue, nil
}

func getCodeState(code string) *codeState {
	if v, ok := codeStates.Load(code); ok {
		return v.(*codeState)
	}
	st := &codeState{
		timeBackValue: timeBackInitValue,
	}
	actual, _ := codeStates.LoadOrStore(code, st)
	return actual.(*codeState)
}
