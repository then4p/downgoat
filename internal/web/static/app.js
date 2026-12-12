(() => {
  let state = null;
  let currentFilter = 'all';
  let addOptsInitialized = false;
  let addReencodeAudio = false;
  let isDragging = false;
  let lastQueuePaused = null;
  let lastCapsSig = '';
  const expandedCards = new Set();
  const detailsOpen = new Set();

  const els = {
    connDot: document.getElementById('connDot'),
    capsBadges: document.getElementById('capsBadges'),
    totalSpeed: document.getElementById('totalSpeed'),
    diskFree: document.getElementById('diskFree'),
    rateForm: document.getElementById('rateForm'),
    rateInput: document.getElementById('rateInput'),
    pauseQueueBtn: document.getElementById('pauseQueueBtn'),
    settingsBtn: document.getElementById('settingsBtn'),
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
    toast: document.getElementById('toast'),
    filterTabs: document.getElementById('filterTabs'),
    clearCompletedBtn: document.getElementById('clearCompletedBtn'),
    jobList: document.getElementById('jobList'),
    countAll: document.getElementById('countAll'),
    countActive: document.getElementById('countActive'),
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
  };

  // Theme management (light | dark | system, default system)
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
      if (!btn) return;
      applyTheme(btn.dataset.themePref);
    });
  }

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
    let i = 0;
    let v = b;
    while (v >= 1024 && i < units.length - 1) {
      v /= 1024;
      i++;
    }
    return `${v >= 100 ? v.toFixed(0) : v.toFixed(1)} ${units[i]}`;
  }

  function fmtSpeed(bps) {
    if (!bps || bps <= 0) return '0 B/s';
    return fmtBytes(bps) + '/s';
  }

  function fmtETA(sec) {
    if (!sec || sec <= 0) return '—';
    const h = Math.floor(sec / 3600);
    const m = Math.floor((sec % 3600) / 60);
    const s = sec % 60;
    if (h > 0) return `${h}h ${m}m`;
    if (m > 0) return `${m}m ${s}s`;
    return `${s}s`;
  }

  function esc(str) {
    return String(str ?? '')
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;');
  }

  async function api(path, opts = {}) {
    const res = await fetch(path, {
      headers: { 'Content-Type': 'application/json', ...(opts.headers || {}) },
      ...opts,
    });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
    return data;
  }

  function isActiveState(st) {
    return ['queued', 'downloading', 'paused', 'extracting', 'analyzing', 'encoding', 'verifying'].includes(st);
  }

  function isRunningState(st) {
    return ['downloading', 'extracting', 'analyzing', 'encoding', 'verifying'].includes(st);
  }

  function isReorderableState(st) {
    return st === 'queued' || st === 'paused';
  }

  function isArchivePath(str) {
    if (!str) return false;
    let p = String(str).trim();
    try {
      if (/^https?:\/\//i.test(p)) p = new URL(p).pathname;
    } catch (_) {}
    p = p.split(/[?#]/)[0].toLowerCase();
    return p.endsWith('.zip');
  }

  function hasNonArchiveExtension(rawUrl) {
    let p = String(rawUrl || '').trim();
    try {
      if (/^https?:\/\//i.test(p)) p = new URL(p).pathname;
    } catch (_) {}
    const base = (p.split('/').pop() || '').toLowerCase();
    const dot = base.lastIndexOf('.');
    if (dot <= 0 || dot === base.length - 1) return false;
    const ext = base.slice(dot);
    if (ext === '.zip') return false;
    return /^\.[a-z0-9]{2,5}$/.test(ext);
  }

  function isArchiveJob(j) {
    if (j.extracted_files && j.extracted_files.length > 0) return true;
    return isArchivePath(j.filename) || isArchivePath(j.url);
  }

  function syncAddOptionsUI() {
    const urls = (els.urlsInput.value || '').split(/\r?\n/).map(s => s.trim()).filter(Boolean);
    const allClearlyNonArchive = urls.length > 0 && urls.every(hasNonArchiveExtension);
    if (els.optExtractWrap) {
      els.optExtractWrap.hidden = allClearlyNonArchive;
    }
    const reencodeOn = els.optReencode.checked;
    els.reencodeOpts.hidden = !reencodeOn;
    els.optSuffixWrap.hidden = !reencodeOn || !els.optKeepOriginal.checked;
    els.optAudioGroup.querySelectorAll('.seg-btn').forEach(btn => {
      const isOpus = btn.dataset.audio === 'opus';
      btn.classList.toggle('active', isOpus === addReencodeAudio);
    });
  }

  function syncSettingsVisibility() {
    const f = els.settingsForm;
    const extOn = f.auto_extract.checked;
    const encOn = f.auto_reencode.checked;
    const keepOn = f.keep_original.checked;
    els.setDeleteArchiveRow.hidden = !extOn;
    els.setReencodeAudioRow.hidden = !encOn;
    els.setKeepOriginalRow.hidden = !encOn;
    els.setOutputSuffixRow.hidden = !encOn || !keepOn;
  }

  function render() {
    if (!state || isDragging) return;

    // Seed per-download toggles once from global defaults on initial connect.
    if (!addOptsInitialized && state.config) {
      addOptsInitialized = true;
      els.optExtract.checked = !!state.config.auto_extract;
      els.optReencode.checked = !!state.config.auto_reencode;
      addReencodeAudio = !!state.config.reencode_audio;
      els.optKeepOriginal.checked = !!state.config.keep_original;
      els.optSuffix.value = state.config.output_suffix || '_encoded';
      syncAddOptionsUI();
    }

    // Header metrics
    els.totalSpeed.textContent = fmtSpeed(state.total_speed_bytes);
    if (state.disk_usage && state.disk_usage.avail_bytes) {
      els.diskFree.textContent = fmtBytes(state.disk_usage.avail_bytes);
    }

    if (document.activeElement !== els.rateInput) {
      const mbps = state.rate_limit_bytes > 0 ? +(state.rate_limit_bytes / (1024 * 1024)).toFixed(2) : '';
      els.rateInput.value = mbps;
    }

    if (lastQueuePaused !== state.queue_paused) {
      lastQueuePaused = state.queue_paused;
      els.pauseQueueBtn.innerHTML = state.queue_paused ? playSVG : pauseSVG;
      const qLabel = state.queue_paused ? 'Resume queue' : 'Pause queue';
      els.pauseQueueBtn.setAttribute('data-tip', qLabel);
      els.pauseQueueBtn.setAttribute('aria-label', qLabel);
    }

    // Hardware capability pills
    const caps = state.capabilities || {};
    const capsSig = `${!!caps.qsv_low_power}|${!!caps.libvmaf}|${caps.qsv_detail || ''}`;
    if (capsSig !== lastCapsSig) {
      lastCapsSig = capsSig;
      els.capsBadges.innerHTML = `
        <span class="cap-pill ${caps.qsv_low_power ? 'ok' : ''}" title="${esc(caps.qsv_detail || '')}">QSV LP</span>
        <span class="cap-pill ${caps.libvmaf ? 'ok' : ''}">VMAF</span>
      `;
    }

    // Counts
    const jobs = state.jobs || [];
    const activeCount = jobs.filter(j => isActiveState(j.state)).length;
    const doneCount = jobs.filter(j => j.state === 'completed').length;
    const failCount = jobs.filter(j => j.state === 'failed').length;
    els.countAll.textContent = jobs.length;
    els.countActive.textContent = activeCount;
    els.countDone.textContent = doneCount;
    els.countFailed.textContent = failCount;

    const filtered = jobs.filter(j => {
      if (currentFilter === 'active') return isActiveState(j.state);
      if (currentFilter === 'completed') return j.state === 'completed';
      if (currentFilter === 'failed') return j.state === 'failed';
      return true;
    });

    if (filtered.length === 0) {
      if (!els.jobList.querySelector('.empty')) {
        els.jobList.innerHTML = '<div class="empty">No items in this view.</div>';
      }
      return;
    }

    // Reconcile cards in-place so live 500ms progress ticks never recreate DOM nodes
    // or interrupt hover states, tooltips, clicks, or log scrolling.
    const emptyEl = els.jobList.querySelector('.empty');
    if (emptyEl) emptyEl.remove();

    const existing = new Map();
    for (const el of els.jobList.querySelectorAll(':scope > article.job')) {
      existing.set(el.dataset.id, el);
    }

    const keepIds = new Set(filtered.map(j => j.id));
    for (const [id, el] of existing) {
      if (!keepIds.has(id)) {
        el.remove();
        existing.delete(id);
      }
    }

    filtered.forEach((j, idx) => {
      const sig = jobStructSig(j);
      let el = existing.get(j.id);
      if (!el || el.dataset.sig !== sig) {
        const tmp = document.createElement('div');
        tmp.innerHTML = renderJob(j, sig).trim();
        const fresh = tmp.firstElementChild;
        if (el) {
          el.replaceWith(fresh);
        } else {
          els.jobList.appendChild(fresh);
        }
        el = fresh;
        existing.set(j.id, el);
      } else {
        patchJobInPlace(el, j);
      }

      const curAtIdx = els.jobList.children[idx];
      if (curAtIdx !== el) {
        els.jobList.insertBefore(el, curAtIdx || null);
      }
    });
  }

  function jobStructSig(j) {
    const running = isRunningState(j.state);
    const reorderable = isReorderableState(j.state) && (currentFilter === 'all' || currentFilter === 'active');
    const reportsSig = (j.media_reports || []).map(r => `${r.status}:${r.summary}`).join(';');
    return [
      j.state,
      j.filename || '',
      j.url || '',
      j.error || '',
      j.auto_extract ? 1 : 0,
      j.auto_reencode ? 1 : 0,
      j.reencode_audio ? 1 : 0,
      j.keep_original ? 1 : 0,
      j.output_suffix || '',
      isArchiveJob(j) ? 1 : 0,
      running ? 1 : 0,
      expandedCards.has(j.id) ? 1 : 0,
      detailsOpen.has(j.id) ? 1 : 0,
      reorderable ? 1 : 0,
      reportsSig,
    ].join('|');
  }

  function patchJobInPlace(el, j) {
    const pct = Math.max(0, Math.min(100, j.progress || 0));
    const fill = el.querySelector('.progress-fill');
    if (fill) fill.style.width = `${pct.toFixed(1)}%`;

    const sizeEl = el.querySelector('.js-size');
    if (sizeEl) {
      sizeEl.textContent = j.total_bytes > 0
        ? `${fmtBytes(j.downloaded_bytes)} / ${fmtBytes(j.total_bytes)}`
        : fmtBytes(j.downloaded_bytes);
    }
    const stageEl = el.querySelector('.js-stage');
    if (stageEl) stageEl.textContent = j.stage_detail || '';

    const speedEl = el.querySelector('.js-speed');
    if (speedEl) speedEl.textContent = fmtSpeed(j.speed_bytes_per_sec);

    const etaEl = el.querySelector('.js-eta');
    if (etaEl) etaEl.textContent = `ETA ${fmtETA(j.eta_seconds)}`;

    const pctEl = el.querySelector('.js-pct');
    if (pctEl) pctEl.textContent = `${pct.toFixed(0)}%`;

    if (detailsOpen.has(j.id)) {
      const logBox = el.querySelector('.log-box');
      if (logBox) {
        const nextLogs = (j.logs || []).join('\n') || 'No logs yet.';
        if (logBox.textContent !== nextLogs) {
          const atBottom = logBox.scrollHeight - logBox.scrollTop - logBox.clientHeight < 20;
          logBox.textContent = nextLogs;
          if (atBottom) logBox.scrollTop = logBox.scrollHeight;
        }
      }
    }
  }

  const gripSVG = `<svg width="12" height="16" viewBox="0 0 12 16" fill="currentColor" aria-hidden="true">
    <circle cx="3.5" cy="3" r="1.3"/><circle cx="8.5" cy="3" r="1.3"/>
    <circle cx="3.5" cy="8" r="1.3"/><circle cx="8.5" cy="8" r="1.3"/>
    <circle cx="3.5" cy="13" r="1.3"/><circle cx="8.5" cy="13" r="1.3"/>
  </svg>`;

  const trashSVG = `<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
    <path d="M3 6h18"/><path d="M8 6V4a1 1 0 0 1 1-1h6a1 1 0 0 1 1 1v2"/>
    <path d="M19 6l-1 14a2 2 0 0 1-2 2H8a2 2 0 0 1-2-2L5 6"/>
    <line x1="10" y1="11" x2="10" y2="17"/><line x1="14" y1="11" x2="14" y2="17"/>
  </svg>`;

  const pauseSVG = `<svg width="13" height="13" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
    <rect x="6" y="4" width="4" height="16" rx="1"/><rect x="14" y="4" width="4" height="16" rx="1"/>
  </svg>`;

  const playSVG = `<svg width="13" height="13" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
    <path d="M6 4.5a1 1 0 0 1 1.52-.85l12 7.5a1 1 0 0 1 0 1.7l-12 7.5A1 1 0 0 1 6 19.5v-15z"/>
  </svg>`;

  function renderJob(j, sig) {
    const isCardExpanded = expandedCards.has(j.id);
    const isDetailsOpen = detailsOpen.has(j.id);
    const running = isRunningState(j.state);
    const reorderable = isReorderableState(j.state) && (currentFilter === 'all' || currentFilter === 'active');
    const handleHtml = reorderable
      ? `<div class="drag-handle" data-drag-id="${j.id}" title="Drag to reorder queue">${gripSVG}</div>`
      : '';

    // Non-running cards stay collapsed to one crisp line (title + Expand + trash + optional reorder handle)
    // until expanded. Once expanded, the top Expand button vanishes and Details lives at the bottom.
    if (!running && !isCardExpanded) {
      return `
        <article class="job collapsed" data-id="${j.id}" data-sig="${esc(sig)}" data-reorderable="${reorderable ? 'true' : 'false'}">
          <div class="job-body">
            <div class="job-compact">
              <div class="job-compact-title" title="${esc(j.filename || 'download')} (${esc(j.state)})">
                <span class="state-dot state-dot-${esc(j.state)}" title="${esc(j.state)}"></span>
                <span class="job-compact-name">${esc(j.filename || 'download')}</span>
              </div>
              <div class="job-actions">
                <button class="btn btn-sm" data-act="expand" data-id="${j.id}">Expand</button>
                <button class="btn btn-sm btn-icon btn-danger" data-act="delete" data-id="${j.id}" data-tip="Delete" aria-label="Delete">${trashSVG}</button>
              </div>
            </div>
          </div>
          ${handleHtml}
        </article>
      `;
    }

    const pct = Math.max(0, Math.min(100, j.progress || 0));
    let barClass = '';
    if (j.state === 'completed') barClass = 'stage-done';
    else if (j.state === 'failed') barClass = 'stage-failed';
    else if (j.state === 'extracting') barClass = 'stage-extract';
    else if (['analyzing', 'encoding', 'verifying'].includes(j.state)) barClass = 'stage-post';

    const sizeText = j.total_bytes > 0
      ? `${fmtBytes(j.downloaded_bytes)} / ${fmtBytes(j.total_bytes)}`
      : fmtBytes(j.downloaded_bytes);

    let actions = '';
    if (j.state === 'downloading' || j.state === 'queued') {
      actions += `<button class="btn btn-sm btn-icon" data-act="pause" data-id="${j.id}" data-tip="Pause" aria-label="Pause">${pauseSVG}</button>`;
    } else if (j.state === 'paused') {
      actions += `<button class="btn btn-sm btn-icon" data-act="resume" data-id="${j.id}" data-tip="Resume" aria-label="Resume">${playSVG}</button>`;
    } else if (j.state === 'failed') {
      actions += `<button class="btn btn-sm" data-act="resume" data-id="${j.id}">Retry</button>`;
    }
    actions += `<button class="btn btn-sm btn-icon btn-danger" data-act="delete" data-id="${j.id}" data-tip="Delete" aria-label="Delete">${trashSVG}</button>`;

    let mediaChips = '';
    if (j.media_reports && j.media_reports.length > 0) {
      mediaChips = j.media_reports.map(r => {
        const cls = r.status === 'encoded' ? 'media-pill' : 'media-pill neutral';
        return `<div class="${cls} mono">${esc(r.summary)}</div>`;
      }).join('');
    }

    const errHtml = j.error ? `<div class="error-line">${esc(j.error)}</div>` : '';
    const canEditOpts = ['queued', 'downloading', 'paused', 'failed'].includes(j.state);
    const editCls = canEditOpts ? 'editable' : '';
    const editTitle = canEditOpts ? 'Click to toggle before post-processing starts' : '';
    const audioPill = j.auto_reencode
      ? `<button type="button" class="opt-pill on ${editCls}" data-opt="reencode_audio" data-id="${j.id}" ${canEditOpts ? '' : 'disabled'} title="${editTitle}">Audio: ${j.reencode_audio ? 'Opus' : 'Copy'}</button>`
      : '';
    const outputLabel = j.keep_original ? `Keep (${esc(j.output_suffix || '_encoded')})` : 'Replace';
    const outputPill = j.auto_reencode
      ? `<button type="button" class="opt-pill on ${editCls}" data-opt="keep_original" data-id="${j.id}" ${canEditOpts ? '' : 'disabled'} title="${editTitle}">${outputLabel}</button>`
      : '';
    const extractPill = isArchiveJob(j)
      ? `<button type="button" class="opt-pill ${j.auto_extract ? 'on' : ''} ${editCls}" data-opt="auto_extract" data-id="${j.id}" ${canEditOpts ? '' : 'disabled'} title="${editTitle}">Extract: ${j.auto_extract ? 'On' : 'Off'}</button>`
      : '';
    const optsHtml = `
      <div class="job-opts">
        ${extractPill}
        <button type="button" class="opt-pill ${j.auto_reencode ? 'on' : ''} ${editCls}" data-opt="auto_reencode" data-id="${j.id}" ${canEditOpts ? '' : 'disabled'} title="${editTitle}">Re-encode: ${j.auto_reencode ? 'On' : 'Off'}</button>
        ${audioPill}
        ${outputPill}
      </div>
    `;

    const collapseBtn = !running
      ? `<button class="btn btn-subtle" data-act="collapse" data-id="${j.id}">Collapse</button>`
      : '<span></span>';

    return `
      <article class="job" data-id="${j.id}" data-sig="${esc(sig)}" data-reorderable="${reorderable ? 'true' : 'false'}">
        <div class="job-body">
          <div class="job-top">
            <div class="job-title-wrap">
              <div class="job-name">
                <span>${esc(j.filename || 'download')}</span>
                <span class="badge badge-${esc(j.state)}">${esc(j.state)}</span>
              </div>
              <div class="job-sub mono">${esc(j.url)}</div>
            </div>
            <div class="job-actions">${actions}</div>
          </div>

          <div class="progress-track">
            <div class="progress-fill ${barClass}" style="width: ${pct.toFixed(1)}%"></div>
          </div>

          <div class="job-meta">
            <div class="job-meta-left">
              <span class="mono js-size">${sizeText}</span>
              <span class="js-stage">${esc(j.stage_detail || '')}</span>
            </div>
            <div class="job-meta-right mono">
              ${j.state === 'downloading' ? `<span class="js-speed">${fmtSpeed(j.speed_bytes_per_sec)}</span><span class="js-eta">ETA ${fmtETA(j.eta_seconds)}</span>` : ''}
              <span class="js-pct">${pct.toFixed(0)}%</span>
            </div>
          </div>

          ${optsHtml}
          ${mediaChips}
          ${errHtml}

          <div class="job-footer">
            <button class="btn btn-subtle" data-act="details" data-id="${j.id}">${isDetailsOpen ? 'Hide details' : 'Details'}</button>
            ${collapseBtn}
          </div>

          ${isDetailsOpen ? renderDetails(j) : ''}
        </div>
        ${handleHtml}
      </article>
    `;
  }

  function renderDetails(j) {
    let mediaHtml = '';
    if (j.media_reports && j.media_reports.length > 0) {
      mediaHtml = j.media_reports.map(r => {
        let rows = '';
        if (r.plan && r.plan.video) {
          const v = r.plan.video;
          rows += `<tr>
            <td>Video</td>
            <td class="mono">${esc(v.codec)} ${v.width}×${v.height}</td>
            <td class="mono">${esc(v.action)}${r.selected_q ? ` (Q${r.selected_q})` : ''}</td>
            <td>${esc(v.reason)}</td>
          </tr>`;
        }
        if (r.plan && r.plan.audio) {
          for (const a of r.plan.audio) {
            rows += `<tr>
              <td>Audio #${a.ordinal}</td>
              <td class="mono">${esc(a.codec)} ${a.channels}ch ${esc(a.language || '')}</td>
              <td class="mono">${esc(a.action)}${a.action === 'encode_opus' ? ` (${a.target_bitrate_kbps}k)` : ''}</td>
              <td>${esc(a.reason)}</td>
            </tr>`;
          }
        }

        let vmafRow = '';
        if (r.final_vmaf) {
          const vm = r.final_vmaf;
          vmafRow = `<div style="margin-bottom:10px" class="mono">
            <strong>Final VMAF:</strong> mean ${vm.mean.toFixed(2)} · harmonic ${vm.harmonic_mean.toFixed(2)} · p5 ${vm.p5.toFixed(2)} · min ${vm.min.toFixed(2)} (${vm.frames_evaluated} frames, subsample ${vm.subsample})
          </div>`;
        }

        return `
          <h4>Media Pipeline · ${esc(r.status)} (${r.elapsed_seconds}s)</h4>
          ${rows ? `<table class="stream-table"><thead><tr><th>Stream</th><th>Source</th><th>Action</th><th>Reason</th></tr></thead><tbody>${rows}</tbody></table>` : ''}
          ${vmafRow}
        `;
      }).join('');
    }

    const logs = (j.logs || []).join('\n');
    return `
      <div class="details">
        ${mediaHtml}
        <h4>Logs</h4>
        <div class="log-box">${esc(logs || 'No logs yet.')}</div>
      </div>
    `;
  }

  // Event listeners
  els.urlsInput.addEventListener('input', syncAddOptionsUI);
  els.optReencode.addEventListener('change', syncAddOptionsUI);
  els.optKeepOriginal.addEventListener('change', syncAddOptionsUI);
  els.optAudioGroup.addEventListener('click', (e) => {
    const btn = e.target.closest('.seg-btn');
    if (!btn) return;
    addReencodeAudio = btn.dataset.audio === 'opus';
    syncAddOptionsUI();
  });

  els.addForm.addEventListener('submit', async (e) => {
    e.preventDefault();
    const urls = els.urlsInput.value.split(/\r?\n/).map(s => s.trim()).filter(Boolean);
    if (urls.length === 0) return;
    const autoExtract = els.optExtract.checked;
    const autoReencode = els.optReencode.checked;
    const reencodeAudio = autoReencode && addReencodeAudio;
    const keepOriginal = autoReencode && els.optKeepOriginal.checked;
    const outputSuffix = (els.optSuffix.value || '_encoded').trim() || '_encoded';
    try {
      await api('/api/jobs', {
        method: 'POST',
        body: JSON.stringify({
          urls,
          subdir: els.subdirInput.value.trim(),
          auto_extract: autoExtract,
          auto_reencode: autoReencode,
          reencode_audio: reencodeAudio,
          keep_original: keepOriginal,
          output_suffix: outputSuffix,
        }),
      });
      els.urlsInput.value = '';
      syncAddOptionsUI();
      showToast(`Queued ${urls.length} download${urls.length > 1 ? 's' : ''}`, true);
    } catch (err) {
      showToast(err.message);
    }
  });

  async function applyRateLimit() {
    const val = parseFloat(els.rateInput.value);
    const bytes = (!isNaN(val) && val > 0) ? Math.round(val * 1024 * 1024) : 0;
    try {
      await api('/api/ratelimit', { method: 'PUT', body: JSON.stringify({ bytes_per_sec: bytes }) });
    } catch (err) {
      showToast(err.message);
    }
  }
  els.rateForm.addEventListener('submit', (e) => { e.preventDefault(); applyRateLimit(); els.rateInput.blur(); });
  els.rateInput.addEventListener('change', applyRateLimit);

  els.pauseQueueBtn.addEventListener('click', async () => {
    if (!state) return;
    try {
      await api('/api/queue/pause', { method: 'POST', body: JSON.stringify({ paused: !state.queue_paused }) });
    } catch (err) { showToast(err.message); }
  });

  els.clearCompletedBtn.addEventListener('click', async () => {
    try { await api('/api/jobs/clear-completed', { method: 'POST' }); }
    catch (err) { showToast(err.message); }
  });

  els.filterTabs.addEventListener('click', (e) => {
    const btn = e.target.closest('.tab');
    if (!btn) return;
    currentFilter = btn.dataset.filter;
    els.filterTabs.querySelectorAll('.tab').forEach(b => b.classList.toggle('active', b === btn));
    render();
  });

  els.jobList.addEventListener('click', async (e) => {
    const optBtn = e.target.closest('button[data-opt]');
    if (optBtn && !optBtn.disabled && state) {
      const { opt, id } = optBtn.dataset;
      const job = (state.jobs || []).find(x => x.id === id);
      if (!job) return;
      try {
        await api(`/api/jobs/${id}/options`, {
          method: 'PATCH',
          body: JSON.stringify({ [opt]: !job[opt] }),
        });
      } catch (err) {
        showToast(err.message);
      }
      return;
    }

    const btn = e.target.closest('button[data-act]');
    if (!btn) return;
    const { act, id } = btn.dataset;
    try {
      if (act === 'pause') await api(`/api/jobs/${id}/pause`, { method: 'POST' });
      else if (act === 'resume') await api(`/api/jobs/${id}/resume`, { method: 'POST' });
      else if (act === 'delete') {
        expandedCards.delete(id);
        detailsOpen.delete(id);
        await api(`/api/jobs/${id}`, { method: 'DELETE' });
      } else if (act === 'expand') {
        expandedCards.add(id);
        render();
      } else if (act === 'collapse') {
        expandedCards.delete(id);
        detailsOpen.delete(id);
        render();
      } else if (act === 'details') {
        if (detailsOpen.has(id)) detailsOpen.delete(id);
        else detailsOpen.add(id);
        render();
      }
    } catch (err) {
      showToast(err.message);
    }
  });

  // Settings modal
  function openSettings() {
    if (!state || !state.config) return;
    const c = state.config;
    const f = els.settingsForm;
    f.max_concurrent_downloads.value = c.max_concurrent_downloads;
    f.max_concurrent_encodes.value = c.max_concurrent_encodes;
    f.rate_limit_mbps.value = c.rate_limit_bytes_per_sec > 0 ? +(c.rate_limit_bytes_per_sec / (1024 * 1024)).toFixed(2) : 0;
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
    f.qsv_preset.value = c.qsv_preset;
    syncSettingsVisibility();
    els.settingsModal.hidden = false;
  }

  els.settingsForm.auto_extract.addEventListener('change', syncSettingsVisibility);
  els.settingsForm.auto_reencode.addEventListener('change', syncSettingsVisibility);
  els.settingsForm.keep_original.addEventListener('change', syncSettingsVisibility);

  function closeSettings() { els.settingsModal.hidden = true; }
  els.settingsBtn.addEventListener('click', openSettings);
  els.closeSettingsBtn.addEventListener('click', closeSettings);
  els.cancelSettingsBtn.addEventListener('click', closeSettings);
  els.settingsModal.addEventListener('click', (e) => {
    if (e.target === els.settingsModal) closeSettings();
  });

  els.settingsForm.addEventListener('submit', async (e) => {
    e.preventDefault();
    const f = els.settingsForm;
    const rateMB = parseFloat(f.rate_limit_mbps.value) || 0;
    const payload = {
      max_concurrent_downloads: parseInt(f.max_concurrent_downloads.value, 10),
      max_concurrent_encodes: parseInt(f.max_concurrent_encodes.value, 10),
      rate_limit_bytes_per_sec: rateMB > 0 ? Math.round(rateMB * 1024 * 1024) : 0,
      min_free_space_mb: parseInt(f.min_free_space_mb.value, 10),
      auto_extract: f.auto_extract.checked,
      delete_archive_on_extract: f.delete_archive_on_extract.checked,
      auto_reencode: f.auto_reencode.checked,
      reencode_audio: f.reencode_audio.checked,
      keep_original: f.keep_original.checked,
      output_suffix: (f.output_suffix.value || '_encoded').trim() || '_encoded',
      vmaf_target: parseFloat(f.vmaf_target.value),
      min_savings_percent: parseFloat(f.min_savings_percent.value),
      qsv_initial_q: parseInt(f.qsv_initial_q.value, 10),
      qsv_preset: f.qsv_preset.value,
    };
    try {
      await api('/api/config', { method: 'PUT', body: JSON.stringify(payload) });
      closeSettings();
      showToast('Settings saved', true);
    } catch (err) {
      showToast(err.message);
    }
  });

  // Pointer-based drag-to-reorder on the right-middle handle (works on mouse & touch, pauses SSE flicker).
  els.jobList.addEventListener('pointerdown', (e) => {
    const handle = e.target.closest('.drag-handle');
    if (!handle) return;
    const card = handle.closest('.job[data-reorderable="true"]');
    if (!card) return;

    e.preventDefault();
    isDragging = true;
    card.classList.add('dragging');
    handle.setPointerCapture(e.pointerId);

    const onMove = (ev) => {
      const siblings = [...els.jobList.querySelectorAll('.job[data-reorderable="true"]')];
      for (const sib of siblings) {
        if (sib === card) continue;
        const rect = sib.getBoundingClientRect();
        const midY = rect.top + rect.height / 2;
        if (ev.clientY < midY && sib.compareDocumentPosition(card) & Node.DOCUMENT_POSITION_FOLLOWING) {
          els.jobList.insertBefore(card, sib);
          break;
        }
        if (ev.clientY > midY && sib.compareDocumentPosition(card) & Node.DOCUMENT_POSITION_PRECEDING) {
          els.jobList.insertBefore(card, sib.nextSibling);
          break;
        }
      }
    };

    const finishDrag = async () => {
      handle.removeEventListener('pointermove', onMove);
      handle.removeEventListener('pointerup', finishDrag);
      handle.removeEventListener('pointercancel', finishDrag);
      card.classList.remove('dragging');

      const ids = [...els.jobList.querySelectorAll('.job[data-reorderable="true"]')].map(el => el.dataset.id);
      isDragging = false;
      try {
        await api('/api/jobs/reorder', { method: 'POST', body: JSON.stringify({ ids }) });
      } catch (err) {
        showToast(err.message);
        render();
      }
    };

    handle.addEventListener('pointermove', onMove);
    handle.addEventListener('pointerup', finishDrag);
    handle.addEventListener('pointercancel', finishDrag);
  });

  // Live SSE connection with automatic reconnect.
  function connectSSE() {
    const es = new EventSource('/api/events');
    es.addEventListener('open', () => {
      els.connDot.classList.remove('offline');
      els.connDot.title = 'Connected';
    });
    es.addEventListener('snapshot', (ev) => {
      try {
        state = JSON.parse(ev.data);
        render();
      } catch (_) {}
    });
    es.onerror = () => {
      els.connDot.classList.add('offline');
      els.connDot.title = 'Reconnecting…';
    };
  }

  connectSSE();
})();
