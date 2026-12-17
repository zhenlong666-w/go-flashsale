# Go 限量下单与库存预占服务

面向秒杀下单的本地练习项目。当前已实现库存预占、成交确认和超时释放：Gin 提供 HTTP 接口，GORM 操作 MySQL/InnoDB；**先验证库存预占正确，再做完整的秒杀活动**。

## 本机运行

需要 Go（本项目 `go.mod` 声明 Go 1.27.5）和已启动的 Docker Desktop。在项目根目录执行：

```powershell
docker compose up -d --wait mysql
go run ./cmd/api
```

MySQL 仅绑定 `127.0.0.1:13307`，API 默认监听 `127.0.0.1:8080`。另开 PowerShell 验证：

```powershell
Invoke-RestMethod http://127.0.0.1:8080/healthz
Invoke-RestMethod http://127.0.0.1:8080/inventory/KEYBOARD
```

初始数据是 `KEYBOARD` 有 1 件、`MOUSE` 有 0 件。执行一次成功预占会把 `KEYBOARD` 的 `available` 从 1 变成 0、`reserved` 从 0 变成 1；再次提交同样的请求会因缺货返回 `409`。订单默认预占 15 分钟。不确认则后台释放；重复演示可用下面的集成测试（每次创建并清理独立库存记录）。

```powershell
$body = @{ buyer_id = 1; items = @(@{ sku_id = 'KEYBOARD'; quantity = 1 }) } | ConvertTo-Json -Depth 4
$order = Invoke-RestMethod http://127.0.0.1:8080/orders -Method Post -ContentType application/json -Body $body
Invoke-RestMethod "http://127.0.0.1:8080/orders/$($order.id)"
Invoke-RestMethod http://127.0.0.1:8080/inventory/KEYBOARD
```

确认成交（不接真实支付）：

```powershell
Invoke-RestMethod "http://127.0.0.1:8080/orders/$($order.id)/confirm" -Method Post
```

确认和过期释放都先锁同一订单行，再按 MySQL 的时间做状态判断。即使后台还没来得及更新状态，已过期的订单也不能确认。库存变化与状态更新在同一事务；清理器启动时会立即扫描已有过期单。

接口：`GET /orders/:id`、`POST /orders/:id/confirm`、`GET /healthz`（仅探测 HTTP 进程）、`GET /inventory/:sku`、`POST /orders`（成功 `201` / 缺货 `409`）。可用 `HTTP_ADDR`、`MYSQL_DSN` 覆盖本机默认配置。示例账号和 `buyer_id` 仅用于本地演示，没有身份认证，不对公网开放。Docker 数据卷会保留数据，`db/init` 只在空卷初始化时执行。停止数据库用 `docker compose stop mysql`，不会清除数据。

### 升级已有的本地数据库

新数据卷会自动按序执行 SQL。如果保留旧数据卷，先停旧 API，再按顺序补执行尚未应用的 SQL（已经执行过就不要重跑）：

```powershell
Get-Content -Raw db/init/002_order_expiry.sql | docker compose exec -T mysql sh -c 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql -uroot'
Get-Content -Raw db/init/003_order_idempotency.sql | docker compose exec -T mysql sh -c 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql -uroot'
```

## 下单幂等

客户端重试时可在 `POST /orders` 加 `Idempotency-Key`，如 `-Headers @{ 'Idempotency-Key' = 'checkout-42' }`。同一买家、同一 Key、相同商品和数量会返回原订单（首次 `201`，重试 `200`）；同 Key 改请求内容返回 `409 idempotency_conflict`。SKU 顺序或拆行不影响判断。缺货等回滚不会消耗 Key，不带 Key 的请求不享受重试去重。

## 运行验收测试

```powershell
$env:MYSQL_TEST_DSN = 'flashsale:flashsale_dev@tcp(127.0.0.1:13307)/flashsale?parseTime=true&timeout=3s'
go test -count=1 -v ./...
```

不设 `MYSQL_TEST_DSN` 时会跳过真实数据库测试。请只指向演示或测试数据库。集成测试起两个独立的 HTTP 服务，各用自己的数据库连接池，共用一个 MySQL：

- 100 个并发请求分给两个服务抢 1 件，断言 `1 × 201`、`99 × 409`，数据库中只有一笔订单和一件预占。
- 第一个 SKU 有货、第二个缺货，断言第一个 SKU 回滚且没有落下订单。

- 多次确认和清理交叉执行、锁等待跨过截止时间、过期后启动新清理器，验证库存不重复变动。

- 两个服务并发收到同一 Key，断言只创建一笔订单；再验证改请求内容冲突、缺货回滚不消耗 Key。

## 先读这三处

1. `internal/httpapi/router.go`：读取参数、管理请求超时、将业务错误映射为 HTTP 状态。
2. `internal/order/service.go`：校验数量并合并重复 SKU，然后排序，以固定顺序更新库存。
3. `internal/repository/mysql.go`：用带 `available >= ?` 条件的更新预占库存，检查影响行数，订单和明细与预占在同一事务提交。Go 里没有用全局锁挡住并发。

## 下一步

- 第 4 步：单 SKU 限量活动、开抢时间和每人限购，随后再加入限流与压测。
