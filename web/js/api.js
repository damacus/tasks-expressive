export class ApiError extends Error {
  constructor(status, code, message) {
    super(message || `Request failed with status ${status}`);
    this.name = 'ApiError';
    this.status = status;
    this.code = code || 'unknown_error';
  }
}

let unauthorizedHandler = null;

export function setUnauthorizedHandler(fn) {
  unauthorizedHandler = fn;
}

async function request(path, options = {}) {
  const method = (options.method || 'GET').toUpperCase();
  const isMutating = method !== 'GET' && method !== 'HEAD';
  const headers = {
    Accept: 'application/json',
    ...(options.headers || {})
  };

  if (isMutating) {
    headers['X-Requested-With'] = 'fetch';
  }

  let body = options.body;
  if (body !== undefined && typeof body !== 'string') {
    headers['Content-Type'] = 'application/json';
    body = JSON.stringify(body);
  }

  const res = await fetch(path, {
    method,
    headers,
    body,
    credentials: 'same-origin',
    keepalive: Boolean(options.keepalive)
  });

  if (res.status === 401) {
    if (!options.suppressAuthHandler && typeof unauthorizedHandler === 'function') {
      unauthorizedHandler();
    }
    throw new ApiError(401, 'unauthorized', 'Authentication required');
  }

  if (res.status === 204) {
    return null;
  }

  let payload = null;
  const contentType = res.headers.get('content-type') || '';
  if (contentType.includes('application/json')) {
    try {
      payload = await res.json();
    } catch (_) {
      payload = null;
    }
  }

  if (!res.ok) {
    const errObj = payload && payload.error ? payload.error : null;
    throw new ApiError(
      res.status,
      errObj && errObj.code ? errObj.code : 'http_error',
      errObj && errObj.message ? errObj.message : `HTTP ${res.status}`
    );
  }

  return payload;
}

export function getMe() {
  return request('/api/me', { suppressAuthHandler: true });
}

export function patchPreferences(patch) {
  return request('/api/me/preferences', { method: 'PATCH', body: patch });
}

export function getWorkspace() {
  return request('/api/workspace');
}

export function createList(payload) {
  return request('/api/lists', { method: 'POST', body: payload });
}

export function patchList(id, payload) {
  return request(`/api/lists/${encodeURIComponent(id)}`, { method: 'PATCH', body: payload });
}

export function deleteList(id) {
  return request(`/api/lists/${encodeURIComponent(id)}`, { method: 'DELETE' });
}

export function createTask(payload) {
  return request('/api/tasks', { method: 'POST', body: payload });
}

export function patchTask(id, payload, opts = {}) {
  return request(`/api/tasks/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    body: payload,
    keepalive: Boolean(opts.keepalive)
  });
}

export function deleteTask(id) {
  return request(`/api/tasks/${encodeURIComponent(id)}`, { method: 'DELETE' });
}

export function bulkDeleteTasks(ids) {
  return request('/api/tasks/bulk-delete', { method: 'POST', body: { ids } });
}

export function restoreTasks(ids) {
  return request('/api/tasks/restore', { method: 'POST', body: { ids } });
}

export function createSubtask(taskId, payload) {
  return request(`/api/tasks/${encodeURIComponent(taskId)}/subtasks`, {
    method: 'POST',
    body: payload
  });
}

export function patchSubtask(taskId, subtaskId, payload) {
  return request(
    `/api/tasks/${encodeURIComponent(taskId)}/subtasks/${encodeURIComponent(subtaskId)}`,
    { method: 'PATCH', body: payload }
  );
}

export function deleteSubtask(taskId, subtaskId) {
  return request(
    `/api/tasks/${encodeURIComponent(taskId)}/subtasks/${encodeURIComponent(subtaskId)}`,
    { method: 'DELETE' }
  );
}

export function logout() {
  return request('/auth/logout', { method: 'POST', suppressAuthHandler: true });
}

export function getGoogleSyncStatus() {
  return request('/api/integrations/google/status');
}

export function triggerGoogleSync() {
  return request('/api/integrations/google/sync', { method: 'POST' });
}

export function disconnectGoogleSync() {
  return request('/api/integrations/google/disconnect', { method: 'POST' });
}
