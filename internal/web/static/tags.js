import { getTags, getTag, queryTagsForAssets } from './api.js';
import { icon } from './icons.js';
import { renderMessage, renderEmpty } from './grid.js';
import { TimelineView } from './timeline.js';

const HEX_COLOR_RE = /^#?([0-9A-Fa-f]{3}|[0-9A-Fa-f]{4}|[0-9A-Fa-f]{6}|[0-9A-Fa-f]{8})$/;

export function normalizeTagColor(raw) {
  const s = String(raw || '').trim();
  if (!s) return '';
  if (!HEX_COLOR_RE.test(s)) return null;
  return s.startsWith('#') ? s : `#${s}`;
}

export function buildTagTree(tags) {
  const list = Array.isArray(tags) ? tags : [];
  const byId = new Map();
  for (const t of list) {
    byId.set(t.id, { tag: t, children: [] });
  }
  const roots = [];
  for (const node of byId.values()) {
    const pid = node.tag.parentId;
    if (pid && byId.has(pid)) {
      byId.get(pid).children.push(node);
    } else {
      roots.push(node);
    }
  }
  const sortNodes = (nodes) => {
    nodes.sort((a, b) => a.tag.name.localeCompare(b.tag.name, 'zh-CN'));
    for (const n of nodes) sortNodes(n.children);
  };
  sortNodes(roots);
  return roots;
}

function makeColorDot(color) {
  const dot = document.createElement('span');
  dot.className = 'tag-color-dot';
  dot.setAttribute('aria-hidden', 'true');
  const norm = normalizeTagColor(color);
  if (norm) {
    dot.style.backgroundColor = norm;
  } else {
    dot.classList.add('is-empty');
  }
  return dot;
}

export class TagsListView {
  #rootEl;
  #toast;
  #confirm;
  #navigate;
  #library;
  #onCountChange;
  #active = false;
  #loaded = false;
  #dirty = false;
  #tags = [];
  #abortCtrl = null;
  #listHost;
  #createForm;
  #createInput;
  #createColor;
  #createError;

  constructor(rootEl, callbacks = {}) {
    this.#rootEl = rootEl;
    this.#toast = callbacks.toast || (() => {});
    this.#confirm = callbacks.confirm || (async () => false);
    this.#navigate = callbacks.navigate || (() => {});
    this.#library = callbacks.library;
    this.#onCountChange = callbacks.onCountChange || (() => {});
    this.#buildDOM();
  }

  #buildDOM() {
    const header = document.createElement('div');
    header.className = 'tags-toolbar';

    const form = document.createElement('form');
    form.className = 'tags-create-form';
    form.noValidate = true;

    const nameField = document.createElement('div');
    nameField.className = 'field tags-create-field';
    const nameLabel = document.createElement('label');
    nameLabel.htmlFor = 'tag-quick-create-input';
    nameLabel.className = 'sr-only';
    nameLabel.textContent = '新建标签（支持斜杠路径，例如 旅游/日本/京都）';
    const nameInput = document.createElement('input');
    nameInput.id = 'tag-quick-create-input';
    nameInput.type = 'text';
    nameInput.placeholder = '输入标签名或路径，例如 旅游/日本/京都';
    nameInput.autocomplete = 'off';
    nameInput.enterkeyhint = 'done';
    nameInput.addEventListener('keydown', (event) => {
      if (event.key === 'Enter') {
        event.preventDefault();
        if (event.isComposing || event.keyCode === 229) return;
        form.requestSubmit();
      }
    });
    nameField.append(nameLabel, nameInput);

    const colorField = document.createElement('div');
    colorField.className = 'field tags-create-color-field';
    const colorLabel = document.createElement('label');
    colorLabel.htmlFor = 'tag-quick-create-color';
    colorLabel.className = 'sr-only';
    colorLabel.textContent = '颜色（可选，Hex）';
    const colorInput = document.createElement('input');
    colorInput.id = 'tag-quick-create-color';
    colorInput.type = 'text';
    colorInput.placeholder = '#4250af';
    colorInput.maxLength = 9;
    colorInput.autocomplete = 'off';
    colorField.append(colorLabel, colorInput);

    const submitBtn = document.createElement('button');
    submitBtn.type = 'submit';
    submitBtn.id = 'tag-quick-create-submit';
    submitBtn.className = 'btn btn-primary btn-sm';
    submitBtn.replaceChildren(icon('plus', 15), document.createTextNode('新建标签'));

    form.append(nameField, colorField, submitBtn);
    form.addEventListener('submit', (event) => this.#handleQuickCreate(event));

    const errorEl = document.createElement('p');
    errorEl.className = 'form-error tags-create-error';
    errorEl.setAttribute('role', 'alert');
    errorEl.hidden = true;

    const listHost = document.createElement('div');
    listHost.className = 'tags-tree-host';

    header.append(form, errorEl);
    this.#rootEl.replaceChildren(header, listHost);

    this.#createForm = form;
    this.#createInput = nameInput;
    this.#createColor = colorInput;
    this.#createError = errorEl;
    this.#listHost = listHost;
  }

  async #handleQuickCreate(event) {
    event.preventDefault();
    this.#createError.hidden = true;
    const raw = this.#createInput.value.trim();
    if (!raw) {
      this.#createError.textContent = '请输入标签名称';
      this.#createError.hidden = false;
      this.#createInput.focus();
      return;
    }

    const rawColor = this.#createColor.value.trim();
    if (rawColor && !HEX_COLOR_RE.test(rawColor)) {
      this.#createError.textContent = '颜色格式无效，请输入如 #4250af 的 Hex 色值';
      this.#createError.hidden = false;
      this.#createColor.focus();
      return;
    }

    const submitBtn = this.#createForm.querySelector('button[type="submit"]');
    if (submitBtn) submitBtn.disabled = true;
    try {
      if (raw.includes('/')) {
        const upserted = await this.#library.upsertTags([raw]);
        if (rawColor && Array.isArray(upserted) && upserted.length > 0) {
          const leaf = upserted[upserted.length - 1];
          await this.#library.updateTag(leaf.id, { color: rawColor });
        }
        this.#toast(`已创建标签路径「${raw}」`);
      } else {
        const payload = { name: raw };
        if (rawColor) payload.color = rawColor;
        await this.#library.createTag(payload);
        this.#toast(`已创建标签「${raw}」`);
      }
      this.#createInput.value = '';
      this.#createColor.value = '';
      this.#load();
    } catch (err) {
      this.#createError.textContent = err.message || '创建标签失败';
      this.#createError.hidden = false;
    } finally {
      if (submitBtn) submitBtn.disabled = false;
    }
  }

  activate() {
    this.#active = true;
    this.#rootEl.hidden = false;
    if (this.#dirty || !this.#loaded) {
      this.#load();
      return;
    }
    this.#onCountChange(this.#tags.length);
  }

  deactivate() {
    this.#active = false;
    this.#rootEl.hidden = true;
  }

  reset() {
    if (this.#abortCtrl) {
      this.#abortCtrl.abort();
      this.#abortCtrl = null;
    }
    this.#active = false;
    this.#loaded = false;
    this.#dirty = false;
    this.#tags = [];
    this.#createInput.value = '';
    this.#createColor.value = '';
    this.#createError.hidden = true;
    this.#rootEl.hidden = true;
    this.#listHost.replaceChildren();
  }

  onLibraryEvent(event) {
    if (event?.type === 'tags:changed') {
      this.#dirty = true;
      if (this.#active) {
        this.#load();
      }
    }
  }

  async #load() {
    if (this.#abortCtrl) this.#abortCtrl.abort();
    const ctrl = new AbortController();
    this.#abortCtrl = ctrl;
    this.#dirty = false;
    this.#listHost.replaceChildren(renderMessage('正在加载标签…'));
    try {
      const tags = await getTags({ signal: ctrl.signal });
      if (ctrl.signal.aborted) return;
      this.#tags = Array.isArray(tags) ? tags : [];
      this.#loaded = true;
      if (this.#active) this.#onCountChange(this.#tags.length);
      this.#renderTree();
    } catch (err) {
      if (ctrl.signal.aborted || err.name === 'AbortError') return;
      this.#listHost.replaceChildren(renderMessage(err.message || '加载标签失败', true));
    }
  }

  #renderTree() {
    if (this.#tags.length === 0) {
      this.#listHost.replaceChildren(renderEmpty('还没有标签，可在上方创建（如 旅游/日本/京都）', 'tag'));
      return;
    }
    const tree = buildTagTree(this.#tags);
    const wrap = document.createElement('div');
    wrap.className = 'tags-tree';
    wrap.setAttribute('aria-label', '标签层级列表');
    for (const node of tree) {
      wrap.appendChild(this.#renderNode(node, 0));
    }
    this.#listHost.replaceChildren(wrap);
  }

  #renderNode(node, depth) {
    const tag = node.tag;
    const rowActions = () => {
      const actions = document.createElement('div');
      actions.className = 'tag-row-actions';

      const editBtn = document.createElement('button');
      editBtn.type = 'button';
      editBtn.className = 'btn btn-ghost btn-sm tag-action-btn';
      editBtn.textContent = '编辑';
      editBtn.setAttribute('aria-label', `编辑标签 ${tag.value}`);
      editBtn.addEventListener('click', (event) => {
        event.stopPropagation();
        event.preventDefault();
        openTagFormDialog({
          mode: 'edit',
          tag,
          appApi: { toast: this.#toast },
          library: this.#library,
        });
      });

      const delBtn = document.createElement('button');
      delBtn.type = 'button';
      delBtn.className = 'btn btn-danger btn-sm tag-action-btn';
      delBtn.textContent = '删除';
      delBtn.setAttribute('aria-label', `删除标签 ${tag.value}`);
      delBtn.addEventListener('click', async (event) => {
        event.stopPropagation();
        event.preventDefault();
        const confirmed = await this.#confirm({
          title: `删除标签「${tag.value}」？`,
          message: node.children.length > 0
            ? '将同时删除其下全部子标签及关联标记，照片原文件不会被删除。'
            : '仅移除该标签及关联标记，照片原文件不会被删除。',
          confirmLabel: '删除标签',
        });
        if (!confirmed) return;
        try {
          await this.#library.deleteTag(tag.id);
          this.#toast(`已删除标签「${tag.value}」`);
        } catch (err) {
          this.#toast(err.message || '删除标签失败', 'error');
        }
      });

      actions.append(editBtn, delBtn);
      return actions;
    };

    const makeLink = () => {
      const link = document.createElement('a');
      link.className = 'tag-node-link';
      link.href = `/tags/${encodeURIComponent(tag.id)}`;
      link.dataset.tagId = tag.id;
      link.dataset.tagValue = tag.value;
      const nameSpan = document.createElement('span');
      nameSpan.className = 'tag-node-name';
      nameSpan.textContent = tag.name;
      const pathSpan = document.createElement('span');
      pathSpan.className = 'tag-node-path';
      pathSpan.textContent = tag.value;
      link.append(makeColorDot(tag.color), nameSpan);
      if (tag.parentId) {
        link.appendChild(pathSpan);
      }
      link.addEventListener('click', (event) => {
        if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
        event.preventDefault();
        event.stopPropagation();
        this.#navigate(`/tags/${encodeURIComponent(tag.id)}`);
      });
      return link;
    };

    if (node.children.length > 0) {
      const details = document.createElement('details');
      details.className = 'tag-tree-branch';
      details.dataset.tagId = tag.id;
      details.open = true;

      const summary = document.createElement('summary');
      summary.className = 'tag-tree-summary';
      summary.style.setProperty('--tag-depth', String(depth));
      summary.append(makeLink(), rowActions());

      const childrenWrap = document.createElement('div');
      childrenWrap.className = 'tag-tree-children';
      for (const child of node.children) {
        childrenWrap.appendChild(this.#renderNode(child, depth + 1));
      }

      details.append(summary, childrenWrap);
      return details;
    }

    const leaf = document.createElement('div');
    leaf.className = 'tag-tree-leaf';
    leaf.dataset.tagId = tag.id;
    leaf.style.setProperty('--tag-depth', String(depth));
    leaf.append(makeLink(), rowActions());
    return leaf;
  }
}

export class TagDetailView {
  #headerEl;
  #timeline;
  #toast;
  #onTitleChange;
  #onTagNotFound;
  #active = false;
  #activeTag = null;
  #abortCtrl = null;

  constructor(timelineRootEl, headerEl, callbacks = {}) {
    this.#headerEl = headerEl;
    this.#toast = callbacks.toast || (() => {});
    this.#onTitleChange = callbacks.onTitleChange || (() => {});
    this.#onTagNotFound = callbacks.onTagNotFound || (() => {});
    this.#timeline = new TimelineView(timelineRootEl, {
      mode: 'tag',
      onOpenAsset: callbacks.onOpenAsset,
      onSelectionChange: callbacks.onSelectionChange,
      onCountChange: callbacks.onCountChange,
    });
  }

  getActiveTag() {
    return this.#activeTag;
  }

  activate({ tagId } = {}) {
    this.#active = true;
    this.#headerEl.hidden = false;
    if (!tagId) {
      this.#onTagNotFound();
      return;
    }
    this.#timeline.setTag(tagId);
    this.#timeline.activate();
    this.#loadTag(tagId);
  }

  deactivate() {
    this.#active = false;
    if (this.#abortCtrl) {
      this.#abortCtrl.abort();
      this.#abortCtrl = null;
    }
    this.#headerEl.hidden = true;
    this.#timeline.deactivate();
  }

  reset() {
    if (this.#abortCtrl) {
      this.#abortCtrl.abort();
      this.#abortCtrl = null;
    }
    this.#active = false;
    this.#activeTag = null;
    this.#headerEl.hidden = true;
    this.#headerEl.replaceChildren();
    this.#timeline.reset();
  }

  onLibraryEvent(event) {
    this.#timeline.onLibraryEvent(event);
    if (event?.type === 'tags:changed' && this.#active && this.#activeTag) {
      if (event.deleted && event.tagId === this.#activeTag.id) {
        this.#onTagNotFound();
        return;
      }
      this.#loadTag(this.#activeTag.id);
    }
  }

  enterSelectMode() {
    this.#timeline.enterSelectMode();
  }

  clearSelection() {
    this.#timeline.clearSelection();
  }

  getSelectedIds() {
    return this.#timeline.getSelectedIds();
  }

  async #loadTag(tagId) {
    if (this.#abortCtrl) this.#abortCtrl.abort();
    const ctrl = new AbortController();
    this.#abortCtrl = ctrl;
    try {
      const tag = await getTag(tagId, { signal: ctrl.signal });
      if (ctrl.signal.aborted || !this.#active) return;
      this.#activeTag = tag;
      this.#onTitleChange(tag.value);
      this.#renderHeader(tag);
    } catch (err) {
      if (ctrl.signal.aborted || err.name === 'AbortError') return;
      if (err.status === 404) {
        this.#onTagNotFound();
        return;
      }
      this.#toast(err.message || '加载标签详情失败', 'error');
    }
  }

  #renderHeader(tag) {
    const row = document.createElement('div');
    row.className = 'tag-detail-meta';
    const pathEl = document.createElement('span');
    pathEl.className = 'tag-detail-path';
    pathEl.textContent = tag.value;
    row.append(makeColorDot(tag.color), pathEl);
    this.#headerEl.replaceChildren(row);
  }
}

export function openTagFormDialog({ mode = 'create', tag = null, appApi, library }) {
  const dlg = document.getElementById('tag-form-dialog');
  const titleEl = document.getElementById('tag-form-title');
  const form = document.getElementById('tag-form');
  const nameInput = document.getElementById('tag-name-input');
  const colorInput = document.getElementById('tag-color-input');
  const clearColorBtn = document.getElementById('tag-color-clear-btn');
  const errorEl = document.getElementById('tag-form-error');
  const submitBtn = document.getElementById('tag-form-submit');
  if (!dlg || !form) return Promise.resolve(null);

  const isEdit = mode === 'edit' && tag;
  titleEl.textContent = isEdit ? '编辑标签' : '新建标签';
  submitBtn.textContent = isEdit ? '保存' : '创建';
  nameInput.value = isEdit ? tag.name : '';
  colorInput.value = isEdit ? (tag.color || '') : '';
  clearColorBtn.hidden = !isEdit;
  errorEl.hidden = true;
  nameInput.placeholder = isEdit ? '不可包含 /' : '标签名或斜杠路径（如 旅游/日本）';

  return new Promise((resolve) => {
    let settled = false;
    const finish = (val) => {
      if (settled) return;
      settled = true;
      form.removeEventListener('submit', onSubmit);
      clearColorBtn.removeEventListener('click', onClearColor);
      dlg.removeEventListener('close', onClose);
      resolve(val);
    };

    const onClearColor = () => {
      colorInput.value = '';
    };

    const onClose = () => {
      finish(null);
    };

    const onSubmit = async (event) => {
      event.preventDefault();
      errorEl.hidden = true;
      const rawName = nameInput.value.trim();
      const rawColor = colorInput.value.trim();

      if (!rawName) {
        errorEl.textContent = '请输入标签名称';
        errorEl.hidden = false;
        nameInput.focus();
        return;
      }
      if (isEdit && rawName.includes('/')) {
        errorEl.textContent = '重命名标签时名称不能包含 /';
        errorEl.hidden = false;
        nameInput.focus();
        return;
      }
      if (rawColor && !HEX_COLOR_RE.test(rawColor)) {
        errorEl.textContent = '颜色格式无效，请输入如 #4250af 的 Hex 色值';
        errorEl.hidden = false;
        colorInput.focus();
        return;
      }

      submitBtn.disabled = true;
      try {
        let saved;
        if (isEdit) {
          const patch = {
            name: rawName,
            color: rawColor === '' ? null : rawColor,
          };
          saved = await library.updateTag(tag.id, patch);
          appApi?.toast?.('已更新标签');
        } else if (rawName.includes('/')) {
          const list = await library.upsertTags([rawName]);
          saved = Array.isArray(list) && list.length > 0 ? list[list.length - 1] : null;
          if (saved && rawColor) {
            saved = await library.updateTag(saved.id, { color: rawColor });
          }
          appApi?.toast?.(`已创建标签路径「${rawName}」`);
        } else {
          const payload = { name: rawName };
          if (rawColor) payload.color = rawColor;
          saved = await library.createTag(payload);
          appApi?.toast?.(`已创建标签「${rawName}」`);
        }
        dlg.close();
        finish(saved);
      } catch (err) {
        errorEl.textContent = err.message || '保存标签失败';
        errorEl.hidden = false;
      } finally {
        submitBtn.disabled = false;
      }
    };

    clearColorBtn.addEventListener('click', onClearColor);
    form.addEventListener('submit', onSubmit);
    dlg.addEventListener('close', onClose);
    dlg.returnValue = '';
    dlg.showModal();
  });
}

export function openTagAssetsDialog(assetIds, appApi, library) {
  const ids = Array.isArray(assetIds) ? assetIds.filter(Boolean) : [];
  const dlg = document.getElementById('tag-assets-dialog');
  const subtitle = document.getElementById('tag-assets-subtitle');
  const quickInput = document.getElementById('quick-tag-name');
  const quickBtn = document.getElementById('quick-tag-create-btn');
  const errorEl = document.getElementById('tag-assets-error');
  const listEl = document.getElementById('tag-assets-list');
  const saveBtn = document.getElementById('tag-assets-save-btn');
  if (!dlg || !listEl || ids.length === 0) return Promise.resolve(false);

  subtitle.textContent = `已选 ${ids.length} 项内容，勾选应用标签，取消勾选移出标签。`;
  quickInput.value = '';
  errorEl.hidden = true;
  saveBtn.disabled = true;
  listEl.replaceChildren(renderMessage('正在加载标签…'));

  let allTags = [];
  const initialState = new Map(); // tagId -> 'all' | 'some' | 'none'
  const checkboxMap = new Map(); // tagId -> HTMLInputElement
  const touched = new Set();

  function renderRows() {
    if (allTags.length === 0) {
      listEl.replaceChildren(renderMessage('暂无标签，可在上方输入新标签名称创建'));
      return;
    }
    const frag = document.createDocumentFragment();
    for (const tag of allTags) {
      const row = document.createElement('label');
      row.className = 'tag-picker-item';

      const cb = document.createElement('input');
      cb.type = 'checkbox';
      cb.value = tag.id;
      const st = initialState.get(tag.id) || 'none';
      cb.checked = st === 'all';
      cb.indeterminate = st === 'some';
      cb.addEventListener('change', () => {
        cb.indeterminate = false;
        touched.add(tag.id);
      });
      checkboxMap.set(tag.id, cb);

      const text = document.createElement('span');
      text.className = 'tag-picker-label';
      text.textContent = tag.value;

      row.append(cb, makeColorDot(tag.color), text);
      frag.appendChild(row);
    }
    listEl.replaceChildren(frag);
  }

  return new Promise((resolve) => {
    let settled = false;
    const ctrl = new AbortController();

    const finish = (changed) => {
      if (settled) return;
      settled = true;
      ctrl.abort();
      quickBtn.removeEventListener('click', onQuickCreate);
      quickInput.removeEventListener('keydown', onQuickKeydown);
      saveBtn.removeEventListener('click', onSave);
      dlg.removeEventListener('close', onClose);
      resolve(changed);
    };

    const onClose = () => finish(false);

    const onQuickKeydown = (event) => {
      if (event.key === 'Enter') {
        event.preventDefault();
        if (event.isComposing || event.keyCode === 229) return;
        onQuickCreate();
      }
    };

    const onQuickCreate = async () => {
      const raw = quickInput.value.trim();
      if (!raw) return;
      errorEl.hidden = true;
      quickBtn.disabled = true;
      try {
        let leaf;
        if (raw.includes('/')) {
          const list = await library.upsertTags([raw]);
          leaf = Array.isArray(list) && list.length > 0 ? list[list.length - 1] : null;
        } else {
          leaf = await library.createTag({ name: raw });
        }
        if (leaf) {
          await library.bulkTagAssets([leaf.id], ids);
          quickInput.value = '';
          appApi?.toast?.(`已创建并添加标签「${leaf.value}」`);
          dlg.close();
          finish(true);
        }
      } catch (err) {
        errorEl.textContent = err.message || '创建标签失败';
        errorEl.hidden = false;
      } finally {
        quickBtn.disabled = false;
      }
    };

    const onSave = async () => {
      const toAdd = [];
      const toRemove = [];
      for (const tid of touched) {
        const cb = checkboxMap.get(tid);
        if (!cb || cb.indeterminate) continue;
        if (cb.checked) {
          toAdd.push(tid);
        } else {
          toRemove.push(tid);
        }
      }
      if (toAdd.length === 0 && toRemove.length === 0) {
        dlg.close();
        finish(false);
        return;
      }
      errorEl.hidden = true;
      saveBtn.disabled = true;
      try {
        if (toAdd.length > 0) {
          await library.bulkTagAssets(toAdd, ids);
        }
        if (toRemove.length > 0) {
          await library.bulkUntagAssets(toRemove, ids);
        }
        appApi?.toast?.('已更新标签');
        dlg.close();
        finish(true);
      } catch (err) {
        errorEl.textContent = err.message || '更新标签失败';
        errorEl.hidden = false;
        saveBtn.disabled = false;
      }
    };

    quickBtn.addEventListener('click', onQuickCreate);
    quickInput.addEventListener('keydown', onQuickKeydown);
    saveBtn.addEventListener('click', onSave);
    dlg.addEventListener('close', onClose);
    dlg.returnValue = '';
    dlg.showModal();

    Promise.all([
      getTags({ signal: ctrl.signal }),
      queryTagsForAssets(ids, { signal: ctrl.signal }).catch(() => []),
    ]).then(([tags, assoc]) => {
      if (ctrl.signal.aborted) return;
      allTags = Array.isArray(tags) ? tags : [];
      const countByTag = new Map();
      if (Array.isArray(assoc)) {
        for (const item of assoc) {
          const n = Array.isArray(item.assetIds) ? item.assetIds.length : 0;
          countByTag.set(item.tagId, n);
        }
      }
      for (const t of allTags) {
        const n = countByTag.get(t.id) || 0;
        if (n >= ids.length) initialState.set(t.id, 'all');
        else if (n > 0) initialState.set(t.id, 'some');
        else initialState.set(t.id, 'none');
      }
      renderRows();
      saveBtn.disabled = false;
    }).catch((err) => {
      if (ctrl.signal.aborted || err.name === 'AbortError') return;
      listEl.replaceChildren(renderMessage(err.message || '加载标签失败', true));
    });
  });
}
