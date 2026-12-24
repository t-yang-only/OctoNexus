# OctoNexus Rust 重写交付报告（Beta 隔离实例）

- 日期：2026-12-22（Asia/Shanghai）
- 分支：`feat/rust-rewrite`（Go 基线 `main@9f4a03e` 只读保留，未作任何修改）
- 目标主机：`HK4H8G`（Ubuntu 24.04 LTS，原生二进制 + systemd，无 Docker）
- Beta 实例：`https://beta.yangonly.com/` → nginx → `127.0.0.1:18088`（Rust），sing-box 子进程 `127.0.0.1:10808`
- 生产隔离：未修改/停止/覆盖 `api.yangonly.com` 及其生产数据库；所有数据、端口、目录、systemd 单元均为 beta 独立副本

---

## 1. 交付物与目录

| 路径 | 说明 |
|---|---|
| `docs/rust-rewrite-spec.md` | 架构与接口契约（Phase 0 冻结） |
| `docs/parity-checklist.md` | 251 项对齐清单（逐项状态与证据） |
| `docs/delivery-report.md` | 本交付报告 |
| `rust-backend/` | Rust 服务源码（axum/tokio/sqlx/reqwest rustls/rust-embed/serde/tracing 等） |
| `scripts/e2e-beta.mjs` | 可复用端到端测试脚本（凭证仅从环境变量读取，无硬编码密钥） |
| `rust-backend/tests/` | 真实 SQLite 快照 CRUD 测试 + 本地 mock 上游集成测试 |
| `/opt/octonexus-beta/octonexus` | 线上 beta Rust 二进制（24,249,432 bytes） |
| `/var/lib/octonexus-beta/` | beta 配置、数据库、sing-box 配置、日志与缓存（与生产隔离） |
| `/etc/systemd/system/octonexus-beta.service` | beta 独立 systemd 单元（Restart=on-failure, KillMode=control-group） |
| `/opt/octonexus-beta/rollback/` | 回滚资产（Go 二进制、原 Go unit、历史 Rust 二进制） |
| `/var/lib/octonexus-beta/backups/octonexus.db.pre-rust-20261221205816` | Rust 切换前 beta 数据库备份 |

---

## 2. 功能实现概览

- **配置/存储**：`start --config`、`passwd`、`version` CLI；SQLite DDL 与 003–029 迁移记录兼容；PRAGMA（WAL、foreign_keys、busy_timeout、mmap 等）；Go 时间格式双向兼容；27 张表全量解码。
- **HTTP API（122 路由）**：用户/JWT、API Key、渠道（含 fetch-model/balance/test/probe-concurrency）、分组（含嵌套、自动分组正则优先、runtime 字段、SSE events）、模型/价格预设（187 项）、设置导入导出（JSON/ZIP）、统计、日志（异步批量写入、SSE overview、停止/清理）、监控、代理池、站点/站点渠道、更新检查与自更新、rust-embed 前端静态资源、CORS。
- **中继引擎**：Chat/Responses/Anthropic 协议候选与转换；透传/转换、非流式/SSE 零缓冲逐帧转发；`[DONE]`/`message_stop` 终结帧；客户端断开立即取消上游；`previous_response_id` 尚未实现（见 §6）；分组 manual/failover/load_balance、冷却、亲和、单探针恢复、Key 并发限制；异步请求日志与计费统计；图片三类接口（JSON generations、multipart edits/variations、BodyCache 内存阈值+磁盘溢写、流式 model 重写且保持 boundary、usage 扫描、无缓冲响应头）。
- **ProxyEngine**：Clash YAML/Base64 解析（ss/vmess/vless+reality/trojan/hysteria2/tuic/socks/http）、稳定 node_key、地区分类、确定性 sing-box 单端口 `mixed` inbound + `auth_user` 出口路由、urltest 组、SIGHUP 热重载、健康探测、setsid+Pdeathsig 进程组托管、异常退避拉起、日志脱敏。
- **Sitesync**：平台探测、new-api 管理平台登录/令牌/分组/模型拉取、快照持久化、投影 Channel/Key/Model/Grant/Binding、正则优先自动分组；sub2api/checkin/导入等存在部分简化（见 §6）。
- **安全**：响应错误包络与 Go 兼容；敏感头/URL/订阅凭据脱敏；`masked_url` 输出；公私仓库凭据不落库。

---

## 3. Gate 验证结果

### 3.1 本地自动化测试（Gate 1 / Gate 2 核心）
执行环境：Rust 1.100.1（Windows 开发机 `stable-x86_64-pc-windows-gnu` + `CFLAGS_x86_64_pc_windows_gnu=-pipe`）。
- `cargo clippy --all-targets -- -D warnings`：**通过（0 warning / 0 error）**
- `cargo test`：**101 passed / 0 failed**
  - 单元测试 **90**：auth/JWT/bcrypt、settings 校验、schedule（含跨夜/重复日）、proxy_mode/脱敏、rhttp、clash_parser、config_gen、resolver、tester、router 路由选择/并发限制、transformer（Chat↔Anthropic↔Responses、usage、SSE 解析/转换、终结帧）、request state、channel_balance（provider 检测/URL/解析）、probe protocol 选择/不兼容判定、concurrency probe 模型打分、sitesync（uid 刷新、children 加载、token 投影等）、static_files gzip 协商、group 快照等
  - SQLite 快照测试 **4**（`tests/db_snapshot.rs`，使用 gitignored `test-data/snapshot.db`）：27 表/迁移 3..29；所有实体解码；全表 CRUD 往返；空白库建表+迁移记录
  - 本地 mock 上游集成测试 **7**（`tests/integration.rs`）：非流式 Chat+日志/计费、SSE 透传增量/顺序/usage/`[DONE]`、Anthropic 客户端跨协议 SSE 转换、Anthropic→Chat SSE usage 汇总、5xx 重试、客户端断开取消、图片 generations + multipart edits 重写

### 3.2 线上 Beta E2E（Gate 3 / Gate 4）
脚本：`scripts/e2e-beta.mjs`（凭证由本机环境变量注入，脚本内无真实密钥）。
最终全量结果：**21 / 21 PASS**（`https://beta.yangonly.com/`，2026-12-22）：

| 测试 | 结果 | 关键证据 |
|---|---|---|
| frontend.index / frontend.asset | PASS | `/` 200、`index-DJgzARpP.js` 200、cache 头正确 |
| admin.login | PASS | cookie + `/api/v1/user/status` = ok |
| admin.channel-crud / group-crud / apikey-crud | PASS | 创建/读取/更新/删除全链路 |
| admin.proxy-ui | PASS | engine running，nodes=99 groups=12 subs=2，订阅 URL 脱敏且不泄露 outbound |
| admin.group-events-sse | PASS | 收到 `event: changed` + `event: deleted`，分组带 `runtime` 字段 |
| admin.channel-probe-balance-concurrency-fetch | PASS | channel/test ok latency=50ms；balance 不支持 provider 返回 supported=false；probe-concurrency ok conc=2 ceiling=true；fetch-model=6 |
| relay.non-stream | PASS | 200，tokens=43 |
| relay.sse-stream | PASS | 200 SSE，chunks=12 frames=19 `[DONE]`，firstByte=1ms total=303ms |
| relay.sse-client-abort | PASS | 首块后断开，上游取消，日志 status=canceled |
| relay.logs-and-billing | PASS | 日志列表/汇总/详情 body/effective body 完整，canceled 记录存在 |
| images.generations | PASS | 200 entries=1（真实 HTTPS→nginx→axum→上游 mock） |
| images.edits-multipart | PASS | 真实 multipart 上传，上游确认 `model_rewritten=true, has_image=true` |
| images.variations-multipart | PASS | 真实 multipart 上传，上游确认 `model_rewritten=true, has_image=true` |
| proxy.exit-probe | PASS | 3/3 节点探测成功，3 个不同出口 IP |
| proxy.key-exit-routing | PASS | 同渠道两个 Key 经 sing-box `auth_user` 分流：DE=82.139.234.148，TW=103.129.181.203（与节点探测一致，区别于直连 185.243.43.164/客户端 111.58.208.239） |
| sitesync.detect-and-regex | PASS | detect=api；正则 `^gpt-5\.4(-pro)?$` 仅匹配 gpt-5.4/gpt-5.4-pro |
| sitesync.dry-run-list | PASS | site list / archived / site-channel list 正常，无副作用 |
| sitesync.real-sync-regex-projection | PASS | 真实 new-api 流程（登录→tokens→groups→models→投影）：2 groups / 2 tokens / 10 model rows（6 unique）/ 4 projected channels（Chat protocol=2，Anthropic protocol=8）；全局自动分组正则仅收 gpt-5.4、gpt-5.4-pro；清理后残留为 0 |

补充手工/专项验证：
- `GET /api/v1/update`：200，`tag_name=v0.13.13`；`GET /api/v1/update/now-version`：200 `"v0.13.13"`。
- `GET /v1/responses` WebSocket：101 握手；`generate:false` 预热返回 `response.created` + `response.completed`；真实 `response.create`（deepseek）经内部转发返回完整事件序列（`response.created`→…→`response.output_text.delta`→`response.completed`）。
- 过程中未出现 5xx（E2E 与压测 1600/1600 全 200）；服务 `NRestarts=0`；journal 无 panic/error；sing-box 子进程存活且无僵尸；测试资源全部清理（sites=0、无 `e2e-`/`__bench` 残留，全局自动分组设置复位 0）。

> 测试替身说明（真实链路验证，不含伪造通过）：
> - staging 上现有图片渠道的 provider Key 均不可用（channel 16 key 21 上游返回 `API_KEY_DISABLED`；channel 17 image key 78 历史 0 成功/28 失败，key 75 返回 `Image generation is not enabled for this group`），因此图片 E2E 在 beta 主机上启动仅监听 `127.0.0.1:18091` 的 OpenAI 兼容 mock 图片上游，客户端请求仍走真实公网 HTTPS→nginx→Rust 中继→BodyCache/multipart 重写→HTTP 上游，且 mock 端逐项断言 `model` 被改写为上游模型名、`image` 文件分片完整。本地集成测试另有真实 multipart 改写断言。
> - staging 无真实站点（sites=0），因此 sitesync 实测在 beta 主机启动仅监听 `127.0.0.1:18093` 的 new-api 兼容 mock 站点，完整覆盖登录、tokens、groups、models、投影与正则自动分组。

### 3.3 资源与稳定性压测（Rust vs Go，同机同脚本同上游）
方法：在 HK4H8G 上以 `bench_load.py` 直连 `127.0.0.1:18088`（Rust）与隔离的 Go 基线副本 `127.0.0.1:18090`（独立 DB 副本，关闭其 sing-box 避免端口冲突），同一本地 mock 上游 `127.0.0.1:18094`；预热 10 次后，40 并发完成 1600 次请求（75% 非流式 / 25% SSE，SSE 5 chunk 带延迟），随后 60 次 SSE 中途断开，采样 `/proc/<pid>/status`、fd、子进程状态。

| 指标 | Rust（beta 实机） | Go（基线副本） | 对比 |
|---|---:|---:|---:|
| 二进制大小 | 24,249,432 B（23.1 MiB） | 53,620,896 B（51.1 MiB） | **-54.8%** |
| 1600 请求耗时 / RPS | 2.954 s / 541.7 | 2.837 s / 564.1 | 基本持平（-4.0%，客户端 Python 线程为主要瓶颈） |
| CPU ticks（utime+stime 增量） | 211 | 218 | -3.2% |
| RSS 空闲（冷启动） | ~32.2 MB | ~50.7 MB | **-36.5%** |
| RSS 峰值（压测中） | 46,924 KB | 63,428 KB | **-26.0%** |
| RSS 结束（静置 2s） | 45,636 KB | 61,872 KB | **-26.2%** |
| 线程数（峰值/结束） | 8 / 8 | 12 / 12 | Rust 更低 |
| 文件描述符（峰值/结束） | 108 / 22 | 102 / 13 | 峰值相近，无泄漏（结束回落到基线附近） |
| 请求状态 | 200×1600，0 error | 200×1600，0 error | 双方一致 |
| SSE 断开 | 60/60 成功取消 | 60/60 成功取消 | 双方日志 canceled |
| 僵尸子进程 | 0 | 0 | 无僵尸 |
| 服务重启次数 | 0（systemd NRestarts=0） | N/A | 稳定 |

结论：Rust 进程内存约为 Go 的 68%–74%，二进制体积缩小约 55%，CPU 略低，吞吐在客户端瓶颈下相当；压测前后 fd/线程/子进程均无泄漏或僵尸。

---

## 4. 主要运行 / 回滚命令

```bash
# 当前状态与实时日志
systemctl status octonexus-beta
journalctl -u octonexus-beta -f --no-pager
curl -sS -o /dev/null -w '%{http_code}\n' https://beta.yangonly.com/
curl -sS -o /dev/null -w '%{http_code}\n' http://127.0.0.1:18088/

# 启动 / 停止 / 重启（只影响 beta 隔离单元）
systemctl start octonexus-beta
systemctl stop octonexus-beta
systemctl restart octonexus-beta

# 重新构建并部署 Rust（无 Docker）
cd rust-backend
tar -czf /tmp/rust-src.tar.gz --exclude=target --exclude=test-data --exclude=test-run Cargo.toml Cargo.lock src tests
scp /tmp/rust-src.tar.gz HK4H8G:/tmp/rust-src.tar.gz
ssh HK4H8G 'cd /root/rust-build/rust-backend && tar -xzf /tmp/rust-src.tar.gz && PATH=/root/.cargo/bin:$PATH cargo build --release'
ssh HK4H8G 'systemctl stop octonexus-beta && install -m 0755 /root/rust-build/rust-backend/target/release/octonexus /opt/octonexus-beta/octonexus && systemctl start octonexus-beta && systemctl is-active octonexus-beta'

# 本机源码覆盖 rust-embed 的静态前端位于 /root/rust-build/static（Cargo 构建时 ../static）
```

### 回滚到上一版 Rust
```bash
ssh HK4H8G
ls -lt /opt/octonexus-beta/rollback/octonexus-rust-prev-* | head
systemctl stop octonexus-beta
install -m 0755 /opt/octonexus-beta/rollback/octonexus-rust-prev-<timestamp> /opt/octonexus-beta/octonexus
systemctl start octonexus-beta
```

### 回滚到 Go 基线（仅 beta）
```bash
ssh HK4H8G
systemctl stop octonexus-beta
install -m 0755 /opt/octonexus-beta/rollback/octonexus-go-20261221205815 /opt/octonexus-beta/octonexus
cp /opt/octonexus-beta/rollback/octonexus-beta.service.go /etc/systemd/system/octonexus-beta.service
# 如需恢复切换前 beta 数据库（会回到 Rust 切换前状态）：
# rm -f /var/lib/octonexus-beta/octonexus.db-wal /var/lib/octonexus-beta/octonexus.db-shm
# install -o octonexus -g octonexus -m 0640 /var/lib/octonexus-beta/backups/octonexus.db.pre-rust-20261221205816 /var/lib/octonexus-beta/octonexus.db
systemctl daemon-reload
systemctl start octonexus-beta
systemctl status octonexus-beta
```

### 重跑 E2E（凭证仅通过本机环境变量传入）
```bash
export E2E_ADMIN_PASS="$(grep '^password:' deploy-local/staging-credentials.txt | sed 's/password: //' | tr -d '\r\n')"
export E2E_API_KEY="<beta API key>"
export E2E_GROUP=deepseek
# 可选（使用 HK4H8G 上的本地 mock 测试替身）：
# E2E_IMAGE_BASE_URL=http://127.0.0.1:18091
# E2E_PROXY_ECHO_BASE=http://185.243.43.164:18092 E2E_ECHO_DIRECT_IP=185.243.43.164
# E2E_SITE_MOCK_URL=http://127.0.0.1:18093 E2E_BENCH_UPSTREAM_URL=http://127.0.0.1:18094
node scripts/e2e-beta.mjs
```

---

## 5. 调试闭环中发现并修复的真实缺陷（Phase 5）

1. **SSE 终结帧被丢弃**：转换/透传循环匹配终结帧后先 `break` 导致 `[DONE]`/`message_stop` 未 yield；改为先 yield 再结束，集成测试覆盖。
2. **非流式日志缺少响应体**：`response_body` 在 `guard.finish(success)` 之后才写入导致日志为空；调整写入顺序并断言日志 detail。
3. **Anthropic→Chat 流式 usage 输入 token 丢失**：`message_start` 的 input/cache token 未携带到 Chat 最终 usage chunk；在 `StreamConverter` 中传递并在聚合时补齐，集成测试覆盖。
4. **ChannelDetail / SiteAccount 反序列化缺省值**：E2E 创建渠道/站点返回 422 `missing field id`；为 id/keys/models/grants、Site 与 SiteAccount 字段补充 `#[serde(default)]` 并重建部署。
5. **Linux 构建 `CommandExt` 未使用导入**：清理后 release 构建与 clippy 均无警告。
6. **Sitesync 登录后 `New-Api-User` 头缺失**：登录响应里的用户 ID 虽已落库但当前同步内存中的 account 未刷新，后续 `/api/token/` 等请求 401；新增 `refresh_managed_account_uid` 并同步刷新 checkin/create-token 路径，补单元测试；E2E 实测 2 groups/2 tokens 通过。
7. **Sitesync 投影渠道数为 0**：`load_site_account` 只查 `site_accounts` 主表，未加载 tokens/user_groups/models 子表导致 `project_account` 无模型可投影；改用 `site::site_account_get` 附带子表，补单元测试；E2E 实测投影 4 个渠道（Chat protocol=2 / Anthropic protocol=8）通过。
8. **Update latest 解析失败**：rustls/reqwest 默认无 User-Agent，GitHub API 返回纯文本 403 导致 JSON 解析错误；添加 `User-Agent: octopus/v0.13.13`，线上返回 200 及最新 tag。
9. **WebSocket `/v1/responses` 回合 401**：内部合成请求缺少认证中间件注入的 `ApiKeyAuthInfo` 扩展，`forward_text` 判定未认证；透传扩展后线上 WS 预热 + 真实模型流式回合均成功。
10. **测试脚本与校验修正**（非服务缺陷）：SSE 断言避免锁定/提前消费流并兼容推理内容字段；`POST /account/sync/:id` 补 `application/json`；site-channel 断言按真实 DTO（groups/projected_channel_ids）校验；E2E 清理逻辑确保临时渠道/分组/Key/站点归零。

---

## 6. 已知差距与后续建议（如实披露）

1. **数据库后端**：运行时仅支持 SQLite；配置 MySQL/Postgres 会返回明确错误。Go 基线部署目标为 SQLite，beta 与快照测试均为 SQLite。
2. **Responses replay store**：未实现按 response ID 保存/重建 `previous_response_id` 链、TTL 清理与 `previous_response_not_found` 归一化。
3. **视频占位转换**：Chat/Messages/Responses 中的 video placeholder 检测/还原未实现。
4. **WebSocket `/v1/responses`**：已实现入站升级、`generate:false` 预热、`response.create` 转发（HTTP SSE 管线）与基础错误事件；尚未实现上游 WebSocket 传输（`ws_mode auto/off` 的上游 WS）、回合排队与进行中取消。
5. **协议兼容学习缓存**：中继主路径已实现固定候选回退与不兼容判定，尚未接入 30m TTL 学习缓存；探针并发能力为简化分波模型（未实现 Go 的 SSE 在途保持窗口以精确测并发接纳数）。
6. **Sitesync 高阶能力**：new-api 管理平台主流程（登录/令牌/分组/模型/投影/正则自动分组）已线上验证；sub2api 完整登录刷新、Cloudflare 防护检测/Retry-After、random checkin 调度、all-api-hub/metapi 深度导入语义与 Go 仍可能有差异；`StatsSiteModelBackfill`/`StatsMonitorBackfill` 目前仅置位标记，未重建历史聚合。
7. **Checklist 状态**：251 项中 `[x] 110 / [~] 138 / [ ] 3`（`[ ]` 为 MySQL/Postgres、replay store、video；`[~]` 为已实现但自动化覆盖不足或部分行为简化，详见 `docs/parity-checklist.md` 与上列差距）。
8. **测试替身限制**：staging 图片 provider Key 不可用（见 §3.2 说明），图片三类接口线上 E2E 使用本机 mock 上游验证真实转发/改写/日志链路；建议更换可用图片 provider Key 后再跑一次真实生图。sitesync 线上验证使用 new-api 兼容 mock 站点，建议在 beta 配置真实站点后执行 `sync-all` 复验。

---

## 7. 安全审计（Phase 6）

- `git status --short`：仅新增 `docs/`、`rust-backend/`、`scripts/e2e-beta.mjs`；Go 基线文件无改动（排除新增目录后 `git diff --stat HEAD` 为空）。
- 敏感文件隔离：`deploy-local/`、`rust-backend/test-data/`、`rust-backend/target/`、`rust-backend/test-run/`、`*.db*` 均被 `.gitignore` 忽略；真实凭证仅通过本机环境变量/服务器隔离文件读取，未写入仓库或测试夹具。
- 关键词扫描（`sk-octopus-`、密码赋值、私钥、`subscribe`/`sub?`/`token=` 订阅 URL）在 `rust-backend/src`、`rust-backend/tests`、`scripts/e2e-beta.mjs`、`docs` 中无真实密钥；命中项仅为脱敏单测/方法名与 mock 测试口令。
- 服务器临时 Go 基准副本 `/tmp/go-bench` 已删除；测试 mock 进程已全部停止；仅保留 beta 服务与 sing-box 子进程（`127.0.0.1:18088` / `127.0.0.1:10808`）。
- 服务运行态：`ActiveState=active`，`NRestarts=0`，journal 无 panic/error，子进程无僵尸（`ps` 实测）。
