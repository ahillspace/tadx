const installRequired = 'Open the installed TADX Workspace Extension from Tableau Desktop.';
let authorizationPromise;

function encode(bytes) {
  return btoa(String.fromCharCode(...new Uint8Array(bytes))).replaceAll('+', '-').replaceAll('/', '_').replace(/=+$/, '');
}

async function storedKey(key) {
  const db = await new Promise((resolve, reject) => {
    const open = indexedDB.open('tadx-desktop-authorization', 1);
    open.onupgradeneeded = () => open.result.createObjectStore('keys');
    open.onsuccess = () => resolve(open.result);
    open.onerror = () => reject(open.error);
  });
  try {
    return await new Promise((resolve, reject) => {
      const tx = db.transaction('keys', key ? 'readwrite' : 'readonly');
      const store = tx.objectStore('keys');
      const request = key ? store.put(key, 'installation') : store.get('installation');
      tx.oncomplete = () => resolve(request.result);
      tx.onabort = () => reject(tx.error || new Error('Could not access the installation key.'));
    });
  } finally {
    db.close();
  }
}

async function installationAuthorization() {
  const fragment = location.hash;
  if (fragment.startsWith('#tadx=')) {
    const encoded = /^#tadx=([A-Za-z0-9_-]{43})$/.exec(fragment)?.[1];
    if (!encoded) throw new Error(installRequired);
    const bytes = Uint8Array.from(atob(encoded.replaceAll('-', '+').replaceAll('_', '/')), char => char.charCodeAt(0));
    try {
      if (encode(bytes) !== encoded) throw new Error(installRequired);
      const key = await crypto.subtle.importKey('raw', bytes, {name: 'HMAC', hash: 'SHA-256'}, false, ['sign']);
      return {key, fragment};
    } finally {
      bytes.fill(0);
    }
  }
  const key = await storedKey().catch(() => undefined);
  if (key instanceof CryptoKey && key.type === 'secret' && !key.extractable &&
      key.algorithm.name === 'HMAC' && key.algorithm.hash.name === 'SHA-256' && key.usages.includes('sign')) {
    return {key};
  }
  throw new Error(installRequired);
}

async function rememberAuthorization(authorization) {
  // Keep the installation URL usable if this profile does not provide storage.
  try {
    await storedKey(authorization.key);
    if (location.hash === authorization.fragment) {
      history.replaceState(history.state, '', location.pathname + location.search);
    }
  } catch {
    // This pane can still use its in-memory key.
  } finally {
    delete authorization.fragment;
  }
}

async function readResult(response) {
  if (!response.headers.get('content-type')?.startsWith('application/json')) {
    throw new Error((await response.text()).trim() || 'TADX did not return an operation result.');
  }
  const result = await response.json();
  if (!response.ok) throw new Error(result.error || 'The operation failed.');
  return result;
}

export async function request(method, params = {}, signal) {
  signal?.throwIfAborted();
  authorizationPromise ??= installationAuthorization().catch(error => {
    authorizationPromise = undefined;
    throw error;
  });
  const authorization = await authorizationPromise;
  signal?.throwIfAborted();
  const nonce = crypto.randomUUID().replaceAll('-', '');
  const body = JSON.stringify({method, params, issued: Math.floor(Date.now() / 1000), nonce});
  const signature = await crypto.subtle.sign('HMAC', authorization.key, new TextEncoder().encode(body));
  const response = await fetch('/api', {method: 'POST', cache: 'no-store', credentials: 'omit', redirect: 'error', signal,
    headers: {'Content-Type': 'application/json', 'X-TADX-Install-Proof': encode(signature)}, body});
  if (response.status === 401) throw new Error(installRequired);
  const result = await readResult(response);
  // Persist only a key that the helper has accepted.
  if (authorization.fragment) await (authorization.persistence ??= rememberAuthorization(authorization));
  return result;
}
