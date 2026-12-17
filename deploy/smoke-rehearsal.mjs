// Run only against the isolated localhost rehearsal stack: creates demo accounts or orders.
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { readFile } from 'node:fs/promises';
import https from 'node:https';
import { setTimeout as sleep } from 'node:timers/promises';

const demoCheckoutSKUs = new Set(['SHOP-DESKMAT', 'SHOP-STAND']);
const args = process.argv.slice(2);
const port = args.find((arg) => arg.startsWith('--port='))?.slice(7) ?? '18443';
assert.match(port, /^[1-9]\d{0,4}$/, 'invalid rehearsal port');
assert.ok(Number(port) <= 65535, 'invalid rehearsal port');
const origin = `https://localhost:${port}`;
const ca = await readFile(args.find((arg) => !arg.startsWith('--')) ?? '.rehearsal-ca.pem');

function request(path, { method = 'GET', cookie, key, site = origin, json, scope } = {}) {
  return new Promise((resolve, reject) => {
    const headers = { Origin: site };
    if (cookie) headers.Cookie = cookie;
    if (key) headers['Idempotency-Key'] = key;
    if (scope) headers['X-Storefront-Scope'] = scope;
    if (json !== undefined) headers['Content-Type'] = 'application/json';
    const req = https.request(origin + path, { method, headers, ca, family: 4 }, (res) => {
      res.setEncoding('utf8');
      let body = '';
      res.on('data', (chunk) => { body += chunk; });
      res.on('error', reject);
      res.on('end', () => resolve({ status: res.statusCode, headers: res.headers, body }));
    });
    req.on('error', reject);
    req.setTimeout(5000, () => req.destroy(new Error(`Timeout: ${method} ${path}`)));
    req.end(JSON.stringify(json));
  });
}

async function expect(status, path, options) {
  const got = await request(path, options);
  assert.equal(got.status, status, `${options?.method ?? 'GET'} ${path}: unexpected status`);
  return got;
}

async function newVisitor() {
  const res = await expect(200, '/session', { method: 'POST' });
  assert.equal(res.headers['cache-control'], 'no-store');
  return secureCookie(res, '__Host-flashsale_visitor');
}

function secureCookie(res, name) {
  const setCookie = res.headers['set-cookie']?.find((line) => line.startsWith(`${name}=`));
  assert.ok(setCookie, `Missing ${name} cookie`);
  for (const attribute of [/; Secure\b/i, /; HttpOnly\b/i, /; Path=\//i, /; SameSite=Lax\b/i]) {
    assert.match(setCookie, attribute);
  }
  assert.doesNotMatch(setCookie, /; Domain=/i);
  return setCookie.split(';', 1)[0];
}

const html = (await expect(200, '/')).body;
assert.match(html, /src="\/assets\/store\.js" type="module"/);
const shell = await expect(200, '/assets/store.js');
assert.match(shell.headers['content-type'], /javascript/);
assert.match(shell.body, /import \{ buildCartGroups \} from '\.\/cart\.mjs'/);
assert.match((await expect(200, '/assets/cart.mjs')).headers['content-type'], /javascript/);
assert.match(shell.body, /from '\.\/sellers\.mjs'/);
assert.match((await expect(200, '/assets/sellers.mjs')).headers['content-type'], /javascript/);
await expect(404, '/readyz');
await expect(404, '/healthz');
await expect(404, '/internal/metrics/reservations');
await expect(401, '/orders');
await expect(404, '/campaigns', { method: 'POST' });
if (args.includes('--cancel')) await cancellationSmoke();
else if (args.includes('--checkout')) await checkoutSmoke();
else if (args.includes('--history')) await checkoutHistorySmoke();
else if (args.includes('--merchant')) await merchantSmoke();
else if (args.includes('--restock')) await restockSmoke();
else if (args.includes('--price')) await priceSmoke();
else if (args.includes('--accounts')) await accountsSmoke();
else await orderSmoke();

async function liveProduct(quantity) {
  const deadline = Date.now() + 45_000;
  let product;
  while (!product && Date.now() < deadline) {
    const list = JSON.parse((await expect(200, '/products')).body);
    const now = Date.now();
    product = list.find((p) => p.available >= quantity && p.campaign &&
      Date.parse(p.campaign.starts_at) <= now && Date.parse(p.campaign.ends_at) > now + 10_000);
    if (!product) await sleep(1000);
  }
  assert.ok(product, 'No live campaign with enough stock; run against a fresh rehearsal stack.');
  return product;
}

async function orderSmoke() {
  const a = await newVisitor();
  const b = await newVisitor();
  assert.notEqual(a, b);
  const product = await liveProduct(2);
  const reservePath = `/campaigns/${product.campaign.id}/orders`;
  const key = `rehearsal-${randomUUID()}`;
  await expect(403, reservePath, { method: 'POST', cookie: a, key, site: 'https://example.invalid' });
  const first = JSON.parse((await expect(201, reservePath, { method: 'POST', cookie: a, key })).body);
  const replay = JSON.parse((await expect(200, reservePath, { method: 'POST', cookie: a, key })).body);
  const second = JSON.parse((await expect(201, reservePath, { method: 'POST', cookie: b, key })).body);
  assert.equal(first.status, 'PENDING');
  assert.equal(second.status, 'PENDING');
  assert.equal(first.id, replay.id);
  assert.notEqual(first.id, second.id);
  await expect(404, `/orders/${first.id}`, { cookie: b });
  await expect(404, `/orders/${first.id}/confirm`, { method: 'POST', cookie: b });
  for (const [order, cookie, other] of [[first, a, second], [second, b, first]]) {
    const confirm = JSON.parse((await expect(200, `/orders/${order.id}/confirm`, { method: 'POST', cookie })).body);
    assert.equal(confirm.status, 'CONFIRMED');
    const list = JSON.parse((await expect(200, '/orders', { cookie })).body);
    assert.ok(list.some((o) => o.id === order.id && o.status === 'CONFIRMED'));
    assert.ok(list.every((o) => o.id !== other.id));
  }
  const stock = JSON.parse((await expect(200, '/products')).body).find((p) => p.sku_id === product.sku_id);
  assert.equal(stock.available, product.available - 2);
  assert.equal(stock.reserved, product.reserved);
  assert.equal(stock.sold, product.sold + 2);
  console.log(`TLS, Secure cookies, separate visitors, idempotent reservations, order isolation, and real stock verified (orders ${first.id}, ${second.id}).`);

  if (args.includes('--sellout')) {
    for (let i = 0; i < stock.available; i++) {
      const cookie = await newVisitor();
      const reservation = JSON.parse((await expect(201, reservePath, {
        method: 'POST', cookie, key: `rehearsal-${randomUUID()}`,
      })).body);
      const confirm = JSON.parse((await expect(200, `/orders/${reservation.id}/confirm`, {
        method: 'POST', cookie,
      })).body);
      assert.equal(confirm.status, 'CONFIRMED');
    }
    const rejected = await expect(409, reservePath, {
      method: 'POST', cookie: await newVisitor(), key: `rehearsal-${randomUUID()}`,
    });
    assert.equal(JSON.parse(rejected.body).error, 'stock_unavailable');
    const current = async () => JSON.parse((await expect(200, '/products')).body)
      .find((p) => p.sku_id === product.sku_id);
    const empty = await current();
    assert.equal(empty.available, 0);
    assert.equal(empty.campaign.id, product.campaign.id);
    assert.equal(empty.sold, stock.sold + stock.available);

    const ends = Date.parse(empty.campaign.ends_at);
    console.log(`${product.sku_id} sold out; waiting for the next round (up to three minutes).`);
    let refilled;
    while (Date.now() < ends + 20_000) {
      const snapshot = await current();
      if (snapshot.campaign?.id !== empty.campaign.id && snapshot.available > 0) {
        refilled = snapshot;
        break;
      }
      await sleep(2000);
    }
    assert.ok(refilled?.campaign && Date.parse(refilled.campaign.starts_at) > ends);
    assert.equal(refilled.sold, empty.sold);
    assert.equal(refilled.reserved, 0);
    console.log(`New round ${refilled.campaign.id} replenished ${refilled.available} units without changing sales history.`);
  }
}

async function accountsSmoke() {
  assert.match(html, /id="auth-dialog"/);
  assert.match(html, /id="merchant-profile"/);
  const password = randomUUID();
  const user = { username: `buyer_${randomUUID().slice(0, 12).replace('-', '_')}`, password };
  const shop = { username: `shop_${randomUUID().slice(0, 12).replace('-', '_')}`, password };
  const other = { username: `buyer_${randomUUID().slice(0, 12).replace('-', '_')}`, password };
  const storeName = '测试店铺 <商城>';
  const guest = await newVisitor();
  const session = async (cookie) => JSON.parse((await expect(200, '/session', { method: 'POST', cookie })).body);
  const register = (status, role, json, site) => expect(status, `/auth/register/${role}`, { method: 'POST', json, site });
  const login = (status, json, cookie) => expect(status, '/auth/login', { method: 'POST', json, cookie });
  const accountCookie = (res) => secureCookie(res, '__Host-flashsale_account');
  const error = (res, code) => assert.equal(JSON.parse(res.body).error, code);
  const guestSession = await session(guest);
  assert.equal(guestSession.mode, 'visitor');
  assert.equal(guestSession.accounts_enabled, true);

  error(await register(403, 'user', user, 'https://example.invalid'), 'origin_not_allowed');
  error(await register(400, 'user', { ...user, role: 'merchant' }), 'invalid_account_details');
  error(await register(400, 'merchant', shop), 'invalid_account_details');
  error(await register(400, 'user', { ...user, password: 'short' }), 'invalid_account_details');
  await register(201, 'user', { ...user, username: ` ${user.username.toUpperCase()} ` });
  error(await register(409, 'merchant', { ...user, store_name: storeName }), 'username_unavailable');
  await register(201, 'merchant', { ...shop, store_name: storeName });
  await register(201, 'user', other);
  error(await login(401, { ...user, password: randomUUID() }), 'invalid_credentials');
  error(await login(401, { ...user, username: `missing_${user.username}` }), 'invalid_credentials');
  const old = accountCookie(await login(200, user, guest));
  const buyer = accountCookie(await login(200, user, `${guest}; ${old}`));
  const browser2 = accountCookie(await login(200, user));
  const merchant = accountCookie(await login(200, shop));
  const unrelated = accountCookie(await login(200, other));
  assert.ok(old !== buyer && buyer !== browser2, 'Sessions must have distinct cookies');
  error(await expect(401, '/orders', { cookie: `${guest}; ${old}` }), 'account_session_required');
  const between = await session(`${guest}; ${buyer}`);
  assert.deepEqual(between.account, { role: 'user', username: user.username });
  assert.equal((await session(browser2)).scope, between.scope);
  assert.notEqual(between.scope, guestSession.scope);
  assert.equal((await session(merchant)).mode, 'merchant');
  assert.deepEqual(JSON.parse((await expect(200, '/merchant/profile', { cookie: merchant })).body),
    { username: shop.username, role: 'merchant', store_name: storeName });
  error(await expect(403, '/merchant/profile', { cookie: buyer }), 'merchant_role_required');
  error(await expect(403, '/orders', { cookie: `${guest}; ${merchant}` }), 'buyer_role_required');
  error(await expect(409, '/orders', { cookie: buyer, scope: guestSession.scope }), 'account_scope_changed');
  error(await expect(409, '/orders', { cookie: guest, scope: between.scope }), 'account_scope_changed');
  error(await expect(409, '/auth/logout', { method: 'POST', cookie: buyer, scope: guestSession.scope }), 'account_scope_changed');

  const product = await liveProduct(2);
  const reservePath = `/campaigns/${product.campaign.id}/orders`;
  const key = randomUUID();
  error(await expect(403, reservePath, { method: 'POST', cookie: merchant, key }), 'buyer_role_required');
  error(await expect(409, reservePath, { method: 'POST', cookie: buyer, key, scope: guestSession.scope }), 'account_scope_changed');
  const order = JSON.parse((await expect(201, reservePath, { method: 'POST', cookie: buyer, key, scope: between.scope })).body);
  const guestOrder = JSON.parse((await expect(201, reservePath, { method: 'POST', cookie: guest, key: randomUUID() })).body);
  for (const [own, cookie, someoneElses] of [[order, browser2, guestOrder], [guestOrder, guest, order]]) {
    const list = JSON.parse((await expect(200, '/orders', { cookie })).body);
    assert.ok(list.some((o) => o.id === own.id));
    assert.ok(list.every((o) => o.id !== someoneElses.id));
    assert.equal(JSON.parse((await expect(200, `/orders/${own.id}/confirm`, { method: 'POST', cookie })).body).status, 'CONFIRMED');
  }
  await expect(404, `/orders/${order.id}`, { cookie: unrelated });
  await expect(404, `/orders/${order.id}/confirm`, { method: 'POST', cookie: guest });
  error(await expect(403, `/orders/${order.id}/confirm`, { method: 'POST', cookie: merchant }), 'buyer_role_required');
  error(await expect(403, '/auth/logout', { method: 'POST', cookie: buyer, site: 'https://example.invalid' }), 'origin_not_allowed');
  const logout = await expect(200, '/auth/logout', { method: 'POST', cookie: buyer, scope: between.scope });
  assert.match(logout.headers['set-cookie']?.[0] ?? '', /^__Host-flashsale_account=;.*Max-Age=0/);
  error(await expect(401, '/orders', { cookie: `${guest}; ${buyer}` }), 'account_session_required');
  assert.equal((await session(`${guest}; ${buyer}`)).scope, guestSession.scope);
  await expect(200, '/orders', { cookie: browser2 });
  for (const cookie of [browser2, merchant, unrelated]) await expect(200, '/auth/logout', { method: 'POST', cookie });
  console.log('HTTPS registration, roles, Secure cookies, stale-tab guard, cross-browser orders, guest isolation, and logout verified.');
}

async function merchantSmoke() {
  const id = randomUUID().replaceAll('-', '').slice(0, 12);
  const credentials = (prefix) => ({ username: `${prefix}_${id}`, password: randomUUID() });
  const a = credentials('storea');
  const b = credentials('storeb');
  const u = credentials('buyer');
  const c = credentials('storec');
  const options = (cookie, extra) => ({ cookie, ...extra });
  for (const [role, account, name] of [['merchant', a, '验收店铺 A'], ['merchant', b, '验收店铺 B'], ['merchant', c, '验收店铺 C'], ['user', u]]) {
    const store = name ? { store_name: name } : {};
    await expect(201, `/auth/register/${role}`, { method: 'POST', json: { ...account, ...store } });
  }
  const signIn = async (json) => secureCookie(await expect(200, '/auth/login', { method: 'POST', json }), '__Host-flashsale_account');
  const aCookie = await signIn(a);
  const bCookie = await signIn(b);
  const uCookie = await signIn(u);
  const cCookie = await signIn(c);
  await expect(401, '/merchant/products');
  await expect(401, '/merchant/checkout-orders');
  await expect(403, '/merchant/checkout-orders', options(uCookie));
  await expect(403, '/merchant/orders', options(uCookie));
  const body = { name: `秒杀演示 ${id}`, description: '端到端验收商品', category: '演示配件', price_cents: 1900, stock: 1, delay_minutes: 0, duration_minutes: 1 };
  await expect(403, '/merchant/products', options(aCookie, { method: 'POST', json: body, site: 'https://example.invalid' }));
  await expect(400, '/merchant/products', options(aCookie, { method: 'POST', json: { ...body, merchant_id: 123 } }));
  const product = JSON.parse((await expect(201, '/merchant/products', options(aCookie, { method: 'POST', json: body }))).body);
  assert.equal(product.store_name, '验收店铺 A');
  assert.match(product.store_key, /^store-\d+$/);
  assert.equal(product.campaign_only, true);
  const shelf = JSON.parse((await expect(200, '/products')).body);
  assert.ok(shelf.some((p) => p.sku_id === product.sku_id && p.name === body.name && p.store_name === product.store_name));
  assert.deepEqual(JSON.parse((await expect(200, '/merchant/products', options(bCookie))).body), []);
  assert.equal(JSON.parse((await expect(200, '/merchant/products', options(aCookie))).body)[0].sku_id, product.sku_id);
  const round = `/merchant/products/${product.sku_id}/campaigns`;
  await expect(404, round, options(bCookie, { method: 'POST', json: { stock: 3, delay_minutes: 0, duration_minutes: 1 } }));
  await expect(409, round, options(aCookie, { method: 'POST', json: { stock: 3, delay_minutes: 0, duration_minutes: 1 } }));
  const key = `merchant-smoke-${id}`;
  const purchase = `/campaigns/${product.campaign.id}/orders`;
  const pending = JSON.parse((await expect(201, purchase, options(uCookie, { method: 'POST', key }))).body);
  const replay = JSON.parse((await expect(200, purchase, options(uCookie, { method: 'POST', key }))).body);
  assert.equal(pending.id, replay.id);
  await expect(200, `/orders/${pending.id}/confirm`, options(uCookie, { method: 'POST' }));
  const [storeOrder] = JSON.parse((await expect(200, '/merchant/orders', options(aCookie))).body);
  assert.equal(storeOrder.id, String(pending.id));
  assert.equal(storeOrder.status, 'CONFIRMED');
  assert.equal(storeOrder.price_cents, body.price_cents);
  assert.equal(Object.hasOwn(storeOrder, 'buyer_id'), false);
  assert.deepEqual(JSON.parse((await expect(200, '/merchant/orders', options(bCookie))).body), []);
  const regularBody = { name: `店铺常售 ${id}`, description: '普通结算验收', category: '演示配件', price_cents: 2599, stock: 3, sale_type: 'regular' };
  const publishRegular = (json) => options(aCookie, { method: 'POST', json });
  await expect(400, '/merchant/products', publishRegular({ ...regularBody, duration_minutes: 1 }));
  await expect(400, '/merchant/products', options(bCookie, { method: 'POST', json: { ...regularBody, sale_type: 'auction' } }));
  const regular = JSON.parse((await expect(201, '/merchant/products', publishRegular(regularBody))).body);
  const roundFields = { stock: 3, delay_minutes: 0, duration_minutes: 1 };
  const regularRound = `/merchant/products/${regular.sku_id}/campaigns`;
  await expect(404, regularRound, options(bCookie, { method: 'POST', json: roundFields }));
  const blocked = await expect(409, regularRound, options(aCookie, { method: 'POST', json: roundFields }));
  assert.equal(JSON.parse(blocked.body).error, 'merchant_regular_product');
  const otherBody = { ...regularBody, name: `店铺 B 常售 ${id}`, price_cents: 850 };
  const other = JSON.parse((await expect(201, '/merchant/products', options(bCookie, { method: 'POST', json: otherBody }))).body);
  const buy = { method: 'POST', key: randomUUID(), json: { items: [
    { sku_id: regular.sku_id, quantity: 2, expected_price_cents: 2599 },
    { sku_id: other.sku_id, quantity: 1, expected_price_cents: 850 },
    { sku_id: 'SHOP-DESKMAT', quantity: 1, expected_price_cents: 3900 },
  ] } };
  const catalog = async () => JSON.parse((await expect(200, '/products')).body);
  const allProducts = await catalog();
  const listed = allProducts.find((p) => p.sku_id === regular.sku_id);
  assert.equal(listed.store_key, product.store_key);
  assert.equal(listed.store_key, regular.store_key);
  assert.notEqual(listed.store_key, other.store_key);
  assert.equal(allProducts.find((p) => p.sku_id === other.sku_id).store_key, other.store_key);
  assert.equal(allProducts.find((p) => p.sku_id === 'SHOP-DESKMAT').store_key, 'platform');
  assert.equal(listed.store_name, '验收店铺 A');
  assert.equal(listed.available, 3);
  assert.equal(listed.campaign_only, false);
  assert.equal(listed.campaign, null);
  await expect(403, '/checkout/orders', options(aCookie, buy));
  const receipt = JSON.parse((await expect(201, '/checkout/orders', options(uCookie, buy))).body);
  assert.equal(receipt.items.length, 3);
  assert.equal(receipt.total_cents, 9948);
  const receiptPath = `/checkout/orders/${receipt.id}`;
  const detail = await expect(200, receiptPath, options(uCookie));
  assert.equal(detail.headers['cache-control'], 'no-store');
  assert.deepEqual(JSON.parse(detail.body).items, receipt.items);
  assert.equal(JSON.parse(detail.body).total_cents, 9948);
  const notBuyer = await expect(403, receiptPath, options(aCookie));
  assert.equal(JSON.parse(notBuyer.body).error, 'buyer_role_required');
  const shopOrders = async (cookie) => JSON.parse((await expect(200, '/merchant/checkout-orders', options(cookie))).body);
  for (const [cookie, sku, name, quantity, unit_price_cents] of [
    [aCookie, regular.sku_id, regularBody.name, 2, 2599], [bCookie, other.sku_id, otherBody.name, 1, 850],
  ]) {
    const rows = await shopOrders(cookie);
    assert.equal(rows.length, 1);
    assert.ok(['pending_shipment', 'shipped'].includes(rows[0].status));
    assert.deepEqual(rows[0], { order_id: String(receipt.id), status: rows[0].status, created_at: receipt.created_at,
      shop_cents: quantity * unit_price_cents, items: [{ sku_id: sku, name, quantity, unit_price_cents }] });
    await expect(403, `/checkout/orders/${receipt.id}/receive`, options(cookie, { method: 'POST' }));
  }
  assert.deepEqual(await shopOrders(cCookie), []);
  const left = (await catalog()).find((p) => p.sku_id === regular.sku_id);
  assert.equal(left.available, 1);
  assert.equal(left.sold, 2);
  const sellerOrders = '/merchant/checkout-orders';
  for (const query of ['?status=unknown', '?before=0', '?before=18446744073709551616', '?limit=31', '?limit=1&limit=2', '?merchant_id=1']) {
    assert.equal(JSON.parse((await expect(400, sellerOrders + query, options(aCookie))).body).error, 'invalid_request');
  }
  const remaining = JSON.parse((await expect(201, '/checkout/orders', options(uCookie, { method: 'POST', key: randomUUID(), json: {
    items: [{ sku_id: regular.sku_id, quantity: 1, expected_price_cents: 2599 }],
  } }))).body);
  const first = await expect(200, `${sellerOrders}?limit=1`, options(aCookie));
  const next = first.headers['x-checkout-next-before'];
  assert.equal(first.headers['cache-control'], 'no-store');
  assert.equal(next, String(remaining.id));
  assert.deepEqual(JSON.parse(first.body).map((o) => o.order_id), [next]);
  const tailURL = `${sellerOrders}?before=${next}&limit=1`;
  const tail = await expect(200, tailURL, options(aCookie));
  assert.equal(tail.headers['x-checkout-next-before'], undefined);
  assert.deepEqual(JSON.parse(tail.body).map((o) => o.order_id), [String(receipt.id)]);
  assert.deepEqual(JSON.parse((await expect(200, tailURL, options(cCookie))).body), []);
  const otherShop = await expect(200, `${sellerOrders}?limit=1`, options(bCookie));
  assert.equal(otherShop.headers['x-checkout-next-before'], undefined);
  assert.deepEqual(JSON.parse(otherShop.body).map((o) => o.order_id), [String(receipt.id)]);
  const emptyFilter = await expect(200, `${sellerOrders}?status=received&limit=1`, options(aCookie));
  assert.deepEqual(JSON.parse(emptyFilter.body), []);
  assert.equal(emptyFilter.headers['x-checkout-next-before'], undefined);
  console.log('HTTPS merchant verified: mixed-cart isolation, scoped pagination, status filter, invalid queries and shop order snapshots.');
}

async function restockSmoke() {
  const id = randomUUID().slice(0, 8);
  const options = (cookie, extra) => ({ cookie, ...extra });
  async function createAccount(role, prefix) {
    const json = { username: `${prefix}_${id}`, password: randomUUID() };
    const store = role === 'merchant' ? { store_name: '补货验收店' } : {};
    await expect(201, `/auth/register/${role}`, { method: 'POST', json: { ...json, ...store } });
    return secureCookie(await expect(200, '/auth/login', { method: 'POST', json }), '__Host-flashsale_account');
  }
  const aCookie = await createAccount('merchant', 'restocka');
  const bCookie = await createAccount('merchant', 'restockb');
  const uCookie = await createAccount('user', 'restockbuyer');
  const regularBody = { name: `补货验收 ${id}`, description: '库存验收', category: '演示配件', price_cents: 1000, stock: 3, sale_type: 'regular' };
  const body = { ...regularBody, sale_type: 'flash_sale', delay_minutes: 0, duration_minutes: 1 };
  const catalog = async () => JSON.parse((await expect(200, '/products')).body);
  const restockProduct = JSON.parse((await expect(201, '/merchant/products',
    options(aCookie, { method: 'POST', json: { ...regularBody, name: `补货验收 ${id}` } }))).body);
  const restock = `/merchant/products/${restockProduct.sku_id}/restocks`;
  const delivery = { method: 'POST', key: randomUUID(), json: { quantity: 4 } };
  await expect(401, restock, delivery);
  await expect(403, restock, options(uCookie, delivery));
  await expect(404, restock, options(bCookie, delivery));
  await expect(403, restock, options(aCookie, { ...delivery, site: 'https://example.invalid' }));
  await expect(400, restock, options(aCookie, { ...delivery, key: undefined }));
  await expect(400, restock, options(aCookie, { ...delivery, json: { quantity: 0 } }));
  const flashB = JSON.parse((await expect(201, '/merchant/products', options(bCookie, { method: 'POST', json: body }))).body);
  const flashOnly = await expect(409, `/merchant/products/${flashB.sku_id}/restocks`, options(bCookie, delivery));
  assert.equal(JSON.parse(flashOnly.body).error, 'merchant_flash_sale_product');
  const restocked = JSON.parse((await expect(201, restock, options(aCookie, delivery))).body);
  assert.deepEqual(restocked, { sku_id: restockProduct.sku_id, quantity: 4, available_after: 7 });
  assert.deepEqual(JSON.parse((await expect(200, restock, options(aCookie, delivery))).body), restocked);
  const collision = await expect(409, restock, options(aCookie, { ...delivery, json: { quantity: 5 } }));
  assert.equal(JSON.parse(collision.body).error, 'idempotency_conflict');
  assert.equal((await catalog()).find((p) => p.sku_id === restockProduct.sku_id).available, 7);
  console.log('HTTPS restock verified: authorization, regular stock only, exact replay, and quantity conflict.');
}

async function priceSmoke() {
  const id = randomUUID().slice(0, 8);
  const credentials = { username: `pricing_${id}`, password: randomUUID() };
  await expect(201, '/auth/register/merchant', { method: 'POST', json: { ...credentials, store_name: '改价验收店' } });
  const merchant = secureCookie(await expect(200, '/auth/login', { method: 'POST', json: credentials }), '__Host-flashsale_account');
  const buyer = await newVisitor();
  const published = JSON.parse((await expect(201, '/merchant/products', { cookie: merchant, method: 'POST', json: {
    name: `改价演示 ${id}`, category: '演示配件', description: '价格快照验收', price_cents: 1000, stock: 3, sale_type: 'regular',
  } })).body);
  const path = `/merchant/products/${published.sku_id}/price`;
  const edit = { method: 'PUT', json: { expected_price_cents: 1000, price_cents: 1299 } };
  await expect(401, path, edit);
  await expect(403, path, { ...edit, cookie: merchant, site: 'https://example.invalid' });
  await expect(404, '/merchant/products/SHOP-DESKMAT/price', { ...edit, cookie: merchant });
  await expect(400, path, { ...edit, cookie: merchant, json: { price_cents: 1299 } });
  const checkout = (quote, key) => ({ method: 'POST', key, cookie: buyer,
    json: { items: [{ sku_id: published.sku_id, quantity: 1, expected_price_cents: quote }] } });
  const initial = checkout(1000, randomUUID());
  const original = JSON.parse((await expect(201, '/checkout/orders', initial)).body);
  assert.equal(original.total_cents, 1000);
  assert.deepEqual(JSON.parse((await expect(200, path, { ...edit, cookie: merchant })).body),
    { sku_id: published.sku_id, price_cents: 1299 });
  assert.equal(JSON.parse((await expect(409, path, { ...edit, cookie: merchant })).body).error, 'price_changed');
  const nextKey = randomUUID();
  assert.equal(JSON.parse((await expect(409, '/checkout/orders', checkout(1000, nextKey))).body).error, 'price_changed');
  const cartProduct = JSON.parse((await expect(200, '/products')).body).find(p => p.sku_id === published.sku_id);
  assert.equal(cartProduct.available, 2);
  assert.equal(cartProduct.price_cents, 1299);
  assert.equal(JSON.parse((await expect(201, '/checkout/orders', checkout(1299, nextKey))).body).total_cents, 1299);
  const replay = JSON.parse((await expect(200, '/checkout/orders', initial)).body);
  assert.equal(replay.id, original.id);
  assert.equal(replay.items[0].unit_price_cents, 1000);
  console.log('HTTPS pricing verified: scoped edit, stale-price conflict and unchanged original checkout receipt.');

  // Reuse the account: the isolated run intentionally exercises the live
  // authentication quota. Retry only explicit 429 responses on this fixture.
  const listing = `/merchant/products/${published.sku_id}/listing`;
  const change = (listed) => ({ cookie: merchant, method: 'PUT', json: { listed } });
  async function setListed(listed) {
    let response = await request(listing, change(listed));
    if (response.status === 429) {
      const seconds = Number(response.headers['retry-after']);
      assert.ok(seconds >= 1 && seconds <= 10, 'invalid merchant write retry window');
      await sleep(seconds * 1000 + 100);
      response = await request(listing, change(listed));
    }
    assert.equal(response.status, 200);
    assert.deepEqual(JSON.parse(response.body), { sku_id: published.sku_id, listed });
  }
  await expect(401, listing, { method: 'PUT', json: { listed: false } });
  await expect(403, listing, { ...change(false), site: 'https://example.invalid' });
  await setListed(false);
  const publicProduct = async () => JSON.parse((await expect(200, '/products')).body).find(p => p.sku_id === published.sku_id);
  assert.equal(await publicProduct(), undefined);
  const owned = JSON.parse((await expect(200, '/merchant/products', { cookie: merchant })).body).find(p => p.sku_id === published.sku_id);
  assert.equal(owned.listed, false);
  assert.equal(owned.available, 1);
  const staleBuyer = await newVisitor();
  const staleCart = { ...checkout(1299, randomUUID()), cookie: staleBuyer };
  assert.equal(JSON.parse((await expect(409, '/checkout/orders', staleCart)).body).error, 'checkout_sku_unavailable');
  const originalReceipt = JSON.parse((await expect(200, '/checkout/orders', initial)).body);
  assert.equal(originalReceipt.id, original.id);
  assert.deepEqual(originalReceipt.items, original.items);
  const detail = JSON.parse((await expect(200, `/checkout/orders/${original.id}`, { cookie: buyer })).body);
  assert.deepEqual(detail.items, original.items);
  assert.equal(detail.total_cents, 1000);
  const history = JSON.parse((await expect(200, '/checkout/orders', { cookie: buyer })).body);
  assert.deepEqual(history.find(o => o.id === original.id)?.items, original.items);
  await setListed(true);
  const live = await publicProduct();
  assert.equal(live.listed, true);
  assert.equal(live.available, 1);
  assert.equal(JSON.parse((await expect(201, '/checkout/orders', staleCart)).body).total_cents, 1299);
  console.log('HTTPS listing verified: delisted SKU hidden publicly, stale cart rejected, original order preserved and relisting restored checkout.');
}

async function checkoutSmoke() {
  const path = '/checkout/orders';
  await expect(401, path);
  const session = await expect(200, '/session', { method: 'POST' });
  assert.equal(session.headers['x-storefront-checkout'], '1');
  const cookie = secureCookie(session, '__Host-flashsale_visitor');
  const scope = JSON.parse(session.body).scope;
  const other = await newVisitor();
  const products = JSON.parse((await expect(200, '/products')).body)
    .filter((p) => demoCheckoutSKUs.has(p.sku_id) && !p.campaign_only && p.available >= 1);
  assert.equal(products.length, 2);
  const items = products.map((p) => ({ sku_id: p.sku_id, quantity: 1, expected_price_cents: p.price_cents }));
  const key = randomUUID();
  const options = { method: 'POST', cookie, scope, key, json: { items } };
  await expect(403, path, { ...options, site: 'https://example.invalid' });
  await expect(400, path, { ...options, key: undefined });
  await expect(400, path, { ...options, json: { items, buyer_id: 42 } });
  const stale = await expect(409, path, { ...options, json: { items: [items[0], { ...items[1], expected_price_cents: 1 }] } });
  assert.equal(JSON.parse(stale.body).error, 'price_changed');
  const order = JSON.parse((await expect(201, path, options)).body);
  assert.equal(order.status, 'pending_shipment');
  assert.equal(order.shipped_at, undefined);
  assert.equal(order.total_cents, items.reduce((total, item) => total + item.expected_price_cents * item.quantity, 0));
  assert.deepEqual(order.items.map((item) => item.name).sort(), products.map((product) => product.name).sort());
  const replay = JSON.parse((await expect(200, path, { ...options, json: { items: [...items].reverse() } })).body);
  assert.deepEqual(replay, order);
  const detail = `${path}/${order.id}`;
  await expect(401, detail);
  const foreignReceipt = await expect(404, detail, { cookie: other });
  const missing = await expect(404, `${path}/18446744073709551615`, { cookie });
  assert.equal(foreignReceipt.body, missing.body);
  assert.equal(JSON.parse(missing.body).error, 'order_not_found');
  await expect(409, detail, { cookie, scope: 'stale-scope' });
  for (const id of ['0', 'not-an-id', '18446744073709551616']) await expect(400, `${path}/${id}`, { cookie });
  assert.deepEqual(JSON.parse((await expect(200, detail, { cookie, scope })).body), order);
  const receive = `${detail}/receive`;
  const sign = { method: 'POST', cookie, scope };
  const early = await expect(409, receive, sign);
  assert.equal(JSON.parse(early.body).error, 'checkout_not_shipped');
  assert.deepEqual(JSON.parse((await expect(200, path, { cookie: other })).body), []);

  const deadline = Date.now() + 30_000;
  let shipped;
  while (Date.now() < deadline && !shipped) {
    const [current] = JSON.parse((await expect(200, path, { cookie, scope })).body);
    assert.equal(current.id, order.id);
    if (current.status === 'shipped') shipped = current;
    else await sleep(1000);
  }
  assert.ok(shipped?.shipped_at, 'Go worker did not ship the due order');
  assert.deepEqual(JSON.parse((await expect(200, detail, { cookie, scope })).body), shipped);
  assert.ok(Date.parse(shipped.shipped_at) - Date.parse(order.created_at) >= 15_000);
  const conflict = await expect(409, path, { ...options, json: { items: items.slice(0, 1) } });
  assert.equal(JSON.parse(conflict.body).error, 'idempotency_conflict');
  await expect(404, receive, { method: 'POST', cookie: other });
  await expect(403, receive, { ...sign, site: 'https://example.invalid' });
  const received = JSON.parse((await expect(200, receive, sign)).body);
  assert.equal(received.status, 'received');
  assert.equal(received.shipped_at, shipped.shipped_at);
  assert.ok(received.received_at);
  assert.deepEqual(received.items, order.items);
  assert.equal(received.total_cents, order.total_cents);
  assert.deepEqual(JSON.parse((await expect(200, receive, sign)).body), received);
  assert.deepEqual(JSON.parse((await expect(200, path, options)).body), received);
  assert.deepEqual(JSON.parse((await expect(200, path, { cookie, scope })).body), [received]);
  assert.deepEqual(JSON.parse((await expect(200, detail, { cookie, scope })).body), received);
  const latest = JSON.parse((await expect(200, '/products')).body);
  for (const p of products) assert.equal(latest.find((q) => q.sku_id === p.sku_id).available, p.available - 1);
  console.log('HTTPS checkout verified: two-SKU purchase, rejection, replay, exact inventory, isolated history, automatic shipment, idempotent receipt and authenticated order detail.');
}

async function cancellationSmoke() {
  const path = '/checkout/orders';
  const session = await expect(200, '/session', { method: 'POST' });
  const cookie = secureCookie(session, '__Host-flashsale_visitor');
  const { scope } = JSON.parse(session.body);
  const other = await newVisitor();
  const catalog = async () => JSON.parse((await expect(200, '/products')).body);
  const products = (await catalog()).filter((p) => demoCheckoutSKUs.has(p.sku_id) && !p.campaign_only && p.available >= 2);
  assert.equal(products.length, 2);
  const items = products.map((p, i) => ({ sku_id: p.sku_id, quantity: i + 1, expected_price_cents: p.price_cents }));
  const write = { method: 'POST', cookie, scope };
  const submit = { ...write, key: randomUUID(), json: { items } };
  const order = JSON.parse((await expect(201, path, submit)).body);
  const cancelPath = `${path}/${order.id}/cancel`;
  assert.equal(order.status, 'pending_shipment');
  const deducted = await catalog();
  for (const [i, p] of products.entries()) {
    const stock = deducted.find((q) => q.sku_id === p.sku_id);
    assert.equal(stock.available, p.available - items[i].quantity);
    assert.equal(stock.sold, p.sold + items[i].quantity);
  }
  await expect(403, cancelPath, { ...write, site: 'https://example.invalid' });
  await expect(404, cancelPath, { method: 'POST', cookie: other });
  const cancelled = JSON.parse((await expect(200, cancelPath, write)).body);
  assert.ok(cancelled.cancelled_at);
  assert.deepEqual(cancelled, { ...order, status: 'cancelled', cancelled_at: cancelled.cancelled_at });
  assert.deepEqual(JSON.parse((await expect(200, cancelPath, write)).body), cancelled);
  await expect(409, `${path}/${order.id}/receive`, write);
  assert.deepEqual(JSON.parse((await expect(200, path, submit)).body), cancelled);
  assert.deepEqual(JSON.parse((await expect(200, path, { cookie, scope })).body), [cancelled]);
  const restored = await catalog();
  for (const p of products) {
    const stock = restored.find((q) => q.sku_id === p.sku_id);
    for (const field of ['available', 'reserved', 'sold']) assert.equal(stock[field], p[field]);
  }
  console.log('HTTPS cancellation verified: cross-origin and cross-buyer rejection, two-SKU stock restoration, idempotent cancellation and checkout replay.');
}

async function checkoutHistorySmoke() {
  const path = '/checkout/orders';
  async function buyer() {
    const session = await expect(200, '/session', { method: 'POST' });
    return { cookie: secureCookie(session, '__Host-flashsale_visitor'), scope: JSON.parse(session.body).scope };
  }
  const a = await buyer();
  const b = await buyer();
  const products = JSON.parse((await expect(200, '/products')).body);
  const p = products.find((product) => demoCheckoutSKUs.has(product.sku_id) && !product.campaign_only && product.available >= 5);
  assert.ok(p, 'Run the history smoke against rehearsal inventory with at least 5 units.');
  async function create(identity) {
    const items = [{ sku_id: p.sku_id, quantity: 1, expected_price_cents: p.price_cents }];
    const res = await expect(201, path, { ...identity, method: 'POST', key: randomUUID(), json: { items } });
    return JSON.parse(res.body);
  }
  const first = await create(a);
  const foreign = await create(b);
  const second = await create(a);
  const third = await create(a);
  const cancelled = JSON.parse((await expect(200, `${path}/${first.id}/cancel`, { ...a, method: 'POST' })).body);
  const cursorHeader = 'x-checkout-next-before';
  const page1 = await expect(200, `${path}?limit=2`, a);
  assert.deepEqual(JSON.parse(page1.body).map((o) => o.id), [third.id, second.id]);
  assert.equal(page1.headers[cursorHeader], String(second.id));
  const fourth = await create(a);
  // An intervening higher ID must not shift the next page as OFFSET would.
  const page2 = await expect(200, `${path}?limit=2&before=${page1.headers[cursorHeader]}`, a);
  assert.deepEqual(JSON.parse(page2.body), [cancelled]);
  assert.equal(page2.headers[cursorHeader], undefined);
  const filtered = await expect(200, `${path}?limit=1&status=cancelled`, a);
  assert.deepEqual(JSON.parse(filtered.body), [cancelled]);
  assert.equal(filtered.headers[cursorHeader], undefined);
  const other = await expect(200, `${path}?limit=2&before=${page1.headers[cursorHeader]}`, b);
  assert.deepEqual(JSON.parse(other.body).map((o) => o.id), [foreign.id]);
  assert.deepEqual(JSON.parse((await expect(200, path, a)).body).map((o) => o.id), [fourth.id, third.id, second.id, first.id]);
  for (const query of ['status=unknown', 'before=0', 'before=18446744073709551616', 'limit=0', 'limit=31', 'limit=1&limit=2', 'buyer_id=42']) {
    assert.equal(JSON.parse((await expect(400, `${path}?${query}`, a)).body).error, 'invalid_request');
  }
  console.log('HTTPS order history verified: filters, stable cursor after intervening insert, buyer isolation, wire compatibility, and invalid parameters.');
}
