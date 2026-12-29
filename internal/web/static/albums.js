import {
  getAlbum,
  getAlbums,
  getTimeBuckets,
  getTimeBucket,
} from './api.js';
import { icon } from './icons.js';
import { library as defaultLibrary } from './library.js';
import { TimelineView, unpackTimeBucket } from './timeline.js';
import { assetThumbnailUrl } from './utils.js';

export function formatAlbumDateRange(startDate, endDate) {
  const fmt = (raw) => {
    if (!raw) return '';
    const d = new Date(Date.parse(raw));
    if (Number.isNaN(d.getTime())) return '';
    return `${d.getUTCFullYear()}年${d.getUTCMonth() + 1}月`;
  };
  const s = fmt(startDate);
  const e = fmt(endDate);
  if (!s && !e) return '';
  if (!s || s === e) return e || s;
  return `${s} – ${e}`;
}

export class AlbumsListView {
  #rootEl;
  #onCountChange;
  #navigate;
  #promptCreateAlbum;
  #toast;
  #active = false;
  #loaded = false;
  #dirty = true;
  #items = [];
  #scrollTop = 0;
  #abortCtrl = null;
  #reqId = 0;

  constructor(rootEl, callbacks = {}) {
    this.#rootEl = rootEl;
    this.#onCountChange = callbacks.onCountChange || (() => {});
    this.#navigate = callbacks.navigate || (() => {});
    this.#promptCreateAlbum = callbacks.promptCreateAlbum || (() => {});
    this.#toast = callbacks.toast || (() => {});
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
    this.#rootEl.hidden = true;
    this.#abort();
  }

  reset() {
    this.deactivate();
    this.#loaded = false;
    this.#dirty = true;
    this.#items = [];
    this.#scrollTop = 0;
    this.#rootEl.replaceChildren();
  }

  onLibraryEvent(event) {
    if (!event) return;
    switch (event.type) {
      case 'album:metaUpdated':
      case 'album:membershipChanged':
      case 'album:deleted':
      case 'assets:trashed':
      case 'assets:purged':
      case 'assets:restored':
      case 'library:scanned':
        this.#dirty = true;
        if (this.#active) {
          this.#load();
        }
        return;
      case 'assets:patched':
        if (event.patch?.visibility === 'locked') {
          this.#dirty = true;
          if (this.#active) {
            this.#load();
          }
          return;
        }
        if (event.patch?.thumbRev && Array.isArray(event.ids) && event.ids.length > 0) {
          const idSet = new Set(event.ids);
          for (const album of this.#items) {
            if (!album?.albumThumbnailAssetId || !idSet.has(album.albumThumbnailAssetId)) continue;
            const img = this.#rootEl.querySelector(`.album-card-link[data-album-id="${CSS.escape(album.id)}"] img.album-card-cover`);
            if (img) {
              img.src = assetThumbnailUrl(album.albumThumbnailAssetId, 'thumbnail', {
                c: event.patch.thumbVer,
                rev: event.patch.thumbRev,
              });
            }
          }
        }
        return;
      default:
        return;
    }
  }

  #abort() {
    this.#reqId++;
    if (this.#abortCtrl) {
      this.#abortCtrl.abort();
      this.#abortCtrl = null;
    }
  }

  async #load() {
    this.#abort();
    const reqId = this.#reqId;
    const ctrl = new AbortController();
    this.#abortCtrl = ctrl;
    const wasLoaded = this.#loaded;

    if (!wasLoaded) {
      this.#scrollTop = 0;
      const loading = document.createElement('div');
      loading.className = 'state-box';
      const lp = document.createElement('p');
      lp.textContent = '正在加载相册…';
      loading.appendChild(lp);
      this.#rootEl.replaceChildren(loading);
    }

    let albums;
    try {
      albums = await getAlbums({ signal: ctrl.signal });
    } catch (err) {
      if (ctrl.signal.aborted || reqId !== this.#reqId) return;
      if (wasLoaded && this.#rootEl.childElementCount > 0) {
        this.#toast(err.message || '加载相册失败', 'error');
        return;
      }
      const errBox = document.createElement('div');
      errBox.className = 'state-box state-error';
      const ep = document.createElement('p');
      ep.textContent = err.message || '加载相册失败';
      errBox.appendChild(ep);
      this.#rootEl.replaceChildren(errBox);
      return;
    }
    if (ctrl.signal.aborted || reqId !== this.#reqId || !this.#active) return;

    const items = Array.isArray(albums) ? albums : [];
    this.#items = items;
    this.#loaded = true;
    this.#dirty = false;
    this.#onCountChange(items.length);

    if (items.length === 0) {
      const empty = document.createElement('div');
      empty.className = 'state-box state-empty';
      empty.appendChild(icon('albums', 36));
      const p = document.createElement('p');
      p.textContent = '还没有相册';
      const btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'btn btn-primary btn-sm';
      btn.textContent = '新建相册';
      btn.addEventListener('click', () => this.#promptCreateAlbum());
      empty.append(p, btn);
      this.#rootEl.replaceChildren(empty);
      if (wasLoaded) {
        window.scrollTo({ top: this.#scrollTop, behavior: 'instant' });
      }
      return;
    }

    const grid = document.createElement('div');
    grid.className = 'albums-grid';
    for (const album of items) {
      const link = document.createElement('a');
      link.href = `/albums/${encodeURIComponent(album.id)}`;
      link.className = 'album-card-link';
      link.dataset.albumId = album.id;
      link.addEventListener('click', (event) => {
        if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
        event.preventDefault();
        this.#navigate(`/albums/${encodeURIComponent(album.id)}`);
      });

      const card = document.createElement('article');
      card.className = 'album-card';

      if (album.albumThumbnailAssetId) {
        const img = document.createElement('img');
        img.className = 'album-card-cover';
        img.src = assetThumbnailUrl(album.albumThumbnailAssetId);
        img.alt = '';
        img.loading = 'lazy';
        img.decoding = 'async';
        card.appendChild(img);
      } else {
        const placeholder = document.createElement('div');
        placeholder.className = 'media album-card-placeholder';
        placeholder.appendChild(icon('photos', 32));
        card.appendChild(placeholder);
      }

      const title = document.createElement('h2');
      title.className = 'album-card-title';
      title.textContent = album.albumName;
      card.appendChild(title);

      const metaParts = [`${Number(album.assetCount) || 0} 项`];
      const range = formatAlbumDateRange(album.startDate, album.endDate);
      if (range) metaParts.push(range);
      if (album.isPinned) metaParts.push('已置顶');

      const meta = document.createElement('p');
      meta.className = 'album-card-meta';
      meta.textContent = metaParts.join(' · ');
      card.appendChild(meta);

      link.appendChild(card);
      grid.appendChild(link);
    }

    this.#rootEl.replaceChildren(grid);
    if (wasLoaded) {
      window.scrollTo({ top: this.#scrollTop, behavior: 'instant' });
    }
  }
}

export class AlbumDetailView {
  #rootEl;
  #headerEl;
  #timeline;
  #onTitleChange;
  #onAlbumNotFound;
  #toast;
  #cache = new Map();
  #albumId = '';
  #activeAlbum = null;
  #active = false;
  #reqId = 0;
  #abortCtrl = null;

  constructor(rootEl, headerEl, callbacks = {}) {
    this.#rootEl = rootEl;
    this.#headerEl = headerEl;
    this.#onTitleChange = callbacks.onTitleChange || (() => {});
    this.#onAlbumNotFound = callbacks.onAlbumNotFound || (() => {});
    this.#toast = callbacks.toast || (() => {});

    this.#timeline = new TimelineView(rootEl, {
      mode: 'album',
      onOpenAsset: callbacks.onOpenAsset,
      onSelectionChange: callbacks.onSelectionChange,
      onCountChange: callbacks.onCountChange,
    });
  }

  getActiveAlbum() {
    return this.#active ? this.#activeAlbum : null;
  }

  enterSelectMode() {
    this.#timeline.enterSelectMode();
  }

  clearSelection() {
    this.#timeline.clearSelection();
  }

  getSelectedIds() {
    return this.#timeline.getSelectedIds();
  }

  getFlatAssetList() {
    return this.#timeline.getFlatAssetList();
  }

  activate(params = {}) {
    const albumId = params.albumId || this.#albumId;
    if (!albumId) return;

    this.#active = true;
    const isSwitch = albumId !== this.#albumId;
    this.#albumId = albumId;

    const cached = this.#cache.get(albumId);
    if (cached) {
      this.#activeAlbum = cached;
      this.#onTitleChange(cached.albumName);
      this.#renderHeader(cached);
      this.#timeline.setAlbum(albumId, cached.order || 'desc');
      this.#timeline.activate();
      return;
    }

    if (isSwitch || !this.#activeAlbum || this.#activeAlbum.id !== albumId) {
      this.#activeAlbum = { id: albumId, albumName: '相册', description: null, order: 'desc', isPinned: false };
      this.#onTitleChange('相册');
      this.#renderHeader(null);
      this.#timeline.setAlbum(albumId, 'desc');
    }

    this.#timeline.activate();
    this.#refreshDetail(albumId).then((album) => {
      if (!this.#active || !album || this.#albumId !== album.id) return;
      if (album.order) {
        this.#timeline.setAlbum(album.id, album.order);
        this.#timeline.activate();
      }
    });
  }

  deactivate() {
    this.#active = false;
    this.#abortDetail();
    this.#headerEl.hidden = true;
    this.#timeline.deactivate();
  }

  reset() {
    this.#active = false;
    this.#abortDetail();
    this.#albumId = '';
    this.#activeAlbum = null;
    this.#cache.clear();
    this.#headerEl.hidden = true;
    this.#headerEl.replaceChildren();
    this.#timeline.reset();
  }

  onLibraryEvent(event) {
    if (!event) return;
    switch (event.type) {
      case 'album:metaUpdated': {
        if (event.created || !event.albumId) return;
        const { albumId, album } = event;
        const prevOrder = this.#cache.get(albumId)?.order
          || (albumId === this.#albumId ? this.#activeAlbum?.order : undefined);
        if (album) {
          this.#cache.set(albumId, album);
          if (albumId === this.#albumId) {
            this.#abortDetail();
            this.#activeAlbum = album;
            if (this.#active) {
              this.#onTitleChange(album.albumName);
              this.#renderHeader(album);
            }
            if (album.order && prevOrder && album.order !== prevOrder) {
              this.#timeline.setAlbum(albumId, album.order);
              if (this.#active) {
                this.#timeline.activate();
              }
            }
          }
          return;
        }
        this.#cache.delete(albumId);
        if (this.#active && albumId === this.#albumId) {
          this.#refreshDetail(albumId);
        }
        return;
      }
      case 'album:membershipChanged': {
        const { albumId, addedIds = [], removedIds = [] } = event;
        if (!albumId) return;
        this.#cache.delete(albumId);
        if (albumId !== this.#albumId) return;
        if (this.#active) {
          this.#refreshDetail(albumId);
        }
        if (addedIds.length > 0) {
          this.#timeline.invalidate();
        } else if (removedIds.length > 0) {
          this.#timeline.removeAssets(removedIds);
        }
        return;
      }
      case 'album:deleted': {
        const { albumId } = event;
        this.#cache.delete(albumId);
        if (albumId === this.#albumId) {
          this.#abortDetail();
          this.#albumId = '';
          this.#activeAlbum = null;
          this.#headerEl.hidden = true;
          this.#headerEl.replaceChildren();
          this.#timeline.reset();
        }
        return;
      }
      case 'assets:trashed':
      case 'assets:purged':
      case 'assets:restored':
      case 'library:scanned':
        this.#cache.clear();
        this.#timeline.onLibraryEvent(event);
        if (this.#active && this.#albumId && event.type !== 'assets:restored' && event.type !== 'library:scanned') {
          this.#refreshDetail(this.#albumId);
        }
        return;
      case 'assets:patched':
        this.#timeline.onLibraryEvent(event);
        return;
      default:
        return;
    }
  }

  #abortDetail() {
    this.#reqId++;
    if (this.#abortCtrl) {
      this.#abortCtrl.abort();
      this.#abortCtrl = null;
    }
  }

  #renderHeader(album) {
    if (!album) {
      this.#headerEl.hidden = true;
      this.#headerEl.replaceChildren();
      return;
    }
    const parts = [];
    if (album.description) {
      const desc = document.createElement('p');
      desc.className = 'album-detail-desc';
      desc.textContent = album.description;
      parts.push(desc);
    }
    const range = formatAlbumDateRange(album.startDate, album.endDate);
    const metaItems = [];
    if (range) metaItems.push(range);
    if (album.isPinned) metaItems.push('已置顶');
    if (metaItems.length) {
      const meta = document.createElement('p');
      meta.className = 'album-detail-meta';
      meta.textContent = metaItems.join(' · ');
      parts.push(meta);
    }
    this.#headerEl.hidden = parts.length === 0;
    this.#headerEl.replaceChildren(...parts);
  }

  async #refreshDetail(albumId) {
    this.#abortDetail();
    const reqId = this.#reqId;
    const ctrl = new AbortController();
    this.#abortCtrl = ctrl;
    try {
      const album = await getAlbum(albumId, { signal: ctrl.signal });
      if (ctrl.signal.aborted || reqId !== this.#reqId) return null;
      this.#cache.set(album.id, album);
      if (this.#albumId === album.id) {
        this.#activeAlbum = album;
        if (this.#active) {
          this.#onTitleChange(album.albumName);
          this.#renderHeader(album);
        }
      }
      return album;
    } catch (err) {
      if (ctrl.signal.aborted || reqId !== this.#reqId) return null;
      if (err.status === 404) {
        this.#cache.delete(albumId);
        this.#onAlbumNotFound(albumId);
        return null;
      }
      this.#toast(err.message || '加载相册详情失败', 'error');
      return null;
    }
  }
}

export function openAlbumFormDialog({ mode = 'create', album = null, appApi, library = defaultLibrary }) {
  const dialog = document.getElementById('album-form-dialog');
  const titleEl = document.getElementById('album-form-title');
  const form = document.getElementById('album-form');
  const nameInput = document.getElementById('album-name-input');
  const descInput = document.getElementById('album-desc-input');
  const orderRow = document.getElementById('album-order-row');
  const orderSelect = document.getElementById('album-order-select');
  const pinRow = document.getElementById('album-pin-row');
  const pinInput = document.getElementById('album-pin-input');
  const errEl = document.getElementById('album-form-error');
  const submitBtn = document.getElementById('album-form-submit');

  const isEdit = mode === 'edit' && album;
  titleEl.textContent = isEdit ? '编辑相册' : '新建相册';
  submitBtn.textContent = isEdit ? '保存' : '创建';
  nameInput.value = isEdit ? (album.albumName || '') : '';
  descInput.value = isEdit ? (album.description || '') : '';
  orderRow.hidden = !isEdit;
  pinRow.hidden = !isEdit;
  if (isEdit) {
    orderSelect.value = album.order === 'asc' ? 'asc' : 'desc';
    pinInput.checked = Boolean(album.isPinned);
  }
  errEl.hidden = true;
  errEl.textContent = '';

  return new Promise((resolve) => {
    let settled = false;
    const finish = (val) => {
      if (settled) return;
      settled = true;
      form.removeEventListener('submit', onSubmit);
      dialog.removeEventListener('close', onClose);
      resolve(val);
    };

    const onClose = () => {
      dialog.returnValue = '';
      finish(null);
    };

    const onSubmit = async (event) => {
      if (event.submitter?.value === 'cancel') return;
      event.preventDefault();
      const name = nameInput.value.trim();
      if (!name) {
        errEl.textContent = '请输入相册名称';
        errEl.hidden = false;
        nameInput.focus();
        return;
      }
      errEl.hidden = true;
      submitBtn.disabled = true;
      try {
        const desc = descInput.value.trim();
        let saved;
        if (isEdit) {
          saved = await library.updateAlbum(album.id, {
            albumName: name,
            description: desc ? desc : null,
            order: orderSelect.value === 'asc' ? 'asc' : 'desc',
            isPinned: pinInput.checked,
          });
          appApi?.toast?.('相册已更新');
        } else {
          saved = await library.createAlbum({
            albumName: name,
            description: desc ? desc : null,
          });
          appApi?.toast?.('已创建相册');
        }
        dialog.returnValue = '';
        dialog.close();
        finish(saved);
      } catch (err) {
        errEl.textContent = err.message || '保存失败';
        errEl.hidden = false;
      } finally {
        submitBtn.disabled = false;
      }
    };

    form.addEventListener('submit', onSubmit);
    dialog.addEventListener('close', onClose);
    dialog.showModal();
    nameInput.focus();
  });
}

export async function openAddToAlbumDialog(assetIds, appApi, library = defaultLibrary) {
  const ids = Array.isArray(assetIds) ? assetIds.filter(Boolean) : [];
  if (!ids.length) return false;

  const dialog = document.getElementById('add-to-album-dialog');
  const listEl = document.getElementById('add-to-album-list');
  const newNameInput = document.getElementById('quick-album-name');
  const createBtn = document.getElementById('quick-album-create-btn');
  const confirmBtn = document.getElementById('add-to-album-confirm-btn');
  const errEl = document.getElementById('add-to-album-error');
  const subtitle = document.getElementById('add-to-album-subtitle');

  subtitle.textContent = `勾选要将 ${ids.length} 项内容添加到的相册（可多选）`;
  newNameInput.value = '';
  errEl.hidden = true;
  errEl.textContent = '';

  const selectedAlbums = new Map();
  const syncConfirmBtn = () => {
    const n = selectedAlbums.size;
    confirmBtn.disabled = n === 0;
    confirmBtn.textContent = n > 0 ? `添加到 ${n} 本相册` : '添加到所选相册';
  };
  syncConfirmBtn();

  const loadingP = document.createElement('p');
  loadingP.className = 'dialog-note';
  loadingP.textContent = '正在加载相册…';
  listEl.replaceChildren(loadingP);

  return new Promise((resolve) => {
    let settled = false;
    const ctrl = new AbortController();

    const finish = (val) => {
      if (settled) return;
      settled = true;
      ctrl.abort();
      createBtn.removeEventListener('click', onQuickCreate);
      confirmBtn.removeEventListener('click', onConfirm);
      dialog.removeEventListener('close', onClose);
      resolve(val);
    };

    const onClose = () => {
      dialog.returnValue = '';
      finish(false);
    };

    const onQuickCreate = async () => {
      const name = newNameInput.value.trim();
      if (!name) {
        errEl.textContent = '请输入新相册名称';
        errEl.hidden = false;
        newNameInput.focus();
        return;
      }
      errEl.hidden = true;
      createBtn.disabled = true;
      try {
        const album = await library.createAlbum({ albumName: name, assetIds: ids });
        appApi?.toast?.(`已创建相册「${album.albumName}」并添加 ${ids.length} 项`);
        dialog.returnValue = '';
        dialog.close();
        finish(album);
      } catch (err) {
        errEl.textContent = err.message || '创建相册失败';
        errEl.hidden = false;
      } finally {
        createBtn.disabled = false;
      }
    };

    const onConfirm = async () => {
      const albumIds = Array.from(selectedAlbums.keys());
      if (!albumIds.length) return;
      errEl.hidden = true;
      confirmBtn.disabled = true;
      createBtn.disabled = true;
      try {
        const res = await library.addAssetsToAlbums(albumIds, ids);
        if (!res?.success) {
          const msg = res?.error === 'no_permission'
            ? '所选内容包含锁定或无权访问的照片'
            : '部分相册或照片不存在或已删除';
          errEl.textContent = msg;
          errEl.hidden = false;
          syncConfirmBtn();
          createBtn.disabled = false;
          return;
        }
        if (albumIds.length === 1) {
          const onlyName = selectedAlbums.get(albumIds[0]) || '相册';
          appApi?.toast?.(`已添加到「${onlyName}」（${ids.length} 项）`);
        } else {
          appApi?.toast?.(`已将 ${ids.length} 项添加到 ${albumIds.length} 本相册`);
        }
        dialog.returnValue = '';
        dialog.close();
        finish(true);
      } catch (err) {
        errEl.textContent = err.message || '添加到相册失败';
        errEl.hidden = false;
        syncConfirmBtn();
        createBtn.disabled = false;
      }
    };

    createBtn.addEventListener('click', onQuickCreate);
    confirmBtn.addEventListener('click', onConfirm);
    dialog.addEventListener('close', onClose);
    dialog.showModal();

    getAlbums({ signal: ctrl.signal })
      .then((albums) => {
        if (ctrl.signal.aborted) return;
        const items = Array.isArray(albums) ? albums : [];
        if (items.length === 0) {
          const empty = document.createElement('p');
          empty.className = 'dialog-note';
          empty.textContent = '暂无已有相册，可在上方直接新建。';
          listEl.replaceChildren(empty);
          return;
        }
        const frag = document.createDocumentFragment();
        for (const album of items) {
          const label = document.createElement('label');
          label.className = 'album-picker-item album-picker-check-item';
          const inputId = `album-pick-${album.id}`;
          label.htmlFor = inputId;

          const checkbox = document.createElement('input');
          checkbox.type = 'checkbox';
          checkbox.id = inputId;
          checkbox.className = 'album-picker-check';
          checkbox.value = album.id;
          checkbox.addEventListener('change', () => {
            if (checkbox.checked) {
              selectedAlbums.set(album.id, album.albumName);
              label.classList.add('is-selected');
            } else {
              selectedAlbums.delete(album.id);
              label.classList.remove('is-selected');
            }
            syncConfirmBtn();
          });

          const thumbWrap = document.createElement('span');
          thumbWrap.className = 'album-picker-thumb';
          if (album.albumThumbnailAssetId) {
            const img = document.createElement('img');
            img.src = assetThumbnailUrl(album.albumThumbnailAssetId);
            img.alt = '';
            thumbWrap.appendChild(img);
          } else {
            thumbWrap.appendChild(icon('albums', 18));
          }

          const info = document.createElement('span');
          info.className = 'album-picker-info';
          const nameEl = document.createElement('span');
          nameEl.className = 'album-picker-name';
          nameEl.textContent = album.albumName;
          const countEl = document.createElement('span');
          countEl.className = 'album-picker-count';
          countEl.textContent = `${Number(album.assetCount) || 0} 项`;
          info.append(nameEl, countEl);

          label.append(checkbox, thumbWrap, info);
          frag.appendChild(label);
        }
        listEl.replaceChildren(frag);
      })
      .catch((err) => {
        if (ctrl.signal.aborted) return;
        const p = document.createElement('p');
        p.className = 'form-error';
        p.textContent = err.message || '加载相册失败';
        listEl.replaceChildren(p);
      });
  });
}

export async function openAddPhotosDialog(albumId, appApi, library = defaultLibrary) {
  const dialog = document.getElementById('add-photos-dialog');
  const gridEl = document.getElementById('add-photos-grid');
  const confirmBtn = document.getElementById('add-photos-confirm-btn');
  const errEl = document.getElementById('add-photos-error');

  const selected = new Set();
  confirmBtn.disabled = true;
  confirmBtn.textContent = '添加';
  errEl.hidden = true;
  errEl.textContent = '';

  const loadingP = document.createElement('p');
  loadingP.className = 'dialog-note';
  loadingP.textContent = '正在加载照片…';
  gridEl.replaceChildren(loadingP);

  return new Promise((resolve) => {
    let settled = false;
    const ctrl = new AbortController();

    const finish = (val) => {
      if (settled) return;
      settled = true;
      ctrl.abort();
      confirmBtn.removeEventListener('click', onConfirm);
      dialog.removeEventListener('close', onClose);
      resolve(val);
    };

    const onClose = () => {
      dialog.returnValue = '';
      finish(false);
    };

    const onConfirm = async () => {
      const ids = Array.from(selected);
      if (!ids.length) return;
      confirmBtn.disabled = true;
      errEl.hidden = true;
      try {
        const results = await library.addAlbumAssets(albumId, ids);
        const added = Array.isArray(results) ? results.filter((r) => r.success).length : 0;
        appApi?.toast?.(added > 0 ? `已添加 ${added} 项到相册` : '所选内容已在相册中');
        dialog.returnValue = '';
        dialog.close();
        finish(added > 0);
      } catch (err) {
        errEl.textContent = err.message || '添加失败';
        errEl.hidden = false;
        confirmBtn.disabled = false;
      }
    };

    confirmBtn.addEventListener('click', onConfirm);
    dialog.addEventListener('close', onClose);
    dialog.showModal();

    (async () => {
      const buckets = await getTimeBuckets({ visibility: 'timeline', order: 'desc', signal: ctrl.signal });
      const list = Array.isArray(buckets) ? buckets.slice(0, 6) : [];
      const assets = [];
      for (const b of list) {
        if (assets.length >= 120 || ctrl.signal.aborted) break;
        const dto = await getTimeBucket(b.timeBucket, { visibility: 'timeline', order: 'desc', signal: ctrl.signal });
        assets.push(...unpackTimeBucket(dto));
      }
      if (ctrl.signal.aborted) return;
      if (assets.length === 0) {
        const p = document.createElement('p');
        p.className = 'dialog-note';
        p.textContent = '暂无可添加的照片或视频';
        gridEl.replaceChildren(p);
        return;
      }
      const frag = document.createDocumentFragment();
      for (const item of assets.slice(0, 120)) {
        const label = document.createElement('label');
        label.className = 'photo-picker-tile';

        const checkbox = document.createElement('input');
        checkbox.type = 'checkbox';
        checkbox.className = 'photo-picker-check';
        checkbox.value = item.id;
        checkbox.addEventListener('change', () => {
          if (checkbox.checked) {
            selected.add(item.id);
          } else {
            selected.delete(item.id);
          }
          confirmBtn.disabled = selected.size === 0;
          confirmBtn.textContent = selected.size > 0 ? `添加 (${selected.size})` : '添加';
        });

        const img = document.createElement('img');
        img.src = assetThumbnailUrl(item.id, 'thumbnail', { c: item.thumbVer });
        img.alt = item.isImage ? '照片' : '视频';
        img.loading = 'lazy';

        label.append(checkbox, img);
        frag.appendChild(label);
      }
      gridEl.replaceChildren(frag);
    })().catch((err) => {
      if (ctrl.signal.aborted) return;
      const p = document.createElement('p');
      p.className = 'form-error';
      p.textContent = err.message || '加载照片失败';
      gridEl.replaceChildren(p);
    });
  });
}
