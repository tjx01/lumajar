import * as api from './api.js';

const defaultTransport = {
  updateAsset: api.updateAsset,
  updateAssets: api.updateAssets,
  deleteAssets: api.deleteAssets,
  deleteAssetEdits: api.deleteAssetEdits,
  restoreTrashAssets: api.restoreTrashAssets,
  emptyTrash: api.emptyTrash,
  createAlbum: api.createAlbum,
  updateAlbum: api.updateAlbum,
  deleteAlbum: api.deleteAlbum,
  addAlbumAssets: api.addAlbumAssets,
  addAssetsToAlbums: api.addAssetsToAlbums,
  removeAlbumAssets: api.removeAlbumAssets,
  createStack: api.createStack,
  updateStack: api.updateStack,
  deleteStack: api.deleteStack,
  removeAssetFromStack: api.removeAssetFromStack,
  createTag: api.createTag,
  upsertTags: api.upsertTags,
  updateTag: api.updateTag,
  deleteTag: api.deleteTag,
  untagAssets: api.untagAssets,
  bulkTagAssets: api.bulkTagAssets,
  bulkUntagAssets: api.bulkUntagAssets,
  createSharedLink: api.createSharedLink,
  updateSharedLink: api.updateSharedLink,
  deleteSharedLink: api.deleteSharedLink,
};

function normalizeIds(ids) {
  return Array.isArray(ids) ? ids.filter(Boolean) : [];
}

function succeededIds(results, fallbackIds) {
  if (!Array.isArray(results)) return fallbackIds;
  return results.filter((r) => r && r.success).map((r) => r.id).filter(Boolean);
}

export function createLibrary(transport = defaultTransport) {
  const listeners = new Set();
  const editRevs = new Map();

  function emit(event) {
    for (const listener of Array.from(listeners)) {
      listener(event);
    }
  }

  return {
    subscribe(listener) {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },

    async setAssetsFavorite(ids, isFavorite) {
      const list = normalizeIds(ids);
      if (!list.length) return null;
      const fav = Boolean(isFavorite);
      const res = list.length === 1
        ? await transport.updateAsset(list[0], { isFavorite: fav })
        : await transport.updateAssets(list, { isFavorite: fav });
      emit({ type: 'assets:patched', ids: list, patch: { isFavorite: fav } });
      return res;
    },

    async setAssetsVisibility(ids, visibility) {
      const list = normalizeIds(ids);
      if (!list.length) return null;
      const vis = String(visibility);
      const res = list.length === 1
        ? await transport.updateAsset(list[0], { visibility: vis })
        : await transport.updateAssets(list, { visibility: vis });
      emit({ type: 'assets:patched', ids: list, patch: { visibility: vis } });
      return res;
    },

    async updateAssetMetadata(id, patch) {
      if (!id || !patch || typeof patch !== 'object') return null;
      const res = await transport.updateAsset(id, patch);
      const emitted = { ...patch };
      if (res && Object.prototype.hasOwnProperty.call(patch, 'dateTimeOriginal')) {
        if (res.fileCreatedAt) emitted.fileCreatedAt = res.fileCreatedAt;
        if (res.localDateTime) emitted.localDateTime = res.localDateTime;
      }
      emit({ type: 'assets:patched', ids: [id], patch: emitted });
      return res;
    },

    async revertAssetEdits(id, { ratio } = {}) {
      if (!id) return null;
      await transport.deleteAssetEdits(id);
      const rev = Math.max(Date.now(), (editRevs.get(id) || 0) + 1);
      editRevs.set(id, rev);
      const patch = { isEdited: false, thumbVer: '0', thumbRev: rev };
      if (Number.isFinite(ratio) && ratio > 0) {
        patch.ratio = ratio;
      }
      emit({ type: 'assets:patched', ids: [id], patch });
      return { rev, patch };
    },

    getAssetEditRev(id) {
      return editRevs.get(id) || 0;
    },

    async deleteAssets(ids, permanent = false) {
      const list = normalizeIds(ids);
      if (!list.length) return null;
      const force = Boolean(permanent);
      const res = await transport.deleteAssets(list, force);
      emit({ type: force ? 'assets:purged' : 'assets:trashed', ids: list });
      return res;
    },

    async restoreAssets(ids) {
      const list = normalizeIds(ids);
      if (!list.length) return null;
      const res = await transport.restoreTrashAssets(list);
      emit({ type: 'assets:restored', ids: list });
      return res;
    },

    async emptyTrash() {
      const res = await transport.emptyTrash();
      emit({ type: 'assets:purged', ids: [], all: true });
      return res;
    },

    async createAlbum(payload) {
      const album = await transport.createAlbum(payload);
      emit({ type: 'album:metaUpdated', albumId: album?.id || '', album, created: true });
      return album;
    },

    async updateAlbum(albumId, patch) {
      const album = await transport.updateAlbum(albumId, patch);
      emit({ type: 'album:metaUpdated', albumId: album?.id || albumId, album });
      return album;
    },

    setAlbumCover(albumId, assetId) {
      return this.updateAlbum(albumId, { albumThumbnailAssetId: assetId });
    },

    async deleteAlbum(albumId) {
      await transport.deleteAlbum(albumId);
      emit({ type: 'album:deleted', albumId });
    },

    async addAlbumAssets(albumId, ids) {
      const list = normalizeIds(ids);
      if (!list.length) return [];
      const results = await transport.addAlbumAssets(albumId, list);
      const addedIds = succeededIds(results, list);
      if (addedIds.length > 0) {
        emit({ type: 'album:membershipChanged', albumId, addedIds, removedIds: [] });
      }
      return results;
    },

    async addAssetsToAlbums(albumIds, assetIds) {
      const albums = normalizeIds(albumIds);
      const assets = normalizeIds(assetIds);
      if (!albums.length || !assets.length) return { success: false, error: 'validation' };
      const res = await transport.addAssetsToAlbums(albums, assets);
      if (res?.success) {
        for (const albumId of albums) {
          emit({ type: 'album:membershipChanged', albumId, addedIds: assets, removedIds: [] });
        }
      }
      return res;
    },

    async removeAlbumAssets(albumId, ids) {
      const list = normalizeIds(ids);
      if (!list.length) return [];
      const results = await transport.removeAlbumAssets(albumId, list);
      const removedIds = succeededIds(results, list);
      if (removedIds.length > 0) {
        emit({ type: 'album:membershipChanged', albumId, addedIds: [], removedIds });
      }
      return results;
    },

    async createStack(assetIds) {
      const list = normalizeIds(assetIds);
      const stack = await transport.createStack(list);
      emit({ type: 'stack:changed', stackId: stack?.id || '', assetIds: list });
      return stack;
    },

    async updateStack(stackId, primaryAssetId) {
      const stack = await transport.updateStack(stackId, primaryAssetId);
      emit({ type: 'stack:changed', stackId: stack?.id || stackId, assetIds: [primaryAssetId] });
      return stack;
    },

    async deleteStack(stackId) {
      await transport.deleteStack(stackId);
      emit({ type: 'stack:changed', stackId, assetIds: [] });
    },

    async removeAssetFromStack(stackId, assetId) {
      await transport.removeAssetFromStack(stackId, assetId);
      emit({ type: 'stack:changed', stackId, assetIds: [assetId] });
    },

    async createTag(payload) {
      const tag = await transport.createTag(payload);
      emit({ type: 'tags:changed', tagId: tag?.id || '', tag });
      return tag;
    },

    async upsertTags(paths) {
      const tags = await transport.upsertTags(paths);
      emit({ type: 'tags:changed', tags });
      return tags;
    },

    async updateTag(tagId, patch) {
      const tag = await transport.updateTag(tagId, patch);
      emit({ type: 'tags:changed', tagId, tag });
      return tag;
    },

    async deleteTag(tagId) {
      await transport.deleteTag(tagId);
      emit({ type: 'tags:changed', tagId, deleted: true });
    },

    async untagAssets(tagId, ids) {
      const list = normalizeIds(ids);
      if (!list.length) return [];
      const res = await transport.untagAssets(tagId, list);
      emit({ type: 'assetTags:changed', tagIds: [tagId], assetIds: list });
      return res;
    },

    async bulkTagAssets(tagIds, assetIds) {
      const tList = normalizeIds(tagIds);
      const aList = normalizeIds(assetIds);
      if (!tList.length || !aList.length) return { count: 0 };
      const res = await transport.bulkTagAssets(tList, aList);
      emit({ type: 'assetTags:changed', tagIds: tList, assetIds: aList });
      return res;
    },

    async bulkUntagAssets(tagIds, assetIds) {
      const tList = normalizeIds(tagIds);
      const aList = normalizeIds(assetIds);
      if (!tList.length || !aList.length) return { count: 0 };
      const res = await transport.bulkUntagAssets(tList, aList);
      emit({ type: 'assetTags:changed', tagIds: tList, assetIds: aList });
      return res;
    },

    async createSharedLink(payload) {
      const link = await transport.createSharedLink(payload);
      emit({ type: 'sharedLinks:changed', action: 'create', linkId: link?.id || '', link });
      return link;
    },

    async updateSharedLink(id, patch) {
      const link = await transport.updateSharedLink(id, patch);
      emit({ type: 'sharedLinks:changed', action: 'update', linkId: link?.id || id, link });
      return link;
    },

    async deleteSharedLink(id) {
      await transport.deleteSharedLink(id);
      emit({ type: 'sharedLinks:changed', action: 'delete', linkId: id });
    },

    notifyLibraryScanned({ added = 0, queued = 0 } = {}) {
      emit({ type: 'library:scanned', added: Number(added) || 0, queued: Number(queued) || 0 });
    },

    notifyAssetsUploaded({ count = 0 } = {}) {
      emit({ type: 'library:uploaded', count: Number(count) || 0 });
    },
  };
}

export const library = createLibrary();

export function getAssetEditRev(id) {
  return library.getAssetEditRev(id);
}
