import {
  state,
  LIST_DOT_COLORS,
  getTodayISO,
  getTomorrowISO,
  isOverdue,
  formatHumanDate,
  escapeHtml,
  getTasksForNav,
  applySearch,
  getListById,
  getTaskById,
  setLastValidTitle,
  flushTextPatch,
  consumeNewlyAddedTaskId,
  toggleTaskComplete,
  toggleTaskStar,
  moveTaskToList,
  toggleSubtask,
  deleteSubtask
} from './state.js';

let delegationInitialized = false;
let lastViewTransitionKey = '';
let draggedTaskId = null;

function cssAttrEscape(val) {
  if (typeof CSS !== 'undefined' && typeof CSS.escape === 'function') {
    return CSS.escape(String(val));
  }
  return String(val).replace(/["\\]/g, '\\$&');
}

function playTransientClass(el, className, fallbackMs = 300) {
  if (!el) return;
  if (el.classList.contains(className)) {
    el.classList.remove(className);
    void el.offsetWidth;
  }
  el.classList.add(className);
  let cleared = false;
  const cleanup = () => {
    if (cleared) return;
    cleared = true;
    el.classList.remove(className);
  };
  el.addEventListener('animationend', cleanup, { once: true });
  setTimeout(cleanup, fallbackMs);
}

export function triggerCheckboxPop(checkboxEl) {
  if (!checkboxEl) return;
  playTransientClass(checkboxEl, 'just-checked', 520);
}

/* --------------------------------------------------------------------------
   ONE-TIME EVENT DELEGATION (Avoids re-binding listeners on every render)
   -------------------------------------------------------------------------- */
export function initRenderDelegation() {
  if (delegationInitialized) return;
  delegationInitialized = true;

  const handleTaskContainerClick = (e) => {
    const quickAddBtn = e.target.closest('.btn-board-quick-add');
    if (quickAddBtn) {
      e.stopPropagation();
      state.uiState.quickAdd.listId = quickAddBtn.dataset.listId;
      renderQuickAddControls();
      const input = document.getElementById('quick-add-input');
      input.focus();
      input.scrollIntoView({ behavior: 'smooth', block: 'center' });
      return;
    }

    const actionBtn = e.target.closest('[data-action]');
    const card = e.target.closest('.task-card');
    if (!card) return;
    const taskId = card.dataset.taskId;

    if (actionBtn) {
      e.stopPropagation();
      if (actionBtn.dataset.action === 'toggle-complete') {
        const task = getTaskById(taskId);
        if (task && !task.completed) triggerCheckboxPop(actionBtn);
        toggleTaskComplete(taskId);
      } else if (actionBtn.dataset.action === 'toggle-star') {
        toggleTaskStar(taskId);
      }
      return;
    }

    openInspector(taskId);
  };

  const stageEl = document.getElementById('tasks-stage');
  const completedListEl = document.getElementById('completed-tasks-list');

  if (stageEl) {
    stageEl.addEventListener('click', handleTaskContainerClick);

    // Delegated Kanban Board Drag & Drop
    stageEl.addEventListener('dragstart', (e) => {
      const card = e.target.closest('.kanban-col .task-card');
      if (!card) return;
      draggedTaskId = card.dataset.taskId;
      if (e.dataTransfer) e.dataTransfer.effectAllowed = 'move';
      card.style.opacity = '0.5';
    });

    stageEl.addEventListener('dragend', (e) => {
      const card = e.target.closest('.kanban-col .task-card');
      if (card) card.style.opacity = '';
      draggedTaskId = null;
      stageEl.querySelectorAll('.kanban-col.drag-over').forEach(c => c.classList.remove('drag-over'));
    });

    stageEl.addEventListener('dragover', (e) => {
      const col = e.target.closest('.kanban-col');
      if (!col) return;
      e.preventDefault();
      col.classList.add('drag-over');
    });

    stageEl.addEventListener('dragleave', (e) => {
      const col = e.target.closest('.kanban-col');
      if (!col) return;
      if (!e.relatedTarget || !col.contains(e.relatedTarget)) {
        col.classList.remove('drag-over');
      }
    });

    stageEl.addEventListener('drop', (e) => {
      const col = e.target.closest('.kanban-col');
      if (!col) return;
      e.preventDefault();
      col.classList.remove('drag-over');
      const targetListId = col.dataset.colListId;
      if (draggedTaskId && targetListId) {
        const taskToMove = draggedTaskId;
        draggedTaskId = null;
        moveTaskToList(taskToMove, targetListId, true);
      }
    });
  }

  if (completedListEl) {
    completedListEl.addEventListener('click', handleTaskContainerClick);
  }

  // Delegated Sidebar Nav clicks
  const handleNavClick = (e) => {
    const btn = e.target.closest('[data-nav]');
    if (!btn) return;
    const { uiState, data } = state;
    uiState.activeNav = btn.dataset.nav;
    if (data.lists.some(l => l.id === uiState.activeNav)) {
      uiState.quickAdd.listId = uiState.activeNav;
    }
    uiState.quickAdd.dueDate = uiState.activeNav === 'today' ? getTodayISO() : '';
    closeMobileDrawer();
    renderAll();
  };

  const smartNavEl = document.getElementById('smart-views-nav');
  const customNavEl = document.getElementById('custom-lists-nav');
  if (smartNavEl) smartNavEl.addEventListener('click', handleNavClick);
  if (customNavEl) customNavEl.addEventListener('click', handleNavClick);

  // Delegated Inspector Subtask clicks
  const subListEl = document.getElementById('insp-subtasks-list');
  if (subListEl) {
    subListEl.addEventListener('click', (e) => {
      const taskId = state.uiState.selectedTaskId;
      if (!taskId) return;

      const toggleBtn = e.target.closest('[data-subtask-toggle]');
      if (toggleBtn) {
        const subId = toggleBtn.dataset.subtaskToggle;
        if (!toggleBtn.classList.contains('checked')) triggerCheckboxPop(toggleBtn);
        toggleSubtask(taskId, subId);
        return;
      }

      const deleteBtn = e.target.closest('[data-subtask-delete]');
      if (deleteBtn) {
        deleteSubtask(taskId, deleteBtn.dataset.subtaskDelete);
      }
    });
  }
}

/* --------------------------------------------------------------------------
   IN-PLACE TEMP-ID -> SERVER-UUID SWAP (Eliminates double re-render jumps)
   -------------------------------------------------------------------------- */
export function swapEntityIdInDOM(kind, tempId, realId) {
  if (!tempId || !realId || tempId === realId) return;
  const esc = cssAttrEscape(tempId);

  if (kind === 'task') {
    document.querySelectorAll(`[data-task-id="${esc}"]`).forEach(el => {
      el.dataset.taskId = realId;
    });
  } else if (kind === 'list') {
    if (lastViewTransitionKey.endsWith(`:${tempId}`)) {
      lastViewTransitionKey = `${lastViewTransitionKey.slice(0, -tempId.length)}${realId}`;
    }
    document.querySelectorAll(`[data-nav="${esc}"]`).forEach(el => {
      el.dataset.nav = realId;
    });
    document.querySelectorAll(`[data-col-list-id="${esc}"]`).forEach(el => {
      el.dataset.colListId = realId;
    });
    document.querySelectorAll(`[data-list-id="${esc}"]`).forEach(el => {
      el.dataset.listId = realId;
    });
    document.querySelectorAll(`option[value="${esc}"]`).forEach(opt => {
      opt.value = realId;
      const sel = opt.parentElement;
      if (sel && sel.dataset && sel.dataset.optionsSig) {
        sel.dataset.optionsSig = sel.dataset.optionsSig.replace(tempId, realId);
      }
    });
  } else if (kind === 'subtask') {
    document.querySelectorAll(`[data-subtask-id="${esc}"]`).forEach(el => {
      el.dataset.subtaskId = realId;
    });
    document.querySelectorAll(`[data-subtask-toggle="${esc}"]`).forEach(el => {
      el.dataset.subtaskToggle = realId;
    });
    document.querySelectorAll(`[data-subtask-delete="${esc}"]`).forEach(el => {
      el.dataset.subtaskDelete = realId;
    });
  }
}

/* --------------------------------------------------------------------------
   THEME, MODE & AMBIENT ENGINE
   -------------------------------------------------------------------------- */
export function applyTheme() {
  const { theme, mode, ambient } = state.prefs;
  document.documentElement.setAttribute('data-theme', theme);
  document.documentElement.setAttribute('data-mode', mode);
  document.documentElement.setAttribute('data-ambient', ambient ? 'on' : 'off');

  document.querySelectorAll('.palette-swatch').forEach(btn => {
    btn.classList.toggle('active', btn.dataset.seed === theme);
  });

  const modeIcon = document.getElementById('theme-mode-icon');
  if (modeIcon) modeIcon.textContent = mode === 'dark' ? 'light_mode' : 'dark_mode';

  const ambBtn = document.getElementById('btn-ambient-toggle');
  const ambIcon = document.getElementById('ambient-toggle-icon');
  if (ambBtn && ambIcon) {
    ambBtn.classList.toggle('active', ambient);
    ambBtn.setAttribute('aria-pressed', String(ambient));
    ambIcon.classList.toggle('filled', ambient);
  }
}

/* --------------------------------------------------------------------------
   USER ACCOUNT HEADER & GOOGLE TASKS SYNC UI
   -------------------------------------------------------------------------- */
function computeInitials(name, email) {
  const source = (name || email || 'U').trim();
  const parts = source.split(/\s+/).filter(Boolean);
  if (parts.length >= 2) {
    return (parts[0][0] + parts[parts.length - 1][0]).toUpperCase();
  }
  return source.slice(0, 2).toUpperCase();
}

export function renderUserMenu() {
  const user = state.user;
  if (!user) return;

  const displayName = user.name || user.email || 'Account';
  const email = user.email || '';

  const nameEl = document.getElementById('user-menu-name');
  const emailEl = document.getElementById('user-menu-email');
  const initialsEl = document.getElementById('user-avatar-initials');
  const imgEl = document.getElementById('user-avatar-img');
  const btnEl = document.getElementById('btn-user-menu');

  if (nameEl) nameEl.textContent = displayName;
  if (emailEl) {
    emailEl.textContent = email;
    emailEl.classList.toggle('hidden', !email);
  }
  if (btnEl) btnEl.title = email ? `${displayName} (${email})` : displayName;

  if (user.picture && imgEl && initialsEl) {
    imgEl.src = user.picture;
    imgEl.alt = displayName;
    imgEl.classList.remove('hidden');
    initialsEl.classList.add('hidden');
    imgEl.onerror = () => {
      imgEl.removeAttribute('src');
      imgEl.classList.add('hidden');
      initialsEl.classList.remove('hidden');
      initialsEl.textContent = computeInitials(user.name, user.email);
    };
  } else if (imgEl && initialsEl) {
    imgEl.removeAttribute('src');
    imgEl.classList.add('hidden');
    initialsEl.classList.remove('hidden');
    initialsEl.textContent = computeInitials(user.name, user.email);
  }
}

function formatSyncTimestamp(isoString) {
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

export function renderGoogleSyncUI() {
  const gs = state.googleSync;
  const dotEl = document.getElementById('user-sync-dot');
  const dividerEl = document.getElementById('google-sync-divider');
  const sectionEl = document.getElementById('google-sync-section');

  // Subtle zero-layout-shift dot on user pill ONLY when actively syncing or in error state
  if (dotEl) {
    const showDot = Boolean(gs.enabled && (gs.status === 'syncing' || gs.status === 'error'));
    dotEl.classList.toggle('hidden', !showDot);
    dotEl.classList.toggle('syncing', showDot && gs.status === 'syncing');
    dotEl.classList.toggle('error', showDot && gs.status === 'error');
    dotEl.title = gs.status === 'syncing'
      ? 'Syncing with Google Tasks…'
      : (gs.status === 'error' ? 'Google Tasks sync needs attention' : '');
  }

  if (!dividerEl || !sectionEl) return;

  if (!gs.enabled) {
    dividerEl.classList.add('hidden');
    sectionEl.classList.add('hidden');
    sectionEl.innerHTML = '';
    return;
  }

  dividerEl.classList.remove('hidden');
  sectionEl.classList.remove('hidden');

  if (gs.status === 'error') {
    const errorMsg = gs.lastError || 'Google Tasks authorization expired. Please reconnect.';
    sectionEl.innerHTML = `
      <div class="gsync-card">
        <div class="gsync-header">
          <span class="gsync-title">
            <span class="material-symbols-rounded text-[16px]" style="color: var(--md-sys-color-error);">sync_problem</span>
            <span>Google Tasks</span>
          </span>
          <span class="gsync-badge gsync-badge-error">Error</span>
        </div>
        ${gs.email ? `<div class="gsync-email" title="${escapeHtml(gs.email)}">${escapeHtml(gs.email)}</div>` : ''}
        <div class="gsync-error-box">${escapeHtml(errorMsg)}</div>
        <div class="gsync-actions">
          <button type="button"
                  data-gsync-action="reconnect"
                  class="gsync-btn gsync-btn-primary">
            <span class="material-symbols-rounded text-[15px]">refresh</span>
            <span>Reconnect Google Tasks</span>
          </button>
          <button type="button"
                  data-gsync-action="disconnect"
                  ${gs.actionInFlight ? 'disabled' : ''}
                  class="gsync-btn gsync-btn-secondary">
            <span>Disconnect</span>
          </button>
        </div>
      </div>
    `;
    return;
  }

  if (gs.connected) {
    const isSyncing = gs.status === 'syncing';
    const subtext = isSyncing
      ? 'Syncing in background…'
      : formatSyncTimestamp(gs.lastSyncedAt);

    sectionEl.innerHTML = `
      <div class="gsync-card">
        <div class="gsync-header">
          <span class="gsync-title">
            <span class="material-symbols-rounded text-[16px] ${isSyncing ? 'gsync-spin' : ''}" style="color: var(--md-sys-color-primary);">sync</span>
            <span>Google Tasks</span>
          </span>
          <span class="gsync-badge ${isSyncing ? 'gsync-badge-syncing' : 'gsync-badge-connected'}">
            ${isSyncing ? 'Syncing…' : 'Connected'}
          </span>
        </div>
        <div class="gsync-meta">
          ${gs.email ? `<div class="gsync-email" title="${escapeHtml(gs.email)}">${escapeHtml(gs.email)}</div>` : ''}
          <div class="gsync-subtext">${escapeHtml(subtext)}</div>
        </div>
        <div class="gsync-actions">
          <button type="button"
                  data-gsync-action="sync"
                  ${isSyncing || gs.actionInFlight ? 'disabled' : ''}
                  class="gsync-btn gsync-btn-primary">
            <span class="material-symbols-rounded text-[15px] ${isSyncing ? 'gsync-spin' : ''}">sync</span>
            <span>${isSyncing ? 'Syncing…' : 'Sync now'}</span>
          </button>
          <button type="button"
                  data-gsync-action="disconnect"
                  ${gs.actionInFlight ? 'disabled' : ''}
                  class="gsync-btn gsync-btn-secondary">
            <span>Disconnect</span>
          </button>
        </div>
      </div>
    `;
    return;
  }

  // Disconnected (enabled === true, connected === false)
  sectionEl.innerHTML = `
    <div class="gsync-card">
      <div class="gsync-header">
        <span class="gsync-title">
          <span class="material-symbols-rounded text-[16px]" style="color: var(--md-sys-color-primary);">sync</span>
          <span>Google Tasks</span>
        </span>
        <span class="gsync-badge gsync-badge-off">Off</span>
      </div>
      <div class="gsync-subtext">Sync your lists and tasks in the background.</div>
      <div class="gsync-actions">
        <button type="button"
                data-gsync-action="connect"
                class="gsync-btn gsync-btn-primary gsync-btn-full">
          <span class="material-symbols-rounded text-[15px]">link</span>
          <span>Connect Google Tasks</span>
        </button>
      </div>
    </div>
  `;
}

/* --------------------------------------------------------------------------
   SNACKBAR, DRAWERS & MODALS
   -------------------------------------------------------------------------- */
export function showSnackbar(message, allowUndo = false) {
  const sb = document.getElementById('m3-snackbar');
  document.getElementById('snackbar-message').textContent = message;
  document.getElementById('snackbar-undo-btn').classList.toggle('hidden', !allowUndo);

  sb.classList.add('show');
  clearTimeout(state.uiState.snackbarTimer);
  state.uiState.snackbarTimer = setTimeout(hideSnackbar, allowUndo ? 5000 : 2600);
}

export function hideSnackbar() {
  document.getElementById('m3-snackbar').classList.remove('show');
}

export function openMobileDrawer() {
  document.getElementById('sidebar-desktop').classList.remove('-translate-x-full');
  document.getElementById('mobile-drawer-backdrop').classList.remove('hidden');
}

export function closeMobileDrawer() {
  document.getElementById('sidebar-desktop').classList.add('-translate-x-full');
  document.getElementById('mobile-drawer-backdrop').classList.add('hidden');
}

export function closeFabMenu() {
  const menu = document.getElementById('fab-menu');
  const btn = document.getElementById('fab-main-btn');
  menu.classList.remove('open');
  btn.classList.remove('open');
  btn.setAttribute('aria-expanded', 'false');
}

export function closeUserMenu() {
  const pop = document.getElementById('user-menu-popover');
  const btn = document.getElementById('btn-user-menu');
  if (pop) pop.classList.add('hidden');
  if (btn) btn.setAttribute('aria-expanded', 'false');
}

export function openCreateListModal() {
  const modal = document.getElementById('create-list-modal');
  const picker = document.getElementById('new-list-color-picker');
  state.uiState.selectedNewListColor = LIST_DOT_COLORS[0];

  picker.innerHTML = LIST_DOT_COLORS.map(color => `
    <button type="button"
            data-pick-color="${color}"
            class="w-8 h-8 rounded-full cursor-pointer transition-transform hover:scale-110 ${color === state.uiState.selectedNewListColor ? 'ring-2 ring-offset-2 ring-[var(--md-sys-color-primary)]' : ''}"
            style="background-color: ${color};"
            aria-label="Pick color ${color}"></button>
  `).join('');

  picker.querySelectorAll('[data-pick-color]').forEach(btn => {
    btn.addEventListener('click', () => {
      state.uiState.selectedNewListColor = btn.dataset.pickColor;
      picker.querySelectorAll('[data-pick-color]').forEach(b => {
        const active = b.dataset.pickColor === state.uiState.selectedNewListColor;
        b.classList.toggle('ring-2', active);
        b.classList.toggle('ring-offset-2', active);
        b.classList.toggle('ring-[var(--md-sys-color-primary)]', active);
      });
    });
  });

  modal.classList.remove('hidden');
  modal.classList.add('flex');
  const input = document.getElementById('new-list-name');
  input.value = '';
  setTimeout(() => input.focus(), 60);
}

export function closeCreateListModal() {
  const modal = document.getElementById('create-list-modal');
  modal.classList.add('hidden');
  modal.classList.remove('flex');
}

/* --------------------------------------------------------------------------
   SMART <SELECT> RECONCILIATION (Preserves open dropdown / focus)
   -------------------------------------------------------------------------- */
function syncListSelectOptions(selectEl, lists, selectedId) {
  if (!selectEl) return;
  const sig = lists.map(l => `${l.id}\u0000${l.name}`).join('\u0001');
  if (selectEl.dataset.optionsSig !== sig) {
    selectEl.dataset.optionsSig = sig;
    const frag = document.createDocumentFragment();
    for (const l of lists) {
      const opt = document.createElement('option');
      opt.value = l.id;
      opt.textContent = l.name;
      frag.appendChild(opt);
    }
    selectEl.replaceChildren(frag);
  }
  if (selectedId && selectEl.value !== selectedId) {
    selectEl.value = selectedId;
  }
}

/* --------------------------------------------------------------------------
   MASTER RENDER
   -------------------------------------------------------------------------- */
export function renderAll() {
  renderSidebar();
  renderHeroHeader();
  renderQuickAddControls();
  renderTasksStage();
  renderInspector();
  if (state.uiState.focusOpen) renderFocusOverlay();
}

/* --------------------------------------------------------------------------
   KEYED SIDEBAR RECONCILIATION
   -------------------------------------------------------------------------- */
function createNavItemElement(navId, isCustom) {
  const btn = document.createElement('button');
  btn.type = 'button';
  btn.className = 'nav-item';
  btn.dataset.nav = navId;

  const left = document.createElement('span');
  left.className = 'flex items-center gap-3 min-w-0';

  if (isCustom) {
    const dot = document.createElement('span');
    dot.className = 'w-3 h-3 rounded-full shrink-0 shadow-sm';
    dot.dataset.navDot = '1';
    left.appendChild(dot);
  } else {
    const icon = document.createElement('span');
    icon.className = 'material-symbols-rounded text-[20px]';
    icon.dataset.navIcon = '1';
    left.appendChild(icon);
  }

  const label = document.createElement('span');
  label.className = 'truncate';
  label.dataset.navLabel = '1';
  left.appendChild(label);

  const badge = document.createElement('span');
  badge.className = 'text-xs font-semibold px-2 py-0.5 rounded-full tabular-nums hidden';
  badge.dataset.navCount = '1';

  btn.appendChild(left);
  btn.appendChild(badge);
  return btn;
}

function patchNavItemElement(btn, { label, icon, color, count, isActive }) {
  btn.classList.toggle('active', isActive);

  const labelEl = btn.querySelector('[data-nav-label]');
  if (labelEl && labelEl.textContent !== label) labelEl.textContent = label;

  const iconEl = btn.querySelector('[data-nav-icon]');
  if (iconEl) {
    if (iconEl.textContent !== icon) iconEl.textContent = icon;
    iconEl.classList.toggle('filled', isActive);
  }

  const dotEl = btn.querySelector('[data-nav-dot]');
  if (dotEl && color) {
    dotEl.style.backgroundColor = color;
  }

  const badgeEl = btn.querySelector('[data-nav-count]');
  if (badgeEl) {
    if (count > 0) {
      badgeEl.classList.remove('hidden');
      const countStr = String(count);
      if (badgeEl.textContent !== countStr) badgeEl.textContent = countStr;
      badgeEl.style.backgroundColor = isActive
        ? 'var(--md-sys-color-primary)'
        : 'color-mix(in srgb, var(--md-sys-color-surface-container-highest) 80%, transparent)';
      badgeEl.style.color = isActive
        ? 'var(--md-sys-color-on-primary)'
        : 'var(--md-sys-color-on-surface-variant)';
    } else {
      badgeEl.classList.add('hidden');
    }
  }
}

function reconcileOrderedChildren(container, desiredNodes) {
  const desiredSet = new Set(desiredNodes);
  for (const child of Array.from(container.children)) {
    if (!desiredSet.has(child)) {
      child.remove();
    }
  }

  let cursor = container.firstElementChild;
  for (const node of desiredNodes) {
    if (node === cursor) {
      cursor = cursor.nextElementSibling;
    } else {
      container.insertBefore(node, cursor);
    }
  }
}

export function renderSidebar() {
  const { uiState, data } = state;
  const smartViews = [
    { id: 'all', label: 'All Tasks', icon: 'inbox' },
    { id: 'today', label: 'Today', icon: 'wb_sunny' },
    { id: 'starred', label: 'Starred', icon: 'star' },
    { id: 'completed', label: 'Completed', icon: 'check_circle' }
  ];

  const smartNavEl = document.getElementById('smart-views-nav');
  const existingSmart = new Map();
  for (const el of smartNavEl.children) {
    if (el.dataset && el.dataset.nav) existingSmart.set(el.dataset.nav, el);
  }

  const smartNodes = smartViews.map(v => {
    const tasksInView = getTasksForNav(v.id);
    const count = v.id === 'completed'
      ? tasksInView.length
      : tasksInView.filter(t => !t.completed).length;
    const isActive = uiState.activeNav === v.id;

    let btn = existingSmart.get(v.id);
    if (!btn) btn = createNavItemElement(v.id, false);
    patchNavItemElement(btn, { label: v.label, icon: v.icon, count, isActive });
    return btn;
  });
  reconcileOrderedChildren(smartNavEl, smartNodes);

  const customNavEl = document.getElementById('custom-lists-nav');
  const existingCustom = new Map();
  for (const el of customNavEl.children) {
    if (el.dataset && el.dataset.nav) existingCustom.set(el.dataset.nav, el);
  }

  const customNodes = data.lists.map(list => {
    const activeCount = data.tasks.filter(t => t.listId === list.id && !t.completed).length;
    const isActive = uiState.activeNav === list.id;

    let btn = existingCustom.get(list.id);
    if (!btn) btn = createNavItemElement(list.id, true);
    patchNavItemElement(btn, {
      label: list.name,
      color: list.color || '#3B82F6',
      count: activeCount,
      isActive
    });
    return btn;
  });
  reconcileOrderedChildren(customNavEl, customNodes);
}

export function renderHeroHeader() {
  const { uiState, data } = state;
  const titleEl = document.getElementById('hero-title');
  const subtitleEl = document.getElementById('hero-subtitle');
  const progressTextEl = document.getElementById('hero-progress-text');
  const ringEl = document.getElementById('hero-progress-ring');

  const todayFormatted = new Date().toLocaleDateString(undefined, {
    weekday: 'long', month: 'long', day: 'numeric'
  });

  let title = 'Today';
  let subtitle = todayFormatted;

  if (uiState.viewMode === 'board') {
    title = 'Board View';
    subtitle = `Kanban across ${data.lists.length} lists • Drag cards between columns`;
  } else if (uiState.activeNav === 'today') {
    title = 'Today';
    subtitle = `${todayFormatted} • Focus on what matters most`;
  } else if (uiState.activeNav === 'all') {
    title = 'All Tasks';
    subtitle = 'Every task across your workspace';
  } else if (uiState.activeNav === 'starred') {
    title = 'Starred';
    subtitle = 'High-priority items you have flagged';
  } else if (uiState.activeNav === 'completed') {
    title = 'Completed';
    subtitle = 'Finished tasks — great momentum';
  } else {
    const list = getListById(uiState.activeNav);
    title = list ? list.name : 'Tasks';
    subtitle = `Custom list • ${todayFormatted}`;
  }

  if (titleEl.textContent !== title) titleEl.textContent = title;
  if (subtitleEl.textContent !== subtitle) subtitleEl.textContent = subtitle;

  const scopeTasks = uiState.viewMode === 'board' ? data.tasks : getTasksForNav(uiState.activeNav);
  const total = scopeTasks.length;
  const done = scopeTasks.filter(t => t.completed).length;
  const pct = total === 0 ? 0 : Math.round((done / total) * 100);

  const progressLabel = `${done} of ${total} done`;
  if (progressTextEl.textContent !== progressLabel) progressTextEl.textContent = progressLabel;
  ringEl.style.strokeDashoffset = 56.55 - (56.55 * pct) / 100;

  const btnList = document.getElementById('btn-view-list');
  const btnBoard = document.getElementById('btn-view-board');
  btnList.classList.toggle('active', uiState.viewMode === 'list');
  btnList.setAttribute('aria-selected', String(uiState.viewMode === 'list'));
  btnBoard.classList.toggle('active', uiState.viewMode === 'board');
  btnBoard.setAttribute('aria-selected', String(uiState.viewMode === 'board'));
}

export function renderQuickAddControls() {
  const { uiState, data } = state;
  const todayISO = getTodayISO();
  const tomorrowISO = getTomorrowISO();

  const listSelect = document.getElementById('qa-list-select');
  syncListSelectOptions(listSelect, data.lists, uiState.quickAdd.listId);

  const isToday = uiState.quickAdd.dueDate === todayISO;
  const isTomorrow = uiState.quickAdd.dueDate === tomorrowISO;
  const isCustom = Boolean(uiState.quickAdd.dueDate && !isToday && !isTomorrow);

  document.getElementById('qa-chip-today').classList.toggle('active', isToday);
  document.getElementById('qa-chip-tomorrow').classList.toggle('active', isTomorrow);
  document.getElementById('qa-chip-star').classList.toggle('active', uiState.quickAdd.starred);

  const customLabel = document.getElementById('qa-custom-date-label');
  const customChip = customLabel.closest('.m3-chip');
  customChip.classList.toggle('active', isCustom);
  customLabel.textContent = isCustom ? formatHumanDate(uiState.quickAdd.dueDate) : 'Pick date';
}

/* --------------------------------------------------------------------------
   KEYED TASK CARD CREATION & IN-PLACE PATCHING (Zero DOM Churn)
   -------------------------------------------------------------------------- */
function createTaskCardElement(task, showListBadge, compact) {
  const card = document.createElement('div');
  card.dataset.taskId = task.id;
  card.innerHTML = `
    <button type="button"
            class="m3-checkbox mt-0.5"
            data-action="toggle-complete"
            data-task-id=""
            aria-label="Toggle task complete">
      <span class="material-symbols-rounded check-icon">check</span>
    </button>

    <div class="flex-1 min-w-0 space-y-1.5">
      <div data-field="title" class="text-[0.94rem] font-medium leading-snug break-words"></div>
      <p data-field="notes" class="text-xs line-clamp-1 opacity-70 hidden" style="color: var(--md-sys-color-on-surface-variant);"></p>
      <div data-field="chips" class="flex items-center gap-1.5 flex-wrap pt-0.5"></div>
    </div>

    <button type="button"
            class="w-9 h-9 -mr-1 -mt-1 rounded-full flex items-center justify-center shrink-0 transition-transform hover:scale-110 active:scale-90 cursor-pointer"
            data-action="toggle-star"
            data-task-id=""
            aria-label="Star task">
      <span data-field="star-icon" class="material-symbols-rounded text-[21px]">star</span>
    </button>
  `;
  patchTaskCardElement(card, task, showListBadge, compact);
  return card;
}

function patchTaskCardElement(card, task, showListBadge = true, compact = false) {
  const list = getListById(task.listId);
  const isSelected = state.uiState.selectedTaskId === task.id;
  const overdue = !task.completed && isOverdue(task.dueDate);
  const isToday = !task.completed && task.dueDate === getTodayISO();
  const subtasks = task.subtasks || [];
  const doneSub = subtasks.filter(s => s.completed).length;

  card.dataset.taskId = task.id;
  card.draggable = Boolean(compact);

  // Preserve transient enter animation class if currently running
  const hasEnterAnim = card.classList.contains('task-card-enter');
  const nextCardClass = `task-card m3-surface-card ${isSelected ? 'selected' : ''} ${compact ? 'p-3' : 'p-3.5 sm:px-4'} flex items-start gap-3 cursor-pointer group${hasEnterAnim ? ' task-card-enter' : ''}`;
  if (card.className !== nextCardClass) {
    card.className = nextCardClass;
  }

  const checkBtn = card.querySelector('[data-action="toggle-complete"]');
  if (checkBtn) {
    checkBtn.dataset.taskId = task.id;
    checkBtn.classList.toggle('checked', task.completed);
  }

  const titleEl = card.querySelector('[data-field="title"]');
  if (titleEl) {
    if (titleEl.textContent !== task.title) titleEl.textContent = task.title;
    titleEl.classList.toggle('line-through', task.completed);
    titleEl.classList.toggle('opacity-55', task.completed);
  }

  const notesEl = card.querySelector('[data-field="notes"]');
  if (notesEl) {
    const showNotes = Boolean(task.notes && !compact);
    notesEl.classList.toggle('hidden', !showNotes);
    if (showNotes && notesEl.textContent !== task.notes) {
      notesEl.textContent = task.notes;
    }
  }

  const chipsEl = card.querySelector('[data-field="chips"]');
  if (chipsEl) {
    const listSig = showListBadge && list ? `${list.id}:${list.name}:${list.color || '#3B82F6'}` : '';
    const chipsSig = `${task.dueDate || ''}|${overdue ? 1 : 0}|${isToday ? 1 : 0}|${doneSub}/${subtasks.length}|${listSig}`;
    if (chipsEl.dataset.chipsSig !== chipsSig) {
      chipsEl.dataset.chipsSig = chipsSig;

      let dateChipStyle = 'background-color: color-mix(in srgb, var(--md-sys-color-surface-container-high) 85%, transparent); color: var(--md-sys-color-on-surface-variant);';
      if (overdue) {
        dateChipStyle = 'background-color: var(--md-sys-color-error-container); color: var(--md-sys-color-on-error-container);';
      } else if (isToday) {
        dateChipStyle = 'background-color: var(--md-sys-color-tertiary-container); color: var(--md-sys-color-on-tertiary-container);';
      }

      const parts = [];
      if (task.dueDate) {
        parts.push(`
          <span class="inline-flex items-center gap-1 px-2.5 py-0.5 rounded-full text-[11px] font-semibold" style="${dateChipStyle}">
            <span class="material-symbols-rounded text-[13px]">${overdue ? 'error' : 'schedule'}</span>
            <span>${escapeHtml(formatHumanDate(task.dueDate))}</span>
          </span>
        `);
      }
      if (subtasks.length > 0) {
        parts.push(`
          <span class="inline-flex items-center gap-1 px-2.5 py-0.5 rounded-full text-[11px] font-semibold tabular-nums"
                style="background-color: var(--md-sys-color-secondary-container); color: var(--md-sys-color-on-secondary-container);">
            <span class="material-symbols-rounded text-[13px]">checklist</span>
            <span>${doneSub}/${subtasks.length}</span>
          </span>
        `);
      }
      if (showListBadge && list) {
        parts.push(`
          <span class="inline-flex items-center gap-1.5 px-2.5 py-0.5 rounded-full text-[11px] font-medium"
                style="background-color: color-mix(in srgb, var(--md-sys-color-surface-container-high) 80%, transparent); color: var(--md-sys-color-on-surface-variant);">
            <span class="w-2 h-2 rounded-full" style="background-color: ${escapeHtml(list.color || '#3B82F6')};"></span>
            <span>${escapeHtml(list.name)}</span>
          </span>
        `);
      }
      chipsEl.innerHTML = parts.join('');
    }
  }

  const starBtn = card.querySelector('[data-action="toggle-star"]');
  if (starBtn) {
    starBtn.dataset.taskId = task.id;
    starBtn.setAttribute('aria-label', task.starred ? 'Remove star' : 'Star task');
    starBtn.style.color = task.starred ? 'var(--md-sys-color-primary)' : 'var(--md-sys-color-on-surface-variant)';
    starBtn.classList.toggle('opacity-40', !task.starred);
    starBtn.classList.toggle('group-hover:opacity-100', !task.starred);
  }

  const starIcon = card.querySelector('[data-field="star-icon"]');
  if (starIcon) {
    starIcon.classList.toggle('filled', task.starred);
  }
}

function reconcileTaskCards(container, tasks, showListBadge, compact, animateNewCards = true) {
  const existingMap = new Map();
  for (const child of container.children) {
    if (child.classList && child.classList.contains('task-card') && child.dataset.taskId) {
      existingMap.set(child.dataset.taskId, child);
    }
  }

  const desiredNodes = tasks.map(task => {
    let card = existingMap.get(task.id);
    if (card) {
      patchTaskCardElement(card, task, showListBadge, compact);
      // Clear newlyAdded flag if card already existed
      consumeNewlyAddedTaskId(task.id);
      return card;
    }

    card = createTaskCardElement(task, showListBadge, compact);
    const isFresh = consumeNewlyAddedTaskId(task.id);
    if (animateNewCards && isFresh) {
      playTransientClass(card, 'task-card-enter', 240);
    }
    return card;
  });

  reconcileOrderedChildren(container, desiredNodes);
}

/* --------------------------------------------------------------------------
   KEYED STAGE RENDERER (List View, Completed View, Empty State, Board View)
   -------------------------------------------------------------------------- */
function renderEmptyStateInStage(stageEl, heading, sub, shouldAnimateViewSwitch) {
  let emptyEl = stageEl.querySelector(':scope > [data-stage-view="empty"]');
  if (!emptyEl) {
    emptyEl = document.createElement('div');
    emptyEl.dataset.stageView = 'empty';
    emptyEl.className = 'm3-surface-group rounded-[28px] py-14 px-6 text-center space-y-3';
    emptyEl.innerHTML = `
      <div class="w-16 h-16 mx-auto rounded-[22px] flex items-center justify-center"
           style="background-color: var(--md-sys-color-primary-container); color: var(--md-sys-color-on-primary-container);">
        <span class="material-symbols-rounded text-[34px] filled">verified</span>
      </div>
      <h3 data-empty-heading class="font-display font-bold text-lg"></h3>
      <p data-empty-sub class="text-sm max-w-xs mx-auto" style="color: var(--md-sys-color-on-surface-variant);"></p>
    `;
    stageEl.replaceChildren(emptyEl);
    if (shouldAnimateViewSwitch) {
      playTransientClass(emptyEl, 'animate-in', 360);
    } else {
      playTransientClass(emptyEl, 'group-enter', 220);
    }
  }
  const h = emptyEl.querySelector('[data-empty-heading]');
  const p = emptyEl.querySelector('[data-empty-sub]');
  if (h && h.textContent !== heading) h.textContent = heading;
  if (p && p.textContent !== sub) p.textContent = sub;
}

function createGroupElement(group) {
  const el = document.createElement('div');
  el.className = 'm3-surface-group rounded-[28px] p-3.5 sm:p-4 space-y-2.5';
  el.dataset.groupKey = group.key;
  el.innerHTML = `
    <div class="flex items-center justify-between px-2 pb-0.5">
      <div class="flex items-center gap-2 font-display font-bold text-sm" style="color: ${group.accent};">
        <span class="material-symbols-rounded text-[18px]">${group.icon}</span>
        <span>${group.title}</span>
      </div>
      <span data-group-count class="text-xs font-semibold opacity-60 tabular-nums"></span>
    </div>
    <div data-group-tasks class="space-y-2"></div>
  `;
  return el;
}

export function renderTasksStage() {
  const { uiState } = state;
  const stageEl = document.getElementById('tasks-stage');
  const completedSection = document.getElementById('completed-section');

  const viewKey = `${uiState.viewMode}:${uiState.activeNav}`;
  const isViewSwitch = viewKey !== lastViewTransitionKey;
  lastViewTransitionKey = viewKey;

  if (uiState.viewMode === 'board') {
    completedSection.classList.add('hidden');
    renderBoardView(stageEl, isViewSwitch);
    return;
  }

  // LIST VIEW
  const todayISO = getTodayISO();
  const navTasks = applySearch(getTasksForNav(uiState.activeNav));

  if (uiState.activeNav === 'completed') {
    completedSection.classList.add('hidden');
    if (navTasks.length === 0) {
      renderEmptyStateInStage(stageEl, 'No completed tasks yet', 'Check off a task to see it appear here.', isViewSwitch);
    } else {
      let groupEl = stageEl.querySelector(':scope > [data-stage-view="completed-view"]');
      if (!groupEl) {
        groupEl = document.createElement('div');
        groupEl.dataset.stageView = 'completed-view';
        groupEl.className = 'm3-surface-group rounded-[28px] p-3.5 sm:p-4 space-y-2';
        stageEl.replaceChildren(groupEl);
        if (isViewSwitch) playTransientClass(groupEl, 'animate-in', 360);
      }
      reconcileTaskCards(groupEl, navTasks, true, false, !isViewSwitch);
    }
    return;
  }

  const activeTasks = navTasks.filter(t => !t.completed);
  const completedTasks = navTasks.filter(t => t.completed);
  const showListBadge = ['all', 'today', 'starred'].includes(uiState.activeNav);

  if (activeTasks.length === 0) {
    renderEmptyStateInStage(
      stageEl,
      'All caught up',
      uiState.searchQuery ? 'No tasks match your search.' : 'Enjoy the calm—or press N to add a new task.',
      isViewSwitch
    );
  } else {
    const groups = [
      { key: 'overdue', title: 'Overdue', icon: 'warning', accent: 'var(--md-sys-color-error)', items: [] },
      { key: 'today', title: 'Today', icon: 'wb_sunny', accent: 'var(--md-sys-color-primary)', items: [] },
      { key: 'upcoming', title: 'Upcoming', icon: 'event', accent: 'var(--md-sys-color-tertiary)', items: [] },
      { key: 'anytime', title: 'Anytime', icon: 'inbox', accent: 'var(--md-sys-color-on-surface-variant)', items: [] }
    ];

    activeTasks.forEach(t => {
      if (!t.dueDate) groups[3].items.push(t);
      else if (t.dueDate < todayISO) groups[0].items.push(t);
      else if (t.dueDate === todayISO) groups[1].items.push(t);
      else groups[2].items.push(t);
    });

    const nonEmpty = groups.filter(g => g.items.length > 0);
    let listWrapper = stageEl.querySelector(':scope > [data-stage-view="list"]');
    const createdWrapper = !listWrapper;
    if (createdWrapper) {
      listWrapper = document.createElement('div');
      listWrapper.dataset.stageView = 'list';
      listWrapper.className = 'space-y-5';
      stageEl.replaceChildren(listWrapper);
    }

    const existingGroups = new Map();
    for (const child of listWrapper.children) {
      if (child.dataset && child.dataset.groupKey) {
        existingGroups.set(child.dataset.groupKey, child);
      }
    }

    const desiredGroups = nonEmpty.map(group => {
      let groupEl = existingGroups.get(group.key);
      const isNewGroup = !groupEl;
      if (isNewGroup) {
        groupEl = createGroupElement(group);
        if (isViewSwitch) {
          playTransientClass(groupEl, 'animate-in', 360);
        } else {
          playTransientClass(groupEl, 'group-enter', 220);
        }
      }

      const countEl = groupEl.querySelector('[data-group-count]');
      const countStr = String(group.items.length);
      if (countEl && countEl.textContent !== countStr) countEl.textContent = countStr;

      const tasksBox = groupEl.querySelector('[data-group-tasks]');
      reconcileTaskCards(tasksBox, group.items, showListBadge, false, !isViewSwitch && !createdWrapper);
      return groupEl;
    });

    reconcileOrderedChildren(listWrapper, desiredGroups);
  }

  // Collapsible Completed Section (Keyed reconciliation — no checkbox pop replay!)
  if (completedTasks.length > 0) {
    completedSection.classList.remove('hidden');
    const countBadge = document.getElementById('completed-count-badge');
    const countStr = String(completedTasks.length);
    if (countBadge.textContent !== countStr) countBadge.textContent = countStr;

    const chevron = document.getElementById('completed-chevron');
    const completedListEl = document.getElementById('completed-tasks-list');

    chevron.style.transform = uiState.completedExpanded ? 'rotate(180deg)' : 'rotate(0deg)';
    if (uiState.completedExpanded) {
      completedListEl.classList.remove('hidden');
      reconcileTaskCards(completedListEl, completedTasks, showListBadge, false, false);
    } else {
      completedListEl.classList.add('hidden');
      if (completedListEl.childElementCount > 0) completedListEl.replaceChildren();
    }
  } else {
    completedSection.classList.add('hidden');
    const completedListEl = document.getElementById('completed-tasks-list');
    if (completedListEl && completedListEl.childElementCount > 0) completedListEl.replaceChildren();
  }
}

/* --------------------------------------------------------------------------
   KEYED BOARD VIEW RECONCILIATION
   -------------------------------------------------------------------------- */
function createKanbanColumnElement(list) {
  const col = document.createElement('div');
  col.className = 'kanban-col m3-surface-group rounded-[26px] p-3.5 space-y-3 transition-colors';
  col.dataset.colListId = list.id;
  col.innerHTML = `
    <div class="flex items-center justify-between px-1">
      <div class="flex items-center gap-2 min-w-0">
        <span data-col-dot class="w-3 h-3 rounded-full shrink-0"></span>
        <h3 data-col-name class="font-display font-bold text-sm truncate"></h3>
      </div>
      <span data-col-count class="text-xs font-semibold px-2 py-0.5 rounded-full tabular-nums"
            style="background-color: color-mix(in srgb, var(--md-sys-color-surface-container-highest) 80%, transparent);">0</span>
    </div>

    <div data-col-tasks class="space-y-2 min-h-[70px]"></div>

    <div class="flex items-center justify-between pt-1">
      <button type="button"
              class="btn-board-quick-add inline-flex items-center gap-1 text-xs font-semibold px-2.5 py-1.5 rounded-full hover:bg-[var(--md-sys-color-surface-container-high)] transition-colors cursor-pointer"
              data-list-id=""
              style="color: var(--md-sys-color-primary);">
        <span class="material-symbols-rounded text-[15px]">add</span>
        <span>Add</span>
      </button>
      <span data-col-done class="text-[11px] opacity-60 hidden tabular-nums"></span>
    </div>
  `;
  return col;
}

function renderBoardView(stageEl, isViewSwitch) {
  const { data } = state;
  const filteredAll = applySearch(data.tasks);

  let gridEl = stageEl.querySelector(':scope > [data-stage-view="board"]');
  const createdGrid = !gridEl;
  if (createdGrid) {
    gridEl = document.createElement('div');
    gridEl.dataset.stageView = 'board';
    gridEl.className = 'grid grid-cols-1 md:grid-cols-2 xl:grid-cols-4 gap-4 items-start';
    stageEl.replaceChildren(gridEl);
  }

  const existingCols = new Map();
  for (const child of gridEl.children) {
    if (child.dataset && child.dataset.colListId) {
      existingCols.set(child.dataset.colListId, child);
    }
  }

  const desiredCols = data.lists.map(list => {
    const colTasks = filteredAll.filter(t => t.listId === list.id && !t.completed);
    const doneCount = filteredAll.filter(t => t.listId === list.id && t.completed).length;

    let col = existingCols.get(list.id);
    if (!col) {
      col = createKanbanColumnElement(list);
      if (isViewSwitch) {
        playTransientClass(col, 'animate-in', 360);
      } else {
        playTransientClass(col, 'group-enter', 220);
      }
    }

    col.dataset.colListId = list.id;

    const dotEl = col.querySelector('[data-col-dot]');
    if (dotEl) dotEl.style.backgroundColor = list.color || '#3B82F6';

    const nameEl = col.querySelector('[data-col-name]');
    if (nameEl && nameEl.textContent !== list.name) nameEl.textContent = list.name;

    const countEl = col.querySelector('[data-col-count]');
    const countStr = String(colTasks.length);
    if (countEl && countEl.textContent !== countStr) countEl.textContent = countStr;

    const addBtn = col.querySelector('.btn-board-quick-add');
    if (addBtn) addBtn.dataset.listId = list.id;

    const doneEl = col.querySelector('[data-col-done]');
    if (doneEl) {
      if (doneCount > 0) {
        doneEl.classList.remove('hidden');
        const doneLabel = `${doneCount} done`;
        if (doneEl.textContent !== doneLabel) doneEl.textContent = doneLabel;
      } else {
        doneEl.classList.add('hidden');
      }
    }

    const tasksBox = col.querySelector('[data-col-tasks]');
    if (colTasks.length > 0) {
      reconcileTaskCards(tasksBox, colTasks, false, true, !isViewSwitch && !createdGrid);
    } else {
      let dropHint = tasksBox.querySelector(':scope > [data-empty-drop]');
      if (!dropHint) {
        dropHint = document.createElement('div');
        dropHint.dataset.emptyDrop = '1';
        dropHint.className = 'py-6 text-center text-xs opacity-55 rounded-2xl border border-dashed';
        dropHint.style.borderColor = 'var(--md-sys-color-outline-variant)';
        dropHint.textContent = 'Drop a task here';
        tasksBox.replaceChildren(dropHint);
      } else if (tasksBox.children.length > 1) {
        tasksBox.replaceChildren(dropHint);
      }
    }

    return col;
  });

  reconcileOrderedChildren(gridEl, desiredCols);
}

/* --------------------------------------------------------------------------
   RIGHT-HAND DETAIL INSPECTOR (Keyed Subtasks Reconciliation)
   -------------------------------------------------------------------------- */
export function openInspector(taskId) {
  if (state.uiState.selectedTaskId && state.uiState.selectedTaskId !== taskId) {
    flushTextPatch(state.uiState.selectedTaskId);
  }
  state.uiState.selectedTaskId = taskId;
  const task = getTaskById(taskId);
  if (task) setLastValidTitle(task.id, task.title);

  renderInspector();
  document.querySelectorAll('.task-card').forEach(c => {
    c.classList.toggle('selected', c.dataset.taskId === taskId);
  });
}

export function closeInspector() {
  if (state.uiState.selectedTaskId) {
    flushTextPatch(state.uiState.selectedTaskId);
  }
  state.uiState.selectedTaskId = null;
  const panel = document.getElementById('inspector-panel');
  const backdrop = document.getElementById('inspector-backdrop');
  panel.classList.add('hidden');
  panel.classList.remove('flex');
  backdrop.classList.add('hidden');
  document.querySelectorAll('.task-card.selected').forEach(c => c.classList.remove('selected'));
}

function createSubtaskRowElement(st) {
  const row = document.createElement('div');
  row.className = 'flex items-center gap-2.5 group py-1';
  row.dataset.subtaskId = st.id;
  row.innerHTML = `
    <button type="button"
            class="m3-checkbox !w-5 !h-5 !rounded-[6px]"
            data-subtask-toggle=""
            aria-label="Toggle subtask">
      <span class="material-symbols-rounded check-icon !text-[14px]">check</span>
    </button>
    <span data-subtask-title class="flex-1 text-xs font-medium break-words"></span>
    <button type="button"
            class="w-7 h-7 rounded-full flex items-center justify-center opacity-0 group-hover:opacity-100 focus:opacity-100 hover:bg-[var(--md-sys-color-error-container)] hover:text-[var(--md-sys-color-on-error-container)] transition-all cursor-pointer"
            data-subtask-delete=""
            aria-label="Delete subtask">
      <span class="material-symbols-rounded text-[16px]">close</span>
    </button>
  `;
  patchSubtaskRowElement(row, st);
  return row;
}

function patchSubtaskRowElement(row, st) {
  row.dataset.subtaskId = st.id;
  const checkBtn = row.querySelector('[data-subtask-toggle]');
  if (checkBtn) {
    checkBtn.dataset.subtaskToggle = st.id;
    checkBtn.classList.toggle('checked', st.completed);
  }
  const titleSpan = row.querySelector('[data-subtask-title]');
  if (titleSpan) {
    if (titleSpan.textContent !== st.title) titleSpan.textContent = st.title;
    titleSpan.classList.toggle('line-through', st.completed);
    titleSpan.classList.toggle('opacity-55', st.completed);
  }
  const delBtn = row.querySelector('[data-subtask-delete]');
  if (delBtn) delBtn.dataset.subtaskDelete = st.id;
}

export function renderInspector() {
  const panel = document.getElementById('inspector-panel');
  const backdrop = document.getElementById('inspector-backdrop');
  const task = getTaskById(state.uiState.selectedTaskId);

  if (!task) {
    panel.classList.add('hidden');
    panel.classList.remove('flex');
    backdrop.classList.add('hidden');
    return;
  }

  panel.classList.remove('hidden');
  panel.classList.add('flex');
  backdrop.classList.remove('hidden');

  document.getElementById('insp-checkbox').classList.toggle('checked', task.completed);

  const starIcon = document.getElementById('insp-star-icon');
  starIcon.classList.toggle('filled', task.starred);
  starIcon.style.color = task.starred ? 'var(--md-sys-color-primary)' : 'var(--md-sys-color-on-surface-variant)';

  const titleInput = document.getElementById('insp-title');
  if (document.activeElement !== titleInput && titleInput.value !== task.title) {
    titleInput.value = task.title;
  }

  const notesInput = document.getElementById('insp-notes');
  const nextNotes = task.notes || '';
  if (document.activeElement !== notesInput && notesInput.value !== nextNotes) {
    notesInput.value = nextNotes;
  }

  const dateInput = document.getElementById('insp-date');
  const nextDate = task.dueDate || '';
  if (document.activeElement !== dateInput && dateInput.value !== nextDate) {
    dateInput.value = nextDate;
  }

  const listSelect = document.getElementById('insp-list-select');
  syncListSelectOptions(listSelect, state.data.lists, task.listId);

  const created = task.createdAt
    ? new Date(task.createdAt).toLocaleDateString(undefined, { month: 'short', day: 'numeric' })
    : 'Recently';
  const createdEl = document.getElementById('insp-created-meta');
  const createdText = `Created ${created}`;
  if (createdEl.textContent !== createdText) createdEl.textContent = createdText;

  const subtasks = task.subtasks || [];
  const doneCount = subtasks.filter(s => s.completed).length;
  const countEl = document.getElementById('insp-subtask-count');
  const countText = `${doneCount}/${subtasks.length}`;
  if (countEl.textContent !== countText) countEl.textContent = countText;

  const subListEl = document.getElementById('insp-subtasks-list');
  if (subtasks.length === 0) {
    if (!subListEl.querySelector(':scope > [data-subtask-empty]')) {
      const emptyP = document.createElement('p');
      emptyP.dataset.subtaskEmpty = '1';
      emptyP.className = 'text-xs opacity-55 py-1';
      emptyP.textContent = 'Break this task into smaller steps.';
      subListEl.replaceChildren(emptyP);
    }
  } else {
    const existingRows = new Map();
    for (const child of subListEl.children) {
      if (child.dataset && child.dataset.subtaskId) {
        existingRows.set(child.dataset.subtaskId, child);
      }
    }
    const desiredRows = subtasks.map(st => {
      let row = existingRows.get(st.id);
      if (row) {
        patchSubtaskRowElement(row, st);
        return row;
      }
      return createSubtaskRowElement(st);
    });
    reconcileOrderedChildren(subListEl, desiredRows);
  }
}

/* --------------------------------------------------------------------------
   FOCUS MODE FULL-SCREEN FROSTED POMODORO OVERLAY
   -------------------------------------------------------------------------- */
export function getNextActiveTask(excludeId = null) {
  const active = state.data.tasks.filter(t => !t.completed);
  if (active.length === 0) return null;
  if (excludeId && active.length > 1) {
    const idx = active.findIndex(t => t.id === excludeId);
    return active[(idx + 1) % active.length];
  }
  return active[0];
}

export function openFocusMode(specificTaskId = null) {
  const { uiState, data } = state;
  uiState.focusOpen = true;
  if (specificTaskId) {
    uiState.focusTaskId = specificTaskId;
  } else if (uiState.selectedTaskId && !data.tasks.find(t => t.id === uiState.selectedTaskId)?.completed) {
    uiState.focusTaskId = uiState.selectedTaskId;
  } else {
    uiState.focusTaskId = getNextActiveTask()?.id || null;
  }

  const overlay = document.getElementById('focus-overlay');
  overlay.classList.remove('hidden');
  overlay.classList.add('flex');
  renderFocusOverlay();
}

export function closeFocusMode() {
  state.uiState.focusOpen = false;
  pauseFocusTimer();
  const overlay = document.getElementById('focus-overlay');
  overlay.classList.add('hidden');
  overlay.classList.remove('flex');
}

export function renderFocusOverlay() {
  const { uiState, data } = state;
  let task = data.tasks.find(t => t.id === uiState.focusTaskId && !t.completed);
  if (!task) {
    task = getNextActiveTask();
    uiState.focusTaskId = task ? task.id : null;
  }

  const titleEl = document.getElementById('focus-task-title');
  const notesEl = document.getElementById('focus-task-notes');
  const listPill = document.getElementById('focus-task-list-pill');
  const listName = document.getElementById('focus-task-list-name');
  const listDot = document.getElementById('focus-task-dot');
  const completeBtn = document.getElementById('btn-focus-complete');

  if (task) {
    const list = getListById(task.listId);
    titleEl.textContent = task.title;
    notesEl.textContent = task.notes || 'Stay present. One step at a time.';
    listPill.classList.remove('hidden');
    listName.textContent = list ? list.name : 'Tasks';
    listDot.style.backgroundColor = list ? list.color : '#3B82F6';
    completeBtn.disabled = false;
    completeBtn.style.opacity = '1';
  } else {
    titleEl.textContent = 'All tasks completed!';
    notesEl.textContent = 'You cleared your queue. Take a breather or add a new task.';
    listPill.classList.add('hidden');
    completeBtn.disabled = true;
    completeBtn.style.opacity = '0.45';
  }

  updateFocusTimerUI();
}

export function updateFocusTimerUI() {
  const { uiState } = state;
  const m = String(Math.floor(uiState.focusSecondsLeft / 60)).padStart(2, '0');
  const s = String(uiState.focusSecondsLeft % 60).padStart(2, '0');
  document.getElementById('focus-timer-display').textContent = `${m}:${s}`;

  const circumference = 502.65;
  const progress = 1 - uiState.focusSecondsLeft / uiState.focusDurationSec;
  document.getElementById('focus-timer-ring').style.strokeDashoffset = circumference * progress;

  document.getElementById('focus-toggle-icon').textContent = uiState.focusRunning ? 'pause' : 'play_arrow';
  document.getElementById('focus-toggle-text').textContent = uiState.focusRunning ? 'Pause' : 'Start';
  document.getElementById('focus-timer-status').textContent = uiState.focusRunning
    ? 'Focusing'
    : (uiState.focusSecondsLeft < uiState.focusDurationSec ? 'Paused' : 'Ready');
}

export function startFocusTimer() {
  const { uiState } = state;
  if (uiState.focusRunning) return;
  uiState.focusRunning = true;
  updateFocusTimerUI();
  uiState.focusInterval = setInterval(() => {
    if (uiState.focusSecondsLeft > 0) {
      uiState.focusSecondsLeft--;
      updateFocusTimerUI();
    } else {
      pauseFocusTimer();
      showSnackbar('25-minute focus session complete!', false);
    }
  }, 1000);
}

export function pauseFocusTimer() {
  const { uiState } = state;
  uiState.focusRunning = false;
  clearInterval(uiState.focusInterval);
  uiState.focusInterval = null;
  updateFocusTimerUI();
}

export function resetFocusTimer() {
  pauseFocusTimer();
  state.uiState.focusSecondsLeft = state.uiState.focusDurationSec;
  updateFocusTimerUI();
}
