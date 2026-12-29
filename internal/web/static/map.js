import { getAlbumMapMarkers, getMapMarkers } from './api.js';
import { icon } from './icons.js';
import { assetThumbnailUrl } from './utils.js';

const TILE_SIZE = 256;
const MIN_ZOOM = 1;
const MAX_ZOOM = 18;
const DEFAULT_ZOOM = 3;
const CLUSTER_CELL_PX = 64;
const MAX_LAT = 85.05112878;
const PAN_STEP_PX = 96;

function clampLat(lat) {
  return Math.max(-MAX_LAT, Math.min(MAX_LAT, lat));
}

function wrapLon(lon) {
  let x = lon;
  while (x < -180) x += 360;
  while (x > 180) x -= 360;
  return x;
}

function latLonToWorld(lat, lon, zoom) {
  const scale = TILE_SIZE * (2 ** zoom);
  const x = ((lon + 180) / 360) * scale;
  const sinLat = Math.sin((clampLat(lat) * Math.PI) / 180);
  const y = (0.5 - Math.log((1 + sinLat) / (1 - sinLat)) / (4 * Math.PI)) * scale;
  return { x, y };
}

function worldToLatLon(wx, wy, zoom) {
  const scale = TILE_SIZE * (2 ** zoom);
  const lon = (wx / scale) * 360 - 180;
  const n = Math.PI - (2 * Math.PI * wy) / scale;
  const lat = (180 / Math.PI) * Math.atan(0.5 * (Math.exp(n) - Math.exp(-n)));
  return { lat: clampLat(lat), lon: wrapLon(lon) };
}

function isSafeTileTemplate(raw) {
  const s = String(raw || '').trim();
  if (!s) return false;
  if (s.startsWith('/') && !s.startsWith('//')) return true;
  try {
    const u = new URL(s);
    return u.protocol === 'http:' || u.protocol === 'https:';
  } catch {
    return false;
  }
}

function buildTileSrc(template, z, x, y) {
  return template
    .replace('{z}', String(z))
    .replace('{x}', String(x))
    .replace('{y}', String(y));
}

function thumbUrl(id) {
  return assetThumbnailUrl(id);
}

export class MapView {
  #rootEl;
  #onOpenAsset;
  #getTileUrl;
  #toast;
  #onCountChange;
  #onClearAlbum;

  #active = false;
  #loaded = false;
  #dirty = false;
  #abortCtrl = null;
  #resizeObs = null;

  #albumId = '';
  #markers = [];
  #flatAll = [];
  #tilePool = new Map();
  #lastTileTemplate = '';
  #zoom = DEFAULT_ZOOM;
  #centerLat = 30;
  #centerLon = 104;
  #hasFittedOnce = false;

  #isFavorite = false;
  #isArchived = false;
  #dateAfter = '';
  #dateBefore = '';

  #drag = null;
  #renderRAF = 0;

  #toolbar;
  #albumBanner;
  #viewport;
  #tilesLayer;
  #markersLayer;
  #emptyOverlay;
  #liveRegion;
  #favInput;
  #scopeSelect;
  #afterInput;
  #beforeInput;
  #zoomLabel;

  constructor(rootEl, callbacks = {}) {
    this.#rootEl = rootEl;
    this.#onOpenAsset = callbacks.onOpenAsset || (() => {});
    this.#getTileUrl = callbacks.getTileUrl || (() => '');
    this.#toast = callbacks.toast || (() => {});
    this.#onCountChange = callbacks.onCountChange || (() => {});
    this.#onClearAlbum = callbacks.onClearAlbum || (() => {});
    this.#buildDOM();
    this.#wireEvents();
  }

  #buildDOM() {
    const toolbar = document.createElement('form');
    toolbar.className = 'map-toolbar';
    toolbar.addEventListener('submit', (e) => {
      e.preventDefault();
      this.#readFiltersAndReload();
    });

    const favLabel = document.createElement('label');
    favLabel.className = 'map-filter-check';
    const favInput = document.createElement('input');
    favInput.id = 'map-filter-favorite';
    favInput.type = 'checkbox';
    const favText = document.createElement('span');
    favText.textContent = '仅收藏';
    favLabel.append(favInput, favText);

    const scopeWrap = document.createElement('label');
    scopeWrap.className = 'map-filter-field';
    const scopeText = document.createElement('span');
    scopeText.textContent = '范围';
    const scopeSelect = document.createElement('select');
    scopeSelect.id = 'map-filter-scope';
    const optTimeline = document.createElement('option');
    optTimeline.value = 'timeline';
    optTimeline.textContent = '时间轴';
    const optArchive = document.createElement('option');
    optArchive.value = 'archive';
    optArchive.textContent = '归档';
    scopeSelect.append(optTimeline, optArchive);
    scopeWrap.append(scopeText, scopeSelect);

    const afterWrap = document.createElement('label');
    afterWrap.className = 'map-filter-field';
    const afterText = document.createElement('span');
    afterText.textContent = '开始日期';
    const afterInput = document.createElement('input');
    afterInput.id = 'map-filter-after';
    afterInput.type = 'date';
    afterWrap.append(afterText, afterInput);

    const beforeWrap = document.createElement('label');
    beforeWrap.className = 'map-filter-field';
    const beforeText = document.createElement('span');
    beforeText.textContent = '结束日期';
    const beforeInput = document.createElement('input');
    beforeInput.id = 'map-filter-before';
    beforeInput.type = 'date';
    beforeWrap.append(beforeText, beforeInput);

    const resetBtn = document.createElement('button');
    resetBtn.type = 'button';
    resetBtn.id = 'map-filter-reset';
    resetBtn.className = 'btn btn-ghost btn-sm';
    resetBtn.textContent = '重置筛选';
    resetBtn.addEventListener('click', () => {
      this.#favInput.checked = false;
      this.#scopeSelect.value = 'timeline';
      this.#afterInput.value = '';
      this.#beforeInput.value = '';
      this.#hasFittedOnce = false;
      this.#readFiltersAndReload();
    });

    toolbar.append(favLabel, scopeWrap, afterWrap, beforeWrap, resetBtn);

    const albumBanner = document.createElement('div');
    albumBanner.id = 'map-album-banner';
    albumBanner.className = 'map-album-banner';
    albumBanner.hidden = true;
    const albumBannerText = document.createElement('span');
    albumBannerText.textContent = '当前仅显示该相册内包含 GPS 位置的照片';
    const albumClearBtn = document.createElement('button');
    albumClearBtn.type = 'button';
    albumClearBtn.id = 'map-album-clear-btn';
    albumClearBtn.className = 'btn btn-ghost btn-sm';
    albumClearBtn.textContent = '查看全部地图';
    albumClearBtn.addEventListener('click', () => {
      this.#onClearAlbum();
    });
    albumBanner.append(albumBannerText, albumClearBtn);

    const stage = document.createElement('div');
    stage.className = 'map-stage';

    const viewport = document.createElement('div');
    viewport.id = 'map-viewport';
    viewport.className = 'map-viewport';
    viewport.tabIndex = 0;
    viewport.setAttribute('role', 'region');
    viewport.setAttribute('aria-label', '照片足迹地图，支持拖拽或方向键平移，滚轮或加减键缩放');

    const tilesLayer = document.createElement('div');
    tilesLayer.className = 'map-tiles-layer';
    tilesLayer.setAttribute('aria-hidden', 'true');

    const markersLayer = document.createElement('div');
    markersLayer.className = 'map-markers-layer';

    const emptyOverlay = document.createElement('div');
    emptyOverlay.className = 'map-empty-overlay';
    emptyOverlay.hidden = true;

    viewport.append(tilesLayer, markersLayer, emptyOverlay);

    const controls = document.createElement('div');
    controls.className = 'map-controls';

    const zoomInBtn = document.createElement('button');
    zoomInBtn.type = 'button';
    zoomInBtn.id = 'map-zoom-in';
    zoomInBtn.className = 'map-ctrl-btn';
    zoomInBtn.setAttribute('aria-label', '放大地图');
    zoomInBtn.title = '放大';
    zoomInBtn.textContent = '+';
    zoomInBtn.addEventListener('click', () => this.#setZoom(this.#zoom + 1));

    const zoomLabel = document.createElement('div');
    zoomLabel.className = 'map-zoom-label';
    zoomLabel.textContent = `Z${this.#zoom}`;
    zoomLabel.setAttribute('aria-hidden', 'true');

    const zoomOutBtn = document.createElement('button');
    zoomOutBtn.type = 'button';
    zoomOutBtn.id = 'map-zoom-out';
    zoomOutBtn.className = 'map-ctrl-btn';
    zoomOutBtn.setAttribute('aria-label', '缩小地图');
    zoomOutBtn.title = '缩小';
    zoomOutBtn.textContent = '−';
    zoomOutBtn.addEventListener('click', () => this.#setZoom(this.#zoom - 1));

    const fitBtn = document.createElement('button');
    fitBtn.type = 'button';
    fitBtn.id = 'map-fit-btn';
    fitBtn.className = 'map-ctrl-btn';
    fitBtn.setAttribute('aria-label', '适应全部位置');
    fitBtn.title = '适应全部位置';
    fitBtn.appendChild(icon('map', 16));
    fitBtn.addEventListener('click', () => {
      this.#fitBounds();
      this.#scheduleRender();
      this.#announce('已缩放至全部照片位置');
    });

    controls.append(zoomInBtn, zoomLabel, zoomOutBtn, fitBtn);

    const liveRegion = document.createElement('div');
    liveRegion.className = 'sr-only';
    liveRegion.setAttribute('aria-live', 'polite');

    stage.append(viewport, controls, liveRegion);
    this.#rootEl.replaceChildren(toolbar, albumBanner, stage);

    this.#toolbar = toolbar;
    this.#albumBanner = albumBanner;
    this.#viewport = viewport;
    this.#tilesLayer = tilesLayer;
    this.#markersLayer = markersLayer;
    this.#emptyOverlay = emptyOverlay;
    this.#liveRegion = liveRegion;
    this.#favInput = favInput;
    this.#scopeSelect = scopeSelect;
    this.#afterInput = afterInput;
    this.#beforeInput = beforeInput;
    this.#zoomLabel = zoomLabel;
  }

  #wireEvents() {
    this.#favInput.addEventListener('change', () => this.#readFiltersAndReload());
    this.#scopeSelect.addEventListener('change', () => this.#readFiltersAndReload());
    this.#afterInput.addEventListener('change', () => this.#readFiltersAndReload());
    this.#beforeInput.addEventListener('change', () => this.#readFiltersAndReload());

    this.#viewport.addEventListener('pointerdown', (event) => {
      const control = event.target.closest('button, input, select, textarea, a');
      if (event.button !== 0 || control) return;
      this.#drag = {
        pointerId: event.pointerId,
        startX: event.clientX,
        startY: event.clientY,
        lastX: event.clientX,
        lastY: event.clientY,
        moved: false,
      };
      try {
        this.#viewport.setPointerCapture(event.pointerId);
      } catch {}
    });

    this.#viewport.addEventListener('pointermove', (event) => {
      if (!this.#drag || this.#drag.pointerId !== event.pointerId) return;
      const dx = event.clientX - this.#drag.lastX;
      const dy = event.clientY - this.#drag.lastY;
      const totalDist = Math.hypot(event.clientX - this.#drag.startX, event.clientY - this.#drag.startY);
      if (!this.#drag.moved && totalDist < 4) return;
      this.#drag.moved = true;
      this.#drag.lastX = event.clientX;
      this.#drag.lastY = event.clientY;
      this.#viewport.classList.add('is-dragging');
      this.#panBy(-dx, -dy);
    });

    const endDrag = () => {
      if (!this.#drag) return;
      this.#drag = null;
      this.#viewport.classList.remove('is-dragging');
    };
    this.#viewport.addEventListener('lostpointercapture', endDrag);
    this.#viewport.addEventListener('pointercancel', endDrag);
    this.#viewport.addEventListener('pointerup', (event) => {
      if (this.#drag?.pointerId === event.pointerId) {
        try {
          if (this.#viewport.hasPointerCapture(event.pointerId)) {
            this.#viewport.releasePointerCapture(event.pointerId);
          }
        } catch {}
      }
      endDrag();
    });

    this.#viewport.addEventListener('wheel', (event) => {
      event.preventDefault();
      const delta = event.deltaY < 0 ? 1 : -1;
      const rect = this.#viewport.getBoundingClientRect();
      this.#setZoom(this.#zoom + delta, {
        anchorX: event.clientX - rect.left,
        anchorY: event.clientY - rect.top,
      });
    }, { passive: false });

    this.#viewport.addEventListener('keydown', (event) => {
      if (event.target !== this.#viewport) return;
      switch (event.key) {
        case 'ArrowLeft':
          event.preventDefault();
          this.#panBy(-PAN_STEP_PX, 0);
          this.#announce('地图向左移动');
          break;
        case 'ArrowRight':
          event.preventDefault();
          this.#panBy(PAN_STEP_PX, 0);
          this.#announce('地图向右移动');
          break;
        case 'ArrowUp':
          event.preventDefault();
          this.#panBy(0, -PAN_STEP_PX);
          this.#announce('地图向上移动');
          break;
        case 'ArrowDown':
          event.preventDefault();
          this.#panBy(0, PAN_STEP_PX);
          this.#announce('地图向下移动');
          break;
        case '+':
        case '=':
          event.preventDefault();
          this.#setZoom(this.#zoom + 1);
          break;
        case '-':
          event.preventDefault();
          this.#setZoom(this.#zoom - 1);
          break;
        default:
          break;
      }
    });

    if (typeof ResizeObserver !== 'undefined') {
      this.#resizeObs = new ResizeObserver(() => {
        if (this.#active) this.#scheduleRender();
      });
      this.#resizeObs.observe(this.#viewport);
    }
  }

  #announce(message) {
    if (!this.#liveRegion) return;
    this.#liveRegion.textContent = '';
    window.requestAnimationFrame(() => {
      if (this.#liveRegion) this.#liveRegion.textContent = message;
    });
  }

  #panBy(dx, dy) {
    const scale = TILE_SIZE * (2 ** this.#zoom);
    const center = latLonToWorld(this.#centerLat, this.#centerLon, this.#zoom);
    const nextX = ((center.x + dx) % scale + scale) % scale;
    const nextY = Math.max(0, Math.min(scale, center.y + dy));
    const ll = worldToLatLon(nextX, nextY, this.#zoom);
    this.#centerLat = ll.lat;
    this.#centerLon = ll.lon;
    this.#scheduleRender();
  }

  #setZoom(nextZoom, anchor = null) {
    const z = Math.max(MIN_ZOOM, Math.min(MAX_ZOOM, Math.round(nextZoom)));
    if (z === this.#zoom) return;

    const width = this.#viewport.clientWidth || 800;
    const height = this.#viewport.clientHeight || 500;
    if (anchor) {
      const oldCenter = latLonToWorld(this.#centerLat, this.#centerLon, this.#zoom);
      const anchorWorld = {
        x: oldCenter.x + (anchor.x - width / 2),
        y: oldCenter.y + (anchor.y - height / 2),
      };
      const anchorLL = worldToLatLon(anchorWorld.x, anchorWorld.y, this.#zoom);
      this.#zoom = z;
      const newAnchorWorld = latLonToWorld(anchorLL.lat, anchorLL.lon, this.#zoom);
      const newCenter = worldToLatLon(
        newAnchorWorld.x - (anchor.x - width / 2),
        newAnchorWorld.y - (anchor.y - height / 2),
        this.#zoom,
      );
      this.#centerLat = newCenter.lat;
      this.#centerLon = newCenter.lon;
    } else {
      this.#zoom = z;
    }

    this.#zoomLabel.textContent = `Z${this.#zoom}`;
    this.#scheduleRender();
    this.#announce(`缩放级别 ${this.#zoom}`);
  }

  #fitBounds() {
    if (this.#markers.length === 0) return;
    if (this.#markers.length === 1) {
      this.#centerLat = this.#markers[0].lat;
      this.#centerLon = this.#markers[0].lon;
      this.#zoom = 12;
      this.#zoomLabel.textContent = `Z${this.#zoom}`;
      return;
    }

    let minLat = Infinity;
    let maxLat = -Infinity;
    let minLon = Infinity;
    let maxLon = -Infinity;
    for (const m of this.#markers) {
      if (m.lat < minLat) minLat = m.lat;
      if (m.lat > maxLat) maxLat = m.lat;
      if (m.lon < minLon) minLon = m.lon;
      if (m.lon > maxLon) maxLon = m.lon;
    }

    this.#centerLat = (minLat + maxLat) / 2;
    this.#centerLon = (minLon + maxLon) / 2;

    const width = Math.max(240, (this.#viewport.clientWidth || 900) - 120);
    const height = Math.max(200, (this.#viewport.clientHeight || 560) - 120);

    let fitZoom = DEFAULT_ZOOM;
    for (let z = 14; z >= MIN_ZOOM; z--) {
      const nw = latLonToWorld(maxLat, minLon, z);
      const se = latLonToWorld(minLat, maxLon, z);
      if (Math.abs(se.x - nw.x) <= width && Math.abs(se.y - nw.y) <= height) {
        fitZoom = z;
        break;
      }
    }
    this.#zoom = fitZoom;
    this.#zoomLabel.textContent = `Z${this.#zoom}`;
  }

  #readFiltersAndReload() {
    this.#isFavorite = this.#favInput.checked;
    this.#isArchived = this.#scopeSelect.value === 'archive';
    this.#dateAfter = this.#afterInput.value || '';
    this.#dateBefore = this.#beforeInput.value || '';
    this.#loadMarkers();
  }

  async #loadMarkers() {
    if (this.#abortCtrl) {
      this.#abortCtrl.abort();
    }
    const ctrl = new AbortController();
    this.#abortCtrl = ctrl;

    try {
      let list;
      if (this.#albumId) {
        list = await getAlbumMapMarkers(this.#albumId, { signal: ctrl.signal });
      } else {
        const params = {
          isArchived: this.#isArchived,
          signal: ctrl.signal,
        };
        if (this.#isFavorite) params.isFavorite = true;
        if (this.#dateAfter) params.fileCreatedAfter = this.#dateAfter;
        if (this.#dateBefore) params.fileCreatedBefore = this.#dateBefore;
        list = await getMapMarkers(params);
      }
      if (ctrl.signal.aborted) return;
      this.#markers = Array.isArray(list) ? list : [];
      this.#rebuildFlatAll();
      this.#loaded = true;
      this.#dirty = false;
      this.#onCountChange(this.#markers.length);

      if (!this.#hasFittedOnce && this.#markers.length > 0) {
        this.#hasFittedOnce = true;
        this.#fitBounds();
      }
      this.#scheduleRender();
    } catch (err) {
      if (err?.name === 'AbortError') return;
      this.#toast(err.message || '加载地图标记失败', 'error');
    }
  }

  #scheduleRender() {
    if (this.#renderRAF) return;
    this.#renderRAF = window.requestAnimationFrame(() => {
      this.#renderRAF = 0;
      this.#render();
    });
  }

  #render() {
    const width = this.#viewport.clientWidth;
    const height = this.#viewport.clientHeight;
    if (!width || !height) return;

    this.#zoomLabel.textContent = `Z${this.#zoom}`;
    this.#renderTiles(width, height);
    this.#renderMarkers(width, height);

    if (this.#loaded && this.#markers.length === 0) {
      this.#emptyOverlay.textContent = this.#albumId
        ? '该相册内暂无带 GPS 位置的照片'
        : '当前筛选条件下没有带 GPS 位置的照片';
      this.#emptyOverlay.hidden = false;
    } else {
      this.#emptyOverlay.hidden = true;
    }
  }

  #rebuildFlatAll() {
    const visibility = this.#isArchived ? 'archive' : 'timeline';
    this.#flatAll = this.#markers.map((m) => ({
      id: m.id,
      isImage: true,
      visibility,
      hydrated: false,
    }));
  }

  #clearTilePool() {
    this.#tilePool.clear();
    this.#tilesLayer.replaceChildren();
  }

  #renderTiles(width, height) {
    const template = this.#getTileUrl();
    if (!isSafeTileTemplate(template)) {
      this.#clearTilePool();
      this.#lastTileTemplate = '';
      this.#viewport.classList.add('is-no-tiles');
      return;
    }
    if (template !== this.#lastTileTemplate) {
      this.#clearTilePool();
      this.#lastTileTemplate = template;
    }
    this.#viewport.classList.remove('is-no-tiles');

    const z = this.#zoom;
    const tileCount = 2 ** z;
    const center = latLonToWorld(this.#centerLat, this.#centerLon, z);
    const minWorldX = center.x - width / 2;
    const minWorldY = center.y - height / 2;
    const startX = Math.floor(minWorldX / TILE_SIZE);
    const endX = Math.floor((center.x + width / 2) / TILE_SIZE);
    const startY = Math.max(0, Math.floor(minWorldY / TILE_SIZE));
    const endY = Math.min(tileCount - 1, Math.floor((center.y + height / 2) / TILE_SIZE));

    const needed = new Set();
    const toAppend = [];
    for (let tx = startX; tx <= endX; tx++) {
      const wrappedX = ((tx % tileCount) + tileCount) % tileCount;
      for (let ty = startY; ty <= endY; ty++) {
        const key = `${z}/${tx}/${ty}`;
        needed.add(key);
        let img = this.#tilePool.get(key);
        if (!img) {
          img = document.createElement('img');
          img.className = 'map-tile';
          img.alt = '';
          img.width = TILE_SIZE;
          img.height = TILE_SIZE;
          img.decoding = 'async';
          img.draggable = false;
          img.src = buildTileSrc(template, z, wrappedX, ty);
          img.addEventListener('error', () => {
            img.classList.add('is-failed');
          }, { once: true });
          this.#tilePool.set(key, img);
          toAppend.push(img);
        }
        img.style.left = `${Math.round(tx * TILE_SIZE - minWorldX)}px`;
        img.style.top = `${Math.round(ty * TILE_SIZE - minWorldY)}px`;
      }
    }
    for (const [key, img] of this.#tilePool) {
      if (!needed.has(key)) {
        img.remove();
        this.#tilePool.delete(key);
      }
    }
    if (toAppend.length > 0) {
      const frag = document.createDocumentFragment();
      for (const img of toAppend) frag.appendChild(img);
      this.#tilesLayer.appendChild(frag);
    }
  }

  #renderMarkers(width, height) {
    const z = this.#zoom;
    const worldSize = TILE_SIZE * (2 ** z);
    const center = latLonToWorld(this.#centerLat, this.#centerLon, z);
    const margin = CLUSTER_CELL_PX;
    const cells = new Map();

    for (const marker of this.#markers) {
      const pt = latLonToWorld(marker.lat, marker.lon, z);
      let dx = pt.x - center.x;
      if (dx > worldSize / 2) dx -= worldSize;
      if (dx < -worldSize / 2) dx += worldSize;
      const sx = width / 2 + dx;
      const sy = height / 2 + (pt.y - center.y);
      if (sx < -margin || sx > width + margin || sy < -margin || sy > height + margin) {
        continue;
      }
      const key = `${Math.floor(sx / CLUSTER_CELL_PX)}:${Math.floor(sy / CLUSTER_CELL_PX)}`;
      let bucket = cells.get(key);
      if (!bucket) {
        bucket = [];
        cells.set(key, bucket);
      }
      bucket.push({ marker, sx, sy });
    }

    const frag = document.createDocumentFragment();
    const visibility = this.#isArchived ? 'archive' : 'timeline';
    const flatAll = this.#flatAll;

    for (const bucket of cells.values()) {
      if (bucket.length === 1) {
        const { marker, sx, sy } = bucket[0];
        const btn = document.createElement('button');
        btn.type = 'button';
        btn.className = 'map-marker';
        btn.dataset.assetId = marker.id;
        btn.style.left = `${Math.round(sx)}px`;
        btn.style.top = `${Math.round(sy)}px`;
        btn.setAttribute('aria-label', '查看此位置的照片');

        const img = document.createElement('img');
        img.src = thumbUrl(marker.id);
        img.alt = '';
        img.decoding = 'async';
        img.draggable = false;
        btn.appendChild(img);

        btn.addEventListener('click', () => {
          this.#onOpenAsset(marker.id, flatAll);
        });
        frag.appendChild(btn);
      } else {
        let sumX = 0;
        let sumY = 0;
        let sumLat = 0;
        let sumLon = 0;
        for (const item of bucket) {
          sumX += item.sx;
          sumY += item.sy;
          sumLat += item.marker.lat;
          sumLon += item.marker.lon;
        }
        const avgX = sumX / bucket.length;
        const avgY = sumY / bucket.length;
        const avgLat = sumLat / bucket.length;
        const avgLon = sumLon / bucket.length;
        const cover = bucket[0].marker;

        const btn = document.createElement('button');
        btn.type = 'button';
        btn.className = 'map-cluster';
        btn.dataset.clusterCount = String(bucket.length);
        btn.style.left = `${Math.round(avgX)}px`;
        btn.style.top = `${Math.round(avgY)}px`;
        btn.setAttribute('aria-label', `聚合 ${bucket.length} 张照片，点击放大查看`);

        const img = document.createElement('img');
        img.src = thumbUrl(cover.id);
        img.alt = '';
        img.decoding = 'async';
        img.draggable = false;

        const badge = document.createElement('span');
        badge.className = 'map-cluster-badge';
        badge.textContent = String(bucket.length);

        btn.append(img, badge);
        btn.addEventListener('click', () => {
          if (this.#zoom >= MAX_ZOOM) {
            const clusterList = bucket.map((b) => ({
              id: b.marker.id,
              isImage: true,
              visibility,
              hydrated: false,
            }));
            this.#onOpenAsset(cover.id, clusterList);
            return;
          }
          this.#centerLat = avgLat;
          this.#centerLon = avgLon;
          this.#setZoom(Math.min(MAX_ZOOM, this.#zoom + 2));
        });
        frag.appendChild(btn);
      }
    }

    this.#markersLayer.replaceChildren(frag);
  }

  activate(params = {}) {
    const nextAlbumId = String(params?.albumId || '').trim();
    const albumChanged = nextAlbumId !== this.#albumId;
    if (albumChanged) {
      this.#albumId = nextAlbumId;
      this.#hasFittedOnce = false;
      this.#loaded = false;
      this.#dirty = true;
      this.#markers = [];
      this.#flatAll = [];
    }
    this.#toolbar.hidden = Boolean(this.#albumId);
    this.#albumBanner.hidden = !this.#albumId;

    this.#active = true;
    this.#rootEl.hidden = false;
    if (!this.#loaded || this.#dirty) {
      this.#loadMarkers();
    } else {
      this.#onCountChange(this.#markers.length);
      this.#scheduleRender();
    }
  }

  deactivate() {
    this.#active = false;
    this.#rootEl.hidden = true;
    if (this.#abortCtrl) {
      this.#abortCtrl.abort();
      this.#abortCtrl = null;
    }
    if (this.#renderRAF) {
      window.cancelAnimationFrame(this.#renderRAF);
      this.#renderRAF = 0;
    }
  }

  reset() {
    this.deactivate();
    this.#loaded = false;
    this.#dirty = false;
    this.#hasFittedOnce = false;
    this.#albumId = '';
    this.#markers = [];
    this.#flatAll = [];
    this.#toolbar.hidden = false;
    this.#albumBanner.hidden = true;
    this.#isFavorite = false;
    this.#isArchived = false;
    this.#dateAfter = '';
    this.#dateBefore = '';
    this.#zoom = DEFAULT_ZOOM;
    this.#favInput.checked = false;
    this.#scopeSelect.value = 'timeline';
    this.#afterInput.value = '';
    this.#beforeInput.value = '';
    this.#clearTilePool();
    this.#lastTileTemplate = '';
    this.#markersLayer.replaceChildren();
    this.#emptyOverlay.hidden = true;
  }

  onLibraryEvent(event) {
    if (!event) return;
    if (
      event.type === 'assets:patched'
      || event.type === 'assets:trashed'
      || event.type === 'assets:purged'
      || event.type === 'assets:restored'
      || event.type === 'library:uploaded'
      || event.type === 'library:scanned'
    ) {
      this.#dirty = true;
      if (this.#active) {
        this.#loadMarkers();
      }
    }
  }
}
