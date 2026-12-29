import { getMemories, updateMemory } from './api.js';
import { icon } from './icons.js';
import { dtoToTileItem, assetThumbnailUrl, thumbVerFromDto } from './utils.js';

function localTodayISO() {
  const d = new Date();
  const pad = (n) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
}

export class MemoriesStrip {
  #rootEl;
  #onOpenAsset;
  #toast;
  #active = false;
  #loaded = false;
  #dirty = false;
  #abortCtrl = null;
  #memories = [];
  #trackEl = null;
  #statusEl = null;
  #prevBtn = null;
  #nextBtn = null;
  #scrollTimer = null;
  #rafId = 0;

  constructor(rootEl, { onOpenAsset, toast } = {}) {
    this.#rootEl = rootEl;
    this.#onOpenAsset = onOpenAsset || (() => {});
    this.#toast = toast || (() => {});
  }

  activate() {
    this.#active = true;
    if (this.#dirty || !this.#loaded) {
      this.#load();
      return;
    }
    this.#rootEl.hidden = this.#memories.length === 0;
  }

  deactivate() {
    this.#active = false;
    this.#rootEl.hidden = true;
  }

  reset() {
    this.#abort();
    this.#memories = [];
    this.#loaded = false;
    this.#dirty = false;
    this.#active = false;
    this.#trackEl = null;
    this.#statusEl = null;
    this.#prevBtn = null;
    this.#nextBtn = null;
    this.#rootEl.hidden = true;
    this.#rootEl.replaceChildren();
  }

  onLibraryEvent(event) {
    if (!event) return;
    if (
      event.type === 'library:scanned'
      || event.type === 'library:uploaded'
      || event.type === 'assets:trashed'
      || event.type === 'assets:purged'
      || event.type === 'assets:restored'
      || (event.type === 'assets:patched' && event.patch?.visibility === 'locked')
    ) {
      this.#dirty = true;
      if (this.#active) {
        this.#load();
      }
      return;
    }
    if (event.type === 'assets:patched' && event.patch?.thumbRev && Array.isArray(event.ids) && event.ids.length > 0) {
      const idSet = new Set(event.ids);
      for (const memory of this.#memories) {
        if (!Array.isArray(memory.assets)) continue;
        for (const asset of memory.assets) {
          if (!idSet.has(asset.id)) continue;
          if (Object.prototype.hasOwnProperty.call(event.patch, 'isEdited')) {
            asset.isEdited = event.patch.isEdited;
          }
        }
        const cover = memory.assets[0];
        if (cover && idSet.has(cover.id)) {
          const img = this.#rootEl.querySelector(`.memory-card[data-memory-id="${CSS.escape(memory.id)}"] img.memory-card-img`);
          if (img) {
            img.src = assetThumbnailUrl(cover.id, 'thumbnail', {
              c: event.patch.thumbVer ?? thumbVerFromDto(cover),
              rev: event.patch.thumbRev,
            });
          }
        }
      }
    }
  }

  #abort() {
    if (this.#abortCtrl) {
      this.#abortCtrl.abort();
      this.#abortCtrl = null;
    }
    if (this.#scrollTimer) {
      window.clearTimeout(this.#scrollTimer);
      this.#scrollTimer = null;
    }
    if (this.#rafId) {
      cancelAnimationFrame(this.#rafId);
      this.#rafId = 0;
    }
  }

  async #load() {
    this.#abort();
    this.#dirty = false;
    const ctrl = new AbortController();
    this.#abortCtrl = ctrl;

    let items;
    try {
      items = await getMemories({ forDate: localTodayISO(), order: 'desc', signal: ctrl.signal });
    } catch (err) {
      if (ctrl.signal.aborted || err.name === 'AbortError') return;
      this.#memories = [];
      this.#loaded = true;
      this.#rootEl.hidden = true;
      this.#rootEl.replaceChildren();
      return;
    }
    if (ctrl.signal.aborted) return;

    this.#loaded = true;
    this.#memories = (Array.isArray(items) ? items : []).filter((m) => Array.isArray(m.assets) && m.assets.length > 0);
    this.#render();
  }

  #render() {
    if (!this.#memories.length) {
      this.#rootEl.hidden = true;
      this.#rootEl.replaceChildren();
      this.#trackEl = null;
      this.#statusEl = null;
      this.#prevBtn = null;
      this.#nextBtn = null;
      return;
    }

    const header = document.createElement('div');
    header.className = 'memories-header';

    const title = document.createElement('h2');
    title.className = 'memories-title';
    title.textContent = '往年今日';

    const controls = document.createElement('div');
    controls.className = 'memories-controls';

    const prevBtn = document.createElement('button');
    prevBtn.type = 'button';
    prevBtn.className = 'icon-btn memories-nav-btn';
    prevBtn.setAttribute('aria-label', '上一张回忆');
    prevBtn.appendChild(icon('chevronLeft', 18));

    const nextBtn = document.createElement('button');
    nextBtn.type = 'button';
    nextBtn.className = 'icon-btn memories-nav-btn';
    nextBtn.setAttribute('aria-label', '下一张回忆');
    nextBtn.appendChild(icon('chevronRight', 18));

    controls.append(prevBtn, nextBtn);
    header.append(title, controls);

    const track = document.createElement('div');
    track.className = 'memories-track';
    track.setAttribute('tabindex', '0');
    track.setAttribute('role', 'group');
    track.setAttribute('aria-label', '回忆卡片列表');

    const total = this.#memories.length;
    this.#memories.forEach((memory, idx) => {
      track.appendChild(this.#buildCard(memory, idx, total));
    });

    const status = document.createElement('p');
    status.className = 'sr-only';
    status.setAttribute('role', 'status');
    status.setAttribute('aria-live', 'polite');

    this.#rootEl.replaceChildren(header, track, status);
    this.#trackEl = track;
    this.#statusEl = status;
    this.#prevBtn = prevBtn;
    this.#nextBtn = nextBtn;

    prevBtn.addEventListener('click', () => this.#scrollStep(-1));
    nextBtn.addEventListener('click', () => this.#scrollStep(1));
    track.addEventListener('scroll', () => {
      if (this.#rafId) return;
      this.#rafId = requestAnimationFrame(() => {
        this.#rafId = 0;
        this.#syncNavButtons();
      });
      if (!('onscrollend' in window)) {
        if (this.#scrollTimer) window.clearTimeout(this.#scrollTimer);
        this.#scrollTimer = window.setTimeout(() => this.#onScrollSettled(), 120);
      }
    }, { passive: true });
    if ('onscrollend' in window) {
      track.addEventListener('scrollend', () => this.#onScrollSettled(), { passive: true });
    }

    this.#rootEl.hidden = !this.#active;
    this.#syncNavButtons();
  }

  #buildCard(memory, idx, total) {
    const year = memory.data?.year || '';
    const count = memory.assets.length;
    const cover = memory.assets[0];

    const card = document.createElement('article');
    card.className = 'memory-card';
    card.setAttribute('role', 'group');
    card.setAttribute('aria-roledescription', 'slide');
    card.setAttribute('aria-label', `第 ${idx + 1} 张，共 ${total} 张`);
    card.dataset.memoryId = memory.id;
    card.dataset.seen = memory.seenAt ? 'true' : 'false';

    const img = document.createElement('img');
    img.className = 'memory-card-img';
    img.src = assetThumbnailUrl(cover.id, 'thumbnail', { c: thumbVerFromDto(cover) });
    img.alt = '';
    img.loading = 'lazy';
    img.decoding = 'async';

    const overlay = document.createElement('div');
    overlay.className = 'memory-card-overlay';

    const openBtn = document.createElement('button');
    openBtn.type = 'button';
    openBtn.className = 'memory-card-open';
    const heading = document.createElement('span');
    heading.className = 'memory-card-year';
    heading.textContent = year ? `${year} 年` : '往年今日';
    const meta = document.createElement('span');
    meta.className = 'memory-card-meta';
    meta.textContent = memory.seenAt ? `${count} 项 · 已看` : `${count} 项`;
    openBtn.append(heading, meta);
    openBtn.addEventListener('click', () => this.#openMemory(memory, card, meta));

    const saveBtn = document.createElement('button');
    saveBtn.type = 'button';
    saveBtn.className = 'memory-card-save';
    const syncSaveState = (saved) => {
      saveBtn.setAttribute('aria-pressed', String(saved));
      const label = saved ? '取消收藏回忆' : '收藏回忆';
      saveBtn.setAttribute('aria-label', label);
      saveBtn.title = label;
      saveBtn.replaceChildren(icon(saved ? 'heartFilled' : 'heart', 16));
    };
    syncSaveState(Boolean(memory.isSaved));

    saveBtn.addEventListener('click', async (event) => {
      event.stopPropagation();
      const nextSaved = !memory.isSaved;
      saveBtn.disabled = true;
      try {
        const updated = await updateMemory(memory.id, { isSaved: nextSaved });
        memory.isSaved = Boolean(updated?.isSaved ?? nextSaved);
        syncSaveState(memory.isSaved);
        this.#toast(memory.isSaved ? '已收藏这条回忆' : '已取消收藏回忆', 'success');
      } catch (err) {
        this.#toast(err.message || '更新回忆失败', 'error');
      } finally {
        saveBtn.disabled = false;
      }
    });

    overlay.append(openBtn);
    card.append(img, overlay, saveBtn);
    return card;
  }

  #openMemory(memory, cardEl, metaEl) {
    const flatList = memory.assets.map((dto) => dtoToTileItem(dto)).filter(Boolean);
    if (!flatList.length) return;
    this.#onOpenAsset(flatList[0].id, flatList);

    if (!memory.seenAt) {
      const seenAt = new Date().toISOString();
      memory.seenAt = seenAt;
      cardEl.dataset.seen = 'true';
      metaEl.textContent = `${memory.assets.length} 项 · 已看`;
      updateMemory(memory.id, { seenAt }).catch(() => {
        memory.seenAt = '';
        cardEl.dataset.seen = 'false';
        metaEl.textContent = `${memory.assets.length} 项`;
      });
    }
  }

  #scrollStep(dir) {
    const track = this.#trackEl;
    if (!track) return;
    const card = track.querySelector('.memory-card');
    const step = card ? card.getBoundingClientRect().width + 12 : 240;
    track.scrollBy({ left: dir * step });
  }

  #syncNavButtons() {
    const track = this.#trackEl;
    if (!track || !this.#prevBtn || !this.#nextBtn) return;
    const maxScroll = Math.max(0, track.scrollWidth - track.clientWidth);
    const hasOverflow = maxScroll > 2;
    this.#prevBtn.hidden = !hasOverflow;
    this.#nextBtn.hidden = !hasOverflow;
    const prevWasFocused = document.activeElement === this.#prevBtn;
    const nextWasFocused = document.activeElement === this.#nextBtn;
    this.#prevBtn.disabled = track.scrollLeft <= 2;
    this.#nextBtn.disabled = track.scrollLeft >= maxScroll - 2;
    if (prevWasFocused && this.#prevBtn.disabled && !this.#nextBtn.disabled) {
      this.#nextBtn.focus();
    } else if (nextWasFocused && this.#nextBtn.disabled && !this.#prevBtn.disabled) {
      this.#prevBtn.focus();
    }
  }

  #onScrollSettled() {
    this.#syncNavButtons();
    const track = this.#trackEl;
    if (!track || !this.#statusEl) return;
    const cards = Array.from(track.querySelectorAll('.memory-card'));
    if (!cards.length) return;
    const trackLeft = track.scrollLeft;
    let bestIdx = 0;
    let bestDist = Infinity;
    cards.forEach((card, idx) => {
      const dist = Math.abs(card.offsetLeft - trackLeft);
      if (dist < bestDist) {
        bestDist = dist;
        bestIdx = idx;
      }
    });
    this.#statusEl.textContent = `回忆 ${bestIdx + 1} / ${cards.length}`;
  }
}
