import {
  getAdminStatus,
  getAdminUnknownAPI,
  getCalendarHeatmap,
  getServerStatistics,
  startAdminScan,
  triggerGeocodeBackfill,
} from './api.js';
import { icon } from './icons.js';
import { library as defaultLibrary } from './library.js';
import { formatBytes } from './utils.js';
import {
  buildExternalLibrariesPanel,
  renderExternalLibraries,
} from './admin-external.js';
import {
  buildLargeAssetsPanel,
  loadLargeAssets,
} from './admin-large-assets.js';
import {
  buildProfilePanel,
  syncProfilePanel,
  submitSaveProfile,
  submitUploadAvatar,
  submitDeleteAvatar,
} from './admin-profile.js';
import {
  buildPinPanel,
  loadPinStatus,
} from './admin-pin.js';
import {
  buildPasskeysPanel,
  loadPasskeysPanel,
  submitCreatePasskey,
} from './passkeys.js';
import {
  buildSecurityPanels,
  loadSessionsList,
  revokeSessionItem,
  revokeAllOtherSessions,
  loadAPIKeysList,
  submitCreateAPIKey,
  revokeAPIKeyItem,
  submitChangePassword,
} from './admin-security.js';

const SCAN_POLL_MS = 1000;
const LOG_LIMIT = 100;

export class AdminView {
  #rootEl;
  #getUser;
  #toast;
  #confirm;
  #library;
  #active = false;
  #session = null;
  #pendingScan = false;
  #lastSeenFinishedAt = null;
  #securityCtx;

  constructor(rootEl, callbacks = {}) {
    this.#rootEl = rootEl;
    this.#getUser = callbacks.getUser || (() => null);
    this.#toast = callbacks.toast || (() => {});
    this.#confirm = callbacks.confirm || (async ({ message }) => window.confirm(message));
    this.#library = callbacks.library || defaultLibrary;
    this.#securityCtx = {
      isSessionActive: (s) => this.#active && Boolean(s?.active),
      getUser: () => this.#getUser(),
      onUserUpdate: (u) => callbacks.onUserUpdate?.(u),
      onOpenAsset: (id, list) => callbacks.onOpenAsset?.(id, list),
      onForbidden: () => this.#handleForbidden(),
      library: this.#library,
      toast: (msg, variant) => this.#toast(msg, variant),
      confirm: (opts) => this.#confirm(opts),
      formatShortTime,
    };
  }

  activate() {
    this.#deactivateSession();
    this.#rootEl.hidden = false;

    if (!this.#getUser()?.isAdmin) {
      this.reset();
      this.#rootEl.hidden = false;
      this.#rootEl.replaceChildren(renderForbiddenCard());
      return;
    }

    this.#active = true;

    if (this.#session && this.#session.els?.container?.parentNode === this.#rootEl) {
      const session = this.#session;
      session.active = true;
      session.abortCtrl = new AbortController();
      window.scrollTo({ top: session.scrollTop || 0, behavior: 'instant' });
      syncProfilePanel(session.els, this.#getUser());
      this.#loadStatus(session, { silent: true });
      this.#loadServerStats(session, { silent: true });
      loadLargeAssets(this.#securityCtx, session, { silent: true });
      this.#loadHeatmap(session, { silent: true });
      loadSessionsList(this.#securityCtx, session, { silent: true });
      loadAPIKeysList(this.#securityCtx, session, { silent: true });
      loadPasskeysPanel(this.#securityCtx, session, { silent: true });
      loadPinStatus(this.#securityCtx, session, { silent: true });
      this.#loadUnknownLogs(session, { silent: true });
      return;
    }

    this.#rootEl.replaceChildren();
    const session = {
      active: true,
      pollTimer: 0,
      abortCtrl: new AbortController(),
      wasScanning: false,
      excludeSocketIO: true,
      hasLoadedStatus: false,
      hasLoadedStats: false,
      hasLoadedLargeAssets: false,
      hasLoadedHeatmap: false,
      heatmapType: 'Taken',
      hasLoadedSessions: false,
      hasLoadedKeys: false,
      hasLoadedPasskeys: false,
      hasLoadedLogs: false,
      scrollTop: 0,
      els: null,
    };
    this.#session = session;

    session.els = buildAdminLayout(session, {
      getUser: () => this.#getUser(),
      onSaveProfile: (s) => submitSaveProfile(this.#securityCtx, s),
      onUploadAvatar: (s) => submitUploadAvatar(this.#securityCtx, s),
      onDeleteAvatar: (s) => submitDeleteAvatar(this.#securityCtx, s),
      onLoadStatus: (s) => this.#loadStatus(s),
      onLoadLargeAssets: (s) => loadLargeAssets(this.#securityCtx, s),
      onSwitchHeatmap: (s, type) => {
        if (s.heatmapType === type) return;
        s.heatmapType = type;
        updateHeatmapToggle(s);
        this.#loadHeatmap(s);
      },
      onLoadSessions: (s) => loadSessionsList(this.#securityCtx, s),
      onRevokeSession: (s, item) => revokeSessionItem(this.#securityCtx, s, item),
      onRevokeOtherSessions: (s) => revokeAllOtherSessions(this.#securityCtx, s),
      onLoadAPIKeys: (s) => loadAPIKeysList(this.#securityCtx, s),
      onCreateAPIKey: (s) => submitCreateAPIKey(this.#securityCtx, s),
      onRevokeAPIKey: (s, item) => revokeAPIKeyItem(this.#securityCtx, s, item),
      onLoadPasskeys: (s) => loadPasskeysPanel(this.#securityCtx, s),
      onCreatePasskey: (s) => submitCreatePasskey(this.#securityCtx, s),
      onChangePassword: (s) => submitChangePassword(this.#securityCtx, s),
      onLoadLogs: (s) => this.#loadUnknownLogs(s),
      onTriggerScan: (s) => this.#triggerScan(s),
      onTriggerGeocodeBackfill: (s) => this.#triggerGeocodeBackfill(s),
    });
    this.#rootEl.appendChild(session.els.container);
    syncProfilePanel(session.els, this.#getUser());

    this.#loadStatus(session);
    this.#loadServerStats(session);
    loadLargeAssets(this.#securityCtx, session);
    this.#loadHeatmap(session);
    loadSessionsList(this.#securityCtx, session);
    loadAPIKeysList(this.#securityCtx, session);
    loadPasskeysPanel(this.#securityCtx, session);
    loadPinStatus(this.#securityCtx, session);
    this.#loadUnknownLogs(session);
  }

  deactivate() {
    this.#deactivateSession();
    this.#rootEl.hidden = true;
  }

  reset() {
    if (this.#session) {
      this.#session.wasScanning = false;
    }
    this.#pendingScan = false;
    this.#lastSeenFinishedAt = null;
    this.#deactivateSession();
    this.#session = null;
    this.#rootEl.hidden = true;
    this.#rootEl.replaceChildren();
  }

  onLibraryEvent(event) {
    if (!this.#active || !this.#session?.active || !event) return;
    if (
      event.type === 'assets:trashed'
      || event.type === 'assets:purged'
      || event.type === 'assets:restored'
      || event.type === 'library:scanned'
      || event.type === 'library:uploaded'
    ) {
      loadLargeAssets(this.#securityCtx, this.#session, { silent: true });
      this.#loadStatus(this.#session, { silent: true });
      this.#loadServerStats(this.#session, { silent: true });
    }
  }

  #deactivateSession() {
    const session = this.#session;
    if (!session || !session.active) {
      this.#active = false;
      return;
    }
    session.scrollTop = window.scrollY || document.documentElement.scrollTop || 0;
    session.active = false;
    this.#active = false;
    if (session.pollTimer) {
      window.clearTimeout(session.pollTimer);
      session.pollTimer = 0;
    }
    if (session.abortCtrl) {
      session.abortCtrl.abort();
      session.abortCtrl = null;
    }
    if (session.wasScanning) {
      this.#pendingScan = true;
      this.#library.notifyLibraryScanned({ added: 0, queued: 0 });
    }
  }

  #handleForbidden() {
    this.reset();
    this.#rootEl.hidden = false;
    this.#rootEl.replaceChildren(renderForbiddenCard());
  }

  async #loadStatus(session, { fromPoll = false, silent = false } = {}) {
    if (!this.#active || !session.active) return;
    const signal = session.abortCtrl?.signal;

    try {
      const data = await getAdminStatus({ signal });
      if (!this.#active || !session.active || signal?.aborted) return;

      session.hasLoadedStatus = true;
      session.els.statusError.hidden = true;
      applyStatus(session, data);

      const scan = data?.scan || {};
      const running = Boolean(scan.running);
      const geoRunning = Boolean(data?.reverseGeocoding?.running);
      const finishedAt = scan.finishedAt ? String(scan.finishedAt) : '';
      const added = Number(scan.addedAssets) || 0;
      const queued = Number(scan.queuedThumbs) || 0;

      if (running) {
        session.wasScanning = true;
        this.#pendingScan = true;
        this.#schedulePoll(session);
        return;
      }
      if (geoRunning) {
        session.wasGeocoding = true;
        this.#schedulePoll(session);
      } else if (session.wasGeocoding) {
        session.wasGeocoding = false;
        this.#toast('历史地名回填已完成');
      }

      const hadPending = session.wasScanning || this.#pendingScan;
      const finishedChanged = Boolean(finishedAt && this.#lastSeenFinishedAt !== null && finishedAt !== this.#lastSeenFinishedAt);
      const finishedDuringPending = Boolean(hadPending && (!finishedAt || finishedAt !== this.#lastSeenFinishedAt));

      if (finishedDuringPending || finishedChanged) {
        if (hadPending) {
          this.#toast('本地库扫描已完成');
        }
        if (hadPending || added > 0 || queued > 0) {
          this.#library.notifyLibraryScanned({ added, queued });
        }
      }

      if (finishedAt) {
        this.#lastSeenFinishedAt = finishedAt;
      }
      session.wasScanning = false;
      this.#pendingScan = false;
    } catch (err) {
      if (!this.#active || !session.active || signal?.aborted || err.name === 'AbortError') return;
      if (err.status === 403) {
        this.#handleForbidden();
        return;
      }
      if (!silent || !session.hasLoadedStatus) {
        session.els.statusErrorMsg.textContent = err.message || '获取管理状态失败';
        session.els.statusError.hidden = false;
      }
      if (fromPoll) {
        session.els.scanBtn.disabled = false;
        session.els.scanBtn.textContent = '扫描本地库';
      }
    }
  }

  async #loadServerStats(session, { silent = false } = {}) {
    if (!this.#active || !session.active) return;
    const signal = session.abortCtrl?.signal;
    try {
      const stats = await getServerStatistics({ signal });
      if (!this.#active || !session.active || signal?.aborted) return;
      session.hasLoadedStats = true;
      const els = session.els;
      els.statUsagePhotos.textContent = formatBytes(Number(stats?.usagePhotos) || 0);
      els.statUsageVideos.textContent = formatBytes(Number(stats?.usageVideos) || 0);
      els.statUsageTotal.textContent = formatBytes(Number(stats?.usage) || 0);
    } catch (err) {
      if (!this.#active || !session.active || signal?.aborted || err.name === 'AbortError') return;
      if (!silent || !session.hasLoadedStats) {
        session.els.statUsageTotal.textContent = '—';
      }
    }
  }

  async #loadHeatmap(session, { silent = false } = {}) {
    if (!this.#active || !session.active) return;
    const signal = session.abortCtrl?.signal;
    const els = session.els;
    const reqType = session.heatmapType;
    if (!silent || !session.hasLoadedHeatmap) {
      els.heatmapSummary.textContent = '正在加载热力图…';
      els.heatmapError.hidden = true;
    }
    try {
      const data = await getCalendarHeatmap({ type: reqType, signal });
      if (!this.#active || !session.active || signal?.aborted || session.heatmapType !== reqType) return;
      session.hasLoadedHeatmap = true;
      els.heatmapError.hidden = true;
      renderHeatmap(els, data, reqType);
    } catch (err) {
      if (!this.#active || !session.active || signal?.aborted || err.name === 'AbortError') return;
      if (!silent || !session.hasLoadedHeatmap) {
        els.heatmapSummary.textContent = '—';
        els.heatmapError.textContent = err.message || '加载日历热力图失败';
        els.heatmapError.hidden = false;
      }
    }
  }

  #schedulePoll(session) {
    if (!this.#active || !session.active) return;
    if (session.pollTimer) {
      window.clearTimeout(session.pollTimer);
    }
    session.pollTimer = window.setTimeout(() => {
      session.pollTimer = 0;
      this.#loadStatus(session, { fromPoll: true });
    }, SCAN_POLL_MS);
  }

  async #triggerScan(session) {
    if (!this.#active || !session.active) return;
    const signal = session.abortCtrl?.signal;

    const els = session.els;
    els.scanBtn.disabled = true;
    els.scanBtn.textContent = '扫描中…';
    els.scanError.hidden = true;

    try {
      const scan = await startAdminScan();
      if (!this.#active || !session.active || signal?.aborted) {
        if (this.#getUser()) {
          this.#pendingScan = true;
          this.#library.notifyLibraryScanned({ added: 0, queued: 0 });
        }
        return;
      }
      session.wasScanning = true;
      this.#pendingScan = true;
      els.scanStateVal.textContent = '扫描中…';
      els.scanScannedVal.textContent = String(scan?.scannedFiles ?? 0);
      els.scanAddedVal.textContent = String(scan?.addedAssets ?? 0);
      els.scanQueuedVal.textContent = String(scan?.queuedThumbs ?? 0);
      this.#schedulePoll(session);
    } catch (err) {
      if (!this.#active || !session.active || signal?.aborted || err.name === 'AbortError') return;
      if (err.status === 403) {
        this.#handleForbidden();
        return;
      }
      if (err.status === 409) {
        session.wasScanning = true;
        this.#pendingScan = true;
        this.#toast('已有扫描任务正在运行');
        this.#loadStatus(session, { fromPoll: true });
        return;
      }
      els.scanBtn.disabled = false;
      els.scanBtn.textContent = '扫描本地库';
      this.#toast(err.message || '启动扫描失败', 'error');
    }
  }

  async #triggerGeocodeBackfill(session) {
    if (!this.#active || !session.active) return;
    const signal = session.abortCtrl?.signal;
    const els = session.els;
    els.geoBackfillBtn.disabled = true;
    els.geoBackfillBtn.textContent = '回填中…';
    try {
      const res = await triggerGeocodeBackfill();
      if (!this.#active || !session.active || signal?.aborted) return;
      applyGeoStatus(els, res);
      if (res?.running) {
        session.wasGeocoding = true;
        this.#schedulePoll(session);
      } else {
        this.#toast('历史地名回填已触发');
      }
    } catch (err) {
      if (!this.#active || !session.active || signal?.aborted || err.name === 'AbortError') return;
      if (err.status === 403) {
        this.#handleForbidden();
        return;
      }
      els.geoBackfillBtn.disabled = false;
      els.geoBackfillBtn.textContent = '回填历史地名';
      this.#toast(err.message || '启动历史地名回填失败', 'error');
    }
  }

  async #loadUnknownLogs(session, { silent = false } = {}) {
    if (!this.#active || !session.active) return;
    const signal = session.abortCtrl?.signal;

    const els = session.els;
    const preserveView = silent && session.hasLoadedLogs;
    if (!preserveView) {
      els.logsRefreshBtn.disabled = true;
      els.logsMessage.textContent = '正在加载日志…';
      els.logsMessage.hidden = false;
      els.tableWrap.hidden = true;
    }

    try {
      const entries = await getAdminUnknownAPI({
        limit: LOG_LIMIT,
        excludeSocketIO: session.excludeSocketIO,
        signal,
      });
      if (!this.#active || !session.active || signal?.aborted) return;

      session.hasLoadedLogs = true;
      const list = Array.isArray(entries) ? entries : [];
      if (list.length === 0) {
        els.tbody.replaceChildren();
        els.logsMessage.textContent = session.excludeSocketIO
          ? '暂无未知 API 记录（已隐藏 socket.io）'
          : '暂无未知 API 记录';
        els.logsMessage.hidden = false;
        els.tableWrap.hidden = true;
        return;
      }

      const frag = document.createDocumentFragment();
      for (const entry of list) {
        const tr = document.createElement('tr');

        const timeCell = document.createElement('th');
        timeCell.scope = 'row';
        timeCell.textContent = formatShortTime(entry.time);

        const methodCell = document.createElement('td');
        const badge = document.createElement('span');
        badge.className = 'admin-method-badge';
        badge.textContent = String(entry.method || '—');
        methodCell.appendChild(badge);

        const pathCell = document.createElement('td');
        pathCell.className = 'admin-cell-mono';
        pathCell.textContent = String(entry.path || '—');

        const queryCell = document.createElement('td');
        queryCell.className = 'admin-cell-mono';
        queryCell.textContent = entry.query ? String(entry.query) : '—';

        const uaCell = document.createElement('td');
        uaCell.className = 'admin-cell-ua';
        uaCell.textContent = readHeader(entry.headers, 'user-agent') || '—';

        tr.append(timeCell, methodCell, pathCell, queryCell, uaCell);
        frag.appendChild(tr);
      }

      els.tbody.replaceChildren(frag);
      els.logsMessage.hidden = true;
      els.tableWrap.hidden = false;
    } catch (err) {
      if (!this.#active || !session.active || signal?.aborted || err.name === 'AbortError') return;
      if (err.status === 403) {
        this.#handleForbidden();
        return;
      }
      if (!preserveView) {
        els.logsMessage.textContent = `日志加载失败：${err.message || '网络错误'}`;
        els.logsMessage.hidden = false;
        els.tableWrap.hidden = true;
      }
    } finally {
      if (this.#active && session.active && !signal?.aborted && !preserveView) {
        els.logsRefreshBtn.disabled = false;
      }
    }
  }
}

function renderForbiddenCard() {
  const card = document.createElement('div');
  card.className = 'placeholder-card';
  card.appendChild(icon('shield', 32));
  const h2 = document.createElement('h2');
  h2.textContent = '需要管理员权限';
  const p = document.createElement('p');
  p.textContent = '当前账号无权访问管理页面。';
  card.append(h2, p);
  return card;
}

function buildAdminLayout(session, handlers) {
  const container = document.createElement('div');
  container.className = 'admin-container';

  // Status banner
  const statusError = document.createElement('div');
  statusError.className = 'admin-banner admin-banner-error';
  statusError.role = 'alert';
  statusError.hidden = true;
  const statusErrorMsg = document.createElement('span');
  const statusRetryBtn = document.createElement('button');
  statusRetryBtn.type = 'button';
  statusRetryBtn.className = 'btn btn-ghost btn-sm';
  statusRetryBtn.textContent = '重试';
  statusRetryBtn.addEventListener('click', () => handlers.onLoadStatus(session));
  statusError.append(statusErrorMsg, statusRetryBtn);

  // Overview cards grid
  const cardsGrid = document.createElement('div');
  cardsGrid.className = 'admin-cards';

  const diskCard = createCard('磁盘占用');
  const diskHeadline = document.createElement('div');
  diskHeadline.className = 'admin-stat-main';
  diskHeadline.textContent = '—';
  const diskProgress = document.createElement('progress');
  diskProgress.className = 'storage-progress admin-progress';
  diskProgress.max = 100;
  diskProgress.value = 0;
  const diskMeta = document.createElement('div');
  diskMeta.className = 'admin-stat-meta';
  diskMeta.textContent = '加载中…';
  const diskPath = document.createElement('div');
  diskPath.className = 'admin-mono-path';
  diskCard.body.append(diskHeadline, diskProgress, diskMeta, diskPath);

  const assetCard = createCard('媒体统计');
  const assetGrid = document.createElement('dl');
  assetGrid.className = 'admin-kv-grid';
  const statImages = addKV(assetGrid, '照片');
  const statVideos = addKV(assetGrid, '视频');
  const statUsagePhotos = addKV(assetGrid, '照片占用');
  const statUsageVideos = addKV(assetGrid, '视频占用');
  const statUsageTotal = addKV(assetGrid, '媒体总计');
  const statMissing = addKV(assetGrid, '缺缩略图');
  const statTrashed = addKV(assetGrid, '软删');
  assetCard.body.appendChild(assetGrid);

  const serviceCard = createCard('服务状态');
  const serviceGrid = document.createElement('dl');
  serviceGrid.className = 'admin-kv-grid';
  const statVersion = addKV(serviceGrid, '版本');
  const statUptime = addKV(serviceGrid, '运行时间');
  const statMemAlloc = addKV(serviceGrid, 'Go 堆内存');
  const statMemSys = addKV(serviceGrid, 'Go 总内存');
  serviceCard.body.appendChild(serviceGrid);

  cardsGrid.append(diskCard.card, assetCard.card, serviceCard.card);

  // Calendar heatmap panel (pure SVG, zero external chart libraries)
  const heatmapPanel = document.createElement('section');
  heatmapPanel.id = 'admin-heatmap-panel';
  heatmapPanel.className = 'admin-panel';

  const heatmapHeader = document.createElement('div');
  heatmapHeader.className = 'admin-panel-header';
  const heatmapTitleWrap = document.createElement('div');
  const heatmapTitle = document.createElement('h2');
  heatmapTitle.className = 'admin-panel-title';
  heatmapTitle.textContent = '活动日历热力图';
  const heatmapSummary = document.createElement('p');
  heatmapSummary.id = 'admin-heatmap-summary';
  heatmapSummary.className = 'admin-panel-desc';
  heatmapSummary.textContent = '正在加载热力图…';
  heatmapTitleWrap.append(heatmapTitle, heatmapSummary);

  const heatmapToggleGroup = document.createElement('div');
  heatmapToggleGroup.className = 'admin-heatmap-toggle';
  heatmapToggleGroup.setAttribute('role', 'group');
  heatmapToggleGroup.setAttribute('aria-label', '热力图统计口径');

  const heatmapTakenBtn = document.createElement('button');
  heatmapTakenBtn.type = 'button';
  heatmapTakenBtn.id = 'admin-heatmap-taken-btn';
  heatmapTakenBtn.className = 'btn btn-sm admin-heatmap-tab';
  heatmapTakenBtn.textContent = '拍摄日期';
  heatmapTakenBtn.setAttribute('aria-pressed', 'true');
  heatmapTakenBtn.addEventListener('click', () => handlers.onSwitchHeatmap(session, 'Taken'));

  const heatmapUploadBtn = document.createElement('button');
  heatmapUploadBtn.type = 'button';
  heatmapUploadBtn.id = 'admin-heatmap-upload-btn';
  heatmapUploadBtn.className = 'btn btn-sm admin-heatmap-tab';
  heatmapUploadBtn.textContent = '上传日期';
  heatmapUploadBtn.setAttribute('aria-pressed', 'false');
  heatmapUploadBtn.addEventListener('click', () => handlers.onSwitchHeatmap(session, 'Upload'));

  heatmapToggleGroup.append(heatmapTakenBtn, heatmapUploadBtn);
  heatmapHeader.append(heatmapTitleWrap, heatmapToggleGroup);

  const heatmapError = document.createElement('p');
  heatmapError.className = 'form-error';
  heatmapError.role = 'alert';
  heatmapError.hidden = true;

  const heatmapScroll = document.createElement('div');
  heatmapScroll.className = 'admin-heatmap-scroll';
  const heatmapSvgHost = document.createElement('div');
  heatmapSvgHost.id = 'admin-heatmap-svg-host';
  heatmapScroll.appendChild(heatmapSvgHost);

  const heatmapLegend = document.createElement('div');
  heatmapLegend.className = 'admin-heatmap-legend';
  heatmapLegend.setAttribute('aria-hidden', 'true');
  const legendLess = document.createElement('span');
  legendLess.textContent = '少';
  heatmapLegend.appendChild(legendLess);
  for (let lvl = 0; lvl <= 4; lvl++) {
    const swatch = document.createElement('span');
    swatch.className = `admin-heatmap-swatch level-${lvl}`;
    heatmapLegend.appendChild(swatch);
  }
  const legendMore = document.createElement('span');
  legendMore.textContent = '多';
  heatmapLegend.appendChild(legendMore);

  heatmapPanel.append(heatmapHeader, heatmapError, heatmapScroll, heatmapLegend);

  // Scan panel
  const scanPanel = document.createElement('section');
  scanPanel.className = 'admin-panel';

  const scanHeader = document.createElement('div');
  scanHeader.className = 'admin-panel-header';
  const scanTitleWrap = document.createElement('div');
  const scanTitle = document.createElement('h2');
  scanTitle.className = 'admin-panel-title';
  scanTitle.textContent = '本地库扫描';
  const scanDesc = document.createElement('p');
  scanDesc.className = 'admin-panel-desc';
  scanDesc.textContent = '只读扫描主存储目录与已挂载的外部只读图库，补录新文件并清理外部已移除记录。';
  scanTitleWrap.append(scanTitle, scanDesc);

  const scanBtn = document.createElement('button');
  scanBtn.type = 'button';
  scanBtn.className = 'btn btn-primary btn-sm';
  scanBtn.textContent = '扫描本地库';
  scanBtn.addEventListener('click', () => handlers.onTriggerScan(session));
  scanHeader.append(scanTitleWrap, scanBtn);

  const scanStats = document.createElement('dl');
  scanStats.className = 'admin-scan-stats';
  const scanStateVal = addKV(scanStats, '状态');
  const scanScannedVal = addKV(scanStats, '已扫描文件');
  const scanAddedVal = addKV(scanStats, '新增资产');
  const scanQueuedVal = addKV(scanStats, '补跑缩略图');

  const scanError = document.createElement('p');
  scanError.className = 'form-error';
  scanError.role = 'alert';
  scanError.hidden = true;

  scanPanel.append(scanHeader, scanStats, scanError);

  // Offline reverse geocoding backfill panel
  const geoPanel = document.createElement('section');
  geoPanel.id = 'admin-geo-panel';
  geoPanel.className = 'admin-panel';

  const geoHeader = document.createElement('div');
  geoHeader.className = 'admin-panel-header';
  const geoTitleWrap = document.createElement('div');
  const geoTitle = document.createElement('h2');
  geoTitle.className = 'admin-panel-title';
  geoTitle.textContent = '离线地理反查';
  const geoDesc = document.createElement('p');
  geoDesc.className = 'admin-panel-desc';
  geoDesc.textContent = '使用内置 GeoNames 城市索引离线解析 GPS 坐标，零外网请求。';
  geoTitleWrap.append(geoTitle, geoDesc);

  const geoBackfillBtn = document.createElement('button');
  geoBackfillBtn.type = 'button';
  geoBackfillBtn.id = 'admin-geo-backfill-btn';
  geoBackfillBtn.className = 'btn btn-primary btn-sm';
  geoBackfillBtn.textContent = '回填历史地名';
  geoBackfillBtn.addEventListener('click', () => handlers.onTriggerGeocodeBackfill(session));
  geoHeader.append(geoTitleWrap, geoBackfillBtn);

  const geoStats = document.createElement('dl');
  geoStats.className = 'admin-scan-stats';
  const geoEnabledVal = addKV(geoStats, '功能状态');
  const geoPendingVal = addKV(geoStats, '待回填照片');
  const geoStateVal = addKV(geoStats, '任务状态');
  geoPanel.append(geoHeader, geoStats);

  const largeAssetsEls = buildLargeAssetsPanel(session, handlers);
  const profileEls = buildProfilePanel(session, handlers);
  const externalEls = buildExternalLibrariesPanel();
  const pinEls = buildPinPanel();
  const passkeysEls = buildPasskeysPanel(session, handlers);
  const securityEls = buildSecurityPanels(session, handlers);

  // Unknown API logs panel
  const logsPanel = document.createElement('section');
  logsPanel.className = 'admin-panel';

  const logsHeader = document.createElement('div');
  logsHeader.className = 'admin-panel-header';
  const logsTitle = document.createElement('h2');
  logsTitle.id = 'unknown-api-heading';
  logsTitle.className = 'admin-panel-title';
  logsTitle.textContent = '未知 API 日志';

  const logsControls = document.createElement('div');
  logsControls.className = 'admin-log-controls';

  const filterLabel = document.createElement('label');
  filterLabel.className = 'admin-checkbox-label';
  const filterCheckbox = document.createElement('input');
  filterCheckbox.type = 'checkbox';
  filterCheckbox.checked = session.excludeSocketIO;
  filterCheckbox.addEventListener('change', () => {
    session.excludeSocketIO = filterCheckbox.checked;
    handlers.onLoadLogs(session);
  });
  const filterText = document.createElement('span');
  filterText.textContent = '隐藏 socket.io';
  filterLabel.append(filterCheckbox, filterText);

  const logsRefreshBtn = document.createElement('button');
  logsRefreshBtn.type = 'button';
  logsRefreshBtn.className = 'btn btn-ghost btn-sm';
  logsRefreshBtn.append(icon('refresh', 15), makeSpan('刷新'));
  logsRefreshBtn.addEventListener('click', () => handlers.onLoadLogs(session));

  logsControls.append(filterLabel, logsRefreshBtn);
  logsHeader.append(logsTitle, logsControls);

  const logsMessage = document.createElement('div');
  logsMessage.className = 'admin-logs-message';
  logsMessage.textContent = '正在加载日志…';

  const tableWrap = document.createElement('div');
  tableWrap.className = 'table-wrapper';
  tableWrap.tabIndex = 0;
  tableWrap.setAttribute('role', 'region');
  tableWrap.setAttribute('aria-labelledby', 'unknown-api-heading');
  tableWrap.hidden = true;

  const table = document.createElement('table');
  table.className = 'admin-log-table';
  const caption = document.createElement('caption');
  caption.className = 'sr-only';
  caption.textContent = '最近的未知 API 请求日志';

  const thead = document.createElement('thead');
  const headRow = document.createElement('tr');
  for (const label of ['时间', '方法', '路径', '查询参数', 'User-Agent']) {
    const th = document.createElement('th');
    th.scope = 'col';
    th.textContent = label;
    headRow.appendChild(th);
  }
  thead.appendChild(headRow);

  const tbody = document.createElement('tbody');
  table.append(caption, thead, tbody);
  tableWrap.appendChild(table);
  logsPanel.append(logsHeader, logsMessage, tableWrap);

  container.append(
    statusError,
    cardsGrid,
    largeAssetsEls.largeAssetsPanel,
    heatmapPanel,
    profileEls.profilePanel,
    scanPanel,
    geoPanel,
    externalEls.panel,
    securityEls.sessionsPanel,
    securityEls.keysPanel,
    passkeysEls.passkeysPanel,
    securityEls.pwPanel,
    pinEls.pinPanel,
    logsPanel,
  );

  return {
    container,
    statusError,
    statusErrorMsg,
    diskHeadline,
    diskProgress,
    diskMeta,
    diskPath,
    statImages,
    statVideos,
    statUsagePhotos,
    statUsageVideos,
    statUsageTotal,
    statMissing,
    statTrashed,
    heatmapSummary,
    heatmapTakenBtn,
    heatmapUploadBtn,
    heatmapError,
    heatmapSvgHost,
    statVersion,
    statUptime,
    statMemAlloc,
    statMemSys,
    scanBtn,
    scanStateVal,
    scanScannedVal,
    scanAddedVal,
    scanQueuedVal,
    scanError,
    geoBackfillBtn,
    geoEnabledVal,
    geoPendingVal,
    geoStateVal,
    externalEls,
    filterCheckbox,
    logsRefreshBtn,
    logsMessage,
    tableWrap,
    tbody,
    ...largeAssetsEls,
    ...profileEls,
    ...pinEls,
    ...passkeysEls,
    ...securityEls,
  };
}

function createCard(title) {
  const card = document.createElement('section');
  card.className = 'admin-card';
  const h2 = document.createElement('h2');
  h2.className = 'admin-card-title';
  h2.textContent = title;
  const body = document.createElement('div');
  body.className = 'admin-card-body';
  card.append(h2, body);
  return { card, body };
}

function addKV(dl, label) {
  const row = document.createElement('div');
  row.className = 'admin-kv-row';
  const dt = document.createElement('dt');
  dt.textContent = label;
  const dd = document.createElement('dd');
  dd.textContent = '—';
  row.append(dt, dd);
  dl.appendChild(row);
  return dd;
}

function makeSpan(text) {
  const s = document.createElement('span');
  s.textContent = text;
  return s;
}

function applyStatus(session, data) {
  const els = session.els;
  const st = data?.storage || {};
  const pct = Math.max(0, Math.min(100, Number(st.diskUsagePercentage) || 0));
  els.diskHeadline.textContent = `${pct.toFixed(1)}% 已用`;
  els.diskProgress.value = pct;
  els.diskMeta.textContent = `${st.diskUse || '—'} / ${st.diskSize || '—'}（可用 ${st.diskAvailable || '—'}）`;
  els.diskPath.textContent = data?.storageDir || '';

  const assets = data?.assets || {};
  els.statImages.textContent = String(assets.images ?? 0);
  els.statVideos.textContent = String(assets.videos ?? 0);
  els.statMissing.textContent = String(assets.missingThumbs ?? 0);
  els.statTrashed.textContent = String(assets.trashed ?? 0);

  const mem = data?.memory || {};
  els.statVersion.textContent = data?.version || '—';
  els.statUptime.textContent = formatUptime(data?.uptimeSeconds);
  els.statMemAlloc.textContent = formatBytes(mem.allocBytes);
  els.statMemSys.textContent = formatBytes(mem.sysBytes);

  const scan = data?.scan || {};
  const running = Boolean(scan.running);
  els.scanBtn.disabled = running;
  els.scanBtn.textContent = running ? '扫描中…' : '扫描本地库';

  if (running) {
    els.scanStateVal.textContent = '扫描中…';
  } else if (scan.finishedAt) {
    els.scanStateVal.textContent = `已完成（${formatShortTime(scan.finishedAt)}）`;
  } else {
    els.scanStateVal.textContent = '空闲';
  }
  els.scanScannedVal.textContent = String(scan.scannedFiles ?? 0);
  els.scanAddedVal.textContent = String(scan.addedAssets ?? 0);
  els.scanQueuedVal.textContent = String(scan.queuedThumbs ?? 0);

  if (scan.lastError) {
    els.scanError.textContent = `扫描错误：${scan.lastError}`;
    els.scanError.hidden = false;
  } else {
    els.scanError.hidden = true;
  }

  renderExternalLibraries(els.externalEls, data?.externalLibraries);
  applyGeoStatus(els, data?.reverseGeocoding);
}

function applyGeoStatus(els, geo) {
  const enabled = Boolean(geo?.enabled);
  const running = Boolean(geo?.running);
  const pending = Number(geo?.pendingCount) || 0;
  els.geoEnabledVal.textContent = enabled ? '已启用' : '已禁用';
  els.geoPendingVal.textContent = String(pending);
  els.geoStateVal.textContent = running ? '回填中…' : '空闲';
  els.geoBackfillBtn.disabled = !enabled || running;
  els.geoBackfillBtn.textContent = running ? '回填中…' : '回填历史地名';
}

function readHeader(headers, targetLower) {
  if (!headers || typeof headers !== 'object') return '';
  for (const [k, v] of Object.entries(headers)) {
    if (k.toLowerCase() === targetLower && v !== undefined && v !== null) {
      return String(v);
    }
  }
  return '';
}

function formatUptime(seconds) {
  const s = Math.max(0, Math.floor(Number(seconds) || 0));
  const d = Math.floor(s / 86400);
  const h = Math.floor((s % 86400) / 3600);
  const m = Math.floor((s % 3600) / 60);
  const rem = s % 60;
  if (d > 0) return `${d}天 ${h}小时 ${m}分`;
  if (h > 0) return `${h}小时 ${m}分`;
  if (m > 0) return `${m}分 ${rem}秒`;
  return `${rem}秒`;
}

function updateHeatmapToggle(session) {
  const isTaken = session.heatmapType === 'Taken';
  session.els.heatmapTakenBtn.setAttribute('aria-pressed', String(isTaken));
  session.els.heatmapUploadBtn.setAttribute('aria-pressed', String(!isTaken));
}

function renderHeatmap(els, data, type) {
  const fromStr = String(data?.from || '');
  const toStr = String(data?.to || '');
  const total = Number(data?.totalCount) || 0;
  const series = Array.isArray(data?.series) ? data.series : [];
  const labelType = type === 'Taken' ? '拍摄' : '上传';
  els.heatmapSummary.textContent = `${fromStr} 至 ${toStr} · 共 ${total} 项${labelType}活动`;

  const counts = new Map();
  let maxCount = 0;
  for (const pt of series) {
    const c = Number(pt?.count) || 0;
    if (pt?.date) {
      counts.set(pt.date, c);
      if (c > maxCount) maxCount = c;
    }
  }

  const fromMs = Date.parse(`${fromStr}T00:00:00Z`);
  const toMs = Date.parse(`${toStr}T00:00:00Z`);
  if (!Number.isFinite(fromMs) || !Number.isFinite(toMs) || fromMs > toMs) {
    els.heatmapSvgHost.replaceChildren();
    return;
  }

  const dayMs = 86400000;
  const startDate = new Date(fromMs);
  const offsetDow = startDate.getUTCDay(); // 0=Sun..6=Sat
  const totalDays = Math.floor((toMs - fromMs) / dayMs) + 1;
  const weeks = Math.ceil((offsetDow + totalDays) / 7);
  const cell = 11;
  const gap = 3;
  const step = cell + gap;
  const width = weeks * step - gap;
  const height = 7 * step - gap;

  const ns = 'http://www.w3.org/2000/svg';
  const svg = document.createElementNS(ns, 'svg');
  svg.setAttribute('class', 'admin-heatmap-svg');
  svg.setAttribute('viewBox', `0 0 ${width} ${height}`);
  svg.setAttribute('width', String(width));
  svg.setAttribute('height', String(height));
  svg.setAttribute('role', 'img');
  svg.setAttribute('aria-label', `${fromStr} 至 ${toStr} 的${labelType}日历热力图，共 ${total} 项活动`);

  for (let i = 0; i < totalDays; i++) {
    const cur = new Date(fromMs + i * dayMs);
    const iso = cur.toISOString().slice(0, 10);
    const count = counts.get(iso) || 0;
    let level = 0;
    if (count > 0 && maxCount > 0) {
      const ratio = count / maxCount;
      if (ratio <= 0.25) level = 1;
      else if (ratio <= 0.5) level = 2;
      else if (ratio <= 0.75) level = 3;
      else level = 4;
    }
    const idx = offsetDow + i;
    const col = Math.floor(idx / 7);
    const row = idx % 7;

    const rect = document.createElementNS(ns, 'rect');
    rect.setAttribute('x', String(col * step));
    rect.setAttribute('y', String(row * step));
    rect.setAttribute('width', String(cell));
    rect.setAttribute('height', String(cell));
    rect.setAttribute('rx', '2');
    rect.setAttribute('ry', '2');
    rect.setAttribute('class', `admin-heatmap-cell level-${level}`);
    rect.dataset.date = iso;
    rect.dataset.count = String(count);
    rect.dataset.level = String(level);

    const title = document.createElementNS(ns, 'title');
    title.textContent = `${iso}：${count} 项`;
    rect.appendChild(title);
    svg.appendChild(rect);
  }

  els.heatmapSvgHost.replaceChildren(svg);
}

function formatShortTime(raw) {
  if (!raw) return '—';
  const parsed = Date.parse(String(raw));
  if (!Number.isFinite(parsed)) return String(raw);
  return new Intl.DateTimeFormat('zh-CN', {
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hour12: false,
  }).format(new Date(parsed));
}
