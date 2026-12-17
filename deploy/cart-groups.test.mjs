import assert from 'node:assert/strict';
import { test } from 'node:test';
import { buildCartGroups } from '../internal/httpapi/web/cart.mjs';

const line = (sku_id, quantity = 1) => ({ sku_id, quantity });
const product = (store_key, price_cents, available = 10, store_name = '同名店铺') => ({ store_key, store_name, price_cents, available });

test('Cart groups by store key, not display name, and sums integer cents', () => {
  const items = [line('a', 2), line('b'), line('c'), line('self')];
  const products = [product('store-1', 2599), product('store-2', 850), product('store-1', 99), product('platform', 3900, 10, '自营')];
  const cart = buildCartGroups(items, products);
  assert.deepEqual(cart.groups.map(({ key, name, subtotal, rows }) => [key, name, subtotal, rows.map((r) => r.line.sku_id)]), [
    ['store-1', '同名店铺', 5297, ['a', 'c']], ['store-2', '同名店铺', 850, ['b']], ['platform', '自营', 3900, ['self']],
  ]);
  assert.equal(cart.total, 10047);
  assert.equal(cart.available, true);
});

test('A saved request keeps its original quote, even if a SKU disappears or changes price', () => {
  const items = [line('a', 2), line('b')];
  const products = [product('store-1', 1000, 1), undefined];
  const cart = buildCartGroups(items, products, [
    { sku_id: 'a', expected_price_cents: 500 }, { sku_id: 'b', expected_price_cents: 990 },
  ]);
  assert.equal(cart.available, false);
  assert.equal(cart.total, 1990);
  assert.equal(cart.groups[1].key, 'unavailable');
  assert.ok(cart.groups.every((g) => g.allPriced));
  const unquoted = buildCartGroups(items, products);
  assert.equal(unquoted.groups[1].allPriced, false);
  assert.equal(unquoted.available, false);
});

test('An empty cart or a campaign-only product cannot start a checkout', () => {
  assert.deepEqual(buildCartGroups([], []), { groups: [], total: 0, available: false });
  assert.equal(buildCartGroups([line('flash')], [{ ...product('store-1', 1), campaign_only: true }]).available, false);
});
