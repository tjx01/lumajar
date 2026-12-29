import { getStack } from './api.js';
import { library as defaultLibrary } from './library.js';
import { dtoToTileItem } from './utils.js';

export function dtoToViewerItem(dto) {
  const base = dtoToTileItem(dto);
  if (!base.stack) {
    if (dto?.stack && dto.stack.id) {
      base.stack = [String(dto.stack.id), String(dto.stack.assetCount ?? '')];
    } else if (Array.isArray(dto?.stack)) {
      base.stack = dto.stack;
    }
  }
  return base;
}

function stackIdFromItem(item) {
  if (!item?.stack) return '';
  if (Array.isArray(item.stack) && item.stack.length === 2 && item.stack[0]) {
    return String(item.stack[0]);
  }
  if (typeof item.stack === 'object' && item.stack.id) {
    return String(item.stack.id);
  }
  return '';
}

export function createStackController({
  getApi,
  getCaps,
  getOuterItem,
  getCurrentItem,
  getThumbUrl,
  invalidateDetail,
  onStackChanged,
}) {
  let stack = null;
  let busyStack = false;
  let reqId = 0;
  let abortCtrl = null;

  const stackBar = document.createElement('section');
  stackBar.className = 'viewer-stack-bar';
  stackBar.setAttribute('aria-label', '连拍堆叠');
  stackBar.hidden = true;

  const stackHeader = document.createElement('div');
  stackHeader.className = 'viewer-stack-header';
  const stackCount = document.createElement('span');
  stackCount.className = 'viewer-stack-count';
  const stackActions = document.createElement('div');
  stackActions.className = 'viewer-stack-actions';

  const setCoverBtn = document.createElement('button');
  setCoverBtn.type = 'button';
  setCoverBtn.className = 'btn btn-ghost btn-sm viewer-stack-btn';
  setCoverBtn.textContent = '设为封面';

  const removeBtn = document.createElement('button');
  removeBtn.type = 'button';
  removeBtn.className = 'btn btn-ghost btn-sm viewer-stack-btn';
  removeBtn.textContent = '移出堆叠';

  const dissolveBtn = document.createElement('button');
  dissolveBtn.type = 'button';
  dissolveBtn.className = 'btn btn-danger btn-sm viewer-stack-btn';
  dissolveBtn.textContent = '解散堆叠';

  stackActions.append(setCoverBtn, removeBtn, dissolveBtn);
  stackHeader.append(stackCount, stackActions);

  const stackTrack = document.createElement('div');
  stackTrack.className = 'viewer-stack-track';
  stackTrack.setAttribute('role', 'group');
  stackTrack.setAttribute('aria-label', '堆叠中的照片');

  stackBar.append(stackHeader, stackTrack);

  function syncOuterCover(stackId, primaryAssetId, assets) {
    const outer = getOuterItem();
    if (!outer || !Array.isArray(assets) || assets.length === 0) return;
    const cover = assets.find((a) => a.id === primaryAssetId) || assets[0];
    Object.assign(outer, cover, { stack: [stackId, String(assets.length)] });
  }

  function applySnapshot(dto, activeIndex) {
    const nextAssets = Array.isArray(dto?.assets) ? dto.assets.map(dtoToViewerItem) : [];
    if (nextAssets.length < 2) return false;
    const clampedIdx = Math.max(0, Math.min(activeIndex, nextAssets.length - 1));
    stack = {
      id: dto.id,
      primaryAssetId: dto.primaryAssetId,
      assets: nextAssets,
      activeIndex: clampedIdx,
    };
    syncOuterCover(dto.id, dto.primaryAssetId, nextAssets);
    return true;
  }

  function abort() {
    reqId++;
    if (abortCtrl) {
      abortCtrl.abort();
      abortCtrl = null;
    }
  }

  function clear() {
    abort();
    stack = null;
    busyStack = false;
    stackBar.hidden = true;
    stackTrack.replaceChildren();
  }

  function render() {
    const caps = getCaps();
    if (!stack || !Array.isArray(stack.assets) || stack.assets.length < 2 || !caps.canEdit) {
      stackBar.hidden = true;
      stackTrack.replaceChildren();
      return;
    }

    const active = stack.assets[stack.activeIndex];
    const isPrimary = Boolean(active && active.id === stack.primaryAssetId);
    stackCount.textContent = `堆叠 · ${stack.assets.length} 张`;
    setCoverBtn.disabled = busyStack || isPrimary;
    removeBtn.disabled = busyStack;
    dissolveBtn.disabled = busyStack;

    const frag = document.createDocumentFragment();
    stack.assets.forEach((asset, idx) => {
      const isActive = idx === stack.activeIndex;
      const isCover = asset.id === stack.primaryAssetId;
      const btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'viewer-stack-thumb';
      btn.dataset.stackAssetId = asset.id;
      btn.setAttribute('aria-current', isActive ? 'true' : 'false');
      btn.setAttribute('aria-label', isCover ? `第 ${idx + 1} 张（封面）` : `第 ${idx + 1} 张`);

      const img = document.createElement('img');
      img.src = getThumbUrl(asset.id, 'thumbnail', asset);
      img.alt = '';
      img.loading = 'lazy';
      img.decoding = 'async';
      btn.appendChild(img);

      if (isCover) {
        const badge = document.createElement('span');
        badge.className = 'viewer-stack-cover-tag';
        badge.textContent = '封面';
        btn.appendChild(badge);
      }

      btn.addEventListener('click', () => {
        if (!stack || stack.activeIndex === idx) return;
        stack.activeIndex = idx;
        onStackChanged({ preserveStack: true });
      });

      frag.appendChild(btn);
    });

    stackTrack.replaceChildren(frag);
    stackBar.hidden = false;
  }

  async function loadForOuter(item) {
    abort();
    const stackId = stackIdFromItem(item);
    const caps = getCaps();
    if (!stackId || item?.isTrashed || !caps.canEdit) {
      stack = null;
      stackBar.hidden = true;
      stackTrack.replaceChildren();
      return;
    }

    const curReqId = reqId;
    const ctrl = new AbortController();
    abortCtrl = ctrl;
    try {
      const dto = await getStack(stackId, { signal: ctrl.signal });
      if (ctrl.signal.aborted || curReqId !== reqId || getOuterItem()?.id !== item.id) {
        return;
      }
      const assets = Array.isArray(dto?.assets) ? dto.assets.map(dtoToViewerItem) : [];
      if (assets.length < 2) {
        stack = null;
        render();
        return;
      }
      const activeIdx = Math.max(0, assets.findIndex((a) => a.id === item.id));
      stack = {
        id: dto.id,
        primaryAssetId: dto.primaryAssetId,
        assets,
        activeIndex: activeIdx,
      };
      render();
    } catch (err) {
      if (err?.name === 'AbortError' || curReqId !== reqId) return;
      stack = null;
      render();
    }
  }

  async function refreshOrDissolve(stackId, { remaining, fallbackItem, prevActiveIdx }) {
    const dissolveToFallback = () => {
      const outer = getOuterItem();
      if (outer && fallbackItem) {
        Object.assign(outer, fallbackItem, { stack: null });
      } else if (outer) {
        outer.stack = null;
      }
      clear();
    };
    if (remaining.length < 2) {
      dissolveToFallback();
      return false;
    }
    const refreshed = await getStack(stackId).catch(() => null);
    if (refreshed && applySnapshot(refreshed, prevActiveIdx)) {
      return true;
    }
    dissolveToFallback();
    return false;
  }

  async function setCurrentAsCover() {
    const st = stack;
    const active = getCurrentItem();
    if (!st || !active || active.id === st.primaryAssetId || busyStack) return;
    const api = getApi();
    busyStack = true;
    render();
    try {
      const lib = api?.library || defaultLibrary;
      const updated = await lib.updateStack(st.id, active.id);
      if (stack?.id === st.id) {
        if (!(updated && applySnapshot(updated, st.activeIndex))) {
          stack.primaryAssetId = updated?.primaryAssetId || active.id;
          syncOuterCover(st.id, stack.primaryAssetId, stack.assets);
        }
        render();
      }
      api?.toast?.('已设为堆叠封面');
    } catch (err) {
      api?.toast?.(err.message || '设置封面失败', 'error');
    } finally {
      busyStack = false;
      render();
    }
  }

  async function removeCurrent() {
    const st = stack;
    const active = getCurrentItem();
    if (!st || !active || busyStack) return;
    const api = getApi();
    busyStack = true;
    render();
    try {
      const lib = api?.library || defaultLibrary;
      await lib.removeAssetFromStack(st.id, active.id);
      invalidateDetail(active.id);
      const remaining = st.assets.filter((a) => a.id !== active.id);
      api?.toast?.('已移出堆叠');
      await refreshOrDissolve(st.id, {
        remaining,
        fallbackItem: remaining[0] || active,
        prevActiveIdx: st.activeIndex,
      });
      onStackChanged({ preserveStack: true });
    } catch (err) {
      api?.toast?.(err.message || '移出堆叠失败', 'error');
    } finally {
      busyStack = false;
      render();
    }
  }

  async function dissolve() {
    const st = stack;
    const api = getApi();
    if (!st || busyStack || !api?.confirm) return;
    const confirmed = await api.confirm({
      title: '解散这个堆叠？',
      message: '所有照片都会保留在时间轴中，仅解除堆叠分组。',
      confirmLabel: '解散堆叠',
    });
    if (!confirmed) return;
    if (stack?.id !== st.id) return;

    busyStack = true;
    render();
    try {
      const lib = api?.library || defaultLibrary;
      await lib.deleteStack(st.id);
      const active = getCurrentItem();
      const outer = getOuterItem();
      if (outer && active) {
        Object.assign(outer, active, { stack: null });
      }
      clear();
      api?.toast?.('已解散堆叠');
      onStackChanged({ preserveStack: true });
    } catch (err) {
      api?.toast?.(err.message || '解散堆叠失败', 'error');
    } finally {
      busyStack = false;
      render();
    }
  }

  setCoverBtn.addEventListener('click', setCurrentAsCover);
  removeBtn.addEventListener('click', removeCurrent);
  dissolveBtn.addEventListener('click', dissolve);

  return {
    el: stackBar,
    getActiveItem() {
      if (stack && Array.isArray(stack.assets) && stack.assets[stack.activeIndex]) {
        return stack.assets[stack.activeIndex];
      }
      return null;
    },
    getStack() {
      return stack;
    },
    hasAsset(assetId) {
      return Boolean(stack && Array.isArray(stack.assets) && stack.assets.some((a) => a.id === assetId));
    },
    loadForOuter,
    render,
    refreshOrDissolve,
    clear,
  };
}
