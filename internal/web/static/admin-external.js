import { icon } from './icons.js';

export function buildExternalLibrariesPanel() {
  const panel = document.createElement('section');
  panel.className = 'admin-panel';

  const header = document.createElement('div');
  header.className = 'admin-panel-header';
  const titleWrap = document.createElement('div');
  const title = document.createElement('h2');
  title.id = 'admin-external-heading';
  title.className = 'admin-panel-title';
  title.textContent = '外部只读图库';
  const desc = document.createElement('p');
  desc.className = 'admin-panel-desc';
  desc.textContent = '仅通过 config.json 静态声明。LumaJar 不会移动、修改或删除外部目录中的任何原文件。';
  titleWrap.append(title, desc);
  header.appendChild(titleWrap);

  const message = document.createElement('div');
  message.className = 'admin-logs-message';
  message.textContent = '未配置外部只读图库';

  const tableWrap = document.createElement('div');
  tableWrap.className = 'table-wrapper';
  tableWrap.tabIndex = 0;
  tableWrap.setAttribute('role', 'region');
  tableWrap.setAttribute('aria-labelledby', 'admin-external-heading');
  tableWrap.hidden = true;

  const table = document.createElement('table');
  table.className = 'admin-log-table admin-external-table';
  const caption = document.createElement('caption');
  caption.className = 'sr-only';
  caption.textContent = '外部只读图库挂载状态与资产统计';

  const thead = document.createElement('thead');
  const headRow = document.createElement('tr');
  for (const label of ['名称', '状态', '已索引资产', '目录路径', '说明']) {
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
    panel,
    message,
    tableWrap,
    tbody,
  };
}

export function renderExternalLibraries(els, libs) {
  const list = Array.isArray(libs) ? libs : [];
  if (list.length === 0) {
    els.tbody.replaceChildren();
    els.message.textContent = '未在 config.json 中配置外部只读图库';
    els.message.hidden = false;
    els.tableWrap.hidden = true;
    return;
  }

  const frag = document.createDocumentFragment();
  for (const lib of list) {
    const tr = document.createElement('tr');
    tr.dataset.externalLibrary = String(lib.name || '');

    const nameCell = document.createElement('th');
    nameCell.scope = 'row';
    const nameWrap = document.createElement('span');
    nameWrap.className = 'admin-ext-name';
    nameWrap.append(icon('folder', 15));
    const nameText = document.createElement('span');
    nameText.textContent = String(lib.name || '—');
    nameWrap.appendChild(nameText);
    nameCell.appendChild(nameWrap);

    const statusCell = document.createElement('td');
    const badge = document.createElement('span');
    const available = Boolean(lib.available);
    badge.className = available ? 'admin-status-badge is-online' : 'admin-status-badge is-offline';
    badge.textContent = available ? '在线（只读）' : '离线 / 不可读';
    statusCell.appendChild(badge);

    const countCell = document.createElement('td');
    countCell.textContent = String(Number(lib.assetCount) || 0);

    const pathCell = document.createElement('td');
    pathCell.className = 'admin-cell-mono';
    pathCell.textContent = String(lib.path || '—');

    const noteCell = document.createElement('td');
    noteCell.className = available ? 'admin-muted' : 'admin-cell-error';
    noteCell.textContent = available ? '扫描时自动同步缺失记录' : String(lib.error || '目录不可访问，扫描已跳过清理');

    tr.append(nameCell, statusCell, countCell, pathCell, noteCell);
    frag.appendChild(tr);
  }

  els.tbody.replaceChildren(frag);
  els.message.hidden = true;
  els.tableWrap.hidden = false;
}
