import { getSearchCities } from './api.js';
import { renderMessage, renderEmpty } from './grid.js';
import { buildSearchURL, assetThumbnailUrl } from './utils.js';

export class PlacesView {
  #rootEl;
  #navigate;
  #onCountChange;
  #active = false;
  #loaded = false;
  #loading = false;
  #dirty = false;
  #scrollTop = 0;
  #items = [];
  #abortCtrl = null;

  constructor(rootEl, callbacks = {}) {
    this.#rootEl = rootEl;
    this.#navigate = callbacks.navigate || (() => {});
    this.#onCountChange = callbacks.onCountChange || (() => {});
  }

  activate() {
    const wasActive = this.#active;
    this.#active = true;
    this.#rootEl.hidden = false;

    if (this.#dirty || (!this.#loaded && !this.#loading)) {
      this.#load();
      return;
    }
    this.#emitCount();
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
    this.#active = false;
    this.#rootEl.hidden = true;
  }

  reset() {
    if (this.#abortCtrl) {
      this.#abortCtrl.abort();
      this.#abortCtrl = null;
    }
    this.#active = false;
    this.#loaded = false;
    this.#loading = false;
    this.#dirty = false;
    this.#scrollTop = 0;
    this.#items = [];
    this.#rootEl.hidden = true;
    this.#rootEl.replaceChildren();
  }

  onLibraryEvent(event) {
    if (!event) return;
    switch (event.type) {
      case 'library:scanned':
      case 'library:uploaded':
      case 'assets:trashed':
      case 'assets:purged':
      case 'assets:restored':
      case 'assets:patched':
        this.#dirty = true;
        if (this.#active && this.#loaded) {
          this.#load();
        }
        break;
      default:
        break;
    }
  }

  #emitCount() {
    if (this.#active) {
      this.#onCountChange(this.#items.length);
    }
  }

  async #load() {
    if (this.#abortCtrl) {
      this.#abortCtrl.abort();
    }
    const ctrl = new AbortController();
    this.#abortCtrl = ctrl;
    this.#loading = true;
    this.#dirty = false;
    this.#rootEl.replaceChildren(renderMessage('正在加载地点…'));
    this.#onCountChange(0);

    try {
      const data = await getSearchCities({ signal: ctrl.signal });
      if (ctrl.signal.aborted) return;
      this.#items = Array.isArray(data) ? data : [];
      this.#loading = false;
      this.#loaded = true;
      this.#render();
      this.#emitCount();
    } catch (err) {
      if (ctrl.signal.aborted || err.name === 'AbortError') return;
      this.#loading = false;
      this.#rootEl.replaceChildren(renderMessage(err.message || '加载地点失败', true));
      this.#emitCount();
    }
  }

  #render() {
    if (this.#items.length === 0) {
      const empty = renderEmpty('暂无地点数据', 'mapPin');
      const hint = document.createElement('p');
      hint.textContent = '上传带 GPS 坐标的照片，或在管理页回填历史地名后即可按城市浏览。';
      empty.appendChild(hint);
      this.#rootEl.replaceChildren(empty);
      return;
    }

    const grid = document.createElement('div');
    grid.className = 'places-grid';

    for (const item of this.#items) {
      const exif = item?.exifInfo || {};
      const city = String(exif.city || '').trim();
      if (!city) continue;
      const state = String(exif.state || '').trim();
      const country = String(exif.country || '').trim();
      const subParts = [state && state !== city ? state : '', country].filter(Boolean);
      const href = buildSearchURL({
        q: '',
        desc: '',
        after: '',
        before: '',
        type: '',
        fav: false,
        make: '',
        model: '',
        city,
        state: '',
        country: '',
        tagIds: [],
      });

      // Single-destination card wrapping <article> per modern-web-guidance card pattern.
      const link = document.createElement('a');
      link.className = 'place-card-link';
      link.href = href;
      link.addEventListener('click', (event) => {
        if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return;
        event.preventDefault();
        this.#navigate(href);
      });

      const card = document.createElement('article');
      card.className = 'place-card';

      const img = document.createElement('img');
      img.src = assetThumbnailUrl(item.id);
      img.alt = '';
      img.loading = 'lazy';
      img.decoding = 'async';

      const title = document.createElement('h2');
      title.className = 'place-card-title';
      title.textContent = city;

      card.append(img, title);
      if (subParts.length > 0) {
        const sub = document.createElement('p');
        sub.className = 'place-card-sub';
        sub.textContent = subParts.join(' · ');
        card.appendChild(sub);
      }

      link.appendChild(card);
      grid.appendChild(link);
    }

    this.#rootEl.replaceChildren(grid);
  }
}
