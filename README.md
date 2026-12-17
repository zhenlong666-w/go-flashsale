# Go 秒杀与库存预占服务

一个可本机体验、支持容器化部署的 Go 秒杀商城。买家端有商品搜索、类目、商品详情、普通商品购物车和订单中心；商户端可以上架、配置秒杀库存与时间、查看本店订单。后端支持单 SKU 活动、每人限购、库存预占、订单确认、超时释放和请求幂等。Gin 提供 HTTP 接口，MySQL/InnoDB 事务保证库存和订单一致，Redis 负责跨实例限频，Go channel 限制单实例下单并行数。

想快速看商城和 Go 后端证据，先走 [五分钟项目演示](DEMO.md)。项目从库存正确性到浏览器演示的开发顺序、验收和提交见 [开发主线](DEVELOPMENT.md)。

## 本机运行

需要 Go（本项目 `go.mod` 声明 Go 1.27.5）和已启动的 Docker Desktop。在项目根目录执行：

```powershell
docker compose up -d --wait
go run ./cmd/api
```

浏览器打开 [秒杀商城](http://127.0.0.1:8080/) → 选商品 → 开启演示场次 → 立即抢购 → 在「我的订单」模拟确认。右上角可切换演示买家。同一买家在一场活动只能成功抢一次，确认前可从订单中心查看预占截止时间；重复开启新场次不补库存。

项目无需 Node.js 运行前端。Go 在同一个端口提供网页和 API。首页调用 `GET /products`（商品、真实库存和最近场次），订单中心用 `GET /orders?buyer_id=1001` 读数据库中的最近 30 笔。没有真实登录、收费或配送。**当前是本机模式，不要直接暴露到公网。**

MySQL 仅绑定 `127.0.0.1:13307`，Redis 仅绑定 `127.0.0.1:16379`，API 默认监听 `127.0.0.1:8080`。另开 PowerShell 验证（`/healthz` 是 JSON 健康检查，不是首页）：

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

接口：`GET /orders/:id`、`POST /orders/:id/confirm`、`GET /healthz`（仅探测 HTTP 进程）、`GET /inventory/:sku`、`POST /orders`（成功 `201` / 缺货 `409`）。可用 `HTTP_ADDR`、`MYSQL_DSN` 覆盖本机默认配置。示例账号和 `buyer_id` 仅用于本地演示，没有身份认证，不对公网开放。Docker 数据卷会保留数据，`db/init` 只在空卷初始化时执行。停止依赖用 `docker compose stop`，不会清除 MySQL 数据。Redis 的限频计数是临时数据，重启会清空。

## 体验普通商品购物车

打开 [本机 HTTPS 演练版](https://localhost:18443/) → 筛选「普通商品」→ 将织面桌垫和铝合金支架加入购物车 → 修改数量 → 提交模拟订单。在「我的订单 → 普通订单」可看到「待发货」；订单满 15 秒后 Go 后台自动模拟发货，页面每 5 秒刷新。发货前可以点「取消订单」，确认后恢复可售库存；如已发货，不能再取消。变为「待收货」后点「确认收货」，即可看到「已完成」。秒杀订单继续走单独的抢购和确认流程。访客或已登录用户都能下单，商户不能用同一身份下单；不收款、不做真实配送。购物车按店铺显示数量和小计，可跨店提交一张订单；店名相同的店铺不会合并。从商品卡片、详情或购物车点击店名，可以进入并分享店铺页（如 `/#store/platform`）。店铺页的搜索和活动筛选只匹配本店商品，购买仍使用原流程。当前店铺页从演示目录筛选，不提供服务端分页，不适用于大目录。购物车保存在当前标签页，刷新可以恢复，不跨设备同步。HTTP 开发模式没有带会话的普通结算入口。

- `POST /checkout/orders`：从会话确定买家，必填 `Idempotency-Key`；请求只接收 `items`（每项 `sku_id`、`quantity`、`expected_price_cents`）。最多 20 种，每种最多 10 件，不接受重复 SKU。预期价格只用于发现调价，真实单价来自锁定的商品记录。
- `GET /checkout/orders`：默认返回自己的最近 30 笔普通订单（数组）。可用 `status` 筛选普通订单状态、`limit` 指定 1–30 笔；如果响应包含 `X-Checkout-Next-Before`，保留相同筛选并把它作为下一页的 `before`。页面每次读 10 笔，不计算总页数；状态筛选反映本次查询的实时状态。商品名、单价和合计始终读取快照。
- `POST /checkout/orders/:id/receive`：仅下单身份可在发货后确认收货；重试保留第一次签收时间，其他买家访问返回 `404`。签收不改库存、金额或商品快照。
- `POST /checkout/orders/:id/cancel`：仅下单身份可取消待发货订单；状态更新与各 SKU 库存回补同事务，重复取消返回原结果。发货抢先时返回 `409 checkout_not_cancellable`；其他买家返回 `404`。
- 首次成功 `201`，同买家、同键、同内容重试 `200`（返回原明细和当前履约状态）；不同内容冲突、价格变化、缺货都返回 `409` 和可区分的错误码。缺货或改价会整笔回滚。网络结果不明时，购物车保留原请求重试，不换键。
- 发货 [Go worker](internal/fulfillment/worker.go) 每 2 秒最多处理 50 笔到期待发货订单，用带状态条件的 SQL 保证多实例不重复发货。
- 读码顺序：[checkout.go（业务校验）](internal/order/checkout.go) → [checkout.go（MySQL 事务）](internal/repository/checkout.go) → [并发和订单快照测试](internal/repository/checkout_test.go)。普通订单直接模拟成交，没有预占、超时确认或活动限购；普通 SKU 与秒杀 SKU 不混用。

## 从上架到成交怎么跑

在 [本机 HTTPS 演练](https://localhost:18443/) 启动后，使用两个浏览器会话：

1. 商户注册并登录，打开「商户工作台」。填写商品、价格与库存，选择「普通商品」直接进商城购物车，或选择「秒杀商品」再填写首场开抢时间和时长。
2. 另一个会话用访客或普通用户，从商城按商品名或店铺名搜索，打开详情并抢购。到「我的订单」模拟确认。
3. 商户点击「刷新工作台」，店铺秒杀订单中可看到已成交记录；换另一个商户看不到该商品的管理入口和订单，也不能替这件商品开场。

**Go 后端读码顺序**：

| 场景 | 设计 | 入口 |
| --- | --- | --- |
| 商户上架 | 从会话取店铺身份；商品和库存用一个事务创建，仅秒杀商品同时创建首场活动 | [`httpapi/merchant.go`](internal/httpapi/merchant.go)、[`repository/merchant.go`](internal/repository/merchant.go) |
| 买家普通订单详情 | `GET /checkout/orders/:id` 按当前访客或用户会话读取本人的订单与不可变成交快照；不按当前货架重算价格。其他买家与不存在的订单同为 `404`，商户只能看自己店铺的订单切片。 | [`httpapi/checkout.go`](internal/httpapi/checkout.go)、[`repository/checkout.go`](internal/repository/checkout.go) |
| 跨店购物车的商户视图 | `GET /merchant/checkout-orders` 只返回会话店铺的商品快照与本店小计，不返回买家身份、整单金额或其他店铺商品；可按整单状态 `status` 筛选，支持 `before` + `limit`（1–30，默认 30）向旧订单翻页；有下一页时返回 `X-Checkout-Next-Before`，状态变化后可刷新 | [`repository/merchant.go`](internal/repository/merchant.go) |
| 普通商品补库存 | `POST /merchant/products/:sku/restocks`，`Idempotency-Key` + `{ "quantity": 6 }`。仅本店普通 SKU；首次 `201`、同键同数量 `200`、不同数量 `409`。`available_after` 是原操作回执，不等于当前可购量。 | [`repository/merchant.go`](internal/repository/merchant.go)、[真库并发测试](internal/repository/merchant_restock_test.go) |
| 普通商品改价 | `PUT /merchant/products/:sku/price`，传 `expected_price_cents` 和 `price_cents`。仅本店普通 SKU；原价不同返回 `409 price_changed`，前端刷新再编辑。历史订单仍读价格快照；改价结果未知时先查当前价，不自动重放。 | [`repository/merchant.go`](internal/repository/merchant.go)、[并发改价测试](internal/repository/merchant_price_test.go) |
| 普通商品上下架 | `PUT /merchant/products/:sku/listing`，传 `{ "listed": false }` 下架或 `true` 重新上架。仅本店普通 SKU。下架后公开目录、店铺页和新结算不可用；已有订单及原请求重放不变。下架期间仍可改价、补货。 | [`repository/merchant.go`](internal/repository/merchant.go)、[双连接池回归](internal/repository/merchant_listing_test.go) |
| 商户并发开下一场 | 同 SKU 锁库存行，锁内读取 MySQL 时间并查重；上一轮仍有预占或未结束时拒绝；加库存与新建场次同事务 | [`repository/merchant.go`](internal/repository/merchant.go) |
| 秒杀库存与重复请求 | Go channel 做准入，Redis 限频；MySQL 按买家与请求键去重、条件更新库存，事务写入订单 | [`httpapi/admission.go`](internal/httpapi/admission.go)、[`repository/mysql.go`](internal/repository/mysql.go) |
| 确认和过期回补 | 两条路径按同一订单行锁竞争，只有一次状态变化能移动预占库存 | [`repository/lifecycle.go`](internal/repository/lifecycle.go)、[`expiry/worker.go`](internal/expiry/worker.go) |

商户支持普通商品和秒杀商品；普通商品可由买家购物车购买，但不能开启秒杀场次。商城搜索基于已加载货架，在作品集规模使用；不做真实支付或配送。

### 升级已有的本地数据库

新数据卷会自动按序执行 SQL。如果保留旧数据卷，先停旧 API，再按顺序补执行尚未应用的 SQL（已经执行过就不要重跑）：

```powershell
Get-Content -Raw db/init/002_order_expiry.sql | docker compose exec -T mysql sh -c 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql -uroot'
Get-Content -Raw db/init/003_order_idempotency.sql | docker compose exec -T mysql sh -c 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql -uroot'
Get-Content -Raw db/init/004_campaigns.sql | docker compose exec -T mysql sh -c 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql -uroot'
Get-Content -Raw -Encoding utf8 db/init/005_storefront.sql | docker compose exec -T mysql sh -c 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql --default-character-set=utf8mb4 -uroot'
Get-Content -Raw -Encoding utf8 db/init/006_accounts.sql | docker compose exec -T mysql sh -c 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql --default-character-set=utf8mb4 -uroot'
Get-Content -Raw -Encoding utf8 db/init/007_catalog_text_encoding.sql | docker compose exec -T mysql sh -c 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql --default-character-set=utf8mb4 -uroot'
Get-Content -Raw -Encoding utf8 db/init/008_merchant_storefront.sql | docker compose exec -T mysql sh -c 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql --default-character-set=utf8mb4 -uroot'
Get-Content -Raw -Encoding utf8 db/init/009_checkout.sql | docker compose exec -T mysql sh -c 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql --default-character-set=utf8mb4 -uroot'
Get-Content -Raw -Encoding utf8 db/init/010_checkout_fulfillment.sql | docker compose exec -T mysql sh -c 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql --default-character-set=utf8mb4 -uroot'
Get-Content -Raw -Encoding utf8 db/init/011_checkout_cancellation.sql | docker compose exec -T mysql sh -c 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql --default-character-set=utf8mb4 -uroot'
Get-Content -Raw -Encoding utf8 db/init/012_merchant_restock.sql | docker compose exec -T mysql sh -c 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql --default-character-set=utf8mb4 -uroot'
Get-Content -Raw -Encoding utf8 db/init/013_product_listing.sql | docker compose exec -T mysql sh -c 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql --default-character-set=utf8mb4 -uroot'
```

## HTTPS 演练与部署

`compose.deploy.yaml` 是独立的单机演示栈，不依赖开发用的 `compose.yaml`。浏览器 → Caddy（HTTPS）→ Go API → MySQL / Redis。只有 Caddy 发布主机端口；MySQL、Redis 和 API 不发布端口。Caddy 保留浏览器 `Origin`、覆盖客户端地址头；应用只信任代理在内部专网的固定 IP。MySQL 保留账号、会话和订单；Redis 仅保存临时限频计数。**HTTPS 演练并不代表已有公网地址。**

### 两类账号与免注册入口

部署版首页点击「登录 / 注册」，选择「注册用户」或「注册商户」，注册成功后登录。两类账号共用登录入口，用户名唯一且不区分大小写。请使用独立的演示密码，不要使用其他网站的密码。

- **普通用户**：可抢购、模拟确认并在另一浏览器登录后查看自己的订单。
- **商户**：注册时填写店铺名，登录默认进入「商户工作台」。可上架普通商品或附带首场活动的秒杀商品；普通商品可在工作台补库存（每次 1–1000 件）和改价；秒杀商品可在前场结束且无预占订单后追加库存及开启下一场、分别查看最近 30 笔本店秒杀订单和包含本店商品的普通订单。跨店订单只展示本店商品和小计，发货、取消及收货仍基于整单。商户账号不能抢购，也不能管理其他店铺或平台自营商品。
- **访客**：仍可免注册抢购，访客订单不合并到账号。退出登录会撤销当前会话，不影响另一浏览器中独立登录的会话。

Docker 部署版默认开启账号（`STOREFRONT_ACCOUNTS=1`）；普通 HTTP 开发版保留买家切换，不提供账号注册。密码使用随机盐和 Argon2id；账号使用 7 天有效的独立会话 Cookie，HTTPS 下为 `Secure`、`HttpOnly`，MySQL 只存令牌摘要。注册/登录由 Redis 按来源限频，登录也按用户名限频。这是演示账号，不收手机号、邮箱或实名资料，没有密码找回。

### 本机 HTTPS 演练（PowerShell 7）

使用近期的 Docker Engine 与 Docker Compose（本项目用 Docker Desktop 的 Compose v5 验证）；只有可选的冒烟脚本需要 Node.js。新建 `.env.rehearsal`，三个值分别生成；不要复用或提交密钥。如果已有该文件，保留原样，不要因重新演练而轮换凭据。

```powershell
if (-not (Test-Path .env.rehearsal)) {
    function New-RandomHex { [Convert]::ToHexString([Security.Cryptography.RandomNumberGenerator]::GetBytes(32)).ToLowerInvariant() }
    @(
        'FLASHSALE_DOMAIN=localhost'
        "FLASHSALE_SESSION_KEY=$(New-RandomHex)"
        "FLASHSALE_DB_PASSWORD=$(New-RandomHex)"
        "FLASHSALE_DB_ROOT_PASSWORD=$(New-RandomHex)"
        'FLASHSALE_PROXY_SUBNET=172.30.232.0/28'
        'FLASHSALE_PROXY_DYNAMIC_RANGE=172.30.232.8/29'
        'FLASHSALE_PROXY_IP=172.30.232.2'
    ) | Set-Content -Encoding utf8 .env.rehearsal
}
$rehearsal = @('compose', '--env-file', '.env.rehearsal', '-p', 'flashsale-rehearsal', '-f', 'compose.deploy.yaml', '-f', 'compose.rehearsal.yaml')
# 从旧版本升级已有演练卷时：备份后，先完成下方「已有 MySQL 卷升级」再启动。
docker @rehearsal up -d --build --wait
docker @rehearsal cp edge:/data/caddy/pki/authorities/local/root.crt .rehearsal-ca.pem
node deploy/smoke-rehearsal.mjs
node deploy/smoke-rehearsal.mjs --accounts
```

演练地址是 `https://localhost:18443`，只绑定回环。脚本使用导出的本地 CA 验证证书和主机名，不修改系统信任。脚本会创建两笔模拟确认订单；追加 `--sellout` 会买完一个 SKU 的剩余库存并等待下一场补货（最多约三分钟）。只在无人操作的独立演练环境运行它。使用 `--accounts` 会另外注册测试账号并生成两笔模拟订单；追加 `--merchant` 可独立验证商户上架、买家抢购和普通结算；一张含两家店铺及平台商品的订单，分别由三家店铺验收明细和小计隔离。追加 `--checkout` 可独立验证多 SKU 结算、改价拒绝、幂等、买家隔离，以及自动发货与幂等签收，会创建一笔普通订单。追加 `--cancel` 验证发货前取消、库存准确回补、买家隔离与重放。追加 `--history` 验证状态筛选、游标翻页、买家隔离与穿插新订单。账号冒烟和商户冒烟建议间隔至少一分钟，以免触发演练登录限频。测试账号和样例商品保留在演练库；不要对正式环境运行。手动体验注册使用 HTTPS 演练版（浏览器需信任演练 CA）；只想体验原有商城而不配置信任，可打开 HTTP 开发版。`docker @rehearsal down` 停止并移除演练容器和网络，保留卷。

若本地无法直连镜像仓库或默认 Go 模块代理，可以在演练 env 文件中设置 `FLASHSALE_CADDY_IMAGE`、`FLASHSALE_GO_IMAGE`、`FLASHSALE_API_BASE_IMAGE` 和 `FLASHSALE_GO_PROXY`。选用可信的上游镜像源并核对摘要；不要关闭 Go 模块校验。MySQL 和 Redis 仍需事先可拉取或已在本机缓存。

### 已有 MySQL 卷升级

空卷会自动执行 `db/init`；旧卷不会。启用普通购物车的 API 启动前会检查订单及履约字段，缺迁移时会退出，不会启动 HTTP 或发货 worker。若 API 不就绪，先查 `docker compose ... logs --tail=50 api`；看到 `checkout schema not ready` 时，确认连接的是正确的库，补齐缺失迁移再重启。先备份并验证可还原；已有 `001`–`005` 的部署在升级新 API 前，登录该部署的 MySQL 容器，应用 `006_accounts.sql` 一次。然后应用可重跑的 `007_catalog_text_encoding.sql` 修复旧内置商品的乱码。再执行 `008_merchant_storefront.sql` 一次添加商户归属与查询索引。执行 `009_checkout.sql` 一次添加普通订单表和两件普通商品，再执行 `010_checkout_fulfillment.sql` 一次为普通订单开启履约。再执行 `011_checkout_cancellation.sql` 一次开启订单取消。执行可重跑的 `012_merchant_restock.sql` 添加普通商品补货记录，再执行 `013_product_listing.sql` 一次增加商品在售标记，既有商品默认在售。缺补货表或在售字段时，所有模式的 API 均会报 `merchant schema not ready`，不会启动 HTTP。按实际版本只执行缺少的迁移；已应用到 `012` 的库只需执行 `013`。旧普通订单会进入待发货，由新版 Go 后台按创建时间分批处理。以下是独立演练栈示例，**不要**将演练与正式部署指向同一数据卷：

```powershell
docker @rehearsal up -d --wait mysql
Get-Content -Raw -Encoding utf8 db/init/006_accounts.sql | docker @rehearsal exec -T mysql sh -c 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql --default-character-set=utf8mb4 -uroot'
Get-Content -Raw -Encoding utf8 db/init/007_catalog_text_encoding.sql | docker @rehearsal exec -T mysql sh -c 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql --default-character-set=utf8mb4 -uroot'
Get-Content -Raw -Encoding utf8 db/init/008_merchant_storefront.sql | docker @rehearsal exec -T mysql sh -c 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql --default-character-set=utf8mb4 -uroot'
Get-Content -Raw -Encoding utf8 db/init/009_checkout.sql | docker @rehearsal exec -T mysql sh -c 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql --default-character-set=utf8mb4 -uroot'
Get-Content -Raw -Encoding utf8 db/init/010_checkout_fulfillment.sql | docker @rehearsal exec -T mysql sh -c 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql --default-character-set=utf8mb4 -uroot'
Get-Content -Raw -Encoding utf8 db/init/011_checkout_cancellation.sql | docker @rehearsal exec -T mysql sh -c 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql --default-character-set=utf8mb4 -uroot'
Get-Content -Raw -Encoding utf8 db/init/012_merchant_restock.sql | docker @rehearsal exec -T mysql sh -c 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql --default-character-set=utf8mb4 -uroot'
Get-Content -Raw -Encoding utf8 db/init/013_product_listing.sql | docker @rehearsal exec -T mysql sh -c 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql --default-character-set=utf8mb4 -uroot'
# 确认 SQL 成功后再启动新版 API。
docker @rehearsal up -d --build --wait
```

### 发版自检（本机 Docker）

在已经设置 `.env.rehearsal` 的本机，用 PowerShell 7 构建待发布镜像并执行：

```powershell
docker @rehearsal build api
./deploy/verify-checkout-upgrade.ps1
```

脚本使用无端口映射的临时容器和独立网络，不读取演练或生产库，不使用现有数据库卷。验证空库全量初始化、缺 `010`、`011` 或 `013` 时不能启动，补齐后重新就绪且旧订单快照保留；同时验证旧商品默认在售；退出时清理脚本创建的临时资源。它不代替上线前的备份和外网验收。

另一个发版自检用 `node deploy/verify-https.mjs` 构建并启动临时 HTTPS 商城，从空库走匿名秒杀、商户上架与隔离、补货、改价、上下架和普通购物车签收。它要求 Docker Compose 和 Node.js；只监听 `127.0.0.1:18444`，使用独立 Docker 项目和 `10.245.233.0/28` 代理子网（两者须未占用）。只信任从该项目导出的 CA，不写入系统信任，不读 `.env.rehearsal`，也不改动 `18443` 的演示站。运行结束清理临时容器、卷、本次构建的镜像标签和 CA。GitHub Actions 同样运行这条命令。

### 公网演示（Linux 单机）

1. 使用专用 Linux 主机和小写 DNS 域名（如 `sale.example.com`，不含协议、端口、路径）；将 A 记录指向服务器，先用 IPv4 验收；只有在 IPv6 可达且实测 Caddy 能区分真实 IPv6 来源时，才追加 AAAA。TCP 80/443 应可从公网到达 Caddy，且未被其他服务占用。不要开放数据库或 Go API 端口，也不要直接把 CDN 放在前面再依赖当前 IP 限频策略。
2. 拷贝 `.env.deploy.example` 到 `.env.deploy`，权限设为 `600`，填写域名。用 `openssl rand -hex 32` **分别**生成签名密钥、MySQL 账号口令和 root 口令；保存在部署机，不要发到聊天或提交。代理子网若与本机现有 Docker 网络冲突，成组修改子网、动态分配范围和固定代理 IP，固定地址必须在子网内但不在动态范围内。
3. 用部署文件启动，不叠加演练覆盖。Caddy 为公网域名申请和续签证书并将 HTTP 跳转到 HTTPS。部署完必须从外部网络用正常证书信任打开商城，再验证访客抢购、普通用户跨浏览器订单、商户角色隔离与越权拒绝，并从不同网络验证限频按实际来源地址区分。

```sh
docker compose --env-file .env.deploy -f compose.deploy.yaml config --quiet
docker compose --env-file .env.deploy -f compose.deploy.yaml up -d --build --wait
docker compose --env-file .env.deploy -f compose.deploy.yaml ps
docker compose --env-file .env.deploy -f compose.deploy.yaml logs --tail=50 edge api
```

- `/healthz` 是 API 存活检查，`/readyz` 检查 MySQL 和 Redis；两者只能在容器内部访问，Caddy 不对外提供探针。容器内可以用 `wget -qO- http://127.0.0.1:8080/readyz` 检查依赖。
- 秒杀预占指标只允许 API 回环连接读取，Caddy 返回 404；按实例统计，不含账号、商品或订单标识。读取方式见 [演示手册](DEMO.md#秒杀还没卖完为什么请求也会被拒绝)。
- 收到 `SIGTERM` 后，Go 服务停止接收新连接并通知后台任务退出；已接请求有 6 秒收尾，超时会取消请求并关闭连接。随后再关闭数据库和 Redis 客户端；Docker 为整个过程留 10 秒。单实例重启期间可能暂时无法访问，订单、库存和幂等回执仍由 MySQL 持久化。
- `db/init` SQL 仅在空 MySQL 卷执行。升级现有库先备份并验证可还原，再执行未应用迁移；修改 env 文件不会改已有 MySQL 用户口令。MySQL 卷、Caddy 数据卷和签名密钥应单独备份；不要对公网栈执行 `down -v`。Redis 在隔离的数据网内，计数重启会清空，不需要备份。
- 这是 **公网作品集演示**，不是收款商城：账号仅供演示，不填真实个人信息、不付款、不配送。单机部署没有高可用；开放后应跟踪日志、容量和异常请求。不要把真实业务数据放进这套数据库。

## 秒杀活动演示

`POST /campaigns` 创建活动（本机演示管理接口），活动开始时间包含、结束时间不包含，使用 MySQL 的 UTC 时间判断。`POST /campaigns/:id/orders` 只接收 `buyer_id`，服务端从活动取 SKU，每单固定 1 件。

```powershell
$base = 'http://127.0.0.1:8080'
$now = [DateTimeOffset]::UtcNow
$campaignBody = @{
    sku_id = 'FLASH-KEYBOARD'
    starts_at = $now.AddMinutes(-1).ToString('o')
    ends_at = $now.AddMinutes(10).ToString('o')
} | ConvertTo-Json
$campaign = Invoke-RestMethod "$base/campaigns" -Method Post -ContentType application/json -Body $campaignBody
$params = @{
    Uri = "$base/campaigns/$($campaign.id)/orders"
    Method = 'Post'
    ContentType = 'application/json'
    Body = '{"buyer_id":1001}'
    Headers = @{ 'Idempotency-Key' = 'flash-1001-1' }
}
$order = Invoke-RestMethod @params           # 201，创建预占订单
Invoke-RestMethod @params                    # 200，返回同一订单
$params.Headers['Idempotency-Key'] = 'flash-1001-2'
Invoke-RestMethod @params                    # 409 campaign_buyer_limit
```

- `FLASH-KEYBOARD` 初始 10 件，是秒杀专用库存，普通下单接口不能购买。不同活动如果配置同一个 SKU，会共用这个库存池；限购按活动独立计算。
- 同一买家的待确认订单占一个名额；已确认永久占用该活动的名额；后台成功释放过期订单时，同时恢复库存和名额。活动仍有效时，可以换新 Key 再抢；旧 Key 始终返回旧单。
- 活动时间窗约束的是下单；已抢到的订单仍有独立的 15 分钟确认期限。请求在库存行锁上等待并跨过活动结束时间时，服务端会重新校时并回滚。未开始或已结束返回 `409 campaign_inactive`。
- 账户仍是本地演示字段，没有真实登录和权限控制，也不接真实支付。公网演示使用下文的访客部署栈。

## 下单幂等

客户端重试时可在 `POST /orders` 加 `Idempotency-Key`，如 `-Headers @{ 'Idempotency-Key' = 'checkout-42' }`。同一买家、同一 Key、相同商品和数量会返回原订单（首次 `201`，重试 `200`）；同 Key 改请求内容返回 `409 idempotency_conflict`。SKU 顺序或拆行不影响判断。缺货等回滚不会消耗 Key，不带 Key 的请求不享受重试去重。秒杀订单同样支持 Key；在预占订单体系内，同一买家不能把 Key 用在不同活动或本机普通预占上。HTTPS 购物车结算的 `/checkout/orders` 使用单独的订单与幂等键空间。示例中新建第二场活动时，请更换示例 Key。

## 单实例并发保护

普通与秒杀下单共享每个 API 实例的 16 个并发名额（`ORDER_MAX_IN_FLIGHT` 可改，`0` 为关闭）。缓冲 `channel` 非阻塞获取名额，满时在执行业务和访问数据库前返回 `429 order_busy`，附 `Retry-After: 1`；请求完成或异常退出都会归还名额。库存查询、确认、后台清理不抢这些名额。客户端重试应保留原 `Idempotency-Key` 并做退避，避免一拥而上。

这限制的是**正在处理的下单数**，不是每秒请求数，也不跨实例；两个实例默认各 16 个名额。普通结算和秒杀创建订单还共享 Redis 的全局下单额度（默认 32 次/秒，按同一演示部署计算），包含进入额度检查后才被业务拒绝的请求；额度满返回 `429 order_rate_limited`。查询、确认、取消、签收和回补不占下单额度。库存正确性由 MySQL 事务保证，库存竞态测试关闭准入限制，避免把入场拒绝误算成库存冲突。

## 独立访客演练

本机模式供开发者使用，不得通过反向代理公开。本节的访客模式可在本机演练，不代表服务已部署到公网。

1. 初始化一套**与本机和其他业务隔离**的 MySQL 演示库（首次启动空库时按顺序应用 `db/init/*.sql`，这些脚本默认使用 `flashsale` 库名），并使用独立的 Redis DB 或服务。`MYSQL_DSN` 必须明确设置；隔离由部署者保证。
2. 通过服务端测试夹具给目录商品预置活动时间窗。访客不能开场、调用普通下单接口或直接访问原始库存接口。可手工预置场次，也可开启下面的自动轮场。
3. 在新的 PowerShell 进程中设置配置后启动 API。下面的 `MYSQL_DSN` 是占位符，需换成独立演示库的真实连接。

```powershell
$env:HTTP_ADDR = '127.0.0.1:18089'
$env:STOREFRONT_PUBLIC_ORIGIN = 'http://127.0.0.1:18089'
$env:FLASHSALE_SESSION_KEY = [Convert]::ToHexString([System.Security.Cryptography.RandomNumberGenerator]::GetBytes(32))
$env:MYSQL_DSN = '<isolated-demo-mysql-dsn>'
$env:REDIS_URL = 'redis://127.0.0.1:16379/14'
$env:STOREFRONT_AUTO_ROUNDS = '1'
go run ./cmd/api
```

打开与 `STOREFRONT_PUBLIC_ORIGIN` 完全相同的地址（不含末尾斜杠的 Origin 配置）。网页通过 `POST /session` 创建匿名会话；抢购和「我的订单」仅使用该会话标识，不能切换买家，也不能读取或确认他人订单。Cookie 有效期 7 天；清除 Cookie、换浏览器配置或轮换签名密钥都不会继承旧身份，没有账号找回。不要将密钥提交到仓库；同一部署的实例需共享稳定的、随机生成的密钥。

真正上线时，配置浏览器可访问的 HTTPS Origin 和终止 TLS 的反向代理（保留浏览器传来的 `Origin` 请求头）。HTTPS 使用 `Secure`、`HttpOnly` 的 host-only Cookie；HTTP 只允许回环演练。部署时请用下述访客防刷、就绪探针和独立 Compose 栈。

### 访客防刷与健康检查

访客动态 API（含创建会话和查询目录）按来源 IPv4 地址或 IPv6 `/64` 前缀共享 **120 次 / 10 秒**；抢购与确认还按已签名访客身份合计 **6 次 / 10 秒**。额度在 Redis 跨实例共享。超过返回 `429` 和 `Retry-After`；静态页面、资源和健康探针不计数。共享出口的访客也共享地址额度，这不是抗分布式攻击或实名限购。

默认只使用连接对端 IP，不信任请求中的转发头。反代部署时只能在后端不可直连且代理**覆盖** `X-Flashsale-Client-IP` 的前提下，配置 `FLASHSALE_TRUSTED_PROXY_IP` 为该代理的一个精确 IP。不要透传用户提交的同名头，也不要配置负载均衡后的 CDN 地址当作真实访客地址。

`/healthz` 只表示 API 进程存活；`/readyz` 检查 MySQL 连接，访客模式还检查 Redis，不显示错误详情。访客模式必须保留正数的下单并发名额和 Redis 总量限额；Redis 不可用时动态 API 返回 `503`，依赖恢复即可继续。本机模式仍可按原逻辑降级。

### 自动轮场（仅限隔离演示库）

`STOREFRONT_AUTO_ROUNDS=1` 启用；默认关闭，本机模式不允许开启。三款内置商品分别以 10 / 16 / 8 件为可抢库存下限，有 20 秒预告和 3 分钟抢购。售罄不会在当前场次补货；场次结束且没有待确认预占后才补库存并开新场。仍有待确认订单时，等访客确认或订单超时释放（下单后 15 分钟），所以不同商品的下一场不一定同时开始。

每个 SKU 的库存检查、补货和开场在同一个 MySQL 事务内完成；多实例通过库存行锁协调。不会清空订单、减少库存或重置累计成交。以上是模拟补货规则，不适用于真实商品库存；所有实例必须使用相同的自动轮场设置，不要在同一个库混用手动和自动开场。

## Redis：多实例共享下单限频

```powershell
docker compose ps
docker compose exec redis redis-cli ping  # PONG
```

请求先经过 **Go channel 并发门**（单实例默认最多 16 个正在处理的创建请求），再用 **Redis Lua 固定窗口**控制所有实例通过的下单请求总数（默认 32 次/秒）。`POST /orders` 和 `POST /campaigns/:id/orders` 共用额度，重试和无效的创建请求也占额度。超额返回 `429 order_rate_limited` 和 `Retry-After`，窗口到期自动恢复；读商品、查单和确认不消耗这份额度。固定窗口在交界处仍可能出现短时突发，额度也不按访客分配。

| 环境变量 | 默认值 | 用途 |
| --- | --- | --- |
| `REDIS_URL` | `redis://127.0.0.1:16379/0` | Redis 连接地址；同一部署的实例使用同一个 Redis DB 和相同限额，不同部署用独立 Redis DB 或服务 |
| `ORDER_RATE_LIMIT` | `32` | 共享窗口内最多放行的创建请求数；设为 `0` 可显式关闭 Redis 限频 |
| `ORDER_MAX_IN_FLIGHT` | `16` | 每个进程的创建请求并发上限；设为 `0` 可关闭本机并发门，仅建议隔离测试时使用 |

本机模式下 Redis 不可用时，创建请求在短超时后回退到本机并发门，并记录警告。MySQL 仍是库存、限购、幂等和订单状态的唯一权威；Redis 不缓存或扣减库存。`/healthz` 只探测 API 进程，`/readyz` 在访客模式会探测 Redis。这是保护数据库入口的共享总量限制，不是公网访客防滥用或访问控制。

## 运行验收测试

```powershell
$env:MYSQL_TEST_DSN = 'flashsale:flashsale_dev@tcp(127.0.0.1:13307)/flashsale?parseTime=true&timeout=3s'
$env:REDIS_TEST_URL = 'redis://127.0.0.1:16379/0'
go test -count=1 -v ./...
```

不设 `MYSQL_TEST_DSN` 时会跳过真实数据库测试；Redis 集成测试还需要 `REDIS_TEST_URL`。请只指向演示或测试环境。集成测试起两个独立的 HTTP 服务，各用自己的数据库连接池，共用一个 MySQL：

- 100 个并发请求分给两个服务抢 1 件，断言 `1 × 201`、`99 × 409`，数据库中只有一笔订单和一件预占。
- 第一个 SKU 有货、第二个缺货，断言第一个 SKU 回滚且没有落下订单。
- 多次确认和清理交叉执行、锁等待跨过截止时间、过期后启动新清理器，验证库存不重复变动。
- 两个服务并发收到同一 Key，断言只创建一笔订单；再验证改请求内容冲突、缺货回滚不消耗 Key。
- 同一用户发 24 个不同 Key 到两个实例，断言 `1 × 201`、`23 × 409 campaign_buyer_limit`；验证过期后释放名额、普通下单不能绕开活动、库存锁等待跨过活动结束时间时回滚。

- 两个独立的访客 Cookie 会话在不同实例提交同一幂等 Key，验证各自下单、跨实例可查本人订单、不能冒用身份或越权确认。
- 用独立的 Redis 客户端连接两个 API 实例，验证共享额度、窗口到期恢复、订单确认不受影响，以及连接失败后幂等重放不重复扣库存。

### GitHub 自动验收

[Go CI](https://github.com/zhenlong666-w/go-flashsale/actions/workflows/ci.yml) 在推送到 `main` 或向它发起 PR 时运行。每次从空 MySQL 卷加载 `db/init`，和真实 Redis 一起通过健康检查后跑 `go test -mod=readonly -count=1 ./...` 及 `go vet -mod=readonly ./...`。不发布依赖端口，不向生产部署，也不使用生产凭据。

本机可用 Docker Compose 复现。以下命令仅操作独立的 `flashsale-ci-local` 项目，最后一条删除的只是该项目的临时卷（不要将 `-p` 改为开发或演练项目名）：

```powershell
docker compose -p flashsale-ci-local -f compose.yaml -f compose.ci.yaml up -d --wait --wait-timeout 120 mysql redis
docker compose -p flashsale-ci-local -f compose.yaml -f compose.ci.yaml run --rm --no-deps test
docker compose -p flashsale-ci-local -f compose.yaml -f compose.ci.yaml down --volumes --remove-orphans
```

## 本机压测

沿用验收测试的 `MYSQL_TEST_DSN` 和 `REDIS_TEST_URL`（未设 Redis 时只跳过最后一组）。测试自己启动两个本机 HTTP 实例，各用独立 MySQL 连接池；Redis 场景还使用各自的 Redis 客户端、共享同一个临时额度键。每组通过 Go 的 goroutine 和起跑 channel 同时放行 100 个不同买家的请求，最后核对 MySQL 订单数及可售、预占库存，再清理临时数据。无需启动商城 API，也不会改演示商品库存。

```powershell
$env:FLASHSALE_LOAD_TEST = '1'
go test -count=3 -run '^TestLocalBurst$' -v ./internal/repository
Remove-Item Env:FLASHSALE_LOAD_TEST
```

2026-12-17 本机实测（Windows + Docker Desktop，MySQL 8.4.11、Redis 8.10.2；取三轮中第一轮，格子为响应数 / 客户端 P95，毫秒取整）：

| 库存 / 保护配置 | 已预占 201 | 售罄 409 | channel 忙 429 | Redis 额度 429 |
| --- | ---: | ---: | ---: | ---: |
| 100 件 / 无 | 100 / 1538 ms | 0 / — | 0 / — | 0 / — |
| 3 件 / 无 | 3 / 62 ms | 97 / 104 ms | 0 / — | 0 / — |
| 3 件 / 每实例 2 槽 | 3 / 51 ms | 1 / 55 ms | 96 / 8 ms | 0 / — |
| 100 件 / 双实例共享 12 次 / 30 秒 | 12 / 268 ms | 0 / — | 0 / — | 88 / 82 ms |

`order_busy` 是本进程槽位已满，`order_rate_limited` 是所有实例的共享窗口已满。最后一组即使还剩 88 件也会拒绝，限流是在控请求量，不是在判库存；数据库事务仍负责不超卖。测试是短时突发，样本 P95 会波动，不代表生产容量；`all_responses_per_second` 包含 409/429，201 也只是预占成功，不能当作成交 QPS。

## 先读这三处

1. `internal/httpapi/router.go`：读取参数、管理请求超时、将业务错误映射为 HTTP 状态。
2. `internal/order/service.go`：校验数量并合并重复 SKU，然后排序，以固定顺序更新库存。
3. `internal/repository/mysql.go`：用带 `available >= ?` 条件的更新预占库存，检查影响行数，订单和明细与预占在同一事务提交。库存和限购的一致性由数据库保证，不依赖 Go 进程内的锁；`internal/httpapi/admission.go` 的 channel 只用来拒绝超出并发名额的流量。
