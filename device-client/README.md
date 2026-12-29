# wildwork-device-client（Windows 设备签名客户端）

连到 wild-work（ww）网关，拉取每个 workbuddy（CN）/ workbuddyai（Intl）账号的设备画像，
用本机**官方 TuringShield SDK + Frida** 把 SDK 自采集的画像缓冲替换为 ww 下发画像，签出真实
`v3:` device token 并按节奏回推。画像（身份）由 ww 统一生成管理，客户端只负责「换 token」。

> 决议：R186。术语：**指纹/profile** = 长期设备画像；**device token** = 官方 SDK 用某画像签发的
> 短期令牌（5–10 分钟），二者绝不混用。

## 目录

```
device-client/
  run_client.py          # 入口（GUI），PyInstaller script
  wwdevice/              # 核心包（config/api/signer/engine/frida_signer/gui/viewmodel/instance/demo）
  wwdevice/assets/node_runner.cjs  # Node 侧签名驱动（随包）
  client.spec            # PyInstaller one-folder 配置
  build.py               # 打包辅助（--check 校验 / 构建）
  requirements.txt       # 运行与构建依赖
  tests/                 # pytest（CI 可复跑；假 Signer，无需真 SDK）
```

## 依赖

- **Python 3.10+**（分发包已内置 Python 运行时，最终用户无需安装）
- **Node.js**：签名时由客户端 spawn Node 执行 `node_runner.cjs`。可用随包 `vendor/node.exe`
  （构建时 `--node-exe` 打入）或本机 `node`（`NODE_EXE` 环境变量指定）。
- **Python 库**：`frida`、`cryptography`（token B 本地校验，可选）、`pystray`+`Pillow`（托盘，可选）。
  见 `requirements.txt`。
- **官方 TuringShield SDK**（本机已装 WorkBuddy 客户端自带，**不分发闭源 DLL**）：
  目录含 `build/Release/TuringShieldSDK.dll` 与 `turing-sdk-variant.json`。

安装依赖：`python -m pip install -r requirements.txt`

## SDK 定位（domestic / overseas）

客户端按账号**变体**定位 SDK：

- **自动定位**：在常见官方安装目录下探测含 `turing-sdk-variant.json` 的 `turing-sdk` 目录，
  读 `{"variant":"domestic"|"overseas"}` 匹配请求变体；候选根可用环境变量
  `WW_TURING_SDK_ROOTS`（`;`/`:` 分隔）扩展。
- **手动配置**：在「设置」里按渠道分别指定 SDK 目录（`config.json` 的 `sdk_paths` 映射），
  显式路径优先于自动探测；变体不匹配/缺 DLL 会给出可行动错误。
- CN（`domestic`）/ Intl（`overseas`）为**不同变体 SDK**，各装各的客户端即各有目录。

## 运行

```powershell
# 开发期直接运行（已安装依赖）
python run_client.py

# 离线演示（内置内存 ww + 假 Signer，无需网关/真 SDK/Node）
python run_client.py --demo

# 无托盘
python run_client.py --no-tray
```

分发包运行：解压 `wildwork-device-client/` 后双击 `wildwork-device-client.exe`（one-folder，绿色免安装）。

## 配置

配置文件：`%APPDATA%\wildwork-device-client\config.json`

| 字段 | 说明 |
|---|---|
| `ww_url` | 网关地址（如 `http://<host>:7863`） |
| `api_key` | 面板 API Key（受限 ACL，**绝不写入日志**） |
| `channels` | 启用的渠道（`workbuddy` / `workbuddyai`） |
| `poll_seconds` | 轮询间隔（默认 60） |
| `autostart` | 开机自启（默认 false） |
| `sdk_paths` | 各渠道 SDK 目录手配（可选，缺则自动定位） |

调度：单后台线程每 60s 拉 `GET /api/device/targets`；每号仅「无 token 或剩余 < 120s」才签一次；
**签名串行**；单号失败指数退避、不阻塞其他号；新号自动纳入、删号自动停。
签出后 `PUT /api/device/token`（`channel/uid/token/ttl_seconds`）回推。

## 构建（Windows x64）

PyInstaller **不支持交叉编译**，one-folder 产物须在 Windows 上构建：

```powershell
cd device-client
python -m pip install -r requirements.txt
python build.py --check                 # 校验入口/随包资产/spec（任意 OS 可跑）
python build.py                          # 产出 dist\wildwork-device-client\（one-folder）
# 可选：把 Windows node.exe 一起打入 vendor/
python build.py --node-exe C:\path\to\node.exe
```

产出 `dist/wildwork-device-client/` 目录即分发包（不制作安装器、不做自动升级）。

## 安全与已知限制

- **公网 HTTP 明文（R186）**：ww 为裸 HTTP；客户端从公网连时 `api_key`（长期凭据）与 token
  **明文传输**，风险与该部署面等价。加固（反代 TLS）属后续项，不在本客户端范围。
- **CN 画像 schema 未实证**：CN 进程名/版本为 best-effort，靠真机验收纠偏；变体 product/version
  为编译期快照。
- **真 token 无法自动化测**：CI 仅覆盖假 Signer 的调度/推送/状态机；真 `v3:` token 仅真机。
- 客户端不运行 ⇒ token 过期后该号走网关降级链（`ErrChannelUnavailable`→备胎），不 502、不罚号。
- 签名串行：账号极多、单次签名极慢逼近 TTL 时可能刷新滞后。
