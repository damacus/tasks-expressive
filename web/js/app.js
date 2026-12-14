import * as api from './api.js';
import {
  state,
  registerUIHooks,
  saveCachedPrefs,
  hydrateWorkspace,
  clearPendingTimers,
  resetGoogleSyncState
} from './state.js';
import {
  applyTheme,
  initRenderDelegation,
  swapEntityIdInDOM,
  renderAll,
  renderTasksStage,
  renderInspector,
  renderGoogleSyncUI,
  closeInspector,
  closeFocusMode,
  closeCreateListModal,
  renderUserMenu,
  showSnackbar,
  hideSnackbar
} from './render.js';
import { initEvents } from './events.js';
import {
  readAndClearGoogleSyncParams,
  initGoogleSync,
  stopGoogleSyncPolling
} from './google-sync.js';

const AUTH_ERROR_MESSAGES = {
  access_denied: 'Sign-in was canceled. Please try again when ready.',
  state_mismatch: 'Your sign-in session expired or did not match. Please try again.',
  invalid_callback: 'The authentication response was invalid. Please try again.',
  invalid_request: 'Invalid authentication request. Please try again.',
  provider_error: 'Your identity provider could not complete sign-in. Please try again.',
  session_expired: 'Your session has expired. Please sign in again.',
  server_error: 'Something went wrong while signing in. Please try again.'
};

function hideBootOverlay() {
  const el = document.getElementById('boot-overlay');
  if (el) el.classList.add('hidden');
}

function showAppShell() {
  hideBootOverlay();
  const auth = document.getElementById('auth-overlay');
  const shell = document.getElementById('app-shell');
  auth.classList.add('hidden');
  auth.classList.remove('flex');
  shell.classList.remove('hidden');
  shell.classList.add('flex');
}

function showAuthScreen(errorCode = null, customMessage = null) {
  hideBootOverlay();
  const auth = document.getElementById('auth-overlay');
  const shell = document.getElementById('app-shell');
  const banner = document.getElementById('auth-error-banner');
  const textEl = document.getElementById('auth-error-text');

  shell.classList.add('hidden');
  shell.classList.remove('flex');
  auth.classList.remove('hidden');
  auth.classList.add('flex');

  const msg = customMessage || (errorCode ? (AUTH_ERROR_MESSAGES[errorCode] || AUTH_ERROR_MESSAGES.server_error) : '');
  if (msg) {
    textEl.textContent = msg;
    banner.classList.remove('hidden');
  } else {
    banner.classList.add('hidden');
    textEl.textContent = '';
  }
}

function readAndClearAuthErrorParam() {
  const url = new URL(window.location.href);
  const code = url.searchParams.get('auth_error');
  if (code) {
    url.searchParams.delete('auth_error');
    const clean = url.pathname + (url.search ? url.search : '') + url.hash;
    window.history.replaceState({}, '', clean);
  }
  return code;
}

function handleMidSessionUnauthorized() {
  if (state.sessionExpired) return;
  state.sessionExpired = true;
  state.authenticated = false;
  stopGoogleSyncPolling();
  resetGoogleSyncState();
  renderGoogleSyncUI();
  clearPendingTimers();
  if (state.uiState.focusOpen) closeFocusMode();
  closeCreateListModal();
  closeInspector();
  showSnackbar('Session expired — please sign in again', false);
  showAuthScreen('session_expired');
}

function handleSignedOut() {
  state.authenticated = false;
  state.sessionExpired = false;
  state.user = null;
  state.data.lists = [];
  state.data.tasks = [];
  stopGoogleSyncPolling();
  resetGoogleSyncState();
  renderGoogleSyncUI();
  if (state.uiState.focusOpen) closeFocusMode();
  closeCreateListModal();
  closeInspector();
  hideSnackbar();
  showAuthScreen();
}

async function bootstrap() {
  registerUIHooks({
    renderAll,
    renderTasksStage,
    renderInspector,
    renderGoogleSyncUI,
    onEntityIdResolved: swapEntityIdInDOM,
    closeInspector,
    showSnackbar,
    hideSnackbar,
    applyTheme
  });

  api.setUnauthorizedHandler(handleMidSessionUnauthorized);

  applyTheme();
  initRenderDelegation();
  initEvents({ onSignedOut: handleSignedOut });

  const authErrorCode = readAndClearAuthErrorParam();
  const googleSyncParams = readAndClearGoogleSyncParams();

  try {
    const me = await api.getMe();
    state.authenticated = true;
    state.sessionExpired = false;
    state.user = me.user || null;

    if (me.preferences) {
      state.prefs = {
        theme: ['frost', 'sage', 'terracotta', 'iris'].includes(me.preferences.theme)
          ? me.preferences.theme
          : state.prefs.theme,
        mode: ['light', 'dark'].includes(me.preferences.mode)
          ? me.preferences.mode
          : state.prefs.mode,
        ambient: typeof me.preferences.ambient === 'boolean'
          ? me.preferences.ambient
          : state.prefs.ambient
      };
      saveCachedPrefs(state.prefs);
      applyTheme();
    }

    renderUserMenu();
    renderGoogleSyncUI();

    const workspace = await api.getWorkspace();
    hydrateWorkspace(workspace);
    showAppShell();
    renderAll();

    // Non-blocking, fail-soft Google Tasks sync bootstrap
    initGoogleSync(googleSyncParams);
  } catch (err) {
    if (err && err.status === 401) {
      showAuthScreen(authErrorCode);
      return;
    }
    showAuthScreen(
      authErrorCode,
      'Could not connect to the server. Please refresh or sign in again.'
    );
  }
}

bootstrap();
