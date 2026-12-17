'use strict';

const $ = (id) => document.getElementById(id);
const ui = { products: [], orders: [], selected: null, busy: false, rendering: {}, revisions: {}, retryAt: 0, filter: 'all', productsLoaded: false, mode: null, scope: null };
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
  const [type, body] = art[sku] || ['', ''];
  target.className = `art ${type}`;
  // SVG markup comes exclusively from the fixed illustrations above.
  target.innerHTML = `<svg viewBox="0 0 260 145" aria-hidden="true">${body}</svg>`;
}
async function api(path, { method = 'GET', body, key } = {}) {
  const headers = { Accept: 'application/json' };
  if (body !== undefined) headers['Content-Type'] = 'application/json';
  if (key) headers['Idempotency-Key'] = key;
  const response = await fetch(path, { method, headers, cache: 'no-store', body: JSON.stringify(body) });
  const data = await response.json().catch(() => null);
  if (!response.ok || !data) {
    throw Object.assign(new Error(errors[data?.error] || '请求未成功，请稍后重试。'), {
      status: response.ok ? 0 : response.status,
      retryAfter: Number(response.headers.get('Retry-After')) || 1,
    });
  }
  return { data, status: response.status };
}
function message(error) { return error.status ? error.message : '暂未收到服务器响应，请检查连接后重试。'; }
const buyer = () => Number($('buyer').value);
const visitor = () => ui.mode === 'visitor';
const scope = () => visitor() ? `visitor:${ui.scope}` : String(buyer());
const onOrders = () => location.hash === '#orders';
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
  for (const [key, label] of [['available', '可抢'], ['reserved', '预占'], ['sold', '成交']]) {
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
  const signature = JSON.stringify([ui.products, phases, ui.filter, ui.productsLoaded]);
  if (ui.rendering.products === signature) return;
  ui.rendering.products = signature;
  const counts = { all: ui.products.length, live: 0, future: 0 };
  for (const stage of phases) {
    if (stage === 'live' || stage === 'future') counts[stage]++;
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
  const focused = document.activeElement?.dataset.sku;
  const visible = ui.products.filter((_, i) => ui.filter === 'all' || phases[i] === ui.filter);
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
    const clock = element('p', 'deal-clock', schedule(p.campaign));
    clock.dataset.clock = p.sku_id;
    const amount = element('div');
    amount.append(element('span', 'small muted', '展示价'), element('p', 'price', price.format(p.price_cents / 100)));
    group.append(amount, clock);
    const ready = stage === 'live' && p.available > 0;
    const see = element('button', ready ? 'primary card-action' : 'secondary card-action', ready ? '去抢购 →' : '查看秒杀详情 →');
    see.dataset.sku = p.sku_id;
    see.setAttribute('aria-label', `查看${p.name}秒杀详情`);
    see.addEventListener('click', () => openProduct(p.sku_id));
    content.append(element('span', 'eyebrow', p.category), element('h3', '', p.name), element('p', 'muted', p.description), group, stockBreakdown(p), see);
    card.append(gallery, content);
    return card;
  }));
  if (ui.productsLoaded && !visible.length) {
    const placeholder = element('div', 'empty-shelf');
    const headline = ui.filter === 'live' ? '现在没有进行中的秒杀' : ui.filter === 'future' ? '暂无即将开抢的商品' : '暂时没有商品';
    placeholder.append(element('h3', '', headline));
    if (ui.filter !== 'all') {
      const back = element('button', 'secondary', '查看全部商品');
      back.addEventListener('click', () => selectFilter('all'));
      placeholder.append(back);
    }
    $('products').append(placeholder);
  }
  if (focused) {
    const next = [...$('products').querySelectorAll('button[data-sku]')].find((el) => el.dataset.sku === focused);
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
  if (!p || !$('detail').open) return;
  $('detail-time').textContent = schedule(p.campaign);
  const stage = phase(p.campaign);
  const retry = p.campaign && loadKey(keySlot(p.campaign));
  const purchase = $('purchase');
  const closed = stage === 'none' || stage === 'ended';
  const unavailable = stage === 'future' || (closed && visitor()) || (stage === 'live' && p.available === 0);
  purchase.textContent = ui.busy ? '处理中…' : retry ? '重试上次抢购' : stage === 'live' ? (p.available === 0 ? '本场售罄' : '立即抢购') : stage === 'future' ? '等待开抢' : visitor() ? '等待新场次' : '开启演示场次';
  purchase.disabled = !ui.mode || ui.busy || Date.now() < ui.retryAt || (!retry && unavailable);
}
function renderDetail() {
  const p = selected();
  if (!p || !$('detail').open) return;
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
  $('detail-tag').textContent = p.category + ' / 秒杀商品';
  $('detail-desc').textContent = p.description;
  $('detail-price').textContent = price.format(p.price_cents / 100);
  $('detail-info').textContent = '';
  $('open-orders').hidden = true;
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
    details.append(element('p', 'small muted', `订单 #${o.id}${visitor() ? '' : ` · 演示买家 ${o.buyer_id}`}`), element('h2', '', items.join('、')));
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
  if (isOrders && !ui.mode) return;
  const indicator = isOrders ? $('order-info') : $('shop-info');
  const current = () => ui.revisions[kind] === revision && (!isOrders || activeScope === scope());
  try {
    const { data } = await api(isOrders ? (visitor() ? '/orders' : `/orders?buyer_id=${buyer()}`) : '/products');
    if (!current()) return;
    ui[kind] = data;
    if (!isOrders) {
      ui.productsLoaded = true;
      indicator.textContent = '';
      renderProducts(); renderDetail(); renderOrders();
    } else {
      renderOrders();
      if (!ui.orderNotice) indicator.textContent = data.length ? '' : (visitor() ? '你还没有订单。' : '当前买家还没有订单。');
    }
  } catch (err) {
    if (current()) indicator.textContent = '读取失败，稍后将自动重试。 ' + message(err);
  }
}
function busy(value) {
  ui.busy = value;
  $('buyer').disabled = value;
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
      if (visitor()) return;
      const now = Date.now();
      await api('/campaigns', { method: 'POST', body: { sku_id: p.sku_id, starts_at: new Date(now - 30000), ends_at: new Date(now + 600000) } });
      feedback.textContent = '演示场次已开启。接下来可以抢购。';
    } else {
      const key = retry || crypto.randomUUID();
      saveKey(slot, key);
      try {
        const { data, status } = await api(`/campaigns/${p.campaign.id}/orders`, { method: 'POST', body: visitor() ? undefined : { buyer_id: buyer() }, key });
        saveKey(slot, null);
        feedback.textContent = status === 201 ? `抢购成功！订单 #${data.id} 已预占，请在确认期限内完成模拟成交。` : `已找回订单 #${data.id}（${statusNames[data.status]}），没有重复扣库存。`;
        $('open-orders').hidden = false;
      } catch (err) {
        if (err.status >= 400 && err.status < 500 && ![401, 429].includes(err.status)) saveKey(slot, null);
        if (err.status === 429) ui.retryAt = Date.now() + err.retryAfter * 1000;
        throw err;
      }
    }
  } catch (err) {
    feedback.textContent = message(err);
  } finally {
    await refresh('products');
    busy(false);
  }
}
async function confirm(id) {
  if (ui.busy) return;
  busy(true);
  try {
    await api(`/orders/${id}/confirm`, { method: 'POST' });
    ui.orderNotice = `订单 #${id} 已模拟成交，没有发生扣款。`;
  } catch (err) {
    ui.orderNotice = message(err);
  } finally {
    $('order-info').textContent = ui.orderNotice;
    await Promise.all([refresh('products'), refresh('orders')]);
    busy(false);
  }
}
function route() {
  $('shop').hidden = onOrders(); $('orders').hidden = !onOrders();
  for (const [id, active] of [['nav-shop', !onOrders()], ['nav-orders', onOrders()]]) {
    if (active) $(id).setAttribute('aria-current', 'page'); else $(id).removeAttribute('aria-current');
  }
  if (onOrders()) { refresh('orders'); window.scrollTo(0, 0); }
  if (location.hash === '#catalog') $('catalog').scrollIntoView();
}
const restored = local.get('flashsale:buyer');
if (['1001', '1002', '1003'].includes(restored)) $('buyer').value = restored;
$('buyer').addEventListener('change', () => {
  local.set('flashsale:buyer', $('buyer').value);
  ui.orders = []; ui.orderNotice = ''; renderOrders();
  $('order-info').textContent = '正在读取订单…';
  if (onOrders()) refresh('orders');
});
for (const filter of document.querySelectorAll('[data-filter]')) {
  filter.addEventListener('click', () => selectFilter(filter.dataset.filter));
}
$('feature-open').addEventListener('click', (event) => openProduct(event.currentTarget.dataset.featureSku));
$('purchase').addEventListener('click', purchase);
$('open-orders').addEventListener('click', () => { $('detail').close(); location.hash = 'orders'; });
window.addEventListener('hashchange', route);
async function initializeSession() {
  $('session-retry').hidden = true;
  $('session-notice').textContent = '正在初始化演示身份…';
  try {
    const { data } = await api('/session', { method: 'POST' });
    if (!(data.mode === 'local' || (data.mode === 'visitor' && data.scope))) throw new Error('invalid session response');
    ui.mode = data.mode;
    ui.scope = data.scope;
    $('demo-mode').textContent = visitor() ? '访客演示' : '本地演示';
    $('local-account').hidden = visitor();
    $('visitor-account').hidden = !visitor();
    $('session-notice').hidden = true;
    route();
  } catch (err) {
    $('session-notice').textContent = message(err);
    $('session-retry').hidden = false;
  }
}
$('session-retry').addEventListener('click', initializeSession);
route(); refresh('products'); initializeSession();
setInterval(tick, 1000);
setInterval(() => {
  if (document.hidden || ui.busy) return;
  refresh('products');
  if (onOrders()) refresh('orders');
}, 5000);
