import {
  getAuthStatus,
  setupPinCode,
  changePinCode,
  resetPinCode,
} from './api.js';

const PIN_RE = /^\d{6}$/;

function makeVerifyRadios(name, onChange) {
  const fieldset = document.createElement('fieldset');
  fieldset.className = 'admin-preset-fieldset';
  const legend = document.createElement('legend');
  legend.textContent = '验证方式';
  fieldset.appendChild(legend);

  const row = document.createElement('div');
  row.className = 'admin-preset-options';

  const makeOpt = (val, text, checked) => {
    const label = document.createElement('label');
    label.className = 'admin-radio-label';
    const input = document.createElement('input');
    input.type = 'radio';
    input.name = name;
    input.value = val;
    input.checked = checked;
    const span = document.createElement('span');
    span.textContent = text;
    label.append(input, span);
    input.addEventListener('change', () => onChange(val));
    return { label, input };
  };

  const optPin = makeOpt('pin', '原 PIN 码', true);
  const optPw = makeOpt('password', '账户密码', false);
  row.append(optPin.label, optPw.label);
  fieldset.appendChild(row);
  return { fieldset, optPin: optPin.input, optPw: optPw.input };
}

function makePinInput(id, name, labelText, autocomplete = 'new-password') {
  const wrap = document.createElement('div');
  wrap.className = 'field';
  const label = document.createElement('label');
  label.htmlFor = id;
  label.textContent = labelText;
  const input = document.createElement('input');
  input.id = id;
  input.name = name;
  input.type = 'password';
  input.inputMode = 'numeric';
  input.pattern = '\\d{6}';
  input.maxLength = 6;
  input.autocomplete = autocomplete;
  input.autocorrect = 'off';
  input.autocapitalize = 'none';
  input.spellcheck = false;
  input.placeholder = '6 位数字';
  wrap.append(label, input);
  return { wrap, input };
}

function makePasswordInput(id, name, labelText) {
  const wrap = document.createElement('div');
  wrap.className = 'field';
  const label = document.createElement('label');
  label.htmlFor = id;
  label.textContent = labelText;
  const input = document.createElement('input');
  input.id = id;
  input.name = name;
  input.type = 'password';
  input.autocomplete = 'current-password';
  input.placeholder = '输入账户密码';
  wrap.append(label, input);
  return { wrap, input };
}

export function buildPinPanel() {
  const pinPanel = document.createElement('section');
  pinPanel.id = 'admin-pin-panel';
  pinPanel.className = 'admin-panel';

  const header = document.createElement('div');
  header.className = 'admin-panel-header';
  const titleWrap = document.createElement('div');
  const title = document.createElement('h2');
  title.id = 'admin-pin-heading';
  title.className = 'admin-panel-title';
  title.textContent = '锁定文件夹 PIN 码';
  const desc = document.createElement('p');
  desc.className = 'admin-panel-desc';
  desc.textContent = '设置、修改或移除用于解锁「锁定文件夹」的 6 位数字 PIN 码。';
  titleWrap.append(title, desc);

  const pinStatusBadge = document.createElement('span');
  pinStatusBadge.id = 'admin-pin-status-badge';
  pinStatusBadge.className = 'admin-method-badge';
  pinStatusBadge.textContent = '加载中…';
  header.append(titleWrap, pinStatusBadge);

  const pinBody = document.createElement('div');
  pinBody.id = 'admin-pin-body';
  pinBody.className = 'admin-pin-body';

  pinPanel.append(header, pinBody);
  return {
    pinPanel,
    pinStatusBadge,
    pinBody,
  };
}

export async function loadPinStatus(ctx, session, { silent = false } = {}) {
  if (!ctx.isSessionActive(session)) return;
  const signal = session.abortCtrl?.signal;
  const els = session.els;

  if (!silent) {
    els.pinStatusBadge.textContent = '加载中…';
  }
  try {
    const status = await getAuthStatus({ signal });
    if (!ctx.isSessionActive(session) || signal?.aborted) return;
    renderPinState(ctx, session, Boolean(status?.pinCode));
  } catch (err) {
    if (!ctx.isSessionActive(session) || signal?.aborted || err.name === 'AbortError') return;
    els.pinStatusBadge.textContent = '状态未知';
    const msg = document.createElement('p');
    msg.className = 'form-error';
    msg.role = 'alert';
    msg.textContent = err.message || '获取 PIN 状态失败';
    els.pinBody.replaceChildren(msg);
  }
}

function renderPinState(ctx, session, pinCodeSet) {
  const els = session.els;
  els.pinStatusBadge.textContent = pinCodeSet ? '已设置 PIN' : '未设置 PIN';
  els.pinStatusBadge.classList.toggle('is-active', pinCodeSet);

  if (!pinCodeSet) {
    els.pinBody.replaceChildren(buildPinSetupForm(ctx, session));
    return;
  }

  const grid = document.createElement('div');
  grid.className = 'admin-pin-grid';
  grid.append(
    buildPinChangeForm(ctx, session),
    buildPinResetForm(ctx, session),
  );
  els.pinBody.replaceChildren(grid);
}

function buildPinSetupForm(ctx, session) {
  const form = document.createElement('form');
  form.id = 'admin-pin-setup-form';
  form.className = 'admin-security-form';
  form.noValidate = true;

  const row = document.createElement('div');
  row.className = 'admin-password-grid';
  const pin1 = makePinInput('admin-pin-setup-input', 'pinCode', '新 6 位数字 PIN 码');
  const pin2 = makePinInput('admin-pin-setup-confirm', 'pinConfirm', '确认 PIN 码');
  row.append(pin1.wrap, pin2.wrap);

  const errEl = document.createElement('p');
  errEl.className = 'form-error';
  errEl.role = 'alert';
  errEl.hidden = true;

  const clearErr = () => {
    errEl.hidden = true;
    pin1.input.removeAttribute('aria-invalid');
    pin2.input.removeAttribute('aria-invalid');
  };
  pin1.input.addEventListener('input', clearErr);
  pin2.input.addEventListener('input', clearErr);

  const actions = document.createElement('div');
  actions.className = 'admin-form-actions';
  const submitBtn = document.createElement('button');
  submitBtn.id = 'admin-pin-setup-submit';
  submitBtn.type = 'submit';
  submitBtn.className = 'btn btn-primary btn-sm';
  submitBtn.textContent = '设置 PIN 码';
  actions.appendChild(submitBtn);

  form.addEventListener('submit', async (event) => {
    event.preventDefault();
    clearErr();
    const v1 = pin1.input.value.trim();
    const v2 = pin2.input.value.trim();
    if (!PIN_RE.test(v1)) {
      errEl.textContent = '请输入 6 位纯数字 PIN 码';
      errEl.hidden = false;
      pin1.input.setAttribute('aria-invalid', 'true');
      pin1.input.focus();
      return;
    }
    if (v1 !== v2) {
      errEl.textContent = '两次输入的 PIN 码不一致';
      errEl.hidden = false;
      pin2.input.setAttribute('aria-invalid', 'true');
      pin2.input.focus();
      return;
    }
    submitBtn.disabled = true;
    try {
      await setupPinCode(v1);
      if (!ctx.isSessionActive(session)) return;
      ctx.toast('PIN 码已设置');
      renderPinState(ctx, session, true);
    } catch (err) {
      if (!ctx.isSessionActive(session)) return;
      errEl.textContent = err.message || '设置 PIN 码失败';
      errEl.hidden = false;
    } finally {
      submitBtn.disabled = false;
    }
  });

  form.append(row, errEl, actions);
  return form;
}

function buildPinChangeForm(ctx, session) {
  const form = document.createElement('form');
  form.id = 'admin-pin-change-form';
  form.className = 'admin-pin-subcard admin-security-form';
  form.noValidate = true;

  const heading = document.createElement('h3');
  heading.className = 'admin-pin-subtitle';
  heading.textContent = '修改 PIN 码';

  const curPin = makePinInput('admin-pin-change-current', 'pinCode', '当前 PIN 码', 'off');
  const curPw = makePasswordInput('admin-pin-change-password', 'password', '账户密码');
  curPw.wrap.hidden = true;
  curPw.input.disabled = true;

  const newPin = makePinInput('admin-pin-change-new', 'newPinCode', '新 6 位 PIN 码');
  const confirmPin = makePinInput('admin-pin-change-confirm', 'confirmPinCode', '确认新 PIN 码');

  const errEl = document.createElement('p');
  errEl.className = 'form-error';
  errEl.role = 'alert';
  errEl.hidden = true;

  const okEl = document.createElement('p');
  okEl.className = 'admin-form-success';
  okEl.role = 'status';
  okEl.hidden = true;

  const clearErr = () => {
    errEl.hidden = true;
    okEl.hidden = true;
    for (const el of [curPin.input, curPw.input, newPin.input, confirmPin.input]) {
      el.removeAttribute('aria-invalid');
    }
  };
  for (const el of [curPin.input, curPw.input, newPin.input, confirmPin.input]) {
    el.addEventListener('input', clearErr);
  }

  let verifyMethod = 'pin';
  const radios = makeVerifyRadios('admin-pin-change-method', (val) => {
    verifyMethod = val;
    clearErr();
    const usePin = val === 'pin';
    curPin.wrap.hidden = !usePin;
    curPin.input.disabled = !usePin;
    curPw.wrap.hidden = usePin;
    curPw.input.disabled = usePin;
  });

  const submitBtn = document.createElement('button');
  submitBtn.id = 'admin-pin-change-submit';
  submitBtn.type = 'submit';
  submitBtn.className = 'btn btn-primary btn-sm';
  submitBtn.textContent = '更新 PIN 码';

  const actions = document.createElement('div');
  actions.className = 'admin-form-actions';
  actions.appendChild(submitBtn);

  form.addEventListener('submit', async (event) => {
    event.preventDefault();
    clearErr();
    const usePin = verifyMethod === 'pin';
    const next = newPin.input.value.trim();
    const confirm = confirmPin.input.value.trim();
    const payload = { newPinCode: next };

    if (usePin) {
      const old = curPin.input.value.trim();
      if (!PIN_RE.test(old)) {
        errEl.textContent = '请输入正确的当前 6 位 PIN 码';
        errEl.hidden = false;
        curPin.input.setAttribute('aria-invalid', 'true');
        curPin.input.focus();
        return;
      }
      payload.pinCode = old;
    } else {
      const pw = curPw.input.value;
      if (!pw) {
        errEl.textContent = '请输入账户密码';
        errEl.hidden = false;
        curPw.input.setAttribute('aria-invalid', 'true');
        curPw.input.focus();
        return;
      }
      payload.password = pw;
    }

    if (!PIN_RE.test(next)) {
      errEl.textContent = '新 PIN 码必须为 6 位纯数字';
      errEl.hidden = false;
      newPin.input.setAttribute('aria-invalid', 'true');
      newPin.input.focus();
      return;
    }
    if (next !== confirm) {
      errEl.textContent = '两次输入的新 PIN 码不一致';
      errEl.hidden = false;
      confirmPin.input.setAttribute('aria-invalid', 'true');
      confirmPin.input.focus();
      return;
    }

    submitBtn.disabled = true;
    try {
      await changePinCode(payload);
      if (!ctx.isSessionActive(session)) return;
      curPin.input.value = '';
      curPw.input.value = '';
      newPin.input.value = '';
      confirmPin.input.value = '';
      okEl.textContent = 'PIN 码已更新，其他设备会话已自动落锁。';
      okEl.hidden = false;
      ctx.toast('PIN 码已更新');
    } catch (err) {
      if (!ctx.isSessionActive(session)) return;
      errEl.textContent = err.message || '修改 PIN 码失败';
      errEl.hidden = false;
    } finally {
      submitBtn.disabled = false;
    }
  });

  form.append(heading, radios.fieldset, curPin.wrap, curPw.wrap, newPin.wrap, confirmPin.wrap, errEl, okEl, actions);
  return form;
}

function buildPinResetForm(ctx, session) {
  const form = document.createElement('form');
  form.id = 'admin-pin-reset-form';
  form.className = 'admin-pin-subcard admin-security-form';
  form.noValidate = true;

  const heading = document.createElement('h3');
  heading.className = 'admin-pin-subtitle';
  heading.textContent = '移除 PIN 码';

  const note = document.createElement('p');
  note.className = 'admin-pin-warning';
  note.textContent = '移除 PIN 后，已有锁定照片仍会保持锁定状态，不会自动出现在主时间轴中；之后仍可通过账户密码或重新设置 PIN 解锁管理。';

  const curPin = makePinInput('admin-pin-reset-current', 'pinCode', '当前 PIN 码', 'off');
  const curPw = makePasswordInput('admin-pin-reset-password', 'password', '账户密码');
  curPw.wrap.hidden = true;
  curPw.input.disabled = true;

  const errEl = document.createElement('p');
  errEl.className = 'form-error';
  errEl.role = 'alert';
  errEl.hidden = true;

  const clearErr = () => {
    errEl.hidden = true;
    curPin.input.removeAttribute('aria-invalid');
    curPw.input.removeAttribute('aria-invalid');
  };
  curPin.input.addEventListener('input', clearErr);
  curPw.input.addEventListener('input', clearErr);

  let verifyMethod = 'pin';
  const radios = makeVerifyRadios('admin-pin-reset-method', (val) => {
    verifyMethod = val;
    clearErr();
    const usePin = val === 'pin';
    curPin.wrap.hidden = !usePin;
    curPin.input.disabled = !usePin;
    curPw.wrap.hidden = usePin;
    curPw.input.disabled = usePin;
  });

  const submitBtn = document.createElement('button');
  submitBtn.id = 'admin-pin-reset-submit';
  submitBtn.type = 'submit';
  submitBtn.className = 'btn btn-danger btn-sm';
  submitBtn.textContent = '移除 PIN 码';

  const actions = document.createElement('div');
  actions.className = 'admin-form-actions';
  actions.appendChild(submitBtn);

  form.addEventListener('submit', async (event) => {
    event.preventDefault();
    clearErr();
    const usePin = verifyMethod === 'pin';
    const payload = {};
    if (usePin) {
      const old = curPin.input.value.trim();
      if (!PIN_RE.test(old)) {
        errEl.textContent = '请输入正确的当前 6 位 PIN 码';
        errEl.hidden = false;
        curPin.input.setAttribute('aria-invalid', 'true');
        curPin.input.focus();
        return;
      }
      payload.pinCode = old;
    } else {
      const pw = curPw.input.value;
      if (!pw) {
        errEl.textContent = '请输入账户密码';
        errEl.hidden = false;
        curPw.input.setAttribute('aria-invalid', 'true');
        curPw.input.focus();
        return;
      }
      payload.password = pw;
    }

    const confirmed = await ctx.confirm({
      title: '移除锁定文件夹 PIN 码？',
      message: '已有锁定照片仍会保持锁定状态，不会自动暴露在主时间轴中。确认移除 PIN 吗？',
      confirmLabel: '确认移除',
    });
    if (!confirmed || !ctx.isSessionActive(session)) return;

    submitBtn.disabled = true;
    try {
      await resetPinCode(payload);
      if (!ctx.isSessionActive(session)) return;
      ctx.toast('已移除 PIN 码，已有锁定照片仍保持锁定');
      renderPinState(ctx, session, false);
    } catch (err) {
      if (!ctx.isSessionActive(session)) return;
      errEl.textContent = err.message || '移除 PIN 码失败';
      errEl.hidden = false;
    } finally {
      submitBtn.disabled = false;
    }
  });

  form.append(heading, note, radios.fieldset, curPin.wrap, curPw.wrap, errEl, actions);
  return form;
}
