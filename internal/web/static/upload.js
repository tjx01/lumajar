import { handleUnauthorized } from './api.js';
import { icon } from './icons.js';

const MAX_HASH_SIZE = 50 * 1024 * 1024;
const LIVE_MOV_MAX_SIZE = 25 * 1024 * 1024;
const CONCURRENCY = 3;
const CHECK_CHUNK_SIZE = 200;

const IMAGE_EXTS = new Set([
  '.avif', '.bmp', '.gif', '.heic', '.heif', '.jpeg', '.jpg',
  '.jxl', '.png', '.tif', '.tiff', '.webp',
]);

const STATUS_LABELS = {
  pending: '等待中',
  hashing: '查重中…',
  queued: '等待上传',
  uploading: '上传中',
  success: '已上传',
  duplicate: '已去重',
  error: '失败',
};

function rotl(x, n) {
  return ((x << n) | (x >>> (32 - n))) >>> 0;
}

// Pure JS FIPS 180-4 SHA-1 fallback for non-secure contexts (e.g. LAN HTTP where crypto.subtle is unavailable).
export function sha1(input) {
  const bytes = input instanceof Uint8Array
    ? input
    : input instanceof ArrayBuffer
      ? new Uint8Array(input)
      : new Uint8Array(input.buffer, input.byteOffset, input.byteLength);

  const len = bytes.length;
  const paddedLen = Math.ceil((len + 9) / 64) * 64;
  const buf = new Uint8Array(paddedLen);
  buf.set(bytes);
  buf[len] = 0x80;

  const view = new DataView(buf.buffer);
  const bitLen = len * 8;
  view.setUint32(paddedLen - 8, Math.floor(bitLen / 0x100000000), false);
  view.setUint32(paddedLen - 4, bitLen >>> 0, false);

  let h0 = 0x67452301;
  let h1 = 0xefcdab89;
  let h2 = 0x98badcfe;
  let h3 = 0x10325476;
  let h4 = 0xc3d2e1f0;

  const w = new Uint32Array(80);
  for (let offset = 0; offset < paddedLen; offset += 64) {
    for (let i = 0; i < 16; i++) {
      w[i] = view.getUint32(offset + i * 4, false);
    }
    for (let i = 16; i < 80; i++) {
      w[i] = rotl(w[i - 3] ^ w[i - 8] ^ w[i - 14] ^ w[i - 16], 1);
    }

    let a = h0;
    let b = h1;
    let c = h2;
    let d = h3;
    let e = h4;

    for (let i = 0; i < 80; i++) {
      let f;
      let k;
      if (i < 20) {
        f = (b & c) | (~b & d);
        k = 0x5a827999;
      } else if (i < 40) {
        f = b ^ c ^ d;
        k = 0x6ed9eba1;
      } else if (i < 60) {
        f = (b & c) | (b & d) | (c & d);
        k = 0x8f1bbcdc;
      } else {
        f = b ^ c ^ d;
        k = 0xca62c1d6;
      }
      const temp = (rotl(a, 5) + f + e + k + w[i]) >>> 0;
      e = d;
      d = c;
      c = rotl(b, 30);
      b = a;
      a = temp;
    }

    h0 = (h0 + a) >>> 0;
    h1 = (h1 + b) >>> 0;
    h2 = (h2 + c) >>> 0;
    h3 = (h3 + d) >>> 0;
    h4 = (h4 + e) >>> 0;
  }

  return [h0, h1, h2, h3, h4].map((v) => v.toString(16).padStart(8, '0')).join('');
}

function bytesToHex(buffer) {
  const bytes = new Uint8Array(buffer);
  let out = '';
  for (let i = 0; i < bytes.length; i++) {
    out += bytes[i].toString(16).padStart(2, '0');
  }
  return out;
}

async function computeFileSHA1Hex(file) {
  if (file.size > MAX_HASH_SIZE) return null;
  const buf = await file.arrayBuffer();
  const subtle = globalThis.crypto?.subtle;
  if (subtle && typeof subtle.digest === 'function') {
    const digest = await subtle.digest('SHA-1', buf);
    return bytesToHex(digest);
  }
  return sha1(new Uint8Array(buf));
}

function splitFileName(name) {
  const s = String(name || '');
  const dot = s.lastIndexOf('.');
  if (dot <= 0) return { stem: s.toLowerCase(), ext: '' };
  return {
    stem: s.slice(0, dot).toLowerCase(),
    ext: s.slice(dot).toLowerCase(),
  };
}

function toRFC3339(lastModified) {
  if (typeof lastModified === 'number' && Number.isFinite(lastModified) && lastModified > 0) {
    return new Date(lastModified).toISOString();
  }
  return new Date().toISOString();
}

function formatShortSize(bytes) {
  if (!Number.isFinite(bytes) || bytes < 0) return '';
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(0)} KB`;
  if (bytes < 1024 * 1024 * 1024) return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
  return `${(bytes / (1024 * 1024 * 1024)).toFixed(2)} GB`;
}

function hasDraggedFiles(event) {
  const types = event.dataTransfer?.types;
  if (!types) return false;
  return Array.from(types).includes('Files');
}

function isAnyDialogOpen() {
  return Boolean(document.querySelector('dialog[open]'));
}

export function createUploadManager({
  inputEl,
  dropzoneEl,
  panelEl,
  isAuthenticated,
  toast,
  library,
}) {
  let nextId = 1;
  let items = [];
  let activeUploads = 0;
  let checkingBatches = 0;
  let collapsed = false;
  let dragDepth = 0;
  let batchCreated = 0;
  let batchDuplicate = 0;
  let batchFailed = 0;
  let batchHasCreatedAsset = false;
  let destroyed = false;

  const activeXhrs = new Map();

  // Build collapsible upload panel DOM inside panelEl.
  panelEl.setAttribute('aria-label', '上传队列');
  const headerEl = document.createElement('div');
  headerEl.className = 'upload-panel-header';

  const summaryEl = document.createElement('div');
  summaryEl.className = 'upload-panel-summary';
  summaryEl.setAttribute('role', 'status');
  summaryEl.setAttribute('aria-live', 'polite');

  const headerActionsEl = document.createElement('div');
  headerActionsEl.className = 'upload-panel-header-actions';

  const toggleBtn = document.createElement('button');
  toggleBtn.type = 'button';
  toggleBtn.className = 'icon-btn upload-panel-icon-btn';
  toggleBtn.setAttribute('aria-label', '折叠上传队列');
  toggleBtn.setAttribute('aria-expanded', 'true');
  toggleBtn.replaceChildren(icon('chevronDown', 16));

  const closeBtn = document.createElement('button');
  closeBtn.type = 'button';
  closeBtn.className = 'icon-btn upload-panel-icon-btn';
  closeBtn.setAttribute('aria-label', '关闭上传面板');
  closeBtn.replaceChildren(icon('close', 16));

  headerActionsEl.append(toggleBtn, closeBtn);
  headerEl.append(summaryEl, headerActionsEl);

  const bodyEl = document.createElement('div');
  bodyEl.className = 'upload-panel-body';

  const toolbarEl = document.createElement('div');
  toolbarEl.className = 'upload-panel-toolbar';

  const retryBtn = document.createElement('button');
  retryBtn.type = 'button';
  retryBtn.className = 'btn btn-ghost btn-sm';
  retryBtn.textContent = '重试失败';
  retryBtn.hidden = true;

  const clearBtn = document.createElement('button');
  clearBtn.type = 'button';
  clearBtn.className = 'btn btn-ghost btn-sm';
  clearBtn.textContent = '清空已完成';
  clearBtn.hidden = true;

  toolbarEl.append(retryBtn, clearBtn);

  const listEl = document.createElement('ul');
  listEl.className = 'upload-list';
  bodyEl.append(toolbarEl, listEl);

  panelEl.replaceChildren(headerEl, bodyEl);

  function renderItemRow(item) {
    if (!item.rowEl) {
      const li = document.createElement('li');
      li.className = 'upload-item';
      li.dataset.uploadId = item.id;

      const top = document.createElement('div');
      top.className = 'upload-item-top';

      const name = document.createElement('span');
      name.className = 'upload-item-name';
      name.textContent = item.file.name;
      name.title = item.file.name;

      const status = document.createElement('span');
      status.className = 'upload-item-status';
      top.append(name, status);

      const meta = document.createElement('div');
      meta.className = 'upload-item-meta';
      const sizeSpan = document.createElement('span');
      sizeSpan.textContent = formatShortSize(item.file.size);
      const roleSpan = document.createElement('span');
      roleSpan.className = 'upload-item-role';
      meta.append(sizeSpan, roleSpan);

      const prog = document.createElement('progress');
      prog.className = 'upload-progress';
      prog.max = 100;
      prog.setAttribute('aria-label', `${item.file.name} 上传进度`);

      const errEl = document.createElement('div');
      errEl.className = 'upload-item-error';
      errEl.hidden = true;

      li.append(top, meta, prog, errEl);
      item.rowEl = li;
      item.statusEl = status;
      item.roleEl = roleSpan;
      item.progressEl = prog;
      item.errorEl = errEl;
    }

    item.rowEl.dataset.status = item.status;
    if (item.status === 'uploading') {
      item.statusEl.textContent = `${item.progress}%`;
    } else {
      item.statusEl.textContent = STATUS_LABELS[item.status] || item.status;
    }

    if (item.isLiveCompanion) {
      item.roleEl.textContent = '实况伴生视频';
    } else if (item.pairVideo) {
      item.roleEl.textContent = '实况照片';
    } else {
      item.roleEl.textContent = '';
    }

    if (item.status === 'hashing') {
      item.progressEl.hidden = false;
      item.progressEl.removeAttribute('value');
    } else if (item.status === 'uploading') {
      item.progressEl.hidden = false;
      item.progressEl.value = item.progress;
    } else if (item.status === 'success') {
      item.progressEl.hidden = false;
      item.progressEl.value = 100;
    } else {
      item.progressEl.hidden = true;
    }

    if (item.status === 'error' && item.error) {
      item.errorEl.textContent = item.error;
      item.errorEl.hidden = false;
    } else {
      item.errorEl.textContent = '';
      item.errorEl.hidden = true;
    }

    return item.rowEl;
  }

  function renderPanel() {
    if (items.length === 0) {
      panelEl.hidden = true;
      listEl.replaceChildren();
      return;
    }
    panelEl.hidden = false;
    bodyEl.hidden = collapsed;
    panelEl.classList.toggle('is-collapsed', collapsed);
    toggleBtn.setAttribute('aria-expanded', String(!collapsed));
    toggleBtn.setAttribute('aria-label', collapsed ? '展开上传队列' : '折叠上传队列');
    toggleBtn.replaceChildren(icon(collapsed ? 'chevronUp' : 'chevronDown', 16));

    let inFlight = 0;
    let doneCount = 0;
    let dupCount = 0;
    let errCount = 0;
    for (const it of items) {
      if (it.status === 'success') doneCount++;
      else if (it.status === 'duplicate') dupCount++;
      else if (it.status === 'error') errCount++;
      else inFlight++;
    }

    if (inFlight > 0) {
      summaryEl.textContent = `正在处理 ${inFlight} / ${items.length} 项`;
    } else {
      const parts = [];
      if (doneCount > 0) parts.push(`已上传 ${doneCount}`);
      if (dupCount > 0) parts.push(`已去重 ${dupCount}`);
      if (errCount > 0) parts.push(`失败 ${errCount}`);
      summaryEl.textContent = parts.length ? parts.join(' · ') : '上传队列';
    }

    retryBtn.hidden = errCount === 0;
    clearBtn.hidden = (doneCount + dupCount) === 0;
    toolbarEl.hidden = retryBtn.hidden && clearBtn.hidden;
    closeBtn.hidden = inFlight > 0;

    // Preserve DOM node identity across status updates.
    for (const it of items) {
      const row = renderItemRow(it);
      if (!row.parentNode) {
        listEl.prepend(row);
      }
    }
  }

  function maybeFinishBatch() {
    if (destroyed || checkingBatches > 0 || activeUploads > 0) return;
    const hasPending = items.some(
      (it) => it.status === 'pending' || it.status === 'hashing' || it.status === 'queued' || it.status === 'uploading',
    );
    if (hasPending) return;

    const created = batchCreated;
    const dup = batchDuplicate;
    const failed = batchFailed;
    const shouldRefresh = batchHasCreatedAsset;

    batchCreated = 0;
    batchDuplicate = 0;
    batchFailed = 0;
    batchHasCreatedAsset = false;

    if (shouldRefresh) {
      library.notifyAssetsUploaded({ count: created });
    }

    const parts = [];
    if (created > 0) parts.push(`已上传 ${created} 项`);
    if (dup > 0) parts.push(`已去重 ${dup} 项`);
    if (failed > 0) parts.push(`失败 ${failed} 项`);
    if (parts.length > 0) {
      toast(parts.join('，'), failed > 0 && created === 0 ? 'error' : 'info');
    }
  }

  function pairLivePhotos(batch) {
    const imagesByStem = new Map();
    const movsByStem = new Map();

    for (const item of batch) {
      const { stem, ext } = splitFileName(item.file.name);
      if (!stem) continue;
      if (IMAGE_EXTS.has(ext)) {
        if (!imagesByStem.has(stem)) imagesByStem.set(stem, []);
        imagesByStem.get(stem).push(item);
      } else if (ext === '.mov' && item.file.size <= LIVE_MOV_MAX_SIZE) {
        if (!movsByStem.has(stem)) movsByStem.set(stem, []);
        movsByStem.get(stem).push(item);
      }
    }

    for (const [stem, images] of imagesByStem.entries()) {
      const movs = movsByStem.get(stem);
      if (!movs || movs.length === 0) continue;
      const pairCount = Math.min(images.length, movs.length);
      for (let i = 0; i < pairCount; i++) {
        images[i].pairVideo = movs[i];
        movs[i].isLiveCompanion = true;
      }
    }
  }

  async function precheckBatch(batch) {
    checkingBatches++;
    try {
      const toCheck = [];
      for (const item of batch) {
        if (destroyed || !items.includes(item)) return;
        if (item.file.size > MAX_HASH_SIZE) {
          item.status = 'queued';
          renderPanel();
          continue;
        }
        item.status = 'hashing';
        renderPanel();
        try {
          item.checksum = await computeFileSHA1Hex(item.file);
          toCheck.push(item);
        } catch {
          // If reading/hashing fails, fall back to direct upload so the server can validate & dedup.
          item.checksum = null;
          item.status = 'queued';
          renderPanel();
        }
      }

      if (destroyed) return;

      for (let i = 0; i < toCheck.length; i += CHECK_CHUNK_SIZE) {
        const chunk = toCheck.slice(i, i + CHECK_CHUNK_SIZE).filter((it) => items.includes(it));
        if (!chunk.length) continue;

        let resultsById = null;
        try {
          const res = await fetch('/api/assets/bulk-upload-check', {
            method: 'POST',
            headers: {
              'Content-Type': 'application/json',
              Accept: 'application/json',
            },
            credentials: 'same-origin',
            body: JSON.stringify({
              assets: chunk.map((it) => ({ id: it.id, checksum: it.checksum })),
            }),
          });
          if (res.status === 401) {
            handleUnauthorized(res.status);
            return;
          }
          if (res.ok) {
            const data = await res.json();
            if (Array.isArray(data?.results)) {
              resultsById = new Map(data.results.map((r) => [String(r.id), r]));
            }
          }
        } catch {
          resultsById = null;
        }

        for (const item of chunk) {
          const r = resultsById?.get(item.id);
          if (r && r.action === 'reject') {
            item.status = 'duplicate';
            if (r.assetId) item.assetId = String(r.assetId);
            if (!item.isLiveCompanion) batchDuplicate++;
          } else {
            item.status = 'queued';
          }
        }
        renderPanel();
      }
    } finally {
      checkingBatches--;
      pumpQueue();
      maybeFinishBatch();
    }
  }

  function isReadyToUpload(item) {
    if (item.status !== 'queued') return false;
    if (!item.pairVideo) return true;
    const vid = item.pairVideo;
    if (vid.assetId) return true;
    if (vid.status === 'error') {
      item.status = 'error';
      item.error = '实况伴生视频上传失败';
      if (!item.isLiveCompanion) batchFailed++;
      return false;
    }
    if (vid.status === 'duplicate' && !vid.assetId) {
      // Server rejected companion as duplicate without revealing another user's ID; upload still photo standalone.
      item.pairVideo = null;
      return true;
    }
    return false;
  }

  function uploadItem(item) {
    activeUploads++;
    item.status = 'uploading';
    item.progress = 0;
    item.error = '';
    renderPanel();

    const xhr = new XMLHttpRequest();
    activeXhrs.set(item.id, xhr);
    xhr.open('POST', '/api/assets', true);
    xhr.withCredentials = true;
    xhr.setRequestHeader('Accept', 'application/json');
    if (item.checksum) {
      xhr.setRequestHeader('x-immich-checksum', item.checksum);
    }

    xhr.upload.onprogress = (event) => {
      if (!event.lengthComputable || event.total <= 0) return;
      const pct = Math.max(0, Math.min(100, Math.round((event.loaded / event.total) * 100)));
      if (pct !== item.progress) {
        item.progress = pct;
        if (item.statusEl) item.statusEl.textContent = `${pct}%`;
        if (item.progressEl) item.progressEl.value = pct;
      }
    };

    const finish = () => {
      activeXhrs.delete(item.id);
      activeUploads--;
      renderPanel();
      pumpQueue();
      maybeFinishBatch();
    };

    xhr.onload = () => {
      let data = null;
      try {
        data = xhr.responseText ? JSON.parse(xhr.responseText) : null;
      } catch {
        data = null;
      }

      if (xhr.status === 201) {
        item.status = 'success';
        item.progress = 100;
        if (data?.id) item.assetId = String(data.id);
        batchHasCreatedAsset = true;
        if (!item.isLiveCompanion) batchCreated++;
      } else if (xhr.status === 200 && data?.status === 'duplicate') {
        item.status = 'duplicate';
        if (data?.id) item.assetId = String(data.id);
        if (!item.isLiveCompanion) batchDuplicate++;
      } else if (xhr.status === 401) {
        handleUnauthorized(xhr.status);
        item.status = 'error';
        item.error = data?.message ? String(data.message) : '登录已过期';
        if (!item.isLiveCompanion) batchFailed++;
      } else {
        item.status = 'error';
        item.error = data?.message ? String(data.message) : `上传失败 (${xhr.status})`;
        if (!item.isLiveCompanion) batchFailed++;
      }
      finish();
    };

    xhr.onerror = () => {
      item.status = 'error';
      item.error = '网络错误';
      if (!item.isLiveCompanion) batchFailed++;
      finish();
    };

    xhr.onabort = () => {
      activeXhrs.delete(item.id);
      activeUploads--;
    };

    const fd = new FormData();
    const ts = toRFC3339(item.file.lastModified);
    fd.append('fileCreatedAt', ts);
    fd.append('fileModifiedAt', ts);
    fd.append('filename', item.file.name);
    if (item.isLiveCompanion) {
      fd.append('visibility', 'hidden');
    }
    if (item.pairVideo?.assetId) {
      fd.append('livePhotoVideoId', item.pairVideo.assetId);
    }
    fd.append('assetData', item.file, item.file.name);

    xhr.send(fd);
  }

  function pumpQueue() {
    if (destroyed) return;
    while (activeUploads < CONCURRENCY) {
      let changed = false;
      let next = null;
      for (const item of items) {
        if (item.status !== 'queued') continue;
        if (isReadyToUpload(item)) {
          next = item;
          break;
        }
        if (item.status === 'error') {
          changed = true;
        }
      }
      if (changed) renderPanel();
      if (!next) break;
      uploadItem(next);
    }
  }

  function enqueueFiles(fileList) {
    if (!fileList || !isAuthenticated()) return;
    const files = Array.from(fileList).filter((f) => f && f.name);
    if (!files.length) return;

    const batch = files.map((file) => ({
      id: String(nextId++),
      file,
      checksum: null,
      status: 'pending',
      progress: 0,
      assetId: '',
      error: '',
      pairVideo: null,
      isLiveCompanion: false,
      rowEl: null,
      statusEl: null,
      roleEl: null,
      progressEl: null,
      errorEl: null,
    }));

    pairLivePhotos(batch);
    // Keep companion videos ahead of their paired photos for clearer visual progress order.
    const ordered = [
      ...batch.filter((it) => it.isLiveCompanion),
      ...batch.filter((it) => !it.isLiveCompanion),
    ];
    items.push(...ordered);
    collapsed = false;
    renderPanel();
    precheckBatch(ordered);
  }

  function retryFailed() {
    let any = false;
    for (const item of items) {
      if (item.status === 'error') {
        item.status = 'queued';
        item.progress = 0;
        item.error = '';
        any = true;
      }
    }
    if (!any) return;
    renderPanel();
    pumpQueue();
  }

  function clearCompleted() {
    const kept = [];
    for (const item of items) {
      if (item.status === 'success' || item.status === 'duplicate') {
        item.rowEl?.remove();
      } else {
        kept.push(item);
      }
    }
    items = kept;
    renderPanel();
  }

  function hideDropzone() {
    dragDepth = 0;
    dropzoneEl.hidden = true;
  }

  function canAcceptDrop(event) {
    return isAuthenticated() && !isAnyDialogOpen() && hasDraggedFiles(event);
  }

  function onInputChange() {
    if (inputEl.files?.length) {
      enqueueFiles(inputEl.files);
    }
    inputEl.value = '';
  }

  function onDragEnter(event) {
    if (!canAcceptDrop(event)) return;
    event.preventDefault();
    dragDepth++;
    dropzoneEl.hidden = false;
  }

  function onDragOver(event) {
    if (!canAcceptDrop(event)) {
      if (dragDepth > 0) hideDropzone();
      return;
    }
    event.preventDefault();
    if (event.dataTransfer) {
      event.dataTransfer.dropEffect = 'copy';
    }
    dropzoneEl.hidden = false;
  }

  function onDragLeave(event) {
    if (dragDepth === 0) return;
    if (event.relatedTarget === null || dragDepth <= 1) {
      hideDropzone();
    } else {
      dragDepth--;
    }
  }

  function onDrop(event) {
    const accept = canAcceptDrop(event);
    hideDropzone();
    if (!accept) return;
    event.preventDefault();
    enqueueFiles(event.dataTransfer?.files);
  }

  function onToggle() {
    collapsed = !collapsed;
    renderPanel();
  }

  function onClose() {
    const inFlight = items.some(
      (it) => it.status === 'pending' || it.status === 'hashing' || it.status === 'queued' || it.status === 'uploading',
    );
    if (inFlight) return;
    clearCompleted();
    if (items.length > 0) {
      for (const it of items) it.rowEl?.remove();
      items = [];
      renderPanel();
    }
  }

  function reset() {
    hideDropzone();
    for (const xhr of activeXhrs.values()) {
      xhr.abort();
    }
    activeXhrs.clear();
    activeUploads = 0;
    batchCreated = 0;
    batchDuplicate = 0;
    batchFailed = 0;
    batchHasCreatedAsset = false;
    for (const it of items) it.rowEl?.remove();
    items = [];
    renderPanel();
  }

  function destroy() {
    destroyed = true;
    reset();
    inputEl.removeEventListener('change', onInputChange);
    toggleBtn.removeEventListener('click', onToggle);
    closeBtn.removeEventListener('click', onClose);
    retryBtn.removeEventListener('click', retryFailed);
    clearBtn.removeEventListener('click', clearCompleted);
    window.removeEventListener('dragenter', onDragEnter);
    window.removeEventListener('dragover', onDragOver);
    window.removeEventListener('dragleave', onDragLeave);
    window.removeEventListener('drop', onDrop);
    window.removeEventListener('blur', hideDropzone);
  }

  inputEl.addEventListener('change', onInputChange);
  toggleBtn.addEventListener('click', onToggle);
  closeBtn.addEventListener('click', onClose);
  retryBtn.addEventListener('click', retryFailed);
  clearBtn.addEventListener('click', clearCompleted);
  window.addEventListener('dragenter', onDragEnter);
  window.addEventListener('dragover', onDragOver);
  window.addEventListener('dragleave', onDragLeave);
  window.addEventListener('drop', onDrop);
  window.addEventListener('blur', hideDropzone);

  renderPanel();

  return {
    openPicker() {
      if (!isAuthenticated()) return;
      inputEl.click();
    },
    enqueueFiles,
    reset,
    destroy,
  };
}
