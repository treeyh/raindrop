# Raindrop（雨滴 ID 生成器）

简体中文 | [English](./README_en.md)

[![MIT license](https://img.shields.io/badge/license-MIT-brightgreen.svg)](./LICENSE)
[![Go Version](https://img.shields.io/badge/Go-1.24%2B-00ADD8?logo=go)](./go.mod)

**Raindrop（雨滴）** 是一个面向 Go 服务的轻量级、嵌入式分布式趋势递增 64 位唯一 ID 生成库。

依托业务现有的关系型数据库（MySQL / PostgreSQL）自动分配与维护 `WorkerId`，无需引入 ZooKeeper、etcd 等额外协调中间件；发号过程完全在本地进程内存中完成，零 RPC 开销，天然适配 Docker 与 Kubernetes 容器动态扩缩容场景。

---

## 目录

- [1. 背景与设计目标](#1-背景与设计目标)
- [2. 核心特性](#2-核心特性)
- [3. 运行前置条件](#3-运行前置条件)
- [4. 类雪花模式位定义](#4-类雪花模式位定义)
  - [4.1 位段详细说明](#41-位段详细说明)
  - [4.2 各时间单位可用年限参考](#42-各时间单位可用年限参考)
  - [4.3 兼容 JavaScript 最大安全整数建议](#43-兼容-javascript-最大安全整数建议)
- [5. WorkerId 协调、心跳与优雅关闭机制](#5-workerid-协调心跳与优雅关闭机制)
- [6. 配置项说明](#6-配置项说明)
- [7. 接入集成指南](#7-接入集成指南)
  - [7.1 安装](#71-安装)
  - [7.2 快速开始（MySQL / PostgreSQL）](#72-快速开始mysql--postgresql)
  - [7.3 按业务编号独立发号](#73-按业务编号独立发号)
  - [7.4 自定义日志接入](#74-自定义日志接入)
  - [7.5 数据库表初始化与手工建表](#75-数据库表初始化与手工建表)
  - [7.6 公开 API 一览](#76-公开-api-一览)
  - [7.7 常见错误说明](#77-常见错误说明)
- [8. 生产运维与最佳实践](#8-生产运维与最佳实践)
- [9. 运行测试](#9-运行测试)
- [10. 开源协议](#10-开源协议)

---

## 1. 背景与设计目标

在分布式系统中，业务常需要生成全局唯一且趋势递增的数值 ID。常见方案包括：

1. 数据库自增 ID；
2. UUID / GUID；
3. 当前毫秒时间戳拼接随机数；
4. Redis 自增发号；
5. 基于数据库号段（Segment）发号；
6. Twitter Snowflake（雪花）算法。

上述方案各有取舍：数据库/Redis 强依赖中心节点或网络往返，UUID 无序不利于 B+Tree 索引，原生 Snowflake 需要人工或外部注册中心管理 `WorkerId` 且对时钟回拨与前端 JS 精度不够友好。

**Raindrop** 计划支持**类雪花算法（`snowflake`）**与**号段模式（`numbersection`）**两种策略（**当前版本已完整实现 `snowflake` 模式**，`numbersection` 仍在规划中）。通过将发号器以 Go 库形式内嵌至业务进程（亦可在外层封装 HTTP/gRPC 作为独立发号服务），在保证低延迟与高吞吐的同时，解决容器化部署下的 `WorkerId` 自动管理与时钟容错问题。

---

## 2. 核心特性

- **零 RPC 嵌入式发号**：以 Go 包集成在服务进程内部，本地内存位运算生成 `int64` 正整数，无远程调用链路损耗。
- **WorkerId 自动分配与容器友好**：基于 **MySQL** 或 **PostgreSQL** 实现乐观锁抢占、公平轮转与定时心跳保活，无需额外中间件，天然适配 Docker / Kubernetes 动态扩缩容与滚动发布。
- **灵活可配的 64 位位宽布局**：支持毫秒、秒、分钟、小时、天 5 种时间粒度，可自定义时间戳位、WorkerId 位与尾位长度，轻松适配不同 QPS、使用年限以及 JavaScript 53 位安全整数限制。
- **时钟回拨容错**：内置 1 bit 时间回拨轮转位，单次时钟回拨时自动翻转继续发号，避免服务抖动（同一时间片内仅允许回拨一次）。
- **租约安全熔断（防脑裂）**：后台每 30 秒续期心跳，本地维护 90 秒单调时钟租约截止时间；若心跳持续失败或槽位被抢占，立即熔断拒绝发号并返回 `consts.ErrMsgWorkerLeaseLost`。
- **优雅关闭与槽位释放**：提供 `raindrop.Close(ctx)`，停机时立即停止发号与心跳、排空在途请求，并在毫秒/秒粒度下安全跨过已发号时间片后主动释放数据库槽位及关闭连接池。
- **按业务编号序列隔离**：支持 `NewIdByCode` / `NewIdContextByCode`，不同业务编号独立维护锁、时间序列、回拨位与流水号，容量互不挤占。
- **可选尾部预留位**：支持 `0 ~ 5` bit 固定预留尾位，适用于未来调整位宽、平滑切换其他发号器或标识不同数据中心。
- **幂等自动建表与凭据脱敏**：首次启动自动检测并幂等建表/初始化槽位，启动日志自动脱敏数据库连接串密码。

---

## 3. 运行前置条件

- **Go 版本**：Go `1.24` 及以上。
- **时间同步**：应用服务器与数据库服务器必须开启 NTP / Chrony 时间同步。启动时会校验应用与数据库的时间差，若超过 **30 秒** 将直接中止初始化（`panic`）。
- **数据库**：支持 **MySQL** 与 **PostgreSQL**。发号器仅在启动抢占与每 30 秒一次的主键心跳更新时访问数据库（MySQL 侧最大连接池限制为 `MaxOpenConns=3, MaxIdleConns=2`），对数据库负载极低。

---

## 4. 类雪花模式位定义

原生 Twitter Snowflake 的 64 位布局如下：

| 1 bit | 41 bit | 5 bit | 5 bit | 12 bit |
| :---- | :----- | :---- | :---- | :----- |
| 符号位 `0` | 毫秒级时间戳 | 数据中心 ID | WorkerId | 毫秒内流水号 |

Raindrop 类雪花模式同样为 64 位有符号正整数（有效位宽 63 bit），结构高度可配置：

| 1 bit | `[15 - 55]` bit | `[3 - 10]` bit | 1 bit | 剩余长度（`>= 1` bit） | `[0 - 5]` bit |
| :---- | :-------------- | :------------- | :---- | :--------------------- | :------------ |
| 符号位 `0` | 时间戳（`TimeStamp`） | 节点位（`WorkerId`） | 时间回拨轮转位（`TimeBack`） | 时间片内流水号（`Sequence`） | 可选预留位（`EndBits`） |

### 4.1 位段详细说明

#### 1. 符号位（1 bit）

固定为 `0`，确保生成的 `int64` 恒为正数。

#### 2. 时间戳位（15 - 55 bit）

记录当前时间相对 `StartTimeStamp` 换算到目标 `TimeUnit` 后的差值。目前支持 5 种时间单位，各自允许的 `TimeStampLength` 范围及流水号耗尽策略如下：

| `TimeUnit` 值 | 常量 | 时间单位 | `TimeStampLength` 允许范围 | 流水号耗尽时的行为 |
| :---: | :--- | :---: | :---: | :--- |
| `1` | `consts.TimeUnitMillisecond` | 毫秒 | `[41, 55]` | 短暂等待下一毫秒（支持 `ctx.Done()` 与租约熔断） |
| `2` | `consts.TimeUnitSecond` | 秒 | `[31, 55]` | 短暂等待下一秒（支持 `ctx.Done()` 与租约熔断） |
| `3` | `consts.TimeUnitMinute` | 分钟 | `[25, 50]` | 不等待，直接返回 `consts.ErrMsgIdSeqReachesMaxValueError` |
| `4` | `consts.TimeUnitHour` | 小时 | `[19, 45]` | 不等待，直接返回 `consts.ErrMsgIdSeqReachesMaxValueError` |
| `5` | `consts.TimeUnitDay` | 天 | `[15, 40]` | 不等待，直接返回 `consts.ErrMsgIdSeqReachesMaxValueError` |

> 若希望生成的 ID 数值更小（如适配前端 JavaScript），可以适当增大 `TimeStampLength`（利用高位补零压缩低位总宽），但务必**为流水号位留足长度，避免单时间片内流水号耗尽**。

#### 3. WorkerId 位（3 - 10 bit）

用于标识工作节点，长度支持 `3 ~ 10` bit。配置校验允许的节点 ID 范围为 `0 ~ (1 << WorkIdLength) - 1`（习惯从 `1` 开始分配时可用 `1 ~ (1 << WorkIdLength) - 1`）：

| 位宽 | 允许 ID 范围 | 最大槽位数（从 0 起 / 从 1 起） |
| :--: | :----------: | :-----------------------------: |
| 3 bit | `0 ~ 7` | 8 / 7 节点 |
| 4 bit | `0 ~ 15` | 16 / 15 节点 |
| 5 bit | `0 ~ 31` | 32 / 31 节点 |
| 6 bit | `0 ~ 63` | 64 / 63 节点 |
| 7 bit | `0 ~ 127` | 128 / 127 节点 |
| 8 bit | `0 ~ 255` | 256 / 255 节点 |
| 9 bit | `0 ~ 511` | 512 / 511 节点 |
| 10 bit | `0 ~ 1023` | 1024 / 1023 节点 |

> 由于心跳超时回收窗口的存在，建议将 `[ServiceMinWorkId, ServiceMaxWorkId]` 的槽位总数配置为**实际并发服务节点数的 2 倍及以上**，以便重启与滚动升级时平稳轮转。

#### 4. 时间回拨轮转位（1 bit）

固定 1 bit，初始值由 `TimeBackBitValue` 指定（`0` 或 `1`，默认 `0`）。当检测到系统时钟早于上一次发号时间片时，该位自动执行异或翻转（`0 -> 1` 或 `1 -> 0`），并记录错误日志，从而在不阻塞业务的前提下继续生成不重复的 ID。

> **注意**：受限于 1 bit 状态空间，**同一时间片内不允许连续回拨两次**。

#### 5. 流水号位（剩余长度，至少 1 bit）

同一节点、同一时间片内的自增序号，取值范围 `[0, (1 << seqLength) - 1]`，长度计算公式为：

```text
seqLength = 63 - TimeStampLength - WorkIdLength - 1 (时间回拨位) - EndBitsLength
```

例如：`TimeUnit = 秒`、`TimeStampLength = 40`、`WorkIdLength = 6`、`EndBitsLength = 1` 时，`seqLength = 63 - 40 - 6 - 1 - 1 = 15` bit，单节点每秒最多可生成 `2^15 = 32,768` 个 ID（序号 `0 ~ 32767`）。

#### 6. 可选预留位（0 - 5 bit）

位于 ID 最低位，长度范围 `0 ~ 5` bit（为 `0` 时不占位，建议设为 `1` bit 且值为 `0`）。典型用途包括：

- 未来调整各位段长度时，更改该固定位的值，确保新旧规则生成的 ID 绝不碰撞；
- 迁移或切换至其他 ID 生成器时，通过区分该位避免冲突；
- 作为多数据中心或多环境的静态标识位。

### 4.2 各时间单位可用年限参考

**毫秒（`TimeUnitMillisecond = 1`）**

| 41 bit | 42 bit | 43 bit | 44 bit | 45 bit | 46 bit | 47 bit | 48 bit | 49 bit | 55 bit |
| :----- | :----- | :----- | :----- | :----- | :----- | :----- | :----- | :----- | :----- |
| ~69.7 年 | ~139 年 | ~278 年 | ~557 年 | ~1,115 年 | ~2,231 年 | ~4,462 年 | ~8,925 年 | ~17,851 年 | ~1,142,465 年 |

**秒（`TimeUnitSecond = 2`）**

| 31 bit | 32 bit | 33 bit | 34 bit | 35 bit | 36 bit | 37 bit | 38 bit | 39 bit | 55 bit |
| :----- | :----- | :----- | :----- | :----- | :----- | :----- | :----- | :----- | :----- |
| ~68 年 | ~136 年 | ~272 年 | ~544 年 | ~1,089 年 | ~2,179 年 | ~4,358 年 | ~8,716 年 | ~17,432 年 | ~1,142,465,658 年 |

**分钟（`TimeUnitMinute = 3`）**

| 25 bit | 26 bit | 27 bit | 28 bit | 29 bit | 30 bit | 31 bit | 32 bit | 33 bit | 50 bit |
| :----- | :----- | :----- | :----- | :----- | :----- | :----- | :----- | :----- | :----- |
| ~63 年 | ~127 年 | ~255 年 | ~510 年 | ~1,021 年 | ~2,042 年 | ~4,085 年 | ~8,171 年 | ~16,343 年 | ~2,142,123,110 年 |

**小时（`TimeUnitHour = 4`）**

| 19 bit | 20 bit | 21 bit | 22 bit | 23 bit | 24 bit | 25 bit | 26 bit | 27 bit | 45 bit |
| :----- | :----- | :----- | :----- | :----- | :----- | :----- | :----- | :----- | :----- |
| ~59 年 | ~119 年 | ~239 年 | ~478 年 | ~957 年 | ~1,915 年 | ~3,830 年 | ~7,660 年 | ~15,321 年 | ~4,016,480,832 年 |

**天（`TimeUnitDay = 5`）**

| 15 bit | 16 bit | 17 bit | 18 bit | 19 bit | 20 bit | 21 bit | 22 bit | 23 bit | 40 bit |
| :----- | :----- | :----- | :----- | :----- | :----- | :----- | :----- | :----- | :----- |
| ~89 年 | ~179 年 | ~359 年 | ~718 年 | ~1,436 年 | ~2,872 年 | ~5,745 年 | ~11,491 年 | ~22,982 年 | ~3,012,360,624 年 |

### 4.3 兼容 JavaScript 最大安全整数建议

JavaScript `Number` 类型的最大安全整数为 $2^{53} - 1 = 9007199254740991$（超过 $2^{53} = 9007199254740992$ 将发生精度丢失）。

由于 Raindrop 将时间戳置于最高有效位，只要时间戳实际数值的高位保持为 `0`，整个 64 位整数即可落在 53 位精度以内。通过增大 `TimeStampLength`，只需确保 `TimeStampLength - (63 - 53)` 位仍满足预期业务年限即可：

- **毫秒粒度**：建议 `TimeStampLength >= 50`（低 40 位约 **34.8 年** 内不超过 JS 安全整数，剩余位宽 `63 - 50 = 13` bit 分配给 WorkerId、回拨位、流水号与预留位）。
- **秒粒度**：建议 `TimeStampLength >= 40`（低 30 位约 **34 年** 内不超过 JS 安全整数，剩余 `23` bit 可分配给 WorkerId、流水号等，空间非常充裕）。

---

## 5. WorkerId 协调、心跳与优雅关闭机制

1. **节点唯一标识（`workerCode`）**：
   启动时自动采集本机信息生成，格式为：
   ```text
   {内网IP}#{ServicePort}#{TimeUnit}#{首个网卡MAC地址}
   ```
2. **空闲槽位判定与公平轮转**：
   - 统一以 **数据库时钟 `NOW()`** 计算空闲判定阈值，消除多节点时钟偏差影响。
   - 基础回收窗口为 **120 秒**（`4 * 30s` 心跳周期）；对于分钟、小时、天粒度，额外增加 1 分钟、1 小时、24 小时安全缓冲，防止同一时间片内槽位被其他节点复用导致 ID 碰撞。
   - 查询空闲槽位按 `heartbeat_time ASC` 排序，最久未使用的槽位优先被抢占，并使用 `version` 乐观锁 CAS 防止并发冲突。
3. **心跳续约与 90 秒租约熔断**：
   - 激活成功后，后台协程每 **30 秒** 更新一次 `heartbeat_time`。
   - 本地同时维护 **90 秒** 单调时钟租约有效期（`120s` 回收窗口扣除 `30s` 安全缓冲，免疫墙上时钟跳变）。一旦心跳续期失配（槽位被抢占）或连续失败超过 90 秒，立即停止发号并返回 `consts.ErrMsgWorkerLeaseLost`，杜绝脑裂产生重复 ID。
4. **启动重试等待**：
   - 当集群滚动更新暂时无空闲槽位时，可通过 `WorkerActivateTimeout`（或传入带 deadline 的 `ctx`）配合 `WorkerActivateRetryInterval`（默认 `2s`）自动轮询等待，无需业务自行重试。
5. **优雅关闭（`Close`）与快速复用**：
   - 服务退出前调用 `raindrop.Close(ctx)`：立即置租约失效、停止心跳并排空在途发号；在毫秒/秒粒度且本租约周期未发生时钟回拨时，等待严格跨过已发号最大时间片后主动释放数据库槽位（将 `heartbeat_time` 回退 50 秒，相对 120 秒过期窗口为异机保留 70 秒跨机时钟安全冷却期，避免插队至长期冷槽位前）并关闭连接池。
   - 若开启 `PriorityEqualCodeWorkId = true`（毫秒/秒粒度生效），同节点平滑重启后可零冷却直接复用先前释放的 `WorkerId`；若旧槽位仍在活跃窗口内，则安全降级选取其他空闲槽位。
6. **区间隔离**：
   - 多个数据中心或服务集群共用同一张工作节点表时，可通过配置互不重叠的 `[ServiceMinWorkId, ServiceMaxWorkId]` 实现严格隔离。

---

## 6. 配置项说明

核心配置结构为 `config.RainDropConfig`（定义见 [config/config.go](./config/config.go)）：

| 配置项 | 类型 | 必填 | 默认值 | 说明 |
| :--- | :--- | :---: | :---: | :--- |
| `IdMode` | `string` | 否 | `"snowflake"` | ID 生成模式，大小写不敏感。目前仅支持 `snowflake`（`numbersection` 暂未实现，传入将报错） |
| `DbConfig.DbType` | `string` | 否 | `"mysql"` | 数据库类型，大小写不敏感，支持 `mysql` 与 `postgresql` |
| `DbConfig.DbUrl` | `string` | **是** | — | 数据库连接串。<br>MySQL 示例：`user:pass@tcp(127.0.0.1:3306)/dbname?charset=utf8mb4&parseTime=True&loc=Local`<br>PostgreSQL 支持 `postgres://...`、`postgresql://...` 或 libpq `host=... port=... user=... password=... dbname=...` |
| `DbConfig.TableName` | `string` | 否 | `"soc_raindrop_worker"` | 自定义工作节点表名，须匹配正则 `^[a-zA-Z_][a-zA-Z0-9_]{0,50}$` |
| `Logger` | `logger.ILogger` | 否 | 默认 stdout Logger | 自定义日志实例；未传入时默认使用 `Info` 级别带颜色的标准输出 Logger |
| `ServicePort` | `int` | 否 | `0` | 服务监听端口（`0 ~ 65535`），参与生成节点标识 `workerCode` |
| `PriorityEqualCodeWorkId` | `bool` | 否 | `false` | 毫秒/秒粒度下，当同 `code` 的历史槽位已过安全窗口或经 `Close` 优雅释放时优先复用 |
| `TimeUnit` | `consts.TimeUnit` | **是** | — | 时间戳单位：`1` 毫秒、`2` 秒、`3` 分钟、`4` 小时、`5` 天 |
| `StartTimeStamp` | `time.Time` | **是** | — | 纪元起始时间，不可为零值且不得晚于当前时间，且当前时间差不得超过 `TimeStampLength` 上限 |
| `TimeStampLength` | `int` | **是** | — | 时间戳位宽，须符合对应 `TimeUnit` 的允许范围（见 4.1 节） |
| `WorkIdLength` | `int` | **是** | — | 工作节点位宽，范围 `3 ~ 10` bit |
| `ServiceMinWorkId` | `int64` | **是*** | `0` | 本服务允许分配的最小 WorkerId，须满足 `0 <= ServiceMinWorkId <= ServiceMaxWorkId <= (1<<WorkIdLength)-1` |
| `ServiceMaxWorkId` | `int64` | **是*** | `0` | 本服务允许分配的最大 WorkerId（注意：Go 零值为 `0`，若不显式设置则仅允许使用槽位 `0`） |
| `TimeBackBitValue` | `int` | 否 | `0` | 时间回拨位初始值，仅支持 `0` 或 `1` |
| `EndBitsLength` | `int` | 否 | `0` | 可选尾部预留位长度，支持 `0 ~ 5`（建议设为 `1`） |
| `EndBitsValue` | `int` | 否 | `0` | 预留位固定值，范围 `[0, (1<<EndBitsLength)-1]`；`EndBitsLength == 0` 时自动置为 `0` |
| `WorkerActivateTimeout` | `time.Duration` | 否 | `0` | 启动无空闲槽位时的最大等待重试时长（须 `>= 0`）；为 `0` 且 `ctx` 无 deadline 时不等待 |
| `WorkerActivateRetryInterval` | `time.Duration` | 否 | `2s` | 启动无空闲槽位时的重试轮询间隔（须 `>= 0`） |

> \* 注：`ServiceMinWorkId` 与 `ServiceMaxWorkId` 在 Go 中零值为 `0`。虽然 `[0, 0]` 可通过校验，但仅对应 1 个槽位；生产环境请务必显式配置（例如 `WorkIdLength: 5, ServiceMinWorkId: 1, ServiceMaxWorkId: 31`）。

---

## 7. 接入集成指南

### 7.1 安装

```bash
go get github.com/treeyh/raindrop
```

### 7.2 快速开始（MySQL / PostgreSQL）

以下示例展示如何初始化 Raindrop、生成全局唯一 ID，并在进程退出时优雅释放槽位：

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
			// MySQL 示例：
			DbType: consts.DbTypeMySql,
			DbUrl:  "root:password@tcp(127.0.0.1:3306)/raindrop_db?charset=utf8mb4&parseTime=True&loc=Local",

			// 如使用 PostgreSQL，切换为以下配置即可：
			// DbType: consts.DbTypePostgreSQL,
			// DbUrl:  "postgres://postgres:password@127.0.0.1:5432/raindrop_db?sslmode=disable",

			// 可选：自定义表名，默认为 soc_raindrop_worker
			TableName: "soc_raindrop_worker",
		},
		ServicePort:                 8080,
		TimeUnit:                    consts.TimeUnitSecond,
		StartTimeStamp:              time.Date(2024, 1, 1, 0, 0, 0, 0, time.Local),
		TimeStampLength:             40, // 兼容 JS 53-bit 安全整数（约 34 年）
		WorkIdLength:                5,  // 支持最多 31 个节点（1~31）
		ServiceMinWorkId:            1,
		ServiceMaxWorkId:            31,
		PriorityEqualCodeWorkId:     true,
		TimeBackBitValue:            0,
		EndBitsLength:               1,
		EndBitsValue:                0,
		WorkerActivateTimeout:       30 * time.Second,
		WorkerActivateRetryInterval: 2 * time.Second,
	}

	// 初始化发号器（若配置错误、DB 不可达、时钟偏差超 30s 或无可用槽位，将触发 panic）
	raindrop.Init(ctx, conf)

	// 服务退出时优雅释放 WorkerId 并关闭数据库连接池
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := raindrop.Close(closeCtx); err != nil {
			log.Printf("raindrop close error: %v", err)
		}
	}()

	// 生成全局递增唯一 ID
	id, err := raindrop.NewId()
	if err != nil {
		log.Fatalf("generate id failed: %v", err)
	}
	fmt.Println("generated id:", id)

	// 支持传入 context（便于超时控制与日志追踪）
	reqCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	id2, err := raindrop.NewIdContext(reqCtx)
	if err != nil {
		log.Fatalf("generate id with context failed: %v", err)
	}
	fmt.Println("generated id2:", id2)
}
```

### 7.3 按业务编号独立发号

不同业务（如订单、用户、流水）可以通过 `NewIdByCode` / `NewIdContextByCode` 使用独立的序列空间，互不抢占单时间片流水号上限：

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

> **注意**：`NewIdByCode` 仅保证**相同 `code` 内**生成的 ID 唯一且递增；不同 `code` 之间可能在同一时间片生成相同数值的 ID（如订单表主键与支付表主键可各自独立使用）。

### 7.4 自定义日志接入

Raindrop 提供了 [logger.ILogger](./logger/logger.go) 与 [logger.IWriter](./logger/logger.go) 接口，可轻松接入宿主项目的日志框架（如 `zap`、`slog`、`zerolog`、`logrus` 等）：

**方式一：实现 `logger.IWriter`（最简接入）**

```go
type stdWriter struct{}

func (w *stdWriter) Printf(ctx context.Context, msg string, data ...interface{}) {
	log.Printf("%s %v", msg, data)
}

conf.Logger = logger.New(&stdWriter{}, logger.Info, false)
```

**方式二：实现完整的 `logger.ILogger` 接口**

实现 `LogMode`、`GetLogLevel`、`Debug`、`Info`、`Warn`、`Error`、`Fatal` 7 个方法后直接赋值给 `conf.Logger`。

> 注意：`Init` 遇到致命错误时会调用 `Logger.Fatal`，请确保自定义 `Fatal` 实现会中断初始化流程（默认实现执行 `panic(msg)`）。

### 7.5 数据库表初始化与手工建表

首次调用 `raindrop.Init` 时，Raindrop 会自动检查目标表是否存在：

- **表不存在**：自动幂等建表，并幂等预插入 `[ServiceMinWorkId, ServiceMaxWorkId]` 范围内的所有槽位记录（多副本同时冷启动安全）。
- **表已存在且目标区间有记录**：直接跳过建表与插入，兼容无 DDL 权限的最小权限数据库账号。
- **表已存在但目标区间为空**：自动幂等补齐该区间的槽位记录。

如果生产环境禁止应用执行 DDL，或需要**在已有表中扩容新的 WorkerId 区间**，可参考仓库内置的 SQL 脚本手动初始化或追加记录：

- MySQL：[sql/init_mysql.sql](./sql/init_mysql.sql)
- PostgreSQL：[sql/init_postgresql.sql](./sql/init_postgresql.sql)

### 7.6 公开 API 一览

所有对外入口均位于 `package raindrop`（[raindrop.go](./raindrop.go)）：

| 函数签名 | 说明 |
| :--- | :--- |
| `Init(ctx context.Context, conf config.RainDropConfig)` | 初始化发号器并启动后台心跳协程；初始化失败触发 `Logger.Fatal`（默认 `panic`） |
| `NewId() (int64, error)` | 使用 `context.Background()` 生成全局唯一递增 ID |
| `NewIdContext(ctx context.Context) (int64, error)` | 带上下文生成全局唯一递增 ID（支持超时取消） |
| `NewIdByCode(code string) (int64, error)` | 按业务编号 `code` 独立生成唯一递增 ID |
| `NewIdContextByCode(ctx context.Context, code string) (int64, error)` | 带上下文按业务编号 `code` 独立生成唯一递增 ID |
| `Close(ctx context.Context) error` | 优雅关闭发号器：停止发号与心跳、主动释放 DB 槽位并关闭数据库连接池（幂等） |

### 7.7 常见错误说明

错误常量定义于 [consts/errors.go](./consts/errors.go)：

| 错误常量 | 触发场景与处理建议 |
| :--- | :--- |
| `consts.ErrMsgDatabaseServerTimeInterval` | 应用与数据库时钟偏差超过 30 秒，检查并修复 NTP 同步 |
| `consts.ErrMsgWorkersNotAvailable` | `[ServiceMinWorkId, ServiceMaxWorkId]` 内无空闲槽位；检查槽位容量是否充足，或配置 `WorkerActivateTimeout` 等待旧节点释放 |
| `consts.ErrMsgWorkerLeaseLost` | 心跳续约失配或超过 90 秒未成功续期导致租约熔断；检查数据库连通性，必要时触发告警并重新初始化或重启实例 |
| `consts.ErrMsgIdSeqReachesMaxValueError` | 分钟/小时/天粒度下单时间片流水号已耗尽；需缩短 `TimeStampLength` 或 `WorkIdLength` 以增加流水号位宽，或改用更细时间粒度 |
| `consts.ErrMsgTimeStampOutOfRangeError` | 当前时间早于 `StartTimeStamp` 或超出 `TimeStampLength` 可表示范围 |
| `consts.ErrMsgStartTimeStampError` | `StartTimeStamp` 为零值或晚于当前时间 |

---

## 8. 生产运维与最佳实践

1. **槽位规划为实例数的 2 倍**：容器发生 OOM / 强杀等非优雅退出时，旧槽位需等待 120 秒（粗粒度更长）才会被判定为空闲。将槽位数量规划为峰值实例数的 2 倍以上可确保滚动更新与故障重启无阻塞。
2. **配合 `Close(ctx)` 实现无损滚动发布**：在服务优雅退出钩子（如捕获 `SIGINT`/`SIGTERM`）中调用 `raindrop.Close(ctx)`，并结合 `PriorityEqualCodeWorkId: true` 或 `WorkerActivateTimeout`，显著降低发布期槽位占用。
3. **槽位扩容需手工插表**：工作节点表存在且非空后，调大 `ServiceMaxWorkId` 不会自动向表内追加新行，请提前手工 `INSERT` 新增的 `id` 记录（`heartbeat_time` 设为过去时间，如 `'2023-01-01 00:00:00'`）。
4. **评估单时间片峰值吞吐**：修改 `TimeStampLength`（特别是为了兼容 JS 53-bit 调大时间戳位宽）或使用分钟/小时/天粒度时，务必核算 `2^seqLength` 是否覆盖单节点峰值 QPS。
5. **进程内全局单例**：当前版本为包级全局单例模型，单进程建议只初始化一次；若重复调用 `Init`，内部会自动停止旧心跳并切换配置。
6. **避免线上修改已生效的位宽参数**：一旦业务已产生历史 ID，如确需调整位段长度，请通过修改 `EndBitsValue` 隔离新旧 ID 空间，确保全局不重复。

---

## 9. 运行测试

**主模块离线单元测试**（无需外部数据库）：

```bash
go test -race -shuffle=on ./...
```

**数据库集成测试**（位于独立子模块 [tests/](./tests/)，支持本地配置文件 `tests/test_config.local.json` 或环境变量，环境变量优先级高于配置文件）：

```bash
cd tests
cp test_config.example.json test_config.local.json
# 编辑 test_config.local.json 填入测试库连接（该文件已加入 tests/.gitignore，不会提交到 Git）
go test -v -run 'TestMySqlDb_GetNowTime|TestGetDefaultWorkerId|TestMultipleGetWorkerId|TestSimpleNewIdByCode' .
```

也可以直接通过环境变量传入（或用 `RAINDROP_TEST_CONFIG` 指定配置文件路径）：

```bash
cd tests
RAINDROP_TEST_DB_TYPE=postgresql \
RAINDROP_TEST_DB_URL="postgres://user:password@127.0.0.1:5432/raindrop_test?sslmode=disable" \
RAINDROP_TEST_TABLE_NAME=soc_raindrop_worker \
go test -v -run 'TestGetDefaultWorkerId|TestMultipleGetWorkerId|TestSimpleNewIdByCode' .
```

支持 `RAINDROP_TEST_DB_TYPE=mysql` 或 `postgresql`；`RAINDROP_TEST_TABLE_NAME` 可选（默认 `soc_raindrop_worker`）。注意：`tests/new_id_test.go` 中包含长稳与压测用例（如 `TestSimpleLongTimeNewId`、`TestBenchmarkNewId`、`TestTicketInterval`），建议按 `-run` 按需指定执行。

---

## 10. 开源协议

本项目基于 [MIT License](./LICENSE) 开源。
