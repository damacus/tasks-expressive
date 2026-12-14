import * as api from './api.js';
import {
  state,
  formatDateISO,
  getTodayISO,
  getTomorrowISO,
  updatePrefs,
  addList,
  addTask,
  toggleTaskComplete,
  toggleTaskStar,
  updateTaskDueDate,
  moveTaskToList,
  editTaskTextLive,
  handleTitleBlur,
  flushTextPatch,
  flushAllTextPatches,
  clearPendingTimers,
  deleteTask,
  clearCompletedInCurrentView,
  undoLastDeletion,
  addSubtask
} from './state.js';
import {
  renderAll,
  renderTasksStage,
  renderQuickAddControls,
  renderGoogleSyncUI,
  triggerCheckboxPop,
  closeInspector,
  openMobileDrawer,
  closeMobileDrawer,
  closeFabMenu,
  closeUserMenu,
  openCreateListModal,
  closeCreateListModal,
  openFocusMode,
  closeFocusMode,
  renderFocusOverlay,
  getNextActiveTask,
  startFocusTimer,
  pauseFocusTimer,
  resetFocusTimer
} from './render.js';
import {
  startGoogleConnect,
  triggerManualGoogleSync,
  disconnectGoogleTasks,
  refreshGoogleSyncStatus,
  stopGoogleSyncPolling,
  handleGoogleSyncVisibilityChange
} from './google-sync.js';

export function initEvents({ onSignedOut }) {
  // 4-Seed Palette Switcher
  document.querySelectorAll('.palette-swatch').forEach(btn => {
    btn.addEventListener('click', () => {
      updatePrefs({ theme: btn.dataset.seed });
    });
  });

  // Light / Dark Toggle
  document.getElementById('btn-theme-mode').addEventListener('click', () => {
    const nextMode = state.prefs.mode === 'light' ? 'dark' : 'light';
    updatePrefs({ mode: nextMode });
  });

  // Ambient Glow & Translucency Toggle
  document.getElementById('btn-ambient-toggle').addEventListener('click', () => {
    const nextAmbient = !state.prefs.ambient;
    updatePrefs(
      { ambient: nextAmbient },
      nextAmbient ? 'Ambient glow & frosted glass enabled' : 'Standard opaque M3 surfaces enabled'
    );
  });

  // User Account Menu
  const userMenuContainer = document.getElementById('user-menu-container');
  const userMenuBtn = document.getElementById('btn-user-menu');
  const userMenuPopover = document.getElementById('user-menu-popover');

  userMenuBtn.addEventListener('click', (e) => {
    e.stopPropagation();
    const isHidden = userMenuPopover.classList.toggle('hidden');
    userMenuBtn.setAttribute('aria-expanded', String(!isHidden));
    if (!isHidden && state.googleSync.enabled) {
      renderGoogleSyncUI();
      refreshGoogleSyncStatus({ isBoot: false });
    }
  });

  const googleSyncSection = document.getElementById('google-sync-section');
  if (googleSyncSection) {
    googleSyncSection.addEventListener('click', (e) => {
      const actionBtn = e.target.closest('[data-gsync-action]');
      if (!actionBtn) return;
      e.stopPropagation();
      const action = actionBtn.dataset.gsyncAction;
      if (action === 'connect' || action === 'reconnect') {
        closeUserMenu();
        startGoogleConnect();
      } else if (action === 'sync') {
        triggerManualGoogleSync();
      } else if (action === 'disconnect') {
        disconnectGoogleTasks();
      }
    });
  }

  document.getElementById('btn-sign-out').addEventListener('click', async () => {
    closeUserMenu();
    stopGoogleSyncPolling();
    flushAllTextPatches({ keepalive: true });
    clearPendingTimers();
    try {
      await api.logout();
    } catch (_) {
      // Proceed to signed-out UI even if session already expired
    }
    onSignedOut();
  });

  // Mobile Drawer
  document.getElementById('btn-mobile-menu').addEventListener('click', openMobileDrawer);
  document.getElementById('btn-close-mobile-menu').addEventListener('click', closeMobileDrawer);
  document.getElementById('mobile-drawer-backdrop').addEventListener('click', closeMobileDrawer);

  // Search
  const searchInput = document.getElementById('global-search');
  const clearSearchBtn = document.getElementById('btn-clear-search');
  const searchKbd = document.getElementById('search-kbd');

  searchInput.addEventListener('input', () => {
    state.uiState.searchQuery = searchInput.value;
    const hasText = state.uiState.searchQuery.length > 0;
    clearSearchBtn.classList.toggle('hidden', !hasText);
    clearSearchBtn.classList.toggle('flex', hasText);
    searchKbd.classList.toggle('md:inline-flex', !hasText);
    renderTasksStage();
  });

  clearSearchBtn.addEventListener('click', () => {
    searchInput.value = '';
    state.uiState.searchQuery = '';
    clearSearchBtn.classList.add('hidden');
    clearSearchBtn.classList.remove('flex');
    searchKbd.classList.add('md:inline-flex');
    renderTasksStage();
    searchInput.focus();
  });

  // View Switcher
  document.getElementById('btn-view-list').addEventListener('click', () => {
    state.uiState.viewMode = 'list';
    renderAll();
  });
  document.getElementById('btn-view-board').addEventListener('click', () => {
    state.uiState.viewMode = 'board';
    renderAll();
  });

  // Quick-Add Form
  document.getElementById('quick-add-form').addEventListener('submit', (e) => {
    e.preventDefault();
    const input = document.getElementById('quick-add-input');
    const title = input.value;
    if (!title.trim()) return;
    input.value = '';
    addTask(title, { resetQuickAdd: true });
  });

  document.getElementById('qa-chip-today').addEventListener('click', () => {
    const todayISO = getTodayISO();
    state.uiState.quickAdd.dueDate = state.uiState.quickAdd.dueDate === todayISO ? '' : todayISO;
    renderQuickAddControls();
  });

  document.getElementById('qa-chip-tomorrow').addEventListener('click', () => {
    const tomorrowISO = getTomorrowISO();
    state.uiState.quickAdd.dueDate = state.uiState.quickAdd.dueDate === tomorrowISO ? '' : tomorrowISO;
    renderQuickAddControls();
  });

  document.getElementById('qa-date-input').addEventListener('change', (e) => {
    state.uiState.quickAdd.dueDate = e.target.value;
    renderQuickAddControls();
  });

  document.getElementById('qa-chip-star').addEventListener('click', () => {
    state.uiState.quickAdd.starred = !state.uiState.quickAdd.starred;
    renderQuickAddControls();
  });

  document.getElementById('qa-list-select').addEventListener('change', (e) => {
    state.uiState.quickAdd.listId = e.target.value;
  });

  // Completed Accordion
  document.getElementById('btn-toggle-completed').addEventListener('click', () => {
    state.uiState.completedExpanded = !state.uiState.completedExpanded;
    renderTasksStage();
  });
  document.getElementById('btn-clear-completed').addEventListener('click', clearCompletedInCurrentView);

  // Inspector Controls
  document.getElementById('btn-close-inspector').addEventListener('click', closeInspector);
  document.getElementById('inspector-backdrop').addEventListener('click', closeInspector);

  document.getElementById('insp-checkbox').addEventListener('click', (e) => {
    if (!state.uiState.selectedTaskId) return;
    const btn = e.currentTarget;
    if (!btn.classList.contains('checked')) triggerCheckboxPop(btn);
    toggleTaskComplete(state.uiState.selectedTaskId);
  });

  document.getElementById('insp-star-btn').addEventListener('click', () => {
    if (state.uiState.selectedTaskId) toggleTaskStar(state.uiState.selectedTaskId);
  });

  document.getElementById('insp-focus-btn').addEventListener('click', () => {
    if (state.uiState.selectedTaskId) openFocusMode(state.uiState.selectedTaskId);
  });

  const inspTitle = document.getElementById('insp-title');
  inspTitle.addEventListener('input', (e) => {
    if (state.uiState.selectedTaskId) {
      editTaskTextLive(state.uiState.selectedTaskId, 'title', e.target.value);
    }
  });
  inspTitle.addEventListener('blur', () => {
    if (state.uiState.selectedTaskId) {
      handleTitleBlur(state.uiState.selectedTaskId);
    }
  });

  const inspNotes = document.getElementById('insp-notes');
  inspNotes.addEventListener('input', (e) => {
    if (state.uiState.selectedTaskId) {
      editTaskTextLive(state.uiState.selectedTaskId, 'notes', e.target.value);
    }
  });
  inspNotes.addEventListener('blur', () => {
    if (state.uiState.selectedTaskId) {
      flushTextPatch(state.uiState.selectedTaskId);
    }
  });

  document.getElementById('insp-date').addEventListener('change', (e) => {
    if (state.uiState.selectedTaskId) {
      updateTaskDueDate(state.uiState.selectedTaskId, e.target.value);
    }
  });

  document.getElementById('insp-clear-date').addEventListener('click', () => {
    if (state.uiState.selectedTaskId) {
      updateTaskDueDate(state.uiState.selectedTaskId, '');
    }
  });

  document.querySelectorAll('.insp-date-preset').forEach(btn => {
    btn.addEventListener('click', () => {
      if (!state.uiState.selectedTaskId) return;
      const p = btn.dataset.preset;
      if (p === 'today') updateTaskDueDate(state.uiState.selectedTaskId, getTodayISO());
      if (p === 'tomorrow') updateTaskDueDate(state.uiState.selectedTaskId, getTomorrowISO());
      if (p === 'nextweek') updateTaskDueDate(state.uiState.selectedTaskId, formatDateISO(7));
    });
  });

  document.getElementById('insp-list-select').addEventListener('change', (e) => {
    if (state.uiState.selectedTaskId) {
      moveTaskToList(state.uiState.selectedTaskId, e.target.value, false);
    }
  });

  document.getElementById('insp-add-subtask-form').addEventListener('submit', (e) => {
    e.preventDefault();
    const input = document.getElementById('insp-new-subtask');
    const text = input.value.trim();
    if (state.uiState.selectedTaskId && text) {
      addSubtask(state.uiState.selectedTaskId, text);
      input.value = '';
    }
  });

  document.getElementById('insp-delete-btn').addEventListener('click', () => {
    if (state.uiState.selectedTaskId) deleteTask(state.uiState.selectedTaskId);
  });

  // Snackbar Undo
  document.getElementById('snackbar-undo-btn').addEventListener('click', undoLastDeletion);

  // Create List Modal
  document.getElementById('btn-create-list-sidebar').addEventListener('click', openCreateListModal);
  document.getElementById('btn-cancel-list-modal').addEventListener('click', closeCreateListModal);
  document.getElementById('create-list-modal').addEventListener('click', (e) => {
    if (e.target.id === 'create-list-modal') closeCreateListModal();
  });

  document.getElementById('create-list-form').addEventListener('submit', (e) => {
    e.preventDefault();
    const name = document.getElementById('new-list-name').value.trim();
    if (!name) return;
    closeCreateListModal();
    addList(name, state.uiState.selectedNewListColor);
  });

  // Expressive FAB Menu
  const fabMenu = document.getElementById('fab-menu');
  const fabMain = document.getElementById('fab-main-btn');

  fabMain.addEventListener('click', (e) => {
    e.stopPropagation();
    const isOpen = fabMenu.classList.toggle('open');
    fabMain.classList.toggle('open', isOpen);
    fabMain.setAttribute('aria-expanded', String(isOpen));
  });

  document.getElementById('fab-action-task').addEventListener('click', () => {
    closeFabMenu();
    const input = document.getElementById('quick-add-input');
    input.focus();
    input.scrollIntoView({ behavior: 'smooth', block: 'center' });
  });

  document.getElementById('fab-action-focus').addEventListener('click', () => {
    closeFabMenu();
    openFocusMode();
  });

  document.getElementById('btn-sidebar-focus').addEventListener('click', () => {
    closeMobileDrawer();
    openFocusMode();
  });

  document.addEventListener('click', (e) => {
    if (!fabMenu.contains(e.target)) closeFabMenu();
    if (userMenuContainer && !userMenuContainer.contains(e.target)) closeUserMenu();
  });

  // Focus Mode Overlay Controls
  document.getElementById('btn-close-focus').addEventListener('click', closeFocusMode);
  document.getElementById('focus-overlay').addEventListener('click', (e) => {
    if (e.target.id === 'focus-overlay') closeFocusMode();
  });

  document.getElementById('btn-focus-toggle').addEventListener('click', () => {
    if (state.uiState.focusRunning) pauseFocusTimer();
    else startFocusTimer();
  });

  document.getElementById('btn-focus-reset').addEventListener('click', resetFocusTimer);

  document.getElementById('btn-focus-next').addEventListener('click', () => {
    const next = getNextActiveTask(state.uiState.focusTaskId);
    state.uiState.focusTaskId = next ? next.id : null;
    renderFocusOverlay();
  });

  document.getElementById('btn-focus-complete').addEventListener('click', () => {
    if (!state.uiState.focusTaskId) return;
    toggleTaskComplete(state.uiState.focusTaskId);
    const next = getNextActiveTask();
    state.uiState.focusTaskId = next ? next.id : null;
    resetFocusTimer();
    renderFocusOverlay();
  });

  // Flush pending Inspector live text edits on unload / tab switch
  window.addEventListener('pagehide', () => {
    flushAllTextPatches({ keepalive: true });
  });
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'hidden') {
      flushAllTextPatches({ keepalive: true });
    }
    handleGoogleSyncVisibilityChange();
  });

  // Keyboard Shortcuts
  document.addEventListener('keydown', (e) => {
    if (!state.authenticated || state.sessionExpired) return;
    const tag = document.activeElement?.tagName;
    const isTyping = tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT';

    if (e.key === 'Escape') {
      if (state.uiState.focusOpen) closeFocusMode();
      closeCreateListModal();
      closeFabMenu();
      closeUserMenu();
      closeInspector();
      if (isTyping) document.activeElement.blur();
      return;
    }

    if (isTyping || state.uiState.focusOpen) return;

    if (e.key === '/') {
      e.preventDefault();
      document.getElementById('global-search').focus();
    } else if (e.key.toLowerCase() === 'n') {
      e.preventDefault();
      document.getElementById('quick-add-input').focus();
    }
  });
}
