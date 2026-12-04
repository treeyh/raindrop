# Raindrop (Distributed ID Generator)

[简体中文](./README.md) | English

[![MIT license](https://img.shields.io/badge/license-MIT-brightgreen.svg)](./LICENSE)
[![Go Version](https://img.shields.io/badge/Go-1.24%2B-00ADD8?logo=go)](./go.mod)

**Raindrop** is a lightweight, embedded distributed unique ID generator library for Go services that produces monotonically trending 64-bit positive integers.

It leverages your existing relational database (**MySQL** or **PostgreSQL**) to automatically allocate and manage `WorkerId` slots—no ZooKeeper, etcd, or extra coordination middleware required. ID generation happens entirely in-process via local bitwise operations with zero RPC overhead, making it a natural fit for dynamic Docker and Kubernetes deployments.

---

## Table of Contents

- [1. Background & Design Goals](#1-background--design-goals)
- [2. Key Features](#2-key-features)
- [3. Prerequisites](#3-prerequisites)
- [4. Snowflake-like 64-Bit Layout](#4-snowflake-like-64-bit-layout)
  - [4.1 Bit Segment Details](#41-bit-segment-details)
  - [4.2 Usable Lifespan Reference by Time Unit](#42-usable-lifespan-reference-by-time-unit)
  - [4.3 JavaScript Safe Integer Compatibility](#43-javascript-safe-integer-compatibility)
- [5. WorkerId Coordination, Heartbeat & Graceful Shutdown](#5-workerid-coordination-heartbeat--graceful-shutdown)
- [6. Configuration Reference](#6-configuration-reference)
- [7. Integration Guide](#7-integration-guide)
  - [7.1 Installation](#71-installation)
  - [7.2 Quick Start (MySQL / PostgreSQL)](#72-quick-start-mysql--postgresql)
  - [7.3 Per-Code Independent Sequences](#73-per-code-independent-sequences)
  - [7.4 Custom Logger Integration](#74-custom-logger-integration)
  - [7.5 Database Table Initialization & Manual DDL](#75-database-table-initialization--manual-ddl)
  - [7.6 Public API Reference](#76-public-api-reference)
  - [7.7 Common Errors](#77-common-errors)
- [8. Production Best Practices](#8-production-best-practices)
- [9. Running Tests](#9-running-tests)
- [10. License](#10-license)

---

## 1. Background & Design Goals

Distributed applications frequently require globally unique, roughly increasing numeric IDs. Common approaches include:

1. Database auto-increment sequences;
2. UUID / GUID;
3. Current millisecond timestamp combined with random digits;
4. Redis atomic increment (`INCR`);
5. Database segment-based allocation;
6. Twitter Snowflake algorithm.

Each approach involves trade-offs: database/Redis generators introduce centralized bottlenecks or network round-trips, UUIDs fragment B+Tree indexes, and classic Snowflake requires manual or external registry management for `WorkerId` while struggling with clock rollback and JavaScript precision limits.

**Raindrop** is designed to support two strategies—a **Snowflake-like algorithm (`snowflake`)** and a **segment mode (`numbersection`)** (**currently `snowflake` is fully implemented**, while `numbersection` is planned). Designed as an embedded Go library (and easily wrappable behind HTTP/gRPC as a standalone ID service if needed), Raindrop delivers low latency and high throughput while solving container-friendly `WorkerId` lifecycle management and clock-rollback resilience.

---

## 2. Key Features

- **Zero-RPC Embedded Generation**: Runs directly inside your Go service process using local bitwise operations to generate positive `int64` IDs without network round-trip latency.
- **Automatic WorkerId Allocation & Container-Friendly**: Uses **MySQL** or **PostgreSQL** with optimistic-locking CAS claims, fair rotation, and periodic heartbeats—no extra coordination infrastructure required, seamlessly supporting Docker and Kubernetes autoscaling and rolling updates.
- **Flexible 64-Bit Layout**: Supports 5 time units (millisecond, second, minute, hour, day) and customizable bit widths for timestamp, `WorkerId`, and trailing reserved bits to balance QPS, lifespan, and JavaScript 53-bit safe integer limits.
- **Clock Rollback Tolerance**: Reserves a 1-bit clock-rollback toggle that automatically flips upon detecting a single backward clock jump so ID generation continues smoothly (at most one rollback within the same time slice).
- **Lease Safety Circuit Breaker (Split-Brain Prevention)**: Renews heartbeats every 30 seconds in the background while enforcing a local 90-second monotonic lease deadline. If renewals repeatedly fail or the slot is claimed by another node, ID generation fails fast with `consts.ErrMsgWorkerLeaseLost`.
- **Graceful Shutdown & Fast Slot Reuse**: `raindrop.Close(ctx)` immediately halts generation and heartbeats, drains in-flight calls, waits past the latest issued time slice (in millisecond/second modes when no clock rollback occurred), releases the DB worker slot, and closes the connection pool.
- **Per-Business-Code Sequence Isolation**: `NewIdByCode` / `NewIdContextByCode` maintain isolated locks, timestamps, rollback bits, and sequence counters per business code so high-traffic domains do not starve others.
- **Optional Trailing Reserved Bits**: Supports `0 ~ 5` fixed trailing bits for future layout migrations, generator transitions, or datacenter tagging.
- **Idempotent Table Bootstrap & Credential Masking**: Automatically and idempotently creates and seeds the worker table on first startup, and masks database DSN passwords in startup logs.

---

## 3. Prerequisites

- **Go Version**: Go `1.24` or later.
- **Time Synchronization**: NTP / Chrony must be enabled on both application and database servers. Startup checks the clock skew between the app and DB; if the gap exceeds **30 seconds**, initialization aborts (`panic`).
- **Database**: **MySQL** or **PostgreSQL**. Database access is minimal—only during startup slot acquisition and a single primary-key `UPDATE` heartbeat every 30 seconds (MySQL connection pool is capped at `MaxOpenConns=3, MaxIdleConns=2`).

---

## 4. Snowflake-like 64-Bit Layout

Classic Twitter Snowflake 64-bit layout:

| 1 bit | 41 bit | 5 bit | 5 bit | 12 bit |
| :---- | :----- | :---- | :---- | :----- |
| Sign bit `0` | Millisecond timestamp | Datacenter ID | WorkerId | Per-ms sequence |

Raindrop's configurable 64-bit positive integer layout (63 effective bits):

| 1 bit | `[15 - 55]` bit | `[3 - 10]` bit | 1 bit | Remaining (`>= 1` bit) | `[0 - 5]` bit |
| :---- | :-------------- | :------------- | :---- | :--------------------- | :------------ |
| Sign bit `0` | Timestamp (`TimeStamp`) | Worker ID (`WorkerId`) | Clock-rollback toggle (`TimeBack`) | Sequence (`Sequence`) | Optional reserved bits (`EndBits`) |

### 4.1 Bit Segment Details

#### 1. Sign Bit (1 bit)

Always `0`, guaranteeing positive `int64` values.

#### 2. Timestamp Bits (15 - 55 bit)

Stores the elapsed time since `StartTimeStamp` converted into the configured `TimeUnit`. Supported units, allowed `TimeStampLength` ranges, and sequence exhaustion behaviors:

| `TimeUnit` Value | Constant | Unit | Allowed `TimeStampLength` | Behavior on Sequence Exhaustion |
| :---: | :--- | :---: | :---: | :--- |
| `1` | `consts.TimeUnitMillisecond` | Millisecond | `[41, 55]` | Briefly waits for the next millisecond (respects `ctx.Done()` & lease check) |
| `2` | `consts.TimeUnitSecond` | Second | `[31, 55]` | Briefly waits for the next second (respects `ctx.Done()` & lease check) |
| `3` | `consts.TimeUnitMinute` | Minute | `[25, 50]` | Fails immediately with `consts.ErrMsgIdSeqReachesMaxValueError` |
| `4` | `consts.TimeUnitHour` | Hour | `[19, 45]` | Fails immediately with `consts.ErrMsgIdSeqReachesMaxValueError` |
| `5` | `consts.TimeUnitDay` | Day | `[15, 40]` | Fails immediately with `consts.ErrMsgIdSeqReachesMaxValueError` |

> To produce smaller numeric IDs (for example, to fit JavaScript safe integers), you can allocate a wider `TimeStampLength` so leading timestamp bits remain `0` for decades—just make sure **enough bits remain for the sequence segment to handle peak traffic within a single time slice**.

#### 3. WorkerId Bits (3 - 10 bit)

Identifies the worker node. Allowed bit width is `3 ~ 10` bits, supporting node IDs in `0 ~ (1 << WorkIdLength) - 1` (or `1 ~ (1 << WorkIdLength) - 1` if starting from `1`):

| Bit Width | Allowed ID Range | Max Slots (0-based / 1-based) |
| :-------: | :--------------: | :---------------------------: |
| 3 bit | `0 ~ 7` | 8 / 7 nodes |
| 4 bit | `0 ~ 15` | 16 / 15 nodes |
| 5 bit | `0 ~ 31` | 32 / 31 nodes |
| 6 bit | `0 ~ 63` | 64 / 63 nodes |
| 7 bit | `0 ~ 127` | 128 / 127 nodes |
| 8 bit | `0 ~ 255` | 256 / 255 nodes |
| 9 bit | `0 ~ 511` | 512 / 511 nodes |
| 10 bit | `0 ~ 1023` | 1024 / 1023 nodes |

> Because ungraceful crashes hold a slot until the heartbeat expiry window elapses, provision `[ServiceMinWorkId, ServiceMaxWorkId]` with at least **2x your peak concurrent instances** for smooth rotation during restarts and rolling upgrades.

#### 4. Clock-Rollback Toggle Bit (1 bit)

A 1-bit flag initialized to `TimeBackBitValue` (`0` or `1`, default `0`). Whenever the system clock moves behind the last issued time slice, this bit flips via XOR (`0 -> 1` or `1 -> 0`) and an error log is emitted, allowing generation to continue without blocking.

> **Note**: Due to the 1-bit state space, **at most one clock rollback is tolerated within the same time slice**.

#### 5. Sequence Bits (Remaining bits, at least 1 bit)

Auto-incrementing counter per worker per time slice, ranging in `[0, (1 << seqLength) - 1]`:

```text
seqLength = 63 - TimeStampLength - WorkIdLength - 1 (TimeBack) - EndBitsLength
```

For example, with `TimeUnit = Second`, `TimeStampLength = 40`, `WorkIdLength = 6`, and `EndBitsLength = 1`, `seqLength = 63 - 40 - 6 - 1 - 1 = 15` bits, yielding up to `2^15 = 32,768` IDs per second per node (`0 ~ 32767`).

#### 6. Optional Reserved Bits (0 - 5 bit)

Fixed trailing bits at the lowest positions (`0 ~ 5` bits; set `0` to disable, recommended `1` bit with value `0`). Useful for:

- Changing bit widths in the future by setting a distinct `EndBitsValue` to guarantee zero collisions with historical IDs;
- Migrating to or from another ID generator without overlap;
- Tagging distinct datacenters or environments.

### 4.2 Usable Lifespan Reference by Time Unit

**Millisecond (`TimeUnitMillisecond = 1`)**

| 41 bit | 42 bit | 43 bit | 44 bit | 45 bit | 46 bit | 47 bit | 48 bit | 49 bit | 55 bit |
| :----- | :----- | :----- | :----- | :----- | :----- | :----- | :----- | :----- | :----- |
| ~69.7 yrs | ~139 yrs | ~278 yrs | ~557 yrs | ~1,115 yrs | ~2,231 yrs | ~4,462 yrs | ~8,925 yrs | ~17,851 yrs | ~1,142,465 yrs |

**Second (`TimeUnitSecond = 2`)**

| 31 bit | 32 bit | 33 bit | 34 bit | 35 bit | 36 bit | 37 bit | 38 bit | 39 bit | 55 bit |
| :----- | :----- | :----- | :----- | :----- | :----- | :----- | :----- | :----- | :----- |
| ~68 yrs | ~136 yrs | ~272 yrs | ~544 yrs | ~1,089 yrs | ~2,179 yrs | ~4,358 yrs | ~8,716 yrs | ~17,432 yrs | ~1,142,465,658 yrs |

**Minute (`TimeUnitMinute = 3`)**

| 25 bit | 26 bit | 27 bit | 28 bit | 29 bit | 30 bit | 31 bit | 32 bit | 33 bit | 50 bit |
| :----- | :----- | :----- | :----- | :----- | :----- | :----- | :----- | :----- | :----- |
| ~63 yrs | ~127 yrs | ~255 yrs | ~510 yrs | ~1,021 yrs | ~2,042 yrs | ~4,085 yrs | ~8,171 yrs | ~16,343 yrs | ~2,142,123,110 yrs |

**Hour (`TimeUnitHour = 4`)**

| 19 bit | 20 bit | 21 bit | 22 bit | 23 bit | 24 bit | 25 bit | 26 bit | 27 bit | 45 bit |
| :----- | :----- | :----- | :----- | :----- | :----- | :----- | :----- | :----- | :----- |
| ~59 yrs | ~119 yrs | ~239 yrs | ~478 yrs | ~957 yrs | ~1,915 yrs | ~3,830 yrs | ~7,660 yrs | ~15,321 yrs | ~4,016,480,832 yrs |

**Day (`TimeUnitDay = 5`)**

| 15 bit | 16 bit | 17 bit | 18 bit | 19 bit | 20 bit | 21 bit | 22 bit | 23 bit | 40 bit |
| :----- | :----- | :----- | :----- | :----- | :----- | :----- | :----- | :----- | :----- |
| ~89 yrs | ~179 yrs | ~359 yrs | ~718 yrs | ~1,436 yrs | ~2,872 yrs | ~5,745 yrs | ~11,491 yrs | ~22,982 yrs | ~3,012,360,624 yrs |

### 4.3 JavaScript Safe Integer Compatibility

JavaScript's `Number.MAX_SAFE_INTEGER` is $2^{53} - 1 = 9007199254740991$ (values above $2^{53} = 9007199254740992$ lose precision).

Because Raindrop places the timestamp in the most significant bits, keeping the top 10 timestamp bits at `0` keeps the generated 64-bit integer within 53 bits. Choose `TimeStampLength` so that `TimeStampLength - (63 - 53)` still covers your desired lifespan:

- **Millisecond unit**: set `TimeStampLength >= 50` (lower 40 bits stay within JS safe integers for **~34.8 years**, leaving `13` bits for WorkerId, TimeBack, Sequence, and EndBits).
- **Second unit**: set `TimeStampLength >= 40` (lower 30 bits stay within JS safe integers for **~34 years**, leaving a generous `23` bits for WorkerId, Sequence, etc.).

---

## 5. WorkerId Coordination, Heartbeat & Graceful Shutdown

1. **Node Identifier (`workerCode`)**:
   Automatically assembled at startup from host metadata:
   ```text
   {LocalIP}#{ServicePort}#{TimeUnit}#{FirstMacAddr}
   ```
2. **Idle Slot Detection & Fair Rotation**:
   - Uses the **database clock `NOW()`** as the single source of truth to eliminate cross-node clock skew when evaluating expired slots.
   - Base expiry threshold is **120 seconds** (`4 * 30s` heartbeat intervals). For minute, hour, and day units, an additional safety buffer of 1 minute, 1 hour, or 24 hours is added to prevent slot reuse within the same time slice.
   - Idle slots are queried ordered by `heartbeat_time ASC` (least recently used first) and claimed via optimistic-locking CAS (`version`).
3. **Heartbeat Renewal & 90-Second Lease Circuit Breaker**:
   - A background goroutine updates `heartbeat_time` every **30 seconds**.
   - Locally, Raindrop enforces a **90-second** monotonic lease deadline (`120s` expiry window minus `30s` safety buffer, immune to NTP wall-clock jumps). If a heartbeat fails due to version mismatch or cannot be renewed within 90 seconds, generation immediately stops and returns `consts.ErrMsgWorkerLeaseLost`.
4. **Startup Activation Retry**:
   - During rolling updates when slots are momentarily exhausted, configure `WorkerActivateTimeout` (or pass a `ctx` with a deadline) together with `WorkerActivateRetryInterval` (default `2s`) to retry automatically.
5. **Graceful Shutdown (`Close`) & Fast Reuse**:
   - Call `raindrop.Close(ctx)` before process exit to invalidate the local lease, stop the heartbeat goroutine, and drain in-flight calls. In millisecond/second modes (provided no clock rollback occurred during the lease), Raindrop waits past the maximum issued time slice, releases the slot in the DB (rolling `heartbeat_time` back by 50s—leaving a 70s cross-node clock-skew cooldown relative to the 120s expiry window and preventing queue-jumping ahead of cold slots), and closes the connection pool.
   - With `PriorityEqualCodeWorkId = true` (effective in millisecond/second modes), a gracefully closed node can immediately reclaim its previous `WorkerId` on restart; if the previous slot is still active, it safely falls back to free slots.
6. **Range Isolation**:
   - Multiple datacenters or service clusters sharing one worker table can isolate their slots by configuring non-overlapping `[ServiceMinWorkId, ServiceMaxWorkId]` ranges.

---

## 6. Configuration Reference

Defined in `config.RainDropConfig` ([config/config.go](./config/config.go)):

| Field | Type | Required | Default | Description |
| :--- | :--- | :---: | :---: | :--- |
| `IdMode` | `string` | No | `"snowflake"` | ID generation mode (case-insensitive). Currently only `snowflake` is supported (`numbersection` returns an error) |
| `DbConfig.DbType` | `string` | No | `"mysql"` | Database type (case-insensitive): `mysql` or `postgresql` |
| `DbConfig.DbUrl` | `string` | **Yes** | — | Database connection string.<br>MySQL: `user:pass@tcp(127.0.0.1:3306)/dbname?charset=utf8mb4&parseTime=True&loc=Local`<br>PostgreSQL: `postgres://...`, `postgresql://...`, or libpq `host=... port=... user=... password=... dbname=...` |
| `DbConfig.TableName` | `string` | No | `"soc_raindrop_worker"` | Custom worker table name; must match `^[a-zA-Z_][a-zA-Z0-9_]{0,50}$` |
| `Logger` | `logger.ILogger` | No | Default stdout logger | Custom logger implementation; defaults to a colored `Info`-level stdout logger |
| `ServicePort` | `int` | No | `0` | Service listening port (`0 ~ 65535`), included in `workerCode` |
| `PriorityEqualCodeWorkId` | `bool` | No | `false` | In millisecond/second modes, prefer reusing the previous slot with the same `code` if it has expired or was gracefully released via `Close` |
| `TimeUnit` | `consts.TimeUnit` | **Yes** | — | Timestamp unit: `1` ms, `2` s, `3` min, `4` hr, `5` day |
| `StartTimeStamp` | `time.Time` | **Yes** | — | Epoch start time; must be non-zero, `<= time.Now()`, and within `TimeStampLength` capacity |
| `TimeStampLength` | `int` | **Yes** | — | Timestamp bit width within the allowed range for the selected `TimeUnit` (see Section 4.1) |
| `WorkIdLength` | `int` | **Yes** | — | WorkerId bit width (`3 ~ 10` bits) |
| `ServiceMinWorkId` | `int64` | **Yes*** | `0` | Minimum allowed WorkerId; must satisfy `0 <= ServiceMinWorkId <= ServiceMaxWorkId <= (1<<WorkIdLength)-1` |
| `ServiceMaxWorkId` | `int64` | **Yes*** | `0` | Maximum allowed WorkerId (note: Go zero value is `0`; omitting it restricts allocation to slot `0` only) |
| `TimeBackBitValue` | `int` | No | `0` | Initial value of the clock-rollback toggle bit (`0` or `1`) |
| `EndBitsLength` | `int` | No | `0` | Optional trailing reserved bit width (`0 ~ 5`, recommended `1`) |
| `EndBitsValue` | `int` | No | `0` | Fixed value for trailing reserved bits in `[0, (1<<EndBitsLength)-1]`; reset to `0` when `EndBitsLength == 0` |
| `WorkerActivateTimeout` | `time.Duration` | No | `0` | Max duration to retry when no free worker slot is available (`>= 0`); `0` with no `ctx` deadline disables retry |
| `WorkerActivateRetryInterval` | `time.Duration` | No | `2s` | Polling interval between activation retries (`>= 0`) |

> \* Note: Because Go initializes omitted `int64` fields to `0`, leaving both `ServiceMinWorkId` and `ServiceMaxWorkId` unset passes validation with only a single slot (`[0, 0]`). Always set both explicitly in production (e.g., `WorkIdLength: 5, ServiceMinWorkId: 1, ServiceMaxWorkId: 31`).

---

## 7. Integration Guide

### 7.1 Installation

```bash
go get github.com/treeyh/raindrop
```

### 7.2 Quick Start (MySQL / PostgreSQL)

The following example initializes Raindrop, generates unique IDs, and gracefully releases the worker slot on exit:

```go
package main

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/treeyh/raindrop"
	"github.com/treeyh/raindrop/config"
	"github.com/treeyh/raindrop/consts"
)

func main() {
	ctx := context.Background()

	conf := config.RainDropConfig{
		IdMode: consts.IdModeSnowflake,
		DbConfig: config.RainDropDbConfig{
			// MySQL example:
			DbType: consts.DbTypeMySql,
			DbUrl:  "root:password@tcp(127.0.0.1:3306)/raindrop_db?charset=utf8mb4&parseTime=True&loc=Local",

			// For PostgreSQL, use:
			// DbType: consts.DbTypePostgreSQL,
			// DbUrl:  "postgres://postgres:password@127.0.0.1:5432/raindrop_db?sslmode=disable",

			// Optional: custom table name (defaults to soc_raindrop_worker)
			TableName: "soc_raindrop_worker",
		},
		ServicePort:                 8080,
		TimeUnit:                    consts.TimeUnitSecond,
		StartTimeStamp:              time.Date(2024, 1, 1, 0, 0, 0, 0, time.Local),
		TimeStampLength:             40, // JS 53-bit safe for ~34 years
		WorkIdLength:                5,  // Supports up to 31 nodes (1..31)
		ServiceMinWorkId:            1,
		ServiceMaxWorkId:            31,
		PriorityEqualCodeWorkId:     true,
		TimeBackBitValue:            0,
		EndBitsLength:               1,
		EndBitsValue:                0,
		WorkerActivateTimeout:       30 * time.Second,
		WorkerActivateRetryInterval: 2 * time.Second,
	}

	// Initialize Raindrop (panics on invalid config, DB failure, clock skew > 30s, or no free worker)
	raindrop.Init(ctx, conf)

	// Gracefully release the worker slot and close DB pool on shutdown
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := raindrop.Close(closeCtx); err != nil {
			log.Printf("raindrop close error: %v", err)
		}
	}()

	// Generate a globally unique trending ID
	id, err := raindrop.NewId()
	if err != nil {
		log.Fatalf("generate id failed: %v", err)
	}
	fmt.Println("generated id:", id)

	// Generate an ID with context support (timeout / cancellation / tracing)
	reqCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	id2, err := raindrop.NewIdContext(reqCtx)
	if err != nil {
		log.Fatalf("generate id with context failed: %v", err)
	}
	fmt.Println("generated id2:", id2)
}
```

### 7.3 Per-Code Independent Sequences

Use `NewIdByCode` / `NewIdContextByCode` when different business domains (e.g., orders, payments, users) need independent sequence spaces without competing for the same per-time-slice quota:

```go
orderID, err := raindrop.NewIdByCode("order")
if err != nil {
	log.Fatalf("generate order id failed: %v", err)
}

paymentID, err := raindrop.NewIdContextByCode(ctx, "payment")
if err != nil {
	log.Fatalf("generate payment id failed: %v", err)
}
```

> **Note**: `NewIdByCode` guarantees uniqueness **within the same `code`**. Different codes may generate identical numeric values in the same time slice (suitable for separate tables/domains).

### 7.4 Custom Logger Integration

Raindrop exposes [logger.ILogger](./logger/logger.go) and [logger.IWriter](./logger/logger.go) so you can plug in your application's logging library (`zap`, `slog`, `zerolog`, `logrus`, etc.):

**Option 1: Implement `logger.IWriter` (minimal)**

```go
type stdWriter struct{}

func (w *stdWriter) Printf(ctx context.Context, msg string, data ...interface{}) {
	log.Printf("%s %v", msg, data)
}

conf.Logger = logger.New(&stdWriter{}, logger.Info, false)
```

**Option 2: Implement `logger.ILogger`**

Implement `LogMode`, `GetLogLevel`, `Debug`, `Info`, `Warn`, `Error`, and `Fatal`, then assign the instance to `conf.Logger`.

> Note: `Init` calls `Logger.Fatal` on unrecoverable errors. Make sure your custom `Fatal` implementation halts initialization (the default implementation calls `panic(msg)`).

### 7.5 Database Table Initialization & Manual DDL

On `raindrop.Init`, Raindrop checks whether the configured worker table exists:

- **Table does not exist**: Automatically and idempotently creates the table and seeds all worker rows in `[ServiceMinWorkId, ServiceMaxWorkId]` (safe under concurrent cold starts).
- **Table exists and has rows in range**: Skips DDL and inserts completely, compatible with least-privilege database accounts without DDL permissions.
- **Table exists but range is empty**: Idempotently seeds missing rows in `[ServiceMinWorkId, ServiceMaxWorkId]`.

If DDL is prohibited in production or you need to **expand worker slots in an existing table**, refer to the bundled SQL scripts:

- MySQL: [sql/init_mysql.sql](./sql/init_mysql.sql)
- PostgreSQL: [sql/init_postgresql.sql](./sql/init_postgresql.sql)

### 7.6 Public API Reference

All public entry points live in `package raindrop` ([raindrop.go](./raindrop.go)):

| Function Signature | Description |
| :--- | :--- |
| `Init(ctx context.Context, conf config.RainDropConfig)` | Initializes the generator and starts the background heartbeat goroutine; calls `Logger.Fatal` (default `panic`) on failure |
| `NewId() (int64, error)` | Generates a globally unique ID using `context.Background()` |
| `NewIdContext(ctx context.Context) (int64, error)` | Generates a globally unique ID with context cancellation/timeout support |
| `NewIdByCode(code string) (int64, error)` | Generates an ID unique within the given business `code` |
| `NewIdContextByCode(ctx context.Context, code string) (int64, error)` | Generates an ID unique within `code` with context support |
| `Close(ctx context.Context) error` | Gracefully stops generation and heartbeats, releases the DB slot, and closes the DB pool (idempotent) |

### 7.7 Common Errors

Error values are defined in [consts/errors.go](./consts/errors.go):

| Error | Cause & Recommended Action |
| :--- | :--- |
| `consts.ErrMsgDatabaseServerTimeInterval` | Clock skew between app and DB exceeds 30s; verify NTP/Chrony synchronization |
| `consts.ErrMsgWorkersNotAvailable` | No free worker slots in `[ServiceMinWorkId, ServiceMaxWorkId]`; expand slot capacity or configure `WorkerActivateTimeout` |
| `consts.ErrMsgWorkerLeaseLost` | Heartbeat renewal failed due to slot takeover or exceeded the 90s lease deadline; inspect DB connectivity, alert, and re-initialize or restart the instance |
| `consts.ErrMsgIdSeqReachesMaxValueError` | Sequence exhausted within a minute/hour/day time slice; reduce `TimeStampLength` or `WorkIdLength` to allocate more sequence bits, or use a finer `TimeUnit` |
| `consts.ErrMsgTimeStampOutOfRangeError` | Current time is earlier than `StartTimeStamp` or exceeds `TimeStampLength` capacity |
| `consts.ErrMsgStartTimeStampError` | `StartTimeStamp` is zero or later than the current time |

---

## 8. Production Best Practices

1. **Provision 2x Worker Slots**: If a container crashes ungracefully (e.g., OOMKill / `SIGKILL`), its slot remains reserved for 120 seconds (longer for coarse time units). Sizing `[ServiceMinWorkId, ServiceMaxWorkId]` to at least 2x your peak replica count prevents startup contention during rolling deploys.
2. **Always Call `Close(ctx)` on Shutdown**: Invoke `raindrop.Close(ctx)` inside your graceful shutdown hook (`SIGINT`/`SIGTERM`), paired with `PriorityEqualCodeWorkId: true` or `WorkerActivateTimeout`, for seamless rolling restarts.
3. **Manual Insert Required When Scaling Slot Limits**: Once the table exists and is non-empty, increasing `ServiceMaxWorkId` does not automatically insert new rows. Pre-insert new `id` rows with a past `heartbeat_time` (e.g., `'2023-01-01 00:00:00'`).
4. **Verify Per-Slice Throughput**: When increasing `TimeStampLength` (e.g., for JS 53-bit safety) or using minute/hour/day units, ensure `2^seqLength` comfortably exceeds your peak per-node QPS.
5. **Process-Wide Singleton**: The current version uses a package-level singleton; call `Init` once per process (re-calling `Init` stops the previous heartbeat before switching configuration).
6. **Protect ID Uniqueness During Layout Changes**: If you ever need to change bit-width settings after IDs have already been issued, assign a new `EndBitsValue` to isolate the new ID space from historical IDs.

---

## 9. Running Tests

**Offline unit tests** (main module, no external database required):

```bash
go test -race -shuffle=on ./...
```

**Database integration tests** (located in the standalone [tests/](./tests/) submodule; configured via `tests/test_config.local.json` or environment variables, with environment variables taking precedence):

```bash
cd tests
cp test_config.example.json test_config.local.json
# Edit test_config.local.json with your test DB credentials (gitignored via tests/.gitignore)
go test -v -run 'TestMySqlDb_GetNowTime|TestGetDefaultWorkerId|TestMultipleGetWorkerId|TestSimpleNewIdByCode' .
```

Or pass credentials directly via environment variables (or set `RAINDROP_TEST_CONFIG` to a custom JSON path):

```bash
cd tests
RAINDROP_TEST_DB_TYPE=postgresql \
RAINDROP_TEST_DB_URL="postgres://user:password@127.0.0.1:5432/raindrop_test?sslmode=disable" \
RAINDROP_TEST_TABLE_NAME=soc_raindrop_worker \
go test -v -run 'TestGetDefaultWorkerId|TestMultipleGetWorkerId|TestSimpleNewIdByCode' .
```

Supported `RAINDROP_TEST_DB_TYPE` values: `mysql`, `postgresql`. `RAINDROP_TEST_TABLE_NAME` is optional (defaults to `soc_raindrop_worker`). Note: `tests/new_id_test.go` includes long-running stress/soak tests (`TestSimpleLongTimeNewId`, `TestBenchmarkNewId`, `TestTicketInterval`), so run targeted tests via `-run`.

---

## 10. License

This project is licensed under the [MIT License](./LICENSE).
