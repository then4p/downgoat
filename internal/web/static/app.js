(() => {
  let state = null;
  let currentFilter = 'all';
  let currentSource = localStorage.getItem('downgoat_source') || 'url';
  if (!['url', 'disc'].includes(currentSource)) currentSource = 'url';

  let urlOptsInitialized = false;
  let urlReencodeAudio = false;
  let discOptsInitialized = false;
  let discReencodeAudio = false;
  let lastQueuePaused = null;
  let lastWatchPaused = null;
  let lastCapsSig = '';
  let isDragging = false;
  let dragId = null;

  const expandedCards = new Set();
  const detailsOpen = new Set();
  const prevJobStates = new Map();
  let seenInitialSnapshot = false;
  const pickerTitleDraft = new Map();
  const pickerNameDraft = new Map();
  const jellyfinDraft = new Map();
  const prevJellyfin = new Map();

  const els = {
    connDot: document.getElementById('connDot'),
    capsBadges: document.getElementById('capsBadges'),
    totalSpeed: document.getElementById('totalSpeed'),
    driveMetric: document.getElementById('driveMetric'),
    diskFree: document.getElementById('diskFree'),
    rateForm: document.getElementById('rateForm'),
    rateInput: document.getElementById('rateInput'),
    notifyBtn: document.getElementById('notifyBtn'),
    pauseQueueBtn: document.getElementById('pauseQueueBtn'),
    pauseWatchBtn: document.getElementById('pauseWatchBtn'),
    settingsBtn: document.getElementById('settingsBtn'),

    sourceTabs: document.getElementById('sourceTabs'),
    discTabDot: document.getElementById('discTabDot'),
    urlPanel: document.getElementById('urlPanel'),
    discPanel: document.getElementById('discPanel'),

    // URL form
    addForm: document.getElementById('addForm'),
    urlsInput: document.getElementById('urlsInput'),
    subdirInput: document.getElementById('subdirInput'),
    optExtractWrap: document.getElementById('optExtractWrap'),
    optExtract: document.getElementById('optExtract'),
    optReencode: document.getElementById('optReencode'),
    reencodeOpts: document.getElementById('reencodeOpts'),
    optAudioGroup: document.getElementById('optAudioGroup'),
    optKeepOriginal: document.getElementById('optKeepOriginal'),
    optSuffixWrap: document.getElementById('optSuffixWrap'),
    optSuffix: document.getElementById('optSuffix'),

    // Disc panel
    driveDot: document.getElementById('driveDot'),
    driveTitle: document.getElementById('driveTitle'),
    driveBadge: document.getElementById('driveBadge'),
    driveBus: document.getElementById('driveBus'),
    driveDetail: document.getElementById('driveDetail'),
    ejectBtn: document.getElementById('ejectBtn'),
    ripBtn: document.getElementById('ripBtn'),
    ripForm: document.getElementById('ripForm'),
    optPickTitle: document.getElementById('optPickTitle'),
    optAutoEject: document.getElementById('optAutoEject'),
    optDiscReencode: document.getElementById('optDiscReencode'),
    discReencodeOpts: document.getElementById('discReencodeOpts'),
    optDiscAudioGroup: document.getElementById('optDiscAudioGroup'),
    optDiscKeepOriginal: document.getElementById('optDiscKeepOriginal'),
    optDiscSuffixWrap: document.getElementById('optDiscSuffixWrap'),
    optDiscSuffix: document.getElementById('optDiscSuffix'),
    movieNameInput: document.getElementById('movieNameInput'),

    toast: document.getElementById('toast'),
    filterTabs: document.getElementById('filterTabs'),
    clearCompletedBtn: document.getElementById('clearCompletedBtn'),
    jobList: document.getElementById('jobList'),
    countAll: document.getElementById('countAll'),
    countActive: document.getElementById('countActive'),
    countDownloads: document.getElementById('countDownloads'),
    countDiscs: document.getElementById('countDiscs'),
    countDone: document.getElementById('countDone'),
    countFailed: document.getElementById('countFailed'),

    settingsModal: document.getElementById('settingsModal'),
    settingsForm: document.getElementById('settingsForm'),
    themeGroup: document.getElementById('themeGroup'),
    closeSettingsBtn: document.getElementById('closeSettingsBtn'),
    cancelSettingsBtn: document.getElementById('cancelSettingsBtn'),
    setDeleteArchiveRow: document.getElementById('setDeleteArchiveRow'),
    setReencodeAudioRow: document.getElementById('setReencodeAudioRow'),
    setKeepOriginalRow: document.getElementById('setKeepOriginalRow'),
    setOutputSuffixRow: document.getElementById('setOutputSuffixRow'),
    omdbStatus: document.getElementById('omdbStatus'),
  };

  // Theme management
  const themeMedia = window.matchMedia('(prefers-color-scheme: dark)');
  let themePref = localStorage.getItem('downgoat_theme') || 'system';
  if (!['light', 'dark', 'system'].includes(themePref)) themePref = 'system';

  function applyTheme(pref) {
    themePref = pref;
    localStorage.setItem('downgoat_theme', pref);
    const resolved = pref === 'system' ? (themeMedia.matches ? 'dark' : 'light') : pref;
    document.documentElement.dataset.theme = resolved;
    if (els.themeGroup) {
      els.themeGroup.querySelectorAll('.seg-btn').forEach(btn => {
        btn.classList.toggle('active', btn.dataset.themePref === pref);
      });
    }
  }
  applyTheme(themePref);
  themeMedia.addEventListener('change', () => {
    if (themePref === 'system') applyTheme('system');
  });
  if (els.themeGroup) {
    els.themeGroup.addEventListener('click', (e) => {
      const btn = e.target.closest('.seg-btn');
      if (btn) applyTheme(btn.dataset.themePref);
    });
  }

  // Source tab switcher
  function applySourceTab(src) {
    currentSource = src;
    localStorage.setItem('downgoat_source', src);
    els.sourceTabs.querySelectorAll('.source-tab').forEach(btn => {
      const active = btn.dataset.source === src;
      btn.classList.toggle('active', active);
      btn.setAttribute('aria-selected', active ? 'true' : 'false');
    });
    els.urlPanel.hidden = src !== 'url';
    els.discPanel.hidden = src !== 'disc';
  }
  applySourceTab(currentSource);
  els.sourceTabs.addEventListener('click', (e) => {
    const btn = e.target.closest('.source-tab');
    if (btn) applySourceTab(btn.dataset.source);
  });

  // Icons
  const ICON = {
    pause: '<svg width="14" height="14" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><rect x="6" y="4" width="4" height="16" rx="1"/><rect x="14" y="4" width="4" height="16" rx="1"/></svg>',
    play: '<svg width="14" height="14" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><polygon points="6,4 20,12 6,20"/></svg>',
    disc: '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="10"/><circle cx="12" cy="12" r="3"/></svg>',
    discOff: '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="10"/><circle cx="12" cy="12" r="3"/><line x1="3" y1="3" x2="21" y2="21"/></svg>',
    retry: '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M21 12a9 9 0 1 1-2.64-6.36"/><polyline points="21 3 21 9 15 9"/></svg>',
    stop: '<svg width="13" height="13" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><rect x="5" y="5" width="14" height="14" rx="2"/></svg>',
    trash: '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polyline points="3 6 5 6 21 6"/><path d="M19 6l-1 14a2 2 0 0 1-2 2H8a2 2 0 0 1-2-2L5 6"/><path d="M10 11v6"/><path d="M14 11v6"/><path d="M9 6V4a1 1 0 0 1 1-1h4a1 1 0 0 1 1 1v2"/></svg>',
    bell: '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M18 8a6 6 0 0 0-12 0c0 7-3 9-3 9h18s-3-2-3-9"/><path d="M13.73 21a2 2 0 0 1-3.46 0"/></svg>',
    bellOff: '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M13.73 21a2 2 0 0 1-3.46 0"/><path d="M18.63 13A17.89 17.89 0 0 1 18 8"/><path d="M6.26 6.26A5.86 5.86 0 0 0 6 8c0 7-3 9-3 9h14"/><path d="M18 8a6 6 0 0 0-9.33-5"/><line x1="1" y1="1" x2="23" y2="23"/></svg>',
    film: '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="2" y="2" width="20" height="20" rx="2"/><line x1="7" y1="2" x2="7" y2="22"/><line x1="17" y1="2" x2="17" y2="22"/><line x1="2" y1="12" x2="22" y2="12"/></svg>',
    chevron: '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polyline points="6 9 12 15 18 9"/></svg>',
  };

  // Browser notifications
  let notifyEnabled = localStorage.getItem('downgoat_notify') === '1';
  function canNotify() { return typeof Notification !== 'undefined'; }
  function updateNotifyButton() {
    if (!canNotify()) { els.notifyBtn.hidden = true; return; }
    const active = notifyEnabled && Notification.permission === 'granted';
    els.notifyBtn.innerHTML = active ? ICON.bell : ICON.bellOff;
    els.notifyBtn.classList.toggle('btn-notify-on', active);
    const tip = Notification.permission === 'denied'
      ? 'Notifications blocked in browser'
      : active ? 'Notifications on (click to mute)' : 'Enable browser notifications';
    els.notifyBtn.dataset.tip = tip;
    els.notifyBtn.setAttribute('aria-label', tip);
  }
  function sendNotification(title, body, tag) {
    if (!notifyEnabled || !canNotify() || Notification.permission !== 'granted') return;
    try {
      const n = new Notification(title, { body, tag });
      n.onclick = () => { window.focus(); n.close(); };
    } catch {}
  }
  updateNotifyButton();
  els.notifyBtn.addEventListener('click', async () => {
    if (!canNotify()) return;
    if (notifyEnabled && Notification.permission === 'granted') {
      notifyEnabled = false;
      localStorage.setItem('downgoat_notify', '0');
      updateNotifyButton();
      showToast('Browser notifications muted.', true);
      return;
    }
    if (Notification.permission === 'denied') {
      showToast('Notifications are blocked in browser site settings.');
      return;
    }
    const perm = Notification.permission === 'granted' ? 'granted' : await Notification.requestPermission();
    if (perm === 'granted') {
      notifyEnabled = true;
      localStorage.setItem('downgoat_notify', '1');
      showToast('Browser notifications enabled.', true);
    } else {
      showToast('Notification permission not granted.');
    }
    updateNotifyButton();
  });

  // Toast & formatters
  let toastTimer = null;
  function showToast(msg, ok = false) {
    clearTimeout(toastTimer);
    els.toast.textContent = msg;
    els.toast.className = ok ? 'toast ok' : 'toast';
    els.toast.hidden = false;
    toastTimer = setTimeout(() => { els.toast.hidden = true; }, 4500);
  }

  function fmtBytes(b) {
    if (!b || b <= 0) return '0 B';
    const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB'];
    let i = 0, v = b;
    while (v >= 1024 && i < units.length - 1) { v /= 1024; i++; }
    return `${v >= 100 ? v.toFixed(0) : v.toFixed(1)} ${units[i]}`;
  }
  function fmtSpeed(bps) { return (!bps || bps <= 0) ? '0 B/s' : fmtBytes(bps) + '/s'; }
  function fmtETA(sec) {
    if (!sec || sec <= 0) return '—';
    const h = Math.floor(sec / 3600), m = Math.floor((sec % 3600) / 60), s = sec % 60;
    if (h > 0) return `${h}h ${m}m`;
    if (m > 0) return `${m}m ${s}s`;
    return `${s}s`;
  }
  function esc(str) {
    return String(str ?? '')
      .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
  }
  function isDiscJob(j) { return j.type === 'disc'; }
  function isVideoPath(p) {
    return /\.(mkv|mp4|m4v|avi|mov|ts|m2ts|wmv|webm)$/i.test(String(p || ''));
  }
  function stripExt(name) {
    return String(name || '').replace(/\.[^.]+$/, '');
  }
  function jellyfinFile(j) {
    if (j.output_path) return j.output_path;
    if (j.ripped_path) return j.ripped_path;
    if (j.file_path && isVideoPath(j.file_path)) return j.file_path;
    if (j.extracted_files) {
      const vid = j.extracted_files.find(isVideoPath);
      if (vid) return vid;
    }
    return '';
  }
  function isActiveState(s) {
    return ['queued', 'downloading', 'paused', 'scanning', 'awaiting_selection', 'ripping',
      'extracting', 'encode_queued', 'analyzing', 'encoding', 'verifying'].includes(s);
  }
  function isQueueableState(s) {
    return ['queued', 'paused', 'encode_queued'].includes(s);
  }
  function stateLabel(s) {
    const map = {
      awaiting_selection: 'pick title',
      encode_queued: 'encode queued',
      disc_ready: 'disc ready',
      no_disc: 'no disc',
      tray_open: 'tray open',
    };
    return map[s] || String(s || '').replace(/_/g, ' ');
  }
  function stageClass(s) {
    if (s === 'completed') return 'stage-done';
    if (s === 'failed') return 'stage-failed';
    if (['awaiting_selection', 'encode_queued', 'paused'].includes(s)) return 'stage-wait';
    if (['extracting', 'analyzing', 'encoding', 'verifying'].includes(s)) return 'stage-post';
    return '';
  }

  function hasZipURL(text) {
    return String(text || '').split(/\s+/).some(tok => {
      const s = tok.trim();
      if (!s) return false;
      try { return new URL(s).pathname.toLowerCase().endsWith('.zip'); }
      catch { return s.split('?')[0].split('#')[0].toLowerCase().endsWith('.zip'); }
    });
  }

  function syncUrlOpts() {
    const hasZip = hasZipURL(els.urlsInput.value);
    els.optExtractWrap.hidden = !hasZip;
    const enc = els.optReencode.checked;
    els.reencodeOpts.hidden = !enc;
    els.optSuffixWrap.hidden = !enc || !els.optKeepOriginal.checked;
    els.optAudioGroup.querySelectorAll('.seg-btn').forEach(b => {
      b.classList.toggle('active', b.dataset.audio === (urlReencodeAudio ? 'opus' : 'copy'));
    });
  }

  function syncDiscOpts() {
    const enc = els.optDiscReencode.checked;
    els.discReencodeOpts.hidden = !enc;
    els.optDiscSuffixWrap.hidden = !enc || !els.optDiscKeepOriginal.checked;
    els.optDiscAudioGroup.querySelectorAll('.seg-btn').forEach(b => {
      b.classList.toggle('active', b.dataset.audio === (discReencodeAudio ? 'opus' : 'copy'));
    });
  }

  els.urlsInput.addEventListener('input', syncUrlOpts);
  els.optReencode.addEventListener('change', syncUrlOpts);
  els.optKeepOriginal.addEventListener('change', syncUrlOpts);
  els.optAudioGroup.addEventListener('click', (e) => {
    const btn = e.target.closest('.seg-btn');
    if (btn) { urlReencodeAudio = btn.dataset.audio === 'opus'; syncUrlOpts(); }
  });

  els.optDiscReencode.addEventListener('change', syncDiscOpts);
  els.optDiscKeepOriginal.addEventListener('change', syncDiscOpts);
  els.optDiscAudioGroup.addEventListener('click', (e) => {
    const btn = e.target.closest('.seg-btn');
    if (btn) { discReencodeAudio = btn.dataset.audio === 'opus'; syncDiscOpts(); }
  });

  // API helper
  async function api(url, method = 'GET', body = null) {
    const opts = { method, headers: {} };
    if (body !== null) {
      opts.headers['Content-Type'] = 'application/json';
      opts.body = JSON.stringify(body);
    }
    const res = await fetch(url, opts);
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
    return data;
  }

  // Notifications on transitions
  function checkTransitions(snap) {
    const jobs = snap.jobs || [];
    for (const j of jobs) {
      const prev = prevJobStates.get(j.id);
      if (seenInitialSnapshot && prev !== j.state) {
        if (j.state === 'awaiting_selection') {
          sendNotification('Title selection needed', `${j.movie_name || j.filename}: pick a title to rip.`, `pick-${j.id}`);
        } else if (j.state === 'completed') {
          sendNotification('Job completed', j.movie_name || j.filename, `done-${j.id}`);
        } else if (j.state === 'failed' && j.error !== 'Canceled by user') {
          sendNotification('Job failed', `${j.movie_name || j.filename}: ${j.error || 'failed'}`, `fail-${j.id}`);
        }
      }
      prevJobStates.set(j.id, j.state);

      if (j.jellyfin) {
        const jprev = prevJellyfin.get(j.id);
        if (seenInitialSnapshot && jprev !== j.jellyfin.status) {
          if (j.jellyfin.status === 'todo') {
            sendNotification('Jellyfin needs input', `${j.movie_name || j.filename}: ${j.jellyfin.message || 'confirm title'}`, `jf-${j.id}`);
          } else if (j.jellyfin.status === 'done') {
            sendNotification('Copied to Jellyfin', j.jellyfin.dest_path || j.filename, `jfdone-${j.id}`);
          }
        }
        prevJellyfin.set(j.id, j.jellyfin.status);
      }
    }
    seenInitialSnapshot = true;
  }

  function renderHeader(snap) {
    els.totalSpeed.textContent = fmtSpeed(snap.total_speed_bytes);
    els.diskFree.textContent = snap.disk_usage ? fmtBytes(snap.disk_usage.free_bytes) : '—';

    const d = snap.drive || {};
    const dShort = {
      disc_ready: 'ready',
      no_disc: 'empty',
      tray_open: 'open',
      loading: 'loading',
      disconnected: 'none',
    };
    els.driveMetric.textContent = snap.active_rip ? 'ripping' : (dShort[d.state] || d.state || '—');

    if (els.discTabDot) {
      const showDot = snap.active_rip || d.state === 'disc_ready';
      els.discTabDot.hidden = !showDot;
      els.discTabDot.classList.toggle('busy', !!snap.active_rip);
    }

    if (document.activeElement !== els.rateInput) {
      const mbps = (snap.rate_limit_bytes || 0) / (1024 * 1024);
      els.rateInput.value = mbps > 0 ? Number(mbps.toFixed(2)) : '';
    }

    if (lastQueuePaused !== snap.queue_paused) {
      lastQueuePaused = snap.queue_paused;
      els.pauseQueueBtn.innerHTML = snap.queue_paused ? ICON.play : ICON.pause;
      const tip = snap.queue_paused ? 'Resume download queue' : 'Pause download queue';
      els.pauseQueueBtn.dataset.tip = tip;
      els.pauseQueueBtn.setAttribute('aria-label', tip);
    }

    if (lastWatchPaused !== snap.watch_paused) {
      lastWatchPaused = snap.watch_paused;
      els.pauseWatchBtn.innerHTML = snap.watch_paused ? ICON.discOff : ICON.disc;
      const tip = snap.watch_paused ? 'Resume auto-rip on disc insert' : 'Pause auto-rip on disc insert';
      els.pauseWatchBtn.dataset.tip = tip;
      els.pauseWatchBtn.setAttribute('aria-label', tip);
    }

    const caps = snap.capabilities || {};
    const sig = JSON.stringify([caps.qsv_low_power, caps.libvmaf, caps.makemkv_available, caps.eject_available]);
    if (sig !== lastCapsSig) {
      lastCapsSig = sig;
      const pills = [];
      if (caps.qsv_low_power) pills.push(`<span class="cap-pill ok" title="${esc(caps.qsv_detail || 'Intel QSV low-power ready')}">QSV</span>`);
      else pills.push(`<span class="cap-pill warn" title="${esc(caps.qsv_detail || 'No QSV low-power')}">QSV off</span>`);
      if (caps.libvmaf) pills.push(`<span class="cap-pill ok">VMAF</span>`);
      if (caps.makemkv_available) pills.push(`<span class="cap-pill ok" title="${esc(caps.makemkv_detail || 'MakeMKV ready')}">MakeMKV</span>`);
      else pills.push(`<span class="cap-pill warn" title="${esc(caps.makemkv_detail || 'MakeMKV missing')}">MakeMKV off</span>`);
      els.capsBadges.innerHTML = pills.join('');
    }
  }

  function renderDrive(snap) {
    const d = snap.drive || {};
    els.driveDot.className = 'drive-dot';
    if (snap.active_rip) els.driveDot.classList.add('busy');
    else if (d.state === 'disc_ready') els.driveDot.classList.add('ready');
    else if (d.state === 'tray_open' || d.state === 'loading') els.driveDot.classList.add('warn');
    else if (d.state === 'error') els.driveDot.classList.add('err');

    els.driveTitle.textContent = d.disc_label || d.model || (d.connected ? d.device : 'No optical drive detected');
    els.driveBadge.className = `badge badge-${d.state || 'disconnected'}`;
    els.driveBadge.textContent = stateLabel(d.state || 'disconnected');
    els.driveBus.hidden = !(d.bus === 'usb');
    const detailParts = [d.device, d.detail].filter(Boolean);
    if (d.disc_size_bytes > 0) detailParts.push(fmtBytes(d.disc_size_bytes));
    els.driveDetail.textContent = detailParts.join(' · ') || '—';

    els.ejectBtn.disabled = !d.connected || snap.active_rip;
    els.ripBtn.disabled = !d.connected || d.state !== 'disc_ready' || snap.active_rip;
  }

  function filteredJobs(jobs) {
    return jobs.filter(j => {
      if (currentFilter === 'active') return isActiveState(j.state);
      if (currentFilter === 'download') return !isDiscJob(j);
      if (currentFilter === 'disc') return isDiscJob(j);
      if (currentFilter === 'completed') return j.state === 'completed';
      if (currentFilter === 'failed') return j.state === 'failed';
      return true;
    });
  }

  function renderPicker(j) {
    if (j.state !== 'awaiting_selection' || !j.titles || !j.titles.length) return '';
    const defaultId = j.selected_title ? j.selected_title.id : j.titles[0].id;
    const pickedId = pickerTitleDraft.has(j.id) ? pickerTitleDraft.get(j.id) : defaultId;
    const nameVal = pickerNameDraft.has(j.id) ? pickerNameDraft.get(j.id) : (j.movie_name || '');

    const rows = j.titles.map(t => {
      const checked = t.id === pickedId;
      return `<label class="picker-row ${checked ? 'picked' : ''}">
        <input type="radio" name="pick-${esc(j.id)}" value="${t.id}" ${checked ? 'checked' : ''} data-action="pick-radio" data-id="${esc(j.id)}" />
        <div class="picker-row-body">
          <div class="picker-row-main">
            <strong>Title #${t.id}</strong>
            <span class="mono">${esc(t.duration || '—')}</span>
            <span class="mono">${fmtBytes(t.size_bytes)}</span>
            ${t.recommended ? '<span class="picker-rec">recommended</span>' : ''}
          </div>
          <div class="picker-row-sub">${esc(t.file_name || '')} ${t.chapters ? `· ${t.chapters} ch` : ''} ${t.audio_summary ? `· ${esc(t.audio_summary)}` : ''}</div>
        </div>
      </label>`;
    }).join('');

    return `<div class="title-picker">
      <div class="picker-head">
        <span class="picker-title">Select title to rip (${j.titles.length} found)</span>
      </div>
      <div class="picker-list">${rows}</div>
      <div class="picker-footer">
        <input type="text" value="${esc(nameVal)}" placeholder="Movie name" data-action="pick-name" data-id="${esc(j.id)}" />
        <button class="btn btn-primary" type="button" data-action="confirm-title" data-id="${esc(j.id)}">Rip Selected</button>
      </div>
    </div>`;
  }

  function renderJellyfin(j) {
    const jf = j.jellyfin;
    const canOffer = state && state.config && (state.config.jellyfin_movies_dir || state.config.jellyfin_tv_dir);
    const srcFile = jellyfinFile(j);

    if (!jf) {
      if (!canOffer || !srcFile || (j.state !== 'completed' && j.state !== 'failed')) return '';
      return `<div class="jf-line">
        <span>Jellyfin library</span>
        <button class="btn btn-subtle" type="button" data-action="jf-lookup" data-id="${esc(j.id)}">Identify &amp; copy to Jellyfin</button>
      </div>`;
    }

    if (jf.status === 'lookup') {
      return `<div class="jf-line"><span>Jellyfin: identifying title online…</span></div>`;
    }
    if (jf.status === 'ready') {
      const label = jf.media_type === 'tv'
        ? `${jf.title} (${jf.year}) S${String(jf.season).padStart(2, '0')}E${String(jf.episode).padStart(2, '0')}`
        : `${jf.title} (${jf.year})`;
      return `<div class="jf-line"><span>Jellyfin: ready to copy as <strong>${esc(label)}</strong></span></div>`;
    }
    if (jf.status === 'copying') {
      return `<div class="jf-line"><span>Jellyfin: copying ${esc(jf.title)}… ${jf.progress.toFixed(0)}%</span></div>
        <div class="jf-track"><div class="jf-fill" style="width:${Math.min(100, jf.progress || 0)}%"></div></div>
        <div class="jf-stats mono">${fmtBytes(jf.copied_bytes)} / ${fmtBytes(jf.total_bytes)}${jf.speed_bytes_per_sec ? ` · ${fmtSpeed(jf.speed_bytes_per_sec)}` : ''}${jf.eta_seconds ? ` · ETA ${fmtETA(jf.eta_seconds)}` : ''}</div>`;
    }
    if (jf.status === 'done') {
      const delLabel = isDiscJob(j) ? 'Delete rip' : 'Delete download';
      const delBtn = jf.rip_deleted
        ? '<span class="opt-pill">local file deleted</span>'
        : `<button class="btn btn-subtle btn-danger" type="button" data-action="delete-rip" data-id="${esc(j.id)}">${delLabel}</button>`;
      return `<div class="jf-line done">
        <span class="mono" title="${esc(jf.dest_path)}">Jellyfin: copied (${esc(jf.dest_path)})</span>
        ${delBtn}
      </div>`;
    }

    // status === 'todo'
    const fallbackTitle = j.movie_name || stripExt((srcFile || j.filename || '').split(/[\\/]/).pop());
    const draft = jellyfinDraft.get(j.id) || {
      media_type: jf.media_type || 'movie',
      title: jf.title || fallbackTitle || '',
      year: jf.year || '',
      imdb_id: jf.imdb_id || '',
      season: jf.season || '',
      episode: jf.episode || '',
    };
    const chips = (jf.candidates || []).map((c, idx) => {
      const desc = `${c.title}${c.year ? ` (${c.year})` : ''}${c.media_type === 'tv' ? ' · TV' : ''}${c.runtime_min ? ` · ${c.runtime_min}m` : ''}`;
      return `<button type="button" class="opt-pill editable" data-action="jf-chip" data-id="${esc(j.id)}" data-idx="${idx}">${esc(desc)}</button>`;
    }).join('');
    return `<div class="title-picker">
      <div class="picker-head"><span class="picker-title">Jellyfin identification</span></div>
      ${jf.message ? `<div class="jf-msg">${esc(jf.message)}</div>` : ''}
      ${chips ? `<div class="jf-chips">${chips}</div>` : ''}
      <div class="jf-fields">
        <select data-jf="media_type" data-id="${esc(j.id)}">
          <option value="movie" ${draft.media_type === 'movie' ? 'selected' : ''}>Movie</option>
          <option value="tv" ${draft.media_type === 'tv' ? 'selected' : ''}>TV</option>
        </select>
        <input class="jf-title" type="text" placeholder="Title" value="${esc(draft.title)}" data-jf="title" data-id="${esc(j.id)}" />
        <input type="number" placeholder="Year" value="${esc(draft.year)}" data-jf="year" data-id="${esc(j.id)}" />
        ${draft.media_type === 'tv' ? `
          <input type="number" placeholder="S" value="${esc(draft.season)}" data-jf="season" data-id="${esc(j.id)}" />
          <input type="number" placeholder="E" value="${esc(draft.episode)}" data-jf="episode" data-id="${esc(j.id)}" />
        ` : ''}
        <button class="btn btn-primary" type="button" data-action="jf-submit" data-id="${esc(j.id)}">Copy</button>
      </div>
    </div>`;
  }

  function renderJobCard(j) {
    const disc = isDiscJob(j);
    const title = disc ? (j.movie_name || j.disc_label || j.filename || 'Optical Disc') : (j.filename || j.url);
    const sub = disc
      ? [j.device, j.selection_reason || j.stage_detail].filter(Boolean).join(' · ')
      : (j.subdir ? `${j.subdir} · ${j.url}` : j.url);
    const kindText = disc ? (j.disc_type || 'DISC') : 'URL';
    const pct = Math.max(0, Math.min(100, j.progress || 0));
    const bytesDone = disc ? (j.written_bytes || j.downloaded_bytes || 0) : (j.downloaded_bytes || 0);
    const canDrag = !disc && isQueueableState(j.state);
    const isDetails = detailsOpen.has(j.id);
    const isExpanded = expandedCards.has(j.id);

    const metaLeft = [];
    if (j.stage_detail) metaLeft.push(`<span>${esc(j.stage_detail)}</span>`);
    const metaRight = [];
    if (bytesDone > 0 || j.total_bytes > 0) {
      metaRight.push(`<span class="mono">${fmtBytes(bytesDone)}${j.total_bytes > 0 ? ` / ${fmtBytes(j.total_bytes)}` : ''}</span>`);
    }
    if (j.speed_bytes_per_sec > 0) metaRight.push(`<span class="mono">${fmtSpeed(j.speed_bytes_per_sec)}</span>`);
    if (j.eta_seconds > 0) metaRight.push(`<span class="mono">ETA ${fmtETA(j.eta_seconds)}</span>`);
    metaRight.push(`<span class="mono">${pct.toFixed(0)}%</span>`);

    // Option pills
    const pills = [];
    if (disc) {
      const canEditPick = ['queued', 'scanning'].includes(j.state);
      const canEditEject = ['queued', 'scanning', 'awaiting_selection', 'ripping'].includes(j.state);
      pills.push(`<button type="button" class="opt-pill ${j.pick_title ? 'on' : ''} ${canEditPick ? 'editable' : ''}" ${canEditPick ? `data-action="toggle-opt" data-opt="pick_title" data-id="${esc(j.id)}"` : ''}>Pick title</button>`);
      pills.push(`<button type="button" class="opt-pill ${j.auto_eject ? 'on' : ''} ${canEditEject ? 'editable' : ''}" ${canEditEject ? `data-action="toggle-opt" data-opt="auto_eject" data-id="${esc(j.id)}"` : ''}>Auto-eject</button>`);
    } else {
      const canEdit = ['queued', 'downloading', 'paused', 'failed'].includes(j.state);
      pills.push(`<button type="button" class="opt-pill ${j.auto_extract ? 'on' : ''} ${canEdit ? 'editable' : ''}" ${canEdit ? `data-action="toggle-opt" data-opt="auto_extract" data-id="${esc(j.id)}"` : ''}>Extract ZIP</button>`);
    }
    const canEditEnc = ['queued', 'downloading', 'paused', 'scanning', 'awaiting_selection', 'ripping', 'encode_queued', 'failed'].includes(j.state);
    pills.push(`<button type="button" class="opt-pill ${j.auto_reencode ? 'on' : ''} ${canEditEnc ? 'editable' : ''}" ${canEditEnc ? `data-action="toggle-opt" data-opt="auto_reencode" data-id="${esc(j.id)}"` : ''}>Re-encode</button>`);
    if (j.auto_reencode) {
      pills.push(`<button type="button" class="opt-pill ${j.reencode_audio ? 'on' : ''} ${canEditEnc ? 'editable' : ''}" ${canEditEnc ? `data-action="toggle-opt" data-opt="reencode_audio" data-id="${esc(j.id)}"` : ''}>${j.reencode_audio ? 'Audio: Opus' : 'Audio: Copy'}</button>`);
      pills.push(`<button type="button" class="opt-pill ${j.keep_original ? 'on' : ''} ${canEditEnc ? 'editable' : ''}" ${canEditEnc ? `data-action="toggle-opt" data-opt="keep_original" data-id="${esc(j.id)}"` : ''}>${j.keep_original ? `Keep (${esc(j.output_suffix || '_encoded')})` : 'Replace'}</button>`);
    }

    // Media reports
    const reportHtml = (j.media_reports || []).map(r => {
      const cls = r.status === 'encoded' ? '' : 'neutral';
      return `<div class="media-pill ${cls} mono">${esc(r.summary || r.status)}</div>`;
    }).join('');

    // Action buttons
    const actions = [];
    if (!disc && (j.state === 'queued' || j.state === 'downloading')) {
      actions.push(`<button class="btn btn-icon" type="button" data-action="pause" data-id="${esc(j.id)}" data-tip="Pause">${ICON.pause}</button>`);
    }
    if (!disc && (j.state === 'paused' || j.state === 'failed')) {
      actions.push(`<button class="btn btn-icon" type="button" data-action="resume" data-id="${esc(j.id)}" data-tip="Resume">${ICON.play}</button>`);
    }
    if (disc && j.state === 'failed') {
      actions.push(`<button class="btn btn-icon" type="button" data-action="retry" data-id="${esc(j.id)}" data-tip="Retry">${ICON.retry}</button>`);
    }
    if (['scanning', 'awaiting_selection', 'ripping', 'encode_queued', 'analyzing', 'encoding', 'verifying'].includes(j.state)) {
      actions.push(`<button class="btn btn-icon" type="button" data-action="cancel" data-id="${esc(j.id)}" data-tip="Cancel">${ICON.stop}</button>`);
    }
    if ((j.state === 'completed' || j.state === 'failed') && (j.ripped_path || j.output_path || j.file_path)) {
      actions.push(`<button class="btn btn-icon" type="button" data-action="reencode" data-id="${esc(j.id)}" data-tip="Re-encode now">${ICON.film}</button>`);
    }
    actions.push(`<button class="btn btn-icon" type="button" data-action="toggle-details" data-id="${esc(j.id)}" data-tip="Logs &amp; details">${ICON.chevron}</button>`);
    actions.push(`<button class="btn btn-icon btn-danger" type="button" data-action="delete" data-id="${esc(j.id)}" data-tip="Remove">${ICON.trash}</button>`);

    const detailsHtml = isDetails ? `<div class="details">
      ${j.file_path ? `<div><h4>File</h4><div class="mono">${esc(j.file_path)}</div></div>` : ''}
      ${j.logs && j.logs.length ? `<div style="margin-top:8px"><h4>Logs</h4><div class="log-box">${esc(j.logs.join('\n'))}</div></div>` : ''}
    </div>` : '';

    return `<article class="job-card" data-id="${esc(j.id)}" ${canDrag ? 'draggable="true"' : ''}>
      <div class="job-top">
        <div class="job-card-left">
          ${canDrag ? '<span class="drag-handle" title="Drag to reorder">⋮⋮</span>' : ''}
          <div class="job-title-wrap">
            <div class="job-name">
              <span class="kind-pill ${disc ? 'disc' : ''}">${esc(kindText)}</span>
              <span>${esc(title)}</span>
              <span class="badge badge-${esc(j.state)}">${esc(stateLabel(j.state))}</span>
            </div>
            <div class="job-sub mono">${esc(sub || '—')}</div>
          </div>
        </div>
        <div class="job-actions">${actions.join('')}</div>
      </div>

      <div class="progress-track">
        <div class="progress-fill ${stageClass(j.state)}" style="width:${pct}%"></div>
      </div>

      <div class="job-meta">
        <div class="job-meta-left">${metaLeft.join('')}</div>
        <div class="job-meta-right">${metaRight.join('')}</div>
      </div>

      <div class="job-opts">${pills.join('')}</div>
      ${reportHtml}
      ${j.error ? `<div class="error-line">${esc(j.error)}</div>` : ''}
      ${renderPicker(j)}
      ${renderJellyfin(j)}
      ${isExpanded ? '' : detailsHtml}
    </article>`;
  }

  function renderJobs(snap) {
    if (isDragging) return;
    const all = snap.jobs || [];
    els.countAll.textContent = all.length;
    els.countActive.textContent = all.filter(j => isActiveState(j.state)).length;
    els.countDownloads.textContent = all.filter(j => !isDiscJob(j)).length;
    els.countDiscs.textContent = all.filter(j => isDiscJob(j)).length;
    els.countDone.textContent = all.filter(j => j.state === 'completed').length;
    els.countFailed.textContent = all.filter(j => j.state === 'failed').length;

    const list = filteredJobs(all);
    if (!list.length) {
      els.jobList.innerHTML = `<div class="empty">No matching jobs. Paste a URL or insert a DVD/Blu-ray disc to begin.</div>`;
      return;
    }
    els.jobList.innerHTML = list.map(renderJobCard).join('');
  }

  function applySnapshot(snap) {
    state = snap;
    if (!urlOptsInitialized && snap.config) {
      urlOptsInitialized = true;
      els.optExtract.checked = !!snap.config.auto_extract;
      els.optReencode.checked = !!snap.config.auto_reencode;
      urlReencodeAudio = !!snap.config.reencode_audio;
      els.optKeepOriginal.checked = !!snap.config.keep_original;
      els.optSuffix.value = snap.config.output_suffix || '_encoded';
      syncUrlOpts();
    }
    if (!discOptsInitialized && snap.config) {
      discOptsInitialized = true;
      els.optPickTitle.checked = !!snap.config.pick_title;
      els.optAutoEject.checked = !!snap.config.auto_eject;
      els.optDiscReencode.checked = !!snap.config.auto_reencode;
      discReencodeAudio = !!snap.config.reencode_audio;
      els.optDiscKeepOriginal.checked = !!snap.config.keep_original;
      els.optDiscSuffix.value = snap.config.output_suffix || '_encoded';
      syncDiscOpts();
    }

    checkTransitions(snap);
    renderHeader(snap);
    renderDrive(snap);
    renderJobs(snap);
  }

  // Event listeners
  els.addForm.addEventListener('submit', async (e) => {
    e.preventDefault();
    const urls = els.urlsInput.value.split(/\r?\n/).map(s => s.trim()).filter(Boolean);
    if (!urls.length) return showToast('Paste at least one HTTP(S) URL.');
    try {
      await api('/api/jobs', 'POST', {
        urls,
        subdir: els.subdirInput.value.trim(),
        auto_extract: els.optExtract.checked,
        auto_reencode: els.optReencode.checked,
        reencode_audio: urlReencodeAudio,
        keep_original: els.optKeepOriginal.checked,
        output_suffix: els.optSuffix.value.trim() || '_encoded',
      });
      els.urlsInput.value = '';
      syncUrlOpts();
      showToast(`Added ${urls.length} download(s) to queue.`, true);
    } catch (err) { showToast(err.message); }
  });

  els.ripBtn.addEventListener('click', async () => {
    try {
      await api('/api/drive/rip', 'POST', {
        movie_name: els.movieNameInput.value.trim(),
        pick_title: els.optPickTitle.checked,
        auto_eject: els.optAutoEject.checked,
        auto_reencode: els.optDiscReencode.checked,
        reencode_audio: discReencodeAudio,
        keep_original: els.optDiscKeepOriginal.checked,
        output_suffix: els.optDiscSuffix.value.trim() || '_encoded',
      });
      els.movieNameInput.value = '';
      showToast('Started optical disc rip.', true);
    } catch (err) { showToast(err.message); }
  });

  els.ejectBtn.addEventListener('click', async () => {
    try {
      await api('/api/drive/eject', 'POST');
      showToast('Ejected optical drive.', true);
    } catch (err) { showToast(err.message); }
  });

  els.rateForm.addEventListener('submit', async (e) => {
    e.preventDefault();
    const mbps = parseFloat(els.rateInput.value || '0');
    try {
      await api('/api/ratelimit', 'PUT', { bytes_per_sec: Math.max(0, Math.round((isNaN(mbps) ? 0 : mbps) * 1024 * 1024)) });
      showToast(mbps > 0 ? `Rate limit set to ${mbps} MB/s.` : 'Rate limit removed.', true);
    } catch (err) { showToast(err.message); }
  });

  els.pauseQueueBtn.addEventListener('click', async () => {
    if (!state) return;
    try { await api('/api/queue/pause', 'POST', { paused: !state.queue_paused }); }
    catch (err) { showToast(err.message); }
  });

  els.pauseWatchBtn.addEventListener('click', async () => {
    if (!state) return;
    try { await api('/api/watch/pause', 'POST', { paused: !state.watch_paused }); }
    catch (err) { showToast(err.message); }
  });

  els.filterTabs.addEventListener('click', (e) => {
    const btn = e.target.closest('.tab');
    if (!btn) return;
    currentFilter = btn.dataset.filter;
    els.filterTabs.querySelectorAll('.tab').forEach(t => t.classList.toggle('active', t === btn));
    if (state) renderJobs(state);
  });

  els.clearCompletedBtn.addEventListener('click', async () => {
    try {
      const r = await api('/api/jobs/clear-completed', 'POST');
      showToast(`Cleared ${r.removed || 0} completed job(s).`, true);
    } catch (err) { showToast(err.message); }
  });

  // Job card delegation
  els.jobList.addEventListener('click', async (e) => {
    const el = e.target.closest('[data-action]');
    if (!el) return;
    const action = el.dataset.action;
    const id = el.dataset.id;
    const job = state && state.jobs ? state.jobs.find(x => x.id === id) : null;

    try {
      if (action === 'pause') await api(`/api/jobs/${id}/pause`, 'POST');
      else if (action === 'resume') await api(`/api/jobs/${id}/resume`, 'POST');
      else if (action === 'retry') await api(`/api/jobs/${id}/retry`, 'POST');
      else if (action === 'cancel') await api(`/api/jobs/${id}/cancel`, 'POST');
      else if (action === 'reencode') { await api(`/api/jobs/${id}/reencode`, 'POST'); showToast('Queued for re-encoding.', true); }
      else if (action === 'delete') await api(`/api/jobs/${id}`, 'DELETE');
      else if (action === 'delete-rip') { await api(`/api/jobs/${id}/delete-rip`, 'POST'); showToast('Deleted local file; Jellyfin copy kept.', true); }
      else if (action === 'toggle-details') {
        if (detailsOpen.has(id)) detailsOpen.delete(id); else detailsOpen.add(id);
        renderJobs(state);
      } else if (action === 'toggle-opt' && job) {
        const opt = el.dataset.opt;
        await api(`/api/jobs/${id}/options`, 'PATCH', { [opt]: !job[opt] });
      } else if (action === 'confirm-title' && job) {
        const defaultId = job.selected_title ? job.selected_title.id : (job.titles && job.titles[0] ? job.titles[0].id : 0);
        const titleId = pickerTitleDraft.has(id) ? pickerTitleDraft.get(id) : defaultId;
        const movieName = pickerNameDraft.has(id) ? pickerNameDraft.get(id) : (job.movie_name || '');
        await api(`/api/jobs/${id}/select-title`, 'POST', { title_id: titleId, movie_name: movieName });
        pickerTitleDraft.delete(id);
        pickerNameDraft.delete(id);
      } else if (action === 'jf-lookup') {
        await api(`/api/jobs/${id}/jellyfin`, 'POST', { lookup: true });
      } else if (action === 'jf-chip' && job && job.jellyfin && job.jellyfin.candidates) {
        const c = job.jellyfin.candidates[parseInt(el.dataset.idx, 10)];
        if (c) {
          jellyfinDraft.set(id, {
            media_type: c.media_type || 'movie',
            title: c.title || '',
            year: c.year || '',
            imdb_id: c.imdb_id || '',
            season: (jellyfinDraft.get(id) || {}).season || job.jellyfin.season || '',
            episode: (jellyfinDraft.get(id) || {}).episode || job.jellyfin.episode || '',
          });
          renderJobs(state);
        }
      } else if (action === 'jf-submit' && job && job.jellyfin) {
        const d = jellyfinDraft.get(id) || {};
        await api(`/api/jobs/${id}/jellyfin`, 'POST', {
          media_type: d.media_type || job.jellyfin.media_type || 'movie',
          title: d.title || job.jellyfin.title || '',
          year: parseInt(d.year || job.jellyfin.year || 0, 10),
          imdb_id: d.imdb_id || job.jellyfin.imdb_id || '',
          season: parseInt(d.season || job.jellyfin.season || 0, 10),
          episode: parseInt(d.episode || job.jellyfin.episode || 0, 10),
        });
        jellyfinDraft.delete(id);
      }
    } catch (err) { showToast(err.message); }
  });

  els.jobList.addEventListener('change', (e) => {
    if (e.target.dataset.action === 'pick-radio') {
      pickerTitleDraft.set(e.target.dataset.id, parseInt(e.target.value, 10));
      renderJobs(state);
    }
    if (e.target.dataset.jf) {
      const id = e.target.dataset.id;
      const cur = jellyfinDraft.get(id) || {};
      cur[e.target.dataset.jf] = e.target.value;
      jellyfinDraft.set(id, cur);
      if (e.target.dataset.jf === 'media_type') renderJobs(state);
    }
  });

  els.jobList.addEventListener('input', (e) => {
    if (e.target.dataset.action === 'pick-name') {
      pickerNameDraft.set(e.target.dataset.id, e.target.value);
    }
    if (e.target.dataset.jf) {
      const id = e.target.dataset.id;
      const cur = jellyfinDraft.get(id) || {};
      cur[e.target.dataset.jf] = e.target.value;
      jellyfinDraft.set(id, cur);
    }
  });

  // Drag & drop reorder
  els.jobList.addEventListener('dragstart', (e) => {
    const card = e.target.closest('.job-card[draggable="true"]');
    if (!card) return;
    isDragging = true;
    dragId = card.dataset.id;
    card.classList.add('dragging');
  });
  els.jobList.addEventListener('dragover', (e) => {
    if (!dragId) return;
    const card = e.target.closest('.job-card[draggable="true"]');
    if (!card || card.dataset.id === dragId) return;
    e.preventDefault();
    card.classList.add('drag-over');
  });
  els.jobList.addEventListener('dragleave', (e) => {
    const card = e.target.closest('.job-card');
    if (card) card.classList.remove('drag-over');
  });
  els.jobList.addEventListener('drop', async (e) => {
    e.preventDefault();
    const target = e.target.closest('.job-card[draggable="true"]');
    if (!target || !dragId || target.dataset.id === dragId) return;
    target.classList.remove('drag-over');
    const cards = [...els.jobList.querySelectorAll('.job-card[draggable="true"]')];
    const ids = cards.map(c => c.dataset.id);
    const from = ids.indexOf(dragId);
    const to = ids.indexOf(target.dataset.id);
    if (from >= 0 && to >= 0) {
      ids.splice(to, 0, ids.splice(from, 1)[0]);
      try { await api('/api/jobs/reorder', 'POST', { ids }); } catch (err) { showToast(err.message); }
    }
  });
  els.jobList.addEventListener('dragend', () => {
    isDragging = false;
    dragId = null;
    els.jobList.querySelectorAll('.dragging,.drag-over').forEach(c => c.classList.remove('dragging', 'drag-over'));
    if (state) renderJobs(state);
  });

  // Settings modal
  function syncSettingsVisibility() {
    const f = els.settingsForm;
    els.setDeleteArchiveRow.hidden = !f.auto_extract.checked;
    const enc = f.auto_reencode.checked;
    els.setReencodeAudioRow.hidden = !enc;
    els.setKeepOriginalRow.hidden = !enc;
    els.setOutputSuffixRow.hidden = !enc || !f.keep_original.checked;
  }
  els.settingsForm.auto_extract.addEventListener('change', syncSettingsVisibility);
  els.settingsForm.auto_reencode.addEventListener('change', syncSettingsVisibility);
  els.settingsForm.keep_original.addEventListener('change', syncSettingsVisibility);

  // Live OMDb API key verification
  let omdbDebounceTimer = null;
  let omdbCheckSeq = 0;
  let lastVerifiedOmdbKey = null;

  function setOmdbStatus(kind, text) {
    const el = els.omdbStatus;
    if (!kind) {
      el.hidden = true;
      el.className = 'field-status';
      el.innerHTML = '';
      return;
    }
    el.hidden = false;
    el.className = `field-status ${kind}`;
    el.innerHTML = `<span class="status-dot"></span><span>${esc(text)}</span>`;
  }

  function scheduleOmdbVerify(raw, immediate) {
    clearTimeout(omdbDebounceTimer);
    const key = (raw || '').trim();
    if (!key) {
      omdbCheckSeq++;
      lastVerifiedOmdbKey = '';
      setOmdbStatus(null);
      return;
    }
    if (immediate && key === lastVerifiedOmdbKey) return;
    const seq = ++omdbCheckSeq;
    setOmdbStatus('checking', 'Checking OMDb API key…');
    const run = async () => {
      try {
        const res = await api('/api/omdb/verify', 'POST', { api_key: key });
        if (seq !== omdbCheckSeq) return;
        lastVerifiedOmdbKey = key;
        if (res && res.valid) {
          setOmdbStatus('ok', 'OMDb API key verified');
        } else {
          setOmdbStatus('err', (res && res.error) ? `OMDb key failed: ${res.error}` : 'OMDb API key invalid');
        }
      } catch (err) {
        if (seq !== omdbCheckSeq) return;
        lastVerifiedOmdbKey = null;
        setOmdbStatus('err', `Could not verify OMDb key: ${err.message}`);
      }
    };
    if (immediate) run();
    else omdbDebounceTimer = setTimeout(run, 500);
  }

  els.settingsForm.omdb_api_key.addEventListener('input', (e) => {
    lastVerifiedOmdbKey = null;
    scheduleOmdbVerify(e.target.value, false);
  });
  els.settingsForm.omdb_api_key.addEventListener('blur', (e) => {
    scheduleOmdbVerify(e.target.value, true);
  });

  function openSettings() {
    if (!state) return;
    const c = state.config;
    const f = els.settingsForm;
    f.max_concurrent_downloads.value = c.max_concurrent_downloads;
    f.max_concurrent_encodes.value = c.max_concurrent_encodes;
    f.rate_limit_mbps.value = ((c.rate_limit_bytes_per_sec || 0) / (1024 * 1024)).toFixed(2);
    f.min_free_space_mb.value = c.min_free_space_mb;
    f.auto_extract.checked = !!c.auto_extract;
    f.delete_archive_on_extract.checked = !!c.delete_archive_on_extract;
    f.auto_reencode.checked = !!c.auto_reencode;
    f.reencode_audio.checked = !!c.reencode_audio;
    f.keep_original.checked = !!c.keep_original;
    f.output_suffix.value = c.output_suffix || '_encoded';
    f.vmaf_target.value = c.vmaf_target;
    f.min_savings_percent.value = c.min_savings_percent;
    f.qsv_initial_q.value = c.qsv_initial_q;
    f.qsv_preset.value = c.qsv_preset || 'medium';
    f.device.value = c.device || 'auto';
    f.poll_interval_sec.value = c.poll_interval_sec || 3;
    f.min_title_length_min.value = Math.round((c.min_title_length_sec || 0) / 60);
    f.makemkv_key.value = c.makemkv_key || '';
    f.auto_rip.checked = !!c.auto_rip;
    f.pick_title.checked = !!c.pick_title;
    f.auto_eject.checked = !!c.auto_eject;
    f.create_movie_subdir.checked = !!c.create_movie_subdir;
    f.jellyfin_movies_dir.value = c.jellyfin_movies_dir || '';
    f.jellyfin_tv_dir.value = c.jellyfin_tv_dir || '';
    f.jellyfin_auto_copy.checked = !!c.jellyfin_auto_copy;
    f.omdb_api_key.value = c.omdb_api_key || '';
    lastVerifiedOmdbKey = null;
    if (f.omdb_api_key.value.trim()) {
      scheduleOmdbVerify(f.omdb_api_key.value, true);
    } else {
      setOmdbStatus(null);
    }
    syncSettingsVisibility();
    els.settingsModal.hidden = false;
  }
  function closeSettings() {
    clearTimeout(omdbDebounceTimer);
    omdbCheckSeq++;
    els.settingsModal.hidden = true;
  }
  els.settingsBtn.addEventListener('click', openSettings);
  els.closeSettingsBtn.addEventListener('click', closeSettings);
  els.cancelSettingsBtn.addEventListener('click', closeSettings);
  els.settingsModal.addEventListener('click', (e) => { if (e.target === els.settingsModal) closeSettings(); });

  els.settingsForm.addEventListener('submit', async (e) => {
    e.preventDefault();
    const f = els.settingsForm;
    const rate = Math.max(0, Math.round((parseFloat(f.rate_limit_mbps.value) || 0) * 1024 * 1024));
    try {
      await api('/api/config', 'PUT', {
        max_concurrent_downloads: parseInt(f.max_concurrent_downloads.value, 10),
        max_concurrent_encodes: parseInt(f.max_concurrent_encodes.value, 10),
        rate_limit_bytes_per_sec: rate,
        min_free_space_mb: parseInt(f.min_free_space_mb.value, 10),
        auto_extract: f.auto_extract.checked,
        delete_archive_on_extract: f.delete_archive_on_extract.checked,
        auto_reencode: f.auto_reencode.checked,
        reencode_audio: f.reencode_audio.checked,
        keep_original: f.keep_original.checked,
        output_suffix: f.output_suffix.value.trim() || '_encoded',
        vmaf_target: parseFloat(f.vmaf_target.value),
        min_savings_percent: parseFloat(f.min_savings_percent.value),
        qsv_initial_q: parseInt(f.qsv_initial_q.value, 10),
        qsv_preset: f.qsv_preset.value,
        device: f.device.value.trim() || 'auto',
        poll_interval_sec: parseInt(f.poll_interval_sec.value, 10),
        min_title_length_sec: Math.max(0, parseInt(f.min_title_length_min.value || '0', 10)) * 60,
        makemkv_key: f.makemkv_key.value.trim(),
        auto_rip: f.auto_rip.checked,
        pick_title: f.pick_title.checked,
        auto_eject: f.auto_eject.checked,
        create_movie_subdir: f.create_movie_subdir.checked,
        jellyfin_movies_dir: f.jellyfin_movies_dir.value.trim(),
        jellyfin_tv_dir: f.jellyfin_tv_dir.value.trim(),
        jellyfin_auto_copy: f.jellyfin_auto_copy.checked,
        omdb_api_key: f.omdb_api_key.value.trim(),
      });
      closeSettings();
      showToast('Settings saved.', true);
    } catch (err) { showToast(err.message); }
  });

  // SSE connection
  function connect() {
    const es = new EventSource('/api/events');
    es.addEventListener('snapshot', (ev) => {
      els.connDot.classList.remove('off');
      els.connDot.title = 'Connected';
      try { applySnapshot(JSON.parse(ev.data)); } catch {}
    });
    es.onerror = () => {
      els.connDot.classList.add('off');
      els.connDot.title = 'Reconnecting…';
    };
  }
  connect();
})();
