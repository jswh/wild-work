# T10 端到端真机验收清单（owner 执行 / 可复跑）

> 目的：在 **Windows 真机**上验证「打包客户端 → 签真 `v3:` device token → 回推 ww → 账号连续 chat 不失败」的端到端链路（CN + Intl 各 1 个测试号）。本清单为**可复跑步骤 + 期望 + 采集项**；通过记录由执行者填写到 §8。
>
> 决议：R186。CI 只覆盖假 Signer 的调度/推送逻辑；真 token 与真号行为**只能真机验收**。

## 0. 范围与判定

- 对象：`device-client`（T05 核心 + T06 GUI + T07 真 Signer + T08 打包）。
- 通过条件（全部满足）：
  1. CN、Intl 各 1 号，客户端均签出 `v3:` 开头 token 并成功 `PUT /api/device/token`（HTTP 200）。
  2. 每号通过 ww 连续 chat **≥ 25 次**（>20），**0 次 401、0 次 12153**，全部 HTTP 200。
  3. GUI 各状态（正常/即将过期/需重登/签名失败/签名中）可见且与事实一致。
  4. CN 画像真机偏差已记录并给出结论（未实证项）。

## 1. 前置条件（Windows x64）

- [ ] 已安装官方 **WorkBuddy（CN，国内版）** 与 **WorkBuddy AI（Intl，国际版）** 客户端，且各自自带
      `.../native/turing-sdk/`（含 `build/Release/TuringShieldSDK.dll` 与 `turing-sdk-variant.json`）。
- [ ] Node（随包 `vendor/node.exe` 或本机 `node`）+ Python 依赖（若用源码运行）；见 `README.md`。
- [ ] 分发包已按 `README.md` 构建：`dist/wildwork-device-client/wildwork-device-client.exe`（T08）。
- [ ] ww 网关可达（`http://<host>:7863`），已配置面板 API Key；两个测试号已在对应渠道登录。
- [ ] 记录环境：客户端版本、SDK 版本（`turing-sdk-variant.json` + DLL 版本）、ww 版本、日期。

## 2. ww 侧准备与核对

```bash
# 两个渠道各 1 个测试号（替换为真实 uid）；确认 variant/channel_id 与下表一致
curl -s -H "Authorization: Bearer $WW_API_KEY" "http://<host>:7863/api/device/targets" | jq .
```

| 渠道 kind | variant | channel_id | product | version（快照） |
|---|---|---|---|---|
| `workbuddy` | `domestic` | 109144 | `WorkBuddy` | 5.13.2（CN best-effort，未实证） |
| `workbuddyai` | `overseas` | 400111 | `WorkBuddy AI` | 5.12.5 |

- [ ] 两个测试号都出现在 `targets[]`，`profile` 为键 `"1".."23"` 的 JSON，字段 `18` 长度 47。
- [ ] `token_expires_at` 初始可能为 0（无 token）；`session_dead=false`。
- 采集：把两号的 `channel/uid/variant/channel_id/version` 抄进 §8 表。

## 3. 启动客户端并观察签名

```powershell
# 分发包
.\dist\wildwork-device-client\wildwork-device-client.exe
# 或源码：python run_client.py
```

设置里填 `ww_url` + `api_key`，勾选两个渠道；SDK 目录可留空（自动定位）或按渠道手配。

- [ ] 客户端 60s 内自动拉取 targets 并对两号签名；GUI 出现两行账号。
- [ ] 日志出现形如 `signed device token: variant=… len=… prefix=v3:… profile_bytes=…`
      （**只应看到前缀/长度，绝不应看到整串 token**）。
- [ ] 客户端对每号调用 `PUT /api/device/token` 返回 200；再次 `GET targets` 时对应号
      `token_expires_at` 变为「未来时刻」。
- 采集：每号首次签名时间、token 长度、前缀（前 6 位）、`token_expires_at`。

## 4. 连续 chat 验收（>20 次 / 号）

用采集工具（单次判定 = HTTP 200 且响应体无 `401/12153/ErrChannelUnavailable/no_healthy_account/unauthorized/insufficient`）：

```powershell
$env:WW_API_KEY = "<api_key>"
# CN 号（模型路由到 workbuddy 渠道的某个可用模型）
python tools\acceptance_chat.py --ww-url http://<host>:7863 --model workbuddy\<model> --count 25 --out cn_run.jsonl
# Intl 号
python tools\acceptance_chat.py --ww-url http://<host>:7863 --model workbuddyai\<model> --count 25 --out intl_run.jsonl
```

- [ ] CN：`SUMMARY {"total":25,"passed":25,"failed":0}`，`cn_run.jsonl` 全部 `"ok":true`。
- [ ] Intl：`SUMMARY {"total":25,"passed":25,"failed":0}`，`intl_run.jsonl` 全部 `"ok":true`。
- [ ] 全程无 `401`、无 `12153`、无 `no_healthy_account`（出现即失败，需排查 token 是否过期/画像被拒）。
- 采集：两号的 SUMMARY 与 jsonl 存证路径；若出现失败，记录 `i/status/markers`。

> 说明：`--model` 必须是会被路由到**被测账号所在渠道**的模型（`<channel>/<上游模型名>`）。若该渠道多号，
> 建议临时只保留被测号，或用面板「停用」其他号，保证请求稳定命中目标号。

## 5. GUI 状态检查

- [ ] **正常**：签名成功且 token 剩余充足时显示「正常」+ 剩余 `mm:ss`。
- [ ] **即将过期**：令 token 剩余 < 120s（或等待自然临近），显示「即将过期」。
- [ ] **需重登**：对某号触发上游 `12153`（或 ww 侧标记 `session_dead`），显示「需重登」。
- [ ] **签名失败**：暂时改名/移走该号 SDK 目录或断网，签名失败显示「签名失败」+ 备注错误。
- [ ] **签名中**：签名进行中短暂可见。
- [ ] 连接状态：正确显示「已连接 / 未配置 / 离线」；未配置/离线时「刷新 / 全部重签」禁用。
- [ ] 「全部重签」「逐行重签」「设置（含 API Key 👁/复制）」「日志」可用；API Key 不出现在日志。

## 6. CN 画像真机偏差记录（未实证项）

CN 画像为 **best-effort（无 CN 样本，未实证）**。需对照真机官方 CN 客户端采集到的画像，核对关键字段：

- [ ] 取 CN 号 profile：`GET /api/device/targets?channel=workbuddy`（或 GUI 日志）→ 记录字段 13/14/5/21 等。
- [ ] 与官方 CN 客户端真实画像对比，重点：
  | 字段 | 含义 | 参考（Intl） | CN 实测 | 偏差/结论 |
  |---|---|---|---|---|
  | 13 | 进程名 | `file_WorkBuddyAI-app.exe` | ____ | ____ |
  | 14 | 版本串 | `file_5.12.5` | ____ | ____ |
  | 5 | OS 版本 | `10.0.26200` | ____ | ____ |
  | 21 | 常量 | `34404` | ____ | ____ |
- [ ] 结论：CN 是否被上游接受（连续 chat 通过 = 强证据）；记录的偏差是否需修正 ww 侧 CN 预设/常量。
- 标注：**CN 画像 schema 未实证**，本条仅记录真机观测，不把推断写成实测。

## 7. 回滚 / 清理（可选）

- 客户端停止后，token 到期该号走降级链（`ErrChannelUnavailable`→备胎），不影响其它渠道；无需在 ww 侧手工清理。
- 如需彻底回退：停用客户端即可；ww 旧版本忽略 `data/device-profiles-*.json` 与新端点。

## 8. 执行记录（执行者填写）

**环境**：客户端版本 ____ ｜ CN SDK 版本 ____ ｜ Intl SDK 版本 ____ ｜ ww 版本 ____ ｜ 日期 ____

| 项 | CN 号 | Intl 号 |
|---|---|---|
| channel/uid | ____ | ____ |
| variant/channel_id/version | domestic/109144/____ | overseas/400111/5.12.5 |
| 首次签名时间 / token 长度 / 前缀 | ____ / ____ / v3:____ | ____ / ____ / v3:____ |
| PUT /api/device/token 结果 | 200 / ____ | 200 / ____ |
| 连续 chat SUMMARY（count=25） | ____ | ____ |
| 401 / 12153 次数 | ____ | ____ |
| GUI 状态检查 | ☐通过 | ☐通过 |
| 证据文件 | cn_run.jsonl | intl_run.jsonl |

**CN 画像结论**：____________________________________________________

**总体判定**：☐ 通过 ｜ ☐ 不通过（原因：____________）

**执行人 / 签名**：____________
