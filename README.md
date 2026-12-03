# 冷链中转行程可行性引擎 (coldchain)

区域门店共享冷链中转车的后端可行性校验。用固定线性路线（lane）、多个共享车辆行程
（trip）承载货品批次（parcel），回答“这个批次能否按时完成”，并在不可行时给出可复核的
冲突集合。

## 运行

```sh
go test ./...          # 全量测试（含全量枚举交叉核对、随机化核对）
go run ./cmd/demo      # 跑内置样例，并演示局部作用域不因远处线路扩大
```

模块路径 `example.com/feedback/task-46504`，无需第三方依赖。

## 模型

- **Lane**：一条固定路线，`route[0..n]`，`segments[i]` 连接 `route[i]` 与 `route[i+1]`。
  一个批次可有多个互不相关的 lane（如主线路 + 远处线路）。
- **Segment**：每段的四个量都是区间（`[min,max]` 或标量）：
  - `capacity` 运力、`travel` 行驶时长、`changeover` 换装时长、`latestHandover` 最晚交接时点。
- **Trip**：一辆共享车的一段服务区间 `[from,to]`（缺省为整条路线），`depart` 是发车时间区间，
  `delay` 是按段追加的延误。
- **Parcel**：`from→to`、`due`（最晚到达，含）、`release`（最早可用）、`units`、
  `transferAllowed`（`true/false` 或显式中转点数组）。
  货品只有两类处理：`direct`（一车直送）或 `transfer`（在准许的中转点换乘另一辆车，单次换装）。

### 区间按最坏情况规划

可行性针对“安全包络”判定，因此对区间内任意取值都成立：

- 运力用 `capacity.Min`（保底运力）；
- 行驶、换装用 `Travel.Max` / `Changeover.Max`（最坏时长）；
- 最晚交接用 `LatestHandover.Min`（最早截止）；
- 发车用 `Depart.Min`（最早发车，给截止时间留最大余量）。

## 可行性查询

`Planner.Feasibility(lane, parcelIDs)` 返回：

- `feasible=true` 时给出**确定性行程**：每个货品的 `handler`、逐段 `legs`（车辆/起止/装载/到达）、
  到达时间与 `usage`（各车段位的占用）。选择规则固定为“到达最早优先，再按 handler、中转点、
  车辆 id 字典序”，故同样输入产生逐字节相同的输出。
- `feasible=false` 时给出**冲突集合**，并按定义区分三类：

| 类别 | 判定方式（一族放宽） | 含义 |
|------|----------------------|------|
| `capacity_shortage` | 仅在“忽略时间”放宽下已不可行 | 纯运力不足 |
| `handover_shortage` | 仅在“运力无限”放宽下已不可行 | 纯交接/时间不足（含 `release_missed`、`latest_handover_missed`、`no_connection`、`due_missed`） |
| `interaction` | 两族各自可行、组合不可行 | 只有互相作用才冲突 |

类别是**定义**而非启发式：纯运力失败不会被归为时间问题，反之亦然。`interaction` 冲突会指出
无法装载的货品、被占满的 `trip` 段、以及占用该段的其他货品（`blockers`）。

### 局部作用域

查询会记录 `Scope`（涉及的 lane、trips、segments、parcels 与 `constraints` 计数）。测试与 demo 验证：
**加入一条远处不相干的 lane 后，本地查询的 scope 与约束计数不变**。

## 维护操作（版本一致、全有或全无）

所有变更通过 `Planner`，版本号单调递增：

- `Dispatch(lane, parcel)`：把货品登记为已装载，锁定到其最早到达的最优行程。已装载货品
  **不可再被后续安排移动**；容量不足则拒绝且状态不变。
- `Cancel(lane, parcel)`：取消登记。
- `SetTrip` / `RemoveTrip`：行程维护。若会导致已装载货品不可行（例如某段延误把后续交接窗口
  推过头），**整次修改被拒绝**，版本不变。
- `ApplyBatch(Batch{BaseVersion, Ops})`：批量修改。要求 `BaseVersion` 精确匹配当前版本；
  先在完整克隆上校验全部操作（含派件可行性、已装载货品的联合可行性），**任一失败则整体不落盘**；
  全部成功才一次性提交并使版本 +1。并发改动导致版本不符时返回 `ErrVersionConflict`，不会只应用部分。

## 需要区分的关键场景（均有测试）

- **同站多交接**：多件货品在同一中转点抢同一条换装车，判定为运力不足（`TestSameHubMultipleHandovers`）。
- **并发改派**：基于过期版本的批量被整体拒绝（`TestConcurrentRepinVersioning`、
  `TestConcurrentRedispatchBundle`）。
- **一段延误影响后续窗口**：前段延误把交接时刻推过 `latestHandover`，已装载时拒绝写入、未装载时
  查询报交接冲突（`TestDelayCascadesToDownstreamWindow`、`TestDispatchCancelAndDelayPropagation`）。
- **远处线路不扩大局部复核**：`TestRearLaneDoesNotWidenScope`。

`checkAgainstBrute` / `TestRandomizedCrossCheck` 用独立的**全量枚举**（另写的一套枚举器）
对小规模实例逐一核对可行性结论与三类归属，400 个随机小例全部一致。
