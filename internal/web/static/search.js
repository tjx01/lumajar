import { searchMetadata, getSearchSuggestions, getTags } from './api.js';
import { AssetGrid, renderMessage, renderEmpty } from './grid.js';
import {
  dtoToTileItem,
  normalizeTagIds,
  readSearchParamsFromURL,
  buildSearchURL,
} from './utils.js';

function parseLocalDateBoundary(dateStr, endOfDay) {
  const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec((dateStr || '').trim());
  if (!m) return '';
  const y = Number(m[1]);
  const mo = Number(m[2]) - 1;
  const d = Number(m[3]);
  const dt = endOfDay
    ? new Date(y, mo, d, 23, 59, 59, 999)
    : new Date(y, mo, d, 0, 0, 0, 0);
  if (Number.isNaN(dt.getTime())) return '';
  return dt.toISOString();
}

export function filtersEqual(a, b) {
  const ta = normalizeTagIds(a?.tagIds);
  const tb = normalizeTagIds(b?.tagIds);
  return (a?.q || '').trim() === (b?.q || '').trim()
    && (a?.desc || '').trim() === (b?.desc || '').trim()
    && (a?.after || '').trim() === (b?.after || '').trim()
    && (a?.before || '').trim() === (b?.before || '').trim()
    && (a?.type || '') === (b?.type || '')
    && Boolean(a?.fav) === Boolean(b?.fav)
    && (a?.make || '') === (b?.make || '')
    && (a?.model || '') === (b?.model || '')
    && (a?.country || '') === (b?.country || '')
    && (a?.state || '') === (b?.state || '')
    && (a?.city || '') === (b?.city || '')
    && ta.length === tb.length
    && ta.every((v, i) => v === tb[i]);
}

export class SearchView {
  #rootEl;
  #onCountChange;
  #onFiltersSync;
  #onPanelToggle;
  #active = false;
  #loaded = false;
  #loading = false;
  #dirty = false;
  #panelOpen = false;
  #scrollTop = 0;
  #filters = {
    q: '',
    desc: '',
    after: '',
    before: '',
    type: '',
    fav: false,
    make: '',
    model: '',
    country: '',
    state: '',
    city: '',
    tagIds: [],
  };
  #availableTags = [];
  #tagCheckboxes = new Map();
  #items = [];
  #nextPage = null;
  #abortCtrl = null;
  #suggestAbortCtrl = null;
  #modelSuggestAbortCtrl = null;
  #geoSuggestAbortCtrl = null;
  #tagSuggestAbortCtrl = null;
  #suggestionsLoaded = false;
  #tagsLoaded = false;
  #tagsDirty = true;
  #grid;

  constructor(rootEl, callbacks = {}) {
    this.#rootEl = rootEl;
    this.#onCountChange = callbacks.onCountChange || (() => {});
    this.#onFiltersSync = callbacks.onFiltersSync || (() => {});
    this.#onPanelToggle = callbacks.onPanelToggle || (() => {});

    this.#buildDOM();
    this.#grid = new AssetGrid(this.resultsEl, {
      onOpenAsset: callbacks.onOpenAsset,
      onSelectionChange: callbacks.onSelectionChange,
      getFlatItems: () => this.getFlatAssetList(),
      onResize: (nextWidth) => {
        if (this.#loaded) this.#renderResults(nextWidth);
      },
    });
  }

  getFilters() {
    return { ...this.#filters };
  }

  #buildDOM() {
    this.filterPanel = document.createElement('section');
    this.filterPanel.id = 'search-filter-panel';
    this.filterPanel.className = 'search-filter-panel';
    this.filterPanel.setAttribute('aria-label', '搜索筛选条件');
    this.filterPanel.hidden = true;

    const searchLandmark = document.createElement('search');
    const form = document.createElement('form');
    form.id = 'search-filter-form';
    form.className = 'search-filter-form';
    form.noValidate = true;

    const grid = document.createElement('div');
    grid.className = 'search-filter-grid';

    // 1. Filename keyword
    const qField = document.createElement('div');
    qField.className = 'field';
    const qLabel = document.createElement('label');
    qLabel.htmlFor = 'search-filter-filename';
    qLabel.textContent = '文件名';
    this.qInput = document.createElement('input');
    this.qInput.id = 'search-filter-filename';
    this.qInput.name = 'q';
    this.qInput.type = 'search';
    this.qInput.placeholder = '输入文件名关键词';
    this.qInput.autocomplete = 'off';
    this.qInput.setAttribute('autocorrect', 'off');
    this.qInput.setAttribute('autocapitalize', 'none');
    this.qInput.spellcheck = false;
    this.qInput.addEventListener('keydown', (event) => {
      if (event.key === 'Enter') {
        event.preventDefault();
        if (event.isComposing || event.keyCode === 229) return;
        form.requestSubmit();
      }
    });
    qField.append(qLabel, this.qInput);

    // 1b. Description keyword
    const descField = document.createElement('div');
    descField.className = 'field';
    const descLabel = document.createElement('label');
    descLabel.htmlFor = 'search-filter-description';
    descLabel.textContent = '描述';
    this.descInput = document.createElement('input');
    this.descInput.id = 'search-filter-description';
    this.descInput.name = 'desc';
    this.descInput.type = 'search';
    this.descInput.placeholder = '输入描述关键词';
    this.descInput.autocomplete = 'off';
    this.descInput.addEventListener('keydown', (event) => {
      if (event.key === 'Enter') {
        event.preventDefault();
        if (event.isComposing || event.keyCode === 229) return;
        form.requestSubmit();
      }
    });
    descField.append(descLabel, this.descInput);

    // 2. Date range
    const afterField = document.createElement('div');
    afterField.className = 'field';
    const afterLabel = document.createElement('label');
    afterLabel.htmlFor = 'search-filter-after';
    afterLabel.textContent = '开始日期';
    this.afterInput = document.createElement('input');
    this.afterInput.id = 'search-filter-after';
    this.afterInput.name = 'after';
    this.afterInput.type = 'date';
    afterField.append(afterLabel, this.afterInput);

    const beforeField = document.createElement('div');
    beforeField.className = 'field';
    const beforeLabel = document.createElement('label');
    beforeLabel.htmlFor = 'search-filter-before';
    beforeLabel.textContent = '结束日期';
    this.beforeInput = document.createElement('input');
    this.beforeInput.id = 'search-filter-before';
    this.beforeInput.name = 'before';
    this.beforeInput.type = 'date';
    beforeField.append(beforeLabel, this.beforeInput);

    // 3. Media type
    const typeField = document.createElement('div');
    typeField.className = 'field';
    const typeLabel = document.createElement('label');
    typeLabel.htmlFor = 'search-filter-type';
    typeLabel.textContent = '媒体类型';
    this.typeSelect = document.createElement('select');
    this.typeSelect.id = 'search-filter-type';
    this.typeSelect.name = 'type';
    this.typeSelect.className = 'field-select';
    for (const [val, label] of [['', '全部'], ['IMAGE', '照片'], ['VIDEO', '视频']]) {
      const opt = document.createElement('option');
      opt.value = val;
      opt.textContent = label;
      this.typeSelect.appendChild(opt);
    }
    typeField.append(typeLabel, this.typeSelect);

    // 4. Camera make & model
    const makeField = document.createElement('div');
    makeField.className = 'field';
    const makeLabel = document.createElement('label');
    makeLabel.htmlFor = 'search-filter-make';
    makeLabel.textContent = '相机品牌';
    this.makeSelect = document.createElement('select');
    this.makeSelect.id = 'search-filter-make';
    this.makeSelect.name = 'make';
    this.makeSelect.className = 'field-select';
    this.#setSelectOptions(this.makeSelect, [], '全部品牌', '');
    this.makeSelect.addEventListener('change', () => {
      this.#loadModelSuggestions(this.makeSelect.value, '');
    });
    makeField.append(makeLabel, this.makeSelect);

    const modelField = document.createElement('div');
    modelField.className = 'field';
    const modelLabel = document.createElement('label');
    modelLabel.htmlFor = 'search-filter-model';
    modelLabel.textContent = '相机机型';
    this.modelSelect = document.createElement('select');
    this.modelSelect.id = 'search-filter-model';
    this.modelSelect.name = 'model';
    this.modelSelect.className = 'field-select';
    this.#setSelectOptions(this.modelSelect, [], '全部机型', '');
    modelField.append(modelLabel, this.modelSelect);

    // 4a. Geo filters (country / state / city)
    const countryField = document.createElement('div');
    countryField.className = 'field';
    const countryLabel = document.createElement('label');
    countryLabel.htmlFor = 'search-filter-country';
    countryLabel.textContent = '国家/地区';
    this.countrySelect = document.createElement('select');
    this.countrySelect.id = 'search-filter-country';
    this.countrySelect.name = 'country';
    this.countrySelect.className = 'field-select';
    this.#setSelectOptions(this.countrySelect, [], '全部国家', '');
    this.countrySelect.addEventListener('change', () => {
      this.#loadGeoSuggestions(this.countrySelect.value, '', '', '');
    });
    countryField.append(countryLabel, this.countrySelect);

    const stateField = document.createElement('div');
    stateField.className = 'field';
    const stateLabel = document.createElement('label');
    stateLabel.htmlFor = 'search-filter-state';
    stateLabel.textContent = '省/州';
    this.stateSelect = document.createElement('select');
    this.stateSelect.id = 'search-filter-state';
    this.stateSelect.name = 'state';
    this.stateSelect.className = 'field-select';
    this.#setSelectOptions(this.stateSelect, [], '全部省/州', '');
    this.stateSelect.addEventListener('change', () => {
      this.#loadGeoSuggestions(this.countrySelect.value, this.stateSelect.value, this.stateSelect.value, '');
    });
    stateField.append(stateLabel, this.stateSelect);

    const cityField = document.createElement('div');
    cityField.className = 'field';
    const cityLabel = document.createElement('label');
    cityLabel.htmlFor = 'search-filter-city';
    cityLabel.textContent = '城市';
    this.citySelect = document.createElement('select');
    this.citySelect.id = 'search-filter-city';
    this.citySelect.name = 'city';
    this.citySelect.className = 'field-select';
    this.#setSelectOptions(this.citySelect, [], '全部城市', '');
    cityField.append(cityLabel, this.citySelect);

    grid.append(qField, descField, afterField, beforeField, typeField, makeField, modelField, countryField, stateField, cityField);

    // 4b. Tag checkboxes filter
    this.tagFieldset = document.createElement('fieldset');
    this.tagFieldset.className = 'search-tag-fieldset';
    this.tagFieldset.hidden = true;
    const tagLegend = document.createElement('legend');
    tagLegend.textContent = '标签筛选（匹配全部所选）';
    this.tagChipsHost = document.createElement('div');
    this.tagChipsHost.className = 'search-tag-chips';
    this.tagFieldset.append(tagLegend, this.tagChipsHost);

    const footerRow = document.createElement('div');
    footerRow.className = 'search-filter-footer';

    // 5. Favorite only toggle
    const favRow = document.createElement('label');
    favRow.className = 'dialog-checkbox-row search-fav-toggle';
    this.favCheckbox = document.createElement('input');
    this.favCheckbox.id = 'search-filter-fav';
    this.favCheckbox.name = 'fav';
    this.favCheckbox.type = 'checkbox';
    const favText = document.createElement('span');
    favText.textContent = '仅看收藏';
    favRow.append(this.favCheckbox, favText);

    const actions = document.createElement('div');
    actions.className = 'search-filter-actions';
    const resetBtn = document.createElement('button');
    resetBtn.type = 'button';
    resetBtn.id = 'search-filter-reset-btn';
    resetBtn.className = 'btn btn-ghost btn-sm';
    resetBtn.textContent = '重置';
    resetBtn.addEventListener('click', () => {
      this.applyFilters({ q: '', desc: '', after: '', before: '', type: '', fav: false, make: '', model: '', country: '', state: '', city: '', tagIds: [] }, { updateURL: true, run: true });
    });

    const submitBtn = document.createElement('button');
    submitBtn.type = 'submit';
    submitBtn.id = 'search-filter-submit-btn';
    submitBtn.className = 'btn btn-primary btn-sm';
    submitBtn.textContent = '搜索';

    actions.append(resetBtn, submitBtn);
    footerRow.append(favRow, actions);

    form.append(grid, this.tagFieldset, footerRow);
    form.addEventListener('submit', (event) => {
      event.preventDefault();
      this.applyFilters(this.#readFormFilters(), { updateURL: true, run: true });
    });
    searchLandmark.appendChild(form);
    this.filterPanel.appendChild(searchLandmark);

    this.resultsSummary = document.createElement('p');
    this.resultsSummary.id = 'search-results-summary';
    this.resultsSummary.className = 'search-results-summary';
    this.resultsSummary.setAttribute('aria-live', 'polite');
    this.resultsSummary.hidden = true;

    this.resultsEl = document.createElement('div');
    this.resultsEl.id = 'search-results-grid';
    this.resultsEl.className = 'timeline-root';

    this.loadMoreWrap = document.createElement('div');
    this.loadMoreWrap.className = 'search-load-more';
    this.loadMoreWrap.hidden = true;
    this.loadMoreBtn = document.createElement('button');
    this.loadMoreBtn.type = 'button';
    this.loadMoreBtn.id = 'search-load-more-btn';
    this.loadMoreBtn.className = 'btn btn-ghost';
    this.loadMoreBtn.textContent = '加载更多';
    this.loadMoreBtn.addEventListener('click', () => this.#loadMore());
    this.loadMoreWrap.appendChild(this.loadMoreBtn);

    this.#rootEl.replaceChildren(this.filterPanel, this.resultsSummary, this.resultsEl, this.loadMoreWrap);
  }

  #setSelectOptions(selectEl, values, placeholder, selectedValue) {
    const frag = document.createDocumentFragment();
    const allOpt = document.createElement('option');
    allOpt.value = '';
    allOpt.textContent = placeholder;
    frag.appendChild(allOpt);
    const list = Array.isArray(values) ? values : [];
    const seen = new Set();
    for (const v of list) {
      if (!v || seen.has(v)) continue;
      seen.add(v);
      const opt = document.createElement('option');
      opt.value = v;
      opt.textContent = v;
      frag.appendChild(opt);
    }
    if (selectedValue && !seen.has(selectedValue)) {
      const keep = document.createElement('option');
      keep.value = selectedValue;
      keep.textContent = selectedValue;
      frag.appendChild(keep);
    }
    selectEl.replaceChildren(frag);
    selectEl.value = selectedValue || '';
  }

  async #loadSuggestions() {
    if (this.#suggestAbortCtrl) {
      this.#suggestAbortCtrl.abort();
    }
    const ctrl = new AbortController();
    this.#suggestAbortCtrl = ctrl;
    try {
      const [makes, countries] = await Promise.all([
        getSearchSuggestions('camera-make', { signal: ctrl.signal }),
        getSearchSuggestions('country', { signal: ctrl.signal }).catch(() => []),
      ]);
      if (ctrl.signal.aborted) return;
      this.#setSelectOptions(this.makeSelect, makes, '全部品牌', this.#filters.make);
      this.#setSelectOptions(this.countrySelect, countries, '全部国家', this.#filters.country);
      this.#suggestionsLoaded = true;
      await Promise.all([
        this.#loadModelSuggestions(this.makeSelect.value || this.#filters.make, this.#filters.model),
        this.#loadGeoSuggestions(
          this.countrySelect.value || this.#filters.country,
          this.#filters.state,
          this.#filters.state,
          this.#filters.city,
        ),
      ]);
    } catch {
      // Keep dropdowns usable with "全部" option if suggestion request fails.
    }
  }

  async #loadTagSuggestions() {
    if (this.#tagSuggestAbortCtrl) {
      this.#tagSuggestAbortCtrl.abort();
    }
    const ctrl = new AbortController();
    this.#tagSuggestAbortCtrl = ctrl;
    try {
      const tags = await getTags({ signal: ctrl.signal });
      if (ctrl.signal.aborted) return;
      this.#availableTags = Array.isArray(tags) ? tags : [];
      this.#tagsLoaded = true;
      this.#tagsDirty = false;
      this.#renderTagFilterOptions();
    } catch {
      // Keep existing tag chips if tag suggestion request fails.
    } finally {
      if (this.#tagSuggestAbortCtrl === ctrl) {
        this.#tagSuggestAbortCtrl = null;
      }
    }
  }

  #ensurePanelSuggestions() {
    if (!this.#active || !this.#panelOpen) return;
    if (!this.#suggestionsLoaded) {
      this.#loadSuggestions();
    }
    if (!this.#tagsLoaded || this.#tagsDirty) {
      this.#loadTagSuggestions();
    }
  }

  async #loadGeoSuggestions(country, stateForCities, selectedState, selectedCity) {
    if (this.#geoSuggestAbortCtrl) {
      this.#geoSuggestAbortCtrl.abort();
    }
    const ctrl = new AbortController();
    this.#geoSuggestAbortCtrl = ctrl;
    try {
      const [states, cities] = await Promise.all([
        getSearchSuggestions('state', { country: country || undefined, signal: ctrl.signal }),
        getSearchSuggestions('city', { country: country || undefined, state: stateForCities || undefined, signal: ctrl.signal }),
      ]);
      if (ctrl.signal.aborted) return;
      this.#setSelectOptions(this.stateSelect, states, '全部省/州', selectedState);
      this.#setSelectOptions(this.citySelect, cities, '全部城市', selectedCity);
    } catch {
      if (ctrl.signal.aborted) return;
      this.#setSelectOptions(this.stateSelect, [], '全部省/州', selectedState);
      this.#setSelectOptions(this.citySelect, [], '全部城市', selectedCity);
    } finally {
      if (this.#geoSuggestAbortCtrl === ctrl) {
        this.#geoSuggestAbortCtrl = null;
      }
    }
  }

  #renderTagFilterOptions() {
    this.#tagCheckboxes.clear();
    if (this.#availableTags.length === 0) {
      this.tagFieldset.hidden = true;
      this.tagChipsHost.replaceChildren();
      return;
    }
    const selected = new Set(normalizeTagIds(this.#filters.tagIds));
    const frag = document.createDocumentFragment();
    for (const tag of this.#availableTags) {
      const label = document.createElement('label');
      label.className = 'search-tag-chip';
      const cb = document.createElement('input');
      cb.type = 'checkbox';
      cb.value = tag.id;
      cb.checked = selected.has(tag.id);
      this.#tagCheckboxes.set(tag.id, cb);
      const span = document.createElement('span');
      span.textContent = tag.value;
      label.append(cb, span);
      frag.appendChild(label);
    }
    this.tagChipsHost.replaceChildren(frag);
    this.tagFieldset.hidden = false;
  }

  async #loadModelSuggestions(make, selectedModel) {
    if (this.#modelSuggestAbortCtrl) {
      this.#modelSuggestAbortCtrl.abort();
    }
    const ctrl = new AbortController();
    this.#modelSuggestAbortCtrl = ctrl;
    try {
      const models = await getSearchSuggestions('camera-model', {
        make: make || undefined,
        signal: ctrl.signal,
      });
      if (ctrl.signal.aborted) return;
      this.#setSelectOptions(this.modelSelect, models, '全部机型', selectedModel);
    } catch {
      if (ctrl.signal.aborted) return;
      this.#setSelectOptions(this.modelSelect, [], '全部机型', selectedModel);
    } finally {
      if (this.#modelSuggestAbortCtrl === ctrl) {
        this.#modelSuggestAbortCtrl = null;
      }
    }
  }

  #readFormFilters() {
    const tagIds = [];
    for (const [id, cb] of this.#tagCheckboxes.entries()) {
      if (cb.checked) tagIds.push(id);
    }
    return {
      q: this.qInput.value.trim(),
      desc: this.descInput.value.trim(),
      after: this.afterInput.value.trim(),
      before: this.beforeInput.value.trim(),
      type: this.typeSelect.value,
      fav: this.favCheckbox.checked,
      make: this.makeSelect.value,
      model: this.modelSelect.value,
      country: this.countrySelect.value,
      state: this.stateSelect.value,
      city: this.citySelect.value,
      tagIds: this.#tagCheckboxes.size > 0 ? normalizeTagIds(tagIds) : normalizeTagIds(this.#filters.tagIds),
    };
  }

  #writeFormFilters(f) {
    this.qInput.value = f.q || '';
    this.descInput.value = f.desc || '';
    this.afterInput.value = f.after || '';
    this.beforeInput.value = f.before || '';
    this.typeSelect.value = f.type || '';
    this.favCheckbox.checked = Boolean(f.fav);
    this.makeSelect.value = f.make || '';
    this.modelSelect.value = f.model || '';
    this.#ensureOptionAndSet(this.countrySelect, f.country || '');
    this.#ensureOptionAndSet(this.stateSelect, f.state || '');
    this.#ensureOptionAndSet(this.citySelect, f.city || '');
    const selected = new Set(normalizeTagIds(f.tagIds));
    for (const [id, cb] of this.#tagCheckboxes.entries()) {
      cb.checked = selected.has(id);
    }
  }

  #ensureOptionAndSet(selectEl, value) {
    if (value && !Array.from(selectEl.options).some((opt) => opt.value === value)) {
      const opt = document.createElement('option');
      opt.value = value;
      opt.textContent = value;
      selectEl.appendChild(opt);
    }
    selectEl.value = value || '';
  }

  setPanelOpen(open) {
    this.#panelOpen = Boolean(open);
    this.filterPanel.hidden = !this.#panelOpen;
    this.#onPanelToggle(this.#panelOpen);
    this.#ensurePanelSuggestions();
  }

  togglePanel() {
    this.setPanelOpen(!this.#panelOpen);
  }

  applyFilters(nextFilters, { updateURL = false, run = true } = {}) {
    const normalized = {
      q: (nextFilters.q || '').trim(),
      desc: (nextFilters.desc || '').trim(),
      after: (nextFilters.after || '').trim(),
      before: (nextFilters.before || '').trim(),
      type: nextFilters.type || '',
      fav: Boolean(nextFilters.fav),
      make: nextFilters.make || '',
      model: nextFilters.model || '',
      country: nextFilters.country || '',
      state: nextFilters.state || '',
      city: nextFilters.city || '',
      tagIds: normalizeTagIds(nextFilters.tagIds),
    };
    const changed = !this.#loaded || !filtersEqual(this.#filters, normalized);
    this.#filters = normalized;
    this.#writeFormFilters(this.#filters);
    this.#onFiltersSync(this.#filters);
    if (updateURL) {
      const target = buildSearchURL(this.#filters);
      const cur = window.location.pathname + window.location.search;
      if (cur !== target) {
        window.history.replaceState(null, '', target);
      }
    }
    if (run) {
      this.#load();
    } else if (changed) {
      this.#dirty = true;
    }
  }

  #hasActiveFilters() {
    const f = this.#filters;
    return Boolean(f.q || f.desc || f.after || f.before || f.type || f.fav || f.make || f.model || f.country || f.state || f.city || (f.tagIds && f.tagIds.length > 0));
  }

  activate(params = {}) {
    const wasActive = this.#active;
    this.#active = true;
    this.#grid.setActive(true);
    this.#rootEl.hidden = false;

    if (params.openPanel !== undefined) {
      this.setPanelOpen(params.openPanel);
    } else {
      this.filterPanel.hidden = !this.#panelOpen;
      this.#onPanelToggle(this.#panelOpen);
    }

    if (params.filters && (!this.#loaded || !filtersEqual(params.filters, this.#filters))) {
      this.applyFilters(params.filters, { updateURL: false, run: false });
    } else {
      this.#onFiltersSync(this.#filters);
    }

    this.#ensurePanelSuggestions();

    if (this.#dirty || (!this.#loaded && !this.#loading)) {
      this.#load();
      return;
    }

    if (this.#loaded) {
      const nextWidth = this.#grid.syncWidthOnActivate();
      if (nextWidth) {
        this.#renderResults(nextWidth);
      }
    }

    this.#emitCount();
    this.#grid.emitSelection();
    if (!wasActive) {
      window.scrollTo({ top: this.#scrollTop, behavior: 'instant' });
    }
  }

  deactivate() {
    if (!this.#active) {
      this.#rootEl.hidden = true;
      return;
    }
    this.#scrollTop = window.scrollY || document.documentElement.scrollTop || 0;
    this.#grid.clearSelection();
    this.#active = false;
    this.#grid.setActive(false);
    this.#rootEl.hidden = true;
  }

  reset() {
    this.#clearData();
    if (this.#suggestAbortCtrl) {
      this.#suggestAbortCtrl.abort();
      this.#suggestAbortCtrl = null;
    }
    if (this.#modelSuggestAbortCtrl) {
      this.#modelSuggestAbortCtrl.abort();
      this.#modelSuggestAbortCtrl = null;
    }
    if (this.#geoSuggestAbortCtrl) {
      this.#geoSuggestAbortCtrl.abort();
      this.#geoSuggestAbortCtrl = null;
    }
    if (this.#tagSuggestAbortCtrl) {
      this.#tagSuggestAbortCtrl.abort();
      this.#tagSuggestAbortCtrl = null;
    }
    this.#active = false;
    this.#grid.setActive(false);
    this.#loaded = false;
    this.#loading = false;
    this.#dirty = false;
    this.#panelOpen = false;
    this.#suggestionsLoaded = false;
    this.#tagsLoaded = false;
    this.#tagsDirty = true;
    this.#scrollTop = 0;
    this.#filters = {
      q: '',
      desc: '',
      after: '',
      before: '',
      type: '',
      fav: false,
      make: '',
      model: '',
      country: '',
      state: '',
      city: '',
      tagIds: [],
    };
    this.#availableTags = [];
    this.#renderTagFilterOptions();
    this.#setSelectOptions(this.makeSelect, [], '全部品牌', '');
    this.#setSelectOptions(this.modelSelect, [], '全部机型', '');
    this.#setSelectOptions(this.countrySelect, [], '全部国家', '');
    this.#setSelectOptions(this.stateSelect, [], '全部省/州', '');
    this.#setSelectOptions(this.citySelect, [], '全部城市', '');
    this.#writeFormFilters(this.#filters);
    this.filterPanel.hidden = true;
    this.#onPanelToggle(false);
    this.#onFiltersSync(this.#filters);
    this.#rootEl.hidden = true;
    this.resultsSummary.hidden = true;
    this.loadMoreWrap.hidden = true;
    this.resultsEl.replaceChildren();
  }

  onLibraryEvent(event) {
    if (!event) return;
    switch (event.type) {
      case 'assets:patched': {
        const { ids, patch } = event;
        if (!Array.isArray(ids) || !ids.length || !patch) return;
        const hasDate = Object.prototype.hasOwnProperty.call(patch, 'dateTimeOriginal')
          || Object.prototype.hasOwnProperty.call(patch, 'fileCreatedAt');
        if (hasDate) {
          this.#invalidate(false);
          return;
        }
        if (Object.prototype.hasOwnProperty.call(patch, 'visibility') && patch.visibility === 'locked') {
          this.#removeAssets(ids);
          return;
        }
        if (this.#filters.desc && Object.prototype.hasOwnProperty.call(patch, 'description')) {
          this.#invalidate(false);
          return;
        }
        if (this.#filters.fav && Object.prototype.hasOwnProperty.call(patch, 'isFavorite')) {
          if (patch.isFavorite) {
            const hasNewMatch = ids.some((id) => {
              const existing = this.#items.find((item) => item.id === id);
              return !existing || !existing.isFavorite;
            });
            if (this.#loading || hasNewMatch) {
              this.#invalidate(false);
            }
            return;
          }
          const matched = this.#patchAssets(ids, patch);
          this.#markDirtyIfPartial(matched, ids.length);
          return;
        }
        this.#patchAssets(ids, patch);
        return;
      }
      case 'assets:trashed':
        this.#removeAssets(event.ids || []);
        return;
      case 'assets:purged':
        if (event.all) {
          this.#invalidate(false);
          return;
        }
        this.#removeAssets(event.ids || []);
        return;
      case 'assets:restored':
      case 'stack:changed':
        this.#invalidate(false);
        return;
      case 'tags:changed':
        this.#tagsDirty = true;
        if (this.#active && this.#panelOpen) {
          this.#loadTagSuggestions();
        }
        if (this.#filters.tagIds.length > 0) {
          this.#invalidate(false);
        }
        return;
      case 'assetTags:changed':
        if (this.#filters.tagIds.length > 0) {
          this.#invalidate(false);
        }
        return;
      case 'library:scanned':
      case 'library:uploaded':
        this.#suggestionsLoaded = false;
        this.#invalidate(true);
        return;
      default:
        return;
    }
  }

  #markDirty() {
    if (this.#loaded || this.#loading) {
      this.#dirty = true;
    }
  }

  #markDirtyIfPartial(affected, expected) {
    if (this.#loading || (this.#loaded && this.#nextPage !== null && affected < expected)) {
      this.#markDirty();
    }
  }

  #invalidate(refreshSuggestions) {
    this.#markDirty();
    if (this.#active && this.#loaded) {
      if (refreshSuggestions && this.#panelOpen) {
        this.#loadSuggestions();
      }
      this.#load();
    }
  }

  #buildRequestPayload(page) {
    const body = { page, size: 100, order: 'desc' };
    const f = this.#filters;
    if (f.q) body.originalFileName = f.q;
    if (f.desc) body.description = f.desc;
    const afterISO = parseLocalDateBoundary(f.after, false);
    if (afterISO) body.takenAfter = afterISO;
    const beforeISO = parseLocalDateBoundary(f.before, true);
    if (beforeISO) body.takenBefore = beforeISO;
    if (f.type) body.type = f.type;
    if (f.fav) body.isFavorite = true;
    if (f.make) body.make = f.make;
    if (f.model) body.model = f.model;
    if (f.country) body.country = f.country;
    if (f.state) body.state = f.state;
    if (f.city) body.city = f.city;
    if (Array.isArray(f.tagIds) && f.tagIds.length > 0) {
      body.filter = { ...(body.filter || {}), tagIds: { all: f.tagIds } };
    }
    return body;
  }

  async #load() {
    this.#clearData();
    this.#loading = true;
    this.#dirty = false;
    this.#loaded = false;
    this.#scrollTop = 0;

    const ctrl = new AbortController();
    this.#abortCtrl = ctrl;

    this.resultsSummary.hidden = true;
    this.loadMoreWrap.hidden = true;
    this.resultsEl.replaceChildren(renderMessage('正在搜索…'));
    if (this.#active) {
      window.scrollTo({ top: 0, behavior: 'instant' });
      this.#emitCount();
      this.#grid.emitSelection();
    }

    try {
      const resp = await searchMetadata(this.#buildRequestPayload(1), { signal: ctrl.signal });
      if (ctrl.signal.aborted) return;
      const assets = resp?.assets || {};
      this.#items = (Array.isArray(assets.items) ? assets.items : []).map(dtoToTileItem);
      this.#nextPage = assets.nextPage ? Number(assets.nextPage) : null;
      this.#loading = false;
      this.#loaded = true;
      this.#renderResults();
      this.#grid.observeResize();
    } catch (err) {
      if (ctrl.signal.aborted || err.name === 'AbortError') return;
      this.#loading = false;
      this.resultsEl.replaceChildren(renderMessage(err.message || '搜索失败', true));
      this.#emitCount();
    }
  }

  async #loadMore() {
    if (!this.#nextPage || this.#loading) return;
    const ctrl = this.#abortCtrl;
    if (!ctrl || ctrl.signal.aborted) return;

    this.loadMoreBtn.disabled = true;
    this.loadMoreBtn.textContent = '加载中…';
    try {
      const resp = await searchMetadata(this.#buildRequestPayload(this.#nextPage), { signal: ctrl.signal });
      if (ctrl.signal.aborted) return;
      const assets = resp?.assets || {};
      const more = (Array.isArray(assets.items) ? assets.items : []).map(dtoToTileItem);
      const prevItems = this.#items;
      this.#items = [...prevItems, ...more];
      this.#nextPage = assets.nextPage ? Number(assets.nextPage) : null;
      this.#emitCount();
      if (more.length > 0) {
        const moreHint = this.#nextPage ? '（还有更多）' : '';
        this.resultsSummary.textContent = `找到 ${this.#items.length} 项结果${moreHint}`;
        this.resultsSummary.hidden = false;
        const width = this.#grid.contentWidth();
        this.#grid.setLastWidth(width);
        this.#grid.appendGroups(this.resultsEl, prevItems, more, width);
      } else {
        const moreHint = this.#nextPage ? '（还有更多）' : '';
        this.resultsSummary.textContent = `找到 ${this.#items.length} 项结果${moreHint}`;
      }
      this.loadMoreWrap.hidden = !this.#nextPage;
    } catch (err) {
      if (!ctrl.signal.aborted) {
        this.resultsSummary.textContent = err.message || '加载更多失败';
        this.resultsSummary.hidden = false;
      }
    } finally {
      this.loadMoreBtn.disabled = false;
      this.loadMoreBtn.textContent = '加载更多';
    }
  }

  #renderResults(forcedWidth) {
    this.#grid.clearTiles();
    this.#emitCount();

    if (this.#items.length === 0) {
      this.resultsSummary.hidden = true;
      this.loadMoreWrap.hidden = true;
      this.resultsEl.replaceChildren(renderEmpty(this.#hasActiveFilters() ? '未找到匹配的照片或视频' : '还没有照片或视频', 'search'));
      return;
    }

    const moreHint = this.#nextPage ? '（还有更多）' : '';
    this.resultsSummary.textContent = `找到 ${this.#items.length} 项结果${moreHint}`;
    this.resultsSummary.hidden = false;

    const width = forcedWidth || this.#grid.contentWidth();
    this.#grid.setLastWidth(width);
    this.#grid.renderGroups(this.resultsEl, this.#items, width, { resetTiles: true });
    this.loadMoreWrap.hidden = !this.#nextPage;
  }

  getFlatAssetList() {
    return this.#items.slice();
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

  #emitCount() {
    if (this.#active) {
      this.#onCountChange(this.#items.length);
    }
  }

  #patchAssets(ids, patch) {
    const idSet = new Set(ids);
    let matched = 0;
    const removed = [];
    for (const item of this.#items) {
      if (!idSet.has(item.id)) continue;
      Object.assign(item, patch);
      matched++;
      if (this.#filters.fav && patch.isFavorite === false) {
        removed.push(item.id);
      }
    }
    if (removed.length > 0) {
      this.#removeAssets(removed);
    } else if (matched > 0) {
      this.#renderResults();
    }
    return matched;
  }

  #removeAssets(ids) {
    if (!Array.isArray(ids) || !ids.length) return 0;
    const idSet = new Set(ids);
    this.#grid.deleteItems(idSet);
    const before = this.#items.length;
    this.#items = this.#items.filter((item) => !idSet.has(item.id));
    const diff = before - this.#items.length;
    if (diff > 0) {
      this.#renderResults();
    }
    this.#grid.emitSelection();
    this.#markDirtyIfPartial(diff, ids.length);
    return diff;
  }

  #clearData() {
    if (this.#abortCtrl) {
      this.#abortCtrl.abort();
      this.#abortCtrl = null;
    }
    this.#items = [];
    this.#nextPage = null;
    this.#grid.clear();
  }
}
