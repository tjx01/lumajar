import {
  getPublicConfig,
  getPasskeys,
  startPasskeyRegistration,
  finishPasskeyRegistration,
  updatePasskey,
  deletePasskey,
  startPasskeyAuthentication,
  finishPasskeyAuthentication,
} from './api.js';
import { icon } from './icons.js';
import { isWebAuthnAvailable } from './utils.js';

function base64UrlToUint8Array(value) {
  const s = String(value || '').replace(/-/g, '+').replace(/_/g, '/');
  const pad = s.length % 4 === 0 ? '' : '='.repeat(4 - (s.length % 4));
  const bin = atob(s + pad);
  const bytes = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) {
    bytes[i] = bin.charCodeAt(i);
  }
  return bytes;
}

function bufferToBase64Url(buf) {
  if (!buf) return '';
  const bytes = buf instanceof Uint8Array ? buf : new Uint8Array(buf);
  let bin = '';
  for (let i = 0; i < bytes.length; i++) {
    bin += String.fromCharCode(bytes[i]);
  }
  return btoa(bin).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}

function decodeCreationOptions(opts) {
  if (typeof PublicKeyCredential.parseCreationOptionsFromJSON === 'function') {
    return PublicKeyCredential.parseCreationOptionsFromJSON(opts);
  }
  const cloned = { ...opts };
  cloned.challenge = base64UrlToUint8Array(opts.challenge);
  if (opts.user) {
    cloned.user = { ...opts.user, id: base64UrlToUint8Array(opts.user.id) };
  }
  if (Array.isArray(opts.excludeCredentials)) {
    cloned.excludeCredentials = opts.excludeCredentials.map((c) => ({
      ...c,
      id: base64UrlToUint8Array(c.id),
    }));
  }
  return cloned;
}

function decodeRequestOptions(opts) {
  if (typeof PublicKeyCredential.parseRequestOptionsFromJSON === 'function') {
    return PublicKeyCredential.parseRequestOptionsFromJSON(opts);
  }
  const cloned = { ...opts };
  cloned.challenge = base64UrlToUint8Array(opts.challenge);
  if (Array.isArray(opts.allowCredentials)) {
    cloned.allowCredentials = opts.allowCredentials.map((c) => ({
      ...c,
      id: base64UrlToUint8Array(c.id),
    }));
  }
  return cloned;
}

function serializeCreationCredential(cred) {
  if (typeof cred.toJSON === 'function') {
    return cred.toJSON();
  }
  const resp = cred.response;
  const serialized = {
    id: cred.id,
    rawId: bufferToBase64Url(cred.rawId),
    type: cred.type,
    authenticatorAttachment: cred.authenticatorAttachment || undefined,
    clientExtensionResults: cred.getClientExtensionResults?.() || {},
    response: {
      clientDataJSON: bufferToBase64Url(resp.clientDataJSON),
      attestationObject: bufferToBase64Url(resp.attestationObject),
    },
  };
  if (typeof resp.getTransports === 'function') {
    serialized.response.transports = resp.getTransports();
  }
  return serialized;
}

function serializeAssertionCredential(cred) {
  if (typeof cred.toJSON === 'function') {
    return cred.toJSON();
  }
  const resp = cred.response;
  const outResp = {
    clientDataJSON: bufferToBase64Url(resp.clientDataJSON),
    authenticatorData: bufferToBase64Url(resp.authenticatorData),
    signature: bufferToBase64Url(resp.signature),
  };
  if (resp.userHandle && resp.userHandle.byteLength > 0) {
    outResp.userHandle = bufferToBase64Url(resp.userHandle);
  }
  return {
    id: cred.id,
    rawId: bufferToBase64Url(cred.rawId),
    type: cred.type,
    authenticatorAttachment: cred.authenticatorAttachment || undefined,
    clientExtensionResults: cred.getClientExtensionResults?.() || {},
    response: outResp,
  };
}

export async function performPasskeyLogin() {
  if (!isWebAuthnAvailable()) {
    throw new Error('当前浏览器不支持通行密钥');
  }
  const optionsJSON = await startPasskeyAuthentication();
  const publicKey = decodeRequestOptions(optionsJSON);
  let credential;
  try {
    credential = await navigator.credentials.get({ publicKey });
  } catch (err) {
    if (err.name === 'NotAllowedError' || err.name === 'AbortError') {
      return null;
    }
    if (err.name === 'SecurityError') {
      throw new Error('当前域名与通行密钥配置不匹配，请使用配置的 HTTPS 域名访问');
    }
    throw err;
  }
  if (!credential) {
    return null;
  }
  const encoded = serializeAssertionCredential(credential);
  return finishPasskeyAuthentication({ response: encoded });
}

export function buildPasskeysPanel(session, handlers) {
  const passkeysPanel = document.createElement('section');
  passkeysPanel.id = 'admin-passkeys-panel';
  passkeysPanel.className = 'admin-panel';

  const header = document.createElement('div');
  header.className = 'admin-panel-header';
  const titleWrap = document.createElement('div');
  const title = document.createElement('h2');
  title.id = 'admin-passkeys-heading';
  title.className = 'admin-panel-title';
  title.textContent = '通行密钥（Passkeys）';
  const desc = document.createElement('p');
  desc.className = 'admin-panel-desc';
  desc.textContent = '使用 Face ID、Touch ID、Windows Hello 或硬件安全密钥无密码登录；登录后访问锁定文件夹仍需输入 PIN 码。';
  titleWrap.append(title, desc);

  const controls = document.createElement('div');
  controls.className = 'admin-log-controls';
  const passkeysRefreshBtn = document.createElement('button');
  passkeysRefreshBtn.type = 'button';
  passkeysRefreshBtn.className = 'btn btn-ghost btn-sm';
  const refreshLabel = document.createElement('span');
  refreshLabel.textContent = '刷新';
  passkeysRefreshBtn.append(icon('refresh', 15), refreshLabel);
  passkeysRefreshBtn.addEventListener('click', () => handlers.onLoadPasskeys(session));
  controls.appendChild(passkeysRefreshBtn);
  header.append(titleWrap, controls);

  const passkeyCreateForm = document.createElement('form');
  passkeyCreateForm.id = 'admin-passkey-create-form';
  passkeyCreateForm.className = 'admin-security-form';
  passkeyCreateForm.noValidate = true;

  const createRow = document.createElement('div');
  createRow.className = 'admin-passkey-create-row';

  const nameField = document.createElement('div');
  nameField.className = 'field';
  const nameLabel = document.createElement('label');
  nameLabel.htmlFor = 'admin-passkey-name';
  nameLabel.textContent = '密钥名称（可选）';
  const passkeyNameInput = document.createElement('input');
  passkeyNameInput.id = 'admin-passkey-name';
  passkeyNameInput.name = 'name';
  passkeyNameInput.type = 'text';
  passkeyNameInput.maxLength = 128;
  passkeyNameInput.placeholder = '例如：iPhone / Windows Hello';
  nameField.append(nameLabel, passkeyNameInput);

  const passkeyAddBtn = document.createElement('button');
  passkeyAddBtn.id = 'admin-passkey-add-btn';
  passkeyAddBtn.type = 'submit';
  passkeyAddBtn.className = 'btn btn-primary btn-sm';
  const addLabel = document.createElement('span');
  addLabel.textContent = '添加通行密钥';
  passkeyAddBtn.append(icon('key', 15), addLabel);

  createRow.append(nameField, passkeyAddBtn);

  const passkeyHint = document.createElement('p');
  passkeyHint.id = 'admin-passkey-hint';
  passkeyHint.className = 'admin-panel-desc';
  passkeyHint.hidden = true;

  const passkeyFormError = document.createElement('p');
  passkeyFormError.id = 'admin-passkey-error';
  passkeyFormError.className = 'form-error';
  passkeyFormError.role = 'alert';
  passkeyFormError.hidden = true;

  passkeyCreateForm.append(createRow, passkeyHint, passkeyFormError);
  passkeyCreateForm.addEventListener('submit', (e) => {
    e.preventDefault();
    handlers.onCreatePasskey(session);
  });

  const passkeysMessage = document.createElement('div');
  passkeysMessage.id = 'admin-passkeys-message';
  passkeysMessage.className = 'admin-logs-message';
  passkeysMessage.textContent = '正在加载通行密钥…';

  const passkeysTableWrap = document.createElement('div');
  passkeysTableWrap.className = 'table-wrapper';
  passkeysTableWrap.tabIndex = 0;
  passkeysTableWrap.setAttribute('role', 'region');
  passkeysTableWrap.setAttribute('aria-labelledby', 'admin-passkeys-heading');
  passkeysTableWrap.hidden = true;

  const table = document.createElement('table');
  table.id = 'admin-passkeys-table';
  table.className = 'admin-log-table admin-security-table';
  const thead = document.createElement('thead');
  const headRow = document.createElement('tr');
  for (const label of ['名称', '创建时间', '最近使用', '操作']) {
    const th = document.createElement('th');
    th.scope = 'col';
    th.textContent = label;
    headRow.appendChild(th);
  }
  thead.appendChild(headRow);
  const passkeysTbody = document.createElement('tbody');
  table.append(thead, passkeysTbody);
  passkeysTableWrap.appendChild(table);

  passkeysPanel.append(header, passkeyCreateForm, passkeysMessage, passkeysTableWrap);

  return {
    passkeysPanel,
    passkeysRefreshBtn,
    passkeyNameInput,
    passkeyAddBtn,
    passkeyHint,
    passkeyFormError,
    passkeysMessage,
    passkeysTableWrap,
    passkeysTbody,
  };
}

export async function loadPasskeysPanel(ctx, session, { silent = false } = {}) {
  if (!ctx.isSessionActive(session)) return;
  const signal = session.abortCtrl?.signal;
  const els = session.els;
  const preserveView = silent && session.hasLoadedPasskeys;
  if (!preserveView) {
    els.passkeysRefreshBtn.disabled = true;
    els.passkeysMessage.textContent = '正在加载通行密钥…';
    els.passkeysMessage.hidden = false;
    els.passkeysTableWrap.hidden = true;
  }

  try {
    const [pubCfg, list] = await Promise.all([
      getPublicConfig({ signal }).catch(() => ({ passkey: { enabled: false } })),
      getPasskeys({ signal }),
    ]);
    if (!ctx.isSessionActive(session) || signal?.aborted) return;

    const enabled = Boolean(pubCfg?.passkey?.enabled);
    const supported = isWebAuthnAvailable();
    els.passkeyAddBtn.disabled = !enabled || !supported;
    els.passkeyNameInput.disabled = !enabled || !supported;
    if (!enabled) {
      els.passkeyHint.textContent = '服务端尚未启用通行密钥（请在 config.json 中配置 passkey.enabled 与 HTTPS 域名）。';
      els.passkeyHint.hidden = false;
    } else if (!supported) {
      els.passkeyHint.textContent = '当前浏览器不支持 WebAuthn 通行密钥。';
      els.passkeyHint.hidden = false;
    } else {
      els.passkeyHint.textContent = '';
      els.passkeyHint.hidden = true;
    }

    session.hasLoadedPasskeys = true;
    const rows = Array.isArray(list) ? list : [];
    if (rows.length === 0) {
      els.passkeysTbody.replaceChildren();
      els.passkeysMessage.textContent = '尚未注册通行密钥';
      els.passkeysMessage.hidden = false;
      els.passkeysTableWrap.hidden = true;
      return;
    }

    const frag = document.createDocumentFragment();
    for (const item of rows) {
      frag.appendChild(buildPasskeyRow(ctx, session, item));
    }
    els.passkeysTbody.replaceChildren(frag);
    els.passkeysMessage.hidden = true;
    els.passkeysTableWrap.hidden = false;
  } catch (err) {
    if (!ctx.isSessionActive(session) || signal?.aborted || err.name === 'AbortError') return;
    if (!preserveView) {
      els.passkeysMessage.textContent = `通行密钥加载失败：${err.message || '网络错误'}`;
      els.passkeysMessage.hidden = false;
      els.passkeysTableWrap.hidden = true;
    }
  } finally {
    if (ctx.isSessionActive(session) && !signal?.aborted && !preserveView) {
      els.passkeysRefreshBtn.disabled = false;
    }
  }
}

function buildPasskeyRow(ctx, session, item) {
  const tr = document.createElement('tr');
  tr.dataset.passkeyId = String(item.id || '');

  const nameCell = document.createElement('th');
  nameCell.scope = 'row';
  const nameSpan = document.createElement('span');
  nameSpan.className = 'admin-passkey-name-text';
  nameSpan.textContent = item.name ? String(item.name) : '未命名通行密钥';
  nameCell.appendChild(nameSpan);

  const createdCell = document.createElement('td');
  createdCell.textContent = ctx.formatShortTime(item.createdAt);

  const usedCell = document.createElement('td');
  usedCell.textContent = item.usedAt ? ctx.formatShortTime(item.usedAt) : '未使用';

  const actionCell = document.createElement('td');
  actionCell.className = 'admin-cell-actions';

  const renameBtn = document.createElement('button');
  renameBtn.type = 'button';
  renameBtn.className = 'btn btn-ghost btn-sm';
  renameBtn.dataset.action = 'rename';
  renameBtn.textContent = '重命名';
  renameBtn.addEventListener('click', () => startInlineRename(ctx, session, tr, nameCell, item));

  const delBtn = document.createElement('button');
  delBtn.type = 'button';
  delBtn.className = 'btn btn-danger btn-sm';
  delBtn.dataset.action = 'delete';
  delBtn.textContent = '删除';
  delBtn.addEventListener('click', () => deletePasskeyItem(ctx, session, item));

  actionCell.append(renameBtn, delBtn);
  tr.append(nameCell, createdCell, usedCell, actionCell);
  return tr;
}

function startInlineRename(ctx, session, tr, nameCell, item) {
  if (nameCell.querySelector('form')) return;
  const form = document.createElement('form');
  form.className = 'admin-passkey-rename-form';
  form.noValidate = true;

  const input = document.createElement('input');
  input.type = 'text';
  input.maxLength = 128;
  input.value = item.name ? String(item.name) : '';
  input.placeholder = '输入新名称';
  input.setAttribute('aria-label', '通行密钥新名称');

  const saveBtn = document.createElement('button');
  saveBtn.type = 'submit';
  saveBtn.className = 'btn btn-primary btn-sm';
  saveBtn.textContent = '保存';

  const cancelBtn = document.createElement('button');
  cancelBtn.type = 'button';
  cancelBtn.className = 'btn btn-ghost btn-sm';
  cancelBtn.textContent = '取消';

  const restore = () => {
    const span = document.createElement('span');
    span.className = 'admin-passkey-name-text';
    span.textContent = item.name ? String(item.name) : '未命名通行密钥';
    nameCell.replaceChildren(span);
  };

  cancelBtn.addEventListener('click', restore);
  input.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') {
      e.preventDefault();
      restore();
    } else if (e.key === 'Enter' && (e.isComposing || e.keyCode === 229)) {
      e.preventDefault();
    }
  });

  form.addEventListener('submit', async (e) => {
    e.preventDefault();
    const trimmed = input.value.trim();
    if (!trimmed) {
      ctx.toast('名称不能为空', 'error');
      input.focus();
      return;
    }
    saveBtn.disabled = true;
    try {
      await updatePasskey(item.id, { name: trimmed });
      if (!ctx.isSessionActive(session)) return;
      ctx.toast('已更新通行密钥名称');
      loadPasskeysPanel(ctx, session);
    } catch (err) {
      if (!ctx.isSessionActive(session)) return;
      ctx.toast(err.message || '重命名失败', 'error');
      saveBtn.disabled = false;
    }
  });

  form.append(input, saveBtn, cancelBtn);
  nameCell.replaceChildren(form);
  input.focus();
  input.select();
}

export async function submitCreatePasskey(ctx, session) {
  if (!ctx.isSessionActive(session)) return;
  const els = session.els;
  els.passkeyFormError.hidden = true;
  if (!isWebAuthnAvailable()) {
    els.passkeyFormError.textContent = '当前浏览器不支持通行密钥';
    els.passkeyFormError.hidden = false;
    return;
  }

  const name = els.passkeyNameInput.value.trim();
  els.passkeyAddBtn.disabled = true;
  try {
    const optionsJSON = await startPasskeyRegistration();
    const publicKey = decodeCreationOptions(optionsJSON);
    let credential;
    try {
      credential = await navigator.credentials.create({ publicKey });
    } catch (err) {
      if (err.name === 'NotAllowedError' || err.name === 'AbortError') {
        return;
      }
      if (err.name === 'InvalidStateError') {
        els.passkeyFormError.textContent = '当前设备已注册过此通行密钥';
      } else if (err.name === 'SecurityError') {
        els.passkeyFormError.textContent = '当前域名与通行密钥配置不匹配';
      } else {
        els.passkeyFormError.textContent = err.message || '创建通行密钥失败';
      }
      els.passkeyFormError.hidden = false;
      return;
    }
    if (!credential) return;

    const encoded = serializeCreationCredential(credential);
    await finishPasskeyRegistration({ name, response: encoded });
    if (!ctx.isSessionActive(session)) return;
    els.passkeyNameInput.value = '';
    ctx.toast('通行密钥已添加');
    loadPasskeysPanel(ctx, session);
  } catch (err) {
    if (!ctx.isSessionActive(session)) return;
    els.passkeyFormError.textContent = err.message || '添加通行密钥失败';
    els.passkeyFormError.hidden = false;
  } finally {
    if (ctx.isSessionActive(session)) {
      els.passkeyAddBtn.disabled = false;
    }
  }
}

async function deletePasskeyItem(ctx, session, item) {
  const label = item.name ? String(item.name) : '未命名通行密钥';
  const ok = await ctx.confirm({
    title: '删除通行密钥',
    message: `确定要删除「${label}」吗？删除后将无法再使用该密钥登录。`,
    confirmLabel: '删除',
  });
  if (!ok || !ctx.isSessionActive(session)) return;
  try {
    await deletePasskey(item.id);
    ctx.toast('已删除通行密钥');
    loadPasskeysPanel(ctx, session);
  } catch (err) {
    ctx.toast(err.message || '删除通行密钥失败', 'error');
  }
}
