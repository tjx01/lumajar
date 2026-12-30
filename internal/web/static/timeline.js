import { getTimeBuckets, getTimeBucket } from './api.js';
import {
  AssetGrid,
  GRID_GAP,
  targetRowHeight,
  renderMessage,
  renderEmpty,
} from './grid.js';

export { formatDuration } from './grid.js';

export function unpackTimeBucket(dto) {
  if (!dto || !Array.isArray(dto.id)) return [];
  const n = dto.id.length;
  const items = new Array(n);
  for (let i = 0; i < n; i++) {
    const rawRatio = Number(dto.ratio?.[i]);
    const ratio = Number.isFinite(rawRatio) && rawRatio > 0 ? rawRatio : 1;
    items[i] = {
      id: dto.id[i],
      isImage: Boolean(dto.isImage?.[i]),
      isFavorite: Boolean(dto.isFavorite?.[i]),
      isTrashed: Boolean(dto.isTrashed?.[i]),
      fileCreatedAt: dto.fileCreatedAt?.[i] || '',
      createdAt: dto.createdAt?.[i] || '',
      localOffsetHours: Number(dto.localOffsetHours?.[i]) || 0,
      ownerId: dto.ownerId?.[i] || '',
      ratio,
      duration: dto.duration?.[i] ?? null,
      thumbhash: dto.thumbhash?.[i] ?? null,
      thumbVer: typeof dto.thumbVer?.[i] === 'string' ? dto.thumbVer[i] : null,
      livePhotoVideoId: dto.livePhotoVideoId?.[i] ?? null,
      projectionType: dto.projectionType?.[i] ?? null,
      stack: Array.isArray(dto.stack?.[i]) && dto.stack[i].length === 2 ? dto.stack[i] : null,
      visibility: dto.visibility?.[i] || 'timeline',
    };
  }
  return items;
}

function monthLabel(timeBucket) {
  const m = /^(\d{4})-(\d{2})/.exec(timeBucket);
  if (!m) return timeBucket;
  return `${m[1]}年${Number(m[2])}月`;
}

export class TimelineView {
  #rootEl;
  #mode;
  #albumId;
  #tagId;
  #order;
  #onCountChange;
  #onForbidden;
  #active = false;
  #loaded = false;
  #loading = false;
  #dirty = false;
  #scrollTop = 0;
  #abortCtrl = null;
  #observer = null;
  #buckets = [];
  #totalCount = 0;
  #grid;

  constructor(rootEl, callbacks = {}) {
    this.#rootEl = rootEl;
    this.#mode = callbacks.mode || 'photos';
    this.#albumId = callbacks.albumId || '';
    this.#tagId = callbacks.tagId || '';
    this.#order = callbacks.order || 'desc';
    this.#onCountChange = callbacks.onCountChange || (() => {});
    this.#onForbidden = callbacks.onForbidden || null;

    this.#grid = new AssetGrid(rootEl, {
      onOpenAsset: callbacks.onOpenAsset,
      onSelectionChange: callbacks.onSelectionChange,
      getFlatItems: () => this.getFlatAssetList(),
      onResize: (nextWidth) => this.#relayoutBuckets(nextWidth),
    });
  }

  activate() {
    const wasActive = this.#active;
    this.#active = true;
    this.#grid.setActive(true);
    this.#rootEl.hidden = false;

    if (this.#dirty || (!this.#loaded && !this.#loading)) {
      this.#load();
      return;
    }

    if (this.#loaded) {
      const nextWidth = this.#grid.syncWidthOnActivate();
      if (nextWidth) {
        this.#relayoutBuckets(nextWidth);
      }
    }

    this.#emitCount();
    this.#grid.emitSelection();

    if (!wasActive) {
      window.scrollTo({ top: this.#scrollTop, behavior: 'instant' });
    }
  }

  deactivate() {
    if (!this.#active) {
      this.#rootEl.hidden = true;
      return;
    }
    this.#scrollTop = window.scrollY || document.documentElement.scrollTop || 0;
    this.#grid.clearSelection();
    this.#active = false;
    this.#grid.setActive(false);
    this.#rootEl.hidden = true;
  }

  reset() {
    this.#clearData();
    this.#active = false;
    this.#grid.setActive(false);
    this.#loaded = false;
    this.#loading = false;
    this.#dirty = false;
    this.#scrollTop = 0;
    this.#rootEl.hidden = true;
    this.#rootEl.replaceChildren();
  }

  onLibraryEvent(event) {
    if (!event) return;
    switch (event.type) {
      case 'assets:patched': {
        const { ids, patch } = event;
        if (!Array.isArray(ids) || !ids.length || !patch) return;
        const hasDate = Object.prototype.hasOwnProperty.call(patch, 'dateTimeOriginal')
          || Object.prototype.hasOwnProperty.call(patch, 'fileCreatedAt');
        if (hasDate) {
          this.#invalidate();
          return;
        }
        if (Object.prototype.hasOwnProperty.call(patch, 'visibility')) {
          if (this.#mode === 'locked') {
            if (patch.visibility === 'locked') {
              this.#invalidate();
            } else {
              const removed = this.#removeAssets(ids);
              this.#markDirtyIfPartial(removed, ids.length);
            }
            return;
          }
          if (patch.visibility === 'locked') {
            const removed = this.#removeAssets(ids);
            this.#markDirtyIfPartial(removed, ids.length);
            return;
          }
          if (this.#mode === 'photos' || this.#mode === 'favorites') {
            if (patch.visibility === 'timeline') {
              this.#invalidate();
            } else {
              const removed = this.#removeAssets(ids);
              this.#markDirtyIfPartial(removed, ids.length);
            }
            return;
          }
          if (this.#mode === 'archive') {
            if (patch.visibility === 'archive') {
              this.#invalidate();
            } else {
              const removed = this.#removeAssets(ids);
              this.#markDirtyIfPartial(removed, ids.length);
            }
            return;
          }
        }
        if (this.#mode === 'favorites' && Object.prototype.hasOwnProperty.call(patch, 'isFavorite')) {
          if (patch.isFavorite) {
            this.#invalidate();
          } else {
            const matched = this.#patchAssets(ids, patch);
            this.#markDirtyIfPartial(matched, ids.length);
          }
          return;
        }
        this.#patchAssets(ids, patch);
        return;
      }
      case 'assets:trashed': {
        if (this.#mode === 'trash') {
          this.#invalidate();
          return;
        }
        this.removeAssets(event.ids || []);
        return;
      }
      case 'assets:purged': {
        if (event.all) {
          this.#invalidate();
          return;
        }
        this.removeAssets(event.ids || []);
        return;
      }
      case 'assets:restored': {
        if (this.#mode === 'trash') {
          this.removeAssets(event.ids || []);
          return;
        }
        this.#invalidate();
        return;
      }
      case 'library:scanned':
      case 'library:uploaded':
      case 'stack:changed':
        this.#invalidate();
        return;
      case 'tags:changed':
      case 'assetTags:changed':
        if (this.#mode === 'tag') {
          this.#invalidate();
        }
        return;
      default:
        return;
    }
  }

  setAlbum(albumId, order = 'desc') {
    const nextOrder = order === 'asc' ? 'asc' : 'desc';
    if (this.#albumId === albumId && this.#order === nextOrder && (this.#loaded || this.#loading) && !this.#dirty) {
      return;
    }
    this.#albumId = albumId;
    this.#order = nextOrder;
    this.#clearData();
    this.#loaded = false;
    this.#loading = false;
    this.#dirty = true;
    this.#scrollTop = 0;
  }

  setTag(tagId) {
    if (this.#tagId === tagId && (this.#loaded || this.#loading) && !this.#dirty) {
      return;
    }
    this.#tagId = tagId;
    this.#clearData();
    this.#loaded = false;
    this.#loading = false;
    this.#dirty = true;
    this.#scrollTop = 0;
  }

  invalidate() {
    this.#invalidate();
  }

  removeAssets(ids) {
    if (!Array.isArray(ids) || !ids.length) return 0;
    const removed = this.#removeAssets(ids);
    this.#markDirtyIfPartial(removed, ids.length);
    return removed;
  }

  #markDirty() {
    if (this.#loaded || this.#loading) {
      this.#dirty = true;
    }
  }

  #markDirtyIfPartial(affected, expected) {
    if (this.#loading || (this.#loaded && this.#hasUnloadedBuckets() && affected < expected)) {
      this.#markDirty();
    }
  }

  #invalidate() {
    this.#markDirty();
    if (this.#active && this.#loaded) {
      this.#load();
    }
  }

  #hasUnloadedBuckets() {
    return this.#buckets.some((bucket) => bucket.state !== 'loaded');
  }

  #relayoutBuckets(width) {
    for (const bucket of this.#buckets) {
      if (bucket.state === 'loaded') {
        this.#renderBucket(bucket, width);
      } else if (bucket.bodyEl) {
        bucket.bodyEl.style.minHeight = `${this.#estimateMonthHeight(bucket.count, width)}px`;
      }
    }
  }

  async #load() {
    this.#clearData();
    this.#loading = true;
    this.#dirty = false;
    this.#loaded = false;
    this.#scrollTop = 0;

    const ctrl = new AbortController();
    this.#abortCtrl = ctrl;

    this.#rootEl.replaceChildren(renderMessage('正在加载时间轴…'));
    if (this.#active) {
      window.scrollTo({ top: 0, behavior: 'instant' });
      this.#emitCount();
      this.#grid.emitSelection();
    }

    const query = this.#queryOptions();
    let buckets;
    try {
      buckets = await getTimeBuckets({ ...query, signal: ctrl.signal });
    } catch (err) {
      if (ctrl.signal.aborted || err.name === 'AbortError') return;
      this.#loading = false;
      if (err.status === 403 && this.#onForbidden) {
        this.#onForbidden();
        return;
      }
      this.#rootEl.replaceChildren(renderMessage(err.message || '加载时间轴失败', true));
      return;
    }

    if (ctrl.signal.aborted) return;

    this.#loading = false;
    this.#loaded = true;
    this.#buckets = (Array.isArray(buckets) ? buckets : []).map((b) => ({
      timeBucket: b.timeBucket,
      count: Number(b.count) || 0,
      state: 'idle',
      items: [],
      sectionEl: null,
      bodyEl: null,
      countEl: null,
    }));

    this.#totalCount = this.#buckets.reduce((sum, b) => sum + b.count, 0);
    this.#emitCount();

    if (this.#buckets.length === 0) {
      this.#rootEl.replaceChildren(renderEmpty(this.#emptyMessage(), this.#mode === 'trash' ? 'trash' : 'photos'));
      return;
    }

    this.#rootEl.replaceChildren();
    const frag = document.createDocumentFragment();
    const width = this.#grid.measureWidth();
    this.#grid.setLastWidth(width);

    this.#observer = new IntersectionObserver(
      (entries) => {
        if (!this.#active) return;
        for (const entry of entries) {
          if (!entry.isIntersecting) continue;
          const idx = Number(entry.target.dataset.bucketIndex);
          const bucket = this.#buckets[idx];
          if (bucket && bucket.state === 'idle') {
            this.#loadBucket(bucket);
          }
        }
      },
      { rootMargin: '420px 0px' },
    );

    this.#buckets.forEach((bucket, index) => {
      const section = document.createElement('section');
      section.className = 'month-section';
      section.dataset.bucket = bucket.timeBucket;
      section.dataset.bucketIndex = String(index);

      const header = document.createElement('div');
      header.className = 'month-header';
      const title = document.createElement('h2');
      title.className = 'month-title';
      title.textContent = monthLabel(bucket.timeBucket);
      const countEl = document.createElement('span');
      countEl.className = 'month-count';
      countEl.textContent = `${bucket.count} 项`;
      header.append(title, countEl);

      const body = document.createElement('div');
      body.className = 'month-body';
      body.style.minHeight = `${this.#estimateMonthHeight(bucket.count, width)}px`;

      const placeholder = document.createElement('div');
      placeholder.className = 'month-placeholder';
      placeholder.textContent = '加载中…';
      body.appendChild(placeholder);

      section.append(header, body);
      bucket.sectionEl = section;
      bucket.bodyEl = body;
      bucket.countEl = countEl;

      frag.appendChild(section);
      this.#observer.observe(section);
    });

    this.#rootEl.appendChild(frag);
    this.#grid.observeResize();
  }

  #clearData() {
    if (this.#abortCtrl) {
      this.#abortCtrl.abort();
      this.#abortCtrl = null;
    }
    if (this.#observer) {
      this.#observer.disconnect();
      this.#observer = null;
    }
    this.#buckets = [];
    this.#totalCount = 0;
    this.#grid.clear();
  }

  #estimateMonthHeight(count, width) {
    const rowH = targetRowHeight(width);
    const estPerRow = Math.max(2, Math.floor(width / (rowH * 1.35)));
    const rows = Math.max(1, Math.ceil(count / estPerRow));
    return Math.min(2600, rows * (rowH + GRID_GAP) + 32);
  }

  async #loadBucket(bucket) {
    const ctrl = this.#abortCtrl;
    if (!ctrl || ctrl.signal.aborted) return;

    bucket.state = 'loading';
    const query = this.#queryOptions();

    try {
      const dto = await getTimeBucket(bucket.timeBucket, {
        ...query,
        signal: ctrl.signal,
      });
      if (ctrl.signal.aborted) return;

      bucket.items = unpackTimeBucket(dto);
      bucket.count = bucket.items.length;
      bucket.state = 'loaded';
      if (bucket.countEl) {
        bucket.countEl.textContent = `${bucket.count} 项`;
      }
      if (this.#observer && bucket.sectionEl) {
        this.#observer.unobserve(bucket.sectionEl);
      }
      if (bucket.items.length === 0) {
        bucket.sectionEl?.remove();
      } else {
        this.#renderBucket(bucket, this.#grid.contentWidth());
      }
    } catch (err) {
      if (err.name === 'AbortError') return;
      if (err.status === 403 && this.#onForbidden) {
        this.#onForbidden();
        return;
      }
      bucket.state = 'error';
      if (bucket.bodyEl) {
        bucket.bodyEl.style.minHeight = '';
        const errBox = document.createElement('div');
        errBox.className = 'month-error';
        const msg = document.createElement('span');
        msg.textContent = `加载失败：${err.message || '网络错误'}`;
        const retry = document.createElement('button');
        retry.type = 'button';
        retry.className = 'btn btn-ghost btn-sm';
        retry.textContent = '重试';
        retry.addEventListener('click', () => {
          bucket.state = 'idle';
          this.#loadBucket(bucket);
        });
        errBox.append(msg, retry);
        bucket.bodyEl.replaceChildren(errBox);
      }
    }
  }

  #renderBucket(bucket, width) {
    if (!bucket.bodyEl) return;
    bucket.bodyEl.style.minHeight = '';
    this.#grid.renderGroups(bucket.bodyEl, bucket.items, width);
  }

  getFlatAssetList() {
    const list = [];
    for (const bucket of this.#buckets) {
      if (bucket.state === 'loaded') {
        for (const item of bucket.items) list.push(item);
      }
    }
    return list;
  }

  enterSelectMode() {
    this.#grid.enterSelectMode();
  }

  clearSelection() {
    this.#grid.clearSelection();
  }

  getSelectedIds() {
    return this.#grid.getSelectedIds();
  }

  #emitCount() {
    if (this.#active) {
      this.#onCountChange(this.#totalCount);
    }
  }

  #patchAssets(ids, patch) {
    const idSet = new Set(ids);
    const removed = [];
    const width = this.#grid.contentWidth();
    const affectsLayout = Object.prototype.hasOwnProperty.call(patch, 'ratio')
      || Object.prototype.hasOwnProperty.call(patch, 'stack')
      || Object.prototype.hasOwnProperty.call(patch, 'livePhotoVideoId')
      || Object.prototype.hasOwnProperty.call(patch, 'duration')
      || Object.prototype.hasOwnProperty.call(patch, 'isImage');
    let matchedCount = 0;

    for (const bucket of this.#buckets) {
      if (bucket.state !== 'loaded') continue;
      let needsRelayout = false;
      for (const item of bucket.items) {
        if (!idSet.has(item.id)) continue;
        Object.assign(item, patch);
        matchedCount++;
        if (this.#mode === 'favorites' && patch.isFavorite === false) {
          removed.push(item.id);
        } else if (affectsLayout || !this.#grid.patchTile(item)) {
          needsRelayout = true;
        }
      }
      if (needsRelayout) {
        this.#renderBucket(bucket, width);
      }
    }

    if (removed.length > 0) {
      this.#removeAssets(removed);
    }
    return matchedCount;
  }

  #removeAssets(ids) {
    const idSet = new Set(ids);
    const width = this.#grid.contentWidth();
    let removedCount = 0;

    this.#grid.deleteItems(idSet);

    for (const bucket of this.#buckets) {
      if (bucket.state !== 'loaded') continue;
      const before = bucket.items.length;
      bucket.items = bucket.items.filter((item) => !idSet.has(item.id));
      const diff = before - bucket.items.length;
      if (diff > 0) {
        removedCount += diff;
        bucket.count = bucket.items.length;
        if (bucket.countEl) bucket.countEl.textContent = `${bucket.count} 项`;
        if (bucket.items.length === 0) {
          bucket.sectionEl?.remove();
        } else {
          this.#renderBucket(bucket, width);
        }
      }
    }

    if (removedCount > 0) {
      this.#totalCount = Math.max(0, this.#totalCount - removedCount);
      this.#emitCount();
      if (this.#loaded && this.#totalCount === 0) {
        this.#rootEl.replaceChildren(renderEmpty(this.#emptyMessage(), this.#mode === 'trash' ? 'trash' : 'photos'));
      }
    }
    this.#grid.emitSelection();
    return removedCount;
  }

  #queryOptions() {
    if (this.#mode === 'album') {
      return { albumId: this.#albumId, visibility: '', order: this.#order || 'desc' };
    }
    if (this.#mode === 'tag') {
      return { tagId: this.#tagId, visibility: '', order: 'desc' };
    }
    if (this.#mode === 'trash') {
      return { isTrashed: true, visibility: '', order: 'desc' };
    }
    if (this.#mode === 'archive') {
      return { isFavorite: undefined, visibility: 'archive', order: 'desc' };
    }
    if (this.#mode === 'locked') {
      return { isFavorite: undefined, visibility: 'locked', order: 'desc' };
    }
    const isFavorite = this.#mode === 'favorites' ? true : undefined;
    return { isFavorite, visibility: 'timeline', order: 'desc' };
  }

  #emptyMessage() {
    if (this.#mode === 'album') return '相册为空，点击右上角「添加照片」开始整理';
    if (this.#mode === 'tag') return '该标签下暂无照片或视频';
    if (this.#mode === 'trash') return '回收站为空';
    if (this.#mode === 'archive') return '暂无归档的照片或视频';
    if (this.#mode === 'locked') return '锁定文件夹为空';
    if (this.#mode === 'favorites') return '暂无收藏的照片或视频';
    return '还没有照片或视频';
  }
}
