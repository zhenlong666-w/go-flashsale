import assert from 'node:assert/strict';
import test from 'node:test';
import { storeFromHash, storeHref, storeProducts } from '../internal/httpapi/web/sellers.mjs';

const catalog = [
  { sku_id: 'A', store_key: 'store-101', store_name: '同名好店' },
  { sku_id: 'B', store_key: 'store-102', store_name: '同名好店' },
  { sku_id: 'C', store_key: 'platform', store_name: '同名好店' },
  { sku_id: 'D', store_key: 'store-101', store_name: '同名好店' },
];

const shelf = (hash) => storeProducts(catalog, storeFromHash(hash)).map((item) => item.sku_id);

test('share links isolate same-name sellers and the platform', () => {
  assert.equal(storeHref('store-101'), '#store/store-101');
  assert.equal(storeHref('platform'), '#store/platform');
  assert.deepEqual(shelf(storeHref('store-101')), ['A', 'D']);
  assert.deepEqual(shelf(storeHref('store-102')), ['B']);
  assert.deepEqual(shelf(storeHref('platform')), ['C']);
  assert.equal(storeFromHash(storeHref('store-18446744073709551615')), 'store-18446744073709551615');
});

test('global navigation preserves the catalog; unknown or invalid store URLs never do', () => {
  for (const hash of ['', '#shop', '#catalog', '#cart']) {
    assert.equal(storeFromHash(hash), null);
    assert.equal(storeProducts(catalog, storeFromHash(hash)), catalog);
  }
  assert.deepEqual(shelf('#store/store-777'), []);
  for (const hash of ['#store', '#store/', '#store/store-0', '#store/store-01', '#store/store-1/extra', '#store/%70latform', '#store/https://example.com']) {
    assert.equal(storeFromHash(hash), '');
    assert.deepEqual(shelf(hash), []);
  }
  for (const key of ['', null, undefined, 'store-0', '//example.com']) assert.equal(storeHref(key), null);
});
