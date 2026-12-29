import {
  updateMe,
  uploadProfileImage,
  deleteProfileImage,
} from './api.js';
import {
  AVATAR_COLORS,
  normalizeAvatarColor,
  applyAvatarElement,
} from './utils.js';

const MAX_PROFILE_IMAGE_BYTES = 10 * 1024 * 1024;

export function buildProfilePanel(session, handlers) {
  const panel = document.createElement('section');
  panel.className = 'admin-panel';

  const header = document.createElement('div');
  header.className = 'admin-panel-header';
  const titleWrap = document.createElement('div');
  const title = document.createElement('h2');
  title.id = 'admin-profile-heading';
  title.className = 'admin-panel-title';
  title.textContent = '个人资料与头像';
  const desc = document.createElement('p');
  desc.className = 'admin-panel-desc';
  desc.textContent = '修改显示昵称、头像颜色或上传头像图片（JPEG / PNG / WebP，不超过 10 MiB），变更会同步至客户端。';
  titleWrap.append(title, desc);
  header.appendChild(titleWrap);

  const layout = document.createElement('div');
  layout.className = 'admin-profile-layout';

  // Avatar preview + upload controls
  const avatarBox = document.createElement('div');
  avatarBox.className = 'admin-profile-avatar-box';

  const avatarPreview = document.createElement('div');
  avatarPreview.id = 'admin-profile-avatar-preview';
  avatarPreview.className = 'user-avatar admin-profile-avatar';
  avatarPreview.setAttribute('aria-hidden', 'true');

  const avatarActions = document.createElement('div');
  avatarActions.className = 'admin-profile-avatar-actions';

  const fileLabel = document.createElement('label');
  fileLabel.htmlFor = 'admin-profile-avatar-input';
  fileLabel.className = 'admin-profile-file-label';
  fileLabel.textContent = '选择头像图片';

  const avatarInput = document.createElement('input');
  avatarInput.id = 'admin-profile-avatar-input';
  avatarInput.name = 'avatarFile';
  avatarInput.type = 'file';
  avatarInput.accept = 'image/jpeg,image/png,image/webp';
  avatarInput.className = 'admin-profile-file-input';

  const avatarBtnRow = document.createElement('div');
  avatarBtnRow.className = 'admin-profile-btn-row';

  const uploadBtn = document.createElement('button');
  uploadBtn.type = 'button';
  uploadBtn.className = 'btn btn-primary btn-sm';
  uploadBtn.textContent = '上传头像';
  uploadBtn.addEventListener('click', () => handlers.onUploadAvatar(session));

  const deleteAvatarBtn = document.createElement('button');
  deleteAvatarBtn.type = 'button';
  deleteAvatarBtn.className = 'btn btn-danger btn-sm';
  deleteAvatarBtn.textContent = '删除头像';
  deleteAvatarBtn.addEventListener('click', () => handlers.onDeleteAvatar(session));

  avatarBtnRow.append(uploadBtn, deleteAvatarBtn);

  const avatarHint = document.createElement('p');
  avatarHint.className = 'admin-profile-hint';
  avatarHint.textContent = '支持 JPG、PNG、WebP 格式，最大 10 MiB。';

  avatarActions.append(fileLabel, avatarInput, avatarBtnRow, avatarHint);
  avatarBox.append(avatarPreview, avatarActions);

  // Profile form
  const form = document.createElement('form');
  form.className = 'admin-profile-form';
  form.setAttribute('aria-labelledby', 'admin-profile-heading');
  form.addEventListener('submit', (e) => {
    e.preventDefault();
    handlers.onSaveProfile(session);
  });

  const nameField = document.createElement('div');
  nameField.className = 'admin-profile-field';
  const nameLabel = document.createElement('label');
  nameLabel.htmlFor = 'admin-profile-name-input';
  nameLabel.textContent = '昵称';
  const nameInput = document.createElement('input');
  nameInput.id = 'admin-profile-name-input';
  nameInput.name = 'name';
  nameInput.type = 'text';
  nameInput.autocomplete = 'name';
  nameInput.placeholder = '留空则回退显示邮箱前缀';
  nameInput.className = 'admin-input';
  nameField.append(nameLabel, nameInput);

  const colorFieldset = document.createElement('fieldset');
  colorFieldset.className = 'admin-avatar-color-fieldset';
  const colorLegend = document.createElement('legend');
  colorLegend.textContent = '头像颜色';
  colorFieldset.appendChild(colorLegend);

  const swatchGrid = document.createElement('div');
  swatchGrid.className = 'admin-avatar-swatches';
  const colorRadios = new Map();

  for (const c of AVATAR_COLORS) {
    const id = `admin-avatar-color-${c.id}`;
    const label = document.createElement('label');
    label.className = 'admin-avatar-swatch';
    label.htmlFor = id;

    const radio = document.createElement('input');
    radio.type = 'radio';
    radio.id = id;
    radio.name = 'avatarColor';
    radio.value = c.id;
    radio.addEventListener('change', () => {
      const user = handlers.getUser?.();
      if (user && !user.profileImagePath) {
        applyAvatarElement(
          avatarPreview,
          { ...user, avatarColor: c.id },
          nameInput.value.trim() || user.email?.split('@')[0] || 'U',
        );
      }
    });

    const dot = document.createElement('span');
    dot.className = `admin-avatar-swatch-dot avatar-color-${c.id}`;
    dot.setAttribute('aria-hidden', 'true');

    const text = document.createElement('span');
    text.textContent = c.label;

    label.append(radio, dot, text);
    swatchGrid.appendChild(label);
    colorRadios.set(c.id, radio);
  }
  colorFieldset.appendChild(swatchGrid);

  const footer = document.createElement('div');
  footer.className = 'admin-profile-form-footer';
  const saveBtn = document.createElement('button');
  saveBtn.type = 'submit';
  saveBtn.className = 'btn btn-primary btn-sm';
  saveBtn.textContent = '保存资料';

  const statusMsg = document.createElement('span');
  statusMsg.className = 'admin-profile-status';
  statusMsg.setAttribute('role', 'status');
  statusMsg.setAttribute('aria-live', 'polite');

  footer.append(saveBtn, statusMsg);
  form.append(nameField, colorFieldset, footer);

  layout.append(avatarBox, form);
  panel.append(header, layout);

  return {
    profilePanel: panel,
    profileAvatarPreview: avatarPreview,
    profileAvatarInput: avatarInput,
    profileUploadBtn: uploadBtn,
    profileDeleteAvatarBtn: deleteAvatarBtn,
    profileNameInput: nameInput,
    profileColorRadios: colorRadios,
    profileSaveBtn: saveBtn,
    profileStatusMsg: statusMsg,
  };
}

export function syncProfilePanel(els, user) {
  if (!els?.profilePanel || !user) return;
  const displayName = user.name || user.email?.split('@')[0] || '用户';
  els.profileNameInput.value = user.name || '';
  const color = normalizeAvatarColor(user.avatarColor);
  const radio = els.profileColorRadios.get(color);
  if (radio) radio.checked = true;
  applyAvatarElement(els.profileAvatarPreview, user, displayName);
  els.profileDeleteAvatarBtn.disabled = !user.profileImagePath;
}

export async function submitSaveProfile(ctx, session) {
  const els = session?.els;
  if (!els || !ctx.isSessionActive(session)) return;
  const nameVal = els.profileNameInput.value.trim();
  let selectedColor = 'primary';
  for (const [id, radio] of els.profileColorRadios.entries()) {
    if (radio.checked) {
      selectedColor = id;
      break;
    }
  }

  els.profileSaveBtn.disabled = true;
  els.profileStatusMsg.textContent = '正在保存…';
  els.profileStatusMsg.classList.remove('is-error');
  try {
    const updated = await updateMe({
      name: nameVal === '' ? null : nameVal,
      avatarColor: selectedColor,
    });
    if (!ctx.isSessionActive(session)) return;
    ctx.onUserUpdate(updated);
    syncProfilePanel(els, updated);
    els.profileStatusMsg.textContent = '资料已保存';
    ctx.toast('个人资料已更新');
  } catch (err) {
    if (!ctx.isSessionActive(session)) return;
    els.profileStatusMsg.textContent = err.message || '保存失败';
    els.profileStatusMsg.classList.add('is-error');
    ctx.toast(err.message || '保存个人资料失败', 'error');
  } finally {
    if (ctx.isSessionActive(session)) {
      els.profileSaveBtn.disabled = false;
    }
  }
}

export async function submitUploadAvatar(ctx, session) {
  const els = session?.els;
  if (!els || !ctx.isSessionActive(session)) return;
  const file = els.profileAvatarInput.files?.[0];
  if (!file) {
    els.profileStatusMsg.textContent = '请先选择要上传的图片文件';
    els.profileStatusMsg.classList.add('is-error');
    els.profileAvatarInput.focus();
    return;
  }
  if (file.size > MAX_PROFILE_IMAGE_BYTES) {
    els.profileStatusMsg.textContent = '头像文件不能超过 10 MiB';
    els.profileStatusMsg.classList.add('is-error');
    return;
  }

  els.profileUploadBtn.disabled = true;
  els.profileDeleteAvatarBtn.disabled = true;
  els.profileStatusMsg.textContent = '正在上传头像…';
  els.profileStatusMsg.classList.remove('is-error');
  try {
    const res = await uploadProfileImage(file);
    if (!ctx.isSessionActive(session)) return;
    els.profileAvatarInput.value = '';
    const current = ctx.getUser() || {};
    const updated = {
      ...current,
      profileImagePath: res.profileImagePath,
      profileChangedAt: res.profileChangedAt,
    };
    ctx.onUserUpdate(updated);
    syncProfilePanel(els, updated);
    els.profileStatusMsg.textContent = '头像已更新';
    ctx.toast('头像已上传');
  } catch (err) {
    if (!ctx.isSessionActive(session)) return;
    els.profileStatusMsg.textContent = err.message || '头像上传失败';
    els.profileStatusMsg.classList.add('is-error');
    ctx.toast(err.message || '头像上传失败', 'error');
  } finally {
    if (ctx.isSessionActive(session)) {
      els.profileUploadBtn.disabled = false;
      els.profileDeleteAvatarBtn.disabled = !ctx.getUser()?.profileImagePath;
    }
  }
}

export async function submitDeleteAvatar(ctx, session) {
  const els = session?.els;
  if (!els || !ctx.isSessionActive(session)) return;
  const user = ctx.getUser();
  if (!user?.profileImagePath) return;

  els.profileUploadBtn.disabled = true;
  els.profileDeleteAvatarBtn.disabled = true;
  els.profileStatusMsg.textContent = '正在删除头像…';
  els.profileStatusMsg.classList.remove('is-error');
  try {
    await deleteProfileImage();
    if (!ctx.isSessionActive(session)) return;
    const updated = {
      ...user,
      profileImagePath: null,
      profileChangedAt: new Date().toISOString(),
    };
    ctx.onUserUpdate(updated);
    syncProfilePanel(els, updated);
    els.profileStatusMsg.textContent = '头像已删除';
    ctx.toast('头像已删除');
  } catch (err) {
    if (!ctx.isSessionActive(session)) return;
    els.profileStatusMsg.textContent = err.message || '头像删除失败';
    els.profileStatusMsg.classList.add('is-error');
    ctx.toast(err.message || '头像删除失败', 'error');
  } finally {
    if (ctx.isSessionActive(session)) {
      els.profileUploadBtn.disabled = false;
      els.profileDeleteAvatarBtn.disabled = !ctx.getUser()?.profileImagePath;
    }
  }
}
