'use strict';

// Log text is untrusted: it only ever reaches the DOM through textContent.

const LEVELS = ['TRACE', 'DEBUG', 'INFO', 'WARN', 'ERROR', 'FATAL', 'UNKNOWN'];
const LEVEL_LABEL = { UNKNOWN: '레벨 없음' };
const PAGE = 500;

const $ = (sel) => document.querySelector(sel);

const state = {
  files: [],
  excluded: new Set(), // file ids the user unchecked
  query: null,         // last query sent, reused by "더 보기"
  shown: 0,
  seq: 0,              // drops responses that a newer search has overtaken
  ai: false,           // server has a model configured
  askCtrl: null,       // aborts the running AI request
};

function el(tag, attrs = {}, ...children) {
  const node = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (k === 'class') node.className = v;
    else if (k in node) node[k] = v;
    else node.setAttribute(k, v);
  }
  for (const c of children) node.append(c);
  return node;
}

// busy shows a spinner and text in the header until the returned function
// is called. It waits 300 ms first, so quick requests do not flicker.
const pending = new Map();
function busy(text) {
  const key = Symbol();
  const timer = setTimeout(() => { pending.set(key, text); showBusy(); }, 300);
  return () => { clearTimeout(timer); pending.delete(key); showBusy(); };
}
function showBusy() {
  const texts = [...pending.values()];
  $('#busy').hidden = texts.length === 0;
  $('#busy-text').textContent = texts[texts.length - 1] || '';
}

async function api(path, options = {}, busyText = '처리 중…') {
  const done = busy(busyText);
  try {
    return await request(path, options);
  } finally {
    done();
  }
}

async function request(path, options) {
  const res = await fetch(path, options);
  if (res.status === 204) return null;
  let body = null;
  try { body = await res.json(); } catch { /* not JSON */ }
  if (!res.ok) throw new Error((body && body.error) || `요청 실패 (${res.status})`);
  return body;
}

function setStatus(node, text, isError = false) {
  node.textContent = text;
  node.classList.toggle('error', isError);
}

function formatBytes(n) {
  const units = ['B', 'KB', 'MB', 'GB'];
  let i = 0;
  while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
  return `${n.toFixed(i ? 1 : 0)} ${units[i]}`;
}

// ---- Upload ----

async function upload(fileList) {
  const files = [...fileList];
  if (files.length === 0) return;
  const status = $('#upload-status');
  const total = files.reduce((s, f) => s + f.size, 0);
  setStatus(status, `${files.length}개 파일 (${formatBytes(total)}) 분석 중…`);

  const form = new FormData();
  for (const f of files) form.append('files', f, f.name);
  try {
    const added = await api('/api/files', { method: 'POST', body: form }, '로그 분석 중…');
    setStatus(status, `${added.length}개 파일을 올렸습니다: ${added.map((f) => f.name).join(', ')}`);
    await refreshFiles();
    await runSearch();
  } catch (err) {
    setStatus(status, `업로드 실패: ${err.message}`, true);
  }
}

function setupUpload() {
  const drop = $('#drop');
  const input = $('#file-input');
  input.addEventListener('change', () => { upload(input.files); input.value = ''; });
  drop.addEventListener('dragover', (e) => { e.preventDefault(); drop.classList.add('over'); });
  drop.addEventListener('dragleave', () => drop.classList.remove('over'));
  drop.addEventListener('drop', (e) => {
    e.preventDefault();
    drop.classList.remove('over');
    upload(e.dataTransfer.files);
  });
}

// ---- Files ----

async function refreshFiles() {
  state.files = await api('/api/files');
  const ids = new Set(state.files.map((f) => f.id));
  for (const id of state.excluded) if (!ids.has(id)) state.excluded.delete(id);
  renderFiles();
}

function levelSummary(counts) {
  const cell = el('td', { class: 'levels-cell' });
  for (const l of LEVELS) {
    if (counts[l]) cell.append(el('span', { class: `lvl lvl-${l}` }, `${LEVEL_LABEL[l] || l} ${counts[l]}`));
  }
  return cell;
}

function renderFiles() {
  const has = state.files.length > 0;
  $('#files-section').hidden = !has;
  $('#filters').hidden = !has;
  $('#ask-section').hidden = !has || !state.ai;
  if (!has) $('#results-section').hidden = true;

  const tbody = $('#files tbody');
  tbody.replaceChildren();
  for (const f of state.files) {
    const check = el('input', { type: 'checkbox', checked: !state.excluded.has(f.id) });
    check.setAttribute('aria-label', `${f.name} 포함`);
    check.addEventListener('change', () => {
      if (check.checked) state.excluded.delete(f.id); else state.excluded.add(f.id);
      syncAllCheckbox();
      runSearch();
    });
    const del = el('button', { type: 'button' }, '삭제');
    del.addEventListener('click', () => deleteFile(f));
    const range = f.first ? `${f.first} ~ ${f.last}` : '시각 정보 없음';
    tbody.append(el('tr', {},
      el('td', {}, check),
      el('td', { title: formatBytes(f.size) }, f.name),
      el('td', { class: 'num' }, f.lines.toLocaleString()),
      el('td', { class: 'num' }, f.entries.toLocaleString()),
      el('td', {}, range),
      levelSummary(f.levelCounts),
      el('td', {}, del),
    ));
  }
  syncAllCheckbox();
}

function syncAllCheckbox() {
  const all = $('#files-all');
  const n = state.excluded.size;
  all.checked = n === 0;
  all.indeterminate = n > 0 && n < state.files.length;
}

async function deleteFile(f) {
  if (!confirm(`${f.name} 파일을 목록에서 지울까요?`)) return;
  try {
    await api(`/api/files/${encodeURIComponent(f.id)}`, { method: 'DELETE' });
  } catch (err) {
    setStatus($('#upload-status'), `삭제 실패: ${err.message}`, true);
  }
  await refreshFiles();
  if (state.files.length) await runSearch();
}

// ---- Search ----

function setupLevels() {
  const box = $('#levels');
  for (const l of LEVELS) {
    const check = el('input', { type: 'checkbox', checked: true, value: l });
    check.addEventListener('change', () => runSearch());
    box.append(el('label', { class: 'lvl-toggle' },
      check,
      el('span', { class: `lvl lvl-${l}` }, LEVEL_LABEL[l] || l),
      el('span', { class: 'count', id: `count-${l}` }, '')));
  }
}

function buildQuery() {
  const checked = [...document.querySelectorAll('#levels input:checked')].map((c) => c.value);
  const included = state.files.filter((f) => !state.excluded.has(f.id)).map((f) => f.id);
  return {
    // Empty lists mean "all" to the server.
    files: state.excluded.size ? included : [],
    levels: checked.length === LEVELS.length ? [] : checked,
    from: withSeconds($('#from').value),
    to: withSeconds($('#to').value),
    text: $('#text').value,
    regex: $('#regex').checked,
    caseSensitive: $('#case').checked,
    wholeWord: $('#word').checked,
  };
}

// Browsers drop ":00" seconds from datetime-local values ("06:10" for
// 06:10:00). Put them back so the server does not read a whole minute.
function withSeconds(v) {
  return /T\d\d:\d\d$/.test(v) ? `${v}:00` : v;
}

async function runSearch(append = false) {
  const summary = $('#summary');
  $('#results-section').hidden = false;

  if (!append) {
    const q = buildQuery();
    if (state.files.length && state.excluded.size === state.files.length) {
      showEmpty('파일을 하나 이상 선택하세요');
      return;
    }
    if (document.querySelectorAll('#levels input:checked').length === 0) {
      showEmpty('레벨을 하나 이상 선택하세요');
      return;
    }
    state.query = q;
    state.shown = 0;
  }
  if (!state.query) return;
  const seq = ++state.seq;

  try {
    const res = await api('/api/search', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ ...state.query, offset: state.shown, limit: PAGE }),
    }, '검색 중…');
    if (seq !== state.seq) return;
    renderHits(res.hits, append);
    state.shown += res.hits.length;
    for (const l of LEVELS) $(`#count-${l}`).textContent = `(${(res.levelCounts[l] || 0).toLocaleString()})`;
    setStatus(summary, res.total === 0
      ? '일치하는 로그가 없습니다'
      : `${res.total.toLocaleString()}건 중 ${state.shown.toLocaleString()}건 표시`);
    $('#more').hidden = state.shown >= res.total;
    $('#export').hidden = res.total === 0;
    if (!append) showCauses(state.query, seq);
  } catch (err) {
    if (seq !== state.seq) return;
    setStatus(summary, err.message, true);
    if (!append) $('#results tbody').replaceChildren();
    $('#more').hidden = true;
  }
}

function showEmpty(message) {
  state.seq++;
  $('#export').hidden = true;
  $('#causes').hidden = true;
  state.query = null;
  for (const l of LEVELS) $(`#count-${l}`).textContent = '';
  setStatus($('#summary'), message, true);
  $('#results tbody').replaceChildren();
  $('#more').hidden = true;
}

// highlight splits text at the given UTF-16 ranges and wraps matches in <mark>.
function highlight(text, ranges) {
  const frag = document.createDocumentFragment();
  let pos = 0;
  for (const [start, end] of ranges || []) {
    if (start < pos || end <= start) continue;
    frag.append(text.slice(pos, start), el('mark', {}, text.slice(start, end)));
    pos = end;
  }
  frag.append(text.slice(pos));
  return frag;
}

function renderHits(hits, append) {
  const tbody = $('#results tbody');
  if (!append) tbody.replaceChildren();
  tbody.append(clickableRows(hits, (h) => highlight(h.message, h.highlights)));
}

// clickableRows builds result rows that open their context on click or Enter.
function clickableRows(hits, message) {
  const rows = document.createDocumentFragment();
  for (const h of hits) {
    const tr = hitRow(h, message(h));
    tr.classList.add('hit');
    tr.tabIndex = 0;
    tr.title = '앞뒤 로그 보기';
    tr.addEventListener('click', () => toggleContext(tr, h));
    tr.addEventListener('keydown', (e) => { if (e.key === 'Enter') toggleContext(tr, h); });
    rows.append(tr);
  }
  return rows;
}

// showCauses lists rare lines around the searched time range. It needs a
// time range: without one there is no incident to look before.
async function showCauses(q, seq) {
  const box = $('#causes');
  const tbody = $('#cause-table tbody');
  box.hidden = !(q.from || q.to);
  tbody.replaceChildren();
  if (box.hidden) return;
  const status = $('#causes-status');
  setStatus(status, '찾는 중…');
  try {
    const causes = await api('/api/causes', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(q),
    }, '원인 후보 찾는 중…');
    if (seq !== state.seq) return;
    setStatus(status, causes.length ? '' : '드문 로그가 없습니다');
    tbody.append(clickableRows(causes, (c) => {
      const frag = document.createDocumentFragment();
      frag.append(el('span', { class: 'reason' }, c.reason), c.message);
      return frag;
    }));
  } catch (err) {
    if (seq === state.seq) setStatus(status, err.message, true);
  }
}

function hitRow(h, message) {
  return el('tr', {},
    el('td', { class: 'time' }, h.time || '—'),
    el('td', {}, el('span', { class: `lvl lvl-${h.level}` }, LEVEL_LABEL[h.level] || h.level)),
    el('td', { class: 'where', title: h.file }, `${h.file}:${h.line}`),
    el('td', { class: 'msg' }, message));
}

// toggleContext shows the entries before and after a hit, from its own file, under its row.
async function toggleContext(tr, h) {
  const next = tr.nextElementSibling;
  if (next && next.classList.contains('context')) {
    next.remove();
    tr.classList.remove('open');
    return;
  }
  const cell = el('td', { colSpan: tr.children.length }, '불러오는 중…');
  tr.after(el('tr', { class: 'context' }, cell));
  tr.classList.add('open');
  try {
    const entries = await api(`/api/files/${encodeURIComponent(h.fileId)}/context?line=${h.line}&n=10`, {}, '앞뒤 로그 불러오는 중…');
    const table = el('table', {}, el('tbody', {}, ...entries.map((e) => {
      const row = hitRow(e, e.message);
      if (e.line === h.line) row.classList.add('current');
      return row;
    })));
    cell.replaceChildren(table);
  } catch (err) {
    cell.replaceChildren(el('span', { class: 'error' }, err.message));
  }
}

// exportCSV downloads every hit of the last search, not only the rows shown.
async function exportCSV() {
  if (!state.query) return;
  const btn = $('#export');
  btn.disabled = true;
  const done = busy('CSV 만드는 중…');
  try {
    const res = await fetch('/api/export', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(state.query),
    });
    if (!res.ok) throw new Error((await res.json().catch(() => null))?.error || `저장 실패 (${res.status})`);
    const url = URL.createObjectURL(await res.blob());
    const stamp = new Date().toISOString().slice(0, 19).replace(/[-:T]/g, '');
    el('a', { href: url, download: `log-search-${stamp}.csv` }).click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  } catch (err) {
    setStatus($('#summary'), err.message, true);
  } finally {
    done();
    btn.disabled = false;
  }
}

function setupSearch() {
  $('#search-form').addEventListener('submit', (e) => { e.preventDefault(); runSearch(); });
  $('#more').addEventListener('click', () => runSearch(true));
  $('#export').addEventListener('click', exportCSV);
  for (const id of ['#regex', '#case', '#word', '#from', '#to']) $(id).addEventListener('change', () => runSearch());
  $('#clear-time').addEventListener('click', () => { $('#from').value = ''; $('#to').value = ''; runSearch(); });
  $('#reset').addEventListener('click', () => {
    $('#search-form').reset();
    for (const c of document.querySelectorAll('#levels input')) c.checked = true;
    runSearch();
  });
  $('#files-all').addEventListener('change', (e) => {
    if (e.target.checked) state.excluded.clear();
    else for (const f of state.files) state.excluded.add(f.id);
    renderFiles();
    runSearch();
  });
}

// ---- AI: situation → search form ----

// The AI only fills the search form; the user sees the filters and can edit them.
async function ask() {
  const question = $('#question').value.trim();
  const status = $('#ask-status');
  if (!question) return setStatus(status, '상황을 입력하세요', true);

  const ctrl = new AbortController();
  state.askCtrl = ctrl;
  $('#ask-btn').hidden = true;
  $('#ask-cancel').hidden = false;
  const started = Date.now();
  const tick = () => setStatus(status, `AI가 검색 조건을 만드는 중… ${Math.round((Date.now() - started) / 1000)}초`);
  tick();
  const timer = setInterval(tick, 1000);
  try {
    const f = await api('/api/ask', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ question }),
      signal: ctrl.signal,
    }, 'AI가 검색 조건을 만드는 중…');
    $('#from').value = f.from || '';
    $('#to').value = f.to || '';
    const levels = f.levels && f.levels.length ? new Set(f.levels) : null;
    for (const c of document.querySelectorAll('#levels input')) c.checked = !levels || levels.has(c.value);
    $('#text').value = f.text;
    $('#regex').checked = true;
    $('#case').checked = false;
    $('#word').checked = false;
    setStatus(status, describeFilter(f));
    runSearch();
  } catch (err) {
    setStatus(status, err.name === 'AbortError' ? '취소했습니다' : err.message, err.name !== 'AbortError');
  } finally {
    clearInterval(timer);
    state.askCtrl = null;
    $('#ask-btn').hidden = false;
    $('#ask-cancel').hidden = true;
  }
}

// describeFilter says in one line what the AI put in the form.
function describeFilter(f) {
  const parts = [];
  const t = (v) => v.replace('T', ' ');
  if (f.from || f.to) parts.push(`시간 ${f.from ? t(f.from) : '처음'} ~ ${f.to ? t(f.to) : '끝'}`);
  if (f.levels && f.levels.length) parts.push(`레벨 ${f.levels.join(', ')}`);
  if (f.keywords && f.keywords.length) parts.push(`검색어 ${f.keywords.join(', ')}`);
  let msg = `AI가 채운 조건: ${parts.join(' · ') || '없음'}. 아래에서 고칠 수 있습니다`;
  if (f.dropped && f.dropped.length) msg += ` (로그에 없어 뺀 검색어: ${f.dropped.join(', ')})`;
  return msg;
}

function setupAsk() {
  $('#ask-form').addEventListener('submit', (e) => { e.preventDefault(); ask(); });
  $('#ask-cancel').addEventListener('click', () => state.askCtrl && state.askCtrl.abort());
  $('#question').addEventListener('keydown', (e) => {
    if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) { e.preventDefault(); ask(); }
  });
  api('/api/ai').then((s) => {
    if (!s.enabled) return;
    state.ai = true;
    $('#ask-section').hidden = !state.files.length;
    $('#ask-model').textContent = `모델: ${s.model}`;
    if (s.problem) setStatus($('#ask-status'), s.problem, true);
  }).catch(() => { /* AI is optional */ });
}

setupUpload();
setupLevels();
setupSearch();
setupAsk();
refreshFiles().then(() => { if (state.files.length) runSearch(); })
  .catch((err) => setStatus($('#upload-status'), err.message, true));
