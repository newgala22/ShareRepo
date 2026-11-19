# sharerepo 项目规则

## 项目概览
- Go 1.26，module 名为 `sharerepo`；单二进制 Web 服务，用于共享 Git 仓库。
- 入口 `cmd/sharerepo/main.go`；核心逻辑在 `internal/{auth,config,db,gitread,gitstore,store}` 与 `web/`。
- SQLite 使用 modernc.org/sqlite（纯 Go，无需 CGO）；生产模式下模板与静态资源通过 `web/render.go` 的 `go:embed` 打包，改 HTML/CSS 后需重新编译；设置 `SHAREREPO_DEV=1` 后改为从 `web/` 目录实时读取，改完刷新浏览器即生效，无需重新编译或重启。
- 运行期依赖系统 `git` CLI，调用集中在 `internal/gitread` / `internal/gitstore`。

## 常用命令
- 构建：`go build ./...`
- 本地运行：`go run ./cmd/sharerepo`
- 前端开发（改 HTML/CSS 免编译）：`SHAREREPO_DEV=1 go run ./cmd/sharerepo`
- 测试：`go test ./...`
- 静态检查：`go vet ./...`
- 格式化：`gofmt -w <改动的文件>`

## 编码约定
- 注释与用户可见文案使用中文，与现有代码保持一致。
- 新增配置项统一加到 `internal/config/config.go` 的 `Config`，环境变量前缀 `SHAREREPO_`，并同步更新 `.env.example`。
- 不要在 handler 中直接 `exec` 外部命令，复用 `internal/gitread`、`internal/gitstore` 的封装。
- 数据库 schema 变更放在 `internal/db`，需保证已有库可升级。

## 安全约束
- 渲染用户提交的内容前必须经过 bluemonday 清洗，不要绕过 `web/render.go` 的既有渲染流程。
- 改动分享链接、Cookie 签名或密码校验时，同步检查 `web/share.go`，避免签名与校验逻辑不一致。
- 不提交 `.env`、`sharerepo.db*`、`repos/` 下的实际仓库数据。

## 其他
- 代码更改后生成一条英文的精简的commit message