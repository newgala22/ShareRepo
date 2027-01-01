# ShareRepo

ShareRepo 是一个自托管的Git仓库分享服务：用熟悉的 `git push` 上传私有仓库，把仓库变成一条随时可撤销、可选密码与有效期的只读链接。

面向的场景很简单——临时把某个仓库交给同事、客户或面试官看，又不想把整个项目公开到GitHub，收到链接的人无需注册，打开即可浏览文件树、代码、commit 历史与 diff；你随时可以撤销分享或让它到期自动失效。

示例截图：  
![ShareRepo 界面预览](assets/images/sharerepo-demo.png)
示例站点: https://sharerepo.cloud/gala-22/sharerepo/  
(为节省服务器资源，中国时间凌晨1点-7点，示例站为关闭状态)

## 功能特性

- **Git 推送**：完整的 Git Smart HTTP 协议实现，`git push` / `git clone` 与日常使用 GitHub 无差别，仅仓库所有者可推送。
- **推送令牌**：在「设置」中生成 `srp_` 前缀令牌，作为 Basic Auth 的密码使用，数据库只保存 SHA-256 哈希，可随时吊销。
- **只读浏览**：目录树、文件内容、行号、语法高亮、Markdown 渲染（含根目录 README）、commit 列表与逐文件 diff。
- **分享链接**：地址与 GitHub 一致（`/用户名/仓库名`），支持独立访问密码、自定义有效期、随时撤销与恢复。
- **访客记录**：记录访问时间、IP、浏览器与系统；同一分享同一 IP 在 3 分钟窗口内的重复访问只计一次。
- **账号体系**：邮箱 + 密码注册登录，也可接入 GitHub OAuth；同邮箱会自动绑定到已有账号。
- **仓库管理**：创建、重命名、删除仓库，维护描述与主页地址，列表中一目了然看到分享状态。
- **界面体验**：GitHub 风格布局、浅色/深色主题切换、基于 fetch 的无刷新导航与弹窗。

## 技术栈

| 组件 | 说明 |
| --- | --- |
| 语言 | Go 1.26 |
| 数据库 | SQLite（`modernc.org/sqlite`，纯 Go 实现，无需 CGO） |
| Git | 调用系统 `git http-backend`，不自行实现协议 |
| 渲染 | `goldmark` + `chroma` 渲染 Markdown 与代码高亮，`bluemonday` 清洗 HTML |
| 前端 | 服务端 Go 模板 + 原生 JS/CSS，通过 `go:embed` 打包进二进制 |
| 反向代理 | Caddy（自动 HTTPS、压缩、大请求体支持） |

编译产物是单一静态二进制，运行期只依赖系统 `git`。

## 快速开始

### 依赖

- Go 1.26+
- Git（运行期必需，用于仓库初始化、读取与推送）
- 可选：Caddy（生产环境反向代理）

### 本地运行

```bash
cp .env.example .env      # 按需修改，至少固定 SHAREREPO_SECRET
go run ./cmd/sharerepo
```

打开 <http://localhost:8080> 即可。程序启动时会自动加载项目根目录下的 `.env`（已存在的环境变量优先），因此不必每次手动 export。

前端调试时设置 `SHAREREPO_DEV=true`，模板与静态资源将直接从 `web/` 目录读取，改完刷新浏览器即生效，无需重新编译。

### 构建

```bash
go build ./cmd/sharerepo
```

小内存机器建议限制并行度：`go build -p 1 ./cmd/sharerepo`。

### 环境变量

所有配置均通过环境变量提供，前缀 `SHAREREPO_`。

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `SHAREREPO_ADDR` | `:8080` | HTTP 监听地址 |
| `SHAREREPO_DB_PATH` | `sharerepo.db` | SQLite 数据库文件路径 |
| `SHAREREPO_REPO_DIR` | `repos` | 裸仓库存储目录 |
| `SHAREREPO_BASE_URL` | `http://localhost:8080` | 对外访问地址，用于生成分享链接与 OAuth 回调；为 `https://` 时自动启用 Secure Cookie |
| `SHAREREPO_SECRET` | 随机生成 | 会话与分享解锁 Cookie 的签名密钥。**必须固定**，否则每次重启所有登录态与已发出的分享解锁状态都会失效 |
| `SHAREREPO_GITHUB_CLIENT_ID` | 空 | GitHub OAuth App 的 Client ID，不使用 GitHub 登录可留空 |
| `SHAREREPO_GITHUB_CLIENT_SECRET` | 空 | GitHub OAuth App 的 Client Secret |
| `SHAREREPO_TRUST_PROXY` | `true` | 是否信任 `X-Forwarded-For` / `X-Real-IP`；端口直接暴露公网时应设为 `false` |
| `SHAREREPO_TIMEZONE` | `Asia/Shanghai` | 展示时间使用的时区（IANA 时区名）；填写非法值时会回退到系统时区 |
| `SHAREREPO_DEV` | `false` | 前端开发模式，从 `web/` 目录实时读取模板与静态资源 |

可以使用以下命令生成`SHAREREPO_SECRET` （密钥）：

```bash
openssl rand -hex 32
```

使用 GitHub 登录时，请在 GitHub Developer Settings 创建 OAuth App，回调地址填：

```
{BASE_URL}/auth/github/callback
```

## 使用流程

### 1. 注册并创建仓库

注册账号（或使用 GitHub 登录）后进入 `/dashboard`，填写名称即可创建一个空仓库。

### 2. 推送代码

先在「设置 → 推送令牌」生成令牌，然后：

```bash
git remote add sharerepo http://your-host/git/<用户名>/<仓库名>
git push sharerepo main
```

首次推送时用户名填账号名，密码填推送令牌。仓库所有者之外的任何人都会被拒绝。

### 3. 创建分享链接

在控制台对仓库创建分享，可选设置访问密码与有效天数。分享地址为：

```
{BASE_URL}/<用户名>/<仓库名>
```

有密码的链接会先展示解锁页，校验通过后写入 HMAC 签名的 HttpOnly Cookie，每次请求都会回查分享状态——撤销或过期后立即返回 404。

## 部署

### Docker Compose（推荐）

项目自带多阶段构建的 Alpine 镜像，内置 `git` 与 `git-daemon`（Alpine 将 `git-http-backend` 拆到了该子包，缺少它推送会退化为 dumb HTTP），以及 Caddy 编排：

```bash
cp .env.example .env         # 修改域名、BASE_URL、SECRET
docker compose up -d --build
```

- 仓库与数据库持久化在 Docker 命名卷 `sharerepo-data`，容器重建不丢数据
- 两个服务均配置 `restart: always`；只要 Docker 服务开机自启（`systemctl enable docker`），系统重启后容器会自动拉起，无需手动执行 `docker compose up`
- 应用只绑定 `127.0.0.1:8080`，公网流量统一走 Caddy（`deploy/Caddyfile.docker`），由 Caddy 负责自动 HTTPS、压缩、512MB 请求体上限，并关闭响应缓冲以免阻塞 git 推送。

### systemd + Caddy

仓库提供 `deploy/sharerepo.service`、`deploy/Caddyfile`、`deploy/sharerepo.env.example`：

```bash
install -m 0755 sharerepo /usr/local/bin/sharerepo
install -d -o sharerepo -g sharerepo /var/lib/sharerepo
install -m 0644 deploy/sharerepo.service /etc/systemd/system/
install -m 0640 deploy/sharerepo.env.example /etc/sharerepo/sharerepo.env   # 修改后再用
systemctl start sharerepo
```

该 unit 故意**不含 `[Install]` 段**，无法 `enable`，也不会开机自启——需要时手动 `systemctl start sharerepo`，适合不希望常驻服务的场景。

## 路由一览

| 路由 | 说明 |
| --- | --- |
| `GET /` | 首页 |
| `GET /login`、`GET /register` | 登录 / 注册 |
| `GET /auth/github`、`GET /auth/github/callback` | GitHub OAuth |
| `GET /dashboard` | 控制台：仓库、分享与访客记录 |
| `GET /settings/tokens` | 推送令牌管理 |
| `GET /git/{owner}/{repo}/info/refs` 等 | Git Smart HTTP 端点 |
| `GET /{owner}/{repo}` | 仓库落地页 / 分享门禁 |
| `GET /{owner}/{repo}/tree/{ref}` | 目录与代码浏览 |
| `GET /{owner}/{repo}/raw/{ref}` | 原始文件下载 |
| `GET /{owner}/{repo}/commits/{ref}` | commit 列表 |
| `GET /{owner}/{repo}/commit/{sha}` | commit 详情与 diff |
| `GET /healthz` | 健康检查 |

## 项目结构

```
cmd/sharerepo/      入口：加载配置、打开数据库、启动 HTTP 服务
internal/
  auth/             密码哈希、会话
  config/           环境变量与 .env 加载
  db/               SQLite schema 与增量迁移
  geoip/            IP 归属地（数据内嵌，无外部依赖）
  gitread/          仓库读取：文件树、blob、commit、diff
  gitstore/         裸仓库创建与删除
  store/            数据访问层：用户、仓库、分享、访客、令牌
web/
  server.go         路由装配
  handlers.go       认证、控制台与仓库管理
  repo_view.go      代码浏览与 commit/diff 渲染
  share.go          分享创建、密码校验、Cookie 签名
  visit.go          访客记录与统计
  git.go            git clone/push 使用 Smart HTTP 协议桥接（转发给 git http-backend）
  oauth.go          GitHub OAuth
  render.go         模板渲染、Markdown 清洗、静态资源嵌入
  templates/        Go 模板
  static/           app.css / app.js / 图标
deploy/             Caddyfile 与 systemd unit
```

## 安全设计

- 分享解锁使用 HMAC 签名 Cookie，且每次请求回查数据库，撤销/过期立即失效。
- 推送令牌仅存 SHA-256 哈希，明文只在创建时展示一次；仅仓库所有者可推送。
- Markdown 渲染结果经 `bluemonday` 清洗，避免 XSS。
- 所有未登录访问统一重定向到登录页，非所有者访问他人仓库返回 404。
- GitHub OAuth 使用 `state` 参数防范登录 CSRF，且仅以已验证邮箱作为账号绑定依据。
- 控制台的写操作（仓库、分享、令牌等）均校验 CSRF Token。

## 已知限制

- 分支名含斜杠（如 `feature/x`）暂不支持，因为 `ref` 占用单个路径段。
- 合并提交（merge commit）不展示 diff，仅显示提示信息。
- 超过 1MB 的文件不做内联预览，只提供下载；原始文件访问上限 50MB。
- 访客记录依赖反向代理传入的真实 IP，`SHAREREPO_TRUST_PROXY` 配错会导致归属地统计失真。

## 开发

```bash
go build ./...            # 构建全部包
go run ./cmd/sharerepo    # 本地运行
go test ./...             # 运行测试
go vet ./...              # 静态检查
gofmt -w <改动的文件>      # 格式化
```

约定：

- 生产模式模板与静态资源通过 `go:embed` 打包，改 HTML/CSS 后需重新编译；开发时设置 `SHAREREPO_DEV=true` 可免编译。
- 新增配置项加到 `internal/config/config.go`，并同步更新 `.env.example`。
- 不要提交 `.env`、`sharerepo.db*`、`repos/` 下的实际仓库数据。
