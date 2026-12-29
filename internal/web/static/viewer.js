import { getAsset } from './api.js';
import { icon } from './icons.js';
import { library as defaultLibrary } from './library.js';
import { assetThumbnailUrl } from './utils.js';
import { createInfoController, formatLocalDateTimeWithOffset } from './viewer-info.js';
import { createStackController, dtoToViewerItem } from './viewer-stack.js';

export { formatLocalDateTimeWithOffset };

const SWIPE_THRESHOLD_PX = 50;
const VIDEO_CONTROLS_GUARD_PX = 56;

let ui = null;

const state = {
  api: null,
  items: [],
  index: -1,
  busyFav: false,
  busyArchive: false,
  busyLock: false,
  busyRestore: false,
  busyDelete: false,
  livePlaying: false,
  liveLoading: false,
  liveMuted: true,
  liveReqId: 0,
  renderToken: 0,
  hydrateAbort: null,
  touchStart: null,
};

function makeIconBtn(iconName, ariaLabel, title, autofocus = false) {
  const btn = document.createElement('button');
  btn.type = 'button';
  btn.className = 'viewer-icon-btn';
  btn.setAttribute('aria-label', ariaLabel);
  if (title) btn.title = title;
  if (autofocus) btn.setAttribute('autofocus', '');
  btn.appendChild(icon(iconName, 20));
  return btn;
}

function viewerCaps() {
  const c = state.api?.capabilities || {};
  return {
    canEdit: c.canEdit !== false,
    canDownload: c.canDownload !== false,
    showMetadata: c.showMetadata !== false,
  };
}

function outerItem() {
  if (state.index < 0 || state.index >= state.items.length) return null;
  return state.items[state.index];
}

function currentItem() {
  if (state.index < 0 || state.index >= state.items.length) return null;
  return ui?.stackCtrl.getActiveItem() || state.items[state.index];
}

function viewerThumbUrl(id, size, item = null) {
  if (state.api?.thumbnailUrl) {
    return state.api.thumbnailUrl(id, size);
  }
  const lib = state.api?.library || defaultLibrary;
  const rev = lib.getAssetEditRev?.(id) || 0;
  const c = item && item.id === id ? item.thumbVer : undefined;
  return assetThumbnailUrl(id, size, { c, rev });
}

function viewerOriginalUrl(id) {
  if (state.api?.originalUrl) return state.api.originalUrl(id);
  return `/api/assets/${encodeURIComponent(id)}/original`;
}

function viewerVideoPlaybackUrl(id) {
  if (state.api?.videoPlaybackUrl) return state.api.videoPlaybackUrl(id);
  return `/api/assets/${encodeURIComponent(id)}/video/playback`;
}

function ensureUI() {
  if (ui) return ui;

  const root = document.getElementById('viewer-root');
  if (!root) return null;

  const dialog = document.createElement('dialog');
  dialog.className = 'viewer-dialog';
  dialog.setAttribute('aria-label', '媒体查看器');

  const layout = document.createElement('div');
  layout.className = 'viewer-layout';

  const main = document.createElement('div');
  main.className = 'viewer-main';

  const topbar = document.createElement('header');
  topbar.className = 'viewer-topbar';

  const left = document.createElement('div');
  left.className = 'viewer-topbar-left';

  const closeBtn = makeIconBtn('arrowLeft', '关闭查看器', '关闭', true);
  const counter = document.createElement('span');
  counter.className = 'viewer-counter';
  counter.setAttribute('aria-live', 'polite');
  left.append(closeBtn, counter);

  const right = document.createElement('div');
  right.className = 'viewer-topbar-right';

  const liveBtn = document.createElement('button');
  liveBtn.type = 'button';
  liveBtn.className = 'viewer-live-btn';
  liveBtn.setAttribute('aria-pressed', 'false');
  liveBtn.title = '播放实况视频';
  liveBtn.hidden = true;
  const liveLabel = document.createElement('span');
  liveLabel.textContent = '实况';
  liveBtn.append(icon('live', 16), liveLabel);

  const liveMuteBtn = makeIconBtn('volumeOff', '取消静音', '取消静音');
  liveMuteBtn.setAttribute('aria-pressed', 'true');
  liveMuteBtn.hidden = true;

  const favBtn = makeIconBtn('heart', '收藏', '收藏');
  const archiveBtn = makeIconBtn('archive', '归档', '归档');
  const lockBtn = makeIconBtn('lock', '移入锁定文件夹', '移入锁定文件夹');
  const addToAlbumBtn = makeIconBtn('albums', '添加到相册', '添加到相册');
  const shareBtn = makeIconBtn('share', '分享', '分享');
  const setCoverBtn = makeIconBtn('cover', '设为相册封面', '设为相册封面');
  setCoverBtn.hidden = true;
  const removeFromAlbumBtn = makeIconBtn('folderMinus', '移出相册', '移出相册');
  removeFromAlbumBtn.hidden = true;
  const restoreBtn = makeIconBtn('restore', '还原', '还原');
  restoreBtn.hidden = true;
  const downloadLink = document.createElement('a');
  downloadLink.className = 'viewer-icon-btn';
  downloadLink.setAttribute('aria-label', '下载原图');
  downloadLink.title = '下载原图';
  downloadLink.setAttribute('download', '');
  downloadLink.appendChild(icon('download', 20));

  const deleteBtn = makeIconBtn('trash', '移入回收站', '移入回收站');
  const infoBtn = makeIconBtn('info', '切换详情面板', '详情 (I)');
  infoBtn.setAttribute('aria-expanded', 'false');
  infoBtn.setAttribute('aria-controls', 'viewer-info-panel');

  right.append(
    liveBtn,
    liveMuteBtn,
    favBtn,
    archiveBtn,
    lockBtn,
    addToAlbumBtn,
    shareBtn,
    setCoverBtn,
    removeFromAlbumBtn,
    restoreBtn,
    downloadLink,
    deleteBtn,
    infoBtn,
  );
  topbar.append(left, right);

  const stage = document.createElement('div');
  stage.className = 'viewer-stage';

  const prevBtn = document.createElement('button');
  prevBtn.type = 'button';
  prevBtn.className = 'viewer-nav-btn viewer-nav-prev';
  prevBtn.setAttribute('aria-label', '上一张');
  prevBtn.title = '上一张 (←)';
  prevBtn.appendChild(icon('chevronLeft', 28));

  const mediaHost = document.createElement('div');
  mediaHost.className = 'viewer-media-host';

  const nextBtn = document.createElement('button');
  nextBtn.type = 'button';
  nextBtn.className = 'viewer-nav-btn viewer-nav-next';
  nextBtn.setAttribute('aria-label', '下一张');
  nextBtn.title = '下一张 (→)';
  nextBtn.appendChild(icon('chevronRight', 28));

  stage.append(prevBtn, mediaHost, nextBtn);

  const stackCtrl = createStackController({
    getApi: () => state.api,
    getCaps: viewerCaps,
    getOuterItem: outerItem,
    getCurrentItem: currentItem,
    getThumbUrl: viewerThumbUrl,
    invalidateDetail: (id) => infoCtrl.deleteCached(id),
    onStackChanged: ({ preserveStack }) => renderCurrent({ preserveStack }),
  });

  const infoCtrl = createInfoController({
    getApi: () => state.api,
    getCaps: viewerCaps,
    getCurrentItem: currentItem,
    closeViewer,
    closeDialog: () => dialog.close(),
    onOpenChange: (open) => {
      infoBtn.setAttribute('aria-expanded', String(open));
      infoBtn.classList.toggle('is-active', open);
    },
    onExternalLibraryDetected: (item, externalLibrary) => {
      item.externalLibrary = externalLibrary;
      syncDeleteButton(item);
    },
    onAddToAlbum: addCurrentToAlbum,
    onAssetEditsReverted: (assetId, { ratio, rev }) => {
      const applyRevert = (target) => {
        if (!target || target.id !== assetId) return;
        target.isEdited = false;
        target.thumbVer = '0';
        if (rev) target.thumbRev = rev;
        if (Number.isFinite(ratio) && ratio > 0) {
          target.ratio = ratio;
        }
      };
      applyRevert(currentItem());
      applyRevert(outerItem());
      if (currentItem()?.id === assetId) {
        renderCurrent({ preserveStack: true });
      }
    },
  });

  main.append(topbar, stage, stackCtrl.el);
  layout.append(main, infoCtrl.el);
  dialog.appendChild(layout);
  root.replaceChildren(dialog);

  ui = {
    root,
    dialog,
    counter,
    closeBtn,
    liveBtn,
    liveMuteBtn,
    favBtn,
    archiveBtn,
    lockBtn,
    addToAlbumBtn,
    shareBtn,
    setCoverBtn,
    removeFromAlbumBtn,
    restoreBtn,
    downloadLink,
    deleteBtn,
    infoBtn,
    stage,
    prevBtn,
    nextBtn,
    mediaHost,
    stackCtrl,
    infoCtrl,
  };

  closeBtn.addEventListener('click', closeViewer);
  infoBtn.addEventListener('click', () => infoCtrl.setOpen(!infoCtrl.isOpen()));
  prevBtn.addEventListener('click', () => step(-1));
  nextBtn.addEventListener('click', () => step(1));
  liveBtn.addEventListener('click', toggleLivePhoto);
  liveMuteBtn.addEventListener('click', toggleLiveMute);
  favBtn.addEventListener('click', toggleFavorite);
  archiveBtn.addEventListener('click', toggleArchive);
  lockBtn.addEventListener('click', toggleLock);
  addToAlbumBtn.addEventListener('click', addCurrentToAlbum);
  shareBtn.addEventListener('click', () => {
    const item = currentItem();
    if (!item || item.isTrashed || !state.api?.openShare) return;
    state.api.openShare([item.id]);
  });
  setCoverBtn.addEventListener('click', setCurrentAsAlbumCover);
  removeFromAlbumBtn.addEventListener('click', removeCurrentFromAlbum);
  restoreBtn.addEventListener('click', restoreCurrent);
  deleteBtn.addEventListener('click', deleteCurrent);

  dialog.addEventListener('close', () => {
    // Guard against stale queued close events if openViewer() re-opened the dialog first.
    if (!dialog.open) cleanup();
  });
  dialog.addEventListener('keydown', onKeyDown);

  stage.addEventListener('touchstart', onTouchStart, { passive: true });
  stage.addEventListener('touchend', onTouchEnd, { passive: true });
  stage.addEventListener('touchcancel', () => { state.touchStart = null; }, { passive: true });

  return ui;
}

function discardLiveVideo(video) {
  state.livePlaying = false;
  state.liveLoading = false;
  video.onplaying = null;
  video.onended = null;
  video.onerror = null;
  video.pause();
  video.removeAttribute('src');
  video.load();
  video.remove();
  syncLiveControls(currentItem());
}

function stopLiveVideo() {
  state.livePlaying = false;
  state.liveLoading = false;
  if (!ui) return;
  const liveVideo = ui.mediaHost.querySelector('video.viewer-live-video');
  if (liveVideo) {
    // Pause and hide while keeping the buffered element for instant replay.
    liveVideo.pause();
    liveVideo.classList.remove('is-playing');
  }
  syncLiveControls(currentItem());
}

function createLiveVideo(item) {
  const reqId = state.liveReqId;
  const video = document.createElement('video');
  video.className = 'viewer-media viewer-live-video';
  video.playsInline = true;
  video.muted = state.liveMuted;
  video.preload = 'auto';
  video.src = viewerVideoPlaybackUrl(item.livePhotoVideoId);

  video.onplaying = () => {
    if (reqId !== state.liveReqId || !state.livePlaying) return;
    state.liveLoading = false;
    video.classList.add('is-playing');
    syncLiveControls(currentItem());
  };
  video.onended = () => {
    if (reqId !== state.liveReqId || !state.livePlaying) return;
    stopLiveVideo();
  };
  video.onerror = () => {
    if (reqId !== state.liveReqId) return;
    const wasPlaying = state.livePlaying;
    discardLiveVideo(video);
    if (wasPlaying) {
      state.api?.toast?.('实况视频加载失败', 'error');
    }
  };

  ui.mediaHost.appendChild(video);
  return video;
}

function releaseMedia() {
  state.liveReqId++;
  state.livePlaying = false;
  state.liveLoading = false;
  if (!ui) return;
  const videos = ui.mediaHost.querySelectorAll('video');
  for (const video of videos) {
    video.onplaying = null;
    video.onended = null;
    video.onerror = null;
    video.pause();
    video.removeAttribute('src');
    video.load();
  }
  ui.mediaHost.replaceChildren();
}

function syncLiveControls(item) {
  if (!ui) return;
  const isLive = Boolean(item?.isImage && item?.livePhotoVideoId);
  ui.liveBtn.hidden = !isLive;
  ui.liveMuteBtn.hidden = !isLive;
  if (!isLive) {
    ui.liveBtn.classList.remove('is-loading', 'is-active');
    ui.liveBtn.removeAttribute('aria-busy');
    return;
  }

  const playing = state.livePlaying;
  const loading = playing && state.liveLoading;
  ui.liveBtn.setAttribute('aria-pressed', String(playing));
  ui.liveBtn.classList.toggle('is-active', playing);
  ui.liveBtn.classList.toggle('is-loading', loading);
  if (loading) {
    ui.liveBtn.setAttribute('aria-busy', 'true');
  } else {
    ui.liveBtn.removeAttribute('aria-busy');
  }
  ui.liveBtn.title = playing ? '停止实况视频' : '播放实况视频';

  const muted = state.liveMuted;
  ui.liveMuteBtn.replaceChildren(icon(muted ? 'volumeOff' : 'volumeOn', 20));
  ui.liveMuteBtn.setAttribute('aria-pressed', String(muted));
  ui.liveMuteBtn.setAttribute('aria-label', muted ? '取消静音' : '静音');
  ui.liveMuteBtn.title = muted ? '取消静音' : '静音';
}

function toggleLiveMute() {
  state.liveMuted = !state.liveMuted;
  const liveVideo = ui?.mediaHost.querySelector('video.viewer-live-video');
  if (liveVideo) {
    liveVideo.muted = state.liveMuted;
  }
  syncLiveControls(currentItem());
}

function toggleLivePhoto() {
  const item = currentItem();
  if (!ui || !item || item.hydrated === false || !item.isImage || !item.livePhotoVideoId) return;
  if (state.livePlaying) {
    stopLiveVideo();
    return;
  }

  const reqId = state.liveReqId;
  let video = ui.mediaHost.querySelector('video.viewer-live-video');
  if (!video) {
    video = createLiveVideo(item);
  }
  video.muted = state.liveMuted;
  if (video.readyState >= 1) {
    try {
      video.currentTime = 0;
    } catch {
      // Ignore seek failures before metadata is seekable.
    }
  }
  state.livePlaying = true;
  state.liveLoading = video.readyState < 3;
  syncLiveControls(item);

  const playPromise = video.play();
  if (playPromise && typeof playPromise.catch === 'function') {
    playPromise.catch((err) => {
      if (reqId !== state.liveReqId || !state.livePlaying) return;
      if (err?.name === 'AbortError') return;
      discardLiveVideo(video);
      state.api?.toast?.('无法播放实况视频', 'error');
    });
  }
}

function abortHydrate() {
  if (state.hydrateAbort) {
    state.hydrateAbort.abort();
    state.hydrateAbort = null;
  }
}

function cleanup() {
  state.renderToken++;
  abortHydrate();
  ui?.infoCtrl.reset();
  ui?.stackCtrl.clear();
  releaseMedia();
  state.touchStart = null;
  state.items = [];
  state.index = -1;
  state.busyFav = false;
  state.busyArchive = false;
  state.busyLock = false;
  state.busyRestore = false;
  state.busyDelete = false;
  if (ui) {
    ui.root.hidden = true;
  }
}

function syncDeleteButton(item) {
  if (!ui) return;
  const trashed = Boolean(item?.isTrashed);
  const readOnly = Boolean(item?.externalLibrary);
  if (readOnly) {
    ui.deleteBtn.disabled = true;
    ui.deleteBtn.dataset.readonly = 'true';
    ui.deleteBtn.setAttribute('aria-label', '外部只读图库资产不可删除，请改用归档');
    ui.deleteBtn.title = '外部只读图库资产不可删除，请改用归档';
    return;
  }
  ui.deleteBtn.disabled = state.busyDelete;
  delete ui.deleteBtn.dataset.readonly;
  const delLabel = trashed ? '永久删除' : '移入回收站';
  ui.deleteBtn.setAttribute('aria-label', delLabel);
  ui.deleteBtn.title = delLabel;
}

function setActionButtonsDisabled(disabled) {
  ui.favBtn.disabled = disabled;
  ui.archiveBtn.disabled = disabled;
  ui.lockBtn.disabled = disabled;
  ui.addToAlbumBtn.disabled = disabled;
  ui.shareBtn.disabled = disabled;
  ui.restoreBtn.disabled = disabled;
  ui.deleteBtn.disabled = disabled;
}

function syncFavoriteButton(item) {
  if (!ui) return;
  const fav = Boolean(item?.isFavorite);
  ui.favBtn.replaceChildren(icon(fav ? 'heartFilled' : 'heart', 20));
  ui.favBtn.classList.toggle('is-favorite', fav);
  ui.favBtn.setAttribute('aria-pressed', String(fav));
  ui.favBtn.setAttribute('aria-label', fav ? '取消收藏' : '收藏');
  ui.favBtn.title = fav ? '取消收藏' : '收藏';
}

function syncArchiveButton(item) {
  if (!ui) return;
  const archived = item?.visibility === 'archive';
  ui.archiveBtn.replaceChildren(icon(archived ? 'archiveRestore' : 'archive', 20));
  ui.archiveBtn.classList.toggle('is-active', archived);
  ui.archiveBtn.setAttribute('aria-pressed', String(archived));
  ui.archiveBtn.setAttribute('aria-label', archived ? '取消归档' : '归档');
  ui.archiveBtn.title = archived ? '取消归档' : '归档';
}

function syncLockButton(item) {
  if (!ui) return;
  const locked = item?.visibility === 'locked';
  ui.lockBtn.replaceChildren(icon(locked ? 'unlock' : 'lock', 20));
  ui.lockBtn.classList.toggle('is-active', locked);
  ui.lockBtn.setAttribute('aria-pressed', String(locked));
  ui.lockBtn.setAttribute('aria-label', locked ? '移出锁定文件夹' : '移入锁定文件夹');
  ui.lockBtn.title = locked ? '移出锁定文件夹' : '移入锁定文件夹';
}

async function hydrateItem(item, token) {
  const ctrl = new AbortController();
  state.hydrateAbort = ctrl;
  try {
    const loadAssetFn = state.api?.getAsset || getAsset;
    const dto = await loadAssetFn(item.id, { signal: ctrl.signal });
    if (ctrl.signal.aborted || token !== state.renderToken || currentItem()?.id !== item.id) {
      return;
    }
    ui?.infoCtrl.setCached(item.id, dto);
    Object.assign(item, dtoToViewerItem(dto), { hydrated: true });
    renderCurrent();
  } catch (err) {
    if (err?.name === 'AbortError' || token !== state.renderToken || currentItem()?.id !== item.id) {
      return;
    }
    if (err.status === 403 && state.api?.onLockedForbidden) {
      closeViewer();
      state.api.onLockedForbidden();
      return;
    }
    state.api?.toast?.(err.message || '加载媒体信息失败', 'error');
    if (ui) {
      const errEl = document.createElement('p');
      errEl.className = 'viewer-info-error';
      errEl.textContent = err.message || '加载媒体信息失败';
      ui.mediaHost.replaceChildren(errEl);
    }
  } finally {
    if (state.hydrateAbort === ctrl) {
      state.hydrateAbort = null;
    }
  }
}

function renderCurrent({ preserveStack = false } = {}) {
  const item = currentItem();
  if (!ui || !item) return;

  const token = ++state.renderToken;
  abortHydrate();
  releaseMedia();
  if (!preserveStack) {
    ui.stackCtrl.clear();
  }

  const total = state.items.length;
  ui.counter.textContent = `${state.index + 1} / ${total}`;

  const single = total <= 1;
  ui.prevBtn.hidden = single;
  ui.nextBtn.hidden = single;
  ui.prevBtn.disabled = state.index <= 0;
  ui.nextBtn.disabled = state.index >= total - 1;

  const caps = viewerCaps();
  ui.downloadLink.hidden = !caps.canDownload;
  ui.downloadLink.href = caps.canDownload ? viewerOriginalUrl(item.id) : '';
  ui.infoBtn.hidden = !caps.showMetadata;
  if (!caps.showMetadata && ui.infoCtrl.isOpen()) {
    ui.infoCtrl.setOpen(false);
  }

  if (item.hydrated === false) {
    const cached = ui.infoCtrl.getCached(item.id);
    if (cached) {
      Object.assign(item, dtoToViewerItem(cached), { hydrated: true });
    } else {
      ui.infoCtrl.abort();
      ui.favBtn.hidden = !caps.canEdit;
      ui.archiveBtn.hidden = !caps.canEdit;
      ui.lockBtn.hidden = !caps.canEdit;
      ui.addToAlbumBtn.hidden = !caps.canEdit;
      ui.shareBtn.hidden = !caps.canEdit || !state.api?.openShare;
      ui.setCoverBtn.hidden = true;
      ui.removeFromAlbumBtn.hidden = true;
      ui.restoreBtn.hidden = true;
      ui.deleteBtn.hidden = !caps.canEdit;
      syncFavoriteButton(null);
      syncArchiveButton(null);
      syncLockButton(null);
      syncLiveControls(null);
      delete ui.deleteBtn.dataset.readonly;
      setActionButtonsDisabled(true);
      const loading = document.createElement('p');
      loading.className = 'viewer-info-note';
      loading.setAttribute('role', 'status');
      loading.textContent = '正在加载…';
      ui.mediaHost.replaceChildren(loading);
      if (ui.infoCtrl.isOpen()) {
        ui.infoCtrl.showLoading();
      }
      hydrateItem(item, token);
      return;
    }
  }

  const trashed = Boolean(item.isTrashed);
  const locked = item.visibility === 'locked';
  const activeAlbum = !trashed && !locked && caps.canEdit ? state.api?.getActiveAlbum?.() : null;
  ui.favBtn.hidden = trashed || !caps.canEdit;
  ui.archiveBtn.hidden = trashed || locked || !caps.canEdit;
  ui.lockBtn.hidden = trashed || !caps.canEdit;
  ui.addToAlbumBtn.hidden = trashed || locked || !caps.canEdit;
  ui.shareBtn.hidden = trashed || locked || !caps.canEdit || !state.api?.openShare;
  ui.setCoverBtn.hidden = !activeAlbum;
  ui.removeFromAlbumBtn.hidden = !activeAlbum;
  ui.restoreBtn.hidden = !trashed || !caps.canEdit;
  ui.deleteBtn.hidden = !caps.canEdit;
  ui.favBtn.disabled = state.busyFav;
  ui.archiveBtn.disabled = state.busyArchive;
  ui.lockBtn.disabled = state.busyLock;
  ui.addToAlbumBtn.disabled = false;
  ui.shareBtn.disabled = false;
  ui.restoreBtn.disabled = state.busyRestore;
  syncDeleteButton(item);
  syncFavoriteButton(item);
  syncArchiveButton(item);
  syncLockButton(item);
  syncLiveControls(item);

  if (item.isImage) {
    const img = document.createElement('img');
    img.className = 'viewer-media viewer-img';
    img.src = viewerThumbUrl(item.id, 'preview', item);
    img.alt = '照片预览';
    img.decoding = 'async';
    ui.mediaHost.appendChild(img);

    if (item.livePhotoVideoId) {
      const reqId = state.liveReqId;
      const startPreload = () => {
        if (reqId !== state.liveReqId || !ui) return;
        if (ui.mediaHost.querySelector('video.viewer-live-video')) return;
        createLiveVideo(item);
      };
      if (img.complete) {
        startPreload();
      } else {
        img.onload = startPreload;
        img.onerror = startPreload;
      }
    }
  } else {
    const video = document.createElement('video');
    video.className = 'viewer-media viewer-video';
    video.src = viewerVideoPlaybackUrl(item.id);
    video.controls = true;
    video.playsInline = true;
    video.preload = 'metadata';
    ui.mediaHost.appendChild(video);
  }

  if (ui.infoCtrl.isOpen()) {
    ui.infoCtrl.load(item.id);
  }
  if (preserveStack) {
    ui.stackCtrl.render();
  } else {
    ui.stackCtrl.loadForOuter(outerItem());
  }
}

function step(delta) {
  const nextIdx = state.index + delta;
  if (nextIdx < 0 || nextIdx >= state.items.length) return;
  state.index = nextIdx;
  renderCurrent();
}

async function toggleLock() {
  const item = currentItem();
  if (!item || item.hydrated === false || item.isTrashed || state.busyLock) return;

  const isLocked = item.visibility === 'locked';
  state.busyLock = true;
  ui.lockBtn.disabled = true;
  try {
    if (isLocked) {
      const lib = state.api?.library || defaultLibrary;
      await lib.setAssetsVisibility([item.id], 'timeline');
      ui.infoCtrl.deleteCached(item.id);
      state.api?.toast?.('已移出锁定文件夹');
    } else if (state.api?.moveToLocked) {
      const moved = await state.api.moveToLocked([item.id], { fromViewer: true });
      if (!moved) return;
      ui.infoCtrl.deleteCached(item.id);
    } else {
      return;
    }

    const active = currentItem();
    if (!active || active.id !== item.id) return;

    const st = ui.stackCtrl.getStack();
    if (st && ui.stackCtrl.hasAsset(item.id)) {
      const remaining = st.assets.filter((a) => a.id !== item.id);
      await ui.stackCtrl.refreshOrDissolve(st.id, {
        remaining,
        fallbackItem: remaining[0] || null,
        prevActiveIdx: st.activeIndex,
      });
      renderCurrent({ preserveStack: true });
      return;
    }

    const idx = state.items.findIndex((entry) => entry.id === item.id);
    if (idx !== -1) state.items.splice(idx, 1);

    if (state.items.length === 0) {
      ui.dialog.close();
      return;
    }
    state.index = Math.min(state.index, state.items.length - 1);
    renderCurrent();
  } catch (err) {
    if (err.status === 403 && isLocked && state.api?.onLockedForbidden) {
      closeViewer();
      state.api.onLockedForbidden();
      return;
    }
    state.api?.toast?.(err.message || '操作失败', 'error');
  } finally {
    state.busyLock = false;
    if (ui) ui.lockBtn.disabled = false;
  }
}

async function toggleArchive() {
  const item = currentItem();
  if (!item || item.hydrated === false || item.isTrashed || state.busyArchive) return;

  const nextVis = item.visibility === 'archive' ? 'timeline' : 'archive';
  state.busyArchive = true;
  ui.archiveBtn.disabled = true;
  try {
    const lib = state.api?.library || defaultLibrary;
    await lib.setAssetsVisibility([item.id], nextVis);
    item.visibility = nextVis;
    const cached = ui.infoCtrl.getCached(item.id);
    if (cached) {
      cached.visibility = nextVis;
      cached.isArchived = nextVis === 'archive';
    }
    syncArchiveButton(item);
    state.api?.toast?.(nextVis === 'archive' ? '已归档' : '已取消归档');
    const st = ui.stackCtrl.getStack();
    if (nextVis !== 'timeline' && st && ui.stackCtrl.hasAsset(item.id)) {
      const remaining = st.assets.filter((a) => a.id !== item.id);
      const kept = await ui.stackCtrl.refreshOrDissolve(st.id, {
        remaining,
        fallbackItem: item,
        prevActiveIdx: st.activeIndex,
      });
      if (kept) {
        renderCurrent({ preserveStack: true });
      }
    }
  } catch (err) {
    state.api?.toast?.(err.message || '操作失败', 'error');
  } finally {
    state.busyArchive = false;
    if (ui) ui.archiveBtn.disabled = false;
  }
}

async function toggleFavorite() {
  const item = currentItem();
  if (!item || item.hydrated === false || state.busyFav) return;

  const next = !item.isFavorite;
  state.busyFav = true;
  ui.favBtn.disabled = true;
  try {
    const lib = state.api?.library || defaultLibrary;
    await lib.setAssetsFavorite([item.id], next);
    item.isFavorite = next;
    const cached = ui.infoCtrl.getCached(item.id);
    if (cached) cached.isFavorite = next;
    syncFavoriteButton(item);
    state.api?.toast?.(next ? '已收藏' : '已取消收藏');
  } catch (err) {
    state.api?.toast?.(err.message || '操作失败', 'error');
  } finally {
    state.busyFav = false;
    if (ui) ui.favBtn.disabled = false;
  }
}

async function addCurrentToAlbum() {
  const item = currentItem();
  if (!item || item.isTrashed || !state.api?.openAddToAlbum) return;
  const added = await state.api.openAddToAlbum([item.id]);
  if (added && ui?.infoCtrl.isOpen() && currentItem()?.id === item.id) {
    ui.infoCtrl.deleteCached(item.id);
    ui.infoCtrl.load(item.id);
  }
}

async function setCurrentAsAlbumCover() {
  const item = currentItem();
  const album = state.api?.getActiveAlbum?.();
  if (!item || !album) return;
  ui.setCoverBtn.disabled = true;
  try {
    const lib = state.api?.library || defaultLibrary;
    await lib.setAlbumCover(album.id, item.id);
    state.api?.toast?.('已设为相册封面');
  } catch (err) {
    state.api?.toast?.(err.message || '设置封面失败', 'error');
  } finally {
    if (ui) ui.setCoverBtn.disabled = false;
  }
}

async function removeCurrentFromAlbum() {
  const item = currentItem();
  const album = state.api?.getActiveAlbum?.();
  if (!item || !album) return;
  ui.removeFromAlbumBtn.disabled = true;
  try {
    const lib = state.api?.library || defaultLibrary;
    await lib.removeAlbumAssets(album.id, [item.id]);
    ui.infoCtrl.deleteCached(item.id);

    const idx = state.items.findIndex((entry) => entry.id === item.id);
    if (idx !== -1) state.items.splice(idx, 1);

    state.api?.toast?.('已从相册移出');
    if (state.items.length === 0) {
      ui.dialog.close();
      return;
    }
    state.index = Math.min(state.index, state.items.length - 1);
    renderCurrent();
  } catch (err) {
    state.api?.toast?.(err.message || '移出相册失败', 'error');
  } finally {
    if (ui) ui.removeFromAlbumBtn.disabled = false;
  }
}

async function restoreCurrent() {
  const item = currentItem();
  if (!item || item.hydrated === false || !item.isTrashed || state.busyRestore) return;

  state.busyRestore = true;
  ui.restoreBtn.disabled = true;
  try {
    const lib = state.api?.library || defaultLibrary;
    await lib.restoreAssets([item.id]);
    ui.infoCtrl.deleteCached(item.id);

    const idx = state.items.findIndex((entry) => entry.id === item.id);
    if (idx !== -1) state.items.splice(idx, 1);

    state.api?.toast?.('已还原');
    if (state.items.length === 0) {
      ui.dialog.close();
      return;
    }
    state.index = Math.min(state.index, state.items.length - 1);
    renderCurrent();
  } catch (err) {
    state.api?.toast?.(err.message || '还原失败', 'error');
  } finally {
    state.busyRestore = false;
    if (ui) ui.restoreBtn.disabled = false;
  }
}

async function deleteCurrent() {
  const item = currentItem();
  if (!item || item.hydrated === false || state.busyDelete || !state.api?.confirm) return;
  if (item.externalLibrary) {
    state.api?.toast?.('外部只读图库资产不可删除，请改用归档', 'error');
    return;
  }

  const permanent = Boolean(item.isTrashed);
  const confirmed = await state.api.confirm(
    permanent
      ? {
          title: '永久删除这项内容？',
          message: '原文件及缩略图将被立即删除且无法恢复。',
          confirmLabel: '永久删除',
        }
      : {
          title: '移入回收站？',
          message: '可在回收站中还原，超过保留期后将自动永久删除。',
          confirmLabel: '移入回收站',
        },
  );
  if (!confirmed) return;

  // Guard in case viewer closed or navigated while confirm dialog was open.
  const active = currentItem();
  if (!active || active.id !== item.id) return;

  state.busyDelete = true;
  ui.deleteBtn.disabled = true;
  try {
    const lib = state.api?.library || defaultLibrary;
    await lib.deleteAssets([item.id], permanent);
    ui.infoCtrl.deleteCached(item.id);

    const st = ui.stackCtrl.getStack();
    if (st && ui.stackCtrl.hasAsset(item.id)) {
      const remaining = st.assets.filter((a) => a.id !== item.id);
      state.api?.toast?.(permanent ? '已永久删除' : '已移入回收站');
      await ui.stackCtrl.refreshOrDissolve(st.id, {
        remaining,
        fallbackItem: remaining[0] || null,
        prevActiveIdx: st.activeIndex,
      });
      renderCurrent({ preserveStack: true });
      return;
    }

    const idx = state.items.findIndex((entry) => entry.id === item.id);
    if (idx !== -1) state.items.splice(idx, 1);

    state.api?.toast?.(permanent ? '已永久删除' : '已移入回收站');
    if (state.items.length === 0) {
      ui.dialog.close();
      return;
    }
    state.index = Math.min(state.index, state.items.length - 1);
    renderCurrent();
  } catch (err) {
    state.api?.toast?.(err.message || '删除失败', 'error');
  } finally {
    state.busyDelete = false;
    if (ui) syncDeleteButton(currentItem());
  }
}

function onKeyDown(event) {
  if (event.metaKey || event.ctrlKey || event.altKey) return;
  const confirmEl = document.getElementById('confirm-dialog');
  if (confirmEl?.open) return;

  const target = event.target;
  if (target instanceof HTMLElement) {
    const tag = target.tagName;
    if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || target.isContentEditable) {
      return;
    }
    if (tag === 'VIDEO' && (event.key === 'ArrowLeft' || event.key === 'ArrowRight')) {
      return;
    }
  }

  if (event.key === 'ArrowLeft') {
    event.preventDefault();
    step(-1);
  } else if (event.key === 'ArrowRight') {
    event.preventDefault();
    step(1);
  } else if (event.key === 'i' || event.key === 'I') {
    if (!viewerCaps().showMetadata) return;
    event.preventDefault();
    ui?.infoCtrl.setOpen(!ui.infoCtrl.isOpen());
  }
}

function onTouchStart(event) {
  if (event.touches.length !== 1) {
    state.touchStart = null;
    return;
  }
  const touch = event.touches[0];
  const target = event.target;
  if (target instanceof HTMLVideoElement) {
    const rect = target.getBoundingClientRect();
    if (touch.clientY > rect.bottom - VIDEO_CONTROLS_GUARD_PX) {
      state.touchStart = null;
      return;
    }
  }
  if (target instanceof Element && target.closest('button, a')) {
    state.touchStart = null;
    return;
  }
  state.touchStart = { x: touch.clientX, y: touch.clientY };
}

function onTouchEnd(event) {
  const start = state.touchStart;
  state.touchStart = null;
  if (!start || event.changedTouches.length !== 1) return;

  const touch = event.changedTouches[0];
  const dx = touch.clientX - start.x;
  const dy = touch.clientY - start.y;
  if (Math.abs(dx) < SWIPE_THRESHOLD_PX || Math.abs(dx) < Math.abs(dy) * 1.4) {
    return;
  }
  step(dx < 0 ? 1 : -1);
}

export function closeViewer() {
  if (!ui) return;
  if (ui.dialog.open) {
    ui.dialog.close();
  }
  cleanup();
}

export function openViewer(assetId, flatList, api) {
  const list = Array.isArray(flatList) ? flatList.map((item) => ({ ...item })) : [];
  const idx = list.findIndex((item) => item.id === assetId);
  if (idx === -1) return;

  const els = ensureUI();
  if (!els) return;

  state.api = api;
  state.items = list;
  state.index = idx;
  els.infoCtrl.reset();
  els.stackCtrl.clear();
  state.busyFav = false;
  state.busyArchive = false;
  state.busyLock = false;
  state.busyRestore = false;
  state.busyDelete = false;

  els.root.hidden = false;
  if (!els.dialog.open) {
    els.dialog.showModal();
  }
  els.infoCtrl.setOpen(false);
  renderCurrent();
}
