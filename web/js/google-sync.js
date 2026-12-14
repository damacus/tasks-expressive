import * as api from './api.js';
import { state, reconcileWorkspaceSilent } from './state.js';
import { renderGoogleSyncUI, showSnackbar } from './render.js';

const NORMAL_POLL_MS = 20000;
const FAST_POLL_MS = 3000;
const MAX_FAST_POLLS = 20;

const GOOGLE_SYNC_ERROR_MESSAGES = {
  access_denied: 'Google Tasks connection was canceled.',
  oauth_error: 'Google authorization did not complete. Please try connecting again.',
  user_mismatch: 'Your signed-in session changed during Google connection. Please try again.',
  invalid_callback: 'The Google authorization callback was invalid. Please try again.',
  state_mismatch: 'Google sign-in session expired. Please try connecting again.',
  invalid_state: 'Google sign-in session expired. Please try connecting again.',
  invalid_request: 'Invalid Google authorization response. Please try again.',
  token_exchange_failed: 'Could not complete Google sign-in. Please try again.',
  disabled: 'Google Tasks sync is not enabled on this server.',
  unauthorized: 'Please sign in before connecting Google Tasks.',
  server_error: 'Could not connect Google Tasks right now. Please try again.'
};

let pollTimer = null;
let statusFetchInFlight = false;
let workspaceRefreshInFlight = false;
let fastPollsRemaining = 0;

export function readAndClearGoogleSyncParams() {
  const url = new URL(window.location.href);
  const syncParam = url.searchParams.get('google_sync');
  const errorParam = url.searchParams.get('google_sync_error');

  if (syncParam !== null || errorParam !== null) {
    url.searchParams.delete('google_sync');
    url.searchParams.delete('google_sync_error');
    const clean = url.pathname + (url.search ? url.search : '') + url.hash;
    window.history.replaceState({}, '', clean);
  }

  return {
    justConnected: syncParam === 'connected',
    errorCode: errorParam || null
  };
}

export function formatRelativeSyncTime(isoString) {
  if (!isoString) return 'Not synced yet';
  const ts = Date.parse(isoString);
  if (Number.isNaN(ts)) return 'Synced recently';

  const diffSec = Math.max(0, Math.floor((Date.now() - ts) / 1000));
  if (diffSec < 45) return 'Synced just now';
  if (diffSec < 90) return 'Synced 1m ago';
  const diffMin = Math.floor(diffSec / 60);
  if (diffMin < 60) return `Synced ${diffMin}m ago`;
  const diffHr = Math.floor(diffMin / 60);
  if (diffHr < 24) return `Synced ${diffHr}h ago`;

  try {
    const formatted = new Date(ts).toLocaleDateString(undefined, {
      month: 'short',
      day: 'numeric'
    });
    return `Synced ${formatted}`;
  } catch (_) {
    return 'Synced recently';
  }
}

export function stopGoogleSyncPolling() {
  if (pollTimer !== null) {
    clearTimeout(pollTimer);
    pollTimer = null;
  }
  fastPollsRemaining = 0;
}

function scheduleNextPoll() {
  if (pollTimer !== null) {
    clearTimeout(pollTimer);
    pollTimer = null;
  }

  const gs = state.googleSync;
  if (
    !state.authenticated ||
    state.sessionExpired ||
    !gs.enabled ||
    !gs.connected ||
    gs.status === 'error' ||
    document.visibilityState !== 'visible'
  ) {
    return;
  }

  const useFast = (gs.status === 'syncing' || fastPollsRemaining > 0) && fastPollsRemaining > 0;
  const delay = useFast ? FAST_POLL_MS : NORMAL_POLL_MS;

  pollTimer = setTimeout(() => {
    pollTimer = null;
    if (fastPollsRemaining > 0) fastPollsRemaining--;
    refreshGoogleSyncStatus({ isBoot: false });
  }, delay);
}

async function silentRefreshWorkspace() {
  if (workspaceRefreshInFlight || !state.authenticated || state.sessionExpired) return;
  workspaceRefreshInFlight = true;
  try {
    const workspace = await api.getWorkspace();
    if (!state.authenticated || state.sessionExpired) return;
    reconcileWorkspaceSilent(workspace);
  } catch (err) {
    if (err && err.status === 401) {
      stopGoogleSyncPolling();
    }
    // Fail-soft on transient network errors during background refresh
  } finally {
    workspaceRefreshInFlight = false;
  }
}

export async function refreshGoogleSyncStatus({ isBoot = false, forceWorkspaceOnReady = false } = {}) {
  if (statusFetchInFlight || !state.authenticated || state.sessionExpired) return;
  statusFetchInFlight = true;

  try {
    const payload = await api.getGoogleSyncStatus();
    if (!state.authenticated || state.sessionExpired) return;

    const gs = state.googleSync;
    const prevLastSeen = gs.lastSeenSyncedAt;
    const prevStatus = gs.status;

    gs.loaded = true;
    gs.enabled = Boolean(payload && payload.enabled);
    gs.connected = Boolean(payload && payload.connected);
    gs.status = (payload && payload.status) || (gs.connected ? 'connected' : 'disconnected');
    gs.email = (payload && payload.email) || '';
    gs.lastSyncedAt = (payload && payload.lastSyncedAt) || null;
    gs.lastError = (payload && payload.lastError) || '';
    gs.actionInFlight = false;

    if (gs.status === 'syncing' && fastPollsRemaining === 0) {
      fastPollsRemaining = MAX_FAST_POLLS;
    } else if (gs.status !== 'syncing' && (prevStatus === 'syncing' || Boolean(gs.lastSyncedAt))) {
      fastPollsRemaining = 0;
    }

    renderGoogleSyncUI();

    const syncedAtAdvanced = Boolean(gs.lastSyncedAt && gs.lastSyncedAt !== prevLastSeen);

    if (isBoot && !forceWorkspaceOnReady) {
      // On normal boot we already fetched /api/workspace; record baseline timestamp.
      gs.lastSeenSyncedAt = gs.lastSyncedAt;
    } else if (gs.connected && syncedAtAdvanced) {
      gs.lastSeenSyncedAt = gs.lastSyncedAt;
      silentRefreshWorkspace();
    } else if (forceWorkspaceOnReady && gs.connected && gs.lastSyncedAt) {
      gs.lastSeenSyncedAt = gs.lastSyncedAt;
      silentRefreshWorkspace();
    }

    scheduleNextPoll();
  } catch (err) {
    if (err && err.status === 401) {
      stopGoogleSyncPolling();
      return;
    }
    // Fail-soft: never disrupt the main workspace if Google status endpoint is unavailable
    if (isBoot) {
      state.googleSync.loaded = true;
      state.googleSync.enabled = false;
      renderGoogleSyncUI();
    } else {
      scheduleNextPoll();
    }
  } finally {
    statusFetchInFlight = false;
  }
}

export function initGoogleSync({ justConnected = false, errorCode = null } = {}) {
  stopGoogleSyncPolling();

  if (justConnected) {
    showSnackbar('Google Tasks connected — syncing in background', false);
    fastPollsRemaining = MAX_FAST_POLLS;
  } else if (errorCode) {
    const msg = GOOGLE_SYNC_ERROR_MESSAGES[errorCode] || GOOGLE_SYNC_ERROR_MESSAGES.server_error;
    showSnackbar(msg, false);
  }

  // Non-blocking background status check
  refreshGoogleSyncStatus({
    isBoot: true,
    forceWorkspaceOnReady: justConnected
  });
}

export function startGoogleConnect() {
  window.location.href = '/api/integrations/google/connect';
}

export async function triggerManualGoogleSync() {
  const gs = state.googleSync;
  if (!gs.enabled || !gs.connected || gs.actionInFlight || gs.status === 'syncing') return;

  const prevStatus = gs.status;
  gs.actionInFlight = true;
  gs.status = 'syncing';
  gs.lastError = '';
  renderGoogleSyncUI();

  try {
    await api.triggerGoogleSync();
    gs.actionInFlight = false;
    fastPollsRemaining = MAX_FAST_POLLS;
    renderGoogleSyncUI();
    scheduleNextPoll();
  } catch (err) {
    gs.actionInFlight = false;
    if (err && err.status === 401) {
      stopGoogleSyncPolling();
      return;
    }
    gs.status = prevStatus;
    renderGoogleSyncUI();
    showSnackbar('Could not start Google Tasks sync', false);
    refreshGoogleSyncStatus({ isBoot: false });
  }
}

export async function disconnectGoogleTasks() {
  const gs = state.googleSync;
  if (!gs.enabled || gs.actionInFlight) return;

  gs.actionInFlight = true;
  renderGoogleSyncUI();

  try {
    await api.disconnectGoogleSync();
    stopGoogleSyncPolling();
    gs.actionInFlight = false;
    gs.connected = false;
    gs.status = 'disconnected';
    gs.email = '';
    gs.lastSyncedAt = null;
    gs.lastError = '';
    gs.lastSeenSyncedAt = null;
    renderGoogleSyncUI();
    showSnackbar('Google Tasks disconnected', false);
  } catch (err) {
    gs.actionInFlight = false;
    if (err && err.status === 401) {
      stopGoogleSyncPolling();
      return;
    }
    renderGoogleSyncUI();
    showSnackbar('Could not disconnect Google Tasks', false);
  }
}

export function handleGoogleSyncVisibilityChange() {
  if (document.visibilityState !== 'visible') {
    stopGoogleSyncPolling();
    return;
  }

  const gs = state.googleSync;
  if (state.authenticated && !state.sessionExpired && gs.enabled && gs.connected) {
    refreshGoogleSyncStatus({ isBoot: false });
  }
}
