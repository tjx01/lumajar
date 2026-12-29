import { getAsset, getAlbums } from './api.js';
import { icon } from './icons.js';
import { library as defaultLibrary } from './library.js';
import { formatDuration } from './timeline.js';
import { formatBytes } from './utils.js';

function pad2(n) {
  return String(n).padStart(2, '0');
}

function toLocalDateTimeInput(raw) {
  if (!raw) return '';
  const ms = Date.parse(String(raw).trim());
  if (!Number.isFinite(ms)) return '';
  const dt = new Date(ms);
  return `${dt.getFullYear()}-${pad2(dt.getMonth() + 1)}-${pad2(dt.getDate())}T${pad2(dt.getHours())}:${pad2(dt.getMinutes())}:${pad2(dt.getSeconds())}`;
}

export function formatLocalDateTimeWithOffset(localVal) {
  const m = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})(?::(\d{2}))?$/.exec((localVal || '').trim());
  if (!m) return '';
  const y = Number(m[1]);
  const mo = Number(m[2]);
  const d = Number(m[3]);
  const h = Number(m[4]);
  const mi = Number(m[5]);
  const s = Number(m[6] || 0);
  const dt = new Date(y, mo - 1, d, h, mi, s);
  if (
    dt.getFullYear() !== y
    || dt.getMonth() !== mo - 1
    || dt.getDate() !== d
    || dt.getHours() !== h
    || dt.getMinutes() !== mi
    || dt.getSeconds() !== s
  ) {
    return '';
  }
  const offsetMin = -dt.getTimezoneOffset();
  const sign = offsetMin >= 0 ? '+' : '-';
  const absMin = Math.abs(offsetMin);
  const offH = Math.floor(absMin / 60);
  const offM = absMin % 60;
  return `${m[1]}-${m[2]}-${m[3]}T${m[4]}:${m[5]}:${pad2(s)}${sign}${pad2(offH)}:${pad2(offM)}`;
}

function formatDateTime(raw) {
  if (!raw) return '';
  const normalized = String(raw).trim();
  const parsed = Date.parse(normalized);
  if (!Number.isFinite(parsed)) return normalized;
  return new Intl.DateTimeFormat('zh-CN', {
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hour12: false,
  }).format(new Date(parsed));
}

function joinCameraName(make, model) {
  const mk = typeof make === 'string' ? make.trim() : '';
  const md = typeof model === 'string' ? model.trim() : '';
  if (!mk && !md) return '';
  if (!mk) return md;
  if (!md) return mk;
  if (md.toLowerCase().startsWith(mk.toLowerCase())) return md;
  return `${mk} ${md}`;
}

function formatCompactNumber(n) {
  return Number.isInteger(n) ? String(n) : String(Number(n.toFixed(2)));
}

function buildInfoSection(title, rows) {
  const section = document.createElement('section');
  section.className = 'viewer-info-section';

  const heading = document.createElement('h3');
  heading.className = 'viewer-info-heading';
  heading.textContent = title;

  const dl = document.createElement('dl');
  dl.className = 'viewer-info-list';

  for (const [label, value] of rows) {
    const row = document.createElement('div');
    row.className = 'viewer-info-row';
    const dt = document.createElement('dt');
    dt.textContent = label;
    const dd = document.createElement('dd');
    dd.textContent = String(value);
    row.append(dt, dd);
    dl.appendChild(row);
  }

  section.append(heading, dl);
  return section;
}

export function createInfoController({
  getApi,
  getCaps,
  getCurrentItem,
  closeViewer,
  closeDialog,
  onOpenChange,
  onExternalLibraryDetected,
  onAddToAlbum,
  onAssetEditsReverted,
}) {
  let infoOpen = false;
  let busyRevertEdit = false;
  let detailReqId = 0;
  let detailAbort = null;
  const detailCache = new Map();

  const infoPanel = document.createElement('aside');
  infoPanel.id = 'viewer-info-panel';
  infoPanel.className = 'viewer-info';
  infoPanel.setAttribute('aria-label', '媒体详情');
  infoPanel.hidden = true;

  const infoHeader = document.createElement('div');
  infoHeader.className = 'viewer-info-header';
  const infoTitle = document.createElement('h2');
  infoTitle.className = 'viewer-info-title';
  infoTitle.textContent = '详情';

  const infoCloseBtn = document.createElement('button');
  infoCloseBtn.type = 'button';
  infoCloseBtn.className = 'viewer-icon-btn';
  infoCloseBtn.setAttribute('aria-label', '关闭详情面板');
  infoCloseBtn.title = '关闭';
  infoCloseBtn.appendChild(icon('close', 20));
  infoHeader.append(infoTitle, infoCloseBtn);

  const infoBody = document.createElement('div');
  infoBody.className = 'viewer-info-body';

  infoPanel.append(infoHeader, infoBody);

  infoCloseBtn.addEventListener('click', () => setOpen(false));

  function abort() {
    detailReqId++;
    if (detailAbort) {
      detailAbort.abort();
      detailAbort = null;
    }
  }

  function setOpen(open) {
    infoOpen = Boolean(open);
    infoPanel.hidden = !infoOpen;
    onOpenChange?.(infoOpen);

    const item = getCurrentItem();
    if (infoOpen && item && item.hydrated !== false) {
      load(item.id);
    } else {
      abort();
    }
  }

  function showLoading() {
    const infoLoading = document.createElement('p');
    infoLoading.className = 'viewer-info-note';
    infoLoading.textContent = '正在加载详情…';
    infoBody.replaceChildren(infoLoading);
  }

  async function load(assetId) {
    abort();

    const cachedDetail = detailCache.get(assetId);
    if (cachedDetail && Array.isArray(cachedDetail._albums)) {
      render(cachedDetail);
      return;
    }

    const reqId = detailReqId;
    const ctrl = new AbortController();
    detailAbort = ctrl;

    showLoading();

    try {
      const api = getApi();
      const item = getCurrentItem();
      const caps = getCaps();
      const fetchAlbums = item && !item.isTrashed && item.visibility !== 'locked' && caps.canEdit
        ? getAlbums({ assetId, signal: ctrl.signal }).catch(() => [])
        : Promise.resolve([]);
      const loadAssetFn = api?.getAsset || getAsset;
      const [detail, albums] = await Promise.all([
        cachedDetail ? Promise.resolve(cachedDetail) : loadAssetFn(assetId, { signal: ctrl.signal }),
        fetchAlbums,
      ]);
      // Discard stale responses after rapid navigation or panel close.
      if (ctrl.signal.aborted || reqId !== detailReqId || getCurrentItem()?.id !== assetId || !infoOpen) {
        return;
      }
      detail._albums = Array.isArray(albums) ? albums : [];
      detailCache.set(assetId, detail);
      if (item && detail.externalLibrary) {
        onExternalLibraryDetected?.(item, detail.externalLibrary);
      }
      render(detail);
    } catch (err) {
      if (err.name === 'AbortError' || reqId !== detailReqId || getCurrentItem()?.id !== assetId) {
        return;
      }
      const api = getApi();
      if (err.status === 403 && api?.onLockedForbidden) {
        closeViewer();
        api.onLockedForbidden();
        return;
      }
      const errEl = document.createElement('p');
      errEl.className = 'viewer-info-error';
      errEl.textContent = err.message || '详情加载失败';
      infoBody.replaceChildren(errEl);
    }
  }

  function buildEditedSection(detail, caps) {
    const section = document.createElement('section');
    section.className = 'viewer-info-section viewer-edited-section';

    const row = document.createElement('div');
    row.className = 'viewer-edited-row';

    const badge = document.createElement('span');
    badge.className = 'viewer-edited-badge';
    badge.textContent = '已编辑';
    row.appendChild(badge);

    if (!detail.isTrashed && caps.canEdit) {
      const revertBtn = document.createElement('button');
      revertBtn.type = 'button';
      revertBtn.className = 'btn btn-ghost btn-sm viewer-revert-edit-btn';
      revertBtn.textContent = busyRevertEdit ? '还原中…' : '还原为原图';
      revertBtn.disabled = busyRevertEdit;
      revertBtn.addEventListener('click', () => revertCurrentEdits(detail));
      row.appendChild(revertBtn);
    }

    section.appendChild(row);
    return section;
  }

  async function revertCurrentEdits(detail) {
    if (!detail?.id || busyRevertEdit) return;
    const api = getApi();
    busyRevertEdit = true;
    render(detail);
    try {
      const lib = api?.library || defaultLibrary;
      const ex = detail.exifInfo || {};
      const w = Number(detail.width || ex.exifImageWidth);
      const h = Number(detail.height || ex.exifImageHeight);
      const ratio = Number.isFinite(w) && w > 0 && Number.isFinite(h) && h > 0 ? w / h : undefined;
      const res = await lib.revertAssetEdits(detail.id, { ratio });
      detail.isEdited = false;
      detailCache.delete(detail.id);
      api?.toast?.('已还原为原图');
      onAssetEditsReverted?.(detail.id, { ratio, rev: res?.rev || 0 });
    } catch (err) {
      api?.toast?.(err.message || '还原失败', 'error');
    } finally {
      busyRevertEdit = false;
      if (getCurrentItem()?.id === detail.id && infoOpen) {
        const cached = detailCache.get(detail.id) || detail;
        render(cached);
      }
    }
  }

  function buildMetadataEditSection(detail) {
    const ex = detail.exifInfo || {};
    const initialRawDate = ex.dateTimeOriginal || detail.localDateTime || detail.fileCreatedAt || '';
    const initialDateInput = toLocalDateTimeInput(initialRawDate);
    const initialDesc = typeof ex.description === 'string' ? ex.description : '';

    const section = document.createElement('section');
    section.className = 'viewer-info-section';

    const heading = document.createElement('h3');
    heading.id = 'viewer-edit-heading';
    heading.className = 'viewer-info-heading';
    heading.textContent = '编辑信息';

    const form = document.createElement('form');
    form.className = 'viewer-edit-form';
    form.setAttribute('aria-labelledby', 'viewer-edit-heading');
    form.noValidate = true;

    const dateField = document.createElement('div');
    dateField.className = 'viewer-edit-field';
    const dateLabel = document.createElement('label');
    dateLabel.htmlFor = 'viewer-edit-datetime';
    dateLabel.textContent = '拍摄时间';
    const dateInput = document.createElement('input');
    dateInput.id = 'viewer-edit-datetime';
    dateInput.name = 'dateTimeOriginal';
    dateInput.type = 'datetime-local';
    dateInput.step = '1';
    dateInput.className = 'viewer-edit-input';
    dateInput.value = initialDateInput;
    dateField.append(dateLabel, dateInput);

    const descField = document.createElement('div');
    descField.className = 'viewer-edit-field';
    const descLabel = document.createElement('label');
    descLabel.htmlFor = 'viewer-edit-description';
    descLabel.textContent = '描述';
    const descInput = document.createElement('textarea');
    descInput.id = 'viewer-edit-description';
    descInput.name = 'description';
    descInput.rows = 3;
    descInput.maxLength = 2000;
    descInput.className = 'viewer-edit-textarea';
    descInput.placeholder = '添加照片备注或描述…';
    descInput.value = initialDesc;
    descField.append(descLabel, descInput);

    const errEl = document.createElement('p');
    errEl.className = 'viewer-info-error';
    errEl.setAttribute('role', 'alert');
    errEl.setAttribute('aria-live', 'polite');
    errEl.hidden = true;

    const actions = document.createElement('div');
    actions.className = 'viewer-edit-actions';
    const saveBtn = document.createElement('button');
    saveBtn.type = 'submit';
    saveBtn.id = 'viewer-edit-save-btn';
    saveBtn.className = 'btn btn-primary btn-sm';
    saveBtn.textContent = '保存';
    actions.appendChild(saveBtn);

    dateInput.addEventListener('input', () => {
      dateInput.removeAttribute('aria-invalid');
      errEl.hidden = true;
    });
    descInput.addEventListener('input', () => {
      descInput.removeAttribute('aria-invalid');
      errEl.hidden = true;
    });

    form.addEventListener('submit', async (event) => {
      event.preventDefault();
      const api = getApi();
      errEl.hidden = true;
      dateInput.removeAttribute('aria-invalid');
      descInput.removeAttribute('aria-invalid');

      const patch = {};
      const nextDateInput = dateInput.value.trim();
      if (nextDateInput !== initialDateInput) {
        const rfc = formatLocalDateTimeWithOffset(nextDateInput);
        if (!rfc) {
          errEl.textContent = '请输入有效的拍摄时间';
          errEl.hidden = false;
          dateInput.setAttribute('aria-invalid', 'true');
          dateInput.focus();
          return;
        }
        patch.dateTimeOriginal = rfc;
      }

      const nextDesc = descInput.value;
      if (nextDesc !== initialDesc) {
        if (Array.from(nextDesc).length > 2000) {
          errEl.textContent = '描述不能超过 2000 个字符';
          errEl.hidden = false;
          descInput.setAttribute('aria-invalid', 'true');
          descInput.focus();
          return;
        }
        patch.description = nextDesc;
      }

      if (Object.keys(patch).length === 0) {
        api?.toast?.('没有需要保存的改动');
        return;
      }

      saveBtn.disabled = true;
      saveBtn.textContent = '保存中…';
      try {
        const lib = api?.library || defaultLibrary;
        const updated = await lib.updateAssetMetadata(detail.id, patch);
        const prevAlbums = Array.isArray(detail._albums) ? detail._albums : [];
        const nextDetail = updated && typeof updated === 'object' ? { ...updated, _albums: prevAlbums } : {
          ...detail,
          exifInfo: {
            ...ex,
            ...(Object.prototype.hasOwnProperty.call(patch, 'dateTimeOriginal') ? { dateTimeOriginal: patch.dateTimeOriginal } : {}),
            ...(Object.prototype.hasOwnProperty.call(patch, 'description') ? { description: patch.description || null } : {}),
          },
          _albums: prevAlbums,
        };
        detailCache.set(detail.id, nextDetail);

        const item = getCurrentItem();
        if (item && item.id === detail.id) {
          if (nextDetail.fileCreatedAt) item.fileCreatedAt = nextDetail.fileCreatedAt;
          if (nextDetail.localDateTime) {
            const tzMatch = /([+-])(\d{2}):(\d{2})$/.exec(nextDetail.localDateTime);
            if (tzMatch) {
              const sign = tzMatch[1] === '-' ? -1 : 1;
              item.localOffsetHours = sign * (Number(tzMatch[2]) + Number(tzMatch[3]) / 60);
            } else {
              item.localOffsetHours = 0;
            }
          }
        }
        api?.toast?.('已保存');
        if (getCurrentItem()?.id === detail.id && infoOpen) {
          render(nextDetail);
        }
      } catch (err) {
        errEl.textContent = err.message || '保存失败';
        errEl.hidden = false;
      } finally {
        saveBtn.disabled = false;
        saveBtn.textContent = '保存';
      }
    });

    form.append(dateField, descField, errEl, actions);
    section.append(heading, form);
    return section;
  }

  function render(detail) {
    if (!detail) return;

    const api = getApi();
    const ex = detail.exifInfo || {};
    const frag = document.createDocumentFragment();

    const basicRows = [];
    if (detail.originalFileName) basicRows.push(['文件名', detail.originalFileName]);
    if (detail.externalLibrary) basicRows.push(['来源', `外部只读图库（${detail.externalLibrary}）`]);
    if (detail.externalLibrary && detail.originalPath) basicRows.push(['相对路径', detail.originalPath]);
    const taken = formatDateTime(ex.dateTimeOriginal || detail.localDateTime || detail.fileCreatedAt);
    if (taken) basicRows.push(['拍摄日期', taken]);

    const w = Number(detail.width || ex.exifImageWidth);
    const h = Number(detail.height || ex.exifImageHeight);
    if (w > 0 && h > 0) basicRows.push(['分辨率', `${w} × ${h}`]);

    const sizeBytes = Number(ex.fileSizeInByte);
    if (Number.isFinite(sizeBytes) && sizeBytes > 0) {
      basicRows.push(['文件大小', formatBytes(sizeBytes)]);
    }
    if (detail.type === 'VIDEO' && detail.duration !== null && detail.duration !== undefined) {
      const dur = formatDuration(detail.duration);
      if (dur) basicRows.push(['时长', dur]);
    }
    if (detail.originalMimeType) basicRows.push(['类型', detail.originalMimeType]);
    if (detail.livePhotoVideoId) basicRows.push(['格式', '实况照片']);
    if (detail.isTrashed && ex.description) basicRows.push(['描述', ex.description]);

    if (basicRows.length) {
      frag.appendChild(buildInfoSection('基本信息', basicRows));
    }

    const caps = getCaps();
    if (detail.isEdited) {
      frag.appendChild(buildEditedSection(detail, caps));
    }
    if (!detail.isTrashed && caps.canEdit) {
      frag.appendChild(buildMetadataEditSection(detail));
    }

    const exifRows = [];
    const camera = joinCameraName(ex.make, ex.model);
    if (camera) exifRows.push(['相机', camera]);
    if (ex.lensModel) exifRows.push(['镜头', ex.lensModel]);

    const fNum = Number(ex.fNumber);
    if (Number.isFinite(fNum) && fNum > 0) {
      exifRows.push(['光圈', `f/${formatCompactNumber(fNum)}`]);
    }
    if (ex.exposureTime) {
      exifRows.push(['快门', `${String(ex.exposureTime).replace(/\s*s$/i, '')} s`]);
    }
    const iso = Number(ex.iso);
    if (Number.isFinite(iso) && iso > 0) {
      exifRows.push(['ISO', String(Math.round(iso))]);
    }
    const focal = Number(ex.focalLength);
    if (Number.isFinite(focal) && focal > 0) {
      exifRows.push(['焦距', `${formatCompactNumber(focal)} mm`]);
    }
    const lat = ex.latitude;
    const lon = ex.longitude;
    if (typeof lat === 'number' && typeof lon === 'number' && Number.isFinite(lat) && Number.isFinite(lon)) {
      exifRows.push(['坐标', `${lat.toFixed(5)}, ${lon.toFixed(5)}`]);
    }

    if (exifRows.length) {
      frag.appendChild(buildInfoSection('拍摄参数', exifRows));
    } else {
      const note = document.createElement('p');
      note.className = 'viewer-info-note';
      note.textContent = '暂无 EXIF 拍摄参数';
      frag.appendChild(note);
    }

    if (!detail.isTrashed && detail.visibility !== 'locked' && caps.canEdit) {
      const albumSection = document.createElement('section');
      albumSection.className = 'viewer-info-section';

      const heading = document.createElement('h3');
      heading.className = 'viewer-info-heading';
      heading.textContent = '所属相册';
      albumSection.appendChild(heading);

      const albums = Array.isArray(detail._albums) ? detail._albums : [];
      if (albums.length > 0) {
        const chips = document.createElement('div');
        chips.className = 'viewer-album-chips';
        for (const al of albums) {
          const chip = document.createElement('a');
          chip.className = 'viewer-album-chip';
          chip.href = `/albums/${encodeURIComponent(al.id)}`;
          chip.textContent = al.albumName;
          chip.addEventListener('click', (event) => {
            if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
            event.preventDefault();
            closeDialog();
            getApi()?.navigate?.(`/albums/${encodeURIComponent(al.id)}`);
          });
          chips.appendChild(chip);
        }
        albumSection.appendChild(chips);
      } else {
        const none = document.createElement('p');
        none.className = 'viewer-info-note';
        none.textContent = '未加入任何相册';
        albumSection.appendChild(none);
      }

      const addBtn = document.createElement('button');
      addBtn.type = 'button';
      addBtn.className = 'btn btn-ghost btn-sm viewer-album-add-btn';
      addBtn.replaceChildren(icon('plus', 14), document.createTextNode('添加到相册'));
      addBtn.addEventListener('click', () => onAddToAlbum?.());
      albumSection.appendChild(addBtn);

      frag.appendChild(albumSection);

      const tagSection = document.createElement('section');
      tagSection.className = 'viewer-info-section viewer-tags-section';

      const tagHeading = document.createElement('h3');
      tagHeading.className = 'viewer-info-heading';
      tagHeading.textContent = '标签';
      tagSection.appendChild(tagHeading);

      const tags = Array.isArray(detail.tags) ? detail.tags : [];
      if (tags.length > 0) {
        const chips = document.createElement('div');
        chips.className = 'viewer-album-chips viewer-tag-chips';
        for (const tg of tags) {
          const chip = document.createElement('span');
          chip.className = 'viewer-tag-chip';
          chip.dataset.tagId = tg.id;

          const link = document.createElement('a');
          link.className = 'viewer-tag-chip-link';
          link.href = `/tags/${encodeURIComponent(tg.id)}`;
          link.textContent = tg.value;
          link.addEventListener('click', (event) => {
            if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
            event.preventDefault();
            closeDialog();
            getApi()?.navigate?.(`/tags/${encodeURIComponent(tg.id)}`);
          });

          const rmBtn = document.createElement('button');
          rmBtn.type = 'button';
          rmBtn.className = 'viewer-tag-chip-remove';
          rmBtn.setAttribute('aria-label', `移除标签 ${tg.value}`);
          rmBtn.textContent = '×';
          rmBtn.addEventListener('click', async () => {
            rmBtn.disabled = true;
            try {
              const curApi = getApi();
              const lib = curApi?.library || defaultLibrary;
              await lib.untagAssets(tg.id, [detail.id]);
              detail.tags = (Array.isArray(detail.tags) ? detail.tags : []).filter((t) => t.id !== tg.id);
              detailCache.set(detail.id, detail);
              if (getCurrentItem()?.id === detail.id && infoOpen) {
                render(detail);
              }
              curApi?.toast?.(`已移除标签「${tg.value}」`);
            } catch (err) {
              getApi()?.toast?.(err.message || '移除标签失败', 'error');
              rmBtn.disabled = false;
            }
          });

          chip.append(link, rmBtn);
          chips.appendChild(chip);
        }
        tagSection.appendChild(chips);
      } else {
        const none = document.createElement('p');
        none.className = 'viewer-info-note';
        none.textContent = '暂无标签';
        tagSection.appendChild(none);
      }

      const addTagBtn = document.createElement('button');
      addTagBtn.type = 'button';
      addTagBtn.className = 'btn btn-ghost btn-sm viewer-album-add-btn viewer-tag-add-btn';
      addTagBtn.replaceChildren(icon('tag', 14), document.createTextNode('编辑标签'));
      addTagBtn.addEventListener('click', async () => {
        const changed = await getApi()?.openTagAssets?.([detail.id]);
        if (changed) {
          detailCache.delete(detail.id);
          if (getCurrentItem()?.id === detail.id && infoOpen) {
            load(detail.id);
          }
        }
      });
      tagSection.appendChild(addTagBtn);

      frag.appendChild(tagSection);
    }

    infoBody.replaceChildren(frag);
  }

  return {
    el: infoPanel,
    isOpen: () => infoOpen,
    setOpen,
    showLoading,
    load,
    abort,
    getCached: (id) => detailCache.get(id),
    setCached: (id, dto) => detailCache.set(id, dto),
    deleteCached: (id) => detailCache.delete(id),
    clearCache: () => detailCache.clear(),
    reset() {
      abort();
      detailCache.clear();
      busyRevertEdit = false;
    },
  };
}
