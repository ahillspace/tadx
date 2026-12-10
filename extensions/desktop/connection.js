// Only the public key is shared with the helper. The private key stays in this browser profile.
let keyPromise;
async function paneKey() {
  const db = await new Promise((resolve, reject) => {
    const open = indexedDB.open('tadx-desktop-pairing', 1);
    open.onupgradeneeded = () => open.result.createObjectStore('keys');
    open.onsuccess = () => resolve(open.result);
    open.onerror = () => reject(open.error);
  });
  try {
    // Generate outside the transaction so WebCrypto cannot let the transaction expire.
    const read = (mode, candidate) => new Promise((resolve, reject) => {
      const tx = db.transaction('keys', mode);
      const store = tx.objectStore('keys');
      const get = store.get('pane');
      let chosen;
      get.onsuccess = () => {
        chosen = get.result;
        if (!chosen && candidate) { chosen = candidate; store.add(chosen, 'pane'); }
      };
      tx.oncomplete = () => resolve(chosen);
      tx.onabort = tx.onerror = () => reject(tx.error || new Error('Could not store the pane identity.'));
    });
    const existing = await read('readonly');
    if (existing) return existing;
    const candidate = await crypto.subtle.generateKey({name:'ECDSA', namedCurve:'P-256'}, false, ['sign', 'verify']);
    return await read('readwrite', candidate);
  } finally { db.close(); }
}
function encode(bytes) {
  return btoa(String.fromCharCode(...new Uint8Array(bytes))).replaceAll('+','-').replaceAll('/','_').replace(/=+$/,'');
}
function pairingCommand(publicKey) {
  const args = ' desktop pair --key ' + publicKey;
  // The binary on PATH may predate the extension. Resolve the executable the
  // installer actually registered without sending its local path to the page.
  if (/^Win/i.test(navigator.platform)) {
    const record = "Join-Path $env:APPDATA 'tadx\\desktop\\installation.json'";
    return '& ((Get-Content -Raw -Encoding UTF8 -LiteralPath (' + record + ') | ConvertFrom-Json).executable)' + args;
  }
  if (/^Mac/i.test(navigator.platform)) {
    return '"$(/usr/bin/plutil -extract executable raw -o - "$HOME/Library/Application Support/tadx/desktop/installation.json")"' + args;
  }
  return 'tadx' + args;
}

function node(tag, text) {
  const n = document.createElement(tag);
  if (text) n.textContent = text;
  return n;
}

function clearPairing() {
  document.getElementById('pairing')?.remove();
  document.body.classList.remove('needs-pairing');
}

async function signedRequest(key, method, params, {onSigned, signal} = {}) {
  const nonce = crypto.randomUUID().replaceAll('-', '');
  const body = JSON.stringify({method, params, issued: Math.floor(Date.now() / 1000), nonce});
  const bytes = new TextEncoder().encode(body);
  const signature = await crypto.subtle.sign({name: 'ECDSA', hash: 'SHA-256'}, key.privateKey, bytes);
  if (onSigned) {
    const digest = new Uint8Array(await crypto.subtle.digest('SHA-256', bytes));
    const code = Array.from(digest.subarray(0, 4), b => b.toString(16).padStart(2, '0')).join('').toUpperCase();
    onSigned(code.slice(0, 4) + '-' + code.slice(4));
  }
  return fetch('/api', {method: 'POST', cache: 'no-store', credentials: 'omit', redirect: 'error', signal,
    headers: {'Content-Type': 'application/json', 'X-TADX-Proof': encode(signature)}, body});
}

async function readResult(response) {
  if (!response.headers.get('content-type')?.startsWith('application/json')) {
    throw new Error((await response.text()).trim() || 'TADX did not return an operation result.');
  }
  const result = await response.json();
  if (!response.ok) throw new Error(result.error || 'The operation failed.');
  return result;
}

function showPairing(key, publicKey) {
  if (document.getElementById('pairing')) return;
  const section = node('section');
  section.id = 'pairing';
  const connect = node('button', 'Connect to TADX');
  connect.type = 'button';
  connect.className = 'primary';
  const status = node('p');
  status.setAttribute('role', 'status');
  const reload = () => document.getElementById('reload')?.click();
  connect.onclick = async () => {
    connect.disabled = true;
    try {
      const response = await signedRequest(key, 'connect', {key: publicKey}, {
        onSigned(code) {
          status.replaceChildren('Match ', node('strong', code), ' in the connection dialog.');
        }
      });
      await readResult(response);
      clearPairing();
      reload();
    } catch (error) {
      status.textContent = error.message || 'Could not connect to TADX.';
      connect.disabled = false;
    }
  };
  const manual = node('details');
  const summary = node('summary', 'Connect with a command');
  const shell = /^Win/i.test(navigator.platform) ? 'PowerShell' : 'a terminal';
  const label = node('p', 'Run this command in ' + shell + '.');
  const command = pairingCommand(publicKey);
  const pre = node('pre');
  const code = node('code', command);
  pre.tabIndex = 0;
  pre.setAttribute('aria-label', 'Pairing command');
  pre.append(code);
  const copy = node('button', 'Copy command');
  copy.type = 'button';
  const copied = node('p');
  copied.setAttribute('role', 'status');
  copy.onclick = async () => {
    try {
      await navigator.clipboard.writeText(command);
    } catch {
      // Some Desktop versions restrict the asynchronous clipboard API.
      pre.focus();
      const range = document.createRange();
      range.selectNodeContents(code);
      const selection = window.getSelection();
      selection.removeAllRanges();
      selection.addRange(range);
      let success = false;
      try { success = document.execCommand('copy'); } catch { /* Keyboard copying remains available. */ }
      if (!success) {
        copied.textContent = 'Copy the selected command using your keyboard.';
        return;
      }
    }
    copied.textContent = 'Command copied.';
  };
  const done = node('button', 'I ran the command');
  done.type = 'button';
  done.onclick = reload;
  manual.append(summary, label, pre, copy, done, copied);
  section.append(node('h2', 'Connect this pane'), node('p', 'Allow Tableau Desktop to use your TADX sites and workspaces on this computer.'), connect, status, manual);
  document.body.classList.add('needs-pairing');
  document.getElementById('directory').prepend(section);
}

export async function request(method, params = {}, signal) {
  if (!keyPromise) keyPromise = paneKey().catch(error => { keyPromise = undefined; throw error; });
  const key = await keyPromise;
  const response = await signedRequest(key, method, params, {signal});
  if (response.status === 401) {
    showPairing(key, encode(await crypto.subtle.exportKey('raw', key.publicKey)));
    throw new Error('Connect the pane to use TADX.');
  }
  const result = await readResult(response);
  clearPairing();
  return result;
}
