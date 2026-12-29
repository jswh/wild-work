# scripts/e2e —— 面板 ⇄ 后端的端到端脚本

本目录放**用户视角**的可复跑 E2E 脚本。定位：补单元测试补不上的缝——
「面板真的把操作送到了后端、后端真的接受、配置真的落盘/热生效」。

单元测试覆盖各自函数，`scripts/ui-static-check.mjs` 覆盖「渲染结果是否
该有的 DOM」，本层再往上一层：**真事件 → 真的 app.js → 真的 HTTP → 真的 Go daemon**。

## 运行

```bash
node scripts/e2e/fallback-primary-overlap.mjs   # 降级链/备胎重叠 17 story
node scripts/e2e/codearts-effort.mjs            # codearts 思考档位（面板侧）8 story
bash scripts/e2e/codearts-effort.sh             # codearts 思考档位（Go 整机层）18 例
bash scripts/e2e/modelscope-credits.sh          # ModelScope 魔粒额度面（Go 整机层）
bash scripts/e2e/device-fingerprint.sh          # workbuddy 设备指纹 ww 侧（Go 整机层，US1–US12）
python3 scripts/e2e/device-client-e2e.py        # 签名客户端（Python 标准库，US13–US21）
```

前置：Node ≥ 18（用到内建 `fetch`）、Go 工具链（脚本会 `go build ./cmd/wild-work`）。
**无 npm 依赖**：不装包、不联网、不读 `node_modules`。

输出示例：

```
✅ US-01  主力模型可作为另一条规则的备胎（面板 + 保存）  5/5
...
17 stories, 68 assertions, 0 failed  (6.3s)
```

退出码 0 = 全绿；任一 story 红 = 1（可直接用于下一步的闸门）。

## 什么是真的，什么是替身

| 部件 | 真/替 | 说明 |
|---|---|---|
| 面板脚本 | **真** | `cmd/wild-work/web/app.js` 原文件求值，不 stub、不改写逻辑 |
| 面板静态 DOM | **真** | `index.html` 被解析进沙箱，`getElementById` 拿到的是真节点 |
| 后端 | **真** | 真 `dist` 级 Go daemon（`go build ./cmd/wild-work` → 起进程） |
| `fetch` | **真** | Node 原生 fetch 打到真 daemon，行为与浏览器同构（环回免鉴权） |
| 事件 | **真** | `focus` / `input` / `click` / `keydown(Enter)` 走 app.js 注册的监听器 |
| DOM 实现 | 替 | `lib/dom.mjs` 手写最小 DOM（解析 `innerHTML`、事件冒泡、`closest`/`querySelector`）。项目无 JS 测试设施、无 Node 构建链，故不引 jsdom |
| 布局/绘制/CSS | 无 | 本层不断言样式（那是 `ui-static-check.mjs` 的职责） |

因此这层能证明的：**面板与后端只有一个真相**（面板发出的载荷后端原样接受）、
候选集/清洗/提示文案的用户可见行为、保存后 `config.json` 与运行期状态的落地。
不能证明的见「已知限制」。

## 隔离与「不打上游」

- 每个 story 起一个**独立 daemon**：`WILDWORK_HOME` 指向 `temp/e2e/<story>-<pid>/`
  （`temp/` 已在 `.gitignore`），只用临时 `config.json`，绝不碰开发者的 `auths/`、`data/`。
- 账号池为空：调度器无号可跑，**零上游请求**（遵守 AGENTS §0.1）。
- 模型候选来自临时配置里的两个**自定义渠道**（`demoa` / `demob`，静态模型表，不联网），
  因此用例不依赖任何真实渠道目录的快照。
- 结束后删除该 story 的临时目录；仅保留 `temp/e2e/_bin/` 的编译产物（下一次运行自动清理旧二进制）。
- 中断安全：runner 收到 Ctrl-C / SIGTERM 时先杀掉全部 daemon 子进程再退出（早期版本会把
  daemon 留成孤儿进程）。被杀那一刻正在跑的 story 的临时目录会留下（`temp/` 已忽略，无害）。

## 文件

| 文件 | 职责 |
|---|---|
| `fallback-primary-overlap.mjs` | 具体套件：spec 的 17 条 user story，每条一个 story 块 |
| `modelscope-credits.sh` | **Go 整机层**套件的可复跑入口（`internal/app/e2e_modelscope_*_test.go`，说明见下节） |
| `codearts-effort.mjs` | 具体套件：codearts 思考档位在**面板侧**的 8 条 story（档位渲染 + 思考强度编辑区 ⇄ 后端落盘/热生效） |
| `codearts-effort.sh` | 同一特性的**Go 整机层**可复跑入口（`internal/app/e2e_codearts_*_test.go`：假上游 + 真端口 + 出站 body 断言） |
| `device-fingerprint.sh` | workbuddy 设备指纹 **ww 侧 Go 整机层**入口（`internal/app/e2e_device_*_test.go`：真 handler/端口/渠道客户端 + 假上游 + 真落盘文件） |
| `device-client-e2e.py` / `device-client.sh` | 签名客户端 **Python 标准库** E2E（`wwdevice` 真模块 → 按契约的假 ww 真 HTTP；含 `--ww-url` 契约联调模式） |
| `lib/harness.mjs` | 起/停 daemon + 加载面板的编排、断言收集、彩色汇总 |
| `lib/backend.mjs` | 编译与启停真 daemon（隔离 home、空闲端口、就绪探测、config 读写） |
| `lib/panel.mjs` | 在最小 DOM 里求值真 app.js，并把「用户手势」封装成 `typeInlineAndEnter()` 这类入口 |
| `lib/dom.mjs` | 最小 DOM：HTML 解析、元素查询、事件派发与冒泡 |

写新套件时只加 `scripts/e2e/<feature>.mjs`，复用 `lib/`；不要复制 DOM 或后端编排。

### 例外一：`modelscope-credits.sh`（Go 整机层）

它不满足本目录「真 daemon + 真 app.js」的范式，因为那套范式要求驱动**面板**；而 ModelScope
魔粒额度面的失败面在**双 host 装配**上（额度端点挂在主站 `modelscope.cn`，对话挂在
`api-inference.modelscope.*`），面板反而只是消费 `/api/state`。于是那层用例写在 Go 里
（`internal/app/e2e_modelscope_{harness,site_fake,credits}_test.go`）：两台上游都是进程内
`httptest`，App/server.Handler 起**真 TCP 端口**，断言用真 HTTP 打到 `/api/*`，就地验证
「余额请求落在哪台 host、带哪种鉴权」这类只有装配层才看得见的证据。

```bash
bash scripts/e2e/modelscope-credits.sh          # 全部魔粒用例（-v）
bash scripts/e2e/modelscope-credits.sh -run FIFO   # 附加参数原样透传给 go test
```

覆盖票 02（余额/今日用量/面板口径/失败保快照）、票 03（逐笔到期 FIFO 与 ΣRemain 对齐）、
票 04（`claimed` / `already_claimed` / `no_campaign` 三态与文案）。**不联网、不打真上游**：
凭据是假 token，两个 host 都是 httptest。

### 例外二：`codearts-effort.sh`（Go 整机层，**因为关键证据只在出站方向**）

同一条分界线，但理由更硬：codearts 思考档位这条链的成败判据是
**「上游究竟收到了哪个 `reasoning_effort`」**——它只存在于**出站 body**，
面板和网关的响应体里都看不出来。而 Node 层没有注入上游基址的手段
（`codearts.Client.Base` 是包内常量，只有 `Client.Base` 这个 Go 测试口），
所以这一层必须在 Go 里写：

```bash
bash scripts/e2e/codearts-effort.sh                 # 全部（-v，18 例）
bash scripts/e2e/codearts-effort.sh -run Alias      # 附加参数原样透传给 go test
```

假上游是一台 httptest（builtin 目录 + SSE 对话 + 会话心跳 + 积分），
真 `codearts.Client` 的 `Base` 指过去，经真 TCP 端口打 `/v1/*` 与 `/api/*`。
**记录出站 body 是这台的唯一目的**：断言 `reasoning_effort` 的归一结果、`reasoning`
对象是否被剥、`model` 是否回写成上游注册的原样 id（R176）、会话坑位是否归还（R145）。

两个套件的分工要写清楚，否则会有人以为 Node 层漏测了上游语义：

| 判据 | 在哪一层 | 为什么 |
|---|---|---|
| 上游收到的 `reasoning_effort` / `reasoning` / `thinking` | Go（`codearts-effort.sh`） | 只有假上游能看到出站 body |
| `/v1/models` 与 `/api/fees` 宣告了三档（含静态兜底、含别名继承） | Go | 同上：要看真 HTTP 响应，且要能注入目录故障 |
| 面板**渲染**出档位小字 / 思考强度编辑区保存 ⇄ 落盘 ⇄ 回显 | Node（`codearts-effort.mjs`） | 真 `app.js` 事件 + 真 daemon |
| 保存后**下一个请求**的档位是否变（热更新链） | Go | `/api/state` 读的就是配置，热更新断线在面板层**完全不可见** |

因此 Node 那个套件的 daemon **不接 codearts 账号**（接了就会去
`snap-access.cn-north-4.myhuaweicloud.com` 拉目录 = 违反 §0.1），
它用 codearts 的模型 ID 字符串驱动「思考强度」编辑区（后端是哑管道，不校验模型存在性），
档位渲染则用**声明了档位的自定义渠道**驱动（同一条 `effort-tag` 代码路径、零上游请求）。

## codearts 思考档位：spec → 脚本对照（下一轮 acceptance 的导航）

来源 spec：`.scratch/codearts-effort/spec.md`（不在当前 worktree，见开发机原仓）。
**下表只解决「哪些行为值得关注」，不是「照着跑一遍就算验过」**——acceptance 要求当场以
用户身份重新操作并重新取证，脚本回放不算证据。

| spec 里的用户可见行为 | 脚本落点 |
|---|---|
| 客户端发 low/high/max → 上游收到同一个值 | Go `CAEffortStrongIdentityLevels` |
| 客户端发 medium/minimal/xhigh/大小写/空白 → 落到三档之一 | Go `CAEffortClientVocabularyMapped` |
| 映射不出的档位（off/none/未知/空/非字符串/null）→ 上游**没有**该字段 | Go `CAEffortUnmappableDropped` |
| `/v1/models` 宣告 `[low,high,max]`，且不编造默认档/可否关闭 | Go `CAModelSurfaceDeclaresEfforts` |
| 上游目录挂掉时静态兜底同样宣告 | Go `CAModelSurfaceStaticFallback` |
| 面板费率表逐行带档位（与 `/v1/models` 同源） | Go `CAPanelFeesMirrorModelSurface` + Node `US-P01` |
| 别名 `developer`/`devops` 继承主力能力、对话走主力 + 归一后档位 + 日志留痕 | Go `CAAliasInheritsEfforts` |
| Responses（新旧两形状）/ Anthropic 入口的档位也能到上游 | Go `CACompatEntriesForwardEffort` |
| 「关闭思考」走 `thinking:{type:disabled}` 且**不**同时发 effort | Go `CAThinkingDisabledNotSentAsEffort` |
| 其它渠道收到的档位原样不动（归一只属于 codearts） | Go `CAOtherChannelsUntouched` |
| 版本号未因本特性 bump（spec D6） | Go `CAVersionNotBumped` |
| 面板「思考强度」注入与客户端显式档位互不覆盖 | Go `CAPanelEffortInjectionCoexists` + Node `US-P02/US-P03` |
| 档位不影响流完整性（正文到达、DONE 归一、坑位归还） | Go `CAStreamIntegrityWithEffort` |
| 非流式聚合同样吃到档位 | Go `CAEffortOnNonStream` |
| 出站 `model` 是上游注册的原样 id（R176，同具 body） | Go `CAUpstreamModelRewriteWithEffort` |
| 面板保存后**下一个请求**即按新档位（热更新链） | Go `CAPanelEffortHotApplies` |
| 思考强度编辑区：增 / 删 / 改档 / 全局默认分离 / 非法输入本地拦下 / 回读服务端态 | Node `US-P02`–`US-P08` |
| pi 插件的 `thinkingLevelMap` 形态（off 哨兵串、medium→high、minimal/xhigh 隐藏） | Go `CASpecPluginLayerWiring`（本机无插件时 SKIP） |
| 插件 README 的旧结论已改写（不得再说 codearts 关不掉思考） | Go `CASpecDocClaimsWiring`（同上） |

**spec §8 的验收闸（≤7 请求、低/高三发取中位数）本轮刻意没有自动化**：它要求
`reasoning_tokens` 的**真实差值**，只能在真账号上测（§0.1 单发纪律 + 专用小号）。
脚本能证明的是「线上发的就是 low/high/max」，不能证明「上游真的按档位思考」——
后者是 acceptance 阶段由 owner 执行的最后一格。

## 变异验证（本层是否真的有牙）

逐个把产品代码**临时改回旧行为**、跑本套件、确认变红，然后还原（当前 tree 干净，
`git status` 只有本目录）：

| 变异 | 变红的 story |
|---|---|
| 行内备胎候选排除集改回「全部主力集合」 | US-01 / US-02 / US-05 / US-10 |
| 渲染前清洗改回「删除一切等于某主力的备胎」 | US-01 / US-04 / US-10 / US-11 / US-13 / US-14 |
| 提示文案改回「与主力模型互斥」 | US-07 / US-12 |
| `?` 帮助文案改回「主力不能作为备胎」 | US-08 / US-14 |
| `fbSelfLoop` 恒 false（自环守卫失效） | US-06 / US-07 / US-12 / US-14 |

US-14 是跨脚本护栏：它跑仓库既有的 `scripts/ui-static-check.mjs`，一旦有人把
「主力/备胎互斥」加回去，两层同时变红。

Go 整机层（`modelscope-credits.sh`）同样逐条验过：

| 变异 | 变红的用例 |
|---|---|
| 领取前的流水复读失效（`already_claimed` 分支永不命中） | `DailyClaimThreeStates/already_claimed`（`login/info` 被调 1 次） |
| `Remain` 取 `total_balance`（而非 `available_balance`） | `BalanceUsageAndPanel/明细`、`PerGrantExpiryFIFO`（ΣRemain ≠ available） |
| 临期窗口未接线（`ExpiringDays=0` ⇒ 回退默认 1 天） | `BalanceUsageAndPanel/面板口径`、`PerGrantExpiryFIFO`（`expiring_credits` = 0） |
| AI 区凭据加载改读 CN 目录（`LoadModelscopeAIDir` 串区） | `TwoZonesIndependent`（CN 账号数 2） |

`codearts-effort.sh`（Go）与 `codearts-effort.mjs`（Node）这一对逐条验过
（每处都是**临时改回旧行为 → 跑 → 确认变红 → 还原**，`git status` 复原为零差异）：

| 变异 | 变红的用例 |
|---|---|
| `mapEffort` 的 `medium` 改回恒等（不下发 high） | Go：`ClientVocabularyMapped`、`AliasInheritsEfforts`、`CompatEntriesForwardEffort`、`PanelEffortInjectionCoexists` |
| `body.go` 无条件 `delete reasoning_effort`（旧 10-17 行为） | Go：`StrongIdentityLevels`、`ClientVocabularyMapped`、`AliasInheritsEfforts`、`CompatEntriesForwardEffort`、`PanelEffortInjectionCoexists` |
| 未知档位下发**空串**而不是删键 | Go：`EffortUnmappableDropped`（6 条）、`ThinkingDisabledNotSentAsEffort` |
| `mergeCatalog().add` 漏填 `ReasoningEfforts`（动态目录路径） | Go：`ModelSurfaceDeclaresEfforts`、`ModelSurfaceStaticFallback`、`AliasInheritsEfforts` |
| `/api/fees` 行不再透传 `ReasoningEfforts` | Go：`PanelFeesMirrorModelSurface`（逐行红） |
| `efSyncer` 不推内层 handler（保存后不热生效） | Go：`PanelEffortHotApplies`（Node 层**看不见**——`/api/state` 读的就是配置） |
| `Responses` 不再把 `reasoning.effort` 折成 `reasoning_effort` | Go：`CompatEntriesForwardEffort`（两形状各一条） |
| `Anthropic` 的 `thinking.enabled` 不再折成 effort | Go：`CompatEntriesForwardEffort`（第 3 条） |
| `UpstreamModel` 不做归一出站回写（R176） | Go：`UpstreamModelRewriteWithEffort` |
| 费率页 `effortTag()` 恒返回空 | Node：`US-P01`（3 条） |
| 保存思考强度时把 `*` 混进模型级列表 | Node：`US-P03`（3 条） |


## workbuddy 设备指纹 + 签名客户端（R186）：spec → 脚本对照（下一轮 acceptance 的导航）

来源 spec：`/home/jswh/.pi/dev-specs/device-fingerprint-spec.md`（task #33）。
这套特性**没有面板 UI**（spec §2 明列为非目标），所以不走「真 app.js + 最小 DOM」那套
Node 范式，而是两条与职责对齐的整机通道：

```bash
bash scripts/e2e/device-fingerprint.sh           # Go 整机层（US1–US12，-v）
bash scripts/e2e/device-fingerprint.sh -run Fallback   # 附加参数透传 go test
bash scripts/e2e/device-client.sh                # Python 标准库（US13–US21）
python3 scripts/e2e/device-client-e2e.py         # 同（无 pytest/第三方依赖）
```

- **ww 侧（Go 整机）** `internal/app/e2e_device_{harness,fake,stories,crosslang}_test.go`：
  真 `server.NewHandler`（真路由 + `withAuth`）+ 真 TCP 端口 + **真渠道客户端**
  （CN `internal/upstream` / Intl `internal/workbuddyai`），所有上游基址（chat/billing/
  refresh）注入到**假上游 httptest**；auth 文件与指纹文件**真落盘**到临时目录。
  `X-Device-Token` 只存在于出站方向，只能在这一层由假上游记录。
- **客户端侧（Python）** `scripts/e2e/device-client-e2e.py`：真 `wwdevice` 模块
  （`Api` 走真 urllib HTTP、`Engine` 调度、`Config`/`viewmodel`/`instance`）打一台按
  §7.3/§7.4 契约的**假 ww**（标准库 `http.server`，可注入断网/拒绝/需重登），
  签名器走唯一 seam（`StubSigner`/`FakeSigner`，不碰真 SDK）。
- **跨语言契约** `TestE2E_DFClientScriptAgainstRealWw`：把**真 Python 客户端**（免费
  标准库、无 pytest）打到**真 Go ww**上跑「拉 targets → 签 → 回推 PUT → 回读」闭环，
  防「两端各自绿但线协议字段名/鉴权头不一致」；无 python3 时 `t.Skip`（-v 可见）。

真实/替身边界：

| 部件 | 真/替 | 说明 |
|---|---|---|
| ww handler 路由 + `withAuth` + 真端口 | **真** | `server.NewHandler` + `httptest.NewServer` |
| CN/Intl 渠道客户端（出站注入/缺 token 门） | **真** | `upstream.Client`/`workbuddyai.Client`，仅注入基址 |
| 上游 | 替 | httptest 假上游，记录 `X-Device-Token`，可切 401/12153 |
| 指纹存储 / auth 文件 | **真** | 临时目录，原子写/重登重写/损坏文件真实发生 |
| 客户端 `Api/Engine/Config/viewmodel/instance` | **真** | 直接 import `device-client/wwdevice` |
| 签名器 | 替 | `StubSigner`/`FakeSigner`（spec 唯一客户端 seam） |
| 真 SDK / Frida / 托盘 / 真账号 | 无 | owner 真机验收（`device-client/ACCEPTANCE.md`） |

spec 用户故事 → 脚本落点：

| spec 用户故事（用户可见行为） | 脚本落点 |
|---|---|
| US1 Intl 账号自动生成稳定指纹 | Go `TestE2E_DFTargetsSurface` + `DFProfileStableAcrossHandoffs` |
| US2 CN 账号同样生成稳定指纹 | 同上（CN 变体常量 `domestic`/109144/WorkBuddy/5.13.x） |
| US3 seed+画像独立于 auth 落盘（重登不丢） | Go `TestE2E_DFLazyGenerationAndPersistenceAcrossRelogin` |
| US4 换 token 用同一张画像（仅字段16刷新） | Go `TestE2E_DFProfileStableAcrossHandoffs` |
| US5 惰性生成（首次拉 targets 才落盘） | Go `TestE2E_DFLazyGenerationAndPersistenceAcrossRelogin` + `DFCorruptProfileFileRecovers` |
| US6 targets 返回账号+画像+变体常量 | Go `TestE2E_DFTargetsSurface` |
| US7 回推 token 可指定渠道（各写各池） | Go `TestE2E_DFTokenPushAndOutboundInjection` + Python `US-07/08` |
| US8 回推前校验 token 形态（D3） | Go `TestE2E_DFTokenFormValidation`（含 ttl 缺省/上限） |
| US9 CN 出站也带 `X-Device-Token` | Go `TestE2E_DFTokenPushAndOutboundInjection`（假上游记录头）+ 跨语言联调 |
| US10 缺/过期 token 走降级链（不 502、不罚号） | Go `TestE2E_DFMissingOrExpiredTokenFallback`（CN/Intl/过期/无备胎 4 子例） |
| US11 上游 12153 标「需重登」（不 Disable） | Go `TestE2E_DF12153SessionDeadSurfaced` |
| US12 targets 透出 token_expires_at/session_dead/nickname | Go `DFTargetsSurface`/`DF12153SessionDeadSurfaced` + Python `US-14` |
| US13 图形客户端填地址+api_key 即连上 | Python `US-13` |
| US14 列出账号与三态（正常/即将过期/需重登） | Python `US-14`（含需重登号仍持续供 token） |
| US15 自动按节奏换 token（仅需要才签） | Python `US-15`（含新号纳入/删号自动停） |
| US16 无真 SDK 也能被单测/CI 覆盖（假签名器） | Python `US-16` + 全套客户端用例均用假签名器 |
| US17 用本机官方 SDK 签真 token | **owner 真机**（`device-client/ACCEPTANCE.md`）；Python `US-17` 仅锁 seam 声明存在 |
| US18 配置保存本机 + api_key 受保护 | Python `US-18`（0600/脱敏/不进日志） |
| US19 托盘/最小化/开机自启默认关 | Python `US-19`（自启默认关+持久化/单实例/无头安全导入）；托盘点击属真机手工 |
| US20 ww 不可达/签名失败：可见错误+自动重试 | Python `US-20`（失败可见/退避不阻塞/恢复重签/后台重连） |
| US21 签名串行（不并发争抢 SDK） | Python `US-21`（签名器重入检测 max_active=1） |
| US22 真机 CN/Intl 各 1 号连跑 >20 次不 401/12153 | **owner 真机**（`device-client/ACCEPTANCE.md`；按 §0.1 不在本层打上游） |

补充的健壮性用例（spec §7.1 / D6）：`DFCorruptProfileFileRecovers`（损坏指纹文件隔离重建、
不拖垮 targets）、`DFConcurrentLazyGeneration`（并发首次拉 targets 不崩、身份一致）。

**已知限制**：① US17（真 SDK 签真 token）与 US22（真账号 >20 次）按 spec §10/§13 只能
owner 真机验收，本层不伪造、不触达上游；② US19 的托盘图标/最小化到托盘是真实桌面交互，
无头层只覆盖自启/单实例/模块安全导入；③ Python 套件里的假 ww 是按 §7.3/§7.4 **重写**的
一份契约，靠 `TestE2E_DFClientScriptAgainstRealWw` 跨语言联调 + Go 整机层锁真实 Go 契约
来防漂移；④ 本轮**未改产品代码**，未发现阻断性产品缺陷（12153 后客户端收到 503 引导而非
401 原文属既有产品语义，非本特性引入）。

## 基线既有失败（非本层引入，2026-12-08 记录）

`go test ./...` 当前有 **2 例时间敏感用例**在 05:4x 附近失败，与 e2e 层无关——
把它们要验的东西整段 stash 掉（`git stash push -u`）后仍原样变红，已确认是基线问题：

- `internal/app` 的 `TestExpiringDaysDrivesSnapshotWindow`
- `internal/scheduler` 的 `TestCheckinPathUsesConfiguredExpiringWindow`

两者都依赖 `nextMorningAt(now, 5, 47)`：当前时刻正好落在 05:43~05:47 之间，
「明天 05:47」被算成**今天** 05:47（`t.After(now)` 仍真），于是「明日到期」的样本
落进「今日」桶 —— 1 天窗口的期望值 0 与实际不符。**这是被测用例对时钟的依赖，不是产品缺陷**
（product 行为按 R112b 的自然日口径是对的）。本轮按「不改产品代码、只记录」的纪律留在此处。

## 已知限制

1. **不是真浏览器**：DOM 是自写最小实现，`innerHTML` 解析只覆盖面板自产的那点标记；
   布局、滚动、`sticky`、拖拽排序（`dragstart/drop`）未驱动。
2. **热生效只验证到「运行期状态 + 落盘配置」**：真正的「请求失败后切到备胎」需要打上游，
   按 AGENTS §0.1 不在本轮做，由 `internal/server/model_fallback_14018_test.go` 覆盖。
3. **每个 story 一个新 daemon**：约 +50ms/story，换来用例之间零污染；套件总耗时 ~6s。
4. **面板轮询被停用**：`setInterval` 在沙箱里替换为空实现，story 内的刷新一律显式驱动；
   否则 15s/30s 的轮询会在断言中途改状态。
5. 需要 Go 工具链：没有 `go` 时脚本在编译阶段直接失败（不静默跳过）。
   `codearts-effort.sh` 会先找 `$HOME/go/bin/go`、`/usr/lib/go/bin/go`、`/usr/local/go/bin/go`
   兜底（本仓常在没有 `go` 的机器上装自备 toolchain）。
6. **面板层不接 codearts 账号**（`codearts-effort.mjs`）：接了 daemon 就会去真实华为云拉目录
   （`Client.Base` 是包内常量，Node 层没有注入口）⇒ 违反 §0.1。故该套件用模型 ID 字符串
   驱动「思考强度」编辑区（后端哑管道不校验模型存在性），档位**渲染**用声明了档位的
   **自定义渠道**驱动（同一条 `effort-tag` 路径）。上游语义一律归 `codearts-effort.sh`。
7. **`codearts-effort.sh` 的 pi 插件断言会在本机缺席时 SKIP**：插件是用户本机扩展
   （`~/.pi/agent/extensions/wildwork/`），不进本仓。缺席是 `t.Skip` 而非静默通过——
   跑 `-v` 时能看到 `--- SKIP`，CI 里缺失不会伪装成绿。