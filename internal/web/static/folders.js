import { getUniqueFolderPaths, getAssetsByFolder } from './api.js';
import { AssetGrid, renderMessage, renderEmpty } from './grid.js';
import { icon } from './icons.js';
import { dtoToTileItem } from './utils.js';

function isExternalFolder(folderPath) {
  return folderPath === 'external' || folderPath.startsWith('external/');
}

function splitFolderParts(folderPath) {
  if (!folderPath || folderPath === '.') {
    return [{ label: '主图库', path: '.' }];
  }
  const segments = folderPath.split('/').filter(Boolean);
  if (segments[0] === 'external' && segments.length >= 2) {
    const extName = segments[1];
    const crumbs = [{ label: `外部 · ${extName}`, path: `external/${extName}` }];
    let acc = `external/${extName}`;
    for (let i = 2; i < segments.length; i++) {
      acc += `/${segments[i]}`;
      crumbs.push({ label: segments[i], path: acc });
    }
    return crumbs;
  }
  const crumbs = [{ label: '主图库', path: '.' }];
  let acc = '';
  for (const seg of segments) {
    acc = acc ? `${acc}/${seg}` : seg;
    crumbs.push({ label: seg, path: acc });
  }
  return crumbs;
}

function formatFolderLabel(folderPath) {
  if (!folderPath || folderPath === '.') return '主图库 / 根目录';
  if (folderPath.startsWith('external/')) {
    const rest = folderPath.slice('external/'.length);
    const slash = rest.indexOf('/');
    if (slash === -1) return `${rest}（根目录）`;
    return rest.slice(slash + 1);
  }
  return folderPath;
}

function groupFolders(paths) {
  const managed = [];
  const externalMap = new Map();
  for (const p of paths) {
    if (p.startsWith('external/')) {
      const rest = p.slice('external/'.length);
      const slash = rest.indexOf('/');
      const libName = slash === -1 ? rest : rest.slice(0, slash);
      if (!externalMap.has(libName)) {
        externalMap.set(libName, []);
      }
      externalMap.get(libName).push(p);
    } else {
      managed.push(p);
    }
  }
  return { managed, externalMap };
}

export class FoldersView {
  #rootEl;
  #onCountChange;
  #active = false;
  #loadedPaths = false;
  #dirty = false;
  #paths = [];
  #selectedPath = '';
  #items = [];
  #pathsAbort = null;
  #itemsAbort = null;
  #scrollTop = 0;
  #els;
  #grid;

  constructor(rootEl, callbacks = {}) {
    this.#rootEl = rootEl;
    this.#onCountChange = callbacks.onCountChange || (() => {});
    this.#buildDOM();
    this.#grid = new AssetGrid(this.#els.gridHost, {
      getFlatItems: () => this.#items,
      onOpenAsset: callbacks.onOpenAsset || (() => {}),
      onSelectionChange: callbacks.onSelectionChange || (() => {}),
      onResize: () => {
        if (this.#items.length > 0) this.#renderGrid();
      },
    });
  }

  #buildDOM() {
    const layout = document.createElement('div');
    layout.className = 'folders-layout';

    const sidebar = document.createElement('aside');
    sidebar.className = 'folders-sidebar';
    sidebar.setAttribute('aria-label', '文件夹目录');

    const sidebarHeader = document.createElement('div');
    sidebarHeader.className = 'folders-sidebar-header';
    const sidebarTitle = document.createElement('h2');
    sidebarTitle.className = 'folders-sidebar-title';
    sidebarTitle.textContent = '目录列表';
    const refreshBtn = document.createElement('button');
    refreshBtn.type = 'button';
    refreshBtn.className = 'icon-btn';
    refreshBtn.setAttribute('aria-label', '刷新文件夹列表');
    refreshBtn.title = '刷新文件夹列表';
    refreshBtn.appendChild(icon('refresh', 16));
    refreshBtn.addEventListener('click', () => this.#loadPaths({ preserveSelection: true }));
    sidebarHeader.append(sidebarTitle, refreshBtn);

    const listHost = document.createElement('div');
    listHost.className = 'folders-list-host';
    sidebar.append(sidebarHeader, listHost);

    const content = document.createElement('div');
    content.className = 'folders-content';

    const topBar = document.createElement('div');
    topBar.className = 'folders-topbar';

    const breadcrumbNav = document.createElement('nav');
    breadcrumbNav.className = 'breadcrumb';
    breadcrumbNav.setAttribute('aria-label', '文件夹路径');
    const breadcrumbList = document.createElement('ol');
    breadcrumbNav.appendChild(breadcrumbList);

    const readonlyBadge = document.createElement('span');
    readonlyBadge.className = 'folder-readonly-badge';
    readonlyBadge.textContent = '外部只读图库 · 不可删除，可归档';
    readonlyBadge.hidden = true;

    topBar.append(breadcrumbNav, readonlyBadge);

    const gridHost = document.createElement('div');
    gridHost.className = 'folders-grid-host';

    content.append(topBar, gridHost);
    layout.append(sidebar, content);
    this.#rootEl.replaceChildren(layout);

    this.#els = {
      listHost,
      breadcrumbNav,
      breadcrumbList,
      readonlyBadge,
      gridHost,
    };
  }

  activate() {
    this.#active = true;
    this.#rootEl.hidden = false;
    this.#grid.setActive(true);
    this.#grid.observeResize();

    if (!this.#loadedPaths || this.#dirty) {
      this.#dirty = false;
      this.#loadPaths({ preserveSelection: true });
    } else {
      window.scrollTo({ top: this.#scrollTop || 0, behavior: 'instant' });
      if (this.#grid.syncWidthOnActivate() > 0 && this.#items.length > 0) {
        this.#renderGrid();
      }
      this.#emitCount();
      this.#grid.emitSelection();
    }
  }

  deactivate() {
    if (this.#active) {
      this.#scrollTop = window.scrollY || document.documentElement.scrollTop || 0;
    }
    this.#active = false;
    this.#abortRequests();
    this.#grid.setActive(false);
    this.#grid.disconnectResize();
    this.#rootEl.hidden = true;
  }

  reset() {
    this.#abortRequests();
    this.#active = false;
    this.#loadedPaths = false;
    this.#dirty = false;
    this.#paths = [];
    this.#selectedPath = '';
    this.#items = [];
    this.#scrollTop = 0;
    this.#grid.clear();
    this.#els.listHost.replaceChildren();
    this.#els.breadcrumbList.replaceChildren();
    this.#els.readonlyBadge.hidden = true;
    this.#els.gridHost.replaceChildren();
    this.#rootEl.hidden = true;
  }

  onLibraryEvent(event) {
    if (!event) return;
    if (event.type === 'library:scanned' || event.type === 'library:uploaded' || event.type === 'assets:restored') {
      if (this.#active) {
        this.#loadPaths({ preserveSelection: true });
      } else {
        this.#dirty = true;
      }
      return;
    }
    if (event.type === 'assets:trashed' || event.type === 'assets:purged') {
      const idSet = new Set(event.ids || []);
      if (idSet.size > 0) {
        this.#items = this.#items.filter((a) => !idSet.has(a.id));
        this.#grid.deleteItems(event.ids);
        if (this.#active) {
          this.#renderGrid();
          this.#emitCount();
        }
      }
      if (this.#active) {
        this.#loadPaths({ preserveSelection: true });
      } else {
        this.#dirty = true;
      }
      return;
    }
    if (event.type === 'assets:patched') {
      const idSet = new Set(event.ids || []);
      const patch = event.patch || {};
      if (Object.prototype.hasOwnProperty.call(patch, 'visibility') && patch.visibility !== 'timeline') {
        this.#items = this.#items.filter((a) => !idSet.has(a.id));
        this.#grid.deleteItems(event.ids);
        if (this.#active) {
          this.#renderGrid();
          this.#emitCount();
        }
        this.#dirty = true;
        return;
      }
      if (Object.prototype.hasOwnProperty.call(patch, 'visibility') && patch.visibility === 'timeline') {
        this.#dirty = true;
      }
      let changed = false;
      const affectsLayout = Object.prototype.hasOwnProperty.call(patch, 'ratio');
      for (const item of this.#items) {
        if (!idSet.has(item.id)) continue;
        Object.assign(item, patch);
        changed = true;
        if (!this.#active && !affectsLayout) {
          this.#grid.patchTile(item);
        }
      }
      if (changed) {
        if (this.#active) {
          this.#renderGrid();
        } else if (affectsLayout) {
          this.#dirty = true;
        }
      }
    }
  }

  enterSelectMode() {
    this.#grid.enterSelectMode();
  }

  clearSelection() {
    this.#grid.clearSelection();
  }

  getSelectedIds() {
    return this.#grid.getSelectedIds();
  }

  hasExternalSelected() {
    const selected = new Set(this.#grid.getSelectedIds());
    if (selected.size === 0) return false;
    return this.#items.some((item) => selected.has(item.id) && Boolean(item.externalLibrary));
  }

  #abortRequests() {
    if (this.#pathsAbort) {
      this.#pathsAbort.abort();
      this.#pathsAbort = null;
    }
    if (this.#itemsAbort) {
      this.#itemsAbort.abort();
      this.#itemsAbort = null;
    }
  }

  #emitCount() {
    if (this.#active) {
      this.#onCountChange(this.#items.length);
    }
  }

  async #loadPaths({ preserveSelection = false } = {}) {
    if (this.#pathsAbort) this.#pathsAbort.abort();
    const ctrl = new AbortController();
    this.#pathsAbort = ctrl;

    if (!this.#loadedPaths) {
      this.#els.listHost.replaceChildren(renderMessage('正在加载目录…'));
    }

    try {
      const list = await getUniqueFolderPaths({ signal: ctrl.signal });
      if (ctrl.signal.aborted) return;

      this.#loadedPaths = true;
      this.#paths = Array.isArray(list) ? list : [];

      if (this.#paths.length === 0) {
        this.#selectedPath = '';
        this.#items = [];
        this.#grid.clearSelection();
        this.#els.listHost.replaceChildren(renderEmpty('暂无文件夹', 'folder'));
        this.#els.breadcrumbList.replaceChildren();
        this.#els.readonlyBadge.hidden = true;
        this.#els.gridHost.replaceChildren(renderEmpty('当前图库没有可浏览的文件夹', 'folder'));
        this.#emitCount();
        return;
      }

      if (!preserveSelection || !this.#paths.includes(this.#selectedPath)) {
        this.#selectedPath = this.#paths[0];
      }
      this.#renderFolderTree();
      this.#loadFolderAssets(this.#selectedPath);
    } catch (err) {
      if (err.name === 'AbortError' || ctrl.signal.aborted) return;
      this.#els.listHost.replaceChildren(renderMessage(`加载目录失败：${err.message || '网络错误'}`, true));
    }
  }

  #renderFolderTree() {
    const { managed, externalMap } = groupFolders(this.#paths);
    const frag = document.createDocumentFragment();

    if (managed.length > 0) {
      frag.appendChild(this.#buildGroup('主图库', managed));
    }
    for (const [libName, libPaths] of externalMap.entries()) {
      frag.appendChild(this.#buildGroup(`外部 · ${libName}`, libPaths, true));
    }

    this.#els.listHost.replaceChildren(frag);
  }

  #buildGroup(titleText, paths, isExternal = false) {
    const group = document.createElement('section');
    group.className = 'folders-group';

    const heading = document.createElement('h3');
    heading.className = 'folders-group-title';
    heading.textContent = titleText;
    if (isExternal) {
      const tag = document.createElement('span');
      tag.className = 'folders-group-tag';
      tag.textContent = '只读';
      heading.appendChild(tag);
    }
    group.appendChild(heading);

    const ul = document.createElement('ul');
    ul.className = 'folders-list';
    for (const p of paths) {
      const li = document.createElement('li');
      const btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'folder-item-btn';
      btn.dataset.folderPath = p;
      btn.title = p;
      if (p === this.#selectedPath) {
        btn.setAttribute('aria-current', 'page');
      }
      btn.append(icon('folder', 15));
      const label = document.createElement('span');
      label.className = 'folder-item-label';
      label.textContent = formatFolderLabel(p);
      btn.appendChild(label);
      btn.addEventListener('click', () => {
        if (this.#selectedPath === p) return;
        this.#selectedPath = p;
        this.#grid.clearSelection();
        this.#renderFolderTree();
        this.#loadFolderAssets(p);
      });
      li.appendChild(btn);
      ul.appendChild(li);
    }
    group.appendChild(ul);
    return group;
  }

  #renderBreadcrumbs(folderPath) {
    const crumbs = splitFolderParts(folderPath);
    const frag = document.createDocumentFragment();
    crumbs.forEach((crumb, idx) => {
      const li = document.createElement('li');
      const isLast = idx === crumbs.length - 1;
      const a = document.createElement('a');
      a.href = '#';
      a.textContent = crumb.label;
      if (isLast) {
        a.setAttribute('aria-current', 'page');
      }
      a.addEventListener('click', (event) => {
        event.preventDefault();
        if (isLast || !this.#paths.includes(crumb.path)) return;
        this.#selectedPath = crumb.path;
        this.#grid.clearSelection();
        this.#renderFolderTree();
        this.#loadFolderAssets(crumb.path);
      });
      li.appendChild(a);
      frag.appendChild(li);
    });
    this.#els.breadcrumbList.replaceChildren(frag);
    this.#els.readonlyBadge.hidden = !isExternalFolder(folderPath);
  }

  async #loadFolderAssets(folderPath) {
    if (this.#itemsAbort) this.#itemsAbort.abort();
    const ctrl = new AbortController();
    this.#itemsAbort = ctrl;

    this.#renderBreadcrumbs(folderPath);
    this.#els.gridHost.replaceChildren(renderMessage('正在加载照片…'));

    try {
      const raw = await getAssetsByFolder(folderPath, { signal: ctrl.signal });
      if (ctrl.signal.aborted) return;

      const list = Array.isArray(raw) ? raw : [];
      this.#items = list.map(dtoToTileItem);
      this.#renderGrid();
      this.#emitCount();
    } catch (err) {
      if (err.name === 'AbortError' || ctrl.signal.aborted) return;
      this.#els.gridHost.replaceChildren(renderMessage(`加载失败：${err.message || '网络错误'}`, true));
    }
  }

  #renderGrid() {
    if (this.#items.length === 0) {
      this.#grid.clearTiles();
      this.#els.gridHost.replaceChildren(renderEmpty('该文件夹下暂无可显示的照片', 'folder'));
      return;
    }
    const width = this.#grid.contentWidth();
    this.#grid.setLastWidth(width);
    this.#grid.renderGroups(this.#els.gridHost, this.#items, width, { resetTiles: true });
  }
}
