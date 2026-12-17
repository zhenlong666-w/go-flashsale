// Run only against the isolated localhost rehearsal stack: this creates confirmed orders.
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { readFile } from 'node:fs/promises';
import https from 'node:https';
import { setTimeout as sleep } from 'node:timers/promises';

const origin = 'https://localhost:18443';
const args = process.argv.slice(2);
const ca = await readFile(args.find((arg) => arg !== '--sellout') ?? '.rehearsal-ca.pem');

function request(path, { method = 'GET', cookie, key, site = origin } = {}) {
  return new Promise((resolve, reject) => {
    const headers = { Origin: site };
    if (cookie) headers.Cookie = cookie;
    if (key) headers['Idempotency-Key'] = key;
    const req = https.request(origin + path, { method, headers, ca, family: 4 }, (res) => {
      res.setEncoding('utf8');
      let body = '';
      res.on('data', (chunk) => { body += chunk; });
      res.on('error', reject);
      res.on('end', () => resolve({ status: res.statusCode, headers: res.headers, body }));
    });
    req.on('error', reject);
    req.setTimeout(5000, () => req.destroy(new Error(`Timeout: ${method} ${path}`)));
    req.end();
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
  const [setCookie] = res.headers['set-cookie'] ?? [];
  assert.ok(setCookie?.startsWith('__Host-flashsale_visitor='));
  for (const attribute of [/; Secure\b/i, /; HttpOnly\b/i, /; Path=\//i, /; SameSite=Lax\b/i]) {
    assert.match(setCookie, attribute);
  }
  assert.doesNotMatch(setCookie, /; Domain=/i);
  return setCookie.split(';', 1)[0];
}

assert.match((await expect(200, '/')).body, /\/assets\/store\.js/);
assert.match((await expect(200, '/assets/store.js')).headers['content-type'], /javascript/);
await expect(404, '/readyz');
await expect(404, '/healthz');
await expect(401, '/orders');
await expect(404, '/campaigns', { method: 'POST' });
const a = await newVisitor();
const b = await newVisitor();
assert.notEqual(a, b);

const deadline = Date.now() + 45_000;
let product;
while (!product && Date.now() < deadline) {
  const list = JSON.parse((await expect(200, '/products')).body);
  const now = Date.now();
  product = list.find((p) => p.available >= 2 && p.campaign &&
    Date.parse(p.campaign.starts_at) <= now && Date.parse(p.campaign.ends_at) > now + 10_000);
  if (!product) await sleep(1000);
}
assert.ok(product, 'No live campaign with enough stock; run against a fresh rehearsal stack.');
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
