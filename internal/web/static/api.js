let unauthorizedHandler = null;

class ApiError extends Error {
  constructor(message, status, body) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.body = body;
  }
}

export function setUnauthorizedHandler(fn) {
  unauthorizedHandler = fn;
}

export function handleUnauthorized(status, { isLoginPath = false, skipAuthRedirect = false } = {}) {
  if (status === 401 && !isLoginPath && !skipAuthRedirect && unauthorizedHandler) {
    unauthorizedHandler();
  }
}

function appendShareQuery(url, shareParams) {
  if (!shareParams) return url;
  const key = shareParams.key ? String(shareParams.key) : '';
  const slug = shareParams.slug ? String(shareParams.slug) : '';
  if (!key && !slug) return url;
  const sep = url.includes('?') ? '&' : '?';
  if (key) return `${url}${sep}key=${encodeURIComponent(key)}`;
  return `${url}${sep}slug=${encodeURIComponent(slug)}`;
}

function createApiClient({ shareParams = null, onUnauthorized = null } = {}) {
  const scopeURL = (path) => (shareParams ? appendShareQuery(path, shareParams) : path);
  const fireUnauthorized = (status, opts) => {
    if (status !== 401 || opts?.isLoginPath || opts?.skipAuthRedirect) return;
    if (onUnauthorized) {
      onUnauthorized();
    } else if (!shareParams) {
      handleUnauthorized(status, opts);
    }
  };

  async function scopedRequest(path, options = {}) {
    const { method = 'GET', body, signal, skipAuthRedirect = false } = options;
    const headers = { Accept: 'application/json' };
    const init = {
      method,
      headers,
      credentials: 'same-origin',
      signal,
    };
    if (body !== undefined) {
      headers['Content-Type'] = 'application/json';
      init.body = JSON.stringify(body);
    }

    const res = await fetch(scopeURL(path), init);
    if (res.status === 204) {
      return null;
    }

    const contentType = res.headers.get('content-type') || '';
    const data = contentType.includes('application/json')
      ? await res.json().catch(() => null)
      : await res.text().catch(() => '');

    if (!res.ok) {
      const isLoginPath = path === '/api/auth/login'
        || path === '/api/auth/admin-sign-up'
        || path === '/api/shared-links/login'
        || path === '/api/passkeys/authentication/finish';
      fireUnauthorized(res.status, { isLoginPath, skipAuthRedirect });
      const msg = (data && typeof data === 'object' && data.message)
        ? String(data.message)
        : `请求失败 (${res.status})`;
      throw new ApiError(msg, res.status, data);
    }

    return data;
  }

  async function scopedDownloadArchiveBlob({ assetIds, archiveName, signal } = {}) {
    const body = { assetIds };
    if (archiveName) body.archiveName = archiveName;
    const res = await fetch(scopeURL('/api/download/archive'), {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        Accept: 'application/octet-stream',
      },
      credentials: 'same-origin',
      body: JSON.stringify(body),
      signal,
    });
    if (!res.ok) {
      fireUnauthorized(res.status, {});
      const ct = res.headers.get('content-type') || '';
      const data = ct.includes('application/json')
        ? await res.json().catch(() => null)
        : await res.text().catch(() => '');
      const msg = (data && typeof data === 'object' && data.message)
        ? String(data.message)
        : `下载失败 (${res.status})`;
      throw new ApiError(msg, res.status, data);
    }
    const blob = await res.blob();
    const filename = parseContentDispositionFilename(res.headers.get('content-disposition'))
      || `${archiveName || 'lumajar-archive'}.zip`;
    return { blob, filename };
  }

  return {
    request: scopedRequest,
    thumbnailUrl: (id, size = 'thumbnail') => scopeURL(`/api/assets/${encodeURIComponent(id)}/thumbnail?size=${encodeURIComponent(size)}&edited=true`),
    originalUrl: (id) => scopeURL(`/api/assets/${encodeURIComponent(id)}/original`),
    videoPlaybackUrl: (id) => scopeURL(`/api/assets/${encodeURIComponent(id)}/video/playback`),
    getAsset: (id, { signal } = {}) => scopedRequest(`/api/assets/${encodeURIComponent(id)}`, { signal }),
    getDownloadInfo: ({ assetIds, albumId, archiveSize, signal } = {}) => {
      const body = {};
      if (Array.isArray(assetIds) && assetIds.length > 0) body.assetIds = assetIds;
      if (albumId) body.albumId = albumId;
      if (typeof archiveSize === 'number' && archiveSize > 0) body.archiveSize = archiveSize;
      return scopedRequest('/api/download/info', { method: 'POST', body, signal });
    },
    downloadArchiveBlob: scopedDownloadArchiveBlob,
    getSharedLinkMe: ({ signal } = {}) => scopedRequest('/api/shared-links/me', { skipAuthRedirect: true, signal }),
    loginSharedLink: (password) => scopedRequest('/api/shared-links/login', {
      method: 'POST',
      body: { password },
      skipAuthRedirect: true,
    }),
  };
}

const sessionClient = createApiClient();

export function createShareApi(shareParams, { onUnauthorized = null } = {}) {
  return createApiClient({ shareParams, onUnauthorized });
}

function request(path, options = {}) {
  return sessionClient.request(path, options);
}

export function getServerConfig({ skipAuthRedirect = true, signal } = {}) {
  return request('/api/server/config', { skipAuthRedirect, signal });
}

export function getPublicConfig({ skipAuthRedirect = true, signal } = {}) {
  return request('/api/public/config', { skipAuthRedirect, signal });
}

export function getPasskeys({ id, signal } = {}) {
  const qs = id ? `?id=${encodeURIComponent(id)}` : '';
  return request(`/api/passkeys${qs}`, { signal });
}

export function startPasskeyRegistration() {
  return request('/api/passkeys/registration/start', { method: 'POST' });
}

export function finishPasskeyRegistration({ name, response }) {
  const body = { response };
  if (typeof name === 'string' && name.trim()) body.name = name.trim();
  return request('/api/passkeys/registration/finish', { method: 'POST', body });
}

export function updatePasskey(id, { name }) {
  return request(`/api/passkeys/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    body: { name },
  });
}

export function deletePasskey(id) {
  return request(`/api/passkeys/${encodeURIComponent(id)}`, { method: 'DELETE' });
}

export function startPasskeyAuthentication() {
  return request('/api/passkeys/authentication/start', {
    method: 'POST',
    skipAuthRedirect: true,
  });
}

export function finishPasskeyAuthentication({ response }) {
  return request('/api/passkeys/authentication/finish', {
    method: 'POST',
    body: { response },
    skipAuthRedirect: true,
  });
}

export function adminSignUp({ email, name, password }) {
  return request('/api/auth/admin-sign-up', {
    method: 'POST',
    body: { email, name: name || null, password },
    skipAuthRedirect: true,
  });
}

export function login(email, password) {
  return request('/api/auth/login', {
    method: 'POST',
    body: { email, password },
    skipAuthRedirect: true,
  });
}

export function logout() {
  return request('/api/auth/logout', { method: 'POST' });
}

export function getMe({ skipAuthRedirect = false, signal } = {}) {
  return request('/api/users/me', { skipAuthRedirect, signal });
}

export function updateMe(patch) {
  return request('/api/users/me', {
    method: 'PATCH',
    body: patch,
  });
}

export async function uploadProfileImage(file) {
  const form = new FormData();
  form.append('file', file);
  const res = await fetch('/api/users/profile-image', {
    method: 'POST',
    headers: { Accept: 'application/json' },
    credentials: 'same-origin',
    body: form,
  });
  const contentType = res.headers.get('content-type') || '';
  const data = contentType.includes('application/json')
    ? await res.json().catch(() => null)
    : await res.text().catch(() => '');
  if (!res.ok) {
    handleUnauthorized(res.status, { isLoginPath: false, skipAuthRedirect: false });
    const msg = (data && typeof data === 'object' && data.message)
      ? String(data.message)
      : `头像上传失败 (${res.status})`;
    throw new ApiError(msg, res.status, data);
  }
  return data;
}

export function deleteProfileImage() {
  return request('/api/users/profile-image', { method: 'DELETE' });
}

export function getStorage({ signal } = {}) {
  return request('/api/server/storage', { signal });
}

export function getTimeBuckets({ isFavorite, isTrashed, albumId, tagId, visibility = 'timeline', order = 'desc', signal } = {}) {
  const params = new URLSearchParams();
  if (albumId) {
    params.set('albumId', albumId);
  } else if (tagId) {
    params.set('tagId', tagId);
  } else if (isTrashed === true) {
    params.set('isTrashed', 'true');
  } else if (visibility) {
    params.set('visibility', visibility);
  }
  if (order) params.set('order', order);
  if (typeof isFavorite === 'boolean') params.set('isFavorite', String(isFavorite));
  return request(`/api/timeline/buckets?${params}`, { signal });
}

export function getTimeBucket(timeBucket, { isFavorite, isTrashed, albumId, tagId, visibility = 'timeline', order = 'desc', signal } = {}) {
  const params = new URLSearchParams({ timeBucket });
  if (albumId) {
    params.set('albumId', albumId);
  } else if (tagId) {
    params.set('tagId', tagId);
  } else if (isTrashed === true) {
    params.set('isTrashed', 'true');
  } else if (visibility) {
    params.set('visibility', visibility);
  }
  if (order) params.set('order', order);
  if (typeof isFavorite === 'boolean') params.set('isFavorite', String(isFavorite));
  return request(`/api/timeline/bucket?${params}`, { signal });
}

export function updateAssets(ids, patch) {
  return request('/api/assets', {
    method: 'PATCH',
    body: { ids, ...patch },
  });
}

export function updateAsset(id, patch) {
  return request(`/api/assets/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    body: patch,
  });
}

export function deleteAssets(ids, force = false) {
  return request('/api/assets', {
    method: 'DELETE',
    body: { ids, force },
  });
}

export function deleteAssetEdits(id) {
  return request(`/api/assets/${encodeURIComponent(id)}/edits`, {
    method: 'DELETE',
  });
}

export function restoreTrashAssets(ids) {
  return request('/api/trash/restore/assets', {
    method: 'POST',
    body: { ids },
  });
}

export function emptyTrash() {
  return request('/api/trash/empty', { method: 'POST' });
}

export function getAsset(id, { signal } = {}) {
  return request(`/api/assets/${encodeURIComponent(id)}`, { signal });
}

export function getAlbums({ assetId, name, signal } = {}) {
  const params = new URLSearchParams();
  if (assetId) params.set('assetId', assetId);
  if (name) params.set('name', name);
  const qs = params.toString();
  return request(`/api/albums${qs ? `?${qs}` : ''}`, { signal });
}

export function createAlbum({ albumName, description, assetIds } = {}) {
  const body = { albumName };
  if (description !== undefined) body.description = description;
  if (Array.isArray(assetIds) && assetIds.length > 0) body.assetIds = assetIds;
  return request('/api/albums', { method: 'POST', body });
}

export function getAlbum(id, { signal } = {}) {
  return request(`/api/albums/${encodeURIComponent(id)}`, { signal });
}

export function updateAlbum(id, patch) {
  return request(`/api/albums/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    body: patch,
  });
}

export function deleteAlbum(id) {
  return request(`/api/albums/${encodeURIComponent(id)}`, { method: 'DELETE' });
}

export function addAlbumAssets(id, ids) {
  return request(`/api/albums/${encodeURIComponent(id)}/assets`, {
    method: 'PUT',
    body: { ids },
  });
}

export function addAssetsToAlbums(albumIds, assetIds) {
  return request('/api/albums/assets', {
    method: 'PUT',
    body: { albumIds, assetIds },
  });
}

export function getAlbumMapMarkers(albumId, { signal } = {}) {
  return request(`/api/albums/${encodeURIComponent(albumId)}/map-markers`, { signal });
}

export function removeAlbumAssets(id, ids) {
  return request(`/api/albums/${encodeURIComponent(id)}/assets`, {
    method: 'DELETE',
    body: { ids },
  });
}

export function createStack(assetIds) {
  return request('/api/stacks', {
    method: 'POST',
    body: { assetIds },
  });
}

export function getStack(id, { signal } = {}) {
  return request(`/api/stacks/${encodeURIComponent(id)}`, { signal });
}

export function updateStack(id, primaryAssetId) {
  return request(`/api/stacks/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    body: { primaryAssetId },
  });
}

export function deleteStack(id) {
  return request(`/api/stacks/${encodeURIComponent(id)}`, { method: 'DELETE' });
}

export function removeAssetFromStack(stackId, assetId) {
  return request(`/api/stacks/${encodeURIComponent(stackId)}/assets/${encodeURIComponent(assetId)}`, {
    method: 'DELETE',
  });
}

export function getTags({ signal } = {}) {
  return request('/api/tags', { signal });
}

export function getTag(id, { signal } = {}) {
  return request(`/api/tags/${encodeURIComponent(id)}`, { signal });
}

export function createTag({ name, color, parentId } = {}) {
  const body = { name };
  if (color !== undefined) body.color = color;
  if (parentId !== undefined) body.parentId = parentId;
  return request('/api/tags', { method: 'POST', body });
}

export function upsertTags(tags) {
  return request('/api/tags', {
    method: 'PUT',
    body: { tags },
  });
}

export function updateTag(id, patch) {
  return request(`/api/tags/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    body: patch,
  });
}

export function deleteTag(id) {
  return request(`/api/tags/${encodeURIComponent(id)}`, { method: 'DELETE' });
}

export function untagAssets(tagId, ids) {
  return request(`/api/tags/${encodeURIComponent(tagId)}/assets`, {
    method: 'DELETE',
    body: { ids },
  });
}

export function bulkTagAssets(tagIds, assetIds) {
  return request('/api/tags/assets', {
    method: 'PUT',
    body: { tagIds, assetIds },
  });
}

export function bulkUntagAssets(tagIds, assetIds) {
  return request('/api/tags/assets', {
    method: 'DELETE',
    body: { tagIds, assetIds },
  });
}

export function queryTagsForAssets(assetIds, { signal } = {}) {
  return request('/api/tags/assets/search', {
    method: 'POST',
    body: { assetIds },
    signal,
  });
}

export function getAdminStatus({ signal } = {}) {
  return request('/api/admin/status', { signal });
}

export function getServerStatistics({ signal } = {}) {
  return request('/api/server/statistics', { signal });
}

export function getCalendarHeatmap({ from, to, type = 'Taken', signal } = {}) {
  const params = new URLSearchParams();
  if (from) params.set('from', from);
  if (to) params.set('to', to);
  if (type) params.set('type', type);
  return request(`/api/users/me/calendar-heatmap?${params}`, { signal });
}

export function getAdminUnknownAPI({ limit = 100, excludeSocketIO = true, signal } = {}) {
  const params = new URLSearchParams({
    limit: String(limit),
    excludeSocketIO: String(Boolean(excludeSocketIO)),
  });
  return request(`/api/admin/unknown-api?${params}`, { signal });
}

export function startAdminScan() {
  return request('/api/admin/scan', { method: 'POST' });
}

export function triggerGeocodeBackfill() {
  return request('/api/admin/geocode/backfill', { method: 'POST' });
}

export function getSessions({ signal } = {}) {
  return request('/api/sessions', { signal });
}

export function deleteOtherSessions() {
  return request('/api/sessions', { method: 'DELETE' });
}

export function deleteSession(id) {
  return request(`/api/sessions/${encodeURIComponent(id)}`, { method: 'DELETE' });
}

export function getAPIKeys({ signal } = {}) {
  return request('/api/api-keys', { signal });
}

export function createAPIKey({ name, permissions }) {
  return request('/api/api-keys', {
    method: 'POST',
    body: { name, permissions },
  });
}

export function rotateAPIKey(id) {
  return request(`/api/api-keys/${encodeURIComponent(id)}/rotate`, {
    method: 'POST',
  });
}

export function deleteAPIKey(id) {
  return request(`/api/api-keys/${encodeURIComponent(id)}`, { method: 'DELETE' });
}

export function changePassword({ password, newPassword, invalidateSessions = false }) {
  return request('/api/auth/change-password', {
    method: 'POST',
    body: { password, newPassword, invalidateSessions },
  });
}

export function getAuthStatus({ signal } = {}) {
  return request('/api/auth/status', { skipAuthRedirect: true, signal });
}

export function setupPinCode(pinCode) {
  return request('/api/auth/pin-code', {
    method: 'POST',
    body: { pinCode },
    skipAuthRedirect: true,
  });
}

export function changePinCode({ newPinCode, pinCode, password }) {
  const body = { newPinCode };
  if (pinCode) body.pinCode = pinCode;
  if (password) body.password = password;
  return request('/api/auth/pin-code', {
    method: 'PUT',
    body,
    skipAuthRedirect: true,
  });
}

export function resetPinCode({ pinCode, password }) {
  const body = {};
  if (pinCode) body.pinCode = pinCode;
  if (password) body.password = password;
  return request('/api/auth/pin-code', {
    method: 'DELETE',
    body,
    skipAuthRedirect: true,
  });
}

export function unlockSession({ pinCode, password }) {
  const body = {};
  if (pinCode) body.pinCode = pinCode;
  if (password) body.password = password;
  return request('/api/auth/session/unlock', {
    method: 'POST',
    body,
    skipAuthRedirect: true,
  });
}

export function lockSession() {
  return request('/api/auth/session/lock', {
    method: 'POST',
    skipAuthRedirect: true,
  });
}

export function searchMetadata(params = {}, { signal } = {}) {
  return request('/api/search/metadata', {
    method: 'POST',
    body: params,
    signal,
  });
}

export function searchLargeAssets({ size = 30, minFileSize, type, signal } = {}) {
  const params = new URLSearchParams();
  if (typeof size === 'number' && size >= 1) params.set('size', String(size));
  if (typeof minFileSize === 'number' && minFileSize >= 0) params.set('minFileSize', String(minFileSize));
  if (type) params.set('type', type);
  const qs = params.toString();
  return request(`/api/search/large-assets${qs ? `?${qs}` : ''}`, {
    method: 'POST',
    signal,
  });
}

export function getSearchSuggestions(type, { make, model, lensModel, country, state, signal } = {}) {
  const params = new URLSearchParams({ type });
  if (make) params.set('make', make);
  if (model) params.set('model', model);
  if (lensModel) params.set('lensModel', lensModel);
  if (country) params.set('country', country);
  if (state) params.set('state', state);
  return request(`/api/search/suggestions?${params}`, { signal });
}

export function getSearchCities({ signal } = {}) {
  return request('/api/search/cities', { signal });
}

export function getUniqueFolderPaths({ signal } = {}) {
  return request('/api/view/folder/unique-paths', { signal });
}

export function getAssetsByFolder(folderPath, { signal } = {}) {
  const params = new URLSearchParams({ path: folderPath });
  return request(`/api/view/folder?${params}`, { signal });
}

export function getConfig({ signal } = {}) {
  return request('/api/config', { signal });
}

export function getMapMarkers({ isFavorite, isArchived, fileCreatedAfter, fileCreatedBefore, signal } = {}) {
  const params = new URLSearchParams();
  if (typeof isArchived === 'boolean') params.set('isArchived', String(isArchived));
  if (typeof isFavorite === 'boolean') params.set('isFavorite', String(isFavorite));
  if (fileCreatedAfter) params.set('fileCreatedAfter', fileCreatedAfter);
  if (fileCreatedBefore) params.set('fileCreatedBefore', fileCreatedBefore);
  const qs = params.toString();
  return request(`/api/map/markers${qs ? `?${qs}` : ''}`, { signal });
}

export function getSharedLinks({ albumId, id, signal } = {}) {
  const params = new URLSearchParams();
  if (albumId) params.set('albumId', albumId);
  if (id) params.set('id', id);
  const qs = params.toString();
  return request(`/api/shared-links${qs ? `?${qs}` : ''}`, { signal });
}

export function createSharedLink(payload) {
  return request('/api/shared-links', { method: 'POST', body: payload });
}

export function updateSharedLink(id, patch) {
  return request(`/api/shared-links/${encodeURIComponent(id)}`, { method: 'PATCH', body: patch });
}

export function deleteSharedLink(id) {
  return request(`/api/shared-links/${encodeURIComponent(id)}`, { method: 'DELETE' });
}

export function getDownloadInfo({ assetIds, albumId, archiveSize, signal } = {}) {
  return sessionClient.getDownloadInfo({ assetIds, albumId, archiveSize, signal });
}

export function getMemories({ forDate, isSaved, isTrashed, type, order, page, size, signal } = {}) {
  const params = new URLSearchParams();
  if (forDate) params.set('for', forDate);
  if (typeof isSaved === 'boolean') params.set('isSaved', String(isSaved));
  if (typeof isTrashed === 'boolean') params.set('isTrashed', String(isTrashed));
  if (type) params.set('type', type);
  if (order) params.set('order', order);
  if (typeof page === 'number' && page >= 1) params.set('page', String(page));
  if (typeof size === 'number' && size >= 1) params.set('size', String(size));
  const qs = params.toString();
  return request(`/api/memories${qs ? `?${qs}` : ''}`, { signal });
}

export function updateMemory(id, patch) {
  return request(`/api/memories/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    body: patch,
  });
}

function parseContentDispositionFilename(header) {
  if (!header) return '';
  const utf8Match = header.match(/filename\*\s*=\s*UTF-8''([^;]+)/i);
  if (utf8Match) {
    try {
      return decodeURIComponent(utf8Match[1].trim());
    } catch {
      return utf8Match[1].trim();
    }
  }
  const basicMatch = header.match(/filename\s*=\s*"([^"]+)"|filename\s*=\s*([^;]+)/i);
  if (basicMatch) {
    return (basicMatch[1] || basicMatch[2] || '').trim();
  }
  return '';
}

export function downloadArchiveBlob({ assetIds, archiveName, signal } = {}) {
  return sessionClient.downloadArchiveBlob({ assetIds, archiveName, signal });
}

export function triggerBlobDownload(blob, filename) {
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = filename || 'lumajar-archive.zip';
  document.body.appendChild(a);
  a.click();
  a.remove();
  window.setTimeout(() => URL.revokeObjectURL(url), 1000);
}
