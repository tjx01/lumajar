import {
  getAuthStatus,
  setupPinCode,
  unlockSession,
  lockSession,
} from './api.js';
import { icon } from './icons.js';
import { TimelineView } from './timeline.js';
import { renderMessage } from './grid.js';

const PIN_RE = /^\d{6}$/;

function createPinField({ id, name, labelText, hintText, autocomplete, placeholder = '6 位数字' }) {
  const wrap = document.createElement('div');
  wrap.className = 'field';

  const label = document.createElement('label');
  label.htmlFor = id;
  label.textContent = labelText;

  const hint = hintText ? document.createElement('span') : null;
  if (hint) {
    hint.id = `${id}-hint`;
    hint.className = 'field-hint';
    hint.textContent = hintText;
  }

  const inputWrap = document.createElement('div');
  inputWrap.className = 'password-input-wrap';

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
  input.required = true;
  input.placeholder = placeholder;
  if (hint) input.setAttribute('aria-describedby', hint.id);

  const toggleBtn = document.createElement('button');
  toggleBtn.type = 'button';
  toggleBtn.className = 'icon-btn password-toggle-btn';
  toggleBtn.setAttribute('aria-pressed', 'false');
  toggleBtn.setAttribute('aria-label', '显示 PIN 码');
  toggleBtn.appendChild(icon('eye', 16));
  toggleBtn.addEventListener('click', () => {
    const show = input.type === 'password';
    input.type = show ? 'text' : 'password';
    toggleBtn.setAttribute('aria-pressed', show ? 'true' : 'false');
    toggleBtn.setAttribute('aria-label', show ? '隐藏 PIN 码' : '显示 PIN 码');
    toggleBtn.replaceChildren(icon(show ? 'eyeOff' : 'eye', 16));
  });

  inputWrap.append(input, toggleBtn);
  wrap.append(label);
  if (hint) wrap.append(hint);
  wrap.append(inputWrap);
  return { wrap, input, toggleBtn };
}

function createPasswordField({ id, name, labelText, autocomplete = 'current-password', placeholder = '输入账户密码' }) {
  const wrap = document.createElement('div');
  wrap.className = 'field';

  const label = document.createElement('label');
  label.htmlFor = id;
  label.textContent = labelText;

  const inputWrap = document.createElement('div');
  inputWrap.className = 'password-input-wrap';

  const input = document.createElement('input');
  input.id = id;
  input.name = name;
  input.type = 'password';
  input.autocomplete = autocomplete;
  input.required = true;
  input.placeholder = placeholder;

  const toggleBtn = document.createElement('button');
  toggleBtn.type = 'button';
  toggleBtn.className = 'icon-btn password-toggle-btn';
  toggleBtn.setAttribute('aria-pressed', 'false');
  toggleBtn.setAttribute('aria-label', '显示密码');
  toggleBtn.appendChild(icon('eye', 16));
  toggleBtn.addEventListener('click', () => {
    const show = input.type === 'password';
    input.type = show ? 'text' : 'password';
    toggleBtn.setAttribute('aria-pressed', show ? 'true' : 'false');
    toggleBtn.setAttribute('aria-label', show ? '隐藏密码' : '显示密码');
    toggleBtn.replaceChildren(icon(show ? 'eyeOff' : 'eye', 16));
  });

  inputWrap.append(input, toggleBtn);
  wrap.append(label, inputWrap);
  return { wrap, input, toggleBtn };
}

export class LockedView {
  #rootEl;
  #gateEl;
  #timelineEl;
  #timeline;
  #toast;
  #onStateChange;
  #onCountChange;
  #onSelectionChange;
  #active = false;
  #mode = 'loading'; // 'loading' | 'setup' | 'unlock' | 'unlocked' | 'error'
  #pinCodeSet = false;
  #abortCtrl = null;
  #reqId = 0;

  constructor(rootEl, callbacks = {}) {
    this.#rootEl = rootEl;
    this.#toast = callbacks.toast || (() => {});
    this.#onStateChange = callbacks.onStateChange || (() => {});
    this.#onCountChange = callbacks.onCountChange || (() => {});
    this.#onSelectionChange = callbacks.onSelectionChange || (() => {});

    this.#gateEl = document.getElementById('locked-gate-root');
    if (!this.#gateEl) {
      this.#gateEl = document.createElement('div');
      this.#gateEl.id = 'locked-gate-root';
      this.#gateEl.className = 'locked-gate-root';
      rootEl.appendChild(this.#gateEl);
    }

    this.#timelineEl = document.getElementById('timeline-locked-root');
    if (!this.#timelineEl) {
      this.#timelineEl = document.createElement('section');
      this.#timelineEl.id = 'timeline-locked-root';
      this.#timelineEl.className = 'timeline-root';
      this.#timelineEl.hidden = true;
      rootEl.appendChild(this.#timelineEl);
    }

    this.#timeline = new TimelineView(this.#timelineEl, {
      mode: 'locked',
      onOpenAsset: callbacks.onOpenAsset,
      onSelectionChange: (count, selecting) => {
        if (this.#active && this.#mode === 'unlocked') {
          this.#onSelectionChange(count, selecting);
        }
      },
      onCountChange: (total) => {
        if (this.#active && this.#mode === 'unlocked') {
          this.#onCountChange(total);
        }
      },
      onForbidden: () => this.handleElevationLost(),
    });
  }

  activate() {
    this.#active = true;
    this.#rootEl.hidden = false;
    this.#refreshStatus();
  }

  deactivate() {
    this.#active = false;
    this.#abort();
    this.#timeline.deactivate();
    this.#rootEl.hidden = true;
  }

  reset() {
    this.#active = false;
    this.#abort();
    this.#mode = 'loading';
    this.#pinCodeSet = false;
    this.#timeline.reset();
    this.#gateEl.replaceChildren();
    this.#gateEl.hidden = false;
    this.#rootEl.hidden = true;
  }

  onLibraryEvent(event) {
    if (this.#mode === 'unlocked') {
      this.#timeline.onLibraryEvent(event);
    }
  }

  enterSelectMode() {
    if (this.#mode === 'unlocked') {
      this.#timeline.enterSelectMode();
    }
  }

  clearSelection() {
    this.#timeline.clearSelection();
  }

  getSelectedIds() {
    return this.#mode === 'unlocked' ? this.#timeline.getSelectedIds() : [];
  }

  isUnlocked() {
    return this.#mode === 'unlocked';
  }

  handleElevationLost() {
    this.#timeline.reset();
    this.#mode = 'unlock';
    this.#onStateChange({ mode: 'unlock', pinCode: this.#pinCodeSet, isElevated: false });
    this.#onCountChange(0);
    this.#onSelectionChange(0, false);
    if (this.#active) {
      this.#toast('锁定文件夹已落锁，请重新解锁', 'info');
      this.#refreshStatus();
    }
  }

  async lockNow() {
    try {
      await lockSession();
    } catch (err) {
      this.#toast(err.message || '锁定失败', 'error');
      return false;
    }
    this.#timeline.reset();
    this.#mode = 'unlock';
    this.#onStateChange({ mode: 'unlock', pinCode: this.#pinCodeSet, isElevated: false });
    this.#onCountChange(0);
    this.#onSelectionChange(0, false);
    if (this.#active) {
      this.#renderUnlockCard();
      this.#toast('已立即锁定');
    }
    return true;
  }

  #abort() {
    this.#reqId++;
    if (this.#abortCtrl) {
      this.#abortCtrl.abort();
      this.#abortCtrl = null;
    }
  }

  async #refreshStatus() {
    this.#abort();
    const reqId = this.#reqId;
    const ctrl = new AbortController();
    this.#abortCtrl = ctrl;

    if (this.#mode !== 'unlocked') {
      this.#mode = 'loading';
      this.#timelineEl.hidden = true;
      this.#gateEl.hidden = false;
      this.#gateEl.replaceChildren(renderMessage('正在检查锁定状态…'));
      this.#onStateChange({ mode: 'loading', pinCode: this.#pinCodeSet, isElevated: false });
      this.#onCountChange(0);
      this.#onSelectionChange(0, false);
    }

    try {
      const status = await getAuthStatus({ signal: ctrl.signal });
      if (ctrl.signal.aborted || reqId !== this.#reqId || !this.#active) return;

      this.#pinCodeSet = Boolean(status?.pinCode);
      const isElevated = Boolean(status?.isElevated);

      if (isElevated) {
        this.#enterUnlocked();
      } else if (!this.#pinCodeSet) {
        this.#timeline.reset();
        this.#mode = 'setup';
        this.#onStateChange({ mode: 'setup', pinCode: false, isElevated: false });
        this.#onCountChange(0);
        this.#onSelectionChange(0, false);
        this.#renderSetupCard();
      } else {
        this.#timeline.reset();
        this.#mode = 'unlock';
        this.#onStateChange({ mode: 'unlock', pinCode: true, isElevated: false });
        this.#onCountChange(0);
        this.#onSelectionChange(0, false);
        this.#renderUnlockCard();
      }
    } catch (err) {
      if (ctrl.signal.aborted || reqId !== this.#reqId || err.name === 'AbortError') return;
      this.#timeline.reset();
      this.#mode = 'error';
      this.#onStateChange({ mode: 'error', pinCode: this.#pinCodeSet, isElevated: false });
      this.#onCountChange(0);
      this.#onSelectionChange(0, false);
      this.#gateEl.hidden = false;
      const box = renderMessage(err.message || '获取锁定状态失败', true);
      const retryBtn = document.createElement('button');
      retryBtn.type = 'button';
      retryBtn.className = 'btn btn-ghost btn-sm';
      retryBtn.textContent = '重试';
      retryBtn.addEventListener('click', () => this.#refreshStatus());
      box.appendChild(retryBtn);
      this.#gateEl.replaceChildren(box);
    }
  }

  #enterUnlocked() {
    this.#mode = 'unlocked';
    this.#gateEl.hidden = true;
    this.#gateEl.replaceChildren();
    this.#onStateChange({ mode: 'unlocked', pinCode: this.#pinCodeSet, isElevated: true });
    this.#timeline.activate();
  }

  #renderSetupCard() {
    const card = document.createElement('div');
    card.className = 'locked-gate-card';

    const header = document.createElement('div');
    header.className = 'locked-gate-header';
    const iconWrap = document.createElement('div');
    iconWrap.className = 'locked-gate-icon';
    iconWrap.appendChild(icon('lock', 24));
    const heading = document.createElement('h2');
    heading.id = 'locked-setup-heading';
    heading.className = 'locked-gate-title';
    heading.textContent = '设置锁定文件夹 PIN 码';
    const desc = document.createElement('p');
    desc.className = 'locked-gate-desc';
    desc.textContent = '锁定文件夹用于单独存放敏感照片。请先设置一个 6 位数字 PIN 码，移入其中的照片将自动从主时间轴、相册与搜索中隐藏。';
    header.append(iconWrap, heading, desc);

    const form = document.createElement('form');
    form.id = 'locked-setup-form';
    form.className = 'locked-gate-form';
    form.setAttribute('aria-labelledby', 'locked-setup-heading');
    form.noValidate = true;

    const pin1 = createPinField({
      id: 'locked-setup-pin',
      name: 'pinCode',
      labelText: '新 6 位数字 PIN 码',
      hintText: '请输入 6 位纯数字（支持粘贴）',
      autocomplete: 'new-password',
    });
    const pin2 = createPinField({
      id: 'locked-setup-pin-confirm',
      name: 'pinConfirm',
      labelText: '确认 PIN 码',
      autocomplete: 'new-password',
    });

    const errEl = document.createElement('p');
    errEl.id = 'locked-setup-error';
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

    const submitBtn = document.createElement('button');
    submitBtn.id = 'locked-setup-submit';
    submitBtn.type = 'submit';
    submitBtn.className = 'btn btn-primary btn-block';
    submitBtn.textContent = '设置 PIN 码';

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
      submitBtn.textContent = '保存中…';
      try {
        await setupPinCode(v1);
        if (!this.#active) return;
        this.#pinCodeSet = true;
        this.#toast('PIN 码已设置，请输入解锁进入');
        await this.#refreshStatus();
      } catch (err) {
        if (!this.#active) return;
        errEl.textContent = err.message || '设置 PIN 码失败';
        errEl.hidden = false;
        pin1.input.focus();
      } finally {
        submitBtn.disabled = false;
        submitBtn.textContent = '设置 PIN 码';
      }
    });

    form.append(pin1.wrap, pin2.wrap, errEl, submitBtn);
    card.append(header, form);
    this.#gateEl.hidden = false;
    this.#gateEl.replaceChildren(card);
    pin1.input.focus();
  }

  #renderUnlockCard() {
    const card = document.createElement('div');
    card.className = 'locked-gate-card';

    const header = document.createElement('div');
    header.className = 'locked-gate-header';
    const iconWrap = document.createElement('div');
    iconWrap.className = 'locked-gate-icon';
    iconWrap.appendChild(icon('lock', 24));
    const heading = document.createElement('h2');
    heading.id = 'locked-unlock-heading';
    heading.className = 'locked-gate-title';
    heading.textContent = '锁定文件夹已锁定';
    const desc = document.createElement('p');
    desc.className = 'locked-gate-desc';
    desc.textContent = '输入 6 位数字 PIN 码或账户密码以临时解锁（15 分钟无操作后自动落锁）。';
    header.append(iconWrap, heading, desc);

    const form = document.createElement('form');
    form.id = 'locked-unlock-form';
    form.className = 'locked-gate-form';
    form.setAttribute('aria-labelledby', 'locked-unlock-heading');
    form.noValidate = true;

    const modeFieldset = document.createElement('fieldset');
    modeFieldset.className = 'locked-mode-fieldset';
    const modeLegend = document.createElement('legend');
    modeLegend.textContent = '解锁方式';
    modeFieldset.appendChild(modeLegend);

    const modeOptions = document.createElement('div');
    modeOptions.className = 'locked-mode-options';

    const makeRadio = (value, labelText, checked) => {
      const label = document.createElement('label');
      label.className = 'admin-radio-label';
      const radio = document.createElement('input');
      radio.type = 'radio';
      radio.name = 'locked-unlock-method';
      radio.value = value;
      radio.checked = checked;
      const span = document.createElement('span');
      span.textContent = labelText;
      label.append(radio, span);
      return { label, radio };
    };

    const optPin = makeRadio('pin', '6 位 PIN 码', true);
    const optPw = makeRadio('password', '账户密码', false);
    modeOptions.append(optPin.label, optPw.label);
    modeFieldset.appendChild(modeOptions);

    const pinField = createPinField({
      id: 'locked-unlock-pin',
      name: 'pinCode',
      labelText: '6 位 PIN 码',
      autocomplete: 'one-time-code',
    });
    const pwField = createPasswordField({
      id: 'locked-unlock-password',
      name: 'password',
      labelText: '账户密码',
      autocomplete: 'current-password',
    });
    pwField.wrap.hidden = true;
    pwField.input.disabled = true;

    const errEl = document.createElement('p');
    errEl.id = 'locked-unlock-error';
    errEl.className = 'form-error';
    errEl.role = 'alert';
    errEl.hidden = true;

    const clearErr = () => {
      errEl.hidden = true;
      pinField.input.removeAttribute('aria-invalid');
      pwField.input.removeAttribute('aria-invalid');
    };
    pinField.input.addEventListener('input', clearErr);
    pwField.input.addEventListener('input', clearErr);

    const syncMethod = () => {
      clearErr();
      const usePin = optPin.radio.checked;
      pinField.wrap.hidden = !usePin;
      pinField.input.disabled = !usePin;
      pwField.wrap.hidden = usePin;
      pwField.input.disabled = usePin;
      if (usePin) {
        pinField.input.focus();
      } else {
        pwField.input.focus();
      }
    };
    optPin.radio.addEventListener('change', syncMethod);
    optPw.radio.addEventListener('change', syncMethod);

    const submitBtn = document.createElement('button');
    submitBtn.id = 'locked-unlock-submit';
    submitBtn.type = 'submit';
    submitBtn.className = 'btn btn-primary btn-block';
    submitBtn.textContent = '解锁进入';

    form.addEventListener('submit', async (event) => {
      event.preventDefault();
      clearErr();
      const usePin = optPin.radio.checked;
      const payload = usePin
        ? { pinCode: pinField.input.value.trim() }
        : { password: pwField.input.value };

      if (usePin) {
        if (!PIN_RE.test(payload.pinCode)) {
          errEl.textContent = '请输入 6 位纯数字 PIN 码';
          errEl.hidden = false;
          pinField.input.setAttribute('aria-invalid', 'true');
          pinField.input.focus();
          return;
        }
      } else if (!payload.password) {
        errEl.textContent = '请输入账户密码';
        errEl.hidden = false;
        pwField.input.setAttribute('aria-invalid', 'true');
        pwField.input.focus();
        return;
      }

      submitBtn.disabled = true;
      submitBtn.textContent = '验证中…';
      try {
        await unlockSession(payload);
        if (!this.#active) return;
        pinField.input.value = '';
        pwField.input.value = '';
        this.#enterUnlocked();
      } catch (err) {
        if (!this.#active) return;
        errEl.textContent = err.message || '验证失败，请重试';
        errEl.hidden = false;
        if (usePin) {
          pinField.input.setAttribute('aria-invalid', 'true');
          pinField.input.focus();
          pinField.input.select();
        } else {
          pwField.input.setAttribute('aria-invalid', 'true');
          pwField.input.focus();
          pwField.input.select();
        }
      } finally {
        submitBtn.disabled = false;
        submitBtn.textContent = '解锁进入';
      }
    });

    form.append(modeFieldset, pinField.wrap, pwField.wrap, errEl, submitBtn);
    card.append(header, form);
    this.#gateEl.hidden = false;
    this.#gateEl.replaceChildren(card);
    pinField.input.focus();
  }
}
