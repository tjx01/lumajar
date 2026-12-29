import { createShareApi, triggerBlobDownload } from './api.js';
import { initTheme } from './theme.js';
import { icon } from './icons.js';
import { AssetGrid, renderEmpty } from './grid.js';
import { dtoToTileItem, attachPasswordToggle } from './utils.js';
import { openViewer } from './viewer.js';

function parseShareRoute(pathname = window.location.pathname) {
  if (pathname.startsWith('/share/')) {
    const key = pathname.slice('/share/'.length);
    if (key && !key.includes('/') && !key.includes('\\')) {
      return { key: decodeURIComponent(key), slug: '' };
    }
  }
  if (pathname.startsWith('/s/')) {
    const slug = pathname.slice('/s/'.length);
    if (slug && !slug.includes('/') && !slug.includes('\\')) {
      return { key: '', slug: decodeURIComponent(slug) };
    }
  }
  return null;
}

const els = {
  boot: document.getElementById('share-boot'),
  passwordView: document.getElementById('share-password-view'),
  passwordForm: document.getElementById('share-password-form'),
  unlockInput: document.getElementById('share-unlock-input'),
  unlockToggle: document.getElementById('share-unlock-toggle'),
  unlockError: document.getElementById('share-unlock-error'),
  unlockSubmit: document.getElementById('share-unlock-submit'),
  errorView: document.getElementById('share-error-view'),
  errorTitle: document.getElementById('share-error-title'),
  errorMessage: document.getElementById('share-error-message'),
  contentView: document.getElementById('share-content-view'),
  title: document.getElementById('share-title'),
  subtitle: document.getElementById('share-subtitle'),
  downloadAllBtn: document.getElementById('share-download-all-btn'),
  gridRoot: document.getElementById('share-grid-root'),
  toastRegion: document.getElementById('toast-region'),
};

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

function showPanel(mode) {
  els.boot.hidden = true;
  els.passwordView.hidden = mode !== 'password';
  els.errorView.hidden = mode !== 'error';
  els.contentView.hidden = mode !== 'content';
}

function renderShareError(title, msg) {
  els.errorTitle.textContent = title;
  els.errorMessage.textContent = msg;
  showPanel('error');
}

function initPasswordToggle() {
  els.unlockToggle.replaceChildren(icon('eye', 16));
  attachPasswordToggle(els.unlockInput, els.unlockToggle);
}

let activeLink = null;
let activeItems = [];
let grid = null;

function renderSharedLink(link, shareApi) {
  activeLink = link;
  const rawAssets = Array.isArray(link.assets) ? link.assets : [];
  activeItems = rawAssets.map(dtoToTileItem);

  const heading = link.description
    || (link.type === 'ALBUM' ? (link.album?.albumName || '分享相册') : '分享的照片');
  els.title.textContent = heading;
  document.title = `${heading} · LumaJar`;

  const parts = [`${activeItems.length} 项`];
  if (!link.allowDownload) parts.push('仅限浏览');
  if (!link.showMetadata) parts.push('已隐藏 EXIF');
  els.subtitle.textContent = parts.join(' · ');

  els.downloadAllBtn.hidden = !(link.allowDownload && activeItems.length > 0);
  els.downloadAllBtn.replaceChildren(icon('download', 15), document.createTextNode('打包下载'));

  showPanel('content');

  if (activeItems.length === 0) {
    els.gridRoot.replaceChildren(renderEmpty('该分享中暂无可浏览的内容', 'photos'));
    return;
  }

  const viewerApi = {
    toast: showToast,
    getAsset: (id, opts) => shareApi.getAsset(id, opts),
    thumbnailUrl: (id, size) => shareApi.thumbnailUrl(id, size),
    originalUrl: (id) => shareApi.originalUrl(id),
    videoPlaybackUrl: (id) => shareApi.videoPlaybackUrl(id),
    capabilities: {
      canEdit: false,
      canDownload: Boolean(link.allowDownload),
      showMetadata: Boolean(link.showMetadata),
    },
  };

  if (!grid) {
    grid = new AssetGrid(els.gridRoot, {
      selectable: false,
      thumbnailUrl: (item) => shareApi.thumbnailUrl(item.id, 'thumbnail'),
      getFlatItems: () => activeItems,
      onOpenAsset: (assetId, flatList) => openViewer(assetId, flatList, viewerApi),
      onResize: (width) => {
        if (activeItems.length > 0) {
          grid.renderGroups(els.gridRoot, activeItems, width, { resetTiles: true });
        }
      },
    });
    grid.setActive(true);
    grid.observeResize();
  }
  const width = grid.contentWidth();
  grid.setLastWidth(width);
  grid.renderGroups(els.gridRoot, activeItems, width, { resetTiles: true });
}

async function downloadAll(shareApi) {
  if (!activeLink?.allowDownload || activeItems.length === 0) return;
  els.downloadAllBtn.disabled = true;
  try {
    const req = activeLink.type === 'ALBUM' && activeLink.album?.id
      ? { albumId: activeLink.album.id }
      : { assetIds: activeItems.map((it) => it.id) };
    const info = await shareApi.getDownloadInfo(req);
    const archives = Array.isArray(info?.archives) ? info.archives : [];
    if (archives.length === 0) {
      showToast('没有可下载的内容');
      return;
    }
    const baseName = (activeLink.description || activeLink.album?.albumName || 'lumajar-share').trim() || 'lumajar-share';
    for (let i = 0; i < archives.length; i++) {
      const partName = archives.length === 1 ? baseName : `${baseName}-part${i + 1}`;
      const { blob, filename } = await shareApi.downloadArchiveBlob({
        assetIds: archives[i].assetIds,
        archiveName: partName,
      });
      triggerBlobDownload(blob, filename);
    }
    showToast(`已开始下载（${activeItems.length} 项）`);
  } catch (err) {
    showToast(err.message || '下载失败', 'error');
  } finally {
    els.downloadAllBtn.disabled = false;
  }
}

async function bootstrap() {
  initTheme();
  initPasswordToggle();

  const route = parseShareRoute();
  if (!route) {
    renderShareError('分享链接无效', '请检查链接地址是否完整。');
    return;
  }

  const shareApi = createShareApi(route);
  els.downloadAllBtn.addEventListener('click', () => downloadAll(shareApi));

  els.passwordForm.addEventListener('submit', async (event) => {
    event.preventDefault();
    const pw = els.unlockInput.value;
    els.unlockError.hidden = true;
    if (!pw) {
      els.unlockError.textContent = '请输入访问密码';
      els.unlockError.hidden = false;
      els.unlockInput.focus();
      return;
    }
    els.unlockSubmit.disabled = true;
    els.unlockSubmit.textContent = '验证中…';
    try {
      const link = await shareApi.loginSharedLink(pw);
      els.unlockInput.value = '';
      renderSharedLink(link, shareApi);
    } catch (err) {
      els.unlockError.textContent = err.message || '密码错误';
      els.unlockError.hidden = false;
      els.unlockInput.select();
    } finally {
      els.unlockSubmit.disabled = false;
      els.unlockSubmit.textContent = '解锁查看';
    }
  });

  try {
    const link = await shareApi.getSharedLinkMe();
    renderSharedLink(link, shareApi);
  } catch (err) {
    if (err.status === 401 && /password required/i.test(err.message || '')) {
      showPanel('password');
      return;
    }
    if (err.status === 401) {
      renderShareError('分享链接已过期', '此分享链接已超过有效期。');
      return;
    }
    renderShareError('分享链接不可用', err.message || '此链接不存在或已被吊销。');
  }
}

bootstrap();
