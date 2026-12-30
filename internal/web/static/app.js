import {
  setUnauthorizedHandler,
  getServerConfig,
  getPublicConfig,
  adminSignUp,
  login,
  logout,
  getMe,
  getConfig,
  getAdminStatus,
  getStorage,
  getAuthStatus,
} from './api.js';
import { initTheme } from './theme.js';
import { icon } from './icons.js';
import { library } from './library.js';
import { TimelineView } from './timeline.js';
import { MemoriesStrip } from './memories.js';
import { createUploadManager } from './upload.js';
import { createSelectionBar, startBulkDownload } from './selection-bar.js';
import {
  readSearchParamsFromURL,
  buildSearchURL,
  applyAvatarElement,
  isWebAuthnAvailable,
  attachPasswordToggle,
} from './utils.js';

const MOBILE_QUERY = window.matchMedia('(max-width: 859px)');

const ROUTES = {
  '/photos': { key: 'photos', title: '照片', showUpload: true },
  '/favorites': { key: 'favorites', title: '收藏', showUpload: true },
  '/albums': { key: 'albums', title: '相册', resetHeader: true, showNewAlbum: true },
  '/tags': { key: 'tags', title: '标签', resetHeader: true },
  '/places': { key: 'places', title: '地点', resetHeader: true },
  '/map': {
    key: 'map',
    guard: () => state.mapEnabled,
    resetHeader: true,
    getParams: () => ({ albumId: new URLSearchParams(window.location.search).get('albumId') || '' }),
    getTitle: (params) => (params.albumId ? '相册足迹' : '地图'),
  },
  '/folders': { key: 'folders', title: '文件夹' },
  '/shared-links': { key: 'shared-links', title: '分享', resetHeader: true },
  '/archive': { key: 'archive', title: '归档', showUpload: true },
  '/locked': { key: 'locked', title: '锁定文件夹', clearCount: true },
  '/search': {
    key: 'search',
    title: '搜索',
    showUpload: true,
    getParams: () => ({ filters: readSearchParamsFromURL(window.location.search) }),
  },
  '/trash': { key: 'trash', title: '回收站' },
  '/admin': { key: 'admin', title: '管理', resetHeader: true },
};

const KNOWN_APP_ROUTES = new Set(Object.keys(ROUTES));

function matchSingleSegmentRoute(pathname, prefix) {
  if (!pathname.startsWith(prefix)) return '';
  const raw = pathname.slice(prefix.length);
  if (!raw || raw.includes('/') || raw.includes('\\') || raw.startsWith('.')) return '';
  try {
    return decodeURIComponent(raw);
  } catch {
    return raw;
  }
}

function matchAlbumDetailRoute(pathname) {
  return matchSingleSegmentRoute(pathname, '/albums/');
}

function matchTagDetailRoute(pathname) {
  return matchSingleSegmentRoute(pathname, '/tags/');
}

const els = {
  bootView: document.getElementById('boot-view'),
  loginView: document.getElementById('login-view'),
  loginForm: document.getElementById('login-form'),
  loginEmail: document.getElementById('login-email'),
  loginPassword: document.getElementById('login-password'),
  loginError: document.getElementById('login-error'),
  loginSubmit: document.getElementById('login-submit'),
  loginPasskeySection: document.getElementById('login-passkey-section'),
  loginPasskeyBtn: document.getElementById('login-passkey-btn'),
  setupView: document.getElementById('setup-view'),
  setupForm: document.getElementById('setup-form'),
  setupEmail: document.getElementById('setup-email'),
  setupName: document.getElementById('setup-name'),
  setupPassword: document.getElementById('setup-password'),
  setupPasswordToggle: document.getElementById('setup-password-toggle'),
  setupError: document.getElementById('setup-error'),
  setupSubmit: document.getElementById('setup-submit'),
  appShell: document.getElementById('app-shell'),
  mainColumn: document.querySelector('.main-column'),
  navDrawer: document.getElementById('nav-drawer'),
  drawerOpenBtn: document.getElementById('drawer-open'),
  drawerCloseBtn: document.getElementById('drawer-close'),
  navMap: document.getElementById('nav-map'),
  navAdmin: document.getElementById('nav-admin'),
  storageCard: document.getElementById('storage-card'),
  storagePct: document.getElementById('storage-pct'),
  storageProgress: document.getElementById('storage-progress'),
  storageDetail: document.getElementById('storage-detail'),
  userAvatar: document.getElementById('user-avatar'),
  userName: document.getElementById('user-name'),
  userEmail: document.getElementById('user-email'),
  logoutBtn: document.getElementById('logout-btn'),
  pageTitle: document.getElementById('page-title'),
  pageCount: document.getElementById('page-count'),
  globalSearchForm: document.getElementById('global-search-form'),
  globalSearchInput: document.getElementById('global-search-input'),
  globalSearchSubmit: document.getElementById('global-search-submit'),
  globalSearchFilterBtn: document.getElementById('global-search-filter-btn'),
  albumBackBtn: document.getElementById('album-back-btn'),
  tagBackBtn: document.getElementById('tag-back-btn'),
  uploadFileInput: document.getElementById('upload-file-input'),
  uploadBtn: document.getElementById('upload-btn'),
  uploadDropzone: document.getElementById('upload-dropzone'),
  uploadPanel: document.getElementById('upload-panel'),
  newAlbumBtn: document.getElementById('new-album-btn'),
  albumAddPhotosBtn: document.getElementById('album-add-photos-btn'),
  albumMapBtn: document.getElementById('album-map-btn'),
  albumShareBtn: document.getElementById('album-share-btn'),
  albumDownloadBtn: document.getElementById('album-download-btn'),
  albumEditBtn: document.getElementById('album-edit-btn'),
  albumDeleteBtn: document.getElementById('album-delete-btn'),
  tagEditBtn: document.getElementById('tag-edit-btn'),
  tagDeleteBtn: document.getElementById('tag-delete-btn'),
  emptyTrashBtn: document.getElementById('empty-trash-btn'),
  lockedNowBtn: document.getElementById('locked-now-btn'),
  selectModeBtn: document.getElementById('select-mode-btn'),
  memoriesStripRoot: document.getElementById('memories-strip-root'),
  timelinePhotosRoot: document.getElementById('timeline-photos-root'),
  timelineFavoritesRoot: document.getElementById('timeline-favorites-root'),
  albumsRoot: document.getElementById('albums-root'),
  albumDetailHeader: document.getElementById('album-detail-header'),
  timelineAlbumRoot: document.getElementById('timeline-album-root'),
  tagsRoot: document.getElementById('tags-root'),
  tagDetailHeader: document.getElementById('tag-detail-header'),
  timelineTagRoot: document.getElementById('timeline-tag-root'),
  placesRoot: document.getElementById('places-root'),
  mapRoot: document.getElementById('map-root'),
  foldersRoot: document.getElementById('folders-root'),
  sharedLinksRoot: document.getElementById('shared-links-root'),
  timelineArchiveRoot: document.getElementById('timeline-archive-root'),
  lockedRoot: document.getElementById('locked-root'),
  searchRoot: document.getElementById('search-root'),
  timelineTrashRoot: document.getElementById('timeline-trash-root'),
  adminRoot: document.getElementById('admin-root'),
  confirmDialog: document.getElementById('confirm-dialog'),
  confirmTitle: document.getElementById('confirm-title'),
  confirmMessage: document.getElementById('confirm-message'),
  confirmOkBtn: document.getElementById('confirm-ok-btn'),
  toastRegion: document.getElementById('toast-region'),
};

const state = {
  user: null,
  initialized: true,
  externalDomain: '',
  mapEnabled: false,
  mapTileUrl: '',
  passkeyEnabled: false,
  route: '/photos',
  confirmResolve: null,
};

let activeView = null;
let activeSelectionView = null;
let routeNavToken = 0;
let viewerOpenToken = 0;
let mapTileUrlLoaded = false;
let mapTileUrlPromise = null;
let pendingSearchPanelOpen = false;

const viewInstances = new Map();
const viewPending = new Map();
const selectableViews = new Set();
const SELECTABLE_VIEW_KEYS = new Set([
  'photos',
  'favorites',
  'album-detail',
  'tag-detail',
  'folders',
  'archive',
  'locked',
  'search',
  'trash',
]);

let viewerModule = null;
let viewerModulePromise = null;
let albumsModulePromise = null;
let tagsModulePromise = null;
let sharedLinksModulePromise = null;
let passkeysModulePromise = null;

function loadViewerModule() {
  if (viewerModule) return Promise.resolve(viewerModule);
  if (!viewerModulePromise) {
    viewerModulePromise = import('./viewer.js')
      .then((mod) => {
        viewerModule = mod;
        return mod;
      })
      .catch((err) => {
        viewerModulePromise = null;
        throw err;
      });
  }
  return viewerModulePromise;
}

function loadAlbumsModule() {
  if (!albumsModulePromise) {
    albumsModulePromise = import('./albums.js').catch((err) => {
      albumsModulePromise = null;
      throw err;
    });
  }
  return albumsModulePromise;
}

function loadTagsModule() {
  if (!tagsModulePromise) {
    tagsModulePromise = import('./tags.js').catch((err) => {
      tagsModulePromise = null;
      throw err;
    });
  }
  return tagsModulePromise;
}

function loadSharedLinksModule() {
  if (!sharedLinksModulePromise) {
    sharedLinksModulePromise = import('./shared-links.js').catch((err) => {
      sharedLinksModulePromise = null;
      throw err;
    });
  }
  return sharedLinksModulePromise;
}

function loadPasskeysModule() {
  if (!passkeysModulePromise) {
    passkeysModulePromise = import('./passkeys.js').catch((err) => {
      passkeysModulePromise = null;
      throw err;
    });
  }
  return passkeysModulePromise;
}

function ensureMapTileUrl() {
  if (mapTileUrlLoaded || !state.mapEnabled || !state.user?.isAdmin) {
    return Promise.resolve(state.mapTileUrl);
  }
  if (!mapTileUrlPromise) {
    mapTileUrlPromise = getAdminStatus()
      .then((status) => {
        state.mapTileUrl = String(status?.map?.tileUrl || '');
        mapTileUrlLoaded = true;
        return state.mapTileUrl;
      })
      .catch(() => {
        state.mapTileUrl = '';
        mapTileUrlPromise = null;
        return '';
      });
  }
  return mapTileUrlPromise;
}

function updatePageCount(total, { selectable = true, isTrash = false } = {}) {
  els.pageCount.textContent = total > 0 ? `${total} 项` : '';
  els.selectModeBtn.hidden = !selectable || total === 0;
  els.emptyTrashBtn.hidden = !isTrash || total === 0;
}

const dialogApi = {
  toast: showToast,
};

const viewerApi = {
  toast: showToast,
  confirm: confirmDialog,
  navigate,
  library,
  getActiveAlbum: () => viewInstances.get('album-detail')?.getActiveAlbum() || null,
  moveToLocked: (ids, opts) => moveAssetsToLocked(ids, opts),
  onLockedForbidden: () => viewInstances.get('locked')?.handleElevationLost(),
  openAddToAlbum: async (ids) => {
    try {
      const mod = await loadAlbumsModule();
      return await mod.openAddToAlbumDialog(ids, dialogApi, library);
    } catch (err) {
      showToast(err.message || '加载相册弹窗失败', 'error');
      return false;
    }
  },
  openTagAssets: async (ids) => {
    try {
      const mod = await loadTagsModule();
      return await mod.openTagAssetsDialog(ids, dialogApi, library);
    } catch (err) {
      showToast(err.message || '加载标签弹窗失败', 'error');
      return false;
    }
  },
  openShare: async (ids) => {
    try {
      const mod = await loadSharedLinksModule();
      return mod.openShareDialog({
        mode: 'create',
        type: 'INDIVIDUAL',
        assetIds: ids,
        externalDomain: state.externalDomain,
        toast: showToast,
        library,
      });
    } catch (err) {
      showToast(err.message || '加载分享弹窗失败', 'error');
      return undefined;
    }
  },
};

function closeViewerIfLoaded() {
  viewerOpenToken++;
  viewerModule?.closeViewer();
}

async function moveAssetsToLocked(ids, { fromViewer = false } = {}) {
  const list = Array.isArray(ids) ? ids.filter(Boolean) : [];
  if (!list.length) return false;
  try {
    const status = await getAuthStatus();
    if (!status?.pinCode) {
      const goSetup = await confirmDialog({
        title: '尚未设置 PIN 码',
        message: '移入锁定文件夹前，请先设置一个 6 位数字 PIN 码。是否立即前往设置？',
        confirmLabel: '前往设置',
      });
      if (goSetup) {
        if (fromViewer) closeViewerIfLoaded();
        navigate('/locked');
      }
      return false;
    }
    await library.setAssetsVisibility(list, 'locked');
    showToast(`已移入锁定文件夹 ${list.length} 项`);
    return true;
  } catch (err) {
    showToast(err.message || '移入锁定文件夹失败', 'error');
    return false;
  }
}

async function openAssetInViewer(assetId, flatList) {
  const navToken = routeNavToken;
  const openToken = ++viewerOpenToken;
  try {
    const mod = await loadViewerModule();
    if (navToken !== routeNavToken || openToken !== viewerOpenToken || !state.user) return;
    mod.openViewer(assetId, flatList, viewerApi);
  } catch (err) {
    if (navToken !== routeNavToken || openToken !== viewerOpenToken) return;
    showToast(err.message || '加载预览器失败', 'error');
  }
}

function createTimelineView(rootEl, mode) {
  const view = new TimelineView(rootEl, {
    mode,
    onOpenAsset: openAssetInViewer,
    onSelectionChange(count, selecting) {
      if (activeSelectionView === view) {
        updateSelectionBar(count, selecting);
      }
    },
    onCountChange(total) {
      if (activeView === view) {
        updatePageCount(total, { selectable: true, isTrash: mode === 'trash' });
      }
    },
  });
  return view;
}

function registerView(key, view) {
  viewInstances.set(key, view);
  if (SELECTABLE_VIEW_KEYS.has(key)) {
    selectableViews.add(view);
  }
  return view;
}

const photosView = registerView('photos', createTimelineView(els.timelinePhotosRoot, 'photos'));
registerView('favorites', createTimelineView(els.timelineFavoritesRoot, 'favorites'));
registerView('archive', createTimelineView(els.timelineArchiveRoot, 'archive'));
registerView('trash', createTimelineView(els.timelineTrashRoot, 'trash'));

const memoriesStrip = new MemoriesStrip(els.memoriesStripRoot, {
  onOpenAsset: openAssetInViewer,
  toast: showToast,
});

async function createLazyView(key) {
  switch (key) {
    case 'albums': {
      const { AlbumsListView } = await loadAlbumsModule();
      const view = new AlbumsListView(els.albumsRoot, {
        toast: showToast,
        navigate,
        promptCreateAlbum,
        onCountChange(total) {
          if (activeView === view) {
            updatePageCount(total, { selectable: false });
          }
        },
      });
      return view;
    }
    case 'album-detail': {
      const { AlbumDetailView } = await loadAlbumsModule();
      const view = new AlbumDetailView(els.timelineAlbumRoot, els.albumDetailHeader, {
        toast: showToast,
        onOpenAsset: openAssetInViewer,
        onTitleChange(title) {
          if (activeView === view) {
            els.pageTitle.textContent = title;
            document.title = `${title} · LumaJar`;
          }
        },
        onAlbumNotFound() {
          showToast('相册不存在或已删除', 'error');
          navigate('/albums', { replace: true });
        },
        onSelectionChange(count, selecting) {
          if (activeSelectionView === view) {
            updateSelectionBar(count, selecting);
          }
        },
        onCountChange(total) {
          if (activeView === view) {
            updatePageCount(total, { selectable: true });
          }
        },
      });
      return view;
    }
    case 'tags': {
      const { TagsListView } = await loadTagsModule();
      const view = new TagsListView(els.tagsRoot, {
        toast: showToast,
        confirm: confirmDialog,
        navigate,
        library,
        onCountChange(total) {
          if (activeView === view) {
            updatePageCount(total, { selectable: false });
          }
        },
      });
      return view;
    }
    case 'tag-detail': {
      const { TagDetailView } = await loadTagsModule();
      const view = new TagDetailView(els.timelineTagRoot, els.tagDetailHeader, {
        toast: showToast,
        onOpenAsset: openAssetInViewer,
        onTitleChange(title) {
          if (activeView === view) {
            els.pageTitle.textContent = title;
            document.title = `${title} · LumaJar`;
          }
        },
        onTagNotFound() {
          showToast('标签不存在或已删除', 'error');
          navigate('/tags', { replace: true });
        },
        onSelectionChange(count, selecting) {
          if (activeSelectionView === view) {
            updateSelectionBar(count, selecting);
          }
        },
        onCountChange(total) {
          if (activeView === view) {
            updatePageCount(total, { selectable: true });
          }
        },
      });
      return view;
    }
    case 'places': {
      const { PlacesView } = await import('./places.js');
      const view = new PlacesView(els.placesRoot, {
        navigate,
        onCountChange(total) {
          if (activeView === view) {
            els.pageCount.textContent = total > 0 ? `${total} 个城市` : '';
            els.selectModeBtn.hidden = true;
          }
        },
      });
      return view;
    }
    case 'map': {
      const { MapView } = await import('./map.js');
      const view = new MapView(els.mapRoot, {
        onOpenAsset: openAssetInViewer,
        getTileUrl: () => state.mapTileUrl,
        toast: showToast,
        onClearAlbum: () => navigate('/map'),
        onCountChange(total) {
          if (activeView === view) {
            els.pageCount.textContent = total > 0 ? `${total} 个位置` : '';
            els.selectModeBtn.hidden = true;
          }
        },
      });
      return view;
    }
    case 'folders': {
      const { FoldersView } = await import('./folders.js');
      const view = new FoldersView(els.foldersRoot, {
        onOpenAsset: openAssetInViewer,
        onSelectionChange(count, selecting) {
          if (activeSelectionView === view) {
            updateSelectionBar(count, selecting);
          }
        },
        onCountChange(total) {
          if (activeView === view) {
            updatePageCount(total, { selectable: true });
          }
        },
      });
      return view;
    }
    case 'shared-links': {
      const { SharedLinksView } = await loadSharedLinksModule();
      const view = new SharedLinksView(els.sharedLinksRoot, {
        toast: showToast,
        confirm: confirmDialog,
        library,
        getExternalDomain: () => state.externalDomain,
        onCountChange(total) {
          if (activeView === view) {
            updatePageCount(total, { selectable: false });
          }
        },
      });
      return view;
    }
    case 'locked': {
      const { LockedView } = await import('./locked.js');
      const view = new LockedView(els.lockedRoot, {
        toast: showToast,
        onOpenAsset: openAssetInViewer,
        onStateChange({ isElevated }) {
          if (activeView === view) {
            els.lockedNowBtn.hidden = !isElevated;
            if (!isElevated) {
              els.pageCount.textContent = '';
              els.selectModeBtn.hidden = true;
            }
          }
        },
        onSelectionChange(count, selecting) {
          if (activeSelectionView === view) {
            updateSelectionBar(count, selecting);
          }
        },
        onCountChange(total) {
          if (activeView === view) {
            updatePageCount(total, { selectable: view.isUnlocked() });
          }
        },
      });
      return view;
    }
    case 'search': {
      const { SearchView } = await import('./search.js');
      const view = new SearchView(els.searchRoot, {
        onOpenAsset: openAssetInViewer,
        onSelectionChange(count, selecting) {
          if (activeSelectionView === view) {
            updateSelectionBar(count, selecting);
          }
        },
        onCountChange(total) {
          if (activeView === view) {
            updatePageCount(total, { selectable: true });
          }
        },
        onFiltersSync(filters) {
          els.globalSearchInput.value = filters.q || '';
        },
        onPanelToggle(open) {
          els.globalSearchFilterBtn.setAttribute('aria-expanded', String(open));
          els.globalSearchFilterBtn.classList.toggle('is-active', Boolean(open));
        },
      });
      if (pendingSearchPanelOpen) {
        pendingSearchPanelOpen = false;
        view.setPanelOpen(true);
      }
      return view;
    }
    case 'admin': {
      const { AdminView } = await import('./admin.js');
      return new AdminView(els.adminRoot, {
        getUser: () => state.user,
        onUserUpdate: (u) => updateUserUI(u),
        onOpenAsset: openAssetInViewer,
        toast: showToast,
        confirm: confirmDialog,
        library,
      });
    }
    default:
      throw new Error(`Unknown view key: ${key}`);
  }
}

function ensureView(key) {
  if (viewInstances.has(key)) {
    return Promise.resolve(viewInstances.get(key));
  }
  if (viewPending.has(key)) {
    return viewPending.get(key);
  }
  const pending = createLazyView(key)
    .then((view) => {
      registerView(key, view);
      viewPending.delete(key);
      return view;
    })
    .catch((err) => {
      viewPending.delete(key);
      throw err;
    });
  viewPending.set(key, pending);
  return pending;
}

function activateViewKey(key, params, token) {
  const existing = viewInstances.get(key);
  if (existing && (key !== 'map' || mapTileUrlLoaded || !state.user?.isAdmin)) {
    activateView(existing, params);
    return;
  }
  // Hide previous view immediately while the target view chunk loads.
  deactivateAllViews();
  const tasks = key === 'map'
    ? Promise.all([ensureView(key), ensureMapTileUrl()]).then(([view]) => view)
    : ensureView(key);
  tasks
    .then((view) => {
      if (token !== routeNavToken || !state.user) return;
      activateView(view, params);
    })
    .catch((err) => {
      if (token !== routeNavToken) return;
      showToast(err?.message || '加载页面失败', 'error');
    });
}

const selectionBar = createSelectionBar({
  library,
  getActiveSelectionView: () => activeSelectionView,
  getViewInstance: (key) => viewInstances.get(key),
  confirm: confirmDialog,
  toast: showToast,
  dialogApi,
  moveAssetsToLocked,
  loadAlbumsModule,
  loadTagsModule,
  loadSharedLinksModule,
  getExternalDomain: () => state.externalDomain,
});

function updateSelectionBar(count, selecting) {
  selectionBar.update(count, selecting);
}

const uploadManager = createUploadManager({
  inputEl: els.uploadFileInput,
  dropzoneEl: els.uploadDropzone,
  panelEl: els.uploadPanel,
  isAuthenticated: () => Boolean(state.user),
  toast: showToast,
  library,
});

library.subscribe((event) => {
  for (const view of viewInstances.values()) {
    view.onLibraryEvent(event);
  }
  memoriesStrip.onLibraryEvent(event);
  if (
    event.type === 'assets:trashed'
    || event.type === 'assets:purged'
    || event.type === 'assets:restored'
    || event.type === 'library:scanned'
    || event.type === 'library:uploaded'
  ) {
    loadStorage();
  }
});

async function promptCreateAlbum() {
  try {
    const mod = await loadAlbumsModule();
    return await mod.openAlbumFormDialog({ mode: 'create', appApi: dialogApi, library });
  } catch (err) {
    showToast(err.message || '加载相册弹窗失败', 'error');
    return null;
  }
}

function resetClientCaches() {
  routeNavToken++;
  viewerOpenToken++;
  pendingSearchPanelOpen = false;
  mapTileUrlLoaded = false;
  mapTileUrlPromise = null;
  uploadManager.reset();
  memoriesStrip.reset();
  for (const view of viewInstances.values()) {
    view.reset();
  }
  activeView = null;
  activeSelectionView = null;
}

function deactivateAllViews() {
  for (const view of viewInstances.values()) {
    view.deactivate();
  }
  memoriesStrip.deactivate();
  activeView = null;
  activeSelectionView = null;
}

function activateView(nextView, params) {
  for (const view of viewInstances.values()) {
    if (view !== nextView) {
      view.deactivate();
    }
  }
  if (nextView === photosView) {
    memoriesStrip.activate();
  } else {
    memoriesStrip.deactivate();
  }
  activeView = nextView;
  activeSelectionView = selectableViews.has(nextView) ? nextView : null;
  nextView.activate(params);
}

// Keep minimal navigation hook for existing Web E2E scripts.
window.LumaJar = { navigate };

function populateStaticIcons() {
  for (const el of document.querySelectorAll('[data-icon]')) {
    el.replaceChildren(icon(el.dataset.icon, 18));
  }
  els.drawerOpenBtn.replaceChildren(icon('menu', 20));
  els.drawerCloseBtn.replaceChildren(icon('close', 20));
  els.albumBackBtn.replaceChildren(icon('arrowLeft', 20));
  els.tagBackBtn.replaceChildren(icon('arrowLeft', 20));
  els.uploadBtn.replaceChildren(icon('upload', 15), textSpan('上传'));
  els.globalSearchSubmit.replaceChildren(icon('search', 18));
  els.globalSearchFilterBtn.replaceChildren(icon('sliders', 18));
  els.logoutBtn.replaceChildren(icon('logout', 18));
  els.setupPasswordToggle.replaceChildren(icon('eye', 16));
  els.loginPasskeyBtn.replaceChildren(icon('key', 16), textSpan('使用通行密钥登录'));
  selectionBar.populateIcons();
}

function textSpan(label) {
  const span = document.createElement('span');
  span.textContent = label;
  return span;
}

function showToast(message, variant = 'info') {
  const el = document.createElement('div');
  el.className = `toast toast-${variant}`;
  el.textContent = message;
  els.toastRegion.appendChild(el);
  window.setTimeout(() => {
    el.classList.add('is-leaving');
    window.setTimeout(() => el.remove(), 220);
  }, 2800);
}

function confirmDialog({ title, message, confirmLabel = '确认' }) {
  els.confirmTitle.textContent = title;
  els.confirmMessage.textContent = message;
  els.confirmOkBtn.textContent = confirmLabel;
  els.confirmDialog.returnValue = '';

  return new Promise((resolve) => {
    state.confirmResolve = resolve;
    els.confirmDialog.showModal();
  });
}

function updateUserUI(user) {
  state.user = user;
  const displayName = user.name || user.email.split('@')[0] || '用户';
  els.userName.textContent = displayName;
  els.userEmail.textContent = user.email || '';
  applyAvatarElement(els.userAvatar, user, displayName);
  els.navAdmin.hidden = !user.isAdmin;
}

async function loadConfig() {
  state.mapEnabled = false;
  state.mapTileUrl = '';
  state.passkeyEnabled = false;
  mapTileUrlLoaded = false;
  mapTileUrlPromise = null;
  try {
    const cfg = await getConfig();
    state.externalDomain = String(cfg?.server?.externalDomain || '');
    state.mapEnabled = Boolean(cfg?.map?.enabled);
    state.passkeyEnabled = Boolean(cfg?.passkey?.enabled);
  } catch {
    state.externalDomain = '';
    state.mapEnabled = false;
    state.mapTileUrl = '';
    state.passkeyEnabled = false;
  }
  els.navMap.hidden = !state.mapEnabled;
  syncPasskeyLoginVisibility();
}

function syncPasskeyLoginVisibility() {
  els.loginPasskeySection.hidden = !(state.passkeyEnabled && isWebAuthnAvailable());
}

async function loadPublicConfig() {
  try {
    const pub = await getPublicConfig({ skipAuthRedirect: true });
    state.passkeyEnabled = Boolean(pub?.passkey?.enabled);
  } catch {
    state.passkeyEnabled = false;
  }
  syncPasskeyLoginVisibility();
}

async function loadStorage() {
  try {
    const st = await getStorage();
    if (!st || typeof st.diskSizeRaw !== 'number') return;
    const pct = Math.max(0, Math.min(100, Number(st.diskUsagePercentage) || 0));
    els.storagePct.textContent = `${pct.toFixed(0)}%`;
    els.storageProgress.value = pct;
    els.storageDetail.textContent = `${st.diskUse} / ${st.diskSize}`;
    els.storageCard.hidden = false;
  } catch {
    els.storageCard.hidden = true;
  }
}

function closeModals() {
  closeViewerIfLoaded();
  for (const dlg of document.querySelectorAll('dialog[open]')) {
    // Clear returnValue before closing so async close listeners cannot resolve true.
    dlg.returnValue = '';
    dlg.close();
  }
  if (state.confirmResolve) {
    const resolve = state.confirmResolve;
    state.confirmResolve = null;
    resolve(false);
  }
}

function showView(mode) {
  els.bootView.hidden = true;
  els.loginView.hidden = mode !== 'login';
  els.setupView.hidden = mode !== 'setup';
  els.appShell.hidden = mode !== 'app';
}

function normalizePath(pathname) {
  if (!state.initialized) {
    return '/auth/setup';
  }
  if (pathname === '/auth/setup') {
    return state.user ? '/photos' : '/auth/login';
  }
  if (pathname === '/') return state.user ? '/photos' : '/auth/login';
  if (pathname === '/auth/login') return '/auth/login';
  if (KNOWN_APP_ROUTES.has(pathname)) return pathname;
  if (matchAlbumDetailRoute(pathname)) return pathname;
  if (matchTagDetailRoute(pathname)) return pathname;
  return state.user ? '/photos' : '/auth/login';
}

function navigate(path, { replace = false } = {}) {
  const qIdx = path.indexOf('?');
  const rawPathname = qIdx === -1 ? path : path.slice(0, qIdx);
  const rawSearch = qIdx === -1 ? '' : path.slice(qIdx);
  const targetPath = normalizePath(rawPathname);
  const fullTarget = (targetPath === '/search' || targetPath === '/map') ? targetPath + rawSearch : targetPath;
  if (window.location.pathname + window.location.search !== fullTarget) {
    const fn = replace ? 'replaceState' : 'pushState';
    window.history[fn](null, '', fullTarget);
  }
  renderRoute(targetPath);
}

function hideAlbumControls() {
  els.albumBackBtn.hidden = true;
  els.tagBackBtn.hidden = true;
  els.uploadBtn.hidden = true;
  els.newAlbumBtn.hidden = true;
  els.albumAddPhotosBtn.hidden = true;
  els.albumMapBtn.hidden = true;
  els.albumShareBtn.hidden = true;
  els.albumDownloadBtn.hidden = true;
  els.albumEditBtn.hidden = true;
  els.albumDeleteBtn.hidden = true;
  els.tagEditBtn.hidden = true;
  els.tagDeleteBtn.hidden = true;
  els.lockedNowBtn.hidden = true;
}

function renderRoute(route) {
  closeDrawerIfMobile();
  const token = ++routeNavToken;
  viewerOpenToken++;
  state.route = route;

  if (route === '/auth/setup') {
    if (state.initialized) {
      navigate(state.user ? '/photos' : '/auth/login', { replace: true });
      return;
    }
    closeModals();
    resetClientCaches();
    showView('setup');
    document.title = '初始化 · LumaJar';
    return;
  }

  if (route === '/auth/login') {
    if (!state.initialized) {
      navigate('/auth/setup', { replace: true });
      return;
    }
    closeModals();
    resetClientCaches();
    showView('login');
    loadPublicConfig();
    document.title = '登录 · LumaJar';
    return;
  }

  if (!state.user) {
    navigate(state.initialized ? '/auth/login' : '/auth/setup', { replace: true });
    return;
  }

  showView('app');
  const albumDetailId = matchAlbumDetailRoute(route);
  const tagDetailId = matchTagDetailRoute(route);
  const navHighlight = albumDetailId ? '/albums' : (tagDetailId ? '/tags' : route);
  for (const link of document.querySelectorAll('[data-nav]')) {
    if (link.dataset.nav === navHighlight) {
      link.setAttribute('aria-current', 'page');
    } else {
      link.removeAttribute('aria-current');
    }
  }

  hideAlbumControls();
  els.emptyTrashBtn.hidden = true;

  if (albumDetailId) {
    els.albumBackBtn.hidden = false;
    els.albumAddPhotosBtn.hidden = false;
    els.albumMapBtn.hidden = !state.mapEnabled;
    els.albumShareBtn.hidden = false;
    els.albumDownloadBtn.hidden = false;
    els.albumEditBtn.hidden = false;
    els.albumDeleteBtn.hidden = false;
    activateViewKey('album-detail', { albumId: albumDetailId }, token);
    return;
  }

  if (tagDetailId) {
    els.tagBackBtn.hidden = false;
    els.tagEditBtn.hidden = false;
    els.tagDeleteBtn.hidden = false;
    activateViewKey('tag-detail', { tagId: tagDetailId }, token);
    return;
  }

  const def = ROUTES[route] || ROUTES['/photos'];
  if (def.guard && !def.guard()) {
    navigate('/photos', { replace: true });
    return;
  }

  const params = def.getParams ? def.getParams() : undefined;
  if (def.resetHeader || def.clearCount) {
    els.pageCount.textContent = '';
    els.selectModeBtn.hidden = true;
  }
  if (def.resetHeader) {
    updateSelectionBar(0, false);
  }
  if (def.showNewAlbum) {
    els.newAlbumBtn.hidden = false;
  }
  if (def.showUpload) {
    els.uploadBtn.hidden = false;
  }
  const title = def.getTitle ? def.getTitle(params) : def.title;
  els.pageTitle.textContent = title;
  document.title = `${title} · LumaJar`;
  activateViewKey(def.key, params, token);
}

function setupDrawer() {
  const drawer = els.navDrawer;
  const scroller = drawer.querySelector('.sidebar-scroller');
  const sheet = drawer.querySelector('.sidebar-sheet');
  let drawerOpen = false;
  let drawerOpening = false;

  function syncMode() {
    if (MOBILE_QUERY.matches) {
      drawer.setAttribute('popover', 'manual');
      drawer.setAttribute('role', 'dialog');
    } else {
      if (drawerOpen) forceCloseDrawer();
      drawer.removeAttribute('popover');
      drawer.removeAttribute('role');
      drawer.removeAttribute('aria-modal');
      els.mainColumn.inert = false;
    }
  }

  async function openDrawer() {
    if (!MOBILE_QUERY.matches || drawerOpen) return;
    // matchMedia change events defer to the next frame, so a click can arrive before syncMode runs.
    syncMode();
    drawer.showPopover();
    drawerOpen = true;
    drawerOpening = true;
    els.mainColumn.inert = true;
    drawer.setAttribute('aria-modal', 'true');
    els.drawerOpenBtn.setAttribute('aria-expanded', 'true');

    if (!CSS.supports('scroll-initial-target', 'nearest')) {
      scroller.scrollTo({ left: scroller.offsetWidth, behavior: 'instant' });
      await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
      if (!drawerOpen || !MOBILE_QUERY.matches) return;
    }
    scroller.scrollTo({ left: 0, behavior: 'auto' });
  }

  function closeDrawer() {
    if (!drawerOpen) return;
    if (!MOBILE_QUERY.matches) {
      syncMode();
      return;
    }
    if (drawerOpening && sheet.getBoundingClientRect().right <= 1) {
      forceCloseDrawer();
      return;
    }
    drawerOpening = false;
    scroller.scrollTo({ left: scroller.offsetWidth, behavior: 'auto' });
  }

  function forceCloseDrawer() {
    if (!drawerOpen) return;
    drawerOpen = false;
    drawerOpening = false;
    if (drawer.hasAttribute('popover')) {
      try {
        drawer.hidePopover();
      } catch {}
    }
    els.mainColumn.inert = false;
    drawer.removeAttribute('aria-modal');
    els.drawerOpenBtn.setAttribute('aria-expanded', 'false');
    if (MOBILE_QUERY.matches) els.drawerOpenBtn.focus();
  }

  const observer = new IntersectionObserver(
    (entries) => {
      if (!MOBILE_QUERY.matches || !drawerOpen) return;
      const entry = entries.at(-1);
      const visibleThreshold = 1 / Math.max(1, window.innerWidth);
      if (entry.intersectionRatio >= visibleThreshold) {
        drawerOpening = false;
        return;
      }
      if (!drawerOpening) {
        forceCloseDrawer();
      }
    },
    { root: drawer, threshold: [1 / Math.max(1, window.innerWidth), 1] },
  );
  observer.observe(sheet);

  if (!CSS.supports('animation-timeline: scroll()')) {
    scroller.addEventListener('scroll', () => {
      if (!MOBILE_QUERY.matches || !sheet.offsetWidth) return;
      const ratio = Math.max(0, Math.min(1, 1 - scroller.scrollLeft / sheet.offsetWidth));
      drawer.style.setProperty('--drawer-backdrop', String(ratio));
    });
  }

  els.drawerOpenBtn.addEventListener('click', openDrawer);
  els.drawerCloseBtn.addEventListener('click', closeDrawer);
  drawer.addEventListener('click', (event) => {
    if (MOBILE_QUERY.matches && drawerOpen && !sheet.contains(event.target)) {
      closeDrawer();
    }
  });
  document.addEventListener('keydown', (event) => {
    if (event.key === 'Escape' && drawerOpen) {
      closeDrawer();
    }
  });
  MOBILE_QUERY.addEventListener('change', syncMode);
  syncMode();

  return closeDrawer;
}

let closeDrawerIfMobile = () => {};

function wireEvents() {
  els.confirmDialog.addEventListener('close', () => {
    const val = els.confirmDialog.returnValue;
    els.confirmDialog.returnValue = '';
    const resolve = state.confirmResolve;
    state.confirmResolve = null;
    if (resolve) resolve(val === 'confirm');
  });

  attachPasswordToggle(els.setupPassword, els.setupPasswordToggle);

  // Sync aria-invalid and aria-describedby with :user-invalid after interaction.
  for (const input of [els.setupEmail, els.setupPassword]) {
    const baseDesc = input.getAttribute('aria-describedby') || '';
    const errId = input.dataset.error || '';
    const syncAria = () => {
      const invalid = input.matches(':user-invalid');
      input.setAttribute('aria-invalid', invalid ? 'true' : 'false');
      if (errId) {
        const ids = baseDesc.split(/\s+/).filter(Boolean);
        if (invalid) ids.push(errId);
        input.setAttribute('aria-describedby', ids.join(' '));
      }
    };
    input.addEventListener('blur', syncAria);
    input.addEventListener('input', syncAria);
    input.addEventListener('invalid', syncAria);
  }

  els.setupForm.addEventListener('submit', async (event) => {
    event.preventDefault();
    els.setupError.hidden = true;
    const email = els.setupEmail.value.trim();
    const name = els.setupName.value.trim();
    const password = els.setupPassword.value;
    if (!email || !els.setupEmail.checkValidity()) {
      els.setupEmail.focus();
      els.setupError.textContent = '请输入有效的邮箱地址';
      els.setupError.hidden = false;
      return;
    }
    if (password.length < 8) {
      els.setupPassword.focus();
      els.setupError.textContent = '密码长度至少为 8 位字符';
      els.setupError.hidden = false;
      return;
    }

    els.setupSubmit.disabled = true;
    els.setupSubmit.textContent = '创建中…';
    try {
      await adminSignUp({ email, name: name || null, password });
      state.initialized = true;
      const res = await login(email, password);
      els.setupPassword.value = '';
      updateUserUI({
        id: res.userId,
        email: res.userEmail,
        name: res.name,
        isAdmin: Boolean(res.isAdmin),
      });
      await loadConfig();
      loadStorage();
      navigate('/photos', { replace: true });
    } catch (err) {
      if (err.status === 400 && /already exists/i.test(err.message || '')) {
        state.initialized = true;
        els.setupPassword.value = '';
        els.loginError.textContent = '管理员已初始化，请直接登录';
        els.loginError.hidden = false;
        navigate('/auth/login', { replace: true });
        return;
      }
      els.setupError.textContent = err.message || '创建管理员失败，请重试';
      els.setupError.hidden = false;
    } finally {
      els.setupSubmit.disabled = false;
      els.setupSubmit.textContent = '创建管理员并进入';
    }
  });

  els.loginForm.addEventListener('submit', async (event) => {
    event.preventDefault();
    const email = els.loginEmail.value.trim();
    const password = els.loginPassword.value;
    els.loginError.hidden = true;

    if (!email || !password) {
      els.loginError.textContent = '请输入邮箱和密码';
      els.loginError.hidden = false;
      return;
    }

    els.loginSubmit.disabled = true;
    els.loginSubmit.textContent = '登录中…';
    try {
      const res = await login(email, password);
      els.loginPassword.value = '';
      updateUserUI({
        id: res.userId,
        email: res.userEmail,
        name: res.name,
        isAdmin: Boolean(res.isAdmin),
      });
      await loadConfig();
      loadStorage();
      navigate('/photos', { replace: true });
    } catch (err) {
      els.loginError.textContent = err.message || '登录失败，请检查邮箱或密码';
      els.loginError.hidden = false;
    } finally {
      els.loginSubmit.disabled = false;
      els.loginSubmit.textContent = '登录';
    }
  });

  els.loginPasskeyBtn.addEventListener('click', async () => {
    els.loginError.hidden = true;
    els.loginPasskeyBtn.disabled = true;
    try {
      const { performPasskeyLogin } = await loadPasskeysModule();
      const res = await performPasskeyLogin();
      if (!res) return;
      els.loginPassword.value = '';
      updateUserUI({
        id: res.userId,
        email: res.userEmail,
        name: res.name,
        isAdmin: Boolean(res.isAdmin),
      });
      await loadConfig();
      loadStorage();
      navigate('/photos', { replace: true });
    } catch (err) {
      els.loginError.textContent = err.message || '通行密钥登录失败';
      els.loginError.hidden = false;
    } finally {
      els.loginPasskeyBtn.disabled = false;
    }
  });

  els.logoutBtn.addEventListener('click', async () => {
    try {
      await logout();
    } catch {}
    state.user = null;
    state.mapEnabled = false;
    state.mapTileUrl = '';
    els.navMap.hidden = true;
    els.loginPassword.value = '';
    closeModals();
    resetClientCaches();
    navigate('/auth/login', { replace: true });
  });

  for (const link of document.querySelectorAll('[data-nav]')) {
    link.addEventListener('click', (event) => {
      if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
      event.preventDefault();
      navigate(link.dataset.nav);
    });
  }

  els.selectModeBtn.addEventListener('click', () => activeSelectionView?.enterSelectMode());
  selectionBar.wireEvents();

  els.globalSearchInput.addEventListener('keydown', (event) => {
    if (event.key === 'Enter') {
      event.preventDefault();
      if (event.isComposing || event.keyCode === 229) return;
      els.globalSearchForm.requestSubmit();
    }
  });

  els.globalSearchForm.addEventListener('submit', (event) => {
    event.preventDefault();
    const q = els.globalSearchInput.value.trim();
    const sv = viewInstances.get('search');
    const next = sv ? { ...sv.getFilters(), q } : { q };
    if (state.route !== '/search') {
      navigate(buildSearchURL(next));
      return;
    }
    if (sv) {
      sv.applyFilters(next, { updateURL: true, run: true });
    } else {
      ensureView('search')
        .then((v) => v.applyFilters(next, { updateURL: true, run: true }))
        .catch((err) => showToast(err.message || '加载搜索页失败', 'error'));
    }
  });

  els.globalSearchFilterBtn.addEventListener('click', () => {
    const sv = viewInstances.get('search');
    if (state.route !== '/search') {
      const q = els.globalSearchInput.value.trim();
      const next = sv ? { ...sv.getFilters(), q } : { q };
      if (sv) {
        sv.setPanelOpen(true);
      } else {
        pendingSearchPanelOpen = true;
      }
      navigate(buildSearchURL(next));
      return;
    }
    if (sv) {
      sv.togglePanel();
    } else {
      ensureView('search')
        .then((v) => v.togglePanel())
        .catch((err) => showToast(err.message || '加载搜索页失败', 'error'));
    }
  });

  els.albumBackBtn.addEventListener('click', () => navigate('/albums'));
  els.tagBackBtn.addEventListener('click', () => navigate('/tags'));
  els.uploadBtn.addEventListener('click', () => uploadManager.openPicker());
  els.newAlbumBtn.addEventListener('click', promptCreateAlbum);

  els.tagEditBtn.addEventListener('click', async () => {
    const tag = viewInstances.get('tag-detail')?.getActiveTag();
    if (!tag) return;
    try {
      const mod = await loadTagsModule();
      mod.openTagFormDialog({ mode: 'edit', tag, appApi: dialogApi, library });
    } catch (err) {
      showToast(err.message || '加载标签弹窗失败', 'error');
    }
  });

  els.tagDeleteBtn.addEventListener('click', async () => {
    const tag = viewInstances.get('tag-detail')?.getActiveTag();
    if (!tag) return;
    const confirmed = await confirmDialog({
      title: `删除标签「${tag.value}」？`,
      message: '将同时删除其下全部子标签及关联标记，照片原文件不会被删除。',
      confirmLabel: '删除标签',
    });
    if (!confirmed) return;
    els.tagDeleteBtn.disabled = true;
    try {
      await library.deleteTag(tag.id);
      showToast('已删除标签');
      navigate('/tags', { replace: true });
    } catch (err) {
      showToast(err.message || '删除标签失败', 'error');
    } finally {
      els.tagDeleteBtn.disabled = false;
    }
  });

  els.albumAddPhotosBtn.addEventListener('click', async () => {
    const album = viewInstances.get('album-detail')?.getActiveAlbum();
    if (!album) return;
    try {
      const mod = await loadAlbumsModule();
      mod.openAddPhotosDialog(album.id, dialogApi, library);
    } catch (err) {
      showToast(err.message || '加载相册弹窗失败', 'error');
    }
  });

  els.albumMapBtn.addEventListener('click', () => {
    const album = viewInstances.get('album-detail')?.getActiveAlbum();
    if (!album) return;
    navigate(`/map?albumId=${encodeURIComponent(album.id)}`);
  });

  els.albumShareBtn.addEventListener('click', async () => {
    const album = viewInstances.get('album-detail')?.getActiveAlbum();
    if (!album) return;
    try {
      const mod = await loadSharedLinksModule();
      mod.openShareDialog({
        mode: 'create',
        type: 'ALBUM',
        albumId: album.id,
        title: `分享相册「${album.albumName}」`,
        externalDomain: state.externalDomain,
        toast: showToast,
        library,
      });
    } catch (err) {
      showToast(err.message || '加载分享弹窗失败', 'error');
    }
  });

  els.albumDownloadBtn.addEventListener('click', () => {
    const album = viewInstances.get('album-detail')?.getActiveAlbum();
    if (!album) return;
    startBulkDownload({
      albumId: album.id,
      archiveName: album.albumName || 'album',
      triggerBtn: els.albumDownloadBtn,
      toast: showToast,
    });
  });

  els.albumEditBtn.addEventListener('click', async () => {
    const album = viewInstances.get('album-detail')?.getActiveAlbum();
    if (!album) return;
    try {
      const mod = await loadAlbumsModule();
      mod.openAlbumFormDialog({ mode: 'edit', album, appApi: dialogApi, library });
    } catch (err) {
      showToast(err.message || '加载相册弹窗失败', 'error');
    }
  });

  els.albumDeleteBtn.addEventListener('click', async () => {
    const album = viewInstances.get('album-detail')?.getActiveAlbum();
    if (!album) return;
    const confirmed = await confirmDialog({
      title: `删除相册「${album.albumName}」？`,
      message: '仅删除相册分组，相册中的照片和视频原文件不会被删除。',
      confirmLabel: '删除相册',
    });
    if (!confirmed) return;
    els.albumDeleteBtn.disabled = true;
    try {
      await library.deleteAlbum(album.id);
      showToast('已删除相册');
      navigate('/albums', { replace: true });
    } catch (err) {
      showToast(err.message || '删除相册失败', 'error');
    } finally {
      els.albumDeleteBtn.disabled = false;
    }
  });

  els.emptyTrashBtn.addEventListener('click', async () => {
    const confirmed = await confirmDialog({
      title: '清空回收站？',
      message: '回收站中的所有照片和视频将被永久删除且无法恢复。',
      confirmLabel: '清空回收站',
    });
    if (!confirmed) return;
    els.emptyTrashBtn.disabled = true;
    try {
      const res = await library.emptyTrash();
      const count = res?.count ?? 0;
      showToast(`已永久删除 ${count} 项`);
    } catch (err) {
      showToast(err.message || '清空回收站失败', 'error');
    } finally {
      els.emptyTrashBtn.disabled = false;
    }
  });

  els.lockedNowBtn.addEventListener('click', async () => {
    els.lockedNowBtn.disabled = true;
    try {
      await viewInstances.get('locked')?.lockNow();
    } finally {
      els.lockedNowBtn.disabled = false;
    }
  });

  window.addEventListener('popstate', () => {
    renderRoute(normalizePath(window.location.pathname));
  });
}

async function bootstrap() {
  initTheme();
  populateStaticIcons();
  closeDrawerIfMobile = setupDrawer();
  wireEvents();

  setUnauthorizedHandler(() => {
    state.user = null;
    state.mapEnabled = false;
    state.mapTileUrl = '';
    els.navMap.hidden = true;
    els.loginPassword.value = '';
    closeModals();
    resetClientCaches();
    if (window.location.pathname !== '/auth/login') {
      navigate('/auth/login', { replace: true });
    }
  });

  const [serverCfgRes, meRes] = await Promise.allSettled([
    getServerConfig({ skipAuthRedirect: true }),
    getMe({ skipAuthRedirect: true }),
  ]);

  if (serverCfgRes.status === 'fulfilled') {
    state.initialized = serverCfgRes.value?.isInitialized !== false;
  } else {
    state.initialized = true;
  }

  if (!state.initialized) {
    state.user = null;
    navigate('/auth/setup', { replace: true });
    return;
  }

  if (meRes.status !== 'fulfilled') {
    state.user = null;
    navigate('/auth/login', { replace: true });
    return;
  }

  updateUserUI(meRes.value);
  await loadConfig();
  loadStorage();
  const initial = window.location.pathname === '/auth/login' || window.location.pathname === '/auth/setup' || window.location.pathname === '/'
    ? '/photos'
    : normalizePath(window.location.pathname) + (window.location.pathname === '/search' || window.location.pathname === '/map' ? window.location.search : '');
  navigate(initial, { replace: true });
}

bootstrap();
