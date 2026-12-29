import { getSharedLinks } from './api.js';
import { icon } from './icons.js';
import { library as defaultLibrary } from './library.js';
import { attachPasswordToggle } from './utils.js';
import { renderQRSvg } from './qr.js';

export function buildShareURL(link, externalDomain = '') {
  const base = (externalDomain || window.location.origin || '').replace(/\/+$/, '');
  if (link?.slug) {
    return `${base}/s/${encodeURIComponent(link.slug)}`;
  }
  return `${base}/share/${encodeURIComponent(link?.key || '')}`;
}

export function isPrivateOrigin(origin = window.location.origin) {
  try {
    const u = new URL(origin);
    const h = u.hostname.replace(/^\[|\]$/g, '').toLowerCase();
    if (h === 'localhost' || h === '127.0.0.1' || h === '::1' || h.endsWith('.local')) {
      return true;
    }
    if (/^10\./.test(h) || /^192\.168\./.test(h)) return true;
    const m = /^172\.(\d{1,3})\./.exec(h);
    if (m) {
      const oct = Number(m[1]);
      return oct >= 16 && oct <= 31;
    }
    return false;
  } catch {
    return false;
  }
}

const copyTimers = new WeakMap();
let lastCopyMsg = '';

function legacyCopy(text) {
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
    previousFocus?.focus?.({ preventScroll: true });
  }
}

export async function copyTextWithFeedback(text, button, tipEl) {
  if (!text) return false;
  let ok = false;
  try {
    if (navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(text);
      ok = true;
    } else {
      ok = legacyCopy(text);
    }
  } catch {
    ok = legacyCopy(text);
  }
  if (button && tipEl) {
    clearTimeout(copyTimers.get(button));
    button.removeAttribute('data-copied');
    button.removeAttribute('data-failed');
    let message = ok ? '已复制' : '复制失败';
    if (message === lastCopyMsg) message += '\u00A0';
    lastCopyMsg = message;
    tipEl.textContent = '';
    void button.offsetWidth;
    button.setAttribute(ok ? 'data-copied' : 'data-failed', '');
    requestAnimationFrame(() => { tipEl.textContent = message; });
    copyTimers.set(button, setTimeout(() => {
      button.removeAttribute('data-copied');
      button.removeAttribute('data-failed');
      tipEl.textContent = '';
    }, 2000));
  }
  return ok;
}

function toDatetimeLocalValue(iso) {
  if (!iso) return '';
  const ms = Date.parse(iso);
  if (!Number.isFinite(ms)) return '';
  const d = new Date(ms);
  const pad = (n) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

function datetimeLocalToISO(val) {
  const s = (val || '').trim();
  if (!s) return null;
  const d = new Date(s);
  if (Number.isNaN(d.getTime())) return null;
  return d.toISOString();
}

function formatExpiry(iso) {
  if (!iso) return '永久有效';
  const ms = Date.parse(iso);
  if (!Number.isFinite(ms)) return iso;
  const label = new Intl.DateTimeFormat('zh-CN', {
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    hour12: false,
  }).format(new Date(ms));
  return ms <= Date.now() ? `${label}（已过期）` : label;
}

function renderShareResultPanel(container, link, externalDomain, { toast }) {
  const url = buildShareURL(link, externalDomain);
  const frag = document.createDocumentFragment();

  const urlField = document.createElement('div');
  urlField.className = 'field';
  const urlLabel = document.createElement('label');
  urlLabel.htmlFor = 'share-result-url';
  urlLabel.textContent = '分享链接';

  const copyRow = document.createElement('div');
  copyRow.className = 'secret-copy-row';
  const urlInput = document.createElement('input');
  urlInput.id = 'share-result-url';
  urlInput.type = 'text';
  urlInput.readOnly = true;
  urlInput.className = 'secret-copy-input';
  urlInput.value = url;
  urlInput.spellcheck = false;
  urlInput.autocomplete = 'off';

  const copyWrap = document.createElement('span');
  copyWrap.className = 'copy';
  const copyBtn = document.createElement('button');
  copyBtn.type = 'button';
  copyBtn.id = 'share-result-copy-btn';
  copyBtn.className = 'btn btn-primary btn-sm copy-button';
  copyBtn.textContent = '复制';
  const copyTip = document.createElement('span');
  copyTip.className = 'copy-tip';
  copyTip.setAttribute('role', 'status');
  copyBtn.addEventListener('click', async () => {
    const ok = await copyTextWithFeedback(url, copyBtn, copyTip);
    if (ok) toast?.('已复制分享链接');
  });
  copyWrap.append(copyBtn, copyTip);
  copyRow.append(urlInput, copyWrap);
  urlField.append(urlLabel, copyRow);
  frag.appendChild(urlField);

  if (!externalDomain && isPrivateOrigin(window.location.origin)) {
    const hint = document.createElement('p');
    hint.className = 'share-lan-hint';
    hint.id = 'share-lan-hint';
    hint.textContent = '提示：当前未配置 external_domain，链接基于内网地址生成，仅限同局域网设备扫码或访问。';
    frag.appendChild(hint);
  }

  const qrBox = document.createElement('div');
  qrBox.className = 'share-qr-box';
  qrBox.id = 'share-qr-box';
  try {
    qrBox.appendChild(renderQRSvg(url, { sizePx: 196, margin: 4, label: '分享链接二维码' }));
  } catch {
    const err = document.createElement('p');
    err.className = 'form-error';
    err.textContent = '链接过长，无法生成二维码';
    qrBox.appendChild(err);
  }
  const openLink = document.createElement('a');
  openLink.href = url;
  openLink.target = '_blank';
  openLink.rel = 'noopener noreferrer';
  openLink.className = 'btn btn-ghost btn-sm';
  openLink.textContent = '在新标签页打开';
  qrBox.appendChild(openLink);

  frag.appendChild(qrBox);
  container.replaceChildren(frag);
}

export function openShareDialog({
  mode = 'create',
  type = 'INDIVIDUAL',
  albumId = '',
  assetIds = [],
  existingLink = null,
  title = '',
  externalDomain = '',
  toast,
  library = defaultLibrary,
  onChanged,
} = {}) {
  const dlg = document.getElementById('share-dialog');
  if (!dlg) return;

  const titleEl = document.getElementById('share-dialog-title');
  const formEl = document.getElementById('share-dialog-form');
  const descInput = document.getElementById('share-desc-input');
  const slugInput = document.getElementById('share-slug-input');
  const expiresInput = document.getElementById('share-expires-input');
  const passwordInput = document.getElementById('share-password-input');
  const passwordToggleBtn = document.getElementById('share-password-toggle');
  const clearPasswordRow = document.getElementById('share-clear-password-row');
  const clearPasswordCheck = document.getElementById('share-clear-password-check');
  const allowDownloadCheck = document.getElementById('share-allow-download-check');
  const showMetadataCheck = document.getElementById('share-show-metadata-check');
  const errorEl = document.getElementById('share-dialog-error');
  const cancelBtn = document.getElementById('share-dialog-cancel');
  const submitBtn = document.getElementById('share-dialog-submit');
  const resultEl = document.getElementById('share-dialog-result');

  // Reset form state and listeners by replacing the form handler cleanly via onsubmit.
  errorEl.hidden = true;
  errorEl.textContent = '';
  passwordInput.type = 'password';
  passwordToggleBtn.setAttribute('aria-pressed', 'false');
  passwordToggleBtn.setAttribute('aria-label', '显示密码');
  passwordToggleBtn.replaceChildren(icon('eye', 16));
  if (!passwordToggleBtn.dataset.wired) {
    passwordToggleBtn.dataset.wired = '1';
    attachPasswordToggle(passwordInput, passwordToggleBtn);
  }

  const isQR = mode === 'qr' && existingLink;
  const isEdit = mode === 'edit' && existingLink;

  if (isQR) {
    titleEl.textContent = '分享链接二维码';
    formEl.hidden = true;
    resultEl.hidden = false;
    renderShareResultPanel(resultEl, existingLink, externalDomain, { toast });
    dlg.showModal();
    return;
  }

  formEl.hidden = false;
  if (isEdit) {
    titleEl.textContent = '编辑分享链接';
    descInput.value = existingLink.description || '';
    slugInput.value = existingLink.slug || '';
    expiresInput.value = toDatetimeLocalValue(existingLink.expiresAt);
    passwordInput.value = '';
    passwordInput.placeholder = existingLink.password ? '留空保持原密码，输入新密码以修改' : '可选，留空不设密码';
    clearPasswordRow.hidden = !existingLink.password;
    clearPasswordCheck.checked = false;
    allowDownloadCheck.checked = Boolean(existingLink.allowDownload);
    showMetadataCheck.checked = Boolean(existingLink.showMetadata);
    submitBtn.textContent = '保存设置';
    resultEl.hidden = false;
    renderShareResultPanel(resultEl, existingLink, externalDomain, { toast });
  } else {
    titleEl.textContent = title || (type === 'ALBUM' ? '分享相册' : `分享 ${assetIds.length} 项内容`);
    descInput.value = '';
    slugInput.value = '';
    expiresInput.value = '';
    passwordInput.value = '';
    passwordInput.placeholder = '可选，留空不设密码';
    clearPasswordRow.hidden = true;
    clearPasswordCheck.checked = false;
    allowDownloadCheck.checked = true;
    showMetadataCheck.checked = true;
    submitBtn.textContent = '创建分享链接';
    resultEl.hidden = true;
    resultEl.replaceChildren();
  }

  // Clear stale error messages on input.
  formEl.oninput = () => {
    errorEl.hidden = true;
  };

  if (cancelBtn) {
    cancelBtn.onclick = () => dlg.close('cancel');
  }

  formEl.onsubmit = async (event) => {
    if (event.submitter?.value === 'cancel' || event.submitter?.formMethod === 'dialog') return;
    event.preventDefault();
    errorEl.hidden = true;

    const slugVal = slugInput.value.trim();
    if (slugVal && !/^[a-zA-Z0-9_-]{1,64}$/.test(slugVal)) {
      errorEl.textContent = '自定义短链仅允许字母、数字、- 和 _（最多 64 位）';
      errorEl.hidden = false;
      slugInput.focus();
      return;
    }

    const expiresAt = datetimeLocalToISO(expiresInput.value);
    if (expiresInput.value.trim() && !expiresAt) {
      errorEl.textContent = '请输入有效的过期时间';
      errorEl.hidden = false;
      expiresInput.focus();
      return;
    }

    submitBtn.disabled = true;
    submitBtn.textContent = isEdit ? '保存中…' : '创建中…';
    try {
      let saved;
      if (isEdit) {
        const patch = {
          description: descInput.value.trim() || null,
          slug: slugVal || null,
          expiresAt,
          allowDownload: allowDownloadCheck.checked,
          showMetadata: showMetadataCheck.checked,
        };
        if (clearPasswordCheck.checked) {
          patch.password = null;
        } else if (passwordInput.value) {
          patch.password = passwordInput.value;
        }
        saved = await library.updateSharedLink(existingLink.id, patch);
        toast?.('已更新分享链接');
      } else {
        const payload = {
          type,
          description: descInput.value.trim() || null,
          slug: slugVal || null,
          expiresAt,
          password: passwordInput.value || null,
          allowDownload: allowDownloadCheck.checked,
          allowUpload: false,
          showMetadata: showMetadataCheck.checked,
        };
        if (type === 'ALBUM') {
          payload.albumId = albumId;
        } else {
          payload.assetIds = assetIds;
        }
        saved = await library.createSharedLink(payload);
        toast?.('分享链接已创建');
      }
      formEl.hidden = true;
      resultEl.hidden = false;
      renderShareResultPanel(resultEl, saved, externalDomain, { toast });
      onChanged?.(saved);
    } catch (err) {
      errorEl.textContent = err.message || '操作失败';
      errorEl.hidden = false;
    } finally {
      submitBtn.disabled = false;
      submitBtn.textContent = isEdit ? '保存设置' : '创建分享链接';
    }
  };

  if (!dlg.open) {
    dlg.showModal();
  }
}

export class SharedLinksView {
  #rootEl;
  #toast;
  #confirm;
  #getExternalDomain;
  #onCountChange;
  #library;
  #active = false;
  #loaded = false;
  #dirty = true;
  #scrollTop = 0;
  #abortCtrl = null;
  #items = [];

  constructor(rootEl, callbacks = {}) {
    this.#rootEl = rootEl;
    this.#toast = callbacks.toast || (() => {});
    this.#confirm = callbacks.confirm || (async ({ message }) => window.confirm(message));
    this.#getExternalDomain = callbacks.getExternalDomain || (() => '');
    this.#onCountChange = callbacks.onCountChange || (() => {});
    this.#library = callbacks.library || defaultLibrary;
  }

  activate() {
    this.#active = true;
    this.#rootEl.hidden = false;
    if (this.#loaded && !this.#dirty && this.#rootEl.childElementCount > 0) {
      this.#onCountChange(this.#items.length);
      window.scrollTo({ top: this.#scrollTop, behavior: 'instant' });
      return;
    }
    this.#load();
  }

  deactivate() {
    if (this.#active) {
      this.#scrollTop = window.scrollY || document.documentElement.scrollTop || 0;
      this.#active = false;
    }
    this.#abort();
    this.#rootEl.hidden = true;
  }

  reset() {
    this.deactivate();
    this.#loaded = false;
    this.#dirty = true;
    this.#scrollTop = 0;
    this.#items = [];
    this.#rootEl.replaceChildren();
  }

  onLibraryEvent(event) {
    if (!event) return;
    if (
      event.type === 'sharedLinks:changed'
      || event.type === 'album:deleted'
      || event.type === 'assets:purged'
    ) {
      this.#dirty = true;
      if (this.#active) {
        this.#load();
      }
    }
  }

  #abort() {
    if (this.#abortCtrl) {
      this.#abortCtrl.abort();
      this.#abortCtrl = null;
    }
  }

  async #load() {
    this.#abort();
    const ctrl = new AbortController();
    this.#abortCtrl = ctrl;
    const wasLoaded = this.#loaded;

    if (!wasLoaded) {
      this.#scrollTop = 0;
      const loading = document.createElement('div');
      loading.className = 'state-box';
      const lp = document.createElement('p');
      lp.textContent = '正在加载分享链接…';
      loading.appendChild(lp);
      this.#rootEl.replaceChildren(loading);
    }

    try {
      const list = await getSharedLinks({ signal: ctrl.signal });
      if (ctrl.signal.aborted || !this.#active) return;
      this.#items = Array.isArray(list) ? list : [];
      this.#loaded = true;
      this.#dirty = false;
      this.#onCountChange(this.#items.length);
      this.#render();
      if (wasLoaded) {
        window.scrollTo({ top: this.#scrollTop, behavior: 'instant' });
      }
    } catch (err) {
      if (ctrl.signal.aborted || err.name === 'AbortError') return;
      if (wasLoaded && this.#rootEl.childElementCount > 0) {
        this.#toast(err.message || '加载分享链接失败', 'error');
        return;
      }
      const errBox = document.createElement('div');
      errBox.className = 'state-box state-error';
      const ep = document.createElement('p');
      ep.textContent = err.message || '加载分享链接失败';
      errBox.appendChild(ep);
      this.#rootEl.replaceChildren(errBox);
    }
  }

  #render() {
    if (this.#items.length === 0) {
      const empty = document.createElement('div');
      empty.className = 'state-box state-empty';
      empty.appendChild(icon('link', 36));
      const p = document.createElement('p');
      p.textContent = '还没有创建任何只读分享链接';
      const hint = document.createElement('p');
      hint.className = 'state-hint';
      hint.textContent = '可在相册详情页、灯箱或照片多选栏中点击「分享」创建。';
      empty.append(p, hint);
      this.#rootEl.replaceChildren(empty);
      return;
    }

    const extDomain = this.#getExternalDomain();
    const container = document.createElement('div');
    container.className = 'shared-links-list';

    for (const link of this.#items) {
      const url = buildShareURL(link, extDomain);
      const expired = Boolean(link.expiresAt && Date.parse(link.expiresAt) <= Date.now());

      const card = document.createElement('article');
      card.className = 'shared-link-card';
      card.dataset.sharedLinkId = link.id;
      if (expired) card.classList.add('is-expired');

      const main = document.createElement('div');
      main.className = 'shared-link-main';

      const titleRow = document.createElement('div');
      titleRow.className = 'shared-link-title-row';

      const typeBadge = document.createElement('span');
      typeBadge.className = 'shared-link-badge';
      typeBadge.textContent = link.type === 'ALBUM' ? '相册' : '单选';
      titleRow.appendChild(typeBadge);

      const title = document.createElement('h2');
      title.className = 'shared-link-title';
      title.textContent = link.description
        || (link.type === 'ALBUM' ? (link.album?.albumName || '未命名相册') : `${(link.assets || []).length} 项精选内容`);
      titleRow.appendChild(title);

      if (link.password) {
        const pwBadge = document.createElement('span');
        pwBadge.className = 'shared-link-badge shared-link-badge-lock';
        pwBadge.append(icon('lock', 12), document.createTextNode('已设密码'));
        titleRow.appendChild(pwBadge);
      }
      if (expired) {
        const expBadge = document.createElement('span');
        expBadge.className = 'shared-link-badge shared-link-badge-expired';
        expBadge.textContent = '已过期';
        titleRow.appendChild(expBadge);
      }

      const urlLine = document.createElement('a');
      urlLine.href = url;
      urlLine.target = '_blank';
      urlLine.rel = 'noopener noreferrer';
      urlLine.className = 'shared-link-url';
      urlLine.textContent = url;

      const meta = document.createElement('p');
      meta.className = 'shared-link-meta';
      const metaParts = [
        `${(link.assets || []).length} 项`,
        link.allowDownload ? '允许下载' : '禁止下载',
        link.showMetadata ? '显示 EXIF' : '隐藏 EXIF',
        `过期：${formatExpiry(link.expiresAt)}`,
      ];
      meta.textContent = metaParts.join(' · ');

      main.append(titleRow, urlLine, meta);

      const actions = document.createElement('div');
      actions.className = 'shared-link-actions';

      const copyWrap = document.createElement('span');
      copyWrap.className = 'copy';
      const copyBtn = document.createElement('button');
      copyBtn.type = 'button';
      copyBtn.className = 'btn btn-ghost btn-sm copy-button';
      copyBtn.append(icon('copy', 15), document.createTextNode('复制'));
      const copyTip = document.createElement('span');
      copyTip.className = 'copy-tip';
      copyTip.setAttribute('role', 'status');
      copyBtn.addEventListener('click', () => copyTextWithFeedback(url, copyBtn, copyTip));
      copyWrap.append(copyBtn, copyTip);

      const qrBtn = document.createElement('button');
      qrBtn.type = 'button';
      qrBtn.className = 'btn btn-ghost btn-sm';
      qrBtn.append(icon('qr', 15), document.createTextNode('二维码'));
      qrBtn.addEventListener('click', () => openShareDialog({
        mode: 'qr',
        existingLink: link,
        externalDomain: extDomain,
        toast: this.#toast,
      }));

      const editBtn = document.createElement('button');
      editBtn.type = 'button';
      editBtn.className = 'btn btn-ghost btn-sm';
      editBtn.append(icon('edit', 15), document.createTextNode('编辑'));
      editBtn.addEventListener('click', () => openShareDialog({
        mode: 'edit',
        existingLink: link,
        externalDomain: extDomain,
        toast: this.#toast,
        library: this.#library,
      }));

      const revokeBtn = document.createElement('button');
      revokeBtn.type = 'button';
      revokeBtn.className = 'btn btn-danger btn-sm';
      revokeBtn.append(icon('trash', 15), document.createTextNode('吊销'));
      revokeBtn.addEventListener('click', async () => {
        const ok = await this.#confirm({
          title: '吊销此分享链接？',
          message: '吊销后链接立即失效（返回 404），原照片和相册不受影响。',
          confirmLabel: '吊销',
        });
        if (!ok) return;
        revokeBtn.disabled = true;
        try {
          await this.#library.deleteSharedLink(link.id);
          this.#toast('已吊销分享链接');
        } catch (err) {
          this.#toast(err.message || '吊销失败', 'error');
          revokeBtn.disabled = false;
        }
      });

      actions.append(copyWrap, qrBtn, editBtn, revokeBtn);
      card.append(main, actions);
      container.appendChild(card);
    }

    this.#rootEl.replaceChildren(container);
  }
}
