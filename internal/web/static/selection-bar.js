import {
  getDownloadInfo,
  downloadArchiveBlob,
  triggerBlobDownload,
} from './api.js';
import { icon } from './icons.js';
import { formatBytes } from './utils.js';

function textSpan(label) {
  const span = document.createElement('span');
  span.textContent = label;
  return span;
}

export async function startBulkDownload({ assetIds, albumId, archiveName, triggerBtn, toast }) {
  if (triggerBtn) triggerBtn.disabled = true;
  try {
    const info = await getDownloadInfo({ assetIds, albumId });
    const archives = Array.isArray(info?.archives) ? info.archives : [];
    if (archives.length === 0) {
      toast?.('没有可下载的内容');
      return false;
    }

    if (archives.length === 1) {
      const { blob, filename } = await downloadArchiveBlob({
        assetIds: archives[0].assetIds,
        archiveName,
      });
      triggerBlobDownload(blob, filename);
      toast?.(`已开始下载（${archives[0].assetIds.length} 项）`);
      return true;
    }

    const dialog = document.getElementById('download-archives-dialog');
    const subtitle = document.getElementById('download-archives-subtitle');
    const listEl = document.getElementById('download-archives-list');
    if (!dialog || !subtitle || !listEl) return false;

    const totalSize = Number(info.totalSize) || 0;
    subtitle.textContent = `总大小 ${formatBytes(totalSize)}，已自动分为 ${archives.length} 个压缩包。`;
    const frag = document.createDocumentFragment();
    archives.forEach((part, idx) => {
      const row = document.createElement('div');
      row.className = 'archive-item';

      const metaBox = document.createElement('div');
      metaBox.className = 'archive-item-info';
      const title = document.createElement('div');
      title.className = 'archive-item-title';
      title.textContent = `第 ${idx + 1} 包 / 共 ${archives.length} 包`;
      const meta = document.createElement('div');
      meta.className = 'archive-item-meta';
      meta.textContent = `${part.assetIds.length} 项 · ${formatBytes(Number(part.size) || 0)}`;
      metaBox.append(title, meta);

      const dlBtn = document.createElement('button');
      dlBtn.type = 'button';
      dlBtn.className = 'btn btn-primary btn-sm';
      dlBtn.textContent = '下载';
      dlBtn.addEventListener('click', async () => {
        dlBtn.disabled = true;
        dlBtn.textContent = '下载中…';
        try {
          const partName = `${archiveName || 'lumajar-archive'}-part${idx + 1}`;
          const { blob, filename } = await downloadArchiveBlob({
            assetIds: part.assetIds,
            archiveName: partName,
          });
          triggerBlobDownload(blob, filename);
          dlBtn.textContent = '已下载';
        } catch (err) {
          toast?.(err.message || '下载失败', 'error');
          dlBtn.textContent = '下载';
        } finally {
          dlBtn.disabled = false;
        }
      });

      row.append(metaBox, dlBtn);
      frag.appendChild(row);
    });
    listEl.replaceChildren(frag);
    dialog.returnValue = '';
    dialog.showModal();
    return true;
  } catch (err) {
    toast?.(err.message || '获取下载信息失败', 'error');
    return false;
  } finally {
    if (triggerBtn) triggerBtn.disabled = false;
  }
}

export function createSelectionBar({
  library,
  getActiveSelectionView,
  getViewInstance,
  confirm,
  toast,
  dialogApi,
  moveAssetsToLocked,
  loadAlbumsModule,
  loadTagsModule,
  loadSharedLinksModule,
  getExternalDomain,
}) {
  const els = {
    topbarDefault: document.getElementById('topbar-default'),
    topbarSelection: document.getElementById('topbar-selection'),
    clearBtn: document.getElementById('selection-clear-btn'),
    count: document.getElementById('selection-count'),
    favBtn: document.getElementById('selection-fav-btn'),
    unfavBtn: document.getElementById('selection-unfav-btn'),
    archiveBtn: document.getElementById('selection-archive-btn'),
    unarchiveBtn: document.getElementById('selection-unarchive-btn'),
    lockBtn: document.getElementById('selection-lock-btn'),
    unlockBtn: document.getElementById('selection-unlock-btn'),
    addAlbumBtn: document.getElementById('selection-add-album-btn'),
    tagBtn: document.getElementById('selection-tag-btn'),
    stackBtn: document.getElementById('selection-stack-btn'),
    shareBtn: document.getElementById('selection-share-btn'),
    downloadBtn: document.getElementById('selection-download-btn'),
    setCoverBtn: document.getElementById('selection-set-cover-btn'),
    removeAlbumBtn: document.getElementById('selection-remove-album-btn'),
    restoreBtn: document.getElementById('selection-restore-btn'),
    deleteBtn: document.getElementById('selection-delete-btn'),
  };

  function populateIcons() {
    els.clearBtn.replaceChildren(icon('close', 20));
    els.favBtn.replaceChildren(icon('heart', 16), textSpan('收藏'));
    els.unfavBtn.replaceChildren(icon('heartOff', 16), textSpan('取消收藏'));
    els.archiveBtn.replaceChildren(icon('archive', 16), textSpan('归档'));
    els.unarchiveBtn.replaceChildren(icon('archiveRestore', 16), textSpan('取消归档'));
    els.lockBtn.replaceChildren(icon('lock', 16), textSpan('移入锁定文件夹'));
    els.unlockBtn.replaceChildren(icon('unlock', 16), textSpan('移出锁定文件夹'));
    els.addAlbumBtn.replaceChildren(icon('albums', 16), textSpan('添加到相册'));
    els.tagBtn.replaceChildren(icon('tag', 16), textSpan('标签'));
    els.stackBtn.replaceChildren(icon('layers', 16), textSpan('合并堆叠'));
    els.shareBtn.replaceChildren(icon('share', 16), textSpan('分享'));
    els.downloadBtn.replaceChildren(icon('download', 16), textSpan('打包下载'));
    els.setCoverBtn.replaceChildren(icon('cover', 16), textSpan('设为封面'));
    els.removeAlbumBtn.replaceChildren(icon('folderMinus', 16), textSpan('移出相册'));
    els.restoreBtn.replaceChildren(icon('restore', 16), textSpan('还原'));
    els.deleteBtn.replaceChildren(icon('trash', 16), textSpan('移入回收站'));
  }

  function update(count, selecting) {
    const view = getActiveSelectionView();
    const active = selecting || count > 0;
    const inTrash = view === getViewInstance('trash');
    const inArchive = view === getViewInstance('archive');
    const inLocked = view === getViewInstance('locked');
    const inAlbum = view === getViewInstance('album-detail');

    els.topbarDefault.hidden = active;
    els.topbarSelection.hidden = !active;
    els.count.textContent = `已选 ${count} 项`;

    const disabled = count === 0;
    els.favBtn.hidden = inTrash || inLocked;
    els.unfavBtn.hidden = inTrash || inLocked;
    els.archiveBtn.hidden = inTrash || inArchive || inLocked;
    els.unarchiveBtn.hidden = !inArchive;
    els.lockBtn.hidden = inTrash || inLocked;
    els.unlockBtn.hidden = !inLocked;
    els.addAlbumBtn.hidden = inTrash || inLocked;
    els.tagBtn.hidden = inTrash || inLocked;
    els.stackBtn.hidden = inTrash || inArchive || inLocked;
    els.shareBtn.hidden = inTrash || inLocked;
    els.downloadBtn.hidden = inTrash;
    els.setCoverBtn.hidden = !inAlbum;
    els.removeAlbumBtn.hidden = !inAlbum;
    els.restoreBtn.hidden = !inTrash;
    els.deleteBtn.replaceChildren(icon('trash', 16), textSpan(inTrash ? '永久删除' : '移入回收站'));

    els.favBtn.disabled = disabled;
    els.unfavBtn.disabled = disabled;
    els.archiveBtn.disabled = disabled;
    els.unarchiveBtn.disabled = disabled;
    els.lockBtn.disabled = disabled;
    els.unlockBtn.disabled = disabled;
    els.addAlbumBtn.disabled = disabled;
    els.tagBtn.disabled = disabled;
    els.stackBtn.disabled = count < 2;
    els.shareBtn.disabled = disabled;
    els.downloadBtn.disabled = disabled;
    els.setCoverBtn.disabled = count !== 1;
    els.removeAlbumBtn.disabled = disabled;
    els.restoreBtn.disabled = disabled;

    const foldersView = getViewInstance('folders');
    const externalSelected = view === foldersView && Boolean(foldersView?.hasExternalSelected());
    els.deleteBtn.disabled = disabled || externalSelected;
    els.deleteBtn.title = externalSelected ? '外部只读图库资产不可删除，请改用归档' : '';
  }

  function wireEvents() {
    els.clearBtn.addEventListener('click', () => getActiveSelectionView()?.clearSelection());

    els.addAlbumBtn.addEventListener('click', async () => {
      const view = getActiveSelectionView();
      const ids = view?.getSelectedIds() || [];
      if (!ids.length) return;
      try {
        const mod = await loadAlbumsModule();
        const added = await mod.openAddToAlbumDialog(ids, dialogApi, library);
        if (added) {
          view?.clearSelection();
        }
      } catch (err) {
        toast(err.message || '加载相册弹窗失败', 'error');
      }
    });

    els.tagBtn.addEventListener('click', async () => {
      const view = getActiveSelectionView();
      const ids = view?.getSelectedIds() || [];
      if (!ids.length) return;
      try {
        const mod = await loadTagsModule();
        const changed = await mod.openTagAssetsDialog(ids, dialogApi, library);
        if (changed) {
          view?.clearSelection();
        }
      } catch (err) {
        toast(err.message || '加载标签弹窗失败', 'error');
      }
    });

    els.stackBtn.addEventListener('click', async () => {
      const view = getActiveSelectionView();
      const ids = view?.getSelectedIds() || [];
      if (ids.length < 2) return;
      els.stackBtn.disabled = true;
      try {
        await library.createStack(ids);
        view?.clearSelection();
        toast(`已合并为堆叠（${ids.length} 张）`);
      } catch (err) {
        toast(err.message || '合并堆叠失败', 'error');
      } finally {
        els.stackBtn.disabled = (getActiveSelectionView()?.getSelectedIds().length || 0) < 2;
      }
    });

    els.shareBtn.addEventListener('click', async () => {
      const view = getActiveSelectionView();
      const ids = view?.getSelectedIds() || [];
      if (!ids.length) return;
      try {
        const mod = await loadSharedLinksModule();
        mod.openShareDialog({
          mode: 'create',
          type: 'INDIVIDUAL',
          assetIds: ids,
          externalDomain: getExternalDomain(),
          toast,
          library,
          onChanged: () => view?.clearSelection(),
        });
      } catch (err) {
        toast(err.message || '加载分享弹窗失败', 'error');
      }
    });

    els.downloadBtn.addEventListener('click', async () => {
      const view = getActiveSelectionView();
      const ids = view?.getSelectedIds() || [];
      if (!ids.length) return;
      const albumDetailView = getViewInstance('album-detail');
      const album = view === albumDetailView ? albumDetailView?.getActiveAlbum() : null;
      const started = await startBulkDownload({
        assetIds: ids,
        archiveName: album?.albumName || 'lumajar-photos',
        triggerBtn: els.downloadBtn,
        toast,
      });
      if (started) {
        view?.clearSelection();
      }
    });

    els.setCoverBtn.addEventListener('click', async () => {
      const albumDetailView = getViewInstance('album-detail');
      const album = albumDetailView?.getActiveAlbum();
      const ids = albumDetailView?.getSelectedIds() || [];
      if (!album || ids.length !== 1) return;
      try {
        await library.setAlbumCover(album.id, ids[0]);
        albumDetailView.clearSelection();
        toast('已设为相册封面');
      } catch (err) {
        toast(err.message || '设置封面失败', 'error');
      }
    });

    els.removeAlbumBtn.addEventListener('click', async () => {
      const albumDetailView = getViewInstance('album-detail');
      const album = albumDetailView?.getActiveAlbum();
      const ids = albumDetailView?.getSelectedIds() || [];
      if (!album || !ids.length) return;
      try {
        await library.removeAlbumAssets(album.id, ids);
        albumDetailView.clearSelection();
        toast(`已从相册移出 ${ids.length} 项`);
      } catch (err) {
        toast(err.message || '移出相册失败', 'error');
      }
    });

    els.restoreBtn.addEventListener('click', async () => {
      const trashView = getViewInstance('trash');
      const ids = trashView?.getSelectedIds() || [];
      if (!ids.length) return;
      try {
        const res = await library.restoreAssets(ids);
        trashView.clearSelection();
        const count = res?.count ?? ids.length;
        toast(`已还原 ${count} 项`);
      } catch (err) {
        toast(err.message || '还原失败', 'error');
      }
    });

    els.favBtn.addEventListener('click', async () => {
      const view = getActiveSelectionView();
      const ids = view?.getSelectedIds() || [];
      if (!ids.length) return;
      try {
        await library.setAssetsFavorite(ids, true);
        view.clearSelection();
        toast(`已收藏 ${ids.length} 项`);
      } catch (err) {
        toast(err.message || '收藏失败', 'error');
      }
    });

    els.unfavBtn.addEventListener('click', async () => {
      const view = getActiveSelectionView();
      const ids = view?.getSelectedIds() || [];
      if (!ids.length) return;
      try {
        await library.setAssetsFavorite(ids, false);
        view.clearSelection();
        toast(`已取消收藏 ${ids.length} 项`);
      } catch (err) {
        toast(err.message || '操作失败', 'error');
      }
    });

    els.archiveBtn.addEventListener('click', async () => {
      const view = getActiveSelectionView();
      const ids = view?.getSelectedIds() || [];
      if (!ids.length) return;
      try {
        await library.setAssetsVisibility(ids, 'archive');
        view.clearSelection();
        toast(`已归档 ${ids.length} 项`);
      } catch (err) {
        toast(err.message || '归档失败', 'error');
      }
    });

    els.lockBtn.addEventListener('click', async () => {
      const view = getActiveSelectionView();
      const ids = view?.getSelectedIds() || [];
      if (!ids.length) return;
      els.lockBtn.disabled = true;
      try {
        const moved = await moveAssetsToLocked(ids);
        if (moved) {
          view.clearSelection();
        }
      } finally {
        els.lockBtn.disabled = (getActiveSelectionView()?.getSelectedIds().length || 0) === 0;
      }
    });

    els.unlockBtn.addEventListener('click', async () => {
      const view = getActiveSelectionView();
      const ids = view?.getSelectedIds() || [];
      if (!ids.length) return;
      els.unlockBtn.disabled = true;
      try {
        await library.setAssetsVisibility(ids, 'timeline');
        view.clearSelection();
        toast(`已移出锁定文件夹 ${ids.length} 项`);
      } catch (err) {
        if (err.status === 403) {
          getViewInstance('locked')?.handleElevationLost();
          return;
        }
        toast(err.message || '移出锁定文件夹失败', 'error');
      } finally {
        els.unlockBtn.disabled = (getActiveSelectionView()?.getSelectedIds().length || 0) === 0;
      }
    });

    els.unarchiveBtn.addEventListener('click', async () => {
      const view = getActiveSelectionView();
      const ids = view?.getSelectedIds() || [];
      if (!ids.length) return;
      try {
        await library.setAssetsVisibility(ids, 'timeline');
        view.clearSelection();
        toast(`已取消归档 ${ids.length} 项`);
      } catch (err) {
        toast(err.message || '取消归档失败', 'error');
      }
    });

    els.deleteBtn.addEventListener('click', async () => {
      const view = getActiveSelectionView();
      const ids = view?.getSelectedIds() || [];
      if (!ids.length) return;
      const foldersView = getViewInstance('folders');
      if (view === foldersView && foldersView?.hasExternalSelected()) {
        toast('外部只读图库资产不可删除，请改用归档', 'error');
        return;
      }
      const permanent = view === getViewInstance('trash');
      const confirmed = await confirm(
        permanent
          ? {
              title: `永久删除 ${ids.length} 项内容？`,
              message: '所选照片或视频原文件及缩略图将被立即删除且无法恢复。',
              confirmLabel: '永久删除',
            }
          : {
              title: `将 ${ids.length} 项内容移入回收站？`,
              message: '可在回收站中还原，超过保留期后将自动永久删除。',
              confirmLabel: '移入回收站',
            },
      );
      if (!confirmed) return;

      try {
        await library.deleteAssets(ids, permanent);
        view.clearSelection();
        toast(permanent ? `已永久删除 ${ids.length} 项` : `已移入回收站 ${ids.length} 项`);
      } catch (err) {
        toast(err.message || '删除失败', 'error');
      }
    });
  }

  return {
    populateIcons,
    update,
    wireEvents,
  };
}
