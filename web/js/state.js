import * as api from './api.js';

export const PREFS_KEY = 'tasks_expressive_prefs_v2';

export const LIST_DOT_COLORS = [
  '#3B82F6', '#10B981', '#F59E0B', '#EC4899',
  '#8B5CF6', '#EF4444', '#06B6D4', '#84CC16'
];

/* --------------------------------------------------------------------------
   DATE & STRING UTILITIES (Dynamic local dates — safe across midnight)
   -------------------------------------------------------------------------- */
export function formatDateISO(offsetDays = 0) {
  const d = new Date();
  d.setDate(d.getDate() + offsetDays);
  const yyyy = d.getFullYear();
  const mm = String(d.getMonth() + 1).padStart(2, '0');
  const dd = String(d.getDate()).padStart(2, '0');
  return `${yyyy}-${mm}-${dd}`;
}

export function getTodayISO() {
  return formatDateISO(0);
}

export function getTomorrowISO() {
  return formatDateISO(1);
}

export function getYesterdayISO() {
  return formatDateISO(-1);
}

export function isOverdue(dateStr) {
  return Boolean(dateStr && dateStr < getTodayISO());
}

export function formatHumanDate(dateStr) {
  if (!dateStr) return '';
  if (dateStr === getTodayISO()) return 'Today';
  if (dateStr === getTomorrowISO()) return 'Tomorrow';
  if (dateStr === getYesterdayISO()) return 'Yesterday';
  const [y, m, d] = dateStr.split('-').map(Number);
  return new Date(y, m - 1, d).toLocaleDateString(undefined, { month: 'short', day: 'numeric' });
}

export function generateTempId(prefix = 'tmp') {
  return `${prefix}_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 7)}`;
}

export function escapeHtml(str) {
  return String(str || '')
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;');
}

function deepClone(obj) {
  return JSON.parse(JSON.stringify(obj));
}

export function normalizeList(list) {
  return {
    id: String(list.id),
    name: String(list.name || ''),
    color: list.color || '#3B82F6',
    position: typeof list.position === 'number' ? list.position : 0,
    createdAt: list.createdAt || null
  };
}

export function normalizeSubtask(st) {
  return {
    id: String(st.id),
    taskId: st.taskId ? String(st.taskId) : undefined,
    title: String(st.title || ''),
    completed: Boolean(st.completed),
    position: typeof st.position === 'number' ? st.position : 0
  };
}

export function normalizeTask(task) {
  return {
    id: String(task.id),
    listId: String(task.listId),
    title: String(task.title || ''),
    notes: String(task.notes || ''),
    dueDate: task.dueDate ? String(task.dueDate).slice(0, 10) : '',
    starred: Boolean(task.starred),
    completed: Boolean(task.completed),
    position: typeof task.position === 'number' ? task.position : 0,
    createdAt: task.createdAt || new Date().toISOString(),
    updatedAt: task.updatedAt || task.createdAt || new Date().toISOString(),
    subtasks: Array.isArray(task.subtasks) ? task.subtasks.map(normalizeSubtask) : []
  };
}

/* --------------------------------------------------------------------------
   PREFERENCES CACHE (Anti-FOUC localStorage mirror, synced with /api/me)
   -------------------------------------------------------------------------- */
export function loadCachedPrefs() {
  try {
    const raw = localStorage.getItem(PREFS_KEY);
    if (raw) {
      const parsed = JSON.parse(raw);
      return {
        theme: ['frost', 'sage', 'terracotta', 'iris'].includes(parsed.theme) ? parsed.theme : 'frost',
        mode: ['light', 'dark'].includes(parsed.mode) ? parsed.mode : 'light',
        ambient: typeof parsed.ambient === 'boolean' ? parsed.ambient : true
      };
    }
  } catch (_) { /* ignore */ }
  return { theme: 'frost', mode: 'light', ambient: true };
}

export function saveCachedPrefs(prefs) {
  try {
    localStorage.setItem(PREFS_KEY, JSON.stringify({
      theme: prefs.theme,
      mode: prefs.mode,
      ambient: prefs.ambient
    }));
  } catch (_) { /* ignore */ }
}

/* --------------------------------------------------------------------------
   CENTRAL APPLICATION STATE
   -------------------------------------------------------------------------- */
export function createDefaultGoogleSyncState() {
  return {
    loaded: false,
    enabled: false,
    connected: false,
    status: 'disconnected', // 'disconnected' | 'connected' | 'syncing' | 'error'
    email: '',
    lastSyncedAt: null,
    lastError: '',
    lastSeenSyncedAt: null,
    actionInFlight: false
  };
}

export const state = {
  authenticated: false,
  sessionExpired: false,
  user: null,
  prefs: loadCachedPrefs(),
  googleSync: createDefaultGoogleSyncState(),
  data: {
    lists: [],
    tasks: []
  },
  uiState: {
    activeNav: 'today', // 'all' | 'today' | 'starred' | 'completed' | listId
    viewMode: 'list',   // 'list' | 'board'
    searchQuery: '',
    selectedTaskId: null,
    completedExpanded: false,
    quickAdd: {
      dueDate: getTodayISO(),
      starred: false,
      listId: ''
    },
    selectedNewListColor: LIST_DOT_COLORS[0],
    undoAction: null,
    snackbarTimer: null,
    // Focus Mode Pomodoro State
    focusOpen: false,
    focusTaskId: null,
    focusDurationSec: 25 * 60,
    focusSecondsLeft: 25 * 60,
    focusRunning: false,
    focusInterval: null
  }
};

export function resetGoogleSyncState() {
  state.googleSync = createDefaultGoogleSyncState();
}

/* --------------------------------------------------------------------------
   OPTIMISTIC ID RESOLUTION, DEBOUNCED PATCHES & RACE PROTECTION
   -------------------------------------------------------------------------- */
const tempIdPromises = new Map(); // tempId -> Promise<realId>
const resolvedIds = new Map();    // tempId -> realId
const inFlightDeletes = new Map(); // id -> Promise<void>
const pendingTextPatches = new Map(); // taskId -> { fields: { title?, notes? }, timer }
const lastValidTitles = new Map(); // taskId -> non-empty title string
const newlyAddedTaskIds = new Set(); // task IDs that should play calm single-card enter animation

let hooks = {
  renderAll: () => {},
  renderTasksStage: () => {},
  renderInspector: () => {},
  renderGoogleSyncUI: () => {},
  onEntityIdResolved: () => {},
  closeInspector: () => {},
  showSnackbar: () => {},
  hideSnackbar: () => {},
  applyTheme: () => {}
};

export function registerUIHooks(nextHooks) {
  hooks = { ...hooks, ...nextHooks };
}

export function consumeNewlyAddedTaskId(taskId) {
  if (newlyAddedTaskIds.has(taskId)) {
    newlyAddedTaskIds.delete(taskId);
    return true;
  }
  return false;
}

export function resolveEntityIdSync(id) {
  let cur = id;
  while (resolvedIds.has(cur)) {
    cur = resolvedIds.get(cur);
  }
  return cur;
}

export async function resolveEntityId(id) {
  let cur = resolveEntityIdSync(id);
  if (tempIdPromises.has(cur)) {
    cur = await tempIdPromises.get(cur);
    cur = resolveEntityIdSync(cur);
  }
  return cur;
}

function registerTempId(tempId, promise) {
  tempIdPromises.set(tempId, promise);
  promise.finally(() => {
    tempIdPromises.delete(tempId);
  });
}

export function clearPendingTimers() {
  for (const [, entry] of pendingTextPatches) {
    clearTimeout(entry.timer);
  }
  pendingTextPatches.clear();
}

export function setLastValidTitle(taskId, title) {
  if (title && title.trim()) {
    lastValidTitles.set(resolveEntityIdSync(taskId), title);
  }
}

export function getLastValidTitle(taskId) {
  return lastValidTitles.get(resolveEntityIdSync(taskId)) || '';
}

export function hydrateWorkspace(workspace) {
  const lists = Array.isArray(workspace?.lists) ? workspace.lists.map(normalizeList) : [];
  const tasks = Array.isArray(workspace?.tasks) ? workspace.tasks.map(normalizeTask) : [];

  state.data.lists = lists;
  state.data.tasks = tasks;

  lastValidTitles.clear();
  for (const t of tasks) {
    lastValidTitles.set(t.id, t.title);
  }

  if (!lists.some(l => l.id === state.uiState.quickAdd.listId)) {
    state.uiState.quickAdd.listId = lists[0]?.id || '';
  }

  const validNav = ['all', 'today', 'starred', 'completed'].includes(state.uiState.activeNav)
    || lists.some(l => l.id === state.uiState.activeNav);
  if (!validNav) {
    state.uiState.activeNav = 'today';
  }

  if (state.uiState.selectedTaskId && !tasks.some(t => t.id === state.uiState.selectedTaskId)) {
    state.uiState.selectedTaskId = null;
  }
}

/* --------------------------------------------------------------------------
   SILENT BACKGROUND WORKSPACE RECONCILIATION (for Google Tasks async sync)
   Preserves in-flight optimistic tmp_* entities, in-flight deletes, active
   inspector text edits, and scroll position.
   -------------------------------------------------------------------------- */
function isTempId(id) {
  return typeof id === 'string' && id.startsWith('tmp_');
}

export function reconcileWorkspaceSilent(workspace) {
  const serverLists = Array.isArray(workspace?.lists) ? workspace.lists.map(normalizeList) : [];
  const serverTasks = Array.isArray(workspace?.tasks) ? workspace.tasks.map(normalizeTask) : [];

  const serverListIds = new Set(serverLists.map(l => l.id));
  const pendingLocalLists = state.data.lists.filter(
    l => (isTempId(l.id) || tempIdPromises.has(l.id)) && !serverListIds.has(resolveEntityIdSync(l.id))
  );
  const mergedLists = [...serverLists, ...pendingLocalLists];

  const prevTasksById = new Map(state.data.tasks.map(t => [t.id, t]));
  const activeEl = typeof document !== 'undefined' ? document.activeElement : null;
  const editingTitleTaskId = activeEl && activeEl.id === 'insp-title'
    ? resolveEntityIdSync(state.uiState.selectedTaskId)
    : null;
  const editingNotesTaskId = activeEl && activeEl.id === 'insp-notes'
    ? resolveEntityIdSync(state.uiState.selectedTaskId)
    : null;

  const mergedServerTasks = [];
  const serverTaskIds = new Set();

  for (const srvTask of serverTasks) {
    // Do not flash back tasks that have an in-flight delete request
    if (inFlightDeletes.has(srvTask.id)) continue;

    serverTaskIds.add(srvTask.id);
    const localTask = prevTasksById.get(srvTask.id);
    if (localTask) {
      const pendingPatch = pendingTextPatches.get(srvTask.id);
      if (editingTitleTaskId === srvTask.id || (pendingPatch && 'title' in pendingPatch.fields)) {
        srvTask.title = localTask.title;
      }
      if (editingNotesTaskId === srvTask.id || (pendingPatch && 'notes' in pendingPatch.fields)) {
        srvTask.notes = localTask.notes;
      }

      // Preserve any optimistic tmp_st_* subtasks not yet persisted on server
      const serverSubIds = new Set((srvTask.subtasks || []).map(s => s.id));
      const pendingSubs = (localTask.subtasks || []).filter(
        s => (isTempId(s.id) || tempIdPromises.has(s.id)) && !serverSubIds.has(resolveEntityIdSync(s.id))
      );
      if (pendingSubs.length > 0) {
        srvTask.subtasks = [...(srvTask.subtasks || []), ...pendingSubs];
      }
    }

    mergedServerTasks.push(srvTask);
  }

  // Keep in-flight optimistic tmp_t_* tasks at the front so they never disappear mid-create
  const pendingLocalTasks = state.data.tasks.filter(
    t => (isTempId(t.id) || tempIdPromises.has(t.id))
      && !serverTaskIds.has(resolveEntityIdSync(t.id))
      && !inFlightDeletes.has(resolveEntityIdSync(t.id))
  );

  const mergedTasks = [...pendingLocalTasks, ...mergedServerTasks];

  state.data.lists = mergedLists;
  state.data.tasks = mergedTasks;

  // Refresh lastValidTitles without clobbering actively edited title
  for (const t of mergedTasks) {
    if (t.id !== editingTitleTaskId && t.title && t.title.trim()) {
      lastValidTitles.set(t.id, t.title);
    }
  }

  if (!mergedLists.some(l => l.id === state.uiState.quickAdd.listId)) {
    state.uiState.quickAdd.listId = mergedLists[0]?.id || '';
  }

  const validNav = ['all', 'today', 'starred', 'completed'].includes(state.uiState.activeNav)
    || mergedLists.some(l => l.id === state.uiState.activeNav);
  if (!validNav) {
    state.uiState.activeNav = 'today';
  }

  if (
    state.uiState.selectedTaskId &&
    !mergedTasks.some(t => t.id === state.uiState.selectedTaskId || t.id === resolveEntityIdSync(state.uiState.selectedTaskId))
  ) {
    state.uiState.selectedTaskId = null;
  }

  hooks.renderAll();
}

/* --------------------------------------------------------------------------
   COMPUTED SELECTORS
   -------------------------------------------------------------------------- */
export function getTasksForNav(navId) {
  const todayISO = getTodayISO();
  return state.data.tasks.filter(t => {
    if (navId === 'all') return true;
    if (navId === 'today') return Boolean(t.dueDate && t.dueDate <= todayISO);
    if (navId === 'starred') return t.starred;
    if (navId === 'completed') return t.completed;
    return t.listId === navId;
  });
}

export function applySearch(tasks) {
  const q = state.uiState.searchQuery.trim().toLowerCase();
  if (!q) return tasks;
  return tasks.filter(t => {
    const inTitle = t.title.toLowerCase().includes(q);
    const inNotes = (t.notes || '').toLowerCase().includes(q);
    const inSubs = (t.subtasks || []).some(s => s.title.toLowerCase().includes(q));
    return inTitle || inNotes || inSubs;
  });
}

export function getListById(listId) {
  return state.data.lists.find(l => l.id === listId) || state.data.lists[0] || null;
}

export function getTaskById(taskId) {
  if (!taskId) return null;
  const resolved = resolveEntityIdSync(taskId);
  return state.data.tasks.find(t => t.id === resolved || t.id === taskId) || null;
}

/* --------------------------------------------------------------------------
   PREFERENCES MUTATIONS (Optimistic + localStorage cache + API PATCH)
   -------------------------------------------------------------------------- */
export async function updatePrefs(patch, toastMessage = null) {
  const prev = { ...state.prefs };
  state.prefs = { ...state.prefs, ...patch };
  saveCachedPrefs(state.prefs);
  hooks.applyTheme();
  if (toastMessage) hooks.showSnackbar(toastMessage, false);

  if (!state.authenticated || state.sessionExpired) return;

  try {
    const updated = await api.patchPreferences(patch);
    if (updated) {
      state.prefs = {
        theme: updated.theme || state.prefs.theme,
        mode: updated.mode || state.prefs.mode,
        ambient: typeof updated.ambient === 'boolean' ? updated.ambient : state.prefs.ambient
      };
      saveCachedPrefs(state.prefs);
      hooks.applyTheme();
    }
  } catch (err) {
    if (err.status === 401) return;
    state.prefs = prev;
    saveCachedPrefs(state.prefs);
    hooks.applyTheme();
    hooks.showSnackbar('Could not save theme preference', false);
  }
}

/* --------------------------------------------------------------------------
   LIST MUTATIONS
   -------------------------------------------------------------------------- */
export async function addList(name, color) {
  const clean = name.trim();
  if (!clean) return;

  const prevLists = deepClone(state.data.lists);
  const prevNav = state.uiState.activeNav;
  const prevQuickList = state.uiState.quickAdd.listId;

  const tempId = generateTempId('tmp_list');
  const optimisticList = {
    id: tempId,
    name: clean,
    color: color || LIST_DOT_COLORS[0],
    position: (state.data.lists[state.data.lists.length - 1]?.position || 0) + 65536,
    createdAt: new Date().toISOString()
  };

  state.data.lists.push(optimisticList);
  state.uiState.activeNav = tempId;
  state.uiState.quickAdd.listId = tempId;
  hooks.renderAll();
  hooks.showSnackbar(`Created list "${clean}"`, false);

  const createPromise = (async () => {
    const created = normalizeList(await api.createList({ name: clean, color: optimisticList.color }));
    resolvedIds.set(tempId, created.id);
    const idx = state.data.lists.findIndex(l => l.id === tempId);
    if (idx !== -1) state.data.lists[idx] = created;
    for (const t of state.data.tasks) {
      if (t.listId === tempId) t.listId = created.id;
    }
    if (state.uiState.activeNav === tempId) state.uiState.activeNav = created.id;
    if (state.uiState.quickAdd.listId === tempId) state.uiState.quickAdd.listId = created.id;
    hooks.onEntityIdResolved('list', tempId, created.id);
    return created.id;
  })();

  registerTempId(tempId, createPromise);

  try {
    await createPromise;
  } catch (err) {
    if (err.status === 401) return;
    state.data.lists = prevLists;
    state.uiState.activeNav = prevNav;
    state.uiState.quickAdd.listId = prevQuickList;
    hooks.renderAll();
    hooks.showSnackbar('Failed to create list', false);
  }
}

/* --------------------------------------------------------------------------
   TASK MUTATIONS (Optimistic UI + Temp-ID Queueing + Soft-Delete Undo)
   -------------------------------------------------------------------------- */
export async function addTask(title, opts = null) {
  const clean = title.trim();
  if (!clean) return;

  const targetListId = (opts && opts.listId) || state.uiState.quickAdd.listId || state.data.lists[0]?.id;
  if (!targetListId) {
    hooks.showSnackbar('Create a list first before adding tasks', false);
    return;
  }

  const dueDate = opts && 'dueDate' in opts
    ? (opts.dueDate || '')
    : (state.uiState.quickAdd.dueDate || (state.uiState.activeNav === 'today' ? getTodayISO() : ''));
  const starred = opts && 'starred' in opts
    ? Boolean(opts.starred)
    : Boolean(state.uiState.quickAdd.starred || state.uiState.activeNav === 'starred');
  const tempId = generateTempId('tmp_t');

  const optimisticTask = {
    id: tempId,
    title: clean,
    notes: '',
    listId: targetListId,
    dueDate,
    starred,
    completed: false,
    position: (state.data.tasks[0]?.position || 0) - 65536,
    createdAt: new Date().toISOString(),
    updatedAt: new Date().toISOString(),
    subtasks: []
  };

  state.data.tasks.unshift(optimisticTask);
  lastValidTitles.set(tempId, clean);
  newlyAddedTaskIds.add(tempId);

  if (opts && opts.resetQuickAdd) {
    state.uiState.quickAdd.starred = false;
    if (state.uiState.activeNav !== 'today') state.uiState.quickAdd.dueDate = '';
  }

  hooks.renderAll();
  hooks.showSnackbar('Task added', false);

  const createPromise = (async () => {
    const realListId = await resolveEntityId(targetListId);
    const created = normalizeTask(await api.createTask({
      title: clean,
      listId: realListId,
      notes: '',
      dueDate: dueDate || null,
      starred
    }));

    resolvedIds.set(tempId, created.id);
    if (newlyAddedTaskIds.has(tempId)) {
      newlyAddedTaskIds.delete(tempId);
      newlyAddedTaskIds.add(created.id);
    }
    if (lastValidTitles.has(tempId)) {
      lastValidTitles.set(created.id, lastValidTitles.get(tempId));
      lastValidTitles.delete(tempId);
    }

    const existing = state.data.tasks.find(t => t.id === tempId);
    if (existing) {
      existing.id = created.id;
      existing.listId = created.listId;
      existing.position = created.position;
      existing.createdAt = created.createdAt;
      existing.updatedAt = created.updatedAt;
    }

    if (state.uiState.selectedTaskId === tempId) {
      state.uiState.selectedTaskId = created.id;
    }
    if (state.uiState.focusTaskId === tempId) {
      state.uiState.focusTaskId = created.id;
    }
    if (pendingTextPatches.has(tempId)) {
      const pending = pendingTextPatches.get(tempId);
      pendingTextPatches.delete(tempId);
      pendingTextPatches.set(created.id, pending);
    }
    if (state.uiState.undoAction) {
      state.uiState.undoAction.taskIds = state.uiState.undoAction.taskIds.map(id => (id === tempId ? created.id : id));
      for (const snapTask of state.uiState.undoAction.snapshot) {
        if (snapTask.id === tempId) snapTask.id = created.id;
      }
    }

    // Swap DOM data-task-id in place without triggering a second full re-render
    hooks.onEntityIdResolved('task', tempId, created.id);
    return created.id;
  })();

  registerTempId(tempId, createPromise);

  try {
    await createPromise;
  } catch (err) {
    if (err.status === 401) return;
    state.data.tasks = state.data.tasks.filter(t => t.id !== tempId);
    if (state.uiState.selectedTaskId === tempId) hooks.closeInspector();
    hooks.renderAll();
    hooks.showSnackbar('Failed to save new task', false);
  }
}

export async function toggleTaskComplete(taskId) {
  const task = getTaskById(taskId);
  if (!task) return;

  const prev = task.completed;
  task.completed = !prev;
  hooks.renderAll();
  if (task.completed) hooks.showSnackbar('Task completed', false);

  try {
    const realId = await resolveEntityId(task.id);
    await api.patchTask(realId, { completed: task.completed });
  } catch (err) {
    if (err.status === 401) return;
    task.completed = prev;
    hooks.renderAll();
    hooks.showSnackbar('Could not update task status', false);
  }
}

export async function toggleTaskStar(taskId) {
  const task = getTaskById(taskId);
  if (!task) return;

  const prev = task.starred;
  task.starred = !prev;
  hooks.renderAll();

  try {
    const realId = await resolveEntityId(task.id);
    await api.patchTask(realId, { starred: task.starred });
  } catch (err) {
    if (err.status === 401) return;
    task.starred = prev;
    hooks.renderAll();
    hooks.showSnackbar('Could not update star', false);
  }
}

export async function updateTaskDueDate(taskId, dueDateStr) {
  const task = getTaskById(taskId);
  if (!task) return;

  const next = dueDateStr || '';
  if (task.dueDate === next) return;

  const prev = task.dueDate;
  task.dueDate = next;
  hooks.renderAll();

  try {
    const realId = await resolveEntityId(task.id);
    await api.patchTask(realId, { dueDate: next === '' ? null : next });
  } catch (err) {
    if (err.status === 401) return;
    task.dueDate = prev;
    hooks.renderAll();
    hooks.showSnackbar('Could not update due date', false);
  }
}

export async function moveTaskToList(taskId, targetListId, showMoveToast = false) {
  const task = getTaskById(taskId);
  if (!task || task.listId === targetListId) return;

  const prevListId = task.listId;
  task.listId = targetListId;
  hooks.renderAll();
  if (showMoveToast) {
    const list = getListById(targetListId);
    if (list) hooks.showSnackbar(`Moved to ${list.name}`, false);
  }

  try {
    const [realTaskId, realListId] = await Promise.all([
      resolveEntityId(task.id),
      resolveEntityId(targetListId)
    ]);
    await api.patchTask(realTaskId, { listId: realListId });
  } catch (err) {
    if (err.status === 401) return;
    task.listId = prevListId;
    hooks.renderAll();
    hooks.showSnackbar('Could not move task', false);
  }
}

/* --------------------------------------------------------------------------
   DEBOUNCED LIVE TEXT EDITS (Inspector Title & Notes)
   -------------------------------------------------------------------------- */
export function editTaskTextLive(taskId, field, value) {
  const task = getTaskById(taskId);
  if (!task) return;

  const key = resolveEntityIdSync(task.id);
  task[field] = value;
  hooks.renderTasksStage();

  let entry = pendingTextPatches.get(key);
  if (!entry) {
    entry = { fields: {}, timer: null };
    pendingTextPatches.set(key, entry);
  }

  if (field === 'title') {
    if (value.trim() === '') {
      // Skip PATCH while blank — will restore lastValidTitle on blur if left empty
      delete entry.fields.title;
      return;
    }
    lastValidTitles.set(key, value);
    entry.fields.title = value.trim();
  } else if (field === 'notes') {
    entry.fields.notes = value;
  }

  clearTimeout(entry.timer);
  entry.timer = setTimeout(() => {
    flushTextPatch(key, { keepalive: false });
  }, 450);
}

export function handleTitleBlur(taskId) {
  const task = getTaskById(taskId);
  if (!task) return;
  const key = resolveEntityIdSync(task.id);

  if (task.title.trim() === '') {
    const restored = lastValidTitles.get(key) || 'Untitled task';
    task.title = restored;
    const titleInput = document.getElementById('insp-title');
    if (titleInput) titleInput.value = restored;
    hooks.renderTasksStage();
  }

  flushTextPatch(key, { keepalive: false });
}

export async function flushTextPatch(taskId, { keepalive = false } = {}) {
  const key = resolveEntityIdSync(taskId);
  const entry = pendingTextPatches.get(key);
  if (!entry) return;

  clearTimeout(entry.timer);
  pendingTextPatches.delete(key);

  const payload = { ...entry.fields };
  if (Object.keys(payload).length === 0) return;
  if (state.sessionExpired) return;

  if (keepalive && !tempIdPromises.has(key)) {
    api.patchTask(key, payload, { keepalive: true }).catch(() => {});
    return;
  }

  try {
    const realId = await resolveEntityId(key);
    await api.patchTask(realId, payload, { keepalive });
  } catch (err) {
    if (err.status === 401) return;
    hooks.showSnackbar('Could not save task changes', false);
  }
}

export function flushAllTextPatches({ keepalive = false } = {}) {
  const keys = Array.from(pendingTextPatches.keys());
  for (const key of keys) {
    flushTextPatch(key, { keepalive });
  }
}

/* --------------------------------------------------------------------------
   DELETE, CLEAR COMPLETED & SOFT-DELETE UNDO RESTORE
   -------------------------------------------------------------------------- */
export async function deleteTask(taskId) {
  const task = getTaskById(taskId);
  if (!task) return;

  const key = resolveEntityIdSync(task.id);
  // Cancel any pending text patch on this task
  const pending = pendingTextPatches.get(key);
  if (pending) {
    clearTimeout(pending.timer);
    pendingTextPatches.delete(key);
  }

  const snapshot = deepClone(state.data.tasks);
  state.data.tasks = state.data.tasks.filter(t => t.id !== task.id);
  if (state.uiState.selectedTaskId === task.id) hooks.closeInspector();

  const undoAction = { taskIds: [task.id], snapshot };
  state.uiState.undoAction = undoAction;

  hooks.renderAll();
  hooks.showSnackbar('Task deleted', true);

  const delPromise = (async () => {
    const realId = await resolveEntityId(task.id);
    await api.deleteTask(realId);
  })();
  inFlightDeletes.set(key, delPromise);

  try {
    await delPromise;
  } catch (err) {
    if (err.status === 401) return;
    state.data.tasks = snapshot;
    if (state.uiState.undoAction === undoAction) state.uiState.undoAction = null;
    hooks.renderAll();
    hooks.showSnackbar('Failed to delete task', false);
  } finally {
    if (inFlightDeletes.get(key) === delPromise) {
      inFlightDeletes.delete(key);
    }
  }
}

export async function clearCompletedInCurrentView() {
  const navTasks = getTasksForNav(state.uiState.activeNav);
  const completedIds = navTasks.filter(t => t.completed).map(t => t.id);
  if (completedIds.length === 0) return;

  const completedSet = new Set(completedIds);
  const snapshot = deepClone(state.data.tasks);

  for (const id of completedIds) {
    const key = resolveEntityIdSync(id);
    const pending = pendingTextPatches.get(key);
    if (pending) {
      clearTimeout(pending.timer);
      pendingTextPatches.delete(key);
    }
  }

  state.data.tasks = state.data.tasks.filter(t => !completedSet.has(t.id));
  if (completedSet.has(state.uiState.selectedTaskId)) hooks.closeInspector();

  const undoAction = { taskIds: completedIds, snapshot };
  state.uiState.undoAction = undoAction;

  hooks.renderAll();
  hooks.showSnackbar(`Cleared ${completedIds.length} completed task${completedIds.length > 1 ? 's' : ''}`, true);

  const bulkPromise = (async () => {
    const realIds = await Promise.all(completedIds.map(id => resolveEntityId(id)));
    await api.bulkDeleteTasks(realIds);
  })();
  for (const id of completedIds) {
    inFlightDeletes.set(resolveEntityIdSync(id), bulkPromise);
  }

  try {
    await bulkPromise;
  } catch (err) {
    if (err.status === 401) return;
    state.data.tasks = snapshot;
    if (state.uiState.undoAction === undoAction) state.uiState.undoAction = null;
    hooks.renderAll();
    hooks.showSnackbar('Failed to clear completed tasks', false);
  } finally {
    for (const id of completedIds) {
      const k = resolveEntityIdSync(id);
      if (inFlightDeletes.get(k) === bulkPromise) {
        inFlightDeletes.delete(k);
      }
    }
  }
}

export async function undoLastDeletion() {
  const action = state.uiState.undoAction;
  if (!action) return;

  state.uiState.undoAction = null;
  for (const id of action.taskIds) {
    newlyAddedTaskIds.add(resolveEntityIdSync(id));
  }
  state.data.tasks = action.snapshot;
  hooks.renderAll();
  hooks.hideSnackbar();

  try {
    // Wait for any in-flight delete for these IDs so restore never races ahead of delete
    const deleteWaits = action.taskIds
      .map(id => inFlightDeletes.get(resolveEntityIdSync(id)))
      .filter(Boolean);
    if (deleteWaits.length > 0) {
      await Promise.allSettled(deleteWaits);
    }

    const realIds = await Promise.all(action.taskIds.map(id => resolveEntityId(id)));
    const resp = await api.restoreTasks(realIds);
    if (resp && Array.isArray(resp.tasks)) {
      const restoredById = new Map(resp.tasks.map(t => {
        const nt = normalizeTask(t);
        return [nt.id, nt];
      }));
      let changed = false;
      state.data.tasks = state.data.tasks.map(t => {
        const next = restoredById.get(t.id);
        if (!next) return t;
        if (
          t.title !== next.title ||
          t.notes !== next.notes ||
          t.completed !== next.completed ||
          t.starred !== next.starred ||
          t.dueDate !== next.dueDate ||
          t.listId !== next.listId ||
          (t.subtasks?.length || 0) !== (next.subtasks?.length || 0)
        ) {
          changed = true;
        }
        return next;
      });
      if (changed) hooks.renderAll();
    }
  } catch (err) {
    if (err.status === 401) return;
    hooks.showSnackbar('Could not restore deleted tasks — refreshing…', false);
    try {
      const ws = await api.getWorkspace();
      hydrateWorkspace(ws);
      hooks.renderAll();
    } catch (_) { /* ignore */ }
  }
}

/* --------------------------------------------------------------------------
   SUBTASK MUTATIONS
   -------------------------------------------------------------------------- */
export async function addSubtask(taskId, title) {
  const task = getTaskById(taskId);
  const clean = title.trim();
  if (!task || !clean) return;

  task.subtasks = task.subtasks || [];
  const tempId = generateTempId('tmp_st');
  const optimisticSub = {
    id: tempId,
    taskId: task.id,
    title: clean,
    completed: false,
    position: (task.subtasks[task.subtasks.length - 1]?.position || 0) + 65536
  };

  task.subtasks.push(optimisticSub);
  hooks.renderAll();

  const createPromise = (async () => {
    const realTaskId = await resolveEntityId(task.id);
    const created = normalizeSubtask(await api.createSubtask(realTaskId, { title: clean }));
    resolvedIds.set(tempId, created.id);
    const sub = task.subtasks.find(s => s.id === tempId);
    if (sub) {
      sub.id = created.id;
      sub.taskId = created.taskId || realTaskId;
      sub.position = created.position;
    }
    hooks.onEntityIdResolved('subtask', tempId, created.id);
    return created.id;
  })();

  registerTempId(tempId, createPromise);

  try {
    await createPromise;
  } catch (err) {
    if (err.status === 401) return;
    task.subtasks = task.subtasks.filter(s => s.id !== tempId);
    hooks.renderAll();
    hooks.showSnackbar('Failed to add subtask', false);
  }
}

export async function toggleSubtask(taskId, subtaskId) {
  const task = getTaskById(taskId);
  if (!task || !task.subtasks) return;
  const sub = task.subtasks.find(s => s.id === subtaskId || s.id === resolveEntityIdSync(subtaskId));
  if (!sub) return;

  const prev = sub.completed;
  sub.completed = !prev;
  hooks.renderAll();

  try {
    const [realTaskId, realSubId] = await Promise.all([
      resolveEntityId(task.id),
      resolveEntityId(sub.id)
    ]);
    await api.patchSubtask(realTaskId, realSubId, { completed: sub.completed });
  } catch (err) {
    if (err.status === 401) return;
    sub.completed = prev;
    hooks.renderAll();
    hooks.showSnackbar('Could not update subtask', false);
  }
}

export async function deleteSubtask(taskId, subtaskId) {
  const task = getTaskById(taskId);
  if (!task || !task.subtasks) return;

  const prevSubs = deepClone(task.subtasks);
  const sub = task.subtasks.find(s => s.id === subtaskId || s.id === resolveEntityIdSync(subtaskId));
  if (!sub) return;

  task.subtasks = task.subtasks.filter(s => s.id !== sub.id);
  hooks.renderAll();

  try {
    const [realTaskId, realSubId] = await Promise.all([
      resolveEntityId(task.id),
      resolveEntityId(sub.id)
    ]);
    await api.deleteSubtask(realTaskId, realSubId);
  } catch (err) {
    if (err.status === 401) return;
    task.subtasks = prevSubs;
    hooks.renderAll();
    hooks.showSnackbar('Failed to delete subtask', false);
  }
}
