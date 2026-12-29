import { icon } from './icons.js';
import { getAssetEditRev } from './library.js';

export function thumbVerFromDto(dto) {
  if (!dto || typeof dto !== 'object') return null;
  if (dto.isEdited === false) return '0';
  if (dto.isEdited === true) {
    return dto.updatedAt ? String(dto.updatedAt) : null;
  }
  return null;
}

export function assetThumbnailUrl(id, size = 'thumbnail', opts = null) {
  let url = `/api/assets/${encodeURIComponent(id)}/thumbnail?size=${encodeURIComponent(size)}&edited=true`;
  const c = opts && typeof opts === 'object' ? opts.c : '';
  if (c !== null && c !== undefined && String(c) !== '') {
    url += `&c=${encodeURIComponent(String(c))}`;
  }
  const rev = (opts && typeof opts === 'object' && opts.rev) || getAssetEditRev(id);
  if (rev) {
    url += `&_r=${encodeURIComponent(String(rev))}`;
  }
  return url;
}

export function dtoToTileItem(dto) {
  const w = Number(dto.width);
  const h = Number(dto.height);
  const ratio = Number.isFinite(w) && w > 0 && Number.isFinite(h) && h > 0 ? w / h : 1;
  let localOffsetHours = 0;
  const iso = dto.localDateTime || '';
  const tzMatch = /([+-])(\d{2}):(\d{2})$/.exec(iso);
  if (tzMatch) {
    const sign = tzMatch[1] === '-' ? -1 : 1;
    localOffsetHours = sign * (Number(tzMatch[2]) + Number(tzMatch[3]) / 60);
  }
  return {
    id: dto.id,
    isImage: dto.type === 'IMAGE',
    isFavorite: Boolean(dto.isFavorite),
    isTrashed: Boolean(dto.isTrashed),
    fileCreatedAt: dto.localDateTime || dto.fileCreatedAt || '',
    createdAt: dto.createdAt || '',
    localOffsetHours,
    ownerId: dto.ownerId || '',
    ratio,
    duration: dto.duration ?? null,
    thumbhash: dto.thumbhash ?? null,
    thumbVer: thumbVerFromDto(dto),
    livePhotoVideoId: dto.livePhotoVideoId ?? null,
    projectionType: null,
    stack: dto.stack && dto.stack.id && Number(dto.stack.assetCount) > 1
      ? [String(dto.stack.id), String(dto.stack.assetCount)]
      : null,
    visibility: dto.visibility || 'timeline',
    externalLibrary: dto.externalLibrary || '',
  };
}

export function formatBytes(bytes) {
  const n = Number(bytes);
  if (!Number.isFinite(n) || n < 0) return '—';
  if (n < 1024) return `${n} B`;
  const units = ['KB', 'MB', 'GB', 'TB'];
  let val = n / 1024;
  let i = 0;
  while (val >= 1024 && i < units.length - 1) {
    val /= 1024;
    i++;
  }
  return `${val >= 100 ? val.toFixed(0) : val.toFixed(1)} ${units[i]}`;
}

export function normalizeTagIds(raw) {
  const list = Array.isArray(raw) ? raw : String(raw || '').split(',');
  return Array.from(new Set(list.map((s) => String(s || '').trim()).filter(Boolean))).sort();
}

export function readSearchParamsFromURL(search = window.location.search) {
  const sp = new URLSearchParams(search);
  return {
    q: sp.get('q') || '',
    desc: sp.get('desc') || '',
    after: sp.get('after') || '',
    before: sp.get('before') || '',
    type: sp.get('type') || '',
    fav: sp.get('fav') === 'true',
    make: sp.get('make') || '',
    model: sp.get('model') || '',
    country: sp.get('country') || '',
    state: sp.get('state') || '',
    city: sp.get('city') || '',
    tagIds: normalizeTagIds(sp.get('tagIds') || ''),
  };
}

export function buildSearchURL(filters) {
  const sp = new URLSearchParams();
  if (filters.q) sp.set('q', filters.q);
  if (filters.desc) sp.set('desc', filters.desc);
  if (filters.after) sp.set('after', filters.after);
  if (filters.before) sp.set('before', filters.before);
  if (filters.type) sp.set('type', filters.type);
  if (filters.fav) sp.set('fav', 'true');
  if (filters.make) sp.set('make', filters.make);
  if (filters.model) sp.set('model', filters.model);
  if (filters.country) sp.set('country', filters.country);
  if (filters.state) sp.set('state', filters.state);
  if (filters.city) sp.set('city', filters.city);
  const tids = normalizeTagIds(filters.tagIds);
  if (tids.length > 0) sp.set('tagIds', tids.join(','));
  const qs = sp.toString();
  return qs ? `/search?${qs}` : '/search';
}

export const AVATAR_COLORS = [
  { id: 'primary', label: '默认紫蓝' },
  { id: 'pink', label: '粉红' },
  { id: 'red', label: '正红' },
  { id: 'yellow', label: '明黄' },
  { id: 'blue', label: '海蓝' },
  { id: 'green', label: '翠绿' },
  { id: 'purple', label: '紫罗兰' },
  { id: 'orange', label: '橙色' },
  { id: 'gray', label: '石板灰' },
  { id: 'amber', label: '琥珀' },
];

const AVATAR_COLOR_SET = new Set(AVATAR_COLORS.map((c) => c.id));

export function normalizeAvatarColor(color) {
  return AVATAR_COLOR_SET.has(color) ? color : 'primary';
}

export function profileImageURL(user) {
  if (!user?.id || !user?.profileImagePath) return '';
  const ver = user.profileChangedAt ? `?v=${encodeURIComponent(String(user.profileChangedAt))}` : '';
  return `/api/users/${encodeURIComponent(String(user.id))}/profile-image${ver}`;
}

export function applyAvatarElement(el, user, fallbackLabel = 'U') {
  if (!el) return;
  const color = normalizeAvatarColor(user?.avatarColor);
  for (const c of AVATAR_COLORS) {
    el.classList.remove(`avatar-color-${c.id}`);
  }
  el.classList.add(`avatar-color-${color}`);

  const initial = (String(fallbackLabel || user?.name || user?.email || 'U').trim().charAt(0) || 'U').toUpperCase();
  const imgURL = profileImageURL(user);
  if (!imgURL) {
    el.classList.remove('has-image');
    el.textContent = initial;
    return;
  }

  const img = document.createElement('img');
  img.alt = '';
  img.className = 'user-avatar-img';
  img.src = imgURL;
  img.addEventListener('error', () => {
    if (el.contains(img)) {
      el.classList.remove('has-image');
      el.textContent = initial;
    }
  }, { once: true });
  el.classList.add('has-image');
  el.replaceChildren(img);
}

export function isWebAuthnAvailable() {
  return Boolean(
    window.PublicKeyCredential
    && navigator.credentials
    && typeof navigator.credentials.create === 'function'
    && typeof navigator.credentials.get === 'function',
  );
}

export function attachPasswordToggle(input, btn) {
  btn.addEventListener('click', () => {
    const show = input.type === 'password';
    input.type = show ? 'text' : 'password';
    btn.setAttribute('aria-pressed', String(show));
    btn.setAttribute('aria-label', show ? '隐藏密码' : '显示密码');
    btn.replaceChildren(icon(show ? 'eyeOff' : 'eye', 16));
  });
}
