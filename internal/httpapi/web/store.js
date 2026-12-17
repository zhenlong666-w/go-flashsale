import { buildCartGroups } from './cart.mjs';
import { storeFromHash, storeHref, storeProducts } from './sellers.mjs';

'use strict';

const $ = (id) => document.getElementById(id);
const ui = { products: [], orders: [], selected: null, busy: false, rendering: {}, revisions: {}, retryAt: 0, filter: 'all', store: null, category: '', query: '', productsLoaded: false, mode: null, scope: null, merchantRevision: 0 };
const local = {
  get(key) { try { return sessionStorage.getItem(key); } catch { return null; } },
  set(key, value) { try { value === null ? sessionStorage.removeItem(key) : sessionStorage.setItem(key, value); } catch { /* private mode */ } },
};
const keys = new Map();
const price = new Intl.NumberFormat('zh-CN', { style: 'currency', currency: 'CNY', minimumFractionDigits: 2 });
const date = new Intl.DateTimeFormat('zh-CN', { hour: '2-digit', minute: '2-digit', second: '2-digit' });
const art = {
  'FLASH-KEYBOARD': ['keyboard', `<path d="M42 47h176q8 0 10 8l12 49q2 8-7 8H28q-9 0-7-8l12-49q2-8 9-8Z" fill="currentColor"/><path d="M47 63h167M42 76h177M37 89h187" stroke="#eee9ca" stroke-width="7" stroke-dasharray="11 5"/><path d="M84 101h89" stroke="#eee9ca" stroke-width="5" stroke-linecap="round"/>`],
  'FLASH-MOUSE': ['mouse', `<rect x="93" y="17" width="74" height="111" rx="37" fill="currentColor"/><path d="M96 64h68m-34-46v45" stroke="#dfe8bb" stroke-width="2"/><rect x="125" y="33" width="10" height="19" rx="5" fill="#dfe8bb"/>`],
  'FLASH-HEADSET': ['headset', `<path d="M77 95V70a53 53 0 0 1 106 0v25" stroke="currentColor" stroke-width="13" fill="none" stroke-linecap="round"/><rect x="67" y="74" width="34" height="47" rx="12" fill="currentColor"/><rect x="159" y="74" width="34" height="47" rx="12" fill="currentColor"/><path d="M96 84v26m68-26v26" stroke="#eacfd0" stroke-linecap="round" stroke-width="4"/>`],
};
const errors = {
  visitor_address_limited: '同一网络请求太频繁，请稍后重试。',
  visitor_write_limited: '操作太频繁，请稍后重试。',
  visitor_guard_unavailable: '演示服务暂时不可用，请稍后重试。',
  visitor_session_required: '访客会话已失效，请刷新页面后再试。',
  invalid_account_details: '请检查用户名、密码和店铺名称是否符合要求。',
  invalid_credentials: '用户名或密码不正确。',
  username_unavailable: '该用户名已被使用，请换一个。',
  account_session_required: '登录会话已失效，请重新登录。',
  account_service_unavailable: '账号服务暂时不可用，请稍后重试。',
  account_scope_changed: '浏览器身份已变更，请重新确认后再操作。',
  auth_rate_limited: '登录或注册请求太频繁，请稍后重试。',
  auth_busy: '账号服务繁忙，请稍后重试。',
  buyer_role_required: '商户账号不能抢购或查看买家订单。',
  merchant_regular_product: '普通商品不能开启秒杀场次。',
  merchant_flash_sale_product: '秒杀商品请在开启下一场时补货。',
  merchant_listing_not_editable: '秒杀商品不支持在这里上下架。',
  merchant_price_not_editable: '秒杀商品暂不支持改价。',
  merchant_campaign_busy: '本商品已有未结束的秒杀，或还有待确认订单。',
  merchant_catalog_limit: '演示店铺最多上架 20 件商品。',
  merchant_product_not_found: '该商品不属于当前店铺。',
  price_changed: '商品价格已变化，请核对刷新后的金额，再提交。',
  checkout_not_shipped: '该订单当前不能确认收货，请查看最新状态。',
  checkout_not_cancellable: '订单已发货或完成，不能取消。',
  checkout_sku_unavailable: '该商品已不可普通结算，请将其从购物车移除。',
  invalid_request: '请检查商品资料、金额、库存和活动时间。',
  merchant_role_required: '请使用商户账号访问商户中心。',
  origin_not_allowed: '当前地址不是配置的演示入口，请通过正式地址访问。',
  campaign_buyer_limit: '当前买家已经抢过这场活动，每场限购一件。',
  campaign_inactive: '当前活动不在可抢时间内。',
  campaign_not_found: '场次不存在，请刷新商品后重试。',
  stock_unavailable: '商品库存不足，可能已被其他买家抢走。',
  order_rate_limited: '下单请求太集中，请稍等后重试。',
  order_busy: '当前请求较多，请稍等后重试。重试不会重复扣库存。',
  order_expired: '订单已超过确认期限，库存将自动释放。',
  order_not_found: '没有找到这笔订单。',
  idempotency_conflict: '请求标识冲突，请重新尝试。',
};
const statusNames = { PENDING: '待确认', CONFIRMED: '已成交', EXPIRED: '已过期' };

function element(tag, className, value) {
  const el = document.createElement(tag);
  if (className) el.className = className;
  if (value !== undefined) el.textContent = value;
  return el;
}
function paint(target, sku) {
  const [type, body] = art[sku] || ['parcel', '<path d="m63 49 67-28 67 28v56l-67 27-67-27z" fill="currentColor"/><path d="m63 49 67 28 67-28m-67 28v55m-33-96 65 28" fill="none" stroke="#fff0ed" stroke-width="4"/>'];
  target.className = `art ${type}`;
  // SVG markup comes exclusively from the fixed illustrations above.
  target.innerHTML = `<svg viewBox="0 0 260 145" aria-hidden="true">${body}</svg>`;
}
async function api(path, { method = 'GET', body, key, identity } = {}) {
  const headers = { Accept: 'application/json' };
  if (body !== undefined) headers['Content-Type'] = 'application/json';
  if (key) headers['Idempotency-Key'] = key;
  if (identity) headers['X-Storefront-Scope'] = identity;
  const response = await fetch(path, { method, headers, cache: 'no-store', body: JSON.stringify(body) });
  const data = await response.json().catch(() => null);
  if (!response.ok || !data) {
    throw Object.assign(new Error(errors[data?.error] || '请求未成功，请稍后重试。'), {
      status: response.ok ? 0 : response.status,
      code: data?.error,
      retryAfter: Number(response.headers.get('Retry-After')) || 1,
    });
  }
  return { data, status: response.status, headers: response.headers, checkoutEnabled: response.headers.get('X-Storefront-Checkout') === '1' };
}
function message(error) { return error.status ? error.message : '暂未收到服务器响应，请检查连接后重试。'; }
const buyer = () => Number($('buyer').value);
const isLocal = () => ui.mode === 'local';
const merchant = () => ui.mode === 'merchant';
const scope = () => isLocal() ? String(buyer()) : `${ui.mode}:${ui.scope}`;
const identity = () => ui.accountsEnabled ? ui.scope : undefined;
const onOrders = () => location.hash === '#orders' && !merchant();
const canCart = () => ui.checkoutEnabled && Boolean(ui.scope) && !merchant();
const onCart = () => location.hash === '#cart' && canCart();
const onMerchant = () => location.hash === '#merchant';
const selected = () => ui.products.find((p) => p.sku_id === ui.selected);
const keySlot = (campaign) => `flashsale:retry:${scope()}:${campaign.id}`;
const loadKey = (slot) => keys.get(slot) || local.get(slot);
function saveKey(slot, key) {
  if (key) keys.set(slot, key); else keys.delete(slot);
  local.set(slot, key);
}
function timeLeft(ms) {
  const seconds = Math.max(0, Math.ceil(ms / 1000));
  return `${Math.floor(seconds / 60)}分${String(seconds % 60).padStart(2, '0')}秒`;
}
function phase(campaign) {
  if (!campaign) return 'none';
  const now = Date.now();
  if (now < Date.parse(campaign.starts_at)) return 'future';
  return now < Date.parse(campaign.ends_at) ? 'live' : 'ended';
}
function schedule(campaign) {
  switch (phase(campaign)) {
    case 'live': return `距结束 ${timeLeft(Date.parse(campaign.ends_at) - Date.now())}`;
    case 'future': return `距开始 ${timeLeft(Date.parse(campaign.starts_at) - Date.now())}`;
    case 'ended': return '本场已结束';
    default: return '暂无场次';
  }
}
function eventLabel(p) {
  if (!p.campaign_only) return p.available > 0 ? '普通商品' : '暂时缺货';
  switch (phase(p.campaign)) {
    case 'live': return p.available === 0 ? '本场售罄' : '正在秒杀';
    case 'future': return '即将开抢';
    case 'ended': return '本场已结束';
    default: return '暂无场次';
  }
}
function stockBreakdown(p) {
  const summary = element('div', 'stock-summary');
  const bar = element('div', 'stock-bar');
  bar.setAttribute('aria-hidden', 'true');
  const labels = element('div', 'stock-labels');
  for (const [key, label] of [['available', p.campaign_only ? '可抢' : '可购'], ['reserved', '预占'], ['sold', '成交']]) {
    const segment = element('span', `stock-${key}`);
    segment.style.flexGrow = String(p[key]);
    bar.append(segment);
    labels.append(element('span', `label-${key}`, `${label} ${p[key]}`));
  }
  summary.append(bar, labels);
  return summary;
}
function renderProducts() {
  const phases = ui.products.map((p) => phase(p.campaign));
  const inStore = ui.store !== null;
  const signature = JSON.stringify([ui.products, phases, ui.store, ui.filter, ui.category, ui.query, ui.productsLoaded, merchant(), canCart()]);
  if (ui.rendering.products === signature) return;
  ui.rendering.products = signature;
  const shelf = storeProducts(ui.products, ui.store);
  if (inStore) {
    $('seller-title').textContent = shelf[0]?.store_name || '店铺商品';
    $('seller-description').textContent = !ui.productsLoaded ? '正在读取店铺…' : shelf.length
      ? `${shelf.length} 件在售商品 · 普通商品可加购物车，秒杀商品按场次抢购。`
      : '未找到该店铺在售的商品。';
  }
  const categories = [...new Set(ui.products.map((p) => p.category))];
  const categorySignature = JSON.stringify([categories, ui.category]);
  if (ui.rendering.categories !== categorySignature) {
    const focus = document.activeElement?.dataset.category;
    const buttons = ['', ...categories].map((category) => {
      const button = element('button', 'category-button', category || '全部商品');
      button.type = 'button';
      button.dataset.category = category;
      button.setAttribute('aria-pressed', String(category === ui.category));
      button.addEventListener('click', () => { ui.category = category; renderProducts(); $('catalog').scrollIntoView(); });
      return button;
    });
    $('category-list').replaceChildren(...buttons);
    if (focus !== undefined) (buttons.find((b) => b.dataset.category === focus) || buttons[0]).focus({ preventScroll: true });
    ui.rendering.categories = categorySignature;
  }
  const query = ui.query.toLocaleLowerCase();
  const matches = shelf.filter((p) => (!ui.category || p.category === ui.category) &&
    (!query || [p.name, p.description, p.category, p.sku_id, p.store_name].join(' ').toLocaleLowerCase().includes(query)));
  const counts = { all: matches.length, live: 0, future: 0, regular: 0 };
  for (const product of matches) {
    const stage = phase(product.campaign);
    if (!product.campaign_only) counts.regular++;
    else if (stage === 'live' || stage === 'future') counts[stage]++;
  }
  for (const [key, count] of Object.entries(counts)) $(`count-${key}`).textContent = count;
  for (const button of document.querySelectorAll('[data-filter]')) {
    button.setAttribute('aria-pressed', String(button.dataset.filter === ui.filter));
  }
  const feature = ui.products.find((p, i) => phases[i] === 'live' && p.available > 0)
    || ui.products.find((p, i) => phases[i] === 'future') || ui.products[0];
  $('feature').hidden = !feature;
  if (feature) {
    const spotlight = $('feature-open');
    const featureStage = phase(feature.campaign);
    spotlight.dataset.featureSku = feature.sku_id;
    spotlight.setAttribute('aria-label', `查看推荐商品 ${feature.name}`);
    $('feature-status').textContent = eventLabel(feature);
    $('feature-status').dataset.stage = featureStage;
    $('feature-name').textContent = feature.name;
    $('feature-price').textContent = price.format(feature.price_cents / 100);
    if ($('feature-art').dataset.art !== feature.sku_id) {
      paint($('feature-art'), feature.sku_id);
      $('feature-art').dataset.art = feature.sku_id;
    }
  }
  const active = document.activeElement;
  const focused = active?.dataset.sku;
  const control = active?.tagName;
  const visible = matches.filter((p) => ui.filter === 'all' || (p.campaign_only ? phase(p.campaign) : 'regular') === ui.filter);
  $('search-summary').hidden = !(ui.query || ui.category || ui.filter !== 'all');
  $('result-count').textContent = [ui.query && `“${ui.query}”`, ui.category, `共 ${visible.length} 件商品`].filter(Boolean).join(' · ');
  $('products').replaceChildren(...visible.map((p) => {
    const card = element('article', 'card');
    const gallery = element('div', 'card-gallery');
    const picture = element('div'); paint(picture, p.sku_id);
    const stage = phase(p.campaign);
    const state = element('span', 'event-state', eventLabel(p));
    state.dataset.stage = stage;
    gallery.append(picture, state);
    const content = element('div', 'card-body');
    const group = element('div', 'deal-row');
    const clock = element('p', 'deal-clock', p.campaign_only ? schedule(p.campaign) : '购物车购买');
    if (p.campaign_only) clock.dataset.clock = p.sku_id;
    const amount = element('div');
    amount.append(element('span', 'small muted', p.campaign_only ? '展示价' : '当前售价'), element('p', 'price', price.format(p.price_cents / 100)));
    group.append(amount, clock);
    const ready = !merchant() && stage === 'live' && p.available > 0;
    const see = element('button', ready ? 'primary card-action' : 'secondary card-action', ready ? '去抢购 →' : p.campaign_only ? '查看秒杀详情 →' : '查看商品 →');
    see.dataset.sku = p.sku_id;
    see.setAttribute('aria-label', `查看${p.name}${p.campaign_only ? '秒杀' : ''}详情`);
    see.addEventListener('click', () => openProduct(p.sku_id));
    const href = !inStore && storeHref(p.store_key);
    const seller = element(href ? 'a' : 'p', href ? 'small store-name store-link' : 'small store-name', p.store_name || '闪购集自营');
    if (href) { seller.href = href; seller.dataset.sku = p.sku_id; }
    content.append(element('span', 'eyebrow', p.category), element('h3', '', p.name), element('p', 'muted product-desc', p.description), seller, group, stockBreakdown(p), see);
    card.append(gallery, content);
    return card;
  }));
  if (ui.productsLoaded && !visible.length) {
    const placeholder = element('div', 'empty-shelf');
    const headline = ui.query || ui.category ? '未找到符合条件的商品' : ui.filter === 'live' ? '现在没有进行中的秒杀' : ui.filter === 'future' ? '暂无即将开抢的商品' : inStore ? '这家店暂无可展示的商品' : '暂时没有商品';
    placeholder.append(element('h3', '', headline));
    if (ui.filter !== 'all' || ui.query || ui.category) {
      const back = element('button', 'secondary', inStore ? '查看本店全部商品' : '查看全部商品');
      back.addEventListener('click', () => { resetSearch(); $('search-input').focus(); });
      placeholder.append(back);
    }
    $('products').append(placeholder);
  }
  if (focused) {
    const next = [...$('products').querySelectorAll('[data-sku]')].find((el) => el.dataset.sku === focused && el.tagName === control);
    (next || document.querySelector('[data-filter][aria-pressed="true"]'))?.focus();
  }
}
function selectFilter(filter) {
  ui.filter = filter;
  renderProducts();
}
function tick() {
  renderProducts();
  for (const clock of $('products').querySelectorAll('[data-clock]')) {
    const text = schedule(ui.products.find((p) => p.sku_id === clock.dataset.clock)?.campaign);
    if (clock.textContent !== text) clock.textContent = text;
  }
  const p = selected();
  if (!$('detail').open) return;
  if (!p) {
    $('detail-time').textContent = '商品当前已不可购。';
    $('available').textContent = '—';
    $('purchase').textContent = '当前不可购';
    $('purchase').disabled = true;
    return;
  }
  if (!p.campaign_only) {
    $('detail-time').textContent = '普通商品，库存以提交订单时为准。';
    $('purchase').textContent = !canCart() ? '当前入口不可结算' : p.available > 0 ? '加入购物车' : '暂时缺货';
    $('purchase').disabled = !canCart() || ui.busy || p.available === 0;
    return;
  }
  $('detail-time').textContent = schedule(p.campaign);
  const stage = phase(p.campaign);
  const retry = p.campaign && loadKey(keySlot(p.campaign));
  const purchase = $('purchase');
  const closed = stage === 'none' || stage === 'ended';
  const unavailable = stage === 'future' || (closed && !isLocal()) || (stage === 'live' && p.available === 0);
  purchase.textContent = merchant() ? '商户不可抢购' : ui.busy ? '处理中…' : retry ? '重试上次抢购' : stage === 'live' ? (p.available === 0 ? '本场售罄' : '立即抢购') : stage === 'future' ? '等待开抢' : isLocal() ? '开启演示场次' : '等待新场次';
  purchase.disabled = !ui.mode || merchant() || ui.busy || Date.now() < ui.retryAt || (!retry && unavailable);
}
function renderDetail() {
  const p = selected();
  if (!p || !$('detail').open) return;
  $('available-label').textContent = p.campaign_only ? '可抢' : '可购';
  $('detail-note').textContent = p.campaign_only ? '秒杀展示价仅用于演示，不参与结算。' : '以服务端验价为准，不产生费用。';
  $('available').textContent = p.available;
  $('reserved').textContent = p.reserved;
  $('sold').textContent = p.sold;
  tick();
}
function openProduct(sku) {
  if (ui.busy || !ui.mode) return;
  ui.selected = sku;
  ui.retryAt = 0;
  const p = selected();
  if (!p) return;
  paint($('detail-art'), sku);
  $('detail-name').textContent = p.name;
  const href = storeHref(p.store_key);
  $('detail-tag').textContent = href ? `${p.category} /` : `${p.category} / ${p.store_name || '闪购集自营'}`;
  const seller = $('detail-store');
  seller.hidden = !href;
  if (href) { seller.href = href; seller.textContent = p.store_name || '闪购集自营'; }
  $('detail-desc').textContent = p.description;
  $('detail-price').textContent = price.format(p.price_cents / 100);
  $('detail-info').textContent = '';
  $('open-orders').hidden = true;
  $('open-cart').hidden = true;
  $('detail').showModal();
  renderDetail();
}
function renderOrders() {
  const signature = JSON.stringify([scope(), ui.orders, ui.products.map((p) => [p.sku_id, p.name]), ui.busy]);
  if (signature === ui.rendering.orders) return;
  ui.rendering.orders = signature;
  const focused = document.activeElement?.dataset.order;
  $('order-list').replaceChildren(...ui.orders.map((o) => {
    const card = element('article', 'order-card');
    const details = element('div');
    const items = o.items.map((i) => `${ui.products.find((p) => p.sku_id === i.sku_id)?.name || i.sku_id} × ${i.quantity}`);
    details.append(element('p', 'small muted', `订单 #${o.id}${isLocal() ? ` · 演示买家 ${o.buyer_id}` : ''}`), element('h2', '', items.join('、')));
    if (o.status === 'PENDING') details.append(element('p', 'small muted', `确认期限 ${date.format(new Date(o.expires_at))}`));
    const actions = element('div', 'order-actions');
    actions.append(element('span', 'tag', statusNames[o.status] || o.status));
    if (o.status === 'PENDING') {
      const button = element('button', 'secondary', '确认成交（模拟）');
      button.disabled = ui.busy;
      button.dataset.order = o.id;
      button.addEventListener('click', () => confirm(o.id));
      actions.append(button);
    }
    card.append(details, actions);
    return card;
  }));
  if (focused) [...$('order-list').querySelectorAll('button')].find((el) => el.dataset.order === focused)?.focus();
}
async function refresh(kind) {
  const revision = (ui.revisions[kind] || 0) + 1;
  ui.revisions[kind] = revision;
  const activeScope = scope();
  const isOrders = kind === 'orders';
  if (isOrders && (!ui.mode || merchant())) return;
  const indicator = isOrders ? $('order-info') : $('shop-info');
  const current = () => ui.revisions[kind] === revision && (!isOrders || activeScope === scope());
  try {
    const { data } = await (isOrders ? api(isLocal() ? `/orders?buyer_id=${buyer()}` : '/orders', { identity: identity() }) : api('/products'));
    if (!current()) return;
    ui[kind] = data;
    if (!isOrders) {
      ui.productsLoaded = true;
      indicator.textContent = '';
      renderProducts(); renderDetail(); renderOrders(); renderCart();
    } else {
      renderOrders();
      if (!ui.orderNotice) indicator.textContent = data.length ? '' : (isLocal() ? '当前买家还没有订单。' : '你还没有订单。');
    }
  } catch (err) {
    if (!current()) return;
    if (isOrders && sessionChanged(err)) return;
    indicator.textContent = '读取失败，稍后将自动重试。 ' + message(err);
  }
}
function busy(value) {
  ui.busy = value;
  $('buyer').disabled = value;
  $('auth-open').disabled = value;
  $('auth-logout').disabled = value;
  tick(); renderOrders();
}
async function purchase() {
  const p = selected();
  if (!p || ui.busy || $('purchase').disabled) return;
  const stage = phase(p.campaign);
  const slot = p.campaign ? keySlot(p.campaign) : null;
  const retry = slot && loadKey(slot);
  const feedback = $('detail-info');
  busy(true);
  try {
    if (stage !== 'live' && !retry) {
      if (!isLocal()) return;
      const now = Date.now();
      await api('/campaigns', { method: 'POST', body: { sku_id: p.sku_id, starts_at: new Date(now - 30000), ends_at: new Date(now + 600000) } });
      feedback.textContent = '演示场次已开启。接下来可以抢购。';
    } else {
      const key = retry || crypto.randomUUID();
      saveKey(slot, key);
      try {
        const { data, status } = await api(`/campaigns/${p.campaign.id}/orders`, { method: 'POST', body: isLocal() ? { buyer_id: buyer() } : undefined, key, identity: identity() });
        saveKey(slot, null);
        feedback.textContent = status === 201 ? `抢购成功！订单 #${data.id} 已预占，请在确认期限内完成模拟成交。` : `已找回订单 #${data.id}（${statusNames[data.status]}），没有重复扣库存。`;
        $('open-orders').hidden = false;
      } catch (err) {
        if (err.status >= 400 && err.status < 500 && ![401, 429].includes(err.status) && err.code !== 'account_scope_changed') saveKey(slot, null);
        if (err.status === 429) ui.retryAt = Date.now() + err.retryAfter * 1000;
        throw err;
      }
    }
  } catch (err) {
    if (!sessionChanged(err)) feedback.textContent = message(err);
  } finally {
    await refresh('products');
    busy(false);
  }
}
async function confirm(id) {
  if (!ui.mode || ui.busy || merchant()) return;
  busy(true);
  try {
    await api(`/orders/${id}/confirm`, { method: 'POST', identity: identity() });
    ui.orderNotice = `订单 #${id} 已模拟成交，没有发生扣款。`;
  } catch (err) {
    if (!sessionChanged(err)) ui.orderNotice = message(err);
  } finally {
    $('order-info').textContent = ui.orderNotice;
    await Promise.all([refresh('products'), refresh('orders')]);
    busy(false);
  }
}
function roundFields(form) {
  const fields = new FormData(form);
  return Object.fromEntries(['delay_minutes', 'duration_minutes', 'stock'].map((key) => [key, Number(fields.get(key))]));
}
function merchantLists(products, orders) {
  $('merchant-products').replaceChildren(...products.map((p) => {
    const card = element('article', 'merchant-entry');
    const title = element('h3', '', p.name);
    const details = element('p', 'small muted', `${price.format(p.price_cents / 100)} · ${p.campaign_only ? '可抢' : '可购'} ${p.available} · 预占 ${p.reserved} · 已售 ${p.sold}`);
    const window = p.campaign ? ` · ${new Date(p.campaign.ends_at).toLocaleString('zh-CN')} 结束` : '';
    const time = element('p', 'small muted', p.campaign_only ? eventLabel(p) + window : p.listed ? '在售 · 普通商品' : '已下架 · 可改价、补货');
    card.append(title, details, time);
    if (p.campaign_only) {
      const action = element('button', 'secondary', '开启下一场');
      action.type = 'button';
      action.addEventListener('click', () => {
        const form = $('round-form');
        form.reset(); form.dataset.sku = p.sku_id;
        $('round-product').textContent = p.name;
        $('round-feedback').textContent = '';
        $('round-dialog').showModal();
      });
      card.append(action);
    } else {
      const action = element('button', 'secondary', '补库存');
      action.type = 'button';
      action.addEventListener('click', () => openRestock(p));
      const editPrice = element('button', 'secondary', '修改价格');
      editPrice.type = 'button';
      editPrice.addEventListener('click', () => openPrice(p));
      const actions = element('div', 'actions');
      const listing = element('button', 'secondary', p.listed ? '下架商品' : '重新上架');
      listing.type = 'button';
      listing.addEventListener('click', () => openListing(p));
      actions.append(action, editPrice, listing);
      card.append(actions);
    }
    return card;
  }));
  if (!products.length) $('merchant-products').append(element('p', 'muted', '还没有商品，请先上架。'));
  $('merchant-orders').replaceChildren(...orders.map((o) => {
    const card = element('article', 'order-card');
    const detail = element('div');
    detail.append(element('h3', '', o.name), element('p', 'small muted', `#${o.id} · ${new Date(o.created_at).toLocaleString('zh-CN')} · ${price.format(o.price_cents / 100)}`));
    card.append(detail, element('span', 'tag', statusNames[o.status] || o.status));
    return card;
  }));
  if (!orders.length) $('merchant-orders').append(element('p', 'muted', '当前没有店铺秒杀订单。'));
}
const merchantCheckoutStates = { pending_shipment: '待发货', shipped: '已发货', received: '已签收', cancelled: '已取消' };
const merchantCheckoutPage = { before: null, revision: 0 };
function resetMerchantCheckout() {
  merchantCheckoutPage.revision++;
  merchantCheckoutPage.before = null;
  $('merchant-checkout-status').value = '';
  $('merchant-checkout-orders').replaceChildren();
  $('merchant-checkout-info').textContent = '';
  $('merchant-checkout-more').hidden = true;
  $('merchant-checkout-panel').hidden = true;
}
function merchantCheckoutList(orders, append) {
  const list = $('merchant-checkout-orders');
  const cards = orders.map((o) => {
    const card = element('article', 'merchant-entry');
    const heading = element('div', 'order-card');
    heading.append(element('h3', '', `订单 #${o.order_id}`), element('span', 'tag', merchantCheckoutStates[o.status] ?? '状态未知'));
    const items = element('ul', 'shop-order-lines');
    items.append(...o.items.map((i) => element('li', 'small', `${i.name} × ${i.quantity} · 单价 ${price.format(i.unit_price_cents / 100)}`)));
    card.append(heading, element('p', 'small muted', new Date(o.created_at).toLocaleString('zh-CN')), items,
      element('strong', '', `本店小计 ${price.format(o.shop_cents / 100)}`));
    return card;
  });
  if (append) list.append(...cards); else list.replaceChildren(...cards);
}
async function loadMerchantCheckouts({ append = false } = {}) {
  if (!onMerchant() || !merchant() || !ui.checkoutEnabled || (append && !merchantCheckoutPage.before)) return;
  const owner = scope(), revision = ++merchantCheckoutPage.revision;
  const current = () => onMerchant() && owner === scope() && revision === merchantCheckoutPage.revision;
  const filter = $('merchant-checkout-status').value;
  const query = new URLSearchParams({ limit: '6' });
  const more = $('merchant-checkout-more'), feedback = $('merchant-checkout-info');
  if (filter) query.set('status', filter);
  if (append) {
    query.set('before', merchantCheckoutPage.before);
  } else {
    merchantCheckoutPage.before = null;
    more.hidden = true;
    $('merchant-checkout-orders').replaceChildren();
  }
  more.disabled = true;
  feedback.textContent = '正在读取店铺订单…';
  try {
    const { data, headers } = await api(`/merchant/checkout-orders?${query}`, { identity: identity() });
    if (!current()) return;
    merchantCheckoutList(data, append);
    merchantCheckoutPage.before = headers.get('X-Checkout-Next-Before');
    const count = $('merchant-checkout-orders').childElementCount;
    feedback.textContent = count === 0 ? '没有符合条件的订单。' :
      `已显示 ${count} 笔${merchantCheckoutPage.before ? '' : '，没有更多订单'}。`;
  } catch (err) {
    if (current() && !sessionChanged(err)) feedback.textContent = message(err);
  } finally {
    if (current()) {
      more.hidden = !merchantCheckoutPage.before;
      more.disabled = false;
    }
  }
}
$('merchant-checkout-status').addEventListener('change', () => loadMerchantCheckouts());
$('merchant-checkout-refresh').addEventListener('click', () => loadMerchantCheckouts());
$('merchant-checkout-more').addEventListener('click', () => loadMerchantCheckouts({ append: true }));
async function renderMerchant() {
  const revision = ++ui.merchantRevision;
  const info = $('merchant-info');
  if (!merchant()) {
    $('merchant-profile').hidden = true;
    $('merchant-workspace').hidden = true;
    info.textContent = !ui.mode ? '' : '请登录商户账号访问工作台。';
    return;
  }
  $('merchant-store').textContent = ui.account.store_name;
  $('merchant-name').textContent = `商户账号：${ui.account.username}`;
  $('merchant-profile').hidden = false;
  info.textContent = '正在刷新店铺数据…';
  const current = () => revision === ui.merchantRevision && onMerchant();
  try {
    const options = { identity: identity() };
    const [products, orders] = await Promise.all([api('/merchant/products', options),
      api('/merchant/orders', options), loadMerchantCheckouts()]);
    if (!current()) return;
    merchantLists(products.data, orders.data);
    $('merchant-checkout-panel').hidden = !ui.checkoutEnabled;
    $('merchant-workspace').hidden = false;
    info.textContent = '';
  } catch (err) {
    if (current() && !sessionChanged(err)) info.textContent = message(err);
  }
}
async function merchantWrite(form, path, body, feedback, success) {
  if (!merchant() || form.dataset.saving) return;
  const active = scope();
  const button = form.querySelector('button[type="submit"]');
  form.dataset.saving = '1';
  button.disabled = true;
  feedback.textContent = '正在提交…';
  try {
    await api(path, { method: 'POST', body, identity: identity() });
    if (scope() !== active) return;
    form.reset();
    if (form.id === 'publish-form') syncPublishFields();
    if ($('round-dialog').open) $('round-dialog').close();
    $('merchant-feedback').textContent = success;
    if (onMerchant()) renderMerchant();
    refresh('products');
  } catch (err) {
    if (scope() === active && !sessionChanged(err)) feedback.textContent = message(err);
  } finally {
    delete form.dataset.saving;
    button.disabled = false;
  }
}
function syncPublishFields() {
  const regular = $('publish-form').elements.sale_type.value === 'regular';
  const fields = $('publish-round-fields');
  fields.hidden = regular;
  for (const input of fields.querySelectorAll('input')) input.disabled = regular;
}
$('publish-form').elements.sale_type.addEventListener('change', syncPublishFields);
$('merchant-refresh').addEventListener('click', renderMerchant);
$('publish-form').addEventListener('submit', (event) => {
  event.preventDefault();
  const form = event.currentTarget;
  const fields = new FormData(form);
  const saleType = fields.get('sale_type');
  const stock = saleType === 'regular' ? { stock: Number(fields.get('stock')) } : roundFields(form);
  const body = { ...stock, sale_type: saleType, name: fields.get('name'), category: fields.get('category'),
    description: fields.get('description'), price_cents: yuanToCents(fields.get('price')) };
  merchantWrite(form, '/merchant/products', body, $('merchant-feedback'), saleType === 'regular'
    ? '普通商品已上架，买家可加入购物车。' : '商品已上架，首场秒杀已创建。');
});
$('round-form').addEventListener('submit', (event) => {
  event.preventDefault();
  const form = event.currentTarget;
  merchantWrite(form, `/merchant/products/${encodeURIComponent(form.dataset.sku)}/campaigns`, roundFields(form), $('round-feedback'), '已开启新场次。');
});
function openListing(p) {
  const form = $('listing-form');
  if (!merchant() || form.dataset.saving) return;
  const listed = !p.listed;
  const action = listed ? '重新上架' : '下架';
  form.dataset.sku = p.sku_id;
  form.dataset.listed = String(listed);
  $('listing-title').textContent = `${action}商品`;
  $('listing-product').textContent = p.name;
  $('listing-copy').textContent = listed ? '买家可以再次查看并按当前价格和库存购买。' : '商品将从公开货架移除，旧购物车也无法购买；已成交订单不受影响。';
  $('listing-confirm').textContent = `确认${action}`;
  $('listing-dialog').showModal();
}
$('listing-confirm').addEventListener('click', async () => {
  const form = $('listing-form'), dialog = $('listing-dialog'), button = $('listing-confirm');
  if (!merchant() || !dialog.open || form.dataset.saving || !form.dataset.sku) return;
  const active = scope(), sku = form.dataset.sku, listed = form.dataset.listed === 'true';
  const feedback = $('merchant-feedback');
  form.dataset.saving = '1';
  button.disabled = true;
  dialog.close();
  feedback.textContent = '正在更新销售状态…';
  try {
    await api(`/merchant/products/${encodeURIComponent(sku)}/listing`, { method: 'PUT', body: { listed }, identity: identity() });
    if (scope() === active) feedback.textContent = listed ? '商品已重新上架。' : '商品已下架，历史订单不受影响。';
  } catch (err) {
    if (scope() !== active || sessionChanged(err)) return;
    feedback.textContent = !err.status || err.status >= 500 ? '销售状态更新结果未知。请核对工作台，不会自动重试。' : message(err);
  } finally {
    if (scope() === active) {
      await Promise.all([onMerchant() ? renderMerchant() : null, refresh('products')]);
    }
    delete form.dataset.saving;
    button.disabled = false;
  }
});
function yuanToCents(value) {
  const [yuan, fraction = ''] = String(value).split('.');
  return Number(yuan) * 100 + Number(fraction.padEnd(2, '0'));
}
function openPrice(product) {
  const form = $('price-form');
  if (!merchant() || form.dataset.saving) return;
  form.dataset.sku = product.sku_id;
  form.dataset.expected = product.price_cents;
  form.elements.price.value = (product.price_cents / 100).toFixed(2);
  form.elements.price.setCustomValidity('');
  $('price-product').textContent = `${product.name} · 当前售价 ${price.format(product.price_cents / 100)}`;
  $('price-dialog').showModal();
}
$('price-form').addEventListener('submit', async (event) => {
  event.preventDefault();
  const form = event.currentTarget;
  if (!merchant() || form.dataset.saving || !form.dataset.sku) return;
  const owner = scope();
  const input = form.elements.price, button = form.querySelector('[type="submit"]');
  const body = { expected_price_cents: Number(form.dataset.expected), price_cents: yuanToCents(input.value) };
  if (body.price_cents < 1) { input.setCustomValidity('售价至少为 0.01 元。'); input.reportValidity(); return; }
  form.dataset.saving = '1';
  input.readOnly = button.disabled = true;
  button.textContent = '正在保存…';
  const feedback = $('merchant-feedback');
  try {
    const { data } = await api(`/merchant/products/${encodeURIComponent(form.dataset.sku)}/price`, {
      method: 'PUT', body, identity: identity(),
    });
    if (scope() !== owner) return;
    feedback.textContent = `已保存新售价 ${price.format(data.price_cents / 100)}。`;
  } catch (err) {
    if (scope() !== owner || sessionChanged(err)) return;
    feedback.textContent = err.code === 'price_changed' ? '售价已变动。请核对工作台当前价格，再重新编辑。'
      : !err.status || err.status >= 500 ? '改价结果尚未确认。请先刷新工作台核对当前售价，不要直接重试旧价格。' : message(err);
  } finally {
    delete form.dataset.saving;
    input.readOnly = button.disabled = false;
    button.textContent = '保存新价格';
    if (scope() === owner) {
      $('price-dialog').close();
      if (onMerchant()) renderMerchant();
      refresh('products');
    }
  }
});
$('price-form').elements.price.addEventListener('input', (event) => event.currentTarget.setCustomValidity(''));
const restocks = new Map();
const restockSlot = (sku) => `flashsale:restock:v1:${scope()}:${sku}`;
function pendingRestock(slot) {
  if (restocks.has(slot)) return restocks.get(slot);
  try {
    const attempt = JSON.parse(sessionStorage.getItem(slot));
    if (attempt && typeof attempt.key === 'string' && Number.isInteger(attempt.quantity) &&
        attempt.quantity >= 1 && attempt.quantity <= 1000) return attempt;
  } catch { /* optional storage */ }
  return null;
}
function saveRestock(slot, attempt) {
  if (attempt) restocks.set(slot, attempt);
  else restocks.delete(slot);
  try {
    if (attempt) sessionStorage.setItem(slot, JSON.stringify(attempt));
    else sessionStorage.removeItem(slot);
  } catch { /* in-memory retry still works */ }
}
function openRestock(product) {
  const form = $('restock-form');
  if (!merchant() || form.dataset.saving) return;
  const attempt = pendingRestock(restockSlot(product.sku_id));
  form.reset();
  form.dataset.sku = product.sku_id;
  form.elements.quantity.readOnly = Boolean(attempt);
  if (attempt) form.elements.quantity.value = attempt.quantity;
  $('restock-product').textContent = `${product.name} · 当前可购 ${product.available} 件`;
  $('restock-feedback').textContent = attempt ? '上次补货尚未确认，请重试原请求，不会重复入库。' : '';
  form.querySelector('[type="submit"]').textContent = attempt ? '重试本次补货' : '确认补货';
  $('restock-dialog').showModal();
}
$('restock-form').addEventListener('submit', async (event) => {
  event.preventDefault();
  const form = event.currentTarget;
  if (!merchant() || form.dataset.saving || !form.dataset.sku) return;
  const owner = scope(), sku = form.dataset.sku, slot = restockSlot(sku);
  const input = form.elements.quantity, button = form.querySelector('[type="submit"]'), feedback = $('restock-feedback');
  const attempt = pendingRestock(slot) ?? { key: crypto.randomUUID(), quantity: Number(input.value) };
  saveRestock(slot, attempt);
  form.dataset.saving = '1';
  input.readOnly = button.disabled = true;
  feedback.textContent = '正在提交…';
  try {
    const { data, status } = await api(`/merchant/products/${encodeURIComponent(sku)}/restocks`, {
      method: 'POST', body: { quantity: attempt.quantity }, key: attempt.key, identity: identity(),
    });
    saveRestock(slot, null);
    if (scope() !== owner) return;
    $('restock-dialog').close();
    $('merchant-feedback').textContent = status === 201 ? `已补货 ${data.quantity} 件。` : `已确认原补货 ${data.quantity} 件，未重复入库。`;
    if (onMerchant()) renderMerchant();
    refresh('products');
  } catch (err) {
    if (scope() !== owner || sessionChanged(err)) return;
    if (['invalid_request', 'invalid_idempotency_key', 'merchant_product_not_found', 'merchant_flash_sale_product', 'idempotency_conflict'].includes(err.code)) {
      saveRestock(slot, null);
      input.readOnly = false;
      button.textContent = '确认补货';
      if (err.code === 'idempotency_conflict') {
        $('restock-dialog').close();
        $('merchant-feedback').textContent = '请求标识冲突；请核对刷新后的库存再补货。';
        if (onMerchant()) renderMerchant();
      } else {
        feedback.textContent = message(err);
      }
    } else {
      button.textContent = '重试本次补货';
      feedback.textContent = `${message(err)} 请重试同一笔补货。`;
    }
  } finally {
    delete form.dataset.saving;
    button.disabled = false;
  }
});
const carts = new Map();
function cartState() {
  const slot = `flashsale:cart:v1:${scope()}`;
  if (!carts.has(slot)) {
    let saved;
    try { saved = JSON.parse(sessionStorage.getItem(slot)); } catch { /* optional storage */ }
    carts.set(slot, saved && Array.isArray(saved.lines) ? saved : { lines: [], attempt: null });
  }
  return carts.get(slot);
}
function saveCart(cart) {
  try { sessionStorage.setItem(`flashsale:cart:v1:${scope()}`, JSON.stringify(cart)); } catch { /* tab memory fallback */ }
}
function addToCart() {
  const p = selected();
  if (!canCart() || !p || p.campaign_only || !p.available || ui.busy) return;
  const cart = cartState();
  const found = cart.lines.find((line) => line.sku_id === p.sku_id);
  const feedback = $('detail-info');
  if (cart.attempt) { feedback.textContent = '请先去购物车重试上一次结算。'; $('open-cart').hidden = false; return; }
  if ((found && found.quantity >= 10) || (!found && cart.lines.length >= 20)) {
    feedback.textContent = '每种普通商品最多 10 件，单笔最多 20 种。'; return;
  }
  if (found) { found.quantity++; found.name = p.name; }
  else cart.lines.push({ sku_id: p.sku_id, quantity: 1, name: p.name });
  saveCart(cart);
  feedback.textContent = `已加入购物车（${found?.quantity || 1} 件）。`;
  $('open-cart').hidden = false;
  renderCart();
}
function renderCart() {
  if (!canCart()) return;
  const cart = cartState();
  $('cart-count').textContent = cart.lines.reduce((count, line) => count + line.quantity, 0);
  if (!onCart()) return;
  const products = cart.lines.map((line) => ui.products.find((p) => p.sku_id === line.sku_id));
  const signature = JSON.stringify([scope(), cart, products, ui.busy, ui.productsLoaded]);
  if (ui.rendering.cart === signature) return;
  ui.rendering.cart = signature;
  const focused = document.activeElement?.dataset.cartControl;
  const { groups, total, available } = buildCartGroups(cart.lines, products, cart.attempt?.body.items);
  const allowed = ui.productsLoaded && available;
  function cartRow({ line, product: p, cents }) {
    const row = element('article', 'order-card');
    const details = element('div');
    const name = p?.name || line.name || line.sku_id;
    details.append(element('h3', '', name));
    const state = p && !p.campaign_only ? `当前可购 ${p.available} 件` : ui.productsLoaded ? '当前不可购' : '正在读取商品…';
    details.append(element('p', 'small muted', `${cents ? price.format(cents / 100) + ' / 件 · ' : ''}${state}`));
    const controls = element('div', 'order-actions cart-controls');
    const quantity = element('select');
    quantity.dataset.cartControl = `quantity:${line.sku_id}`;
    quantity.setAttribute('aria-label', `${name}数量`);
    for (let n = 1; n <= 10; n++) { const choice = element('option', '', String(n)); choice.value = n; quantity.append(choice); }
    quantity.value = line.quantity;
    quantity.disabled = !p || Boolean(cart.attempt) || ui.busy;
    quantity.addEventListener('change', () => { line.quantity = Number(quantity.value); saveCart(cart); renderCart(); });
    const remove = element('button', 'secondary', '移除');
    remove.type = 'button';
    remove.dataset.cartControl = `remove:${line.sku_id}`;
    remove.setAttribute('aria-label', `移除${name}`);
    remove.disabled = Boolean(cart.attempt) || ui.busy;
    remove.addEventListener('click', () => { cart.lines = cart.lines.filter((item) => item !== line); saveCart(cart); renderCart(); });
    controls.append(quantity, remove);
    row.append(details, controls);
    return row;
  }
  const stores = groups.map(({ key, name, rows, subtotal, allPriced }) => {
    const group = element('section', 'cart-store');
    const heading = element('header', 'cart-store-heading');
    const amount = allPriced ? price.format(subtotal / 100) : '—';
    const title = element('h2');
    const href = storeHref(key);
    if (href) {
      const link = element('a', 'store-link', name);
      link.href = href;
      link.dataset.cartControl = `store:${key}`;
      title.append(link);
    } else title.textContent = name;
    heading.append(title, element('span', 'small muted', `店铺小计 ${amount}`));
    const items = element('div', 'cart-store-rows');
    items.append(...rows.map(cartRow));
    group.append(heading, items);
    return group;
  });
  $('cart-list').replaceChildren(...(stores.length ? stores : [element('p', 'muted', '购物车是空的，去商城看看普通商品吧。')]));
  if (focused) [...$('cart-list').querySelectorAll('[data-cart-control]')].find((el) => el.dataset.cartControl === focused)?.focus({ preventScroll: true });
  $('cart-total').textContent = groups.length && groups.every((group) => group.allPriced) ? price.format(total / 100) : '—';
  $('checkout-submit').textContent = ui.busy ? '提交中…' : cart.attempt ? '重试上次结算' : '提交模拟订单';
  $('checkout-submit').disabled = ui.busy || (!cart.attempt && !allowed);
  if (cart.attempt && !ui.busy && !$('cart-info').textContent) $('cart-info').textContent = '上一次提交结果未确认，请用原请求重试。';
}
async function checkout() {
  if (!onCart() || $('checkout-submit').disabled) return;
  const cart = cartState();
  const activeScope = scope();
  if (!cart.attempt) {
    const products = cart.lines.map((line) => ui.products.find((p) => p.sku_id === line.sku_id));
    if (products.some((p, i) => !p || p.campaign_only || p.available < cart.lines[i].quantity)) return;
    cart.attempt = { key: crypto.randomUUID(), body: { items: cart.lines.map(({ sku_id, quantity }, i) => ({ sku_id, quantity, expected_price_cents: products[i].price_cents })) } };
    saveCart(cart);
  }
  busy(true);
  $('cart-info').textContent = '';
  renderCart();
  try {
    const { data } = await api('/checkout/orders', { method: 'POST', key: cart.attempt.key, body: cart.attempt.body, identity: ui.scope });
    if (activeScope !== scope()) return;
    cart.lines = []; cart.attempt = null; saveCart(cart);
    accountNotice(`普通订单 #${data.id} 已成交（模拟），未扣款。`);
    resetCheckoutHistory();
    if (onOrders()) await refreshCheckouts(); else location.hash = 'orders';
    await refresh('products');
  } catch (err) {
    if (activeScope !== scope() || sessionChanged(err)) return;
    // Only a definitive business rejection allows editing; transport/5xx can hide a commit.
    if (['price_changed', 'stock_unavailable', 'checkout_sku_unavailable', 'invalid_request', 'idempotency_conflict'].includes(err.code)) {
      cart.attempt = null; saveCart(cart);
      await refresh('products');
    }
    $('cart-info').textContent = message(err) + (cart.attempt ? ' 请用原请求重试。' : '');
  } finally {
    busy(false);
    renderCart();
  }
}
const checkoutStatuses = {
  pending_shipment: ['待发货', '发货前可取消；演示订单约 15 秒后自动发货。'],
  shipped: ['待收货', '演示商品已发货，可确认收货。'],
  received: ['已完成', '已确认收货。'],
  cancelled: ['已取消', '订单已取消，商品库存已回补。'],
};
let renderedCheckouts = '';
let checkoutCursors = [''];
let nextCheckoutCursor = '';
function showCheckoutPage() {
  ui.revisions.checkout = (ui.revisions.checkout || 0) + 1;
  renderedCheckouts = '';
  nextCheckoutCursor = '';
  $('checkout-order-list').replaceChildren();
  $('checkout-order-info').textContent = '';
  $('checkout-feedback').textContent = '';
  $('checkout-page').textContent = `第 ${checkoutCursors.length} 页`;
  $('checkout-newer').disabled = checkoutCursors.length === 1;
  $('checkout-older').disabled = true;
}
function resetCheckoutHistory() {
  $('checkout-status').value = '';
  checkoutCursors = [''];
  showCheckoutPage();
}
$('checkout-status').addEventListener('change', () => {
  checkoutCursors = [''];
  showCheckoutPage();
  refreshCheckouts();
});
$('checkout-newer').addEventListener('click', () => {
  if (checkoutCursors.length < 2) return;
  checkoutCursors.pop();
  showCheckoutPage();
  refreshCheckouts();
});
$('checkout-older').addEventListener('click', () => {
  if (!nextCheckoutCursor) return;
  checkoutCursors.push(nextCheckoutCursor);
  showCheckoutPage();
  refreshCheckouts();
});
let pendingCheckoutCancellation;
function openCheckoutCancellation(id, button) {
  if (!onOrders() || !canCart() || ui.busy) return;
  pendingCheckoutCancellation = { id, button, owner: scope() };
  $('checkout-cancel-copy').textContent = `确定取消普通订单 #${id}？取消成功后商品将恢复可售，不会自动加回购物车。`;
  $('checkout-cancel-dialog').showModal();
}
$('checkout-cancel-confirm').addEventListener('click', () => {
  const action = pendingCheckoutCancellation;
  const dialog = $('checkout-cancel-dialog');
  if (!dialog.open || !action || action.owner !== scope()) return;
  dialog.close();
  changeCheckout(action.id, action.button, 'cancel');
});
async function changeCheckout(id, button, action) {
  if (!onOrders() || !canCart() || ui.busy) return;
  const activeScope = scope();
  const feedback = $('checkout-feedback');
  busy(true);
  button.disabled = true;
  feedback.textContent = '';
  try {
    await api(`/checkout/orders/${encodeURIComponent(id)}/${action}`, { method: 'POST', identity: ui.scope });
    if (activeScope !== scope()) return;
    feedback.textContent = `普通订单 #${id} ${action === 'cancel' ? '已取消，库存已回补。' : '已确认收货。'}`;
    await refreshCheckouts();
    if (action === 'cancel' && activeScope === scope()) await refresh('products');
  } catch (err) {
    if (activeScope === scope() && !sessionChanged(err)) {
      feedback.textContent = message(err);
      await refreshCheckouts();
    }
  } finally {
    button.disabled = false;
    busy(false);
  }
}
let checkoutDetailRevision = 0;
function clearCheckoutDetail() {
  checkoutDetailRevision++;
  const dialog = $('checkout-detail-dialog');
  if (dialog.open) dialog.close();
  delete dialog.dataset.id;
  for (const id of ['checkout-detail-title', 'checkout-detail-status', 'checkout-detail-events', 'checkout-detail-items', 'checkout-detail-total']) {
    $(id).replaceChildren();
  }
  $('checkout-detail-body').hidden = true;
}
function openCheckoutDetail(id) {
  if (!onOrders() || !canCart()) return;
  const dialog = $('checkout-detail-dialog');
  dialog.dataset.id = id;
  $('checkout-detail-title').textContent = `普通订单 #${id}`;
  dialog.showModal();
  refreshCheckoutDetail();
}
async function refreshCheckoutDetail() {
  const dialog = $('checkout-detail-dialog');
  if (!dialog.open || !onOrders() || !canCart()) return;
  const id = dialog.dataset.id, owner = scope(), revision = ++checkoutDetailRevision;
  const current = () => dialog.open && onOrders() && owner === scope() && revision === checkoutDetailRevision;
  const feedback = $('checkout-detail-feedback'), reload = $('checkout-detail-refresh');
  $('checkout-detail-body').hidden = true;
  reload.disabled = true;
  feedback.textContent = '正在读取订单详情…';
  try {
    const { data: o } = await api(`/checkout/orders/${encodeURIComponent(id)}`, { identity: identity() });
    if (!current()) return;
    $('checkout-detail-status').textContent = checkoutStatuses[o.status]?.[0] ?? '状态未知';
    const times = [['下单', o.created_at], ['发货', o.shipped_at], ['签收', o.received_at], ['取消', o.cancelled_at]];
    $('checkout-detail-events').replaceChildren(...times.filter(([, at]) => at).map(([label, at]) => {
      const entry = element('li');
      const time = element('time', '', new Date(at).toLocaleString('zh-CN'));
      time.dateTime = at;
      entry.append(element('strong', '', label), time);
      return entry;
    }));
    $('checkout-detail-items').replaceChildren(...o.items.map((i) => {
      const entry = element('li');
      entry.append(element('strong', '', i.name), element('span', 'small muted', `${price.format(i.unit_price_cents / 100)} / 件 × ${i.quantity}`),
        element('span', 'small', `商品小计 ${price.format(i.unit_price_cents * i.quantity / 100)}`));
      return entry;
    }));
    $('checkout-detail-total').textContent = price.format(o.total_cents / 100);
    $('checkout-detail-body').hidden = false;
    feedback.textContent = '';
  } catch (err) {
    if (current() && !sessionChanged(err)) feedback.textContent = message(err);
  } finally {
    if (current()) reload.disabled = false;
  }
}
$('checkout-detail-refresh').addEventListener('click', refreshCheckoutDetail);
async function refreshCheckouts({ quiet = false } = {}) {
  if (!canCart() || !onOrders()) return;
  const activeScope = scope();
  const indicator = $('checkout-order-info');
  const revision = (ui.revisions.checkout || 0) + 1;
  ui.revisions.checkout = revision;
  const current = () => activeScope === scope() && revision === ui.revisions.checkout;
  if (!quiet && !renderedCheckouts) indicator.textContent = '正在读取普通订单…';
  try {
    const query = new URLSearchParams({ limit: '10' });
    const status = $('checkout-status').value;
    const before = checkoutCursors[checkoutCursors.length - 1];
    if (status) query.set('status', status);
    if (before) query.set('before', before);
    const { data, headers } = await api(`/checkout/orders?${query}`, { identity: ui.scope });
    if (!current()) return;
    nextCheckoutCursor = headers.get('X-Checkout-Next-Before') ?? '';
    $('checkout-older').disabled = !nextCheckoutCursor;
    const snapshot = JSON.stringify(data);
    if (snapshot !== renderedCheckouts) {
      $('checkout-order-list').replaceChildren(...data.map((o) => {
        const row = element('article', 'order-card');
        const details = element('div');
        const [label, hint] = checkoutStatuses[o.status] ?? ['状态未知', '请稍后重试。'];
        details.append(element('p', 'small muted', `普通订单 #${o.id} · ${new Date(o.created_at).toLocaleString('zh-CN')}`));
        details.append(element('h2', '', o.items.map((i) => `${i.name} × ${i.quantity}（${price.format(i.unit_price_cents / 100)}/件）`).join('、')));
        const progressedAt = o.cancelled_at ?? o.received_at ?? o.shipped_at;
        details.append(element('p', 'small muted', progressedAt ? `${hint} ${new Date(progressedAt).toLocaleString('zh-CN')}` : hint));
        const amount = element('div', 'order-actions');
        const inspect = element('button', 'button secondary', '查看详情');
        inspect.type = 'button';
        inspect.setAttribute('aria-label', `查看详情：普通订单 #${o.id}`);
        inspect.addEventListener('click', () => openCheckoutDetail(o.id));
        amount.append(element('span', 'tag', label), element('strong', 'price', price.format(o.total_cents / 100)), inspect);
        if (o.status === 'shipped') {
          const button = element('button', 'button primary', '确认收货');
          button.type = 'button';
          button.setAttribute('aria-label', `确认收货：普通订单 #${o.id}`);
          button.addEventListener('click', () => changeCheckout(o.id, button, 'receive'));
          amount.append(button);
        } else if (o.status === 'pending_shipment') {
          const button = element('button', 'button secondary', '取消订单');
          button.type = 'button';
          button.setAttribute('aria-label', `取消订单：普通订单 #${o.id}`);
          button.addEventListener('click', () => openCheckoutCancellation(o.id, button));
          amount.append(button);
        }
        row.append(details, amount);
        return row;
      }));
      renderedCheckouts = snapshot;
    }
    indicator.textContent = data.length ? '' : status || before ? '当前筛选或分页没有普通订单。' : '还没有普通订单。';
  } catch (err) {
    if (current() && !sessionChanged(err)) indicator.textContent = '读取普通订单失败。 ' + message(err);
  }
}
$('checkout-submit').addEventListener('click', checkout);
$('open-cart').addEventListener('click', () => { $('detail').close(); location.hash = 'cart'; });
function route() {
  if ((merchant() && location.hash === '#orders') || (ui.mode && !ui.accountsEnabled && onMerchant())) {
    history.replaceState(null, '', merchant() ? '#merchant' : '#shop');
  }
  const store = storeFromHash(location.hash);
  const storeChanged = store !== ui.store;
  if (storeChanged) {
    ui.store = store;
    resetSearch();
  }
  const inStore = store !== null;
  $('seller-banner').hidden = !inStore;
  $('home-layout').hidden = $('home-services').hidden = inStore;
  $('catalog-title').textContent = inStore ? '店内商品' : '全部商品';
  $('shop').setAttribute('aria-labelledby', inStore ? 'seller-title' : 'shop-title');
  $('shop').hidden = onOrders() || onMerchant() || onCart();
  $('cart').hidden = !onCart();
  $('orders').hidden = !onOrders();
  $('merchant').hidden = !onMerchant();
  for (const [id, active] of [['nav-shop', !$('shop').hidden && !inStore], ['nav-cart', onCart()], ['nav-orders', onOrders()], ['nav-merchant', onMerchant() && merchant()]]) {
    if (active) $(id).setAttribute('aria-current', 'page'); else $(id).removeAttribute('aria-current');
  }
  if (onOrders()) { refresh('orders'); refreshCheckouts(); window.scrollTo(0, 0); }
  else if ($('checkout-detail-dialog').open) clearCheckoutDetail();
  if (onCart()) { renderCart(); window.scrollTo(0, 0); }
  if (onMerchant()) { renderMerchant(); window.scrollTo(0, 0); }
  else merchantCheckoutPage.revision++;
  if (storeChanged && !$('shop').hidden && location.hash !== '#catalog') {
    $(inStore ? 'seller-title' : 'shop-title').focus({ preventScroll: true });
    window.scrollTo(0, 0);
  }
  if (location.hash === '#catalog') $('catalog').scrollIntoView();
}
const restored = local.get('flashsale:buyer');
if (['1001', '1002', '1003'].includes(restored)) $('buyer').value = restored;
$('buyer').addEventListener('change', () => {
  local.set('flashsale:buyer', $('buyer').value);
  clearOrders();
  $('order-info').textContent = '正在读取订单…';
  if (onOrders()) refresh('orders');
});
function resetSearch() {
  ui.category = ''; ui.query = ''; $('search-input').value = '';
  selectFilter('all');
}
$('catalog-search').addEventListener('submit', (event) => {
  event.preventDefault();
  ui.query = $('search-input').value.trim(); ui.category = ''; ui.filter = 'all';
  if ($('shop').hidden) { history.pushState(null, '', '#shop'); route(); }
  renderProducts();
  $('catalog').scrollIntoView();
});
$('reset-search').addEventListener('click', () => { resetSearch(); $('search-input').focus(); });
for (const filter of document.querySelectorAll('[data-filter]')) {
  filter.addEventListener('click', () => selectFilter(filter.dataset.filter));
}
$('feature-open').addEventListener('click', (event) => openProduct(event.currentTarget.dataset.featureSku));
$('purchase').addEventListener('click', () => selected()?.campaign_only === false ? addToCart() : purchase());
$('detail-store').addEventListener('click', (event) => {
  if (ui.busy) { event.preventDefault(); return; }
  $('detail').close();
});
$('open-orders').addEventListener('click', () => { $('detail').close(); location.hash = 'orders'; });
window.addEventListener('hashchange', route);
function clearOrders() {
  ui.revisions.orders = (ui.revisions.orders || 0) + 1;
  ui.orders = [];
  ui.orderNotice = '';
  $('order-info').textContent = '';
  renderOrders();
}
function updateAccount() {
  const signedIn = Boolean(ui.account);
  $('demo-mode').textContent = isLocal() ? '本地演示' : '商城演示';
  $('local-account').hidden = !isLocal();
  $('store-account').hidden = !ui.mode || isLocal();
  $('account-label').textContent = signedIn ? `${merchant() ? '商户' : '买家'} · ${ui.account.username}` : '访客身份';
  $('auth-open').hidden = !ui.accountsEnabled || signedIn;
  $('auth-logout').hidden = !signedIn;
  $('nav-orders').hidden = merchant();
  $('nav-cart').hidden = !canCart();
  $('checkout-history').hidden = !canCart();
  renderCart();
  $('hero-orders').hidden = merchant();
  $('nav-merchant').hidden = !merchant();
}
function accountNotice(text) {
  $('account-notice').textContent = text;
  $('account-notice').hidden = !text;
}
function sessionChanged(err) {
  if (isLocal() || !['account_scope_changed', 'account_session_required', 'visitor_session_required'].includes(err.code)) return false;
  accountNotice(message(err));
  initializeSession();
  return true;
}
async function initializeSession({ landing = false } = {}) {
  if (ui.initializing) return;
  ui.initializing = true;
  ui.mode = null; ui.scope = null; ui.account = null;
  ui.merchantRevision++;
  $('merchant-profile').hidden = true;
  $('merchant-workspace').hidden = true;
  $('merchant-products').replaceChildren();
  $('merchant-orders').replaceChildren();
  resetMerchantCheckout();
  $('merchant-feedback').textContent = '';
  $('publish-form').reset();
  syncPublishFields();
  if ($('round-dialog').open) $('round-dialog').close();
  if ($('restock-dialog').open) $('restock-dialog').close();
  if ($('price-dialog').open) $('price-dialog').close();
  if ($('listing-dialog').open) $('listing-dialog').close();
  $('merchant-info').textContent = '';
  if ($('detail').open) $('detail').close();
  if ($('checkout-cancel-dialog').open) $('checkout-cancel-dialog').close();
  pendingCheckoutCancellation = null;
  clearCheckoutDetail();
  resetCheckoutHistory();
  $('cart-info').textContent = '';
  clearOrders(); updateAccount();
  $('session-retry').hidden = true;
  $('session-notice').hidden = false;
  $('session-notice').textContent = '正在初始化商城身份…';
  try {
    const { data, checkoutEnabled } = await api('/session', { method: 'POST' });
    if (!(data.mode === 'local' || (data.mode === 'visitor' && data.scope) ||
      (['user', 'merchant'].includes(data.mode) && data.scope && data.account?.role === data.mode))) throw new Error('invalid session response');
    ui.mode = data.mode;
    ui.scope = data.scope;
    ui.account = data.account;
    ui.accountsEnabled = data.accounts_enabled === true;
    ui.checkoutEnabled = checkoutEnabled;
    updateAccount();
    renderProducts();
    $('session-notice').hidden = true;
    if (landing) history.replaceState(null, '', merchant() ? '#merchant' : '#shop');
    route();
  } catch (err) {
    $('session-notice').textContent = message(err);
    $('session-retry').hidden = false;
  } finally {
    ui.initializing = false;
  }
}
const authModes = { login: '登录', user: '注册用户', merchant: '注册商户' };
let authMode = 'login';
let authBusy = false;
function setAuth(mode) {
  authMode = mode;
  for (const option of document.querySelectorAll('[data-auth]')) option.setAttribute('aria-pressed', String(option.dataset.auth === mode));
  $('auth-title').textContent = authModes[mode];
  $('auth-submit').textContent = authModes[mode];
  $('auth-password').value = '';
  $('auth-password').autocomplete = mode === 'login' ? 'current-password' : 'new-password';
  $('auth-password').setCustomValidity('');
  $('store-field').hidden = mode !== 'merchant';
  $('auth-store').disabled = mode !== 'merchant';
  $('auth-store').required = mode === 'merchant';
  $('auth-store').setCustomValidity('');
  $('auth-feedback').textContent = '';
}
function lockAuth(value) {
  authBusy = value;
  for (const button of document.querySelectorAll('[data-auth], #auth-submit, #auth-close')) button.disabled = value;
}
$('auth-open').addEventListener('click', () => {
  accountNotice('');
  $('auth-form').reset();
  setAuth('login');
  $('auth-dialog').showModal();
  $('auth-username').focus();
});
for (const option of document.querySelectorAll('[data-auth]')) option.addEventListener('click', () => setAuth(option.dataset.auth));
for (const id of ['auth-password', 'auth-store']) $(id).addEventListener('input', () => $(id).setCustomValidity(''));
$('auth-dialog').addEventListener('cancel', (event) => { if (authBusy) event.preventDefault(); });
$('auth-dialog').addEventListener('close', () => { $('auth-password').value = ''; });
$('auth-form').addEventListener('submit', async (event) => {
  event.preventDefault();
  if (authBusy || ui.busy) return;
  const password = $('auth-password').value;
  const storeName = $('auth-store').value.trim();
  const passwordLength = [...password].length;
  if (passwordLength < 15 || passwordLength > 128 || !password.trim()) {
    $('auth-password').setCustomValidity('请输入 15–128 个字符且不全为空白的密码。');
    $('auth-password').reportValidity();
    return;
  }
  if (authMode === 'merchant' && ([...storeName].length < 2 || [...storeName].length > 40)) {
    $('auth-store').setCustomValidity('请输入 2–40 个字符的店铺名称。');
    $('auth-store').reportValidity();
    return;
  }
  const username = $('auth-username').value;
  const body = { username, password };
  if (authMode === 'merchant') body.store_name = storeName;
  lockAuth(true);
  $('auth-feedback').textContent = '正在提交…';
  try {
    if (authMode !== 'login') {
      await api(`/auth/register/${authMode}`, { method: 'POST', body });
      setAuth('login');
      $('auth-feedback').textContent = '注册成功，请输入密码登录。';
      $('auth-password').focus();
    } else {
      await api('/auth/login', { method: 'POST', body });
      $('auth-dialog').close();
      await initializeSession({ landing: true });
      if (ui.account) accountNotice('登录成功。');
    }
  } catch (err) {
    $('auth-feedback').textContent = message(err);
  } finally {
    lockAuth(false);
  }
});
$('auth-logout').addEventListener('click', async () => {
  if (ui.busy || !ui.account) return;
  accountNotice('');
  busy(true);
  try {
    await api('/auth/logout', { method: 'POST', identity: identity() });
    await initializeSession({ landing: true });
    if (ui.mode === 'visitor') accountNotice('已退出登录，当前为访客身份。');
  } catch (err) {
    if (!sessionChanged(err)) accountNotice(message(err));
  } finally {
    busy(false);
  }
});
$('session-retry').addEventListener('click', () => initializeSession());
route(); refresh('products'); initializeSession();
setInterval(tick, 1000);
setInterval(() => {
  if (document.hidden || ui.busy) return;
  refresh('products');
  if (onOrders()) { refresh('orders'); refreshCheckouts({ quiet: true }); }
}, 5000);
