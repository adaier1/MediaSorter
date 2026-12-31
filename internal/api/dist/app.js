// MediaSorter WebUI
(function () {
  'use strict';

  const $ = (sel) => document.querySelector(sel);
  const $$ = (sel) => Array.from(document.querySelectorAll(sel));

  // ---------- API ----------
  // 记录最近一次点击的按钮，在请求期间给出即时加载反馈
  let activeBtn = null;
  let activeBtnAt = 0;
  let pendingBtnRequests = 0;
  document.addEventListener('click', (e) => {
    const btn = e.target.closest('.btn');
    activeBtn = btn && !btn.disabled ? btn : null;
    activeBtnAt = activeBtn ? Date.now() : 0;
  }, true);

  async function api(path, opts = {}) {
    const btn = activeBtn && activeBtn.isConnected && Date.now() - activeBtnAt < 250 ? activeBtn : null;
    if (btn) { btn.classList.add('is-loading'); pendingBtnRequests++; }
    try {
      const res = await fetch('/api' + path, {
        method: opts.method || 'GET',
        headers: { 'Content-Type': 'application/json' },
        body: opts.body ? JSON.stringify(opts.body) : undefined,
      });
      const data = await res.json().catch(() => ({}));
      if (res.status === 401 && path !== '/auth/status') showLogin();
      if (!res.ok) throw new Error(data.error || ('HTTP ' + res.status));
      return data;
    } finally {
      if (btn) {
        pendingBtnRequests = Math.max(0, pendingBtnRequests - 1);
        if (!pendingBtnRequests) btn.classList.remove('is-loading');
      }
    }
  }

  function toast(msg, ok = true) {
    const t = $('#toast');
    t.textContent = msg;
    t.className = 'toast ' + (ok ? 'ok' : 'err');
    t.setAttribute('role', ok ? 'status' : 'alert');
    t.classList.remove('hidden');
    clearTimeout(t._timer);
    t._timer = setTimeout(() => t.classList.add('hidden'), 2600);
  }

  // 页内确认弹窗：替代系统 confirm()，风格与 WebUI 统一
  function appConfirm(msg, opts) {
    const o = opts || {};
    return new Promise((resolve) => {
      $('#confirmTitle').textContent = o.title || '确认操作';
      $('#confirmMsg').textContent = msg;
      $('#btnConfirmYes').textContent = o.okText || '确定';
      const done = (v) => {
        $('#modalConfirm')._onCancel = null;
        $('#modalConfirm').classList.add('hidden');
        resolve(v);
      };
      $('#btnConfirmYes').onclick = () => done(true);
      $('#btnConfirmNo').onclick = () => done(false);
      $('#btnConfirmClose').onclick = () => done(false);
      $('#modalConfirm').onclick = (e) => { if (e.target.id === 'modalConfirm') done(false); };
      $('#modalConfirm')._onCancel = () => done(false);
      $('#modalConfirm').classList.remove('hidden');
      $('#btnConfirmNo').focus();
    });
  }

  function esc(s) {    return String(s ?? '').replace(/[&<>"']/g, (c) => ({
      '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
    }[c]));
  }

  // ---------- 视图切换 ----------
  const viewMeta = {
    dashboard: { title: '整理总览', crumb: '总览', sub: '影视文件整理状态一览，扫描、归档与识别尽在掌握。' },
    storages:  { title: '存储后端', crumb: '存储', sub: '管理本地、WebDAV 与 SMB 存储后端。' },
    rules:     { title: '整理规则', crumb: '整理规则', sub: '配置归档路径模板与重名处理策略。' },
    scan:      { title: '扫描与整理', crumb: '扫描与整理', sub: '扫描媒体目录并执行整理归档。' },
    schedule:  { title: '定时任务', crumb: '定时任务', sub: '为每条整理规则配置独立的定时任务，到点只执行所选规则。' },
    ai:        { title: '识别设置', crumb: '识别设置', sub: '配置识别模型、目录名补片名与 TMDB 片名校验。' },
    logs:      { title: '日志', crumb: '日志', sub: '查看系统运行与文件整理日志，最多保留最近 500 条。' },
    settings:  { title: '设置', crumb: '设置', sub: '管理 Web 控制台登录账号与密码。' },
  };
  let currentViewName = 'dashboard';
  function switchView(name) {
    currentViewName = name;
    $$('.view').forEach((v) => v.classList.add('hidden'));
    const el = $('#view-' + name);
    if (el) el.classList.remove('hidden');
    $$('.nav-item').forEach((n) => {
      const active = n.dataset.view === name;
      n.classList.toggle('active', active);
      if (active) n.setAttribute('aria-current', 'page');
      else n.removeAttribute('aria-current');
    });
    const m = viewMeta[name] || { title: name, crumb: name, sub: '' };
    $('#viewTitle').textContent = m.title;
    $('#viewCrumb').textContent = m.crumb;
    $('#viewSub').textContent = m.sub;
    refreshView(name);
  }
  $$('[data-view]').forEach((n) => n.addEventListener('click', (e) => {
    if (n.tagName === 'A') e.preventDefault();
    switchView(n.dataset.view);
  }));

  function refreshView(name) {
    switch (name) {
      case 'dashboard': loadDashboard(); break;
      case 'storages': loadStorages(); break;
      case 'rules': loadRules(); break;
      case 'scan': loadScanPage(); break;
      case 'schedule': loadSchedule(); break;
      case 'ai': loadAI(); loadTMDB(); break;
      case 'logs': loadLogs(); break;
      case 'settings': loadAuthSettings(); break;
    }
  }

  // ---------- 总览 ----------
  async function loadDashboard() {
    try {
      const st = await api('/status');
      $('#statStorages').textContent = st.storages ?? '-';
      $('#statRules').textContent = st.rules ?? '-';
      $('#statAI').textContent = st.ai_ready ? 'ONNX CPU' : '规则解析';
      $('#statSchedule').textContent = st.scheduled ? `${st.scheduled_count || 1} 项启用` : '未启用';
      const badge = $('#aiBadge');
      badge.textContent = st.ai_ready ? 'AI 推理就绪 (CPU)' : '规则解析模式';
      badge.className = 'ai-badge ' + (st.ai_ready ? 'on' : 'off');
      const run = $('#runStatus');
      run.textContent = st.scanning ? '扫描中' : '运行中';
      run.classList.toggle('busy', !!st.scanning);
      const scheduleKV = st.schedule_count
        ? `${st.scheduled_count || 0} / ${st.schedule_count} 启用`
        : (st.scheduled ? '启用' : '关闭');
      const displayTime = (v) => {
        if (!v || String(v).startsWith('0001-01-01')) return '—';
        const s = String(v).replace('T', ' ');
        return s.length > 19 ? s.slice(0, 19) : s;
      };
      const statusItems = [
        { label: '版本', value: st.version || '—', cls: 'mono' },
        { label: '识别引擎', value: st.ai_engine || '—', cls: 'mono' },
        { label: 'TMDB 校验', value: st.tmdb_enabled ? '已启用' : '未启用', badge: st.tmdb_enabled ? 'green' : 'gray' },
        { label: '定时任务', value: scheduleKV },
        { label: '下次运行', value: displayTime(st.next_run), time: true },
        { label: '最近运行', value: displayTime(st.last_run), time: true },
        { label: '最近扫描', value: displayTime(st.last_scan), time: true },
        { label: '扫描状态', value: st.scanning ? '扫描中' : '空闲', badge: st.scanning ? 'yellow' : 'green', span: true },
      ];
      $('#statusKV').innerHTML = statusItems.map((item) => {
        const cls = ['status-option-value', item.cls || '', item.time ? 'time' : '', item.value === '—' ? 'muted' : ''].filter(Boolean).join(' ');
        const valueHtml = item.badge
          ? `<span class="badge ${item.badge}">${esc(item.value)}</span>`
          : esc(item.value);
        return `<div class="status-option${item.span ? ' span-all' : ''}">
          <div class="status-option-label">${esc(item.label)}</div>
          <div class="${cls}">${valueHtml}</div>
        </div>`;
      }).join('');
      loadRecentActivity();
    } catch (e) { toast('加载状态失败: ' + e.message, false); }
  }

  async function loadRecentActivity() {
    try {
      const allLogs = await api('/logs');
      // 「最近整理」只显示文件整理动作；系统运行日志在「日志」页查看。
      const logs = (allLogs || []).filter((a) => a.category !== 'system');
      const el = $('#recentActivity');
      if (!logs || !logs.length) {
        el.innerHTML = '<div class="tl-empty">暂无整理记录，执行一次扫描后将显示在这里。</div>';
        return;
      }
      await ensureStorageCache();
      const dot = (s) => s === 'moved' ? 'green' : s === 'dry-run' ? 'blue'
        : s === 'skipped-duplicate' ? 'yellow' : 'red';
      const label = (s) => s === 'moved' ? '已归档' : s === 'dry-run' ? '演练'
        : s === 'skipped-duplicate' ? '重名跳过' : '异常';
      el.innerHTML = logs.slice(0, 6).map((a) => {
        const time = (a.time || '').replace('T', ' ').slice(5, 16);
        const name = a.info?.title || a.reason || '整理任务';
        const sub = formatPathInline(a.target || a.source || '', '');
        return `<div class="tl-item">
          <span class="tl-dot ${dot(a.status)}"></span>
          <div class="tl-body">
            <div class="tl-title">${esc(name)} <span class="badge ${dot(a.status)}">${label(a.status)}</span></div>
            <div class="tl-meta">${esc(sub)}</div>
          </div>
          <span class="tl-time">${esc(time)}</span>
        </div>`;
      }).join('');
    } catch (e) { /* 忽略 */ }
  }

  // ---------- 存储 ----------
  let storageCache = [];
  const storageLogo = {
    local: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="4" width="18" height="7" rx="2"/><rect x="3" y="13" width="18" height="7" rx="2"/><circle cx="7" cy="7.5" r="1" fill="currentColor" stroke="none"/><circle cx="7" cy="16.5" r="1" fill="currentColor" stroke="none"/></svg>',
    webdav: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M7 18h10a4 4 0 0 0 .5-8A6 6 0 0 0 6 9a4.5 4.5 0 0 0 1 9Z"/></svg>',
    smb: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="5" width="18" height="14" rx="2"/><path d="M3 10h18M7 15h4"/></svg>',
  };
  async function loadStorages() {
    try {
      storageCache = await api('/storages');
      const grid = $('#storageGrid');
      const cards = storageCache.map((s) => {
        const addr = s.type === 'local' ? s.path
          : s.type === 'webdav' ? s.url
          : `smb://${s.host}/${s.share}`;
        const logo = storageLogo[s.type] || storageLogo.local;
        return `<div class="storage-card ${s.enabled ? '' : 'off'}" data-storage-id="${esc(s.id)}" role="button" tabindex="0" aria-label="编辑存储 ${esc(s.name)}">
          <div class="storage-logo ${esc(s.type)}">${logo}</div>
          <div class="st-meta">
            <div class="st-name">
              <span class="st-txt">${esc(s.name)}</span>
              <span class="st-badge ${s.enabled ? 'on' : 'off'}">${s.enabled ? '正常' : '停用'}</span>
            </div>
            <div class="st-sub">${esc(addr)}</div>
          </div>
        </div>`;
      }).join('');
      const addCard = `<button class="storage-add" id="btnAddStorage"><span class="plus">+</span>添加存储</button>`;
      grid.innerHTML = cards + addCard;

      // 点击整张存储卡片直接打开该存储的设置弹窗
      grid.querySelectorAll('.storage-card').forEach((card) => {
        const open = () => openStorageModal(storageCache.find((x) => x.id === card.dataset.storageId));
        card.addEventListener('click', open);
        card.addEventListener('keydown', (e) => {
          if (e.key === 'Enter' || e.key === ' ') {
            e.preventDefault();
            open();
          }
        });
      });
      $('#btnAddStorage').addEventListener('click', () => openStorageModal(null));
    } catch (e) { toast(e.message, false); }
  }

  let editingStorage = null;
  function openStorageModal(s) {
    editingStorage = s || null;
    $('#storageModalTitle').textContent = s ? '编辑存储' : '添加存储';
    $('#btnDeleteStorage').classList.toggle('hidden', !s);
    $('#stName').value = s?.name || '';
    setStType(s?.type || 'local');
    $('#stPath').value = s?.path || '';
    $('#stUrl').value = s?.url || '';
    $('#stUser').value = s?.username || '';
    $('#stPass').value = '';
    $('#stToken').value = '';
    $('#stRoot').value = s?.path && s.type === 'webdav' ? s.path : '/';
    $('#stHost').value = s?.host || '';
    $('#stShare').value = s?.share || '';
    $('#stSubDir').value = s?.sub_dir || '';
    $('#stDomain').value = s?.domain || '';
    $('#stSmbUser').value = s?.user || '';
    $('#stSmbPass').value = '';
    $('#storageTestResult').textContent = '';
    updateStorageFields();
    $('#modalStorage').classList.remove('hidden');
  }
  function updateStorageFields() {
    const t = $('#stType').value;
    $('#stFieldsLocal').classList.toggle('hidden', t !== 'local');
    $('#stFieldsWebdav').classList.toggle('hidden', t !== 'webdav');
    $('#stFieldsSmb').classList.toggle('hidden', t !== 'smb');
  }
  function setStType(v) {
    const t = ['local', 'webdav', 'smb'].includes(v) ? v : 'local';
    $('#stType').value = t;
    const opt = $('#stTypePanel').querySelector(`[data-value="${t}"]`);
    $('#stTypeText').textContent = opt ? opt.textContent : '本地目录';
    $('#stTypePanel').querySelectorAll('.cs-option').forEach((o) =>
      o.classList.toggle('selected', o.dataset.value === t));
    updateStorageFields();
  }
  $('#stTypeTrigger').addEventListener('click', (e) => {
    e.stopPropagation();
    const willShow = $('#stTypePanel').classList.contains('hidden');
    $$('.cs-panel').forEach((p) => p.classList.add('hidden'));
    $('#stTypePanel').classList.toggle('hidden', !willShow);
  });
  $('#stTypePanel').querySelectorAll('.cs-option').forEach((o) => o.addEventListener('click', () => {
    setStType(o.dataset.value);
    $('#stTypePanel').classList.add('hidden');
  }));
  $$('[data-close]').forEach((b) => b.addEventListener('click', () => {
    // 只关闭按钮自身所在的弹窗，避免目录选择器取消时连带关掉外层弹窗
    const m = b.closest('.modal');
    if (m) m.classList.add('hidden');
  }));

  // ---------- 无障碍：弹窗焦点管理 / Esc / 键盘陷阱 ----------
  const FOCUSABLE = 'button:not([disabled]), [href], input:not([disabled]):not([type="hidden"]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])';
  const visibleModals = () => $$('.modal:not(.hidden)');
  const focusablesIn = (root) => $$(FOCUSABLE, root).filter((el) => el.getClientRects().length);

  function closeTopModal() {
    const open = visibleModals();
    const top = open[open.length - 1];
    if (!top) return;
    if (typeof top._onCancel === 'function') { top._onCancel(); return; }
    if (top.id === 'modalSchedule') editingSchedule = null;
    top.classList.add('hidden');
  }

  document.addEventListener('keydown', (e) => {
    const open = visibleModals();
    if (!open.length) return;
    const top = open[open.length - 1];
    if (e.key === 'Escape') {
      const panel = $$('.cs-panel:not(.hidden), .multi-panel:not(.hidden)').pop();
      if (panel) {
        e.preventDefault(); e.stopPropagation();
        panel.classList.add('hidden');
        const trigger = panel.closest('.custom-select, .multi-select')?.querySelector('.cs-trigger, .multi-trigger');
        if (trigger) trigger.focus();
        return;
      }
      e.preventDefault(); e.stopPropagation();
      if (top.id === 'modalTimePicker') closeTimePicker();
      else closeTopModal();
      return;
    }
    if (e.key === 'Tab') {
      const list = focusablesIn(top);
      if (!list.length) return;
      const first = list[0], last = list[list.length - 1];
      if (e.shiftKey && document.activeElement === first) { e.preventDefault(); last.focus(); }
      else if (!e.shiftKey && document.activeElement === last) { e.preventDefault(); first.focus(); }
      else if (!top.contains(document.activeElement)) { e.preventDefault(); first.focus(); }
    }
  });

  const modalObserver = new MutationObserver((muts) => {
    const changed = muts.filter((m) => m.target.classList && m.target.classList.contains('modal'));
    if (!changed.length) return;
    document.body.classList.toggle('modal-open', visibleModals().length > 0);
    changed.forEach((m) => {
      const t = m.target;
      if (t.classList.contains('hidden')) {
        if (t._prevFocus && typeof t._prevFocus.focus === 'function') t._prevFocus.focus();
        t._prevFocus = null;
      } else if (!t._prevFocus) {
        t._prevFocus = document.activeElement;
        setTimeout(() => {
          const box = t.querySelector('.modal-box, .time-sheet');
          const list = box ? focusablesIn(box) : [];
          const target = list.find((el) => el.id === 'btnConfirmNo')
            || list.find((el) => el.classList.contains('modal-close'))
            || list[0] || box;
          if (target && typeof target.focus === 'function') target.focus();
        }, 0);
      }
    });
  });
  modalObserver.observe(document.body, { subtree: true, attributes: true, attributeFilter: ['class'] });

  // ---------- 无障碍：自定义下拉 ARIA 与键盘操作 ----------
  function syncCsAria(ws) {
    const trigger = ws.querySelector('.cs-trigger');
    const panel = ws.querySelector('.cs-panel');
    if (!trigger || !panel) return;
    trigger.setAttribute('aria-expanded', String(!panel.classList.contains('hidden')));
    panel.querySelectorAll('.cs-option').forEach((o) => {
      o.setAttribute('role', 'option');
      o.setAttribute('tabindex', '-1');
      o.setAttribute('aria-selected', String(o.classList.contains('selected')));
    });
  }
  const csObserver = new MutationObserver((muts) => {
    const seen = new Set();
    muts.forEach((m) => {
      const ws = m.target.closest ? m.target.closest('.custom-select') : null;
      if (ws && !seen.has(ws)) { seen.add(ws); syncCsAria(ws); }
    });
  });
  $$('.custom-select').forEach((ws) => {
    const trigger = ws.querySelector('.cs-trigger');
    const panel = ws.querySelector('.cs-panel');
    if (!trigger || !panel) return;
    syncCsAria(ws);
    csObserver.observe(panel, { childList: true, subtree: true, attributes: true, attributeFilter: ['class'] });
    trigger.addEventListener('keydown', (e) => {
      if (['Enter', ' ', 'ArrowDown', 'ArrowUp'].includes(e.key)) {
        e.preventDefault(); e.stopPropagation();
        $$('.cs-panel').forEach((p) => p.classList.add('hidden'));
        panel.classList.remove('hidden');
        syncCsAria(ws);
        const first = panel.querySelector('.cs-option.selected') || panel.querySelector('.cs-option');
        if (first) first.focus();
      }
    });
    panel.addEventListener('keydown', (e) => {
      const opts = Array.from(panel.querySelectorAll('.cs-option'));
      const idx = opts.indexOf(document.activeElement);
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
        e.preventDefault(); e.stopPropagation();
        const next = Math.max(0, Math.min(opts.length - 1, idx + (e.key === 'ArrowDown' ? 1 : -1)));
        if (opts[next]) opts[next].focus();
      } else if ((e.key === 'Enter' || e.key === ' ') && idx >= 0) {
        e.preventDefault(); e.stopPropagation();
        opts[idx].click();
      }
    });
  });

  function collectStorage() {
    const t = $('#stType').value;
    const base = { id: editingStorage?.id, name: $('#stName').value.trim(), type: t, enabled: editingStorage?.enabled ?? true };
    if (t === 'local') base.path = $('#stPath').value.trim();
    else if (t === 'webdav') {
      base.url = $('#stUrl').value.trim();
      base.username = $('#stUser').value.trim();
      if ($('#stPass').value) base.password = $('#stPass').value;
      if ($('#stToken').value.trim()) base.token = $('#stToken').value.trim();
      base.path = $('#stRoot').value.trim() || '/';
    } else {
      base.host = $('#stHost').value.trim();
      base.share = $('#stShare').value.trim();
      base.sub_dir = $('#stSubDir').value.trim();
      base.domain = $('#stDomain').value.trim();
      base.user = $('#stSmbUser').value.trim();
      if ($('#stSmbPass').value) base.pass = $('#stSmbPass').value;
    }
    return base;
  }

  $('#btnTestStorage').addEventListener('click', async () => {
    const out = $('#storageTestResult');
    out.textContent = '测试中…'; out.className = 'test-result';
    try {
      const r = await api('/storages/test', { method: 'POST', body: collectStorage() });
      out.textContent = r.ok ? '连接成功 ✓' : ('失败: ' + (r.error || ''));
      out.className = 'test-result ' + (r.ok ? 'ok' : 'err');
    } catch (e) { out.textContent = '失败: ' + e.message; out.className = 'test-result err'; }
  });

  $('#btnSaveStorage').addEventListener('click', async () => {
    const body = collectStorage();
    if (!body.name) { toast('请填写名称', false); return; }
    try {
      if (editingStorage) await api('/storages/' + editingStorage.id, { method: 'PUT', body });
      else await api('/storages', { method: 'POST', body });
      toast('已保存');
      $('#modalStorage').classList.add('hidden');
      editingStorage = null;
      loadStorages();
    } catch (e) { toast(e.message, false); }
  });

  $('#btnDeleteStorage').addEventListener('click', async () => {
    if (!editingStorage) return;
    if (!(await appConfirm(`确定删除存储「${editingStorage.name}」？`, { title: '删除存储', okText: '确定删除' }))) return;
    try {
      await api('/storages/' + encodeURIComponent(editingStorage.id), { method: 'DELETE' });
      toast('已删除');
      $('#modalStorage').classList.add('hidden');
      editingStorage = null;
      loadStorages();
    } catch (e) { toast(e.message, false); }
  });

  // ---------- 规则 ----------
  let ruleCache = [];
  let ruleStatus = {};
  let runningRuleId = '';
  const ruleIcons = {
    play: '<svg viewBox="0 0 24 24" fill="currentColor"><path d="M8 5.5v13l11-6.5z"/></svg>',
    retry: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21 12a9 9 0 1 1-2.64-6.36"/><path d="M21 3v6h-6"/></svg>',
    eye: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M2 12s3.8-6.5 10-6.5S22 12 22 12s-3.8 6.5-10 6.5S2 12 2 12z"/><circle cx="12" cy="12" r="2.8"/></svg>',
    info: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="9"/><path d="M12 11v5M12 8h.01"/></svg>',
    edit: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M4 20h4L20 8l-4-4L4 16z"/><path d="m14 6 4 4"/></svg>',
    del: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13M10 11v5M14 11v5"/></svg>',
    ok: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="3" stroke-linecap="round" stroke-linejoin="round"><path d="m5 12 5 5L19 7"/></svg>',
  };
  // 统一把内部「storageID:路径」转成用户能看懂的「存储名 · 路径」，本地存储再附实际路径。
  async function ensureStorageCache() {
    if (!storageCache.length) {
      try { storageCache = (await api('/storages')) || []; } catch (e) { /* 忽略 */ }
    }
  }
  function storageOptionLabel(st) {
    const type = st.type === 'local' ? '本地' : (st.type === 'webdav' ? 'WebDAV' : (st.type === 'smb' ? 'SMB' : ''));
    return type ? `${st.name}（${type}）` : st.name;
  }
  function parseStoredPath(raw) {
    const text = String(raw ?? '').trim();
    if (!text) return null;
    const i = text.indexOf(':');
    let sid = '';
    let pathText = text;
    let hasPrefix = false;
    if (i > 1 && /^[A-Za-z0-9_-]+$/.test(text.slice(0, i))) {
      sid = text.slice(0, i);
      pathText = text.slice(i + 1);
      hasPrefix = true;
    }
    const storage = sid ? storageCache.find((x) => x.id === sid) : null;
    const name = storage ? storage.name : (hasPrefix ? '未知存储' : '默认存储');
    let displayPath = pathText || '/';
    if (!displayPath.startsWith('/') && !/^[A-Za-z]:[\\/]/.test(displayPath)) displayPath = '/' + displayPath;
    let real = '';
    if (storage && storage.type === 'local') {
      const root = String(storage.path || '/').replace(/\\/g, '/').replace(/\/+$/, '');
      const rel = pathText.replace(/\\/g, '/').replace(/^\/+/, '');
      real = (root + '/' + rel).replace(/\/{2,}/g, '/');
      if (real.length > 1) real = real.replace(/\/+$/, '');
      if (real && !real.startsWith('/') && !/^[A-Za-z]:\//.test(real)) real = '/' + real;
    }
    return { raw: text, sid, path: pathText, displayPath, name, storage, real, hasPrefix };
  }
  function formatPathInline(raw, emptyText = '—') {
    const p = parseStoredPath(raw);
    if (!p) return emptyText;
    return `${p.name} · ${p.displayPath}` + (p.real ? `（实际路径 ${p.real}）` : '');
  }
  function formatRuleDir(raw, emptyText) {
    const p = parseStoredPath(raw);
    if (!p) return `<div class="rule-path muted">${esc(emptyText)}</div>`;
    return `<div class="rule-path"><span class="rule-path-name">${esc(p.name)}</span> · ${esc(p.displayPath)}</div>` +
      (p.real ? `<div class="rule-path-real">实际路径 ${esc(p.real)}</div>` : '');
  }
  function formatLogPathHTML(raw) {
    const p = parseStoredPath(raw);
    if (!p) return '—';
    return `<div class="path-log"><span class="path-log-main"><b>${esc(p.name)}</b> · ${esc(p.displayPath)}</span>` +
      (p.real ? `<span class="path-log-real">实际路径 ${esc(p.real)}</span>` : '') + '</div>';
  }
  function renderPathValue(el, raw, emptyText) {
    const p = parseStoredPath(raw);
    if (!p) {
      el.innerHTML = `<span class="path-empty">${esc(emptyText)}</span>`;
      return;
    }
    el.innerHTML = `<span class="path-line"><span class="path-storage">${esc(p.name)}</span>` +
      `<span class="path-dot">·</span><span class="path-dir">${esc(p.displayPath)}</span></span>` +
      (p.real ? `<span class="path-real">实际路径 ${esc(p.real)}</span>` : '');
  }
  async function loadRules() {
    try {
      const [rules, st] = await Promise.all([api('/rules'), api('/status')]);
      if (!storageCache.length) {
        try { storageCache = await api('/storages'); } catch (e) { /* 忽略 */ }
      }
      ruleCache = rules;
      ruleStatus = st.rule_status || {};
      runningRuleId = st.running_rule_id || '';
      const tbody = $('#ruleTable tbody');
      if (!ruleCache.length) {
        tbody.innerHTML = '<tr><td colspan="6" class="rule-empty">暂无规则，点击右上角添加</td></tr>';
        return;
      }
      tbody.innerHTML = ruleCache.map((r) => {
        const typeCond = r.media_type === 'movie' ? '仅电影' : (r.media_type === 'episode' ? '仅剧集' : '');
        const cond = [typeCond, r.title_pattern && ('标题含「' + r.title_pattern + '」'),
          r.year_min && ('年份≥' + r.year_min), r.year_max && ('年份≤' + r.year_max),
          r.min_resolution && ('≥' + r.min_resolution)].filter(Boolean).join('，') || '匹配全部文件';
        const method = r.dry_run ? '演练' : (r.duplicate_action === 'overwrite' ? '覆盖'
          : r.duplicate_action === 'skip' ? '跳过' : '移动');
        const status = r.enabled ? '已启用' : '已停用';
        const stat = (r.dry_run ? '演练模式 · ' : '') + cond;
        const rs = ruleStatus[r.id];
        let statusHtml;
        if (runningRuleId === r.id || (rs && rs.status === 'running')) {
          statusHtml = `<div class="rule-status running">
            <span class="rule-check">${ruleIcons.play}</span>
            <div>
              <div class="rule-status-text">执行中…</div>
              <div class="rule-stat">正在扫描并整理</div>
            </div>
          </div>`;
        } else if (rs && (rs.status === 'done' || rs.status === 'failed')) {
          const okDone = rs.status === 'done';
          const runStat = `${rs.total} 项 · 改${rs.renamed} · 移${rs.moved} · 失${rs.failed}`;
          statusHtml = `<div class="rule-status ${okDone ? 'done' : 'failed'}">
            <span class="rule-check">${okDone ? ruleIcons.ok : ruleIcons.del}</span>
            <div>
              <div class="rule-status-text">${okDone ? '已完成' : '执行失败'}</div>
              <div class="rule-stat">${esc(runStat)}</div>
            </div>
          </div>`;
        } else {
          statusHtml = `<div class="rule-status ${r.enabled ? '' : 'off'}">
            <span class="rule-check">${ruleIcons.ok}</span>
            <div>
              <div class="rule-status-text">${status}</div>
              <div class="rule-stat">${esc(stat)}</div>
            </div>
          </div>`;
        }
        return `<tr>
          <td>
            <div class="rule-task-title">${esc(r.name)}</div>
            <div class="rule-task-sub">${esc(cond)}</div>
          </td>
          <td>${formatRuleDir(r.source_dir, '全部存储')}</td>
          <td>${formatRuleDir(r.move_to, r.action === 'rename_in_place' ? '原地重命名' : '—')}</td>
          <td><span class="rule-method">${method}</span></td>
          <td>${statusHtml}</td>
          <td>
            <div class="rule-ops">
              <button type="button" class="rule-op" data-run="${esc(r.id)}" title="按此规则扫描整理">${ruleIcons.play}</button>
              <button type="button" class="rule-op" data-preview="${esc(r.id)}" title="预览整理计划">${ruleIcons.eye}</button>
              <button type="button" class="rule-op" data-info="${esc(r.id)}" title="查看详情">${ruleIcons.info}</button>
              <button type="button" class="rule-op" data-edit="${esc(r.id)}" title="编辑">${ruleIcons.edit}</button>
              <button type="button" class="rule-op danger" data-del="${esc(r.id)}" title="删除">${ruleIcons.del}</button>
            </div>
          </td>
        </tr>`;
      }).join('');
      tbody.querySelectorAll('[data-run]').forEach((b) => b.addEventListener('click', async () => {
        const r = ruleCache.find((x) => x.id === b.dataset.run);
        if (!r) return;
        if (!r.enabled) { toast('该规则已停用，请先启用', false); return; }
        if (runningRuleId) { toast('已有任务正在执行，请稍候', false); return; }
        try {
          await api('/scan', { method: 'POST', body: { dry_run: !!r.dry_run, rule_id: r.id } });
          toast('已启动：' + r.name);
          runningRuleId = r.id;
          ruleStatus[r.id] = { status: 'running', total: 0, renamed: 0, moved: 0, failed: 0 };
          loadRules();
          pollRuleRun(r.id, r.name);
        } catch (e) { toast(e.message, false); }
      }));
      tbody.querySelectorAll('[data-preview]').forEach((b) => b.addEventListener('click', () => {
        const r = ruleCache.find((x) => x.id === b.dataset.preview);
        if (r) openRulePreview(r);
      }));
      tbody.querySelectorAll('[data-info]').forEach((b) => b.addEventListener('click', () => {
        openRuleLog(ruleCache.find((x) => x.id === b.dataset.info));
      }));
      tbody.querySelectorAll('[data-edit]').forEach((b) => b.addEventListener('click', () => openRuleModal(ruleCache.find((x) => x.id === b.dataset.edit))));
      tbody.querySelectorAll('[data-del]').forEach((b) => b.addEventListener('click', async () => {
        if (!(await appConfirm('确定删除该规则？关联的定时任务也会一并删除。', { title: '删除整理规则', okText: '确定删除' }))) return;
        try { await api('/rules/' + b.dataset.del, { method: 'DELETE' }); toast('已删除'); loadRules(); }
        catch (e) { toast(e.message, false); }
      }));
    } catch (e) { toast(e.message, false); }
  }
  function condText(r) {
    return [r.title_pattern && ('标题含「' + r.title_pattern + '」'),
      r.year_min && ('年份≥' + r.year_min), r.year_max && ('年份≤' + r.year_max),
      r.min_resolution && ('≥' + r.min_resolution)].filter(Boolean).join('，') || '全部';
  }

  // ---------- 整理计划预览弹窗 ----------
  let previewCtx = null; // { rule, isDraft, result, overrides, excluded }
  function openRulePreview(rule, isDraft = false) {
    previewCtx = { rule, isDraft, result: null, overrides: {}, excluded: {} };
    $('#modalRulePreview').classList.remove('hidden');
    $('#pvBody').innerHTML = '<div class="pv-loading">正在生成整理计划…</div>';
    $('#pvCount').textContent = '· 0 项整理';
    $('#pvTabNum').textContent = '0';
    $('#pvMeta').textContent = '';
    $('#btnPvExecute').disabled = false;
    generateRulePreview();
  }
  async function generateRulePreview() {
    if (!previewCtx) return;
    $('#pvBody').innerHTML = '<div class="pv-loading">正在生成整理计划…</div>';
    $('#btnPvRegen').disabled = true;
    try {
      const payload = { rule_id: previewCtx.rule.id || '' };
      if (previewCtx.isDraft) payload.rule = previewCtx.rule;
      const ov = previewCtx.overrides || {};
      if (Object.keys(ov).length) payload.title_overrides = ov;
      const ex = Object.keys(previewCtx.excluded || {});
      if (ex.length) payload.exclude_sources = ex;
      const res = await api('/rules/preview', { method: 'POST', body: payload });
      previewCtx.result = res;
      renderRulePreview(res);
    } catch (e) {
      $('#pvBody').innerHTML = `<div class="pv-empty">生成预览失败：${esc(e.message)}</div>`;
    } finally {
      $('#btnPvRegen').disabled = false;
    }
  }
  function renderRulePreview(res) {
    $('#pvCount').textContent = `· ${res.total} 项整理`;
    $('#pvTabNum').textContent = String(res.total);
    $('#pvMeta').textContent = `扫描 ${res.scanned} 个文件` + (res.unmatched > 0 ? ` · 不匹配 ${res.unmatched} 个` : '');
    $('#btnPvExecute').disabled = previewCtx.isDraft;
    const excludedCount = Object.keys(previewCtx.excluded || {}).length;
    $('#pvFootHint').textContent = (previewCtx.isDraft
      ? '草稿预览：保存任务后即可确认执行'
      : '仅预览，不会移动或重命名任何文件')
      + (excludedCount ? ` · 已删除 ${excludedCount} 项不参与整理` : '');
    $('#btnPvRestore').classList.toggle('hidden', !excludedCount);

    const groups = new Map();
    for (const it of res.items || []) {
      const key = it.group || '未识别片名';
      if (!groups.has(key)) groups.set(key, { name: key, tmdbId: 0, items: [] });
      const g = groups.get(key);
      if (it.tmdb_id > 0 && !g.tmdbId) g.tmdbId = it.tmdb_id;
      g.items.push(it);
    }
    let html = '';
    const skipCount = res.skipped_count ?? (res.skipped || []).length;
    if (skipCount) {
      const sample = (res.skipped || []).slice(0, 2).map((s) => `${esc(s.name)}（${esc(s.reason)}）`).join('；');
      html += `<div class="pv-warn">TMDB 未命中 ${skipCount} 个文件，已在下方列出${sample ? '：' + sample + (skipCount > 2 ? ' 等' : '') : ''}；点击分组右侧「重试」可修改片名并重新在 TMDB 中搜索校验。</div>`;
    }
    if (res.truncated) {
      html += `<div class="pv-warn">计划共 ${res.total} 项，当前仅显示前 ${(res.items || []).length} 项。</div>`;
    }
    if (!groups.size) {
      html += '<div class="pv-empty">没有符合该规则的文件，或已全部删除</div>';
    }
    for (const g of groups.values()) {
      const missedSrcs = g.items.filter((x) => x.status === 'skipped-tmdb').map((x) => x.source);
      html += `<div class="pv-group"><div class="pv-group-head" role="button" tabindex="0" aria-expanded="true">
        <span class="pv-caret">▾</span><span class="pv-group-name">${esc(g.name)}</span>
        <span class="spacer"></span>
        ${g.tmdbId ? `<span class="pv-tmdb">tmdb-${g.tmdbId}</span>` : ''}
        ${missedSrcs.length ? '<span class="pv-miss-badge">TMDB 未命中</span>' : ''}
        <span class="pv-group-count">${g.items.length} 项</span>
        ${missedSrcs.length ? `<button type="button" class="pv-retry" data-pv-retry="${esc(g.name)}" title="修改片名并重新在 TMDB 中搜索校验" aria-label="修改片名并重新在 TMDB 中搜索校验">${ruleIcons.retry}重试</button>` : ''}
      </div><div class="pv-group-items">`;
      for (const it of g.items) {
        const isMissed = it.status === 'skipped-tmdb';
        const isErr = it.status === 'skipped-error' || it.status === 'skipped-duplicate';
        const engine = it.engine === 'onnx' ? 'AI 模型' : '规则解析';
        const sub = isMissed
          ? [esc(it.title || g.name), `识别：${engine}`, `<span class="pv-err">${esc(it.reason || 'TMDB 未找到匹配条目')}</span>`]
          : [esc(it.title || g.name), esc(it.action), `识别：${engine}`];
        if (it.manual_title || (previewCtx.overrides && previewCtx.overrides[it.source])) sub.push('<span class="pv-manual">手动片名</span>');
        if (!isMissed && it.tmdb_id > 0) sub.push('TMDB 已校验');
        if (isErr && it.reason) sub.push(`<span class="pv-err">${esc(it.reason)}</span>`);
        const targetPath = it.target_path || it.target || it.target_name;
        if (isMissed) {
          html += `<div class="pv-item missed ${it.type === 'episode' ? 'episode' : ''}">
            <span class="pv-type">${esc(it.type_label || '电影')}</span>
            <div class="pv-item-main">
              <div class="pv-item-title"><span class="pv-old">${esc(it.source_name)}</span><span class="pv-arrow">→</span><b class="pv-miss-target">暂不整理</b></div>
              <div class="pv-item-sub">${sub.join('<span class="pv-dot">·</span>')}</div>
            </div>
            <div class="pv-item-ops">
              <button type="button" class="pv-op" data-pv-edit="${esc(it.source)}" title="修改识别出的片名" aria-label="修改识别出的片名">${ruleIcons.edit}</button>
            </div>
          </div>`;
          continue;
        }
        html += `<div class="pv-item ${it.type === 'episode' ? 'episode' : ''}">
          <span class="pv-type">${esc(it.type_label || '电影')}</span>
          <div class="pv-item-main">
            <div class="pv-item-title"><span class="pv-old">${esc(it.source_name)}</span><span class="pv-arrow">→</span><b>${esc(it.target_name)}</b></div>
            <div class="pv-item-path"><span class="pv-path-label">归档路径</span>${esc(targetPath)}</div>
            <div class="pv-item-sub">${sub.join('<span class="pv-dot">·</span>')}</div>
          </div>
          <div class="pv-item-ops">
            <button type="button" class="pv-op" data-pv-edit="${esc(it.source)}" title="修改识别出的片名" aria-label="修改识别出的片名">${ruleIcons.edit}</button>
            <button type="button" class="pv-op danger" data-pv-del="${esc(it.source)}" title="从本次整理中删除该文件" aria-label="从本次整理中删除该文件">${ruleIcons.del}</button>
          </div>
        </div>`;
      }
      html += '</div></div>';
    }
    $('#pvBody').innerHTML = html;
    $('#pvBody').querySelectorAll('.pv-group-head').forEach((head) => {
      const toggle = () => {
        const collapsed = head.closest('.pv-group').classList.toggle('collapsed');
        head.setAttribute('aria-expanded', String(!collapsed));
      };
      head.addEventListener('click', toggle);
      head.addEventListener('keydown', (e) => {
        if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); toggle(); }
      });
    });
    $('#pvBody').querySelectorAll('[data-pv-edit]').forEach((b) => b.addEventListener('click', () => {
      const it = ((previewCtx.result && previewCtx.result.items) || []).find((x) => x.source === b.dataset.pvEdit);
      if (it) openTitleEdit(it);
    }));
    $('#pvBody').querySelectorAll('[data-pv-retry]').forEach((b) => b.addEventListener('click', (e) => {
      e.stopPropagation();
      const gname = b.dataset.pvRetry;
      const missed = ((previewCtx.result && previewCtx.result.items) || [])
        .filter((x) => x.status === 'skipped-tmdb' && ((x.group || '未识别片名') === gname));
      if (!missed.length) return;
      const srcs = missed.map((x) => x.source);
      openTitleEdit({ source: srcs[0], source_name: missed[0].source_name, title: gname }, srcs);
    }));
    $('#pvBody').querySelectorAll('[data-pv-del]').forEach((b) => b.addEventListener('click', async () => {
      const src = b.dataset.pvDel;
      const it = ((previewCtx.result && previewCtx.result.items) || []).find((x) => x.source === src);
      if (!it || (previewCtx.excluded && previewCtx.excluded[src])) return;
      const name = it.source_name || src;
      const ok = await appConfirm(
        `确定将「${name}」从本次整理计划中删除？该文件不会被移动或重命名，源文件仍保留在存储中；可通过底部「恢复已删除」撤销。`,
        { title: '从本次整理中删除', okText: '删除' },
      );
      if (!ok) return;
      previewCtx.excluded[src] = name;
      generateRulePreview();
    }));
  }

  // ---------- 修改识别出的片名 ----------
  let titleEditItem = null;
  let titleEditSources = [];
  function openTitleEdit(it, sources) {
    titleEditItem = it;
    titleEditSources = (sources && sources.length) ? sources.slice() : [it.source];
    const cur = (previewCtx && previewCtx.overrides && previewCtx.overrides[titleEditSources[0]]) || '';
    $('#teSource').textContent = titleEditSources.length > 1
      ? `本组 ${titleEditSources.length} 个文件（当前片名：${it.title || '未识别'}）`
      : `源文件：${it.source_name}（当前片名：${it.title || '未识别'}）`;
    $('#teTitle').value = cur || it.title || '';
    $('#btnTeReset').classList.toggle('hidden', !cur);
    $('#teHint').textContent = cur
      ? '当前使用手动片名；可再次修改并重新生成，或恢复自动识别。'
      : (titleEditSources.length > 1
        ? '保存后将对本组全部文件应用该片名，并重新查询 TMDB 校验；手动片名不会被 TMDB 译名覆盖。'
        : '保存后将以该片名重新查询 TMDB 并刷新整理计划预览；手动片名不会被 TMDB 译名覆盖。');
    $('#modalTitleEdit').classList.remove('hidden');
    setTimeout(() => { const inp = $('#teTitle'); inp.focus(); inp.select(); }, 0);
  }
  function closeTitleEdit() {
    $('#modalTitleEdit').classList.add('hidden');
    titleEditItem = null;
    titleEditSources = [];
  }
  function applyTitleEdit(value) {
    if (!previewCtx || !titleEditItem) return;
    const it = titleEditItem;
    const v = (value || '').trim();
    if (!v) { toast('请填写片名', false); return; }
    const srcs = titleEditSources.length ? titleEditSources : [it.source];
    for (const s of srcs) previewCtx.overrides[s] = v;
    closeTitleEdit();
    generateRulePreview();
  }
  function resetTitleEdit() {
    if (!previewCtx || !titleEditItem) return;
    const srcs = titleEditSources.length ? titleEditSources : [titleEditItem.source];
    for (const s of srcs) delete previewCtx.overrides[s];
    closeTitleEdit();
    generateRulePreview();
  }
  $('#btnTeSave').addEventListener('click', () => applyTitleEdit($('#teTitle').value));
  $('#btnTeCancel').addEventListener('click', closeTitleEdit);
  $('#btnTeReset').addEventListener('click', resetTitleEdit);
  $('#teTitle').addEventListener('keydown', (e) => {
    if (e.key === 'Enter') { e.preventDefault(); applyTitleEdit($('#teTitle').value); }
  });
  $('#btnPvClose').addEventListener('click', () => $('#modalRulePreview').classList.add('hidden'));
  $('#btnPvRegen').addEventListener('click', generateRulePreview);
  $('#btnPvRestore').addEventListener('click', async () => {
    if (!previewCtx) return;
    const names = Object.values(previewCtx.excluded || {});
    if (!names.length) return;
    const sample = names.slice(0, 3).join('、') + (names.length > 3 ? ' 等' : '');
    const ok = await appConfirm(
      `恢复已删除的 ${names.length} 个文件（${sample}）并重新加入本次整理计划？`,
      { title: '恢复已删除', okText: '恢复' },
    );
    if (!ok) return;
    previewCtx.excluded = {};
    generateRulePreview();
  });
  $('#btnPvExecute').addEventListener('click', async () => {
    if (!previewCtx || previewCtx.isDraft) return;
    const r = previewCtx.rule;
    if (!r.enabled) { toast('该规则已停用，请先启用', false); return; }
    if (runningRuleId) { toast('已有任务正在执行，请稍候', false); return; }
    try {
      const body = { dry_run: !!r.dry_run, rule_id: r.id };
      const ov = previewCtx.overrides || {};
      if (Object.keys(ov).length) body.title_overrides = ov;
      const ex = Object.keys(previewCtx.excluded || {});
      if (ex.length) body.exclude_sources = ex;
      await api('/scan', { method: 'POST', body });
      $('#modalRulePreview').classList.add('hidden');
      toast('已启动：' + (r.name || r.id));
      runningRuleId = r.id;
      ruleStatus[r.id] = { status: 'running', total: 0, renamed: 0, moved: 0, failed: 0 };
      loadRules();
      pollRuleRun(r.id, r.name || r.id);
    } catch (e) { toast(e.message, false); }
  });

  // ---------- 任务日志弹窗（单个任务的移动/改名日志） ----------
  let logRule = null;
  async function openRuleLog(r) {
    if (!r) return;
    logRule = r;
    $('#ruleLogTitle').textContent = r.name;
    $('#ruleLogConsole').innerHTML = '<div class="rule-log-empty">加载中…</div>';
    $('#modalRuleLog').classList.remove('hidden');
    await loadRuleLog();
  }
  function closeRuleLog() {
    $('#modalRuleLog').classList.add('hidden');
    logRule = null;
  }
  async function loadRuleLog() {
    const r = logRule;
    if (!r) return;
    try {
      const [actions, st] = await Promise.all([
        api('/logs?rule_id=' + encodeURIComponent(r.id)),
        api('/status'),
      ]);
      await ensureStorageCache();
      const rs = (st.rule_status || {})[r.id];
      const badge = $('#ruleLogBadge');
      if (rs && rs.status === 'done') {
        badge.textContent = '已完成';
        badge.className = 'rule-log-badge';
      } else if (rs && rs.status === 'running') {
        badge.textContent = '执行中';
        badge.className = 'rule-log-badge';
      } else if (rs && rs.status === 'failed') {
        badge.textContent = '执行失败';
        badge.className = 'rule-log-badge idle';
      } else {
        badge.textContent = r.enabled ? '已启用' : '已停用';
        badge.className = 'rule-log-badge idle';
      }
      let total = rs ? rs.total : actions.length;
      let renamed = rs ? rs.renamed : 0;
      let moved = rs ? rs.moved : 0;
      let failed = rs ? rs.failed : 0;
      if (!rs) {
        actions.forEach((a) => {
          total++;
          if (a.status === 'skipped-error') failed++;
          else if (a.status === 'moved' || a.status === 'dry-run') {
            if (a.kind === 'rename') renamed++; else moved++;
          }
        });
      }
      $('#ruleLogStat').textContent = `${total} 项 · 改${renamed} · 移${moved} · 失${failed}`;
      const consoleEl = $('#ruleLogConsole');
      const list = [...actions].reverse(); // 终端风格：时间正序（旧 → 新）
      if (!list.length) {
        consoleEl.innerHTML = '<div class="rule-log-empty">该任务暂无执行日志，点击 ▶ 开始执行</div>';
        return;
      }
      consoleEl.innerHTML = list.map((a) => {
        const time = (a.time || '').slice(11, 19) || '--:--:--';
        let op = '移动', cls = 'move';
        if (a.kind === 'rename') { op = '改名'; cls = 'rename'; }
        if (a.status === 'dry-run') { op = '演练'; cls = 'dry'; }
        if (a.status === 'skipped-duplicate') { op = '跳过'; cls = 'dry'; }
        if (a.status === 'skipped-error') { op = '失败'; cls = 'err'; }
        const sourceText = formatPathInline(a.source, a.source || '');
        const targetText = a.target ? formatPathInline(a.target, a.target) : '';
        return `<div class="rule-log-line"><span class="ts">[${esc(time)}]</span> ` +
          `<span class="op ${cls}">${op}</span> <span>${esc(sourceText)}</span>` +
          (targetText ? ` <span class="arrow">→</span> <span class="dst">${esc(targetText)}</span>` : '') +
          (a.reason ? ` <span class="reason">${esc(a.reason)}</span>` : '') + '</div>';
      }).join('');
      consoleEl.scrollTop = consoleEl.scrollHeight;
    } catch (e) {
      $('#ruleLogConsole').innerHTML = '<div class="rule-log-empty">' + esc(e.message) + '</div>';
    }
  }
  $('#btnRuleLogClose').addEventListener('click', closeRuleLog);
  $('#modalRuleLog').addEventListener('click', (e) => { if (e.target.id === 'modalRuleLog') closeRuleLog(); });

  // 常见视频/字幕格式（文件过滤多选）
  const COMMON_EXTS = ['.mp4', '.mkv', '.avi', '.ts', '.m2ts', '.mov', '.wmv', '.flv',
    '.webm', '.m4v', '.mpg', '.mpeg', '.rm', '.rmvb', '.strm', '.iso', '.vob', '.srt', '.ass'];
  let selectedExts = [];

  function renderExtOptions() {
    $('#extOptions').innerHTML = COMMON_EXTS.map((e) =>
      `<label class="multi-opt"><input type="checkbox" value="${e}" ${selectedExts.includes(e) ? 'checked' : ''}>${e}</label>`
    ).join('');
    $('#extOptions').querySelectorAll('input').forEach((cb) => cb.addEventListener('change', () => {
      selectedExts = [...$('#extOptions').querySelectorAll('input:checked')].map((x) => x.value);
      updateExtTrigger();
    }));
    updateExtTrigger();
  }
  function updateExtTrigger() {
    $('#extTriggerText').textContent = selectedExts.length
      ? (selectedExts.length <= 4 ? selectedExts.join(' ') : `已选 ${selectedExts.length} 种格式`)
      : '全部格式';
  }
  $('#extTrigger').addEventListener('click', (e) => {
    e.stopPropagation();
    const hidden = $('#extPanel').classList.toggle('hidden');
    $('#extTrigger').setAttribute('aria-expanded', String(!hidden));
  });
  $('#extTrigger').addEventListener('keydown', (e) => {
    if (['Enter', ' ', 'ArrowDown'].includes(e.key)) {
      e.preventDefault();
      $('#extPanel').classList.remove('hidden');
      $('#extTrigger').setAttribute('aria-expanded', 'true');
      $('#extOptions input')?.focus();
    }
  });
  document.addEventListener('click', (e) => {
    if (!$('#extMulti').contains(e.target)) {
      $('#extPanel').classList.add('hidden');
      $('#extTrigger').setAttribute('aria-expanded', 'false');
    }
    if (!$('#ruActionWrap').contains(e.target)) $('#ruActionPanel').classList.add('hidden');
    if (!$('#ruMediaTypeWrap').contains(e.target)) $('#ruMediaTypePanel').classList.add('hidden');
    if (!$('#pickStorageWrap').contains(e.target)) $('#pickStoragePanel').classList.add('hidden');
    if (!$('#schRuleWrap').contains(e.target)) $('#schRulePanel').classList.add('hidden');
    if (!$('#stTypeWrap').contains(e.target)) $('#stTypePanel').classList.add('hidden');
  });
  $('#extPanel').querySelector('[data-ext-all]').addEventListener('click', () => {
    selectedExts = [...COMMON_EXTS]; renderExtOptions();
  });
  $('#extPanel').querySelector('[data-ext-none]').addEventListener('click', () => {
    selectedExts = []; renderExtOptions();
  });

  let editingRule = null;
  function openRuleModal(r) {
    editingRule = r || null;
    refreshTmdbAvailability();
    $('#ruleModalTitle').textContent = r ? '修改整理任务' : '新建整理任务';
    $('#ruName').value = r?.name || '';
    $('#ruSourceDir').value = r?.source_dir || '';
    $('#ruMoveTo').value = r?.move_to || '';
    // 旧配置只有通用 dir_template：迁移到电影/剧集两个输入框，避免丢失已有设置；留空则由后端使用默认模板
    const legacyDir = r?.dir_template || '';
    const hasSplit = !!(r?.dir_template_movie || r?.dir_template_episode);
    $('#ruDirTemplateMovie').value = hasSplit ? (r?.dir_template_movie || '') : legacyDir;
    $('#ruDirTemplateEpisode').value = hasSplit ? (r?.dir_template_episode || '') : legacyDir;
    // 旧配置只有通用 name_template：迁移到电影/剧集两个输入框，避免丢失已有设置；留空则由后端使用默认模板
    const legacyName = r?.name_template || '';
    const hasSplitName = !!(r?.name_template_movie || r?.name_template_episode);
    $('#ruNameTemplateMovie').value = hasSplitName ? (r?.name_template_movie || '') : legacyName;
    $('#ruNameTemplateEpisode').value = hasSplitName ? (r?.name_template_episode || '') : legacyName;
    lastTplInput = $('#ruNameTemplateMovie');
    setAction(r?.action || 'move');
    setMediaType(r?.media_type || '');
    lastTplInput = firstVisibleTplInput();
    updateSourceDirText();
    updateTargetDirText();
    selectedExts = (r?.extensions || []).map((e) => e.toLowerCase());
    renderExtOptions();
    $('#modalRule').classList.remove('hidden');
  }
  function setAction(v) {
    $('#ruAction').value = v;
    const opt = $('#ruActionPanel').querySelector(`[data-value="${v}"]`);
    $('#ruActionText').textContent = opt ? opt.textContent : '移动到新目录';
    $('#ruActionPanel').querySelectorAll('.cs-option').forEach((o) =>
      o.classList.toggle('selected', o.dataset.value === v));
  }
  function setMediaType(v) {
    const val = ['movie', 'episode'].includes(v) ? v : '';
    $('#ruMediaType').value = val;
    // 仅电影时隐藏剧集模板，仅剧集时隐藏电影模板；自动识别时两者都显示
    const showMovie = val !== 'episode';
    const showEpisode = val !== 'movie';
    $$('[data-tpl-media="movie"]').forEach((el) => el.classList.toggle('hidden', !showMovie));
    $$('[data-tpl-media="episode"]').forEach((el) => el.classList.toggle('hidden', !showEpisode));
    if (lastTplInput && lastTplInput.closest('.hidden')) {
      lastTplInput = firstVisibleTplInput();
    }
  }
  function firstVisibleTplInput() {
    const list = ['#ruNameTemplateMovie', '#ruNameTemplateEpisode', '#ruDirTemplateMovie', '#ruDirTemplateEpisode'];
    const el = list.map((s) => $(s)).find((x) => x && !x.closest('.hidden'));
    return el || $('#ruNameTemplateMovie');
  }
  async function updateSourceDirText() {
    const v = $('#ruSourceDir').value.trim();
    await ensureStorageCache();
    renderPathValue($('#ruSourceDirText'), v, '全部存储');
  }
  async function updateTargetDirText() {
    const v = $('#ruMoveTo').value.trim();
    await ensureStorageCache();
    renderPathValue($('#ruMoveToText'), v, '未选择目标目录');
  }
  function collectRuleDraft() {
    const action = $('#ruAction').value;
    const moveTo = $('#ruMoveTo').value.trim();
    return {
      id: editingRule?.id,
      name: $('#ruName').value.trim(),
      enabled: editingRule?.enabled ?? true,
      source_dir: $('#ruSourceDir').value.trim(),
      extensions: selectedExts,
      media_type: $('#ruMediaType').value,
      action: action,
      move_to: moveTo,
      dir_template: '',
      dir_template_movie: $('#ruDirTemplateMovie').value.trim(),
      dir_template_episode: $('#ruDirTemplateEpisode').value.trim(),
      name_template: '',
      name_template_movie: $('#ruNameTemplateMovie').value.trim(),
      name_template_episode: $('#ruNameTemplateEpisode').value.trim(),
      // 高级字段：界面已移除，编辑时保留原值，新建时用默认
      title_pattern: editingRule?.title_pattern || '',
      year_min: editingRule?.year_min || 0,
      year_max: editingRule?.year_max || 0,
      min_resolution: editingRule?.min_resolution || '',
      duplicate_action: editingRule?.duplicate_action || 'move',
      duplicate_to: editingRule?.duplicate_to || '',
      dry_run: editingRule?.dry_run || false,
    };
  }
  $('#btnAddRule').addEventListener('click', () => openRuleModal(null));
  $('#btnSaveRule').addEventListener('click', async () => {
    const body = collectRuleDraft();
    if (!body.name) { toast('请填写任务名称', false); return; }
    if (!checkTmdbTemplate()) return;
    if (body.action === 'move' && !body.move_to) { toast('移动模式需要填写目标目录', false); return; }
    try {
      if (editingRule) await api('/rules/' + editingRule.id, { method: 'PUT', body });
      else await api('/rules', { method: 'POST', body });
      toast('已保存');
      $('#modalRule').classList.add('hidden');
      loadRules();
    } catch (e) { toast(e.message, false); }
  });
  $('#btnPreviewDraft').addEventListener('click', () => {
    const body = collectRuleDraft();
    if (body.action === 'move' && !body.move_to) { toast('移动模式需要填写目标目录', false); return; }
    if (!checkTmdbTemplate()) return;
    openRulePreview(body, true);
  });

  // ---------- TMDB 开关感知：未启用时禁用 {{tmdb_id}} 芯片、切换默认目录模板提示、拦截保存 ----------
  let tmdbEnabledNow = true;
  const tplNoTMDB = {
    ruDirTemplateMovie: '{{title}}({{year}})',
    ruDirTemplateEpisode: '{{title}}({{year}})/season {{season}}',
  };
  const tplWithTMDB = {
    ruDirTemplateMovie: '{{title}}({{year}}){{{tmdb_id}}}',
    ruDirTemplateEpisode: '{{title}}({{year}}){{{tmdb_id}}}/season {{season}}',
  };
  function applyTmdbAvailability() {
    const chip = $('.tpl-chip[data-var="{{tmdb_id}}"]');
    if (chip) {
      chip.disabled = !tmdbEnabledNow;
      chip.classList.toggle('tpl-chip-disabled', !tmdbEnabledNow);
      chip.title = tmdbEnabledNow ? '' : 'TMDB 未启用：请先在「TMDB 设置」中启用并填写 API Key 后再使用 {{tmdb_id}}';
    }
    Object.keys(tplNoTMDB).forEach((id) => {
      const el = $('#' + id);
      if (el) el.placeholder = tmdbEnabledNow ? tplWithTMDB[id] : tplNoTMDB[id];
    });
    const hint = $('#tmdbOffHint');
    if (hint) hint.classList.toggle('hidden', tmdbEnabledNow);
  }
  async function refreshTmdbAvailability() {
    try {
      const st = await api('/status');
      tmdbEnabledNow = !!st.tmdb_enabled;
    } catch (e) { /* 状态获取失败时保持上一次开关，后端仍会硬校验 */ }
    applyTmdbAvailability();
  }
  function checkTmdbTemplate() {
    if (tmdbEnabledNow) return true;
    const bad = ['#ruDirTemplateMovie', '#ruDirTemplateEpisode', '#ruNameTemplateMovie', '#ruNameTemplateEpisode']
      .some((sel) => $(sel).value.includes('tmdb_id'));
    if (bad) toast('TMDB 校验未启用，模板中不能使用 {{tmdb_id}}；请先在「TMDB 设置」中启用并填写 API Key，或从模板中移除该变量', false);
    return !bad;
  }

  // ---------- 模板变量快捷插入（插入到最后聚焦的模板框：电影/剧集文件名模板 / 电影/剧集目录模板） ----------
  let lastTplInput = null;
  ['#ruNameTemplateMovie', '#ruNameTemplateEpisode', '#ruDirTemplateMovie', '#ruDirTemplateEpisode'].forEach((sel) => {
    $(sel).addEventListener('focus', () => { lastTplInput = $(sel); });
  });
  $$('.tpl-chip').forEach((chip) => chip.addEventListener('click', () => {
    if (chip.disabled) return;
    const input = (lastTplInput && !lastTplInput.closest('.hidden')) ? lastTplInput : firstVisibleTplInput();
    const token = chip.dataset.var;
    const s = input.selectionStart ?? input.value.length;
    const e = input.selectionEnd ?? input.value.length;
    input.value = input.value.slice(0, s) + token + input.value.slice(e);
    const pos = s + token.length;
    input.focus();
    input.setSelectionRange(pos, pos);
  }));

  // ---------- 操作方式下拉 ----------
  $('#ruActionTrigger').addEventListener('click', (e) => {
    e.stopPropagation();
    const willShow = $('#ruActionPanel').classList.contains('hidden');
    $$('.cs-panel').forEach((p) => p.classList.add('hidden'));
    $('#ruActionPanel').classList.toggle('hidden', !willShow);
  });
  $('#ruActionPanel').querySelectorAll('.cs-option').forEach((o) => o.addEventListener('click', () => {
    setAction(o.dataset.value);
    $('#ruActionPanel').classList.add('hidden');
  }));
  $('#ruMediaType').addEventListener('change', () => setMediaType($('#ruMediaType').value));

  // ---------- 文件夹选择器 ----------
  let pickerStorage = null;
  let pickerPath = '/';
  let pickerTarget = 'source'; // source=整理目录 / target=目标目录
  function updatePickerContext() {
    const st = storageCache.find((x) => x.id === pickerStorage);
    const pathValue = pickerPath || '/';
    $('#pickPath').value = pathValue;
    const segs = pathValue.split('/').filter(Boolean);
    $('#pickBreadcrumb').innerHTML = `<span class="pick-crumb-storage">${esc(st ? st.name : '未选择存储')}</span>` +
      (segs.length
        ? segs.map((seg) => `<span class="pick-crumb-sep">/</span><span class="pick-crumb-seg">${esc(seg)}</span>`).join('')
        : '<span class="pick-crumb-sep">/</span><span class="pick-crumb-root">根目录</span>');
    $('#pickHint').textContent = pickerStorage
      ? `已选择：${formatPathInline(pickerStorage + ':' + pathValue)}`
      : '选择一个文件夹，或点击「选择当前目录」';
  }
  async function openPicker(target) {
    pickerTarget = target || 'source';
    $('#pickerTitle').textContent = pickerTarget === 'target' ? '选择目标目录' : '选择整理目录';
    $('#modalPicker').classList.remove('hidden');
    try {
      const storages = await api('/storages');
      storageCache = storages || [];
      const enabled = storages.filter((s) => s.enabled);
      const panel = $('#pickStoragePanel');
      panel.innerHTML = enabled.map((s) =>
        `<div class="cs-option" data-value="${esc(s.id)}">${esc(storageOptionLabel(s))}</div>`).join('');
      if (!enabled.length) {
        $('#pickStorageText').textContent = '选择存储';
        $('#pickStorage').value = '';
        $('#pickBreadcrumb').textContent = '暂无可用存储';
        $('#pickHint').textContent = '请先在「存储」页添加并启用存储';
        $('#pickList').innerHTML = '<div class="picker-empty">暂无启用的存储，请先在「存储」页添加</div>';
        return;
      }
      // 优先定位到该规则当前已选目录，用户打开时能直接看到自己原来选了什么。
      const currentRaw = (pickerTarget === 'target' ? $('#ruMoveTo').value : $('#ruSourceDir').value).trim();
      const parsed = parseStoredPath(currentRaw);
      let initialStorage = enabled[0].id;
      let initialPath = '/';
      if (parsed && parsed.storage && parsed.storage.enabled && enabled.some((s) => s.id === parsed.storage.id)) {
        initialStorage = parsed.storage.id;
        let p = (parsed.path || '/').replace(/\\/g, '/');
        if (!p.startsWith('/')) p = '/' + p;
        const tpl = p.indexOf('{{');
        if (tpl >= 0) p = p.slice(0, tpl).replace(/\/+$/, '') || '/';
        initialPath = p || '/';
      }
      pickerStorage = initialStorage;
      $('#pickStorage').value = pickerStorage;
      const selectedStorage = enabled.find((s) => s.id === pickerStorage) || enabled[0];
      $('#pickStorageText').textContent = storageOptionLabel(selectedStorage);
      panel.querySelectorAll('.cs-option').forEach((o) =>
        o.classList.toggle('selected', o.dataset.value === pickerStorage));
      const opened = await browsePicker(initialPath);
      if (!opened && initialPath !== '/') {
        // 规则里原先引用的目录可能不存在（例如切换过存储类型），自动回退到该存储根目录继续选择。
        await browsePicker('/');
      }
    } catch (e) { toast(e.message, false); }
  }
  // 存储下拉（自定义）
  $('#pickStorageTrigger').addEventListener('click', (e) => {
    e.stopPropagation();
    const willShow = $('#pickStoragePanel').classList.contains('hidden');
    $$('.cs-panel').forEach((p) => p.classList.add('hidden'));
    $('#pickStoragePanel').classList.toggle('hidden', !willShow);
  });
  $('#pickStoragePanel').addEventListener('click', (e) => {
    const opt = e.target.closest('.cs-option');
    if (!opt) return;
    pickerStorage = opt.dataset.value;
    $('#pickStorage').value = pickerStorage;
    const st = storageCache.find((x) => x.id === pickerStorage);
    $('#pickStorageText').textContent = st ? storageOptionLabel(st) : opt.textContent;
    $('#pickStoragePanel').querySelectorAll('.cs-option').forEach((o) => o.classList.toggle('selected', o === opt));
    $('#pickStoragePanel').classList.add('hidden');
    browsePicker('/');
  });
  async function browsePicker(p) {
    pickerPath = p || '/';
    updatePickerContext();
    $('#pickList').innerHTML = '<div class="picker-loading">加载中…</div>';
    try {
      const url = '/browse?storage=' + encodeURIComponent(pickerStorage) + '&path=' + encodeURIComponent(pickerPath) + '&dirs=1';
      const entries = await api(url);
      const list = $('#pickList');
      const normalizePickerPath = (value) => {
        let s = String(value || '');
        if (!s.startsWith('/')) s = '/' + s;
        s = s.replace(/\/{2,}/g, '/');
        if (s.length > 1) s = s.replace(/\/+$/, '');
        return s || '/';
      };
      const dirs = (entries || []).filter((e) => e.is_dir)
        .map((e) => ({ ...e, path: normalizePickerPath(e.path) }));
      let html = '';
      const icoFolder = '<svg viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2Z"/></svg>';
      const icoUp = '<svg viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M9 14 4 9l5-5"/><path d="M4 9h10a6 6 0 0 1 0 12h-2"/></svg>';
      if (pickerPath !== '/') {
        const parent = pickerPath.split('/').slice(0, -1).join('/') || '/';
        html += `<div class="picker-item picker-up" role="button" tabindex="0" data-path="${esc(parent)}"><span class="pico">${icoUp}</span><span class="pname">… 上一级</span></div>`;
      }
      html += dirs.map((e) =>
        `<div class="picker-item isdir" role="button" tabindex="0" data-path="${esc(e.path)}"><span class="pico">${icoFolder}</span><span class="pname">${esc(e.name)}</span></div>`
      ).join('');
      if (!dirs.length && pickerPath === '/') html = '<div class="picker-empty">此目录下没有子文件夹</div>';
      list.innerHTML = html;
      list.querySelectorAll('[data-path]').forEach((item) => {
        const open = () => browsePicker(item.dataset.path);
        item.addEventListener('click', open);
        item.addEventListener('keydown', (e) => {
          if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); open(); }
        });
      });
      return true;
    } catch (e) {
      $('#pickList').innerHTML = '<div class="picker-empty">加载失败：' + esc(e.message) + '</div>';
      return false;
    }
  }
  $('#btnPickSourceDir').addEventListener('click', () => openPicker('source'));
  $('#btnPickTargetDir').addEventListener('click', () => openPicker('target'));
  $('#btnPickConfirm').addEventListener('click', () => {
    if (!pickerStorage) { toast('请先选择存储', false); return; }
    const val = pickerPath && pickerPath !== '/' ? pickerStorage + ':' + pickerPath : pickerStorage + ':/';
    if (pickerTarget === 'target') {
      $('#ruMoveTo').value = val;
      updateTargetDirText();
    } else {
      $('#ruSourceDir').value = val;
      updateSourceDirText();
    }
    $('#modalPicker').classList.add('hidden');
  });
  // 关闭选择器时重置
  $$('#modalPicker [data-close]').forEach((b) => b.addEventListener('click', () => {
    $('#modalPicker').classList.add('hidden');
  }));
  renderExtOptions();

  // ---------- 扫描 ----------
  async function loadScanPage() {
    try {
      const groups = await api('/duplicates');
      await ensureStorageCache();
      const el = $('#dupGroups');
      if (!groups || !groups.length) {
        el.innerHTML = '<div style="color:var(--text-2)">暂无重名分组（先执行一次扫描）</div>';
        return;
      }
      el.innerHTML = groups.map((g) => `
        <div class="dup-group">
          <div class="key">${esc(g.key)}</div>
          ${g.files.map((f) => `<div class="file"><svg viewBox="0 0 24 24" width="13" height="13" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" style="vertical-align:-2px;margin-right:4px"><path d="M6 3h9l4 4v14H6z"/><path d="M14 3v5h5"/></svg>${esc(formatPathInline(f.storage_id + ':' + f.path))} · ${(f.size / 1048576).toFixed(1)}MB</div>`).join('')}
        </div>`).join('');
    } catch (e) { /* 忽略 */ }
  }

  async function runScan(dryRun) {
    $('#scanStatus').textContent = '扫描中…';
    try {
      await api('/scan', { method: 'POST', body: { dry_run: dryRun } });
      toast('扫描已启动');
      pollScan();
    } catch (e) { toast(e.message, false); $('#scanStatus').textContent = ''; }
  }
  function pollScan() {
    const iv = setInterval(async () => {
      try {
        const st = await api('/status');
        if (!st.scanning) {
          clearInterval(iv);
          $('#scanStatus').textContent = '完成';
          loadScanPage();
          loadRules();
          setTimeout(() => { $('#scanStatus').textContent = ''; }, 3000);
        }
      } catch (e) { clearInterval(iv); }
    }, 2000);
  }
  function pollRuleRun(ruleId, ruleName) {
    let ticks = 0;
    const iv = setInterval(async () => {
      if (document.visibilityState !== 'visible') return;
      try {
        const st = await api('/status');
        ruleStatus = st.rule_status || {};
        runningRuleId = st.running_rule_id || '';
        const rs = ruleStatus[ruleId];
        ticks++;
        if (runningRuleId !== ruleId && rs && rs.status !== 'running') {
          clearInterval(iv);
          loadRules();
          if (logRule && logRule.id === ruleId) loadRuleLog();
          toast(`「${ruleName}」${rs.status === 'done' ? '已完成' : '执行失败'}：${rs.total} 项 · 改${rs.renamed} · 移${rs.moved} · 失${rs.failed}`, rs.status === 'done');
          return;
        }
        if (ticks > 3 && !st.scanning) { clearInterval(iv); loadRules(); }
      } catch (e) { clearInterval(iv); }
    }, 800);
  }
  $('#btnScan').addEventListener('click', () => runScan($('#chkDryRun').checked));

  // ---------- 定时任务 ----------
  let scheduleCache = [];
  let editingSchedule = null;
  let scheduleDraft = { triggerType: 'daily', dailyTime: '03:00', intervalMinutes: 60 };
  const TIME_ITEM_HEIGHT = 44;
  let timePickerState = { mode: 'daily', hour: 3, minute: 0 };

  function scheduleTime(v) {
    return v ? String(v).replace('T', ' ').slice(0, 19) : '';
  }
  function pad2(n) {
    return String(n).padStart(2, '0');
  }
  function dailyFromCron(cron) {
    const m = /^(\d{1,2})\s+(\d{1,2})\s+\*\s+\*\s+\*$/.exec(String(cron || '').trim());
    return m ? `${pad2(Number(m[2]))}:${pad2(Number(m[1]))}` : '';
  }
  function formatIntervalText(minutes) {
    const total = Math.max(0, Number(minutes) || 0);
    const h = Math.floor(total / 60);
    const m = total % 60;
    if (h > 0 && m > 0) return `${h} 小时 ${m} 分钟`;
    if (h > 0) return `${h} 小时`;
    return `${m} 分钟`;
  }
  function schedulePlan(s) {
    const trigger = s.trigger_type === 'interval' ? 'interval'
      : (s.trigger_type === 'daily' ? 'daily'
        : (s.trigger_type === 'cron' ? 'cron' : (s.interval_minutes ? 'interval' : 'daily')));
    if (trigger === 'interval') {
      return { trigger, main: `每 ${formatIntervalText(s.interval_minutes)}`, sub: '间隔触发' };
    }
    if (trigger === 'daily') {
      const time = s.daily_time || dailyFromCron(s.cron) || '03:00';
      return { trigger, main: `每天 ${time}`, sub: s.cron ? `Cron · ${s.cron}` : '每天定时触发' };
    }
    return { trigger, main: s.cron || '自定义 Cron', sub: '自定义 Cron' };
  }
  function renderScheduleTimeCard() {
    const isInterval = scheduleDraft.triggerType === 'interval';
    $('#schTriggerType').value = scheduleDraft.triggerType;
    $$('#schTriggerTabs .trigger-tab').forEach((b) => {
      const active = b.dataset.trigger === scheduleDraft.triggerType;
      b.classList.toggle('active', active);
      b.setAttribute('aria-selected', String(active));
    });
    if (isInterval) {
      const mins = scheduleDraft.intervalMinutes;
      $('#schTimeLabel').textContent = '间隔时长（时 : 分）';
      $('#schTimeDisplay').textContent = `${pad2(Math.floor(mins / 60))}:${pad2(mins % 60)}`;
      $('#schTimeDesc').textContent = `每隔 ${formatIntervalText(mins)}执行一次`;
      $('#schTriggerHint').textContent = '启用后将从保存时刻开始计时，每隔所选时长自动执行绑定的整理规则。';
    } else {
      $('#schTimeLabel').textContent = '每天执行时间';
      $('#schTimeDisplay').textContent = scheduleDraft.dailyTime;
      $('#schTimeDesc').textContent = `每天 ${scheduleDraft.dailyTime} 执行一次`;
      $('#schTriggerHint').textContent = '将在每天的所选时间自动执行绑定的整理规则。';
    }
  }
  function scheduleRuleDesc(r) {
    const type = r.media_type === 'movie' ? '仅电影' : (r.media_type === 'episode' ? '仅剧集' : '自动识别');
    const action = r.action === 'rename_in_place' ? '原地重命名' : (r.dry_run ? '演练 · 移动到新目录' : '移动到新目录');
    return `${type} · ${action}`;
  }
  function renderScheduleRulePreview() {
    const r = ruleCache.find((x) => x.id === $('#schRule').value);
    const el = $('#schRulePreview');
    if (!r) {
      el.innerHTML = '<div class="meta">请选择一条整理规则</div>';
      return;
    }
    const sourceText = r.source_dir ? formatPathInline(r.source_dir) : '全部存储';
    const targetText = r.action === 'rename_in_place' ? '原地重命名' : (r.move_to ? formatPathInline(r.move_to) : '—');
    el.innerHTML = `<div class="name">${esc(r.name || r.id)} ${r.enabled ? '' : '<span class="badge gray">规则已停用</span>'}</div>
      <div class="meta">${esc(scheduleRuleDesc(r))}</div>
      <div class="meta">源目录：${esc(sourceText)}</div>
      <div class="meta">目标位置：${esc(targetText)}</div>`;
  }
  function setSchRule(v) {
    $('#schRule').value = v;
    const opt = $('#schRulePanel').querySelector(`[data-value="${v}"]`);
    $('#schRuleText').textContent = opt ? opt.textContent : '选择整理规则';
    $('#schRulePanel').querySelectorAll('.cs-option').forEach((o) =>
      o.classList.toggle('selected', o.dataset.value === v));
    renderScheduleRulePreview();
  }
  function openScheduleModal(s) {
    if (!ruleCache.length) {
      toast('请先在「整理规则」中创建一条整理规则', false);
      return;
    }
    editingSchedule = s || null;
    $('#scheduleModalTitle').textContent = s ? '编辑定时任务' : '新建定时任务';
    $('#schName').value = s?.name || '';
    $('#schRulePanel').innerHTML = ruleCache.map((r) =>
      `<div class="cs-option" data-value="${esc(r.id)}">${esc(r.name || r.id)}${r.enabled ? '' : '（已停用）'}</div>`).join('');
    const initial = (s && ruleCache.some((r) => r.id === s.rule_id)) ? s.rule_id
      : (ruleCache.find((r) => r.enabled) || ruleCache[0]).id;
    setSchRule(initial);
    scheduleDraft = {
      triggerType: s?.trigger_type === 'interval' ? 'interval' : 'daily',
      dailyTime: s?.daily_time || dailyFromCron(s?.cron) || '03:00',
      intervalMinutes: Number(s?.interval_minutes) > 0 ? Number(s.interval_minutes) : 60,
    };
    $('#schEnabled').checked = s ? !!s.enabled : true;
    renderScheduleRulePreview();
    renderScheduleTimeCard();
    $('#modalSchedule').classList.remove('hidden');
  }
  async function loadSchedule() {
    try {
      const [schedules, rules] = await Promise.all([api('/schedules'), api('/rules')]);
      scheduleCache = schedules || [];
      ruleCache = rules || [];
      if (!storageCache.length) {
        try { storageCache = await api('/storages'); } catch (e) { /* 忽略 */ }
      }
      const tbody = $('#scheduleTable tbody');
      if (!scheduleCache.length) {
        tbody.innerHTML = '<tr><td colspan="7" class="rule-empty">暂无定时任务，点击右上角「新建定时任务」并选择一条整理规则</td></tr>';
        return;
      }
      tbody.innerHTML = scheduleCache.map((s) => {
        const rule = ruleCache.find((r) => r.id === s.rule_id);
        const plan = schedulePlan(s);
        const taskTitle = s.name || (rule ? rule.name || rule.id : '（整理规则不存在）');
        const taskSub = rule
          ? (s.name ? `规则：${esc(rule.name || rule.id)} · ${esc(scheduleRuleDesc(rule))}` : esc(scheduleRuleDesc(rule)))
          : '关联整理规则不存在';
        let statusHtml;
        if (s.running) statusHtml = '<span class="badge blue">执行中</span>';
        else if (!s.enabled) statusHtml = '<span class="badge gray">已停用</span>';
        else if (!rule || !rule.enabled) statusHtml = '<span class="badge yellow">已启用 · 规则已停用</span>';
        else statusHtml = '<span class="badge green">已启用</span>';
        const next = s.enabled ? scheduleTime(s.next_run) : '';
        const last = scheduleTime(s.last_run);
        return `<tr>
          <td class="sched-switch-cell"><label class="switch switch-sm"><input type="checkbox" data-sch-toggle="${esc(s.id)}"${s.enabled ? ' checked' : ''}><span class="switch-track"><span class="switch-thumb"></span></span></label></td>
          <td>
            <div class="rule-task-title">${esc(taskTitle)}</div>
            <div class="rule-task-sub">${taskSub}</div>
          </td>
          <td>
            <div class="rule-task-title${plan.trigger === 'cron' ? ' sched-cron' : ''}">${esc(plan.main)}</div>
            <div class="rule-task-sub">${esc(plan.sub)}</div>
          </td>
          <td>${statusHtml}</td>
          <td><span class="sched-time${next ? '' : ' empty'}">${esc(next || '—')}</span></td>
          <td><span class="sched-time${last ? '' : ' empty'}">${esc(last || '—')}</span></td>
          <td>
            <div class="rule-ops">
              <button type="button" class="rule-op" data-sch-run="${esc(s.id)}" title="立即运行一次">${ruleIcons.play}</button>
              <button type="button" class="rule-op" data-sch-edit="${esc(s.id)}" title="编辑">${ruleIcons.edit}</button>
              <button type="button" class="rule-op danger" data-sch-del="${esc(s.id)}" title="删除">${ruleIcons.del}</button>
            </div>
          </td>
        </tr>`;
      }).join('');
      tbody.querySelectorAll('[data-sch-toggle]').forEach((cb) => cb.addEventListener('change', async () => {
        const sc = scheduleCache.find((x) => x.id === cb.dataset.schToggle);
        if (!sc) return;
        try {
          await api('/schedules/' + encodeURIComponent(sc.id), { method: 'PUT', body: {
            name: sc.name || '',
            rule_id: sc.rule_id,
            enabled: cb.checked,
            trigger_type: sc.trigger_type,
            daily_time: sc.daily_time || '',
            interval_minutes: sc.interval_minutes || 0,
            cron: sc.cron || '',
          } });
          toast(cb.checked ? '任务已启用' : '任务已停用');
        } catch (e) { toast(e.message, false); }
        loadSchedule();
      }));
      tbody.querySelectorAll('[data-sch-run]').forEach((b) => b.addEventListener('click', async () => {
        const sc = scheduleCache.find((x) => x.id === b.dataset.schRun);
        if (!sc) return;
        const rule = ruleCache.find((r) => r.id === sc.rule_id);
        if (!rule) { toast('关联整理规则不存在', false); return; }
        if (!rule.enabled) { toast('关联规则已停用，请先启用该规则', false); return; }
        try {
          await api('/scan', { method: 'POST', body: { dry_run: !!rule.dry_run, rule_id: rule.id } });
          toast('已启动：' + (sc.name || rule.name || rule.id));
        } catch (e) { toast(e.message, false); }
      }));
      tbody.querySelectorAll('[data-sch-edit]').forEach((b) => b.addEventListener('click', () =>
        openScheduleModal(scheduleCache.find((x) => x.id === b.dataset.schEdit))));
      tbody.querySelectorAll('[data-sch-del]').forEach((b) => b.addEventListener('click', async () => {
        if (!(await appConfirm('确定删除该定时任务？', { title: '删除定时任务', okText: '确定删除' }))) return;
        try {
          await api('/schedules/' + encodeURIComponent(b.dataset.schDel), { method: 'DELETE' });
          toast('已删除');
          loadSchedule();
        } catch (e) { toast(e.message, false); }
      }));
    } catch (e) { toast(e.message, false); }
  }
  $('#btnAddSchedule').addEventListener('click', async () => {
    if (!ruleCache.length) {
      try { ruleCache = await api('/rules'); } catch (e) { /* 忽略 */ }
    }
    if (!ruleCache.length) {
      toast('请先在「整理规则」中创建一条整理规则', false);
      return;
    }
    openScheduleModal(null);
  });
  $('#schRuleTrigger').addEventListener('click', (e) => {
    e.stopPropagation();
    const willShow = $('#schRulePanel').classList.contains('hidden');
    $$('.cs-panel').forEach((p) => p.classList.add('hidden'));
    $('#schRulePanel').classList.toggle('hidden', !willShow);
  });
  $('#schRulePanel').addEventListener('click', (e) => {
    const opt = e.target.closest('.cs-option');
    if (!opt) return;
    setSchRule(opt.dataset.value);
    $('#schRulePanel').classList.add('hidden');
  });
  $$('#schTriggerTabs .trigger-tab').forEach((b) => b.addEventListener('click', () => {
    scheduleDraft.triggerType = b.dataset.trigger;
    renderScheduleTimeCard();
  }));

  function markWheelActive(el, index) {
    el.querySelectorAll('.time-wheel-item').forEach((it, i) => {
      it.classList.toggle('is-active', i === index);
      it.setAttribute('aria-selected', String(i === index));
    });
  }
  function setWheelValue(which, val) {
    const el = which === 'hour' ? $('#wheelHours') : $('#wheelMinutes');
    const v = Math.max(0, Math.min(el.children.length - 1, val));
    if (which === 'hour') timePickerState.hour = v;
    else timePickerState.minute = v;
    markWheelActive(el, v);
    el.scrollTo({ top: v * TIME_ITEM_HEIGHT, behavior: 'smooth' });
    $('#timePickerError').classList.add('hidden');
  }
  function syncWheel(which) {
    const el = which === 'hour' ? $('#wheelHours') : $('#wheelMinutes');
    const max = el.children.length - 1;
    const idx = Math.max(0, Math.min(max, Math.round(el.scrollTop / TIME_ITEM_HEIGHT)));
    if (which === 'hour') timePickerState.hour = idx;
    else timePickerState.minute = idx;
    markWheelActive(el, idx);
    $('#timePickerError').classList.add('hidden');
  }
  function initTimeWheels() {
    const hEl = $('#wheelHours');
    const mEl = $('#wheelMinutes');
    hEl.innerHTML = Array.from({ length: 24 }, (_, i) =>
      `<div class="time-wheel-item" role="option" data-value="${i}">${pad2(i)}</div>`).join('');
    mEl.innerHTML = Array.from({ length: 60 }, (_, i) =>
      `<div class="time-wheel-item" role="option" data-value="${i}">${pad2(i)}</div>`).join('');
    hEl.addEventListener('scroll', () => syncWheel('hour'));
    mEl.addEventListener('scroll', () => syncWheel('minute'));
    const onPick = (which) => (e) => {
      const item = e.target.closest('.time-wheel-item');
      if (!item) return;
      setWheelValue(which, Number(item.dataset.value));
    };
    hEl.addEventListener('click', onPick('hour'));
    mEl.addEventListener('click', onPick('minute'));
    const onKey = (which) => (e) => {
      if (!['ArrowUp', 'ArrowDown', 'Enter', ' '].includes(e.key)) return;
      e.preventDefault(); e.stopPropagation();
      const cur = which === 'hour' ? timePickerState.hour : timePickerState.minute;
      if (e.key === 'ArrowUp') setWheelValue(which, cur - 1);
      else if (e.key === 'ArrowDown') setWheelValue(which, cur + 1);
      else confirmTimePicker();
    };
    hEl.addEventListener('keydown', onKey('hour'));
    mEl.addEventListener('keydown', onKey('minute'));
  }
  function openTimePicker() {
    const mode = scheduleDraft.triggerType;
    timePickerState.mode = mode;
    let hour = 0;
    let minute = 0;
    if (mode === 'interval') {
      const mins = Math.max(1, scheduleDraft.intervalMinutes);
      hour = Math.floor(mins / 60);
      minute = mins % 60;
    } else {
      const parts = (scheduleDraft.dailyTime || '03:00').split(':');
      hour = Number(parts[0]) || 0;
      minute = Number(parts[1]) || 0;
    }
    timePickerState.hour = Math.max(0, Math.min(23, hour));
    timePickerState.minute = Math.max(0, Math.min(59, minute));
    $('#timePickerTitle').textContent = mode === 'daily' ? '每天执行时间' : '间隔触发时间';
    $('#timePickerError').classList.add('hidden');
    $('#modalTimePicker').classList.remove('hidden');
    const hEl = $('#wheelHours');
    const mEl = $('#wheelMinutes');
    const apply = () => {
      hEl.scrollTop = timePickerState.hour * TIME_ITEM_HEIGHT;
      mEl.scrollTop = timePickerState.minute * TIME_ITEM_HEIGHT;
      markWheelActive(hEl, timePickerState.hour);
      markWheelActive(mEl, timePickerState.minute);
    };
    apply();
    requestAnimationFrame(apply);
  }
  function closeTimePicker() {
    $('#modalTimePicker').classList.add('hidden');
  }
  function confirmTimePicker() {
    const hour = timePickerState.hour;
    const minute = timePickerState.minute;
    if (timePickerState.mode === 'interval') {
      const total = hour * 60 + minute;
      if (total < 1) {
        const err = $('#timePickerError');
        err.textContent = '间隔时间不能为 00:00，请至少选择 1 分钟';
        err.classList.remove('hidden');
        return;
      }
      scheduleDraft.intervalMinutes = total;
    } else {
      scheduleDraft.dailyTime = `${pad2(hour)}:${pad2(minute)}`;
    }
    closeTimePicker();
    renderScheduleTimeCard();
  }
  initTimeWheels();
  $('#btnPickScheduleTime').addEventListener('click', openTimePicker);
  $('#btnTimeCancel').addEventListener('click', closeTimePicker);
  $('#btnTimeConfirm').addEventListener('click', confirmTimePicker);
  $('#modalTimePicker').addEventListener('click', (e) => {
    if (e.target.id === 'modalTimePicker') closeTimePicker();
  });

  $('#btnSaveSchedule').addEventListener('click', async () => {
    const ruleId = $('#schRule').value;
    if (!ruleId) { toast('请选择要绑定的整理规则', false); return; }
    const body = {
      name: $('#schName').value.trim(),
      rule_id: ruleId,
      enabled: $('#schEnabled').checked,
      trigger_type: scheduleDraft.triggerType,
    };
    if (scheduleDraft.triggerType === 'interval') {
      if (scheduleDraft.intervalMinutes < 1) { toast('间隔时间不能为 0，请至少选择 1 分钟', false); return; }
      body.interval_minutes = scheduleDraft.intervalMinutes;
    } else {
      body.daily_time = scheduleDraft.dailyTime;
    }
    try {
      if (editingSchedule) await api('/schedules/' + encodeURIComponent(editingSchedule.id), { method: 'PUT', body });
      else await api('/schedules', { method: 'POST', body });
      toast('已保存');
      $('#modalSchedule').classList.add('hidden');
      editingSchedule = null;
      loadSchedule();
    } catch (e) { toast(e.message, false); }
  });
  $('#modalSchedule').addEventListener('click', (e) => {
    if (e.target.id === 'modalSchedule') {
      $('#modalSchedule').classList.add('hidden');
      editingSchedule = null;
    }
  });

  // ---------- 识别模型 ----------
  let aiConfigCache = null;
  let aiModelsCache = null;
  let selectedAIModel = '';

  function formatAIModTime(v) {
    return v ? String(v).replace('T', ' ').slice(0, 16) : '';
  }
  function updateAISaveHint() {
    const model = (aiModelsCache?.models || []).find((m) => m.usable && m.path === selectedAIModel);
    const el = $('#aiSaveHint');
    if (!model) {
      el.textContent = '模型目录中没有可用模型，请按「每个模型一个文件夹」放入 .onnx 模型及词表文件。';
      return;
    }
    const configured = aiConfigCache?.model_path || '';
    el.textContent = model.path === configured
      ? `当前选择「${model.name}」，可调整推理线程数后保存。`
      : `已选择「${model.name}」，保存并重启服务后生效。`;
  }
  function renderAIModels() {
    const data = aiModelsCache || { dir: '', models: [] };
    const box = $('#aiModelOptions');
    $('#aiDirPath').textContent = data.dir || '—';
    if (data.error) {
      $('#aiDirMeta').textContent = '读取失败';
      box.innerHTML = `<div class="ai-empty">${esc(data.error)}</div>`;
      updateAISaveHint();
      return;
    }
    const models = data.models || [];
    const usableCount = models.filter((m) => m.usable).length;
    $('#aiDirMeta').textContent = models.length
      ? `${usableCount} 个可用 · 共 ${models.length} 个模型文件`
      : '未找到模型文件夹';
    if (!models.length) {
      box.innerHTML = `<div class="ai-empty">模型目录中没有模型文件夹，请在 <code>${esc(data.dir || '模型目录')}</code> 下为每个模型建一个文件夹（内含 .onnx 与 tokenizer.json）后刷新。</div>`;
      updateAISaveHint();
      return;
    }
    box.innerHTML = models.map((m) => {
      const usable = !!m.usable;
      const selected = usable && m.path === selectedAIModel;
      const current = usable && aiConfigCache?.model_path === m.path;
      const badge = !usable
        ? '<span class="badge yellow">不可用</span>'
        : (current ? '<span class="badge green">当前使用</span>' : '<span class="badge gray">可用</span>');
      const meta = [m.file, m.size_text, formatAIModTime(m.mod_time), !usable ? m.reason : ''].filter(Boolean).map(esc).join(' · ');
      return `<button type="button" class="ai-model-option${selected ? ' selected' : ''}${usable ? '' : ' disabled'}" data-model-path="${esc(m.path)}" ${usable ? '' : 'disabled'} aria-pressed="${selected}">
        <span class="ai-model-check"></span>
        <span class="ai-model-main">
          <span class="ai-model-name">${esc(m.name)}</span>
          <span class="ai-model-meta">${meta}</span>
        </span>
        ${badge}
      </button>`;
    }).join('');
    updateAISaveHint();
  }
  function renderAIStatus(info) {
    const cfgAI = aiConfigCache || {};
    const ready = !!info.ready;
    const error = info.error || '';
    const options = [
      `<div class="ai-option"><div class="ai-option-label">推理状态</div><div class="ai-option-value"><span class="badge ${ready ? 'green' : 'yellow'}">${ready ? '已就绪' : '规则解析模式'}</span></div></div>`,
      `<div class="ai-option"><div class="ai-option-label">当前引擎</div><div class="ai-option-value">${esc(info.engine || '—')}</div></div>`,
      `<div class="ai-option"><div class="ai-option-label">模型目录</div><div class="ai-option-value mono">${esc(aiModelsCache?.dir || '—')}</div></div>`,
      `<div class="ai-option"><label class="ai-option-label" for="aiThreads">推理线程数</label><div class="ai-thread-control"><input type="number" id="aiThreads" min="0" step="1" value="${Number(cfgAI.threads) || 0}"><span>0 = 自动</span></div></div>`,
      `<div class="ai-option"><div class="ai-option-label">输入节点</div><div class="ai-option-value mono">${esc((info.input_nodes || []).join(', ') || '—')}</div></div>`,
      `<div class="ai-option"><div class="ai-option-label">输出节点</div><div class="ai-option-value mono">${esc((info.output_nodes || []).join(', ') || '—')}</div></div>`,
      `<div class="ai-option${error ? ' span-all' : ''}"><div class="ai-option-label">最近错误</div><div class="ai-option-value ${error ? 'error' : 'muted'}">${esc(error || '无')}</div></div>`,
    ];
    $('#aiOptions').innerHTML = options.join('');
  }
  async function loadAI() {
    try {
      const [info, models, cfg] = await Promise.all([api('/ai/info'), api('/ai/models'), api('/config')]);
      aiConfigCache = cfg.ai || {};
      aiModelsCache = models || { dir: '', models: [] };
      const tf = cfg.title_fallback || { enabled: true, max_levels: 3 };
      $('#tfEnabled').checked = tf.enabled !== false;
      $('#tfLevels').value = String(tf.max_levels || 3);
      const usable = (aiModelsCache.models || []).filter((m) => m.usable);
      const configured = aiConfigCache.model_path || '';
      if (usable.some((m) => m.path === configured)) selectedAIModel = configured;
      else if (usable.some((m) => m.path === selectedAIModel)) selectedAIModel = selectedAIModel;
      else selectedAIModel = usable[0]?.path || '';
      renderAIStatus(info);
      renderAIModels();
    } catch (e) { toast(e.message, false); }
  }
  $('#aiModelOptions').addEventListener('click', (e) => {
    const option = e.target.closest('.ai-model-option');
    if (!option || option.disabled) return;
    selectedAIModel = option.dataset.modelPath;
    renderAIModels();
  });
  $('#btnRefreshAIModels').addEventListener('click', () => loadAI());
  $('#btnSaveAI').addEventListener('click', async () => {
    const model = (aiModelsCache?.models || []).find((m) => m.usable && m.path === selectedAIModel);
    if (!model) { toast('请选择可用的模型', false); return; }
    const rawThreads = ($('#aiThreads')?.value ?? '').trim();
    if (!/^\d+$/.test(rawThreads)) { toast('推理线程数需为大于等于 0 的整数', false); return; }
    try {
      const ai = { ...(aiConfigCache || {}), model_path: model.path, threads: Number(rawThreads), enabled: true };
      await api('/config', { method: 'PUT', body: { ai } });
      aiConfigCache = ai;
      toast('已保存模型配置，重启服务后生效');
      await loadAI();
    } catch (e) { toast(e.message, false); }
  });
  $('#btnSaveTitleFallback').addEventListener('click', async () => {
    try {
      await api('/config', { method: 'PUT', body: {
        title_fallback: { enabled: $('#tfEnabled').checked, max_levels: Number($('#tfLevels').value) }
      } });
      toast('已保存目录名补片名规则');
      await loadAI();
    } catch (e) { toast(e.message, false); }
  });

  // ---------- TMDB 设置 ----------
  function renderTMDBStatus(cfg) {
    const badge = $('#tmdbStatusBadge');
    const ready = !!cfg.enabled && !!cfg.api_key_set;
    badge.className = 'badge ' + (ready ? 'green' : (cfg.api_key_set ? 'blue' : 'gray'));
    badge.textContent = ready
      ? (cfg.replace_title === false ? '已启用 · 保留原片名' : '已启用')
      : (cfg.api_key_set ? '已配置 · 未启用' : '未配置 API Key');
  }
  function setTMDBTestResult(text, ok) {
    const el = $('#tmdbTestResult');
    el.textContent = text || '';
    el.className = 'test-result' + (ok === true ? ' ok' : ok === false ? ' err' : '');
  }
  function syncTMDBSwitchState() {
    const on = $('#tmdbEnabled').checked;
    const row = $('#tmdbReplaceRow');
    const input = $('#tmdbReplaceTitle');
    input.disabled = !on;
    row.classList.toggle('disabled', !on);
    row.title = on ? '' : '请先启用 TMDB 片名校验';
  }
  $('#tmdbEnabled').addEventListener('change', syncTMDBSwitchState);
  async function loadTMDB() {
    try {
      const cfg = await api('/tmdb');
      $('#tmdbEnabled').checked = !!cfg.enabled;
      $('#tmdbReplaceTitle').checked = cfg.replace_title !== false;
      $('#tmdbAPIKey').value = cfg.api_key || '';
      $('#tmdbLanguage').value = cfg.language || 'zh-CN';
      syncTMDBSwitchState();
      setTMDBTestResult('', null);
      renderTMDBStatus(cfg);
    } catch (e) { toast(e.message, false); }
  }
  $('#btnToggleTMDBKey').addEventListener('click', () => {
    const input = $('#tmdbAPIKey');
    const show = input.type === 'password';
    input.type = show ? 'text' : 'password';
    $('#btnToggleTMDBKey').textContent = show ? '隐藏' : '显示';
  });
  $('#btnSaveTMDB').addEventListener('click', async () => {
    try {
      const cfg = await api('/tmdb', {
        method: 'PUT',
        body: {
          enabled: $('#tmdbEnabled').checked,
          replace_title: $('#tmdbReplaceTitle').checked,
          api_key: $('#tmdbAPIKey').value.trim(),
          language: $('#tmdbLanguage').value,
        },
      });
      $('#tmdbAPIKey').value = cfg.api_key || '';
      renderTMDBStatus(cfg);
      setTMDBTestResult('设置已保存，下次扫描立即生效', true);
      toast('已保存 TMDB 设置');
    } catch (e) { toast(e.message, false); }
  });
  $('#btnTestTMDB').addEventListener('click', async () => {
    setTMDBTestResult('正在连接 TMDB…', null);
    try {
      const res = await api('/tmdb/test', { method: 'POST', body: { api_key: $('#tmdbAPIKey').value.trim() } });
      if (res.ok) setTMDBTestResult('连接成功' + (res.username ? '（账号：' + res.username + '）' : ''), true);
      else setTMDBTestResult('连接失败：' + (res.error || '未知错误'), false);
    } catch (e) { setTMDBTestResult('连接失败：' + e.message, false); }
  });
  $('#btnTMDBSearch').addEventListener('click', async () => {
    const title = $('#tmdbQuery').value.trim();
    const box = $('#tmdbPreview');
    if (!title) { toast('请输入要搜索的片名', false); return; }
    const year = Number($('#tmdbYear').value) || 0;
    box.classList.remove('hidden');
    box.innerHTML = '<div class="tmdb-preview-msg">正在搜索 TMDB…</div>';
    try {
      const res = await api('/tmdb/search', {
        method: 'POST',
        body: {
          title,
          media_type: $('#tmdbMediaType').value,
          year,
          api_key: $('#tmdbAPIKey').value.trim(),
        },
      });
      if (!res.found) {
        box.innerHTML = `<div class="tmdb-preview-msg"><span class="badge yellow">未找到</span> ${esc(res.reason || 'TMDB 未找到匹配条目')}；整理时将跳过该文件。</div>`;
        return;
      }
      const replaceOn = $('#tmdbReplaceTitle').checked && !$('#tmdbReplaceTitle').disabled;
      const finalTitle = replaceOn ? (res.title || '—') : (res.original_title || title);
      const rows = [
        ['最终片名（用于归档）', finalTitle],
        ['原始片名', res.original_title || '—'],
        ['TMDB 标题', res.tmdb_title || '—'],
        ['类型', res.media_type === 'tv' ? '剧集' : '电影'],
        ['年份', res.year || '—'],
        ['TMDB ID', res.tmdb_id || '—'],
        ['中文名替换', replaceOn ? (res.replaced ? '是（已替换为中文译名）' : '否（未返回译名）') : '否（已关闭中文名替换）'],
      ];
      box.innerHTML = `<div class="tmdb-preview-head"><span class="badge green">已找到</span><span class="tmdb-preview-title">${esc(finalTitle)}</span></div>
        <div class="tmdb-preview-grid-info">${rows.map(([k, v]) => `<div><span>${esc(k)}</span><b>${esc(v)}</b></div>`).join('')}</div>`;
    } catch (e) {
      box.innerHTML = `<div class="tmdb-preview-msg err"><span class="badge red">查询失败</span> ${esc(e.message)}</div>`;
    }
  });

  // ---------- 日志 ----------
  async function loadLogs() {
    try {
      const logs = await api('/logs');
      const tbody = $('#logTable tbody');
      const countEl = $('#logCount');
      if (countEl) countEl.textContent = `最近 ${logs ? logs.length : 0} 条 / 上限 500 条`;
      if (!logs || !logs.length) {
        tbody.innerHTML = '<tr><td colspan="5" style="color:var(--text-2)">暂无日志</td></tr>';
        return;
      }
      await ensureStorageCache();
      const statusBadge = (a) => {
        if (a.category === 'system') {
          if (a.status === 'error') return '<span class="badge red">错误</span>';
          if (a.status === 'warning') return '<span class="badge yellow">警告</span>';
          return '<span class="badge blue">系统</span>';
        }
        if (a.status === 'moved') return '<span class="badge green">已移动</span>';
        if (a.status === 'dry-run') return '<span class="badge blue">演练</span>';
        if (a.status === 'skipped-duplicate') return '<span class="badge yellow">重名跳过</span>';
        return '<span class="badge red">异常</span>';
      };
      tbody.innerHTML = logs.slice(0, 500).map((a) => {
        const time = esc((a.time || '').replace('T', ' ').slice(0, 19));
        if (a.category === 'system') {
          return `<tr class="log-system-row">
            <td>${time}</td>
            <td>${statusBadge(a)}</td>
            <td><span class="log-origin">系统</span></td>
            <td>—</td>
            <td>${esc(a.reason || '')}</td>
          </tr>`;
        }
        return `<tr>
          <td>${time}</td>
          <td>${statusBadge(a)}</td>
          <td>${formatLogPathHTML(a.source)}</td>
          <td>${a.target ? formatLogPathHTML(a.target) : '—'}</td>
          <td>${esc(a.reason || a.info?.title || '')}</td>
        </tr>`;
      }).join('');
    } catch (e) { toast(e.message, false); }
  }
  $('#btnRefreshLogs').addEventListener('click', loadLogs);

  // ---------- 下拉框 → 分段控件 ----------
  function enhanceSegmented(sel) {
    const el = typeof sel === 'string' ? $(sel) : sel;
    if (!el || el.dataset.segEnhanced) return;
    el.dataset.segEnhanced = '1';
    const wrap = document.createElement('div');
    wrap.className = 'seg-control';
    wrap.setAttribute('role', 'radiogroup');
    wrap.setAttribute('aria-label', el.getAttribute('aria-label')
      || el.closest('.field')?.querySelector('span')?.textContent
      || el.closest('.task-field')?.querySelector('.task-field-label')?.textContent
      || '选项');
    el.parentNode.insertBefore(wrap, el);
    el.classList.add('hidden');
    el.setAttribute('aria-hidden', 'true');
    el.tabIndex = -1;
    const render = () => {
      wrap.innerHTML = '';
      Array.from(el.options).forEach((o) => {
        const active = o.value === el.value;
        const b = document.createElement('button');
        b.type = 'button';
        b.setAttribute('role', 'radio');
        b.setAttribute('aria-checked', String(active));
        b.className = 'seg-item' + (active ? ' active' : '');
        b.textContent = o.dataset.segLabel || o.textContent;
        b.addEventListener('click', () => {
          if (el.value !== o.value) {
            el.value = o.value;
            el.dispatchEvent(new Event('change', { bubbles: true }));
          }
          render();
        });
        wrap.appendChild(b);
      });
    };
    // 拦截 .value 赋值：app.js 各处加载配置后直接写 value，无事件可监听
    let cur = el.value;
    Object.defineProperty(el, 'value', {
      configurable: true,
      get: () => cur,
      set: (nv) => { cur = nv; render(); },
    });
    render();
  }
  ['#tfLevels', '#tmdbLanguage', '#tmdbMediaType', '#ruMediaType'].forEach(enhanceSegmented);

  // ---------- 主题切换 ----------
  const themeBtn = $('#btnTheme');
  function syncThemeButton() {
    const dark = document.documentElement.dataset.theme === 'dark';
    themeBtn.setAttribute('aria-pressed', String(dark));
    themeBtn.setAttribute('aria-label', dark ? '切换为浅色外观' : '切换为深色外观');
    themeBtn.title = dark ? '切换为浅色外观' : '切换为深色外观';
  }
  syncThemeButton();
  themeBtn.addEventListener('click', () => {
    const next = document.documentElement.dataset.theme === 'dark' ? 'light' : 'dark';
    document.documentElement.dataset.theme = next;
    syncThemeButton();
    try { localStorage.setItem('mediasorter-theme', next); } catch (e) { /* 忽略 */ }
  });

  // 折叠侧栏时保留悬停提示；点击遮罩关闭最上层弹窗
  $$('.nav-item').forEach((n) => { n.title = n.getAttribute('aria-label') || n.textContent.trim(); });
  document.addEventListener('click', (e) => {
    if (e.target.classList && e.target.classList.contains('modal') && e.target.id !== 'modalConfirm') {
      closeTopModal();
    }
  });

  // ---------- 登录 ----------
  let appLoopStarted = false;
  function showLogin(msg) {
    $('#loginOverlay').classList.remove('hidden');
    if (msg) {
      $('#loginError').textContent = msg;
      $('#loginError').classList.remove('hidden');
    } else {
      $('#loginError').classList.add('hidden');
    }
    setTimeout(() => $('#loginPass').focus(), 60);
  }
  function hideLogin() {
    $('#loginOverlay').classList.add('hidden');
    $('#loginError').classList.add('hidden');
  }
  function startAppLoop() {
    if (appLoopStarted) return;
    appLoopStarted = true;
    loadDashboard();
    setInterval(() => {
      if (document.visibilityState === 'visible') loadDashboard();
    }, 10000);
    document.addEventListener('visibilitychange', () => {
      if (document.visibilityState === 'visible') loadDashboard();
    });
  }
  async function doLogin() {
    const u = $('#loginUser').value.trim();
    const p = $('#loginPass').value;
    if (!u || !p) { showLogin('请输入账号和密码'); return; }
    $('#btnLogin').disabled = true;
    try {
      await api('/login', { method: 'POST', body: { username: u, password: p } });
      $('#loginPass').value = '';
      hideLogin();
      switchView(currentViewName);
      startAppLoop();
      toast('登录成功');
    } catch (e) {
      showLogin(e.message || '登录失败');
    } finally {
      $('#btnLogin').disabled = false;
    }
  }
  $('#btnLogin').addEventListener('click', doLogin);
  ['#loginUser', '#loginPass'].forEach((sel) => $(sel).addEventListener('keydown', (e) => {
    if (e.key === 'Enter') doLogin();
  }));

  async function loadAuthSettings() {
    try {
      const st = await api('/auth/status');
      $('#authCurrentBadge').textContent = '当前账号：' + (st.username || 'admin');
    } catch (e) { /* 401 已统一处理 */ }
  }
  $('#btnSaveAuth').addEventListener('click', async () => {
    const cur = $('#authCurrentPass').value;
    const nu = $('#authNewUser').value.trim();
    const np = $('#authNewPass').value;
    const np2 = $('#authNewPass2').value;
    if (!cur) { toast('请先输入当前密码', false); return; }
    if (np !== np2) { toast('两次输入的新密码不一致', false); return; }
    try {
      await api('/auth/account', { method: 'PUT', body: { current_password: cur, username: nu, password: np } });
      toast('登录设置已保存');
      ['#authCurrentPass', '#authNewUser', '#authNewPass', '#authNewPass2'].forEach((sel) => { $(sel).value = ''; });
      loadAuthSettings();
    } catch (e) { toast(e.message, false); }
  });
  $('#btnLogout').addEventListener('click', async () => {
    try { await api('/logout', { method: 'POST' }); } catch (e) { /* 忽略 */ }
    location.reload();
  });

  // ---------- 初始化 ----------
  (async function boot() {
    try {
      const st = await api('/auth/status');
      if (st.logged_in) startAppLoop();
      else showLogin();
    } catch (e) {
      showLogin();
    }
  })();
})();
