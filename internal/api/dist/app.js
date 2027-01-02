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
      if (res.status === 401 && path !== '/auth/status') { showLogin(); wbAuthLost(); }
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
    schedule:  { title: '定时任务', crumb: '定时任务', sub: '整理任务按绑定规则归档文件；预扫描任务可选择文件夹只预热缓存。' },
    ai:        { title: '识别设置', crumb: '识别设置', sub: '配置识别模型、目录名补片名与 TMDB 片名校验。' },
    cache:     { title: '缓存设置', crumb: '缓存设置', sub: '配置文件扫描缓存与 AI 解析缓存：开关、保存时间、容量与缺失确认。' },
    logs:      { title: '日志', crumb: '日志', sub: '查看系统运行与文件整理日志，最多保留最近 500 条。' },
    settings:  { title: '设置', crumb: '设置', sub: '管理 Web 控制台登录账号与密码。' },
  };
  viewMeta.queue = { title: '待整理', crumb: '待整理', sub: '按已配置的整理规则查看来源与目标；仅在你点击「生成预览」时计算只读整理计划。' };
  viewMeta.history = { title: '最近完成', crumb: '最近完成', sub: '仅展示服务日志中已完成的整理记录。' };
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
    wbSyncNav(name);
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
    wbRefreshAll();
    switch (name) {
      case 'dashboard': loadDashboard(); break;
      case 'storages': loadStorages(); break;
      case 'rules': loadRules(); break;
      case 'scan': loadScanPage(); break;
      case 'schedule': loadSchedule(); break;
      case 'ai': loadAI(); loadTMDB(); break;
      case 'cache': loadCacheSettings(); if (cacheTabState === 'content') loadCacheContent(); if (cacheTabState === 'tmdb') loadTMDBCache(); break;
      case 'logs': loadLogs(); break;
      case 'settings': loadAuthSettings(); break;
    }
  }

  // ---------- 总览 ----------
  async function loadDashboard() {
    try {
      loadCacheStats();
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

  // ---------- 总览：缓存管理 ----------
  function formatCacheBytes(bytes) {
    const n = Number(bytes || 0);
    if (n < 1024) return n + ' B';
    if (n < 1024 * 1024) return (n / 1024).toFixed(1) + ' KB';
    return (n / (1024 * 1024)).toFixed(2) + ' MB';
  }
  function formatRate(rate) {
    return (Number(rate || 0) * 100).toFixed(1) + '%';
  }
  async function loadCacheStats() {
    try {
      const st = await api('/cache/stats');
      $('#cacheOverallRate').textContent = st.enabled ? formatRate(st.overall_hit_rate) : '已关闭';
      $('#cacheSize').textContent = st.enabled ? formatCacheBytes(st.database_size) : '—';
      // 文件扫描缓存
      const fs = st.file_scan || {};
      const scanOn = st.enabled && fs.enabled;
      $('#cacheScanBadge').textContent = st.enabled ? (scanOn ? '启用' : '关闭') : '关闭';
      $('#cacheScanBadge').className = 'badge ' + (scanOn ? 'green' : 'gray');
      $('#cacheScanRate').textContent = scanOn ? formatRate(fs.hit_rate) : '—';
      $('#cacheScanRecords').textContent = scanOn ? String(fs.records || 0) : '—';
      $('#cacheScanSkipped').textContent = scanOn ? `${fs.unchanged_files || 0} / ${fs.total_files || 0}` : '—';
      $('#cacheScanMissing').textContent = scanOn ? String(fs.missing_files || 0) : '—';
      // AI 解析缓存
      const ap = st.ai_parse || {};
      const parseOn = st.enabled && ap.enabled;
      $('#cacheParseBadge').textContent = st.enabled ? (parseOn ? '启用' : '关闭') : '关闭';
      $('#cacheParseBadge').className = 'badge ' + (parseOn ? 'green' : 'gray');
      $('#cacheParseRate').textContent = parseOn ? formatRate(ap.hit_rate) : '—';
      $('#cacheParseRecords').textContent = parseOn ? String(ap.entries || 0) : '—';
      $('#cacheParseHits').textContent = parseOn ? `${ap.hits || 0} / ${ap.misses || 0}` : '—';
      $('#cacheParseInference').textContent = parseOn ? String(ap.inferences || 0) : '—';
      // 远程元数据缓存
      const md = st.metadata || {};
      const metaOn = st.enabled && md.enabled;
      $('#cacheMetaBadge').textContent = st.enabled ? (metaOn ? '启用' : '关闭') : '关闭';
      $('#cacheMetaBadge').className = 'badge ' + (metaOn ? 'green' : 'gray');
      $('#cacheMetaRate').textContent = metaOn ? formatRate(md.hit_rate) : '—';
      $('#cacheMetaRecords').textContent = metaOn ? String(md.entries || 0) : '—';
      $('#cacheMetaTtl').textContent = metaOn ? (md.ttl_seconds > 0 ? Math.round(md.ttl_seconds / 60) + ' 分钟' : '不缓存') : '—';
      $('#cacheMetaFallbacks').textContent = metaOn ? String(md.fallbacks || 0) : '—';
      $('#cacheRuns').textContent = st.enabled ? String(fs.runs || 0) : '—';
      const hint = $('#cacheManageHint');
      if (!st.enabled) {
        hint.textContent = '缓存系统已在「缓存设置」中关闭；开启后此处展示命中率与容量，可按需清理或重建。';
      } else {
        const last = fs.last_run ? String(fs.last_run).replace('T', ' ').slice(5, 16) : '暂无';
        hint.textContent = `最近扫描批次 ${last} · 清理与重建不会触碰媒体文件。`;
      }
    } catch (e) { /* 静默失败，避免影响总览其他数据 */ }
  }
  $('#btnCacheRefresh').addEventListener('click', async () => {
    await loadCacheStats();
    toast('缓存统计已刷新');
  });
  $('#cacheClearTrigger').addEventListener('click', (e) => {
    e.stopPropagation();
    const willShow = $('#cacheClearPanel').classList.contains('hidden');
    $$('.cs-panel').forEach((p) => p.classList.add('hidden'));
    $('#cacheClearPanel').classList.toggle('hidden', !willShow);
  });
  $('#cacheClearPanel').addEventListener('click', (e) => {
    const opt = e.target.closest('.cs-option');
    if (!opt) return;
    $('#cacheClearScope').value = opt.dataset.value;
    $('#cacheClearText').textContent = opt.textContent.trim();
    $$('#cacheClearPanel .cs-option').forEach((o) => o.classList.toggle('selected', o === opt));
    $('#cacheClearPanel').classList.add('hidden');
  });
  $('#btnCacheClear').addEventListener('click', async () => {
    const scope = $('#cacheClearScope').value || 'all';
    const label = $('#cacheClearText').textContent.trim();
    if (!(await appConfirm(`确定清理「${label}」？索引与解析结果将重新建立，媒体文件不受影响。`, { title: '清理缓存', okText: '确定清理' }))) return;
    try {
      const res = await api('/cache/clear', { method: 'POST', body: { scope } });
      toast(res.message || '缓存已清理');
      loadCacheStats();
    } catch (e) { toast(e.message, false); }
  });
  $('#btnCacheRebuild').addEventListener('click', async () => {
    if (!(await appConfirm('将清空全部缓存并启动一次只读预扫描重建索引，不会移动或删除媒体文件。确定继续？', { title: '重建缓存', okText: '开始重建' }))) return;
    try {
      await api('/cache/clear', { method: 'POST', body: { scope: 'all' } });
      const res = await api('/prescan', { method: 'POST', body: {} });
      toast(res.message || '预扫描已在后台启动');
      loadCacheStats();
    } catch (e) { toast(e.message, false); }
  });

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
    if (!$('#ruMediaTypeWrap')?.contains(e.target)) $('#ruMediaTypePanel')?.classList.add('hidden');
    if (!$('#pickStorageWrap').contains(e.target)) $('#pickStoragePanel').classList.add('hidden');
if (!$('#schRuleWrap').contains(e.target)) $('#schRulePanel').classList.add('hidden');
if (!$('#stTypeWrap').contains(e.target)) $('#stTypePanel').classList.add('hidden');
if (!$('#cacheClearWrap').contains(e.target)) $('#cacheClearPanel').classList.add('hidden');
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
    $('#pickerTitle').textContent = pickerTarget === 'target' ? '选择目标目录'
      : (pickerTarget === 'prescan' ? '选择预扫描目录' : '选择整理目录');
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
      const currentRaw = (pickerTarget === 'target' ? $('#ruMoveTo').value
        : (pickerTarget === 'prescan' ? $('#schScanScope').value : $('#ruSourceDir').value)).trim();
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
  $('#btnPickScanScope').addEventListener('click', () => openPicker('prescan'));
  $('#btnPickConfirm').addEventListener('click', () => {
    if (!pickerStorage) { toast('请先选择存储', false); return; }
    const val = pickerPath && pickerPath !== '/' ? pickerStorage + ':' + pickerPath : pickerStorage + ':/';
    if (pickerTarget === 'target') {
      $('#ruMoveTo').value = val;
      updateTargetDirText();
    } else {
      if (pickerTarget === 'prescan') {
        $('#schScanScope').value = val;
        updateSchScanScopeText();
      } else {
        $('#ruSourceDir').value = val;
        updateSourceDirText();
      }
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
      $('#schTriggerHint').textContent = scheduleDraft.taskType === 'prescan'
        ? '启用后将从保存时刻开始计时，每隔所选时长自动执行预扫描。'
        : '启用后将从保存时刻开始计时，每隔所选时长自动执行绑定的整理规则。';
    } else {
      $('#schTimeLabel').textContent = '每天执行时间';
      $('#schTimeDisplay').textContent = scheduleDraft.dailyTime;
      $('#schTimeDesc').textContent = `每天 ${scheduleDraft.dailyTime} 执行一次`;
      $('#schTriggerHint').textContent = scheduleDraft.taskType === 'prescan'
        ? '将在每天的所选时间自动执行预扫描，刷新缓存索引。'
      : '将在每天的所选时间自动执行绑定的整理规则。';
    }
  }
  function scanScopeLabel(scope) {
    const raw = String(scope || '').trim();
    if (!raw) return '全部存储';
    const p = parseStoredPath(raw);
    if (!p) return raw;
    return `${p.name} · ${p.displayPath}`;
  }
  function updateSchScanScopeText() {
    $('#schScanScopeText').textContent = scanScopeLabel($('#schScanScope').value);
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
    editingSchedule = s || null;
    const taskType = s
      ? (s.task_type === 'prescan' ? 'prescan' : 'organize')
      : (scheduleDraft?.taskType === 'prescan' ? 'prescan' : 'organize');
    if (taskType === 'organize' && !ruleCache.length) {
      toast('请先在「整理规则」中创建一条整理规则', false);
      return;
    }
    $('#scheduleModalTitle').textContent = s ? '编辑定时任务' : (taskType === 'prescan' ? '新建预扫描任务' : '新建定时任务');
    $('#schName').value = s?.name || '';
    $('#schScanScope').value = s?.scan_scope || '';
    $('#schRulePanel').innerHTML = ruleCache.map((r) =>
      `<div class="cs-option" data-value="${esc(r.id)}">${esc(r.name || r.id)}${r.enabled ? '' : '（已停用）'}</div>`).join('');
    const initial = (s && ruleCache.some((r) => r.id === s.rule_id)) ? s.rule_id
      : (ruleCache.find((r) => r.enabled) || ruleCache[0]).id;
    setSchRule(initial || '');
    scheduleDraft = {
      taskType,
      triggerType: s?.trigger_type === 'interval' ? 'interval' : 'daily',
      dailyTime: s?.daily_time || dailyFromCron(s?.cron) || '03:00',
      intervalMinutes: Number(s?.interval_minutes) > 0 ? Number(s.interval_minutes) : 60,
    };
    $('#schEnabled').checked = s ? !!s.enabled : true;
    updateSchScanScopeText();
    syncScheduleTaskTypeUI();
    renderScheduleRulePreview();
    renderScheduleTimeCard();
    $('#modalSchedule').classList.remove('hidden');
  }
  function syncScheduleTaskTypeUI() {
    const prescan = scheduleDraft.taskType === 'prescan';
    $$('#schTaskTypeTabs .trigger-tab').forEach((b) => {
      const active = b.dataset.taskType === scheduleDraft.taskType;
      b.classList.toggle('active', active);
      b.setAttribute('aria-selected', String(active));
    });
    $('#schRuleField').classList.toggle('hidden', prescan);
    $('#schRulePreview').classList.toggle('hidden', prescan);
    $('#schScanScopeField').classList.toggle('hidden', !prescan);
    $('#schPrescanHint').classList.toggle('hidden', !prescan);
    $('#schNameLabel').textContent = prescan ? '任务名称（可选，留空显示「预扫描」）' : '任务名称（可选，留空显示关联规则名）';
    $('#schName').placeholder = prescan ? '如：每日预扫描缓存' : '如：夜间整理电影';
    $('#schTaskTypeHint').textContent = prescan
      ? '只遍历并更新缓存，不移动或重命名文件，无需绑定整理规则。'
      : '按绑定的整理规则扫描并归档文件。';
    $('#schTriggerHint').textContent = prescan
      ? '将在所选时间自动执行预扫描，刷新缓存索引。'
      : '将在所选时间自动执行绑定的整理规则。';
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
        tbody.innerHTML = '<tr><td colspan="7" class="rule-empty">暂无定时任务，点击右上角「新建定时任务」，任务类型可选整理或预扫描</td></tr>';
        return;
      }
      tbody.innerHTML = scheduleCache.map((s) => {
        const prescan = s.task_type === 'prescan';
        const rule = ruleCache.find((r) => r.id === s.rule_id);
        const plan = schedulePlan(s);
        const taskTitle = s.name || (prescan ? '预扫描' : (rule ? rule.name || rule.id : '（整理规则不存在）'));
        const taskSub = prescan
          ? `<span class="badge blue">预扫描</span> ${esc(scanScopeLabel(s.scan_scope))} · 只更新缓存，不移动文件`
          : (rule
          ? (s.name ? `规则：${esc(rule.name || rule.id)} · ${esc(scheduleRuleDesc(rule))}` : esc(scheduleRuleDesc(rule)))
          : '关联整理规则不存在');
        let statusHtml;
        if (s.running) statusHtml = '<span class="badge blue">执行中</span>';
        else if (!s.enabled) statusHtml = '<span class="badge gray">已停用</span>';
        else if (!prescan && (!rule || !rule.enabled)) statusHtml = '<span class="badge yellow">已启用 · 规则已停用</span>';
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
            task_type: sc.task_type || 'organize',
            rule_id: sc.rule_id,
            scan_scope: sc.scan_scope || '',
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
        if (sc.task_type === 'prescan') {
          try {
            await api('/prescan', { method: 'POST', body: { scope: sc.scan_scope || '' } });
            toast('已启动预扫描：' + scanScopeLabel(sc.scan_scope));
          } catch (e) { toast(e.message, false); }
          return;
        }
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
    try { storageCache = storageCache.length ? storageCache : await api('/storages'); } catch (e) { /* 忽略 */ }
    scheduleDraft = { ...(scheduleDraft || {}), taskType: 'organize' };
    openScheduleModal(null);
  });
  $$('#schTaskTypeTabs .trigger-tab').forEach((b) => b.addEventListener('click', () => {
    scheduleDraft.taskType = b.dataset.taskType;
    syncScheduleTaskTypeUI();
    renderScheduleTimeCard();
  }));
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
    const taskType = scheduleDraft.taskType === 'prescan' ? 'prescan' : 'organize';
    const ruleId = taskType === 'prescan' ? '' : $('#schRule').value;
    if (taskType === 'organize' && !ruleId) { toast('请选择要绑定的整理规则', false); return; }
    const scanScope = taskType === 'prescan' ? $('#schScanScope').value.trim() : '';
    if (taskType === 'prescan' && !scanScope) { toast('请选择预扫描的文件夹', false); return; }
    const body = {
      name: $('#schName').value.trim(),
      task_type: taskType,
      rule_id: ruleId,
      scan_scope: scanScope,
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

  // ---------- 缓存设置 ----------
  let cacheConfigCache = null;
  const cacheFileSubIDs = ['cacheFileIncremental', 'cacheFilePersist', 'cacheFileDetectMissing', 'cacheVerifyHours', 'cacheMissingRetention'];
  const cacheParseSubIDs = ['cacheParsePersist', 'cacheParseRule', 'cacheParseOnnx', 'cacheMaxEntries', 'cacheRetentionDays'];
  const cacheMetaSubIDs = ['cacheMetaPersist', 'cacheMetaTtlMinutes'];
  const cacheTMDBSubIDs = ['cacheTMDBPersist'];
  function syncCacheFormState() {
    const masterOn = $('#cacheEnabled').checked;
    const fileOn = masterOn && $('#cacheFileEnabled').checked;
    const parseOn = masterOn && $('#cacheParseEnabled').checked;
    const metaOn = masterOn && $('#cacheMetaEnabled').checked;
    const tmdbOn = masterOn && $('#cacheTMDBEnabled').checked;
    const apply = (id, enabled) => {
      const el = $('#' + id);
      el.disabled = !enabled;
      const row = el.closest('.switch-row');
      if (row) row.classList.toggle('disabled', !enabled);
    };
    apply('cacheFileEnabled', masterOn);
    apply('cacheParseEnabled', masterOn);
    apply('cacheMetaEnabled', masterOn);
    apply('cacheTMDBEnabled', masterOn);
    cacheFileSubIDs.forEach((id) => apply(id, fileOn));
    cacheParseSubIDs.forEach((id) => apply(id, parseOn));
    cacheMetaSubIDs.forEach((id) => apply(id, metaOn));
    cacheTMDBSubIDs.forEach((id) => apply(id, tmdbOn));
    const badge = $('#cacheStatusBadge');
    badge.className = 'badge ' + (masterOn ? 'green' : 'gray');
    badge.textContent = masterOn ? '已启用' : '已关闭';
  }
  async function loadCacheSettings() {
    try {
      const cfg = await api('/config');
      const c = cfg.cache || {};
      cacheConfigCache = c;
      const fs = c.file_scan || {};
      const ap = c.ai_parse || {};
      const md = c.metadata || {};
      const tc = c.tmdb || {};
      $('#cacheEnabled').checked = c.enabled !== false;
      $('#cacheFileEnabled').checked = fs.enabled !== false;
      $('#cacheFileIncremental').checked = fs.incremental !== false;
      $('#cacheFilePersist').checked = fs.persist !== false;
      $('#cacheFileDetectMissing').checked = fs.detect_missing !== false;
      $('#cacheVerifyHours').value = String(Math.round((Number(fs.verify_interval || 0) / 3600) * 100) / 100);
      $('#cacheMissingRetention').value = String(Number(fs.missing_retention_days || 0));
      $('#cacheParseEnabled').checked = ap.enabled !== false;
      $('#cacheParsePersist').checked = ap.persist !== false;
      $('#cacheParseRule').checked = ap.cache_rule_parser !== false;
      $('#cacheParseOnnx').checked = ap.cache_onnx_parser !== false;
      $('#cacheMaxEntries').value = String(Number(ap.max_entries ?? 100000));
      // 保存天数改为固定档位（30/60/90/永久）；旧配置里的自定义天数就近归入档位，保存后写回档位值。
      {
        const rd = Number(ap.retention_days || 0);
        const rdPick = rd <= 0 ? 0 : (rd <= 30 ? 30 : rd <= 60 ? 60 : 90);
        $('#cacheRetentionDays').value = String(rdPick);
      }
      $('#cacheMetaEnabled').checked = md.enabled !== false;
      $('#cacheMetaPersist').checked = md.persist !== false;
      $('#cacheMetaTtlMinutes').value = String(Math.round(Number(md.ttl_seconds ?? 3600) / 60));
      $('#cacheTMDBEnabled').checked = tc.enabled !== false;
      $('#cacheTMDBPersist').checked = tc.persist !== false;
      syncCacheFormState();
    } catch (e) { toast(e.message, false); }
  }
  ['cacheEnabled', 'cacheFileEnabled', 'cacheParseEnabled'].forEach((id) => {
    $('#' + id).addEventListener('change', syncCacheFormState);
  });
  $('#cacheMetaEnabled').addEventListener('change', syncCacheFormState);
  $('#cacheTMDBEnabled').addEventListener('change', syncCacheFormState);
  function readCacheNumber(id, label, integer) {
    const raw = $('#' + id).value.trim();
    const n = Number(raw);
    if (raw === '' || !Number.isFinite(n) || n < 0 || (integer && !Number.isInteger(n))) {
      toast(label + (integer ? '需为不小于 0 的整数' : '需为不小于 0 的数字'), false);
      return null;
    }
    return n;
  }
  // 每张卡片只提交自己的缓存配置段；服务端按段合并，未保存的其他卡片保持原值。
  async function saveCachePatch(patch, message) {
    try {
      await api('/config', { method: 'PUT', body: { cache: patch } });
      cacheConfigCache = { ...(cacheConfigCache || {}), ...patch };
      toast(message);
    } catch (e) { toast(e.message, false); }
  }
  $('#btnSaveCacheSystem').addEventListener('click', () => saveCachePatch(
    { enabled: $('#cacheEnabled').checked }, '已保存缓存系统总开关',
  ));
  $('#btnSaveCacheTMDB').addEventListener('click', () => saveCachePatch({
    tmdb: {
      enabled: $('#cacheTMDBEnabled').checked,
      persist: $('#cacheTMDBPersist').checked,
    },
  }, '已保存 TMDB 缓存设置'));
  $('#btnSaveCacheFile').addEventListener('click', () => {
    const verifyHours = readCacheNumber('cacheVerifyHours', '强制完整核对间隔', false);
    if (verifyHours === null) return;
    const missingDays = readCacheNumber('cacheMissingRetention', '缺失记录保留天数', true);
    if (missingDays === null) return;
    saveCachePatch({
      file_scan: {
        enabled: $('#cacheFileEnabled').checked,
        incremental: $('#cacheFileIncremental').checked,
        persist: $('#cacheFilePersist').checked,
        verify_interval: Math.round(verifyHours * 3600),
        detect_missing: $('#cacheFileDetectMissing').checked,
        missing_retention_days: missingDays,
      },
    }, '已保存文件扫描缓存设置');
  });
  $('#btnSaveCacheParse').addEventListener('click', () => {
    const maxEntries = readCacheNumber('cacheMaxEntries', '最大缓存记录数', true);
    if (maxEntries === null) return;
    const retentionDays = readCacheNumber('cacheRetentionDays', '解析记录保存天数', true);
    if (retentionDays === null) return;
    const curAP = (cacheConfigCache || {}).ai_parse || {};
    saveCachePatch({
      ai_parse: {
        enabled: $('#cacheParseEnabled').checked,
        persist: $('#cacheParsePersist').checked,
        cache_rule_parser: $('#cacheParseRule').checked,
        cache_onnx_parser: $('#cacheParseOnnx').checked,
        invalidate_on_model_change: curAP.invalidate_on_model_change !== false,
        max_entries: maxEntries,
        retention_days: retentionDays,
      },
    }, '已保存 AI 解析缓存设置');
  });
  $('#btnSaveCacheMeta').addEventListener('click', () => {
    const metaTtlMinutes = readCacheNumber('cacheMetaTtlMinutes', '元数据有效期', true);
    if (metaTtlMinutes === null) return;
    saveCachePatch({
      metadata: {
        enabled: $('#cacheMetaEnabled').checked,
        persist: $('#cacheMetaPersist').checked,
        ttl_seconds: metaTtlMinutes * 60,
      },
    }, '已保存 WebDAV / SMB 元数据缓存设置');
  });

  // ---------- 缓存设置：分区导航与缓存内容 ----------
  let cacheTabState = 'settings';
  const CACHE_STATUS_LABELS = {
    pending: '待处理', processing: '整理中', completed: '已完成整理',
    unchanged: '未变化跳过', missing: '已确认缺失', failed: '失败待重试', discovered: '已发现',
  };
  function switchCacheTab(name) {
    cacheTabState = name;
    const onSettings = name === 'settings';
    const onContent = name === 'content';
    const onTMDB = name === 'tmdb';
    $('#cachePaneSettings').classList.toggle('hidden', !onSettings);
    $('#cachePaneContent').classList.toggle('hidden', !onContent);
    $('#cachePaneTMDB').classList.toggle('hidden', !onTMDB);
    $('#cacheTabSettings').classList.toggle('active', onSettings);
    $('#cacheTabSettings').setAttribute('aria-selected', String(onSettings));
    $('#cacheTabContent').classList.toggle('active', onContent);
    $('#cacheTabContent').setAttribute('aria-selected', String(onContent));
    $('#cacheTabTMDB').classList.toggle('active', onTMDB);
    $('#cacheTabTMDB').setAttribute('aria-selected', String(onTMDB));
    if (onContent) { loadCacheContent(); loadCacheEntries(); }
    if (onTMDB) loadTMDBCache();
  }
  $('#cacheTabSettings').addEventListener('click', () => switchCacheTab('settings'));
  $('#cacheTabContent').addEventListener('click', () => switchCacheTab('content'));
  $('#cacheTabTMDB').addEventListener('click', () => switchCacheTab('tmdb'));
  async function loadCacheContent() {
    try {
      const st = await api('/cache/stats');
      const fs = st.file_scan || {};
      const statusEl = $('#ccStatus');
      statusEl.className = 'badge ' + (st.enabled ? 'green' : 'gray');
      statusEl.textContent = st.enabled ? '已启用' : '已关闭';
      $('#ccSize').textContent = st.enabled ? formatCacheBytes(st.database_size) : '—';
      $('#ccRate').textContent = st.enabled ? formatRate(st.overall_hit_rate) : '—';
      $('#ccRuns').textContent = st.enabled ? String(fs.runs || 0) : '—';
      const last = fs.last_run ? String(fs.last_run).replace('T', ' ').slice(5, 16) : '暂无';
      $('#ccLastRun').textContent = st.enabled ? last : '—';
    } catch (e) { toast(e.message, false); }
  }
  $('#btnCacheContentRefresh').addEventListener('click', async () => {
    await loadCacheContent();
    toast('缓存内容已刷新');
  });

  // ---------- 缓存内容：条目明细 ----------
  const cacheEntryState = { source: 'all', q: '', offset: 0, limit: 50 };
  function cacheEntrySourceLabel(it) {
    if (it.source === 'ai_parse') return it.engine === 'onnx' ? 'AI 解析 · 模型' : 'AI 解析 · 规则';
    return it.source === 'file_scan' ? '文件扫描' : '元数据缓存';
  }
  function cacheEntrySourceClass(it) {
    return it.source === 'ai_parse' ? 'blue' : (it.source === 'file_scan' ? 'green' : 'gray');
  }
  function cacheEntryNameCell(it) {
    const name = esc(it.title || it.file_name || '—');
    const type = it.media_type === 'movie' ? '电影' : (it.media_type === 'episode' ? '剧集' : '');
    const badge = type ? `<span class="badge ${type === '电影' ? 'blue' : 'green'}" style="margin-left:6px">${type}</span>` : '';
    const bits = [];
    if (it.year) bits.push(String(it.year));
    if (it.season) bits.push(`S${String(it.season).padStart(2, '0')}${it.episode ? 'E' + String(it.episode).padStart(2, '0') : ''}`);
    const sub = bits.length ? `<div class="cc-entry-sub">${esc(bits.join(' · '))}</div>` : '';
    return `${name}${badge}${sub}`;
  }
  function cacheEntryDetailCell(it) {
    const lines = [];
    if (it.status) lines.push('状态 ' + esc(CACHE_STATUS_LABELS[it.status] || it.status));
    if (it.hit_count) lines.push(`命中 ${it.hit_count} 次`);
    if (it.backend) lines.push(esc(String(it.backend).toUpperCase()));
    if (it.file_size) lines.push(formatCacheBytes(it.file_size));
    return lines.length ? lines.join('<br>') : '—';
  }
  function renderCacheEntryRows(items) {
    const body = $('#cacheEntryTable tbody');
    body.innerHTML = items.length ? items.map((it) => `<tr>
      <td>${cacheEntryNameCell(it)}</td>
      <td><span class="badge ${cacheEntrySourceClass(it)}">${cacheEntrySourceLabel(it)}</span></td>
      <td>${esc(it.file_name || '—')}</td>
      <td>${esc((it.updated_at || '').replace('T', ' ').slice(0, 16))}</td>
      <td>${cacheEntryDetailCell(it)}</td>
    </tr>`).join('') : '<tr><td colspan="5" class="cc-entry-empty">暂无缓存条目</td></tr>';
  }
  async function loadCacheEntries() {
    const s = cacheEntryState;
    try {
      const res = await api(`/cache/entries?source=${encodeURIComponent(s.source)}&q=${encodeURIComponent(s.q)}&limit=${s.limit}&offset=${s.offset}`);
      renderCacheEntryRows(res.items || []);
      const total = res.total || 0;
      $('#cacheEntryCount').textContent = total
        ? `共 ${total} 条 · 第 ${s.offset + 1}-${Math.min(s.offset + s.limit, total)} 条`
        : '暂无缓存条目';
      $('#btnCacheEntryPrev').disabled = s.offset <= 0;
      $('#btnCacheEntryNext').disabled = s.offset + s.limit >= total;
    } catch (e) { toast(e.message, false); }
  }
  $('#cacheEntrySourceTrigger').addEventListener('click', (e) => {
    e.stopPropagation();
    const willShow = $('#cacheEntrySourcePanel').classList.contains('hidden');
    $$('.cs-panel').forEach((p) => p.classList.add('hidden'));
    $('#cacheEntrySourcePanel').classList.toggle('hidden', !willShow);
  });
  $('#cacheEntrySourcePanel').addEventListener('click', (e) => {
    const opt = e.target.closest('.cs-option');
    if (!opt) return;
    cacheEntryState.source = opt.dataset.value;
    cacheEntryState.offset = 0;
    $('#cacheEntrySourceText').textContent = opt.textContent.trim();
    $$('#cacheEntrySourcePanel .cs-option').forEach((o) => o.classList.toggle('selected', o === opt));
    $('#cacheEntrySourcePanel').classList.add('hidden');
    loadCacheEntries();
  });
  let cacheEntrySearchTimer = null;
  $('#cacheEntrySearch').addEventListener('input', () => {
    clearTimeout(cacheEntrySearchTimer);
    cacheEntrySearchTimer = setTimeout(() => {
      cacheEntryState.q = $('#cacheEntrySearch').value.trim();
      cacheEntryState.offset = 0;
      loadCacheEntries();
    }, 400);
  });
  $('#btnCacheEntryRefresh').addEventListener('click', () => {
    loadCacheEntries();
  });
  $('#btnCacheEntryPrev').addEventListener('click', () => {
    cacheEntryState.offset = Math.max(0, cacheEntryState.offset - cacheEntryState.limit);
    loadCacheEntries();
  });
  $('#btnCacheEntryNext').addEventListener('click', () => {
    cacheEntryState.offset += cacheEntryState.limit;
    loadCacheEntries();
  });

  // ---------- TMDB 缓存：已持久化的命中结果 ----------
  const tmdbCacheState = { q: '', offset: 0, limit: 50 };
  function renderTMDBCacheRows(items) {
    const body = $('#tmdbCacheTable tbody');
    body.innerHTML = items.length ? items.map((it) => {
      const name = it.resolved_title || it.title || '—';
      const sub = it.title && it.title !== name ? `<div class="cc-entry-sub">查询：${esc(it.title)}</div>` : '';
      return `<tr>
        <td>${esc(name)}${sub}</td>
        <td>${it.year ? esc(String(it.year)) : '—'}</td>
        <td>${esc(String(it.tmdb_id || '—'))}</td>
      </tr>`;
    }).join('') : '<tr><td colspan="3" class="cc-entry-empty">暂无 TMDB 缓存</td></tr>';
  }
  async function loadTMDBCache() {
    const s = tmdbCacheState;
    try {
      const res = await api(`/cache/tmdb?q=${encodeURIComponent(s.q)}&limit=${s.limit}&offset=${s.offset}`);
      const total = res.total || 0;
      if (total && s.offset >= total) {
        s.offset = Math.max(0, Math.floor((total - 1) / s.limit) * s.limit);
        return loadTMDBCache();
      }
      renderTMDBCacheRows(res.items || []);
      $('#tmdbCacheCount').textContent = total
        ? `共 ${total} 条 · 第 ${s.offset + 1}-${Math.min(s.offset + s.limit, total)} 条`
        : '暂无 TMDB 缓存';
      $('#btnTMDBCachePrev').disabled = s.offset <= 0;
      $('#btnTMDBCacheNext').disabled = s.offset + s.limit >= total;
    } catch (e) { toast(e.message, false); }
  }
  let tmdbCacheSearchTimer = null;
  $('#tmdbCacheSearch').addEventListener('input', () => {
    clearTimeout(tmdbCacheSearchTimer);
    tmdbCacheSearchTimer = setTimeout(() => {
      tmdbCacheState.q = $('#tmdbCacheSearch').value.trim();
      tmdbCacheState.offset = 0;
      loadTMDBCache();
    }, 400);
  });
  $('#btnTMDBCacheRefresh').addEventListener('click', () => {
    loadTMDBCache();
  });
  $('#btnTMDBCachePrev').addEventListener('click', () => {
    tmdbCacheState.offset = Math.max(0, tmdbCacheState.offset - tmdbCacheState.limit);
    loadTMDBCache();
  });
  $('#btnTMDBCacheNext').addEventListener('click', () => {
    tmdbCacheState.offset += tmdbCacheState.limit;
    loadTMDBCache();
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
          if (el.disabled) return;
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
    // 拦截 .disabled 赋值：缓存卡片开关关闭时隐藏的原生控件会被禁用，分段按钮需同步置灰
    let curDisabled = el.disabled;
    const syncDisabled = () => wrap.classList.toggle('seg-disabled', curDisabled);
    Object.defineProperty(el, 'disabled', {
      configurable: true,
      get: () => curDisabled,
      set: (nv) => { curDisabled = !!nv; syncDisabled(); },
    });
    syncDisabled();
    render();
  }
  ['#tfLevels', '#tmdbLanguage', '#tmdbMediaType', '#ruMediaType', '#cacheRetentionDays'].forEach(enhanceSegmented);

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
    const wbTick = () => {
      if (wbIsLoggedIn()) { loadDashboard(); wbRefreshAll(); }
    };
    wbTick();
    setInterval(() => {
      if (document.visibilityState === 'visible') wbTick();
    }, 10000);
    document.addEventListener('visibilitychange', () => {
      if (document.visibilityState === 'visible') wbTick();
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

/* MediaSorter Workbench — read-only view data layer.
   All requests go through the original api() helper (GET only). The only POST
   reachable from this module is the original read-only rule preview, and only
   from an explicit "生成预览" click. */
// WB_READONLY_MODULE_BEGIN
const WB_READONLY = true;
const wbSnapshot = {
  loaded: false, loading: null, stale: false, refreshedAt: '',
  data: {}, errors: {},
};
let wbAuthGeneration = 0;
const wbToday = () => {
  const d = new Date();
  const p = (n) => String(n).padStart(2, '0');
  return `${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`;
};
function wbValidTime(v) {
  if (!v || typeof v !== 'string') return '';
  if (v.startsWith('0001-01-01')) return '';
  if (!Number.isFinite(Date.parse(v))) return '';
  return v.replace('T', ' ').slice(0, 19);
}
function wbTimeMs(v) {
  return Number.isFinite(Date.parse(v)) ? Date.parse(v) : Infinity;
}
function wbArray(v) { return Array.isArray(v) ? v : []; }
function wbAllErrors() {
  const labels = [];
  for (const [key, value] of Object.entries(wbSnapshot.errors || {})) {
    if (!value) continue;
    const label = ({
      status: '运行状态', storages: '存储列表', rules: '整理规则', schedules: '定时任务',
      logs: '运行日志', cache: '缓存统计', aiInfo: '识别引擎', aiModels: '模型列表',
    })[key] || key;
    labels.push(`${label}：${value}`);
  }
  return labels;
}
function wbErrBox() {
  const errs = wbAllErrors();
  if (!errs.length) return '';
  return `<div class="wb-notice wb-notice-error" role="alert"><svg class="wb-ic sm" aria-hidden="true"><use href="#i-alert"></use></svg><div class="wb-notice-body"><strong>部分真实数据暂时无法读取</strong><ul class="wb-notice-list">${errs.map((t) => `<li>${esc(t)}</li>`).join('')}</ul></div></div>`;
}
function wbIsLoggedIn() {
  const overlay = $('#loginOverlay');
  return !!overlay && overlay.classList.contains('hidden');
}
function wbAuthLost() {
  if (wbIsLoggedIn()) return false;
  // An in-flight batch may finish after a 401 caused showLogin(). Never let
  // that response repopulate a logged-out dashboard.
  wbAuthGeneration += 1;
  wbSnapshot.loading = null;
  wbSnapshot.stale = false;
  wbSnapshot.loaded = false;
  wbSnapshot.data = {};
  wbSnapshot.errors = {};
  wbSnapshot.refreshedAt = '';
  wbInitialRender(true);
  wbPaintSide();
  return true;
}
async function wbFetchAll() {
  const paths = {
    status: '/status', storages: '/storages', rules: '/rules', schedules: '/schedules',
    logs: '/logs', cache: '/cache/stats', aiInfo: '/ai/info', aiModels: '/ai/models',
  };
  const keys = Object.keys(paths);
  const results = await Promise.allSettled(keys.map((key) => api(paths[key])));
  const next = { data: {}, errors: {} };
  results.forEach((result, i) => {
    const key = keys[i];
    if (result.status === 'fulfilled') {
      next.data[key] = result.value;
      next.errors[key] = '';
    } else {
      next.errors[key] = String(result.reason && result.reason.message || '读取失败');
    }
  });
  return next;
}
function wbRefreshAll() {
  if (!wbIsLoggedIn()) return Promise.resolve();
  if (wbSnapshot.loading) { wbSnapshot.stale = true; return wbSnapshot.loading; }
  const generation = wbAuthGeneration;
  const run = (async () => {
    do {
      wbSnapshot.stale = false;
      let next;
      try { next = await wbFetchAll(); }
      catch (e) { next = { data: {}, errors: { status: String(e && e.message || '读取失败') } }; }
      if (generation !== wbAuthGeneration) return;
      if (!wbIsLoggedIn()) { wbAuthLost(); return; }
      wbSnapshot.data = next.data;
      wbSnapshot.errors = next.errors;
      // Keep the original path formatter's storage lookup in step with the
      // storages returned by the same read-only snapshot.
      if (next.data.storages) storageCache = wbArray(next.data.storages);
      wbSnapshot.loaded = true;
      wbSnapshot.refreshedAt = wbToday();
    } while (wbSnapshot.stale && wbIsLoggedIn());
    if (generation !== wbAuthGeneration) return;
    wbSnapshot.loading = null;
    wbRenderAll();
  })();
  wbSnapshot.loading = run;
  return run;
}
function wbIcon(name, cls = '') {
  return `<svg class="wb-ic ${cls}" aria-hidden="true"><use href="#i-${name}"></use></svg>`;
}
function wbRuleName(id) {
  const rules = wbArray(wbSnapshot.data.rules);
  const found = rules.find((r) => r && String(r.id) === String(id));
  return found && found.name ? found.name : '';
}
function wbEngineLabel(status) {
  const info = wbSnapshot.data.aiInfo;
  const raw = String(status && status.ai_engine || info && info.engine || '').trim();
  if (raw === 'onnx-cpu') return 'ONNX CPU';
  if (raw === 'regex-fallback') return '规则解析';
  return raw || '—';
}
function wbAiModelError() {
  const d = wbSnapshot.data;
  const modelData = d.aiModels;
  if (wbSnapshot.errors.aiModels) return wbSnapshot.errors.aiModels;
  if (modelData && modelData.error) return String(modelData.error);
  return '';
}

/* ---------- shell ---------- */
let wbDrawerOpen = false;
let wbDrawerReturn = null;
function wbApplyDrawer(open, restoreFocus) {
  const sidebar = $('#wbSidebar');
  const scrim = $('#wbScrim');
  const menu = $('#btnWbMenu');
  if (!sidebar || !scrim) return;
  wbDrawerOpen = !!open;
  sidebar.classList.toggle('open', wbDrawerOpen);
  scrim.classList.toggle('show', wbDrawerOpen);
  if (menu) menu.setAttribute('aria-expanded', String(wbDrawerOpen));
  document.body.classList.toggle('wb-drawer-open', wbDrawerOpen);
  if (wbDrawerOpen) {
    wbDrawerReturn = document.activeElement;
    // Commit the .open class before moving focus: the sidebar is
    // visibility:hidden while the drawer is closed, and focus() on a hidden
    // subtree is ignored. Read a layout property to force that style flush
    // synchronously; requestAnimationFrame is not dependable here.
    // Only real controls qualify: a bare [href] also matches the sprite's
    // SVG <use href="#…">, which is not focusable.
    void sidebar.offsetWidth;
    const first = sidebar.querySelector('button:not([disabled]), a[href], input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])');
    if (first) first.focus({ preventScroll: true });
  } else if (restoreFocus && wbDrawerReturn && wbDrawerReturn.isConnected) {
    wbDrawerReturn.focus();
  }
  if (!wbDrawerOpen) wbDrawerReturn = null;
}
function wbSyncNav(name) {
  $$('.wb-rail-btn').forEach((n) => {
    const active = n.dataset.view === name;
    n.classList.toggle('active', active);
    if (active) n.setAttribute('aria-current', 'page');
    else n.removeAttribute('aria-current');
  });
  $$('.wb-side-link.nav-item').forEach((n) => {
    if (n.dataset.view === name) n.setAttribute('aria-current', 'page');
    else n.removeAttribute('aria-current');
  });
}
function wbInitShell() {
  const sidebar = $('#wbSidebar');
  const menu = $('#btnWbMenu');
  if (!sidebar) return;
  if (menu) menu.addEventListener('click', () => wbApplyDrawer(!wbDrawerOpen, true));
  const close = $('#wbSideClose');
  if (close) close.addEventListener('click', () => wbApplyDrawer(false, true));
  const scrim = $('#wbScrim');
  if (scrim) scrim.addEventListener('click', () => wbApplyDrawer(false, true));
  sidebar.addEventListener('click', (e) => {
    if (e.target.closest('[data-view]') && window.innerWidth <= 900) wbApplyDrawer(false, false);
  });
  window.addEventListener('resize', () => { if (window.innerWidth > 900 && wbDrawerOpen) wbApplyDrawer(false, false); });
  document.addEventListener('keydown', (e) => {
    if (e.key !== 'Escape' || !wbDrawerOpen) return;
    if ($('#loginOverlay') && !$('#loginOverlay').classList.contains('hidden')) return;
    if (document.querySelector('.modal:not(.hidden)')) return;
    wbApplyDrawer(false, true);
  }, false);
  wbSyncNav(currentViewName);
}

/* ---------- loading / rendering ---------- */
function wbLoading(text = '读取中…') {
  return `<div class="wb-loading" role="status">${esc(text)}</div>`;
}
function wbInitialRender(force = false) {
  for (const id of ['wbDashboard', 'wbQueue', 'wbHistory', 'wbInsight']) {
    const el = document.getElementById(id);
    if (el && (force || !el.innerHTML.trim())) el.innerHTML = wbLoading();
  }
}
function wbPaintSide() {
  const d = wbSnapshot.data;
  const e = wbSnapshot.errors;
  const authed = wbIsLoggedIn();
  const status = authed ? d.status : undefined;
  const list = authed ? wbArray(d.storages) : [];
  const rules = authed ? wbArray(d.rules) : [];
  const schedules = authed ? wbArray(d.schedules) : [];
  const set = (id, text) => { const el = document.getElementById(id); if (el) el.textContent = text; };
  set('wbCountQueue', '—');
  set('wbCountStorages', !authed || e.storages ? '—' : (d.storages ? String(list.length) : '—'));
  set('wbCountRules', !authed || e.rules ? '—' : (d.rules ? String(rules.length) : '—'));
  set('wbCountSchedules', !authed || e.schedules ? '—' : (d.schedules ? String(schedules.length) : '—'));
  const info = authed ? d.aiInfo : undefined;
  const models = authed ? wbArray(d.aiModels && d.aiModels.models) : [];
  const usable = models.filter((m) => m && m.usable);
  const chosen = usable.find((m) => m && m.selected === true) || null;
  const modelError = authed ? wbAiModelError() : '';
  const engineEl = document.getElementById('wbEngineState');
  const badge = document.getElementById('wbEngineBadge');
  const versionEl = document.getElementById('wbSideVersion');
  if (versionEl) versionEl.textContent = authed && status && status.version ? String(status.version) : '—';
  if (engineEl) engineEl.textContent = !authed ? '—' : (!status ? (e.status ? '状态不可用' : '读取中') : (status.ai_ready ? '引擎就绪' : '规则解析'));
  if (badge) {
    badge.textContent = !status ? '—' : (status.ai_ready ? 'AI' : '规则');
    badge.className = 'badge ' + (status && status.ai_ready ? 'green' : 'gray');
  }
  set('wbEngineName', chosen && chosen.name ? chosen.name : (info && info.model_path ? String(info.model_path).split(/[\\/]/).filter(Boolean).pop() : '—'));
  set('wbEngineMeta', modelError ? '模型列表不可用' : (models.length ? `${usable.length} 个可用模型` : '暂无模型信息'));
  const foot = document.getElementById('wbEngineFootText');
  if (foot) foot.textContent = status ? (status.ai_ready ? wbEngineLabel(status) : '未加载 ONNX 引擎') : '—';
  const aiState = document.getElementById('wbNavAiState');
  if (aiState) aiState.textContent = status ? (status.ai_ready ? '就绪' : '规则解析') : '—';
}
function wbRenderDashboard() {
  const box = $('#wbDashboard');
  if (!box) return;
  const d = wbSnapshot.data, e = wbSnapshot.errors;
  const storages = wbArray(d.storages);
  const rules = wbArray(d.rules);
  const schedules = wbArray(d.schedules);
  const status = d.status;
  const info = d.aiInfo;
  const modelData = d.aiModels;
  const logs = wbArray(d.logs);
  const completed = logs.filter((l) => l && l.category !== 'system' && l.status === 'moved');
  const enabledStorages = storages.filter((s) => s && s.enabled).length;
  const enabledRules = rules.filter((r) => r && r.enabled);
  const kpi = (label, icon, scheme, value, foot) => `
    <article class="wb-kpi">
      <div class="wb-kpi-top"><span class="wb-kpi-label">${esc(label)}</span><span class="wb-kpi-ic ${scheme}">${wbIcon(icon)}</span></div>
      <div class="wb-kpi-value">${esc(value)}</div>
      <div class="wb-kpi-foot">${esc(foot)}</div>
    </article>`;
  const val = (key, value) => e[key] ? '—' : value;
  const checkHead = (label, icon, scheme, value, foot) => kpi(label, icon, scheme, value, foot);

  let runHtml = '';
  if (!status) runHtml = e.status ? `<div class="wb-empty wb-empty-error">运行状态无法读取：${esc(e.status)}</div>` : wbLoading();
  else {
    const rid = status.running_rule_id || '';
    const rs = rid && status.rule_status && status.rule_status[rid] ? status.rule_status[rid] : null;
    const ruleName = rid ? (wbRuleName(rid) || `规则 ${rid}`) : '';
    const counts = (r) => {
      if (!r || r.status === 'running' && !(Number(r.total) > 0)) return '';
      return `<span class="wb-run-counts">处理 ${esc(r.total ?? 0)} · 改名 ${esc(r.renamed ?? 0)} · 移动 ${esc(r.moved ?? 0)} · 失败 ${esc(r.failed ?? 0)}</span>`;
    };
    const stateWord = (v) => v === 'running' ? '进行中' : (v === 'done' ? '已结束' : (v === 'failed' ? '失败' : (v || '—')));
    let rows = '';
    if (rid || rs) {
      rows += `<div class="wb-run-row"><span class="wb-run-label">整理任务</span><span class="wb-run-value"><span class="wb-status-dot ${rs && rs.status === 'failed' ? 'err' : 'warn'}"></span>${esc(ruleName || '—')} <span class="wb-run-note">${esc(stateWord(rs && rs.status))}</span></span></div>`;
      if (rs) rows += `<div class="wb-run-row"><span class="wb-run-label">处理统计</span><span class="wb-run-value">${counts(rs) || `<span class="wb-run-note">进行中，尚未返回处理计数</span>`}</span></div>`;
      if (rs && rs.status === 'failed') rows += `<div class="wb-run-row"><span class="wb-run-label">结果</span><span class="wb-run-value">任务执行失败，请查看运行日志。</span></div>`;
    } else rows += `<div class="wb-run-row"><span class="wb-run-label">整理任务</span><span class="wb-run-value wb-run-note">当前没有运行中的整理任务</span></div>`;
    rows += `<div class="wb-run-row"><span class="wb-run-label">媒体扫描</span><span class="wb-run-value"><span class="wb-status-dot ${status.scanning ? 'warn' : 'off'}"></span>${status.scanning ? '扫描中' : '当前未扫描'}</span></div>`;
    rows += `<div class="wb-run-row"><span class="wb-run-label">识别引擎</span><span class="wb-run-value">${status.ai_ready ? '已就绪' : '规则解析模式'} <span class="wb-run-note">${esc(wbEngineLabel(status))}</span></span></div>`;
    runHtml = `<div class="wb-run-grid">${rows}</div>`;
  }

  const modelList = wbArray(modelData && modelData.models).filter((m) => m && m.usable);
  const selectedModel = modelList.find((m) => m.selected === true);
  const aiModelError = wbAiModelError();
  const ruleRows = enabledRules.slice(0, 5).map((r) => {
    const action = r.action === 'rename_in_place' ? '原地重命名' : (r.dry_run ? '演练 · 移动' : '移动并重命名');
    return `<div class="wb-list-row"><span class="wb-list-ic movie">${wbIcon(r.action === 'rename_in_place' ? 'edit' : 'folder')}</span><span class="wb-list-main"><span class="wb-list-title">${esc(r.name || '未命名规则')}</span><span class="wb-list-sub">${esc(action)}${r.dry_run ? ' · 演练' : ''}</span></span></div>`;
  }).join('');
  const completeRows = completed.slice(0, 6).map((a) => {
    const inf = a.info || {};
    const title = inf.title || inf.original_title || wbSourceName(a.source) || '未识别片名';
    const rn = a.rule_id ? (wbRuleName(a.rule_id) || `规则 ${a.rule_id}`) : '';
    return `<div class="wb-list-row"><span class="wb-list-ic ${inf.type === 'episode' ? 'episode' : 'movie'}">${wbIcon(inf.type === 'episode' ? 'tv' : 'film')}</span><span class="wb-list-main"><span class="wb-list-title">${esc(title)}</span><span class="wb-list-sub">${esc(wbValidTime(a.time) || '—')}${rn ? ' · ' + esc(rn) : ''}</span></span></div>`;
  }).join('');

  box.innerHTML = `
    <div class="wb-page-head">
      <div><h1>整理总览</h1><p class="wb-page-sub">存储、整理规则、定时任务与识别状态，仅展示服务当前返回的数据。</p></div>
      <div class="wb-page-meta"><span class="wb-updated">${wbIcon('clock', 'xs')}${wbSnapshot.refreshedAt ? '读取于 ' + esc(wbSnapshot.refreshedAt) : '正在读取'}</span></div>
    </div>
    ${wbErrBox()}
    <div class="wb-kpis">
      ${checkHead('存储后端', 'database', 'blue', val('storages', d.storages ? String(storages.length) : '—'), d.storages && !e.storages ? `已启用 ${enabledStorages} 个` : '不可用')}
      ${checkHead('整理规则', 'sliders', 'green', val('rules', d.rules ? String(rules.length) : '—'), d.rules && !e.rules ? `已启用 ${enabledRules.length} 个` : '不可用')}
      ${checkHead('识别引擎', 'cpu', 'orange', status ? (status.ai_ready ? '就绪' : '规则解析') : '—', status ? wbEngineLabel(status) : '不可用')}
      ${checkHead('定时任务', 'calendar', 'purple', val('schedules', d.schedules ? String(schedules.length) : '—'), d.schedules && !e.schedules ? `已启用 ${schedules.filter((s) => s && s.enabled).length} 个` : '不可用')}
    </div>
    <div class="wb-dash-grid">
      <section class="wb-panel">
        <div class="wb-panel-head"><h2 class="wb-panel-title">当前运行</h2><span class="wb-panel-meta">状态来自整理服务</span></div>
        <div class="wb-panel-body">${runHtml}</div>
      </section>
      <section class="wb-panel">
        <div class="wb-panel-head"><h2 class="wb-panel-title">识别引擎</h2><button type="button" class="wb-link-btn" data-wb-go="ai">识别设置</button></div>
        <div class="wb-panel-body">
          ${e.aiModels || e.aiInfo || aiModelError ? `<div class="wb-list-empty wb-empty-error">模型信息暂时无法读取。${aiModelError ? ` ${esc(aiModelError)}` : ''}</div>` : `<div class="wb-list-title">${esc(info && info.ready ? 'AI 推理已就绪' : '规则解析模式')}</div>
          <div class="wb-list-sub">${esc(selectedModel && selectedModel.name ? `当前模型：${selectedModel.name}` : (info && info.error ? '模型信息返回错误' : '未选择可用模型'))}</div>
          <div class="wb-list-sub">${esc(modelList.length ? `可用模型 ${modelList.length} 个` : '暂无可用模型')}</div>`}
        </div>
      </section>
    </div>
    <div class="wb-dash-grid">
      <section class="wb-panel">
        <div class="wb-panel-head"><h2 class="wb-panel-title">已启用规则</h2><button type="button" class="wb-link-btn" data-wb-go="rules">管理规则</button></div>
        <div class="wb-panel-body">${e.rules ? `<div class="wb-list-empty wb-empty-error">整理规则无法读取。</div>` : (ruleRows || `<div class="wb-list-empty">当前没有已启用的整理规则。</div>`)}</div>
      </section>
      <section class="wb-panel">
        <div class="wb-panel-head"><h2 class="wb-panel-title">最近完成</h2><button type="button" class="wb-link-btn" data-wb-go="history">查看记录</button></div>
        <div class="wb-panel-body">${e.logs ? `<div class="wb-list-empty wb-empty-error">运行日志无法读取。</div>` : (completeRows || `<div class="wb-list-empty">当前返回日志中没有已完成的整理记录。</div>`)}</div>
      </section>
    </div>`;
}
function wbFileName(raw) {
  if (!raw) return '';
  const text = String(raw).replace(/\\/g, '/');
  const name = text.split('/').filter(Boolean).pop() || '';
  return /^[A-Za-z0-9_-]+:$/.test(name) ? '' : name;
}
function wbShowPath(raw) {
  if (!raw) return '—';
  try {
    const p = parseStoredPath(raw);
    if (p) return p.hasPrefix ? `${p.name} · ${p.displayPath}` : p.displayPath;
  } catch (e) { /* fall through to raw */ }
  return String(raw);
}
function wbSourceName(raw) {
  if (!raw) return '';
  try {
    const p = parseStoredPath(raw);
    return wbFileName(p ? p.path : raw);
  } catch (e) { return wbFileName(raw); }
}
function wbRenderQueue() {
  const box = $('#wbQueue');
  if (!box) return;
  const rules = wbArray(wbSnapshot.data.rules);
  const e = wbSnapshot.errors;
  let body = '';
  if (e.rules) body = `<div class="wb-empty wb-empty-error"><div class="wb-empty-title">整理规则无法读取</div><div class="wb-empty-sub">${esc(e.rules)}</div></div>`;
  else if (!rules.length) body = `<div class="wb-empty"><div class="wb-empty-title">还没有整理规则</div><div class="wb-empty-sub">先在「整理规则」中配置来源与归档目标。这里不会自动扫描或整理文件。</div></div>`;
  else {
    const rid = wbSnapshot.data.status && wbSnapshot.data.status.running_rule_id;
    body = rules.map((r) => {
      const enabled = !!r.enabled;
      const runNow = rid && String(rid) === String(r.id);
      const action = r.action === 'rename_in_place' ? '原地重命名' : (r.action === 'move' ? (r.dry_run ? '演练 · 移动到新目录' : '移动到新目录') : (r.action || '动作未知'));
      const condition = [];
      if (r.media_type) condition.push(`类型 ${r.media_type}`);
      if (r.year_min || r.year_max) condition.push(`年份 ${r.year_min || '…'}–${r.year_max || '…'}`);
      if (r.min_resolution) condition.push(`最低分辨率 ${r.min_resolution}`);
      if (Array.isArray(r.extensions) && r.extensions.length) condition.push(`扩展名 ${r.extensions.join(' / ')}`);
      if (r.title_pattern) condition.push(`片名匹配 ${r.title_pattern}`);
      const btn = enabled ? `<button type="button" class="btn btn-primary wb-preview-btn" data-wb-preview="${esc(String(r.id))}" ${runNow ? 'disabled' : ''}>${wbIcon('eye', 'sm')}生成预览</button>` : '';
      return `<article class="wb-rule-card${enabled ? '' : ' is-off'}">
        <div class="wb-rule-main">
          <div class="wb-rule-head"><h3 class="wb-rule-name">${esc(r.name || '未命名规则')}</h3><span class="wb-rule-badges"><span class="badge ${enabled ? 'green' : 'gray'}">${enabled ? '已启用' : '已停用'}</span>${r.dry_run ? '<span class="badge yellow">演练</span>' : ''}${runNow ? '<span class="badge yellow">运行中</span>' : ''}<span class="badge blue">${esc(action)}</span></span></div>
          <div class="wb-rule-paths">
            <div class="wb-path-row"><span class="wb-path-key">来源</span><span class="wb-path-val">${esc(r.source_dir ? wbShowPath(r.source_dir) : '不限源目录')}</span></div>
            <div class="wb-path-row"><span class="wb-path-key">目标</span><span class="wb-path-val">${r.action === 'rename_in_place' ? '原文件所在目录' : esc(r.move_to ? wbShowPath(r.move_to) : '—')}</span></div>
          </div>
          ${condition.length ? `<div class="wb-rule-conditions">${esc(condition.join(' · '))}</div>` : ''}
          ${enabled ? '<div class="wb-rule-note">生成预览不会移动或重命名文件；确认执行仍需在原预览弹窗中操作。</div>' : '<div class="wb-rule-note">规则已停用，不提供预览。</div>'}
        </div>
        <div class="wb-rule-actions">${btn}</div>
      </article>`;
    }).join('');
  }
  box.innerHTML = `
    <div class="wb-page-head"><div><h1>待整理</h1><p class="wb-page-sub">按已配置的整理规则查看来源与目标，点击「生成预览」后由服务计算整理计划。预览只读。</p></div><div class="wb-page-meta"><button type="button" class="wb-link-btn" data-wb-go="rules">管理规则</button></div></div>
    ${e.rules ? `<div class="wb-notice wb-notice-error" role="alert">${wbIcon('alert', 'sm')}<div class="wb-notice-body">读取规则失败：${esc(e.rules)}</div></div>` : ''}
    <div class="wb-rule-list">${body}</div>`;
}
function wbHistoryTitle(a) {
  const inf = a.info || {};
  return inf.title || inf.original_title || wbSourceName(a.source) || '未识别片名';
}
function wbHistoryType(a) {
  const t = a.info && a.info.type;
  if (t === 'movie') return { text: '电影', cls: 'movie', icon: 'film' };
  if (t === 'episode') return { text: '剧集', cls: 'episode', icon: 'tv' };
  return { text: '类型未知', cls: 'movie', icon: 'film' };
}
function wbRenderHistory() {
  const box = $('#wbHistory');
  if (!box) return;
  const logs = wbArray(wbSnapshot.data.logs);
  const e = wbSnapshot.errors;
  const done = logs.filter((a) => a && a.category !== 'system' && a.status === 'moved');
  const shown = done.slice(0, 25);
  let body = '';
  if (e.logs) body = '';
  else if (!logs.length) body = `<div class="wb-empty"><div class="wb-empty-title">暂无运行日志</div><div class="wb-empty-sub">完成整理后，这里会显示最新返回的已完成记录。</div></div>`;
  else if (!done.length) body = `<div class="wb-empty"><div class="wb-empty-title">当前没有已完成的整理记录</div><div class="wb-empty-sub">当前返回的 ${logs.length} 条日志中没有已完成的整理记录（status 为 moved）。</div></div>`;
  else body = `<div class="wb-history-list">${shown.map((a) => {
    const t = wbHistoryType(a);
    const kind = a.kind === 'rename' ? '原地重命名' : (a.kind === 'move' ? '移动' : '');
    const rid = a.rule_id;
    const rname = rid ? (wbRuleName(rid) || (wbSnapshot.errors.rules ? `规则信息不可用 · ${rid}` : `未知规则 ${rid}`)) : '';
    return `<article class="wb-history-row">
      <span class="wb-history-ic wb-list-ic ${t.cls}">${wbIcon(t.icon)}</span>
      <div class="wb-history-main">
        <div class="wb-history-head"><h3 class="wb-history-title">${esc(wbHistoryTitle(a))}</h3><span class="badge gray">${esc(t.text)}</span>${kind ? `<span class="badge blue">${esc(kind)}</span>` : ''}</div>
    <div class="wb-history-meta">${esc(wbValidTime(a.time) || '时间未知')} · ${rname ? `规则：${esc(rname)}` : '未关联规则'}</div>
        <div class="wb-history-paths"><div class="wb-history-path"><span class="wb-meta-key">来源</span><span class="wb-path-val">${esc(a.source || '—')}</span></div><div class="wb-history-path"><span class="wb-meta-key">目标</span><span class="wb-path-val">${esc(a.target || '—')}</span></div></div>
      </div>
    </article>`;
  }).join('')}</div>
  <div class="wb-list-sub wb-history-count">当前返回的 ${logs.length} 条日志中，有 ${done.length} 条已完成记录${done.length > shown.length ? `，显示最近 ${shown.length} 条` : ''}。</div>`;
  box.innerHTML = `<div class="wb-page-head"><div><h1>最近完成</h1><p class="wb-page-sub">仅显示已完成（status 为 moved）的整理记录；时间、路径与规则名来自服务返回的日志。</p></div></div>
    ${e.logs ? `<div class="wb-notice wb-notice-error" role="alert">${wbIcon('alert', 'sm')}<div class="wb-notice-body">读取日志失败：${esc(e.logs)}</div></div>` : ''}${body}`;
}
function wbRenderInsight() {
  const box = $('#wbInsight');
  if (!box) return;
  const d = wbSnapshot.data, e = wbSnapshot.errors;
  const info = d.aiInfo;
  const modelData = d.aiModels;
  const models = wbArray(modelData && modelData.models);
  const usable = models.filter((m) => m && m.usable);
  const chosen = usable.find((m) => m.selected === true) || null;
  const aiModelError = wbAiModelError();
  const cache = d.cache;
  const scheduleData = wbArray(d.schedules);
  const upcoming = scheduleData.filter((s) => s && s.enabled && wbValidTime(s.next_run)).sort((a, b) => wbTimeMs(a.next_run) - wbTimeMs(b.next_run)).slice(0, 6);
  const err = (key) => e[key] ? `<div class="wb-insight-error">${esc(e[key])}</div>` : '';
  const flags = (o) => o && typeof o === 'object';
  const cacheRow = (label, value) => `<div class="wb-insight-row"><span class="wb-insight-row-label">${esc(label)}</span><span class="wb-insight-row-value">${esc(value)}</span></div>`;
  let cacheRows = '';
  if (!cache) cacheRows = '<div class="wb-insight-empty">暂无缓存状态。</div>';
  else {
    const master = cache.enabled === true;
    const fs = cache.file_scan, ap = cache.ai_parse, md = cache.metadata, tm = cache.tmdb;
    const state = (on) => master && on ? '已开启' : '已关闭';
    const num = (v) => v === null || v === undefined || v === '' ? '—' : (Number.isFinite(Number(v)) ? Number(v) : '—');
    cacheRows = cacheRow('缓存系统', master ? '已开启' : '已关闭');
    if (flags(fs)) cacheRows += cacheRow('文件扫描', `${state(fs.enabled)}${master && fs.enabled ? ` · 记录 ${esc(num(fs.records))}` : ''}`);
    if (flags(ap)) cacheRows += cacheRow('AI 解析', `${state(ap.enabled)}${master && ap.enabled ? ` · 条目 ${esc(num(ap.entries))}` : ''}`);
    if (flags(md)) cacheRows += cacheRow('元数据', `${state(md.enabled)}${master && md.enabled ? ` · 条目 ${esc(num(md.entries))}` : ''}`);
    if (flags(tm)) cacheRows += cacheRow('TMDB', `${state(tm.enabled)}${master && tm.enabled ? ` · 条目 ${esc(num(tm.entries))}` : ''}`);
  }
  let aiBlock = '';
  if (e.aiInfo || e.aiModels || aiModelError) aiBlock = `<div class="wb-insight-error">真实模型信息暂时无法读取。${aiModelError ? ` ${esc(aiModelError)}` : ''}</div>${e.aiInfo ? `<div class="wb-insight-meta">${esc(e.aiInfo)}</div>` : ''}`;
  else {
    const ready = !!(info && info.ready);
    const engine = info && info.engine || d.status && d.status.ai_engine || '';
    aiBlock = `<div class="wb-insight-model">${esc(chosen && chosen.name ? chosen.name : (info && info.model_path ? String(info.model_path).split(/[\\/]/).filter(Boolean).pop() : '未选择可用模型'))}</div>
      <div class="wb-insight-meta">${ready ? 'AI 推理就绪' : '规则解析模式'}${engine ? ` · ${esc(engine)}` : ''}</div>
      <div class="wb-insight-meta">${models.length ? `可用模型 ${esc(usable.length)} 个` : '暂无模型列表'}${models.length && !usable.length ? ' · 暂无可用模型' : ''}</div>`;
  }
  const upcomingHtml = e.schedules ? `<div class="wb-insight-error">${esc(e.schedules)}</div>` : (upcoming.length ? upcoming.map((s) => {
    const name = s.name || wbRuleName(s.rule_id) || '未命名任务';
    const type = s.task_type === 'prescan' ? '预扫描' : (s.task_type === 'organize' ? '整理任务' : '任务类型未知');
    return `<button type="button" class="wb-insight-up" data-wb-go="schedule"><span class="wb-up-ic">${wbIcon(type === '预扫描' ? 'refresh' : 'calendar', 'xs')}</span><span class="wb-up-main"><span class="wb-up-title">${esc(name)}</span><span class="wb-up-meta">${esc(wbValidTime(s.next_run))} · ${esc(type)}</span></span></button>`;
  }).join('') : '<div class="wb-insight-empty">暂无已启用且已排期的任务。</div>');
  box.innerHTML = `
    <section class="wb-insight-block">
      <div class="wb-insight-head"><h2 class="wb-insight-title">${wbIcon('cpu', 'sm')}识别引擎</h2><button type="button" class="wb-link-btn" data-wb-go="ai">设置</button></div>
      ${aiBlock}${err('aiInfo')}${err('aiModels')}
      ${info && info.error ? `<div class="wb-insight-error">${esc(info.error)}</div>` : ''}
    </section>
    <section class="wb-insight-block">
      <div class="wb-insight-head"><h2 class="wb-insight-title">${wbIcon('layers', 'sm')}缓存状态</h2><button type="button" class="wb-link-btn" data-wb-go="cache">管理</button></div>
      <div class="wb-insight-list">${e.cache ? `<div class="wb-insight-error">${esc(e.cache)}</div>` : cacheRows}</div>
      <div class="wb-insight-foot">仅显示启用状态与记录数，不推断命中率。</div>
    </section>
    <section class="wb-insight-block">
      <div class="wb-insight-head"><h2 class="wb-insight-title">${wbIcon('calendar', 'sm')}接下来</h2><button type="button" class="wb-link-btn" data-wb-go="schedule">定时任务</button></div>
      <div class="wb-insight-list">${upcomingHtml}</div>
    </section>`;
}
function wbRenderAll() {
  if (!wbSnapshot.loaded) return;
  wbPaintSide();
  wbRenderDashboard();
  wbRenderQueue();
  wbRenderHistory();
  wbRenderInsight();
}
function wbGo(view) {
  if (typeof switchView === 'function' && typeof viewMeta === 'object' && viewMeta[view]) switchView(view);
}
function wbBootUI() {
  wbInitShell();
  wbInitialRender();
  document.addEventListener('click', (e) => {
    const go = e.target.closest('[data-wb-go]');
    if (go) { wbGo(go.getAttribute('data-wb-go')); return; }
    const preview = e.target.closest('[data-wb-preview]');
    if (preview) {
      if (preview.disabled) return;
      const rules = wbArray(wbSnapshot.data.rules);
      const rule = rules.find((r) => r && String(r.id) === String(preview.getAttribute('data-wb-preview')));
      if (!rule) { toast('规则已不在当前数据中，请刷新后重试。', false); wbRefreshAll(); return; }
      if (!rule.enabled) { toast('规则已停用，不能生成预览。', false); return; }
      openRulePreview(rule);
    }
  });
}
// WB_READONLY_MODULE_END

  // ---------- 初始化 ----------
  wbBootUI();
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
