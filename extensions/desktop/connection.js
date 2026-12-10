// Only the public half of this profile's key is copied to the CLI. The
// non-exportable private key stays in the browser and never travels in a workbook.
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
function showPairing(publicKey) {
  if (document.getElementById('pairing')) return;
  const section = document.createElement('section');
  section.id = 'pairing';
  const heading = document.createElement('h2');
  heading.textContent = 'Pair this Tableau pane';
  const label = document.createElement('label');
  label.textContent = 'Run this command in a terminal, then reload the inventory.';
  const input = document.createElement('input');
  input.readOnly = true;
  input.value = 'tadx desktop pair --key ' + publicKey;
  input.addEventListener('focus', () => input.select());
  label.append(input);
  section.append(heading, label);
  document.getElementById('directory').prepend(section);
}
export async function request(method, params = {}) {
  if (!keyPromise) keyPromise = paneKey().catch(error => { keyPromise = undefined; throw error; });
  const key = await keyPromise;
  const nonce = crypto.randomUUID().replaceAll('-', '');
  const body = JSON.stringify({method, params, issued:Math.floor(Date.now() / 1000), nonce});
  const signature = await crypto.subtle.sign({name:'ECDSA', hash:'SHA-256'}, key.privateKey, new TextEncoder().encode(body));
  const response = await fetch('/api', {method:'POST', cache:'no-store', credentials:'omit', redirect:'error',
    headers:{'Content-Type':'application/json','X-TADX-Proof':encode(signature)}, body});
  if (response.status === 401) {
    showPairing(encode(await crypto.subtle.exportKey('raw', key.publicKey)));
    throw new Error('This pane requires pairing.');
  }
  if (!response.headers.get('content-type')?.startsWith('application/json')) {
    throw new Error((await response.text()).trim() || 'TADX did not return an operation result.');
  }
  const result = await response.json();
  if (!response.ok) throw new Error(result.error || 'The operation failed.');
  document.getElementById('pairing')?.remove();
  return result;
}
