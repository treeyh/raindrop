package worker

import (
	"context"
	"errors"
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
	// defaultWorkerActivateRetryInterval 启动无空闲 worker 时的默认重试间隔
	defaultWorkerActivateRetryInterval = 2 * time.Second
)

var (
	// workerLeaseDuration 节点租约安全有效期（空闲回收阈值 4 个心跳周期扣除 1 个安全缓冲周期）
	workerLeaseDuration = time.Duration(consts.HeartbeatTimeInterval*3) * time.Second
	workerCode          string
	timeUnit      consts.TimeUnit
	logLevel      logger.LogLevel
	log           logger.ILogger
	currentWorker atomic.Pointer[model.RaindropWorker]

	// nowUnixMilli 当前毫秒时间获取函数（默认直读系统时钟，测试可替换）
	nowUnixMilli = func() int64 { return time.Now().UnixMilli() }

	// bgTasksLock 保护后台心跳协程取消函数与退出通道，避免重复 Init 泄漏 goroutine 或 Close 未等待在途心跳
	bgTasksLock sync.Mutex
	bgCancel    context.CancelFunc
	bgDone      chan struct{}

	// workerLeaseValid 标记当前 worker 租约是否有效
	workerLeaseValid atomic.Bool
	// workerLeaseDeadline 租约单调时钟截止时间（nil 表示不限期，如 SkipHeartbeat 模式）
	workerLeaseDeadline atomic.Pointer[time.Time]

	// idMode id模式
	idMode   string
	workerId int64
	// timeBackInitValue 时间回拨初始值（原子读，避免并发 Init 与 NewIdByCode 竞态）
	timeBackInitValue atomic.Int64
	// timeBackFlipped 标记当前租约周期内是否发生过时钟回拨翻转
	timeBackFlipped atomic.Bool
	// maxIssuedTimeSeq 当前租约周期内已发出的最大时间片，停机主动释放前必须严格跨过该时间片
	maxIssuedTimeSeq atomic.Int64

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

	w, activateStart, err := activateWorker(ctx, conf)
	if w == nil {
		if err != nil {
			return err
		}
		log.Error(ctx, consts.ErrMsgWorkersNotAvailable.Error())
		return consts.ErrMsgWorkersNotAvailable
	}

	skipHB := false
	if s, ok := ctx.Value(consts.ProjectName).(string); ok && s == consts.SkipHeartbeat {
		skipHB = true
	}
	var leaseDeadline time.Time
	if !skipHB {
		if activateStart.IsZero() {
			activateStart = time.Now()
		}
		leaseDeadline = activateStart.Add(workerLeaseDuration)
		if time.Until(leaseDeadline) <= 0 {
			log.Error(ctx, consts.ErrMsgWorkerLeaseLost.Error()+". activate worker exceeded lease duration")
			return consts.ErrMsgWorkerLeaseLost
		}
	}

	// 先停止旧心跳与在途发号，排空锁后再切换全局配置参数，消除重复 Init 数据竞争
	stopBackgroundTasks()
	workerLeaseValid.Store(false)
	setLeaseDeadline(0)
	drainIdGenerators()

	currentWorker.Store(w)
	workerCode = w.Code

	initParams(ctx, conf)
	currentTimeSeq(ctx)

	if skipHB {
		// 支持单元测试，跳过启动心跳线程
		setLeaseDeadline(0)
		workerLeaseValid.Store(true)
		return nil
	}

	setLeaseDeadlineAt(leaseDeadline)
	workerLeaseValid.Store(true)
	// 脱离调用方启动 ctx 的超时/取消，保留上下文值用于日志追踪；后台协程生命周期由 Close / 重复 Init 管理
	hbCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	doneCh := make(chan struct{})
	bgTasksLock.Lock()
	bgCancel = cancel
	bgDone = doneCh
	bgTasksLock.Unlock()
	go func() {
		defer close(doneCh)
		startHeartbeat(hbCtx, cancel)
	}()

	return nil
}

// StopHeartbeat 停止并等待当前后台心跳协程退出、置旧租约失效并排空在途发号（不主动释放 DB 槽位），用于重复初始化切换连接池前消除竞态
func StopHeartbeat() {
	workerLeaseValid.Store(false)
	setLeaseDeadline(0)
	stopBackgroundTasks()
	drainIdGenerators()
}

func stopBackgroundTasks() {
	bgTasksLock.Lock()
	cancel := bgCancel
	done := bgDone
	bgCancel = nil
	bgDone = nil
	bgTasksLock.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func drainIdGenerators() {
	newIdLock.Lock()
	newIdLock.Unlock()
	codeStates.Range(func(_, v any) bool {
		st := v.(*codeState)
		st.mu.Lock()
		st.mu.Unlock()
		return true
	})
}

// Close 优雅关闭 worker：立即停止发号与后台心跳，等待在途心跳和发号排空；在毫秒/秒粒度且未发生时钟回拨时跨过最大已发号时间片后主动释放 DB 槽位
func Close(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	workerLeaseValid.Store(false)
	setLeaseDeadline(0)
	stopBackgroundTasks()

	w := currentWorker.Swap(nil)
	if w == nil {
		return nil
	}

	// 排空已进入临界区的 NewId 与 NewIdByCode 调用
	drainIdGenerators()

	// 仅在毫秒/秒粒度下跨过历史最大已发号时间片后主动释放槽位；若发生过时钟回拨或为粗粒度则交由 120s 自然窗口保障唯一性
	if timeUnit == consts.TimeUnitMillisecond || timeUnit == consts.TimeUnitSecond {
		if timeBackFlipped.Load() {
			log.Warn(ctx, "skip active ReleaseWorker because clock backwards occurred during this lease; rely on natural lease expiry")
			return nil
		}
		if err := waitNextTimeSliceForRelease(ctx); err != nil {
			return err
		}
		if db.Db != nil {
			return db.Db.ReleaseWorker(ctx, w)
		}
	}
	return nil
}

func waitNextTimeSliceForRelease(ctx context.Context) error {
	targetSeq := currentTimeSeq(ctx)
	if maxIssued := maxIssuedTimeSeq.Load(); maxIssued > targetSeq {
		targetSeq = maxIssued
	}
	sleepInterval := time.Millisecond
	if timeUnit == consts.TimeUnitSecond {
		sleepInterval = 10 * time.Millisecond
	}
	timer := time.NewTimer(sleepInterval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
		if currentTimeSeq(ctx) > targetSeq {
			return nil
		}
		timer.Reset(sleepInterval)
	}
}

// GetWorkerId 获得WorkerId
func GetWorkerId(ctx context.Context) int64 {
	if w := currentWorker.Load(); w != nil {
		return w.Id
	}
	return 0
}

func setLeaseDeadline(d time.Duration) {
	if d <= 0 {
		workerLeaseDeadline.Store(nil)
		return
	}
	setLeaseDeadlineAt(time.Now().Add(d))
}

func setLeaseDeadlineAt(deadline time.Time) {
	workerLeaseDeadline.Store(&deadline)
}

func isLeaseExpired() bool {
	deadline := workerLeaseDeadline.Load()
	return deadline != nil && time.Until(*deadline) <= 0
}

func checkWorkerLease() error {
	if !workerLeaseValid.Load() {
		return consts.ErrMsgWorkerLeaseLost
	}
	if isLeaseExpired() {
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

	initBackVal := int64(conf.TimeBackBitValue)
	timeBackInitValue.Store(initBackVal)
	timeBackBitValue.Store(initBackVal)
	timeBackFlipped.Store(false)
	maxIssuedTimeSeq.Store(0)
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

func calcHeartbeatMaxTime(now time.Time, unit consts.TimeUnit) time.Time {
	heartbeatMaxTime := now.Add(time.Duration(consts.HeartbeatTimeInterval*-4) * time.Second)
	if unit == consts.TimeUnitMinute {
		heartbeatMaxTime = heartbeatMaxTime.Add(-time.Minute)
	} else if unit == consts.TimeUnitHour {
		heartbeatMaxTime = heartbeatMaxTime.Add(-time.Hour)
	} else if unit == consts.TimeUnitDay {
		heartbeatMaxTime = heartbeatMaxTime.Add(-24 * time.Hour)
	}
	return heartbeatMaxTime
}

// gracefulReleaseMinGap 判定优雅释放记录（ReleaseWorker 写入 heartbeat_time = NOW() - 60s, update_time = NOW()）的最小差值
const gracefulReleaseMinGap = time.Duration(consts.DatabaseTimeInterval*2-5) * time.Second

func isGracefullyReleasedWorker(w *model.RaindropWorker) bool {
	if w == nil || w.HeartbeatTime.IsZero() || w.UpdateTime.IsZero() {
		return false
	}
	return w.UpdateTime.Sub(w.HeartbeatTime) >= gracefulReleaseMinGap
}

func activateWorkerOnce(ctx context.Context, conf config.RainDropConfig, code string) (*model.RaindropWorker, time.Time, error) {
	dbNow, err := db.Db.GetNowTime(ctx)
	if err != nil {
		log.Error(ctx, err.Error(), err)
		return nil, time.Time{}, err
	}
	heartbeatMaxTime := calcHeartbeatMaxTime(dbNow, conf.TimeUnit)

	if conf.PriorityEqualCodeWorkId && (conf.TimeUnit == consts.TimeUnitMillisecond || conf.TimeUnit == consts.TimeUnitSecond) {
		w, e := db.Db.GetBeforeWorker(ctx, code)
		if e != nil {
			return nil, time.Time{}, e
		}
		if w != nil && w.Id >= conf.ServiceMinWorkId && w.Id <= conf.ServiceMaxWorkId {
			if w.HeartbeatTime.Before(heartbeatMaxTime) || isGracefullyReleasedWorker(w) {
				reqStart := time.Now()
				w, e = db.Db.ActivateWorker(ctx, w.Id, code, int(conf.TimeUnit), w.Version)
				if e != nil {
					return nil, time.Time{}, e
				}
				if w != nil {
					return w, reqStart, nil
				}
			} else {
				log.Warn(ctx, fmt.Sprintf("before worker %d for code %s is still within active lease window (heartbeat_time=%s), fallback to free workers",
					w.Id, code, w.HeartbeatTime))
			}
		}
	}

	workers, err := db.Db.QueryFreeWorkers(ctx, heartbeatMaxTime)
	if err != nil {
		log.Error(ctx, err.Error(), err)
		return nil, time.Time{}, err
	}
	if len(workers) <= 0 {
		return nil, time.Time{}, consts.ErrMsgWorkersNotAvailable
	}

	for _, w := range workers {
		if w.Id < conf.ServiceMinWorkId || w.Id > conf.ServiceMaxWorkId {
			continue
		}
		reqStart := time.Now()
		w2, e := db.Db.ActivateWorker(ctx, w.Id, code, int(conf.TimeUnit), w.Version)
		if e != nil {
			return nil, time.Time{}, e
		}
		if w2 != nil {
			return w2, reqStart, nil
		}
	}
	return nil, time.Time{}, consts.ErrMsgWorkersNotAvailable
}

// activateWorker 激活worker（当配置了 WorkerActivateTimeout 或 ctx 带 deadline 时，无空闲槽位按周期重试等待）
func activateWorker(ctx context.Context, conf config.RainDropConfig) (*model.RaindropWorker, time.Time, error) {
	ip, err := utils.GetLocalIP()
	if err != nil {
		log.Error(ctx, "get local ip fail: "+err.Error(), err)
		return nil, time.Time{}, err
	}
	code := ip + "#" + strconv.Itoa(conf.ServicePort) + "#" + strconv.Itoa(int(conf.TimeUnit)) + "#" + utils.GetFirstMacAddr()

	waitCtx := ctx
	var cancel context.CancelFunc
	shouldRetry := false
	if conf.WorkerActivateTimeout > 0 {
		waitCtx, cancel = context.WithTimeout(ctx, conf.WorkerActivateTimeout)
		defer cancel()
		shouldRetry = true
	} else if _, hasDeadline := ctx.Deadline(); hasDeadline {
		shouldRetry = true
	}

	retryInterval := conf.WorkerActivateRetryInterval
	if retryInterval <= 0 {
		retryInterval = defaultWorkerActivateRetryInterval
	}

	for {
		w, reqStart, err := activateWorkerOnce(waitCtx, conf, code)
		if w != nil {
			return w, reqStart, err
		}
		if waitCtx.Err() != nil && ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			log.Error(ctx, consts.ErrMsgWorkersNotAvailable.Error())
			return nil, time.Time{}, consts.ErrMsgWorkersNotAvailable
		}
		if !errors.Is(err, consts.ErrMsgWorkersNotAvailable) {
			return nil, time.Time{}, err
		}
		if !shouldRetry {
			log.Error(ctx, consts.ErrMsgWorkersNotAvailable.Error())
			return nil, time.Time{}, consts.ErrMsgWorkersNotAvailable
		}

		log.Warn(ctx, fmt.Sprintf("no available worker for code %s, retrying in %s", code, retryInterval))
		timer := time.NewTimer(retryInterval)
		select {
		case <-waitCtx.Done():
			timer.Stop()
			if ctx.Err() != nil {
				return nil, time.Time{}, ctx.Err()
			}
			log.Error(ctx, consts.ErrMsgWorkersNotAvailable.Error())
			return nil, time.Time{}, consts.ErrMsgWorkersNotAvailable
		case <-timer.C:
		}
	}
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
	newIdLock.Lock()
	defer newIdLock.Unlock()
	if err := checkWorkerLease(); err != nil {
		return 0, err
	}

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
		timeBackFlipped.Store(true)
	}
	if lastTimeSeq != timestamp {
		newIdLastTimeSeq.Store(timestamp)
	}
	recordMaxIssuedTimeSeq(timestamp)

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
	if err := checkWorkerLease(); err != nil {
		return 0, err
	}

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
		timeBackFlipped.Store(true)
	}
	if lastTimeSeq != timestamp {
		st.lastTimeSeq = timestamp
	}
	recordMaxIssuedTimeSeq(timestamp)

	return (delta << timeStampShift) |
		(workerId << workerIdShift) |
		(timeBackValue << timeBackShift) |
		(seq << seqShift) |
		endBitsValue, nil
}

func recordMaxIssuedTimeSeq(ts int64) {
	for {
		cur := maxIssuedTimeSeq.Load()
		if ts <= cur {
			return
		}
		if maxIssuedTimeSeq.CompareAndSwap(cur, ts) {
			return
		}
	}
}

func getCodeState(code string) *codeState {
	if v, ok := codeStates.Load(code); ok {
		return v.(*codeState)
	}
	st := &codeState{
		timeBackValue: timeBackInitValue.Load(),
	}
	actual, _ := codeStates.LoadOrStore(code, st)
	return actual.(*codeState)
}
