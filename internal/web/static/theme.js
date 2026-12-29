import { icon } from './icons.js';

const STORAGE_KEY = 'color-scheme';
const mediaQuery = window.matchMedia('(prefers-color-scheme: dark)');
const metaEl = document.querySelector('meta[name="color-scheme"]');

function getStoredScheme() {
  try {
    const val = localStorage.getItem(STORAGE_KEY);
    return val === 'light' || val === 'dark' ? val : null;
  } catch {
    return null;
  }
}

function getEffectiveScheme() {
  const stored = getStoredScheme();
  if (stored) return stored;
  return mediaQuery.matches ? 'dark' : 'light';
}

function applyScheme(value) {
  if (metaEl) {
    metaEl.content = value === 'light' || value === 'dark' ? value : 'light dark';
  }
  updateButtons();
}

function updateButtons() {
  const effective = getEffectiveScheme();
  const nextLabel = effective === 'dark' ? '切换为浅色主题' : '切换为深色主题';
  for (const btn of document.querySelectorAll('[data-theme-toggle]')) {
    btn.replaceChildren(icon(effective === 'dark' ? 'sun' : 'moon'));
    btn.setAttribute('aria-label', nextLabel);
    btn.title = nextLabel;
  }
}

function toggleTheme() {
  const target = getEffectiveScheme() === 'dark' ? 'light' : 'dark';
  const system = mediaQuery.matches ? 'dark' : 'light';
  try {
    if (target === system) {
      localStorage.removeItem(STORAGE_KEY);
      applyScheme(null);
    } else {
      localStorage.setItem(STORAGE_KEY, target);
      applyScheme(target);
    }
  } catch {
    applyScheme(target);
  }
}

export function initTheme() {
  applyScheme(getStoredScheme());

  for (const btn of document.querySelectorAll('[data-theme-toggle]')) {
    btn.addEventListener('click', toggleTheme);
  }

  mediaQuery.addEventListener('change', () => {
    if (!getStoredScheme()) updateButtons();
  });

  window.addEventListener('storage', (event) => {
    if (event.key === STORAGE_KEY) {
      applyScheme(getStoredScheme());
    }
  });
}
