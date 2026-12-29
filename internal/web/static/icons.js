const SVG_NS = 'http://www.w3.org/2000/svg';

// Static SVG path definitions (Lucide-style strokes, zero dynamic interpolation).
const ICONS = {
  photos: {
    paths: [
      ['rect', { x: 3, y: 3, width: 18, height: 18, rx: 2 }],
      ['circle', { cx: 9, cy: 9, r: 2 }],
      ['path', { d: 'm21 15-3.09-3.09a2 2 0 0 0-2.82 0L6 21' }],
    ],
  },
  albums: {
    paths: [
      ['path', { d: 'M4 19.5v-15A2.5 2.5 0 0 1 6.5 2H20v20H6.5a2.5 2.5 0 0 1 0-5H20' }],
      ['circle', { cx: 12, cy: 8.5, r: 1.5 }],
      ['path', { d: 'm17 13-3-3-3.5 3.5' }],
    ],
  },
  archive: {
    paths: [
      ['rect', { x: 2, y: 3, width: 20, height: 5, rx: 1 }],
      ['path', { d: 'M4 8v11a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8' }],
      ['line', { x1: 10, y1: 12, x2: 14, y2: 12 }],
    ],
  },
  archiveRestore: {
    paths: [
      ['rect', { x: 2, y: 3, width: 20, height: 5, rx: 1 }],
      ['path', { d: 'M4 8v11a2 2 0 0 0 2 2h2' }],
      ['path', { d: 'M20 8v11a2 2 0 0 1-2 2h-2' }],
      ['path', { d: 'm9 15 3-3 3 3' }],
      ['line', { x1: 12, y1: 12, x2: 12, y2: 21 }],
    ],
  },
  plus: {
    paths: [
      ['line', { x1: 12, y1: 5, x2: 12, y2: 19 }],
      ['line', { x1: 5, y1: 12, x2: 19, y2: 12 }],
    ],
  },
  edit: {
    paths: [
      ['path', { d: 'M12 20h9' }],
      ['path', { d: 'M16.5 3.5a2.12 2.12 0 1 1 3 3L7 19l-4 1 1-4Z' }],
    ],
  },
  folder: {
    paths: [
      ['path', { d: 'M4 20h16a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.93a2 2 0 0 1-1.66-.9l-.82-1.2A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13c0 1.1.9 2 2 2Z' }],
    ],
  },
  folderMinus: {
    paths: [
      ['path', { d: 'M4 20h16a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.93a2 2 0 0 1-1.66-.9l-.82-1.2A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13c0 1.1.9 2 2 2Z' }],
      ['line', { x1: 9, y1: 13, x2: 15, y2: 13 }],
    ],
  },
  cover: {
    paths: [
      ['rect', { x: 3, y: 3, width: 18, height: 18, rx: 2 }],
      ['polygon', { points: '12 7 13.5 10.2 17 10.7 14.5 13.1 15.1 16.6 12 14.9 8.9 16.6 9.5 13.1 7 10.7 10.5 10.2 12 7' }],
    ],
  },
  heart: {
    paths: [
      ['path', { d: 'M19 14c1.49-1.46 3-3.21 3-5.5A5.5 5.5 0 0 0 16.5 3c-1.76 0-3 .5-4.5 2-1.5-1.5-2.74-2-4.5-2A5.5 5.5 0 0 0 2 8.5c0 2.3 1.5 4.05 3 5.5l7 7Z' }],
    ],
  },
  heartFilled: {
    fill: 'currentColor',
    stroke: 'none',
    paths: [
      ['path', { d: 'M12 21.35l-1.45-1.32C5.4 15.36 2 12.28 2 8.5A5.5 5.5 0 0 1 7.5 3c1.74 0 3.41.81 4.5 2.09A6 6 0 0 1 16.5 3 5.5 5.5 0 0 1 22 8.5c0 3.78-3.4 6.86-8.55 11.54L12 21.35z' }],
    ],
  },
  settings: {
    paths: [
      ['circle', { cx: 12, cy: 12, r: 3 }],
      ['path', { d: 'M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 1 1-4 0v-.09a1.65 1.65 0 0 0-1-1.51 1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 1 1 0-4h.09a1.65 1.65 0 0 0 1.51-1 1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33H9a1.65 1.65 0 0 0 1-1.51V3a2 2 0 1 1 4 0v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82V9c.26.6.85 1 1.51 1H21a2 2 0 1 1 0 4h-.09c-.66 0-1.25.4-1.51 1Z' }],
    ],
  },
  logout: {
    paths: [
      ['path', { d: 'M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4' }],
      ['polyline', { points: '16 17 21 12 16 7' }],
      ['line', { x1: 21, y1: 12, x2: 9, y2: 12 }],
    ],
  },
  menu: {
    paths: [
      ['line', { x1: 4, y1: 6, x2: 20, y2: 6 }],
      ['line', { x1: 4, y1: 12, x2: 20, y2: 12 }],
      ['line', { x1: 4, y1: 18, x2: 20, y2: 18 }],
    ],
  },
  close: {
    paths: [
      ['line', { x1: 18, y1: 6, x2: 6, y2: 18 }],
      ['line', { x1: 6, y1: 6, x2: 18, y2: 18 }],
    ],
  },
  sun: {
    paths: [
      ['circle', { cx: 12, cy: 12, r: 4 }],
      ['path', { d: 'M12 2v2M12 20v2M4.93 4.93l1.41 1.41M17.66 17.66l1.41 1.41M2 12h2M20 12h2M6.34 17.66l-1.41 1.41M19.07 4.93l-1.41 1.41' }],
    ],
  },
  moon: {
    paths: [
      ['path', { d: 'M21 12.79A9 9 0 1 1 11.21 3 7 7 0 0 0 21 12.79z' }],
    ],
  },
  check: {
    paths: [
      ['polyline', { points: '20 6 9 17 4 12' }],
    ],
  },
  copy: {
    paths: [
      ['rect', { x: 9, y: 9, width: 13, height: 13, rx: 2 }],
      ['path', { d: 'M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1' }],
    ],
  },
  play: {
    fill: 'currentColor',
    stroke: 'none',
    paths: [
      ['path', { d: 'M8 5v14l11-7z' }],
    ],
  },
  trash: {
    paths: [
      ['polyline', { points: '3 6 5 6 21 6' }],
      ['path', { d: 'M19 6l-1 14a2 2 0 0 1-2 2H8a2 2 0 0 1-2-2L5 6' }],
      ['path', { d: 'M10 11v6M14 11v6' }],
      ['path', { d: 'M9 6V4a1 1 0 0 1 1-1h4a1 1 0 0 1 1 1v2' }],
    ],
  },
  heartOff: {
    paths: [
      ['path', { d: 'M2 2l20 20' }],
      ['path', { d: 'M16.5 16.5 12 21l-7-7c-1.5-1.45-3-3.2-3-5.5a5.5 5.5 0 0 1 2.11-4.35' }],
      ['path', { d: 'M8.76 3.1c1.15.22 2.13.78 3.24 1.9 1.5-1.5 2.74-2 4.5-2A5.5 5.5 0 0 1 22 8.5c0 2.12-1.3 3.78-2.67 5.17' }],
    ],
  },
  arrowLeft: {
    paths: [
      ['line', { x1: 19, y1: 12, x2: 5, y2: 12 }],
      ['polyline', { points: '12 19 5 12 12 5' }],
    ],
  },
  chevronLeft: {
    paths: [
      ['polyline', { points: '15 18 9 12 15 6' }],
    ],
  },
  chevronRight: {
    paths: [
      ['polyline', { points: '9 18 15 12 9 6' }],
    ],
  },
  download: {
    paths: [
      ['path', { d: 'M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4' }],
      ['polyline', { points: '7 10 12 15 17 10' }],
      ['line', { x1: 12, y1: 15, x2: 12, y2: 3 }],
    ],
  },
  info: {
    paths: [
      ['circle', { cx: 12, cy: 12, r: 10 }],
      ['line', { x1: 12, y1: 16, x2: 12, y2: 12 }],
      ['line', { x1: 12, y1: 8, x2: 12.01, y2: 8 }],
    ],
  },
  refresh: {
    paths: [
      ['path', { d: 'M21 12a9 9 0 1 1-2.64-6.36L21 8' }],
      ['polyline', { points: '21 3 21 8 16 8' }],
    ],
  },
  restore: {
    paths: [
      ['path', { d: 'M3 12a9 9 0 1 0 3-6.7L3 8' }],
      ['polyline', { points: '3 3 3 8 8 8' }],
    ],
  },
  shield: {
    paths: [
      ['path', { d: 'M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z' }],
    ],
  },
  search: {
    paths: [
      ['circle', { cx: 11, cy: 11, r: 8 }],
      ['line', { x1: 21, y1: 21, x2: 16.65, y2: 16.65 }],
    ],
  },
  sliders: {
    paths: [
      ['line', { x1: 4, y1: 21, x2: 4, y2: 14 }],
      ['line', { x1: 4, y1: 10, x2: 4, y2: 3 }],
      ['line', { x1: 12, y1: 21, x2: 12, y2: 12 }],
      ['line', { x1: 12, y1: 8, x2: 12, y2: 3 }],
      ['line', { x1: 20, y1: 21, x2: 20, y2: 16 }],
      ['line', { x1: 20, y1: 12, x2: 20, y2: 3 }],
      ['line', { x1: 1, y1: 14, x2: 7, y2: 14 }],
      ['line', { x1: 9, y1: 8, x2: 15, y2: 8 }],
      ['line', { x1: 17, y1: 16, x2: 23, y2: 16 }],
    ],
  },
  live: {
    paths: [
      ['circle', { cx: 12, cy: 12, r: 9, 'stroke-dasharray': '3 3' }],
      ['circle', { cx: 12, cy: 12, r: 4.5 }],
    ],
  },
  volumeOn: {
    paths: [
      ['polygon', { points: '11 5 6 9 2 9 2 15 6 15 11 19 11 5' }],
      ['path', { d: 'M15.54 8.46a5 5 0 0 1 0 7.07' }],
      ['path', { d: 'M19.07 4.93a10 10 0 0 1 0 14.14' }],
    ],
  },
  volumeOff: {
    paths: [
      ['polygon', { points: '11 5 6 9 2 9 2 15 6 15 11 19 11 5' }],
      ['line', { x1: 22, y1: 9, x2: 16, y2: 15 }],
      ['line', { x1: 16, y1: 9, x2: 22, y2: 15 }],
    ],
  },
  upload: {
    paths: [
      ['path', { d: 'M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4' }],
      ['polyline', { points: '17 8 12 3 7 8' }],
      ['line', { x1: 12, y1: 3, x2: 12, y2: 15 }],
    ],
  },
  chevronDown: {
    paths: [
      ['polyline', { points: '6 9 12 15 18 9' }],
    ],
  },
  chevronUp: {
    paths: [
      ['polyline', { points: '18 15 12 9 6 15' }],
    ],
  },
  share: {
    paths: [
      ['circle', { cx: 18, cy: 5, r: 3 }],
      ['circle', { cx: 6, cy: 12, r: 3 }],
      ['circle', { cx: 18, cy: 19, r: 3 }],
      ['line', { x1: 8.59, y1: 13.51, x2: 15.42, y2: 17.49 }],
      ['line', { x1: 15.41, y1: 6.51, x2: 8.59, y2: 10.49 }],
    ],
  },
  link: {
    paths: [
      ['path', { d: 'M10 13a5 5 0 0 0 7.54.54l3-3a5 5 0 0 0-7.07-7.07l-1.72 1.71' }],
      ['path', { d: 'M14 11a5 5 0 0 0-7.54-.54l-3 3a5 5 0 0 0 7.07 7.07l1.71-1.71' }],
    ],
  },
  lock: {
    paths: [
      ['rect', { x: 3, y: 11, width: 18, height: 11, rx: 2 }],
      ['path', { d: 'M7 11V7a5 5 0 0 1 10 0v4' }],
    ],
  },
  unlock: {
    paths: [
      ['rect', { x: 3, y: 11, width: 18, height: 11, rx: 2 }],
      ['path', { d: 'M7 11V7a5 5 0 0 1 9.9-1' }],
    ],
  },
  eye: {
    paths: [
      ['path', { d: 'M2 12s3-7 10-7 10 7 10 7-3 7-10 7-10-7-10-7Z' }],
      ['circle', { cx: 12, cy: 12, r: 3 }],
    ],
  },
  eyeOff: {
    paths: [
      ['path', { d: 'M9.88 9.88a3 3 0 1 0 4.24 4.24' }],
      ['path', { d: 'M10.73 5.08A10.43 10.43 0 0 1 12 5c7 0 10 7 10 7a13.16 13.16 0 0 1-1.67 2.68' }],
      ['path', { d: 'M6.61 6.61A13.526 13.526 0 0 0 2 12s3 7 10 7a9.74 9.74 0 0 0 5.39-1.61' }],
      ['line', { x1: 2, y1: 2, x2: 22, y2: 22 }],
    ],
  },
  qr: {
    paths: [
      ['rect', { x: 3, y: 3, width: 7, height: 7, rx: 1 }],
      ['rect', { x: 14, y: 3, width: 7, height: 7, rx: 1 }],
      ['rect', { x: 3, y: 14, width: 7, height: 7, rx: 1 }],
      ['path', { d: 'M14 14h3v3h-3zM20 14h1v1h-1zM14 20h1v1h-1zM18 18h3v3h-3z' }],
    ],
  },
  layers: {
    paths: [
      ['polygon', { points: '12 2 2 7 12 12 22 7 12 2' }],
      ['polyline', { points: '2 17 12 22 22 17' }],
      ['polyline', { points: '2 12 12 17 22 12' }],
    ],
  },
  tag: {
    paths: [
      ['path', { d: 'M12 2H2v10l9.29 9.29a1 1 0 0 0 1.42 0l8.58-8.58a1 1 0 0 0 0-1.42Z' }],
      ['circle', { cx: 7, cy: 7, r: 1.5, fill: 'currentColor', stroke: 'none' }],
    ],
  },
  map: {
    paths: [
      ['polygon', { points: '3 6 9 3 15 6 21 3 21 18 15 21 9 18 3 21' }],
      ['line', { x1: 9, y1: 3, x2: 9, y2: 18 }],
      ['line', { x1: 15, y1: 6, x2: 15, y2: 21 }],
    ],
  },
  mapPin: {
    paths: [
      ['path', { d: 'M20 10c0 6-8 12-8 12s-8-6-8-12a8 8 0 0 1 16 0Z' }],
      ['circle', { cx: 12, cy: 10, r: 3 }],
    ],
  },
  key: {
    paths: [
      ['circle', { cx: 7.5, cy: 15.5, r: 5.5 }],
      ['path', { d: 'm21 2-9.6 9.6' }],
      ['path', { d: 'm15.5 7.5 3 3L22 7l-3-3' }],
    ],
  },
};

export function icon(name, size = 18) {
  const def = ICONS[name];
  const svg = document.createElementNS(SVG_NS, 'svg');
  svg.setAttribute('viewBox', '0 0 24 24');
  svg.setAttribute('width', String(size));
  svg.setAttribute('height', String(size));
  svg.setAttribute('aria-hidden', 'true');
  svg.setAttribute('fill', def?.fill || 'none');
  svg.setAttribute('stroke', def?.stroke || 'currentColor');
  svg.setAttribute('stroke-width', '2');
  svg.setAttribute('stroke-linecap', 'round');
  svg.setAttribute('stroke-linejoin', 'round');
  svg.classList.add('icon');

  if (def) {
    for (const [tag, attrs] of def.paths) {
      const el = document.createElementNS(SVG_NS, tag);
      for (const [k, v] of Object.entries(attrs)) {
        el.setAttribute(k, String(v));
      }
      svg.appendChild(el);
    }
  }
  return svg;
}
