import {
  getSessions,
  deleteOtherSessions,
  deleteSession,
  getAPIKeys,
  createAPIKey,
  rotateAPIKey,
  deleteAPIKey,
  changePassword,
} from './api.js';
import { icon } from './icons.js';

const READONLY_PERMISSIONS = [
  'asset.read',
  'asset.view',
  'asset.download',
  'asset.statistics',
  'album.read',
  'album.download',
  'folder.read',
  'timeline.read',
  'timeline.download',
  'archive.read',
  'user.read',
  'userConfig.read',
];

const API_KEY_PRESETS = [
  { id: 'all', label: '全部权限 (all)', permissions: ['all'] },
  { id: 'readonly', label: '只读', permissions: READONLY_PERMISSIONS },
  { id: 'upload', label: '上传 + 只读', permissions: [...READONLY_PERMISSIONS, 'asset.upload'] },
];

const PRESET_BY_ID = new Map(API_KEY_PRESETS.map((p) => [p.id, p]));
const READONLY_SET = new Set(READONLY_PERMISSIONS);
const UPLOAD_SET = new Set([...READONLY_PERMISSIONS, 'asset.upload']);

let secretDialogBound = false;
let copyFeedbackTimer = 0;
let lastCopyMessage = '';

export function buildSecurityPanels(session, handlers) {
  // Login Sessions panel
  const sessionsPanel = document.createElement('section');
  sessionsPanel.className = 'admin-panel';

  const sessionsHeader = document.createElement('div');
  sessionsHeader.className = 'admin-panel-header';
  const sessionsTitleWrap = document.createElement('div');
  const sessionsTitle = document.createElement('h2');
  sessionsTitle.id = 'admin-sessions-heading';
  sessionsTitle.className = 'admin-panel-title';
  sessionsTitle.textContent = '登录设备与会话';
  const sessionsDesc = document.createElement('p');
  sessionsDesc.className = 'admin-panel-desc';
  sessionsDesc.textContent = '查看当前账号的全部活跃登录设备，随时下线旧设备或可疑会话。';
  sessionsTitleWrap.append(sessionsTitle, sessionsDesc);

  const sessionsControls = document.createElement('div');
  sessionsControls.className = 'admin-log-controls';
  const sessionsRefreshBtn = document.createElement('button');
  sessionsRefreshBtn.type = 'button';
  sessionsRefreshBtn.className = 'btn btn-ghost btn-sm';
  const refreshLabel = document.createElement('span');
  refreshLabel.textContent = '刷新';
  sessionsRefreshBtn.append(icon('refresh', 15), refreshLabel);
  sessionsRefreshBtn.addEventListener('click', () => handlers.onLoadSessions(session));

  const sessionsRevokeAllBtn = document.createElement('button');
  sessionsRevokeAllBtn.type = 'button';
  sessionsRevokeAllBtn.className = 'btn btn-danger btn-sm';
  sessionsRevokeAllBtn.textContent = '下线其他设备';
  sessionsRevokeAllBtn.disabled = true;
  sessionsRevokeAllBtn.addEventListener('click', () => handlers.onRevokeOtherSessions(session));
  sessionsControls.append(sessionsRefreshBtn, sessionsRevokeAllBtn);
  sessionsHeader.append(sessionsTitleWrap, sessionsControls);

  const sessionsMessage = document.createElement('div');
  sessionsMessage.className = 'admin-logs-message';
  sessionsMessage.textContent = '正在加载会话…';

  const sessionsTableWrap = document.createElement('div');
  sessionsTableWrap.className = 'table-wrapper';
  sessionsTableWrap.tabIndex = 0;
  sessionsTableWrap.setAttribute('role', 'region');
  sessionsTableWrap.setAttribute('aria-labelledby', 'admin-sessions-heading');
  sessionsTableWrap.hidden = true;

  const sessionsTable = document.createElement('table');
  sessionsTable.className = 'admin-log-table admin-security-table admin-sessions-table';
  const sessionsThead = document.createElement('thead');
  const sessionsHeadRow = document.createElement('tr');
  for (const label of ['设备 / 客户端', '登录时间', '最近活跃', '操作']) {
    const th = document.createElement('th');
    th.scope = 'col';
    th.textContent = label;
    sessionsHeadRow.appendChild(th);
  }
  sessionsThead.appendChild(sessionsHeadRow);
  const sessionsTbody = document.createElement('tbody');
  sessionsTable.append(sessionsThead, sessionsTbody);
  sessionsTableWrap.appendChild(sessionsTable);
  sessionsPanel.append(sessionsHeader, sessionsMessage, sessionsTableWrap);

  // API Keys panel
  const keysPanel = document.createElement('section');
  keysPanel.className = 'admin-panel';

  const keysHeader = document.createElement('div');
  keysHeader.className = 'admin-panel-header';
  const keysTitleWrap = document.createElement('div');
  const keysTitle = document.createElement('h2');
  keysTitle.id = 'admin-api-keys-heading';
  keysTitle.className = 'admin-panel-title';
  keysTitle.textContent = 'API 密钥';
  const keysDesc = document.createElement('p');
  keysDesc.className = 'admin-panel-desc';
  keysDesc.textContent = '供脚本或命令行通过 x-api-key 访问。明文密钥仅在创建时显示一次，API 密钥无法管理会话、密钥或密码。';
  keysTitleWrap.append(keysTitle, keysDesc);
  keysHeader.appendChild(keysTitleWrap);

  const keyCreateForm = document.createElement('form');
  keyCreateForm.className = 'admin-security-form';
  keyCreateForm.noValidate = true;

  const keyFormRow = document.createElement('div');
  keyFormRow.className = 'admin-key-create-row';

  const keyNameField = document.createElement('div');
  keyNameField.className = 'field';
  const keyNameLabel = document.createElement('label');
  keyNameLabel.htmlFor = 'admin-api-key-name';
  keyNameLabel.textContent = '密钥名称';
  const keyNameInput = document.createElement('input');
  keyNameInput.id = 'admin-api-key-name';
  keyNameInput.name = 'name';
  keyNameInput.type = 'text';
  keyNameInput.maxLength = 64;
  keyNameInput.required = true;
  keyNameInput.placeholder = '例如：备份脚本 / immich-cli';
  keyNameInput.addEventListener('input', () => keyNameInput.removeAttribute('aria-invalid'));
  keyNameField.append(keyNameLabel, keyNameInput);

  const presetFieldset = document.createElement('fieldset');
  presetFieldset.className = 'admin-preset-fieldset';
  const presetLegend = document.createElement('legend');
  presetLegend.textContent = '权限预设';
  presetFieldset.appendChild(presetLegend);

  const presetOptions = document.createElement('div');
  presetOptions.className = 'admin-preset-options';
  for (const preset of API_KEY_PRESETS) {
    const label = document.createElement('label');
    label.className = 'admin-radio-label';
    const radio = document.createElement('input');
    radio.type = 'radio';
    radio.name = 'api-key-preset';
    radio.value = preset.id;
    radio.checked = preset.id === 'readonly';
    const text = document.createElement('span');
    text.textContent = preset.label;
    label.append(radio, text);
    presetOptions.appendChild(label);
  }
  presetFieldset.appendChild(presetOptions);

  const keySubmitBtn = document.createElement('button');
  keySubmitBtn.type = 'submit';
  keySubmitBtn.className = 'btn btn-primary btn-sm';
  keySubmitBtn.textContent = '创建密钥';

  keyFormRow.append(keyNameField, presetFieldset, keySubmitBtn);

  const keyFormError = document.createElement('p');
  keyFormError.className = 'form-error';
  keyFormError.role = 'alert';
  keyFormError.hidden = true;

  keyCreateForm.append(keyFormRow, keyFormError);
  keyCreateForm.addEventListener('submit', (e) => {
    e.preventDefault();
    handlers.onCreateAPIKey(session);
  });

  const keysMessage = document.createElement('div');
  keysMessage.className = 'admin-logs-message';
  keysMessage.textContent = '正在加载 API 密钥…';

  const keysTableWrap = document.createElement('div');
  keysTableWrap.className = 'table-wrapper';
  keysTableWrap.tabIndex = 0;
  keysTableWrap.setAttribute('role', 'region');
  keysTableWrap.setAttribute('aria-labelledby', 'admin-api-keys-heading');
  keysTableWrap.hidden = true;

  const keysTable = document.createElement('table');
  keysTable.className = 'admin-log-table admin-security-table admin-api-keys-table';
  const keysThead = document.createElement('thead');
  const keysHeadRow = document.createElement('tr');
  for (const label of ['名称', '权限范围', '创建时间', '操作']) {
    const th = document.createElement('th');
    th.scope = 'col';
    th.textContent = label;
    keysHeadRow.appendChild(th);
  }
  keysThead.appendChild(keysHeadRow);
  const keysTbody = document.createElement('tbody');
  keysTable.append(keysThead, keysTbody);
  keysTableWrap.appendChild(keysTable);
  keysPanel.append(keysHeader, keyCreateForm, keysMessage, keysTableWrap);

  // Change Password panel
  const pwPanel = document.createElement('section');
  pwPanel.className = 'admin-panel';

  const pwHeader = document.createElement('div');
  pwHeader.className = 'admin-panel-header';
  const pwTitleWrap = document.createElement('div');
  const pwTitle = document.createElement('h2');
  pwTitle.id = 'admin-password-heading';
  pwTitle.className = 'admin-panel-title';
  pwTitle.textContent = '修改密码';
  const pwDesc = document.createElement('p');
  pwDesc.className = 'admin-panel-desc';
  pwDesc.textContent = '更新当前登录账号的密码（至少 8 位字符）。';
  pwTitleWrap.append(pwTitle, pwDesc);
  pwHeader.appendChild(pwTitleWrap);

  const pwForm = document.createElement('form');
  pwForm.className = 'admin-security-form admin-password-form';
  pwForm.setAttribute('aria-labelledby', 'admin-password-heading');
  pwForm.noValidate = true;

  const pwFieldsGrid = document.createElement('div');
  pwFieldsGrid.className = 'admin-password-grid';

  const makePwField = (id, name, labelText, autocomplete, minLen = 0) => {
    const wrap = document.createElement('div');
    wrap.className = 'field';
    const label = document.createElement('label');
    label.htmlFor = id;
    label.textContent = labelText;
    const input = document.createElement('input');
    input.id = id;
    input.name = name;
    input.type = 'password';
    input.autocomplete = autocomplete;
    input.required = true;
    if (minLen > 0) input.minLength = minLen;
    input.addEventListener('input', () => input.removeAttribute('aria-invalid'));
    wrap.append(label, input);
    return { wrap, input };
  };

  const pwCurrent = makePwField('admin-pw-current', 'password', '当前密码', 'current-password');
  const pwNew = makePwField('admin-pw-new', 'newPassword', '新密码（至少 8 位）', 'new-password', 8);
  const pwConfirm = makePwField('admin-pw-confirm', 'confirmPassword', '确认新密码', 'new-password', 8);
  pwFieldsGrid.append(pwCurrent.wrap, pwNew.wrap, pwConfirm.wrap);

  const pwInvalidateLabel = document.createElement('label');
  pwInvalidateLabel.className = 'admin-checkbox-label';
  const pwInvalidateInput = document.createElement('input');
  pwInvalidateInput.id = 'admin-pw-invalidate';
  pwInvalidateInput.name = 'invalidateSessions';
  pwInvalidateInput.type = 'checkbox';
  const pwInvalidateText = document.createElement('span');
  pwInvalidateText.textContent = '同时下线其他全部登录设备';
  pwInvalidateLabel.append(pwInvalidateInput, pwInvalidateText);

  const pwError = document.createElement('p');
  pwError.className = 'form-error';
  pwError.role = 'alert';
  pwError.hidden = true;

  const pwSuccess = document.createElement('p');
  pwSuccess.className = 'admin-form-success';
  pwSuccess.role = 'status';
  pwSuccess.hidden = true;

  const pwActions = document.createElement('div');
  pwActions.className = 'admin-form-actions';
  const pwSubmitBtn = document.createElement('button');
  pwSubmitBtn.type = 'submit';
  pwSubmitBtn.className = 'btn btn-primary btn-sm';
  pwSubmitBtn.textContent = '更新密码';
  pwActions.append(pwInvalidateLabel, pwSubmitBtn);

  pwForm.append(pwFieldsGrid, pwError, pwSuccess, pwActions);
  pwForm.addEventListener('submit', (e) => {
    e.preventDefault();
    handlers.onChangePassword(session);
  });

  pwPanel.append(pwHeader, pwForm);

  return {
    sessionsPanel,
    keysPanel,
    pwPanel,
    sessionsRefreshBtn,
    sessionsRevokeAllBtn,
    sessionsMessage,
    sessionsTableWrap,
    sessionsTbody,
    keyCreateForm,
    keyNameInput,
    keySubmitBtn,
    keyFormError,
    keysMessage,
    keysTableWrap,
    keysTbody,
    pwForm,
    pwCurrentInput: pwCurrent.input,
    pwNewInput: pwNew.input,
    pwConfirmInput: pwConfirm.input,
    pwInvalidateInput,
    pwError,
    pwSuccess,
    pwSubmitBtn,
  };
}

export async function loadSessionsList(ctx, session, { silent = false } = {}) {
  if (!ctx.isSessionActive(session)) return;
  const signal = session.abortCtrl?.signal;
  const els = session.els;
  const preserveView = silent && session.hasLoadedSessions;
  if (!preserveView) {
    els.sessionsRefreshBtn.disabled = true;
    els.sessionsMessage.textContent = '正在加载会话…';
    els.sessionsMessage.hidden = false;
    els.sessionsTableWrap.hidden = true;
  }

  try {
    const list = await getSessions({ signal });
    if (!ctx.isSessionActive(session) || signal?.aborted) return;

    session.hasLoadedSessions = true;
    const sessions = Array.isArray(list) ? list : [];
    const othersCount = sessions.filter((item) => !item.current).length;
    els.sessionsRevokeAllBtn.disabled = othersCount === 0;

    if (sessions.length === 0) {
      els.sessionsTbody.replaceChildren();
      els.sessionsMessage.textContent = '暂无活跃会话';
      els.sessionsMessage.hidden = false;
      els.sessionsTableWrap.hidden = true;
      return;
    }

    const frag = document.createDocumentFragment();
    for (const item of sessions) {
      const tr = document.createElement('tr');
      tr.dataset.sessionId = String(item.id || '');

      const deviceCell = document.createElement('th');
      deviceCell.scope = 'row';
      const deviceWrap = document.createElement('div');
      deviceWrap.className = 'admin-session-device';
      const labelSpan = document.createElement('span');
      labelSpan.textContent = formatSessionDevice(item);
      deviceWrap.appendChild(labelSpan);
      if (item.current) {
        const badge = document.createElement('span');
        badge.className = 'admin-current-badge';
        badge.textContent = '当前设备';
        deviceWrap.appendChild(badge);
      }
      deviceCell.appendChild(deviceWrap);

      const createdCell = document.createElement('td');
      createdCell.textContent = ctx.formatShortTime(item.createdAt);

      const activeCell = document.createElement('td');
      activeCell.textContent = ctx.formatShortTime(item.updatedAt);

      const actionCell = document.createElement('td');
      actionCell.className = 'admin-cell-actions';
      if (item.current) {
        const dash = document.createElement('span');
        dash.className = 'admin-muted';
        dash.textContent = '—';
        actionCell.appendChild(dash);
      } else {
        const btn = document.createElement('button');
        btn.type = 'button';
        btn.className = 'btn btn-danger btn-sm';
        btn.textContent = '下线';
        btn.addEventListener('click', () => revokeSessionItem(ctx, session, item));
        actionCell.appendChild(btn);
      }

      tr.append(deviceCell, createdCell, activeCell, actionCell);
      frag.appendChild(tr);
    }

    els.sessionsTbody.replaceChildren(frag);
    els.sessionsMessage.hidden = true;
    els.sessionsTableWrap.hidden = false;
  } catch (err) {
    if (!ctx.isSessionActive(session) || signal?.aborted || err.name === 'AbortError') return;
    if (!preserveView) {
      els.sessionsMessage.textContent = `会话加载失败：${err.message || '网络错误'}`;
      els.sessionsMessage.hidden = false;
      els.sessionsTableWrap.hidden = true;
    }
  } finally {
    if (ctx.isSessionActive(session) && !signal?.aborted && !preserveView) {
      els.sessionsRefreshBtn.disabled = false;
    }
  }
}

export async function revokeSessionItem(ctx, session, item) {
  const ok = await ctx.confirm({
    title: '下线登录设备',
    message: `确定要下线「${formatSessionDevice(item)}」吗？该设备需要重新登录。`,
    confirmLabel: '下线',
  });
  if (!ok || !ctx.isSessionActive(session)) return;
  try {
    await deleteSession(item.id);
    ctx.toast('已下线该设备');
    loadSessionsList(ctx, session);
  } catch (err) {
    ctx.toast(err.message || '下线失败', 'error');
  }
}

export async function revokeAllOtherSessions(ctx, session) {
  const ok = await ctx.confirm({
    title: '下线其他全部设备',
    message: '确定要注销除当前浏览器外的所有登录会话吗？',
    confirmLabel: '全部下线',
  });
  if (!ok || !ctx.isSessionActive(session)) return;
  try {
    await deleteOtherSessions();
    ctx.toast('已下线其他全部设备');
    loadSessionsList(ctx, session);
  } catch (err) {
    ctx.toast(err.message || '操作失败', 'error');
  }
}

export async function loadAPIKeysList(ctx, session, { silent = false } = {}) {
  if (!ctx.isSessionActive(session)) return;
  const signal = session.abortCtrl?.signal;
  const els = session.els;
  const preserveView = silent && session.hasLoadedKeys;
  if (!preserveView) {
    els.keysMessage.textContent = '正在加载 API 密钥…';
    els.keysMessage.hidden = false;
    els.keysTableWrap.hidden = true;
  }

  try {
    const list = await getAPIKeys({ signal });
    if (!ctx.isSessionActive(session) || signal?.aborted) return;

    session.hasLoadedKeys = true;
    const keys = Array.isArray(list) ? list : [];
    if (keys.length === 0) {
      els.keysTbody.replaceChildren();
      els.keysMessage.textContent = '尚未创建 API 密钥';
      els.keysMessage.hidden = false;
      els.keysTableWrap.hidden = true;
      return;
    }

    const frag = document.createDocumentFragment();
    for (const item of keys) {
      const tr = document.createElement('tr');
      tr.dataset.apiKeyId = String(item.id || '');

      const nameCell = document.createElement('th');
      nameCell.scope = 'row';
      nameCell.textContent = String(item.name || 'API Key');

      const permCell = document.createElement('td');
      const permBadge = document.createElement('span');
      permBadge.className = 'admin-method-badge';
      permBadge.textContent = summarizePermissions(item.permissions);
      permCell.appendChild(permBadge);

      const createdCell = document.createElement('td');
      createdCell.textContent = ctx.formatShortTime(item.createdAt);

      const actionCell = document.createElement('td');
      actionCell.className = 'admin-cell-actions';
      const rotateBtn = document.createElement('button');
      rotateBtn.type = 'button';
      rotateBtn.className = 'btn btn-ghost btn-sm';
      rotateBtn.dataset.action = 'rotate';
      rotateBtn.textContent = '轮换';
      rotateBtn.addEventListener('click', () => rotateAPIKeyItem(ctx, session, item));
      const btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'btn btn-danger btn-sm';
      btn.textContent = '吊销';
      btn.addEventListener('click', () => revokeAPIKeyItem(ctx, session, item));
      actionCell.append(rotateBtn, btn);

      tr.append(nameCell, permCell, createdCell, actionCell);
      frag.appendChild(tr);
    }

    els.keysTbody.replaceChildren(frag);
    els.keysMessage.hidden = true;
    els.keysTableWrap.hidden = false;
  } catch (err) {
    if (!ctx.isSessionActive(session) || signal?.aborted || err.name === 'AbortError') return;
    if (!preserveView) {
      els.keysMessage.textContent = `密钥加载失败：${err.message || '网络错误'}`;
      els.keysMessage.hidden = false;
      els.keysTableWrap.hidden = true;
    }
  }
}

export async function submitCreateAPIKey(ctx, session) {
  if (!ctx.isSessionActive(session)) return;
  const els = session.els;
  const name = els.keyNameInput.value.trim();
  const presetRadio = els.keyCreateForm.querySelector('input[name="api-key-preset"]:checked');
  const preset = PRESET_BY_ID.get(presetRadio?.value || 'readonly') || API_KEY_PRESETS[1];

  els.keyFormError.hidden = true;
  els.keyNameInput.removeAttribute('aria-invalid');
  if (!name) {
    els.keyFormError.textContent = '请输入密钥名称';
    els.keyFormError.hidden = false;
    els.keyNameInput.setAttribute('aria-invalid', 'true');
    els.keyNameInput.focus();
    return;
  }

  els.keySubmitBtn.disabled = true;
  try {
    const created = await createAPIKey({ name, permissions: preset.permissions });
    if (!ctx.isSessionActive(session)) return;
    els.keyNameInput.value = '';
    loadAPIKeysList(ctx, session);
    if (created?.secret) {
      showAPIKeySecretDialog(created.secret);
    }
  } catch (err) {
    if (!ctx.isSessionActive(session)) return;
    els.keyFormError.textContent = err.message || '创建密钥失败';
    els.keyFormError.hidden = false;
  } finally {
    if (ctx.isSessionActive(session)) {
      els.keySubmitBtn.disabled = false;
    }
  }
}

export async function rotateAPIKeyItem(ctx, session, item) {
  const ok = await ctx.confirm({
    title: '轮换 API 密钥',
    message: `确定要轮换「${item.name || 'API Key'}」吗？旧密钥将立即失效。`,
    confirmLabel: '轮换',
  });
  if (!ok || !ctx.isSessionActive(session)) return;
  try {
    const rotated = await rotateAPIKey(item.id);
    if (!ctx.isSessionActive(session)) return;
    loadAPIKeysList(ctx, session);
    if (rotated?.secret) {
      showAPIKeySecretDialog(rotated.secret, {
        title: 'API 密钥已轮换',
        message: '旧密钥已立即失效。请立即复制并妥善保存此新密钥，关闭窗口后将无法再次查看。',
      });
    }
  } catch (err) {
    ctx.toast(err.message || '轮换失败', 'error');
  }
}

export async function revokeAPIKeyItem(ctx, session, item) {
  const ok = await ctx.confirm({
    title: '吊销 API 密钥',
    message: `确定要吊销「${item.name || 'API Key'}」吗？使用该密钥的脚本将立即失效。`,
    confirmLabel: '吊销',
  });
  if (!ok || !ctx.isSessionActive(session)) return;
  try {
    await deleteAPIKey(item.id);
    ctx.toast('已吊销 API 密钥');
    loadAPIKeysList(ctx, session);
  } catch (err) {
    ctx.toast(err.message || '吊销失败', 'error');
  }
}

export async function submitChangePassword(ctx, session) {
  if (!ctx.isSessionActive(session)) return;
  const els = session.els;
  const currentPassword = els.pwCurrentInput.value;
  const newPassword = els.pwNewInput.value;
  const confirmPassword = els.pwConfirmInput.value;
  const invalidateSessions = els.pwInvalidateInput.checked;

  els.pwError.hidden = true;
  els.pwSuccess.hidden = true;
  els.pwCurrentInput.removeAttribute('aria-invalid');
  els.pwNewInput.removeAttribute('aria-invalid');
  els.pwConfirmInput.removeAttribute('aria-invalid');

  if (!currentPassword) {
    els.pwError.textContent = '请输入当前密码';
    els.pwError.hidden = false;
    els.pwCurrentInput.setAttribute('aria-invalid', 'true');
    els.pwCurrentInput.focus();
    return;
  }
  if (newPassword.length < 8) {
    els.pwError.textContent = '新密码长度至少为 8 位';
    els.pwError.hidden = false;
    els.pwNewInput.setAttribute('aria-invalid', 'true');
    els.pwNewInput.focus();
    return;
  }
  if (newPassword !== confirmPassword) {
    els.pwError.textContent = '两次输入的新密码不一致';
    els.pwError.hidden = false;
    els.pwConfirmInput.setAttribute('aria-invalid', 'true');
    els.pwConfirmInput.focus();
    return;
  }

  els.pwSubmitBtn.disabled = true;
  try {
    await changePassword({
      password: currentPassword,
      newPassword,
      invalidateSessions,
    });
    if (!ctx.isSessionActive(session)) return;
    els.pwForm.reset();
    els.pwSuccess.textContent = invalidateSessions ? '密码已更新，其他设备已下线。' : '密码已更新。';
    els.pwSuccess.hidden = false;
    ctx.toast('密码已更新');
    if (invalidateSessions) {
      loadSessionsList(ctx, session);
    }
  } catch (err) {
    if (!ctx.isSessionActive(session)) return;
    els.pwError.textContent = err.message || '修改密码失败';
    els.pwError.hidden = false;
    if (err.status === 400) {
      els.pwCurrentInput.setAttribute('aria-invalid', 'true');
      els.pwCurrentInput.focus();
    }
  } finally {
    if (ctx.isSessionActive(session)) {
      els.pwSubmitBtn.disabled = false;
    }
  }
}

function formatSessionDevice(item) {
  const parts = [];
  if (item?.deviceType) parts.push(String(item.deviceType));
  if (item?.deviceOS) parts.push(String(item.deviceOS));
  if (item?.appVersion) parts.push(`v${item.appVersion}`);
  return parts.length > 0 ? parts.join(' · ') : '未知设备';
}

function summarizePermissions(perms) {
  const list = Array.isArray(perms) ? perms : [];
  if (list.includes('all')) return '全部权限 (all)';
  if (list.length === UPLOAD_SET.size && list.every((p) => UPLOAD_SET.has(p))) return '上传 + 只读';
  if (list.length === READONLY_SET.size && list.every((p) => READONLY_SET.has(p))) return '只读';
  return `${list.length} 项权限`;
}

function legacyCopyText(text) {
  const previousFocus = document.activeElement;
  const field = Object.assign(document.createElement('textarea'), { value: text });
  field.setAttribute('readonly', '');
  field.style.cssText = 'position:fixed;inset-block-start:0;opacity:0';
  document.body.append(field);
  field.select();
  try {
    return document.execCommand('copy');
  } finally {
    field.remove();
    previousFocus?.focus({ preventScroll: true });
  }
}

function reportCopyResult(btn, tip, ok) {
  clearTimeout(copyFeedbackTimer);
  btn.removeAttribute('data-copied');
  btn.removeAttribute('data-failed');
  let message = ok ? '已复制' : '复制失败';
  if (message === lastCopyMessage) message += '\u00A0';
  lastCopyMessage = message;
  tip.textContent = '';
  btn.setAttribute(ok ? 'data-copied' : 'data-failed', '');
  requestAnimationFrame(() => { tip.textContent = message; });
  copyFeedbackTimer = window.setTimeout(() => {
    btn.removeAttribute('data-copied');
    btn.removeAttribute('data-failed');
    tip.textContent = '';
  }, 2000);
}

function showAPIKeySecretDialog(secret, {
  title = 'API 密钥已创建',
  message = '请立即复制并妥善保存此密钥，关闭窗口后将无法再次查看。',
} = {}) {
  const dialog = document.getElementById('api-key-secret-dialog');
  const titleEl = document.getElementById('api-key-secret-title');
  const descEl = document.getElementById('api-key-secret-desc');
  const input = document.getElementById('api-key-secret-value');
  const copyBtn = document.getElementById('api-key-secret-copy-btn');
  const copyTip = document.getElementById('api-key-secret-copy-tip');
  if (!dialog || !input || !copyBtn || !copyTip) return;

  if (titleEl) titleEl.textContent = title;
  if (descEl) descEl.textContent = message;

  if (!secretDialogBound) {
    secretDialogBound = true;
    copyBtn.addEventListener('click', async () => {
      const value = input.value;
      if (!value) return;
      let ok = false;
      try {
        if (navigator.clipboard?.writeText) {
          await navigator.clipboard.writeText(value);
          ok = true;
        } else {
          ok = legacyCopyText(value);
        }
      } catch {
        ok = legacyCopyText(value);
      }
      reportCopyResult(copyBtn, copyTip, ok);
    });
    dialog.addEventListener('close', () => {
      dialog.returnValue = '';
      input.value = '';
      copyTip.textContent = '';
      copyBtn.removeAttribute('data-copied');
      copyBtn.removeAttribute('data-failed');
    });
  }

  input.value = secret;
  dialog.returnValue = '';
  dialog.showModal();
  input.select();
}
