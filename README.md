# FuckGPT Go 复刻版

`FuckGPT`（Python/FastAPI）的 Go 语言完整复刻实现。后端全部使用 Go 重写，数据库、HTTP API 契约与前端构建产物与原项目保持一致。

## 运行（conda `kafa` 环境）

```powershell
# 方式一：脚本（构建 + 启动）
.\scripts\run_kafa.ps1
# 或双击 / 命令行
start_kafa.bat

# 方式二：直接使用 go run
conda run -n kafa go run . --host 0.0.0.0 --port 8000
```

启动后访问 `http://localhost:8000`。

> 如本机 8000 端口仍被原 Python 服务占用，请先停止原服务，或改用 `--port 8001`。

## 构建

```powershell
conda run -n kafa go build -o fuckgpt-go.exe .
```

## 目录结构

```text
.
├── main.go                  # 入口：加载 .env、初始化数据库、启动后台服务、挂载 HTTP/SPA
├── web/static/              # 前端构建产物（由 Go 静态托管，SPA fallback）
├── data/                    # 运行数据（邮箱池、自动注册状态等）
├── account_manager.db       # SQLite 数据库（与原项目表结构一致）
├── internal/
│   ├── core/                # SQLite、时间/JSON 工具、配置存储、鉴权/CORS 中间件
│   ├── api/                 # HTTP 路由处理器（各切片文件自注册）
│   ├── providers/           # 邮箱/接码/验证码/代理/推送 provider 驱动与配置
│   ├── mailboxes/           # 邮箱分配生命周期、邮箱资源存储与池
│   ├── accounts/            # 账号聚合、账号图、导出、推送
│   ├── tasks/               # 任务运行时、自动注册、邮箱恢复、动作/检测
│   ├── platforms/           # ChatGPT / Cursor / Kiro 平台实现与桌面集成
│   ├── workflows/           # 工作流定义、运行、批次、预设
│   ├── kakaopipe/           # Kakao 提链/扫码流水线
│   ├── kaikaimail/          # KaikaiMail 客户端、邮箱池与自动获取
│   ├── bg/                  # 后台服务生命周期钩子
│   └── plugins/             # 领域包空导入聚合
└── scripts/                 # 运行脚本
```

## 配置

- `.env`：可选，字段与原项目 `.env.example` 一致（`APP_PASSWORD`、`ACCOUNT_MANAGER_DATABASE_URL` 等）。
- 数据库默认使用项目根目录 `account_manager.db`；可通过 `ACCOUNT_MANAGER_DATABASE_URL=sqlite:///./path/to.db` 覆盖。
- 前端设置页的全部配置均写入 `configs` / `provider_settings` 表，与原项目兼容。

## 代理流量优化

- 协议注册默认与主项目当前实现一致：**浏览器上下文 Sentinel 优先**（授权会话初始化及密码/验证码/创建账号的 Sentinel token 均由真实浏览器上下文中的官方 SDK 生成，避免创建账号被 OpenAI 风控 `registration_disallowed`）；遇到纯 HTTP 可恢复的错误（如已提交邮箱的 `invalid_auth_step`）直接在纯 HTTP 会话中重发并校验邮箱验证码。设置 `CHATGPT_PROTOCOL_PURE_HTTP=1` 可切回低流量的纯 HTTP 优先模式（约 0.1–0.5 MB/次，但创建账号更容易被风控拒绝）。
- 代理服务配置需与主项目保持一致（前置代理 `front_proxy_url` 与 `proxy/api_extract` 的 `proxy_api_url`）；旧代理池（如 region=kr 的 udealproxy）出口容易被 OpenAI 拒绝。
- 浏览器上下文（浏览器注册、回退、Codex OAuth 等）默认拦截第三方广告/统计与 Sentry/Cloudflare Insights 遥测，并使用共享磁盘缓存 `data/browser-cache`（跨账号复用静态 JS/CSS）及后台网络禁用参数减少 Chrome 自身流量。
- 侧边栏「资源拦截」页面可分别开关图片、字体、媒体、Cloudflare/Sentry 遥测与广告统计；默认仅开启广告统计和遥测，图片/字体/媒体按需开启。保存后对新启动的浏览器生效。
- 环境变量开关：`BROWSER_OPTIMIZE=0` 关闭浏览器优化；`BROWSER_BLOCK_RESOURCES=0` 仅关闭全部资源拦截；`BROWSER_DISABLE_CACHE=1` 关闭共享缓存；`BROWSER_CACHE_DIR=...` 自定义缓存目录。
- 所有阶段的实测流量仍会通过本地计量代理写入 `account_traffic_events`，账号页“流量”列可查看明细。
