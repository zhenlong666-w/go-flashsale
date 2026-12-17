const validStoreKey = (key) => typeof key === 'string' && /^(?:platform|store-[1-9][0-9]{0,19})$/.test(key);

export function storeHref(key) {
  return validStoreKey(key) ? `#store/${key}` : null;
}

// null is the global catalog. An invalid store URL deliberately has an empty shelf.
export function storeFromHash(hash) {
  if (!hash.startsWith('#store/') && hash !== '#store') return null;
  const key = hash.slice('#store/'.length);
  return validStoreKey(key) ? key : '';
}

export function storeProducts(products, key) {
  if (key === null) return products;
  return validStoreKey(key) ? products.filter((p) => p.store_key === key) : [];
}
