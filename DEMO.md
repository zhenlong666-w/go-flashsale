# 闪购集：五分钟项目演示

先让面试官看到一笔完整的交易，再用真库测试说明「为什么并发下不会超卖」。这是独立商城作品，不是京东复刻；所有订单仅模拟成交，不扣款、不发真实快递。

## 1. 演示前准备

- 按 [本机 HTTPS 演练](README.md#本机-https-演练powershell-7) 启动商城，打开 [https://localhost:18443/](https://localhost:18443/)。仅在自己的机器信任演练 CA；要给远程面试官直接访问，需按 [公网部署说明](README.md#公网演示linux-单机) 另外配置真实域名和 HTTPS。不要把本机地址当公网链接。
- 准备两个互不共享 Cookie 的浏览器会话，例如普通窗口登录演示商户、隐私窗口作为买家。可事前上架一件普通商品和一件秒杀商品，避免面试时把时间都花在填表和等场次。只用虚构的演示账号。
- 提前运行下面的后端验收并保留终端输出。冷启动要拉镜像、下载依赖和编译，不适合在五分钟里从零等环境。

## 2. 先走商城，再看代码

| 时间 | 操作 | 现场讲什么 |
| --- | --- | --- |
| 0:00–1:30 | 商户工作台上架普通商品（库存 2 件），补 6 件。买家按商品名搜索，从店名进店并刷新，再选商品加车。从商城另加一件自营商品，提交模拟订单。 | 买家看的是当前可售库存；补货重试不会再次加库存。购物车报价只是预期值，提交时 Go 在事务中重新校验价格和库存。 |
| 1:30–2:30 | 商户刷新普通订单，展示只有本店商品和小计；买家订单仍能看到跨店整单。切到已开抢的秒杀商品，抢购，打开「我的订单」模拟确认。 | 商户明细按已登录商户隔离，不信任地址里的店铺键。普通订单和秒杀预占是两条链路；秒杀未确认会超时释放。 |
| 2:30–5:00 | 展示终端中的「100 抢 1」和 Redis 限频结果，打开 `admission.go` 与 MySQL 预占事务。 | Go 并发做准入保护，MySQL 保证库存正确；两者不是一回事。再说明网络重试为何不应换幂等键。 |

普通订单提交后可展示「待发货 → 待收货 → 确认收货」。由于后台会很快模拟发货，取消与发货可能竞争；已发货就不再演示取消，不承诺每次都能赶上取消窗口。

## 3. 一条命令复现 Go 后端证据

安装并启动 Docker（含 Compose），另需 Node.js；**不必在本机安装 Go**。在仓库根目录运行：

```text
node deploy/verify-go-demo.mjs
```

脚本启动新的随机 Compose 项目，使用空卷 MySQL 和临时 Redis，不发布端口，不加载演练环境文件；成功或失败都尝试清理自己的项目。命令以 Go 测试结果为准，有用例跳过或未运行也会失败。若镜像或模块下载在本机网络受限，可用 `CI_GO_IMAGE` 指定可信的同版本 Go 镜像；已有完整的 Go 模块下载缓存时，可用 `GO_DEMO_MODULE_PROXY_DIR` 指向其中的 `pkg/mod/cache/download` 目录，以只读方式提供模块，仍按 `go.sum` 校验。不需要配置生产数据库、密码或 URL。

| 终端证据 | 面试可以讲到的代码 |
| --- | --- |
| 两个独立 HTTP 实例共用一个测试库，100 个并发请求抢 1 件，成功预占 1 次、售罄 99 次；多 SKU 部分缺货会回滚。 | [预占事务](internal/repository/mysql.go)、[并发测试](internal/repository/mysql_test.go)。Go 测试用 goroutine、起跑 channel 和 `WaitGroup` 发请求、收结果；库存靠 MySQL 的条件更新与事务，不靠 goroutine 或进程锁。 |
| 同键并发重放只建一单；确认与回收并发只移动一次库存；请求等锁跨过截止时间仍不能确认。 | [订单生命周期](internal/repository/lifecycle.go)、[确认与超时回归](internal/repository/mysql_test.go)。重复请求返回原结果；改参数不是同一个操作。 |
| 本地槽位忙是 `order_busy`；两个实例共享 Redis 额度满是 `order_rate_limited`；两者都可能在还有库存时拒绝请求。 | [Go channel 准入](internal/httpapi/admission.go)、[Redis 双实例测试](internal/repository/redis_test.go)。`select` 的 `default` 分支快速拒绝，`defer` 归还槽位；进程重启不承担库存持久化。 |
| 同一笔商户补货重放不叠加；跨店订单中每家只取自己的商品快照和小计。 | [商户事务](internal/repository/merchant.go)、[补货测试](internal/repository/merchant_restock_test.go)、[归属测试](internal/repository/merchant_test.go)。 |

`TestLocalBurst` 给出四组短时突发的分类计数和客户端 P95；P95 会随机器和环境波动。统计的是 HTTP 响应（包含拒绝），不是生产吞吐或成交 QPS。两实例指测试进程启动的两个独立 HTTP 服务及连接池，不等同于两台生产机器。

### Go 服务为什么不能收到信号就退出？

运行 `go test ./cmd/api -run '^TestServer' -v`（不需要 MySQL/Redis）。[真实 TCP 测试](cmd/api/server_test.go) 先让请求进入 handler，再模拟进程取消：worker 立即收到通知，已接请求仍能正常返回。超过宽限期的另一个用例会取消请求并关闭连接。[服务入口](cmd/api/server.go) 用两个 context 区分任务取消与 HTTP 收尾，再用 `WaitGroup` 等后台退出。单实例仍有重启间隙；订单能在重启后读回，靠的是 MySQL 持久化，不是 `WaitGroup`。

### 秒杀还没卖完，为什么请求也会被拒绝？

`TestLocalBurst` 除了报告客户端结果，还逐个读取两个 Go 实例的指标，与实际 HTTP 响应对账。售罄时看 `stock_unavailable`；还有库存但本机槽满或 Redis 共享额度用完时，分别看 `order_busy`、`order_rate_limited`。不同拒绝可能都是 `429`，只看 HTTP 状态不够。`created` 是新预占，`replayed` 是拿回同一笔订单，不代表又扣了一件库存，也不代表支付成交。

在演练部署中，从 API 容器的回环地址读取（若 Compose 项目名不同，替换 `flashsale-rehearsal`）：

```text
docker compose --env-file .env.rehearsal -p flashsale-rehearsal -f compose.deploy.yaml -f compose.rehearsal.yaml exec -T api wget -qO- http://127.0.0.1:8080/internal/metrics/reservations
```

- 这是当前 API 进程启动以来的累计快照；想看某轮演示，前后各取一次并做差。仅统计完成处理的 `POST /campaigns/:id/orders`，不会计入普通结算、订单确认或浏览主页。多个实例各自统计，重启清零。
- `latency_upper_ms` 是含上界的毫秒阈值，`latency_counts` 是**非累计**分桶次数；最后一桶超过最后一个阈值。分桶次数总和等于 `requests`。这是 API 内的处理时间，不包含 Caddy、网络或浏览器耗时，也不是单独的 MySQL 耗时。
- API 仅信任实际回环连接，Caddy 对外返回 404。快照不含账号、SKU 或订单号，也未部署跨实例的历史监控或告警。
