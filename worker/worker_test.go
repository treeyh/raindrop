package worker

import (
	"context"
	"errors"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/treeyh/raindrop/config"
	"github.com/treeyh/raindrop/consts"
	"github.com/treeyh/raindrop/db"
	"github.com/treeyh/raindrop/logger"
	"github.com/treeyh/raindrop/model"
)

type stubDb struct {
	mu           sync.Mutex
	worker       *model.RaindropWorker
	getNowTimeFn func(ctx context.Context) (time.Time, error)
	getBeforeFn  func(ctx context.Context, code string) (*model.RaindropWorker, error)
	queryFreeFn  func(ctx context.Context, heartbeatTime time.Time) ([]model.RaindropWorker, error)
	activateFn   func(ctx context.Context, id int64, code string, timeUnit int, version int64) (*model.RaindropWorker, error)
	heartbeatFn  func(ctx context.Context, w *model.RaindropWorker) (*model.RaindropWorker, error)
	releaseFn    func(ctx context.Context, w *model.RaindropWorker) error
}

func (s *stubDb) InitSql(tableName string) {}

func (s *stubDb) GetNowTime(ctx context.Context) (time.Time, error) {
	if s.getNowTimeFn != nil {
		return s.getNowTimeFn(ctx)
	}
	return time.Now(), nil
}

func (s *stubDb) ExistTable(ctx context.Context) (bool, error) {
	return true, nil
}

func (s *stubDb) InitTableWorkers(ctx context.Context, beginId int64, endId int64) error {
	return nil
}

func (s *stubDb) GetBeforeWorker(ctx context.Context, code string) (*model.RaindropWorker, error) {
	if s.getBeforeFn != nil {
		return s.getBeforeFn(ctx, code)
	}
	return nil, nil
}

func (s *stubDb) QueryFreeWorkers(ctx context.Context, heartbeatTime time.Time) ([]model.RaindropWorker, error) {
	if s.queryFreeFn != nil {
		return s.queryFreeFn(ctx, heartbeatTime)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.worker == nil {
		return nil, nil
	}
	return []model.RaindropWorker{*s.worker}, nil
}

func (s *stubDb) ActivateWorker(ctx context.Context, id int64, code string, timeUnit int, version int64) (*model.RaindropWorker, error) {
	if s.activateFn != nil {
		return s.activateFn(ctx, id, code, timeUnit, version)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	w := &model.RaindropWorker{
		Id:            id,
		Code:          code,
		TimeUnit:      consts.TimeUnit(timeUnit),
		HeartbeatTime: now,
		CreateTime:    now,
		UpdateTime:    now,
		Version:       version + 1,
		DelFlag:       2,
	}
	s.worker = w
	return w, nil
}

func (s *stubDb) HeartbeatWorker(ctx context.Context, w *model.RaindropWorker) (*model.RaindropWorker, error) {
	if s.heartbeatFn != nil {
		return s.heartbeatFn(ctx, w)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	next := *w
	next.Version++
	next.HeartbeatTime = now
	next.UpdateTime = now
	s.worker = &next
	return &next, nil
}

func (s *stubDb) ReleaseWorker(ctx context.Context, w *model.RaindropWorker) error {
	if s.releaseFn != nil {
		return s.releaseFn(ctx, w)
	}
	return nil
}

func (s *stubDb) GetWorkerById(ctx context.Context, id int64) (*model.RaindropWorker, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.worker == nil {
		return nil, nil
	}
	cp := *s.worker
	return &cp, nil
}

type discardWriter struct{}

func (discardWriter) Printf(context.Context, string, ...interface{}) {}

func newTestConfig() config.RainDropConfig {
	return config.RainDropConfig{
		IdMode:           consts.IdModeSnowflake,
		Logger:           logger.New(discardWriter{}, logger.Error, false),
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

func initTestWorker(t *testing.T, conf config.RainDropConfig, sdb db.IDb) context.Context {
	t.Helper()
	prevDb := db.Db
	db.Db = sdb
	t.Cleanup(func() {
		db.Db = prevDb
	})
	ctx := context.WithValue(context.Background(), consts.ProjectName, consts.SkipHeartbeat)
	if err := Init(ctx, conf); err != nil {
		t.Fatalf("worker.Init failed: %v", err)
	}
	return ctx
}

func TestNewIdByCodeConcurrent(t *testing.T) {
	conf := newTestConfig()
	sdb := &stubDb{worker: &model.RaindropWorker{Id: 3, Version: 1, DelFlag: 2}}
	ctx := initTestWorker(t, conf, sdb)

	codes := []string{"order", "account", "payment", "inventory"}
	const goroutinesPerCode = 8
	const idsPerGoroutine = 500

	var wg sync.WaitGroup
	var mu sync.Mutex
	seenByCode := make(map[string]map[int64]struct{}, len(codes))
	for _, c := range codes {
		seenByCode[c] = make(map[int64]struct{}, goroutinesPerCode*idsPerGoroutine)
	}

	errCh := make(chan error, len(codes)*goroutinesPerCode)

	for _, c := range codes {
		code := c
		for g := 0; g < goroutinesPerCode; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				local := make([]int64, 0, idsPerGoroutine)
				for i := 0; i < idsPerGoroutine; i++ {
					id, err := NewIdByCode(ctx, code)
					if err != nil {
						errCh <- err
						return
					}
					local = append(local, id)
				}
				mu.Lock()
				defer mu.Unlock()
				seen := seenByCode[code]
				for _, id := range local {
					if _, dup := seen[id]; dup {
						t.Errorf("duplicate id %d generated for code %q", id, code)
						return
					}
					seen[id] = struct{}{}
				}
			}()
		}
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("NewIdByCode returned error: %v", err)
	}

	for _, c := range codes {
		want := goroutinesPerCode * idsPerGoroutine
		if got := len(seenByCode[c]); got != want {
			t.Fatalf("code %q unique id count = %d, want %d", c, got, want)
		}
	}
}

func TestNewIdByCodeClockBackwardIsolation(t *testing.T) {
	conf := newTestConfig()
	sdb := &stubDb{worker: &model.RaindropWorker{Id: 5, Version: 1, DelFlag: 2}}
	ctx := initTestWorker(t, conf, sdb)

	// seqLength = 63 - 31 - 4 - 1 - 1 = 26; seqShift = 1; timeBackShift = 27
	const expectedTimeBackShift = 27
	extractTimeBackBit := func(id int64) int64 {
		return (id >> expectedTimeBackShift) & 1
	}

	var fakeNowMilli atomic.Int64
	baseMilli := time.Date(2026, 6, 1, 0, 0, 10, 0, time.UTC).UnixMilli()
	fakeNowMilli.Store(baseMilli)
	prevClock := nowUnixMilli
	nowUnixMilli = func() int64 { return fakeNowMilli.Load() }
	t.Cleanup(func() { nowUnixMilli = prevClock })

	// 先分别在正常时间下生成初始 ID
	globalId1, err := NewId(ctx)
	if err != nil {
		t.Fatalf("NewId failed: %v", err)
	}
	codeA1, err := NewIdByCode(ctx, "code_a")
	if err != nil {
		t.Fatalf("NewIdByCode(code_a) failed: %v", err)
	}
	codeB1, err := NewIdByCode(ctx, "code_b")
	if err != nil {
		t.Fatalf("NewIdByCode(code_b) failed: %v", err)
	}

	if extractTimeBackBit(globalId1) != 0 || extractTimeBackBit(codeA1) != 0 || extractTimeBackBit(codeB1) != 0 {
		t.Fatalf("expected initial timeBackBit 0, got global=%d a=%d b=%d",
			extractTimeBackBit(globalId1), extractTimeBackBit(codeA1), extractTimeBackBit(codeB1))
	}

	// 模拟时钟回拨 1 秒，仅调用 code_a
	fakeNowMilli.Store(baseMilli - 1000)
	codeA2, err := NewIdByCode(ctx, "code_a")
	if err != nil {
		t.Fatalf("NewIdByCode(code_a) on backward failed: %v", err)
	}
	if got := extractTimeBackBit(codeA2); got != 1 {
		t.Fatalf("expected code_a timeBackBit flipped to 1 on backward, got %d", got)
	}

	// 恢复时钟前进，验证全局 NewId、已有 code_b 以及新 code_c 均未受 code_a 回拨污染
	fakeNowMilli.Store(baseMilli + 1000)

	globalId2, err := NewId(ctx)
	if err != nil {
		t.Fatalf("NewId after code_a backward failed: %v", err)
	}
	if got := extractTimeBackBit(globalId2); got != 0 {
		t.Fatalf("global NewId timeBackBit polluted by code_a backward: got %d, want 0", got)
	}

	codeB2, err := NewIdByCode(ctx, "code_b")
	if err != nil {
		t.Fatalf("NewIdByCode(code_b) failed: %v", err)
	}
	if got := extractTimeBackBit(codeB2); got != 0 {
		t.Fatalf("code_b timeBackBit polluted by code_a backward: got %d, want 0", got)
	}

	codeC1, err := NewIdByCode(ctx, "code_c")
	if err != nil {
		t.Fatalf("NewIdByCode(code_c) failed: %v", err)
	}
	if got := extractTimeBackBit(codeC1); got != 0 {
		t.Fatalf("new code_c timeBackBit polluted by code_a backward: got %d, want 0", got)
	}
}

func TestWorkerInitWithNilLogger(t *testing.T) {
	conf := newTestConfig()
	conf.Logger = nil
	sdb := &stubDb{worker: &model.RaindropWorker{Id: 2, Version: 1, DelFlag: 2}}

	ctx := initTestWorker(t, conf, sdb)
	id, err := NewId(ctx)
	if err != nil {
		t.Fatalf("NewId with default logger failed: %v", err)
	}
	if id <= 0 {
		t.Fatalf("expected positive id, got %d", id)
	}
}

func TestHeartbeatLeaseLostStopsIdGeneration(t *testing.T) {
	conf := newTestConfig()
	var hbCalls atomic.Int32
	sdb := &stubDb{
		worker: &model.RaindropWorker{Id: 6, Version: 1, DelFlag: 2},
		heartbeatFn: func(ctx context.Context, w *model.RaindropWorker) (*model.RaindropWorker, error) {
			hbCalls.Add(1)
			return nil, consts.ErrMsgWorkerLeaseLost
		},
	}
	ctx := initTestWorker(t, conf, sdb)

	if _, err := NewId(ctx); err != nil {
		t.Fatalf("NewId before lease loss should succeed: %v", err)
	}
	if _, err := NewIdByCode(ctx, "order"); err != nil {
		t.Fatalf("NewIdByCode before lease loss should succeed: %v", err)
	}

	err := heartbeat(ctx)
	if !errors.Is(err, consts.ErrMsgWorkerLeaseLost) {
		t.Fatalf("expected heartbeat to return ErrMsgWorkerLeaseLost, got %v", err)
	}

	if _, err := NewId(ctx); !errors.Is(err, consts.ErrMsgWorkerLeaseLost) {
		t.Fatalf("NewId after lease loss must fail with ErrMsgWorkerLeaseLost, got %v", err)
	}
	if _, err := NewIdByCode(ctx, "order"); !errors.Is(err, consts.ErrMsgWorkerLeaseLost) {
		t.Fatalf("NewIdByCode after lease loss must fail with ErrMsgWorkerLeaseLost, got %v", err)
	}

	// 租约失效后再次心跳不应继续向 DB 发起无效更新
	if err := heartbeat(ctx); !errors.Is(err, consts.ErrMsgWorkerLeaseLost) {
		t.Fatalf("subsequent heartbeat after lease loss should return ErrMsgWorkerLeaseLost, got %v", err)
	}
	if got := hbCalls.Load(); got != 1 {
		t.Fatalf("expected DB HeartbeatWorker called once before stopping, got %d", got)
	}

	// 重新 Init 激活新租约后应恢复发号
	sdb.heartbeatFn = nil
	if err := Init(ctx, conf); err != nil {
		t.Fatalf("re-Init failed: %v", err)
	}
	if _, err := NewId(ctx); err != nil {
		t.Fatalf("NewId after re-Init should succeed: %v", err)
	}
	if _, err := NewIdByCode(ctx, "order"); err != nil {
		t.Fatalf("NewIdByCode after re-Init should succeed: %v", err)
	}
}

func TestHeartbeatTransientErrorKeepsWorkerAndAllowsRecovery(t *testing.T) {
	conf := newTestConfig()
	transientErr := errors.New("temporary network glitch")
	var attempt atomic.Int32
	var seenVersions []int64
	var mu sync.Mutex

	sdb := &stubDb{
		worker: &model.RaindropWorker{Id: 7, Version: 1, DelFlag: 2},
	}
	sdb.heartbeatFn = func(ctx context.Context, w *model.RaindropWorker) (*model.RaindropWorker, error) {
		mu.Lock()
		seenVersions = append(seenVersions, w.Version)
		mu.Unlock()

		if attempt.Add(1) == 1 {
			return nil, transientErr
		}
		now := time.Now()
		next := *w
		next.Version++
		next.HeartbeatTime = now
		next.UpdateTime = now
		return &next, nil
	}

	ctx := initTestWorker(t, conf, sdb)
	// ActivateWorker 后初始 version 为 2

	if err := heartbeat(ctx); !errors.Is(err, transientErr) {
		t.Fatalf("expected first heartbeat to return transient error, got %v", err)
	}

	// 瞬时失败在宽限期内仍允许发号，且不得把 worker 置空
	if GetWorkerId(ctx) != 7 {
		t.Fatalf("expected worker id 7 preserved after transient heartbeat error, got %d", GetWorkerId(ctx))
	}
	if _, err := NewId(ctx); err != nil {
		t.Fatalf("NewId should still succeed within lease window after single transient error: %v", err)
	}

	// 第二次心跳恢复时应仍携带 version=2，并成功推进到 3
	if err := heartbeat(ctx); err != nil {
		t.Fatalf("expected second heartbeat to recover, got %v", err)
	}
	if err := heartbeat(ctx); err != nil {
		t.Fatalf("expected third heartbeat to succeed, got %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seenVersions) != 3 || seenVersions[0] != 2 || seenVersions[1] != 2 || seenVersions[2] != 3 {
		t.Fatalf("unexpected heartbeat versions sequence: %v, want [2 2 3]", seenVersions)
	}
}

func TestHeartbeatAndGetWorkerIdConcurrent(t *testing.T) {
	conf := newTestConfig()
	sdb := &stubDb{worker: &model.RaindropWorker{Id: 8, Version: 1, DelFlag: 2}}
	ctx := initTestWorker(t, conf, sdb)

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			_ = heartbeat(ctx)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			if id := GetWorkerId(ctx); id != 8 {
				t.Errorf("unexpected worker id: %d", id)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			if _, err := NewId(ctx); err != nil {
				t.Errorf("NewId failed: %v", err)
				return
			}
		}
	}()
	wg.Wait()
}

func TestHeartbeatLeaseExpiredStopsIdGeneration(t *testing.T) {
	conf := newTestConfig()
	var hbCalls atomic.Int32
	sdb := &stubDb{
		worker: &model.RaindropWorker{Id: 9, Version: 1, DelFlag: 2},
		heartbeatFn: func(ctx context.Context, w *model.RaindropWorker) (*model.RaindropWorker, error) {
			hbCalls.Add(1)
			now := time.Now()
			next := *w
			next.Version++
			next.HeartbeatTime = now
			next.UpdateTime = now
			return &next, nil
		},
	}
	ctx := initTestWorker(t, conf, sdb)

	// 模拟租约已超过安全截止时间（如长时间 GC STW 或持续 DB 断连）
	past := time.Now().Add(-time.Second)
	workerLeaseDeadline.Store(&past)

	if _, err := NewId(ctx); !errors.Is(err, consts.ErrMsgWorkerLeaseLost) {
		t.Fatalf("NewId on expired lease must return ErrMsgWorkerLeaseLost, got %v", err)
	}
	if _, err := NewIdByCode(ctx, "order"); !errors.Is(err, consts.ErrMsgWorkerLeaseLost) {
		t.Fatalf("NewIdByCode on expired lease must return ErrMsgWorkerLeaseLost, got %v", err)
	}

	// 租约过期失效后，即便 DB 恢复，heartbeat 也不得复活已作废的旧租约
	if err := heartbeat(ctx); !errors.Is(err, consts.ErrMsgWorkerLeaseLost) {
		t.Fatalf("heartbeat on expired lease must return ErrMsgWorkerLeaseLost, got %v", err)
	}
	if got := hbCalls.Load(); got != 0 {
		t.Fatalf("expired lease should not call DB HeartbeatWorker, got %d calls", got)
	}
}

func TestInitPropagatesGetBeforeWorkerError(t *testing.T) {
	wantErr := errors.New("db query before worker failed")
	conf := newTestConfig()
	conf.PriorityEqualCodeWorkId = true

	prevDb := db.Db
	db.Db = &stubDb{
		worker: &model.RaindropWorker{Id: 1, Version: 1, DelFlag: 2},
		getBeforeFn: func(ctx context.Context, code string) (*model.RaindropWorker, error) {
			return nil, wantErr
		},
	}
	t.Cleanup(func() {
		db.Db = prevDb
	})

	ctx := context.WithValue(context.Background(), consts.ProjectName, consts.SkipHeartbeat)
	err := Init(ctx, conf)
	if !errors.Is(err, wantErr) {
		t.Fatalf("expected Init to propagate GetBeforeWorker error %v, got %v", wantErr, err)
	}
}

func TestTicketStopsOnContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var ticks atomic.Int32
	ticked := make(chan struct{}, 1)
	ticket := NewTicket(5*time.Millisecond, func(ctx context.Context) error {
		if ticks.Add(1) == 1 {
			select {
			case ticked <- struct{}{}:
			default:
			}
		}
		return nil
	})

	done := make(chan struct{})
	go func() {
		defer close(done)
		ticket.Start(ctx)
	}()

	select {
	case <-ticked:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("ticket did not fire in time")
	}

	cancel()

	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("ticket.Start did not exit after context cancellation")
	}
}

func TestInitCancelAndReinitNoGoroutineLeak(t *testing.T) {
	conf := newTestConfig()
	sdb := &stubDb{worker: &model.RaindropWorker{Id: 10, Version: 1, DelFlag: 2}}
	prevDb := db.Db
	db.Db = sdb
	t.Cleanup(func() {
		db.Db = prevDb
	})

	runtime.GC()
	base := runtime.NumGoroutine()

	for i := 0; i < 5; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		if err := Init(ctx, conf); err != nil {
			cancel()
			t.Fatalf("Init #%d failed: %v", i, err)
		}
		cancel()
	}
	stopBackgroundTasks()

	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= base+1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("goroutines leaked after repeated Init and stop: base=%d, now=%d", base, runtime.NumGoroutine())
}

func TestNewIdMillisecondOverflowWithoutTickerDoesNotHang(t *testing.T) {
	// seqLength = 63 - 51 - 10 - 1 - 0 = 1 => maxIdSeq = 1 (每毫秒最多 2 个 ID)
	conf := newTestConfig()
	conf.TimeUnit = consts.TimeUnitMillisecond
	conf.TimeStampLength = 51
	conf.WorkIdLength = 10
	conf.ServiceMinWorkId = 1
	conf.ServiceMaxWorkId = 1023
	conf.EndBitsLength = 0
	conf.EndBitsValue = 0

	sdb := &stubDb{worker: &model.RaindropWorker{Id: 11, Version: 1, DelFlag: 2}}
	ctx := initTestWorker(t, conf, sdb)

	type result struct {
		ids []int64
		err error
	}
	resCh := make(chan result, 1)
	go func() {
		ids := make([]int64, 0, 10)
		for i := 0; i < 10; i++ {
			id, err := NewId(ctx)
			if err != nil {
				resCh <- result{err: err}
				return
			}
			ids = append(ids, id)
		}
		resCh <- result{ids: ids}
	}()

	select {
	case r := <-resCh:
		if r.err != nil {
			t.Fatalf("NewId failed: %v", r.err)
		}
		seen := make(map[int64]struct{}, len(r.ids))
		for _, id := range r.ids {
			if _, dup := seen[id]; dup {
				t.Fatalf("duplicate id generated across millisecond rollover: %d", id)
			}
			seen[id] = struct{}{}
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("NewId hung on millisecond sequence overflow without background ticker")
	}
}

func TestNewIdOverflowHandlesClockBackwardAndContextCancel(t *testing.T) {
	// seqLength = 1 => maxIdSeq = 1，每毫秒最多 2 个 ID
	conf := newTestConfig()
	conf.TimeUnit = consts.TimeUnitMillisecond
	conf.TimeStampLength = 51
	conf.WorkIdLength = 10
	conf.ServiceMinWorkId = 1
	conf.ServiceMaxWorkId = 1023
	conf.EndBitsLength = 0
	conf.EndBitsValue = 0

	var fakeNowMilli atomic.Int64
	baseMilli := time.Date(2026, 6, 1, 0, 0, 10, 0, time.UTC).UnixMilli()
	fakeNowMilli.Store(baseMilli)
	prevClock := nowUnixMilli
	nowUnixMilli = func() int64 { return fakeNowMilli.Load() }
	t.Cleanup(func() { nowUnixMilli = prevClock })

	sdb := &stubDb{worker: &model.RaindropWorker{Id: 12, Version: 1, DelFlag: 2}}
	ctx := initTestWorker(t, conf, sdb)

	// 填满同一毫秒内的 2 个序列号（seq = 0, 1）
	if _, err := NewId(ctx); err != nil {
		t.Fatalf("NewId #1 failed: %v", err)
	}
	if _, err := NewId(ctx); err != nil {
		t.Fatalf("NewId #2 failed: %v", err)
	}

	// 场景 1：时间片停滞时，等待耗尽的调用应响应 context 取消，不永久阻塞
	cancelCtx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if _, err := NewId(cancelCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded when waiting on stalled clock, got %v", err)
	}

	// 场景 2：耗尽等待期间发生时钟回拨，应跳出等待并翻转 timeBackBit（bit 1）
	go func() {
		time.Sleep(5 * time.Millisecond)
		fakeNowMilli.Store(baseMilli - 10)
	}()
	id, err := NewId(ctx)
	if err != nil {
		t.Fatalf("NewId should recover on clock backward during overflow wait, got %v", err)
	}
	// seqLength=1, EndBitsLength=0 => timeBackShift = 1
	if got := (id >> 1) & 1; got != 1 {
		t.Fatalf("expected timeBackBit flipped to 1 on backward during overflow wait, got %d", got)
	}
}

func TestCalcTimestampAllUnitsAndGetNowTimeSeq(t *testing.T) {
	ctx := context.Background()
	tsMilli := int64(172800000) // 正好 2 天 = 48 小时 = 2880 分钟 = 172800 秒

	if got := calcTimestamp(ctx, tsMilli, consts.TimeUnitMillisecond); got != tsMilli {
		t.Fatalf("ms = %d, want %d", got, tsMilli)
	}
	if got := calcTimestamp(ctx, tsMilli, consts.TimeUnitSecond); got != 172800 {
		t.Fatalf("sec = %d, want 172800", got)
	}
	if got := calcTimestamp(ctx, tsMilli, consts.TimeUnitMinute); got != 2880 {
		t.Fatalf("min = %d, want 2880", got)
	}
	if got := calcTimestamp(ctx, tsMilli, consts.TimeUnitHour); got != 48 {
		t.Fatalf("hour = %d, want 48", got)
	}
	if got := calcTimestamp(ctx, tsMilli, consts.TimeUnitDay); got != 2 {
		t.Fatalf("day = %d, want 2", got)
	}

	// GetNowTimeSeq：未初始化（timeUnit==0）返回缓存值，初始化后返回实时计算值
	prevUnit := getTimeUnit()
	prevNow := nowTimeSeq.Load()
	t.Cleanup(func() {
		setTimeUnit(prevUnit)
		nowTimeSeq.Store(prevNow)
	})
	setTimeUnit(0)
	nowTimeSeq.Store(12345)
	if got := GetNowTimeSeq(ctx); got != 12345 {
		t.Fatalf("GetNowTimeSeq uninitialized = %d, want 12345", got)
	}

	conf := newTestConfig()
	sdb := &stubDb{worker: &model.RaindropWorker{Id: 3, Version: 1, DelFlag: 2}}
	initCtx := initTestWorker(t, conf, sdb)
	if got := GetNowTimeSeq(initCtx); got <= 0 {
		t.Fatalf("GetNowTimeSeq initialized should be positive, got %d", got)
	}
}

func TestActivateWorkerPaths(t *testing.T) {
	ctx := context.WithValue(context.Background(), consts.ProjectName, consts.SkipHeartbeat)
	prevDb := db.Db
	t.Cleanup(func() { db.Db = prevDb })

	// 1. GetWorkerId 在 currentWorker == nil 时安全返回 0
	prevWorker := currentWorker.Load()
	currentWorker.Store(nil)
	if got := GetWorkerId(ctx); got != 0 {
		t.Fatalf("expected GetWorkerId=0 when nil, got %d", got)
	}
	currentWorker.Store(prevWorker)

	// 2. PriorityEqualCodeWorkId=true 且成功复用历史 worker
	conf := newTestConfig()
	conf.PriorityEqualCodeWorkId = true
	sdb := &stubDb{
		getBeforeFn: func(_ context.Context, code string) (*model.RaindropWorker, error) {
			return &model.RaindropWorker{Id: 13, Code: code, Version: 5, DelFlag: 2}, nil
		},
	}
	db.Db = sdb
	if err := Init(ctx, conf); err != nil {
		t.Fatalf("Init with before worker reuse failed: %v", err)
	}
	if got := GetWorkerId(ctx); got != 13 {
		t.Fatalf("expected reused workerId=13, got %d", got)
	}

	// 3. PriorityEqualCodeWorkId=true 历史复用 CAS 失败，回退空闲列表并跳过首个被抢槽位，抢到第 2 个
	var attempts int
	sdb = &stubDb{
		getBeforeFn: func(_ context.Context, code string) (*model.RaindropWorker, error) {
			return &model.RaindropWorker{Id: 13, Code: code, Version: 5, DelFlag: 2}, nil
		},
		queryFreeFn: func(_ context.Context, _ time.Time) ([]model.RaindropWorker, error) {
			return []model.RaindropWorker{
				{Id: 1, Version: 1, DelFlag: 2},
				{Id: 2, Version: 1, DelFlag: 2},
			}, nil
		},
		activateFn: func(_ context.Context, id int64, code string, unit int, ver int64) (*model.RaindropWorker, error) {
			attempts++
			if id == 13 || id == 1 {
				return nil, nil // 模拟 CAS 失配
			}
			now := time.Now()
			return &model.RaindropWorker{Id: id, Code: code, TimeUnit: consts.TimeUnit(unit), HeartbeatTime: now, UpdateTime: now, Version: ver + 1, DelFlag: 2}, nil
		},
	}
	db.Db = sdb
	if err := Init(ctx, conf); err != nil {
		t.Fatalf("Init fallback to 2nd free worker failed: %v", err)
	}
	if got := GetWorkerId(ctx); got != 2 || attempts != 3 {
		t.Fatalf("expected workerId=2 after 3 attempts, got id=%d attempts=%d", got, attempts)
	}

	// 4. 分钟/小时/天时间粒度对应的空闲阈值窗口检查
	unitCases := []struct {
		unit       consts.TimeUnit
		tsLen      int
		extraDelay time.Duration
	}{
		{consts.TimeUnitMinute, 26, time.Minute},
		{consts.TimeUnitHour, 20, time.Hour},
		{consts.TimeUnitDay, 16, 24 * time.Hour},
	}
	for _, uc := range unitCases {
		c := newTestConfig()
		c.TimeUnit = uc.unit
		c.TimeStampLength = uc.tsLen
		var captured time.Time
		db.Db = &stubDb{
			queryFreeFn: func(_ context.Context, hb time.Time) ([]model.RaindropWorker, error) {
				captured = hb
				return []model.RaindropWorker{{Id: 4, Version: 1, DelFlag: 2}}, nil
			},
		}
		before := time.Now()
		if err := Init(ctx, c); err != nil {
			t.Fatalf("Init unit=%d failed: %v", uc.unit, err)
		}
		expectedOffset := time.Duration(consts.HeartbeatTimeInterval*4)*time.Second + uc.extraDelay
		diff := before.Sub(captured)
		if diff < expectedOffset-2*time.Second || diff > expectedOffset+2*time.Second {
			t.Fatalf("unit=%d unexpected heartbeatMaxTime offset: %v, want ~%v", uc.unit, diff, expectedOffset)
		}
	}

	// 5. QueryFreeWorkers 报错、空列表与全部 CAS 失配
	queryErr := errors.New("query free failed")
	db.Db = &stubDb{
		queryFreeFn: func(_ context.Context, _ time.Time) ([]model.RaindropWorker, error) {
			return nil, queryErr
		},
	}
	if err := Init(ctx, newTestConfig()); !errors.Is(err, queryErr) {
		t.Fatalf("expected queryErr, got %v", err)
	}

	db.Db = &stubDb{
		queryFreeFn: func(_ context.Context, _ time.Time) ([]model.RaindropWorker, error) {
			return nil, nil
		},
	}
	if err := Init(ctx, newTestConfig()); !errors.Is(err, consts.ErrMsgWorkersNotAvailable) {
		t.Fatalf("expected ErrMsgWorkersNotAvailable for empty list, got %v", err)
	}

	db.Db = &stubDb{
		queryFreeFn: func(_ context.Context, _ time.Time) ([]model.RaindropWorker, error) {
			return []model.RaindropWorker{{Id: 1, Version: 1}}, nil
		},
		activateFn: func(_ context.Context, _ int64, _ string, _ int, _ int64) (*model.RaindropWorker, error) {
			return nil, nil
		},
	}
	if err := Init(ctx, newTestConfig()); !errors.Is(err, consts.ErrMsgWorkersNotAvailable) {
		t.Fatalf("expected ErrMsgWorkersNotAvailable when all CAS miss, got %v", err)
	}
}

func TestWaitNextTimeSeqMinuteSecondAndDebugBranches(t *testing.T) {
	// 1. 分钟粒度：序列耗尽不等待直接返回 ErrMsgIdSeqReachesMaxValueError
	// seqLength = 63 - 50 - 10 - 1 - 1 = 1 => maxIdSeq = 1
	minConf := newTestConfig()
	minConf.TimeUnit = consts.TimeUnitMinute
	minConf.TimeStampLength = 50
	minConf.WorkIdLength = 10
	minConf.ServiceMinWorkId = 1
	minConf.ServiceMaxWorkId = 1023
	minConf.EndBitsLength = 1
	minConf.EndBitsValue = 0

	var fakeNowMilli atomic.Int64
	baseMilli := time.Date(2026, 6, 1, 0, 10, 0, 0, time.UTC).UnixMilli()
	fakeNowMilli.Store(baseMilli)
	prevClock := nowUnixMilli
	nowUnixMilli = func() int64 { return fakeNowMilli.Load() }
	t.Cleanup(func() { nowUnixMilli = prevClock })

	sdb := &stubDb{worker: &model.RaindropWorker{Id: 5, Version: 1, DelFlag: 2}}
	ctx := initTestWorker(t, minConf, sdb)

	for i := 0; i < 2; i++ {
		if _, err := NewId(ctx); err != nil {
			t.Fatalf("minute NewId #%d failed: %v", i, err)
		}
		if _, err := NewIdByCode(ctx, "biz"); err != nil {
			t.Fatalf("minute NewIdByCode #%d failed: %v", i, err)
		}
	}
	if _, err := NewId(ctx); !errors.Is(err, consts.ErrMsgIdSeqReachesMaxValueError) {
		t.Fatalf("minute NewId overflow should return ErrMsgIdSeqReachesMaxValueError, got %v", err)
	}
	if _, err := NewIdByCode(ctx, "biz"); !errors.Is(err, consts.ErrMsgIdSeqReachesMaxValueError) {
		t.Fatalf("minute NewIdByCode overflow should return ErrMsgIdSeqReachesMaxValueError, got %v", err)
	}

	// 2. 秒粒度 + Debug 日志：耗尽等待并在时钟前进 1 秒后继续产出（同时覆盖 NewId 与 NewIdByCode）
	secConf := newTestConfig()
	secConf.Logger = logger.New(discardWriter{}, logger.Debug, false)
	secConf.TimeUnit = consts.TimeUnitSecond
	secConf.TimeStampLength = 51
	secConf.WorkIdLength = 10
	secConf.ServiceMinWorkId = 1
	secConf.ServiceMaxWorkId = 1023
	secConf.EndBitsLength = 0
	secConf.EndBitsValue = 0

	ctx = initTestWorker(t, secConf, sdb)
	for i := 0; i < 2; i++ {
		if _, err := NewId(ctx); err != nil {
			t.Fatalf("sec NewId #%d failed: %v", i, err)
		}
		if _, err := NewIdByCode(ctx, "sec_biz"); err != nil {
			t.Fatalf("sec NewIdByCode #%d failed: %v", i, err)
		}
	}

	// 触发 NewId 秒级等待并推进 1 秒
	go func() {
		time.Sleep(15 * time.Millisecond)
		fakeNowMilli.Add(1000)
	}()
	if _, err := NewId(ctx); err != nil {
		t.Fatalf("sec NewId overflow wait failed: %v", err)
	}

	// 触发 NewIdByCode 秒级等待并推进 1 秒（当前时间已前进 1 秒，先填满 2 个再触发第 3 个等待）
	for i := 0; i < 2; i++ {
		if _, err := NewIdByCode(ctx, "sec_biz"); err != nil {
			t.Fatalf("sec NewIdByCode refill #%d failed: %v", i, err)
		}
	}
	go func() {
		time.Sleep(15 * time.Millisecond)
		fakeNowMilli.Add(1000)
	}()
	if _, err := NewIdByCode(ctx, "sec_biz"); err != nil {
		t.Fatalf("sec NewIdByCode overflow wait failed: %v", err)
	}

	// 3. 等待期间租约失活应立即退出返回 ErrMsgWorkerLeaseLost
	for i := 0; i < 2; i++ {
		if _, err := NewId(ctx); err != nil {
			t.Fatalf("refill NewId #%d failed: %v", i, err)
		}
	}
	go func() {
		time.Sleep(15 * time.Millisecond)
		workerLeaseValid.Store(false)
	}()
	if _, err := NewId(ctx); !errors.Is(err, consts.ErrMsgWorkerLeaseLost) {
		t.Fatalf("expected ErrMsgWorkerLeaseLost when lease lost during wait, got %v", err)
	}
}

func TestHeartbeatEdgeBranches(t *testing.T) {
	conf := newTestConfig()
	conf.Logger = logger.New(discardWriter{}, logger.Debug, false)

	// 1. currentWorker == nil 时返回 ErrMsgWorkerLeaseLost
	sdb := &stubDb{worker: &model.RaindropWorker{Id: 6, Version: 1, DelFlag: 2}}
	ctx := initTestWorker(t, conf, sdb)
	currentWorker.Store(nil)
	if err := heartbeat(ctx); !errors.Is(err, consts.ErrMsgWorkerLeaseLost) {
		t.Fatalf("expected ErrMsgWorkerLeaseLost when currentWorker is nil, got %v", err)
	}

	// 2. HeartbeatWorker 返回 (nil, nil) 时熔断租约
	sdb.heartbeatFn = func(_ context.Context, _ *model.RaindropWorker) (*model.RaindropWorker, error) {
		return nil, nil
	}
	ctx = initTestWorker(t, conf, sdb)
	if err := heartbeat(ctx); !errors.Is(err, consts.ErrMsgWorkerLeaseLost) {
		t.Fatalf("expected ErrMsgWorkerLeaseLost when HeartbeatWorker returns nil, got %v", err)
	}
	if workerLeaseValid.Load() {
		t.Fatal("expected workerLeaseValid=false after nil heartbeat response")
	}

	// 3. Debug 级别 + UpdateTime 与 HeartbeatTime 偏差超 30s + 正常续期 deadline
	now := time.Now()
	sdb.heartbeatFn = func(_ context.Context, w *model.RaindropWorker) (*model.RaindropWorker, error) {
		next := *w
		next.Version++
		next.HeartbeatTime = now
		next.UpdateTime = now.Add(time.Duration(consts.HeartbeatTimeInterval+10) * time.Second)
		return &next, nil
	}
	ctx = initTestWorker(t, conf, sdb)
	setLeaseDeadline(time.Minute)
	if err := heartbeat(ctx); err != nil {
		t.Fatalf("expected heartbeat to succeed despite time-drift warning, got %v", err)
	}

	// 4. 瞬时 DB 错误期间超过 deadline 应自动置租约失活
	transientErr := errors.New("slow db timeout")
	sdb.heartbeatFn = func(_ context.Context, _ *model.RaindropWorker) (*model.RaindropWorker, error) {
		// 模拟请求耗时后超过了 deadline
		past := time.Now().Add(-time.Second)
		workerLeaseDeadline.Store(&past)
		return nil, transientErr
	}
	setLeaseDeadline(time.Minute)
	if err := heartbeat(ctx); !errors.Is(err, transientErr) {
		t.Fatalf("expected transientErr, got %v", err)
	}
	if workerLeaseValid.Load() {
		t.Fatal("expected workerLeaseValid=false when transient error finishes past deadline")
	}

	// 5. 心跳返回成功期间外部已将租约置失活：应先同步最新 Version 到 currentWorker（供并发 Close 释放），再返回 ErrMsgWorkerLeaseLost
	sdb.heartbeatFn = func(_ context.Context, w *model.RaindropWorker) (*model.RaindropWorker, error) {
		workerLeaseValid.Store(false)
		next := *w
		next.Version++
		next.HeartbeatTime = time.Now()
		next.UpdateTime = next.HeartbeatTime
		return &next, nil
	}
	ctx = initTestWorker(t, conf, sdb)
	beforeVer := currentWorker.Load().Version
	if err := heartbeat(ctx); !errors.Is(err, consts.ErrMsgWorkerLeaseLost) {
		t.Fatalf("expected ErrMsgWorkerLeaseLost when lease invalidated mid-heartbeat, got %v", err)
	}
	if got := currentWorker.Load(); got == nil || got.Version != beforeVer+1 {
		t.Fatalf("expected currentWorker synced to latest version=%d for concurrent Close, got %+v", beforeVer+1, got)
	}
}

func TestNewIdAndByCodeTimeStampOutOfRangeProtection(t *testing.T) {
	// 秒粒度，TimeStampLength=31 => maxTimeStamp = (1<<31)-1 = 2147483647
	// seqLength = 63 - 31 - 4 - 1 - 1 = 26, timeBackShift = 27, timeStampShift = 32
	conf := newTestConfig()
	startTimeDate := time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC)
	conf.StartTimeStamp = startTimeDate

	var fakeNowMilli atomic.Int64
	baseMilli := startTimeDate.Add(10 * time.Second).UnixMilli()
	fakeNowMilli.Store(baseMilli)
	prevClock := nowUnixMilli
	nowUnixMilli = func() int64 { return fakeNowMilli.Load() }
	t.Cleanup(func() { nowUnixMilli = prevClock })

	sdb := &stubDb{worker: &model.RaindropWorker{Id: 7, Version: 1, DelFlag: 2}}
	ctx := initTestWorker(t, conf, sdb)

	const timeBackShift = 27
	const timeStampShift = 32
	maxTS := (int64(1) << conf.TimeStampLength) - 1

	// 正常发号建立初始状态
	id0, err := NewId(ctx)
	if err != nil || id0 <= 0 {
		t.Fatalf("initial NewId failed: id=%d err=%v", id0, err)
	}
	codeId0, err := NewIdByCode(ctx, "order")
	if err != nil || codeId0 <= 0 {
		t.Fatalf("initial NewIdByCode failed: id=%d err=%v", codeId0, err)
	}

	// 1. 回拨早于 StartTimeStamp（delta = -1）：必须返回 ErrMsgTimeStampOutOfRangeError，不得产出负数且不得污染回拨位
	fakeNowMilli.Store(startTimeDate.Add(-1 * time.Second).UnixMilli())
	if id, err := NewId(ctx); !errors.Is(err, consts.ErrMsgTimeStampOutOfRangeError) || id != 0 {
		t.Fatalf("NewId before StartTimeStamp = (%d, %v), want (0, ErrMsgTimeStampOutOfRangeError)", id, err)
	}
	if id, err := NewIdByCode(ctx, "order"); !errors.Is(err, consts.ErrMsgTimeStampOutOfRangeError) || id != 0 {
		t.Fatalf("NewIdByCode before StartTimeStamp = (%d, %v), want (0, ErrMsgTimeStampOutOfRangeError)", id, err)
	}

	// 恢复正常前进时间戳：验证此前非法回拨未污染 timeBackBit（仍应为 0）
	fakeNowMilli.Store(baseMilli + 1000)
	recoveredId, err := NewId(ctx)
	if err != nil || recoveredId <= 0 {
		t.Fatalf("NewId after recovery failed: id=%d err=%v", recoveredId, err)
	}
	if got := (recoveredId >> timeBackShift) & 1; got != 0 {
		t.Fatalf("global timeBackBit polluted by rejected out-of-range backward: got %d, want 0", got)
	}
	recoveredCodeId, err := NewIdByCode(ctx, "order")
	if err != nil || recoveredCodeId <= 0 {
		t.Fatalf("NewIdByCode after recovery failed: id=%d err=%v", recoveredCodeId, err)
	}
	if got := (recoveredCodeId >> timeBackShift) & 1; got != 0 {
		t.Fatalf("code timeBackBit polluted by rejected out-of-range backward: got %d, want 0", got)
	}

	// 2. 边界最大值 delta == maxTimeStamp：必须允许且生成正整数，时间戳位严格等于 maxTS
	fakeNowMilli.Store((startTimeDate.Unix() + maxTS) * 1000)
	maxId, err := NewId(ctx)
	if err != nil || maxId <= 0 {
		t.Fatalf("NewId at exact maxTimeStamp failed: id=%d err=%v", maxId, err)
	}
	if gotTS := maxId >> timeStampShift; gotTS != maxTS {
		t.Fatalf("NewId timestamp bits = %d, want %d", gotTS, maxTS)
	}
	maxCodeId, err := NewIdByCode(ctx, "order")
	if err != nil || maxCodeId <= 0 {
		t.Fatalf("NewIdByCode at exact maxTimeStamp failed: id=%d err=%v", maxCodeId, err)
	}
	if gotTS := maxCodeId >> timeStampShift; gotTS != maxTS {
		t.Fatalf("NewIdByCode timestamp bits = %d, want %d", gotTS, maxTS)
	}

	// 3. 超过位宽上限 delta == maxTimeStamp + 1：必须返回 ErrMsgTimeStampOutOfRangeError，不得溢出变负数
	fakeNowMilli.Store((startTimeDate.Unix() + maxTS + 1) * 1000)
	if id, err := NewId(ctx); !errors.Is(err, consts.ErrMsgTimeStampOutOfRangeError) || id != 0 {
		t.Fatalf("NewId at maxTimeStamp+1 = (%d, %v), want (0, ErrMsgTimeStampOutOfRangeError)", id, err)
	}
	if id, err := NewIdByCode(ctx, "order"); !errors.Is(err, consts.ErrMsgTimeStampOutOfRangeError) || id != 0 {
		t.Fatalf("NewIdByCode at maxTimeStamp+1 = (%d, %v), want (0, ErrMsgTimeStampOutOfRangeError)", id, err)
	}
}

func TestNewIdAndByCodeOverflowWaitCrossingMaxTimeStamp(t *testing.T) {
	// seqLength = 1 => maxIdSeq = 1，每毫秒最多 2 个 ID
	conf := newTestConfig()
	conf.TimeUnit = consts.TimeUnitMillisecond
	conf.TimeStampLength = 51
	conf.WorkIdLength = 10
	conf.ServiceMinWorkId = 1
	conf.ServiceMaxWorkId = 1023
	conf.EndBitsLength = 0
	conf.EndBitsValue = 0
	startDate := time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC)
	conf.StartTimeStamp = startDate

	maxTS := (int64(1) << conf.TimeStampLength) - 1
	maxMilli := startDate.UnixMilli() + maxTS

	var fakeNowMilli atomic.Int64
	fakeNowMilli.Store(maxMilli)
	prevClock := nowUnixMilli
	nowUnixMilli = func() int64 { return fakeNowMilli.Load() }
	t.Cleanup(func() { nowUnixMilli = prevClock })

	sdb := &stubDb{worker: &model.RaindropWorker{Id: 8, Version: 1, DelFlag: 2}}
	ctx := initTestWorker(t, conf, sdb)

	// 在最后一毫秒内填满 seq=0, 1
	for i := 0; i < 2; i++ {
		if id, err := NewId(ctx); err != nil || id <= 0 {
			t.Fatalf("NewId #%d at maxMilli failed: id=%d err=%v", i, id, err)
		}
		if id, err := NewIdByCode(ctx, "edge"); err != nil || id <= 0 {
			t.Fatalf("NewIdByCode #%d at maxMilli failed: id=%d err=%v", i, id, err)
		}
	}

	// 等待下一毫秒时推进到 maxMilli+1（超出 51 bit），NewId 与 NewIdByCode 均应报错拒绝溢出
	go func() {
		time.Sleep(5 * time.Millisecond)
		fakeNowMilli.Store(maxMilli + 1)
	}()
	if id, err := NewId(ctx); !errors.Is(err, consts.ErrMsgTimeStampOutOfRangeError) || id != 0 {
		t.Fatalf("NewId crossing maxTimeStamp after wait = (%d, %v), want (0, ErrMsgTimeStampOutOfRangeError)", id, err)
	}

	fakeNowMilli.Store(maxMilli)
	go func() {
		time.Sleep(5 * time.Millisecond)
		fakeNowMilli.Store(maxMilli + 1)
	}()
	if id, err := NewIdByCode(ctx, "edge"); !errors.Is(err, consts.ErrMsgTimeStampOutOfRangeError) || id != 0 {
		t.Fatalf("NewIdByCode crossing maxTimeStamp after wait = (%d, %v), want (0, ErrMsgTimeStampOutOfRangeError)", id, err)
	}
}

func TestActivateWorkerPriorityEqualCodeRespectsLeaseWindow(t *testing.T) {
	ctx := context.WithValue(context.Background(), consts.ProjectName, consts.SkipHeartbeat)
	prevDb := db.Db
	t.Cleanup(func() { db.Db = prevDb })

	conf := newTestConfig()
	conf.PriorityEqualCodeWorkId = true

	// 场景 1：历史同 code 槽位 10 秒前刚有心跳（仍在 120s 活跃保护窗口内），严禁强抢，必须安全回退到空闲槽位 2
	var activatedIds []int64
	db.Db = &stubDb{
		getBeforeFn: func(_ context.Context, code string) (*model.RaindropWorker, error) {
			return &model.RaindropWorker{
				Id:            13,
				Code:          code,
				HeartbeatTime: time.Now().Add(-10 * time.Second),
				Version:       5,
				DelFlag:       2,
			}, nil
		},
		queryFreeFn: func(_ context.Context, _ time.Time) ([]model.RaindropWorker, error) {
			return []model.RaindropWorker{
				{Id: 2, HeartbeatTime: time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC), Version: 1, DelFlag: 2},
			}, nil
		},
		activateFn: func(_ context.Context, id int64, code string, unit int, ver int64) (*model.RaindropWorker, error) {
			activatedIds = append(activatedIds, id)
			now := time.Now()
			return &model.RaindropWorker{
				Id: id, Code: code, TimeUnit: consts.TimeUnit(unit),
				HeartbeatTime: now, UpdateTime: now, Version: ver + 1, DelFlag: 2,
			}, nil
		},
	}

	if err := Init(ctx, conf); err != nil {
		t.Fatalf("Init should fall back to free worker instead of hijacking active worker, got err: %v", err)
	}
	if got := GetWorkerId(ctx); got != 2 {
		t.Fatalf("must NOT hijack active worker 13 (heartbeat 10s ago); expected fallback workerId=2, got %d (activated=%v)", got, activatedIds)
	}

	// 场景 2：历史同 code 槽位心跳已超过 120s 安全窗口（或已由 Close 主动释放至 2023-01-01），允许优先复用 13
	activatedIds = nil
	db.Db = &stubDb{
		getBeforeFn: func(_ context.Context, code string) (*model.RaindropWorker, error) {
			return &model.RaindropWorker{
				Id:            13,
				Code:          code,
				HeartbeatTime: time.Now().Add(-time.Duration(consts.HeartbeatTimeInterval*5) * time.Second),
				Version:       5,
				DelFlag:       2,
			}, nil
		},
		queryFreeFn: func(_ context.Context, _ time.Time) ([]model.RaindropWorker, error) {
			return []model.RaindropWorker{
				{Id: 2, HeartbeatTime: time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC), Version: 1, DelFlag: 2},
			}, nil
		},
		activateFn: func(_ context.Context, id int64, code string, unit int, ver int64) (*model.RaindropWorker, error) {
			activatedIds = append(activatedIds, id)
			now := time.Now()
			return &model.RaindropWorker{
				Id: id, Code: code, TimeUnit: consts.TimeUnit(unit),
				HeartbeatTime: now, UpdateTime: now, Version: ver + 1, DelFlag: 2,
			}, nil
		},
	}

	if err := Init(ctx, conf); err != nil {
		t.Fatalf("Init should reuse expired before worker 13, got err: %v", err)
	}
	if got := GetWorkerId(ctx); got != 13 {
		t.Fatalf("expected expired before workerId=13 reused, got %d (activated=%v)", got, activatedIds)
	}
}

func TestActivateWorkerRetryOnNoAvailableWorkers(t *testing.T) {
	prevDb := db.Db
	t.Cleanup(func() { db.Db = prevDb })
	baseCtx := context.WithValue(context.Background(), consts.ProjectName, consts.SkipHeartbeat)

	// 1. 配置 WorkerActivateTimeout + 短重试间隔：前 2 次无槽位，第 3 次成功抢到 worker 9
	var calls atomic.Int32
	db.Db = &stubDb{
		queryFreeFn: func(_ context.Context, _ time.Time) ([]model.RaindropWorker, error) {
			if calls.Add(1) < 3 {
				return nil, nil
			}
			return []model.RaindropWorker{{Id: 9, Version: 1, DelFlag: 2}}, nil
		},
	}
	conf := newTestConfig()
	conf.WorkerActivateTimeout = 200 * time.Millisecond
	conf.WorkerActivateRetryInterval = 5 * time.Millisecond
	if err := Init(baseCtx, conf); err != nil {
		t.Fatalf("expected Init to succeed on 3rd retry, got %v", err)
	}
	if got := GetWorkerId(baseCtx); got != 9 || calls.Load() != 3 {
		t.Fatalf("expected workerId=9 after 3 attempts, got id=%d calls=%d", got, calls.Load())
	}

	// 2. WorkerActivateTimeout 超时仍无槽位，返回 ErrMsgWorkersNotAvailable
	db.Db = &stubDb{
		queryFreeFn: func(_ context.Context, _ time.Time) ([]model.RaindropWorker, error) {
			return nil, nil
		},
	}
	conf.WorkerActivateTimeout = 20 * time.Millisecond
	conf.WorkerActivateRetryInterval = 5 * time.Millisecond
	if err := Init(baseCtx, conf); !errors.Is(err, consts.ErrMsgWorkersNotAvailable) {
		t.Fatalf("expected ErrMsgWorkersNotAvailable after WorkerActivateTimeout, got %v", err)
	}

	// 3. 未配 WorkerActivateTimeout，但调用方传入带 deadline 的 ctx：支持重试并在 ctx 超时时返回 context.DeadlineExceeded
	confNoTimeout := newTestConfig()
	confNoTimeout.WorkerActivateRetryInterval = 5 * time.Millisecond
	timeoutCtx, cancel := context.WithTimeout(baseCtx, 20*time.Millisecond)
	defer cancel()
	if err := Init(timeoutCtx, confNoTimeout); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded when caller ctx expires, got %v", err)
	}

	// 4. 遇到真实 DB 错误不重试，立即透传错误
	dbErr := errors.New("db connection refused")
	var errCalls atomic.Int32
	db.Db = &stubDb{
		queryFreeFn: func(_ context.Context, _ time.Time) ([]model.RaindropWorker, error) {
			errCalls.Add(1)
			return nil, dbErr
		},
	}
	conf.WorkerActivateTimeout = 200 * time.Millisecond
	if err := Init(baseCtx, conf); !errors.Is(err, dbErr) || errCalls.Load() != 1 {
		t.Fatalf("expected immediate dbErr on 1st attempt, got err=%v calls=%d", err, errCalls.Load())
	}
}

func TestWorkerCloseGracefulReleaseAndReuse(t *testing.T) {
	prevDb := db.Db
	t.Cleanup(func() { db.Db = prevDb })

	// 1. 毫秒模式：Init（带后台心跳）-> Close 停发号、停心跳、跨毫秒后调用 ReleaseWorker，且二次 Close 幂等
	var releasedWorkers []*model.RaindropWorker
	var mu sync.Mutex
	stored := &model.RaindropWorker{
		Id:            11,
		HeartbeatTime: time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC),
		Version:       1,
		DelFlag:       2,
	}
	sdb := &stubDb{
		getBeforeFn: func(_ context.Context, code string) (*model.RaindropWorker, error) {
			mu.Lock()
			defer mu.Unlock()
			if stored.Code == code {
				cp := *stored
				return &cp, nil
			}
			return nil, nil
		},
		queryFreeFn: func(_ context.Context, hb time.Time) ([]model.RaindropWorker, error) {
			mu.Lock()
			defer mu.Unlock()
			if stored.HeartbeatTime.Before(hb) {
				return []model.RaindropWorker{*stored}, nil
			}
			return nil, nil
		},
		activateFn: func(_ context.Context, id int64, code string, unit int, ver int64) (*model.RaindropWorker, error) {
			mu.Lock()
			defer mu.Unlock()
			now := time.Now()
			stored = &model.RaindropWorker{
				Id: id, Code: code, TimeUnit: consts.TimeUnit(unit),
				HeartbeatTime: now, CreateTime: now, UpdateTime: now,
				Version: ver + 1, DelFlag: 2,
			}
			cp := *stored
			return &cp, nil
		},
		releaseFn: func(_ context.Context, w *model.RaindropWorker) error {
			mu.Lock()
			defer mu.Unlock()
			cp := *w
			releasedWorkers = append(releasedWorkers, &cp)
			stored.Version++
			stored.HeartbeatTime = time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC)
			return nil
		},
	}
	db.Db = sdb

	msConf := newTestConfig()
	msConf.TimeUnit = consts.TimeUnitMillisecond
	msConf.TimeStampLength = 44
	msConf.PriorityEqualCodeWorkId = true

	if err := Init(context.Background(), msConf); err != nil {
		t.Fatalf("ms Init failed: %v", err)
	}
	if _, err := NewId(context.Background()); err != nil {
		t.Fatalf("NewId before Close failed: %v", err)
	}

	if err := Close(context.Background()); err != nil {
		t.Fatalf("ms Close failed: %v", err)
	}
	// Close 后立即停止发号
	if _, err := NewId(context.Background()); !errors.Is(err, consts.ErrMsgWorkerLeaseLost) {
		t.Fatalf("expected ErrMsgWorkerLeaseLost after Close, got %v", err)
	}
	if _, err := NewIdByCode(context.Background(), "order"); !errors.Is(err, consts.ErrMsgWorkerLeaseLost) {
		t.Fatalf("expected ErrMsgWorkerLeaseLost for NewIdByCode after Close, got %v", err)
	}
	// 幂等重复 Close（含 nil ctx）不得再次调 ReleaseWorker
	if err := Close(nil); err != nil {
		t.Fatalf("second Close(nil) should be idempotent, got %v", err)
	}
	if len(releasedWorkers) != 1 || releasedWorkers[0].Id != 11 || releasedWorkers[0].Version != 2 {
		t.Fatalf("expected single ReleaseWorker(id=11, ver=2), got %+v", releasedWorkers)
	}

	// 优雅释放后立刻重新 Init（PriorityEqualCodeWorkId=true），应零冷却安全复用原 workerId=11
	if err := Init(context.WithValue(context.Background(), consts.ProjectName, consts.SkipHeartbeat), msConf); err != nil {
		t.Fatalf("re-Init immediately after Close failed: %v", err)
	}
	if got := GetWorkerId(context.Background()); got != 11 {
		t.Fatalf("expected immediate safe reuse of workerId=11 after graceful Close, got %d", got)
	}
	// 释放槽位以便后续子场景继续使用同一个 stubDb
	if err := Close(context.Background()); err != nil {
		t.Fatalf("cleanup Close failed: %v", err)
	}

	// 2. 秒级粒度：用可控时钟验证跨秒释放，以及 ctx 取消时不提前释放
	var fakeNowMilli atomic.Int64
	baseMilli := time.Date(2026, 6, 1, 0, 0, 10, 0, time.UTC).UnixMilli()
	fakeNowMilli.Store(baseMilli)
	prevClock := nowUnixMilli
	nowUnixMilli = func() int64 { return fakeNowMilli.Load() }
	t.Cleanup(func() { nowUnixMilli = prevClock })

	secConf := newTestConfig()
	releasedWorkers = nil
	initTestWorker(t, secConf, sdb)
	go func() {
		time.Sleep(15 * time.Millisecond)
		fakeNowMilli.Add(1000)
	}()
	if err := Close(context.Background()); err != nil {
		t.Fatalf("sec Close failed: %v", err)
	}
	if len(releasedWorkers) != 1 {
		t.Fatalf("expected sec Close to release worker after crossing second boundary, got %d", len(releasedWorkers))
	}

	// ctx 提前取消时不得提前释放槽位
	releasedWorkers = nil
	initTestWorker(t, secConf, sdb)
	cancelCtx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
	defer cancel()
	if err := Close(cancelCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded when Close ctx expires before crossing slice, got %v", err)
	}
	if len(releasedWorkers) != 0 {
		t.Fatalf("must NOT release worker when Close canceled before crossing time slice, got %d", len(releasedWorkers))
	}

	// 3. 分钟等粗粒度：Close 停止发号但不提前释放 DB 槽位（防止同分钟内撞号）
	mu.Lock()
	stored.HeartbeatTime = time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC)
	mu.Unlock()
	minConf := newTestConfig()
	minConf.TimeUnit = consts.TimeUnitMinute
	minConf.TimeStampLength = 26
	releasedWorkers = nil
	initTestWorker(t, minConf, sdb)
	if err := Close(context.Background()); err != nil {
		t.Fatalf("minute Close failed: %v", err)
	}
	if len(releasedWorkers) != 0 {
		t.Fatalf("coarse timeUnit Close must not prematurely release worker, got %d", len(releasedWorkers))
	}
}

func TestInitWithNonStringProjectNameContextValueDoesNotPanic(t *testing.T) {
	prevDb := db.Db
	db.Db = &stubDb{worker: &model.RaindropWorker{Id: 14, Version: 1, DelFlag: 2}}
	t.Cleanup(func() {
		stopBackgroundTasks()
		db.Db = prevDb
	})

	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), consts.ProjectName, 12345))
	defer cancel()

	conf := newTestConfig()
	if err := Init(ctx, conf); err != nil {
		t.Fatalf("Init with non-string context value failed: %v", err)
	}
	if got := GetWorkerId(ctx); got != 14 {
		t.Fatalf("expected workerId=14, got %d", got)
	}
}

func TestInitWithShortTimeoutContextKeepsHeartbeatAlive(t *testing.T) {
	prevDb := db.Db
	prevInterval := heartbeatInterval
	heartbeatInterval = 10 * time.Millisecond
	t.Cleanup(func() {
		_ = Close(context.Background())
		heartbeatInterval = prevInterval
		db.Db = prevDb
	})

	var hbCount atomic.Int32
	db.Db = &stubDb{
		worker: &model.RaindropWorker{Id: 15, Version: 1, DelFlag: 2},
		heartbeatFn: func(_ context.Context, w *model.RaindropWorker) (*model.RaindropWorker, error) {
			hbCount.Add(1)
			now := time.Now()
			next := *w
			next.Version++
			next.HeartbeatTime = now
			next.UpdateTime = now
			return &next, nil
		},
	}

	// 模拟常见启动模式：传入带超时的 initCtx，Init 返回后立刻 defer cancel()
	initCtx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	conf := newTestConfig()
	if err := Init(initCtx, conf); err != nil {
		cancel()
		t.Fatalf("Init failed: %v", err)
	}
	cancel()

	// 通过确定性心跳执行计数验证：initCtx 取消后后台心跳协程仍持续运行并正常续期
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if hbCount.Load() >= 2 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("background heartbeat did not stay alive after initCtx canceled: hbCount=%d", hbCount.Load())
}

func TestActivateWorkerFiltersByServiceWorkIdRange(t *testing.T) {
	ctx := context.WithValue(context.Background(), consts.ProjectName, consts.SkipHeartbeat)
	prevDb := db.Db
	t.Cleanup(func() { db.Db = prevDb })

	conf := newTestConfig()
	conf.ServiceMinWorkId = 10
	conf.ServiceMaxWorkId = 15
	conf.PriorityEqualCodeWorkId = true

	// 历史同 code 记录 id=2 不在当前 [10, 15] 区间内，且空闲列表前两项 1、2 也在区间外，必须跳过并只抢占区间内的 11
	db.Db = &stubDb{
		getBeforeFn: func(_ context.Context, code string) (*model.RaindropWorker, error) {
			return &model.RaindropWorker{
				Id:            2,
				Code:          code,
				HeartbeatTime: time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC),
				Version:       1,
				DelFlag:       2,
			}, nil
		},
		queryFreeFn: func(_ context.Context, _ time.Time) ([]model.RaindropWorker, error) {
			return []model.RaindropWorker{
				{Id: 1, Version: 1, DelFlag: 2},
				{Id: 2, Version: 1, DelFlag: 2},
				{Id: 11, Version: 1, DelFlag: 2},
			}, nil
		},
	}

	if err := Init(ctx, conf); err != nil {
		t.Fatalf("Init should pick in-range worker 11, got err: %v", err)
	}
	if got := GetWorkerId(ctx); got != 11 {
		t.Fatalf("expected workerId=11 within [10,15], got out-of-range workerId=%d", got)
	}

	// 空闲列表全部不在 [10, 15] 区间内时必须返回 ErrMsgWorkersNotAvailable
	db.Db = &stubDb{
		queryFreeFn: func(_ context.Context, _ time.Time) ([]model.RaindropWorker, error) {
			return []model.RaindropWorker{
				{Id: 1, Version: 1, DelFlag: 2},
				{Id: 9, Version: 1, DelFlag: 2},
			}, nil
		},
	}
	if err := Init(ctx, conf); !errors.Is(err, consts.ErrMsgWorkersNotAvailable) {
		t.Fatalf("expected ErrMsgWorkersNotAvailable when all free workers are out of range, got %v", err)
	}
}

func TestCloseWaitsForInFlightHeartbeatAndUsesLatestVersion(t *testing.T) {
	prevDb := db.Db
	prevInterval := heartbeatInterval
	heartbeatInterval = 5 * time.Millisecond
	t.Cleanup(func() {
		_ = Close(context.Background())
		heartbeatInterval = prevInterval
		db.Db = prevDb
	})

	hbEntered := make(chan struct{}, 1)
	hbFinished := atomic.Bool{}
	var releasedVersion atomic.Int64

	db.Db = &stubDb{
		worker: &model.RaindropWorker{Id: 12, Version: 1, DelFlag: 2},
		heartbeatFn: func(_ context.Context, w *model.RaindropWorker) (*model.RaindropWorker, error) {
			select {
			case hbEntered <- struct{}{}:
			default:
			}
			// 模拟在途慢 DB 心跳（此时 version 从 2 更新为 3）
			time.Sleep(30 * time.Millisecond)
			now := time.Now()
			next := *w
			next.Version++
			next.HeartbeatTime = now
			next.UpdateTime = now
			hbFinished.Store(true)
			return &next, nil
		},
		releaseFn: func(_ context.Context, w *model.RaindropWorker) error {
			if !hbFinished.Load() {
				t.Errorf("ReleaseWorker called before in-flight heartbeat finished")
			}
			releasedVersion.Store(w.Version)
			return nil
		},
	}

	conf := newTestConfig()
	conf.TimeUnit = consts.TimeUnitMillisecond
	conf.TimeStampLength = 44

	// 用已取消的 initCtx 后，后台心跳仍应真实触发
	initCtx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	if err := Init(initCtx, conf); err != nil {
		cancel()
		t.Fatalf("Init failed: %v", err)
	}
	cancel()

	select {
	case <-hbEntered:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("background heartbeat did not run after initCtx canceled")
	}

	// 在心跳仍在 DB 执行期间调用 Close，Close 必须等待心跳退出且用最新 version=3 释放
	if err := Close(context.Background()); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if !hbFinished.Load() {
		t.Fatal("Close returned before in-flight heartbeat finished")
	}
	if got := releasedVersion.Load(); got != 3 {
		t.Fatalf("expected ReleaseWorker called with latest version=3 after in-flight heartbeat, got %d", got)
	}
}

func TestCloseConcurrentWithNewIdAndNewIdByCodeRace(t *testing.T) {
	prevDb := db.Db
	prevInterval := heartbeatInterval
	heartbeatInterval = 5 * time.Millisecond
	t.Cleanup(func() {
		_ = Close(context.Background())
		heartbeatInterval = prevInterval
		db.Db = prevDb
	})

	db.Db = &stubDb{worker: &model.RaindropWorker{Id: 13, Version: 1, DelFlag: 2}}
	conf := newTestConfig()
	conf.TimeUnit = consts.TimeUnitMillisecond
	conf.TimeStampLength = 44
	if err := Init(context.Background(), conf); err != nil {
		t.Fatalf("Init failed: %v", err)
	}

	stopWorkers := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stopWorkers:
					return
				default:
					_, _ = NewId(context.Background())
				}
			}
		}()
		code := "biz_" + strconv.Itoa(i%3)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stopWorkers:
					return
				default:
					_, _ = NewIdByCode(context.Background(), code)
				}
			}
		}()
	}

	time.Sleep(20 * time.Millisecond)
	if err := Close(context.Background()); err != nil {
		close(stopWorkers)
		wg.Wait()
		t.Fatalf("concurrent Close failed: %v", err)
	}

	// Close 返回后，所有后续发号必须被拒绝
	if _, err := NewId(context.Background()); !errors.Is(err, consts.ErrMsgWorkerLeaseLost) {
		close(stopWorkers)
		wg.Wait()
		t.Fatalf("NewId after Close must return ErrMsgWorkerLeaseLost, got %v", err)
	}
	if _, err := NewIdByCode(context.Background(), "biz_0"); !errors.Is(err, consts.ErrMsgWorkerLeaseLost) {
		close(stopWorkers)
		wg.Wait()
		t.Fatalf("NewIdByCode after Close must return ErrMsgWorkerLeaseLost, got %v", err)
	}

	close(stopWorkers)
	wg.Wait()
}

func TestActivateWorkerUsesDbClockForLeaseWindow(t *testing.T) {
	prevDb := db.Db
	t.Cleanup(func() {
		_ = Close(context.Background())
		db.Db = prevDb
	})

	// 模拟本机时钟比 DB 时钟快 60 秒（极端情况下节点 A=-30s, 节点 B=+30s）；
	// 节点 A 的 heartbeat_time 距 DB NOW() 仅 100s（尚未超过 120s 回收窗口），但距本机 time.Now() 已 160s。
	// 若 activateWorkerOnce 误用本机 time.Now()，会错误抢占节点 A；使用 DB NOW() 则必须判定其仍在活跃期！
	dbNow := time.Now().Add(-60 * time.Second)
	activeWorkerHeartbeat := dbNow.Add(-100 * time.Second)
	var queriedThreshold time.Time

	db.Db = &stubDb{
		getNowTimeFn: func(context.Context) (time.Time, error) {
			return dbNow, nil
		},
		getBeforeFn: func(_ context.Context, code string) (*model.RaindropWorker, error) {
			return &model.RaindropWorker{
				Id:            10,
				Code:          code,
				TimeUnit:      consts.TimeUnitSecond,
				HeartbeatTime: activeWorkerHeartbeat,
				Version:       2,
				DelFlag:       2,
			}, nil
		},
		queryFreeFn: func(_ context.Context, threshold time.Time) ([]model.RaindropWorker, error) {
			queriedThreshold = threshold
			return []model.RaindropWorker{
				{Id: 11, Version: 1, DelFlag: 2},
			}, nil
		},
	}

	conf := newTestConfig()
	conf.ServiceMinWorkId = 10
	conf.ServiceMaxWorkId = 15
	conf.PriorityEqualCodeWorkId = true
	ctx := context.WithValue(context.Background(), consts.ProjectName, consts.SkipHeartbeat)

	if err := Init(ctx, conf); err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	if got := GetWorkerId(ctx); got != 11 {
		t.Fatalf("must NOT hijack worker 10 whose heartbeat is 100s before DB NOW(); expected fallback 11, got %d", got)
	}
	wantThreshold := calcHeartbeatMaxTime(dbNow, conf.TimeUnit)
	if !queriedThreshold.Equal(wantThreshold) {
		t.Fatalf("QueryFreeWorkers threshold must be computed from DB NOW(): got %s, want %s", queriedThreshold, wantThreshold)
	}
}

func TestActivateWorkerPropagatesRealDbErrorImmediately(t *testing.T) {
	prevDb := db.Db
	t.Cleanup(func() {
		_ = Close(context.Background())
		db.Db = prevDb
	})

	dbErr := errors.New("permission denied for UPDATE")
	var attempts int
	db.Db = &stubDb{
		queryFreeFn: func(_ context.Context, _ time.Time) ([]model.RaindropWorker, error) {
			return []model.RaindropWorker{
				{Id: 1, Version: 1, DelFlag: 2},
				{Id: 2, Version: 1, DelFlag: 2},
				{Id: 3, Version: 1, DelFlag: 2},
			}, nil
		},
		activateFn: func(_ context.Context, _ int64, _ string, _ int, _ int64) (*model.RaindropWorker, error) {
			attempts++
			return nil, dbErr
		},
	}

	conf := newTestConfig()
	conf.WorkerActivateTimeout = 200 * time.Millisecond
	conf.WorkerActivateRetryInterval = 20 * time.Millisecond
	ctx := context.WithValue(context.Background(), consts.ProjectName, consts.SkipHeartbeat)

	err := Init(ctx, conf)
	if !errors.Is(err, dbErr) {
		t.Fatalf("expected real DB error %v propagated immediately, got %v", dbErr, err)
	}
	if attempts != 1 {
		t.Fatalf("expected ActivateWorker to stop after first real DB error (1 attempt), got %d attempts", attempts)
	}
}

func TestWaitNextTimeSliceForReleaseRequiresStrictForwardProgress(t *testing.T) {
	prevClock := nowUnixMilli
	prevUnit := getTimeUnit()
	prevMaxIssued := maxIssuedTimeSeq.Swap(0)
	t.Cleanup(func() {
		nowUnixMilli = prevClock
		setTimeUnit(prevUnit)
		maxIssuedTimeSeq.Store(prevMaxIssued)
	})

	setTimeUnit(consts.TimeUnitMillisecond)
	var reads atomic.Int32
	nowUnixMilli = func() int64 {
		n := reads.Add(1)
		switch {
		case n == 1:
			return 1000 // closeSeq
		case n == 2:
			return 999 // 模拟关机瞬间时钟回拨 1ms，不得误判为已进入下一时间片
		default:
			return 1001 // 真正推进到下一时间片
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := waitNextTimeSliceForRelease(ctx); err != nil {
		t.Fatalf("waitNextTimeSliceForRelease failed: %v", err)
	}
	if got := reads.Load(); got < 3 {
		t.Fatalf("waitNextTimeSliceForRelease returned early on backward clock tick (reads=%d, want >=3)", got)
	}
}

func TestWorkerLeaseDeadlineUsesMonotonicClock(t *testing.T) {
	prevDb := db.Db
	t.Cleanup(func() {
		_ = Close(context.Background())
		db.Db = prevDb
	})

	db.Db = &stubDb{worker: &model.RaindropWorker{Id: 14, Version: 1, DelFlag: 2}}
	conf := newTestConfig()
	if err := Init(context.Background(), conf); err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	deadline := workerLeaseDeadline.Load()
	if deadline == nil {
		t.Fatal("expected non-nil monotonic lease deadline after Init")
	}
	if !strings.Contains(deadline.String(), "m=") {
		t.Fatalf("lease deadline must preserve Go monotonic clock reading, got: %s", deadline.String())
	}
	if isLeaseExpired() {
		t.Fatal("freshly initialized lease must not be expired")
	}

	// StopHeartbeat 应停止后台心跳协程但不释放 DB 槽位
	StopHeartbeat()
	if GetWorkerId(context.Background()) != 14 {
		t.Fatalf("StopHeartbeat must not clear currentWorker, got %d", GetWorkerId(context.Background()))
	}
}

func TestActivateWorkerOnceErrorPropagationPaths(t *testing.T) {
	prevDb := db.Db
	t.Cleanup(func() {
		_ = Close(context.Background())
		db.Db = prevDb
	})

	conf := newTestConfig()
	conf.PriorityEqualCodeWorkId = true
	ctx := context.WithValue(context.Background(), consts.ProjectName, consts.SkipHeartbeat)

	// 1. GetNowTime 报错直接透传
	nowErr := errors.New("select now failed")
	db.Db = &stubDb{
		getNowTimeFn: func(context.Context) (time.Time, error) {
			return time.Time{}, nowErr
		},
	}
	if err := Init(ctx, conf); !errors.Is(err, nowErr) {
		t.Fatalf("expected GetNowTime error %v propagated, got %v", nowErr, err)
	}

	// 2. GetBeforeWorker 命中已过期槽位但 ActivateWorker 返回真实 DB 错误时直接透传，不继续查空闲列表
	actErr := errors.New("before activate db error")
	queryFreeCalled := false
	db.Db = &stubDb{
		getBeforeFn: func(_ context.Context, code string) (*model.RaindropWorker, error) {
			return &model.RaindropWorker{
				Id:            1,
				Code:          code,
				HeartbeatTime: time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC),
				Version:       1,
				DelFlag:       2,
			}, nil
		},
		activateFn: func(_ context.Context, _ int64, _ string, _ int, _ int64) (*model.RaindropWorker, error) {
			return nil, actErr
		},
		queryFreeFn: func(_ context.Context, _ time.Time) ([]model.RaindropWorker, error) {
			queryFreeCalled = true
			return nil, nil
		},
	}
	if err := Init(ctx, conf); !errors.Is(err, actErr) {
		t.Fatalf("expected ActivateWorker error %v propagated, got %v", actErr, err)
	}
	if queryFreeCalled {
		t.Fatal("must not fall back to QueryFreeWorkers when ActivateWorker returned real DB error")
	}
}

func TestCloseAfterClockBackwardsSkipsActiveRelease(t *testing.T) {
	prevDb := db.Db
	prevClock := nowUnixMilli
	t.Cleanup(func() {
		nowUnixMilli = prevClock
		_ = Close(context.Background())
		db.Db = prevDb
	})

	base := time.Date(2025, 1, 1, 0, 0, 10, 0, time.UTC).UnixMilli()
	var fakeNow atomic.Int64
	fakeNow.Store(base)
	nowUnixMilli = func() int64 { return fakeNow.Load() }

	releaseCalled := false
	db.Db = &stubDb{
		worker: &model.RaindropWorker{Id: 7, Version: 1, DelFlag: 2},
		releaseFn: func(_ context.Context, _ *model.RaindropWorker) error {
			releaseCalled = true
			return nil
		},
	}

	conf := newTestConfig()
	conf.TimeUnit = consts.TimeUnitMillisecond
	conf.TimeStampLength = 44
	ctx := context.WithValue(context.Background(), consts.ProjectName, consts.SkipHeartbeat)
	if err := Init(ctx, conf); err != nil {
		t.Fatalf("Init failed: %v", err)
	}

	// T=base 发号后回拨 5ms 再次发号触发 timeBackBit 翻转
	if _, err := NewId(ctx); err != nil {
		t.Fatalf("NewId #1 failed: %v", err)
	}
	fakeNow.Store(base - 5)
	if _, err := NewId(ctx); err != nil {
		t.Fatalf("NewId #2 (clock backwards) failed: %v", err)
	}

	// 模拟关机期间时钟从 base-5 推进到 base-4（仍早于回拨前发过号的 base）
	var closeReads atomic.Int32
	nowUnixMilli = func() int64 {
		if closeReads.Add(1) == 1 {
			return base - 5
		}
		return base - 4
	}

	// 回拨后的 Close 严禁主动调用 ReleaseWorker，必须交由 120s 自然窗口兜底防止同机重启撞号
	closeCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := Close(closeCtx); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if releaseCalled {
		t.Fatal("Close MUST NOT call ReleaseWorker after clock backwards flipped timeBackBit")
	}
}

func TestGracefullyReleasedWorkerAllowsSameCodeReuseWhileBlockingCrossNodeHijack(t *testing.T) {
	prevDb := db.Db
	t.Cleanup(func() {
		_ = Close(context.Background())
		db.Db = prevDb
	})

	dbNow := time.Now()
	// 模拟 ReleaseWorker 写入：heartbeat_time = dbNow - 50s, update_time = dbNow
	// 1. 异机节点（不匹配同 code，走 QueryFreeWorkers(dbNow - 120s)）此时处于 70s 冷却期，查不到 12 号槽位，应落到 13 号；
	// 2. 同机同 code 重启（PriorityEqualCodeWorkId=true）通过 update_time - heartbeat_time >= 45s 识别优雅释放，直接安全复用 12 号。
	releasedRow := &model.RaindropWorker{
		Id:            12,
		TimeUnit:      consts.TimeUnitSecond,
		HeartbeatTime: dbNow.Add(-50 * time.Second),
		UpdateTime:    dbNow,
		Version:       3,
		DelFlag:       2,
	}
	queryFreeCalls := 0
	db.Db = &stubDb{
		getNowTimeFn: func(context.Context) (time.Time, error) { return dbNow, nil },
		getBeforeFn: func(_ context.Context, code string) (*model.RaindropWorker, error) {
			cp := *releasedRow
			cp.Code = code
			return &cp, nil
		},
		queryFreeFn: func(_ context.Context, threshold time.Time) ([]model.RaindropWorker, error) {
			queryFreeCalls++
			if releasedRow.HeartbeatTime.Before(threshold) {
				t.Fatalf("released worker heartbeat_time=%s must NOT be visible to cross-node QueryFreeWorkers(threshold=%s)", releasedRow.HeartbeatTime, threshold)
			}
			return []model.RaindropWorker{{Id: 13, Version: 1, DelFlag: 2}}, nil
		},
	}

	conf := newTestConfig()
	conf.ServiceMinWorkId = 10
	conf.ServiceMaxWorkId = 15
	ctx := context.WithValue(context.Background(), consts.ProjectName, consts.SkipHeartbeat)

	// 场景 1：异机节点（PriorityEqualCodeWorkId=false）必须真正进入 QueryFreeWorkers 且不得抢占 12 号
	conf.PriorityEqualCodeWorkId = false
	if err := Init(ctx, conf); err != nil {
		t.Fatalf("cross-node Init failed: %v", err)
	}
	if queryFreeCalls != 1 {
		t.Fatalf("expected QueryFreeWorkers called once for cross-node Init, got %d", queryFreeCalls)
	}
	if got := GetWorkerId(ctx); got != 13 {
		t.Fatalf("cross-node Init must NOT hijack gracefully released worker 12 during 70s cooldown; want 13, got %d", got)
	}

	// 场景 2：同机同 code 重启（PriorityEqualCodeWorkId=true）应识别优雅释放立即复用 12 号
	conf.PriorityEqualCodeWorkId = true
	if err := Init(ctx, conf); err != nil {
		t.Fatalf("same-code Init failed: %v", err)
	}
	if got := GetWorkerId(ctx); got != 12 {
		t.Fatalf("expected same-code gracefully released worker 12 reused immediately, got %d", got)
	}
}

func TestSlowHeartbeatAnchorsDeadlineToReqStartAndNeverRevivesExpiredLease(t *testing.T) {
	prevDb := db.Db
	prevDur := workerLeaseDuration
	t.Cleanup(func() {
		_ = Close(context.Background())
		workerLeaseDuration = prevDur
		db.Db = prevDb
	})

	// 1. 慢心跳场景：租约有效期 120ms，心跳 RPC 耗时 60ms；
	// 返回后新 deadline 必须锚定在 reqStart + 120ms（剩余 <= 65ms），而不是 returnTime + 120ms（~120ms）
	workerLeaseDuration = 120 * time.Millisecond
	sdb := &stubDb{
		worker: &model.RaindropWorker{Id: 8, Version: 1, DelFlag: 2},
		heartbeatFn: func(_ context.Context, w *model.RaindropWorker) (*model.RaindropWorker, error) {
			time.Sleep(60 * time.Millisecond)
			now := time.Now()
			next := *w
			next.Version++
			next.HeartbeatTime = now
			next.UpdateTime = now
			return &next, nil
		},
	}
	conf := newTestConfig()
	ctx := context.WithValue(context.Background(), consts.ProjectName, consts.SkipHeartbeat)
	db.Db = sdb
	if err := Init(ctx, conf); err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	setLeaseDeadline(workerLeaseDuration)
	reqStart := time.Now()
	if err := heartbeat(ctx); err != nil {
		t.Fatalf("slow heartbeat within lease window should succeed, got %v", err)
	}
	dl := workerLeaseDeadline.Load()
	if dl == nil {
		t.Fatal("expected non-nil lease deadline")
	}
	if remaining := time.Until(*dl); remaining > 90*time.Millisecond {
		t.Fatalf("lease deadline must be anchored to reqStart (%s), not RPC return time; remaining=%s > 90ms", reqStart, remaining)
	}

	// 2. 长停顿超过租约期（>120ms）后即便 DB 返回成功，严禁复活已过期租约
	sdb.heartbeatFn = func(_ context.Context, w *model.RaindropWorker) (*model.RaindropWorker, error) {
		time.Sleep(150 * time.Millisecond)
		now := time.Now()
		next := *w
		next.Version++
		next.HeartbeatTime = now
		next.UpdateTime = now
		return &next, nil
	}
	setLeaseDeadline(workerLeaseDuration)
	if err := heartbeat(ctx); !errors.Is(err, consts.ErrMsgWorkerLeaseLost) {
		t.Fatalf("heartbeat finishing past lease duration MUST return ErrMsgWorkerLeaseLost (never revive), got %v", err)
	}
	if workerLeaseValid.Load() {
		t.Fatal("workerLeaseValid must be false after heartbeat finished past lease duration")
	}
}

func TestNewIdByCodeAfterCloseDoesNotPolluteCodeStatesAndConcurrentReinitRace(t *testing.T) {
	prevDb := db.Db
	t.Cleanup(func() {
		_ = Close(context.Background())
		db.Db = prevDb
	})

	db.Db = &stubDb{worker: &model.RaindropWorker{Id: 9, Version: 1, DelFlag: 2}}
	conf := newTestConfig()
	ctx := context.WithValue(context.Background(), consts.ProjectName, consts.SkipHeartbeat)
	if err := Init(ctx, conf); err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	if err := Close(context.Background()); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	// Close 后持续传入新 code，不得向 codeStates 泄漏条目
	for i := 0; i < 20; i++ {
		if _, err := NewIdByCode(context.Background(), "after_close_"+strconv.Itoa(i)); !errors.Is(err, consts.ErrMsgWorkerLeaseLost) {
			t.Fatalf("expected ErrMsgWorkerLeaseLost, got %v", err)
		}
	}
	leaked := 0
	codeStates.Range(func(_, _ any) bool {
		leaked++
		return true
	})
	if leaked != 0 {
		t.Fatalf("NewIdByCode after Close leaked %d entries into codeStates", leaked)
	}

	// 并发 NewId / NewIdByCode 与反复 Init 必须无数据竞争
	if err := Init(ctx, conf); err != nil {
		t.Fatalf("re-Init failed: %v", err)
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_, _ = NewId(context.Background())
				}
			}
		}()
		code := "race_" + strconv.Itoa(i)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_, _ = NewIdByCode(context.Background(), code)
				}
			}
		}()
	}
	for i := 0; i < 5; i++ {
		conf.TimeBackBitValue = i % 2
		if err := Init(ctx, conf); err != nil {
			close(stop)
			wg.Wait()
			t.Fatalf("concurrent re-Init #%d failed: %v", i, err)
		}
	}
	close(stop)
	wg.Wait()
}

func TestActivateWorkerTimeoutDuringDbCallReturnsWorkersNotAvailable(t *testing.T) {
	prevDb := db.Db
	t.Cleanup(func() {
		_ = Close(context.Background())
		db.Db = prevDb
	})

	// 模拟无空闲槽位且内部 WorkerActivateTimeout 恰好在 DB 查询期间超时
	db.Db = &stubDb{
		queryFreeFn: func(ctx context.Context, _ time.Time) ([]model.RaindropWorker, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
	conf := newTestConfig()
	conf.WorkerActivateTimeout = 30 * time.Millisecond
	conf.WorkerActivateRetryInterval = 10 * time.Millisecond
	ctx := context.WithValue(context.Background(), consts.ProjectName, consts.SkipHeartbeat)

	err := Init(ctx, conf)
	if !errors.Is(err, consts.ErrMsgWorkersNotAvailable) {
		t.Fatalf("internal WorkerActivateTimeout expiring during DB call must return ErrMsgWorkersNotAvailable, got %v", err)
	}
}

func TestConcurrentInitCloseHeartbeatAndNewIdByCodeWithLoggingRace(t *testing.T) {
	prevDb := db.Db
	prevInterval := heartbeatInterval
	heartbeatInterval = 5 * time.Millisecond
	t.Cleanup(func() {
		_ = Close(context.Background())
		heartbeatInterval = prevInterval
		db.Db = prevDb
	})

	db.Db = &stubDb{worker: &model.RaindropWorker{Id: 11, Version: 1, DelFlag: 2}}
	conf := newTestConfig()
	conf.TimeUnit = consts.TimeUnitMillisecond
	conf.TimeStampLength = 44
	conf.Logger = logger.New(discardWriter{}, logger.Debug, false)

	if err := Init(context.Background(), conf); err != nil {
		t.Fatalf("initial Init failed: %v", err)
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	// 并发发号（含 NewId、NewIdByCode、GetNowTimeSeq）+ 并发交替 Init/Close（带活跃心跳与 Debug 日志）
	for i := 0; i < 4; i++ {
		wg.Add(3)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_, _ = NewId(context.Background())
				}
			}
		}()
		code := "biz_" + strconv.Itoa(i)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_, _ = NewIdByCode(context.Background(), code)
				}
			}
		}()
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_ = GetNowTimeSeq(context.Background())
				}
			}
		}()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 6; i++ {
			c := conf
			c.TimeBackBitValue = i % 2
			c.Logger = logger.New(discardWriter{}, logger.Debug, false)
			_ = Init(context.Background(), c)
			time.Sleep(5 * time.Millisecond)
		}
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 6; i++ {
			closeCtx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			_ = Close(closeCtx)
			cancel()
			time.Sleep(5 * time.Millisecond)
		}
	}()

	time.Sleep(80 * time.Millisecond)
	close(stop)
	wg.Wait()
}

func TestCloseWaitsStrictlyPastMaxIssuedTimeSeqWithoutFlip(t *testing.T) {
	prevDb := db.Db
	prevClock := nowUnixMilli
	t.Cleanup(func() {
		nowUnixMilli = prevClock
		_ = Close(context.Background())
		db.Db = prevDb
	})

	base := time.Date(2025, 6, 1, 0, 0, 10, 0, time.UTC).UnixMilli()
	var fakeNow atomic.Int64
	fakeNow.Store(base)
	nowUnixMilli = func() int64 { return fakeNow.Load() }

	releaseAt := atomic.Int64{}
	db.Db = &stubDb{
		worker: &model.RaindropWorker{Id: 6, Version: 1, DelFlag: 2},
		releaseFn: func(_ context.Context, _ *model.RaindropWorker) error {
			releaseAt.Store(fakeNow.Load())
			return nil
		},
	}

	conf := newTestConfig()
	conf.TimeUnit = consts.TimeUnitMillisecond
	conf.TimeStampLength = 44
	ctx := context.WithValue(context.Background(), consts.ProjectName, consts.SkipHeartbeat)
	if err := Init(ctx, conf); err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	if _, err := NewId(ctx); err != nil {
		t.Fatalf("NewId failed: %v", err)
	}

	// 模拟关机时时钟略微回退（未发生发号回拨翻转），Close 必须等到时钟严格大于历史 maxIssuedTimeSeq=base 才释放
	var reads atomic.Int32
	nowUnixMilli = func() int64 {
		switch reads.Add(1) {
		case 1:
			fakeNow.Store(base - 2)
		case 2:
			fakeNow.Store(base - 1)
		case 3:
			fakeNow.Store(base)
		default:
			fakeNow.Store(base + 1)
		}
		return fakeNow.Load()
	}

	closeCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := Close(closeCtx); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if got := releaseAt.Load(); got <= base {
		t.Fatalf("Close released worker at ts=%d, must wait strictly past maxIssuedTimeSeq=%d", got, base)
	}
}

func TestWaitNextTimeSeqRejectsWhenLeaseLostAndClockAdvancesSimultaneously(t *testing.T) {
	prevClock := nowUnixMilli
	t.Cleanup(func() { nowUnixMilli = prevClock })

	// 毫秒粒度最小序列宽度 seqLength=1 => maxIdSeq=1（每个毫秒仅可发 2 个 ID: seq=0,1）
	conf := newTestConfig()
	conf.TimeUnit = consts.TimeUnitMillisecond
	conf.TimeStampLength = 51
	conf.WorkIdLength = 10
	conf.ServiceMinWorkId = 1
	conf.ServiceMaxWorkId = 1023
	conf.EndBitsLength = 0
	conf.EndBitsValue = 0

	base := time.Now().UnixMilli()
	var fakeNow atomic.Int64
	fakeNow.Store(base)
	nowUnixMilli = func() int64 { return fakeNow.Load() }

	sdb := &stubDb{worker: &model.RaindropWorker{Id: 15, Version: 1, DelFlag: 2}}
	ctx := initTestWorker(t, conf, sdb)

	// 耗尽当前毫秒的 seq=0,1
	if _, err := NewId(ctx); err != nil {
		t.Fatalf("NewId seq=0 failed: %v", err)
	}
	if _, err := NewId(ctx); err != nil {
		t.Fatalf("NewId seq=1 failed: %v", err)
	}

	// 触发第 3 次 NewId 进入 waitNextTimeSeq；在首次 timer 唤醒前同时置租约失活并推进时钟到下一毫秒
	go func() {
		time.Sleep(30 * time.Microsecond)
		workerLeaseValid.Store(false)
		fakeNow.Store(base + 1)
	}()
	if _, err := NewId(ctx); !errors.Is(err, consts.ErrMsgWorkerLeaseLost) {
		t.Fatalf("NewId must return ErrMsgWorkerLeaseLost when lease lost before wakeup even if clock advanced, got %v", err)
	}
}

func TestInitAbortsIfCloseCalledDuringActivation(t *testing.T) {
	prevDb := db.Db
	t.Cleanup(func() {
		_ = Close(context.Background())
		db.Db = prevDb
	})

	inActivate := make(chan struct{})
	releaseActivate := make(chan struct{})
	db.Db = &stubDb{
		worker: &model.RaindropWorker{Id: 14, Version: 1, DelFlag: 2},
		activateFn: func(_ context.Context, id int64, code string, unit int, ver int64) (*model.RaindropWorker, error) {
			close(inActivate)
			<-releaseActivate
			now := time.Now()
			return &model.RaindropWorker{
				Id: id, Code: code, TimeUnit: consts.TimeUnit(unit),
				HeartbeatTime: now, CreateTime: now, UpdateTime: now, Version: ver + 1, DelFlag: 2,
			}, nil
		},
	}

	conf := newTestConfig()
	initErrCh := make(chan error, 1)
	go func() {
		initErrCh <- Init(context.Background(), conf)
	}()

	// 等 Init 进入 activateWorker 后，模拟 SIGTERM 触发 Close 并返回
	<-inActivate
	if err := Close(context.Background()); err != nil {
		t.Fatalf("Close during Init activation failed: %v", err)
	}
	close(releaseActivate)

	if err := <-initErrCh; !errors.Is(err, consts.ErrMsgWorkerLeaseLost) {
		t.Fatalf("Init must abort with ErrMsgWorkerLeaseLost when Close occurred during activation, got %v", err)
	}
	if got := GetWorkerId(context.Background()); got != 0 {
		t.Fatalf("currentWorker must remain 0 after aborted Init, got %d", got)
	}
	if _, err := NewId(context.Background()); !errors.Is(err, consts.ErrMsgWorkerLeaseLost) {
		t.Fatalf("NewId must fail with ErrMsgWorkerLeaseLost after aborted Init, got %v", err)
	}
}

func TestInitReverifiesLeaseDeadlineAfterStoppingPreviousHeartbeat(t *testing.T) {
	prevDb := db.Db
	prevInterval := heartbeatInterval
	prevDur := workerLeaseDuration
	heartbeatInterval = 5 * time.Millisecond
	workerLeaseDuration = 40 * time.Millisecond
	t.Cleanup(func() {
		_ = Close(context.Background())
		heartbeatInterval = prevInterval
		workerLeaseDuration = prevDur
		db.Db = prevDb
	})

	hbEntered := make(chan struct{}, 1)
	db.Db = &stubDb{
		worker: &model.RaindropWorker{Id: 12, Version: 1, DelFlag: 2},
		heartbeatFn: func(_ context.Context, w *model.RaindropWorker) (*model.RaindropWorker, error) {
			select {
			case hbEntered <- struct{}{}:
			default:
			}
			// 慢心跳耗时 70ms，大于 workerLeaseDuration(40ms)
			time.Sleep(70 * time.Millisecond)
			now := time.Now()
			next := *w
			next.Version++
			next.HeartbeatTime = now
			next.UpdateTime = now
			return &next, nil
		},
	}

	conf := newTestConfig()
	if err := Init(context.Background(), conf); err != nil {
		t.Fatalf("initial Init failed: %v", err)
	}
	select {
	case <-hbEntered:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("initial heartbeat did not start")
	}

	// 二次 Init：activateWorker 很快返回，但 stopBackgroundTasks() 等待旧慢心跳 70ms 会超过 40ms 租约截止时间
	if err := Init(context.Background(), conf); !errors.Is(err, consts.ErrMsgWorkerLeaseLost) {
		t.Fatalf("Init must reject expired leaseDeadline after waiting for stopBackgroundTasks, got %v", err)
	}
}













