'use strict';
const el = id => document.getElementById(id);
let accounts = [], configs = [], modelRequest = 0;
function notice(message, error = false) {
  el('notice').textContent = message;
  el('notice').dataset.error = String(error);
  el('notice').hidden = false;
}
async function api(path, method = 'GET', body) {
  const token = localStorage.getItem('access_token');
  const response = await fetch('/api/n9e' + path, {
    method, cache: 'no-store', headers: { ...(token ? { Authorization: 'Bearer ' + token } : {}), 'Content-Type': 'application/json', 'X-Language': 'zh_CN' },
    body: body === undefined ? undefined : JSON.stringify(body)
  });
  if (response.status === 401) { el('login').hidden = false; el('settings').hidden = true; throw new Error('夜莺登录已过期，请重新登录。'); }
  if (response.status === 403) throw new Error('此操作需要夜莺管理员权限。');
  if (!response.ok) throw new Error('请求失败（HTTP ' + response.status + '），请稍后重试。');
  const data = await response.json();
  if (data.err) throw new Error(data.err);
  return data.dat;
}
async function action(button, fn) {
  button.disabled = true;
  try { await fn(); } catch (error) { notice(error.message, true); }
  finally { button.disabled = false; syncButtons(); }
}
function option(value, text) { return new Option(text, value); }
function syncButtons() {
  const ready = !!el('account').value && !!el('model').value && !el('model').disabled;
  el('save').disabled = !ready; el('test').disabled = !ready;
}
async function connect(accountID = '') {
  const result = await api('/chatgpt/login', 'POST', { account_id: accountID, label: el('label').value });
  const url = new URL(result.authorization_url);
  if (url.origin !== 'https://auth.openai.com' || url.pathname !== '/api/accounts/authorize') throw new Error('授权地址无效。');
  location.assign(url.href);
}
function renderAccounts() {
  el('accounts').replaceChildren();
  if (!accounts.length) { const p = document.createElement('p'); p.className = 'muted'; p.textContent = '尚未连接账号。'; el('accounts').append(p); }
  accounts.forEach(account => {
    const row = document.createElement('div'); row.className = 'account-row';
    const info = document.createElement('div'); const title = document.createElement('strong'); title.textContent = account.label;
    const status = document.createElement('small'); status.textContent = [account.email, account.connected ? '已连接 · Using ChatGPT plan' : '已断开'].filter(Boolean).join(' · ');
    info.append(title, status);
    const actions = document.createElement('div'); actions.className = 'actions';
    const reconnect = document.createElement('button'); reconnect.type = 'button'; reconnect.textContent = '重新登录';
    reconnect.onclick = () => action(reconnect, () => connect(account.id)); actions.append(reconnect);
    if (account.connected) {
      const disconnect = document.createElement('button'); disconnect.type = 'button'; disconnect.textContent = '断开连接';
      disconnect.onclick = () => action(disconnect, async () => {
        if (!confirm('断开后，使用此账号的模型配置将无法调用。继续？')) return;
        const result = await api('/chatgpt/accounts/' + encodeURIComponent(account.id) + '/disconnect', 'POST', {});
        await refresh();
        notice(result.revoked ? '已断开账号并撤销授权。' : '本地凭据已清除，但远端撤销未确认。请在 ChatGPT 用量设置中检查授权。', !result.revoked);
      }); actions.append(disconnect);
    }
    row.append(info, actions); el('accounts').append(row);
  });
}
async function loadModels(selected = '') {
  const request = ++modelRequest;
  const id = el('account').value;
  el('model').disabled = true; el('model').replaceChildren(option('', id ? '正在加载模型…' : '请选择已连接的账号')); syncButtons();
  if (!id) return;
  try {
    const models = await api('/chatgpt/accounts/' + encodeURIComponent(id) + '/models');
    if (request !== modelRequest) return;
    el('model').replaceChildren(option('', models.length ? '请选择模型' : '此账号没有可用模型'));
    models.forEach(model => el('model').append(option(model.id, model.name || model.id)));
    el('model').disabled = !models.length;
    el('model').value = selected;
    if (selected && !el('model').value) notice('原模型当前不可用，请重新选择模型。', true);
  } catch (error) {
    if (request !== modelRequest) return;
    el('model').replaceChildren(option('', '加载失败，请点击刷新模型')); notice(error.message, true);
  } finally { if (request === modelRequest) syncButtons(); }
}
async function chooseConfig() {
  const config = configs.find(item => String(item.id) === el('config').value);
  el('name').value = config?.name || '';
  el('enabled').checked = config ? config.enabled : true;
  el('default').checked = config?.is_default || false;
  el('account').value = config?.extra_config?.subscription_account_id || accounts.find(a => a.connected)?.id || '';
  await loadModels(config?.model || '');
}
async function refresh(selectedConfig = el('config').value) {
  [accounts, configs] = await Promise.all([api('/chatgpt/accounts'), api('/ai-llm-configs')]);
  configs = configs.filter(config => config.api_type === 'chatgpt_subscription');
  el('settings').hidden = false; el('login').hidden = true;
  renderAccounts();
  el('account').replaceChildren(option('', '请选择已连接的账号'));
  accounts.filter(a => a.connected).forEach(a => el('account').append(option(a.id, a.label + (a.email ? ' · ' + a.email : ''))));
  el('config').replaceChildren(option('', '新建订阅模型配置'));
  configs.forEach(c => el('config').append(option(c.id, c.name + (c.is_default ? '（默认）' : ''))));
  el('config').value = selectedConfig;
  await chooseConfig();
}
function payload() {
  const existing = configs.find(c => String(c.id) === el('config').value);
  return { name: el('name').value.trim(), description: existing?.description || '', api_type: 'chatgpt_subscription', api_url: 'https://api.openai.com/v1', api_key: '', model: el('model').value,
    extra_config: { ...existing?.extra_config, subscription_account_id: el('account').value, timeout_seconds: existing?.extra_config?.timeout_seconds || 120 }, enabled: el('enabled').checked, is_default: el('default').checked };
}
el('connect-form').onsubmit = event => { event.preventDefault(); action(event.submitter, () => connect()); };
el('refresh').onclick = () => action(el('refresh'), () => refresh());
el('config').onchange = () => chooseConfig();
el('account').onchange = () => loadModels();
el('model').onchange = syncButtons;
el('reload-models').onclick = () => action(el('reload-models'), () => loadModels(el('model').value));
el('config-form').onsubmit = event => {
  event.preventDefault(); action(el('save'), async () => {
    const data = payload(); if (!data.name) throw new Error('请输入配置名称。');
    let id = el('config').value;
    if (id) await api('/ai-llm-config/' + encodeURIComponent(id), 'PUT', data);
    else id = String(await api('/ai-llm-configs', 'POST', data));
    await refresh(id); notice('配置已保存，可以在 AI 助手中选择此模型。');
  });
};
el('test').onclick = () => action(el('test'), async () => {
  notice('正在发送简短测试请求…');
  const result = await api('/ai-llm-config/test', 'POST', payload());
  if (!result.success) throw new Error(result.error || result.message || '连接测试未通过。');
  notice('连接测试通过，耗时 ' + result.duration_ms + ' ms。');
});
if (new URLSearchParams(location.search).has('connected')) { notice('ChatGPT 已连接。请选择模型并保存配置。'); history.replaceState(null, '', '/plugins/chatgpt'); }
refresh().catch(error => notice(error.message, true));
