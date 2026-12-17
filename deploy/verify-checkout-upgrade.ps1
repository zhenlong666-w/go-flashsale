# Run only on a local Docker engine. The rehearsal uses throwaway containers,
# anonymous volumes, and an isolated network without publishing any port.
param([string]$ApiImage = 'flashsale-rehearsal-api')

$ErrorActionPreference = 'Stop'
$PSNativeCommandUseErrorActionPreference = $false
$OutputEncoding = [System.Text.UTF8Encoding]::new($false)
$tag = 'flashsale-upgrade-' + [guid]::NewGuid().ToString('N').Substring(0,12)
$redis = "$tag-redis"
$fresh = "$tag-fresh"
$old = "$tag-old"
$prior = "$tag-prior"
$api = "$tag-api"
$files = @(Get-ChildItem -LiteralPath (Join-Path $PSScriptRoot '../db/init') -Filter '*.sql' | Sort-Object Name)
$fulfillment = '010_checkout_fulfillment.sql'
$cancellation = '011_checkout_cancellation.sql'
$listing = '013_product_listing.sql'
foreach ($migration in @($fulfillment, $cancellation, $listing)) {
    if (!($files | Where-Object Name -eq $migration)) { throw "Missing migration: $migration" }
}

function New-Hex { -join ([Security.Cryptography.RandomNumberGenerator]::GetBytes(32) | ForEach-Object { $_.ToString('x2') }) }
$secret = New-Hex
$root = New-Hex
$password = New-Hex
function Invoke-Docker {
    docker @args
    if ($LASTEXITCODE -ne 0) { throw "Docker operation failed: $($args[0])" }
}
function Wait-Docker([scriptblock]$Probe, [string]$Label, [int]$Attempts = 60) {
    for ($i = 0; $i -lt $Attempts; $i++) {
        if (& $Probe 2>$null) { return }
        Start-Sleep -Seconds 1
    }
    throw "Timed out waiting for $Label"
}
function Start-Database([string]$Name, $Migrations) {
    $mounts = foreach ($file in $Migrations) { '--mount'; "type=bind,source=$($file.FullName),target=/docker-entrypoint-initdb.d/$($file.Name),readonly" }
    Invoke-Docker run -d --name $Name --network $tag @mounts -e "MYSQL_ROOT_PASSWORD=$root" -e MYSQL_DATABASE=flashsale -e MYSQL_USER=flashsale -e "MYSQL_PASSWORD=$password" mysql:8.4 | Out-Null
    Wait-Docker { docker exec $Name sh -c 'MYSQL_PWD="$MYSQL_PASSWORD" mysql -h127.0.0.1 -u"$MYSQL_USER" flashsale -Nse "SELECT 1 FROM checkout_orders LIMIT 0"' | Out-Null; $LASTEXITCODE -eq 0 } $Name
}
function Invoke-SQL([string]$Name, [string]$Sql) {
    $Sql | docker exec -i $Name sh -c 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql --default-character-set=utf8mb4 -N -uroot flashsale'
    if ($LASTEXITCODE -ne 0) { throw "SQL operation failed: $Name" }
}
function Api-Options([string]$Db) {
    '--network', $tag, '-e', 'GIN_MODE=release', '-e', 'HTTP_ADDR=0.0.0.0:8080',
        '-e', 'STOREFRONT_PUBLIC_ORIGIN=https://upgrade.example.invalid', '-e', 'STOREFRONT_ACCOUNTS=1',
        '-e', "FLASHSALE_SESSION_KEY=$secret", '-e', "REDIS_URL=redis://${redis}:6379/0",
        '-e', "MYSQL_DSN=flashsale:${password}@tcp(${Db}:3306)/flashsale?parseTime=true&timeout=3s"
}
function Start-ReadyApi([string]$Db) {
    $apiFlags = Api-Options $Db
    Invoke-Docker run -d --name $api @apiFlags $ApiImage | Out-Null
    Wait-Docker { docker exec $api wget -qO- -T 2 http://127.0.0.1:8080/readyz | Out-Null; $LASTEXITCODE -eq 0 } 'API readiness'
}

function Assert-RefusedApi([string]$Db, [string]$Diagnostic, [string]$Migration) {
    $apiFlags = Api-Options $Db
    Invoke-Docker run -d --name $api @apiFlags $ApiImage | Out-Null
    Wait-Docker {
        $state = docker inspect -f '{{.State.Status}} {{.State.ExitCode}}' $api
        $LASTEXITCODE -eq 0 -and $state -eq 'exited 1'
    } 'API refusal on old schema' 10
    $refused = Invoke-Docker logs $api 2>&1
    if (($refused -join "`n") -notmatch ([regex]::Escape($Diagnostic) + '.*' + [regex]::Escape($Migration))) {
        throw "API exited without the expected $Migration diagnostic: $($refused -join ' ')"
    }
    Invoke-Docker rm -fv $api | Out-Null
    Write-Host "Old database: API refused startup before applying $Migration."
}

Invoke-Docker image inspect $ApiImage | Out-Null
Invoke-Docker network create --internal $tag | Out-Null
try {
    $compose = Join-Path $PSScriptRoot '../compose.deploy.yaml'
    $redisLine = Select-String -LiteralPath $compose -Pattern '^    image: (redis:[^\s]+)$'
    if ($redisLine.Count -ne 1) { throw 'Could not resolve the deployment Redis image' }
    Invoke-Docker run -d --name $redis --network $tag $redisLine.Matches[0].Groups[1].Value | Out-Null

    Start-Database $fresh $files
    Start-ReadyApi $fresh
    Write-Host 'Fresh database: full migration set booted and API is ready.'
    Invoke-Docker rm -fv $api $fresh | Out-Null

    # Keep the unrelated catalog migrations present to isolate checkout diagnostics.
    Start-Database $old ($files | Where-Object { $_.Name -notin @($fulfillment, $cancellation) })
    $insert = @"
INSERT INTO checkout_orders (id, buyer_id, request_key, request_hash, total_cents, created_at)
VALUES (42, 42, 'upgrade', UNHEX(REPEAT('00', 32)), 3900, UTC_TIMESTAMP(6) - INTERVAL 1 MINUTE);
INSERT INTO checkout_items (order_id, sku_id, name, quantity, unit_price_cents)
VALUES (42, 'SHOP-DESKMAT', 'Upgrade snapshot', 1, 3900);
"@
    Invoke-SQL $old $insert
    foreach ($migration in @($fulfillment, $cancellation)) {
        Assert-RefusedApi $old 'checkout schema not ready' $migration
        $upgrade = $files | Where-Object Name -eq $migration
        Invoke-SQL $old (Get-Content -Raw -Encoding utf8 -LiteralPath $upgrade.FullName)
    }
    Start-ReadyApi $old
    $query = 'SELECT CONCAT_WS("|", o.status, o.total_cents, i.name, i.quantity, i.unit_price_cents) FROM checkout_orders o JOIN checkout_items i ON i.order_id = o.id WHERE o.id = 42'
    $snapshot = Invoke-SQL $old $query
    # Worker runs immediately and may finish just after the first successful ready probe.
    for ($i = 0; $i -lt 8 -and $snapshot -eq 'pending_shipment|3900|Upgrade snapshot|1|3900'; $i++) {
        Start-Sleep -Seconds 1
        $snapshot = Invoke-SQL $old $query
    }
    if ($snapshot -ne 'shipped|3900|Upgrade snapshot|1|3900') { throw "Unexpected migrated order: $snapshot" }
    Write-Host 'Upgraded database: API ready, existing order shipped and purchase snapshot preserved.'
    Invoke-Docker rm -fv $api $old | Out-Null

    Start-Database $prior ($files | Where-Object Name -lt $listing)
    Invoke-SQL $prior $insert
    $before = Invoke-SQL $prior 'SELECT COUNT(*) FROM products'
    if ([int]$before -lt 1) { throw 'Expected existing catalog rows' }
    Assert-RefusedApi $prior 'merchant schema not ready' $listing
    $upgrade = $files | Where-Object Name -eq $listing
    Invoke-SQL $prior (Get-Content -Raw -Encoding utf8 -LiteralPath $upgrade.FullName)
    $after = Invoke-SQL $prior 'SELECT COUNT(*) FROM products WHERE listed = TRUE'
    if ($before -ne $after) { throw "Expected $before listed legacy products, got $after" }
    Start-ReadyApi $prior
    $receipt = Invoke-SQL $prior 'SELECT CONCAT_WS("|", o.total_cents, i.name, i.quantity, i.unit_price_cents) FROM checkout_orders o JOIN checkout_items i ON i.order_id = o.id WHERE o.id = 42'
    if ($receipt -ne '3900|Upgrade snapshot|1|3900') { throw "Unexpected listing migration snapshot: $receipt" }
    Write-Host "Listing migration: all $before existing products still listed; API ready and purchase snapshot preserved."
} finally {
    docker rm -fv $api $fresh $old $prior $redis 2>$null | Out-Null
    docker network rm $tag | Out-Null
}
