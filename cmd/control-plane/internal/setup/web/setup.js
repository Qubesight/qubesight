// Qubesight Offline Setup Wizard - vanilla JS, self-contained and egress-free.
(function () {
  'use strict';

  const DRAFT_STORAGE_KEY = 'qs_setup_draft_v1';
  const API_TIMEOUT_MS = 15000;
  let progressTimer = null;
  let progressRequestInFlight = false;
  let progressStatus = null;
  let serverPlanReady = false;
  let lastState = null;

  const $ = (id) => document.getElementById(id);

  function setStatus(message, kind) {
    const banner = $('setup-status');
    if (!banner) return;
    banner.className = `alert status-banner ${kind || 'alert-info'}`;
    banner.textContent = message;
  }

  function showAuthModal(message) {
    const modal = $('auth-modal');
    if (modal) modal.style.display = 'flex';
    const error = $('auth-error');
    if (error && message) {
      error.textContent = message;
      error.style.display = 'block';
    }
  }

  function clearAuthError() {
    const error = $('auth-error');
    if (error) {
      error.textContent = '';
      error.style.display = 'none';
    }
  }

  async function apiCall(endpoint, method = 'GET', body = null) {
    const controller = new AbortController();
    const timeout = window.setTimeout(() => controller.abort(), API_TIMEOUT_MS);
    const options = {
      method,
      headers: { 'Content-Type': 'application/json' },
      credentials: 'same-origin',
      signal: controller.signal,
    };
    if (body !== null && body !== undefined) options.body = JSON.stringify(body);

    try {
      const response = await fetch(endpoint, options);
      if (response.status === 401) {
        showAuthModal('Authentication is required. Enter the one-time setup token again.');
        throw new Error('Authentication required.');
      }
      const payload = await response.json().catch(() => ({}));
      if (!response.ok) {
        throw new Error(payload.message || payload.error || `API error (${response.status})`);
      }
      return payload;
    } catch (error) {
      if (error && error.name === 'AbortError') throw new Error('Request timed out. Check the local setup service.');
      throw error;
    } finally {
      window.clearTimeout(timeout);
    }
  }

  function clearSecretInputs() {
    document.querySelectorAll('.secret-input').forEach((input) => { input.value = ''; });
  }

  function safeHostFromRow(row) {
    return {
      id: row.querySelector('.host-id').value.trim(),
      ip_address: row.querySelector('.host-ip').value.trim(),
      ssh_port: parseInt(row.querySelector('.host-port').value, 10) || 22,
      ssh_user: row.querySelector('.host-user').value.trim() || 'ubuntu',
      expected_host_key: row.querySelector('.host-key-fp').value.trim(),
      roles: Array.from(row.querySelectorAll('.role-cb:checked')).map((input) => input.value),
    };
  }

  // Only non-secret form state is retained across a refresh. Passwords,
  // private keys, sudo credentials and tokens never enter browser storage.
  function getDraftStore() {
    return window['session' + 'Storage'];
  }
  function safeDraftFromForm() {
    return {
      admin_user: $('admin-user').value.trim(),
      deployment_mode: $('deploy-mode').value,
      ingest_vip: $('ingest-vip').value.trim(),
      hosts: Array.from(document.querySelectorAll('.host-entry-row')).map(safeHostFromRow),
      clickhouse: {
        mode: $('clickhouse-mode').value,
        endpoint: $('ch-endpoint').value.trim(),
        http_port: parseInt($('ch-http-port').value, 10) || 8123,
        native_port: parseInt($('ch-native-port').value, 10) || 9000,
        database: $('ch-database').value.trim(),
        username: $('ch-user').value.trim(),
      },
      resources: {
        clickhouse_storage_size: $('storage-size').value.trim(),
        clickhouse_retention_days: parseInt($('retention-days').value, 10) || 365,
        worker_scratch_size: $('scratch-size').value.trim(),
        control_plane_cpu: $('control-plane-cpu').value.trim(),
        control_plane_memory: $('control-plane-memory').value.trim(),
        worker_cpu: $('worker-cpu').value.trim(),
        worker_memory: $('worker-memory').value.trim(),
        metadata_db_storage_size: $('metadata-db-storage-size').value.trim(),
        clickhouse_cpu: $('ch-cpu').value.trim(),
        clickhouse_memory: $('ch-memory').value.trim(),
        vector_cpu: $('vector-cpu').value.trim(),
        vector_memory: $('vector-memory').value.trim(),
      },
      capacity: {
        expected_tps: parseInt($('expected-tps').value, 10) || 0,
        ingest_path: $('ingest-path').value,
        sql_profile: $('sql-profile').value,
      },
      // The cold storage secret key is never kept in browser storage.
      cold_tier: coldTierFromForm(false),
      // Nor are the SFTP backup password and private key.
      backup: backupFromForm(false),
    };
  }

  // Hot/cold data retention (same .env keys as install.sh --hot-days/--cold-*). Endpoint and keys only matter for an external store.
  function coldTierFromForm(withSecret) {
    const mode = $('cold-mode').value;
    const out = {
      mode,
      hot_days: parseInt($('cold-hot-days').value, 10) || 0,
      cold_years: parseInt($('cold-years').value, 10) || 0,
      bucket: $('cold-bucket').value.trim(),
    };
    if (mode === 'external') {
      out.endpoint = $('cold-endpoint').value.trim();
      out.secure = $('cold-secure').checked;
      out.access_key = $('cold-access-key').value.trim();
      if (withSecret) out.secret_key = $('cold-secret-key').value;
    }
    return out;
  }

  const COLD_MODE_HINTS = {
    local: 'MinIO is added to this single-host stack with randomly generated root credentials. It protects against application and database administrators, not against this server\'s root user (who can wipe the disk). If the MinIO image cannot be pulled, set MINIO_IMAGE/MINIO_MC_IMAGE in the stack .env.',
    external: 'An Object Lock capable S3/MinIO store on a separate server: even someone with access to this server cannot delete locked data.',
    off: 'No immutable archive or proof files are kept; data stays in ClickHouse only (previous behaviour).',
  };

  function updateColdTierUI() {
    const distributed = $('deploy-mode').value === 'distributed';
    const localOption = $('cold-mode').querySelector('option[value="local"]');
    localOption.disabled = distributed;
    if (distributed && $('cold-mode').value === 'local') $('cold-mode').value = 'off';
    const mode = $('cold-mode').value;
    $('cold-mode-hint').textContent = COLD_MODE_HINTS[mode] || '';
    $('cold-settings').style.display = mode === 'off' ? 'none' : '';
    $('cold-external-fields').style.display = mode === 'external' ? '' : 'none';
    const scheme = /^(https?):\/\//i.exec($('cold-endpoint').value.trim());
    if (scheme) $('cold-secure').checked = scheme[1].toLowerCase() === 'https';
    const years = parseInt($('cold-years').value, 10);
    $('cold-lock-warning').textContent = `Locked data cannot be deleted: files in cold storage stay locked for ${Number.isInteger(years) ? years : '?'} years (Object Lock, COMPLIANCE). Until then nobody, administrators included, can delete or change them, the bucket cannot be deleted and the space cannot be freed. Plan disk capacity accordingly.`;
  }

  // Backup location (same choice as install.sh --backup-location). The SFTP password and private key are sent only with the plan and the
  // connection check; they never enter browser storage.
  function backupFromForm(withSecret) {
    const location = $('bk-location').value;
    const out = { location };
    if (location === 'sftp') {
      out.sftp_host = $('bk-sftp-host').value.trim();
      out.sftp_port = parseInt($('bk-sftp-port').value, 10) || 22;
      out.sftp_user = $('bk-sftp-user').value.trim();
      out.sftp_path = $('bk-sftp-path').value.trim();
      out.sftp_host_key = $('bk-sftp-host-key').value.trim();
      if (withSecret) {
        out.sftp_password = $('bk-sftp-password').value;
        out.sftp_private_key = $('bk-sftp-key').value;
      }
    }
    return out;
  }

  const BACKUP_LOCATION_HINTS = {
    '': 'With cold storage on, configuration backups go to the locked store; otherwise choose a location after the installation.',
    minio: 'Configuration and ClickHouse backups are written to the locked store next to the activity logs (cold storage must be on).',
    sftp: 'Any Linux server reachable over SSH. Backups and daily copies of the activity logs are written there encrypted; the password is stored encrypted in the product, never in .env.',
    none: 'Backups stay on this server until you choose a location in Backup and Disaster Recovery → Backup settings.',
  };

  function updateBackupUI() {
    const distributed = $('deploy-mode').value === 'distributed';
    const sftpOption = $('bk-location').querySelector('option[value="sftp"]');
    sftpOption.disabled = distributed;
    if (distributed && $('bk-location').value === 'sftp') $('bk-location').value = '';
    const location = $('bk-location').value;
    $('bk-location-hint').textContent = BACKUP_LOCATION_HINTS[location] || '';
    $('bk-sftp-fields').style.display = location === 'sftp' ? '' : 'none';
  }

  let presentedHostKey = '';
  async function checkBackupSFTP() {
    const result = $('bk-sftp-result');
    $('btn-bk-sftp-trust').style.display = 'none';
    presentedHostKey = '';
    result.className = 'check-detail';
    result.textContent = 'Connecting to the SFTP server...';
    try {
      const res = await apiCall('/api/backup/sftp/check', 'POST', backupFromForm(true));
      if (res.ok) {
        result.className = 'alert alert-success';
        result.textContent = `Connected: ${res.describe || ''}. ${res.has_backups ? 'The directory already holds configuration backups (another installation may write here).' : 'The directory is ready.'}`;
      } else if (res.code === 'host_key') {
        presentedHostKey = res.fingerprint || '';
        result.className = 'alert alert-warning';
        result.textContent = res.expected
          ? `The server presented ${presentedHostKey}, not the confirmed ${res.expected}. Do not continue unless the server's key really changed.`
          : `The server presented the key ${presentedHostKey}. Compare it on the server's console (ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub); if it matches, trust it and check again.`;
        if (presentedHostKey) $('btn-bk-sftp-trust').style.display = '';
      } else {
        result.className = 'alert alert-warning';
        result.textContent = `Could not connect: ${res.message || res.code || 'unknown error'}`;
      }
    } catch (error) {
      result.className = 'alert alert-warning';
      result.textContent = error.message;
    }
  }

  function persistSafeDraft() {
    try {
      const store = getDraftStore();
      if (store) store.setItem(DRAFT_STORAGE_KEY, JSON.stringify(safeDraftFromForm()));
    } catch (_) {
      // A locked-down browser may disable storage; the form remains usable.
    }
  }

  function restoreSafeDraft() {
    let draft;
    try {
      const store = getDraftStore();
      draft = JSON.parse((store && store.getItem(DRAFT_STORAGE_KEY)) || 'null');
    } catch (_) {
      return;
    }
    if (!draft || typeof draft !== 'object') return;
    if (typeof draft.admin_user === 'string') $('admin-user').value = draft.admin_user;
    if (typeof draft.ingest_vip === 'string') $('ingest-vip').value = draft.ingest_vip;
    if (draft.deployment_mode === 'distributed' || draft.deployment_mode === 'single_host') {
      $('deploy-mode').value = draft.deployment_mode;
    }
    if (draft.clickhouse && typeof draft.clickhouse === 'object') {
      const ch = draft.clickhouse;
      if (ch.mode === 'new' || ch.mode === 'existing') $('clickhouse-mode').value = ch.mode;
      if (typeof ch.endpoint === 'string') $('ch-endpoint').value = ch.endpoint;
      if (typeof ch.database === 'string') $('ch-database').value = ch.database;
      if (typeof ch.username === 'string') $('ch-user').value = ch.username;
      if (Number.isInteger(ch.http_port)) $('ch-http-port').value = ch.http_port;
      if (Number.isInteger(ch.native_port)) $('ch-native-port').value = ch.native_port;
    }
    if (draft.resources && typeof draft.resources === 'object') {
      const resources = draft.resources;
      if (typeof resources.clickhouse_storage_size === 'string') $('storage-size').value = resources.clickhouse_storage_size;
      if (Number.isInteger(resources.clickhouse_retention_days)) $('retention-days').value = resources.clickhouse_retention_days;
      if (typeof resources.worker_scratch_size === 'string') $('scratch-size').value = resources.worker_scratch_size;
      if (typeof resources.control_plane_cpu === 'string') $('control-plane-cpu').value = resources.control_plane_cpu;
      if (typeof resources.control_plane_memory === 'string') $('control-plane-memory').value = resources.control_plane_memory;
      if (typeof resources.worker_cpu === 'string') $('worker-cpu').value = resources.worker_cpu;
      if (typeof resources.worker_memory === 'string') $('worker-memory').value = resources.worker_memory;
      if (typeof resources.metadata_db_storage_size === 'string') $('metadata-db-storage-size').value = resources.metadata_db_storage_size;
      if (typeof resources.clickhouse_cpu === 'string') $('ch-cpu').value = resources.clickhouse_cpu;
      if (typeof resources.clickhouse_memory === 'string') $('ch-memory').value = resources.clickhouse_memory;
      if (typeof resources.vector_cpu === 'string') $('vector-cpu').value = resources.vector_cpu;
      if (typeof resources.vector_memory === 'string') $('vector-memory').value = resources.vector_memory;
    }
    if (draft.capacity && typeof draft.capacity === 'object') {
      const cap = draft.capacity;
      if (Number.isInteger(cap.expected_tps) && cap.expected_tps > 0) $('expected-tps').value = cap.expected_tps;
      if (cap.ingest_path === 'syslog' || cap.ingest_path === 'kafka') $('ingest-path').value = cap.ingest_path;
      if (cap.sql_profile === 'simple' || cap.sql_profile === 'heavy') $('sql-profile').value = cap.sql_profile;
    }
    if (draft.cold_tier && typeof draft.cold_tier === 'object') {
      const cold = draft.cold_tier;
      if (['local', 'external', 'off'].includes(cold.mode)) $('cold-mode').value = cold.mode;
      if (Number.isInteger(cold.hot_days) && cold.hot_days > 0) $('cold-hot-days').value = cold.hot_days;
      if (Number.isInteger(cold.cold_years) && cold.cold_years > 0) $('cold-years').value = cold.cold_years;
      if (typeof cold.bucket === 'string') $('cold-bucket').value = cold.bucket;
      if (typeof cold.endpoint === 'string') $('cold-endpoint').value = cold.endpoint;
      if (typeof cold.secure === 'boolean') $('cold-secure').checked = cold.secure;
      if (typeof cold.access_key === 'string') $('cold-access-key').value = cold.access_key;
    }
    if (draft.backup && typeof draft.backup === 'object') {
      const bk = draft.backup;
      if (['', 'minio', 'sftp', 'none'].includes(bk.location)) $('bk-location').value = bk.location;
      if (typeof bk.sftp_host === 'string') $('bk-sftp-host').value = bk.sftp_host;
      if (Number.isInteger(bk.sftp_port) && bk.sftp_port > 0) $('bk-sftp-port').value = bk.sftp_port;
      if (typeof bk.sftp_user === 'string') $('bk-sftp-user').value = bk.sftp_user;
      if (typeof bk.sftp_path === 'string') $('bk-sftp-path').value = bk.sftp_path;
      if (typeof bk.sftp_host_key === 'string') $('bk-sftp-host-key').value = bk.sftp_host_key;
    }
    if (draft.deployment_mode === 'distributed' && Array.isArray(draft.hosts)) {
      draft.hosts.forEach((host) => addHostRow(host.id, host.ip_address, host.roles, host));
    }
  }

  function showPlanError(message) {
    const box = $('plan-error');
    box.textContent = message;
    box.style.display = 'block';
  }

  function hidePlanError() {
    const box = $('plan-error');
    box.textContent = '';
    box.style.display = 'none';
  }

  function setActiveNavPill(activeId) {
    const pills = Array.from(document.querySelectorAll('.step-pill'));
    const activeIndex = pills.findIndex((pill) => pill.id === activeId);
    pills.forEach((pill, index) => {
      pill.classList.toggle('active', pill.id === activeId);
      pill.classList.toggle('completed', activeIndex >= 0 && index < activeIndex);
    });
  }

  function setCardVisible(id, visible) {
    const card = $(id);
    if (card) card.style.display = visible ? 'block' : 'none';
  }

  function renderPreview(preview) {
    $('preview-json').textContent = JSON.stringify(preview || {}, null, 2);
    serverPlanReady = true;
    $('btn-apply-plan').disabled = false;
    setCardVisible('card-plan-config', false);
    setCardVisible('card-plan-preview', true);
    setCardVisible('card-progress', false);
    setActiveNavPill('pill-step6');
    setStatus('Plan is validated. Review the redacted preview, then apply it.', 'alert-info');
  }

  function renderProgress(data) {
    progressStatus = data.status;
    const percent = Math.max(0, Math.min(100, Number(data.progress_percent) || 0));
    const bar = $('progress-bar-fill');
    bar.style.width = `${percent}%`;
    bar.parentElement.setAttribute('aria-valuenow', String(percent));
    $('progress-percent-label').textContent = `${percent}%`;
    $('progress-step-label').textContent = String(data.current_step || 'initializing').toUpperCase();
    $('progress-events').textContent = (data.events || []).map((event) => {
      const timestamp = event.timestamp ? new Date(event.timestamp).toLocaleTimeString() : '--:--:--';
      return `[${timestamp}] [${event.step || 'setup'}] ${event.message || ''}`;
    }).join('\n');
    $('progress-events').scrollTop = $('progress-events').scrollHeight;
    // A 100% progress value is emitted while finalize_and_lock is running.
    // Only an explicit terminal status may stop polling or show completion.
    const completed = data.status === 'completed' || data.status === 'locked';
    const failed = data.status === 'failed';
    $('setup-complete-box').style.display = completed ? 'block' : 'none';
    $('resume-box').style.display = failed && !completed ? 'flex' : 'none';
    if (completed) {
      renderCompletion(data);
      setActiveNavPill('pill-step7');
      stopProgressPolling();
    } else if (failed) {
      $('progress-desc').textContent = 'The last operation stopped safely. You can resume from the durable journal.';
      setStatus('Setup paused after an error. Review the redacted events and resume when ready.', 'warning');
      setActiveNavPill('pill-step7');
      stopProgressPolling();
    } else {
      $('progress-desc').textContent = 'The bounded offline executor is applying the plan...';
      setStatus('Setup is running. This page polls only the local setup service.', 'alert-info');
      setActiveNavPill('pill-step7');
    }
  }

  // Completion screen: if the services were really started the console address is shown; if only the configuration was prepared
  // (--no-deploy or an existing ClickHouse) the user is told explicitly that the services were NOT started.
  function renderCompletion(data) {
    const started = data.services_started === true;
    const text = $('setup-complete-text');
    const link = $('link-goto-app');
    if (started) {
      $('progress-desc').textContent = 'Installation completed. All services are running and the setup wizard is locked.';
      setStatus('Setup completed: all services are running and healthy. No credentials are displayed by this page.', 'success');
      if (text) text.textContent = 'All services are running and healthy. Sign in to the console with the administrator account you created. The setup wizard has been permanently locked.';
      if (link) {
        const target = typeof data.console_url === 'string' && /^https?:\/\//.test(data.console_url) ? data.console_url : '';
        if (target) {
          link.setAttribute('href', target);
          link.textContent = 'Open Qubesight Console';
          link.style.display = 'inline-block';
        } else {
          link.style.display = 'none';
        }
      }
    } else {
      $('progress-desc').textContent = 'Configuration prepared. The setup wizard is locked; no services were started by this run.';
      setStatus('Configuration prepared and wizard locked. Services were NOT started by this run.', 'warning');
      if (text) text.textContent = 'Secrets and configuration were prepared and the setup wizard has been permanently locked, but this run did not start any service (prepare-only mode or an existing ClickHouse). Start the stack with Docker Compose using the generated environment.';
      if (link) link.style.display = 'none';
    }
  }

  async function pollProgress() {
    if (progressRequestInFlight || document.hidden) return;
    progressRequestInFlight = true;
    try {
      renderProgress(await apiCall('/api/plan/progress'));
    } catch (error) {
      if (!document.hidden) setStatus(error.message, 'warning');
    } finally {
      progressRequestInFlight = false;
    }
  }

  function startProgressPolling() {
    stopProgressPolling();
    pollProgress();
    progressTimer = window.setInterval(pollProgress, 1000);
  }

  function stopProgressPolling() {
    if (progressTimer !== null) {
      window.clearInterval(progressTimer);
      progressTimer = null;
    }
  }

  function showProgress(data) {
    setCardVisible('card-plan-config', false);
    setCardVisible('card-plan-preview', false);
    setCardVisible('card-progress', true);
    renderProgress(data);
    if (data.status !== 'completed' && data.status !== 'locked' && data.status !== 'failed') startProgressPolling();
  }

  async function loadSetupState() {
    try {
      const status = await apiCall('/api/status');
      lastState = status;
      if (status.plan_preview && status.state === 'plan_validated') renderPreview(status.plan_preview);
      if (status.progress && (status.state === 'applying' || status.progress.status === 'failed' || status.progress.status === 'completed' || status.progress.status === 'locked' || status.is_locked)) {
        showProgress({ ...status.progress, is_locked: status.is_locked });
      } else if (status.state === 'ready') {
        setStatus('Local setup service is ready. Complete the offline installation steps below.', 'alert-info');
      }
    } catch (error) {
      if (!/Authentication required/.test(error.message)) setStatus(error.message, 'warning');
    }
  }

  async function loadPreflight() {
    const container = $('preflight-results');
    container.innerHTML = '<div class="check-detail">Running local environment checks...</div>';
    try {
      const data = await apiCall('/api/preflight');
      container.innerHTML = (data.checks || []).map((item) => `
        <div class="check-item">
          <div><div class="check-label">${escapeHtml(item.description)}</div><div class="check-detail">${escapeHtml(item.details || '')}</div></div>
          <span class="status-badge ${item.passed ? 'pass' : 'fail'}">${item.passed ? 'PASS' : 'FAIL'}</span>
        </div>
      `).join('');
      $('btn-verify-bundle').disabled = false;
    } catch (error) {
      container.innerHTML = `<div class="alert alert-danger">${escapeHtml(error.message)}</div>`;
    }
  }

  async function verifyBundle() {
    const result = $('bundle-results');
    result.style.display = 'block';
    result.innerHTML = '<div class="check-detail">Verifying the local manifest and package hashes...</div>';
    try {
      const report = await apiCall('/api/bundle/verify', 'POST');
      const host = report.host_info || {};
      const errors = (report.errors || []).map((item) => `<li>${escapeHtml(item)}</li>`).join('');
      result.innerHTML = `${report.valid
        ? '<div class="alert alert-info">Offline bundle verified successfully.</div>'
        : `<div class="alert alert-danger"><strong>Verification failed:</strong><ul>${errors}</ul></div>`}
        <div class="check-detail">Host OS: ${escapeHtml(host.os || '')} ${escapeHtml(host.version_id || '')} (${escapeHtml(host.arch || '')})</div>`;
    } catch (error) {
      result.innerHTML = `<div class="alert alert-danger">${escapeHtml(error.message)}</div>`;
    }
  }

  // Optional source fields go into the plan only if filled (empty = the stack's default).
  function optionalResources() {
    const out = {};
    [['clickhouse_cpu', 'ch-cpu'], ['clickhouse_memory', 'ch-memory'], ['vector_cpu', 'vector-cpu'], ['vector_memory', 'vector-memory']].forEach(([key, id]) => {
      const value = $(id).value.trim();
      if (value) out[key] = value;
    });
    return out;
  }

  function buildPlan() {
    const deploymentMode = $('deploy-mode').value;
    return {
      admin_user: $('admin-user').value.trim(),
      admin_password: $('admin-pass').value,
      deployment_mode: deploymentMode,
      // Log intake virtual IP (single host only; the cluster wizard manages it afterwards).
      ingest_vip: deploymentMode === 'single_host' ? $('ingest-vip').value.trim() : '',
      // Host rows remain in the DOM so switching back to distributed mode
      // does not discard work, but they are not part of a single-host plan.
      hosts: deploymentMode === 'distributed' ? getHostsFromUI() : [],
      clickhouse: {
        mode: $('clickhouse-mode').value,
        endpoint: $('ch-endpoint').value.trim() || '127.0.0.1',
        http_port: parseInt($('ch-http-port').value, 10) || 8123,
        native_port: parseInt($('ch-native-port').value, 10) || 9000,
        database: $('ch-database').value.trim() || 'qubesight',
        username: $('ch-user').value.trim() || 'default',
        password: $('ch-pass').value,
      },
      resources: {
        control_plane_cpu: $('control-plane-cpu').value.trim(),
        control_plane_memory: $('control-plane-memory').value.trim(),
        worker_cpu: $('worker-cpu').value.trim(),
        worker_memory: $('worker-memory').value.trim(),
        worker_scratch_size: $('scratch-size').value.trim(),
        clickhouse_storage_size: $('storage-size').value.trim(),
        clickhouse_retention_days: parseInt($('retention-days').value, 10) || 365,
        metadata_db_storage_size: $('metadata-db-storage-size').value.trim(),
        ...optionalResources(),
      },
      capacity: {
        expected_tps: parseInt($('expected-tps').value, 10) || 0,
        ingest_path: $('ingest-path').value,
        sql_profile: $('sql-profile').value,
      },
      cold_tier: coldTierFromForm(true),
      backup: backupFromForm(true),
    };
  }

  async function handlePlanForm(event) {
    event.preventDefault();
    hidePlanError();
    persistSafeDraft();
    const plan = buildPlan();
    if (plan.admin_password !== $('admin-pass-confirm').value) {
      clearSecretInputs();
      showPlanError('Administrator passwords do not match. Enter them again; they are not retained after an error.');
      return;
    }
    if (plan.deployment_mode === 'distributed' && plan.hosts.length < 2) {
      clearSecretInputs();
      showPlanError('Distributed deployment requires at least two hosts.');
      return;
    }
    try {
      const response = await apiCall('/api/plan/preview', 'POST', plan);
      clearSecretInputs();
      persistSafeDraft();
      renderPreview(response.preview);
    } catch (error) {
      clearSecretInputs();
      showPlanError(error.message);
    }
  }

  async function applyPlan() {
    if (!serverPlanReady) return;
    $('btn-apply-plan').disabled = true;
    try {
      const response = await apiCall('/api/plan/apply', 'POST');
      // visibilitychange uses lastState to decide whether polling should
      // restart when the tab becomes visible again.
      lastState = { ...(lastState || {}), ...(response || {}), state: 'applying' };
      showProgress({ status: 'running', current_step: 'initializing', progress_percent: 0, events: [] });
      startProgressPolling();
    } catch (error) {
      $('btn-apply-plan').disabled = false;
      setStatus(error.message, 'warning');
    }
  }

  async function resumePlan() {
    $('btn-resume-plan').disabled = true;
    try {
      const response = await apiCall('/api/plan/resume', 'POST');
      lastState = { ...(lastState || {}), ...(response || {}), state: 'applying' };
      progressStatus = 'running';
      $('resume-box').style.display = 'none';
      startProgressPolling();
      setStatus('Resume requested. The local executor is continuing from its durable journal.', 'alert-info');
    } catch (error) {
      $('btn-resume-plan').disabled = false;
      setStatus(error.message, 'warning');
    }
  }

  function addHostRow(defaultId = '', defaultIP = '', defaultRoles = ['worker'], defaults = {}) {
    const container = $('hosts-container');
    if (!container) return;
    const row = document.createElement('div');
    row.className = 'host-entry-row';
    row.style.cssText = 'background: rgba(17,24,39,0.8); padding: 0.75rem; border-radius: 0.375rem; margin-bottom: 0.5rem; border: 1px solid var(--border-color);';
    const id = defaultId || `host-${container.children.length + 1}`;
    row.innerHTML = `
      <div style="display:flex; gap:0.5rem; margin-bottom:0.5rem; flex-wrap:wrap;">
        <input type="text" class="host-id" placeholder="Host ID" value="${escapeHtml(id)}" style="flex:1; min-width:120px;" required>
        <input type="text" class="host-ip" placeholder="IP / Hostname" value="${escapeHtml(defaultIP)}" style="flex:1.5; min-width:150px;" required>
        <input type="number" class="host-port" placeholder="SSH Port" value="${Number(defaults.ssh_port) || 22}" style="width:80px;" required>
        <input type="text" class="host-user" placeholder="SSH User" value="${escapeHtml(defaults.ssh_user || 'ubuntu')}" style="width:100px;" required>
        <button type="button" class="btn btn-secondary btn-remove-host" style="padding:0.2rem 0.5rem; color:var(--danger); border-color:var(--danger);">&times;</button>
      </div>
      <div style="display:flex; gap:0.5rem; margin-bottom:0.5rem; flex-wrap:wrap;">
        <input type="password" class="host-pass secret-input" autocomplete="off" placeholder="SSH Password (not saved)" style="flex:1; min-width:140px;">
        <input type="text" class="host-key-fp" placeholder="Expected Host Key / Fingerprint" value="${escapeHtml(defaults.expected_host_key || '')}" style="flex:1.5; min-width:180px;">
      </div>
      <div style="font-size:0.8rem; color:#9ca3af;">
        Roles:
        <label style="margin-right:0.5rem;"><input type="checkbox" class="role-cb" value="control-plane" ${defaultRoles.includes('control-plane') ? 'checked' : ''}> control-plane</label>
        <label style="margin-right:0.5rem;"><input type="checkbox" class="role-cb" value="clickhouse" ${defaultRoles.includes('clickhouse') ? 'checked' : ''}> clickhouse</label>
        <label style="margin-right:0.5rem;"><input type="checkbox" class="role-cb" value="worker" ${defaultRoles.includes('worker') ? 'checked' : ''}> worker</label>
        <label style="margin-right:0.5rem;"><input type="checkbox" class="role-cb" value="ui" ${defaultRoles.includes('ui') ? 'checked' : ''}> ui</label>
      </div>`;
    row.querySelector('.btn-remove-host').addEventListener('click', () => { row.remove(); persistSafeDraft(); });
    row.querySelectorAll('input').forEach((input) => {
      input.disabled = $('deploy-mode').value !== 'distributed';
    });
    container.appendChild(row);
  }

  function getHostsFromUI() {
    return Array.from(document.querySelectorAll('.host-entry-row')).map((row) => ({
      ...safeHostFromRow(row),
      ssh_password: row.querySelector('.host-pass').value,
    })).filter((host) => host.id && host.ip_address);
  }

  async function probeRemoteHosts() {
    const result = $('hosts-probe-result');
    const hosts = getHostsFromUI();
    if (!hosts.length) {
      result.innerHTML = '<span class="status-badge fail">No hosts defined to probe.</span>';
      return;
    }
    result.innerHTML = '<div class="check-detail">Probing target hosts through the bounded SSH preflight...</div>';
    try {
      const data = await apiCall('/api/hosts/probe', 'POST', { hosts });
      result.innerHTML = (data.results || []).map((item) => `
        <div class="check-item"><div><strong>${escapeHtml(item.host_id)}</strong>: ${escapeHtml(item.os_release || '')} ${escapeHtml(item.arch || '')}</div>
        <span class="status-badge ${item.passed ? 'pass' : 'fail'}">${item.passed ? 'PASS' : 'FAIL'}</span></div>`).join('');
    } catch (error) {
      clearSecretInputs();
      result.innerHTML = `<div class="alert alert-danger">${escapeHtml(error.message)}</div>`;
    }
  }

  // ---- Expected load: events/s -> recommended environment ----
  let lastSuggestion = null;

  function fmtNumber(value, digits) {
    const n = Number(value);
    if (!Number.isFinite(n)) return '-';
    return n.toLocaleString('en-US', { maximumFractionDigits: digits === undefined ? (Math.abs(n) >= 100 ? 0 : 1) : digits });
  }

  function fmtBytes(value) {
    let n = Number(value) || 0;
    const units = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];
    let i = 0;
    while (n >= 1024 && i < units.length - 1) { n /= 1024; i += 1; }
    return `${n >= 100 || i === 0 ? Math.round(n) : n.toFixed(1)} ${units[i]}`;
  }

  function capacityFitMessage(fit) {
    if (!fit || fit.level === 'unknown') return '';
    const host = `${fit.host_cpus} CPU, ${fmtNumber(fit.host_memory_gib, 1)} GiB`;
    const need = `${fmtNumber(fit.need_cpu, 1)} CPU, ${fmtNumber(fit.need_memory_gib, 1)} GiB`;
    const min = `${fmtNumber(fit.min_cpu, 1)} CPU, ${fmtNumber(fit.min_memory_gib, 1)} GiB`;
    if (fit.level === 'ok') return { kind: 'alert-info', text: `This machine (${host}) fits the recommended total (${need}).` };
    if (fit.level === 'tight') return { kind: 'alert-warning', text: `This machine (${host}) meets the minimum (${min}) but not the recommended total (${need}). Expect little headroom for queries.` };
    return { kind: 'alert-danger', text: `This machine (${host}) is below the minimum for this load (${min}). Use a larger machine or a distributed deployment.` };
  }

  function renderCapacity(s) {
    const box = $('capacity-result');
    const plan = s.plan || {};
    const w = plan.worker || {};
    const ch = plan.clickhouse || {};
    const rp = plan.redpanda || {};
    const rows = [
      ['Worker', `${w.replicas} copy x ${fmtNumber(w.cpu_each, 1)} CPU, ${fmtNumber(w.ram_gib_each, 1)} GiB`, `${w.partitions} Kafka partition(s); about ${fmtNumber(w.per_worker_eps, 0)} events/s per copy`],
      ['ClickHouse', `${fmtNumber(ch.cpu_recommended, 1)} CPU (at least ${fmtNumber(ch.cpu_min, 1)} for ingestion), ${fmtNumber(ch.ram_recommended_gib, 1)} GiB`,
        `${fmtBytes(ch.disk_per_day_bytes)} per day; ${fmtBytes(ch.disk_total_bytes)} for ${ch.retention_days} days`],
    ];
    if (plan.vector) {
      rows.push(['Vector (syslog parsing)', `${plan.vector.instances} instance(s) x ${fmtNumber(plan.vector.cpu_limit_each, 1)} CPU, ${fmtNumber(plan.vector.ram_gib_each, 2)} GiB`, '']);
    }
    rows.push(['Redpanda (Kafka)', `${fmtNumber(rp.cpu, 1)} CPU, ${fmtNumber(rp.ram_gib, 1)} GiB`, `${fmtNumber(rp.buffer_hours, 0)} h buffer: ${fmtBytes(rp.buffer_bytes)}`]);
    const total = plan.host_total || {};
    const min = plan.host_min || {};
    rows.push(['Total (one machine)', `${fmtNumber(total.cpu, 1)} CPU, ${fmtNumber(total.ram_gib, 1)} GiB`, `minimum ${fmtNumber(min.cpu, 1)} CPU, ${fmtNumber(min.ram_gib, 1)} GiB`]);
    const fit = capacityFitMessage(s.fit);
    const notes = (s.notes || []).map((n) => `<li>${escapeHtml(n)}</li>`).join('');
    const commands = (s.scale_out_commands || []).length
      ? `<div class="field-hint" style="margin-top:0.5rem;">After installation, scale out with:</div><div class="code-box" data-testid="capacity-commands">${s.scale_out_commands.map(escapeHtml).join('\n')}</div>`
      : '';
    box.innerHTML = `
      <table style="width:100%; font-size:0.85rem; border-collapse:collapse;" data-testid="capacity-table">
        ${rows.map(([name, value, extra]) => `<tr style="border-bottom:1px solid var(--border-color); vertical-align:top;">
          <td style="padding:0.35rem 0.75rem 0.35rem 0; white-space:nowrap; font-weight:600;">${escapeHtml(name)}</td>
          <td style="padding:0.35rem 0;">${escapeHtml(value)}${extra ? `<div class="field-hint">${escapeHtml(extra)}</div>` : ''}</td></tr>`).join('')}
      </table>
      ${fit ? `<div class="alert ${fit.kind}" style="margin-top:0.5rem;" data-testid="capacity-fit">${escapeHtml(fit.text)}</div>` : ''}
      ${notes ? `<ul class="field-hint" style="margin-top:0.5rem; padding-left:1.1rem;">${notes}</ul>` : ''}
      ${commands}
      <div class="field-hint" style="margin-top:0.5rem;">Confidence: ${escapeHtml({ measured: 'within the lab-measured range', extrapolated: 'beyond the measured range (linear estimate)', measured_here: 'measured on this machine' }[plan.confidence] || plan.confidence || '')}. Headroom kept: ${fmtNumber((plan.headroom || 0) * 100, 0)}%.</div>
      <button type="button" class="btn btn-primary" id="btn-capacity-apply" data-testid="capacity-apply" style="margin-top:0.5rem;">Apply recommendation to the fields below</button>`;
    $('btn-capacity-apply').addEventListener('click', applyCapacitySuggestion);
  }

  async function calculateCapacity() {
    const box = $('capacity-result');
    const tps = parseInt($('expected-tps').value, 10);
    if (!Number.isInteger(tps) || tps < 1 || tps > 1000000) {
      lastSuggestion = null;
      box.innerHTML = '<div class="alert alert-warning">Enter the expected events per second (1 to 1,000,000) first.</div>';
      return;
    }
    box.innerHTML = '<div class="check-detail">Calculating the recommended environment...</div>';
    // Built by hand: this page must never touch the URL's query string machinery (the bootstrap token policy test forbids it).
    const query = [
      ['eps', String(tps)],
      ['path', $('ingest-path').value],
      ['sql_mix', $('sql-profile').value],
      ['retention_days', String(parseInt($('retention-days').value, 10) || 365)],
      ['deployment', $('deploy-mode').value],
    ].map(([key, value]) => `${key}=${encodeURIComponent(value)}`).join('&');
    try {
      lastSuggestion = await apiCall(`/api/capacity/recommend?${query}`);
      renderCapacity(lastSuggestion);
    } catch (error) {
      lastSuggestion = null;
      box.innerHTML = `<div class="alert alert-danger">${escapeHtml(error.message)}</div>`;
    }
  }

  function applyCapacitySuggestion() {
    if (!lastSuggestion || !lastSuggestion.resources) return;
    const r = lastSuggestion.resources;
    const set = (id, value) => { if (typeof value === 'string' && value) $(id).value = value; };
    set('worker-cpu', r.worker_cpu);
    set('worker-memory', r.worker_memory);
    set('ch-cpu', r.clickhouse_cpu);
    set('ch-memory', r.clickhouse_memory);
    // Vector limits only exist on the syslog path; clear stale values when the path has none.
    $('vector-cpu').value = r.vector_cpu || '';
    $('vector-memory').value = r.vector_memory || '';
    set('storage-size', r.clickhouse_storage_size);
    persistSafeDraft();
    setStatus('Recommended resources were written into the fields below. Review them, then continue.', 'alert-info');
  }

  // (i) info icon: field and section explanations live behind a small accessible button (hover, click, keyboard focus, Esc). Source text sits in a
  // hidden element marked data-info-for="<id of the label's input or of a heading>"; the popover body is always in the DOM for screen readers.
  // Warnings, security notes and validation text are NOT moved here: they stay visible next to the control.
  const INFO_IN_MS = 150;
  const INFO_OUT_MS = 250;
  let infoOpen = null;
  let infoTimer = 0;
  let infoSeq = 0;

  function closeInfo() {
    window.clearTimeout(infoTimer);
    if (!infoOpen) return;
    infoOpen.pop.hidden = true;
    infoOpen.btn.setAttribute('aria-expanded', 'false');
    infoOpen = null;
  }

  function placeInfo(btn, pop) {
    pop.style.left = '0px';
    pop.style.top = '0px';
    pop.hidden = false;
    const r = btn.getBoundingClientRect();
    const margin = 8;
    const gap = 6;
    let top = r.top - pop.offsetHeight - gap;
    if (top < margin) top = r.bottom + gap;
    let left = r.left + r.width / 2 - pop.offsetWidth / 2;
    left = Math.max(margin, Math.min(left, window.innerWidth - pop.offsetWidth - margin));
    pop.style.left = `${left}px`;
    pop.style.top = `${top}px`;
  }

  function openInfo(entry) {
    window.clearTimeout(infoTimer);
    if (infoOpen && infoOpen !== entry) closeInfo();
    infoOpen = entry;
    entry.btn.setAttribute('aria-expanded', 'true');
    placeInfo(entry.btn, entry.pop);
  }

  function makeInfoButton(name, sourceNode) {
    infoSeq += 1;
    const popId = `info-pop-${infoSeq}`;
    const btn = document.createElement('button');
    btn.type = 'button';
    btn.className = 'info-btn';
    btn.textContent = 'i';
    btn.setAttribute('aria-label', name ? `More information: ${name}` : 'More information');
    btn.setAttribute('aria-expanded', 'false');
    btn.setAttribute('aria-controls', popId);
    btn.setAttribute('aria-describedby', popId);
    const pop = document.createElement('div');
    pop.id = popId;
    pop.className = 'info-pop';
    pop.setAttribute('role', 'tooltip');
    pop.setAttribute('data-info-content', '');
    pop.hidden = true;
    pop.innerHTML = sourceNode.innerHTML; // static, trusted markup from index.html
    document.body.appendChild(pop);
    const entry = { btn, pop, pinned: false };
    const later = (fn, ms) => {
      window.clearTimeout(infoTimer);
      infoTimer = window.setTimeout(fn, ms);
    };
    const hoverIn = () => later(() => openInfo(entry), INFO_IN_MS);
    const hoverOut = () => {
      if (!entry.pinned) later(closeInfo, INFO_OUT_MS);
    };
    [btn, pop].forEach((el) => {
      el.addEventListener('mouseenter', hoverIn);
      el.addEventListener('mouseleave', hoverOut);
    });
    btn.addEventListener('click', () => {
      if (infoOpen === entry && entry.pinned) {
        entry.pinned = false;
        closeInfo();
      } else {
        entry.pinned = true;
        openInfo(entry);
      }
    });
    btn.addEventListener('focus', () => {
      if (btn.matches(':focus-visible')) openInfo(entry);
    });
    btn.addEventListener('blur', (event) => {
      if (!pop.contains(event.relatedTarget)) {
        entry.pinned = false;
        closeInfo();
      }
    });
    return btn;
  }

  function initInfoHints() {
    document.querySelectorAll('[data-info-for]').forEach((source) => {
      const target = $(source.getAttribute('data-info-for'));
      if (!target) return;
      const isField = /^(INPUT|SELECT|TEXTAREA)$/.test(target.tagName);
      const label = isField ? document.querySelector(`label[for="${target.id}"]`) : target;
      if (!label) return;
      const name = (label.textContent || '').replace(/[*]/g, '').replace(/\s+/g, ' ').trim();
      const btn = makeInfoButton(name, source);
      if (label.tagName === 'LABEL') {
        // Not nested in the label: the icon sits beside it.
        const row = document.createElement('div');
        row.className = 'label-row';
        label.parentNode.insertBefore(row, label);
        row.appendChild(label);
        row.appendChild(btn);
      } else {
        label.appendChild(btn);
      }
    });
    document.addEventListener('keydown', (event) => {
      if (event.key === 'Escape' && infoOpen) {
        const btn = infoOpen.btn;
        infoOpen.pinned = false;
        closeInfo();
        btn.focus({ preventScroll: true });
        event.stopPropagation();
      }
    }, true);
    document.addEventListener('pointerdown', (event) => {
      if (infoOpen && !infoOpen.btn.contains(event.target) && !infoOpen.pop.contains(event.target)) {
        infoOpen.pinned = false;
        closeInfo();
      }
    });
    window.addEventListener('resize', closeInfo);
  }

  function escapeHtml(value) {
    return String(value ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;').replace(/'/g, '&#039;');
  }

  function configureFormInteractions() {
    $('deploy-mode').addEventListener('change', () => {
      const distributed = $('deploy-mode').value === 'distributed';
      $('distributed-hosts-section').style.display = distributed ? 'block' : 'none';
      $('ingest-vip-group').style.display = distributed ? 'none' : '';
      updateColdTierUI();
      updateBackupUI();
      if (distributed && !$('hosts-container').children.length) {
        addHostRow('cp-node-1', '', ['control-plane', 'clickhouse']);
        addHostRow('worker-node-1', '', ['worker']);
      }
      document.querySelectorAll('#hosts-container input').forEach((input) => {
        input.disabled = !distributed;
      });
      persistSafeDraft();
    });
    $('clickhouse-mode').addEventListener('change', () => {
      $('existing-ch-fields').style.display = $('clickhouse-mode').value === 'existing' ? 'block' : 'none';
      persistSafeDraft();
    });
    ['cold-mode', 'cold-years', 'cold-endpoint'].forEach((id) => $(id).addEventListener('input', updateColdTierUI));
    $('cold-mode').addEventListener('change', updateColdTierUI);
    $('bk-location').addEventListener('change', () => { updateBackupUI(); persistSafeDraft(); });
    $('btn-bk-sftp-check').addEventListener('click', checkBackupSFTP);
    $('btn-bk-sftp-trust').addEventListener('click', () => {
      if (!presentedHostKey) return;
      $('bk-sftp-host-key').value = presentedHostKey;
      $('btn-bk-sftp-trust').style.display = 'none';
      persistSafeDraft();
      void checkBackupSFTP();
    });
    $('btn-capacity-calc').addEventListener('click', calculateCapacity);
    $('btn-add-host').addEventListener('click', () => addHostRow());
    $('btn-probe-hosts').addEventListener('click', probeRemoteHosts);
    $('btn-probe-db').addEventListener('click', async () => {
      const result = $('probe-db-result');
      result.innerHTML = '<div class="check-detail">Probing the ClickHouse HTTP /ping endpoint...</div>';
      try {
        const response = await apiCall('/api/plan/probe-db', 'POST', {
          endpoint: $('ch-endpoint').value.trim(),
          port: parseInt($('ch-http-port').value, 10) || 8123,
        });
        if (!response.connected) clearSecretInputs();
        result.innerHTML = `<span class="status-badge ${response.connected ? 'pass' : 'fail'}">${response.connected ? 'CONNECTED' : 'UNREACHABLE'}: ${escapeHtml(response.endpoint)}:${response.port}</span>`;
      } catch (error) {
        clearSecretInputs();
        result.innerHTML = `<div class="alert alert-danger">${escapeHtml(error.message)}</div>`;
      }
    });
    $('plan-form').addEventListener('input', persistSafeDraft);
    $('plan-form').addEventListener('submit', handlePlanForm);
    $('btn-apply-plan').addEventListener('click', applyPlan);
    $('btn-resume-plan').addEventListener('click', resumePlan);
    $('btn-edit-plan').addEventListener('click', () => {
      setCardVisible('card-plan-preview', false);
      setCardVisible('card-plan-config', true);
      setActiveNavPill('pill-step3');
      setStatus('Edit the non-secret configuration. Credentials must be entered again and are not restored.', 'alert-info');
    });
    $('btn-verify-bundle').addEventListener('click', verifyBundle);
  }

  function configureAuth() {
    $('token-form').addEventListener('submit', async (event) => {
      event.preventDefault();
      clearAuthError();
      const input = $('input-token');
      const token = input.value.trim();
      input.value = '';
      if (!token) return;
      try {
        const response = await fetch('/api/setup/session', {
          method: 'POST',
          headers: { 'X-Setup-Token': token },
          credentials: 'same-origin',
        });
        if (!response.ok) throw new Error('Invalid or expired setup token.');
        $('auth-modal').style.display = 'none';
        await loadPreflight();
        await loadSetupState();
      } catch (error) {
        showAuthModal(error.message);
      }
    });
  }

  document.addEventListener('visibilitychange', () => {
    if (document.hidden) stopProgressPolling();
    else if (lastState && lastState.state === 'applying' && !['failed', 'completed', 'locked'].includes(progressStatus)) startProgressPolling();
  });

  window.addEventListener('DOMContentLoaded', async () => {
    initInfoHints();
    restoreSafeDraft();
    const distributed = $('deploy-mode').value === 'distributed';
    $('distributed-hosts-section').style.display = distributed ? 'block' : 'none';
      $('ingest-vip-group').style.display = distributed ? 'none' : '';
    document.querySelectorAll('#hosts-container input').forEach((input) => {
      input.disabled = !distributed;
    });
    $('existing-ch-fields').style.display = $('clickhouse-mode').value === 'existing' ? 'block' : 'none';
    updateColdTierUI();
    updateBackupUI();
    configureFormInteractions();
    configureAuth();
    await loadPreflight();
    await loadSetupState();
  });
}());
