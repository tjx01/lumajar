import { icon } from './icons.js';
import { assetThumbnailUrl } from './utils.js';

export const GRID_GAP = 4;
const MIN_RATIO = 0.5;
const MAX_RATIO = 3.0;
const WEEKDAYS = ['星期日', '星期一', '星期二', '星期三', '星期四', '星期五', '星期六'];

export function targetRowHeight(width) {
  if (width < 520) return 118;
  if (width < 900) return 165;
  return 205;
}

function localDateParts(item) {
  const base = Date.parse(item.fileCreatedAt) || Date.parse(item.createdAt);
  if (!Number.isFinite(base)) {
    return { key: 'unknown', label: '未知日期' };
  }
  const shifted = new Date(base + item.localOffsetHours * 3600 * 1000);
  const y = shifted.getUTCFullYear();
  const m = shifted.getUTCMonth() + 1;
  const d = shifted.getUTCDate();
  const w = WEEKDAYS[shifted.getUTCDay()];
  const key = `${y}-${String(m).padStart(2, '0')}-${String(d).padStart(2, '0')}`;
  return { key, label: `${y}年${m}月${d}日 ${w}` };
}

export function groupItemsByLocalDate(items) {
  const groups = [];
  let current = null;
  for (const item of items) {
    const { key, label } = localDateParts(item);
    if (!current || current.key !== key) {
      current = { key, label, items: [] };
      groups.push(current);
    }
    current.items.push(item);
  }
  return groups;
}

export function formatDuration(ms) {
  if (ms === null || ms === undefined || !Number.isFinite(Number(ms)) || Number(ms) < 0) {
    return '';
  }
  const totalSec = Math.round(Number(ms) / 1000);
  const h = Math.floor(totalSec / 3600);
  const m = Math.floor((totalSec % 3600) / 60);
  const s = totalSec % 60;
  if (h > 0) {
    return `${h}:${String(m).padStart(2, '0')}:${String(s).padStart(2, '0')}`;
  }
  return `${m}:${String(s).padStart(2, '0')}`;
}

export function computeJustifiedRows(items, containerWidth, targetHeight, gap = GRID_GAP) {
  const rows = [];
  if (!items.length || containerWidth <= 0) return rows;

  const clampedItems = items.map((item) => ({
    item,
    ratio: Math.min(MAX_RATIO, Math.max(MIN_RATIO, item.ratio || 1)),
  }));

  let row = [];
  let ratioSum = 0;

  for (const entry of clampedItems) {
    row.push(entry);
    ratioSum += entry.ratio;

    const totalGap = gap * (row.length - 1);
    const availableWidth = containerWidth - totalGap;
    const rowHeight = availableWidth / ratioSum;

    if (rowHeight <= targetHeight) {
      const clampedHeight = Math.max(80, Math.round(rowHeight));
      rows.push({
        height: clampedHeight,
        tiles: row.map((e) => ({
          item: e.item,
          width: e.ratio * clampedHeight,
          height: clampedHeight,
          grow: e.ratio,
        })),
        fill: true,
      });
      row = [];
      ratioSum = 0;
    }
  }

  if (row.length) {
    const h = Math.round(targetHeight);
    rows.push({
      height: h,
      tiles: row.map((e) => ({
        item: e.item,
        width: Math.min(containerWidth, e.ratio * h),
        height: h,
        grow: 0,
      })),
      fill: false,
    });
  }

  return rows;
}

export function renderMessage(text, isError = false) {
  const box = document.createElement('div');
  box.className = isError ? 'state-box state-error' : 'state-box';
  const p = document.createElement('p');
  p.textContent = text;
  box.appendChild(p);
  return box;
}

export function renderEmpty(text, iconName = 'photos') {
  const box = document.createElement('div');
  box.className = 'state-box state-empty';
  box.appendChild(icon(iconName, 36));
  const p = document.createElement('p');
  p.textContent = text;
  box.appendChild(p);
  return box;
}

function normalizeStackBadge(stack) {
  if (Array.isArray(stack) && stack.length === 2 && stack[0]) {
    const count = Number(stack[1]);
    if (Number.isFinite(count) && count > 1) {
      return { id: String(stack[0]), count: Math.round(count) };
    }
  }
  if (stack && typeof stack === 'object' && stack.id) {
    const count = Number(stack.assetCount);
    if (Number.isFinite(count) && count > 1) {
      return { id: String(stack.id), count: Math.round(count) };
    }
  }
  return null;
}

export class AssetGrid {
  constructor(rootEl, options = {}) {
    this.rootEl = rootEl;
    this.onOpenAsset = options.onOpenAsset || (() => {});
    this.onSelectionChange = options.onSelectionChange || (() => {});
    this.getFlatItems = options.getFlatItems || (() => []);
    this.onResize = options.onResize || (() => {});
    this.thumbnailUrl = options.thumbnailUrl || ((item) => assetThumbnailUrl(item.id, 'thumbnail', { c: item.thumbVer, rev: item.thumbRev }));
    this.selectable = options.selectable !== false;

    this.active = false;
    this.tileEls = new Map();
    this.selectedIds = new Set();
    this.selectMode = false;
    this.lastSelectedId = null;

    this.resizeObserver = null;
    this.resizeRAF = 0;
    this.lastWidth = 0;

    // Single delegated click listener avoids per-tile closures on large grids.
    this.rootEl.addEventListener('click', (event) => {
      const checkBtn = event.target.closest?.('.tile-check-btn');
      if (checkBtn && this.rootEl.contains(checkBtn)) {
        const id = checkBtn.closest('.asset-tile')?.dataset?.assetId;
        if (id && this.selectable) {
          event.stopPropagation();
          this.toggleSelection(id, event.shiftKey);
        }
        return;
      }
      const openBtn = event.target.closest?.('.tile-open-btn');
      if (openBtn && this.rootEl.contains(openBtn)) {
        const id = openBtn.closest('.asset-tile')?.dataset?.assetId;
        if (!id) return;
        if (this.selectable && (this.selectMode || this.selectedIds.size > 0 || event.shiftKey)) {
          this.toggleSelection(id, event.shiftKey);
          return;
        }
        this.onOpenAsset(id, this.getFlatItems());
      }
    });
  }

  setActive(active) {
    this.active = Boolean(active);
    if (!this.active && this.resizeRAF) {
      cancelAnimationFrame(this.resizeRAF);
      this.resizeRAF = 0;
    }
  }

  measureWidth() {
    const rect = this.rootEl.getBoundingClientRect();
    return Math.max(240, Math.floor(rect.width || window.innerWidth - 32));
  }

  contentWidth() {
    const raw = this.rootEl.getBoundingClientRect().width;
    if (raw > 0) return Math.max(240, Math.floor(raw));
    if (this.lastWidth > 0) return this.lastWidth;
    return this.measureWidth();
  }

  setLastWidth(width) {
    this.lastWidth = width;
  }

  syncWidthOnActivate() {
    const rawWidth = this.rootEl.getBoundingClientRect().width;
    if (rawWidth <= 0) return 0;
    const nextWidth = Math.max(240, Math.floor(rawWidth));
    if (this.lastWidth > 0 && Math.abs(nextWidth - this.lastWidth) >= 2) {
      this.lastWidth = nextWidth;
      return nextWidth;
    }
    return 0;
  }

  observeResize() {
    if (this.resizeObserver) return;
    this.resizeObserver = new ResizeObserver(() => {
      // Skip measurements while hidden so display:none (width 0) never triggers a relayout.
      if (!this.active) return;
      if (this.resizeRAF) cancelAnimationFrame(this.resizeRAF);
      this.resizeRAF = requestAnimationFrame(() => {
        if (!this.active) return;
        const rawWidth = this.rootEl.getBoundingClientRect().width;
        if (rawWidth <= 0) return;
        const nextWidth = Math.max(240, Math.floor(rawWidth));
        if (Math.abs(nextWidth - this.lastWidth) < 2) return;
        this.lastWidth = nextWidth;
        this.onResize(nextWidth);
      });
    });
    this.resizeObserver.observe(this.rootEl);
  }

  disconnectResize() {
    if (this.resizeObserver) {
      this.resizeObserver.disconnect();
      this.resizeObserver = null;
    }
    if (this.resizeRAF) {
      cancelAnimationFrame(this.resizeRAF);
      this.resizeRAF = 0;
    }
  }

  #buildGroupEl(group, width, rowHeight) {
    const groupEl = document.createElement('div');
    groupEl.className = 'day-group';
    groupEl.dataset.dateKey = group.key;

    const dayHeading = document.createElement('h3');
    dayHeading.className = 'day-heading';
    dayHeading.textContent = group.label;
    groupEl.appendChild(dayHeading);

    const rows = computeJustifiedRows(group.items, width, rowHeight, GRID_GAP);
    for (const row of rows) {
      const rowEl = document.createElement('div');
      rowEl.className = 'justified-row';
      rowEl.style.height = `${row.height}px`;

      for (const tile of row.tiles) {
        const tileEl = this.createTile(tile.item, tile.width, tile.grow, row.fill);
        this.tileEls.set(tile.item.id, tileEl);
        rowEl.appendChild(tileEl);
      }
      groupEl.appendChild(rowEl);
    }

    return groupEl;
  }

  renderGroups(containerEl, items, width, { resetTiles = false } = {}) {
    if (resetTiles) {
      this.tileEls.clear();
    } else {
      for (const item of items) {
        this.tileEls.delete(item.id);
      }
    }

    const rowHeight = targetRowHeight(width);
    const groups = groupItemsByLocalDate(items);
    const frag = document.createDocumentFragment();
    for (const group of groups) {
      frag.appendChild(this.#buildGroupEl(group, width, rowHeight));
    }
    containerEl.replaceChildren(frag);
  }

  appendGroups(containerEl, prevItems, newItems, width) {
    if (!newItems.length) return;
    const lastGroupEl = containerEl.lastElementChild;
    if (!prevItems.length || !lastGroupEl?.classList?.contains('day-group')) {
      this.renderGroups(containerEl, [...prevItems, ...newItems], width, { resetTiles: true });
      return;
    }

    const rowHeight = targetRowHeight(width);
    const newGroups = groupItemsByLocalDate(newItems);
    let startIdx = 0;

    if (lastGroupEl.dataset.dateKey === newGroups[0].key) {
      const key = newGroups[0].key;
      const tail = [];
      for (let i = prevItems.length - 1; i >= 0; i--) {
        if (localDateParts(prevItems[i]).key !== key) break;
        tail.push(prevItems[i]);
      }
      tail.reverse();
      const merged = {
        key,
        label: newGroups[0].label,
        items: [...tail, ...newGroups[0].items],
      };
      for (const item of merged.items) {
        this.tileEls.delete(item.id);
      }
      lastGroupEl.replaceWith(this.#buildGroupEl(merged, width, rowHeight));
      startIdx = 1;
    }

    if (startIdx < newGroups.length) {
      const frag = document.createDocumentFragment();
      for (let i = startIdx; i < newGroups.length; i++) {
        frag.appendChild(this.#buildGroupEl(newGroups[i], width, rowHeight));
      }
      containerEl.appendChild(frag);
    }
  }

  patchTile(item) {
    const tile = this.tileEls.get(item.id);
    if (!tile) return false;
    const img = tile.querySelector('.tile-img');
    if (img) {
      const nextSrc = this.thumbnailUrl(item);
      if (img.getAttribute('src') !== nextSrc) {
        img.src = nextSrc;
      }
    }
    const existingFav = tile.querySelector('.tile-fav-badge');
    if (item.isFavorite && !existingFav) {
      const favBadge = document.createElement('span');
      favBadge.className = 'tile-fav-badge';
      favBadge.setAttribute('aria-label', '已收藏');
      favBadge.appendChild(icon('heartFilled', 15));
      tile.appendChild(favBadge);
    } else if (!item.isFavorite && existingFav) {
      existingFav.remove();
    }
    return true;
  }

  createTile(item, width, grow, fill) {
    const tile = document.createElement('div');
    tile.className = 'asset-tile';
    tile.dataset.assetId = item.id;
    tile.style.flexGrow = String(fill ? grow : 0);
    tile.style.flexBasis = `${Math.max(48, Math.round(width))}px`;
    if (!fill) {
      tile.style.maxWidth = `${Math.max(48, Math.round(width))}px`;
    }

    const isSelected = this.selectedIds.has(item.id);
    if (isSelected) tile.classList.add('is-selected');

    const openBtn = document.createElement('button');
    openBtn.type = 'button';
    openBtn.className = 'tile-open-btn';
    const isLive = Boolean(item.isImage && item.livePhotoVideoId);
    openBtn.setAttribute('aria-label', item.isImage ? (isLive ? '查看实况照片' : '查看照片') : '播放视频');

    const img = document.createElement('img');
    img.className = 'tile-img';
    img.src = this.thumbnailUrl(item);
    img.alt = item.isImage ? (isLive ? '实况照片缩略图' : '照片缩略图') : '视频缩略图';
    img.loading = 'lazy';
    img.decoding = 'async';
    openBtn.appendChild(img);

    tile.append(openBtn);
    if (this.selectable) {
      const checkBtn = document.createElement('button');
      checkBtn.type = 'button';
      checkBtn.className = 'tile-check-btn';
      checkBtn.setAttribute('aria-label', isSelected ? '取消选择' : '选择');
      checkBtn.setAttribute('aria-pressed', String(isSelected));
      checkBtn.appendChild(icon('check', 14));
      tile.append(checkBtn);
    }

    if (item.isFavorite) {
      const favBadge = document.createElement('span');
      favBadge.className = 'tile-fav-badge';
      favBadge.setAttribute('aria-label', '已收藏');
      favBadge.appendChild(icon('heartFilled', 15));
      tile.appendChild(favBadge);
    }

    if (isLive) {
      const liveBadge = document.createElement('span');
      liveBadge.className = 'tile-live-badge';
      liveBadge.setAttribute('aria-hidden', 'true');
      liveBadge.appendChild(icon('live', 12));
      const label = document.createElement('span');
      label.textContent = 'LIVE';
      liveBadge.appendChild(label);
      tile.appendChild(liveBadge);
    } else if (!item.isImage) {
      const videoBadge = document.createElement('span');
      videoBadge.className = 'tile-video-badge';
      const dur = formatDuration(item.duration);
      if (dur) {
        const durEl = document.createElement('span');
        durEl.textContent = dur;
        videoBadge.appendChild(durEl);
      }
      videoBadge.appendChild(icon('play', 14));
      tile.appendChild(videoBadge);
    }

    const stackInfo = normalizeStackBadge(item.stack);
    if (stackInfo) {
      const stackBadge = document.createElement('span');
      stackBadge.className = 'tile-stack-badge';
      stackBadge.dataset.stackId = stackInfo.id;
      stackBadge.setAttribute('aria-label', `堆叠，共 ${stackInfo.count} 张`);
      stackBadge.appendChild(icon('layers', 12));
      const countEl = document.createElement('span');
      countEl.textContent = String(stackInfo.count);
      stackBadge.appendChild(countEl);
      tile.appendChild(stackBadge);
    }

    return tile;
  }

  clearTiles() {
    this.tileEls.clear();
  }

  deleteItems(ids) {
    for (const id of ids) {
      this.selectedIds.delete(id);
      this.tileEls.delete(id);
    }
  }

  enterSelectMode() {
    this.selectMode = true;
    this.rootEl.classList.add('is-selecting');
    this.emitSelection();
  }

  clearSelection() {
    for (const id of this.selectedIds) {
      this.syncTileSelected(id, false);
    }
    this.selectedIds.clear();
    this.selectMode = false;
    this.lastSelectedId = null;
    this.rootEl.classList.remove('is-selecting');
    this.emitSelection();
  }

  getSelectedIds() {
    return Array.from(this.selectedIds);
  }

  toggleSelection(id, isShift) {
    const shouldSelect = !this.selectedIds.has(id);

    if (isShift && this.lastSelectedId && this.lastSelectedId !== id) {
      const flat = this.getFlatItems().map((a) => a.id);
      const start = flat.indexOf(this.lastSelectedId);
      const end = flat.indexOf(id);
      if (start !== -1 && end !== -1) {
        const [from, to] = start < end ? [start, end] : [end, start];
        for (let i = from; i <= to; i++) {
          const targetId = flat[i];
          if (shouldSelect) {
            this.selectedIds.add(targetId);
          } else {
            this.selectedIds.delete(targetId);
          }
          this.syncTileSelected(targetId, shouldSelect);
        }
      }
    } else if (shouldSelect) {
      this.selectedIds.add(id);
      this.syncTileSelected(id, true);
    } else {
      this.selectedIds.delete(id);
      this.syncTileSelected(id, false);
    }

    this.lastSelectedId = id;
    this.rootEl.classList.toggle('is-selecting', this.selectMode || this.selectedIds.size > 0);
    this.emitSelection();
  }

  syncTileSelected(id, selected) {
    const tile = this.tileEls.get(id);
    if (!tile) return;
    tile.classList.toggle('is-selected', selected);
    const btn = tile.querySelector('.tile-check-btn');
    if (btn) {
      btn.setAttribute('aria-pressed', String(selected));
      btn.setAttribute('aria-label', selected ? '取消选择' : '选择');
    }
  }

  emitSelection() {
    if (this.active) {
      this.onSelectionChange(this.selectedIds.size, this.selectMode);
    }
  }

  clear() {
    this.disconnectResize();
    this.tileEls.clear();
    this.selectedIds.clear();
    this.selectMode = false;
    this.lastSelectedId = null;
    this.lastWidth = 0;
    this.rootEl.classList.remove('is-selecting');
  }
}
