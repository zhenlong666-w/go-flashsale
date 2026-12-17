// Group in first-seen cart order. A saved attempt keeps its original quote
// irrespective of fresh catalog prices or temporarily missing products.
export function buildCartGroups(lines, products, quoted = []) {
  const groups = new Map();
  const quoteBySKU = new Map(quoted.map((item) => [item.sku_id, item.expected_price_cents]));
  let total = 0;
  let available = lines.length > 0;
  lines.forEach((line, index) => {
    const product = products[index];
    const key = product?.store_key || 'unavailable';
    if (!groups.has(key)) {
      groups.set(key, { key, name: product?.store_name || '未识别店铺', rows: [], subtotal: 0, allPriced: true });
    }
    const group = groups.get(key);
    const cents = quoteBySKU.get(line.sku_id) ?? product?.price_cents;
    if (cents === undefined) group.allPriced = false;
    else {
      const extended = cents * line.quantity;
      group.subtotal += extended;
      total += extended;
    }
    group.rows.push({ line, product, cents });
    if (!product || product.campaign_only || product.available < line.quantity) available = false;
  });
  return { groups: [...groups.values()], total, available };
}
