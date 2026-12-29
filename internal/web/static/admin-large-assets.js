import { searchLargeAssets } from './api.js';
import { icon } from './icons.js';
import { dtoToTileItem, formatBytes, assetThumbnailUrl, thumbVerFromDto } from './utils.js';

const LARGE_ASSETS_LIMIT = 30;

const TYPE_LABELS = {
  IMAGE: '照片',
  VIDEO: '视频',
  AUDIO: '音频',
  OTHER: '其他',
};

export function buildLargeAssetsPanel(session, handlers) {
  const panel = document.createElement('section');
  panel.id = 'admin-large-assets-panel';
  panel.className = 'admin-panel';

  const header = document.createElement('div');
  header.className = 'admin-panel-header';
  const titleWrap = document.createElement('div');
  const title = document.createElement('h2');
  title.id = 'admin-large-assets-heading';
  title.className = 'admin-panel-title';
  title.textContent = '大文件排查';
  const desc = document.createElement('p');
  desc.id = 'admin-large-assets-summary';
  desc.className = 'admin-panel-desc';
  desc.textContent = `按体积倒序展示前 ${LARGE_ASSETS_LIMIT} 项活跃媒体（含堆叠成员）。`;
  titleWrap.append(title, desc);

  const refreshBtn = document.createElement('button');
  refreshBtn.type = 'button';
  refreshBtn.id = 'admin-large-assets-refresh-btn';
  refreshBtn.className = 'btn btn-ghost btn-sm';
  const refreshLabel = document.createElement('span');
  refreshLabel.textContent = '刷新';
  refreshBtn.append(icon('refresh', 15), refreshLabel);
  refreshBtn.addEventListener('click', () => handlers.onLoadLargeAssets(session));
  header.append(titleWrap, refreshBtn);

  const message = document.createElement('div');
  message.id = 'admin-large-assets-message';
  message.className = 'admin-logs-message';
  message.textContent = '正在加载大文件列表…';

  const tableWrap = document.createElement('div');
  tableWrap.className = 'table-wrapper';
  tableWrap.tabIndex = 0;
  tableWrap.setAttribute('role', 'region');
  tableWrap.setAttribute('aria-labelledby', 'admin-large-assets-heading');
  tableWrap.hidden = true;

  const table = document.createElement('table');
  table.id = 'admin-large-assets-table';
  table.className = 'admin-log-table admin-large-table';
  const caption = document.createElement('caption');
  caption.className = 'sr-only';
  caption.textContent = '按文件大小倒序排列的活跃媒体列表';

  const thead = document.createElement('thead');
  const headRow = document.createElement('tr');
  for (const label of ['文件', '大小', '类型', '拍摄日期', '操作']) {
    const th = document.createElement('th');
    th.scope = 'col';
    th.textContent = label;
    headRow.appendChild(th);
  }
  thead.appendChild(headRow);

  const tbody = document.createElement('tbody');
  table.append(caption, thead, tbody);
  tableWrap.appendChild(table);
  panel.append(header, message, tableWrap);

  return {
    largeAssetsPanel: panel,
    largeAssetsSummary: desc,
    largeAssetsRefreshBtn: refreshBtn,
    largeAssetsMessage: message,
    largeAssetsTableWrap: tableWrap,
    largeAssetsTbody: tbody,
  };
}

export async function loadLargeAssets(ctx, session, { silent = false } = {}) {
  if (!ctx.isSessionActive(session)) return;
  const signal = session.abortCtrl?.signal;
  const els = session.els;
  const preserveView = silent && session.hasLoadedLargeAssets;
  if (!preserveView) {
    els.largeAssetsRefreshBtn.disabled = true;
    els.largeAssetsMessage.textContent = '正在加载大文件列表…';
    els.largeAssetsMessage.hidden = false;
    els.largeAssetsTableWrap.hidden = true;
  }

  try {
    const data = await searchLargeAssets({ size: LARGE_ASSETS_LIMIT, signal });
    if (!ctx.isSessionActive(session) || signal?.aborted) return;

    const list = Array.isArray(data) ? data : [];
    session.hasLoadedLargeAssets = true;
    session.largeAssetTiles = list.map(dtoToTileItem);

    if (list.length === 0) {
      els.largeAssetsSummary.textContent = '当前图库暂无活跃媒体。';
      els.largeAssetsTbody.replaceChildren();
      els.largeAssetsMessage.textContent = '暂无大文件记录';
      els.largeAssetsMessage.hidden = false;
      els.largeAssetsTableWrap.hidden = true;
      return;
    }

    let totalBytes = 0;
    const frag = document.createDocumentFragment();
    for (const asset of list) {
      const bytes = Number(asset?.exifInfo?.fileSizeInByte) || 0;
      totalBytes += bytes;
      frag.appendChild(buildLargeAssetRow(ctx, session, asset, bytes));
    }

    els.largeAssetsSummary.textContent = `已按体积倒序展示前 ${list.length} 项（合计 ${formatBytes(totalBytes)}，含堆叠成员）。`;
    els.largeAssetsTbody.replaceChildren(frag);
    els.largeAssetsMessage.hidden = true;
    els.largeAssetsTableWrap.hidden = false;
  } catch (err) {
    if (!ctx.isSessionActive(session) || signal?.aborted || err.name === 'AbortError') return;
    if (err.status === 403) {
      ctx.onForbidden?.();
      return;
    }
    if (!preserveView) {
      els.largeAssetsMessage.textContent = `加载大文件列表失败：${err.message || '网络错误'}`;
      els.largeAssetsMessage.hidden = false;
      els.largeAssetsTableWrap.hidden = true;
    }
  } finally {
    if (ctx.isSessionActive(session) && !signal?.aborted && !preserveView) {
      els.largeAssetsRefreshBtn.disabled = false;
    }
  }
}

function buildLargeAssetRow(ctx, session, asset, bytes) {
  const tr = document.createElement('tr');
  tr.dataset.assetId = String(asset.id || '');

  const fileCell = document.createElement('th');
  fileCell.scope = 'row';
  const openBtn = document.createElement('button');
  openBtn.type = 'button';
  openBtn.className = 'admin-large-open-btn';
  const fileName = String(asset.originalFileName || asset.id || '未命名文件');
  openBtn.title = `预览 ${fileName}`;
  openBtn.addEventListener('click', () => {
    ctx.onOpenAsset?.(asset.id, session.largeAssetTiles || []);
  });

  const thumb = document.createElement('img');
  thumb.className = 'admin-large-thumb';
  thumb.src = assetThumbnailUrl(asset.id, 'thumbnail', { c: thumbVerFromDto(asset) });
  thumb.alt = '';
  thumb.width = 44;
  thumb.height = 44;
  thumb.loading = 'lazy';
  thumb.decoding = 'async';

  const nameSpan = document.createElement('span');
  nameSpan.className = 'admin-large-name';
  nameSpan.textContent = fileName;
  openBtn.append(thumb, nameSpan);
  fileCell.appendChild(openBtn);

  const sizeCell = document.createElement('td');
  sizeCell.className = 'admin-large-size';
  sizeCell.textContent = formatBytes(bytes);

  const typeCell = document.createElement('td');
  const badge = document.createElement('span');
  badge.className = 'admin-method-badge';
  badge.textContent = TYPE_LABELS[asset.type] || String(asset.type || '其他');
  typeCell.appendChild(badge);

  const dateCell = document.createElement('td');
  dateCell.className = 'admin-large-date';
  dateCell.textContent = formatShortDate(asset.localDateTime || asset.fileCreatedAt);

  const actionCell = document.createElement('td');
  actionCell.className = 'admin-cell-actions';

  const previewBtn = document.createElement('button');
  previewBtn.type = 'button';
  previewBtn.className = 'btn btn-ghost btn-sm';
  previewBtn.textContent = '预览';
  previewBtn.addEventListener('click', () => {
    ctx.onOpenAsset?.(asset.id, session.largeAssetTiles || []);
  });

  const trashBtn = document.createElement('button');
  trashBtn.type = 'button';
  trashBtn.className = 'btn btn-ghost btn-sm admin-large-trash-btn';
  if (asset.externalLibrary) {
    trashBtn.disabled = true;
    trashBtn.textContent = '只读';
    trashBtn.title = '外部只读图库资产不可删除';
  } else {
    trashBtn.textContent = '移入回收站';
    trashBtn.addEventListener('click', () => trashLargeAsset(ctx, session, asset, trashBtn));
  }

  actionCell.append(previewBtn, trashBtn);
  tr.append(fileCell, sizeCell, typeCell, dateCell, actionCell);
  return tr;
}

async function trashLargeAsset(ctx, session, asset, btn) {
  const fileName = String(asset.originalFileName || asset.id || '此文件');
  const ok = await ctx.confirm({
    title: '移入回收站',
    message: `确定将「${fileName}」移入回收站吗？可在回收站中恢复。`,
    confirmLabel: '移入回收站',
  });
  if (!ok || !ctx.isSessionActive(session)) return;

  btn.disabled = true;
  try {
    await ctx.library.deleteAssets([asset.id], false);
    if (!ctx.isSessionActive(session)) return;
    ctx.toast(`已将「${fileName}」移入回收站`);
  } catch (err) {
    if (!ctx.isSessionActive(session)) return;
    btn.disabled = false;
    ctx.toast(err.message || '移入回收站失败', 'error');
  }
}

function formatShortDate(raw) {
  if (!raw) return '—';
  const parsed = Date.parse(String(raw));
  if (!Number.isFinite(parsed)) return String(raw);
  return new Intl.DateTimeFormat('zh-CN', {
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
  }).format(new Date(parsed));
}
