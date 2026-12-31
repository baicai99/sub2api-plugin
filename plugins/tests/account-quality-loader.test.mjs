import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const LOADER_PATH = path.resolve(__dirname, '../account-quality/assets/loader.js');
const LOADER_SOURCE = fs.readFileSync(LOADER_PATH, 'utf8');

/**
 * Lightweight deterministic DOM + MutationObserver + Fetch harness for testing
 * the real plugins/account-quality/assets/loader.js without external npm deps.
 */
function createHarness({ fetchImpl, pathname = '/admin/accounts', hash = '' }) {
  const observers = [];
  const docListeners = new Map();
  const winListeners = new Map();
  const warnings = [];

  function notifyObservers(target, addedNodes, removedNodes) {
    for (const obs of observers) {
      if (!obs.active) continue;
      if (obs.root === target || isDescendant(obs.root, target)) {
        obs.queue.push({
          type: 'childList',
          target,
          addedNodes: addedNodes || [],
          removedNodes: removedNodes || [],
        });
        obs.scheduleFlush();
      }
    }
  }

  function isDescendant(root, node) {
    let cur = node;
    while (cur) {
      if (cur === root) return true;
      cur = cur.parentElement;
    }
    return false;
  }

  class MiniNode {
    constructor(tagName) {
      this.nodeType = tagName === '#fragment' ? 11 : 1;
      this.tagName = tagName.toUpperCase();
      this.parentElement = null;
      this.children = [];
      this.attributes = new Map();
      this._classList = new Set();
      this._innerHTML = '';
      this._textContent = '';
      this.listeners = new Map();
      this.style = {};
      this.disabled = false;
      this.checked = false;
      this.value = '';
    }

    get isConnected() {
      return this === document.body || this === document.head || isDescendant(document.body, this) || isDescendant(document.head, this);
    }

    get className() {
      return Array.from(this._classList).join(' ');
    }
    set className(val) {
      this._classList = new Set(String(val || '').split(/\s+/).filter(Boolean));
      this.attributes.set('class', this.className);
    }

    get id() {
      return this.attributes.get('id') || '';
    }
    set id(val) {
      this.attributes.set('id', String(val || ''));
    }

    get classList() {
      const self = this;
      return {
        add: (...cls) => cls.forEach((c) => c && self._classList.add(c)),
        remove: (...cls) => cls.forEach((c) => self._classList.delete(c)),
        toggle: (c, force) => {
          if (force === undefined) {
            if (self._classList.has(c)) self._classList.delete(c);
            else self._classList.add(c);
          } else if (force) {
            self._classList.add(c);
          } else {
            self._classList.delete(c);
          }
        },
        contains: (c) => self._classList.has(c),
      };
    }

    get firstChild() {
      return this.children[0] || null;
    }
    get lastElementChild() {
      return this.children[this.children.length - 1] || null;
    }
    get previousElementSibling() {
      if (!this.parentElement) return null;
      const idx = this.parentElement.children.indexOf(this);
      return idx > 0 ? this.parentElement.children[idx - 1] : null;
    }
    get nextSibling() {
      if (!this.parentElement) return null;
      const idx = this.parentElement.children.indexOf(this);
      return idx >= 0 && idx < this.parentElement.children.length - 1 ? this.parentElement.children[idx + 1] : null;
    }
    getBoundingClientRect() {
      return { top: 100, left: 100, right: 220, bottom: 130, width: 120, height: 30 };
    }

    setAttribute(k, v) {
      const key = String(k);
      const val = String(v);
      this.attributes.set(key, val);
      if (key === 'class') this.className = val;
    }
    getAttribute(k) {
      return this.attributes.has(k) ? this.attributes.get(k) : null;
    }
    hasAttribute(k) {
      return this.attributes.has(k);
    }
    removeAttribute(k) {
      this.attributes.delete(k);
    }

    appendChild(child) {
      if (child.nodeType === 11) {
        const moved = child.children.slice();
        child.children = [];
        for (const n of moved) {
          n.parentElement = this;
          this.children.push(n);
        }
        notifyObservers(this, moved, []);
        return child;
      }
      if (child.parentElement) child.remove();
      child.parentElement = this;
      this.children.push(child);
      notifyObservers(this, [child], []);
      return child;
    }

    insertBefore(child, refNode) {
      if (!refNode) return this.appendChild(child);
      const idx = this.children.indexOf(refNode);
      if (idx === -1) return this.appendChild(child);
      if (child.nodeType === 11) {
        const moved = child.children.slice();
        child.children = [];
        for (let i = 0; i < moved.length; i++) {
          moved[i].parentElement = this;
          this.children.splice(idx + i, 0, moved[i]);
        }
        notifyObservers(this, moved, []);
        return child;
      }
      if (child.parentElement) child.remove();
      child.parentElement = this;
      this.children.splice(idx, 0, child);
      notifyObservers(this, [child], []);
      return child;
    }

    remove() {
      if (!this.parentElement) return;
      const parent = this.parentElement;
      const idx = parent.children.indexOf(this);
      if (idx !== -1) parent.children.splice(idx, 1);
      this.parentElement = null;
      notifyObservers(parent, [], [this]);
    }

    get innerHTML() {
      return this._innerHTML;
    }
    set innerHTML(html) {
      const removed = this.children.slice();
      for (const oldChild of removed) {
        oldChild.parentElement = null;
      }
      this.children = [];
      this._innerHTML = String(html || '');
      this._textContent = this._innerHTML.replace(/<[^>]+>/g, ' ').replace(/\s+/g, ' ').trim();
      // R8 controls use the same event delegation as the real settings panel.
      if (/data-fin-|data-route-/.test(this._innerHTML)) {
        for (const [, tag, attrs] of this._innerHTML.matchAll(/<(button|input|div)\b([^>]*(?:data-fin-|data-route-|data-s2p-alert-|data-s2p-sp-save|s2p-aq-fin-save-hint)[^>]*)>/g)) {
          const el = new MiniNode(tag);
          for (const [, name, value] of attrs.matchAll(/([\w-]+)="([^"]*)"/g)) el.setAttribute(name,value);
          if (attrs.includes('data-fin-legend')) el.setAttribute('data-fin-legend','');
          el.className = el.getAttribute('class') || '';
          el.disabled = /\sdisabled\b/.test(attrs);
          el.value = el.getAttribute('value') || '';
          el.parentElement = this;
          this.children.push(el);
        }
      }
      // Materialize actual R6 controls for delegated events and in-place slot updates.
      if (/data-s2p-(itv-|r10-|wi-slot|audit-account|audit-trigger|audit-search|audit-clear-account)/.test(this._innerHTML)) {
        for (const [, tag, attrs] of this._innerHTML.matchAll(/<(button|input|textarea|span|div)\b([^>]* data-s2p-(?:itv-|r10-|sp-field="scoring\.anti_noise_v2\.|wi-slot|rb-preview-row|grp-pin-id|audit-|sched-tab)[^>]*)>/g)) {
          const el = new MiniNode(tag);
          for (const [, name, value] of attrs.matchAll(/([\w-]+)="([^"]*)"/g)) el.setAttribute(name, value);
          el.disabled = /\sdisabled\b/.test(attrs);
          if (attrs.includes('data-s2p-wi-slot')) el.setAttribute('data-s2p-wi-slot','');
          el.checked = /\schecked\b/.test(attrs);
          el.value = el.getAttribute('value') || '';
          el.focus = () => { document.activeElement = el; };
          el.parentElement = this;
          this.children.push(el);
        }
      }
      // Parse key nested elements that loader.js queries inside toolbar / cells
      if (this._innerHTML.includes('data-s2p-summary-group="1"')) {
        const summaryEl = new MiniNode('div');
        summaryEl.setAttribute('data-s2p-summary-group', '1');
        summaryEl.parentElement = this;
        const m = this._innerHTML.match(/data-s2p-summary-group="1"[^>]*>([\s\S]*?)<\/div>/);
        if (m) summaryEl._innerHTML = m[1];
        this.children.push(summaryEl);
      }
      if (this._innerHTML.includes('id="s2p-diag-pill-btn"')) {
        const dpBtn = new MiniNode('button');
        dpBtn.id = 's2p-diag-pill-btn';
        dpBtn.setAttribute('id', 's2p-diag-pill-btn');
        dpBtn.setAttribute('data-s2p-action', 'diag-popover');
        dpBtn.focus = () => { document.activeElement = dpBtn; };
        dpBtn.parentElement = this;
        this.children.push(dpBtn);
      }
      if (this._innerHTML.includes('data-s2p-diag-close="1"')) {
        const dcBtn = new MiniNode('button');
        dcBtn.setAttribute('data-s2p-diag-close', '1');
        dcBtn.focus = () => { document.activeElement = dcBtn; };
        dcBtn.parentElement = this;
        this.children.push(dcBtn);
      }
      if (this._innerHTML.includes('data-s2p-refresh-btn="1"')) {
        const btn = new MiniNode('button');
        btn.setAttribute('data-s2p-refresh-btn', '1');
        btn.parentElement = this;
        const ico = new MiniNode('span');
        ico.className = 's2p-aq-refresh-ico';
        ico.parentElement = btn;
        const lbl = new MiniNode('span');
        lbl.setAttribute('data-s2p-refresh-label', '1');
        lbl.parentElement = btn;
        btn.children.push(ico, lbl);
        this.children.push(btn);
      }
      if (this._innerHTML.includes('data-s2p-cell-retry="1"')) {
        const rbtn = new MiniNode('button');
        rbtn.setAttribute('data-s2p-cell-retry', '1');
        rbtn.className = 's2p-aq-cell-retry-btn';
        rbtn.parentElement = this;
        this.children.push(rbtn);
      }
      // Parse sched panel interactive subtrees (search input, search meta, results container, custom date inputs)
      const searchM = this._innerHTML.match(/<input[^>]*data-s2p-sched-search="([^"]+)"[^>]*>/);
      if (searchM) {
        const tabKey = searchM[1];
        const inp = new MiniNode('input');
        inp.setAttribute('data-s2p-sched-search', tabKey);
        const valM = searchM[0].match(/value="([^"]*)"/);
        inp.value = valM ? valM[1] : '';
        inp.focus = () => { document.activeElement = inp; };
        inp.setSelectionRange = () => {};
        inp.parentElement = this;
        this.children.push(inp);

        const metaEl = new MiniNode('div');
        metaEl.setAttribute('data-s2p-search-meta', tabKey);
        const metaRe = new RegExp(`data-s2p-search-meta="${tabKey}"[^>]*>([\\s\\S]*?)<\\/div>\\s*<\\/div>`);
        const metaM = this._innerHTML.match(metaRe);
        if (metaM) metaEl._innerHTML = metaM[1];
        metaEl.parentElement = this;
        this.children.push(metaEl);

        const resEl = new MiniNode('div');
        resEl.setAttribute('data-s2p-sched-results', tabKey);
        const resIdx = this._innerHTML.indexOf(`data-s2p-sched-results="${tabKey}"`);
        if (resIdx !== -1) {
          const gtIdx = this._innerHTML.indexOf('>', resIdx);
          if (gtIdx !== -1) resEl._innerHTML = this._innerHTML.slice(gtIdx + 1);
        }
        resEl.parentElement = this;
        this.children.push(resEl);
      }
      if (this._innerHTML.includes('id="s2p-grp-topology-band"')) {
        const bandEl = new MiniNode('section');
        bandEl.id = 's2p-grp-topology-band';
        bandEl.setAttribute('id', 's2p-grp-topology-band');
        bandEl.className = 's2p-aq-grp-band';
        bandEl.scrollIntoView = () => {
          bandEl._scrolled = true;
          document._lastScrolledBandId = bandEl.id;
        };
        bandEl.focus = () => { bandEl._focused = true; };
        bandEl.parentElement = this;
        this.children.push(bandEl);
      }
      if (this._innerHTML.includes('data-s2p-grp-active-filter-slot="1"')) {
        const slotEl = new MiniNode('div');
        slotEl.setAttribute('data-s2p-grp-active-filter-slot', '1');
        slotEl.parentElement = this;
        this.children.push(slotEl);
      }
      if (this._innerHTML.includes('data-s2p-fin-viewbar-slot="1"')) {
        const vbSlot = new MiniNode('div');
        vbSlot.setAttribute('data-s2p-fin-viewbar-slot', '1');
        const vbM = this._innerHTML.match(/data-s2p-fin-viewbar-slot="1"[^>]*>([\s\S]*?)<\/div>\s*<div class="s2p-aq-search-bar"/);
        if (vbM) vbSlot._innerHTML = vbM[1];
        vbSlot.parentElement = this;
        this.children.push(vbSlot);
      }
      if (this._innerHTML.includes('data-s2p-fin-export-slot="1"')) {
        const expSlot = new MiniNode('div');
        expSlot.setAttribute('data-s2p-fin-export-slot', '1');
        expSlot.className = 's2p-aq-fin-export-wrap';
        const expIdx = this._innerHTML.indexOf('data-s2p-fin-export-slot="1"');
        const expGt = expIdx !== -1 ? this._innerHTML.indexOf('>', expIdx) : -1;
        if (expGt !== -1) {
          const expEnd = this._innerHTML.indexOf('</div></div>', expGt);
          if (expEnd !== -1) expSlot._innerHTML = this._innerHTML.slice(expGt + 1, expEnd);
        }
        expSlot.parentElement = this;
        this.children.push(expSlot);
      }
      if (this._innerHTML.includes('id="s2p-fin-export-btn"')) {
        const expBtn = new MiniNode('button');
        expBtn.id = 's2p-fin-export-btn';
        expBtn.setAttribute('id', 's2p-fin-export-btn');
        expBtn.setAttribute('data-s2p-fin-export-toggle', '1');
        expBtn.focus = () => { document.activeElement = expBtn; };
        expBtn.parentElement = this;
        this.children.push(expBtn);
      }
      if (this._innerHTML.includes('id="s2p-fin-export-menu"')) {
        const expMenu = new MiniNode('div');
        expMenu.id = 's2p-fin-export-menu';
        expMenu.setAttribute('id', 's2p-fin-export-menu');
        expMenu.parentElement = this;
        const miRe = /<button[^>]*role="menuitem"[^>]*>/g;
        let mm;
        while ((mm = miRe.exec(this._innerHTML))) {
          const mi = new MiniNode('button');
          mi.setAttribute('role', 'menuitem');
          const tM = mm[0].match(/data-s2p-fin-export-type="([^"]+)"/);
          if (tM) mi.setAttribute('data-s2p-fin-export-type', tM[1]);
          mi.disabled = /\bdisabled\b/.test(mm[0]);
          mi.focus = () => { document.activeElement = mi; };
          mi.parentElement = expMenu;
          expMenu.children.push(mi);
        }
        this.children.push(expMenu);
      }
      if (this._innerHTML.includes('data-s2p-fin-toast-slot="1"')) {
        const toastSlot = new MiniNode('div');
        toastSlot.setAttribute('data-s2p-fin-toast-slot', '1');
        toastSlot.parentElement = this;
        this.children.push(toastSlot);
      }
      const startInM = this._innerHTML.match(/<input[^>]*data-s2p-period-start-input="1"[^>]*>/);
      if (startInM) {
        const sInp = new MiniNode('input');
        sInp.setAttribute('data-s2p-period-start-input', '1');
        const svM = startInM[0].match(/value="([^"]*)"/);
        sInp.value = svM ? svM[1] : '';
        sInp.parentElement = this;
        this.children.push(sInp);
      }
      const endInM = this._innerHTML.match(/<input[^>]*data-s2p-period-end-input="1"[^>]*>/);
      if (endInM) {
        const eInp = new MiniNode('input');
        eInp.setAttribute('data-s2p-period-end-input', '1');
        const evM = endInM[0].match(/value="([^"]*)"/);
        eInp.value = evM ? evM[1] : '';
        eInp.parentElement = this;
        this.children.push(eInp);
      }
      if (this._innerHTML.includes('data-s2p-config-form="1"')) {
        const formEl = new MiniNode('form');
        formEl.setAttribute('data-s2p-config-form', '1');
        formEl.elements = {};
        const inputRe = /<(input|select)\b([^>]*)>/g;
        let fm;
        while ((fm = inputRe.exec(this._innerHTML))) {
          const tag = fm[1];
          const attrs = fm[2];
          const nameM = attrs.match(/name="([^"]+)"/);
          if (!nameM) continue;
          const fieldName = nameM[1];
          const node = new MiniNode(tag);
          node.setAttribute('name', fieldName);
          const typeM = attrs.match(/type="([^"]+)"/);
          if (typeM && typeM[1] === 'checkbox') {
            node.checked = /\bchecked\b/.test(attrs);
          } else if (tag === 'select') {
            const selRe = new RegExp(`<select[^>]*name="${fieldName}"[^>]*>([\\s\\S]*?)<\\/select>`);
            const selM = this._innerHTML.match(selRe);
            const optM = selM && selM[1].match(/<option[^>]*value="([^"]+)"[^>]*selected/);
            node.value = optM ? optM[1] : '1h';
          } else {
            const valM = attrs.match(/value="([^"]*)"/);
            node.value = valM ? valM[1] : '';
          }
          node.parentElement = formEl;
          formEl.elements[fieldName] = node;
          formEl.children.push(node);
        }
        formEl.parentElement = this;
        this.children.push(formEl);
      }
      notifyObservers(this, this.children.slice(), removed);
    }

    get textContent() {
      if (this._textContent) return this._textContent;
      return this.children.map((c) => c.textContent).join(' ');
    }
    set textContent(val) {
      this._textContent = String(val || '');
      notifyObservers(this, [], []);
    }

    matches(selector) {
      const parts = selector.split(',').map((s) => s.trim()).filter(Boolean);
      return parts.some((sel) => matchSingleSelector(this, sel));
    }

    closest(selector) {
      let cur = this;
      while (cur) {
        if (cur.matches(selector)) return cur;
        cur = cur.parentElement;
      }
      return null;
    }

    contains(node) {
      return isDescendant(this, node);
    }

    querySelectorAll(selector) {
      const out = [];
      const walk = (node) => {
        for (const ch of node.children) {
          if (matchComplexSelector(ch, selector, this)) out.push(ch);
          walk(ch);
        }
      };
      walk(this);
      return out;
    }

    querySelector(selector) {
      return this.querySelectorAll(selector)[0] || null;
    }

    addEventListener(type, fn) {
      if (!this.listeners.has(type)) this.listeners.set(type, []);
      this.listeners.get(type).push(fn);
    }
    removeEventListener(type, fn) {
      const arr = this.listeners.get(type);
      if (!arr) return;
      const idx = arr.indexOf(fn);
      if (idx !== -1) arr.splice(idx, 1);
    }
    dispatchEvent(evt) {
      evt.target = evt.target || this;
      evt.stopPropagation = evt.stopPropagation || (() => { evt._stopped = true; });
      const arr = this.listeners.get(evt.type) || [];
      for (const fn of arr.slice()) fn(evt);
    }
  }

  function matchSingleSelector(el, sel) {
    if (!el || el.nodeType !== 1) return false;
    let rest = sel;
    // Tag prefix
    const tagM = rest.match(/^([a-zA-Z0-9_-]+)/);
    if (tagM) {
      if (el.tagName !== tagM[1].toUpperCase()) return false;
      rest = rest.slice(tagM[0].length);
    }
    // #id
    const idRe = /#([a-zA-Z0-9_-]+)/g;
    let m;
    while ((m = idRe.exec(rest))) {
      if (el.id !== m[1]) return false;
    }
    rest = rest.replace(idRe, '');
    // [attr="val"] or [attr*="val"] or [attr]
    const attrRe = /\[([^\]=*~|^$]+)(?:(\*?=)"([^"]*)")?\]/g;
    while ((m = attrRe.exec(rest))) {
      const [, name, op, expected] = m;
      const actual = el.getAttribute(name);
      if (op === '=') {
        if (actual !== expected) return false;
      } else if (op === '*=') {
        if (!actual || !actual.includes(expected)) return false;
      } else {
        if (actual === null) return false;
      }
    }
    rest = rest.replace(attrRe, '');
    // .class
    const clsRe = /\.([a-zA-Z0-9_-]+)/g;
    while ((m = clsRe.exec(rest))) {
      if (!el.classList.contains(m[1])) return false;
    }
    return true;
  }

  function matchComplexSelector(el, selector, root) {
    const groups = selector.split(',').map((s) => s.trim()).filter(Boolean);
    for (const grp of groups) {
      const tokens = grp.split(/\s+/).filter(Boolean);
      if (tokens.length === 1) {
        if (matchSingleSelector(el, tokens[0])) return true;
      } else if (tokens.length === 2) {
        if (matchSingleSelector(el, tokens[1])) {
          let p = el.parentElement;
          while (p && p !== root?.parentElement) {
            if (matchSingleSelector(p, tokens[0])) return true;
            p = p.parentElement;
          }
        }
      }
    }
    return false;
  }

  class MiniMutationObserver {
    constructor(cb) {
      this.cb = cb;
      this.active = false;
      this.root = null;
      this.queue = [];
      this.flushing = false;
      observers.push(this);
    }
    observe(root) {
      this.root = root;
      this.active = true;
    }
    disconnect() {
      this.active = false;
      this.queue = [];
    }
    scheduleFlush() {
      if (this.flushing) return;
      this.flushing = true;
      queueMicrotask(() => {
        this.flushing = false;
        if (!this.active || this.queue.length === 0) return;
        const batch = this.queue.splice(0, this.queue.length);
        this.cb(batch, this);
      });
    }
  }

  const documentElement = new MiniNode('html');
  const head = new MiniNode('head');
  const body = new MiniNode('body');
  const storage = new Map([['auth_token', 'test-admin-jwt']]);

  const document = {
    documentElement,
    head,
    body,
    hidden: false,
    readyState: 'complete',
    currentScript: { src: 'http://127.0.0.1:8098/plugins/account-quality/assets/loader.js?v=test' },
    createElement: (tag) => new MiniNode(tag),
    createDocumentFragment: () => new MiniNode('#fragment'),
    querySelector: (sel) => body.querySelector(sel) || head.querySelector(sel),
    querySelectorAll: (sel) => [...body.querySelectorAll(sel), ...head.querySelectorAll(sel)],
    addEventListener: (type, fn) => {
      if (!docListeners.has(type)) docListeners.set(type, []);
      docListeners.get(type).push(fn);
    },
    removeEventListener: (type, fn) => {
      const arr = docListeners.get(type);
      if (!arr) return;
      const idx = arr.indexOf(fn);
      if (idx !== -1) arr.splice(idx, 1);
    },
    dispatchClick: (target) => {
      const evt = { type: 'click', target, stopPropagation() {}, preventDefault() {} };
      for (const fn of (docListeners.get('click') || []).slice()) fn(evt);
    },
    dispatchMouseOver: (target) => {
      const evt = { type: 'mouseover', target, stopPropagation() {} };
      for (const fn of (docListeners.get('mouseover') || []).slice()) fn(evt);
    },
    dispatchKeyDown: (key) => {
      const evt = { type: 'keydown', key, stopPropagation() {}, preventDefault() { evt.defaultPrevented = true; } };
      for (const fn of (docListeners.get('keydown') || []).slice()) fn(evt);
      return evt;
    },
  };

  let nextRafId = 1;
  const rafTimers = new Map();
  let syncCallsCount = 0;
  const blobDownloads = [];
  const createdBlobUrls = [];
  const revokedBlobUrls = [];

  const origCreateElement = document.createElement;
  document.createElement = (tag) => {
    const node = origCreateElement(tag);
    if (String(tag).toLowerCase() === 'a') {
      node.click = () => {
        blobDownloads.push({
          href: node.href || '',
          download: node.getAttribute('download') || '',
        });
      };
    }
    return node;
  };

  const windowObj = {
    document,
    innerWidth: 1440,
    innerHeight: 900,
    location: { pathname, search: '', hash, assign() {} },
    history: { state: null, pushState() {}, replaceState() {} },
    localStorage: {
      getItem: (k) => (storage.has(k) ? storage.get(k) : null),
      setItem: (k, v) => storage.set(k, String(v)),
    },
    URL: {
      createObjectURL: (blob) => {
        const u = `blob:mock-${createdBlobUrls.length + 1}`;
        createdBlobUrls.push({ url: u, blob });
        return u;
      },
      revokeObjectURL: (u) => {
        revokedBlobUrls.push(u);
      },
    },
    fetch: (url, opts) => fetchImpl(url, opts),
    AbortController,
    MutationObserver: MiniMutationObserver,
    setTimeout,
    clearTimeout,
    setInterval,
    clearInterval,
    requestAnimationFrame: (cb) => {
      const id = nextRafId++;
      syncCallsCount++;
      const t = setTimeout(() => {
        rafTimers.delete(id);
        cb(Date.now());
      }, 16);
      rafTimers.set(id, t);
      return id;
    },
    cancelAnimationFrame: (id) => {
      const t = rafTimers.get(id);
      if (t) {
        clearTimeout(t);
        rafTimers.delete(id);
      }
    },
    addEventListener: (type, fn) => {
      if (!winListeners.has(type)) winListeners.set(type, []);
      winListeners.get(type).push(fn);
    },
    removeEventListener: (type, fn) => {
      const arr = winListeners.get(type);
      if (!arr) return;
      const idx = arr.indexOf(fn);
      if (idx !== -1) arr.splice(idx, 1);
    },
  };
  windowObj.window = windowObj;

  // Build native Sub2API accounts table container
  const scrollContainer = document.createElement('div');
  scrollContainer.className = 'table-scroll-container';
  const table = document.createElement('table');
  const thead = document.createElement('thead');
  const theadTr = document.createElement('tr');
  const thName = document.createElement('th');
  thName.textContent = '名称';
  const thActions = document.createElement('th');
  thActions.textContent = '操作';
  theadTr.appendChild(thName);
  theadTr.appendChild(thActions);
  thead.appendChild(theadTr);
  const tbody = document.createElement('tbody');
  table.appendChild(thead);
  table.appendChild(tbody);
  scrollContainer.appendChild(table);
  body.appendChild(scrollContainer);

  function setAccountRows(accounts) {
    for (const ch of tbody.children.slice()) ch.remove();
    for (const acc of accounts) {
      const tr = document.createElement('tr');
      tr.setAttribute('data-row-id', String(acc.id));
      const tdName = document.createElement('td');
      const span = document.createElement('span');
      span.className = 'font-medium';
      span.textContent = acc.name;
      tdName.appendChild(span);
      const tdActions = document.createElement('td');
      tdActions.textContent = '编辑';
      tr.appendChild(tdName);
      tr.appendChild(tdActions);
      tbody.appendChild(tr);
    }
  }

  function boot() {
    const sandbox = {
      window: windowObj,
      navigator: windowObj.navigator || (windowObj.navigator = {}),
      document,
      console: {
        warn: (...args) => warnings.push(args),
        log: () => {},
        error: (...args) => warnings.push(args),
      },
      AbortController,
      Blob: typeof Blob !== 'undefined' ? Blob : class MockBlob { constructor(parts) { this.parts = parts; this.size = String(parts).length; } },
      MutationObserver: MiniMutationObserver,
      Map,
      Set,
      Promise,
      Date,
      Math,
      JSON,
      Number,
      String,
      Boolean,
      Array,
      Object,
      Error,
      RegExp,
      parseInt,
      parseFloat,
      isNaN,
      isFinite,
      encodeURIComponent,
      setTimeout,
      clearTimeout,
      setInterval,
      clearInterval,
    };
    vm.runInNewContext(LOADER_SOURCE, sandbox, { filename: 'loader.js' });
  }

  function teardown() {
    if (windowObj.__SUB2API_PLUGINS__) {
      windowObj.__SUB2API_PLUGINS__.unmountAll();
    }
    for (const t of rafTimers.values()) clearTimeout(t);
    rafTimers.clear();
  }

  function mountSettingsHostDOM() {
    const container = document.createElement('div');
    container.className = 'mx-auto max-w-6xl space-y-6';
    const form = document.createElement('form');
    form.className = 'space-y-6';
    const tabsShell = document.createElement('div');
    tabsShell.className = 'settings-tabs-shell';
    const tabsEl = document.createElement('div');
    tabsEl.className = 'settings-tabs';
    const nativeTab = document.createElement('button');
    nativeTab.className = 'settings-tab settings-tab-active';
    tabsEl.appendChild(nativeTab);
    tabsShell.appendChild(tabsEl);
    form.appendChild(tabsShell);
    container.appendChild(form);
    body.appendChild(container);
    return { container, form, tabsEl };
  }

  return {
    window: windowObj,
    document,
    tbody,
    warnings,
    setAccountRows,
    mountSettingsHostDOM,
    boot,
    teardown,
    docListeners, winListeners,
    getRafCount: () => syncCallsCount,
    blobDownloads,
    createdBlobUrls,
    revokedBlobUrls,
  };
}

function jsonResponse(payload, status = 200) {
  return {
    ok: status >= 200 && status < 300,
    status,
    text: async () => JSON.stringify(payload),
  };
}

const wait = (ms) => new Promise((r) => setTimeout(r, ms));

test('Scenario 1 & 2: Late-rendered 50 rows do NOT starve debounce; active + idle + omitted IDs exit skeleton and update toolbar counts', async () => {
  const batchCalls = [];
  const h = createHarness({
    fetchImpl: async (url, opts) => {
      if (url.endsWith('/config')) {
        return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 30 } });
      }
      if (url.endsWith('/metrics/batch')) {
        const body = JSON.parse(opts.body);
        batchCalls.push(body);
        const items = {};
        for (const id of body.account_ids) {
          if (id === 120) {
            // Healthy with real TTFT
            items[String(id)] = {
              account_id: id,
              health_grade: 'healthy',
              health_score: 94,
              total_requests: 50,
              success_count: 50,
              error_count: 0,
              error_rate_pct: 0,
              success_rate_pct: 100,
              ttft_sample_count: 50,
              ttft_avg_ms: 820,
              ttft_p50_ms: 750,
              ttft_p95_ms: 1400,
              dynamic_score: 94.5,
              current_priority: 1,
              projected_priority: 1,
              priority_delta: 0,
            };
          } else if (id === 121) {
            // Unhealthy with auth error
            items[String(id)] = {
              account_id: id,
              health_grade: 'unhealthy',
              health_score: 15,
              total_requests: 12,
              success_count: 6,
              error_count: 6,
              error_auth_count: 2,
              error_rate_pct: 50,
              success_rate_pct: 50,
              ttft_sample_count: 6,
              ttft_avg_ms: 1100,
              ttft_p50_ms: 1000,
              ttft_p95_ms: 2100,
              dynamic_score: 15,
              current_priority: 1,
              projected_priority: 982,
              priority_delta: 981,
            };
          } else if (id === 169) {
            // Intentionally OMITTED from backend items to verify idle fallback!
            continue;
          } else {
            // Zero-sample idle account
            items[String(id)] = {
              account_id: id,
              health_grade: 'idle',
              health_score: null,
              health_reasons: ['no_traffic'],
              total_requests: 0,
              success_count: 0,
              error_count: 0,
              error_rate_pct: null,
              success_rate_pct: null,
              ttft_sample_count: 0,
            };
          }
        }
        return jsonResponse({
          code: 0,
          data: {
            window: body.window,
            generated_at: '2026-11-25T03:00:00Z',
            data_completeness: { ops_monitoring_enabled: true, warning: '' },
            items,
          },
        });
      }
      return jsonResponse({ code: 0, data: {} });
    },
  });

  try {
    // Boot BEFORE Vue renders any rows (reproduces exact prod timing where /config beats /accounts!)
    h.boot();
    await wait(30);
    assert.equal(batchCalls.length, 0, 'no batch call while table is empty');

    // Now Vue renders 50 rows (120..169)
    const rows = Array.from({ length: 50 }, (_, i) => ({ id: 120 + i, name: `pro-acc-${120 + i}` }));
    h.setAccountRows(rows);

    // Wait 250ms: if Bug #1 existed, debounce would be starved forever at 60 FPS!
    await wait(250);
    assert.equal(batchCalls.length, 1, 'should fire exactly 1 batch fetch within 250ms');
    assert.equal(batchCalls[0].account_ids.length, 50);

    // Verify zero skeleton cells remain across all 50 rows (including omitted id 169)
    for (const tr of h.tbody.children) {
      const injected = tr.querySelectorAll('td[data-s2p-plugin="account-quality"]');
      assert.equal(injected.length, 5);
      for (const td of injected) {
        assert.equal(td.innerHTML.includes('s2p-aq-skeleton'), false, `row ${tr.getAttribute('data-row-id')} still stuck in skeleton!`);
      }
    }

    // Verify active healthy row (120) renders real TTFT & score
    const row120 = h.tbody.children[0];
    assert.match(row120.querySelector('td[data-s2p-col="ttft"]').innerHTML, /750ms/);
    assert.match(row120.querySelector('td[data-s2p-col="tps"]').innerHTML, /无有效文本样本/);
    assert.match(row120.querySelector('td[data-s2p-col="status"]').innerHTML, /健康/);
    assert.match(row120.querySelector('td[data-s2p-col="cache"]').innerHTML, /无缓存数据/);

    // Verify idle row (122) AND omitted row (169) render 无流量 + 窗口内无请求
    const row122 = h.tbody.children[2];
    for (const row of [h.tbody.children[1], row122]) {
      assert.doesNotMatch(row.querySelector('td[data-s2p-col="status"]').innerHTML, /评分（当前窗口 · 不含缓存）/);
    }
    const row169 = h.tbody.children[49];
    assert.match(row122.querySelector('td[data-s2p-col="status"]').innerHTML, /s2p-aq-badge-idle/);
    assert.match(row122.querySelector('td[data-s2p-col="status"]').innerHTML, /无流量/);
    assert.match(row122.querySelector('td[data-s2p-col="ttft"]').innerHTML, /窗口内无请求/);
    assert.match(row122.querySelector('td[data-s2p-col="tps"]').innerHTML, /窗口内无请求/);
    assert.match(row122.querySelector('td[data-s2p-col="cache"]').innerHTML, /窗口内无请求/);
    assert.match(row169.querySelector('td[data-s2p-col="status"]').innerHTML, /s2p-aq-badge-idle/);

    // Verify toolbar summary pills show exact counts: 异常 1, 降级 0, 健康 1, 空闲/样本不足 48
    const summaryEl = h.document.querySelector('[data-s2p-summary-group="1"]');
    assert.match(summaryEl.innerHTML, /异常 1/);
    assert.match(summaryEl.innerHTML, /降级 0/);
    assert.match(summaryEl.innerHTML, /健康 1/);
    assert.match(summaryEl.innerHTML, /空闲\/样本不足 48/);

    // Verify NO 60 FPS MutationObserver spin loop after settling
    const rafBefore = h.getRafCount();
    await wait(150);
    const rafAfter = h.getRafCount();
    assert.ok(rafAfter - rafBefore <= 2, `MutationObserver self-trigger loop detected: ${rafAfter - rafBefore} extra rAFs in 150ms`);
  } finally {
    h.teardown();
  }
});

test('deferred tier shows the effective slot and bounded hint, live moves retain arrows', async () => {
  const moves = [
    [50, 50, 'T2', {effective:'T3', target:'T2', status:'cooldown', remaining_sec:240}],
    [10, 10, 'T3', {effective:'T2', target:'T3', status:'dwell_confirming', progress:'1/2'}],
    [10, 50, 'T3'], [10, 1, 'T1'],
    [10, 10, 'T3', {effective:'T2', target:'T3', status:'dwell_confirming', progress:'1/2<img onerror=x>'}],
  ];
  const items = Object.fromEntries(moves.map(([current, projected, tier, move], i) => [101+i, {
    account_id:101+i, health_grade:'healthy', health_score:98, total_requests:38, dynamic_score:87,
    current_priority:current, projected_priority:projected, priority_delta:projected-current,
    score_breakdown:{assigned_tier:tier, tier_transition:move},
  }]));
  items[103].last_error_at = '2026-12-30T07:00:00Z';
  items[103].last_error_status = 502;
  items[104].health_score = null;
  const h = createHarness({fetchImpl:async url => jsonResponse({code:0, data:url.endsWith('/metrics/batch')
    ? {window:'1h', items, data_completeness:{ops_monitoring_enabled:true}} : {default_window:'1h', auto_refresh_seconds:30}})});
  try {
    h.boot();
    h.setAccountRows(moves.map((_,i) => ({id:101+i,name:'acc-'+i})));
    await wait(300);
    const html = i => h.tbody.children[i].querySelector('td[data-s2p-col="status"]').innerHTML;
    assert.match(html(0), /→T2 · 冷却 4m.*>T3<.*>P50</);
    assert.match(html(1), /→T3 · 确认 1\/2.*>T2<.*>P10</);
    assert.match(html(0), /当前窗口 · 不含缓存.*15m\/1h\/6h 周期评估 · 含缓存/);
    assert.match(html(2), /502/);
    assert.doesNotMatch(html(2), /评分（当前窗口/);
    assert.doesNotMatch(html(3), /评分（当前窗口/);
    assert.match(html(2), /P10 → P50 ↓/);
    assert.match(html(3), /P10 → P1 ↑/);
    assert.doesNotMatch(html(4), /onerror|<img|确认/);
  } finally { h.teardown(); }
});

test('Scenario 3: HTTP 500 error exits skeleton into retryable error state and recovers on click', async () => {
  let shouldFail = true;
  let attempts = 0;

  const h = createHarness({
    fetchImpl: async (url, opts) => {
      if (url.endsWith('/config')) {
        return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0 } });
      }
      if (url.endsWith('/metrics/batch')) {
        attempts++;
        if (shouldFail) {
          return jsonResponse({ code: 500, message: 'database unavailable' }, 500);
        }
        const body = JSON.parse(opts.body);
        const items = {};
        for (const id of body.account_ids) {
          items[String(id)] = { account_id: id, health_grade: 'idle', total_requests: 0 };
        }
        return jsonResponse({
          code: 0,
          data: { window: body.window, data_completeness: { ops_monitoring_enabled: true }, items },
        });
      }
      return jsonResponse({ code: 0, data: {} });
    },
  });

  try {
    h.setAccountRows([{ id: 201, name: 'acc-201' }, { id: 202, name: 'acc-202' }]);
    h.boot();
    await wait(220);

    assert.equal(attempts, 1);
    assert.ok(h.warnings.length >= 1, 'should emit diagnostic warning on fetch error');

    const statusTd = h.tbody.children[0].querySelector('td[data-s2p-col="status"]');
    assert.equal(statusTd.innerHTML.includes('s2p-aq-skeleton'), false, 'must exit skeleton on HTTP 500');
    assert.match(statusTd.innerHTML, /加载失败/);
    assert.match(statusTd.innerHTML, /data-s2p-cell-retry="1"/);

    // Clicking inline retry button recovers cleanly
    shouldFail = false;
    const retryBtn = statusTd.querySelector('[data-s2p-cell-retry="1"]');
    assert.ok(retryBtn, 'retry button should exist in failed status cell');
    h.document.dispatchClick(retryBtn);
    await wait(120);

    assert.equal(attempts, 2);
    assert.match(statusTd.innerHTML, /s2p-aq-badge-idle/);
    assert.match(statusTd.innerHTML, /无流量/);
    const summaryEl = h.document.querySelector('[data-s2p-summary-group="1"]');
    assert.match(summaryEl.innerHTML, /空闲\/样本不足 2/);
  } finally {
    h.teardown();
  }
});

test('Scenario 3b: Request timeout aborts hanging fetch and exits skeleton cleanly', async () => {
  const h = createHarness({
    fetchImpl: (url, opts) => {
      if (url.endsWith('/config')) {
        return Promise.resolve(jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0 } }));
      }
      if (url.endsWith('/metrics/batch')) {
        // Never resolves until AbortSignal fires
        return new Promise((_resolve, reject) => {
          opts.signal.addEventListener('abort', () => {
            const e = new Error('Aborted');
            e.name = 'AbortError';
            reject(e);
          });
        });
      }
      return Promise.resolve(jsonResponse({ code: 0, data: {} }));
    },
  });

  // Accelerate 15000ms fetch timeout to 60ms for deterministic fast unit test
  const origSetTimeout = h.window.setTimeout;
  h.window.setTimeout = (fn, ms, ...args) => origSetTimeout(fn, ms === 15000 ? 60 : ms, ...args);

  try {
    h.setAccountRows([{ id: 501, name: 'acc-timeout' }]);
    h.boot();
    await wait(260);

    const statusTd = h.tbody.children[0].querySelector('td[data-s2p-col="status"]');
    assert.equal(statusTd.innerHTML.includes('s2p-aq-skeleton'), false, 'must exit skeleton on timeout');
    assert.match(statusTd.innerHTML, /请求超时/);
    assert.match(statusTd.innerHTML, /data-s2p-cell-retry="1"/);
  } finally {
    h.teardown();
  }
});

test('Scenario 4: Window switch (1h -> 24h) discards stale out-of-order response and pagination loads new rows cleanly', async () => {
  const resolvers = new Map();
  let callIndex = 0;

  const h = createHarness({
    fetchImpl: (url, opts) => {
      if (url.endsWith('/config')) {
        return Promise.resolve(jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0 } }));
      }
      if (url.endsWith('/metrics/batch')) {
        const body = JSON.parse(opts.body);
        const idx = ++callIndex;
        if (body.window === '1h' && idx === 1) {
          // Simulate slow 1h request that ignores abort signal and resolves late with stale data!
          return new Promise((resolve) => {
            resolvers.set('slow-1h', () => resolve(jsonResponse({
              code: 0,
              data: {
                window: '1h',
                data_completeness: { ops_monitoring_enabled: true },
                items: {
                  '301': { account_id: 301, health_grade: 'unhealthy', total_requests: 10, error_count: 9, error_rate_pct: 90, success_rate_pct: 10 },
                },
              },
            })));
          });
        }
        const items = {};
        for (const id of body.account_ids) {
          items[String(id)] = {
            account_id: id,
            health_grade: 'healthy',
            health_score: 96,
            total_requests: 100,
            success_count: 100,
            error_count: 0,
            error_rate_pct: 0,
            success_rate_pct: 100,
            ttft_sample_count: 100,
            ttft_avg_ms: 420,
            ttft_p50_ms: 400,
            ttft_p95_ms: 680,
          };
        }
        return Promise.resolve(jsonResponse({
          code: 0,
          data: { window: body.window, data_completeness: { ops_monitoring_enabled: true }, items },
        }));
      }
      return Promise.resolve(jsonResponse({ code: 0, data: {} }));
    },
  });

  try {
    h.setAccountRows([{ id: 301, name: 'acc-301' }]);
    h.boot();
    await wait(160);
    assert.ok(resolvers.has('slow-1h'), 'initial slow 1h fetch should be in-flight');

    // User switches window to 24h while 1h is still pending
    const toolbar = h.document.querySelector('[data-s2p-role="toolbar"]');
    const btn24h = h.document.createElement('button');
    btn24h.setAttribute('data-s2p-win', '24h');
    toolbar.dispatchEvent({ type: 'click', target: btn24h });
    await wait(120);

    // Fast 24h response rendered 'healthy'
    const status301 = h.tbody.children[0].querySelector('td[data-s2p-col="status"]');
    assert.match(status301.innerHTML, /健康/);

    // Now the stale slow-1h response finally resolves -> MUST NOT overwrite 24h healthy state!
    resolvers.get('slow-1h')();
    await wait(80);
    assert.match(status301.innerHTML, /健康/, 'stale 1h response must not overwrite 24h state');

    // Simulate pagination to Page 2 (brand new account IDs 401, 402)
    h.setAccountRows([{ id: 401, name: 'acc-401' }, { id: 402, name: 'acc-402' }]);
    await wait(220);

    for (const tr of h.tbody.children) {
      const st = tr.querySelector('td[data-s2p-col="status"]');
      assert.equal(st.innerHTML.includes('s2p-aq-skeleton'), false, 'Page 2 row must exit skeleton');
      assert.match(st.innerHTML, /健康/);
    }
    const summaryEl = h.document.querySelector('[data-s2p-summary-group="1"]');
    assert.match(summaryEl.innerHTML, /健康 2/);
  } finally {
    h.teardown();
  }
});

test('Scenario 5: Calibrated defaults (90/80/16384/8), 4-tone cache tiers, low-volume guard, no-cache fallback, and toolbar weighted pill without observer loop', async () => {
  const h = createHarness({
    fetchImpl: async (url, opts) => {
      if (url.endsWith('/config')) {
        // Omit scoring.cache_rate to verify calibrated frontend defaults (90 / 80 / 16384 / 8)
        return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0 } });
      }
      if (url.endsWith('/metrics/batch')) {
        const body = JSON.parse(opts.body);
        const items = {
          '601': {
            account_id: 601,
            health_grade: 'healthy',
            health_score: 98,
            total_requests: 80,
            success_count: 80,
            error_count: 0,
            error_rate_pct: 0,
            success_rate_pct: 100,
            ttft_sample_count: 80,
            ttft_p50_ms: 420,
            ttft_p95_ms: 780,
            cache_hit_rate_pct: 96.2,
            input_tokens: 20000,
            cache_read_tokens: 962000,
            cache_creation_tokens: 18000,
            cache_total_input_tokens: 1000000,
            cache_eligible_requests: 80,
            cache_eligible_input_tokens: 1000000,
            cache_eligible_hit_rate_pct: 96.2,
          },
          '602': {
            account_id: 602,
            health_grade: 'healthy',
            health_score: 94,
            total_requests: 40,
            success_count: 40,
            error_count: 0,
            error_rate_pct: 0,
            success_rate_pct: 100,
            cache_hit_rate_pct: 92.0,
            input_tokens: 5000,
            cache_read_tokens: 92000,
            cache_creation_tokens: 3000,
            cache_total_input_tokens: 100000,
            cache_eligible_requests: 40,
            cache_eligible_input_tokens: 100000,
            cache_eligible_hit_rate_pct: 92.0,
          },
          '603': {
            account_id: 603,
            health_grade: 'healthy',
            health_score: 88,
            total_requests: 30,
            success_count: 30,
            error_count: 0,
            error_rate_pct: 0,
            success_rate_pct: 100,
            cache_hit_rate_pct: 84.0,
            input_tokens: 10000,
            cache_read_tokens: 84000,
            cache_creation_tokens: 6000,
            cache_total_input_tokens: 100000,
            cache_eligible_requests: 30,
            cache_eligible_input_tokens: 100000,
            cache_eligible_hit_rate_pct: 84.0,
          },
          '604': {
            account_id: 604,
            health_grade: 'healthy',
            health_score: 91,
            total_requests: 40,
            success_count: 40,
            error_count: 0,
            error_rate_pct: 0,
            success_rate_pct: 100,
            cache_hit_rate_pct: 65.0,
            input_tokens: 15000,
            cache_read_tokens: 260000,
            cache_creation_tokens: 125000,
            cache_total_input_tokens: 400000,
            cache_eligible_requests: 40,
            cache_eligible_input_tokens: 400000,
            cache_eligible_hit_rate_pct: 65.0,
          },
          '605': {
            account_id: 605,
            health_grade: 'insufficient',
            health_score: null,
            total_requests: 4,
            success_count: 4,
            error_count: 0,
            cache_hit_rate_pct: 5.0,
            input_tokens: 11400,
            cache_read_tokens: 600,
            cache_creation_tokens: 0,
            cache_total_input_tokens: 12000, // < 16384 default min_input_tokens!
            cache_eligible_requests: 3,
            cache_eligible_input_tokens: 12000,
          },
          '606': {
            account_id: 606,
            health_grade: 'healthy',
            health_score: 92,
            total_requests: 10,
            success_count: 10,
            error_count: 0,
            cache_hit_rate_pct: null,
            input_tokens: 0,
            cache_read_tokens: 0,
            cache_creation_tokens: 0,
            cache_total_input_tokens: 0,
          },
        };
        return jsonResponse({
          code: 0,
          data: {
            window: body.window,
            data_completeness: { ops_monitoring_enabled: true, warning: '' },
            thresholds: {
              min_sample_count: 5,
              ttft_p95_good_ms: 2000,
              ttft_p95_warn_ms: 5000,
              error_rate_good_pct: 2.0,
              error_rate_warn_pct: 10.0,
            },
            items,
          },
        });
      }
      return jsonResponse({ code: 0, data: {} });
    },
  });

  try {
    h.setAccountRows([
      { id: 601, name: 'acc-elite-cache' },
      { id: 602, name: 'acc-good-cache' },
      { id: 603, name: 'acc-warn-cache' },
      { id: 604, name: 'acc-low-cache' },
      { id: 605, name: 'acc-low-vol' },
      { id: 606, name: 'acc-no-tokens' },
    ]);
    h.boot();
    await wait(240);

    // 601: 96.2% >= 95% (elite) -> deep emerald s2p-aq-val-cache-elite (#059669), no noisy text grade in table cell
    const td601 = h.tbody.children[0].querySelector('td[data-s2p-col="cache"]');
    assert.match(td601.innerHTML, /96\.2%/);
    assert.match(td601.innerHTML, /s2p-aq-val-cache-elite/);
    assert.match(td601.innerHTML, /#059669/);
    assert.equal(td601.innerHTML.includes('极佳 (S)'), false, 'table cell must stay uncluttered without text grade badge');

    // 602: 92.0% in [90, 95) (good) -> teal-green s2p-aq-val-healthy (#14b8a6)
    const td602 = h.tbody.children[1].querySelector('td[data-s2p-col="cache"]');
    assert.match(td602.innerHTML, /92\.0%/);
    assert.match(td602.innerHTML, /s2p-aq-val-healthy/);
    assert.match(td602.innerHTML, /#14b8a6/);

    // 603: 84.0% in [80, 90) -> amber s2p-aq-val-degraded
    const td603 = h.tbody.children[2].querySelector('td[data-s2p-col="cache"]');
    assert.match(td603.innerHTML, /84\.0%/);
    assert.match(td603.innerHTML, /s2p-aq-val-degraded/);

    // 604: 65.0% < 80% -> red s2p-aq-val-unhealthy
    const td604 = h.tbody.children[3].querySelector('td[data-s2p-col="cache"]');
    assert.match(td604.innerHTML, /65\.0%/);
    assert.match(td604.innerHTML, /s2p-aq-val-unhealthy/);

    // 605: 12000 tokens < 16384 default min_input_tokens -> neutral guard (NOT red!) + 低量
    const td605 = h.tbody.children[4].querySelector('td[data-s2p-col="cache"]');
    assert.match(td605.innerHTML, /5\.0%/);
    assert.match(td605.innerHTML, /s2p-aq-val-normal/);
    assert.equal(td605.innerHTML.includes('s2p-aq-val-unhealthy'), false, 'low-volume account (<16384 tokens) must not alarm red');
    assert.match(td605.innerHTML, /低量/);

    // 606: zero tokens -> 无缓存数据
    const td606 = h.tbody.children[5].querySelector('td[data-s2p-col="cache"]');
    assert.match(td606.innerHTML, /无缓存数据/);

    // Toolbar weighted average pill
    const summaryEl = h.document.querySelector('[data-s2p-summary-group="1"]');
    assert.match(summaryEl.innerHTML, /s2p-aq-cache-avg-pill/);
    assert.match(summaryEl.innerHTML, /缓存 86\.8%/);

    // Zero MutationObserver spin loop after settling
    const rafBefore = h.getRafCount();
    await wait(150);
    const rafAfter = h.getRafCount();
    assert.ok(rafAfter - rafBefore <= 2, `MutationObserver self-trigger loop detected: ${rafAfter - rafBefore} extra rAFs`);
  } finally {
    h.teardown();
  }
});

test('Scenario 6: Tooltip & Diagnostic Drawer render threshold-relative cache grade, dual rates, and 1-line root-cause diagnostic hints', async () => {
  const accountsById = {
    '701': {
      account_id: 701,
      health_grade: 'healthy',
      health_score: 90,
      total_requests: 30,
      success_count: 30,
      error_count: 0,
      error_rate_pct: 0,
      success_rate_pct: 100,
      cache_hit_rate_pct: 55.0,
      cache_eligible_hit_rate_pct: 61.5,
      cache_eligible_requests: 28,
      cache_eligible_input_tokens: 90000,
      input_tokens: 15000,
      cache_read_tokens: 55000,
      cache_creation_tokens: 30000, // 30% creation > 20% -> warm-up / failover hint
      cache_total_input_tokens: 100000,
    },
    '702': {
      account_id: 702,
      health_grade: 'healthy',
      health_score: 90,
      total_requests: 30,
      success_count: 30,
      error_count: 0,
      error_rate_pct: 0,
      success_rate_pct: 100,
      cache_hit_rate_pct: 12.0,
      cache_eligible_hit_rate_pct: 12.5,
      cache_eligible_requests: 28,
      cache_eligible_input_tokens: 98000,
      input_tokens: 87000,
      cache_read_tokens: 12000,
      cache_creation_tokens: 1000, // 1% creation < 5% -> upstream stripping / short-turn hint
      cache_total_input_tokens: 100000,
    },
  };

  const h = createHarness({
    fetchImpl: async (url) => {
      if (url.endsWith('/config')) {
        return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0 } });
      }
      if (url.endsWith('/metrics/batch')) {
        return jsonResponse({
          code: 0,
          data: {
            window: '1h',
            data_completeness: { ops_monitoring_enabled: true, warning: '' },
            items: accountsById,
          },
        });
      }
      if (url.includes('/accounts/702/detail')) {
        return jsonResponse({
          code: 0,
          data: {
            window: '1h',
            generated_at: new Date().toISOString(),
            data_completeness: { ops_monitoring_enabled: true, warning: '' },
            account_meta: { id: 702, name: 'acc-strip-cache', platform: 'anthropic', type: 'oauth', status: 'active', schedulable: true },
            summary: accountsById['702'],
            timeseries: [],
            error_breakdown: [],
            model_breakdown: [],
            recent_errors: [],
          },
        });
      }
      return jsonResponse({ code: 0, data: {} });
    },
  });

  try {
    h.setAccountRows([
      { id: 701, name: 'acc-warmup-cache' },
      { id: 702, name: 'acc-strip-cache' },
    ]);
    h.boot();
    await wait(240);

    // Hover on 701 cache cell -> verify Tooltip shows 偏低 badge, 阈值 90% / 80%, dual rates, and high-write warm-up hint
    const td701 = h.tbody.children[0].querySelector('td[data-s2p-col="cache"]');
    h.document.dispatchMouseOver(td701);
    await wait(260);
    const tooltip = h.document.querySelector('.s2p-aq-tooltip');
    assert.ok(tooltip, 'tooltip should be mounted');
    assert.match(tooltip.innerHTML, /阈值 90% \/ 80%/);
    assert.match(tooltip.innerHTML, /s2p-aq-cgrade-f/);
    assert.match(tooltip.innerHTML, /全量口径 55\.00%/);
    assert.match(tooltip.innerHTML, /可缓存口径 \(评分基准\)/);
    assert.match(tooltip.innerHTML, /61\.50%/);
    assert.match(tooltip.innerHTML, /缓存写入占比偏高（30\.0%）/);

    // Click on 702 cache cell -> verify Diagnostic Drawer shows near-zero-write stripping hint + dual rates
    const td702 = h.tbody.children[1].querySelector('td[data-s2p-col="cache"]');
    h.document.dispatchClick(td702);
    await wait(120);
    const drawer = h.document.querySelector('.s2p-aq-drawer-backdrop');
    assert.ok(drawer, 'diagnostic drawer should open');
    assert.match(drawer.innerHTML, /阈值 90% \/ 80%/);
    assert.match(drawer.innerHTML, /全量口径 12\.0%/);
    assert.match(drawer.innerHTML, /可缓存口径 \(评分基准\) 12\.5%/);
    assert.match(drawer.innerHTML, /几乎无缓存写入（1\.0%）/);
    assert.match(drawer.innerHTML, /疑似上游未透传\/剥离 Prompt Cache/);
  } finally {
    h.teardown();
  }
});

test('Scenario 7: Settings Card 4 renders 4-segment cache zone bar and 3 one-click cache scene presets that update inputs & zone bar', async () => {
  let previewPayloads = [];
  const h = createHarness({
    pathname: '/admin/settings',
    hash: '#plugin-account-quality',
    fetchImpl: async (url, opts) => {
      if (url.endsWith('/config')) {
        return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 30 } });
      }
      if (url.endsWith('/api/plugins/health')) {
        return jsonResponse({ code: 0, data: { status: 'ok', version: '1.4.0', uptime_sec: 120, database: 'ok' } });
      }
      if (url.endsWith('/metrics/batch')) {
        return jsonResponse({ code: 0, data: { data_completeness: { ops_monitoring_enabled: true }, items: {} } });
      }
      if (url.endsWith('/scoring/overview')) {
        return jsonResponse({ code: 0, data: { mode: 'dry_run', auto_apply_ready: false, summary: {}, accounts: [] } });
      }
      if (url.endsWith('/scoring/preview-curve')) {
        previewPayloads.push(JSON.parse(opts.body));
        return jsonResponse({ code: 0, data: { curve_points: [], distribution: [], impact_summary: { total_accounts: 0, would_change_count: 0 } } });
      }
      return jsonResponse({ code: 0, data: {} });
    },
  });

  // Build native SettingsView.vue DOM structure
  const container = h.document.createElement('div');
  container.className = 'mx-auto max-w-6xl space-y-6';
  const form = h.document.createElement('form');
  form.className = 'space-y-6';
  const tabsShell = h.document.createElement('div');
  tabsShell.className = 'settings-tabs-shell';
  const tabsEl = h.document.createElement('div');
  tabsEl.className = 'settings-tabs';
  const nativeTab = h.document.createElement('button');
  nativeTab.className = 'settings-tab settings-tab-active';
  tabsEl.appendChild(nativeTab);
  tabsShell.appendChild(tabsEl);
  form.appendChild(tabsShell);
  container.appendChild(form);
  h.document.body.appendChild(container);

  try {
    h.boot();
    await wait(160);

    const panel = h.document.querySelector('#settings-panel-account-quality');
    assert.ok(panel, 'settings panel should be mounted');

    // Verify calibrated defaults (90 / 80 / 16384 / 8) and 4-segment reversed zone bar
    assert.match(panel.innerHTML, /data-s2p-sp-cache-preset="coding_agent"/);
    assert.match(panel.innerHTML, /data-s2p-sp-cache-preset="balanced"/);
    assert.match(panel.innerHTML, /data-s2p-sp-cache-preset="short_chat"/);
    assert.match(panel.innerHTML, /s2p-aq-preset-chip s2p-aq-active" data-s2p-sp-cache-preset="coding_agent"/);
    assert.match(panel.innerHTML, /s2p-aq-zone-elite/);
    assert.match(panel.innerHTML, /偏低 &lt; 80%/);
    assert.match(panel.innerHTML, /观察 80% ~ 90%/);
    assert.match(panel.innerHTML, /优良 90% ~ 95%/);
    assert.match(panel.innerHTML, /极佳 ≥ 95%/);

    // Click '综合均衡场景' preset -> updates draft to 75 / 45 / 8192 / 5 and updates 4-segment zone bar
    const balancedBtn = h.document.createElement('button');
    balancedBtn.setAttribute('data-s2p-sp-cache-preset', 'balanced');
    panel.dispatchEvent({ type: 'click', target: balancedBtn });
    await wait(240);

    assert.match(panel.innerHTML, /s2p-aq-preset-chip s2p-aq-active" data-s2p-sp-cache-preset="balanced"/);
    assert.match(panel.innerHTML, /data-s2p-sp-field="scoring\.cache_rate\.good_pct" value="75"/);
    assert.match(panel.innerHTML, /data-s2p-sp-field="scoring\.cache_rate\.warn_pct" value="45"/);
    assert.match(panel.innerHTML, /data-s2p-sp-field="scoring\.cache_rate\.min_input_tokens" value="8192"/);
    assert.match(panel.innerHTML, /data-s2p-sp-field="scoring\.cache_rate\.min_requests" value="5"/);
    assert.match(panel.innerHTML, /偏低 &lt; 45%/);
    assert.match(panel.innerHTML, /观察 45% ~ 75%/);
    assert.match(panel.innerHTML, /优良 75% ~ 87\.5%/);
    assert.match(panel.innerHTML, /极佳 ≥ 87\.5%/);

    // Verify preview-curve received updated cache_rate payload
    const lastPreview = previewPayloads[previewPayloads.length - 1];
    assert.ok(lastPreview && lastPreview.cache_rate, 'preview-curve should receive cache_rate');
    assert.equal(lastPreview.cache_rate.good_pct, 75);
    assert.equal(lastPreview.cache_rate.warn_pct, 45);
    assert.equal(lastPreview.cache_rate.min_input_tokens, 8192);
    assert.equal(lastPreview.cache_rate.min_requests, 5);

    // Click '通用短对话 / 低缓存' preset -> updates to 50 / 20 / 4096 / 3
    const shortBtn = h.document.createElement('button');
    shortBtn.setAttribute('data-s2p-sp-cache-preset', 'short_chat');
    panel.dispatchEvent({ type: 'click', target: shortBtn });
    await wait(60);

    assert.match(panel.innerHTML, /s2p-aq-preset-chip s2p-aq-active" data-s2p-sp-cache-preset="short_chat"/);
    assert.match(panel.innerHTML, /data-s2p-sp-field="scoring\.cache_rate\.good_pct" value="50"/);
    assert.match(panel.innerHTML, /data-s2p-sp-field="scoring\.cache_rate\.warn_pct" value="20"/);
    assert.match(panel.innerHTML, /偏低 &lt; 20%/);
    assert.match(panel.innerHTML, /极佳 ≥ 75%/);
  } finally {
    h.teardown();
  }
});

test('Scenario 8: Unified Period Evaluation Center presets (single/7d/this_week/30d/this_month/custom), pool daily trend, expandable per-day series, and date drill-down', async () => {
  const fetchedUrls = [];
  const sampleDailyReport = (date) => ({
    schema_version: 2,
    date,
    timezone: 'Asia/Shanghai',
    is_finalized: date !== '2026-12-02',
    is_partial_day: date === '2026-12-02',
    pool_summary: {
      total_accounts: 2,
      active_accounts_with_usage: 2,
      total_requests: 300,
      total_success: 294,
      total_errors: 6,
      exempt_error_count: 14,
      overall_success_rate_pct: 98.0,
      overall_cache_hit_rate_pct: 88.5,
      total_cache_read_tokens: 885000,
      total_cache_input_tokens: 1000000,
      avg_daily_score: 89.5,
      tier_counts: { strong_topup: 1, maintain: 1, reduce_observe: 0, stop_topup: 0, insufficient_data: 0 },
    },
    period_summary: [
      { period: 'morning', label: '上午', total_requests: 120, error_rate_pct: 1.5, period_score: 91 },
    ],
    accounts: [
      {
        account_id: 901,
        name: 'alpha-claude-main',
        platform: 'anthropic',
        daily_score: 94.0,
        rank_overall: 1,
        rank_in_platform: 1,
        recharge_recommendation: { tier: 'strong_topup', label: '强烈推荐加仓', reasons: ['全天表现优异'] },
        totals: {
          total_requests: 200,
          success_count: 198,
          error_count: 2,
          exempt_error_count: 9,
          error_rate_pct: 1.0,
          availability_pct: 99.0,
          ttft_p95_ms: 1200,
          cache_hit_rate_pct: 92.0,
          cache_read_tokens: 736000,
          cache_total_input_tokens: 800000,
        },
        periods: [{ period: 'morning', label: '上午', total_requests: 80, error_rate_pct: 0.5, period_score: 95 }],
        anomaly_attribution: { summary: '运行稳定（已豁免 9 条非上游错误）', exempt_error_count: 9 },
      },
      {
        account_id: 902,
        name: 'beta-openai-pool',
        platform: 'openai',
        daily_score: 85.0,
        rank_overall: 2,
        rank_in_platform: 1,
        recharge_recommendation: { tier: 'maintain', label: '正常维持', reasons: ['偶发 429'] },
        totals: {
          total_requests: 100,
          success_count: 96,
          error_count: 4,
          exempt_error_count: 5,
          error_rate_pct: 4.0,
          availability_pct: 96.0,
          ttft_p95_ms: 2400,
          cache_hit_rate_pct: 74.5,
          cache_read_tokens: 149000,
          cache_total_input_tokens: 200000,
        },
        periods: [{ period: 'morning', label: '上午', total_requests: 40, error_rate_pct: 2.5, period_score: 84 }],
        anomaly_attribution: { summary: '轻度限流 429', exempt_error_count: 5 },
      },
    ],
  });

  const samplePeriodReport = (preset, startDate, endDate) => ({
    schema_version: 2,
    preset,
    start_date: startDate || '2026-11-26',
    end_date: endDate || '2026-12-02',
    days_count: 7,
    timezone: 'Asia/Shanghai',
    pool_summary: {
      total_accounts: 2,
      active_accounts_with_usage: 2,
      total_requests: 2100,
      total_success: 2058,
      total_errors: 42,
      total_exempt_errors: 65,
      overall_success_rate_pct: 98.0,
      overall_error_rate_pct: 2.0,
      overall_cache_hit_rate_pct: 86.0,
      total_cache_read_tokens: 4300000,
      total_cache_input_tokens: 5000000,
      avg_period_score: 86.5,
      tier_counts: { strong_topup: 1, maintain: 0, reduce_observe: 1, stop_topup: 0, insufficient_data: 0 },
    },
    daily_trend: [
      {
        date: '2026-11-26',
        is_partial_day: false,
        is_finalized: true,
        total_requests: 310,
        success_count: 304,
        error_count: 6,
        exempt_error_count: 11,
        error_rate_pct: 1.9,
        availability_pct: 98.1,
        ttft_p95_ms: 1550,
        avg_daily_score: 88.2,
        active_accounts: 2,
      },
      {
        date: '2026-11-27',
        is_partial_day: false,
        is_finalized: true,
        total_requests: 290,
        success_count: 281,
        error_count: 9,
        exempt_error_count: 7,
        error_rate_pct: 3.1,
        availability_pct: 96.9,
        ttft_p95_ms: 1920,
        avg_daily_score: 82.5,
        active_accounts: 2,
      },
    ],
    accounts: [
      {
        account_id: 901,
        name: 'alpha-claude-main',
        platform: 'anthropic',
        period_score: 93.0,
        period_grade: 'S',
        rank_overall: 1,
        rank_in_platform: 1,
        recharge_recommendation: { tier: 'strong_topup', label: '强烈推荐加仓', reasons: ['7天持续稳健'] },
        totals: {
          total_requests: 1500,
          success_count: 1485,
          error_count: 15,
          exempt_error_count: 40,
          error_rate_pct: 1.0,
          hard_error_rate_pct: 0.4,
          rate_429_pct: 0.6,
          availability_pct: 99.0,
          ttft_p95_ms: 1150,
          cache_hit_rate_pct: 91.0,
          cache_read_tokens: 3640000,
          cache_total_input_tokens: 4000000,
        },
        cross_day_stability: {
          total_days: 7,
          active_days: 7,
          healthy_day_ratio: 1.0,
          score_mean: 92.8,
          score_stddev: 1.4,
          best_day: '2026-11-26',
          best_day_score: 95.0,
          worst_day: '2026-11-27',
          worst_day_score: 90.2,
          trend_delta: 3.5,
          trend_direction: 'improving',
          stability_score: 96.0,
        },
        daily_series: [
          {
            date: '2026-11-26',
            total_requests: 220,
            success_count: 218,
            error_count: 2,
            exempt_error_count: 8,
            error_rate_pct: 0.9,
            error_429_count: 1,
            ttft_p95_ms: 1100,
            cache_hit_rate_pct: 92.5,
            daily_score: 95.0,
            daily_grade: 'S',
            tier: 'strong_topup',
          },
          {
            date: '2026-11-27',
            total_requests: 210,
            success_count: 207,
            error_count: 3,
            exempt_error_count: 5,
            error_rate_pct: 1.4,
            error_429_count: 2,
            ttft_p95_ms: 1250,
            cache_hit_rate_pct: 90.0,
            daily_score: 90.2,
            daily_grade: 'A',
            tier: 'strong_topup',
          },
        ],
        anomaly_attribution: { summary: '周期整体稳健，偶发轻度 429', exempt_error_count: 40 },
      },
      {
        account_id: 902,
        name: 'beta-openai-pool',
        platform: 'openai',
        period_score: 80.0,
        period_grade: 'B',
        rank_overall: 2,
        rank_in_platform: 1,
        recharge_recommendation: { tier: 'reduce_observe', label: '降额观察', reasons: ['近期 5xx 增多'] },
        totals: {
          total_requests: 600,
          success_count: 573,
          error_count: 27,
          exempt_error_count: 25,
          error_rate_pct: 4.5,
          hard_error_rate_pct: 3.0,
          rate_429_pct: 1.5,
          availability_pct: 95.5,
          ttft_p95_ms: 2600,
          cache_hit_rate_pct: 66.0,
          cache_read_tokens: 660000,
          cache_total_input_tokens: 1000000,
        },
        cross_day_stability: {
          total_days: 7,
          active_days: 6,
          healthy_day_ratio: 0.67,
          score_mean: 79.5,
          score_stddev: 6.2,
          best_day: '2026-11-26',
          best_day_score: 86.0,
          worst_day: '2026-11-27',
          worst_day_score: 71.0,
          trend_delta: -5.2,
          trend_direction: 'declining',
          stability_score: 74.0,
        },
        daily_series: [
          {
            date: '2026-11-26',
            total_requests: 90,
            success_count: 86,
            error_count: 4,
            exempt_error_count: 3,
            error_rate_pct: 4.4,
            error_429_count: 2,
            ttft_p95_ms: 2300,
            cache_hit_rate_pct: 68.0,
            daily_score: 86.0,
            daily_grade: 'A',
            tier: 'maintain',
          },
        ],
        anomaly_attribution: { summary: '上游 5xx 波动较明显', exempt_error_count: 25 },
      },
    ],
  });

  const h = createHarness({
    fetchImpl: async (url) => {
      fetchedUrls.push(url);
      if (url.endsWith('/config')) {
        return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0 } });
      }
      if (url.endsWith('/metrics/batch')) {
        return jsonResponse({ code: 0, data: { window: '1h', data_completeness: { ops_monitoring_enabled: true }, items: {} } });
      }
      if (url.includes('/daily/dates')) {
        return jsonResponse({ code: 0, data: { dates: [{ date: '2026-12-02', is_finalized: false }, { date: '2026-12-01', is_finalized: true }] } });
      }
      if (url.includes('/daily')) {
        const m = url.match(/date=(\d{4}-\d{2}-\d{2})/);
        return jsonResponse({ code: 0, data: sampleDailyReport(m ? m[1] : '2026-12-02') });
      }
      if (url.includes('/period')) {
        const pm = url.match(/preset=([^&]+)/);
        const sm = url.match(/start_date=([^&]+)/);
        const em = url.match(/end_date=([^&]+)/);
        return jsonResponse({
          code: 0,
          data: samplePeriodReport(pm ? pm[1] : '7d', sm ? sm[1] : '2026-11-26', em ? em[1] : '2026-12-02'),
        });
      }
      return jsonResponse({ code: 0, data: {} });
    },
  });

  try {
    h.setAccountRows([{ id: 901, name: 'alpha-claude-main' }]);
    h.boot();
    await wait(160);

    // Open Unified Period Evaluation panel from toolbar
    const toolbar = h.document.querySelector('[data-s2p-role="toolbar"]');
    const openBtn = h.document.createElement('button');
    openBtn.setAttribute('data-s2p-action', 'sched-panel');
    toolbar.dispatchEvent({ type: 'click', target: openBtn });
    await wait(120);

    const drawer = h.document.querySelector('.s2p-aq-drawer-backdrop');
    assert.ok(drawer, 'sched drawer should mount');
    assert.match(drawer.innerHTML, /智能调度与周期质量评估/);
    assert.match(drawer.innerHTML, /周期评估（日 \/ 周 \/ 月）/);
    assert.match(drawer.innerHTML, /data-s2p-daily-date-input="1"/);
    assert.match(drawer.innerHTML, /已豁免 14/);
    assert.match(drawer.innerHTML, /已豁免 9/);

    // Switch through 7d, this_week, 30d, this_month
    for (const preset of ['7d', 'this_week', '30d', 'this_month']) {
      const pBtn = h.document.createElement('button');
      pBtn.setAttribute('data-s2p-period-preset', preset);
      drawer.dispatchEvent({ type: 'click', target: pBtn });
      await wait(60);
      assert.ok(fetchedUrls.some((u) => u.includes(`/period?preset=${preset}`)), `should fetch /period?preset=${preset}`);
    }

    // Verify Pool Daily Trend Strip & Multi-day account table content
    assert.match(drawer.innerHTML, /data-s2p-pool-trend="1"/);
    assert.match(drawer.innerHTML, /data-s2p-jump-date="2026-11-26"/);
    assert.match(drawer.innerHTML, /11-26/);
    assert.match(drawer.innerHTML, /日期: 2026-11-26 \| 均分: 88\.2 \| 请求数: 310 \| 扣分错率: 1\.9% \| 已豁免错: 11 \| TTFT P95: 1\.55s \| 活跃账号: 2/);
    assert.match(drawer.innerHTML, /活跃7\/7天 · 达标100%/);
    assert.match(drawer.innerHTML, /s2p-aq-trend-up/);
    assert.match(drawer.innerHTML, /s2p-aq-trend-down/);
    assert.match(drawer.innerHTML, /已豁免 40/);

    // Expand account 901 per-day breakdown inline sub-row
    const expBtn = h.document.createElement('button');
    expBtn.setAttribute('data-s2p-period-expand', '901');
    drawer.dispatchEvent({ type: 'click', target: expBtn });
    await wait(30);
    const resultsEl = drawer.querySelector('[data-s2p-sched-results="daily"]');
    assert.ok(resultsEl, 'daily results container should exist');
    assert.match(resultsEl.innerHTML, /data-s2p-period-subrow="901"/);
    assert.match(resultsEl.innerHTML, /逐日明细走势/);
    assert.match(resultsEl.innerHTML, /2026-11-26 →/);
    assert.match(resultsEl.innerHTML, /429:1/);
    assert.match(resultsEl.innerHTML, /92\.5%/);

    // Switch to custom preset and query custom start/end date
    const customBtn = h.document.createElement('button');
    customBtn.setAttribute('data-s2p-period-preset', 'custom');
    drawer.dispatchEvent({ type: 'click', target: customBtn });
    await wait(60);
    const startInp = drawer.querySelector('[data-s2p-period-start-input="1"]');
    const endInp = drawer.querySelector('[data-s2p-period-end-input="1"]');
    assert.ok(startInp && endInp, 'custom mode must render start & end date inputs');
    startInp.value = '2026-11-10';
    endInp.value = '2026-11-20';
    const queryBtn = h.document.createElement('button');
    queryBtn.setAttribute('data-s2p-period-custom-query', '1');
    drawer.dispatchEvent({ type: 'click', target: queryBtn });
    await wait(60);
    assert.ok(
      fetchedUrls.some((u) => u.includes('/period?preset=custom&start_date=2026-11-10&end_date=2026-11-20')),
      'custom query should send start_date and end_date to /period'
    );

    // Click a date bar to drill down directly to single-day mode for 2026-11-26
    const jumpBtn = h.document.createElement('button');
    jumpBtn.setAttribute('data-s2p-jump-date', '2026-11-26');
    drawer.dispatchEvent({ type: 'click', target: jumpBtn });
    await wait(80);
    assert.ok(fetchedUrls.some((u) => u.includes('/daily?date=2026-11-26')), 'clicking date bar should jump to /daily?date=2026-11-26');
    assert.match(drawer.innerHTML, /data-s2p-daily-date-input="1" value="2026-11-26"/);
  } finally {
    h.teardown();
  }
});

test('Scenario 9: Account Name Fuzzy Filter dynamically recalculates KPIs & tier counts in BOTH tabs while preserving search input node & focus', async () => {
  const h = createHarness({
    fetchImpl: async (url) => {
      if (url.endsWith('/config')) {
        return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0 } });
      }
      if (url.endsWith('/metrics/batch')) {
        return jsonResponse({ code: 0, data: { window: '1h', data_completeness: { ops_monitoring_enabled: true }, items: {} } });
      }
      if (url.includes('/daily/dates')) {
        return jsonResponse({ code: 0, data: { dates: [] } });
      }
      if (url.includes('/daily')) {
        return jsonResponse({
          code: 0,
          data: {
            schema_version: 2,
            date: '2026-12-02',
            timezone: 'Asia/Shanghai',
            pool_summary: {
              total_accounts: 3,
              active_accounts_with_usage: 3,
              total_requests: 600,
              total_success: 570,
              total_errors: 30,
              exempt_error_count: 15,
              overall_success_rate_pct: 95.0,
              overall_cache_hit_rate_pct: 70.0,
              total_cache_read_tokens: 700000,
              total_cache_input_tokens: 1000000,
              avg_daily_score: 76.7,
              tier_counts: { strong_topup: 1, maintain: 1, reduce_observe: 0, stop_topup: 1, insufficient_data: 0 },
            },
            period_summary: [],
            accounts: [
              {
                account_id: 101,
                name: 'vip-claude-east',
                platform: 'anthropic',
                daily_score: 95.0,
                recharge_recommendation: { tier: 'strong_topup', label: '强烈推荐加仓' },
                totals: { total_requests: 200, success_count: 198, error_count: 2, exempt_error_count: 6, error_rate_pct: 1.0, availability_pct: 99.0, cache_read_tokens: 450000, cache_total_input_tokens: 500000 },
                periods: [],
                anomaly_attribution: { summary: '稳定' },
              },
              {
                account_id: 102,
                name: 'vip-claude-west',
                platform: 'anthropic',
                daily_score: 85.0,
                recharge_recommendation: { tier: 'maintain', label: '正常维持' },
                totals: { total_requests: 200, success_count: 192, error_count: 8, exempt_error_count: 4, error_rate_pct: 4.0, availability_pct: 96.0, cache_read_tokens: 200000, cache_total_input_tokens: 300000 },
                periods: [],
                anomaly_attribution: { summary: '偶发波动' },
              },
              {
                account_id: 103,
                name: 'cheap-openai-bad',
                platform: 'openai',
                daily_score: 50.0,
                recharge_recommendation: { tier: 'stop_topup', label: '建议停充' },
                totals: { total_requests: 200, success_count: 180, error_count: 20, exempt_error_count: 5, error_rate_pct: 10.0, availability_pct: 90.0, cache_read_tokens: 50000, cache_total_input_tokens: 200000 },
                periods: [],
                anomaly_attribution: { summary: '错误偏高' },
              },
            ],
          },
        });
      }
      if (url.includes('/scoring/overview')) {
        return jsonResponse({
          code: 0,
          data: {
            mode: 'dry_run',
            auto_apply_ready: false,
            summary: {
              total_accounts: 3,
              scored_accounts: 3,
              avg_dynamic_score: 76.7,
              pending_changes_count: 2,
              promote_count: 1,
              demote_count: 1,
              pinned_count: 1,
              probe_recommended_count: 1,
              starvation_probe_count: 0,
              stale_latency_count: 0,
            },
            accounts: [
              { account_id: 101, name: 'vip-claude-east', platform: 'anthropic', current_priority: 50, projected_priority: 1, priority_delta: -49, dynamic_score: 95.0, pinned: false, hysteresis_status: 'pending_change', latency_source: 'scheduled_test', latency_ms_latest: 900, score_breakdown: {} },
              { account_id: 102, name: 'vip-claude-west', platform: 'anthropic', current_priority: 10, projected_priority: 10, priority_delta: 0, dynamic_score: 85.0, pinned: true, hysteresis_status: 'pinned', latency_source: 'scheduled_test', latency_ms_latest: 1200, score_breakdown: {} },
              { account_id: 103, name: 'cheap-openai-bad', platform: 'openai', current_priority: 20, projected_priority: 600, priority_delta: 580, dynamic_score: 50.0, pinned: false, probe_recommended: true, hysteresis_status: 'pending_change', latency_source: 'none', score_breakdown: {} },
            ],
          },
        });
      }
      return jsonResponse({ code: 0, data: {} });
    },
  });

  try {
    h.setAccountRows([{ id: 101, name: 'vip-claude-east' }]);
    h.boot();
    await wait(160);

    // Open panel -> Tab 1 (daily)
    const toolbar = h.document.querySelector('[data-s2p-role="toolbar"]');
    const openBtn = h.document.createElement('button');
    openBtn.setAttribute('data-s2p-action', 'sched-panel');
    toolbar.dispatchEvent({ type: 'click', target: openBtn });
    await wait(120);

    const drawer = h.document.querySelector('.s2p-aq-drawer-backdrop');
    const searchInputBefore = drawer.querySelector('[data-s2p-sched-search="daily"]');
    assert.ok(searchInputBefore, 'daily search input should exist');

    // Type multi-keyword query "vip anthropic" -> matches 101 & 102 (2 / 3)
    searchInputBefore.value = 'vip anthropic';
    drawer.dispatchEvent({ type: 'input', target: searchInputBefore });

    // Input node MUST NOT be recreated (preserves focus & cursor!)
    const searchInputAfter = drawer.querySelector('[data-s2p-sched-search="daily"]');
    assert.strictEqual(searchInputAfter, searchInputBefore, 'search input node must remain intact on typing');

    const metaDaily = drawer.querySelector('[data-s2p-search-meta="daily"]');
    assert.match(metaDaily.innerHTML, /筛选命中 <strong>2<\/strong> \/ 3 个账号/);

    const resDaily = drawer.querySelector('[data-s2p-sched-results="daily"]');
    // Avg score of 95 & 85 = 90.0; Total reqs = 400; Success = 390 (97.50%); Errors = 10; Exempt = 10; Cache = 650k / 800k = 81.3%
    assert.match(resDaily.innerHTML, /90\.0/);
    assert.match(resDaily.innerHTML, /97\.50%/);
    assert.match(resDaily.innerHTML, /扣分错 10 \(2\.5%\) · 已豁免 10/);
    assert.match(resDaily.innerHTML, /400/);
    assert.match(resDaily.innerHTML, /81\.3%/);
    // Tier counts linked to filtered 2 accounts: 全部 2, 强烈推荐加仓 1, 正常维持 1, 建议停充 0
    assert.match(resDaily.innerHTML, /全部 2/);
    assert.match(resDaily.innerHTML, /强烈推荐加仓 1/);
    assert.match(resDaily.innerHTML, /正常维持 1/);
    assert.match(resDaily.innerHTML, /建议停充 0/);
    assert.equal(resDaily.innerHTML.includes('cheap-openai-bad'), false, 'non-matching account must be filtered out');

    // Reset filter -> restores all 3 accounts
    const clearDailyBtn = h.document.createElement('button');
    clearDailyBtn.setAttribute('data-s2p-sched-search-clear', 'daily');
    drawer.dispatchEvent({ type: 'click', target: clearDailyBtn });
    assert.equal(searchInputBefore.value, '');
    assert.match(resDaily.innerHTML, /全部 3/);
    assert.match(resDaily.innerHTML, /建议停充 1/);

    // Switch to Tab 2 (overview) and test name fuzzy filter + KPI linkage
    const ovTabBtn = h.document.createElement('button');
    ovTabBtn.setAttribute('data-s2p-sched-tab', 'overview');
    drawer.dispatchEvent({ type: 'click', target: ovTabBtn });
    await wait(120);

    const ovInputBefore = drawer.querySelector('[data-s2p-sched-search="overview"]');
    assert.ok(ovInputBefore, 'overview search input should exist');
    ovInputBefore.value = '#101';
    drawer.dispatchEvent({ type: 'input', target: ovInputBefore });

    assert.strictEqual(drawer.querySelector('[data-s2p-sched-search="overview"]'), ovInputBefore, 'overview input node must stay intact');
    const metaOv = drawer.querySelector('[data-s2p-search-meta="overview"]');
    assert.match(metaOv.innerHTML, /筛选命中 <strong>1<\/strong> \/ 3 个账号/);

    const resOv = drawer.querySelector('[data-s2p-sched-results="overview"]');
    // Only #101 matches: avg_dynamic_score = 95.0, pending_changes = 1, promote = 1, demote = 0, pinned = 0
    assert.match(resOv.innerHTML, /筛选均分 95\.0/);
    assert.match(resOv.innerHTML, /vip-claude-east/);
    assert.equal(resOv.innerHTML.includes('cheap-openai-bad'), false);
    assert.equal(resOv.innerHTML.includes('vip-claude-west'), false);
  } finally {
    h.teardown();
  }
});

test('Scenario 10: Settings Modal error policy (weight_4xx=0, exempt_non_upstream, use_explicit_zero_weights=true), Detail Drawer exempt badges, and CSP/unmount hygiene', async () => {
  let savedConfigPayload = null;
  const h = createHarness({
    fetchImpl: async (url, opts) => {
      if (url.endsWith('/config') && (!opts || opts.method === 'GET' || !opts.method)) {
        return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0 } });
      }
      if (url.endsWith('/config') && opts && opts.method === 'PUT') {
        savedConfigPayload = JSON.parse(opts.body);
        return jsonResponse({ code: 0, data: savedConfigPayload });
      }
      if (url.endsWith('/metrics/batch')) {
        return jsonResponse({
          code: 0,
          data: {
            window: '1h',
            data_completeness: { ops_monitoring_enabled: true },
            items: {
              '801': {
                account_id: 801,
                health_grade: 'healthy',
                health_score: 92,
                total_requests: 50,
                success_count: 49,
                error_count: 1,
                exempt_error_count: 7,
                error_429_count: 1,
                error_rate_pct: 2.0,
                success_rate_pct: 98.0,
              },
            },
          },
        });
      }
      if (url.includes('/accounts/801/detail')) {
        return jsonResponse({
          code: 0,
          data: {
            window: '1h',
            generated_at: new Date().toISOString(),
            data_completeness: { ops_monitoring_enabled: true },
            account_meta: { id: 801, name: 'acc-exempt-demo', platform: 'anthropic', status: 'active', schedulable: true },
            summary: {
              account_id: 801,
              health_grade: 'healthy',
              total_requests: 50,
              success_count: 49,
              error_count: 1,
              exempt_error_count: 7,
              error_429_count: 1,
              error_rate_pct: 2.0,
              success_rate_pct: 98.0,
            },
            timeseries: [],
            error_breakdown: [
              { status_code: 403, category: 'auth', error_type: 'insufficient_balance', count: 5, recovered_count: 0, exempt: true, exempt_reason: 'balance_insufficient' },
              { status_code: 404, category: '4xx', error_type: 'model_not_found', count: 2, recovered_count: 0, exempt: true, exempt_reason: 'model_unsupported' },
              { status_code: 429, category: '429', error_type: 'rate_limit_error', count: 1, recovered_count: 1, exempt: false },
            ],
            model_breakdown: [],
            recent_errors: [
              {
                occurred_at: new Date().toISOString(),
                status_code: 403,
                error_category: 'auth',
                error_type: 'insufficient_balance',
                message: 'Insufficient account balance',
                exempt: true,
                exempt_reason: 'balance_insufficient',
              },
            ],
          },
        });
      }
      return jsonResponse({ code: 0, data: {} });
    },
  });

  try {
    h.setAccountRows([{ id: 801, name: 'acc-exempt-demo' }]);
    h.boot();
    await wait(220);

    // 1. Open Account Detail Drawer and verify exempt error count & badges
    const td801 = h.tbody.children[0].querySelector('td[data-s2p-col="err"]');
    h.document.dispatchClick(td801);
    await wait(120);
    const drawer = h.document.querySelector('.s2p-aq-drawer-backdrop');
    assert.ok(drawer, 'detail drawer should open');
    assert.match(drawer.innerHTML, /已豁免 7 条非上游错误，不扣分/);
    assert.match(drawer.innerHTML, /s2p-aq-exempt-badge/);
    assert.match(drawer.innerHTML, /不扣分/);
    assert.match(drawer.innerHTML, /余额\/额度不足（非上游线路故障，已豁免不扣分）/);
    assert.match(drawer.innerHTML, /模型不支持或未配置（非上游线路故障，已豁免不扣分）/);

    // Close drawer
    const closeDrawerBtn = h.document.createElement('button');
    closeDrawerBtn.setAttribute('data-s2p-drawer-close', '1');
    drawer.dispatchEvent({ type: 'click', target: closeDrawerBtn });

    // 2. Open Settings Modal and verify Error Policy section + explicit zero weight submission
    const toolbar = h.document.querySelector('[data-s2p-role="toolbar"]');
    const cfgBtn = h.document.createElement('button');
    cfgBtn.setAttribute('data-s2p-action', 'config');
    toolbar.dispatchEvent({ type: 'click', target: cfgBtn });
    await wait(100);

    const modal = h.document.querySelector('.s2p-aq-modal-backdrop');
    assert.ok(modal, 'settings modal should open');
    assert.match(modal.innerHTML, /错误扣分口径/);
    assert.match(modal.innerHTML, /自动豁免非上游错误（余额不足、404模型不支持、客户端参数错、内容审核拦截）/);

    const form = modal.querySelector('[data-s2p-config-form="1"]');
    assert.ok(form && form.elements, 'modal form should be parsed');
    assert.equal(form.elements.exempt_non_upstream.checked, true, 'exempt_non_upstream defaults to true');
    assert.equal(form.elements.weight_4xx.value, '0', 'weight_4xx defaults to 0');
    assert.equal(form.elements.weight_other.value, '0.5', 'weight_other defaults to 0.5');
    assert.equal(form.elements.weight_429.value, '0.75', 'weight_429 defaults to 0.75');

    // Modify policy: keep weight_4xx = 0, change weight_429 = 0.5, uncheck exempt_non_upstream
    form.elements.weight_4xx.value = '0';
    form.elements.weight_429.value = '0.5';
    form.elements.exempt_non_upstream.checked = false;

    const saveBtn = h.document.createElement('button');
    saveBtn.setAttribute('data-s2p-modal-save', '1');
    modal.dispatchEvent({ type: 'click', target: saveBtn });
    await wait(100);

    assert.ok(savedConfigPayload && savedConfigPayload.scoring && savedConfigPayload.scoring.reliability, 'PUT /config must include scoring.reliability');
    assert.equal('expected_config_version' in savedConfigPayload, false);
    assert.equal(savedConfigPayload.scoring.reliability.weight_4xx, 0);
    assert.equal(savedConfigPayload.scoring.reliability.weight_429, 0.5);
    assert.equal(savedConfigPayload.scoring.reliability.exempt_non_upstream, false);
    assert.equal(savedConfigPayload.scoring.reliability.use_explicit_zero_weights, true);

    // 3. CSP safety check: no inline event handler attributes in loader.js
    assert.equal(/\son(click|change|input|submit|mouseover|mouseout)=/i.test(LOADER_SOURCE), false, 'loader.js must not contain inline DOM event handlers');
  } finally {
    h.teardown();
  }

  // 4. Clean unmount leaves zero plugin DOM nodes
  assert.equal(h.document.querySelectorAll('[data-s2p-plugin="account-quality"]').length, 0, 'unmount must clean up all plugin DOM nodes');
});

test('Scenario 11: Rapid preset/tab switches discard stale out-of-order /period responses and never stick refresh button spinning on AbortError', async () => {
  let resolveSlow30d = null;
  let rejectAborted7d = null;

  const h = createHarness({
    fetchImpl: (url, opts) => {
      if (url.endsWith('/config')) {
        return Promise.resolve(jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0 } }));
      }
      if (url.endsWith('/metrics/batch')) {
        return Promise.resolve(jsonResponse({ code: 0, data: { window: '1h', data_completeness: { ops_monitoring_enabled: true }, items: {} } }));
      }
      if (url.includes('/daily/dates')) {
        return Promise.resolve(jsonResponse({ code: 0, data: { dates: [] } }));
      }
      if (url.includes('/daily')) {
        return Promise.resolve(jsonResponse({
          code: 0,
          data: {
            date: '2026-12-02',
            timezone: 'Asia/Shanghai',
            pool_summary: { total_accounts: 1, active_accounts_with_usage: 1, total_requests: 10, total_success: 10, total_errors: 0, overall_success_rate_pct: 100, avg_daily_score: 91.0, tier_counts: { strong_topup: 1 } },
            period_summary: [],
            accounts: [{ account_id: 1, name: 'acc-single-ok', platform: 'anthropic', daily_score: 91.0, totals: { total_requests: 10, success_count: 10, error_count: 0 }, recharge_recommendation: { tier: 'strong_topup', label: '强烈推荐加仓' }, periods: [], anomaly_attribution: {} }],
          },
        }));
      }
      if (url.includes('/period?preset=30d')) {
        // Slow 30d promise that ignores abort and resolves later with stale data
        return new Promise((resolve) => {
          resolveSlow30d = () => resolve(jsonResponse({
            code: 0,
            data: {
              preset: '30d',
              start_date: '2026-11-03',
              end_date: '2026-12-02',
              days_count: 30,
              timezone: 'Asia/Shanghai',
              pool_summary: { total_accounts: 1, active_accounts_with_usage: 1, total_requests: 999, total_success: 900, total_errors: 99, overall_success_rate_pct: 90.0, avg_period_score: 42.0, tier_counts: { stop_topup: 1 } },
              daily_trend: [],
              accounts: [{ account_id: 99, name: 'stale-30d-ghost', platform: 'openai', period_score: 42.0, totals: { total_requests: 999, success_count: 900, error_count: 99 }, cross_day_stability: {}, daily_series: [], recharge_recommendation: { tier: 'stop_topup', label: '建议停充' }, anomaly_attribution: {} }],
            },
          }));
        });
      }
      if (url.includes('/period?preset=7d')) {
        return Promise.resolve(jsonResponse({
          code: 0,
          data: {
            preset: '7d',
            start_date: '2026-11-26',
            end_date: '2026-12-02',
            days_count: 7,
            timezone: 'Asia/Shanghai',
            pool_summary: { total_accounts: 1, active_accounts_with_usage: 1, total_requests: 77, total_success: 77, total_errors: 0, overall_success_rate_pct: 100.0, avg_period_score: 96.5, tier_counts: { strong_topup: 1 } },
            daily_trend: [],
            accounts: [{ account_id: 7, name: 'fresh-7d-winner', platform: 'anthropic', period_score: 96.5, totals: { total_requests: 77, success_count: 77, error_count: 0 }, cross_day_stability: { total_days: 7, active_days: 7, healthy_day_ratio: 1 }, daily_series: [], recharge_recommendation: { tier: 'strong_topup', label: '强烈推荐加仓' }, anomaly_attribution: {} }],
          },
        }));
      }
      if (url.includes('/period?preset=this_month')) {
        // Rejects with AbortError when aborted
        return new Promise((_resolve, reject) => {
          rejectAborted7d = reject;
          if (opts && opts.signal) {
            opts.signal.addEventListener('abort', () => {
              const e = new Error('Aborted');
              e.name = 'AbortError';
              reject(e);
            });
          }
        });
      }
      return Promise.resolve(jsonResponse({ code: 0, data: {} }));
    },
  });

  try {
    h.setAccountRows([{ id: 1, name: 'acc-single-ok' }]);
    h.boot();
    await wait(140);

    // Open sched panel
    const toolbar = h.document.querySelector('[data-s2p-role="toolbar"]');
    const openBtn = h.document.createElement('button');
    openBtn.setAttribute('data-s2p-action', 'sched-panel');
    toolbar.dispatchEvent({ type: 'click', target: openBtn });
    await wait(80);

    const drawer = h.document.querySelector('.s2p-aq-drawer-backdrop');
    // 1. Click 30d (starts slow in-flight request)
    const btn30d = h.document.createElement('button');
    btn30d.setAttribute('data-s2p-period-preset', '30d');
    drawer.dispatchEvent({ type: 'click', target: btn30d });
    await wait(20);
    assert.ok(typeof resolveSlow30d === 'function', 'slow 30d fetch should be in-flight');

    // 2. Rapidly switch to 7d before 30d completes
    const btn7d = h.document.createElement('button');
    btn7d.setAttribute('data-s2p-period-preset', '7d');
    drawer.dispatchEvent({ type: 'click', target: btn7d });
    await wait(60);
    assert.match(drawer.innerHTML, /fresh-7d-winner/);
    assert.match(drawer.innerHTML, /2026-11-26 ~ 2026-12-02/);

    // 3. Stale 30d response finally resolves -> MUST NOT overwrite 7d!
    resolveSlow30d();
    await wait(50);
    assert.match(drawer.innerHTML, /fresh-7d-winner/, '7d result must remain displayed');
    assert.equal(drawer.innerHTML.includes('stale-30d-ghost'), false, 'stale 30d response must be discarded');
    assert.equal(drawer.innerHTML.includes('2026-11-03'), false, 'stale 30d start_date must not overwrite 7d');

    // 4. Start this_month (will abort) then immediately switch to single -> refresh button must NOT be stuck disabled/spinning!
    const btnMonth = h.document.createElement('button');
    btnMonth.setAttribute('data-s2p-period-preset', 'this_month');
    drawer.dispatchEvent({ type: 'click', target: btnMonth });
    await wait(20);
    assert.ok(rejectAborted7d, 'this_month request should be in-flight');

    const btnSingle = h.document.createElement('button');
    btnSingle.setAttribute('data-s2p-period-preset', 'single');
    drawer.dispatchEvent({ type: 'click', target: btnSingle });
    await wait(80);
    assert.match(drawer.innerHTML, /acc-single-ok/);
    assert.equal(drawer.innerHTML.includes('data-s2p-daily-refresh="1" disabled'), false, 'refresh button must not be stuck disabled');
    assert.equal(drawer.innerHTML.includes('s2p-aq-spin'), false, 'refresh spinner must not be stuck spinning');
  } finally {
    h.teardown();
  }
});

test('Scenario 12: Config save invalidates sched caches + dynamic exempt scope banner + ops_monitoring_enabled=false & Tab 2 missing-signal KPI parity', async () => {
  let dailyFetchCount = 0;
  let currentExempt = true;
  let opsEnabled = true;

  const h = createHarness({
    fetchImpl: async (url, opts) => {
      if (url.endsWith('/config') && (!opts || opts.method === 'GET' || !opts.method)) {
        return jsonResponse({
          code: 0,
          data: {
            default_window: '1h',
            auto_refresh_seconds: 0,
            scoring: { reliability: { exempt_non_upstream: currentExempt, weight_4xx: 0, use_explicit_zero_weights: true } },
          },
        });
      }
      if (url.endsWith('/config') && opts && opts.method === 'PUT') {
        const body = JSON.parse(opts.body);
        currentExempt = body.scoring.reliability.exempt_non_upstream;
        return jsonResponse({ code: 0, data: body });
      }
      if (url.endsWith('/metrics/batch')) {
        return jsonResponse({ code: 0, data: { window: '1h', data_completeness: { ops_monitoring_enabled: opsEnabled }, items: {} } });
      }
      if (url.includes('/daily/dates')) {
        return jsonResponse({ code: 0, data: { dates: [] } });
      }
      if (url.includes('/daily')) {
        dailyFetchCount++;
        return jsonResponse({
          code: 0,
          data: {
            date: '2026-12-02',
            timezone: 'Asia/Shanghai',
            data_completeness: { ops_monitoring_enabled: opsEnabled },
            pool_summary: {
              total_accounts: 1,
              active_accounts_with_usage: 1,
              total_requests: 100,
              total_success: 100,
              total_errors: 0,
              exempt_error_count: currentExempt ? 5 : 0,
              overall_success_rate_pct: opsEnabled ? 100.0 : null,
              avg_daily_score: currentExempt ? 92.0 : 75.0,
              tier_counts: { strong_topup: 1 },
            },
            period_summary: [],
            accounts: [
              {
                account_id: 501,
                name: 'policy-acc-alpha',
                platform: 'anthropic',
                daily_score: currentExempt ? 92.0 : 75.0,
                totals: { total_requests: 100, success_count: 100, error_count: 0, exempt_error_count: currentExempt ? 5 : 0 },
                periods: [],
                recharge_recommendation: { tier: 'strong_topup', label: '强烈推荐加仓' },
                anomaly_attribution: { summary: 'ok' },
              },
            ],
          },
        });
      }
      if (url.includes('/scoring/overview')) {
        return jsonResponse({
          code: 0,
          data: {
            mode: 'dry_run',
            auto_apply_ready: false,
            missing_active_signal_count: 1,
            summary: { total_accounts: 2, scored_accounts: 2, avg_dynamic_score: 80.0, pending_changes_count: 1, promote_count: 1, demote_count: 0, pinned_count: 0, probe_recommended_count: 0, starvation_probe_count: 0, stale_latency_count: 0 },
            accounts: [
              { account_id: 501, name: 'policy-acc-alpha', platform: 'anthropic', current_priority: 50, projected_priority: 1, priority_delta: -49, dynamic_score: 90.0, pinned: false, hysteresis_status: 'pending_change', score_breakdown: { has_active_evidence: true } },
              { account_id: 502, name: 'policy-acc-nosig', platform: 'anthropic', current_priority: 10, projected_priority: 10, priority_delta: 0, dynamic_score: 70.0, pinned: false, hysteresis_status: 'stable', score_breakdown: { has_active_evidence: false } },
            ],
          },
        });
      }
      return jsonResponse({ code: 0, data: {} });
    },
  });

  try {
    h.setAccountRows([{ id: 501, name: 'policy-acc-alpha' }]);
    h.boot();
    await wait(160);

    // 1. Open sched panel -> initial load with exempt=true
    const toolbar = h.document.querySelector('[data-s2p-role="toolbar"]');
    const openBtn = h.document.createElement('button');
    openBtn.setAttribute('data-s2p-action', 'sched-panel');
    toolbar.dispatchEvent({ type: 'click', target: openBtn });
    await wait(100);
    assert.equal(dailyFetchCount, 1);

    let drawer = h.document.querySelector('.s2p-aq-drawer-backdrop');
    assert.match(drawer.innerHTML, /已自动豁免非上游错误/);
    assert.match(drawer.innerHTML, /92\.0/);

    // 2. Open Settings Modal, disable exempt_non_upstream & save while panel is open -> MUST auto-invalidate & re-fetch /daily!
    const cfgBtn = h.document.createElement('button');
    cfgBtn.setAttribute('data-s2p-action', 'config');
    toolbar.dispatchEvent({ type: 'click', target: cfgBtn });
    await wait(80);
    const modal = h.document.querySelector('.s2p-aq-modal-backdrop');
    const form = modal.querySelector('[data-s2p-config-form="1"]');
    form.elements.exempt_non_upstream.checked = false;
    opsEnabled = false; // Also test ops_monitoring_enabled=false on next fetch!

    const saveBtn = h.document.createElement('button');
    saveBtn.setAttribute('data-s2p-modal-save', '1');
    modal.dispatchEvent({ type: 'click', target: saveBtn });
    await wait(140);

    assert.equal(dailyFetchCount, 2, 'saving config must invalidate sched cache and re-fetch active eval report');
    drawer = h.document.querySelector('.s2p-aq-drawer-backdrop');
    assert.match(drawer.innerHTML, /当前已关闭非上游错误豁免/);
    assert.match(drawer.innerHTML, /75\.0/);
    assert.match(drawer.innerHTML, /Ops 监控未开（错误率暂缺）/);

    // Filter Tab 1 while opsEnabled=false -> still must show Ops 监控未开 instead of 0.0%
    const dailySearch = drawer.querySelector('[data-s2p-sched-search="daily"]');
    dailySearch.value = 'policy-acc';
    drawer.dispatchEvent({ type: 'input', target: dailySearch });
    const dailyRes = drawer.querySelector('[data-s2p-sched-results="daily"]');
    assert.match(dailyRes.innerHTML, /Ops 监控未开（错误率暂缺）/);
    assert.equal(dailyRes.innerHTML.includes('扣分错 0 (0%)'), false);

    // 3. Switch to Tab 2 (overview) and filter matching both accounts -> avg_dynamic_score must match backend (80.0) & detect missing_active_signal via has_active_evidence=false!
    const ovTabBtn = h.document.createElement('button');
    ovTabBtn.setAttribute('data-s2p-sched-tab', 'overview');
    drawer.dispatchEvent({ type: 'click', target: ovTabBtn });
    await wait(100);

    const ovSearch = drawer.querySelector('[data-s2p-sched-search="overview"]');
    ovSearch.value = 'policy-acc';
    drawer.dispatchEvent({ type: 'input', target: ovSearch });
    const ovRes = drawer.querySelector('[data-s2p-sched-results="overview"]');
    assert.match(ovRes.innerHTML, /筛选均分 80\.0/, 'avg_dynamic_score must match backend formula including all finite dynamic_score accounts');
    assert.match(ovRes.innerHTML, /当前筛选命中 <strong>1 \/ 2<\/strong>/, 'missing_active_signal_count must detect score_breakdown.has_active_evidence === false');
  } finally {
    h.teardown();
  }
});

test('Scenario 13: Output throughput (TPS) column, low-TPS penalty badge, toolbar TPS pill/ranking, drawer TPS KPI/chart/model column, and Settings Card 4 TPS controls', async () => {
  const previewPayloads = [];
  const h = createHarness({
    fetchImpl: async (url, init) => {
      const u = String(url);
      if (u.includes('/config') && (!init || init.method !== 'PUT')) {
        return jsonResponse({
          code: 0,
          data: {
            default_window: '1h',
            auto_refresh_seconds: 0,
            include_recovered_failovers: true,
            auth_error_immediate_unhealthy: true,
            min_sample_count: 8,
            thresholds: { ttft_p95_good_ms: 8000, ttft_p95_warn_ms: 20000, error_rate_good_pct: 5, error_rate_warn_pct: 15 },
            scoring: {
              enabled: true,
              preset: 'balanced',
              tps: { enabled: true, good_tps: 30, warn_tps: 25, max_penalty: 25, min_samples: 3 }
            }
          }
        });
      }
      if (u.includes('/metrics/batch')) {
        return jsonResponse({
          code: 0,
          data: {
            window: '1h',
            generated_at: '2026-12-09T08:00:00Z',
            data_completeness: { ops_monitoring_enabled: true, warning: '' },
            thresholds: {
              min_sample_count: 8,
              ttft_p95_good_ms: 8000,
              ttft_p95_warn_ms: 20000,
              error_rate_good_pct: 5,
              error_rate_warn_pct: 15,
              tps_enabled: true,
              tps_good: 30,
              tps_warn: 25,
              tps_max_penalty: 25,
              tps_min_samples: 3
            },
            items: {
              '901': {
                account_id: 901,
                health_grade: 'healthy',
                health_score: 96,
                health_reasons: [],
                total_requests: 40,
                success_count: 40,
                error_count: 0,
                error_rate_pct: 0,
                success_rate_pct: 100,
                ttft_sample_count: 40,
                ttft_avg_ms: 900,
                ttft_p50_ms: 850,
                ttft_p95_ms: 1400,
                output_tokens: 24000,
                tps_sample_count: 30,
                tps_avg: 42.5,
                tps_p50: 44.0,
                tps_effective: 43.55,
                tps_source: 'decode',
                tps_penalty: 0,
                dynamic_score: 95.0,
                current_priority: 1,
                projected_priority: 1,
                priority_delta: 0,
                score_breakdown: { reliability: 100, ttft: 95, latency: 92, stability: 96, raw_score: 95, ema_score: 95, confidence: 0.9, penalty: 0, tps_value: 43.55, tps_penalty: 0 }
              },
              '902': {
                account_id: 902,
                health_grade: 'degraded',
                health_score: 68,
                health_reasons: ['low_tps'],
                total_requests: 30,
                success_count: 30,
                error_count: 0,
                error_rate_pct: 0,
                success_rate_pct: 100,
                ttft_sample_count: 30,
                ttft_avg_ms: 1000,
                ttft_p50_ms: 950,
                ttft_p95_ms: 1600,
                output_tokens: 15000,
                tps_sample_count: 25,
                tps_avg: 16.0,
                tps_p50: 15.0,
                tps_effective: 15.3,
                tps_source: 'decode',
                tps_penalty: 11.7,
                dynamic_score: 81.2,
                current_priority: 1,
                projected_priority: 15,
                priority_delta: 14,
                score_breakdown: { reliability: 100, ttft: 94, latency: 90, stability: 95, raw_score: 81.2, ema_score: 81.2, confidence: 0.88, penalty: 0, tps_value: 15.3, tps_penalty: 11.7 }
              },
              '903': {
                account_id: 903,
                health_grade: 'healthy',
                health_score: 92,
                health_reasons: [],
                total_requests: 15,
                success_count: 15,
                error_count: 0,
                error_rate_pct: 0,
                success_rate_pct: 100,
                ttft_sample_count: 15,
                ttft_avg_ms: 1100,
                ttft_p50_ms: 1000,
                ttft_p95_ms: 1700,
                output_tokens: 400,
                tps_sample_count: 2,
                tps_avg: 12.0,
                tps_p50: 12.0,
                tps_effective: 12.0,
                tps_source: 'decode',
                tps_penalty: 0
              }
            }
          }
        });
      }
      if (u.includes('/accounts/902/detail')) {
        return jsonResponse({
          code: 0,
          data: {
            window: '1h',
            generated_at: '2026-12-09T08:00:00Z',
            data_completeness: { ops_monitoring_enabled: true, warning: '' },
            account_meta: { id: 902, name: 'slow-channel-902', platform: 'anthropic', type: 'apikey', status: 'active', schedulable: true },
            summary: {
              account_id: 902,
              health_grade: 'degraded',
              health_score: 68,
              health_reasons: ['low_tps'],
              total_requests: 30,
              success_count: 30,
              error_count: 0,
              error_rate_pct: 0,
              success_rate_pct: 100,
              ttft_sample_count: 30,
              ttft_p50_ms: 950,
              ttft_p95_ms: 1600,
              output_tokens: 15000,
              tps_sample_count: 25,
              tps_avg: 16.0,
              tps_p50: 15.0,
              tps_effective: 15.3,
              tps_source: 'decode',
              tps_penalty: 11.7,
              dynamic_score: 81.2,
              current_priority: 1,
              projected_priority: 15,
              priority_delta: 14,
              score_breakdown: { reliability: 100, ttft: 94, latency: 90, stability: 95, raw_score: 81.2, ema_score: 81.2, confidence: 0.88, penalty: 0, tps_value: 15.3, tps_penalty: 11.7 }
            },
            timeseries: [
              { bucket: '2026-12-09T07:30:00Z', success_count: 12, error_count: 0, output_tokens: 7000, tps_sample_count: 10, tps_avg: 16.5, tps_p50: 15.5 },
              { bucket: '2026-12-09T07:45:00Z', success_count: 18, error_count: 0, output_tokens: 8000, tps_sample_count: 15, tps_avg: 15.5, tps_p50: 14.5 }
            ],
            error_breakdown: [],
            model_breakdown: [
              { model: 'claude-sonnet-4-5', total_requests: 30, success_count: 30, error_count: 0, error_rate_pct: 0, ttft_p50_ms: 950, ttft_p95_ms: 1600, output_tokens: 15000, tps_sample_count: 25, tps_avg: 16.0, tps_p50: 15.0, tps_effective: 15.3, tps_source: 'decode' }
            ],
            recent_errors: []
          }
        });
      }
      if (u.includes('/scoring/preview-curve')) {
        previewPayloads.push(JSON.parse(init.body));
        return jsonResponse({ code: 0, data: { curve_points: [], distribution: [], impact_summary: { total_accounts: 3 }, simulated_accounts: [] } });
      }
      if (u.includes('/admin-key')) {
        return jsonResponse({ code: 0, data: { configured: false, ui_configured: false, env_configured: false } });
      }
      if (u.includes('/api/v1/plugins')) {
        return jsonResponse({ code: 0, data: { items: [{ id: 'account-quality', version: '1.3.0', enabled: true }] } });
      }
      return jsonResponse({ code: 0, data: {} });
    }
  });

  try {
    h.setAccountRows([
      { id: 901, name: 'fast-channel-901' },
      { id: 902, name: 'slow-channel-902' },
      { id: 903, name: 'low-sample-903' }
    ]);
    h.boot();
    await wait(160);

    // 1. Verify TPS column renders healthy green (43.6 t/s), penalized slow (-11.7分), and low-sample guard (·低量)
    const td901 = h.tbody.children[0].querySelector('td[data-s2p-col="tps"]');
    const td902 = h.tbody.children[1].querySelector('td[data-s2p-col="tps"]');
    const td903 = h.tbody.children[2].querySelector('td[data-s2p-col="tps"]');
    assert.match(td901.innerHTML, /43\.5 t\/s|43\.6 t\/s/);
    assert.match(td901.innerHTML, /s2p-aq-val-healthy/);
    assert.equal(td901.innerHTML.includes('s2p-aq-tps-pen-tag'), false);

    assert.match(td902.innerHTML, /15\.3 t\/s/);
    assert.match(td902.innerHTML, /s2p-aq-tps-pen-tag/);
    assert.match(td902.innerHTML, /-11\.7分/);

    assert.match(td903.innerHTML, /12\.0 t\/s/);
    assert.match(td903.innerHTML, /低量/);
    assert.equal(td903.innerHTML.includes('s2p-aq-tps-pen-tag'), false);

    // 2. Verify toolbar TPS avg pill shows slow count and opens popover on TPS tab
    const toolbar = h.document.querySelector('[data-s2p-role="toolbar"]');
    assert.match(toolbar.innerHTML, /data-s2p-action="ranking-tps"/);
    assert.match(toolbar.innerHTML, /\(慢1\)/);

    const tpsPill = h.document.createElement('button');
    tpsPill.setAttribute('data-s2p-action', 'ranking-tps');
    toolbar.dispatchEvent({ type: 'click', target: tpsPill });
    await wait(40);
    const popover = h.document.querySelector('.s2p-aq-popover');
    assert.ok(popover, 'TPS popover should open');
    assert.match(popover.innerHTML, /data-s2p-pop-tab="tps"/);
    assert.match(popover.innerHTML, /slow-channel-902/);

    // 3. Click slow row TPS cell to open Diagnostic Drawer -> verify TPS KPI, penalty alert, model TPS column, and TPS chart mode
    h.document.dispatchClick(td902);
    await wait(120);
    const drawer = h.document.querySelector('.s2p-aq-drawer-backdrop');
    assert.ok(drawer, 'diagnostic drawer should open');
    assert.match(drawer.innerHTML, /输出吞吐速度 \(TPS · Tokens\/s\)/);
    assert.match(drawer.innerHTML, /TPS 低速扣分已触发/);
    assert.match(drawer.innerHTML, /-11\.7 分/);
    assert.match(drawer.innerHTML, /data-s2p-chart-mode="tps"/);
    assert.match(drawer.innerHTML, /claude-sonnet-4-5/);

    // Switch chart mode to TPS -> renders normal (30) & warn (25) dashed reference lines
    const tpsModeBtn = h.document.createElement('button');
    tpsModeBtn.setAttribute('data-s2p-chart-mode', 'tps');
    drawer.dispatchEvent({ type: 'click', target: tpsModeBtn });
    await wait(40);
    assert.match(drawer.innerHTML, /正常线 \(30\)/);
    assert.match(drawer.innerHTML, /扣分线 \(25\)/);

    // 4. Mount Settings panel -> verify TPS config card, zone bar, live penalty preview, and preview-curve payload
    h.teardown();
  } finally {
    h.teardown();
  }

  // Mount fresh harness on /admin/settings to verify Settings Card 4 TPS controls
  const h2 = createHarness({
    pathname: '/admin/settings',
    hash: '#plugin-account-quality',
    fetchImpl: async (url, init) => {
      const u = String(url);
      if (u.includes('/config') && (!init || init.method !== 'PUT')) {
        return jsonResponse({
          code: 0,
          data: {
            default_window: '1h',
            auto_refresh_seconds: 30,
            include_recovered_failovers: true,
            auth_error_immediate_unhealthy: true,
            min_sample_count: 8,
            thresholds: { ttft_p95_good_ms: 8000, ttft_p95_warn_ms: 20000, error_rate_good_pct: 5, error_rate_warn_pct: 15 },
            scoring: { enabled: true, preset: 'balanced', tps: { enabled: true, good_tps: 30, warn_tps: 25, max_penalty: 25, min_samples: 3 } }
          }
        });
      }
      if (u.includes('/scoring/preview-curve')) {
        previewPayloads.push(JSON.parse(init.body));
        return jsonResponse({ code: 0, data: { curve_points: [], distribution: [], impact_summary: { total_accounts: 2 }, simulated_accounts: [] } });
      }
      if (u.includes('/admin-key')) {
        return jsonResponse({ code: 0, data: { configured: false } });
      }
      if (u.includes('/api/v1/plugins')) {
        return jsonResponse({ code: 0, data: { items: [{ id: 'account-quality', version: '1.3.0', enabled: true }] } });
      }
      return jsonResponse({ code: 0, data: {} });
    }
  });
  const container2 = h2.document.createElement('div');
  container2.className = 'mx-auto max-w-6xl space-y-6';
  const form2 = h2.document.createElement('form');
  form2.className = 'space-y-6';
  const tabsShell2 = h2.document.createElement('div');
  tabsShell2.className = 'settings-tabs-shell';
  const tabsEl2 = h2.document.createElement('div');
  tabsEl2.className = 'settings-tabs';
  const nativeTab2 = h2.document.createElement('button');
  nativeTab2.className = 'settings-tab settings-tab-active';
  tabsEl2.appendChild(nativeTab2);
  tabsShell2.appendChild(tabsEl2);
  form2.appendChild(tabsShell2);
  container2.appendChild(form2);
  h2.document.body.appendChild(container2);
  try {
    h2.boot();
    await wait(240);
    const panel = h2.document.querySelector('#settings-panel-account-quality');
    assert.ok(panel, 'settings panel should render');
    assert.match(panel.innerHTML, /data-s2p-sp-tps-block="1"/);
    assert.match(panel.innerHTML, /data-s2p-sp-field="scoring\.tps\.good_tps" value="30"/);
    assert.match(panel.innerHTML, /data-s2p-sp-field="scoring\.tps\.warn_tps" value="25"/);
    assert.match(panel.innerHTML, /偏慢扣分 &lt; 25 TPS/);
    assert.match(panel.innerHTML, /正常流畅 ≥ 30 TPS/);
    assert.match(panel.innerHTML, /25 TPS → 不扣分/);
    assert.match(panel.innerHTML, /20 TPS → -6\.5分/);

    // Edit warn_tps to 20 -> live zone bar, preview strip, and preview-curve payload update cleanly
    const warnInput = h2.document.createElement('input');
    warnInput.setAttribute('data-s2p-sp-field', 'scoring.tps.warn_tps');
    warnInput.value = '20';
    panel.dispatchEvent({ type: 'input', target: warnInput });
    await wait(240);

    const lastPrev = previewPayloads[previewPayloads.length - 1];
    assert.ok(lastPrev && lastPrev.tps, 'preview-curve should include draft tps payload');
    assert.equal(lastPrev.tps.warn_tps, 20);
    assert.equal(lastPrev.tps.good_tps, 30);
    assert.equal(lastPrev.tps.enabled, true);

    // Toggle tps.enabled off -> triggers full panel re-render showing disabled banner and sends enabled=false
    const toggleInput = h2.document.createElement('input');
    toggleInput.setAttribute('data-s2p-sp-field', 'scoring.tps.enabled');
    toggleInput.checked = false;
    panel.dispatchEvent({ type: 'change', target: toggleInput });
    await wait(240);
    assert.match(panel.innerHTML, /当前已关闭低 TPS 扣分/);
    const lastPrevOff = previewPayloads[previewPayloads.length - 1];
    assert.equal(lastPrevOff.tps.enabled, false);
  } finally {
    h2.teardown();
  }
});

test('Scenario 14: Engine v2 discrete tier/health/dwell/canary badges, daily model_ttft_ratio & TPS penalty, and v2/v1 Settings switch', async () => {
  const previewPayloads = [];
  let savedConfigPayload = null;

  // Part A: Accounts table + Scheduling Overview + Daily Report v2 rendering
  const h = createHarness({
    pathname: '/admin/accounts',
    fetchImpl: async (url, init) => {
      const u = String(url);
      if (u.includes('/config')) {
        return jsonResponse({
          code: 0,
          data: {
            default_window: '1h',
            auto_refresh_seconds: 30,
            scoring: { enabled: true, algorithm_version: 'v2', preset: 'balanced' },
          },
        });
      }
      if (u.includes('/metrics/batch')) {
        return jsonResponse({
          code: 0,
          data: {
            window: '1h',
            generated_at: '2026-12-09T10:00:00Z',
            data_completeness: { ops_monitoring_enabled: true },
            items: {
              '475': {
                account_id: 475,
                total_requests: 120,
                success_count: 120,
                error_count: 0,
                error_rate_pct: 0,
                success_rate_pct: 100,
                health_grade: 'healthy',
                health_score: 92,
                current_priority: 1,
                dynamic_score: 88.5,
                projected_priority: 1,
                priority_delta: 0,
                score_breakdown: {
                  reliability: 99,
                  ttft: 86,
                  latency: 90,
                  stability: 85,
                  raw_score: 88.5,
                  ema_score: 88.5,
                  confidence: 0.94,
                  assigned_tier: 'T1',
                  health_state: 'HEALTHY',
                },
              },
            },
          },
        });
      }
      if (u.includes('/scoring/overview')) {
        return jsonResponse({
          code: 0,
          data: {
            generated_at: '2026-12-09T10:00:00Z',
            algorithm_version: 'v2',
            mode: 'dry_run',
            auto_apply_ready: false,
            summary: { total_accounts: 2, scored_accounts: 2, avg_dynamic_score: 64.0, pending_changes_count: 1, promote_count: 1, demote_count: 0 },
            accounts: [
              {
                account_id: 475,
                name: 'ch-primary-fast',
                platform: 'anthropic',
                current_priority: 10,
                dynamic_score: 88.5,
                projected_priority: 1,
                priority_delta: -9,
                hysteresis_status: 'dwell_confirming',
                dwell_progress: '2/5',
                assigned_tier: 'T1',
                health_state: 'HEALTHY',
                group_leader_score: 88.5,
                model_ttft_ratio: 1.07,
                score_breakdown: { reliability_enabled: true, reliability_available: true, reliability_score: 99, assigned_tier: 'T1', health_state: 'HEALTHY' },
              },
              {
                account_id: 481,
                name: 'ch-quarantined-peer',
                platform: 'anthropic',
                current_priority: 600,
                dynamic_score: 28.0,
                projected_priority: 50,
                priority_delta: -550,
                hysteresis_status: 'canary_probing',
                canary_state: 'active',
                assigned_tier: 'T5',
                health_state: 'QUARANTINED',
                score_breakdown: { reliability_enabled: true, reliability_available: true, reliability_score: 20, assigned_tier: 'T5', health_state: 'QUARANTINED' },
              },
            ],
          },
        });
      }
      if (u.includes('/daily/dates')) {
        return jsonResponse({ code: 0, data: { dates: [{ date: '2026-12-09' }] } });
      }
      if (u.includes('/daily')) {
        return jsonResponse({
          code: 0,
          data: {
            date: '2026-12-09',
            timezone: 'Asia/Shanghai',
            is_partial_day: true,
            data_completeness: { ops_monitoring_enabled: true },
            pool_summary: { total_accounts: 2, total_requests: 500, avg_daily_score: 79.0 },
            accounts: [
              {
                account_id: 475,
                name: 'ch-primary-fast',
                platform: 'anthropic',
                daily_score: 91.2,
                rank_overall: 1,
                totals: { total_requests: 400, ttft_p95_ms: 28000, model_ttft_ratio: 1.07, error_rate_pct: 0.2, availability_pct: 99.8, tps_sample_count: 120, tps_effective: 273.0 },
                recharge_recommendation: { tier: 'strong_topup', label: '强烈推荐加仓', reasons: ['综合表现优异'] },
              },
              {
                account_id: 135,
                name: 'slow-ch',
                platform: 'anthropic',
                daily_score: 76.0,
                rank_overall: 2,
                totals: { total_requests: 100, ttft_p95_ms: 4200, model_ttft_ratio: 1.48, error_rate_pct: 0.5, availability_pct: 99.5, tps_sample_count: 40, tps_effective: 15.5, tps_penalty: 8.2 },
                recharge_recommendation: { tier: 'reduce_observe', label: '降额观察', reasons: ['输出吞吐严重偏低'] },
              },
            ],
          },
        });
      }
      return jsonResponse({ code: 0, data: {} });
    },
  });

  try {
    h.setAccountRows([{ id: 475, name: 'ch-primary-fast' }]);
    h.boot();
    await wait(240);

    // 1. Accounts table cell displays compact T1 tier badge
    const statusCell = h.tbody.children[0].querySelector('td[data-s2p-col="status"]');
    assert.ok(statusCell, 'status cell should render');
    assert.match(statusCell.innerHTML, /s2p-aq-v2-tier-chip s2p-aq-v2-tier-t1/);
    assert.match(statusCell.innerHTML, />T1</);

    // 2. Open Scheduling panel -> verify Daily tab v2 model_ttft_ratio & TPS penalty tags
    const toolbar = h.document.querySelector('[data-s2p-role="toolbar"]');
    const schedBtn = h.document.createElement('button');
    schedBtn.setAttribute('data-s2p-action', 'sched-panel');
    toolbar.dispatchEvent({ type: 'click', target: schedBtn });
    await wait(160);

    const panel = h.document.querySelector('.s2p-aq-drawer-backdrop');
    assert.ok(panel, 'sched panel should open');
    assert.match(panel.innerHTML, /s2p-aq-model-ratio-ok[^>]*>1\.07x</);
    assert.match(panel.innerHTML, /s2p-aq-model-ratio-slow[^>]*>1\.48x</);
    assert.match(panel.innerHTML, /s2p-aq-tps-pen-tag[^>]*>-8\.2分</);

    // 3. Switch to Scheduling Overview tab -> verify v2 badges, dwell progress, canary, and relative TTFT ratio
    const ovTabBtn = h.document.createElement('button');
    ovTabBtn.setAttribute('data-s2p-sched-tab', 'overview');
    panel.dispatchEvent({ type: 'click', target: ovTabBtn });
    await wait(160);

    assert.match(panel.innerHTML, /引擎 v2 · 分组离散调度/);
    assert.match(panel.innerHTML, /T1 主力/);
    assert.match(panel.innerHTML, /T5 隔离/);
    assert.match(panel.innerHTML, /s2p-aq-v2-hs-healthy">健康</);
    assert.match(panel.innerHTML, /s2p-aq-v2-hs-quarantined">隔离</);
    assert.match(panel.innerHTML, /确认中 2\/5/);
    assert.match(panel.innerHTML, /金丝雀探活/);
    assert.match(panel.innerHTML, /相对TTFT 1\.07x/);
  } finally {
    h.teardown();
  }

  // Part B: Settings Card 4 v2 controls, non-monotonic validation, and instant v1 rollback toggle
  const h2 = createHarness({
    pathname: '/admin/settings',
    hash: '#plugin-account-quality',
    fetchImpl: async (url, init) => {
      const u = String(url);
      if (u.includes('/config') && init && init.method === 'PUT') {
        savedConfigPayload = JSON.parse(init.body);
        return jsonResponse({ code: 0, data: savedConfigPayload });
      }
      if (u.includes('/config')) {
        return jsonResponse({
          code: 0,
          data: {
            default_window: '1h',
            auto_refresh_seconds: 30,
            scoring: { enabled: true, algorithm_version: 'v2', preset: 'balanced' },
          },
        });
      }
      if (u.includes('/scoring/preview-curve')) {
        const body = JSON.parse(init.body);
        previewPayloads.push(body);
        return jsonResponse({
          code: 0,
          data: {
            algorithm_version: body.algorithm_version || 'v2',
            curve_points: [{ score: 0, priority: 950 }, { score: 75, priority: 1 }, { score: 100, priority: 1 }],
            distribution: [],
            impact_summary: { total_accounts: 2, would_change_count: 1 },
            simulated_accounts: [{ account_id: 475, name: 'ch-primary-fast', dynamic_score: 88, current_priority: 10, simulated_priority: 1, priority_delta: -9, assigned_tier: 'T1' }],
          },
        });
      }
      if (u.includes('/admin-key')) {
        return jsonResponse({ code: 0, data: { configured: false } });
      }
      return jsonResponse({ code: 0, data: {} });
    },
  });
  const container2 = h2.document.createElement('div');
  container2.className = 'mx-auto max-w-6xl space-y-6';
  const form2 = h2.document.createElement('form');
  form2.className = 'space-y-6';
  const tabsShell2 = h2.document.createElement('div');
  tabsShell2.className = 'settings-tabs-shell';
  const tabsEl2 = h2.document.createElement('div');
  tabsEl2.className = 'settings-tabs';
  const nativeTab2 = h2.document.createElement('button');
  nativeTab2.className = 'settings-tab settings-tab-active';
  tabsEl2.appendChild(nativeTab2);
  tabsShell2.appendChild(tabsEl2);
  form2.appendChild(tabsShell2);
  container2.appendChild(form2);
  h2.document.body.appendChild(container2);

  try {
    h2.boot();
    await wait(240);

    const panel = h2.document.querySelector('#settings-panel-account-quality');
    assert.ok(panel, 'settings panel should render');
    assert.match(panel.innerHTML, /data-s2p-sp-v2-block="1"/);
    assert.match(panel.innerHTML, /data-s2p-sp-v2-ctrl="1"/);
    assert.doesNotMatch(panel.innerHTML, /data-s2p-sp-v1-curve="1"/);
    assert.match(panel.innerHTML, /data-s2p-sp-field="scoring\.v2\.tiers\.primary" value="1"/);
    assert.match(panel.innerHTML, /data-s2p-sp-field="scoring\.v2\.tiers\.dead" value="950"/);
    assert.match(panel.innerHTML, /Engine v2 离散 6 档映射阶梯/);

    // Edit v2 head_gap_points and Canary backend-aligned keys -> preview-curve receives exact Go JSON fields
    const gapInput = h2.document.createElement('input');
    gapInput.setAttribute('data-s2p-sp-field', 'scoring.v2.head_gap_points');
    gapInput.value = '8';
    panel.dispatchEvent({ type: 'input', target: gapInput });

    const qWaitInput = h2.document.createElement('input');
    qWaitInput.setAttribute('data-s2p-sp-field', 'scoring.v2.quarantine_wait_minutes');
    qWaitInput.value = '45';
    panel.dispatchEvent({ type: 'input', target: qWaitInput });

    const cDurInput = h2.document.createElement('input');
    cDurInput.setAttribute('data-s2p-sp-field', 'scoring.v2.canary_duration_minutes');
    cDurInput.value = '20';
    panel.dispatchEvent({ type: 'input', target: cDurInput });

    const cMaxInput = h2.document.createElement('input');
    cMaxInput.setAttribute('data-s2p-sp-field', 'scoring.v2.max_canaries_per_group');
    cMaxInput.value = '2';
    panel.dispatchEvent({ type: 'input', target: cMaxInput });
    await wait(240);

    const v2Preview = previewPayloads[previewPayloads.length - 1];
    assert.equal(v2Preview.algorithm_version, 'v2');
    assert.ok(v2Preview.v2, 'preview-curve must include v2 config object');
    assert.equal(v2Preview.v2.head_gap_points, 8);
    assert.equal(v2Preview.v2.tiers.primary, 1);
    assert.equal(v2Preview.v2.tier_hysteresis_margin, 2.5);
    assert.equal(v2Preview.v2.min_hold_seconds, 600);
    assert.equal(v2Preview.v2.quarantine_wait_minutes, 45);
    assert.equal(v2Preview.v2.canary_duration_minutes, 20);
    assert.equal(v2Preview.v2.max_canaries_per_group, 2);
    assert.equal(v2Preview.v2.canary_backoff_base_minutes, 30);
    assert.equal(v2Preview.v2.auth_lock_minutes, 120);

    // Switch to v1 rollback mode -> reveals v1 curve inputs & hides v2 block, sends algorithm_version='v1'
    const v1Btn = h2.document.createElement('button');
    v1Btn.setAttribute('data-s2p-sp-alg-ver', 'v1');
    panel.dispatchEvent({ type: 'click', target: v1Btn });
    await wait(240);

    assert.match(panel.innerHTML, /data-s2p-sp-v1-curve="1"/);
    assert.doesNotMatch(panel.innerHTML, /data-s2p-sp-v2-block="1"/);
    const v1Preview = previewPayloads[previewPayloads.length - 1];
    assert.equal(v1Preview.algorithm_version, 'v1');

    // Save config -> persists algorithm_version='v1' and aligned v2 fields cleanly
    const saveBtn = h2.document.createElement('button');
    saveBtn.setAttribute('data-s2p-sp-save', '1');
    panel.dispatchEvent({ type: 'click', target: saveBtn });
    await wait(120);

    assert.ok(savedConfigPayload && savedConfigPayload.scoring, 'PUT /config should save scoring payload');
    assert.equal(savedConfigPayload.scoring.algorithm_version, 'v1');
    assert.equal(savedConfigPayload.scoring.v2.head_gap_points, 8);
    assert.equal(savedConfigPayload.scoring.v2.quarantine_wait_minutes, 45);
    assert.equal(savedConfigPayload.scoring.v2.canary_duration_minutes, 20);
    assert.equal(savedConfigPayload.scoring.v2.max_canaries_per_group, 2);
  } finally {
    h2.teardown();
  }
});

test('Scenario 15: Engine v2 severe TTFT Avg circuit breaker settings, validation, and overview badges', async () => {
  const previewPayloads = [];
  let savedPayload = null;
  const h = createHarness({
    pathname: '/admin/settings',
    hash: '#plugin-account-quality',
    fetchImpl: async (url, init) => {
      const u = String(url);
      if (u.includes('/config') && init && init.method === 'PUT') {
        savedPayload = JSON.parse(init.body);
        return jsonResponse({ code: 0, data: savedPayload });
      }
      if (u.includes('/config')) {
        return jsonResponse({
          code: 0,
          data: {
            default_window: '1h',
            auto_refresh_seconds: 30,
            scoring: { enabled: true, algorithm_version: 'v2', preset: 'balanced' },
          },
        });
      }
      if (u.includes('/scoring/preview-curve')) {
        const body = JSON.parse(init.body);
        previewPayloads.push(body);
        return jsonResponse({
          code: 0,
          data: {
            algorithm_version: 'v2',
            curve_points: [{ score: 0, priority: 950 }, { score: 75, priority: 1 }],
            distribution: [],
            impact_summary: { total_accounts: 1, would_change_count: 1 },
            simulated_accounts: [],
          },
        });
      }
      if (u.includes('/admin-key')) {
        return jsonResponse({ code: 0, data: { configured: false } });
      }
      return jsonResponse({ code: 0, data: {} });
    },
  });

  const container = h.document.createElement('div');
  container.className = 'mx-auto max-w-6xl space-y-6';
  const form = h.document.createElement('form');
  form.className = 'space-y-6';
  const tabsShell = h.document.createElement('div');
  tabsShell.className = 'settings-tabs-shell';
  const tabsEl = h.document.createElement('div');
  tabsEl.className = 'settings-tabs';
  const nativeTab = h.document.createElement('button');
  nativeTab.className = 'settings-tab settings-tab-active';
  tabsEl.appendChild(nativeTab);
  tabsShell.appendChild(tabsEl);
  form.appendChild(tabsShell);
  container.appendChild(form);
  h.document.body.appendChild(container);

  try {
    h.boot();
    await wait(240);

    const panel = h.document.querySelector('#settings-panel-account-quality');
    assert.ok(panel, 'settings panel should render');
    assert.match(panel.innerHTML, /data-s2p-sp-field="scoring\.v2\.ttft_circuit_break_enabled"/);
    assert.match(panel.innerHTML, /data-s2p-sp-field="scoring\.v2\.ttft_circuit_break_disable_schedulable"/);
    assert.match(panel.innerHTML, /data-s2p-sp-field="scoring\.v2\.ttft_circuit_break_avg_ms" value="15000"/);
    assert.match(panel.innerHTML, /data-s2p-sp-field="scoring\.v2\.ttft_circuit_break_min_samples" value="5"/);
    assert.match(panel.innerHTML, /data-s2p-sp-field="scoring\.v2\.ttft_circuit_break_min_slow_count" value="3"/);
    assert.match(panel.innerHTML, /data-s2p-sp-field="scoring\.v2\.ttft_circuit_break_min_span_seconds" value="180"/);
    assert.match(panel.innerHTML, /data-s2p-sp-field="scoring\.v2\.ttft_circuit_break_confirm_ticks" value="3"/);
    assert.match(panel.innerHTML, /data-s2p-sp-field="scoring\.v2\.ttft_circuit_break_max_group_disable_pct" value="50"/);
    assert.match(panel.innerHTML, /data-s2p-sp-field="scoring\.v2\.ttft_circuit_break_minutes" value="60"/);
    assert.match(panel.innerHTML, /data-s2p-sp-field="scoring\.v2\.cold_start_explore_enabled"/);
    assert.match(panel.innerHTML, /data-s2p-sp-field="scoring\.v2\.explore_duration_minutes" value="10"/);
    assert.match(panel.innerHTML, /data-s2p-sp-field="scoring\.v2\.explore_cooldown_minutes" value="120"/);
    assert.match(panel.innerHTML, /data-s2p-sp-field="scoring\.v2\.explore_min_samples" value="2"/);
    assert.match(panel.innerHTML, /data-s2p-sp-field="scoring\.v2\.min_proven_samples" value="2"/);
    assert.match(panel.innerHTML, /data-s2p-sp-field="scoring\.weights\.latency" value="0\.25"/);
    assert.match(panel.innerHTML, /data-s2p-sp-ttft-pen-block="1"/);
    assert.match(panel.innerHTML, /data-s2p-sp-field="scoring\.ttft_penalty\.enabled"/);
    assert.match(panel.innerHTML, /data-s2p-sp-field="scoring\.ttft_penalty\.warn_ms" value="10000"/);
    assert.match(panel.innerHTML, /data-s2p-sp-field="scoring\.ttft_penalty\.max_penalty" value="35"/);

    // Edit TTFT circuit breaker & >10s mandatory deduction fields -> included in preview & save payloads
    const avgInp = h.document.createElement('input');
    avgInp.setAttribute('data-s2p-sp-field', 'scoring.v2.ttft_circuit_break_avg_ms');
    avgInp.value = '18000';
    panel.dispatchEvent({ type: 'input', target: avgInp });

    const holdInp = h.document.createElement('input');
    holdInp.setAttribute('data-s2p-sp-field', 'scoring.v2.ttft_circuit_break_minutes');
    holdInp.value = '90';
    panel.dispatchEvent({ type: 'input', target: holdInp });

    const ticksInp = h.document.createElement('input');
    ticksInp.setAttribute('data-s2p-sp-field', 'scoring.v2.ttft_circuit_break_confirm_ticks');
    ticksInp.value = '4';
    panel.dispatchEvent({ type: 'input', target: ticksInp });

    const capInp = h.document.createElement('input');
    capInp.setAttribute('data-s2p-sp-field', 'scoring.v2.ttft_circuit_break_max_group_disable_pct');
    capInp.value = '40';
    panel.dispatchEvent({ type: 'input', target: capInp });

    const penWarnInp = h.document.createElement('input');
    penWarnInp.setAttribute('data-s2p-sp-field', 'scoring.ttft_penalty.warn_ms');
    penWarnInp.value = '9000';
    panel.dispatchEvent({ type: 'input', target: penWarnInp });

    const penMaxInp = h.document.createElement('input');
    penMaxInp.setAttribute('data-s2p-sp-field', 'scoring.ttft_penalty.max_penalty');
    penMaxInp.value = '40';
    panel.dispatchEvent({ type: 'input', target: penMaxInp });

    const expDurInp = h.document.createElement('input');
    expDurInp.setAttribute('data-s2p-sp-field', 'scoring.v2.explore_duration_minutes');
    expDurInp.value = '12';
    panel.dispatchEvent({ type: 'input', target: expDurInp });

    const expCdInp = h.document.createElement('input');
    expCdInp.setAttribute('data-s2p-sp-field', 'scoring.v2.explore_cooldown_minutes');
    expCdInp.value = '90';
    panel.dispatchEvent({ type: 'input', target: expCdInp });
    await wait(240);

    const lastPrev = previewPayloads[previewPayloads.length - 1];
    assert.equal(lastPrev.v2.ttft_circuit_break_enabled, true);
    assert.equal(lastPrev.v2.ttft_circuit_break_disable_schedulable, true);
    assert.equal(lastPrev.v2.ttft_circuit_break_avg_ms, 18000);
    assert.equal(lastPrev.v2.ttft_circuit_break_min_samples, 5);
    assert.equal(lastPrev.v2.ttft_circuit_break_min_slow_count, 3);
    assert.equal(lastPrev.v2.ttft_circuit_break_min_span_seconds, 180);
    assert.equal(lastPrev.v2.ttft_circuit_break_confirm_ticks, 4);
    assert.equal(lastPrev.v2.ttft_circuit_break_max_group_disable_pct, 40);
    assert.equal(lastPrev.v2.ttft_circuit_break_minutes, 90);
    assert.equal(lastPrev.v2.cold_start_explore_enabled, true);
    assert.equal(lastPrev.v2.explore_duration_minutes, 12);
    assert.equal(lastPrev.v2.explore_cooldown_minutes, 90);
    assert.equal(lastPrev.v2.explore_min_samples, 2);
    assert.equal(lastPrev.weights.latency, 0.25);
    assert.equal(lastPrev.ttft_penalty.enabled, true);
    assert.equal(lastPrev.ttft_penalty.warn_ms, 9000);
    assert.equal(lastPrev.ttft_penalty.max_penalty, 40);
    assert.equal(lastPrev.ttft_penalty.min_samples, 3);

    const saveBtn = h.document.createElement('button');
    saveBtn.setAttribute('data-s2p-sp-save', '1');
    panel.dispatchEvent({ type: 'click', target: saveBtn });
    await wait(120);

    assert.equal(savedPayload.scoring.v2.ttft_circuit_break_avg_ms, 18000);
    assert.equal(savedPayload.scoring.v2.ttft_circuit_break_confirm_ticks, 4);
    assert.equal(savedPayload.scoring.v2.ttft_circuit_break_max_group_disable_pct, 40);
    assert.equal(savedPayload.scoring.v2.ttft_circuit_break_minutes, 90);
    assert.equal(savedPayload.scoring.v2.ttft_circuit_break_disable_schedulable, true);
    assert.equal(savedPayload.scoring.v2.cold_start_explore_enabled, true);
    assert.equal(savedPayload.scoring.v2.explore_duration_minutes, 12);
    assert.equal(savedPayload.scoring.v2.explore_cooldown_minutes, 90);
    assert.equal(savedPayload.scoring.v2.explore_min_samples, 2);
    assert.equal(savedPayload.scoring.weights.latency, 0.25);
    assert.equal(savedPayload.scoring.ttft_penalty.warn_ms, 9000);
    assert.equal(savedPayload.scoring.ttft_penalty.max_penalty, 40);
  } finally {
    h.teardown();
  }
});

test('Scenario 16: Group-pool quantile tiering UI renders group rank (#r/N), short-board & unverified-online badges, and default head_min_score=75', async () => {
  const h = createHarness({
    pathname: '/admin/accounts',
    fetchImpl: async (url) => {
      if (url.endsWith('/config')) {
        return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0 } });
      }
      if (url.endsWith('/metrics/batch')) {
        return jsonResponse({ code: 0, data: { window: '1h', generated_at: '2026-12-10T06:00:00Z', items: {} } });
      }
      if (url.includes('/scoring/overview')) {
        return jsonResponse({
          code: 0,
          data: {
            generated_at: '2026-12-10T06:00:00Z',
            algorithm_version: 'v2',
            mode: 'auto',
            auto_apply_ready: true,
            summary: { total_accounts: 3, scored_accounts: 3, avg_dynamic_score: 62.3 },
            accounts: [
              {
                account_id: 135,
                name: 'pro-allrounder',
                platform: 'openai',
                status: 'active',
                schedulable: true,
                current_priority: 1,
                projected_priority: 1,
                priority_delta: 0,
                dynamic_score: 90.0,
                health_state: 'healthy',
                assigned_tier: 'T1',
                group_leader_score: 90.0,
                group_rank: 1,
                group_pool_size: 14,
                hysteresis_status: 'stable',
                score_breakdown: { reliability_enabled: true, reliability_available: true, reliability_score: 99, latency_enabled: true, probe_available: true, latency_combined_score: 94, cache_rate_enabled: true, cache_rate_available: true, cache_rate_score: 94 },
                reasons: ['v2_pool_rank_t1'],
              },
              {
                account_id: 143,
                name: 'pro-cache-shortboard',
                platform: 'openai',
                status: 'active',
                schedulable: true,
                current_priority: 1,
                projected_priority: 10,
                priority_delta: 9,
                dynamic_score: 89.6,
                health_state: 'healthy',
                assigned_tier: 'T2',
                group_leader_score: 90.0,
                group_rank: 4,
                group_pool_size: 14,
                hysteresis_status: 'pending_change',
                score_breakdown: { reliability_enabled: true, reliability_available: true, reliability_score: 99, latency_enabled: true, probe_available: true, latency_combined_score: 96, cache_rate_enabled: true, cache_rate_available: true, cache_rate_score: 57.5 },
                reasons: ['t1_shortboard_cache_rate', 'v2_pool_rank_t2'],
              },
              {
                account_id: 136,
                name: 'pro-tail-outlier',
                platform: 'openai',
                status: 'active',
                schedulable: true,
                current_priority: 200,
                projected_priority: 600,
                priority_delta: 400,
                dynamic_score: 7.4,
                health_state: 'degraded',
                assigned_tier: 'T5',
                group_leader_score: 90.0,
                group_rank: 14,
                group_pool_size: 14,
                hysteresis_status: 'pending_change',
                score_breakdown: { reliability_enabled: true, reliability_available: true, reliability_score: 80, latency_enabled: true, probe_available: true, latency_combined_score: 10 },
                reasons: ['v2_pool_tail_t5'],
              },
              {
                account_id: 811,
                name: 'pro-zero-traffic-probe',
                platform: 'openai',
                status: 'active',
                schedulable: true,
                current_priority: 50,
                projected_priority: 10,
                priority_delta: -40,
                dynamic_score: 92.0,
                health_state: 'healthy',
                assigned_tier: 'T2',
                group_leader_score: 90.0,
                group_rank: 2,
                group_pool_size: 14,
                hysteresis_status: 'pending_change',
                score_breakdown: { latency_enabled: true, probe_available: true, latency_combined_score: 94 },
                reasons: ['t1_unverified_online', 'v2_pool_rank_t2'],
              },
            ],
          },
        });
      }
      if (url.includes('/scoring/preview-curve')) {
        return jsonResponse({ code: 0, data: { algorithm_version: 'v2', curve_points: [], distribution: [], impact_summary: { total_accounts: 3 } } });
      }
      return jsonResponse({ code: 0, data: {} });
    },
  });

  try {
    h.setAccountRows([{ id: 135, name: 'pro-allrounder' }]);
    h.boot();
    await wait(240);

    // Open Scheduling Panel and switch to Overview tab
    const toolbar = h.document.querySelector('[data-s2p-role="toolbar"]');
    assert.ok(toolbar, 'toolbar should mount');
    const schedBtn = h.document.createElement('button');
    schedBtn.setAttribute('data-s2p-action', 'sched-panel');
    toolbar.dispatchEvent({ type: 'click', target: schedBtn });
    await wait(160);

    const panel = h.document.querySelector('.s2p-aq-drawer-backdrop');
    assert.ok(panel, 'sched panel should open');
    const ovTabBtn = h.document.createElement('button');
    ovTabBtn.setAttribute('data-s2p-sched-tab', 'overview');
    panel.dispatchEvent({ type: 'click', target: ovTabBtn });
    await wait(160);

    assert.match(panel.innerHTML, /组内 #1\/14/, 'should render 组内 #1/14 rank chip for T1 leader');
    assert.match(panel.innerHTML, /组内 #4\/14/, 'should render 组内 #4/14 rank chip for short-board peer');
    assert.match(panel.innerHTML, /短板:缓存/, 'should render 短板:缓存 badge for cache-shortboard account');
    assert.match(panel.innerHTML, /待实战验证/, 'should render 待实战验证 badge for zero-traffic probe-only account in active group');
    assert.match(panel.innerHTML, /组内 #14\/14/, 'should render 组内 #14/14 rank chip for T5 tail outlier');
  } finally {
    h.teardown();
  }

  // Part B: Verify Settings tab default head_min_score=60
  const h2 = createHarness({
    pathname: '/admin/settings',
    hash: '#plugin-account-quality',
    fetchImpl: async (url) => {
      const u = String(url);
      if (u.includes('/config')) {
        return jsonResponse({
          code: 0,
          data: { default_window: '1h', auto_refresh_seconds: 30, scoring: { enabled: true, algorithm_version: 'v2', preset: 'balanced' } },
        });
      }
      if (u.includes('/scoring/preview-curve')) {
        return jsonResponse({ code: 0, data: { algorithm_version: 'v2', curve_points: [], distribution: [], impact_summary: { total_accounts: 1 } } });
      }
      if (u.includes('/admin-key')) {
        return jsonResponse({ code: 0, data: { configured: false } });
      }
      return jsonResponse({ code: 0, data: {} });
    },
  });
  const container2 = h2.document.createElement('div');
  container2.className = 'mx-auto max-w-6xl space-y-6';
  const form2 = h2.document.createElement('form');
  form2.className = 'space-y-6';
  const tabsShell2 = h2.document.createElement('div');
  tabsShell2.className = 'settings-tabs-shell';
  const tabsEl2 = h2.document.createElement('div');
  tabsEl2.className = 'settings-tabs';
  const nativeTab2 = h2.document.createElement('button');
  nativeTab2.className = 'settings-tab settings-tab-active';
  tabsEl2.appendChild(nativeTab2);
  tabsShell2.appendChild(tabsEl2);
  form2.appendChild(tabsShell2);
  container2.appendChild(form2);
  h2.document.body.appendChild(container2);

  try {
    h2.boot();
    await wait(240);

    const setPanel = h2.document.querySelector('#settings-panel-account-quality');
    assert.ok(setPanel, 'settings panel should render');
    assert.match(setPanel.innerHTML, /data-s2p-sp-field="scoring\.v2\.head_min_score" value="75"/, 'default head_min_score should be 75');
  } finally {
    h2.teardown();
  }
});

test('Scenario 17: Go<->JS SCORING_PRESETS parity against telemetry/config_store.go and plugin.json default_config parity against telemetry/types.go', async () => {
  const goConfigStoreSrc = fs.readFileSync(
    path.resolve(__dirname, '../../plugin-host/internal/telemetry/config_store.go'),
    'utf8',
  );
  const goTypesSrc = fs.readFileSync(
    path.resolve(__dirname, '../../plugin-host/internal/telemetry/types.go'),
    'utf8',
  );
  const pluginManifest = JSON.parse(
    fs.readFileSync(path.resolve(__dirname, '../account-quality/plugin.json'), 'utf8'),
  );

  function extractGoBlock(src, startMarker, endMarker) {
    const startIdx = src.indexOf(startMarker);
    assert.notEqual(startIdx, -1, `Go source must contain ${startMarker}`);
    const endIdx = src.indexOf(endMarker, startIdx + startMarker.length);
    assert.notEqual(endIdx, -1, `Go source must contain ${endMarker} after ${startMarker}`);
    return src.slice(startIdx, endIdx);
  }

  function parseGoNumber(block, pattern, label) {
    const m = block.match(pattern);
    assert.ok(m, `Expected Go field ${label}`);
    return Number(m[1]);
  }

  function parseGoString(block, pattern, label) {
    const m = block.match(pattern);
    assert.ok(m, `Expected Go string field ${label}`);
    return m[1];
  }

  function parseGoBool(block, pattern, label) {
    const m = block.match(pattern);
    assert.ok(m, `Expected Go bool field ${label}`);
    return m[1] === 'true';
  }

  function parseGoHeadTiers(block) {
    const m = block.match(/HeadTiers[\s\S]*?\{([\s\S]*?)\n\t\t\}/);
    assert.ok(m, 'Expected Go HeadTiers slice');
    const tiers = [];
    const re = /\{MinScore:\s*([0-9.]+),\s*Priority:\s*(\d+)\}/g;
    let item;
    while ((item = re.exec(m[1]))) {
      tiers.push({ min_score: Number(item[1]), priority: Number(item[2]) });
    }
    assert.ok(tiers.length > 0, 'Expected at least one Go HeadTier entry');
    return tiers;
  }

  // 1. Verify plugin.json default_config matches Go telemetry.DefaultConfig()
  const goDefCfgBlock = extractGoBlock(goTypesSrc, 'func DefaultConfig() AccountQualityConfig {', 'func (c AccountQualityConfig) EffectiveScoring()');
  const expectedPluginDefaults = {
    default_window: parseGoString(goDefCfgBlock, /DefaultWindow:\s*"([^"]+)"/, 'DefaultWindow'),
    auto_refresh_seconds: parseGoNumber(goDefCfgBlock, /AutoRefreshSeconds:\s*(\d+)/, 'AutoRefreshSeconds'),
    include_recovered_failovers: parseGoBool(goDefCfgBlock, /IncludeRecoveredFailovers:\s*(true|false)/, 'IncludeRecoveredFailovers'),
    auth_error_immediate_unhealthy: parseGoBool(goDefCfgBlock, /AuthErrorImmediateUnhealthy:\s*(true|false)/, 'AuthErrorImmediateUnhealthy'),
    min_sample_count: parseGoNumber(goDefCfgBlock, /MinSampleCount:\s*(\d+)/, 'MinSampleCount'),
    thresholds: {
      ttft_p95_good_ms: parseGoNumber(goDefCfgBlock, /TTFTP95GoodMs:\s*(\d+)/, 'TTFTP95GoodMs'),
      ttft_p95_warn_ms: parseGoNumber(goDefCfgBlock, /TTFTP95WarnMs:\s*(\d+)/, 'TTFTP95WarnMs'),
      error_rate_good_pct: parseGoNumber(goDefCfgBlock, /ErrorRateGoodPct:\s*([0-9.]+)/, 'ErrorRateGoodPct'),
      error_rate_warn_pct: parseGoNumber(goDefCfgBlock, /ErrorRateWarnPct:\s*([0-9.]+)/, 'ErrorRateWarnPct'),
    },
  };
  assert.deepEqual(pluginManifest.default_config, expectedPluginDefaults, 'plugin.json default_config must match Go DefaultConfig()');

  // 2. Parse Go DefaultScoringConfig() + DefaultScoringV2Cfg() + PresetScoringConfig()
  const goDefScoringBlock = extractGoBlock(goTypesSrc, 'func DefaultScoringConfig() ScoringConfig {', 'func (sc ScoringConfig) Clone()');
  const goDefV2Block = extractGoBlock(goTypesSrc, 'func DefaultScoringV2Cfg() ScoringV2Cfg {', 'func (v ScoringV2Cfg) EffectiveCanaryEnabled()');
  const goPresetFnBlock = extractGoBlock(goConfigStoreSrc, 'func PresetScoringConfig(preset string)', 'func isInvalidFloat(');
  const goAggBlock = extractGoBlock(goPresetFnBlock, 'case "aggressive":', 'case "conservative":');
  const goConBlock = extractGoBlock(goPresetFnBlock, 'case "conservative":', 'default:');

  const balancedGo = {
    preset: 'balanced',
    ema_alpha_down: parseGoNumber(goDefScoringBlock, /\bAlphaDown:\s*([0-9.]+)/, 'default AlphaDown'),
    ema_alpha_up: parseGoNumber(goDefScoringBlock, /\bAlphaUp:\s*([0-9.]+)/, 'default AlphaUp'),
    bayes_k: parseGoNumber(goDefScoringBlock, /\bBayesK:\s*([0-9.]+)/, 'default BayesK'),
    head_score_threshold: parseGoNumber(goDefScoringBlock, /\bHeadScoreThreshold:\s*([0-9.]+)/, 'default HeadScoreThreshold'),
    head_priority_ceil: parseGoNumber(goDefScoringBlock, /\bHeadPriorityCeil:\s*(\d+)/, 'default HeadPriorityCeil'),
    tail_steepness: parseGoNumber(goDefScoringBlock, /\bTailSteepness:\s*([0-9.]+)/, 'default TailSteepness'),
    head_tiers: parseGoHeadTiers(goDefScoringBlock),
    min_priority_delta: parseGoNumber(goDefScoringBlock, /\bMinPriorityDelta:\s*(\d+)/, 'default MinPriorityDelta'),
    cooldown_seconds: parseGoNumber(goDefScoringBlock, /\bCooldownSeconds:\s*(\d+)/, 'default CooldownSeconds'),
    max_step_up: parseGoNumber(goDefScoringBlock, /\bMaxStepUp:\s*(\d+)/, 'default MaxStepUp'),
    demoted_priority_threshold: parseGoNumber(goDefScoringBlock, /\bDemotedPriorityThreshold:\s*(\d+)/, 'default DemotedPriorityThreshold'),
    probe_priority: parseGoNumber(goDefScoringBlock, /\bProbePriority:\s*(\d+)/, 'default ProbePriority'),
    v2_head_gap_points: parseGoNumber(goDefV2Block, /\bHeadGapPoints:\s*([0-9.]+)/, 'default V2.HeadGapPoints'),
    v2_head_min_score: parseGoNumber(goDefV2Block, /\bHeadMinScore:\s*([0-9.]+)/, 'default V2.HeadMinScore'),
    v2_min_proven_samples: parseGoNumber(goDefV2Block, /\bMinProvenSamples:\s*([0-9.]+)/, 'default V2.MinProvenSamples'),
    v2_tier_hysteresis_margin: parseGoNumber(goDefV2Block, /\bTierHysteresisMargin:\s*([0-9.]+)/, 'default V2.TierHysteresisMargin'),
    v2_demote_confirm_ticks: parseGoNumber(goDefV2Block, /\bDemoteConfirmTicks:\s*(\d+)/, 'default V2.DemoteConfirmTicks'),
    v2_promote_confirm_ticks: parseGoNumber(goDefV2Block, /\bPromoteConfirmTicks:\s*(\d+)/, 'default V2.PromoteConfirmTicks'),
    v2_min_hold_seconds: parseGoNumber(goDefV2Block, /\bMinHoldSeconds:\s*(\d+)/, 'default V2.MinHoldSeconds'),
  };

  function parsePresetOverlay(block, presetName) {
    return {
      preset: presetName,
      ema_alpha_down: parseGoNumber(block, /sc\.EMA\.AlphaDown\s*=\s*([0-9.]+)/, `${presetName} AlphaDown`),
      ema_alpha_up: parseGoNumber(block, /sc\.EMA\.AlphaUp\s*=\s*([0-9.]+)/, `${presetName} AlphaUp`),
      bayes_k: parseGoNumber(block, /sc\.Reliability\.BayesK\s*=\s*([0-9.]+)/, `${presetName} BayesK`),
      head_score_threshold: parseGoNumber(block, /sc\.Curve\.HeadScoreThreshold\s*=\s*([0-9.]+)/, `${presetName} HeadScoreThreshold`),
      head_priority_ceil: parseGoNumber(block, /sc\.Curve\.HeadPriorityCeil\s*=\s*(\d+)/, `${presetName} HeadPriorityCeil`),
      tail_steepness: parseGoNumber(block, /sc\.Curve\.TailSteepness\s*=\s*([0-9.]+)/, `${presetName} TailSteepness`),
      head_tiers: parseGoHeadTiers(block),
      min_priority_delta: parseGoNumber(block, /sc\.Hysteresis\.MinPriorityDelta\s*=\s*(\d+)/, `${presetName} MinPriorityDelta`),
      cooldown_seconds: parseGoNumber(block, /sc\.Hysteresis\.CooldownSeconds\s*=\s*(\d+)/, `${presetName} CooldownSeconds`),
      max_step_up: parseGoNumber(block, /sc\.Hysteresis\.MaxStepUp\s*=\s*(\d+)/, `${presetName} MaxStepUp`),
      // AntiStarvation is inherited from DefaultScoringConfig() in Go unless overridden
      demoted_priority_threshold: block.includes('DemotedPriorityThreshold')
        ? parseGoNumber(block, /DemotedPriorityThreshold\s*=\s*(\d+)/, `${presetName} DemotedPriorityThreshold`)
        : balancedGo.demoted_priority_threshold,
      probe_priority: block.includes('ProbePriority')
        ? parseGoNumber(block, /ProbePriority\s*=\s*(\d+)/, `${presetName} ProbePriority`)
        : balancedGo.probe_priority,
      v2_head_gap_points: parseGoNumber(block, /sc\.V2\.HeadGapPoints\s*=\s*([0-9.]+)/, `${presetName} V2.HeadGapPoints`),
      v2_head_min_score: parseGoNumber(block, /sc\.V2\.HeadMinScore\s*=\s*([0-9.]+)/, `${presetName} V2.HeadMinScore`),
      v2_min_proven_samples: balancedGo.v2_min_proven_samples,
      v2_tier_hysteresis_margin: parseGoNumber(block, /sc\.V2\.TierHysteresisMargin\s*=\s*([0-9.]+)/, `${presetName} V2.TierHysteresisMargin`),
      v2_demote_confirm_ticks: parseGoNumber(block, /sc\.V2\.DemoteConfirmTicks\s*=\s*(\d+)/, `${presetName} V2.DemoteConfirmTicks`),
      v2_promote_confirm_ticks: parseGoNumber(block, /sc\.V2\.PromoteConfirmTicks\s*=\s*(\d+)/, `${presetName} V2.PromoteConfirmTicks`),
      v2_min_hold_seconds: parseGoNumber(block, /sc\.V2\.MinHoldSeconds\s*=\s*(\d+)/, `${presetName} V2.MinHoldSeconds`),
    };
  }

  const expectedByPreset = {
    balanced: balancedGo,
    aggressive: parsePresetOverlay(goAggBlock, 'aggressive'),
    conservative: parsePresetOverlay(goConBlock, 'conservative'),
  };

  // 3. Apply each preset in real Settings UI and compare PUT /config scoring payload against Go
  const savedPayloads = [];
  const h = createHarness({
    pathname: '/admin/settings',
    hash: '#plugin-account-quality',
    fetchImpl: async (url, init) => {
      const u = String(url);
      if (u.includes('/config') && init && init.method === 'PUT') {
        const body = JSON.parse(init.body);
        savedPayloads.push(body);
        return jsonResponse({ code: 0, data: body });
      }
      if (u.includes('/config')) {
        return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 30 } });
      }
      if (u.includes('/scoring/preview-curve')) {
        return jsonResponse({ code: 0, data: { algorithm_version: 'v2', curve_points: [], distribution: [], impact_summary: { total_accounts: 1 } } });
      }
      if (u.includes('/admin-key')) {
        return jsonResponse({ code: 0, data: { configured: false } });
      }
      return jsonResponse({ code: 0, data: {} });
    },
  });

  const container = h.document.createElement('div');
  const form = h.document.createElement('form');
  const tabsShell = h.document.createElement('div');
  tabsShell.className = 'settings-tabs-shell';
  const tabsEl = h.document.createElement('div');
  tabsEl.className = 'settings-tabs';
  const nativeTab = h.document.createElement('button');
  nativeTab.className = 'settings-tab settings-tab-active';
  tabsEl.appendChild(nativeTab);
  tabsShell.appendChild(tabsEl);
  form.appendChild(tabsShell);
  container.appendChild(form);
  h.document.body.appendChild(container);

  try {
    h.boot();
    await wait(240);
    const panel = h.document.querySelector('#settings-panel-account-quality');
    assert.ok(panel, 'settings panel should render');

    for (const presetName of ['aggressive', 'conservative', 'balanced']) {
      const presetBtn = h.document.createElement('button');
      presetBtn.setAttribute('data-s2p-sp-preset', presetName);
      panel.dispatchEvent({ type: 'click', target: presetBtn });
      await wait(40);

      const saveBtn = h.document.createElement('button');
      saveBtn.setAttribute('data-s2p-sp-save', '1');
      panel.dispatchEvent({ type: 'click', target: saveBtn });
      await wait(80);

      const saved = savedPayloads[savedPayloads.length - 1];
      assert.ok(saved && saved.scoring, `PUT /config must include scoring for preset ${presetName}`);
      const sc = saved.scoring;
      const exp = expectedByPreset[presetName];

      assert.equal(sc.preset, exp.preset, `${presetName}: preset`);
      assert.equal(sc.ema.alpha_down, exp.ema_alpha_down, `${presetName}: ema.alpha_down`);
      assert.equal(sc.ema.alpha_up, exp.ema_alpha_up, `${presetName}: ema.alpha_up`);
      assert.equal(sc.reliability.bayes_k, exp.bayes_k, `${presetName}: reliability.bayes_k`);
      assert.equal(sc.curve.head_score_threshold, exp.head_score_threshold, `${presetName}: curve.head_score_threshold`);
      assert.equal(sc.curve.head_priority_ceil, exp.head_priority_ceil, `${presetName}: curve.head_priority_ceil`);
      assert.equal(sc.curve.tail_steepness, exp.tail_steepness, `${presetName}: curve.tail_steepness`);
      assert.deepEqual(sc.curve.head_tiers, exp.head_tiers, `${presetName}: curve.head_tiers`);
      assert.equal(sc.hysteresis.min_priority_delta, exp.min_priority_delta, `${presetName}: hysteresis.min_priority_delta`);
      assert.equal(sc.hysteresis.cooldown_seconds, exp.cooldown_seconds, `${presetName}: hysteresis.cooldown_seconds`);
      assert.equal(sc.hysteresis.max_step_up, exp.max_step_up, `${presetName}: hysteresis.max_step_up`);
      assert.equal(sc.anti_starvation.demoted_priority_threshold, exp.demoted_priority_threshold, `${presetName}: anti_starvation.demoted_priority_threshold`);
      assert.equal(sc.anti_starvation.probe_priority, exp.probe_priority, `${presetName}: anti_starvation.probe_priority`);
      assert.equal(sc.v2.head_gap_points, exp.v2_head_gap_points, `${presetName}: v2.head_gap_points`);
      assert.equal(sc.v2.head_min_score, exp.v2_head_min_score, `${presetName}: v2.head_min_score`);
      assert.equal(sc.v2.min_proven_samples, exp.v2_min_proven_samples, `${presetName}: v2.min_proven_samples`);
      assert.equal(sc.v2.tier_hysteresis_margin, exp.v2_tier_hysteresis_margin, `${presetName}: v2.tier_hysteresis_margin`);
      assert.equal(sc.v2.demote_confirm_ticks, exp.v2_demote_confirm_ticks, `${presetName}: v2.demote_confirm_ticks`);
      assert.equal(sc.v2.promote_confirm_ticks, exp.v2_promote_confirm_ticks, `${presetName}: v2.promote_confirm_ticks`);
      assert.equal(sc.v2.min_hold_seconds, exp.v2_min_hold_seconds, `${presetName}: v2.min_hold_seconds`);
    }
  } finally {
    h.teardown();
  }
});

test('Scenario 18: unmount() clears state.accountNames, cancels pending navigateToRoute timer & pendingAutoOpenSettingsTab, and settings.observer filters own-node mutations', async () => {
  let replaceStateCalls = 0;
  const h = createHarness({
    pathname: '/admin/accounts',
    fetchImpl: async (url) => {
      if (url.endsWith('/config')) {
        return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0 } });
      }
      if (url.endsWith('/metrics/batch')) {
        return jsonResponse({
          code: 0,
          data: {
            window: '1h',
            generated_at: '2026-12-10T06:00:00Z',
            data_completeness: { ops_monitoring_enabled: true },
            items: {
              '42': {
                account_id: 42,
                health_grade: 'degraded',
                health_score: 62,
                total_requests: 20,
                success_count: 18,
                error_count: 2,
                error_rate_pct: 10.0,
                success_rate_pct: 90.0,
                ttft_sample_count: 18,
                ttft_p50_ms: 1200,
                ttft_p95_ms: 9500,
                health_reasons: [],
              },
            },
          },
        });
      }
      if (url.includes('/admin-key')) {
        return jsonResponse({ code: 0, data: { configured: false } });
      }
      return jsonResponse({ code: 0, data: {} });
    },
  });

  // Spy on history.replaceState before loader wraps it
  const origReplaceState = h.window.history.replaceState;
  h.window.history.replaceState = function (...args) {
    replaceStateCalls += 1;
    return origReplaceState.apply(this, args);
  };

  // Add a native sidebar link to /admin/settings
  const navLink = h.document.createElement('a');
  navLink.setAttribute('href', '/admin/settings');
  let navClicked = false;
  navLink.click = () => {
    navClicked = true;
    h.window.location.pathname = '/admin/settings';
  };
  h.document.body.appendChild(navLink);

  try {
    // Part A: Populate accountNames with a known name, then trigger navigateToRoute + immediate unmount
    h.setAccountRows([{ id: 42, name: 'Sensitive-Account-Before-Unmount' }]);
    h.boot();
    await wait(240);

    const toolbar = h.document.querySelector('[data-s2p-role="toolbar"]');
    assert.ok(toolbar, 'toolbar should be mounted');

    // Trigger navigateToRoute('/admin/settings', '#plugin-account-quality') via toolbar action
    const dimSettingsBtn = h.document.createElement('button');
    dimSettingsBtn.setAttribute('data-s2p-action', 'open-dim-settings');
    toolbar.dispatchEvent({ type: 'click', target: dimSettingsBtn });
    assert.equal(navClicked, true, 'navigateToRoute should click native sidebar link');

    // Immediately navigate to an unrelated route -> triggers unmount() before 120ms timer fires
    h.window.location.pathname = '/admin/dashboard';
    h.window.history.pushState({}, '', '/admin/dashboard');
    await wait(200);

    assert.equal(replaceStateCalls, 0, 'cancelled navigateToRoute timer must never call history.replaceState after unmount');

    // Navigate to /admin/settings WITHOUT hash -> pendingAutoOpenSettingsTab must have been cleared by unmount
    const settingsContainer = h.document.createElement('div');
    const settingsForm = h.document.createElement('form');
    const tabsShell = h.document.createElement('div');
    tabsShell.className = 'settings-tabs-shell';
    const tabsEl = h.document.createElement('div');
    tabsEl.className = 'settings-tabs';
    const nativeTab = h.document.createElement('button');
    nativeTab.className = 'settings-tab settings-tab-active';
    tabsEl.appendChild(nativeTab);
    tabsShell.appendChild(tabsEl);
    settingsForm.appendChild(tabsShell);
    settingsContainer.appendChild(settingsForm);
    h.document.body.appendChild(settingsContainer);

    h.window.location.hash = '';
    h.window.location.pathname = '/admin/settings';
    h.window.history.pushState({}, '', '/admin/settings');
    await wait(120);

    const settingsPanel = h.document.querySelector('#settings-panel-account-quality');
    assert.ok(settingsPanel, 'settings panel should mount on /admin/settings');
    assert.equal(settingsPanel.hidden, true, 'pendingAutoOpenSettingsTab must be cleared on unmount so tab stays inactive without hash');

    // Part B: Verify settings.observer ignores own-node childList additions/removals on document.body
    const rafBeforeOwnMutation = h.getRafCount();
    const ownNode = h.document.createElement('div');
    ownNode.setAttribute('data-s2p-plugin', 'account-quality');
    h.document.body.appendChild(ownNode);
    ownNode.remove();
    await wait(60);
    assert.equal(h.getRafCount(), rafBeforeOwnMutation, 'settings.observer must ignore own-node childList mutations');

    // Part C: Return to /admin/accounts with a nameless row #42 -> state.accountNames must have been cleared
    for (const ch of h.tbody.children.slice()) ch.remove();
    const namelessTr = h.document.createElement('tr');
    namelessTr.setAttribute('data-row-id', '42');
    const tdId = h.document.createElement('td');
    tdId.textContent = '#42';
    const tdAct = h.document.createElement('td');
    tdAct.textContent = '编辑';
    namelessTr.appendChild(tdId);
    namelessTr.appendChild(tdAct);
    h.tbody.appendChild(namelessTr);

    h.window.location.pathname = '/admin/accounts';
    h.window.history.pushState({}, '', '/admin/accounts');
    await wait(240);

    const toolbar2 = h.document.querySelector('[data-s2p-role="toolbar"]');
    assert.ok(toolbar2, 'toolbar should remount on /admin/accounts');
    const rankBtn = h.document.createElement('button');
    rankBtn.setAttribute('data-s2p-action', 'ranking');
    toolbar2.dispatchEvent({ type: 'click', target: rankBtn });
    await wait(40);

    const popover = h.document.querySelector('.s2p-aq-popover');
    assert.ok(popover, 'ranking popover should open');
    assert.match(popover.innerHTML, /账号 #42/, 'nameless row after remount should fall back to 账号 #42');
    assert.doesNotMatch(popover.innerHTML, /Sensitive-Account-Before-Unmount/, 'unmount() must clear stale state.accountNames entries');
  } finally {
    h.teardown();
  }
});

test('Scenario 19: 404 auto-unmount removes plugin DOM + proxy CSS + restores virtual-scroll colspan, while normal SPA route unmount preserves proxy CSS', async () => {
  let return404 = false;
  let batchFetchCount = 0;

  const h = createHarness({
    pathname: '/admin/accounts',
    fetchImpl: async (url) => {
      if (url.endsWith('/config')) {
        if (return404) return jsonResponse({ code: 404, message: 'plugin disabled' }, 404);
        return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0 } });
      }
      if (url.endsWith('/metrics/batch')) {
        batchFetchCount += 1;
        if (return404) return jsonResponse({ code: 404, message: 'plugin disabled' }, 404);
        return jsonResponse({
          code: 0,
          data: {
            window: '1h',
            generated_at: '2026-12-10T06:00:00Z',
            data_completeness: { ops_monitoring_enabled: true },
            items: {
              '101': {
                account_id: 101,
                health_grade: 'healthy',
                health_score: 96,
                total_requests: 30,
                success_count: 30,
                error_count: 0,
                error_rate_pct: 0,
                success_rate_pct: 100,
                ttft_sample_count: 30,
                ttft_p50_ms: 600,
                ttft_p95_ms: 1100,
                health_reasons: [],
              },
            },
          },
        });
      }
      return jsonResponse({ code: 0, data: {} });
    },
  });

  // Simulate proxy-injected stylesheet in <head>
  const proxyCss = h.document.createElement('link');
  proxyCss.setAttribute('rel', 'stylesheet');
  proxyCss.setAttribute('href', '/plugins/account-quality/assets/loader.css?v=1.2.0');
  proxyCss.setAttribute('data-s2p-plugin-css', 'account-quality');
  h.document.head.appendChild(proxyCss);

  // Add account row + virtual-scroll spacer row (native colspan=2)
  h.setAccountRows([{ id: 101, name: 'acc-101' }]);
  const spacerTr = h.document.createElement('tr');
  spacerTr.setAttribute('aria-hidden', 'true');
  const spacerTd = h.document.createElement('td');
  spacerTd.setAttribute('colspan', '2');
  spacerTr.appendChild(spacerTd);
  h.tbody.appendChild(spacerTr);

  try {
    h.boot();
    await wait(240);

    assert.ok(h.document.querySelectorAll('[data-s2p-plugin="account-quality"]').length > 0, 'plugin DOM should mount');
    assert.equal(spacerTd.getAttribute('colspan'), '7', 'virtual-scroll spacer colspan should expand by 5 injected columns');
    assert.equal(spacerTd.getAttribute('data-s2p-orig-colspan'), '2', 'original colspan should be recorded');
    assert.equal(h.document.querySelectorAll('link[data-s2p-plugin-css="account-quality"]').length, 1, 'proxy CSS link should be kept without duplication');

    // 1. Normal SPA route transition away from plugin route must clean DOM & colspan, but PRESERVE proxy CSS (avoids FOUC)
    h.window.location.pathname = '/admin/dashboard';
    h.window.history.pushState({}, '', '/admin/dashboard');
    await wait(80);

    assert.equal(h.document.querySelectorAll('[data-s2p-plugin="account-quality"]').length, 0, 'SPA unmount must remove plugin DOM');
    assert.equal(spacerTd.getAttribute('colspan'), '2', 'SPA unmount must restore virtual-scroll colspan');
    assert.equal(spacerTd.getAttribute('data-s2p-orig-colspan'), null, 'SPA unmount must remove data-s2p-orig-colspan');
    assert.equal(h.document.querySelectorAll('link[data-s2p-plugin-css="account-quality"]').length, 1, 'SPA unmount must preserve proxy-injected CSS link to avoid FOUC');

    // 2. Return to /admin/accounts and trigger backend 404 (plugin disabled) -> permanent teardown removes EVERYTHING including proxy CSS
    return404 = true;
    h.window.location.pathname = '/admin/accounts';
    h.window.history.pushState({}, '', '/admin/accounts');
    await wait(240);

    assert.equal(h.document.querySelectorAll('[data-s2p-plugin="account-quality"]').length, 0, '404 auto-unmount must remove all plugin DOM nodes');
    assert.equal(h.document.querySelectorAll('link[data-s2p-plugin-css="account-quality"]').length, 0, '404 auto-unmount must remove proxy-injected CSS link');
    assert.equal(spacerTd.getAttribute('colspan'), '2', '404 auto-unmount must restore virtual-scroll colspan');

    // 3. Subsequent host DOM mutations must not trigger new fetches or injections
    const fetchesAfter404 = batchFetchCount;
    h.setAccountRows([{ id: 202, name: 'acc-202' }]);
    await wait(200);
    assert.equal(batchFetchCount, fetchesAfter404, 'observer and runtime must stay disconnected after 404 teardown');
    assert.equal(h.document.querySelectorAll('[data-s2p-plugin="account-quality"]').length, 0, 'no plugin DOM should be injected after 404 teardown');
  } finally {
    h.teardown();
  }
});

test('Scenario 20: Prod data fixes — window vs 6h penalty isolation, Drawer scoring cache window, page-scoped pills, deleted account badge, overview pass rate, and opsEnabled=false filtered stats', async () => {
  const h = createHarness({
    fetchImpl: async (url) => {
      const u = String(url);
      if (u.includes('/config')) {
        return jsonResponse({
          code: 0,
          data: {
            default_window: '7d',
            auto_refresh_seconds: 0,
            include_recovered_failovers: true,
            auth_error_immediate_unhealthy: true,
            min_sample_count: 8,
            thresholds: { ttft_p95_good_ms: 8000, ttft_p95_warn_ms: 20000, error_rate_good_pct: 5, error_rate_warn_pct: 15 },
            scoring: {
              enabled: true,
              algorithm_version: 'v2',
              preset: 'balanced',
              tps: { enabled: true, good_tps: 30, warn_tps: 25, max_penalty: 25, min_samples: 3 },
              ttft_penalty: { enabled: true, warn_ms: 10000, max_penalty: 35, min_samples: 3 }
            }
          }
        });
      }
      if (u.includes('/metrics/batch')) {
        return jsonResponse({
          code: 0,
          data: {
            window: '7d',
            data_completeness: { ops_monitoring_enabled: true, warning: '' },
            items: {
              // Healthy in 7d (tps_penalty=0, ttft_penalty=0), but penalized in 6h score_breakdown!
              '136': {
                account_id: 136,
                health_grade: 'healthy',
                health_score: 90,
                health_reasons: [],
                total_requests: 500,
                success_count: 500,
                error_count: 0,
                error_rate_pct: 0,
                success_rate_pct: 100,
                ttft_sample_count: 500,
                ttft_avg_ms: 4200,
                ttft_p50_ms: 3100,
                ttft_p95_ms: 7500,
                output_tokens: 150000,
                tps_sample_count: 450,
                tps_avg: 31.2,
                tps_p50: 30.5,
                tps_effective: 30.7,
                tps_source: 'decode',
                tps_penalty: 0,
                ttft_penalty: 0,
                cache_hit_rate_pct: 70.89,
                cache_eligible_hit_rate_pct: 72.10,
                input_tokens: 200000,
                cache_read_tokens: 708900,
                cache_creation_tokens: 91100,
                cache_total_input_tokens: 1000000,
                dynamic_score: 65.5,
                current_priority: 10,
                projected_priority: 200,
                priority_delta: 190,
                score_breakdown: {
                  reliability: 100,
                  ttft: 72,
                  latency: 85,
                  stability: 80,
                  cache_rate: 40,
                  scoring_cache_hit_rate_pct: 37.78,
                  raw_score: 65.5,
                  ema_score: 65.5,
                  confidence: 0.9,
                  penalty: 0,
                  tps_value: 17.1,
                  tps_penalty: 9.4,
                  ttft_penalty: 18.2,
                  ttft_penalty_avg_ms: 12500
                }
              }
            }
          }
        });
      }
      if (u.includes('/accounts/136/detail')) {
        return jsonResponse({
          code: 0,
          data: {
            window: '7d',
            generated_at: '2026-12-25T06:30:00Z',
            data_completeness: { ops_monitoring_enabled: true, warning: '' },
            account_meta: { id: 136, name: 'pro-cicadas', platform: 'openai', type: 'oauth', status: 'active', schedulable: true },
            summary: {
              account_id: 136,
              health_grade: 'healthy',
              health_score: 90,
              health_reasons: [],
              total_requests: 500,
              success_count: 500,
              error_count: 0,
              error_rate_pct: 0,
              success_rate_pct: 100,
              ttft_sample_count: 500,
              ttft_avg_ms: 4200,
              ttft_p50_ms: 3100,
              ttft_p95_ms: 7500,
              output_tokens: 150000,
              tps_sample_count: 450,
              tps_avg: 31.2,
              tps_p50: 30.5,
              tps_effective: 30.7,
              tps_source: 'decode',
              tps_penalty: 0,
              ttft_penalty: 0,
              cache_hit_rate_pct: 70.89,
              cache_eligible_hit_rate_pct: 72.10,
              input_tokens: 200000,
              cache_read_tokens: 708900,
              cache_creation_tokens: 91100,
              cache_total_input_tokens: 1000000,
              dynamic_score: 65.5,
              current_priority: 10,
              projected_priority: 200,
              priority_delta: 190,
              score_breakdown: {
                reliability: 100,
                ttft: 72,
                latency: 85,
                stability: 80,
                cache_rate: 40,
                scoring_cache_hit_rate_pct: 37.78,
                raw_score: 65.5,
                ema_score: 65.5,
                confidence: 0.9,
                penalty: 0,
                tps_value: 17.1,
                tps_penalty: 9.4,
                ttft_penalty: 18.2,
                ttft_penalty_avg_ms: 12500
              }
            },
            timeseries: [],
            error_breakdown: [],
            model_breakdown: [],
            recent_errors: []
          }
        });
      }
      if (u.includes('/period')) {
        return jsonResponse({
          code: 0,
          data: {
            preset: '7d',
            start_date: '2026-12-19',
            end_date: '2026-12-25',
            days_count: 7,
            timezone: 'Asia/Shanghai',
            data_completeness: { ops_monitoring_enabled: false, warning: 'ops off' },
            pool_summary: {
              total_accounts: 2,
              active_accounts_with_usage: 2,
              total_requests: 732,
              total_success: 732,
              total_errors: 0,
              overall_success_rate_pct: 100.0,
              overall_cache_hit_rate_pct: 84.83,
              total_cache_read_tokens: 1600000,
              total_cache_input_tokens: 1886125,
              avg_period_score: 88.0,
              tier_counts: { strong_topup: 1, excluded_disabled: 1 }
            },
            daily_trend: [],
            accounts: [
              {
                account_id: 136,
                name: 'pro-cicadas',
                platform: 'openai',
                status: 'active',
                period_score: 88.0,
                period_grade: 'A',
                rank_overall: 1,
                recharge_recommendation: { tier: 'strong_topup', label: '强烈推荐加仓' },
                totals: {
                  total_requests: 500,
                  success_count: 500,
                  error_count: 0,
                  cache_hit_rate_pct: 78.0,
                  cache_eligible_hit_rate_pct: 81.5,
                  cache_read_tokens: 780000,
                  cache_total_input_tokens: 1000000,
                  cache_eligible_input_tokens: 957055
                },
                cross_day_stability: { total_days: 7, active_days: 7, healthy_day_ratio: 1.0 },
                daily_series: [],
                anomaly_attribution: { summary: '运行稳定' }
              },
              {
                account_id: 159,
                name: 'pro-spectrarouter',
                platform: 'openai',
                status: 'deleted',
                is_deleted: true,
                period_score: null,
                period_grade: 'NA',
                rank_overall: null,
                recharge_recommendation: { tier: 'excluded_disabled', label: '已删除不参评' },
                totals: { total_requests: 232, success_count: 232, error_count: 0 },
                cross_day_stability: { total_days: 7, active_days: 3, healthy_day_ratio: 0 },
                daily_series: [],
                anomaly_attribution: { summary: '已软删除' }
              }
            ]
          }
        });
      }
      if (u.includes('/scoring/overview')) {
        return jsonResponse({
          code: 0,
          data: {
            algorithm_version: 'v2',
            mode: 'dry_run',
            summary: { total_accounts: 1, scored_accounts: 1, avg_dynamic_score: 82.0 },
            accounts: [
              {
                account_id: 120,
                name: 'pro-niko',
                platform: 'openai',
                status: 'active',
                current_priority: 10,
                projected_priority: 10,
                priority_delta: 0,
                dynamic_score: 82.0,
                latency_ms_latest: 1800,
                latency_source: 'scheduled_test',
                scheduled_test_pass_rate_pct: 75.0,
                scheduled_test_balance_fail_count: 18,
                cache_hit_rate_pct: 76.33,
                scoring_cache_hit_rate_pct: 78.37,
                cache_read_tokens: 763300,
                cache_total_input_tokens: 1000000,
                score_breakdown: { reliability_enabled: true, reliability_available: true, reliability_score: 95, cache_rate_enabled: true, cache_rate_available: true, cache_rate_score: 80 }
              }
            ]
          }
        });
      }
      if (u.includes('/daily/dates')) {
        return jsonResponse({ code: 0, data: { items: [] } });
      }
      if (u.includes('/api/v1/plugins')) {
        return jsonResponse({ code: 0, data: { items: [{ id: 'account-quality', version: '1.3.0', enabled: true }] } });
      }
      return jsonResponse({ code: 0, data: {} });
    }
  });

  try {
    h.setAccountRows([{ id: 136, name: 'pro-cicadas' }]);
    h.boot();
    await wait(160);

    // 1. P1-5: Healthy 7d row TPS cell MUST NOT show 6h score_breakdown.tps_penalty (-9.4分)!
    const tdTps = h.tbody.children[0].querySelector('td[data-s2p-col="tps"]');
    assert.match(tdTps.innerHTML, /30\.7 t\/s/);
    assert.equal(tdTps.innerHTML.includes('s2p-aq-tps-pen-tag'), false, 'window TPS column must NOT display 6h score_breakdown penalty');

    // 2. P2-8: Toolbar pills must explicitly show 本页 TPS and 本页缓存 with methodology tooltip
    const toolbar = h.document.querySelector('[data-s2p-role="toolbar"]');
    assert.match(toolbar.innerHTML, /本页 TPS 30\.7/);
    assert.match(toolbar.innerHTML, /本页缓存 70\.9%/);
    assert.match(toolbar.innerHTML, /分母含写缓存/);
    assert.match(toolbar.innerHTML, /自动回退 E2E/);

    // 3. P2-8 & P1-5: Open Detail Drawer -> window TPS card has NO -9.4分, while Dynamic Scoring card
    //    displays 6h scoring_cache_hit_rate_pct (37.8%) labeled 评分窗(15m/1h/6h)缓存 + 6h penalties!
    h.document.dispatchClick(tdTps);
    await wait(120);
    const drawer = h.document.querySelector('.s2p-aq-drawer-backdrop');
    assert.ok(drawer, 'detail drawer should open');
    assert.match(drawer.innerHTML, /评分窗\(15m\/1h\/6h\)缓存.*37\.8%/, 'dynamic breakdown card must show 6h scoring_cache_hit_rate_pct instead of 7d 70.9%');
    assert.match(drawer.innerHTML, /解码 TPS（推理\/伪流式自动回退端到端 E2E）/);
    assert.match(drawer.innerHTML, /分母含写缓存/);
    assert.match(drawer.innerHTML, /低TPS罚分 -9\.4/);
    assert.match(drawer.innerHTML, /高TTFT罚分 -18\.2/);

    // Close detail drawer and open Scheduling / Period panel
    const closeBtn = drawer.querySelector('[data-s2p-drawer-close="1"]');
    drawer.dispatchEvent({ type: 'click', target: closeBtn });
    await wait(40);

    const schedBtn = h.document.createElement('button');
    schedBtn.setAttribute('data-s2p-action', 'sched-panel');
    toolbar.dispatchEvent({ type: 'click', target: schedBtn });
    await wait(140);

    const schedDrawer = h.document.querySelector('.s2p-aq-drawer-backdrop');
    assert.ok(schedDrawer, 'scheduling drawer should open');
    // Switch from default single-day preset to 7d period preset to verify /period rendering
    const p7dBtn = h.document.createElement('button');
    p7dBtn.setAttribute('data-s2p-period-preset', '7d');
    schedDrawer.dispatchEvent({ type: 'click', target: p7dBtn });
    await wait(120);
    // P1-3 & P2-8: Period tab shows eligible cache rate (可缓存 81.5%), deleted badge, AND soft-deleted account renders non-clickable <span> (no data-s2p-sched-open-detail button!)
    assert.match(schedDrawer.innerHTML, /可缓存 81\.5%/);
    assert.match(schedDrawer.innerHTML, /已删除/);
    assert.match(schedDrawer.innerHTML, /已删除不参评/);
    assert.match(schedDrawer.innerHTML, /s2p-aq-acc-name-deleted[^>]*>pro-spectrarouter<\/span>/);
    assert.equal(schedDrawer.innerHTML.includes('data-s2p-sched-open-detail="159"'), false, 'soft-deleted account must NOT render clickable detail button that triggers 404');

    // P2-8: Filter while opsEnabled=false -> computeFilteredEvalStats returns 100.0% success rate (not —) while keeping Ops 监控未开
    const dailySearch = schedDrawer.querySelector('[data-s2p-sched-search="daily"]');
    dailySearch.value = 'pro-cicadas';
    schedDrawer.dispatchEvent({ type: 'input', target: dailySearch });
    const dailyRes = schedDrawer.querySelector('[data-s2p-sched-results="daily"]');
    assert.match(dailyRes.innerHTML, /100\.00%/);
    assert.match(dailyRes.innerHTML, /Ops 监控未开（错误率暂缺）/);

    // P1-6 & P1-7 & Minor #4: Switch to Overview tab -> verify 6h cache + 15m/1h/6h scoring cache tooltip & truthful scheduled test pass rate + refined balance-fail exemption copy
    const ovTab = h.document.createElement('button');
    ovTab.setAttribute('data-s2p-sched-tab', 'overview');
    schedDrawer.dispatchEvent({ type: 'click', target: ovTab });
    await wait(120);
    const ovRes = schedDrawer.querySelector('[data-s2p-sched-results="overview"]');
    assert.match(ovRes.innerHTML, /6h全量缓存率 76\.3%/);
    assert.match(ovRes.innerHTML, /评分窗\(15m\/1h\/6h\)可缓存率 78\.4%/);
    assert.match(ovRes.innerHTML, /通过率 75\.0% · 余额错18/);
    assert.match(ovRes.innerHTML, /已豁免故障死号误判 \/ 日评已豁免/);
  } finally {
    h.teardown();
  }
});

test('Scenario 21: describeReason isolates window health_reasons (high_ttft_avg, low_tps) from 6h score_breakdown penalties', async () => {
  const h = createHarness({
    fetchImpl: async (url) => {
      const u = String(url);
      if (u.includes('/config')) {
        return jsonResponse({
          code: 0,
          data: {
            default_window: '7d',
            auto_refresh_seconds: 0,
            include_recovered_failovers: true,
            auth_error_immediate_unhealthy: true,
            min_sample_count: 8,
            thresholds: { ttft_p95_good_ms: 8000, ttft_p95_warn_ms: 20000, error_rate_good_pct: 5, error_rate_warn_pct: 15 },
            scoring: { enabled: true, algorithm_version: 'v2', preset: 'balanced', tps: { enabled: true, good_tps: 30, warn_tps: 25, max_penalty: 25, min_samples: 3 }, ttft_penalty: { enabled: true, warn_ms: 10000, max_penalty: 35, min_samples: 3 } }
          }
        });
      }
      if (u.includes('/metrics/batch')) {
        return jsonResponse({
          code: 0,
          data: {
            window: '7d',
            data_completeness: { ops_monitoring_enabled: true, warning: '' },
            items: {
              '201': {
                account_id: 201,
                health_grade: 'degraded',
                health_score: 62,
                health_reasons: ['high_ttft_avg', 'low_tps'],
                total_requests: 200,
                success_count: 200,
                error_count: 0,
                error_rate_pct: 0,
                success_rate_pct: 100,
                ttft_sample_count: 200,
                ttft_avg_ms: 11200,
                ttft_p50_ms: 9500,
                ttft_p95_ms: 18000,
                ttft_penalty: 7.5,
                output_tokens: 40000,
                tps_sample_count: 200,
                tps_avg: 20.5,
                tps_p50: 20.0,
                tps_effective: 20.2,
                tps_source: 'decode',
                tps_penalty: 6.1,
                // 6h score_breakdown has completely different (much worse) penalties that MUST NOT overwrite window health_reasons!
                dynamic_score: 55.0,
                current_priority: 10,
                projected_priority: 200,
                priority_delta: 190,
                score_breakdown: {
                  reliability: 100, ttft: 50, latency: 80, stability: 70, cache_rate: 80,
                  raw_score: 55.0, ema_score: 55.0, confidence: 0.9, penalty: 0,
                  tps_value: 11.1, tps_penalty: 22.9,
                  ttft_penalty: 31.4, ttft_penalty_avg_ms: 19800
                }
              }
            }
          }
        });
      }
      if (u.includes('/api/v1/plugins')) {
        return jsonResponse({ code: 0, data: { items: [{ id: 'account-quality', version: '1.3.0', enabled: true }] } });
      }
      return jsonResponse({ code: 0, data: {} });
    }
  });

  try {
    h.setAccountRows([{ id: 201, name: 'window-isolated-201' }]);
    h.boot();
    await wait(160);

    // Hover over injected cell to render tooltip containing describeReason(health_reasons)
    const tdTps = h.tbody.children[0].querySelector('td[data-s2p-col="tps"]');
    h.document.dispatchMouseOver(tdTps);
    await wait(260);
    const tip = h.document.querySelector('.s2p-aq-tooltip');
    assert.ok(tip, 'tooltip should render on hover');
    // Must show 7d window values (11.2s / 7.5 分, 20.2 TPS / 6.1 分), NEVER 6h score_breakdown values (19.8s / 31.4 分, 22.9 分)!
    assert.match(tip.innerHTML, /11\.2s.*7\.5 分/);
    assert.match(tip.innerHTML, /20\.2 TPS.*6\.1 分/);
    assert.equal(tip.innerHTML.includes('31.4 分'), false, 'high_ttft_avg reason must NOT read 6h score_breakdown.ttft_penalty');
    assert.equal(tip.innerHTML.includes('22.9 分'), false, 'low_tps reason must NOT read 6h score_breakdown.tps_penalty');
  } finally {
    h.teardown();
  }
});

test('Scenario 22: Audit tab timeline renders newest batch expanded, bidirectional rollback links, server changes filter, and trigger switch', async () => {
  const auditRequests = [];
  const sampleEntries = [
    {
      run_id: 'rollback-20261220T121000Z-e4f91a2c',
      executed_at: '2026-12-20T12:10:00Z',
      trigger: 'rollback',
      dry_run: false,
      actor_auth_type: 'bearer',
      reason: 'operator recovery',
      rollback_of_run_id: 'apply-20261220T120000Z-a1b2c3d4',
      summary: { total_evaluated: 1, eligible: 1, applied: 1, failed: 0 },
      changes: [
        {
          account_id: 101,
          account_name: 'claude-prod-01',
          old_priority: 600,
          new_priority: 1,
          priority_delta: -599,
          old_schedulable: false,
          new_schedulable: true,
          schedulable_changed: true,
          status: 'applied',
          reason: 'rollback_restore_schedulable',
          http_status: 200
        }
      ]
    },
    {
      run_id: 'apply-20261220T120000Z-a1b2c3d4',
      executed_at: '2026-12-20T12:00:00Z',
      trigger: 'auto',
      dry_run: false,
      actor_auth_type: 'scheduler',
      reason: 'scheduled auto-apply',
      rolled_back_by_run_id: 'rollback-20261220T121000Z-e4f91a2c',
      rollback_status: 'full',
      summary: { total_evaluated: 2, eligible: 2, applied: 1, failed: 1 },
      changes: [
        {
          account_id: 101,
          account_name: 'claude-prod-01',
          old_priority: 1,
          new_priority: 600,
          priority_delta: 599,
          old_schedulable: true,
          new_schedulable: false,
          schedulable_changed: true,
          status: 'applied',
          reason: 'ttft_circuit_break_disabled',
          http_status: 200
        },
        {
          account_id: 102,
          account_name: 'openai-edge-02',
          old_priority: 50,
          new_priority: 200,
          priority_delta: 150,
          status: 'failed',
          reason: 'upstream_http_502',
          http_status: 502
        }
      ]
    },
    {
      run_id: 'apply-20261220T115000Z-dry00001',
      executed_at: '2026-12-20T11:50:00Z',
      trigger: 'manual',
      dry_run: true,
      actor_auth_type: 'bearer',
      reason: 'dry-run preview',
      summary: { total_evaluated: 1, eligible: 1, dry_run_planned: 1 },
      changes: [
        {
          account_id: 101,
          account_name: 'claude-prod-01',
          old_priority: 50,
          new_priority: 10,
          priority_delta: -40,
          status: 'dry_run',
          reason: 'score_promoted',
          http_status: 0
        }
      ]
    }
  ];

  const h = createHarness({
    fetchImpl: async (url) => {
      const u = String(url);
      if (u.includes('/config')) {
        return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0, scoring: { enabled: true, scheduling: { mode: 'auto' } } } });
      }
      if (u.includes('/metrics/batch')) {
        return jsonResponse({ code: 0, data: { window: '1h', data_completeness: { ops_monitoring_enabled: true }, items: {} } });
      }
      if (u.includes('/scheduling/audit')) {
        auditRequests.push(u);
        const trigMatch = u.match(/trigger=([^&]+)/);
        const trig = trigMatch ? decodeURIComponent(trigMatch[1]) : 'all';
        const filtered = sampleEntries.filter(e => (trig === 'all' || e.trigger === trig) && (!u.includes('changes_only=true') || !e.dry_run));
        return jsonResponse({
          code: 0,
          data: {
            limit: 20,
            offset: 0,
            trigger: trig,
            total_returned: filtered.length,
            total_available: filtered.length,
            has_more: false,
            entries: filtered
          }
        });
      }
      if (u.includes('/daily/dates')) return jsonResponse({ code: 0, data: { dates: [] } });
      if (u.includes('/daily')) return jsonResponse({ code: 0, data: { date: '2026-12-20', pool_summary: {}, accounts: [] } });
      return jsonResponse({ code: 0, data: {} });
    }
  });

  try {
    h.setAccountRows([{ id: 101, name: 'claude-prod-01' }]);
    h.boot();
    await wait(140);

    const toolbar = h.document.querySelector('[data-s2p-role="toolbar"]');
    const schedBtn = h.document.createElement('button');
    schedBtn.setAttribute('data-s2p-action', 'sched-panel');
    toolbar.dispatchEvent({ type: 'click', target: schedBtn });
    await wait(120);

    const schedDrawer = h.document.querySelector('.s2p-aq-drawer-backdrop');
    assert.ok(schedDrawer, 'scheduling drawer should open');
    assert.match(schedDrawer.innerHTML, /data-s2p-sched-tab="audit"[^>]*>变更审计与回滚/);

    const makeEl = (tag, attrs) => {
      const el = h.document.createElement(tag);
      for (const [k, v] of Object.entries(attrs || {})) el.setAttribute(k, String(v));
      return el;
    };

    // Switch to 3rd tab (audit)
    schedDrawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-sched-tab': 'audit' }) });
    await wait(120);

    assert.ok(auditRequests.length >= 1 && auditRequests[0].includes('trigger=all'), 'switching to audit tab should fetch /scheduling/audit');

    // The server-side changes filter replaces the old duplicate client-only control.
    assert.doesNotMatch(schedDrawer.innerHTML, /data-s2p-audit-toggle-real/);
    assert.match(schedDrawer.innerHTML, /data-s2p-r10-audit-changes-only="1" aria-pressed="true"/);
    assert.match(schedDrawer.innerHTML, /data-s2p-audit-toggle-issues="1" aria-pressed="false"/);
    assert.doesNotMatch(schedDrawer.innerHTML, /#dry00001/);
    const toggleChanges = () => schedDrawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-r10-audit-changes-only': '1' }) });
    toggleChanges();
    await wait(50);
    assert.match(auditRequests.at(-1), /changes_only=false/);
    assert.match(schedDrawer.innerHTML, /#dry00001/);
    assert.match(schedDrawer.innerHTML, /仅预演/);

    // Bidirectional links rendered: rollback_of_run_id & rolled_back_by_run_id
    assert.match(schedDrawer.innerHTML, /回滚自 #a1b2c3d4/);
    assert.match(schedDrawer.innerHTML, /已回滚 · #e4f91a2c/);
    assert.match(schedDrawer.innerHTML, /复检回滚/);

    // P1-2: trigger="rollback" batch & its row rollback buttons MUST be disabled with clear tooltip!
    assert.match(schedDrawer.innerHTML, /data-s2p-rb-preview-batch="rollback-20261220T121000Z-e4f91a2c" disabled title="回滚批次不支持递归回滚"/);
    assert.match(schedDrawer.innerHTML, /data-s2p-rb-preview-row="rollback-20261220T121000Z-e4f91a2c"[^>]*disabled title="回滚批次不支持递归回滚"/);

    // Newest 1 batch expanded by default -> shows P600 → P1 ↑ (promote green) + 已恢复 badge
    assert.match(schedDrawer.innerHTML, /s2p-aq-prio-promote[^>]*>P600 → P1 ↑/);
    assert.match(schedDrawer.innerHTML, /已恢复/);

    toggleChanges();
    await wait(50);
    assert.match(auditRequests.at(-1), /changes_only=true/);
    assert.doesNotMatch(schedDrawer.innerHTML, /#dry00001/);
    toggleChanges();
    await wait(50);

    // Toggle "仅失败/熔断" -> keeps ONLY auto batch with failed/circuit-break (#a1b2c3d4)
    schedDrawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-audit-toggle-issues': '1' }) });
    await wait(40);
    assert.match(schedDrawer.innerHTML, /#a1b2c3d4/);
    assert.equal(schedDrawer.innerHTML.includes('data-s2p-audit-card="rollback-20261220T121000Z-e4f91a2c"'), false, '仅失败/熔断 should hide clean rollback batch');

    // Switch trigger segment to "rollback" while "仅失败/熔断" is active -> filtered empty state with "重置筛选"
    schedDrawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-audit-trigger': 'rollback' }) });
    await wait(100);
    assert.match(schedDrawer.innerHTML, /当前筛选条件下无匹配批次/);
    assert.match(schedDrawer.innerHTML, /data-s2p-audit-reset-filters="1"/, 'filtered empty state must render 重置筛选 button');
    schedDrawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-audit-reset-filters': '1' }) });
    await wait(100);
    assert.match(schedDrawer.innerHTML, /#dry00001/, 'reset filters restores all entries');
  } finally {
    h.teardown();
  }
});

test('Scenario 23: Rollback Portal modal dry-run preview, default amber guardrail, live submit, and partial-failure retention', async () => {
  const rollbackPayloads = [];
  let liveMode = 'partial'; // first test partial failure, then full success
  let serverSchedMode = 'auto';

  const h = createHarness({
    fetchImpl: async (url, init) => {
      const u = String(url);
      if (u.includes('/config')) {
        return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0, scoring: { enabled: true, scheduling: { mode: serverSchedMode, pinned_account_ids: [] } } } });
      }
      if (u.includes('/metrics/batch')) {
        return jsonResponse({ code: 0, data: { window: '1h', data_completeness: { ops_monitoring_enabled: true }, items: {} } });
      }
      if (u.includes('/scheduling/audit')) {
        return jsonResponse({
          code: 0,
          data: {
            limit: 20, offset: 0, trigger: 'all', total_returned: 1, total_available: 1, has_more: false,
            entries: [
              {
                run_id: 'apply-20261220T130000Z-cb998877',
                executed_at: '2026-12-20T13:00:00Z',
                trigger: 'auto',
                dry_run: false,
                reason: 'ttft circuit break batch',
                summary: { total_evaluated: 2, eligible: 2, applied: 2 },
                changes: [
                  { account_id: 101, account_name: 'acc-cb-101', old_priority: 1, new_priority: 600, priority_delta: 599, old_schedulable: true, new_schedulable: false, schedulable_changed: true, status: 'applied', http_status: 200 },
                  { account_id: 102, account_name: 'acc-del-102', old_priority: 50, new_priority: 200, priority_delta: 150, status: 'applied', http_status: 200 }
                ]
              }
            ]
          }
        });
      }
      if (u.includes('/scheduling/rollback')) {
        const body = JSON.parse(init && init.body ? init.body : '{}');
        rollbackPayloads.push(body);
        if (body.dry_run) {
          return jsonResponse({
            code: 0,
            data: {
              target_run_id: body.run_id,
              dry_run: true,
              summary: { total_evaluated: 2, eligible: 2, dry_run_planned: 2 },
              changes: [
                { account_id: 101, account_name: 'acc-cb-101', old_priority: 600, new_priority: 1, priority_delta: -599, old_schedulable: false, new_schedulable: true, schedulable_changed: true, status: 'dry_run' },
                { account_id: 102, account_name: 'acc-del-102', old_priority: 200, new_priority: 50, priority_delta: -150, status: 'dry_run' }
              ]
            }
          });
        }
        if (liveMode === 'partial') {
          if (body.pause_auto_mode) serverSchedMode = 'dry_run';
          return jsonResponse({
            code: 0,
            data: {
              run_id: 'rollback-20261220T130500Z-part0001',
              target_run_id: body.run_id,
              dry_run: false,
              paused_auto_mode: !!body.pause_auto_mode,
              scheduling_mode_after: body.pause_auto_mode ? 'dry_run' : 'auto',
              summary: { total_evaluated: 2, eligible: 2, applied: 1, failed: 1 },
              changes: [
                { account_id: 101, account_name: 'acc-cb-101', old_priority: 600, new_priority: 1, status: 'applied', http_status: 200, reason: 'rollback_restore_schedulable' },
                { account_id: 102, account_name: 'acc-del-102', old_priority: 200, new_priority: 50, status: 'failed', http_status: 404, reason: 'upstream_http_404' }
              ]
            }
          });
        }
        return jsonResponse({
          code: 0,
          data: {
            run_id: 'rollback-20261220T130600Z-full0002',
            target_run_id: body.run_id,
            dry_run: false,
            paused_auto_mode: !!body.pause_auto_mode,
            scheduling_mode_after: 'dry_run',
            newly_pinned_account_ids: body.pin_rolled_back ? [101] : [],
            summary: { total_evaluated: 1, eligible: 1, applied: 1, failed: 0 },
            changes: [
              { account_id: 101, account_name: 'acc-cb-101', old_priority: 600, new_priority: 1, status: 'applied', http_status: 200 }
            ]
          }
        });
      }
      if (u.includes('/daily/dates')) return jsonResponse({ code: 0, data: { dates: [] } });
      if (u.includes('/daily')) return jsonResponse({ code: 0, data: { date: '2026-12-20', pool_summary: {}, accounts: [] } });
      return jsonResponse({ code: 0, data: {} });
    }
  });

  try {
    const makeEl = (tag, attrs) => {
      const el = h.document.createElement(tag);
      for (const [k, v] of Object.entries(attrs || {})) el.setAttribute(k, String(v));
      return el;
    };

    h.setAccountRows([{ id: 101, name: 'acc-cb-101' }]);
    h.boot();
    await wait(140);

    const toolbar = h.document.querySelector('[data-s2p-role="toolbar"]');
    toolbar.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-action': 'sched-panel' }) });
    await wait(100);

    const schedDrawer = h.document.querySelector('.s2p-aq-drawer-backdrop');
    schedDrawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-sched-tab': 'audit' }) });
    await wait(120);

    // Click "批次预览回滚" -> Portal modal opens while drawer stays open!
    assert.match(schedDrawer.innerHTML, /data-s2p-rb-preview-batch="apply-20261220T130000Z-cb998877"/);
    schedDrawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-rb-preview-batch': 'apply-20261220T130000Z-cb998877' }) });
    await wait(120);

    const rbModalBackdrop = h.document.querySelector('.s2p-aq-rb-modal-backdrop');
    assert.ok(rbModalBackdrop, 'rollback modal must render in independent Portal layer');
    assert.ok(h.document.querySelector('.s2p-aq-drawer-backdrop'), '860px drawer must stay open behind modal');
    assert.equal(rollbackPayloads[0].dry_run, true, 'first modal call must be dry_run=true preview');

    // Guardrail checkbox defaults checked=true; unchecking reveals dynamic warning!
    assert.match(rbModalBackdrop.innerHTML, /data-s2p-rb-pause-auto="1" checked/, 'pause_auto_mode guardrail checkbox must default to checked');
    assert.equal(rbModalBackdrop.innerHTML.includes('s2p-aq-rb-guard-warn'), false, 'warning hidden while guardrail checked');

    const pauseUncheck = makeEl('input', { 'data-s2p-rb-pause-auto': '1' });
    pauseUncheck.checked = false;
    rbModalBackdrop.dispatchEvent({ type: 'change', target: pauseUncheck });
    await wait(20);
    assert.match(rbModalBackdrop.innerHTML, /下一调度周期可能会覆写本次回滚结果/, 'unchecking guardrail must display immediate overwrite warning');

    // Re-check guardrail, check Pin, type reason, and submit -> partial failure STAYS OPEN in modal!
    const pauseRecheck = makeEl('input', { 'data-s2p-rb-pause-auto': '1' });
    pauseRecheck.checked = true;
    rbModalBackdrop.dispatchEvent({ type: 'change', target: pauseRecheck });
    const pinCb = makeEl('input', { 'data-s2p-rb-pin': '1' });
    pinCb.checked = true;
    rbModalBackdrop.dispatchEvent({ type: 'change', target: pinCb });
    const reasonInp = makeEl('input', { 'data-s2p-rb-reason': '1' });
    reasonInp.value = 'false circuit break rollback';
    rbModalBackdrop.dispatchEvent({ type: 'input', target: reasonInp });

    rbModalBackdrop.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-rb-confirm': '1' }) });
    await wait(140);

    assert.equal(rollbackPayloads[1].dry_run, false);
    assert.equal(rollbackPayloads[1].pause_auto_mode, true);
    assert.equal(rollbackPayloads[1].pin_rolled_back, true);
    assert.equal(rollbackPayloads[1].reason, 'false circuit break rollback');

    // Partial failure MUST keep modal open showing per-account HTTP 404 failure details!
    const stillOpenModal = h.document.querySelector('.s2p-aq-rb-modal-backdrop');
    assert.ok(stillOpenModal, 'partial failure must NOT silently close rollback modal');
    assert.match(stillOpenModal.innerHTML, /部分回滚完成：成功 1 个 · 失败 1 个/);
    assert.match(stillOpenModal.innerHTML, /HTTP 404.*upstream_http_404/);
    assert.match(stillOpenModal.innerHTML, /acc-del-102/);

    // Close partial result modal, then trigger full-success single-row rollback -> closes modal & renders green banner!
    stillOpenModal.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-rb-close-refresh': '1' }) });
    await wait(120);
    assert.equal(h.document.querySelector('.s2p-aq-rb-modal-backdrop'), null, 'modal closed cleanly');

    liveMode = 'full';
    assert.match(schedDrawer.innerHTML, /data-s2p-rb-preview-row="apply-20261220T130000Z-cb998877"/);
    schedDrawer.dispatchEvent({
      type: 'click',
      target: makeEl('button', {
        'data-s2p-rb-preview-row': 'apply-20261220T130000Z-cb998877',
        'data-s2p-rb-account-id': '101',
        'data-s2p-rb-account-name': 'acc-cb-101'
      })
    });
    await wait(120);

    const rbModal2 = h.document.querySelector('.s2p-aq-rb-modal-backdrop');
    assert.ok(rbModal2, 'row rollback modal opened');
    rbModal2.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-rb-confirm': '1' }) });
    await wait(140);

    assert.equal(h.document.querySelector('.s2p-aq-rb-modal-backdrop'), null, 'full success closes rollback modal');
    assert.match(schedDrawer.innerHTML, /已回滚 1 个账号（新批次 #full0002）/);
    assert.match(schedDrawer.innerHTML, /后台自动同步已暂停（dry_run）/);
  } finally {
    h.teardown();
  }
});

test('Scenario 24: Audit/Rollback 404 never triggers teardownPermanent, and closeSchedPanel/unmount leave zero DOM or timer leaks', async () => {
  const h = createHarness({
    fetchImpl: async (url) => {
      const u = String(url);
      if (u.includes('/config')) {
        return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0, scoring: { enabled: true } } });
      }
      if (u.includes('/metrics/batch')) {
        return jsonResponse({ code: 0, data: { window: '1h', data_completeness: { ops_monitoring_enabled: true }, items: {} } });
      }
      if (u.includes('/scheduling/audit') || u.includes('/scheduling/rollback')) {
        return jsonResponse({ code: 404, message: 'not found', reason: 'NOT_FOUND' }, 404);
      }
      if (u.includes('/daily/dates')) return jsonResponse({ code: 0, data: { dates: [] } });
      if (u.includes('/daily')) return jsonResponse({ code: 0, data: { date: '2026-12-20', pool_summary: {}, accounts: [] } });
      return jsonResponse({ code: 0, data: {} });
    }
  });

  try {
    const makeEl = (tag, attrs) => {
      const el = h.document.createElement(tag);
      for (const [k, v] of Object.entries(attrs || {})) el.setAttribute(k, String(v));
      return el;
    };

    h.setAccountRows([{ id: 101, name: 'acc-101' }]);
    h.boot();
    await wait(140);

    const toolbar = h.document.querySelector('[data-s2p-role="toolbar"]');
    toolbar.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-action': 'sched-panel' }) });
    await wait(100);

    const schedDrawer = h.document.querySelector('.s2p-aq-drawer-backdrop');
    schedDrawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-sched-tab': 'audit' }) });
    await wait(120);

    // 404 on /scheduling/audit MUST NOT tear down the plugin!
    assert.ok(h.document.querySelector('[data-s2p-role="toolbar"]'), 'toolbar MUST remain mounted after audit 404');
    assert.ok(h.document.querySelector('.s2p-aq-drawer-backdrop'), 'drawer MUST remain mounted after audit 404');
    assert.match(schedDrawer.innerHTML, /后端暂未启用审计接口/);

    // Also verify copy-run timer & rollback modal 404 do not tear down plugin and closeSchedPanel cleans modal + drawer!
    schedDrawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-rb-preview-batch': 'missing-run-404' }) });
    await wait(100);
    assert.ok(h.document.querySelector('[data-s2p-role="toolbar"]'), 'toolbar MUST remain mounted after rollback 404');
    const rbModal404 = h.document.querySelector('.s2p-aq-rb-modal-backdrop');
    assert.ok(rbModal404, 'rollback 404 error shown inside modal without tearing down plugin');
    assert.match(rbModal404.innerHTML, /404/);

    // Close scheduling panel -> removes BOTH drawer AND open rollback modal!
    schedDrawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-sched-close': '1' }) });
    await wait(40);
    assert.equal(h.document.querySelector('.s2p-aq-drawer-backdrop'), null, 'drawer removed on closeSchedPanel');
    assert.equal(h.document.querySelector('.s2p-aq-rb-modal-backdrop'), null, 'portal rollback modal removed on closeSchedPanel');

    // Full unmount -> ZERO nodes with data-s2p-plugin="account-quality" remain
    h.teardown();
    const leftovers = h.document.querySelectorAll('[data-s2p-plugin="account-quality"]');
    assert.equal(leftovers.length, 0, 'unmount must remove all plugin DOM nodes with zero residue');
  } finally {
    h.teardown();
  }
});

test('Scenario 25: HTTP 502 mid-rollback abort syncs local config/mode/paused-hint/batch cache via shared applyPostRollbackClientSync', async () => {
  let configFetches = 0;
  let batchFetches = 0;
  let serverMode = 'auto';

  const h = createHarness({
    fetchImpl: async (url, init) => {
      const u = String(url);
      if (u.includes('/config')) {
        configFetches++;
        return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0, scoring: { enabled: true, scheduling: { mode: serverMode, pinned_account_ids: [101] } } } });
      }
      if (u.includes('/metrics/batch')) {
        batchFetches++;
        return jsonResponse({ code: 0, data: { window: '1h', data_completeness: { ops_monitoring_enabled: true }, items: {} } });
      }
      if (u.includes('/scheduling/audit')) {
        return jsonResponse({
          code: 0,
          data: {
            limit: 20, offset: 0, trigger: 'all', total_returned: 1, total_available: 1, has_more: false,
            entries: [
              {
                run_id: 'apply-20261228T050000Z-abort502',
                executed_at: '2026-12-28T05:00:00Z',
                trigger: 'auto',
                dry_run: false,
                summary: { total_evaluated: 2, eligible: 2, applied: 2 },
                changes: [
                  { account_id: 101, account_name: 'acc-ok-101', old_priority: 1, new_priority: 600, status: 'applied', http_status: 200 },
                  { account_id: 102, account_name: 'acc-auth-102', old_priority: 10, new_priority: 200, status: 'applied', http_status: 200 }
                ]
              }
            ]
          }
        });
      }
      if (u.includes('/scheduling/rollback')) {
        const body = JSON.parse(init && init.body ? init.body : '{}');
        if (body.dry_run) {
          return jsonResponse({
            code: 0,
            data: {
              target_run_id: body.run_id,
              dry_run: true,
              summary: { total_evaluated: 2, eligible: 2, dry_run_planned: 2 },
              changes: [
                { account_id: 101, account_name: 'acc-ok-101', old_priority: 600, new_priority: 1, status: 'dry_run' },
                { account_id: 102, account_name: 'acc-auth-102', old_priority: 200, new_priority: 10, status: 'dry_run' }
              ]
            }
          });
        }
        // Live rollback partially applied 101, paused auto mode -> dry_run, then aborted 102 on 401 -> HTTP 502 with structured data!
        serverMode = 'dry_run';
        return jsonResponse({
          code: 502,
          reason: 'UPSTREAM_AUTH_FAILED',
          message: 'sub2api admin api authentication or compliance failed (status=401)',
          data: {
            run_id: 'rollback-20261228T050500Z-ab502001',
            target_run_id: body.run_id,
            dry_run: false,
            aborted: true,
            abort_reason: 'upstream_auth_failed_401',
            paused_auto_mode: true,
            scheduling_mode_after: 'dry_run',
            pinned_account_ids: [101],
            newly_pinned_account_ids: [101],
            summary: { total_evaluated: 2, eligible: 2, applied: 1, failed: 1 },
            changes: [
              { account_id: 101, account_name: 'acc-ok-101', old_priority: 600, new_priority: 1, status: 'applied', http_status: 200, reason: 'rollback_restore_priority' },
              { account_id: 102, account_name: 'acc-auth-102', old_priority: 200, new_priority: 10, status: 'failed', http_status: 401, reason: 'upstream_auth_failed_401' }
            ]
          }
        }, 502);
      }
      if (u.includes('/daily/dates')) return jsonResponse({ code: 0, data: { dates: [] } });
      if (u.includes('/daily')) return jsonResponse({ code: 0, data: { date: '2026-12-28', pool_summary: {}, accounts: [] } });
      return jsonResponse({ code: 0, data: {} });
    }
  });

  try {
    const makeEl = (tag, attrs) => {
      const el = h.document.createElement(tag);
      for (const [k, v] of Object.entries(attrs || {})) el.setAttribute(k, String(v));
      return el;
    };

    h.setAccountRows([{ id: 101, name: 'acc-ok-101' }]);
    h.boot();
    await wait(140);

    const toolbar = h.document.querySelector('[data-s2p-role="toolbar"]');
    toolbar.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-action': 'sched-panel' }) });
    await wait(100);

    const schedDrawer = h.document.querySelector('.s2p-aq-drawer-backdrop');
    schedDrawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-sched-tab': 'audit' }) });
    await wait(120);

    const cfgBefore = configFetches;
    const batchBefore = batchFetches;

    schedDrawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-rb-preview-batch': 'apply-20261228T050000Z-abort502' }) });
    await wait(120);

    const rbModal = h.document.querySelector('.s2p-aq-rb-modal-backdrop');
    assert.ok(rbModal, 'preview modal opened');
    rbModal.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-rb-confirm': '1' }) });
    await wait(180);

    // 1. Modal stays open in done_partial showing both failed 401 and applied 200 rows + primary close button!
    const stillOpen = h.document.querySelector('.s2p-aq-rb-modal-backdrop');
    assert.ok(stillOpen, '502 partial abort must keep rollback modal open');
    assert.match(stillOpen.innerHTML, /部分回滚完成：成功 1 个 · 失败 1 个/);
    assert.match(stillOpen.innerHTML, /HTTP 401 · upstream_auth_failed_401/);
    assert.match(stillOpen.innerHTML, /s2p-aq-audit-sched-on[^>]*>已恢复/);
    assert.match(stillOpen.innerHTML, /s2p-aq-btn s2p-aq-btn-primary[^>]*data-s2p-rb-close-refresh="1"/);

    // 2. Shared applyPostRollbackClientSync triggered /config refetch, batch refetch, AND paused-auto hint!
    assert.ok(configFetches > cfgBefore, '502 partial abort must refetch /config');
    assert.ok(batchFetches > batchBefore, '502 partial abort must refresh main table metrics batch');
    assert.match(schedDrawer.innerHTML, /data-s2p-audit-paused-hint="1"/, '502 partial abort with paused_auto_mode=true must display paused-auto hint');
  } finally {
    h.teardown();
  }
});

test('Scenario 26: Settings Card 5 alert CRUD, secret preservation & clear_secret linkage, mute countdown, 10s test cooldown, SSRF shield card, and 5/5 cap', async () => {
  const putChannelBodies = [];
  const putConfigBodies = [];
  let channels = [
    {
      id: 'ch_feishu_1',
      name: '运维值班主群',
      type: 'feishu',
      enabled: true,
      webhook_url_masked: 'https://open.feishu.cn/open-apis/bot/v2/hook/a1b2****8f3a',
      has_webhook_url: true,
      secret_masked: 'f8a2****19cd',
      has_secret: true,
      min_severity: 'high',
      last_delivery: { status: 'sent', timestamp: new Date().toISOString(), http_status: 200, latency_ms: 142 }
    }
  ];
  let policy = {
    schema_version: 1,
    enabled: true,
    cooldown_minutes: 30,
    max_alerts_per_hour: 30,
    send_recovery: true,
    batch_aggregate: true,
    silenced_until: null,
    rules: {
      account_auth_dead: { enabled: true, severity: 'critical' },
      account_balance_exhausted: { enabled: true, severity: 'critical' },
      ttft_circuit_break: { enabled: true, severity: 'critical' },
      group_capacity_risk: { enabled: true, severity: 'critical' },
      burst_hard_error: { enabled: true, severity: 'high' },
      auto_apply_failure: { enabled: true, severity: 'high' }
    }
  };
  let testMode = 'ok';

  const buildConfigResp = () => ({
    code: 0,
    data: {
      policy,
      channels,
      runtime: {
        alerting_active: policy.enabled && channels.some(c => c.enabled) && !policy.silenced_until,
        silenced: !!policy.silenced_until,
        active_channels: channels.filter(c => c.enabled).length,
        failed_24h: 0
      }
    }
  });

  const h = createHarness({
    pathname: '/admin/settings',
    hash: '#plugin-account-quality',
    fetchImpl: async (url, opts) => {
      const u = String(url);
      const method = (opts && opts.method) || 'GET';
      if (u.endsWith('/alerts/config') && method === 'GET') {
        return jsonResponse(buildConfigResp());
      }
      if (u.endsWith('/alerts/config') && method === 'PUT') {
        const body = JSON.parse(opts.body);
        putConfigBodies.push(body);
        if ('silenced_until' in body) policy.silenced_until = body.silenced_until;
        if ('cooldown_minutes' in body) policy.cooldown_minutes = body.cooldown_minutes;
        if ('enabled' in body) policy.enabled = body.enabled;
        return jsonResponse(buildConfigResp());
      }
      if (u.includes('/alerts/channels/') && u.endsWith('/test') && method === 'POST') {
        if (testMode === 'ssrf') {
          return jsonResponse({
            code: 400,
            reason: 'SSRF_BLOCKED',
            message: 'webhook target blocked by SSRF guard',
            data: { status: 'blocked_ssrf', error_code: 'SSRF_BLOCKED', error_message: 'blocked private IP' }
          }, 400);
        }
        return jsonResponse({
          code: 0,
          data: { delivery_id: 'dlv-test-1', status: 'sent', http_status: 200, latency_ms: 138 }
        });
      }
      if (u.includes('/alerts/channels/') && method === 'PUT') {
        const body = JSON.parse(opts.body);
        putChannelBodies.push(body);
        const id = u.split('/alerts/channels/')[1];
        channels = channels.map(c => c.id === id ? Object.assign({}, c, {
          name: body.name || c.name,
          has_secret: body.clear_secret ? false : c.has_secret,
          secret_masked: body.clear_secret ? '' : c.secret_masked
        }) : c);
        return jsonResponse({ code: 0, data: channels.find(c => c.id === id) });
      }
      if (u.includes('/alerts/channels/') && method === 'DELETE') {
        const id = u.split('/alerts/channels/')[1];
        channels = channels.filter(c => c.id !== id);
        return jsonResponse({ code: 0, data: { id, deleted: true } });
      }
      if (u.endsWith('/config')) return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 30, scoring: { enabled: true, scheduling: { mode: 'dry_run' } } } });
      if (u.endsWith('/api/plugins/health')) return jsonResponse({ code: 0, data: { status: 'ok', version: '1.4.0' } });
      if (u.endsWith('/metrics/batch')) return jsonResponse({ code: 0, data: { data_completeness: { ops_monitoring_enabled: true }, items: {} } });
      if (u.endsWith('/scoring/overview')) return jsonResponse({ code: 0, data: { mode: 'dry_run', auto_apply_ready: false, accounts: [] } });
      if (u.endsWith('/scoring/preview-curve')) return jsonResponse({ code: 0, data: { curve_points: [], distribution: [], impact_summary: {} } });
      return jsonResponse({ code: 0, data: {} });
    }
  });

  const makeEl = (tag, attrs) => {
    const el = h.document.createElement(tag);
    for (const [k, v] of Object.entries(attrs || {})) el.setAttribute(k, String(v));
    return el;
  };

  const container = h.document.createElement('div');
  const form = h.document.createElement('form');
  const tabsShell = h.document.createElement('div');
  tabsShell.className = 'settings-tabs-shell';
  const tabsEl = h.document.createElement('div');
  tabsEl.className = 'settings-tabs';
  const nativeTab = h.document.createElement('button');
  nativeTab.className = 'settings-tab settings-tab-active';
  tabsEl.appendChild(nativeTab);
  tabsShell.appendChild(tabsEl);
  form.appendChild(tabsShell);
  container.appendChild(form);
  h.document.body.appendChild(container);

  try {
    h.boot();
    await wait(160);

    const panel = h.document.querySelector('#settings-panel-account-quality');
    assert.ok(panel, 'settings panel mounted');
    assert.match(panel.innerHTML, /id="s2p-alert-settings-card"/, 'Card 5 rendered');
    assert.match(panel.innerHTML, /当前调度处于干跑模式（dry_run）/, 'dry_run banner visible');
    assert.match(panel.innerHTML, /运维值班主群/, 'channel card rendered');
    assert.match(panel.innerHTML, /1 \/ 5/, 'channel count pill 1/5');

    // 1. Mute 1h -> active countdown banner appears, then unmute
    panel.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-alert-mute': '60' }) });
    await wait(80);
    assert.ok(putConfigBodies.length >= 1 && putConfigBodies[0].silenced_until, 'mute PUT sent silenced_until');
    assert.match(panel.innerHTML, /维护静默生效中/, 'active mute banner rendered');
    assert.match(panel.innerHTML, /data-s2p-alert-mute-countdown="card"/, 'in-place countdown span present');

    panel.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-alert-unmute': '1' }) });
    await wait(80);
    assert.equal(putConfigBodies[putConfigBodies.length - 1].silenced_until, null, 'unmute sends silenced_until: null');

    // 2. Test channel from card -> inline success card + 10s cooldown button
    panel.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-alert-ch-test': 'ch_feishu_1' }) });
    await wait(80);
    assert.match(panel.innerHTML, /测试消息发送成功/, 'inline test success feedback shown');
    assert.match(panel.innerHTML, /s2p-aq-alert-btn-cooldown/, '10s cooldown class applied');
    assert.match(panel.innerHTML, /冷却 \d+s/, '10s cooldown label shown');

    // 3. Edit modal -> secret preserved when empty, clear_secret disables input & sends clear_secret:true, SSRF shield card shown
    panel.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-alert-ch-edit': 'ch_feishu_1' }) });
    await wait(60);
    const modal = h.document.querySelector('.s2p-aq-alert-modal-backdrop');
    assert.ok(modal, 'edit channel modal opened');
    assert.match(modal.innerHTML, /渠道类型创建后不可变更/, 'edit mode locks channel type');
    assert.match(modal.innerHTML, /已安全加密保存，留空保持不变/, 'secret preservation placeholder rendered');

    // Toggle clear_secret checkbox -> input disabled & red warning rendered
    const clearCb = makeEl('input', { type: 'checkbox', 'data-s2p-alert-clear-secret': 'secret' });
    clearCb.checked = true;
    modal.dispatchEvent({ type: 'change', target: clearCb });
    await wait(30);
    assert.match(modal.innerHTML, /保存后将永久移除当前加密密钥/, 'clear_secret warning displayed');

    // Save edit -> sends clear_secret: true and does NOT send masked secret back!
    modal.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-alert-m-save': '1' }) });
    await wait(80);
    assert.equal(putChannelBodies.length, 1);
    assert.equal(putChannelBodies[0].clear_secret, true, 'PUT sent clear_secret: true');
    assert.equal(putChannelBodies[0].secret, undefined, 'PUT omitted secret when clearing');

    // 4. SSRF_BLOCKED inline test shield card in new channel modal
    testMode = 'ssrf';
    panel.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-alert-add-ch': 'webhook' }) });
    await wait(40);
    const createModal = h.document.querySelector('.s2p-aq-alert-modal-backdrop');
    assert.ok(createModal, 'create modal opened');
    const nameIn = makeEl('input', { 'data-s2p-alert-m-field': 'name' });
    nameIn.value = '内网探测测试';
    createModal.dispatchEvent({ type: 'input', target: nameIn });
    const urlIn = makeEl('input', { 'data-s2p-alert-m-field': 'webhook_url' });
    urlIn.value = 'http://169.254.169.254/latest/meta-data';
    createModal.dispatchEvent({ type: 'input', target: urlIn });
    createModal.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-alert-m-test': '1' }) });
    await wait(80);
    assert.match(createModal.innerHTML, /s2p-aq-alert-test-ssrf/, 'SSRF shield banner class rendered');
    assert.match(createModal.innerHTML, /SSRF_BLOCKED/, 'SSRF_BLOCKED title rendered');
    createModal.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-alert-m-close': '1' }) });
    await wait(30);

    // 5. Inline delete confirmation -> deletes channel & shows empty state with 4 quick chips
    panel.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-alert-ch-del': 'ch_feishu_1' }) });
    await wait(30);
    assert.match(panel.innerHTML, /确认删除通道「运维值班主群」/, 'inline delete confirm strip shown');
    panel.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-alert-del-confirm': 'ch_feishu_1' }) });
    await wait(80);
    assert.match(panel.innerHTML, /尚未配置告警推送通道/, 'empty state rendered after deleting last channel');
    assert.match(panel.innerHTML, /data-s2p-alert-add-ch="feishu"/, '4 quick channel chips rendered');

    // 6. 5/5 channel cap disables "+ 新增通道" button
    channels = [1, 2, 3, 4, 5].map(n => ({
      id: 'ch_' + n, name: '通道 ' + n, type: 'feishu', enabled: true,
      webhook_url_masked: 'https://open.feishu.cn/hook/****' + n, has_webhook_url: true, min_severity: 'high'
    }));
    panel.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-alert-mute': '60' }) });
    await wait(80);
    assert.match(panel.innerHTML, /5 \/ 5/, '5/5 count badge rendered');
    assert.match(panel.innerHTML, /data-s2p-alert-add-ch="1" disabled/, '+ 新增通道 button disabled at 5/5 cap');
  } finally {
    h.teardown();
  }
});

test('Scenario 27: 860px Drawer header pill priority, 4th Tab filtering, Top 5 entity expand, 404 isolation, and zero unmount leftovers', async () => {
  const historyQueries = [];
  const h = createHarness({
    fetchImpl: async (url) => {
      const u = String(url);
      if (u.includes('/alerts/config')) {
        return jsonResponse({
          code: 0,
          data: {
            policy: { enabled: true, silenced_until: new Date(Date.now() + 3600000).toISOString() },
            channels: [{ id: 'ch_1', name: 'Ops', type: 'feishu', enabled: true }],
            runtime: { alerting_active: false, silenced: true, active_channels: 1, failed_24h: 2 }
          }
        });
      }
      if (u.includes('/alerts/history')) {
        historyQueries.push(u);
        if (u.includes('event_type=test_alert')) {
          return jsonResponse({ code: 404, reason: 'ALERT_HISTORY_NOT_FOUND', message: 'not found' }, 404);
        }
        return jsonResponse({
          code: 0,
          data: {
            limit: 30,
            offset: 0,
            total: 2,
            total_returned: 2,
            has_more: false,
            entries: [
              {
                delivery_id: 'dlv-batch-01',
                timestamp: '2026-12-28T07:10:00Z',
                event_type: 'ttft_circuit_break',
                action: 'firing',
                severity: 'critical',
                channel_id: 'ch_1',
                channel_name: '运维值班主群',
                channel_type: 'feishu',
                channel_target_masked: 'https://open.feishu.cn/open-apis/bot/v2/hook/a1b2****8f3a',
                entity_count: 6,
                entities: [
                  { entity_key: 'account:104', entity_name: 'claude-prod-us-01', group_label: '分组 #21', summary: 'TTFT avg=18400ms' },
                  { entity_key: 'account:108', entity_name: 'claude-prod-us-04', group_label: '分组 #21', summary: 'TTFT avg=16900ms' }
                ],
                title: '[Sub2API 告警][CRITICAL] TTFT 熔断',
                status: 'sent',
                attempts: 1,
                http_status: 200,
                latency_ms: 142
              },
              {
                delivery_id: 'dlv-sup-02',
                timestamp: '2026-12-28T07:05:00Z',
                event_type: 'account_auth_dead',
                action: 'firing',
                severity: 'critical',
                channel_id: '',
                channel_name: '全局静默期',
                channel_type: '',
                entity_count: 1,
                title: 'auth dead',
                status: 'suppressed_silenced',
                attempts: 0,
                error_code: 'SILENCED'
              }
            ]
          }
        });
      }
      if (u.includes('/config')) return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0 } });
      if (u.includes('/metrics/batch')) return jsonResponse({ code: 0, data: { window: '1h', data_completeness: { ops_monitoring_enabled: true }, items: {} } });
      if (u.includes('/daily/dates')) return jsonResponse({ code: 0, data: { dates: [] } });
      if (u.includes('/daily')) return jsonResponse({ code: 0, data: { date: '2026-12-28', pool_summary: {}, accounts: [] } });
      return jsonResponse({ code: 0, data: {} });
    }
  });

  try {
    const makeEl = (tag, attrs) => {
      const el = h.document.createElement(tag);
      for (const [k, v] of Object.entries(attrs || {})) el.setAttribute(k, String(v));
      return el;
    };

    h.setAccountRows([{ id: 104, name: 'claude-prod-us-01' }]);
    h.boot();
    await wait(140);

    const toolbar = h.document.querySelector('[data-s2p-role="toolbar"]');
    toolbar.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-action': 'sched-panel' }) });
    await wait(120);

    const schedDrawer = h.document.querySelector('.s2p-aq-drawer-backdrop');
    assert.ok(schedDrawer, 'scheduling drawer opened');
    // Priority 1: failed_24h=2 overrides silenced state in header pill!
    assert.match(schedDrawer.innerHTML, /s2p-aq-alert-hp-fail/, 'header pill prioritizes 24h failures over mute');
    assert.match(schedDrawer.innerHTML, /24h 失败 2/, 'header pill displays 24h failure count');
    assert.match(schedDrawer.innerHTML, /s2p-aq-alert-tab-badge[^>]*>2</, '4th tab badge displays 2');

    // Click header pill -> jumps straight to 4th tab "告警投递记录"
    schedDrawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-alert-jump-tab': '1' }) });
    await wait(120);
    assert.match(schedDrawer.innerHTML, /id="s2p-aq-panel-alerts"/, '4th tab panel rendered');
    assert.match(schedDrawer.innerHTML, /当前处于维护静默中/, 'mute context strip shown in 4th tab');
    assert.match(schedDrawer.innerHTML, /批量聚合 · 影响 6 项/, 'batch aggregation chip rendered');
    assert.match(schedDrawer.innerHTML, /已抑制 · 静默/, 'suppression label rendered');

    // Expand Top 5 entities on dlv-batch-01
    schedDrawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-alert-h-toggle': 'dlv-batch-01' }) });
    await wait(40);
    assert.match(schedDrawer.innerHTML, /claude-prod-us-01/, 'expanded entity name rendered');
    assert.match(schedDrawer.innerHTML, /TTFT avg=18400ms/, 'expanded entity snapshot rendered');

    // Switch status segment to "failed" -> queries status=failed,blocked_ssrf
    schedDrawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-alert-h-status': 'failed' }) });
    await wait(80);
    assert.ok(historyQueries.some(q => q.includes('status=failed%2Cblocked_ssrf')), 'failed filter queries failed,blocked_ssrf');

    // 404 on /alerts/history MUST NOT tear down the plugin!
    const evSel = makeEl('select', { 'data-s2p-alert-h-event': '1' });
    evSel.value = 'test_alert';
    schedDrawer.dispatchEvent({ type: 'change', target: evSel });
    await wait(80);
    assert.ok(h.document.querySelector('[data-s2p-role="toolbar"]'), 'toolbar remains mounted after alerting 404');

    // Unmount leaves zero DOM leftovers
    h.teardown();
    assert.equal(h.document.querySelectorAll('[data-s2p-plugin="account-quality"]').length, 0, 'unmount leaves 0 plugin DOM nodes');
  } finally {
    h.teardown();
  }
});

test('Scenario 28: Alert QA & UIUX R1 hardening — Webhook clear_secret (no deadlock), Telegram toggle/edit payload, dynamic P0/P1 badges, Card 5 body wrapper, no 400 cooldown, save vs test error, 401 friendly msg, policy save re-entrancy', async () => {
  const putChannelBodies = [];
  const postChannelBodies = [];
  const putConfigBodies = [];
  let postChannelMode = 'ok';
  let testMode = 'ssrf400';
  let configPutMode = 'ok';
  let resolveSlowPolicyPut = null;

  let channels = [
    {
      id: 'ch_wh_1',
      name: 'HMAC值班Webhook <img src=x onerror=alert(1)>',
      type: 'webhook',
      enabled: true,
      auth_mode: 'hmac',
      webhook_url_masked: 'https://ops.example.com/hook?k=<img src=x onerror=alert(1)>',
      has_webhook_url: true,
      secret_masked: 'sec1****99aa',
      has_secret: true,
      min_severity: 'high',
      last_delivery: {
        status: 'failed',
        timestamp: new Date().toISOString(),
        http_status: 500,
        error_message: '<script>alert(2)</script> upstream failed'
      }
    },
    {
      id: 'ch_tg_1',
      name: 'Telegram值班',
      type: 'telegram',
      enabled: true,
      has_bot_token: true,
      bot_token_masked: '1234****xyz',
      chat_id: '-100192837465',
      thread_id: 42,
      api_base_url: 'https://tg-proxy.example.com',
      min_severity: 'critical'
    }
  ];

  let policy = {
    schema_version: 1,
    enabled: true,
    cooldown_minutes: 30,
    max_alerts_per_hour: 30,
    send_recovery: true,
    batch_aggregate: true,
    silenced_until: new Date(Date.now() + 3600000).toISOString(),
    rules: {
      account_auth_dead: { enabled: true, severity: 'high' }, // dynamically overridden to P1
      account_balance_exhausted: { enabled: true, severity: 'critical' },
      ttft_circuit_break: { enabled: true, severity: 'critical' },
      group_capacity_risk: { enabled: true, severity: 'critical' },
      burst_hard_error: { enabled: true, severity: 'critical' }, // dynamically overridden to P0
      auto_apply_failure: { enabled: true, severity: 'high' }
    }
  };

  const buildConfigResp = () => ({
    code: 0,
    data: {
      policy,
      channels,
      runtime: {
        alerting_active: false,
        silenced: !!policy.silenced_until,
        active_channels: channels.filter(c => c.enabled).length,
        failed_24h: 0
      }
    }
  });

  const h = createHarness({
    pathname: '/admin/settings',
    hash: '#plugin-account-quality',
    fetchImpl: async (url, opts) => {
      const u = String(url);
      const method = (opts && opts.method) || 'GET';
      if (u.endsWith('/alerts/config') && method === 'GET') {
        return jsonResponse(buildConfigResp());
      }
      if (u.endsWith('/alerts/config') && method === 'PUT') {
        const body = JSON.parse(opts.body);
        putConfigBodies.push(body);
        if (configPutMode === '401') {
          return jsonResponse({ code: 401, message: 'unauthorized' }, 401);
        }
        if (configPutMode === 'slow') {
          await new Promise((r) => { resolveSlowPolicyPut = r; });
        }
        if ('cooldown_minutes' in body) policy.cooldown_minutes = body.cooldown_minutes;
        if ('silenced_until' in body) policy.silenced_until = body.silenced_until;
        return jsonResponse(buildConfigResp());
      }
      if (u.includes('/alerts/channels/') && u.endsWith('/test') && method === 'POST') {
        if (testMode === 'ssrf400') {
          return jsonResponse({
            code: 400,
            reason: 'SSRF_BLOCKED',
            message: 'blocked by ssrf',
            data: { status: 'blocked_ssrf', error_code: 'SSRF_BLOCKED', error_message: 'blocked private IP' }
          }, 400);
        }
        if (testMode === '401') {
          return jsonResponse({ code: 401, message: 'expired' }, 401);
        }
        return jsonResponse({ code: 0, data: { status: 'sent', http_status: 200, latency_ms: 88 } });
      }
      if (u.endsWith('/alerts/channels') && method === 'POST') {
        const body = JSON.parse(opts.body);
        postChannelBodies.push(body);
        if (postChannelMode === '500') {
          return jsonResponse({ code: 500, message: 'database write failed' }, 500);
        }
        if (postChannelMode === '403') {
          return jsonResponse({ code: 403, message: 'forbidden' }, 403);
        }
        return jsonResponse({ code: 0, data: Object.assign({ id: 'ch_new' }, body) });
      }
      if (u.includes('/alerts/channels/') && method === 'PUT') {
        const body = JSON.parse(opts.body);
        const id = u.split('/alerts/channels/')[1];
        putChannelBodies.push({ id, body });
        channels = channels.map(c => c.id === id ? Object.assign({}, c, body, {
          has_secret: body.clear_secret ? false : c.has_secret,
          secret_masked: body.clear_secret ? '' : c.secret_masked
        }) : c);
        return jsonResponse({ code: 0, data: channels.find(c => c.id === id) });
      }
      if (u.endsWith('/config')) return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 30, scoring: { enabled: true, scheduling: { mode: 'dry_run' } } } });
      if (u.endsWith('/api/plugins/health')) return jsonResponse({ code: 0, data: { status: 'ok', version: '1.4.0' } });
      if (u.endsWith('/metrics/batch')) return jsonResponse({ code: 0, data: { data_completeness: { ops_monitoring_enabled: true }, items: {} } });
      if (u.endsWith('/scoring/overview')) return jsonResponse({ code: 0, data: { mode: 'dry_run', auto_apply_ready: false, accounts: [] } });
      if (u.endsWith('/scoring/preview-curve')) return jsonResponse({ code: 0, data: { curve_points: [], distribution: [], impact_summary: {} } });
      return jsonResponse({ code: 0, data: {} });
    }
  });

  const makeEl = (tag, attrs) => {
    const el = h.document.createElement(tag);
    for (const [k, v] of Object.entries(attrs || {})) el.setAttribute(k, String(v));
    return el;
  };

  const container = h.document.createElement('div');
  const form = h.document.createElement('form');
  const tabsShell = h.document.createElement('div');
  tabsShell.className = 'settings-tabs-shell';
  const tabsEl = h.document.createElement('div');
  tabsEl.className = 'settings-tabs';
  const nativeTab = h.document.createElement('button');
  nativeTab.className = 'settings-tab settings-tab-active';
  tabsEl.appendChild(nativeTab);
  tabsShell.appendChild(tabsEl);
  form.appendChild(tabsShell);
  container.appendChild(form);
  h.document.body.appendChild(container);

  try {
    h.boot();
    await wait(160);

    const panel = h.document.querySelector('#settings-panel-account-quality');
    assert.ok(panel, 'settings panel mounted');

    // 1. UIUX P0-1: Card 5 wraps Zone A/B/D in .s2p-aq-sp-card-body
    const card5Idx = panel.innerHTML.indexOf('id="s2p-alert-settings-card"');
    assert.ok(card5Idx !== -1, 'Card 5 present');
    const card5Html = panel.innerHTML.slice(card5Idx);
    assert.match(card5Html, /<div class="s2p-aq-sp-card-body"><div class="s2p-aq-alert-top-zone">/, 'Card 5 wraps zones in .s2p-aq-sp-card-body');

    // 2. UIUX P2-1: Mute banner sub-line has space before 自动恢复推送
    assert.match(card5Html, / 自动恢复推送/, 'mute sub-line has leading space before 自动恢复推送');

    // 3. XSS sanitization in Card 5 channel name, masked URL, and error_message
    assert.ok(!card5Html.includes('<img src=x'), 'no raw <img in Card 5');
    assert.ok(!card5Html.includes('<script>alert(2)</script>'), 'no raw <script> in Card 5');
    assert.ok(card5Html.includes('&lt;img src=x onerror=alert(1)&gt;'), 'XSS payload escaped in Card 5');

    // 4. QA P1-5: Dynamic P0/P1 badge rendering from policy.rules[key].severity
    assert.match(card5Html, /s2p-aq-alert-sev-p1">P1<\/span>[\s\S]*?账号鉴权彻底失效/, 'account_auth_dead dynamically rendered as P1');
    assert.match(card5Html, /s2p-aq-alert-sev-p0">P0<\/span>[\s\S]*?短窗硬错误突发/, 'burst_hard_error dynamically rendered as P0');
    assert.match(card5Html, /s2p-aq-alert-sev-p0">P0<\/span>[\s\S]*?账号余额 \/ 额度耗尽/, 'account_balance_exhausted rendered as P0');
    assert.match(card5Html, /s2p-aq-alert-sev-p1">P1<\/span>[\s\S]*?后台自动回填失败/, 'auto_apply_failure rendered as P1');
    assert.match(card5Html, /s2p-aq-alert-sev-resolved">恢复<\/span>[\s\S]*?故障恢复通知/, 'recovery_notify keeps 恢复 badge');

    // 5. QA P1-4: Webhook edit modal clear_secret MUST NOT deadlock Save button & sends clear_secret:true, auth_mode:'none', omits secret
    panel.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-alert-ch-edit': 'ch_wh_1' }) });
    await wait(50);
    const whModal = h.document.querySelector('.s2p-aq-alert-modal-backdrop');
    assert.ok(whModal, 'webhook edit modal opened');
    const clearCb = makeEl('input', { type: 'checkbox', 'data-s2p-alert-clear-secret': 'secret' });
    clearCb.checked = true;
    whModal.dispatchEvent({ type: 'change', target: clearCb });
    await wait(30);
    assert.doesNotMatch(whModal.innerHTML, /data-s2p-alert-m-save="1" disabled/, 'Save button MUST NOT be disabled when clear_secret is checked');
    whModal.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-alert-m-save': '1' }) });
    await wait(80);
    assert.equal(putChannelBodies.length, 1, 'Webhook PUT succeeded');
    assert.equal(putChannelBodies[0].id, 'ch_wh_1');
    assert.equal(putChannelBodies[0].body.clear_secret, true);
    assert.equal(putChannelBodies[0].body.auth_mode, 'none');
    assert.equal(putChannelBodies[0].body.secret, undefined);

    // 6. QA P1-3: Toggle Telegram channel sends {type, enabled} WITHOUT thread_id; Edit Telegram sends explicit thread_id:0 & api_base_url
    const tgToggle = makeEl('input', { type: 'checkbox', 'data-s2p-alert-ch-toggle': 'ch_tg_1' });
    tgToggle.checked = false;
    panel.dispatchEvent({ type: 'change', target: tgToggle });
    await wait(80);
    assert.equal(putChannelBodies.length, 2);
    assert.deepEqual(putChannelBodies[1].body, { type: 'telegram', enabled: false }, 'toggle PUT omits thread_id');

    panel.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-alert-ch-edit': 'ch_tg_1' }) });
    await wait(50);
    const tgModal = h.document.querySelector('.s2p-aq-alert-modal-backdrop');
    const tidIn = makeEl('input', { 'data-s2p-alert-m-field': 'thread_id' });
    tidIn.value = '';
    tgModal.dispatchEvent({ type: 'input', target: tidIn });
    tgModal.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-alert-m-save': '1' }) });
    await wait(80);
    assert.equal(putChannelBodies.length, 3);
    assert.equal(putChannelBodies[2].body.thread_id, 0, 'Telegram edit sends explicit thread_id: 0 when cleared');
    assert.equal(putChannelBodies[2].body.api_base_url, 'https://tg-proxy.example.com', 'Telegram edit includes explicit api_base_url');

    // 7. QA P2: HTTP 400 SSRF_BLOCKED during test MUST NOT trigger 10s cooldown; non-SSRF save error shows 保存通道失败 (not 测试发送失败)
    panel.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-alert-add-ch': 'webhook' }) });
    await wait(40);
    const createModal = h.document.querySelector('.s2p-aq-alert-modal-backdrop');
    const nameIn = makeEl('input', { 'data-s2p-alert-m-field': 'name' });
    nameIn.value = 'SSRF不冷却测试';
    createModal.dispatchEvent({ type: 'input', target: nameIn });
    const urlIn = makeEl('input', { 'data-s2p-alert-m-field': 'webhook_url' });
    urlIn.value = 'http://127.0.0.1:8080/hook';
    createModal.dispatchEvent({ type: 'input', target: urlIn });
    testMode = 'ssrf400';
    createModal.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-alert-m-test': '1' }) });
    await wait(80);
    assert.match(createModal.innerHTML, /s2p-aq-alert-test-ssrf/, 'SSRF shield banner rendered');
    assert.doesNotMatch(createModal.innerHTML, /s2p-aq-alert-btn-cooldown/, 'HTTP 400 SSRF_BLOCKED MUST NOT trigger 10s test cooldown');
    assert.doesNotMatch(createModal.innerHTML, /冷却 \d+s/, 'test button not in cooldown after HTTP 400');

    // Save error with HTTP 500 -> shows 保存通道失败 (NOT 测试发送失败)
    postChannelMode = '500';
    createModal.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-alert-m-save': '1' }) });
    await wait(80);
    assert.match(createModal.innerHTML, /✕ 保存通道失败/, 'save error displays 保存通道失败');
    assert.doesNotMatch(createModal.innerHTML, /✕ 测试发送失败/, 'save error MUST NOT display 测试发送失败');

    // Save error with 403 -> shows friendly Chinese auth expired message (NOT raw AUTH_REQUIRED)
    postChannelMode = '403';
    createModal.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-alert-m-save': '1' }) });
    await wait(80);
    assert.match(createModal.innerHTML, /管理员会话已过期，请刷新页面重新登录/, '403 shows friendly Chinese message');
    assert.doesNotMatch(createModal.innerHTML, /AUTH_REQUIRED/, 'never leaks raw AUTH_REQUIRED');
    createModal.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-alert-m-close': '1' }) });
    await wait(30);

    // 8. QA P2: saveAlertPolicy re-entrancy guard + 401 friendly message on policy save
    const cdIn = makeEl('input', { 'data-s2p-alert-policy': 'cooldown_minutes' });
    cdIn.value = '15';
    panel.dispatchEvent({ type: 'input', target: cdIn });
    configPutMode = 'slow';
    const putCountBefore = putConfigBodies.length;
    panel.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-alert-policy-save': '1' }) });
    panel.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-alert-policy-save': '1' }) });
    await wait(30);
    assert.equal(putConfigBodies.length - putCountBefore, 1, 're-entrancy guard prevents duplicate concurrent policy PUTs');
    resolveSlowPolicyPut();
    await wait(80);

    // Trigger 401 on mute action -> friendly Chinese error in policyStatusText
    configPutMode = '401';
    panel.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-alert-unmute': '1' }) });
    await wait(80);
    assert.match(panel.innerHTML, /管理员会话已过期，请刷新页面重新登录/, '401 mute shows friendly Chinese error');
    assert.doesNotMatch(panel.innerHTML, /AUTH_REQUIRED/, '401 mute never shows raw AUTH_REQUIRED');
  } finally {
    h.teardown();
  }
});

test('Scenario 29: 4th Tab crisp SVG chevron, XSS sanitization in history/Top 5 entities, and closeSchedPanel stops 1s alert countdown timer', async () => {
  const h = createHarness({
    fetchImpl: async (url) => {
      const u = String(url);
      if (u.includes('/alerts/config')) {
        return jsonResponse({
          code: 0,
          data: {
            policy: { enabled: true, silenced_until: new Date(Date.now() + 3600000).toISOString() },
            channels: [{ id: 'ch_1', name: 'Ops', type: 'feishu', enabled: true }],
            runtime: { alerting_active: false, silenced: true, active_channels: 1, failed_24h: 1 }
          }
        });
      }
      if (u.includes('/alerts/history')) {
        return jsonResponse({
          code: 0,
          data: {
            limit: 30,
            offset: 0,
            total: 1,
            total_returned: 1,
            has_more: false,
            entries: [
              {
                delivery_id: 'dlv-xss-01',
                timestamp: '2026-12-28T07:10:00Z',
                event_type: 'account_auth_dead',
                action: 'firing',
                severity: 'critical',
                channel_id: 'ch_1',
                channel_name: '值班群<img src=x onerror=alert(1)>',
                channel_type: 'feishu',
                channel_target_masked: 'https://open.feishu.cn/hook/<img src=x onerror=alert(1)>',
                entity_count: 1,
                entities: [
                  {
                    entity_key: 'account:201',
                    entity_name: '<img src=x onerror=alert(1)>prod-key',
                    group_label: '分组 #1',
                    summary: '<script>alert(1)</script> 401 unauthorized'
                  }
                ],
                title: 'auth dead',
                status: 'failed',
                attempts: 2,
                http_status: 502,
                latency_ms: 320,
                error_message: 'bad gateway <img src=x onerror=alert(1)>'
              }
            ]
          }
        });
      }
      if (u.includes('/config')) return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0 } });
      if (u.includes('/metrics/batch')) return jsonResponse({ code: 0, data: { window: '1h', data_completeness: { ops_monitoring_enabled: true }, items: {} } });
      if (u.includes('/daily/dates')) return jsonResponse({ code: 0, data: { dates: [] } });
      if (u.includes('/daily')) return jsonResponse({ code: 0, data: { date: '2026-12-28', pool_summary: {}, accounts: [] } });
      return jsonResponse({ code: 0, data: {} });
    }
  });

  // Spy on window.setInterval / clearInterval before boot
  const activeIntervals = new Map();
  const count1sTimers = () => Array.from(activeIntervals.values()).filter((ms) => ms === 1000).length;
  const origSetInterval = h.window.setInterval;
  const origClearInterval = h.window.clearInterval;
  h.window.setInterval = (fn, ms) => {
    const id = origSetInterval(fn, ms);
    activeIntervals.set(id, ms);
    return id;
  };
  h.window.clearInterval = (id) => {
    activeIntervals.delete(id);
    return origClearInterval(id);
  };

  try {
    const makeEl = (tag, attrs) => {
      const el = h.document.createElement(tag);
      for (const [k, v] of Object.entries(attrs || {})) el.setAttribute(k, String(v));
      return el;
    };

    h.setAccountRows([{ id: 201, name: 'prod-key' }]);
    h.boot();
    await wait(140);

    assert.equal(count1sTimers(), 0, 'no 1s alert countdown timer before drawer opens');

    const toolbar = h.document.querySelector('[data-s2p-role="toolbar"]');
    toolbar.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-action': 'sched-panel' }) });
    await wait(120);

    // Active silenced_until started the 1s alert countdown interval
    assert.equal(count1sTimers(), 1, 'alert 1s countdown timer started while drawer is open');

    const schedDrawer = h.document.querySelector('.s2p-aq-drawer-backdrop');
    schedDrawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-alert-jump-tab': '1' }) });
    await wait(120);

    // Expand Top 5 entities on dlv-xss-01
    schedDrawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-alert-h-toggle': 'dlv-xss-01' }) });
    await wait(40);

    // 1. UIUX P1-4: 12x12 crisp SVG chevron replaces ▸
    assert.match(schedDrawer.innerHTML, /s2p-aq-alert-chev[^>]*><svg width="12" height="12"[\s\S]*?<polyline points="9 18 15 12 9 6"\/>/, 'SVG chevron present in 4th tab');
    assert.ok(!schedDrawer.innerHTML.includes('>▸<'), 'legacy triangle glyph ▸ removed');

    // 2. UIUX P2-2: Meta separator span class present
    assert.match(schedDrawer.innerHTML, /class="s2p-aq-alert-meta-sep" aria-hidden="true">·<\/span>/, 'meta separator span present');

    // 3. XSS payloads completely escaped across channel name, masked URL, error_message, and Top 5 entity name/summary
    assert.ok(!schedDrawer.innerHTML.includes('<img src=x'), 'no raw <img in 4th tab HTML');
    assert.ok(!schedDrawer.innerHTML.includes('<script>alert(1)</script>'), 'no raw <script> in 4th tab HTML');
    assert.ok(schedDrawer.innerHTML.includes('&lt;img src=x onerror=alert(1)&gt;'), 'escaped <img present in 4th tab');
    assert.ok(schedDrawer.innerHTML.includes('&lt;script&gt;alert(1)&lt;/script&gt;'), 'escaped <script> present in 4th tab');

    // 4. QA P2: closeSchedPanel() stops alert countdown timer when !settings.mounted (zero idle timer leak)
    schedDrawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-sched-close': '1' }) });
    await wait(40);
    assert.equal(count1sTimers(), 0, 'closeSchedPanel stops 1s alert countdown timer cleanly');
  } finally {
    h.teardown();
    for (const id of activeIntervals.keys()) origClearInterval(id);
  }
});

test('Scenario 30 (R3): Toolbar group capacity summary pill 5 states (critical/warning/healthy/degraded/hidden), Bearer auth on silent prefetch, & 1-click jump to topology band', async () => {
  let overviewPayload = null;
  let overviewShouldFail = false;
  const overviewAuthHeaders = [];

  const h = createHarness({
    fetchImpl: async (url, init = {}) => {
      const u = String(url);
      if (u.includes('/config')) return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0 } });
      if (u.includes('/metrics/batch')) return jsonResponse({ code: 0, data: { window: '1h', data_completeness: { ops_monitoring_enabled: true }, items: {} } });
      if (u.includes('/alerts/config')) return jsonResponse({ code: 0, data: { policy: { enabled: false }, channels: [], runtime: {} } });
      if (u.includes('/scoring/overview')) {
        overviewAuthHeaders.push((init && init.headers && init.headers.Authorization) || '');
        if (overviewShouldFail) return jsonResponse({ code: 500, message: 'boom' }, 500);
        return jsonResponse({ code: 0, data: overviewPayload });
      }
      return jsonResponse({ code: 0, data: {} });
    }
  });

  try {
    const makeEl = (tag, attrs) => {
      const el = h.document.createElement(tag);
      for (const [k, v] of Object.entries(attrs || {})) el.setAttribute(k, String(v));
      return el;
    };

    h.setAccountRows([{ id: 101, name: 'acc-101' }]);

    // State 5: Error / not ready -> hidden
    overviewShouldFail = true;
    h.boot();
    await wait(140);
    const toolbar = h.document.querySelector('[data-s2p-role="toolbar"]');
    assert.ok(!toolbar.innerHTML.includes('data-s2p-grp-open-topology="1"'), 'toolbar pill hidden on error/not-ready');

    // State 1: Critical + SPOF -> highRiskCount = 2
    overviewShouldFail = false;
    overviewPayload = {
      algorithm_version: 'v2',
      mode: 'dry_run',
      groups: [
        { group_key: 'group:1', display_name: 'Claude-Opus-VIP', platform: 'anthropic', risk_level: 'critical', total_accounts: 3, available_accounts: 0, risk_reasons: ['zero_available_accounts'] },
        { group_key: 'group:2', display_name: 'GPT-5-Edge', platform: 'openai', risk_level: 'spof', total_accounts: 2, available_accounts: 1, risk_reasons: ['single_point_of_failure'] },
        { group_key: 'group:3', display_name: 'Gemini-Pool', platform: 'gemini', risk_level: 'healthy', total_accounts: 4, available_accounts: 4, risk_reasons: [] }
      ],
      group_summary: { total_groups: 3, critical_groups: 1, spof_groups: 1, warning_groups: 0, healthy_groups: 1 },
      accounts: []
    };
    toolbar.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-action': 'refresh' }) });
    await wait(120);
    assert.match(toolbar.innerHTML, /s2p-aq-grp-tb-critical/, 'critical toolbar pill class rendered');
    assert.match(toolbar.innerHTML, /全局 2 组容量高危/, 'critical+spof combined count shown');

    // State 2: Warning only
    overviewPayload = {
      algorithm_version: 'v2',
      mode: 'dry_run',
      groups: [
        { group_key: 'group:1', display_name: 'Claude-Warn', platform: 'anthropic', risk_level: 'warning', total_accounts: 4, available_accounts: 2, risk_reasons: ['degraded_accounts_present'] },
        { group_key: 'group:2', display_name: 'OpenAI-OK', platform: 'openai', risk_level: 'healthy', total_accounts: 4, available_accounts: 4, risk_reasons: [] }
      ],
      group_summary: { total_groups: 2, critical_groups: 0, spof_groups: 0, warning_groups: 1, healthy_groups: 1 },
      accounts: []
    };
    toolbar.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-action': 'refresh' }) });
    await wait(120);
    assert.match(toolbar.innerHTML, /s2p-aq-grp-tb-warning/, 'warning toolbar pill class rendered');
    assert.match(toolbar.innerHTML, /全局 1 组容量预警/, 'warning count shown');

    // State 3: Healthy minimal
    overviewPayload = {
      algorithm_version: 'v2',
      mode: 'dry_run',
      groups: [
        { group_key: 'group:1', display_name: 'Pool-A', platform: 'anthropic', risk_level: 'healthy', total_accounts: 4, available_accounts: 4, risk_reasons: [] },
        { group_key: 'group:2', display_name: 'Pool-B', platform: 'openai', risk_level: 'healthy', total_accounts: 4, available_accounts: 4, risk_reasons: [] }
      ],
      group_summary: { total_groups: 2, critical_groups: 0, spof_groups: 0, warning_groups: 0, healthy_groups: 2 },
      accounts: []
    };
    toolbar.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-action': 'refresh' }) });
    await wait(120);
    assert.match(toolbar.innerHTML, /s2p-aq-grp-tb-healthy/, 'healthy toolbar pill class rendered');
    assert.match(toolbar.innerHTML, /2 组健康/, 'healthy group count shown');

    // State 4: Degraded with 0 highRisk/warning
    overviewPayload = {
      algorithm_version: 'v2',
      mode: 'dry_run',
      group_topology_degraded: true,
      group_topology_warning: '分组元数据查询超时，按平台降级聚合',
      groups: [
        { group_key: 'platform:anthropic', display_name: 'Platform:anthropic', platform: 'anthropic', is_platform_fallback: true, risk_level: 'healthy', total_accounts: 3, available_accounts: 3, risk_reasons: [] }
      ],
      group_summary: { total_groups: 1, critical_groups: 0, spof_groups: 0, warning_groups: 0, healthy_groups: 1 },
      accounts: []
    };
    toolbar.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-action': 'refresh' }) });
    await wait(120);
    assert.match(toolbar.innerHTML, /s2p-aq-grp-tb-degraded/, 'degraded toolbar pill class rendered');
    assert.match(toolbar.innerHTML, /分组拓扑降级/, 'degraded label shown');

    // 1-click jump from toolbar pill -> opens drawer on overview tab, expands topology, triggers imperative scroll+flash once
    h.document._lastScrolledBandId = null;
    toolbar.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-grp-open-topology': '1' }) });
    await wait(120);
    const schedDrawer = h.document.querySelector('.s2p-aq-drawer-backdrop');
    assert.ok(schedDrawer, 'drawer opened on 1-click toolbar jump');
    assert.equal(h.document._lastScrolledBandId, 's2p-grp-topology-band', 'topology band scrolled imperatively on jump');
    assert.match(schedDrawer.innerHTML, /aria-selected="true"[^>]*data-s2p-sched-tab="overview"/, 'overview tab active after 1-click jump');
    assert.match(schedDrawer.innerHTML, /id="s2p-grp-topology-band"[^>]*data-s2p-grp-collapsed="0"/, 'topology band expanded with isolated data-s2p-grp-collapsed attribute');
    assert.ok(!schedDrawer.innerHTML.includes('data-collapsed='), 'zero bare data-collapsed attribute');
    // Collapsing band must NOT bake or replay s2p-aq-grp-band-flash
    schedDrawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-grp-toggle-band': '1' }) });
    await wait(30);
    assert.match(schedDrawer.innerHTML, /id="s2p-grp-topology-band"[^>]*data-s2p-grp-collapsed="1"/, 'topology band collapsed cleanly');
    assert.ok(!schedDrawer.innerHTML.includes('s2p-aq-grp-band-flash'), 'collapsed/re-rendered band never replays flash class');

    // QA P1-1 / UIUX F1: EVERY /scoring/overview call (including silent toolbar prefetch) carries Bearer auth
    assert.ok(overviewAuthHeaders.length >= 5, 'multiple /scoring/overview calls captured');
    for (const authHdr of overviewAuthHeaders) {
      assert.equal(authHdr, 'Bearer test-admin-jwt', 'Authorization Bearer header MUST be present on every /scoring/overview request');
    }
  } finally {
    h.teardown();
  }
});

test('Scenario 31 (R3): Topology >6 smart collapse, deterministic sorting, only-abnormal toggle, & bidirectional group filter + search intersection', async () => {
  const groups = [
    { group_key: 'group:10', display_name: 'Healthy-Z', platform: 'openai', risk_level: 'healthy', total_accounts: 5, available_accounts: 5, tier_distribution: { T1: 3, T2: 2 }, cb_max_allowed: 2, cb_active_count: 0, cb_remaining_slots: 2, account_ids: [201] },
    { group_key: 'group:11', display_name: 'Healthy-A', platform: 'anthropic', risk_level: 'healthy', total_accounts: 4, available_accounts: 4, tier_distribution: { T1: 2, T2: 2 }, cb_max_allowed: 2, cb_active_count: 0, cb_remaining_slots: 2, account_ids: [202] },
    { group_key: 'group:12', display_name: 'Healthy-B', platform: 'anthropic', risk_level: 'healthy', total_accounts: 4, available_accounts: 4, tier_distribution: { T1: 2, T2: 2 }, cb_max_allowed: 2, cb_active_count: 0, cb_remaining_slots: 2, account_ids: [203] },
    { group_key: 'group:13', display_name: 'Healthy-C', platform: 'gemini', risk_level: 'healthy', total_accounts: 4, available_accounts: 4, tier_distribution: { T1: 2, T2: 2 }, cb_max_allowed: 2, cb_active_count: 0, cb_remaining_slots: 2, account_ids: [204] },
    { group_key: 'group:14', display_name: 'Healthy-D', platform: 'gemini', risk_level: 'healthy', total_accounts: 4, available_accounts: 4, tier_distribution: { T1: 2, T2: 2 }, cb_max_allowed: 2, cb_active_count: 0, cb_remaining_slots: 2, account_ids: [205] },
    { group_key: 'group:15', display_name: 'Healthy-E', platform: 'openai', risk_level: 'healthy', total_accounts: 4, available_accounts: 4, tier_distribution: { T1: 2, T2: 2 }, cb_max_allowed: 2, cb_active_count: 0, cb_remaining_slots: 2, account_ids: [206] },
    { group_key: 'group:2', display_name: 'Warning-Pool', platform: 'anthropic', risk_level: 'warning', rate_multiplier: 1.5, total_accounts: 4, available_accounts: 2, tier_distribution: { T1: 1, T4: 1, T5: 2 }, cb_max_allowed: 2, cb_active_count: 2, cb_remaining_slots: 0, cb_cap_reached: true, cb_confirming_count: 1, risk_reasons: ['cb_headroom_exhausted'], account_ids: [103] },
    { group_key: 'group:1', display_name: 'Critical-VIP', platform: 'anthropic', risk_level: 'critical', rate_multiplier: 2.0, total_accounts: 3, available_accounts: 0, tier_distribution: { T6: 3 }, cb_max_allowed: 1, cb_active_count: 1, cb_remaining_slots: 0, cb_cap_reached: true, risk_reasons: ['zero_available_accounts', 'cb_headroom_exhausted'], account_ids: [101, 102] },
    { group_key: 'group:3', display_name: 'SPOF-Edge', platform: 'openai', risk_level: 'spof', total_accounts: 2, available_accounts: 1, tier_distribution: { T1: 1, T5: 1 }, cb_max_allowed: 1, cb_active_count: 1, cb_remaining_slots: 0, blackout_protected: true, risk_reasons: ['single_point_of_failure', 'blackout_floor_reached'], account_ids: [104] }
  ];

  const accounts = [
    { account_id: 101, name: 'claude-vip-alpha', platform: 'anthropic', current_priority: 1, projected_priority: 10, priority_delta: 9, dynamic_score: 45, hysteresis_status: 'steady', group_ids: [1], group_keys: ['group:1'], group_names: ['Critical-VIP'], pinned: false },
    { account_id: 102, name: 'claude-vip-beta', platform: 'anthropic', current_priority: 10, projected_priority: 10, priority_delta: 0, dynamic_score: 52, hysteresis_status: 'steady', group_ids: [1], group_keys: ['group:1'], group_names: ['Critical-VIP'], pinned: false },
    { account_id: 103, name: 'claude-warn-01', platform: 'anthropic', current_priority: 10, projected_priority: 50, priority_delta: 40, dynamic_score: 61, hysteresis_status: 'steady', group_ids: [2], group_keys: ['group:2'], group_names: ['Warning-Pool'], pinned: false },
    { account_id: 201, name: 'openai-healthy-z', platform: 'openai', current_priority: 1, projected_priority: 1, priority_delta: 0, dynamic_score: 94, hysteresis_status: 'steady', group_ids: [10], group_keys: ['group:10'], group_names: ['Healthy-Z'], pinned: false }
  ];

  const h = createHarness({
    fetchImpl: async (url) => {
      const u = String(url);
      if (u.includes('/config')) return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0 } });
      if (u.includes('/metrics/batch')) return jsonResponse({ code: 0, data: { window: '1h', data_completeness: { ops_monitoring_enabled: true }, items: {} } });
      if (u.includes('/alerts/config')) return jsonResponse({ code: 0, data: { policy: { enabled: false }, channels: [], runtime: {} } });
      if (u.includes('/scoring/overview')) {
        return jsonResponse({
          code: 0,
          data: {
            algorithm_version: 'v2',
            mode: 'dry_run',
            groups,
            summary: { total_accounts: 4, pending_changes_count: 2, promote_count: 0, demote_count: 2, pinned_count: 0, avg_dynamic_score: 63 },
            accounts
          }
        });
      }
      return jsonResponse({ code: 0, data: {} });
    }
  });

  try {
    const makeEl = (tag, attrs) => {
      const el = h.document.createElement(tag);
      for (const [k, v] of Object.entries(attrs || {})) el.setAttribute(k, String(v));
      return el;
    };

    h.setAccountRows([{ id: 101, name: 'claude-vip-alpha' }]);
    h.boot();
    await wait(120);

    const toolbar = h.document.querySelector('[data-s2p-role="toolbar"]');
    toolbar.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-grp-open-topology': '1' }) });
    await wait(120);

    const schedDrawer = h.document.querySelector('.s2p-aq-drawer-backdrop');

    // 1. Deterministic ordering: critical < spof < warning < healthy
    const idxCrit = schedDrawer.innerHTML.indexOf('Critical-VIP');
    const idxSpof = schedDrawer.innerHTML.indexOf('SPOF-Edge');
    const idxWarn = schedDrawer.innerHTML.indexOf('Warning-Pool');
    const idxHealthyA = schedDrawer.innerHTML.indexOf('Healthy-A');
    assert.ok(idxCrit > 0 && idxCrit < idxSpof && idxSpof < idxWarn && idxWarn < idxHealthyA, 'cards sorted critical -> spof -> warning -> healthy');

    // 2. Smart >6 collapse: 3 abnormal + 3 healthy visible, 3 remaining healthy collapsed
    assert.match(schedDrawer.innerHTML, /展开其余 3 个健康组/, 'collapses remaining 3 healthy groups beyond 6');
    const bandSliceBefore = schedDrawer.innerHTML.split('data-s2p-sched-search-bar="overview"')[0];
    assert.ok(!bandSliceBefore.includes('data-s2p-grp-select="group:10"'), 'Healthy-Z (6th healthy) collapsed initially in topology band');
    assert.match(schedDrawer.innerHTML, /组内无可用账号（黑洞）/, 'machine risk_reason code mapped to Chinese label');
    assert.match(schedDrawer.innerHTML, /2\.0×/, 'rate_multiplier rendered as mono badge');

    // Expand remaining healthy groups
    schedDrawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-grp-toggle-more': '1' }) });
    await wait(30);
    const bandSliceAfter = schedDrawer.innerHTML.split('data-s2p-sched-search-bar="overview"')[0];
    assert.ok(bandSliceAfter.includes('data-s2p-grp-select="group:10"'), 'Healthy-Z visible in topology band after expand');
    assert.match(schedDrawer.innerHTML, /收起其余 3 个健康组/, 'expand button toggles to collapse label');

    // 3. Toggle only-abnormal
    schedDrawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-grp-only-abnormal': '1' }) });
    await wait(30);
    const bandSliceAbn = schedDrawer.innerHTML.split('data-s2p-sched-search-bar="overview"')[0];
    assert.ok(bandSliceAbn.includes('data-s2p-grp-select="group:1"'), 'abnormal card stays visible');
    assert.ok(!bandSliceAbn.includes('data-s2p-grp-select="group:11"'), 'healthy cards hidden in only-abnormal mode');
    schedDrawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-grp-only-abnormal': '1' }) });
    await wait(30);

    // 4. Bidirectional group filter + search intersection
    schedDrawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-grp-select': 'group:1' }) });
    await wait(30);
    assert.match(schedDrawer.innerHTML, /已筛选分组：[\s\S]*Critical-VIP[\s\S]*\(2 \/ 2\)/, 'active filter chip shows group name and (2 / 2)');
    assert.ok(schedDrawer.innerHTML.includes('claude-vip-alpha') && schedDrawer.innerHTML.includes('claude-vip-beta'), 'group accounts shown');
    assert.ok(!schedDrawer.innerHTML.includes('claude-warn-01'), 'non-group accounts filtered out');

    // Combine with search query -> narrow to 1
    const searchInp = schedDrawer.querySelector('[data-s2p-sched-search="overview"]');
    searchInp.value = 'alpha';
    schedDrawer.dispatchEvent({ type: 'input', target: searchInp });
    await wait(30);
    const resultsEl = schedDrawer.querySelector('[data-s2p-sched-results="overview"]');
    assert.ok(resultsEl.innerHTML.includes('claude-vip-alpha'), 'intersection matches alpha');
    assert.ok(!resultsEl.innerHTML.includes('claude-vip-beta'), 'intersection excludes beta');

    // Empty intersection -> dual reset buttons
    searchInp.value = 'nonexistent-xyz';
    schedDrawer.dispatchEvent({ type: 'input', target: searchInp });
    await wait(30);
    assert.match(resultsEl.innerHTML, /当前分组与搜索条件下无匹配账号/, 'empty intersection message shown');
    assert.match(resultsEl.innerHTML, /data-s2p-grp-clear-filter="1"/, 'clear group filter button shown');
    assert.match(resultsEl.innerHTML, /data-s2p-grp-reset-all-filters="1"/, 'reset all filters button shown');

    // Click reset all filters -> restores all 4 accounts
    schedDrawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-grp-reset-all-filters': '1' }) });
    await wait(30);
    assert.ok(schedDrawer.innerHTML.includes('claude-warn-01') && schedDrawer.innerHTML.includes('openai-healthy-z'), 'all accounts restored after reset all');
  } finally {
    h.teardown();
  }
});

test('Scenario 32 (R3): Engine v1 hides T1-T6/CB, concurrency_known=false hides concurrency, degraded banner non-blocking, & XSS escapeHtml defense (incl. single/double quote attrs)', async () => {
  const xssName = '<img src=x onerror=alert(1)>"\' onmouseover="alert(1)';
  const xssReason = '<script>alert(2)</script>"\' onclick="alert(2)" 异常说明';
  const xssWarn = '<svg onload=alert(3)>降级原因';

  const h = createHarness({
    fetchImpl: async (url) => {
      const u = String(url);
      if (u.includes('/config')) return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0 } });
      if (u.includes('/metrics/batch')) return jsonResponse({ code: 0, data: { window: '1h', data_completeness: { ops_monitoring_enabled: true }, items: {} } });
      if (u.includes('/alerts/config')) return jsonResponse({ code: 0, data: { policy: { enabled: false }, channels: [], runtime: {} } });
      if (u.includes('/scoring/overview')) {
        return jsonResponse({
          code: 0,
          data: {
            algorithm_version: 'v1',
            mode: 'dry_run',
            group_topology_degraded: true,
            group_topology_warning: xssWarn,
            groups: [
              {
                group_key: 'group:77',
                display_name: xssName,
                platform: 'anthropic',
                risk_level: 'warning',
                total_accounts: 3,
                available_accounts: 2,
                concurrency_known: false,
                total_concurrency: 0,
                available_concurrency: 0,
                tier_distribution: { T1: 2, T4: 1 },
                cb_max_allowed: 1,
                cb_active_count: 0,
                risk_reasons: [xssReason],
                account_ids: [301]
              }
            ],
            accounts: [
              {
                account_id: 301,
                name: 'v1-acc-01',
                platform: 'anthropic',
                current_priority: 10,
                projected_priority: 10,
                priority_delta: 0,
                dynamic_score: 82,
                hysteresis_status: 'steady',
                group_ids: [77],
                group_keys: ['group:77'],
                group_names: [xssName],
                pinned: false
              }
            ]
          }
        });
      }
      return jsonResponse({ code: 0, data: {} });
    }
  });

  try {
    const makeEl = (tag, attrs) => {
      const el = h.document.createElement(tag);
      for (const [k, v] of Object.entries(attrs || {})) el.setAttribute(k, String(v));
      return el;
    };

    h.setAccountRows([{ id: 301, name: 'v1-acc-01' }]);
    h.boot();
    await wait(120);

    const toolbar = h.document.querySelector('[data-s2p-role="toolbar"]');
    toolbar.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-grp-open-topology': '1' }) });
    await wait(120);

    const schedDrawer = h.document.querySelector('.s2p-aq-drawer-backdrop');
    const html = schedDrawer.innerHTML;

    // 1. Engine v1 strictly hides T1-T6 tier bar and CB headroom zone, shows v1 pill
    assert.match(html, /v1 兼容模式/, 'v1 compatibility badge rendered');
    assert.ok(!html.includes('data-s2p-grp-tier-zone="1"'), 'T1-T6 stacked bar strictly hidden in v1');
    assert.ok(!html.includes('data-s2p-grp-cb-zone="1"'), 'CB headroom zone strictly hidden in v1');

    // 2. concurrency_known=false strictly hides concurrency metric & mini bar
    assert.ok(!html.includes('data-s2p-grp-concurrency="1"'), 'concurrency row hidden when concurrency_known=false');
    assert.ok(!html.includes('并发余量'), 'no fake 并发余量 rendered');

    // 3. Degraded banner shown without blocking accounts table or Pin button
    assert.ok(html.includes('data-s2p-grp-degraded-banner="1"'), 'degraded banner rendered');
    assert.ok(html.includes('v1-acc-01'), 'account table remains completely usable under degraded topology');
    assert.ok(html.includes('data-s2p-grp-pin-id="301"'), 'Pin button remains usable under degraded topology');

    // 4. 100% XSS sanitization across group name, risk_reasons, degraded warning, and row tags (including single/double quote attribute breakout)
    assert.ok(!html.includes('<img src=x'), 'no raw <img XSS payload');
    assert.ok(!html.includes('<script>alert(2)</script>'), 'no raw <script> XSS payload');
    assert.ok(!html.includes('<svg onload=alert(3)>'), 'no raw <svg onload> XSS payload');
    assert.ok(!html.includes('onmouseover="alert(1)'), 'no unescaped double-quote attribute injection in title/aria-label');
    assert.ok(!html.includes('onclick="alert(2)'), 'no unescaped onclick attribute injection in risk reason title');
    assert.ok(html.includes('&lt;img src=x onerror=alert(1)&gt;&quot;&#39; onmouseover=&quot;alert(1)'), 'escaped single & double quotes present in HTML/attrs');
    assert.ok(html.includes('&lt;script&gt;alert(2)&lt;/script&gt;&quot;&#39; onclick=&quot;alert(2)&quot; 异常说明'), 'escaped risk reason with quotes present');
    assert.ok(html.includes('&lt;svg onload=alert(3)&gt;降级原因'), 'escaped degraded reason present');
  } finally {
    h.teardown();
  }
});

test('Scenario 33 (R3): Inline row group tags (<=2, >2 +N overflow, ungrouped dashed fallback) & click-to-filter linkage', async () => {
  const h = createHarness({
    fetchImpl: async (url) => {
      const u = String(url);
      if (u.includes('/config')) return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0 } });
      if (u.includes('/metrics/batch')) return jsonResponse({ code: 0, data: { window: '1h', data_completeness: { ops_monitoring_enabled: true }, items: {} } });
      if (u.includes('/alerts/config')) return jsonResponse({ code: 0, data: { policy: { enabled: false }, channels: [], runtime: {} } });
      if (u.includes('/scoring/overview')) {
        return jsonResponse({
          code: 0,
          data: {
            algorithm_version: 'v2',
            mode: 'dry_run',
            groups: [
              { group_key: 'group:1', display_name: 'Grp-One', platform: 'anthropic', risk_level: 'healthy', total_accounts: 2, available_accounts: 2, account_ids: [401, 402] },
              { group_key: 'group:2', display_name: 'Grp-Two', platform: 'anthropic', risk_level: 'healthy', total_accounts: 1, available_accounts: 1, account_ids: [402] },
              { group_key: 'platform:openai', display_name: 'Platform:openai', platform: 'openai', is_platform_fallback: true, risk_level: 'healthy', total_accounts: 1, available_accounts: 1, account_ids: [403] }
            ],
            accounts: [
              { account_id: 401, name: 'acc-single', platform: 'anthropic', current_priority: 1, projected_priority: 1, priority_delta: 0, dynamic_score: 90, hysteresis_status: 'steady', group_ids: [1], group_keys: ['group:1'], group_names: ['Grp-One'], pinned: false },
              { account_id: 402, name: 'acc-quad', platform: 'anthropic', current_priority: 10, projected_priority: 10, priority_delta: 0, dynamic_score: 85, hysteresis_status: 'steady', group_ids: [1, 2, 3, 4], group_keys: ['group:1', 'group:2', 'group:3', 'group:4'], group_names: ['Grp-One', 'Grp-Two', 'Grp-Three', 'Grp-Four'], pinned: false },
              { account_id: 403, name: 'acc-ungrouped', platform: 'openai', current_priority: 50, projected_priority: 50, priority_delta: 0, dynamic_score: 76, hysteresis_status: 'steady', group_ids: [], group_keys: ['platform:openai'], group_names: [], pinned: false }
            ]
          }
        });
      }
      return jsonResponse({ code: 0, data: {} });
    }
  });

  try {
    const makeEl = (tag, attrs) => {
      const el = h.document.createElement(tag);
      for (const [k, v] of Object.entries(attrs || {})) el.setAttribute(k, String(v));
      return el;
    };

    h.setAccountRows([{ id: 401, name: 'acc-single' }]);
    h.boot();
    await wait(120);

    const toolbar = h.document.querySelector('[data-s2p-role="toolbar"]');
    toolbar.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-grp-open-topology': '1' }) });
    await wait(120);

    const schedDrawer = h.document.querySelector('.s2p-aq-drawer-backdrop');
    assert.match(schedDrawer.innerHTML, /账号 \/ 平台 \/ 分组/, '7-col table header includes 分组');
    assert.match(schedDrawer.innerHTML, /s2p-aq-grp-row-tag-more[^>]*>\+2<\/span>/, '4 groups collapse to 2 tags + +2 overflow badge');
    assert.ok(!schedDrawer.innerHTML.includes('>Grp-Three<'), '3rd group not rendered inline as 3rd button');
    assert.match(schedDrawer.innerHTML, /s2p-aq-grp-row-tag-fallback[^>]*>未分组<\/button>/, 'ungrouped account renders dashed 未分组 fallback tag');

    // Click inline group tag -> filters table & activates topology card
    schedDrawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-grp-select': 'group:2' }) });
    await wait(30);
    assert.ok(schedDrawer.innerHTML.includes('acc-quad'), 'group:2 account kept');
    assert.ok(!schedDrawer.innerHTML.includes('acc-single'), 'non-group:2 account filtered out');
    assert.ok(!schedDrawer.innerHTML.includes('acc-ungrouped'), 'ungrouped account filtered out');
    assert.match(schedDrawer.innerHTML, /已筛选分组：[\s\S]*Grp-Two/, 'active filter chip synced from inline tag click');
  } finally {
    h.teardown();
  }
});

test('Scenario 34 (R3): Inline Pin/Unpin calls atomic POST /scheduling/pin with Bearer auth (never PUT /config), loading dedupe lock, success sync + toast, 500/404/401/400 rollback + error toast, & soft-deleted boundary', async () => {
  const pinCalls = [];
  const pinAuthHeaders = [];
  const putConfigCalls = [];
  let pinMode = 'slow_ok'; // 'slow_ok' | 'fail500' | 'fail404' | 'fail401' | 'fail400'
  let resolveSlowPin = null;
  let currentPinnedIds = [503];

  const buildOverview = () => ({
    algorithm_version: 'v2',
    mode: 'auto',
    auto_apply_ready: true,
    groups: [
      { group_key: 'group:1', display_name: 'Prod-Pool', platform: 'anthropic', risk_level: 'healthy', total_accounts: 3, available_accounts: 3, account_ids: [501, 502, 503] }
    ],
    summary: { total_accounts: 3, pending_changes_count: 1, promote_count: 1, demote_count: 0, pinned_count: currentPinnedIds.length, avg_dynamic_score: 88 },
    accounts: [
      { account_id: 501, name: 'Claude-Pro-01', platform: 'anthropic', current_priority: 10, projected_priority: 1, priority_delta: -9, dynamic_score: 92, hysteresis_status: currentPinnedIds.includes(501) ? 'pinned' : 'steady', group_ids: [1], group_keys: ['group:1'], group_names: ['Prod-Pool'], pinned: currentPinnedIds.includes(501) },
      { account_id: 502, name: 'Deleted-Unpinned', platform: 'anthropic', is_deleted: true, status: 'deleted', current_priority: 50, projected_priority: 50, priority_delta: 0, dynamic_score: 0, hysteresis_status: 'steady', group_ids: [1], group_keys: ['group:1'], group_names: ['Prod-Pool'], pinned: false },
      { account_id: 503, name: 'Deleted-Pinned', platform: 'anthropic', is_deleted: true, status: 'deleted', current_priority: 10, projected_priority: 10, priority_delta: 0, dynamic_score: 0, hysteresis_status: currentPinnedIds.includes(503) ? 'pinned' : 'steady', group_ids: [1], group_keys: ['group:1'], group_names: ['Prod-Pool'], pinned: currentPinnedIds.includes(503) }
    ]
  });

  const h = createHarness({
    fetchImpl: async (url, init = {}) => {
      const u = String(url);
      const method = String(init.method || 'GET').toUpperCase();
      if (u.includes('/config') && method === 'PUT') {
        putConfigCalls.push(JSON.parse(init.body || '{}'));
        return jsonResponse({ code: 0, data: {} });
      }
      if (u.includes('/config')) {
        return jsonResponse({
          code: 0,
          data: {
            default_window: '1h',
            auto_refresh_seconds: 0,
            scoring: { enabled: true, scheduling: { mode: 'auto', pinned_account_ids: currentPinnedIds.slice() } }
          }
        });
      }
      if (u.includes('/metrics/batch')) return jsonResponse({ code: 0, data: { window: '1h', data_completeness: { ops_monitoring_enabled: true }, items: {} } });
      if (u.includes('/alerts/config')) return jsonResponse({ code: 0, data: { policy: { enabled: false }, channels: [], runtime: {} } });
      if (u.includes('/scoring/overview')) return jsonResponse({ code: 0, data: buildOverview() });
      if (u.includes('/scheduling/pin') && method === 'POST') {
        const body = JSON.parse(init.body || '{}');
        pinCalls.push(body);
        pinAuthHeaders.push((init && init.headers && init.headers.Authorization) || '');
        if (pinMode === 'slow_ok') {
          return new Promise((resolve) => {
            resolveSlowPin = () => {
              if (body.pinned) {
                if (!currentPinnedIds.includes(body.account_id)) currentPinnedIds.push(body.account_id);
              } else {
                currentPinnedIds = currentPinnedIds.filter((id) => id !== body.account_id);
              }
              resolve(jsonResponse({
                code: 0,
                data: {
                  account_id: body.account_id,
                  pinned: !!body.pinned,
                  config_version: 2,
                  changed: true,
                  pinned_account_ids: currentPinnedIds.slice(),
                  pinned_count: currentPinnedIds.length,
                  scheduling_mode: 'auto',
                  updated_at: '2026-12-28T09:30:00Z'
                }
              }));
            };
          });
        }
        if (pinMode === 'fail404') {
          return jsonResponse({ code: 404, reason: 'ACCOUNT_NOT_FOUND', message: 'account not found <svg onload=alert(4)>' }, 404);
        }
        if (pinMode === 'fail401') {
          return jsonResponse({ code: 401, reason: 'AUTH_REQUIRED', message: 'unauthorized' }, 401);
        }
        if (pinMode === 'fail400') {
          return jsonResponse({ code: 400, reason: 'INVALID_ARGUMENT', message: 'pinned_account_ids 超出 500 上限' }, 400);
        }
        return jsonResponse({ code: 500, message: '磁盘写入失败 <img src=x onerror=alert(9)>' }, 500);
      }
      return jsonResponse({ code: 0, data: {} });
    }
  });

  try {
    const makeEl = (tag, attrs) => {
      const el = h.document.createElement(tag);
      for (const [k, v] of Object.entries(attrs || {})) el.setAttribute(k, String(v));
      return el;
    };

    h.setAccountRows([{ id: 501, name: 'Claude-Pro-01' }]);
    h.boot();
    await wait(120);

    const toolbar = h.document.querySelector('[data-s2p-role="toolbar"]');
    toolbar.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-grp-open-topology': '1' }) });
    await wait(120);

    const schedDrawer = h.document.querySelector('.s2p-aq-drawer-backdrop');

    // 1. Soft-deleted boundary: #502 (deleted & unpinned) disabled; #503 (deleted & pinned) clickable
    assert.match(schedDrawer.innerHTML, /data-s2p-grp-pin-id="502"[^>]*disabled/, 'soft-deleted unpinned account button is disabled');
    assert.doesNotMatch(schedDrawer.innerHTML, /data-s2p-grp-pin-id="503"[^>]*disabled/, 'soft-deleted pinned account button remains clickable to unpin');

    // 2. Click Pin on #501 twice rapidly -> dedupe lock sends only 1 POST /scheduling/pin & shows loading spinner
    const pin501Btn = makeEl('button', { 'data-s2p-grp-pin-id': '501', 'data-s2p-grp-pinned': '0', 'data-s2p-grp-pin-name': 'Claude-Pro-01' });
    schedDrawer.dispatchEvent({ type: 'click', target: pin501Btn });
    schedDrawer.dispatchEvent({ type: 'click', target: pin501Btn });
    await wait(25);
    assert.equal(pinCalls.length, 1, 'loading dedupe lock prevents duplicate concurrent POST /scheduling/pin');
    assert.deepEqual(pinCalls[0], { account_id: 501, pinned: true }, 'legacy config has no version');
    assert.equal(putConfigCalls.length, 0, 'NEVER calls PUT /config for Pin');
    assert.match(schedDrawer.innerHTML, /s2p-aq-grp-pin-btn-loading[^>]*data-s2p-grp-pin-id="501"[\s\S]*处理中/, 'loading state renders spinner + 处理中');

    // Resolve Pin success -> syncs row button, KPI pinned count, & shows ok toast
    resolveSlowPin();
    await wait(80);
    assert.match(schedDrawer.innerHTML, /s2p-aq-grp-pin-btn-active[^>]*data-s2p-grp-pin-id="501"[^>]*data-s2p-grp-pinned="1"/, '#501 updated to active pinned state');
    assert.match(schedDrawer.innerHTML, /固定保护 2/, 'KPI pinned_count updated to 2');
    assert.match(schedDrawer.innerHTML, /s2p-aq-grp-toast-ok[\s\S]*已固定「Claude-Pro-01」/, 'success toast shown inside drawer');
    assert.equal(putConfigCalls.length, 0, 'still zero PUT /config calls after Pin');

    // 3. Failure rollback on Unpin #501 (500, 404, 400, 401) -> reverts button to pinned=1 + shows escaped error toast
    pinMode = 'fail500';
    const unpin501Btn = makeEl('button', { 'data-s2p-grp-pin-id': '501', 'data-s2p-grp-pinned': '1', 'data-s2p-grp-pin-name': 'Claude-Pro-01' });
    schedDrawer.dispatchEvent({ type: 'click', target: unpin501Btn });
    await wait(80);
    assert.equal(pinCalls.length, 2, 'second atomic POST /scheduling/pin issued');
    assert.deepEqual(pinCalls[1], { account_id: 501, expected_config_version: 2, pinned: false }, 'unpin sends pinned:false');
    assert.match(schedDrawer.innerHTML, /s2p-aq-grp-pin-btn-active[^>]*data-s2p-grp-pin-id="501"[^>]*data-s2p-grp-pinned="1"/, 'failed 500 unpin strictly rolled back to pinned=1');
    assert.match(schedDrawer.innerHTML, /s2p-aq-grp-toast-err[\s\S]*Pin 操作失败：磁盘写入失败 &lt;img src=x onerror=alert\(9\)&gt;/, '500 error toast shown with XSS-escaped message');
    assert.ok(!schedDrawer.innerHTML.includes('<img src=x onerror=alert(9)>'), 'error toast message XSS escaped');

    // 404 error -> does NOT permanently unmount plugin; shows escaped toast & rolls back
    pinMode = 'fail404';
    schedDrawer.dispatchEvent({ type: 'click', target: unpin501Btn });
    await wait(80);
    assert.ok(h.document.querySelector('[data-s2p-role="toolbar"]'), '404 on Pin never triggers teardownPermanent');
    assert.match(schedDrawer.innerHTML, /s2p-aq-grp-pin-btn-active[^>]*data-s2p-grp-pin-id="501"[^>]*data-s2p-grp-pinned="1"/, '404 unpin strictly rolled back to pinned=1');
    assert.match(schedDrawer.innerHTML, /s2p-aq-grp-toast-err[\s\S]*account not found &lt;svg onload=alert\(4\)&gt;/, '404 error toast escaped');

    // 400 validation error -> rolls back & shows error toast
    pinMode = 'fail400';
    schedDrawer.dispatchEvent({ type: 'click', target: unpin501Btn });
    await wait(80);
    assert.match(schedDrawer.innerHTML, /s2p-aq-grp-pin-btn-active[^>]*data-s2p-grp-pin-id="501"[^>]*data-s2p-grp-pinned="1"/, '400 unpin strictly rolled back to pinned=1');
    assert.match(schedDrawer.innerHTML, /s2p-aq-grp-toast-err[\s\S]*pinned_account_ids 超出 500 上限/, '400 error toast shown');

    // 401 auth error -> friendly Chinese session expired message & rolls back
    pinMode = 'fail401';
    schedDrawer.dispatchEvent({ type: 'click', target: unpin501Btn });
    await wait(80);
    assert.match(schedDrawer.innerHTML, /s2p-aq-grp-pin-btn-active[^>]*data-s2p-grp-pin-id="501"[^>]*data-s2p-grp-pinned="1"/, '401 unpin strictly rolled back to pinned=1');
    assert.match(schedDrawer.innerHTML, /s2p-aq-grp-toast-err[\s\S]*管理员会话已过期，请刷新页面重新登录/, '401 error toast shows friendly Chinese message');

    // Every POST /scheduling/pin call carried Bearer auth & zero PUT /config calls
    assert.equal(pinAuthHeaders.length, 5, '5 Pin requests recorded');
    for (const authHdr of pinAuthHeaders) {
      assert.equal(authHdr, 'Bearer test-admin-jwt', 'Authorization Bearer header MUST be present on every POST /scheduling/pin request');
    }
    assert.equal(putConfigCalls.length, 0, 'NEVER calls PUT /config even across errors');
  } finally {
    h.teardown();
  }
});

test('Scenario 35 (R3): Legacy backend with groups:undefined degrades gracefully, blackout floor copy prioritized, & group-only empty state omits redundant reset-all button', async () => {
  let stage = 'legacy'; // 'legacy' | 'blackout_empty'
  const h = createHarness({
    fetchImpl: async (url) => {
      const u = String(url);
      if (u.includes('/config')) return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0 } });
      if (u.includes('/metrics/batch')) return jsonResponse({ code: 0, data: { window: '1h', data_completeness: { ops_monitoring_enabled: true }, items: {} } });
      if (u.includes('/alerts/config')) return jsonResponse({ code: 0, data: { policy: { enabled: false }, channels: [], runtime: {} } });
      if (u.includes('/scoring/overview')) {
        if (stage === 'legacy') {
          return jsonResponse({
            code: 0,
            data: {
              algorithm_version: 'v2',
              mode: 'dry_run',
              // groups intentionally omitted (undefined)
              summary: { total_accounts: 1, pending_changes_count: 0, promote_count: 0, demote_count: 0, pinned_count: 0, avg_dynamic_score: 80 },
              accounts: [
                { account_id: 601, name: 'legacy-acc-01', platform: 'anthropic', current_priority: 10, projected_priority: 10, priority_delta: 0, dynamic_score: 80, hysteresis_status: 'steady', pinned: false }
              ]
            }
          });
        }
        return jsonResponse({
          code: 0,
          data: {
            algorithm_version: 'v2',
            mode: 'dry_run',
            groups: [
              {
                group_key: 'group:88',
                display_name: 'Floor-Protected-Group',
                platform: 'anthropic',
                risk_level: 'spof',
                total_accounts: 1,
                available_accounts: 1,
                cb_max_allowed: 1,
                cb_active_count: 0,
                cb_remaining_slots: 0,
                cb_cap_reached: false,
                blackout_protected: true,
                risk_reasons: ['single_point_of_failure', 'blackout_floor_reached'],
                account_ids: [999] // no matching account in accounts[] to trigger group-only empty table
              }
            ],
            accounts: [
              { account_id: 601, name: 'other-acc', platform: 'openai', current_priority: 10, projected_priority: 10, priority_delta: 0, dynamic_score: 80, hysteresis_status: 'steady', group_ids: [1], group_keys: ['group:1'], group_names: ['Other'], pinned: false }
            ]
          }
        });
      }
      return jsonResponse({ code: 0, data: {} });
    }
  });

  try {
    const makeEl = (tag, attrs) => {
      const el = h.document.createElement(tag);
      for (const [k, v] of Object.entries(attrs || {})) el.setAttribute(k, String(v));
      return el;
    };

    h.setAccountRows([{ id: 601, name: 'legacy-acc-01' }]);
    h.boot();
    await wait(120);

    // 1. Legacy groups:undefined -> toolbar pill hidden, drawer renders calm empty state without throwing
    const toolbar = h.document.querySelector('[data-s2p-role="toolbar"]');
    assert.ok(!toolbar.innerHTML.includes('data-s2p-grp-open-topology="1"'), 'toolbar pill hidden when groups is undefined');
    toolbar.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-action': 'sched-panel' }) });
    await wait(100);
    const schedDrawer = h.document.querySelector('.s2p-aq-drawer-backdrop');
    schedDrawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-sched-tab': 'overview' }) });
    await wait(120);
    assert.match(schedDrawer.innerHTML, /data-s2p-grp-empty="1"/, 'calm empty topology state shown for legacy groups:undefined');
    assert.ok(schedDrawer.innerHTML.includes('legacy-acc-01'), 'account table unaffected when groups:undefined');

    // 2. Refresh into blackout_protected + group-only empty table state
    stage = 'blackout_empty';
    schedDrawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-ov-refresh': '1' }) });
    await wait(120);
    assert.match(schedDrawer.innerHTML, /保底保护 · 不可自动停用/, 'blackoutProtected && !cbCapReached && cbUsed===0 prioritizes blackout floor copy');

    // Select group:88 with NO search query -> empty table shows ONLY 清除分组筛选 (no redundant 重置全部筛选)
    schedDrawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-grp-select': 'group:88' }) });
    await wait(40);
    const resultsEl = schedDrawer.querySelector('[data-s2p-sched-results="overview"]');
    assert.match(resultsEl.innerHTML, /data-s2p-grp-clear-filter="1"/, 'clear group filter button shown');
    assert.ok(!resultsEl.innerHTML.includes('data-s2p-grp-reset-all-filters="1"'), 'no redundant reset-all button when search query is empty');
  } finally {
    h.teardown();
  }
});

/* ==========================================================================
   R4 FinOps Period Reconciliation, Three-View Desk, Guardrails & Safe Export
   ========================================================================== */

function buildR4FinOpsPeriodFixture(mode = 'full') {
  if (mode === 'actual_only') {
    return {
      schema_version: 3,
      preset: '30d',
      start_date: '2026-11-30',
      end_date: '2026-12-29',
      days_count: 30,
      timezone: 'Asia/Shanghai',
      finops_capability: 'actual_only',
      finops: {
        capability: 'actual_only',
        currency: 'USD',
        precision_micros: 1000000,
        warning: 'usage_logs 缺少 account_rate_multiplier 列，仅展示实际收入'
      },
      pool_summary: {
        avg_period_score: 86.2,
        total_requests: 1200,
        total_errors: 12,
        overall_success_rate_pct: 99.0,
        actual_cost: 642.5,
        account_cost: null,
        gross_margin: null,
        gross_margin_pct: null,
        roi_pct: null,
        tier_counts: { strong_topup: 1, maintain: 1 }
      },
      daily_trend: [
        { date: '2026-12-28', avg_daily_score: 86.2, total_requests: 600, error_rate_pct: 1.0, actual_cost: 320.0, account_cost: null, gross_margin: null, gross_margin_pct: null }
      ],
      by_group: [
        { group_id: 1, group_name: 'Claude-Pro', platform: 'anthropic', status: 'active', is_deleted: false, is_unassigned: false, rate_multiplier: 1.2, requests: 1200, actual_cost: 642.5, account_cost: null, gross_margin: null, gross_margin_pct: null }
      ],
      by_model: [
        { model: 'claude-sonnet-4-5', requests: 1200, actual_cost: 642.5, account_cost: null, gross_margin: null, gross_margin_pct: null }
      ],
      accounts: [
        {
          account_id: 101,
          name: 'acc-actual-only',
          platform: 'anthropic',
          period_score: 91.5,
          rank_overall: 1,
          totals: { total_requests: 1200, error_rate_pct: 1.0, ttft_p95_ms: 2100, actual_cost: 642.5, account_cost: null, gross_margin: null, gross_margin_pct: null },
          recharge_recommendation: { tier: 'strong_topup', label: '强烈推荐加仓', finops_guardrail: 'capability_degraded', tier_changed_by_finops: false, reasons: ['质量稳定'] },
          daily_series: []
        }
      ]
    };
  }
  if (mode === 'unavailable') {
    return {
      schema_version: 3,
      preset: '30d',
      start_date: '2026-11-30',
      end_date: '2026-12-29',
      days_count: 30,
      timezone: 'Asia/Shanghai',
      finops_capability: 'unavailable',
      finops: { capability: 'unavailable', currency: 'USD', warning: 'usage_logs 缺少成本列' },
      pool_summary: { avg_period_score: 82.0, total_requests: 300, overall_success_rate_pct: 98.0, actual_cost: null, account_cost: null, gross_margin: null, gross_margin_pct: null, tier_counts: { maintain: 1 } },
      daily_trend: [],
      by_group: [],
      by_model: [],
      accounts: [
        {
          account_id: 102,
          name: 'acc-unavail',
          platform: 'openai',
          period_score: 82.0,
          rank_overall: 1,
          totals: { total_requests: 300, error_rate_pct: 2.0, ttft_p95_ms: 1900, actual_cost: null, account_cost: null, gross_margin: null, gross_margin_pct: null },
          recharge_recommendation: { tier: 'maintain', label: '正常维持', finops_guardrail: 'capability_degraded', tier_changed_by_finops: false, reasons: [] },
          daily_series: []
        }
      ]
    };
  }
  if (mode === 'no_spend') {
    return {
      schema_version: 3,
      preset: '7d',
      start_date: '2026-12-23',
      end_date: '2026-12-29',
      days_count: 7,
      timezone: 'Asia/Shanghai',
      finops_capability: 'full',
      finops: { capability: 'full', currency: 'USD', reconciliation_ok: true, reconciliation_max_diff_micros: 0 },
      pool_summary: { avg_period_score: null, total_requests: 0, overall_success_rate_pct: null, actual_cost: 0, account_cost: 0, gross_margin: 0, gross_margin_pct: null, roi_pct: null, tier_counts: {} },
      daily_trend: [],
      by_group: [],
      by_model: [],
      accounts: []
    };
  }
  const isLoss = mode === 'loss';
  return {
    schema_version: 3,
    preset: '30d',
    start_date: '2026-11-30',
    end_date: '2026-12-29',
    days_count: 30,
    includes_partial_today: true,
    timezone: 'Asia/Shanghai',
    finops_capability: 'full',
    finops: {
      capability: 'full',
      currency: 'USD',
      precision_micros: 1000000,
      cost_formula: 'account_stats_or_total_x_multiplier',
      reconciliation_ok: true,
      reconciliation_max_diff_micros: 0,
      high_roi_priority_count: 1,
      finops_downgraded_count: 3,
      warning: ''
    },
    pool_summary: {
      avg_period_score: 88.6,
      total_requests: 24500,
      total_errors: 120,
      overall_success_rate_pct: 99.5,
      actual_cost: isLoss ? 1820.4 : 12480.5,
      account_cost: isLoss ? 2233.0 : 9120.32,
      gross_margin: isLoss ? -412.6 : 3360.18,
      gross_margin_pct: isLoss ? -22.6653 : 26.9234,
      roi_pct: isLoss ? -18.4774 : 36.8427,
      high_roi_priority_accounts: 1,
      negative_margin_accounts: 2,
      deep_inversion_accounts: 1,
      tier_counts: { strong_topup: 1, maintain: 1, reduce_observe: 1, stop_topup: 1, insufficient_data: 1 }
    },
    daily_trend: [
      { date: '2026-12-27', avg_daily_score: 91.2, total_requests: 4200, error_rate_pct: 0.4, ttft_p95_ms: 1850, active_accounts: 5, actual_cost: 1842.3, account_cost: 1390.1, gross_margin: 452.2, gross_margin_pct: 24.5454, roi_pct: 32.53 },
      { date: '2026-12-28', is_partial_day: true, avg_daily_score: 79.4, total_requests: 3100, error_rate_pct: 1.9, ttft_p95_ms: 2650, active_accounts: 5, actual_cost: 610.0, account_cost: 735.5, gross_margin: -125.5, gross_margin_pct: -20.5738, roi_pct: -17.06 }
    ],
    by_group: [
      { group_id: 12, group_name: 'Claude-Enterprise-Ultra-Long-Group-Name-Prod', platform: 'anthropic', status: 'active', is_deleted: false, is_unassigned: false, rate_multiplier: 1.25, requests: 14200, total_tokens: 18000000, actual_cost: 8400.5, account_cost: 5900.2, gross_margin: 2500.3, gross_margin_pct: 29.7637, roi_pct: 42.3765 },
      { group_id: 19, group_name: 'Legacy-Discount-Group', platform: 'openai', status: 'disabled', is_deleted: false, is_unassigned: false, rate_multiplier: 0.65, requests: 6100, total_tokens: 9000000, actual_cost: 1200.0, account_cost: 1480.0, gross_margin: -280.0, gross_margin_pct: -23.3333, roi_pct: -18.9189 },
      { group_id: 0, group_name: '未归属分组', platform: '', status: 'unassigned', is_deleted: false, is_unassigned: true, rate_multiplier: null, requests: 200, total_tokens: 150000, actual_cost: 80.0, account_cost: 60.0, gross_margin: 20.0, gross_margin_pct: 25.0, roi_pct: 33.3333 }
    ],
    by_model: [
      { model: 'claude-sonnet-4-5-20261101-thinking-extended-context-v2', requests: 10000, total_tokens: 20000000, actual_cost: 7200.0, account_cost: 5100.0, gross_margin: 2100.0, gross_margin_pct: 29.1667, roi_pct: 41.1765 },
      { model: 'gpt-5-preview-discount', requests: 4000, total_tokens: 8000000, actual_cost: 900.0, account_cost: 1120.0, gross_margin: -220.0, gross_margin_pct: -24.4444, roi_pct: -19.6429 },
      { model: 'unknown', requests: 0, total_tokens: 0, actual_cost: 0, account_cost: 0, gross_margin: 0, gross_margin_pct: null, roi_pct: null }
    ],
    accounts: [
      {
        account_id: 201,
        name: 'claude-high-roi-01',
        platform: 'anthropic',
        period_score: 95.4,
        rank_overall: 1,
        totals: { total_requests: 9500, error_rate_pct: 0.2, ttft_p95_ms: 1420, actual_cost: 6200.0, account_cost: 4100.0, gross_margin: 2100.0, gross_margin_pct: 33.871, roi_pct: 51.2195 },
        anomaly_attribution: { summary: '运行稳定' },
        cross_day_stability: { active_days: 30, total_days: 30, healthy_day_ratio: 1.0, trend_direction: 'improving', trend_delta: 2.1 },
        recharge_recommendation: {
          tier: 'strong_topup',
          label: '强烈推荐加仓',
          base_quality_tier: 'strong_topup',
          finops_guardrail: 'high_roi_priority',
          tier_changed_by_finops: false,
          roi_priority_tag: 'high_roi_priority',
          reasons: ['高质量高毛利（毛利率 33.87% ≥ 15%，净毛利 +$2100.00），优先加仓']
        },
        daily_series: [
          { date: '2026-12-27', daily_score: 95.0, daily_grade: 'S', total_requests: 350, error_rate_pct: 0.2, ttft_p95_ms: 1400, tier: 'strong_topup', actual_cost: 210.0, account_cost: 140.0, gross_margin: 70.0, gross_margin_pct: 33.3333 }
        ]
      },
      {
        account_id: 202,
        name: 'openai-thin-margin-02',
        platform: 'openai',
        period_score: 91.0,
        rank_overall: 2,
        totals: { total_requests: 5200, error_rate_pct: 0.5, ttft_p95_ms: 1650, actual_cost: 2000.0, account_cost: 1930.0, gross_margin: 70.0, gross_margin_pct: 3.5, roi_pct: 3.6269 },
        anomaly_attribution: { summary: '偶发 429 限流' },
        cross_day_stability: { active_days: 28, total_days: 30, healthy_day_ratio: 0.93, trend_direction: 'stable' },
        recharge_recommendation: {
          tier: 'maintain',
          label: '正常维持',
          base_quality_tier: 'strong_topup',
          finops_guardrail: 'thin_margin_cap_maintain',
          tier_changed_by_finops: true,
          roi_priority_tag: '',
          reasons: ['毛利率偏低（3.50% < 5%），封顶正常维持，暂不建议强加仓']
        },
        daily_series: []
      },
      {
        account_id: 203,
        name: 'claude-neg-margin-03',
        platform: 'anthropic',
        period_score: 88.2,
        rank_overall: 3,
        totals: { total_requests: 3100, error_rate_pct: 0.8, ttft_p95_ms: 1900, actual_cost: 1100.0, account_cost: 1103.5, gross_margin: -3.5, gross_margin_pct: -0.3182, roi_pct: -0.3172 },
        anomaly_attribution: { summary: '延迟平稳' },
        cross_day_stability: { active_days: 25, total_days: 30, healthy_day_ratio: 0.88, trend_direction: 'stable' },
        recharge_recommendation: {
          tier: 'reduce_observe',
          label: '降额观察',
          base_quality_tier: 'strong_topup',
          finops_guardrail: 'negative_margin_reduce',
          tier_changed_by_finops: true,
          roi_priority_tag: '',
          reasons: ['毛利为负（亏损 $3.50），禁止强加仓/维持，降为降额观察']
        },
        daily_series: []
      },
      {
        account_id: 204,
        name: 'gemini-deep-inversion-04',
        platform: 'gemini',
        period_score: 84.5,
        rank_overall: 4,
        totals: { total_requests: 2800, error_rate_pct: 1.2, ttft_p95_ms: 2100, actual_cost: 420.0, account_cost: 680.0, gross_margin: -260.0, gross_margin_pct: -61.9048, roi_pct: -38.2353 },
        anomaly_attribution: { summary: '上游倍率倒挂' },
        cross_day_stability: { active_days: 20, total_days: 30, healthy_day_ratio: 0.75, trend_direction: 'declining', trend_delta: -4.2 },
        recharge_recommendation: {
          tier: 'stop_topup',
          label: '建议停充',
          base_quality_tier: 'maintain',
          finops_guardrail: 'deep_inversion_stop',
          tier_changed_by_finops: true,
          roi_priority_tag: '',
          reasons: ['毛利深度倒挂（亏损 $260.00，毛利率 -61.90%），触发财务红线建议停充']
        },
        daily_series: []
      },
      {
        account_id: 205,
        name: 'acc-null-finops-05',
        platform: 'openai',
        period_score: null,
        rank_overall: null,
        totals: { total_requests: 2, error_rate_pct: 0, ttft_p95_ms: null, actual_cost: null, account_cost: null, gross_margin: null, gross_margin_pct: null },
        anomaly_attribution: { summary: '样本不足' },
        cross_day_stability: { active_days: 1, total_days: 30, healthy_day_ratio: 0, trend_direction: 'stable' },
        recharge_recommendation: {
          tier: 'insufficient_data',
          label: '样本不足',
          finops_guardrail: 'insufficient_requests',
          tier_changed_by_finops: false,
          roi_priority_tag: '',
          reasons: ['请求样本不足']
        },
        daily_series: []
      }
    ]
  };
}

test('Scenario 36 (R4): FinOps 4-KPI overview states (full, loss inversion, actual_only, unavailable, no_spend div-by-zero) with strict zero-forgery checks', async () => {
  let mode = 'full';
  const h = createHarness({
    fetchImpl: async (url) => {
      const u = String(url);
      if (u.includes('/config')) return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0 } });
      if (u.includes('/metrics/batch')) return jsonResponse({ code: 0, data: { window: '1h', data_completeness: { ops_monitoring_enabled: true }, items: {} } });
      if (u.includes('/alerts/config')) return jsonResponse({ code: 0, data: { policy: { enabled: false }, channels: [], runtime: {} } });
      if (u.includes('/daily/dates')) return jsonResponse({ code: 0, data: { dates: [{ date: '2026-12-29', is_finalized: false }] } });
      if (u.includes('/daily') || u.includes('/period')) return jsonResponse({ code: 0, data: buildR4FinOpsPeriodFixture(mode) });
      return jsonResponse({ code: 0, data: {} });
    }
  });

  try {
    const makeEl = (tag, attrs) => {
      const el = h.document.createElement(tag);
      for (const [k, v] of Object.entries(attrs || {})) el.setAttribute(k, String(v));
      return el;
    };
    h.setAccountRows([{ id: 201, name: 'claude-high-roi-01' }]);
    h.boot();
    await wait(100);

    const toolbar = h.document.querySelector('[data-s2p-role="toolbar"]');
    toolbar.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-action': 'sched-panel' }) });
    await wait(120);

    const drawer = h.document.querySelector('.s2p-aq-drawer-backdrop');
    // 1. Full positive state
    assert.match(drawer.innerHTML, /v1\.10\.0/, 'drawer header shows v1.10.0');
    assert.match(drawer.innerHTML, /实际 − 成本/, 'calibre badge rendered');
    assert.match(drawer.innerHTML, /\$12,480\.50/, 'actual_cost formatted with commas');
    assert.match(drawer.innerHTML, /\$9,120\.32/, 'account_cost formatted');
    assert.match(drawer.innerHTML, /\+\$3,360\.18/, 'positive gross_margin prefixed with +');
    assert.match(drawer.innerHTML, /26\.9%/, 'gross_margin_pct rendered');
    assert.ok(!/NaN|Infinity|undefined/.test(drawer.textContent), 'zero NaN/Infinity/undefined in full state');

    // 2. Negative margin inversion state
    mode = 'loss';
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-daily-refresh': '1' }) });
    await wait(100);
    assert.match(drawer.innerHTML, /s2p-aq-fin-kpi-neg/, 'loss state applies negative KPI card style');
    assert.match(drawer.innerHTML, /-\$412\.60/, 'negative gross_margin formatted with -');
    assert.match(drawer.innerHTML, /-22\.7%/, 'negative gross_margin_pct formatted');

    // 3. actual_only degraded state: real actual_cost, strictly — on cost/margin/margin_pct (ZERO $0.00 / 100%)
    mode = 'actual_only';
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-daily-refresh': '1' }) });
    await wait(100);
    assert.match(drawer.innerHTML, /data-s2p-fin-degraded="actual_only"/, 'actual_only degraded banner rendered');
    const actualCard = drawer.innerHTML.match(/data-s2p-fin-kpi="actual"[\s\S]*?<\/div>/)[0];
    const costCard = drawer.innerHTML.match(/data-s2p-fin-kpi="cost"[\s\S]*?<\/div>/)[0];
    const marginCard = drawer.innerHTML.match(/data-s2p-fin-kpi="margin"[\s\S]*?<\/div>/)[0];
    const pctCard = drawer.innerHTML.match(/data-s2p-fin-kpi="margin_pct"[\s\S]*?<\/div>/)[0];
    assert.match(actualCard, /\$642\.50/, 'actual_only keeps real actual_cost');
    assert.ok(costCard.includes('>—<') && !costCard.includes('$0.00'), 'actual_only cost KPI is strictly — (never $0.00)');
    assert.ok(marginCard.includes('>—<') && !marginCard.includes('$0.00'), 'actual_only margin KPI is strictly — (never $0.00)');
    assert.ok(pctCard.includes('>—<') && !pctCard.includes('100%') && !pctCard.includes('0.0%'), 'actual_only margin_pct KPI is strictly — (never 100%)');
    assert.match(drawer.innerHTML, /data-s2p-fin-risk-only="1"[^>]*disabled/, 'risk filter disabled in actual_only');

    // 4. unavailable state: all 4 KPIs strictly —
    mode = 'unavailable';
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-daily-refresh': '1' }) });
    await wait(100);
    assert.match(drawer.innerHTML, /data-s2p-fin-degraded="unavailable"/, 'unavailable degraded banner rendered');
    for (const k of ['actual', 'cost', 'margin', 'margin_pct']) {
      const card = drawer.innerHTML.match(new RegExp(`data-s2p-fin-kpi="${k}"[\\s\\S]*?<\\/div>`))[0];
      assert.ok(card.includes('>—<') && !card.includes('$0.00') && !card.includes('100%'), `unavailable ${k} strictly —`);
    }

    // 5. no_spend div-by-zero state: $0.00 for actual/cost/margin, strictly — for margin_pct
    mode = 'no_spend';
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-daily-refresh': '1' }) });
    await wait(100);
    const nsPctCard = drawer.innerHTML.match(/data-s2p-fin-kpi="margin_pct"[\s\S]*?<\/div>/)[0];
    assert.ok(nsPctCard.includes('>—<') && !nsPctCard.includes('0.0%') && !nsPctCard.includes('NaN'), 'no_spend margin_pct strictly — (never 0% or NaN)');
    assert.ok(!/NaN|Infinity|undefined/.test(drawer.textContent), 'zero NaN/Infinity/undefined in no_spend state');
  } finally {
    h.teardown();
  }
});

test('Scenario 37 (R4): Three-view switching (7/9/8 cols), colspan=7 subrow with FinOps column, tfoot totals, unassigned/disabled tags, null-sink sorting, & risk filter', async () => {
  const h = createHarness({
    fetchImpl: async (url) => {
      const u = String(url);
      if (u.includes('/config')) return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0 } });
      if (u.includes('/metrics/batch')) return jsonResponse({ code: 0, data: { window: '1h', data_completeness: { ops_monitoring_enabled: true }, items: {} } });
      if (u.includes('/alerts/config')) return jsonResponse({ code: 0, data: { policy: { enabled: false }, channels: [], runtime: {} } });
      if (u.includes('/daily/dates')) return jsonResponse({ code: 0, data: { dates: [{ date: '2026-12-29', is_finalized: false }] } });
      if (u.includes('/daily') || u.includes('/period')) return jsonResponse({ code: 0, data: buildR4FinOpsPeriodFixture('full') });
      return jsonResponse({ code: 0, data: {} });
    }
  });

  try {
    const makeEl = (tag, attrs) => {
      const el = h.document.createElement(tag);
      for (const [k, v] of Object.entries(attrs || {})) el.setAttribute(k, String(v));
      return el;
    };
    h.setAccountRows([{ id: 201, name: 'claude-high-roi-01' }]);
    h.boot();
    await wait(100);

    const toolbar = h.document.querySelector('[data-s2p-role="toolbar"]');
    toolbar.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-action': 'sched-panel' }) });
    await wait(120);

    const drawer = h.document.querySelector('.s2p-aq-drawer-backdrop');
    // Switch to 30d period mode so daily_series expand works
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-period-preset': '30d' }) });
    await wait(120);

    // 1. View 1 (accounts): 7 columns + colspan="7" expanded daily_series subrow with FinOps column
    const accTableHeaders = (drawer.innerHTML.match(/<th class="s2p-aq-fin-col-[^"]+"/g) || []).length;
    assert.equal(accTableHeaders, 7, 'View 1 accounts table has exactly 7 columns');
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-period-expand': '201' }) });
    await wait(30);
    const resEl = drawer.querySelector('[data-s2p-sched-results="daily"]');
    assert.match(resEl.innerHTML, /<td colspan="7">/, 'expanded daily_series subrow uses colspan="7"');
    assert.match(resEl.innerHTML, /净毛利 \/ 毛利率/, 'expanded subrow includes FinOps margin column in full mode');

    // 2. Null-sink sorting on accounts: gross_margin ASC puts -260 first and null (#205) LAST!
    const sortSel = makeEl('select', { 'data-s2p-fin-sort': '1' });
    sortSel.value = 'gross_margin';
    drawer.dispatchEvent({ type: 'change', target: sortSel });
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-fin-sort-dir': '1' }) }); // asc
    await wait(30);
    const posDeep = resEl.innerHTML.indexOf('gemini-deep-inversion-04');
    const posNeg = resEl.innerHTML.indexOf('claude-neg-margin-03');
    const posHigh = resEl.innerHTML.indexOf('claude-high-roi-01');
    const posNull = resEl.innerHTML.indexOf('acc-null-finops-05');
    assert.ok(posDeep < posNeg && posNeg < posHigh && posHigh < posNull, 'ASC sort puts deepest loss first and null row strictly at bottom');

    // Toggle back to DESC -> high ROI first, null row STILL strictly at bottom!
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-fin-sort-dir': '1' }) });
    await wait(30);
    const posHighDesc = resEl.innerHTML.indexOf('claude-high-roi-01');
    const posDeepDesc = resEl.innerHTML.indexOf('gemini-deep-inversion-04');
    const posNullDesc = resEl.innerHTML.indexOf('acc-null-finops-05');
    assert.ok(posHighDesc < posDeepDesc && posDeepDesc < posNullDesc, 'DESC sort puts highest margin first and null row strictly at bottom');

    // 3. Risk filter pill narrows to 3 risky accounts (thin + neg + deep)
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-fin-risk-only': '1' }) });
    await wait(30);
    assert.ok(!resEl.innerHTML.includes('claude-high-roi-01'), 'risk filter hides high ROI account');
    assert.ok(resEl.innerHTML.includes('gemini-deep-inversion-04') && resEl.innerHTML.includes('openai-thin-margin-02'), 'risk filter retains negative & low margin accounts');
    // Turn off risk filter before switching views
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-fin-risk-only': '1' }) });
    await wait(20);

    // 4. View 2 (groups): 9 columns, unassigned tag, disabled tag, calculated margin share %, tfoot totals
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-fin-view': 'groups' }) });
    await wait(30);
    const grpHeaders = (resEl.innerHTML.match(/<th class="s2p-aq-fin-g-/g) || []).length;
    assert.equal(grpHeaders, 9, 'View 2 groups table has exactly 9 columns');
    assert.match(resEl.innerHTML, /s2p-aq-fin-tag-ungrouped[^>]*>未分组</, 'unassigned group renders 未分组 badge');
    assert.match(resEl.innerHTML, /s2p-aq-fin-tag-disabled[^>]*>已停用</, 'disabled group renders 已停用 badge');
    assert.match(resEl.innerHTML, /74\.4%/, 'group margin share computed from gross_margin / pool_summary.gross_margin * 100');
    assert.match(resEl.innerHTML, /<tfoot>[\s\S]*合计（3 个分组）/, 'groups table renders tfoot summary row');

    // 5. View 3 (models): 8 columns, unknown model tag, margin per 1k requests (and — on div-by-zero), tfoot totals
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-fin-view': 'models' }) });
    await wait(30);
    const modHeaders = (resEl.innerHTML.match(/<th class="s2p-aq-fin-m-/g) || []).length;
    assert.equal(modHeaders, 8, "View 3 includes R9 health drilldown");
    assert.match(resEl.innerHTML, /s2p-aq-fin-model-unknown[^>]*>未知模型</, 'unknown model renders neutral badge');
    assert.match(resEl.innerHTML, /\+\$210\.00/, 'per-1k margin computed: 2100 / 10000 * 1000 = +$210.00');
    assert.match(resEl.innerHTML, /-\$55\.00/, 'negative per-1k margin computed: -220 / 4000 * 1000 = -$55.00');
    assert.match(resEl.innerHTML, /<tfoot>[\s\S]*合计（3 个模型）/, 'models table renders tfoot summary row');
    assert.ok(!/NaN|Infinity|undefined/.test(resEl.innerHTML), 'zero NaN/Infinity on 0-request unknown model');
  } finally {
    h.teardown();
  }
});

test('Scenario 38 (R4): Arch guardrail enum badges, .s2p-aq-fin-row-loss highlight, & [财务] attribution priority', async () => {
  const h = createHarness({
    fetchImpl: async (url) => {
      const u = String(url);
      if (u.includes('/config')) return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0 } });
      if (u.includes('/metrics/batch')) return jsonResponse({ code: 0, data: { window: '1h', data_completeness: { ops_monitoring_enabled: true }, items: {} } });
      if (u.includes('/alerts/config')) return jsonResponse({ code: 0, data: { policy: { enabled: false }, channels: [], runtime: {} } });
      if (u.includes('/daily/dates')) return jsonResponse({ code: 0, data: { dates: [{ date: '2026-12-29', is_finalized: false }] } });
      if (u.includes('/daily') || u.includes('/period')) return jsonResponse({ code: 0, data: buildR4FinOpsPeriodFixture('full') });
      return jsonResponse({ code: 0, data: {} });
    }
  });

  try {
    const makeEl = (tag, attrs) => {
      const el = h.document.createElement(tag);
      for (const [k, v] of Object.entries(attrs || {})) el.setAttribute(k, String(v));
      return el;
    };
    h.setAccountRows([{ id: 201, name: 'claude-high-roi-01' }]);
    h.boot();
    await wait(100);

    const toolbar = h.document.querySelector('[data-s2p-role="toolbar"]');
    toolbar.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-action': 'sched-panel' }) });
    await wait(120);

    const drawer = h.document.querySelector('.s2p-aq-drawer-backdrop');
    const html = drawer.innerHTML;
    assert.match(html, /data-s2p-fin-guard="deep_inversion_stop"[^>]*>[\s\S]*?深度倒挂停充/, 'deep_inversion_stop badge rendered');
    assert.match(html, /data-s2p-fin-guard="negative_margin_reduce"[^>]*>[\s\S]*?负毛利拦截/, 'negative_margin_reduce badge rendered');
    assert.match(html, /data-s2p-fin-guard="thin_margin_cap_maintain"[^>]*>[\s\S]*?低毛利警示/, 'thin_margin_cap_maintain badge rendered');
    assert.match(html, /data-s2p-fin-guard="high_roi_priority"[^>]*>[\s\S]*?高 ROI 优先/, 'high_roi_priority badge rendered');
    const lossRowCount = (html.match(/<tr class="s2p-aq-fin-row-loss">/g) || []).length;
    assert.equal(lossRowCount, 2, 'exactly 2 negative/deep-inversion rows get .s2p-aq-fin-row-loss');
    assert.match(html, /<span class="s2p-aq-fin-attr-tag[^"]*">财务<\/span><span class="s2p-aq-fin-attr-msg" title="毛利深度倒挂[^"]*">毛利深度倒挂/, 'financial reason prioritized with [财务] tag');
  } finally {
    h.teardown();
  }
});

test('Scenario 39 (R4): Safe Export dropdown (5 items, daily scope, custom preset, daily disables daily_csv, full_json omits bom=1, Bearer auth header, zero query token, safe filename, 401/404/413/500 & download-fail toast, tab-switch abort & concurrent export sequence guard, & Escape closes menu without closing drawer)', async () => {
  const exportCalls = [];
  let exportMode = 'ok';
  const deferredResolvers = [];
  const makeCsvOkRes = (fname = '../../sub2api-finops-30d-accounts.csv') => ({
    ok: true,
    status: 200,
    headers: {
      get: (name) => {
        const k = String(name).toLowerCase();
        if (k === 'content-disposition') return `attachment; filename="${fname}"`;
        if (k === 'x-finops-capability') return 'full';
        if (k === 'x-finops-reconciled') return 'true';
        return '';
      }
    },
    blob: async () => new Blob(['\uFEFFaccount_id,gross_margin_usd\r\n201,2100.000000\r\n'], { type: 'text/csv' }),
    text: async () => '\uFEFFaccount_id,gross_margin_usd\r\n'
  });
  const h = createHarness({
    fetchImpl: async (url, init = {}) => {
      const u = String(url);
      if (u.includes('/config')) return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0 } });
      if (u.includes('/metrics/batch')) return jsonResponse({ code: 0, data: { window: '1h', data_completeness: { ops_monitoring_enabled: true }, items: {} } });
      if (u.includes('/alerts/config')) return jsonResponse({ code: 0, data: { policy: { enabled: false }, channels: [], runtime: {} } });
      if (u.includes('/daily/dates')) return jsonResponse({ code: 0, data: { dates: [{ date: '2026-12-29', is_finalized: false }] } });
      if (u.includes('/scoring/overview')) return jsonResponse({ code: 0, data: { summary: { total_accounts: 0 }, accounts: [], groups: [] } });
      if (u.includes('/finops/export')) {
        exportCalls.push({ url: u, headers: init.headers || {}, credentials: init.credentials });
        if (exportMode === 'deferred') {
          return new Promise((resolve) => {
            deferredResolvers.push(resolve);
          });
        }
        if (exportMode === '401') {
          return jsonResponse({ code: 401, message: 'unauthorized' }, 401);
        }
        if (exportMode === '404') {
          return jsonResponse({ code: 404 }, 404);
        }
        if (exportMode === '413') {
          return jsonResponse({ code: 413, reason: 'EXPORT_TOO_LARGE', message: 'export payload exceeds 16 MiB limit' }, 413);
        }
        if (exportMode === '500') {
          return jsonResponse({ code: 500, message: 'internal export failure <img src=x onerror=alert(1)>' }, 500);
        }
        return makeCsvOkRes();
      }
      if (u.includes('/daily')) {
        const dRep = buildR4FinOpsPeriodFixture('full');
        dRep.date = '2026-12-29';
        return jsonResponse({ code: 0, data: dRep });
      }
      if (u.includes('/period')) return jsonResponse({ code: 0, data: buildR4FinOpsPeriodFixture('full') });
      return jsonResponse({ code: 0, data: {} });
    }
  });

  try {
    const makeEl = (tag, attrs) => {
      const el = h.document.createElement(tag);
      for (const [k, v] of Object.entries(attrs || {})) el.setAttribute(k, String(v));
      return el;
    };
    h.setAccountRows([{ id: 201, name: 'claude-high-roi-01' }]);
    h.boot();
    await wait(100);

    const toolbar = h.document.querySelector('[data-s2p-role="toolbar"]');
    toolbar.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-action': 'sched-panel' }) });
    await wait(120);

    const drawer = h.document.querySelector('.s2p-aq-drawer-backdrop');
    // 1. In daily mode, open export menu -> daily_csv MUST be disabled with exact title
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-fin-export-toggle': '1' }) });
    await wait(20);
    const expSlot = drawer.querySelector('[data-s2p-fin-export-slot="1"]');
    assert.match(expSlot.innerHTML, /data-s2p-fin-export-type="daily_csv"[^>]*disabled[^>]*title="逐日趋势仅在多日周期模式可用"/, 'daily_csv disabled in single-day mode');

    // 1b. Trigger accounts_csv in single-day mode -> verify scope=daily & date=2026-12-29
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-fin-export-type': 'accounts_csv' }) });
    await wait(80);
    assert.equal(exportCalls.length, 1, 'daily export fetch sent');
    assert.match(exportCalls[0].url, /\/finops\/export\?scope=daily&date=2026-12-29&format=csv&view=accounts&bom=1&tz=Asia%2FShanghai/, 'daily export exact query params');

    // 2. Escape closes export menu & restores focus to #s2p-fin-export-btn WITHOUT closing drawer!
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-fin-export-toggle': '1' }) });
    await wait(20);
    const escEvt = h.document.dispatchKeyDown('Escape');
    await wait(20);
    assert.equal(escEvt.defaultPrevented, true, 'Escape consumed by export menu');
    assert.ok(h.document.querySelector('.s2p-aq-drawer-backdrop'), 'Escape did NOT close 860px drawer');
    assert.ok(!expSlot.innerHTML.includes('id="s2p-fin-export-menu"'), 'export menu closed on Escape');
    assert.equal(h.document.activeElement && h.document.activeElement.id, 's2p-fin-export-btn', 'focus returned to #s2p-fin-export-btn');

    // 3. Switch to 30d period mode -> trigger accounts_csv export -> verify Bearer auth, no query token, no refresh, path-traversal sanitized filename, Blob download
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-period-preset': '30d' }) });
    await wait(120);
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-fin-export-toggle': '1' }) });
    await wait(20);
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-fin-export-type': 'accounts_csv' }) });
    await wait(80);

    assert.equal(exportCalls.length, 2, '30d export fetch sent');
    assert.match(exportCalls[1].url, /\/finops\/export\?scope=period&preset=30d&format=csv&view=accounts&bom=1&tz=Asia%2FShanghai/, 'accounts_csv exact Arch query params');
    assert.equal(exportCalls[1].headers.Authorization, 'Bearer test-admin-jwt', 'Authorization Bearer header mandatory');
    assert.equal(exportCalls[1].credentials, 'same-origin', 'credentials same-origin mandatory');
    assert.ok(!exportCalls[1].url.includes('token') && !exportCalls[1].url.includes('refresh'), 'no token or refresh in export URL');
    assert.equal(h.blobDownloads.length, 2, 'Blob download triggered');
    assert.equal(h.blobDownloads[1].download, 'sub2api-finops-30d-accounts.csv', 'path traversal stripped from Content-Disposition filename');

    // 3b. Switch to custom preset -> verify scope=period&preset=custom&start=...&end=...
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-period-preset': 'custom' }) });
    await wait(120);
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-fin-export-toggle': '1' }) });
    await wait(20);
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-fin-export-type': 'groups_csv' }) });
    await wait(80);
    assert.equal(exportCalls.length, 3, 'custom preset export fetch sent');
    assert.match(exportCalls[2].url, /\/finops\/export\?scope=period&preset=custom&start=2026-11-30&end=2026-12-29&format=csv&view=groups&bom=1&tz=Asia%2FShanghai/, 'custom preset exact start/end query params');

    // Switch back to 30d
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-period-preset': '30d' }) });
    await wait(120);

    // 4. full_json export MUST NOT include bom=1
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-fin-export-toggle': '1' }) });
    await wait(20);
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-fin-export-type': 'full_json' }) });
    await wait(80);
    assert.equal(exportCalls.length, 4, 'full_json export fetch sent');
    assert.match(exportCalls[3].url, /format=json&view=full/, 'full_json params correct');
    assert.ok(!exportCalls[3].url.includes('bom='), 'full_json MUST NEVER send bom=1');

    // 5. 401 / 404 / 413 / 500 error -> error toast rendered with XSS escaping
    const toastSlot = drawer.querySelector('[data-s2p-fin-toast-slot="1"]');

    exportMode = '401';
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-fin-export-toggle': '1' }) });
    await wait(20);
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-fin-export-type': 'accounts_csv' }) });
    await wait(80);
    assert.match(toastSlot.innerHTML, /s2p-aq-fin-toast-err[\s\S]*管理员会话已过期/, '401 displays session expired error toast');

    exportMode = '404';
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-fin-export-toggle': '1' }) });
    await wait(20);
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-fin-export-type': 'accounts_csv' }) });
    await wait(80);
    assert.match(toastSlot.innerHTML, /s2p-aq-fin-toast-err[\s\S]*导出接口暂不可用/, '404 displays unavailable endpoint error toast');

    exportMode = '413';
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-fin-export-toggle': '1' }) });
    await wait(20);
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-fin-export-type': 'groups_csv' }) });
    await wait(80);
    assert.match(toastSlot.innerHTML, /s2p-aq-fin-toast-err[\s\S]*16 MiB/, '413 displays 16 MiB limit error toast');

    exportMode = '500';
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-fin-export-toggle': '1' }) });
    await wait(20);
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-fin-export-type': 'models_csv' }) });
    await wait(80);
    assert.match(toastSlot.innerHTML, /s2p-aq-fin-toast-err[\s\S]*&lt;img src=x onerror=alert\(1\)&gt;/, '500 error toast XSS-escaped');
    assert.ok(!toastSlot.innerHTML.includes('<img src=x'), 'no raw XSS tag in export toast');

    // 6. triggerFinOpsBlobDownload returning false MUST show error toast instead of success toast
    exportMode = 'ok';
    const origCreateObjectURL = h.window.URL.createObjectURL;
    h.window.URL.createObjectURL = undefined;
    try {
      drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-fin-export-toggle': '1' }) });
      await wait(20);
      drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-fin-export-type': 'accounts_csv' }) });
      await wait(80);
      assert.match(toastSlot.innerHTML, /s2p-aq-fin-toast-err[\s\S]*不支持文件下载/, 'download failure displays error toast');
      assert.ok(!toastSlot.innerHTML.includes('已开始下载'), 'download failure MUST NOT show success toast');
    } finally {
      h.window.URL.createObjectURL = origCreateObjectURL;
    }

    // 7. QA P1-1 regression: tab switch aborts old export & monotonic finExportSeq blocks stale settle from unlocking new export, downloading, or re-rendering non-daily tab
    exportMode = 'deferred';
    const dlCountBeforeRace = h.blobDownloads.length;
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-fin-export-toggle': '1' }) });
    await wait(20);
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-fin-export-type': 'accounts_csv' }) });
    await wait(30);
    assert.equal(deferredResolvers.length, 1, 'export #1 in flight');

    // Switch to overview tab -> clearFinOpsTransientState increments finExportSeq & clears busy
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-sched-tab': 'overview' }) });
    await wait(60);
    assert.ok(drawer.innerHTML.includes('s2p-aq-panel-overview') || drawer.innerHTML.includes('实时动态评分'), 'switched to overview tab');

    // Switch back to daily tab and start export #2
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-sched-tab': 'daily' }) });
    await wait(60);
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-fin-export-toggle': '1' }) });
    await wait(20);
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-fin-export-type': 'groups_csv' }) });
    await wait(30);
    assert.equal(deferredResolvers.length, 2, 'export #2 in flight');
    const expSlotDuringRace = drawer.querySelector('[data-s2p-fin-export-slot="1"]');
    assert.match(expSlotDuringRace.innerHTML, /aria-busy="true"/, 'export #2 is busy before #1 settles');

    // Now settle stale export #1 -> MUST be ignored completely!
    deferredResolvers[0](makeCsvOkRes('stale-export-1.csv'));
    await wait(60);
    assert.equal(h.blobDownloads.length, dlCountBeforeRace, 'stale export #1 MUST NOT trigger download');
    assert.match(drawer.querySelector('[data-s2p-fin-export-slot="1"]').innerHTML, /aria-busy="true"/, 'stale export #1 MUST NOT unlock export #2');

    // Now switch to overview tab while #2 is still in flight, then settle #2 -> MUST NOT trigger renderSchedPanel or download or leave overview tab
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-sched-tab': 'overview' }) });
    await wait(60);
    const drawerHtmlBeforeStale2 = drawer.innerHTML;
    deferredResolvers[1](makeCsvOkRes('stale-export-2.csv'));
    await wait(60);
    assert.equal(h.blobDownloads.length, dlCountBeforeRace, 'aborted export #2 MUST NOT trigger download after tab switch');
    assert.equal(drawer.innerHTML, drawerHtmlBeforeStale2, 'aborted export #2 MUST NOT repaint non-daily tab');

    // Wait >1000ms to confirm URL.revokeObjectURL called
    await wait(1050);
    assert.ok(h.revokedBlobUrls.length >= 2, 'Blob object URLs revoked after 1000ms');
  } finally {
    for (const r of deferredResolvers) {
      try { r(makeCsvOkRes('cleanup.csv')); } catch (_) {}
    }
    h.teardown();
  }
});

test('Scenario 40 (R4): Portal #s2p-fin-trend-tip hover/focus/Escape/unmount cleanup, tier-shift label, & XSS escapeHtml across accounts/groups/models/warnings', async () => {
  const xss = '<img src=x onerror=window.__finXss=1>';
  const fixture = buildR4FinOpsPeriodFixture('full');
  fixture.accounts[0].name = `acc-${xss}`;
  fixture.accounts[0].recharge_recommendation.reasons = [`高毛利 ${xss}`];
  fixture.by_group[0].group_name = `grp-${xss}`;
  fixture.by_model[0].model = `mod-${xss}`;

  const actualOnlyFixture = buildR4FinOpsPeriodFixture('actual_only');
  actualOnlyFixture.finops.warning = `actual_only warning ${xss}`;
  const unavailFixture = buildR4FinOpsPeriodFixture('unavailable');
  unavailFixture.finops.warning = `unavailable warning ${xss}`;

  let activeMode = 'full';
  const h = createHarness({
    fetchImpl: async (url) => {
      const u = String(url);
      if (u.includes('/config')) return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0 } });
      if (u.includes('/metrics/batch')) return jsonResponse({ code: 0, data: { window: '1h', data_completeness: { ops_monitoring_enabled: true }, items: {} } });
      if (u.includes('/alerts/config')) return jsonResponse({ code: 0, data: { policy: { enabled: false }, channels: [], runtime: {} } });
      if (u.includes('/daily/dates')) return jsonResponse({ code: 0, data: { dates: [{ date: '2026-12-29', is_finalized: false }] } });
      if (u.includes('/daily') || u.includes('/period')) {
        if (activeMode === 'actual_only') return jsonResponse({ code: 0, data: actualOnlyFixture });
        if (activeMode === 'unavailable') return jsonResponse({ code: 0, data: unavailFixture });
        return jsonResponse({ code: 0, data: fixture });
      }
      return jsonResponse({ code: 0, data: {} });
    }
  });

  try {
    const makeEl = (tag, attrs) => {
      const el = h.document.createElement(tag);
      for (const [k, v] of Object.entries(attrs || {})) el.setAttribute(k, String(v));
      return el;
    };
    h.setAccountRows([{ id: 201, name: 'acc' }]);
    h.boot();
    await wait(100);

    const toolbar = h.document.querySelector('[data-s2p-role="toolbar"]');
    toolbar.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-action': 'sched-panel' }) });
    await wait(120);

    const drawer = h.document.querySelector('.s2p-aq-drawer-backdrop');
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-period-preset': '30d' }) });
    await wait(120);

    // 1. Hover trend day -> renders #s2p-fin-trend-tip inside #s2p-aq-portal
    const dayBtn = makeEl('button', { class: 's2p-aq-trend-day', 'data-s2p-jump-date': '2026-12-27' });
    drawer.dispatchEvent({ type: 'mouseover', target: dayBtn });
    const tip = h.document.querySelector('#s2p-fin-trend-tip');
    assert.ok(tip, '#s2p-fin-trend-tip created inside #s2p-aq-portal');
    assert.equal(tip.getAttribute('data-s2p-plugin'), 'account-quality', 'trend tip tagged with data-s2p-plugin');
    assert.equal(tip.style.display, 'flex', 'trend tip visible on hover');
    assert.match(tip.innerHTML, /2026-12-27[\s\S]*\$1,842\.30[\s\S]*\+\$452\.20[\s\S]*24\.5%/, 'trend tip renders exact day financials');

    // Escape hides trend tip WITHOUT closing drawer
    h.document.dispatchKeyDown('Escape');
    assert.equal(tip.style.display, 'none', 'Escape hides trend tip');
    assert.ok(h.document.querySelector('.s2p-aq-drawer-backdrop'), 'drawer stays open when Escape hides trend tip');

    // 1b. Guardrail tier-shift traceability labels rendered for downgraded accounts
    assert.match(drawer.innerHTML, /class="s2p-aq-fin-tier-shift"[^>]*>原: 强加仓 →<\/span>/, 'strong_topup downgrade shows 原: 强加仓 →');
    assert.match(drawer.innerHTML, /class="s2p-aq-fin-tier-shift"[^>]*>原: 正常维持 →<\/span>/, 'maintain downgrade shows 原: 正常维持 →');

    // 2. XSS escaping across all 3 views & concise group search placeholder
    assert.ok(!drawer.innerHTML.includes(xss), 'accounts view escapes XSS');
    assert.ok(drawer.innerHTML.includes('&lt;img src=x onerror=window.__finXss=1&gt;'), 'escaped account XSS payload present');

    const resEl = drawer.querySelector('[data-s2p-sched-results="daily"]');
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-fin-view': 'groups' }) });
    await wait(20);
    assert.ok(!resEl.innerHTML.includes(xss), 'groups view escapes XSS');
    const dailySearchInp = drawer.querySelector('[data-s2p-sched-search="daily"]');
    assert.equal(dailySearchInp.getAttribute('placeholder'), '按分组名 / 平台过滤...', 'group view search placeholder concise');

    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-fin-view': 'models' }) });
    await wait(20);
    assert.ok(!resEl.innerHTML.includes(xss), 'models view escapes XSS');

    // 2b. actual_only & unavailable degraded finops.warning XSS escaping
    activeMode = 'actual_only';
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-daily-refresh': '1' }) });
    await wait(120);
    assert.ok(!drawer.innerHTML.includes(xss), 'actual_only warning escapes XSS');
    assert.ok(drawer.innerHTML.includes('actual_only warning &lt;img src=x onerror=window.__finXss=1&gt;'), 'escaped actual_only warning present');

    activeMode = 'unavailable';
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-daily-refresh': '1' }) });
    await wait(120);
    assert.ok(!drawer.innerHTML.includes(xss), 'unavailable warning escapes XSS');
    assert.ok(drawer.innerHTML.includes('unavailable warning &lt;img src=x onerror=window.__finXss=1&gt;'), 'escaped unavailable warning present');

    // 2c. Alert jump tab clears Portal trend tip cleanly
    activeMode = 'full';
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-daily-refresh': '1' }) });
    await wait(120);
    drawer.dispatchEvent({ type: 'mouseover', target: dayBtn });
    assert.ok(h.document.querySelector('#s2p-fin-trend-tip'), 'trend tip present before alert tab jump');
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-alert-jump-tab': '1' }) });
    await wait(40);
    assert.equal(h.document.querySelector('#s2p-fin-trend-tip'), null, 'alert jump tab removes #s2p-fin-trend-tip');

    // 3. closeSchedPanel removes #s2p-fin-trend-tip completely
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-sched-close': '1' }) });
    await wait(20);
    assert.equal(h.document.querySelector('#s2p-fin-trend-tip'), null, 'closeSchedPanel removes #s2p-fin-trend-tip');
  } finally {
    h.teardown();
  }
});

test('Scenario 41 (R4/R5): Static CSS dark-mode alpha ceilings (bg <= 0.18 / R5 <= 0.16, border <= 0.38 / R5 <= 0.36), namespace isolation, plugin.json v1.10.0 parity, & strict ES5 check', () => {
  const CSS_PATH = path.resolve(__dirname, '../account-quality/assets/loader.css');
  const MANIFEST_PATH = path.resolve(__dirname, '../account-quality/plugin.json');
  const css = fs.readFileSync(CSS_PATH, 'utf8');
  const manifest = JSON.parse(fs.readFileSync(MANIFEST_PATH, 'utf8'));

  // 1. Version parity
  assert.equal(manifest.version, '1.10.0', 'plugin.json version is 1.10.0');
  assert.match(LOADER_SOURCE, /var PLUGIN_VERSION = '1\.10\.0';/, 'loader.js PLUGIN_VERSION is 1.10.0');

  // 2. html.dark --s2p-fin-* and --s2p-diag-* token alpha checks
  const darkBlockM = css.match(/html\.dark\s*\{([\s\S]*?)\n\}/);
  assert.ok(darkBlockM, 'html.dark token block found');
  const darkBlock = darkBlockM[1];
  const finTokenRe = /(--s2p-fin-[a-z0-9-]+)\s*:\s*rgba\([^,]+,[^,]+,[^,]+,\s*([0-9.]+)\s*\)/g;
  let tm;
  let checkedTokens = 0;
  while ((tm = finTokenRe.exec(darkBlock))) {
    const [, name, alphaStr] = tm;
    const alpha = parseFloat(alphaStr);
    checkedTokens += 1;
    if (name.includes('-bg')) {
      assert.ok(alpha <= 0.18, `Dark token ${name} alpha ${alpha} exceeds 0.18 ceiling`);
    } else if (name.includes('-border')) {
      assert.ok(alpha <= 0.38, `Dark token ${name} alpha ${alpha} exceeds 0.38 ceiling`);
    }
  }
  assert.ok(checkedTokens >= 12, `expected >= 12 dark FinOps rgba tokens checked, got ${checkedTokens}`);

  const diagTokenRe = /(--s2p-diag-[a-z0-9-]+)\s*:\s*rgba\([^,]+,[^,]+,[^,]+,\s*([0-9.]+)\s*\)/g;
  let dtm;
  let checkedDiagTokens = 0;
  while ((dtm = diagTokenRe.exec(darkBlock))) {
    const [, name, alphaStr] = dtm;
    const alpha = parseFloat(alphaStr);
    checkedDiagTokens += 1;
    if (name.includes('-bg')) {
      assert.ok(alpha <= 0.16, `Dark R5 token ${name} alpha ${alpha} exceeds 0.16 ceiling`);
    } else if (name.includes('-border')) {
      assert.ok(alpha <= 0.36, `Dark R5 token ${name} alpha ${alpha} exceeds 0.36 ceiling`);
    }
  }
  assert.ok(checkedDiagTokens >= 8, `expected >= 8 dark R5 diag rgba tokens checked, got ${checkedDiagTokens}`);

  // 3. html.dark .s2p-aq-fin-* & Section 15 rules surface/border alpha checks (excluding scrollbar-thumb & box-shadow)
  const finSection = css.slice(css.indexOf('Section 14: R4 FinOps'));
  const darkRuleRe = /html\.dark\s+[^{]+\{([^}]*)\}/g;
  let rm;
  while ((rm = darkRuleRe.exec(finSection))) {
    const fullMatch = rm[0];
    if (fullMatch.includes('scrollbar-thumb') || fullMatch.includes('scrollbar-color')) continue;
    const body = rm[1];
    const declRe = /(background(?:-color)?|border(?:-bottom|-top|-left|-right)?-color)\s*:\s*rgba\([^,]+,[^,]+,[^,]+,\s*([0-9.]+)\s*\)/g;
    let dm;
    while ((dm = declRe.exec(body))) {
      const prop = dm[1];
      const alpha = parseFloat(dm[2]);
      if (prop.startsWith('background')) {
        assert.ok(alpha <= 0.18, `Dark FinOps/R5 rule ${prop} alpha ${alpha} exceeds 0.18`);
      } else if (prop.includes('border')) {
        assert.ok(alpha <= 0.38, `Dark FinOps/R5 rule ${prop} alpha ${alpha} exceeds 0.38`);
      }
    }
  }

  // 3b. Zero backdrop-filter in Section 14 & Section 15 CSS
  assert.ok(!/backdrop-filter/i.test(finSection), 'zero backdrop-filter allowed in Section 14/15 CSS');
  assert.ok(css.includes('.s2p-aq-diag-pill'), 'Section 15 .s2p-aq-diag-pill present');
  assert.ok(css.includes('.s2p-aq-pw-alert-crit'), 'Section 15 .s2p-aq-pw-alert-crit present');

  // 4. Existing R1/R2/R3/shared CSS anchors intact
  assert.ok(css.includes('.s2p-aq-eval-table {'), 'shared .s2p-aq-eval-table intact');
  assert.ok(css.includes('.s2p-aq-grp-band'), 'R3 .s2p-aq-grp-* intact');
  assert.ok(css.includes('.s2p-aq-alert-'), 'R2 .s2p-aq-alert-* intact');
  assert.ok(css.includes('.s2p-aq-audit-'), 'R1 .s2p-aq-audit-* intact');

  // 5. ES5 strictness across R4/R5 code + zero document.getElementById & zero Promise .finally()
  assert.ok(!/\bdocument\.getElementById\b/.test(LOADER_SOURCE), 'loader.js must never call document.getElementById');
  assert.ok(!/\.finally\s*\(/.test(LOADER_SOURCE), 'loader.js must never use ES2018 Promise.prototype.finally()');
  assert.ok(!/backdrop-filter/i.test(LOADER_SOURCE), 'loader.js inline styles must never use backdrop-filter');
  const es5Slices = [
    {
      name: 'Disabled Notice & R5 Diagnostics SSOT',
      start: LOADER_SOURCE.indexOf('function clearPluginDisabledNotice'),
      end: LOADER_SOURCE.indexOf('/* -------------------- Auth & API Client -------------------- */')
    },
    {
      name: 'R5 Toolbar Degraded Health Pill & Popover',
      start: LOADER_SOURCE.indexOf('R5 Toolbar Degraded Health Pill'),
      end: LOADER_SOURCE.indexOf('/* -------------------- Page Ranking Popover -------------------- */')
    },
    {
      name: 'apiFetchFinOpsBlob & triggerFinOpsBlobDownload',
      start: LOADER_SOURCE.indexOf('function apiFetchFinOpsBlob'),
      end: LOADER_SOURCE.indexOf('function loadInitialConfig')
    },
    {
      name: 'R4 FinOps Period Reconciliation Engine',
      start: LOADER_SOURCE.indexOf('R4 FinOps Period Reconciliation Engine'),
      end: LOADER_SOURCE.indexOf('function renderSchedSearchMetaHtml')
    },
    {
      name: 'Sched Panel Event Handlers',
      start: LOADER_SOURCE.indexOf('function onSchedPanelInput'),
      end: LOADER_SOURCE.indexOf('function openConfigModal')
    },
    {
      name: 'Settings Card 1 Diagnostics Helpers',
      start: LOADER_SOURCE.indexOf('function refreshSettingsDiagnosticsOnly'),
      end: LOADER_SOURCE.indexOf('function renderSettingsPanel')
    }
  ];
  for (const seg of es5Slices) {
    assert.ok(seg.start > 0 && seg.end > seg.start, `ES5 slice located: ${seg.name}`);
    const code = LOADER_SOURCE.slice(seg.start, seg.end);
    assert.ok(!/\b(const|let)\s+/.test(code), `no ES6 const/let in ${seg.name}`);
    assert.ok(!/=>/.test(code), `no ES6 arrow functions in ${seg.name}`);
    assert.ok(!/`/.test(code), `no ES6 template literals in ${seg.name}`);
  }
});

test('Scenario 42 (R5): Toolbar degraded health pill (normal hidden, 5-state priority & 99+ cap), 400px Diagnostic Popover (open/Escape focus restore/outside-click/plain-Chinese error mapping), & plugin_enabled=false exit', async () => {
  let diagPayload = {
    status: 'ok',
    version: '1.0.0',
    uptime_sec: 3600,
    enabled_plugins: ['account-quality'],
    scheduler: { plugin_enabled: true, mode: 'auto', auto_apply_ready: true, consecutive_failures: 0, last_tick_at: '2026-12-29T03:00:00Z' },
    persistence: { state_healthy: true, audit_healthy: true, state_load_degraded: false, safe_guard_active: false },
    database: { status: 'ok', pool_acquired: 1, pool_max: 10, olap_inflight: 0, olap_max: 4, timeouts_1h: 0 },
    alerting: { enabled: true, firing_count: 0, queue_dropped_total: 0, delivery_failures_24h: 0 }
  };

  const h = createHarness({
    pathname: '/admin/accounts',
    fetchImpl: async (url) => {
      const u = String(url);
      if (u.includes('/api/plugins/diagnostics')) return jsonResponse({ code: 0, data: diagPayload });
      if (u.includes('/config')) return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0, scoring: { enabled: true } } });
      if (u.includes('/metrics/batch')) return jsonResponse({ code: 0, data: { window: '1h', data_completeness: { ops_monitoring_enabled: true }, items: {} } });
      return jsonResponse({ code: 0, data: {} });
    }
  });

  const makeEl = (tag, attrs) => {
    const el = h.document.createElement(tag);
    for (const [k, v] of Object.entries(attrs || {})) el.setAttribute(k, String(v));
    return el;
  };

  try {
    h.setAccountRows([{ id: 101, name: 'acc-101' }]);
    h.boot();
    await wait(120);

    const toolbar = h.document.querySelector('[data-s2p-role="toolbar"]');
    // 1. Healthy state -> ZERO pill DOM rendered
    assert.equal(h.document.querySelector('#s2p-diag-pill-btn'), null, 'healthy state renders zero degraded pill DOM');
    assert.ok(!toolbar.innerHTML.includes('s2p-aq-diag-pill'), 'zero pill markup when healthy');

    // Helper to force refresh diagnostics via toolbar refresh button
    const forceRefresh = async () => {
      toolbar.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-action': 'refresh' }) });
      await wait(80);
    };

    // 2. Priority 1: safe_guard_active -> 落盘保护中 (crit) beats everything else
    diagPayload = {
      status: 'degraded',
      scheduler: { plugin_enabled: true, mode: 'auto', auto_apply_ready: true, consecutive_failures: 5, last_error_code: 'persistence_save_failed', last_tick_at: '2026-12-29T03:00:00Z' },
      persistence: { state_healthy: false, audit_healthy: true, safe_guard_active: true, last_error_code: 'disk_full' },
      database: { status: 'error', pool_acquired: 0, pool_max: 10, olap_inflight: 0, olap_max: 4, timeouts_1h: 3 },
      alerting: { enabled: true, firing_count: 2, queue_dropped_total: 1, delivery_failures_24h: 4 }
    };
    await forceRefresh();
    assert.ok(h.document.querySelector('#s2p-diag-pill-btn'), 'crit pill mounted');
    assert.match(toolbar.innerHTML, /s2p-aq-diag-pill-crit[\s\S]*落盘保护中/, 'priority 1 renders 落盘保护中');
    // Verify anchor order: .s2p-aq-divider -> #s2p-diag-pill-btn -> data-s2p-action="ranking"
    const divIdx = toolbar.innerHTML.indexOf('s2p-aq-divider');
    const pillIdx = toolbar.innerHTML.indexOf('id="s2p-diag-pill-btn"');
    const rankIdx = toolbar.innerHTML.indexOf('data-s2p-action="ranking"');
    assert.ok(divIdx > 0 && pillIdx > divIdx && rankIdx > pillIdx, 'pill mounted after divider and before ranking button');

    // 3. Click pill -> opens #s2p-diag-popover inside #s2p-aq-portal with 4 rows + plain-Chinese guidance
    const pillBtn = h.document.querySelector('#s2p-diag-pill-btn');
    toolbar.dispatchEvent({ type: 'click', target: pillBtn });
    await wait(30);
    const pop = h.document.querySelector('#s2p-diag-popover');
    assert.ok(pop, '#s2p-diag-popover mounted in portal');
    assert.match(pop.innerHTML, /运行时健康诊断/, 'popover header rendered');
    assert.match(pop.innerHTML, /严重异常/, 'overall crit badge rendered');
    assert.match(pop.innerHTML, /因写盘失败触发保护，请先排查磁盘与权限/, 'scheduler persistence_save_failed mapped to plain Chinese');
    assert.match(pop.innerHTML, /磁盘空间不足：已暂停自动熔断写入以防孤儿状态/, 'persistence disk_full mapped to plain Chinese');
    assert.match(pop.innerHTML, /只读数据库连接失败，请检查数据库连通性与只读账号配置/, 'database error guidance shown');
    assert.match(pop.innerHTML, /存在告警投递失败，请前往系统设置测试通知渠道连通性/, 'alerting delivery failure guidance shown');
    assert.ok(!pop.innerHTML.includes('persistence_save_failed') && !pop.innerHTML.includes('disk_full'), 'raw error codes never leaked directly into guidance text');

    // 4. Escape closes popover and restores focus to #s2p-diag-pill-btn
    h.document.dispatchKeyDown('Escape');
    await wait(20);
    assert.equal(h.document.querySelector('#s2p-diag-popover'), null, 'Escape closes #s2p-diag-popover');
    assert.equal(h.document.activeElement && h.document.activeElement.id, 's2p-diag-pill-btn', 'Escape returns focus to #s2p-diag-pill-btn');

    // 5. Reopen popover then outside click closes it
    toolbar.dispatchEvent({ type: 'click', target: h.document.querySelector('#s2p-diag-pill-btn') });
    await wait(20);
    assert.ok(h.document.querySelector('#s2p-diag-popover'), 'popover reopened');
    h.document.dispatchClick(makeEl('div', { class: 'outside-node' }));
    await wait(20);
    assert.equal(h.document.querySelector('#s2p-diag-popover'), null, 'outside click closes popover');

    // 6. Priority 2..6 verification: 落盘异常 -> 只读库异常 -> 调度异常 ×99+ -> 查询超时 -> 告警投递异常 -> 运行降级
    diagPayload = {
      status: 'degraded',
      scheduler: { plugin_enabled: true, mode: 'auto', auto_apply_ready: true, consecutive_failures: 120, last_error_code: 'upstream_auth_failed_423' },
      persistence: { state_healthy: false, audit_healthy: true, safe_guard_active: false },
      database: { status: 'ok', pool_acquired: 1, pool_max: 10, olap_inflight: 0, olap_max: 4, timeouts_1h: 0 },
      alerting: { enabled: true, firing_count: 0, queue_dropped_total: 0, delivery_failures_24h: 0 }
    };
    await forceRefresh();
    assert.match(toolbar.innerHTML, /s2p-aq-diag-pill-crit[\s\S]*落盘异常/, 'priority 2: 落盘异常');

    diagPayload.persistence.state_healthy = true;
    diagPayload.database.status = 'error';
    await forceRefresh();
    assert.match(toolbar.innerHTML, /s2p-aq-diag-pill-crit[\s\S]*只读库异常/, 'priority 3: 只读库异常');

    diagPayload.database.status = 'ok';
    await forceRefresh();
    assert.match(toolbar.innerHTML, /s2p-aq-diag-pill-warn[\s\S]*调度异常 ×99\+/, 'priority 4: 调度异常 ×99+ caps >99');
    toolbar.dispatchEvent({ type: 'click', target: h.document.querySelector('#s2p-diag-pill-btn') });
    await wait(20);
    assert.match(h.document.querySelector('#s2p-diag-popover').innerHTML, /合规确认锁定 \(423\)/, '423 error mapped to plain Chinese');
    h.document.dispatchKeyDown('Escape');

    diagPayload.scheduler.consecutive_failures = 0;
    diagPayload.database.timeouts_1h = 2;
    await forceRefresh();
    assert.match(toolbar.innerHTML, /s2p-aq-diag-pill-warn[\s\S]*查询超时/, 'priority 5: 查询超时');

    diagPayload.database.timeouts_1h = 0;
    diagPayload.alerting.delivery_failures_24h = 1;
    await forceRefresh();
    assert.match(toolbar.innerHTML, /s2p-aq-diag-pill-warn[\s\S]*告警投递异常/, 'priority 6: 告警投递异常');

    diagPayload.alerting.delivery_failures_24h = 0;
    await forceRefresh();
    assert.match(toolbar.innerHTML, /s2p-aq-diag-pill-warn[\s\S]*运行降级/, 'priority 7: 运行降级');

    // 7. scheduler.plugin_enabled === false on /admin/accounts triggers graceful exit notice
    diagPayload.scheduler.plugin_enabled = false;
    await forceRefresh();
    assert.equal(h.document.querySelectorAll('[data-s2p-plugin="account-quality"]').length, 0, 'plugin_enabled=false on /admin/accounts tears down plugin');
    const notice = h.document.querySelector('#s2p-aq-disabled-notice');
    assert.ok(notice, 'disabled notice mounted after plugin_enabled=false on /admin/accounts');
    assert.equal(notice.getAttribute('data-s2p-plugin-notice'), 'account-quality', 'notice uses data-s2p-plugin-notice attribute');
  } finally {
    h.teardown();
  }
});

test('Scenario 43 (R5): Settings Card 1 dynamic health (normal, degraded + subtags, disabled WITHOUT teardown, HTTP 401/500 dashed 状态暂不可用 never fake green)', async () => {
  let diagMode = 'ok';
  const makeSettingsHarness = () => createHarness({
    pathname: '/admin/settings',
    hash: '#plugin-account-quality',
    fetchImpl: async (url) => {
      const u = String(url);
      if (u.includes('/api/plugins/diagnostics')) {
        if (diagMode === '401') return jsonResponse({ code: 401, message: 'unauthorized' }, 401);
        if (diagMode === '500') return jsonResponse({ code: 500, message: 'internal error' }, 500);
        if (diagMode === 'disabled') {
          return jsonResponse({
            code: 0,
            data: {
              status: 'ok',
              scheduler: { plugin_enabled: false, mode: 'disabled', auto_apply_ready: false, consecutive_failures: 0 },
              persistence: { state_healthy: true, audit_healthy: true, safe_guard_active: false },
              database: { status: 'ok', pool_acquired: 0, pool_max: 10, olap_inflight: 0, olap_max: 4, timeouts_1h: 0 },
              alerting: { enabled: false, firing_count: 0, queue_dropped_total: 0, delivery_failures_24h: 0 }
            }
          });
        }
        if (diagMode === 'degraded') {
          return jsonResponse({
            code: 0,
            data: {
              status: 'degraded',
              scheduler: { plugin_enabled: true, mode: 'auto', auto_apply_ready: true, consecutive_failures: 2, last_error_code: 'persistence_save_failed', last_tick_at: '2026-12-29T03:00:00Z' },
              persistence: { state_healthy: false, audit_healthy: true, safe_guard_active: true, last_error_code: 'disk_full' },
              database: { status: 'ok', pool_acquired: 3, pool_max: 10, olap_inflight: 2, olap_max: 4, timeouts_1h: 0 },
              alerting: { enabled: true, firing_count: 1, queue_dropped_total: 0, delivery_failures_24h: 0 }
            }
          });
        }
        return jsonResponse({
          code: 0,
          data: {
            status: 'ok',
            scheduler: { plugin_enabled: true, mode: 'auto', auto_apply_ready: true, consecutive_failures: 0, last_tick_at: '2026-12-29T03:00:00Z' },
            persistence: { state_healthy: true, audit_healthy: true, safe_guard_active: false },
            database: { status: 'ok', pool_acquired: 2, pool_max: 10, olap_inflight: 1, olap_max: 4, timeouts_1h: 0 },
            alerting: { enabled: true, firing_count: 0, queue_dropped_total: 0, delivery_failures_24h: 0 }
          }
        });
      }
      if (u.includes('/api/plugins/health')) {
        return jsonResponse({ code: 0, data: { status: diagMode === 'degraded' ? 'degraded' : 'ok', version: '1.0.0', uptime_sec: 3600, database: 'ok', enabled_plugins: diagMode === 'disabled' ? [] : ['account-quality'] } });
      }
      if (u.includes('/config')) return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 30, scoring: { enabled: true, scheduling: { mode: 'auto' } } } });
      if (u.includes('/metrics/batch')) return jsonResponse({ code: 0, data: { window: '1h', data_completeness: { ops_monitoring_enabled: true }, items: {} } });
      if (u.includes('/scoring/overview')) return jsonResponse({ code: 0, data: { auto_apply_ready: true, accounts: [] } });
      if (u.includes('/scheduling/admin-key')) return jsonResponse({ code: 0, data: { configured: true, source: 'env', auto_apply_ready: true } });
      if (u.includes('/alerts/config')) return jsonResponse({ code: 0, data: { policy: { enabled: true }, channels: [], runtime: {} } });
      return jsonResponse({ code: 0, data: {} });
    }
  });

  const h = makeSettingsHarness();
  h.mountSettingsHostDOM();
  const makeEl = (tag, attrs) => {
    const el = h.document.createElement(tag);
    for (const [k, v] of Object.entries(attrs || {})) el.setAttribute(k, String(v));
    return el;
  };

  try {
    h.boot();
    await wait(160);
    const panel = h.document.querySelector('#settings-panel-account-quality');
    assert.ok(panel, 'settings panel mounted');

    // 1. Healthy state: dynamic 运行正常 + 4-col grid, ZERO old hardcoded text
    assert.ok(!panel.innerHTML.includes('已启用 · 零源码侵入'), 'old hardcoded green badge completely removed');
    assert.match(panel.innerHTML, /data-s2p-sp-health-badge="ok"[\s\S]*运行正常/, 'Card 1 renders dynamic 运行正常');
    assert.match(panel.innerHTML, /s2p-aq-diag-sp-grid[\s\S]*自动调权[\s\S]*落盘正常[\s\S]*连接 2\/10[\s\S]*重型舱壁 1\/4/, '4-col runtime grid renders real metrics');

    // 2. Degraded state -> 降级运行 + subtags + left-bar crit/warn cards
    diagMode = 'degraded';
    panel.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-sp-diag-refresh': '1' }) });
    await wait(100);
    assert.match(panel.innerHTML, /s2p-aq-diag-badge-crit[^>]*data-s2p-sp-health-badge="degraded"[\s\S]*降级运行/, 'degraded crit badge shown');
    assert.match(panel.innerHTML, /s2p-aq-diag-subtag-crit[^>]*>落盘保护</, 'subtag 落盘保护 shown');
    assert.match(panel.innerHTML, /s2p-aq-diag-subtag-warn[^>]*>调度异常 ×2</, 'subtag 调度异常 ×2 shown');
    assert.match(panel.innerHTML, /s2p-aq-diag-sp-item-crit[\s\S]*落盘保护中/, 'persistence card highlighted with crit border');

    // 3. Disabled state on /admin/settings -> neutral 已停用 badge WITHOUT tearing down settings panel!
    diagMode = 'disabled';
    panel.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-sp-diag-refresh': '1' }) });
    await wait(100);
    assert.ok(h.document.querySelector('#settings-panel-account-quality'), 'settings panel NOT torn down when plugin_enabled=false');
    assert.equal(h.document.querySelector('#s2p-aq-disabled-notice'), null, 'no forced exit notice on /admin/settings for plugin_enabled=false');
    assert.match(panel.innerHTML, /s2p-aq-diag-badge-neutral[^>]*data-s2p-sp-health-badge="disabled"[\s\S]*已停用/, 'neutral 已停用 badge rendered');

    // 4. HTTP 401 -> dashed 状态暂不可用 + 需管理员鉴权 + NEVER fake green + honest — cards
    diagMode = '401';
    panel.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-sp-diag-refresh': '1' }) });
    await wait(100);
    assert.match(panel.innerHTML, /s2p-aq-diag-badge-unavail[^>]*data-s2p-sp-health-badge="unavailable"[\s\S]*状态暂不可用/, '401 renders dashed 状态暂不可用');
    assert.match(panel.innerHTML, /需管理员鉴权/, '401 shows 需管理员鉴权 subtag');
    assert.ok(!panel.innerHTML.includes('data-s2p-sp-health-badge="ok"'), '401 NEVER renders fake green ok badge');
    assert.match(panel.innerHTML, /诊断接口暂不可用/, '4 cards honestly show 诊断接口暂不可用');

    // 5. HTTP 500 -> dashed 状态暂不可用 (no fake green)
    diagMode = '500';
    panel.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-sp-diag-refresh': '1' }) });
    await wait(100);
    assert.match(panel.innerHTML, /s2p-aq-diag-badge-unavail[^>]*data-s2p-sp-health-badge="unavailable"[\s\S]*状态暂不可用/, '500 renders dashed 状态暂不可用');
    assert.ok(!panel.innerHTML.includes('data-s2p-sp-health-badge="ok"'), '500 NEVER renders fake green ok badge');
  } finally {
    h.teardown();
  }
});

test('Scenario 44 (R5): Unified 404 PLUGIN_DISABLED tears down even on ignore404:true & mounts self-contained #s2p-aq-disabled-notice (Light/Dark), while non-disabled 404 honors ignore404, & unmountAll cleans up', async () => {
  let audit404Reason = 'RUN_NOT_FOUND';
  const h = createHarness({
    pathname: '/admin/accounts',
    fetchImpl: async (url) => {
      const u = String(url);
      if (u.includes('/config')) return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0, scoring: { enabled: true } } });
      if (u.includes('/metrics/batch')) return jsonResponse({ code: 0, data: { window: '1h', data_completeness: { ops_monitoring_enabled: true }, items: {} } });
      if (u.includes('/daily/dates')) return jsonResponse({ code: 0, data: { dates: [] } });
      if (u.includes('/daily')) return jsonResponse({ code: 0, data: { date: '2026-12-29', pool_summary: {}, accounts: [] } });
      if (u.includes('/scheduling/audit')) {
        return jsonResponse({ code: 404, reason: audit404Reason, message: 'disabled or missing' }, 404);
      }
      return jsonResponse({ code: 0, data: {} });
    }
  });

  const makeEl = (tag, attrs) => {
    const el = h.document.createElement(tag);
    for (const [k, v] of Object.entries(attrs || {})) el.setAttribute(k, String(v));
    return el;
  };

  // Simulate Dark mode + proxy CSS
  h.document.documentElement.classList.add('dark');
  const proxyCss = h.document.createElement('link');
  proxyCss.setAttribute('rel', 'stylesheet');
  proxyCss.setAttribute('data-s2p-plugin-css', 'account-quality');
  h.document.head.appendChild(proxyCss);

  try {
    h.setAccountRows([{ id: 101, name: 'acc-101' }]);
    h.boot();
    await wait(120);

    const toolbar = h.document.querySelector('[data-s2p-role="toolbar"]');
    toolbar.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-action': 'sched-panel' }) });
    await wait(100);
    const drawer = h.document.querySelector('.s2p-aq-drawer-backdrop');

    // 1. Non-disabled 404 (RUN_NOT_FOUND) on ignore404:true endpoint -> NO teardown
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-sched-tab': 'audit' }) });
    await wait(100);
    assert.ok(h.document.querySelector('[data-s2p-role="toolbar"]'), 'non-disabled 404 honors ignore404 without teardown');
    assert.equal(h.document.querySelector('#s2p-aq-disabled-notice'), null, 'no disabled notice on normal 404');

    // 2. 404 with reason: PLUGIN_DISABLED on SAME ignore404:true endpoint -> MUST teardown + mount self-contained notice
    audit404Reason = 'PLUGIN_DISABLED';
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-audit-refresh': '1' }) });
    await wait(100);

    assert.equal(h.document.querySelectorAll('[data-s2p-plugin="account-quality"]').length, 0, 'all plugin DOM removed');
    assert.equal(h.document.querySelectorAll('link[data-s2p-plugin-css="account-quality"]').length, 0, 'proxy CSS removed');
    const notice = h.document.querySelector('#s2p-aq-disabled-notice');
    assert.ok(notice, '#s2p-aq-disabled-notice mounted after teardownPermanent');
    assert.equal(notice.getAttribute('data-s2p-plugin-notice'), 'account-quality', 'uses independent notice attr');
    assert.equal(notice.getAttribute('data-s2p-plugin'), null, 'must NOT carry data-s2p-plugin attr');
    assert.equal(notice.style.backgroundColor, '#1e293b', 'Dark mode inline surface #1e293b applied');
    assert.match(notice.textContent, /账号质量插件已被停用，当前面板已安全卸载/, 'exact external disable copy');

    // 3. unmountAll() removes notice and clears timers cleanly
    h.window.__SUB2API_PLUGINS__.unmountAll();
    assert.equal(h.document.querySelector('#s2p-aq-disabled-notice'), null, 'unmountAll clears #s2p-aq-disabled-notice');
  } finally {
    h.teardown();
  }
});

test('Scenario 45 (R5): persistence_warnings & guardrail_warnings inline bars alongside primary Apply/Rollback results + partial_failed rollbackable & 部分生效 badge', async () => {
  let rollbackMode = 'success_with_guardrail';
  const h = createHarness({
    pathname: '/admin/accounts',
    fetchImpl: async (url, init) => {
      const u = String(url);
      if (u.includes('/config')) return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0, scoring: { enabled: true, scheduling: { mode: 'auto' } } } });
      if (u.includes('/metrics/batch')) return jsonResponse({ code: 0, data: { window: '1h', data_completeness: { ops_monitoring_enabled: true }, items: {} } });
      if (u.includes('/scoring/overview')) {
        return jsonResponse({
          code: 0,
          data: {
            auto_apply_ready: true,
            scheduling_mode: 'auto',
            accounts: [{ account_id: 301, account_name: 'acc-301', current_priority: 50, projected_priority: 65, score: 88, tier: 'T1' }]
          }
        });
      }
      if (u.includes('/scheduling/apply')) {
        return jsonResponse({
          code: 0,
          data: {
            run_id: 'run-apply-pw-1',
            dry_run: false,
            summary: { applied: 3, skipped: 0, failed: 0 },
            changes: [{ account_id: 301, account_name: 'acc-301', old_priority: 50, new_priority: 65, status: 'applied' }],
            persistence_warnings: ['state_save_failed:disk_full', 'write /data/plugins/account-quality/state.json failed <script>alert(1)</script>']
          }
        });
      }
      if (u.includes('/scheduling/audit')) {
        return jsonResponse({
          code: 0,
          data: {
            entries: [{
              run_id: 'run-pf-1',
              executed_at: '2026-12-29T03:00:00Z',
              trigger: 'auto',
              dry_run: false,
              summary: { applied: 0, failed: 1, partial_failed: 1 },
              changes: [{
                account_id: 301,
                account_name: 'acc-301',
                old_priority: 50,
                new_priority: 75,
                priority_delta: 25,
                old_schedulable: true,
                new_schedulable: false,
                schedulable_changed: true,
                status: 'partial_failed',
                priority_applied: true,
                schedulable_applied: false,
                reason: 'step2_timeout; compensation_failed_500'
              }]
            }],
            total_available: 1,
            has_more: false
          }
        });
      }
      if (u.includes('/scheduling/rollback')) {
        const body = JSON.parse((init && init.body) || '{}');
        if (body.dry_run) {
          return jsonResponse({
            code: 0,
            data: {
              run_id: 'rb-preview',
              changes: [{ account_id: 301, account_name: 'acc-301', old_priority: 75, new_priority: 50, status: 'dry_run' }]
            }
          });
        }
        if (rollbackMode === 'partial_modal') {
          return jsonResponse({
            code: 0,
            data: {
              run_id: 'rb-partial-1',
              paused_auto_mode: true,
              summary: { applied: 1, failed: 1, partial_failed: 1 },
              changes: [
                { account_id: 301, account_name: 'acc-301', status: 'applied', http_status: 200 },
                { account_id: 302, account_name: 'acc-302', status: 'partial_failed', http_status: 502, reason: 'step2 failed' }
              ],
              persistence_warnings: ['audit_append_failed:permission_denied'],
              guardrail_warnings: ['已达 500 个固定账号上限，本次回滚未能全部固定']
            }
          });
        }
        return jsonResponse({
          code: 0,
          data: {
            run_id: 'rb-ok-1',
            paused_auto_mode: true,
            scheduling_mode_after: 'dry_run',
            summary: { applied: 1, failed: 0 },
            changes: [{ account_id: 301, account_name: 'acc-301', status: 'applied' }],
            guardrail_warnings: ['pin_limit_reached: pinned 500, skipped 2 of 5 rolled-back account(s) (max 500 pinned)']
          }
        });
      }
      if (u.includes('/daily')) return jsonResponse({ code: 0, data: { date: '2026-12-29', pool_summary: {}, accounts: [] } });
      return jsonResponse({ code: 0, data: {} });
    }
  });

  const makeEl = (tag, attrs) => {
    const el = h.document.createElement(tag);
    for (const [k, v] of Object.entries(attrs || {})) el.setAttribute(k, String(v));
    return el;
  };

  try {
    h.setAccountRows([{ id: 301, name: 'acc-301' }]);
    h.boot();
    await wait(120);

    const toolbar = h.document.querySelector('[data-s2p-role="toolbar"]');
    toolbar.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-action': 'sched-panel' }) });
    await wait(80);
    const drawer = h.document.querySelector('.s2p-aq-drawer-backdrop');

    // 1. Apply result preserves green success AND renders red persistence warning bar (path sanitized + XSS escaped)
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-sched-tab': 'overview' }) });
    await wait(100);
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-apply-live-start': '1' }) });
    await wait(20);
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-apply-live-confirm': '1' }) });
    await wait(120);

    assert.match(drawer.innerHTML, /s2p-aq-apply-result-ok[\s\S]*优先级已同步至 Sub2API：成功 3 个/, 'primary green success result preserved');
    assert.match(drawer.innerHTML, /s2p-aq-pw-alert-crit[\s\S]*本地落盘警告[\s\S]*磁盘空间不足/, 'red persistence warning rendered in parallel');
    assert.ok(!drawer.innerHTML.includes('/data/plugins/account-quality/state.json'), 'raw OS path stripped from warning text');
    assert.ok(!drawer.innerHTML.includes('<script>alert(1)</script>'), 'warning XSS escaped');

    // Dismiss apply result cleanly
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-apply-dismiss': '1' }) });
    await wait(20);
    assert.ok(!drawer.innerHTML.includes('data-s2p-apply-result="1"'), 'apply dismiss button clears result banner');

    // 2. Audit tab: partial_failed renders 部分生效 badge & BOTH batch and row rollback buttons are ENABLED
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-sched-tab': 'audit' }) });
    await wait(100);
    assert.match(drawer.innerHTML, /s2p-aq-diag-st-partial[^>]*>部分生效</, 'partial_failed row renders 部分生效 badge');
    assert.doesNotMatch(drawer.innerHTML, /data-s2p-rb-preview-batch="run-pf-1"[^>]*disabled/, 'batch rollback button ENABLED for partial_failed batch');
    assert.doesNotMatch(drawer.innerHTML, /data-s2p-rb-preview-row="run-pf-1"[^>]*disabled/, 'row rollback button ENABLED for partial_failed row');

    // 3. Rollback success with guardrail_warnings -> Audit Banner keeps green success + amber guardrail bar
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-rb-preview-batch': 'run-pf-1' }) });
    await wait(80);
    const rbModal = h.document.querySelector('.s2p-aq-rb-modal-backdrop');
    assert.ok(rbModal, 'rollback modal opened for partial_failed batch');
    rbModal.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-rb-confirm': '1' }) });
    await wait(120);
    assert.match(drawer.innerHTML, /data-s2p-audit-banner="1"[\s\S]*已回滚 1 个账号[\s\S]*s2p-aq-pw-alert-warn[\s\S]*保护护栏提醒[\s\S]*已达 500 个固定账号上限/, 'Audit Banner keeps success + shows amber guardrail warning');

    // 4. Rollback partial-failure modal renders warnings bars & 部分生效 row badge
    rollbackMode = 'partial_modal';
    drawer.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-rb-preview-batch': 'run-pf-1' }) });
    await wait(80);
    const rbModal2 = h.document.querySelector('.s2p-aq-rb-modal-backdrop');
    rbModal2.dispatchEvent({ type: 'click', target: makeEl('button', { 'data-s2p-rb-confirm': '1' }) });
    await wait(100);
    assert.match(rbModal2.innerHTML, /s2p-aq-pw-alert-crit[\s\S]*数据目录缺少写权限/, 'partial modal renders crit persistence warning');
    assert.match(rbModal2.innerHTML, /s2p-aq-pw-alert-warn[\s\S]*已达 500 个固定账号上限/, 'partial modal renders amber guardrail warning');
    assert.match(rbModal2.innerHTML, /s2p-aq-diag-st-partial[^>]*>部分生效</, 'partial modal renders 部分生效 status badge');
  } finally {
    h.teardown();
  }
});

test('Scenario 46 (R5): 3 P1 bug fixes — (1) sched.applying close-and-reopen zero deadlock, (2) fetchBatchIds stale failure never overwrites newer success, (3) v2 toggles input dedup fires single preview', async () => {
  // ---- Subtest A: Bug 1 (sched.applying deadlock) + Bug 2 (fetchBatchIds stale failure overwrite) ----
  let batchCallNum = 0;
  let rejectBatch1 = null;
  let resolveSlowApply = null;
  let applyDryAborted = false;

  const h1 = createHarness({
    pathname: '/admin/accounts',
    fetchImpl: async (url, init) => {
      const u = String(url);
      if (u.includes('/config')) return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0, scoring: { enabled: true, scheduling: { mode: 'auto' } } } });
      if (u.includes('/metrics/batch')) {
        batchCallNum += 1;
        const myCall = batchCallNum;
        if (myCall === 1) {
          // Slow first batch (will fail with HTTP 500 AFTER batch 2 succeeds)
          return new Promise((resolve, reject) => {
            rejectBatch1 = () => resolve(jsonResponse({ code: 500, message: 'stale 500' }, 500));
          });
        }
        return jsonResponse({
          code: 0,
          data: {
            window: '1h',
            data_completeness: { ops_monitoring_enabled: true },
            items: {
              '401': { account_id: 401, health_grade: 'healthy', health_score: 95, total_requests: 20, success_count: 20, error_count: 0, error_rate_pct: 0, ttft_p95_ms: 800, health_reasons: [] }
            }
          }
        });
      }
      if (u.includes('/scoring/overview')) {
        return jsonResponse({ code: 0, data: { auto_apply_ready: true, scheduling_mode: 'auto', accounts: [{ account_id: 401, account_name: 'acc-401', current_priority: 50, projected_priority: 60 }] } });
      }
      if (u.includes('/scheduling/apply')) {
        const body = JSON.parse((init && init.body) || '{}');
        if (body.dry_run && init && init.signal) {
          init.signal.addEventListener('abort', () => { applyDryAborted = true; });
        }
        return new Promise((resolve) => {
          resolveSlowApply = () => resolve(jsonResponse({ code: 0, data: { run_id: 'r-late', dry_run: !!body.dry_run, summary: { applied: 1, skipped: 0, failed: 0 }, changes: [] } }));
        });
      }
      if (u.includes('/daily')) return jsonResponse({ code: 0, data: { date: '2026-12-29', pool_summary: {}, accounts: [] } });
      return jsonResponse({ code: 0, data: {} });
    }
  });

  const makeEl1 = (tag, attrs) => {
    const el = h1.document.createElement(tag);
    for (const [k, v] of Object.entries(attrs || {})) el.setAttribute(k, String(v));
    return el;
  };

  try {
    h1.setAccountRows([{ id: 401, name: 'acc-401' }]);
    h1.boot();
    await wait(100);
    assert.equal(batchCallNum, 1, 'initial slow batch #1 in flight');

    // Trigger batch #2 (fast 200) via adding a second row (non-aborting incremental batch) so BOTH #1 and #2 overlap!
    h1.setAccountRows([{ id: 401, name: 'acc-401' }, { id: 402, name: 'acc-402' }]);
    await wait(140);
    assert.ok(batchCallNum >= 2, 'newer batch #2 completed successfully');

    // Now let stale batch #1 fail with 500 AFTER batch #2 succeeded -> MUST NOT set state.lastError (.s2p-aq-err-chip)
    rejectBatch1();
    await wait(60);
    const toolbar1 = h1.document.querySelector('[data-s2p-role="toolbar"]');
    assert.ok(!toolbar1.innerHTML.includes('s2p-aq-err-chip'), 'Bug 2 fixed: stale batch #1 failure must NEVER overwrite newer success with error chip');

    // Bug 1: Open sched drawer, trigger dry_run apply, close drawer while in-flight, reopen -> NOT deadlocked!
    toolbar1.dispatchEvent({ type: 'click', target: makeEl1('button', { 'data-s2p-action': 'sched-panel' }) });
    await wait(80);
    const drawer1 = h1.document.querySelector('.s2p-aq-drawer-backdrop');
    drawer1.dispatchEvent({ type: 'click', target: makeEl1('button', { 'data-s2p-sched-tab': 'overview' }) });
    await wait(80);
    drawer1.dispatchEvent({ type: 'click', target: makeEl1('button', { 'data-s2p-apply-dry': '1' }) });
    await wait(20);
    assert.match(drawer1.innerHTML, /data-s2p-apply-dry="1"[^>]*disabled/, 'dry-run button disabled while applying');

    // Close drawer while apply is in-flight -> dry_run aborted & sched.applying reset
    drawer1.dispatchEvent({ type: 'click', target: makeEl1('button', { 'data-s2p-sched-close': '1' }) });
    await wait(20);
    assert.equal(applyDryAborted, true, 'closing drawer aborts dry_run apply request');

    // Reopen drawer -> apply buttons MUST be immediately clickable (zero deadlock!)
    toolbar1.dispatchEvent({ type: 'click', target: makeEl1('button', { 'data-s2p-action': 'sched-panel' }) });
    await wait(60);
    const drawer2 = h1.document.querySelector('.s2p-aq-drawer-backdrop');
    drawer2.dispatchEvent({ type: 'click', target: makeEl1('button', { 'data-s2p-sched-tab': 'overview' }) });
    await wait(60);
    assert.doesNotMatch(drawer2.innerHTML, /data-s2p-apply-dry="1"[^>]*disabled/, 'Bug 1 fixed: dry-run button NOT deadlocked after close & reopen');
    assert.match(drawer2.innerHTML, /data-s2p-apply-live-start="1"/, 'Bug 1 fixed: live apply CTA restored after close & reopen');
    if (resolveSlowApply) resolveSlowApply();
  } finally {
    h1.teardown();
  }

  // ---- Subtest B: QA P2-1 / Bug 3 (v2 toggles input-alone 0 requests & 0 re-renders, then change fires exact 1 preview) ----
  let previewCalls = 0;
  const h2 = createHarness({
    pathname: '/admin/settings',
    hash: '#plugin-account-quality',
    fetchImpl: async (url) => {
      const u = String(url);
      if (u.includes('/scoring/preview-curve')) {
        previewCalls += 1;
        return jsonResponse({ code: 0, data: { points: [], accounts: [] } });
      }
      if (u.includes('/config')) return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 30, scoring: { enabled: true, algorithm_version: 'v2' } } });
      if (u.includes('/metrics/batch')) return jsonResponse({ code: 0, data: { window: '1h', data_completeness: { ops_monitoring_enabled: true }, items: {} } });
      if (u.includes('/alerts/config')) return jsonResponse({ code: 0, data: { policy: { enabled: false }, channels: [], runtime: {} } });
      return jsonResponse({ code: 0, data: {} });
    }
  });
  h2.mountSettingsHostDOM();
  try {
    h2.boot();
    await wait(160);
    const panel = h2.document.querySelector('#settings-panel-account-quality');
    const protoDesc = Object.getOwnPropertyDescriptor(Object.getPrototypeOf(panel), 'innerHTML');
    let panelRenderCount = 0;
    Object.defineProperty(panel, 'innerHTML', {
      configurable: true,
      get() { return protoDesc.get.call(this); },
      set(val) {
        panelRenderCount += 1;
        return protoDesc.set.call(this, val);
      }
    });

    const v2Fields = [
      'scoring.v2.ttft_circuit_break_enabled',
      'scoring.v2.ttft_circuit_break_disable_schedulable',
      'scoring.v2.cold_start_explore_enabled'
    ];
    for (const fieldName of v2Fields) {
      const cb = h2.document.createElement('input');
      cb.setAttribute('data-s2p-sp-field', fieldName);
      cb.checked = true;

      // Step 1: Dispatch ONLY 'input' and wait past preview debounce (>300ms) -> 0 preview requests AND 0 re-renders
      const beforeInputCalls = previewCalls;
      panelRenderCount = 0;
      panel.dispatchEvent({ type: 'input', target: cb });
      await wait(360);
      assert.equal(previewCalls - beforeInputCalls, 0, `${fieldName}: input alone must fire 0 preview requests`);
      assert.equal(panelRenderCount, 0, `${fieldName}: input alone must trigger 0 panel re-renders`);

      // Step 2: Dispatch 'change' and wait past preview debounce -> exact 1 preview request
      const beforeChangeCalls = previewCalls;
      panel.dispatchEvent({ type: 'change', target: cb });
      await wait(360);
      assert.equal(previewCalls - beforeChangeCalls, 1, `${fieldName}: change must fire exact 1 preview request`);
      assert.ok(panelRenderCount >= 1, `${fieldName}: change must re-render panel`);
    }
  } finally {
    h2.teardown();
  }
});

test('Scenario 47 (R5 Fixes): UIUX P0-1/P2-1/P2-3/P2-4 + QA P1-10/P2-9 regressions', async () => {
  // ---- Part A: UIUX P0-1 (detached anchor fallback to live #s2p-diag-pill-btn & real offsetHeight flip) ----
  const hPos = createHarness({
    pathname: '/admin/accounts',
    fetchImpl: async (url) => {
      const u = String(url);
      if (u.includes('/api/plugins/diagnostics')) {
        return jsonResponse({
          code: 0,
          data: {
            status: 'degraded',
            scheduler: { plugin_enabled: true, mode: 'auto', auto_apply_ready: true, consecutive_failures: 3, last_error_code: 'persistence_save_failed', last_tick_at: '2026-12-29T03:00:00Z' },
            persistence: { state_healthy: false, audit_healthy: true, safe_guard_active: true, last_error_code: 'disk_full' },
            database: { status: 'ok', pool_acquired: 1, pool_max: 10, olap_inflight: 0, olap_max: 4, timeouts_1h: 0 },
            alerting: { enabled: true, firing_count: 0, queue_dropped_total: 0, delivery_failures_24h: 0 }
          }
        });
      }
      if (u.includes('/config')) return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0, scoring: { enabled: true } } });
      if (u.includes('/metrics/batch')) return jsonResponse({ code: 0, data: { window: '1h', data_completeness: { ops_monitoring_enabled: true }, items: {} } });
      return jsonResponse({ code: 0, data: {} });
    }
  });
  hPos.window.innerWidth = 1440;
  hPos.window.innerHeight = 900;
  try {
    hPos.setAccountRows([{ id: 701, name: 'acc-701' }]);
    hPos.boot();
    await wait(120);

    const toolbar = hPos.document.querySelector('[data-s2p-role="toolbar"]');
    const origPill = hPos.document.querySelector('#s2p-diag-pill-btn');
    assert.ok(origPill, 'initial diag pill rendered');

    // Simulate real browser behavior: detached elements return {0,0,0,0}, connected live pill sits on right side of 1440px viewport
    let liveRect = { left: 1080, top: 88, right: 1210, bottom: 118, width: 130, height: 30 };
    const origProtoRect = Object.getPrototypeOf(origPill).getBoundingClientRect;
    Object.getPrototypeOf(origPill).getBoundingClientRect = function () {
      if (this.id === 's2p-diag-pill-btn') {
        if (!this.isConnected) return { left: 0, top: 0, right: 0, bottom: 0, width: 0, height: 0 };
        return liveRect;
      }
      return origProtoRect.call(this);
    };

    toolbar.dispatchEvent({ type: 'click', target: origPill });
    await wait(30);
    assert.equal(origPill.isConnected, false, 'renderToolbar detached the original clicked pill button');
    const pop = hPos.document.querySelector('#s2p-diag-popover');
    assert.ok(pop, 'diag popover mounted in portal');
    assert.equal(pop.style.left, '810px', 'P0-1: popover right-aligned to live pill (1210 - 400 = 810px), NEVER 12px');
    assert.equal(pop.style.top, '124px', 'P0-1: popover anchored below live pill (118 + 6 = 124px), NEVER 6px');

    // Verify real offsetHeight is measured for upward flip when near bottom of viewport
    liveRect = { left: 1080, top: 760, right: 1210, bottom: 790, width: 130, height: 30 };
    pop.offsetHeight = 260;
    // Trigger re-render of popover via refresh icon inside popover
    const refreshBtn = hPos.document.createElement('button');
    refreshBtn.setAttribute('data-s2p-diag-refresh', '1');
    pop.dispatchEvent({ type: 'click', target: refreshBtn });
    await wait(80);
    assert.equal(pop.style.top, '494px', 'P0-1: upward flip uses real measured offsetHeight (760 - 260 - 6 = 494px)');
  } finally {
    hPos.teardown();
  }

  // ---- Part B: UIUX P2-1 (unavail no dot) & P2-4 (db.status=disabled / null olap -> —/—) ----
  let settingsDiagMode = '401';
  const hSet = createHarness({
    pathname: '/admin/settings',
    hash: '#plugin-account-quality',
    fetchImpl: async (url) => {
      const u = String(url);
      if (u.includes('/api/plugins/diagnostics')) {
        if (settingsDiagMode === '401') return jsonResponse({ code: 401, message: 'unauthorized' }, 401);
        return jsonResponse({
          code: 0,
          data: {
            status: 'ok',
            scheduler: { plugin_enabled: true, mode: 'dry_run', auto_apply_ready: false, consecutive_failures: 0 },
            persistence: { state_healthy: true, audit_healthy: true, safe_guard_active: false },
            database: { status: 'disabled', pool_acquired: null, pool_max: null, olap_inflight: null, olap_max: null, timeouts_1h: 0 },
            alerting: { enabled: false, firing_count: 0, queue_dropped_total: 0, delivery_failures_24h: 0 }
          }
        });
      }
      if (u.includes('/api/plugins/health')) return jsonResponse({ code: 0, data: { status: 'ok', version: '1.7.0', uptime_sec: 100, database: 'disabled', enabled_plugins: ['account-quality'] } });
      if (u.includes('/config')) return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 30, scoring: { enabled: true } } });
      if (u.includes('/metrics/batch')) return jsonResponse({ code: 0, data: { window: '1h', data_completeness: { ops_monitoring_enabled: true }, items: {} } });
      if (u.includes('/alerts/config')) return jsonResponse({ code: 0, data: { policy: { enabled: false }, channels: [], runtime: {} } });
      return jsonResponse({ code: 0, data: {} });
    }
  });
  hSet.mountSettingsHostDOM();
  try {
    hSet.boot();
    await wait(140);
    const panel = hSet.document.querySelector('#settings-panel-account-quality');
    assert.ok(panel, 'settings panel mounted');
    // P2-1: unavail state renders clean — without any solid dot inside .s2p-aq-diag-sp-val
    const spValMatches = panel.innerHTML.match(/<div class="s2p-aq-diag-sp-val">[\s\S]*?<\/div>/g) || [];
    assert.equal(spValMatches.length, 4, '4 diagnostic summary cards rendered in unavail state');
    for (const chunk of spValMatches) {
      assert.ok(!chunk.includes('s2p-aq-dot'), 'P2-1: unavail summary card must NOT render solid dot next to —');
      assert.ok(chunk.includes('<span>—</span>'), 'P2-1: unavail summary card renders clean —');
    }

    // P2-4: db.status === 'disabled' displays 重型舱壁 —/— (NOT 0/0)
    settingsDiagMode = 'db_disabled';
    const refBtn = hSet.document.createElement('button');
    refBtn.setAttribute('data-s2p-sp-diag-refresh', '1');
    panel.dispatchEvent({ type: 'click', target: refBtn });
    await wait(100);
    assert.match(panel.innerHTML, /重型舱壁 —\/—/, 'P2-4: disabled/null olap renders —/— consistent with popover');
    assert.ok(!panel.innerHTML.includes('重型舱壁 0/0'), 'P2-4: must NOT fall back to 0/0 when db is disabled/null');
  } finally {
    hSet.teardown();
  }

  // ---- Part C: UIUX P2-3 (/app/ path sanitization) + QA P1-10 (404 business reasons, clearSchedLoadingFlags, runSchedulingApply sync throw) ----
  let applyCallCount = 0;
  let applyBehavior = 'pending';
  let resolveLiveApply = null;
  let overviewReturnRunNotFound = false;
  const hQa = createHarness({
    pathname: '/admin/accounts',
    fetchImpl: (url, init) => {
      const u = String(url);
      if (u.includes('/scheduling/apply')) {
        applyCallCount += 1;
        if (applyBehavior === 'sync_throw') {
          throw new Error('sync fetch boom');
        }
        if (applyBehavior === 'pending') {
          return new Promise((resolve) => {
            resolveLiveApply = () => resolve(jsonResponse({
              code: 0,
              data: {
                run_id: 'run-live-1',
                dry_run: false,
                summary: { applied: 1, skipped: 0, failed: 0 },
                changes: [],
                persistence_warnings: ['open /app/secret/state.json permission denied']
              }
            }));
          });
        }
        return Promise.resolve(jsonResponse({
          code: 0,
          data: {
            run_id: 'run-after-sync-err',
            dry_run: true,
            summary: { applied: 0, skipped: 0, failed: 0 },
            changes: [],
            persistence_warnings: ['open /app/secret/state.json permission denied']
          }
        }));
      }
      if (u.includes('/accounts/801/detail')) {
        return Promise.resolve(jsonResponse({ code: 404, reason: 'ACCOUNT_NOT_FOUND', message: 'account not found' }, 404));
      }
      if (u.includes('/scoring/overview')) {
        if (overviewReturnRunNotFound) {
          return Promise.resolve(jsonResponse({ code: 404, reason: 'RUN_NOT_FOUND', message: 'run missing' }, 404));
        }
        return Promise.resolve(jsonResponse({
          code: 0,
          data: {
            auto_apply_ready: true,
            scheduling_mode: 'auto',
            accounts: [{ account_id: 801, account_name: 'acc-801', current_priority: 50, projected_priority: 65, score: 80, tier: 'T1' }]
          }
        }));
      }
      if (u.includes('/config')) return Promise.resolve(jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0, scoring: { enabled: true, scheduling: { mode: 'auto' } } } }));
      if (u.includes('/metrics/batch')) {
        return Promise.resolve(jsonResponse({
          code: 0,
          data: {
            window: '1h',
            data_completeness: { ops_monitoring_enabled: true },
            items: {
              '801': { account_id: 801, health_grade: 'healthy', health_score: 90, total_requests: 10, success_count: 10, error_count: 0, error_rate_pct: 0, ttft_p95_ms: 500, health_reasons: [] }
            }
          }
        }));
      }
      if (u.includes('/daily')) return Promise.resolve(jsonResponse({ code: 0, data: { date: '2026-12-29', pool_summary: {}, accounts: [] } }));
      return Promise.resolve(jsonResponse({ code: 0, data: {} }));
    }
  });
  const makeElQa = (tag, attrs) => {
    const el = hQa.document.createElement(tag);
    for (const [k, v] of Object.entries(attrs || {})) el.setAttribute(k, String(v));
    return el;
  };
  try {
    hQa.setAccountRows([{ id: 801, name: 'acc-801' }]);
    hQa.boot();
    await wait(120);

    // 1. P1-10a: Clicking deleted account -> 404 ACCOUNT_NOT_FOUND must NOT teardown plugin & shows 账号不存在或已删除
    const td801 = hQa.tbody.children[0].querySelector('td[data-s2p-col="status"]');
    assert.ok(td801, 'status cell mounted for 801');
    hQa.document.dispatchClick(td801);
    await wait(80);
    assert.ok(hQa.document.querySelector('[data-s2p-role="toolbar"]'), 'P1-10: 404 ACCOUNT_NOT_FOUND must NOT teardown plugin');
    assert.equal(hQa.document.querySelector('#s2p-aq-disabled-notice'), null, 'P1-10: no PLUGIN_DISABLED notice on ACCOUNT_NOT_FOUND');
    const detailDrawer = hQa.document.querySelector('.s2p-aq-drawer-backdrop');
    assert.ok(detailDrawer, 'detail drawer stays mounted');
    assert.match(detailDrawer.innerHTML, /账号不存在或已删除/, 'P1-10: detail drawer shows 账号不存在或已删除');
    assert.ok(!detailDrawer.innerHTML.includes('正在加载时序趋势与错误明细'), 'P1-10: drawerLoading cleared on 404');
    // Close detail drawer
    detailDrawer.dispatchEvent({ type: 'click', target: makeElQa('button', { 'data-s2p-drawer-close': '1' }) });
    await wait(20);

    // 2. P1-10b: Business 404 (RUN_NOT_FOUND) even without ignore404 must NOT teardown plugin
    const toolbar = hQa.document.querySelector('[data-s2p-role="toolbar"]');
    toolbar.dispatchEvent({ type: 'click', target: makeElQa('button', { 'data-s2p-action': 'sched-panel' }) });
    await wait(60);
    const schedDrawer = hQa.document.querySelector('.s2p-aq-drawer-backdrop');
    overviewReturnRunNotFound = true;
    schedDrawer.dispatchEvent({ type: 'click', target: makeElQa('button', { 'data-s2p-sched-tab': 'overview' }) });
    await wait(80);
    assert.ok(hQa.document.querySelector('[data-s2p-role="toolbar"]'), 'P1-10: explicit business 404 (RUN_NOT_FOUND) on non-ignore404 endpoint must NOT teardown plugin');
    assert.equal(hQa.document.querySelector('#s2p-aq-disabled-notice'), null, 'P1-10: no disabled notice for RUN_NOT_FOUND');

    // Load overview cleanly
    overviewReturnRunNotFound = false;
    schedDrawer.dispatchEvent({ type: 'click', target: makeElQa('button', { 'data-s2p-sched-refresh': '1' }) });
    await wait(80);

    // 3. P1-10c: Live Apply in-flight + switching tab / clicking refresh (clearSchedLoadingFlags) MUST NOT unlock sched.applying
    applyBehavior = 'pending';
    schedDrawer.dispatchEvent({ type: 'click', target: makeElQa('button', { 'data-s2p-apply-live-start': '1' }) });
    await wait(15);
    schedDrawer.dispatchEvent({ type: 'click', target: makeElQa('button', { 'data-s2p-apply-live-confirm': '1' }) });
    await wait(20);
    assert.equal(applyCallCount, 1, 'live apply initiated once');

    // Trigger clearSchedLoadingFlags() via tab switch & refresh while live Apply is still in-flight
    schedDrawer.dispatchEvent({ type: 'click', target: makeElQa('button', { 'data-s2p-sched-tab': 'daily' }) });
    await wait(40);
    schedDrawer.dispatchEvent({ type: 'click', target: makeElQa('button', { 'data-s2p-sched-tab': 'overview' }) });
    await wait(40);
    schedDrawer.dispatchEvent({ type: 'click', target: makeElQa('button', { 'data-s2p-sched-refresh': '1' }) });
    await wait(40);

    assert.match(schedDrawer.innerHTML, /data-s2p-apply-dry="1"[^>]*disabled/, 'P1-10: sched.applying stays locked after clearSchedLoadingFlags()');
    // Attempt duplicate live apply -> must be blocked
    schedDrawer.dispatchEvent({ type: 'click', target: makeElQa('button', { 'data-s2p-apply-live-confirm': '1' }) });
    await wait(20);
    assert.equal(applyCallCount, 1, 'P1-10: duplicate live Apply blocked while in-flight');

    // Resolve live Apply -> also verifies UIUX P2-3 (/app/secret/state.json sanitized!)
    resolveLiveApply();
    await wait(100);
    assert.ok(!schedDrawer.innerHTML.includes('/app/secret/state.json'), 'P2-3: /app/ path stripped from warning text');
    assert.match(schedDrawer.innerHTML, /\[已脱敏路径\]/, 'P2-3: /app/ path replaced with [已脱敏路径]');

    // 4. P1-10d: Synchronous throw inside runSchedulingApply resets sched.applying via finalizeApply() (no deadlock)
    applyBehavior = 'sync_throw';
    schedDrawer.dispatchEvent({ type: 'click', target: makeElQa('button', { 'data-s2p-apply-dry': '1' }) });
    await wait(30);
    assert.equal(applyCallCount, 2, 'sync-throw apply attempt reached fetch');
    assert.match(schedDrawer.innerHTML, /sync fetch boom/, 'P1-10: sync throw surfaced in applyError');
    assert.doesNotMatch(schedDrawer.innerHTML, /data-s2p-apply-dry="1"[^>]*disabled/, 'P1-10: sched.applying unlocked after sync throw');

    // Verify subsequent apply works cleanly
    applyBehavior = 'ok';
    schedDrawer.dispatchEvent({ type: 'click', target: makeElQa('button', { 'data-s2p-apply-dry': '1' }) });
    await wait(60);
    assert.equal(applyCallCount, 3, 'P1-10: subsequent apply succeeds without deadlock');
  } finally {
    hQa.teardown();
  }

  // ---- Part D: QA P2-9 (skipped stale incremental batch failure still populates failedIds and exits skeleton) ----
  let p29BatchCalls = 0;
  let failStaleBatch1 = null;
  const hP29 = createHarness({
    pathname: '/admin/accounts',
    fetchImpl: async (url) => {
      const u = String(url);
      if (u.includes('/config')) return jsonResponse({ code: 0, data: { default_window: '1h', auto_refresh_seconds: 0, scoring: { enabled: true } } });
      if (u.includes('/metrics/batch')) {
        p29BatchCalls += 1;
        if (p29BatchCalls === 1) {
          // Batch #1 requests 501 only, fails AFTER batch #2 succeeds for 502
          return new Promise((resolve) => {
            failStaleBatch1 = () => resolve(jsonResponse({ code: 500, message: 'stale 500 for 501' }, 500));
          });
        }
        // Batch #2 incrementally fetches 502 and succeeds (does NOT include 501!)
        return jsonResponse({
          code: 0,
          data: {
            window: '1h',
            data_completeness: { ops_monitoring_enabled: true },
            items: {
              '502': { account_id: 502, health_grade: 'healthy', health_score: 92, total_requests: 15, success_count: 15, error_count: 0, error_rate_pct: 0, ttft_p95_ms: 400, health_reasons: [] }
            }
          }
        });
      }
      return jsonResponse({ code: 0, data: {} });
    }
  });
  try {
    hP29.setAccountRows([{ id: 501, name: 'acc-501' }]);
    hP29.boot();
    await wait(100);
    assert.equal(p29BatchCalls, 1, 'initial slow batch #1 for 501 in flight');

    // Add row 502 -> incremental batch #2 succeeds for 502 while 501 is still uncached
    hP29.setAccountRows([{ id: 501, name: 'acc-501' }, { id: 502, name: 'acc-502' }]);
    await wait(120);
    assert.equal(p29BatchCalls, 2, 'incremental batch #2 for 502 completed');

    // Now stale batch #1 fails -> global error chip MUST NOT show, AND row 501 MUST exit skeleton into failed/retry state
    failStaleBatch1();
    await wait(60);
    const tb = hP29.document.querySelector('[data-s2p-role="toolbar"]');
    assert.ok(!tb.innerHTML.includes('s2p-aq-err-chip'), 'P2-9: skipped stale failure still avoids overwriting global error chip');
    const row501Status = hP29.tbody.children[0].querySelector('td[data-s2p-col="status"]');
    assert.ok(row501Status, 'status cell mounted for 501');
    assert.ok(!row501Status.innerHTML.includes('s2p-aq-skeleton'), 'P2-9: row 501 exits skeleton even when stale batch failure is skipped globally');
    assert.match(row501Status.innerHTML, /加载失败|data-s2p-cell-retry="1"/, 'P2-9: row 501 marked in failedIds with retry UI');
  } finally {
    hP29.teardown();
  }
});

// R6 exercises the real loader through its injected account cells, slots and delegated controls.
const itvAttack = '"><img src=x onerror=alert(1)>';
const itvOk = data => jsonResponse({ code: 0, data });
const itvError = (code, reason, data) => jsonResponse({ code, reason, data, message: 'server ' + itvAttack }, code);

async function interventionHarness(t, account = {}, intercept = () => null, entries = []) {
  const calls = [], live = [], requests = [], timers = new Set();
  const a = { account_id: 42, name: 'test-account', platform: 'openai', current_priority: 950,
    status: 'active', schedulable: true, total_requests: 12, health_grade: 'healthy', ...account };
  const h = createHarness({ fetchImpl: async (url, opts) => {
    const body = opts.body && JSON.parse(opts.body);
    calls.push({ url, body, signal: opts.signal });
    if (url.endsWith('/intervene')) {
      requests.push(body);
      if (!body.dry_run) live.push(body);
      const result = {
        ...body, account_name: a.name, status: body.dry_run ? 'preview' : 'applied', recommended_priority: 150,
        before: { priority: 950, schedulable: a.schedulable, assigned_tier: 'T6' },
        after: { priority: body.target_priority || 150, schedulable: body.action === 'clear_auth_lock' ?
          !!body.enable_schedulable || a.schedulable : body.action !== 'manual_drain', cleared_fields: ['last_auth_error_at', itvAttack] },
        group_impacts: [{ group_name: itvAttack, available_before: 2, available_after: 1, concurrency_known: true,
          available_concurrency_before: 54, available_concurrency_after: 4, concurrency_drop_pct: 92.6 }]
      };
      return intercept(url, result, opts) || itvOk(result);
    }
    const mock = intercept(url, null, opts);
    if (mock) return mock;
    if (url.includes('/metrics/batch')) return itvOk({ items: { 42: a } });
    if (url.includes('/config')) return itvOk({ default_window: '1h', auto_refresh_seconds: 0 });
    if (url.includes('/detail')) return itvOk({ account_meta: a, summary: a });
    if (url.includes('/overview')) return itvOk({ accounts: [a], summary: {} });
    if (url.includes('/causal-timeline')) return itvError(404, 'NOT_FOUND');
    if (url.includes('/audit')) return itvOk({ entries });
    if (url.endsWith('/pin')) return itvOk({ pinned: body.pinned, pinned_account_ids: body.pinned ? [42] : [] });
    return itvOk({});
  } });
  t.after(() => h.teardown());
  h.window.setTimeout = (fn, delay) => {
    const timer = setTimeout(() => { timers.delete(timer); fn(); }, delay);
    timers.add(timer);
    return timer;
  };
  h.window.clearTimeout = timer => { timers.delete(timer); clearTimeout(timer); };
  h.setAccountRows([{ id: 42, name: a.name }, { id: 43, name: 'second' }]);
  h.boot();
  await wait(200);
  const query = selector => h.document.querySelector(selector);
  const slot = name => query('[data-s2p-itv-slot="drawer-' + name + '"]');
  const drawer = () => query('.s2p-aq-drawer-backdrop');
  const modal = () => query('[data-s2p-itv-backdrop]');
  const open = async (row = 0) => {
    h.document.dispatchClick(h.tbody.children[row].querySelector('td[data-s2p-col="err"]'));
    await wait(12);
  };
  const control = (key, value, root = modal() || drawer()) => {
    const target = root.querySelector('[data-s2p-' + key + (value == null ? '' : '="' + value + '"') + ']');
    assert.ok(target, 'rendered control ' + key);
    return target;
  };
  const click = (key, value) => (modal() || drawer()).dispatchEvent({ type: 'click', target: control(key, value) });
  const edit = (key, value) => {
    const target = control(key);
    const check = typeof value === 'boolean';
    target[check ? 'checked' : 'value'] = value;
    (modal() || drawer()).dispatchEvent({ type: check ? 'change' : 'input', target });
  };
  await open();
  return { ...h, calls, live, requests, timers, query, slot, drawer, modal, open, control, click, edit,
    preview: async action => { click('itv-action', action); await wait(12); } };
}

test('Scenario 48 (R6): four badges, context actions, XSS, column precedence, Pin in place, five audit rows and collapse', async t => {
  const entries = Array.from({ length: 6 }, (_, i) => ({
    trigger: 'intervention', intervention_action: 'clear_auth_lock', reason: itvAttack, watermarks_set: ['auth'],
    changes: [{ account_id: 42, old_priority: 950, new_priority: 150, old_schedulable: false, new_schedulable: true }], run_id: String(i)
  }));
  const h = await interventionHarness(t, { auth_locked: true, pinned: true, manual_drained: true, manual_drain_reason: itvAttack,
    auth_lock_remaining_sec: 3900, circuit_broken_by_plugin: true, circuit_break_fail_count: 2, schedulable: false }, undefined, entries);
  const dock = h.slot('control'), audit = h.slot('audit');
  assert.match(dock.innerHTML, /认证锁死 · 剩余 1h 5m.*TTFT 熔断隔离.*#2.*手动 Drain 摘流中.*已 Pin 固定/);
  assert.match(dock.innerHTML, /<svg class="s2p-aq-itv-pin-ico"[^>]*stroke="currentColor".*已 Pin 固定/);
  assert.match(dock.innerHTML, /清认证锁并放行.*强解熔断/);
  assert.doesNotMatch(dock.innerHTML + audit.innerHTML, /<img/);
  assert.match(dock.innerHTML, /&lt;img/);
  assert.match(audit.innerHTML, /Auth 水位线.*P950 → P150.*停用 → 启用/);
  assert.equal(audit.innerHTML.match(/s2p-aq-itv-audit-row/g).length, 5);
  assert.ok(h.calls.some(c => c.url.endsWith('audit?account_id=42&limit=5')));
  h.click('itv-toggle-drawer-audit');
  assert.doesNotMatch(audit.innerHTML, /P950/);
  const status = h.tbody.children[0].querySelector('td[data-s2p-col="status"]');
  assert.equal(status.innerHTML.match(/s2p-aq-itv-col5-tag/g).length, 1);
  assert.match(status.innerHTML, /s2p-aq-cell-main.*锁死.*s2p-aq-cell-sub/);
  h.click('grp-pin-id');
  await wait(15);
  assert.deepEqual(h.calls.find(c => c.url.endsWith('/pin')).body, { account_id: 42, pinned: false });
  assert.equal(dock, h.slot('control'));
  assert.doesNotMatch(dock.innerHTML, /已 Pin 固定/);
  assert.match(h.slot('toast').innerHTML, /已取消/);
  assert.doesNotMatch(h.query('[data-s2p-role="toolbar"]').innerHTML, /data-s2p-itv/);
});

test('Scenario 49 (R6): healthy / blocked / CB / Undrain states and reset_watermarks re-preview', async t => {
  for (const [account, expected] of [
    [{}, /安全 Drain 摘流/], [{ status: 'disabled', auth_locked: true }, /disabled>清认证锁并放行.*请先在原后台启用/],
    [{ status: 'error', schedulable: false }, /disabled>一键恢复 Undrain.*请先在原后台启用/],
    [{ circuit_broken_by_plugin: true, schedulable: false }, /强解熔断.*安全 Drain 摘流/],
    [{ manual_drained: true, schedulable: false, pre_drain_priority: 8 }, /一键恢复 Undrain/]
  ]) {
    const h = await interventionHarness(t, account);
    assert.match(h.slot('control').innerHTML, expected);
    if (!account.status && account.schedulable == null) assert.doesNotMatch(h.slot('control').innerHTML, /itv-strip/);
    if (account.status) {
      h.click('itv-action');
      assert.equal(h.requests.length, 0);
    }
    if (account.circuit_broken_by_plugin) {
      await h.preview('force_unbreak_cb');
      assert.ok(!('enable_schedulable' in h.requests[0]));
    }
    if (account.manual_drained) {
      await h.preview('manual_undrain');
      assert.match(h.modal().innerHTML, /原摘流前 P8/);
      h.edit('itv-reset-watermarks', true);
      await wait(12);
      assert.deepEqual(h.requests.map(r => [r.dry_run, r.reset_watermarks]), [[true, false], [true, true]]);
      h.click('itv-submit');
      assert.equal(h.live[0].reset_watermarks, true);
    }
    h.teardown();
  }
});

test('Scenario 50 (R6): explicit auth option, re-preview, priority validation, templates, concurrency warning, escaped response and refresh', async t => {
  const h = await interventionHarness(t, { auth_locked: true, schedulable: false, name: itvAttack });
  await h.preview('clear_auth_lock');
  assert.equal(h.requests[0].dry_run, true);
  assert.equal(h.requests[0].enable_schedulable, true);
  assert.equal(h.control('itv-enable-schedulable').checked, true);
  assert.match(h.modal().innerHTML, /清认证死锁时间.*-92.6%.*高并发容量骤降预警/);
  assert.doesNotMatch(h.modal().innerHTML, /<img/);
  h.edit('itv-enable-schedulable', false);
  await wait(12);
  assert.equal(h.requests[1].enable_schedulable, false);
  assert.equal(h.requests[1].dry_run, true);
  for (const value of ['0', '-1', '1.1', '1001', '', '1e2']) {
    h.edit('itv-prio-input', value);
    assert.equal(h.control('itv-submit').disabled, true);
    h.click('itv-submit');
  }
  assert.equal(h.live.length, 0);
  h.click('itv-priority', '50');
  h.click('itv-template');
  h.click('itv-submit');
  await wait(20);
  assert.equal(h.modal(), null);
  assert.equal(h.live[0].enable_schedulable, false);
  assert.equal(h.live[0].target_priority, 50);
  assert.match(h.live[0].reason, /已更换/);
  assert.match(h.slot('toast').innerHTML, /P950 → P50/);
  for (const endpoint of ['/detail', '/audit', '/metrics/batch']) assert.ok(h.calls.filter(c => c.url.includes(endpoint)).length >= 2);
});

test('Scenario 51 (R6): live 409 refreshes full blackout matrix and requires fresh acknowledgement plus four Unicode characters', async t => {
  let risk = false;
  const h = await interventionHarness(t, {}, (_, d) => {
    if (!d || (!risk && d.dry_run)) return;
    risk = true;
    d.blackout_risk = true;
    d.group_impacts.push({ group_name: 'live-guard', blackout_risk: true, available_after: 0, available_before: 1 });
    return d.dry_run ? itvOk(d) : itvError(409, 'GROUP_BLACKOUT_GUARD', { ...d, status: 'failed' });
  });
  await h.preview('manual_drain');
  h.click('itv-submit');
  await wait(12);
  assert.match(h.modal().innerHTML, /GROUP_BLACKOUT_GUARD.*live-guard.*全灭阻断/);
  assert.doesNotMatch(h.modal().innerHTML, /<img/);
  h.click('itv-preview');
  await wait(12);
  assert.equal(h.control('itv-submit').disabled, true);
  assert.equal(h.control('itv-toggle-bypass').getAttribute('aria-expanded'), 'false');
  h.click('itv-toggle-bypass');
  h.edit('itv-bypass-check', true);
  assert.match(h.modal().innerHTML, /<svg width="13"[^>]*stroke="currentColor".*触发跨分组/);
  for (const short of ['  abc ', '😃😃😃', 'a\nbc', '   ', 'a b c', '\u200b'.repeat(4), '\u0080\u0081\u0082\u0083',
    '\u00ad\u202a\u2060\ufeff', '***REDACTED***', 'token=x', 'bearer a', 'Bearer user:secret', 'admin_api_key=x',
    'sub2api_admin_api_key=x', 'bot_token=x', 'refresh_token=x', 'client_secret=x', 'db_password=x',
    '123456789:abcdefghijklmnop', '/bot123456789:abcdefghijklmnop', 'abc\rsk-proj-1234567890abcdef',
    'abc\u0081Bearer user:secret', 'abc\u000bsk-proj-1234567890abcdef', 'abc\tBearer user:secret', 'abc\u0085api_key=example', 'abc\neyJheader.payload.sig', 'ab\u200bctoken=x',
    'token=x '.repeat(20) + '四字在末尾']) {
    h.edit('itv-reason-input', short);
    assert.equal(h.control('itv-submit').disabled, true, short);
    h.click('itv-submit');
    assert.equal(h.live.length, 1);
  }
  h.edit('itv-reason-input', '维 护\u200b 排 查 token=x');
  assert.equal(h.control('itv-submit').disabled, false);
  h.edit('itv-reason-input', '临时紧急维护');
  assert.equal(h.control('itv-submit').disabled, false);
  assert.match(h.control('itv-submit').textContent, /强行绕过/);
  h.click('itv-submit');
  assert.equal(h.live[1].acknowledge_blackout_risk, true);
  assert.notEqual(h.live[1].idempotency_key, h.live[0].idempotency_key);
});

test('Scenario 52 (R6): double submit, Escape lock, same-key network retry, changed options rotate key, idempotent replay', async t => {
  let attempts = 0, reject;
  const h = await interventionHarness(t, { auth_locked: true, schedulable: false }, (_, d) => {
    if (!d || d.dry_run) return;
    if (++attempts === 1) return new Promise((_, fail) => { reject = fail; });
    if (attempts === 2) return itvError(503, 'PERSISTENCE_UNAVAILABLE', { status: 'failed', error_message: 'fsync' });
    return itvOk({ ...d, idempotent_replay: true });
  });
  await h.preview('clear_auth_lock');
  h.click('itv-submit');
  h.click('itv-submit');
  h.document.dispatchKeyDown('Escape');
  h.click('itv-close');
  assert.ok(h.modal());
  assert.equal(h.live.length, 1);
  reject(new Error('offline'));
  await wait(10);
  assert.match(h.control('itv-submit').textContent, /原幂等键重试/);
  h.click('itv-submit');
  await wait(10);
  assert.match(h.modal().innerHTML, /持久层只读或受损.*PERSISTENCE_UNAVAILABLE.*fsync.*未执行任何上游写操作/);
  assert.match(h.live[0].idempotency_key, /^[A-Za-z0-9._:-]{8,128}$/);
  assert.equal(h.live[1].idempotency_key, h.live[0].idempotency_key);
  h.edit('itv-enable-schedulable', false);
  await wait(10);
  h.click('itv-submit');
  await wait(10);
  assert.notEqual(h.live[2].idempotency_key, h.live[0].idempotency_key);
  assert.match(h.slot('toast').innerHTML, /幂等命中/);
});

test('Scenario 53 (R6): HTTP 502 partial failure retains real state, escaped diagnostics and R1 single rollback preview', async t => {
  let compensated = false;
  const h = await interventionHarness(t, {}, (_, d) => d && !d.dry_run && (!compensated
    ? itvError(502, 'INTERVENTION_UPSTREAM_FAILED', { ...d, status: 'failed', compensation_succeeded: true, after: d.before })
    : itvError(502, 'INTERVENTION_PARTIAL_FAILED', {
    ...d, status: 'partial_failed', run_id: 'itv-' + itvAttack, error_message: itvAttack, after: { priority: 150, schedulable: true }
  })));
  await h.preview('manual_drain');
  h.click('itv-submit');
  await wait(20);
  assert.match(h.modal().innerHTML, /INTERVENTION_UPSTREAM_FAILED.*已自动补偿回 P950/);
  assert.doesNotMatch(h.modal().innerHTML, /回滚此批次/);
  compensated = true;
  h.click('itv-submit');
  await wait(20);
  assert.match(h.modal().innerHTML, /部分失败.*INTERVENTION_PARTIAL_FAILED.*P150.*仍为启用.*回滚此批次.*刷新抽屉真实状态/);
  assert.doesNotMatch(h.modal().innerHTML, /<img|data-s2p-itv-submit/);
  assert.match(h.modal().innerHTML, /批次号：.*title="点击复制批次号".*itv-.*&lt;img.* · 复制.*已保留现场 · 请核对上游状态/);
  assert.doesNotMatch(h.modal().innerHTML, /幂等保护已开启/);
  let copied;
  h.window.navigator.clipboard = { writeText: async value => { copied = value; } };
  h.click('itv-copy');
  await wait(10);
  assert.equal(copied, 'itv-' + itvAttack);
  h.click('itv-rollback');
  assert.deepEqual(h.calls.find(c => c.url.endsWith('/rollback')).body, { run_id: 'itv-' + itvAttack, account_ids: [42], dry_run: true });
});

test('Scenario 54 (R6): account and trigger filtering, exact audit marks, real rollback eligibility and Tab 2 shared modal', async t => {
  const change = { status: 'applied', account_id: 42, old_priority: 950, new_priority: 150, priority_applied: true };
  const entries = [
    { run_id: 'itv-1', trigger: 'intervention', intervention_action: 'manual_undrain', watermarks_set: ['auth','ttft_cb'],
      reason: itvAttack, forced_blackout_override: true, changes: [change] },
    { run_id: 'itv-2', trigger: 'intervention', intervention_action: 'clear_auth_lock', summary: { applied: 1 },
      changes: [{ ...change, priority_applied: false, schedulable_applied: false }] },
    { run_id: 'pin-3', trigger: 'pin', pinned_state: true, changes: [change] }
  ];
  const h = await interventionHarness(t, { auth_locked: true, manual_drained: true }, undefined, entries);
  h.click('itv-open-audit');
  await wait(20);
  const audit = h.drawer().innerHTML;
  assert.match(audit, /test-account #42.*应急处置.*Auth 水位线.*TTFT 水位线.*强绕过防全灭.*Pin 变更/);
  assert.equal(audit.match(/>Auth 水位线</g).length, 1);
  assert.match(audit, /data-s2p-rb-preview-batch="itv-1"/);
  assert.doesNotMatch(audit, /data-s2p-rb-preview-(?:row|batch)="(?:itv-2|pin-3)"|<img/);
  h.click('audit-trigger', 'intervention');
  await wait(12);
  assert.ok(h.calls.some(c => c.url.includes('trigger=intervention&account_id=42')));
  h.click('audit-clear-account');
  await wait(12);
  h.edit('audit-account', 'test-account');
  h.click('audit-search');
  assert.match(h.calls.at(-1).url, /account_id=42/);
  await wait(12);
  h.click('sched-tab', 'overview');
  await wait(20);
  assert.match(h.drawer().innerHTML, /认证锁.*手动 Drain.*itv-op-stack.*data-s2p-itv-overview="42">解锁</);
  h.click('itv-overview');
  await wait(12);
  assert.equal(h.requests[0].action, 'clear_auth_lock');
  assert.ok(!('enable_schedulable' in h.requests[0]));
  assert.ok(h.modal());
  const counts = () => ['/overview', '/audit'].map(path => h.calls.filter(c => c.url.includes(path)).length);
  const before = counts();
  h.click('itv-submit');
  await wait(20);
  assert.equal(h.modal(), null);
  assert.deepEqual(counts(), before.map(n => n + 1));
});

test('Scenario 55 (R6): preview conflict, stale account switch, persistence warning retained, audit retry, abort and zero unmount residue', async t => {
  let late, failAudit = true, pending = false, conflict = true;
  const h = await interventionHarness(t, {}, (url, d, opts) => {
    if (pending && (url.endsWith('/pin') || url.includes('/audit'))) return new Promise(() => {});
    if (url.includes('/audit') && failAudit) {
      failAudit = false;
      return itvError(500, 'READ_FAILED');
    }
    if (!d) return;
    if (conflict) {
      conflict = false;
      return itvError(409, 'ACCOUNT_RUNTIME_BLOCKED', { ...d, error_message: 'blocked' });
    }
    if (pending) return new Promise((resolve, reject) => {
      opts.signal.addEventListener('abort', () => reject(new Error('aborted')));
    });
    if (d.account_id === 42) return new Promise(resolve => { late = () => resolve(itvOk({ ...d, account_name: 'stale' })); });
    return itvOk({ ...d, persistence_warnings: d.dry_run ? [] : ['audit_append_failed'] });
  });
  h.click('itv-retry-audit');
  await wait(12);
  assert.match(h.slot('audit').innerHTML, /暂无调度/);
  await h.preview('manual_drain');
  assert.match(h.modal().innerHTML, /ACCOUNT_RUNTIME_BLOCKED.*blocked/);
  assert.doesNotMatch(h.modal().innerHTML, /data-s2p-itv-submit/);
  h.click('itv-preview');
  const stale = h.calls.at(-1);
  await h.open(1);
  assert.ok(stale.signal.aborted);
  await h.preview('manual_drain');
  late();
  await wait(12);
  assert.doesNotMatch(h.modal().innerHTML, /stale/);
  h.click('itv-submit');
  await wait(12);
  assert.match(h.modal().innerHTML, /audit_append_failed/);
  assert.doesNotMatch(h.modal().innerHTML, /data-s2p-itv-submit/);
  h.click('itv-close');
  pending = true;
  await h.open(1);
  h.click('grp-pin-id');
  const pin = h.calls.at(-1), audit = h.calls.at(-2);
  assert.match(pin.url, /pin$/);
  assert.match(audit.url, /audit\?account_id=43/);
  await h.preview('manual_drain');
  const modal = h.modal(), drawer = h.drawer(), last = h.calls.at(-1);
  h.teardown();
  await wait(20);
  assert.equal(last.signal.aborted, true);
  assert.ok(pin.signal.aborted && audit.signal.aborted);
  assert.equal(h.query('[data-s2p-plugin="account-quality"]'), null);
  for (const el of [modal, drawer]) for (const listeners of el.listeners.values()) assert.equal(listeners.length, 0);
  for (const listeners of h.docListeners.values()) assert.equal(listeners.length, 0);
  assert.equal(h.winListeners.get('resize').length, 0);
  assert.equal(h.timers.size, 0);
});

test('Scenario 56 (R6): whole-loader ES5 scan, namespaced dark alpha limits, mobile sheet and no inline events', () => {
  const css = fs.readFileSync(path.join(path.dirname(LOADER_PATH), 'loader.css'), 'utf8');
  const dark = css.match(/html\.dark\s*\{([^}]*)\}/)[1];
  const tokens = [...dark.matchAll(/(--s2p-itv-[\w-]+):\s*rgba\([^)]*,\s*([.\d]+)\)/g)];
  assert.ok(tokens.length >= 14);
  for (const [, name, alpha] of tokens) assert.ok(+alpha <= (name.endsWith('-border') ? 0.36 : 0.16), name);
  const section = css.slice(css.indexOf('Section 16:'));
  assert.match(section, /max-height: 92vh/);
  assert.doesNotMatch(section, /backdrop-filter|prefers-color-scheme|data-theme|rgba\(/);
  assert.doesNotMatch(LOADER_SOURCE.replace(/^\s*\/\/.*$/gm, ''), /\b(?:const|let|class)\s+\w+|=>|`|\.finally\s*\(|document\.getElementById|\?\.|\?\?/);
  assert.doesNotMatch(LOADER_SOURCE, /📌|⛔/);
  for (const [start, end] of [
    ['R6 Single-account interventions', '560px Account Quality Diagnostic Drawer'],
    ['function renderAccountPinButtonHtml', 'function renderSchedOverviewTabHtml'],
    ['function renderAuditSchedBadgeHtml', 'function openRollbackModal']
  ]) {
    const from = LOADER_SOURCE.indexOf(start), to = LOADER_SOURCE.indexOf(end, from);
    assert.ok(from >= 0 && to > from);
    assert.doesNotMatch(LOADER_SOURCE.slice(from, to), /\son[a-z]+\s*=|javascript\s*:/i);
  }
});

test('Scenario 57 (R6): runtime micro badge preserves the third row and multiline secrets are redacted before POST', async t => {
  const h = await interventionHarness(t, { is_rate_limited_now: true, pinned: true, assigned_tier: 'T6',
    dynamic_score: 78, projected_priority: 50, probe_recommended: true });
  const status = h.tbody.children[0].querySelector('td[data-s2p-col="status"]').innerHTML;
  assert.match(status, /限流中.*s2p-aq-cell-sub.*itv-col5-tag.*Pin.*s2p-aq-dyn-line.*T6.*动态 78.*P950 → P50 ↑.*待复检/);
  assert.doesNotMatch(status.split('s2p-aq-dyn-line')[1], /itv-col5-tag/);
  await h.preview('manual_drain');
  h.edit('itv-reason-input', 'error\nsk-proj-1234567890abcdef auth\rBearer user:secret cfg\tapi_key=example note\u0085eyJheader.payload.sig  排\u0081查\u200b\u0081Bearer user:secret');
  h.click('itv-submit');
  assert.equal(h.live[0].reason, 'error ***REDACTED*** auth ***REDACTED*** cfg ***REDACTED*** note ***REDACTED*** 排查 ***REDACTED***');
});

test('Scenario 58 (R6): Tab 2 four verbs and recovery previews ignore stale blackout flags', async t => {
  for (const [account, label, action, tone] of [
    [{ auth_locked: true }, '解锁', 'clear_auth_lock', 'auth'],
    [{ circuit_broken_by_plugin: true }, '解熔', 'force_unbreak_cb', 'cb'],
    [{ manual_drained: true }, '恢复', 'manual_undrain', 'drain'],
    [{ schedulable: true }, '处置', 'manual_drain', '']
  ]) {
    const h = await interventionHarness(t, { schedulable: false, ...account }, (_, d) => {
      if (d) return itvOk({ ...d, blackout_risk: true, group_impacts: [{ group_name: itvAttack,
        available_before: 1, available_after: 3, blackout_risk: true }] });
    });
    h.click('itv-open-audit');
    await wait(15);
    h.click('sched-tab', 'overview');
    await wait(15);
    assert.match(h.drawer().innerHTML, new RegExp('itv-t2-btn' + (tone ? ' s2p-aq-itv-chip-' + tone : '') + '" data-s2p-itv-overview="42">' + label + '<'));
    h.click('itv-overview');
    await wait(12);
    assert.equal(h.requests[0].action, action);
    assert.equal(h.control('itv-submit').disabled, action === 'manual_drain');
    if (action !== 'manual_drain') {
      assert.doesNotMatch(h.modal().innerHTML, /全灭阻断|禁止执行本次摘流|toggle-bypass|<img/);
      assert.match(h.modal().innerHTML, /chip-neutral[^>]*>T6.*chip-neutral[^>]*>停用.*已通过跨全分组/);
      h.click('itv-submit');
      assert.ok(!('acknowledge_blackout_risk' in h.live[0]));
    }
    h.teardown();
  }
});

test('Scenario 59 (R6): malformed live replies require fresh preview, HTML gateway failures retry, auth and precondition failures stop', async t => {
  for (const status of [200, 502, 412, 401]) {
    const replies = [() => null, d => ({ ...d, account_id: 99 }), d => ({ ...d, action: 'manual_undrain' }),
      d => ({ ...d, dry_run: true }), d => ({ ...d, group_impacts: [null] }), d => ({ ...d, status: 'unknown' }), d => ({ ...d, status: 'failed' }), d => ({ ...d, status: 'partial_failed' }), d => ({ ...d, after: null }),
      d => ({ ...d, before: { schedulable: true } }), d => ({ ...d, persistence_warnings: 'invalid' })];
    const h = await interventionHarness(t, {}, (url, d) => {
      if (url.includes('/audit')) return Promise.reject(null);
      if (!d || d.dry_run) return;
      if (status === 200) return itvOk(replies.shift()(d));
      return { status, ok: false, text: async () => '<html>' + itvAttack + '</html>' };
    });
    assert.match(h.slot('audit').innerHTML, /审计加载失败/);
    await h.preview('manual_drain');
    do {
      h.click('itv-submit');
      await wait(12);
      assert.doesNotMatch(h.modal().innerHTML, /<html|<img/);
      if (status === 502) {
        assert.match(h.modal().innerHTML, /HTTP 502/);
        assert.match(h.control('itv-submit').textContent, /原幂等键重试/);
        h.click('itv-submit');
        assert.equal(h.live[0].idempotency_key, h.live[1].idempotency_key);
        break;
      }
      assert.match(h.modal().innerHTML, status === 200 ? /响应与请求不符/ : status === 401 ? /AUTH_REQUIRED/ : /HTTP 412/);
      assert.match(h.modal().innerHTML, /重新预演刷新状态/);
      assert.doesNotMatch(h.modal().innerHTML, /data-s2p-itv-submit|原幂等键重试/);
      if (status !== 200 || !replies.length) break;
      h.click('itv-preview');
      await wait(12);
    } while (replies.length);
    h.teardown();
  }
});

test('Scenario 60 (R6): reason controls keep only line and tab boundaries and never expose split credentials in the POST', async t => {
  const h = await interventionHarness(t);
  for (const [raw, expected] of [
    ['a\u0080b', 'ab'], ['a\u0085b', 'a b'], ['a\r\n\tb', 'a b'],
    ['a\u0000\u000b\u007f\u009f\u200b\u2060b', 'ab'],
    ['note\u0081Bearer user:secret', 'note ***REDACTED***'],
    ['note\u000bsk-proj-1234\u0080567890abcdef', 'note ***REDACTED***'],
    ['note\u0081api_\u0080key=exam\u000bple', 'note ***REDACTED***'],
    ['note\u0080eyJheader.pay\u200bload.sig', 'note ***REDACTED***'],
    ['note\u0080Bea\u0080rer\u000buser:secret', 'note ***REDACTED***'],
    ['note\u0080Bearer\u000buser:secret', 'note ***REDACTED***']
  ]) {
    await h.preview('manual_drain');
    h.edit('itv-reason-input', raw);
    assert.equal(h.control('itv-submit').disabled, false);
    const n = h.live.length;
    h.click('itv-submit');
    assert.equal(h.live.length, n + 1);
    assert.equal(h.live[n].reason, expected);
    await wait(15);
    assert.equal(h.modal(), null);
  }
});

test('Scenario 61 (R6): a replayed partial failure is terminal and keeps its rollback link', async t => {
  const h = await interventionHarness(t, {}, (_, d) => {
    if (d && !d.dry_run) return itvOk({ ...d, idempotent_replay: true, status: 'partial_failed',
      run_id: 'itv-replayed', error_code: 'INTERVENTION_PARTIAL_FAILED', after: { priority: 150, schedulable: true } });
  });
  await h.preview('manual_drain');
  h.click('itv-submit');
  await wait(15);
  assert.match(h.modal().innerHTML, /INTERVENTION_PARTIAL_FAILED.*itv-replayed.*回滚此批次/);
  assert.doesNotMatch(h.modal().innerHTML, /原幂等键重试|data-s2p-itv-submit/);
  h.click('itv-rollback');
  assert.equal(h.calls.find(c => c.url.endsWith('/rollback')).body.run_id, 'itv-replayed');
});

test('R7 versioned settings debounce, mode and empty replacement map', async () => {
  const calls = [];
  const h = createHarness({
    pathname: '/admin/settings', hash: '#plugin-account-quality',
    fetchImpl: async (url, opts) => {
      const body = opts.body ? JSON.parse(opts.body) : {};
      calls.push({url, method: opts.method, body});
      if (url.endsWith('/scoring/what-if')) {
        return jsonResponse({code: 0, data: {
          baseline_config_version: 12, account_diff_summary: {net_changed_count: 0},
          group_sla_diffs: [], account_diffs: [], risk_gate: {requires_confirmation: false}
        }});
      }
      if (url.endsWith('/config')) return jsonResponse({code: 0, data: {
        config_version: 12, scoring: {group_policies: {'group:9': {sla_tier: 'vip'}}}
      }});
      return jsonResponse({code: 0, data: {groups: [], accounts: []}});
    }
  });
  h.mountSettingsHostDOM();
  try {
    h.boot();
    await wait(220);
    const panel = h.document.querySelector('#settings-panel-account-quality');
    assert.match(panel.innerHTML, /孤儿策略/);
    const click = (key, value) => {
      const target = h.document.createElement('button');
      target.setAttribute(key, value);
      panel.dispatchEvent({type: 'click', target});
    };
    click('data-s2p-wi', 'clean');
    click('data-s2p-sp-sched-mode', 'auto');
    const previews = () => calls.filter(c => c.url.endsWith('/scoring/what-if'));
    const count = previews().length;
    await wait(250);
    assert.equal(previews().length, count);
    await wait(260);
    assert.equal(previews().length, count + 1);
    assert.deepEqual(previews().at(-1).body.group_policies, {});
    assert.equal(previews().at(-1).body.scheduling_mode, 'auto');
    click('data-s2p-sp-save', '1');
    await wait(150);
    const put = calls.find(c => c.method === 'PUT' && c.url.endsWith('/config'));
    assert.equal(put.body.expected_config_version, 12);
    assert.equal(put.body.enforce_what_if_gate, true);
    assert.equal(put.body.high_risk_ack, false);
    assert.deepEqual(put.body.scoring.group_policies, {});
  } finally {
    h.teardown();
  }
});

test('R7 gate reasons, atomic endpoint encoding and modal layers', () => {
  for (const code of ['blast_radius_high','group_risk_worsened_critical','group_risk_worsened_spof',
    'newly_circuit_break_planned','algorithm_version_changed','auto_mode_blast_radius_elevated',
    'concurrency_floor_tightened_breach','what_if_olap_unavailable','GROUP_SLA_FLOOR_GUARD']) {
    assert.ok(LOADER_SOURCE.includes(code),code);
  }
  assert.match(LOADER_SOURCE,/encodeURIComponent\(groupKey\)/);
  assert.match(LOADER_SOURCE,/data-s2p-grp-open-sla/);
  assert.match(LOADER_SOURCE,/div role="button" tabindex="0" class="s2p-aq-grp-card/);
  const css = fs.readFileSync(path.join(path.dirname(LOADER_PATH),'loader.css'),'utf8');
  assert.match(css,/\.s2p-aq-gate-modal-backdrop\s*\{[^}]*z-index:\s*10015/);
  assert.match(css,/\.s2p-aq-sla-drawer-backdrop[^{}]*\{[^}]*z-index:\s*10005/);
});

test('R7 overview version, Pin 409 recovery and retry', async t => {
  let version = 5, pins = 0, reads = 0;
  const h = await interventionHarness(t, {pinned: true}, url => {
    if (url.endsWith('account-quality/config')) {
      reads++;
      return itvOk({config_version: version, auto_refresh_seconds: 0});
    }
    if (url.includes('/scoring/overview')) return itvOk({config_version: 6, accounts: [], groups: []});
    if (url.endsWith('/pin')) {
      version = 7;
      if (!pins++) return itvError(409, 'CONFIG_VERSION_CONFLICT', {current_config_version: 7});
      return itvOk({pinned: false, pinned_account_ids: [], config_version: 8});
    }
  });
  assert.ok(h.calls.some(c => c.url.includes('/overview')));
  const before = reads;
  h.click('grp-pin-id');
  await wait(40);
  assert.match(h.slot('toast').innerHTML, /配置已更新，请核对后重试/);
  assert.equal(reads, before + 1);
  h.click('grp-pin-id');
  await wait(40);
  assert.deepEqual(h.calls.filter(c => c.url.endsWith('/pin')).map(c => c.body.expected_config_version), [6,7]);
  assert.match(h.slot('toast').innerHTML, /已取消/);
});

test('R7 quick config retains edits after conflicts and omits missing versions', async t => {
  const bodies = [];
  let version;
  const h = await interventionHarness(t, {}, (url, _, opts) => {
    if (!url.endsWith('account-quality/config')) return;
    if (opts.method !== 'PUT') return itvOk({config_version: version, auto_refresh_seconds: 0});
    bodies.push(JSON.parse(opts.body));
    version = 8;
    if (bodies.length === 1) return itvError(409, 'CONFIG_VERSION_CONFLICT', {current_config_version: version});
    if (bodies.length === 2) return itvError(409, 'HIGH_RISK_CONFIG_CONFIRM_REQUIRED');
    return itvOk({config_version: 9});
  });
  const click = (root,key,value) => {
    const target = h.document.createElement('button');
    target.setAttribute(key,value);
    root.dispatchEvent({type:'click',target});
  };
  click(h.query('[data-s2p-role="toolbar"]'),'data-s2p-action','config');
  await wait(40);
  const modal = h.query('.s2p-aq-modal-backdrop');
  modal.querySelector('[data-s2p-config-form="1"]').elements.min_sample_count.value = '17';
  for (let i=0;i<3;i++) {
    click(modal,'data-s2p-modal-save','1');
    await wait(40);
    if (i===0) assert.match(modal.innerHTML,/表单仍保留/);
    if (i===1) assert.match(modal.innerHTML,/server/);
  }
  assert.equal('expected_config_version' in bodies[0],false);
  assert.equal(bodies[1].expected_config_version,8);
  assert.equal(bodies[2].min_sample_count,17);
});

test('R7 drain floor impact and distinct blocked action', async t => {
  const h = await interventionHarness(t,{},(_,d)=>{
    if (!d) return;
    d.floor_breach_risk = true;
    Object.assign(d.group_impacts[0], {floor_breach_risk:true, available_before:3,available_after:2,
      effective_min_available_accounts_floor:1,effective_min_available_concurrency_floor:50,
      effective_min_available_concurrency_ratio_pct:30,available_concurrency_ratio_after:9.1});
    return itvOk(d);
  });
  await h.preview('manual_drain');
  assert.match(h.modal().innerHTML,/护底：并发≥50 \/ 30%/);
  assert.equal(h.control('itv-submit').textContent,'已触发护底阻断');
});


test('R7 settings conflicts without data keep the unsaved draft', async t => {
  const puts = [];
  const h = createHarness({
    pathname:'/admin/settings',hash:'#plugin-account-quality',
    fetchImpl: async (url,opts) => {
      if (url.endsWith('account-quality/config')) {
        if (opts.method !== 'PUT') return itvOk({config_version:5});
        puts.push(JSON.parse(opts.body));
        return itvError(409,'CONFIG_VERSION_CONFLICT');
      }
      if (url.endsWith('/scoring/what-if')) return itvOk({baseline_config_version:5,group_sla_diffs:[],
        account_diffs:[],account_diff_summary:{net_changed_count:0},risk_gate:{requires_confirmation:false}});
      return itvOk({groups:[]});
    }
  });
  t.after(()=>h.teardown());
  h.mountSettingsHostDOM();
  h.boot();
  await wait(200);
  const panel=h.document.querySelector('#settings-panel-account-quality');
  function click(key,value){
    const target=h.document.createElement('button');
    target.setAttribute(key,value);
    panel.dispatchEvent({type:'click',target});
  }
  click('data-s2p-sp-sched-mode','auto');
  click('data-s2p-sp-save','1');
  await wait(50);
  assert.match(panel.innerHTML,/保存已中止.*拉取最新配置.*暂留当前草稿/);
  click('data-s2p-wi','retain');
  click('data-s2p-sp-save','1');
  await wait(50);
  assert.equal(puts.length,2);
  assert.equal(puts[1].scoring.scheduling.mode,'auto');
  assert.equal(puts[1].expected_config_version,5);
});

// Render the actual R7 helpers in isolation, including empty Tier and truncated views.
function r7View() {
  const view = {settings:{},sched:{}};
  const start=LOADER_SOURCE.indexOf('// R7. Keep atomic edits');
  const end=LOADER_SOURCE.indexOf('function scheduleCurvePreview()',start);
  const escape=LOADER_SOURCE.slice(LOADER_SOURCE.indexOf('function escapeHtml(val)'),LOADER_SOURCE.indexOf('\n  }',LOADER_SOURCE.indexOf('function escapeHtml(val)'))+4);
  const section = (a,b) => LOADER_SOURCE.slice(LOADER_SOURCE.indexOf(a), LOADER_SOURCE.indexOf(b,LOADER_SOURCE.indexOf(a)));
  vm.runInNewContext([escape, section('function formatPriorityProjHtml(', 'function getScoreColor('), section('function itvChars(text)', 'function itvPinIcon('),
    section('var itvSecrets =', 'function itvReasonLength('), section('// R10. One guard dictionary','function drawerAuditRow('),
    section('var antiNoiseGroups =','var DEFAULT_SCORING_CONFIG ='), LOADER_SOURCE.slice(start,end)].join('\n'),view);
  return view;
}
const r7Styles=fs.readFileSync(path.join(path.dirname(LOADER_PATH),'loader.css'),'utf8');
test('R7 filtered truncation, translated reasons and v1 tiers',()=>{
  const view=r7View();
  const a={changed_fields:['tier'],group_keys:['group:1'],baseline_tier:'T5',candidate_tier:'',tier_changed:true,
    candidate_reasons:['severe_high_ttft_avg','step_clamped_max_150','<unknown>']};
  const d={accounts_truncated:true,account_diffs:[a],group_sla_diffs:[],account_diff_summary:{total_accounts:510}};
  const html=view.wiAccounts(d);
  assert.match(html,/wi-toolbar.*wi-filters.*wi-trunc-banner.*当前筛选命中 1 条/);
  assert.match(html,/T5 → <span[^>]*>v1\(无分档\)/);
  assert.match(html,/首字延迟严重超标 · 单次调整上限 150/);
  assert.match(html,/&lt;unknown&gt;/);
  for(const code of ['high_ttft_avg_penalty','severe_ttft_penalty','group_concurrency_floor_protected',
    'group_concurrency_ratio_protected','group_account_floor_protected','group_cb_cap_reached','ttft_circuit_break']){
    assert.notEqual(view.wiReason(code),code);
  }
  d.account_diffs=Array(500).fill(a);
  assert.match(view.wiAccounts(d),/优先展示前 500 条/);
  assert.match(r7Styles,/wi-toolbar \.s2p-aq-select[^}]*width:auto;min-width:168px;max-width:240px/);
});

test('R7 sandbox modes, neutral KPI, risk labels, loading and conflict actions',()=>{
  const v=r7View();
  const d={group_sla_diffs:[{sla_tier_before:'vip',sla_tier_after:'global',risk_before:'warning',risk_after:'critical'}],
    account_diff_summary:{cb_blocked_by_floor_count:0}};
  const ctx={wiData:d,draft:{scoring:{scheduling:{mode:'auto'}}}};
  const html=v.wiSandbox(ctx);
  assert.match(html,/wi-title-group.*wi-auto.*自动生效模式/);
  assert.match(html,/VIP 定制 → 全局继承.*risk-badge-warning.*预警.*risk-badge-critical.*高危/);
  assert.doesNotMatch(html,/wi-green">护底拦截保护/);
  ctx.draft.scoring.scheduling.mode='dry_run';
  d.account_diff_summary.cb_blocked_by_floor_count=1;
  assert.match(v.wiSandbox(ctx),/预演模式.*wi-green">护底拦截保护/);
  assert.equal(v.slaStrip({wiPending:true}).match(/s2p-aq-wi-loading/g).length,4);
  for(const c of [ctx,v.settings]){
    c.conflict=7;c.draft={config_version:5};
    assert.match(v.wiConflict(c),/v5.*v7.*conflict-actions.*conflict-btn-primary/);
  }
  const caps=v.slaCapacity({raw:{total_concurrency:100,available_concurrency:20,effective_policy:{min_available_concurrency_ratio_pct:0}}});
  assert.match(caps,/grp-conc-head.*healthy-fg.*20 \/ 100/);
});

test('R7 chart overlays, nonzero minimum and changed buckets',()=>{
  const html=r7View().wiChart({curve_preview:{baseline_curve_points:[],candidate_curve_points:[],
    distribution:[{range:'6–40',current_count:0,baseline_count:2,candidate_count:3}]},account_diffs:[],account_diff_summary:{total_accounts:510}});
  assert.equal(html.match(/s2p-aq-curve-panel/g).length,2);
  assert.equal(html.match(/s2p-aq-wi-nonzero/g).length,2);
  assert.match(html,/wi-line.*wi-solid.*wi-dot.*wi-key.*wi-different.*6–40/);
  assert.match(r7Styles,/wi-nonzero\s*\{min-width:3px/);
});

test('R7 gate states and responsive layout contracts',()=>{
  for(const cls of ['gate-dryrun-banner','gate-kpis','gate-worse-list','gate-worse-row','sla-head-title',
    'grp-plat-badge','wi-short','sla-dirty-dot','sla-chips','grp-conc-head','conflict-btn-primary']){
    assert.ok(LOADER_SOURCE.includes('s2p-aq-'+cls),cls);
    assert.ok(r7Styles.includes('.s2p-aq-'+cls),cls);
  }
  assert.match(LOADER_SOURCE,/pending.textContent='待高危确认...'/);
  for(const rule of [
    /itv-impact-table-wrap th:nth-child\(3\).*176px/,
    /itv-impact-table-wrap td:nth-child\(3\) small.*white-space:normal/,
    /font:12px\/1.55 var\(--s2p-font-sans\)/,
    /gate-body \{.*flex-direction:column;gap:10px/,
    /gate-btn-warn .*--s2p-gate-warn-btn-fg/,
    /wi-tabs .*inline-flex;width:fit-content/,
    /wi-tabs \.s2p-aq-btn-primary:hover/,
    /wi-tabs button .*padding:5px 8px;font-size:11px/,
    /sla-preview-grid \.s2p-aq-wi-card .*min-height:82px/,
    /sla-dirty-dot .*width:6px;height:6px/,
    /first-child .*position:sticky.*box-shadow:4px 0 8px/,
    /sla-matrix-block td:nth-child\(2\) small .*max-width:none/,
    /sla-form small .*margin-top:5px;line-height:1.35/,
    /sla-tristate button .*font-size:10.5px;line-height:1.25/,
    /sla-foot \.s2p-aq-wi-head .*gap:8px/,
    /sla-chips .*flex-wrap:wrap;gap:4px/,
    /sla-chip:not.*--s2p-text-muted.*font-weight:500/,
    /grp-conc-head .*justify-content:space-between;align-items:baseline/
  ])assert.match(r7Styles,rule);
});

test('R8 settings preserve rule parameters, route drafts and both version conflicts', async t => {
  const requests = [];
  const h = createHarness({
    pathname: '/admin/settings', hash: '#plugin-account-quality',
    fetchImpl: async (url, opts) => {
      const body = opts.body && JSON.parse(opts.body);
      if (opts.method === 'PUT' || url.endsWith('/test')) requests.push(body);
      if (url.endsWith('/finops/watchdog')) return itvOk({enabled:true, capability:'actual_only',interval_minutes:10});
      if (url.endsWith('/alerts/config')) return opts.method === 'PUT'
        ? itvError(409,'ALERT_POLICY_VERSION_CONFLICT',{current_policy_version:11})
        : itvOk({policy:{enabled:true,policy_version:10,rules:{
          finops_negative_margin:{min_requests:31},finops_cost_burn_spike:{min_active_hours:8},
          finops_cache_collapse:{min_eligible_reqs:35,min_eligible_tokens:72000}
        }},channels:[{id:'vip',type:'webhook',name:'VIP',has_webhook_url:true,route_scope:{platforms:['anthropic'],group_keys:['group:12']}}]});
      if (url.endsWith('/test')) return itvOk({route_scope_summary:'已测试全范围'});
      if (url.endsWith('/config')) return opts.method === 'PUT'
        ? itvError(409,'CONFIG_VERSION_CONFLICT',{current_config_version:4}) : itvOk({config_version:3});
      if (url.endsWith('/what-if')) return itvOk({baseline_config_version:3,group_sla_diffs:[],account_diffs:[],
        account_diff_summary:{net_changed_count:0},risk_gate:{requires_confirmation:false}});
      return itvOk({groups:[{group_key:'group:12',display_name:'VIP 组',total_accounts:3}]});
    }
  });
  t.after(()=>h.teardown());
  h.mountSettingsHostDOM(); h.boot(); await wait(200);
  const panel=h.document.querySelector('#settings-panel-account-quality');
  function fire(root,selector,value){
    const target=root.querySelector(selector);
    assert.ok(target,selector);
    if(value!==undefined)target.value=String(value);
    root.dispatchEvent({type:value===undefined?'click':'input',target});
  }
  assert.match(panel.innerHTML,/巡检运行中 · 每 10 分钟/);
  assert.match(panel.innerHTML,/可用性与调度告警 · 6 项.*FinOps 防失血告警 · 3 项/);
  assert.match(panel.innerHTML,/已自动挂起/);
  assert.match(panel.innerHTML,/Anthropic · VIP 组/);
  fire(panel,'[data-s2p-alert-ch-edit="vip"]');
  const modal=h.document.querySelector('.s2p-aq-alert-modal-backdrop');
  assert.match(modal.innerHTML,/AND 关系/);
  fire(modal,'[data-route-platform="anthropic"]');fire(modal,'[data-route-remove="group:12"]');
  fire(modal,'[data-s2p-alert-m-test]');await wait(30);
  assert.deepEqual(requests.at(-1).route_scope,{platforms:[],group_keys:[],include_global_events:false});
  assert.match(modal.innerHTML,/已测试全范围/);
  fire(modal,'[data-s2p-alert-m-close]');
  fire(panel,'[data-fin-param="collapse_hit_pct"]',40);
  assert.equal(panel.querySelector('[data-s2p-alert-policy-save]').disabled,true);
  fire(panel,'[data-fin-param="collapse_hit_pct"]',11);
  fire(panel,'[data-fin-param="min_drop_pp"]',41);
  assert.equal(panel.querySelector('[data-s2p-alert-policy-save]').disabled,true);
  fire(panel,'[data-fin-param="min_drop_pp"]',26);
  fire(panel,'[data-s2p-alert-policy-save]');await wait(30);
  const p=requests.at(-1);
  assert.equal(p.expected_policy_version,10);
  assert.equal(p.rules.finops_negative_margin.min_requests,31);
  assert.equal(p.rules.finops_cost_burn_spike.min_active_hours,8);
  assert.equal(p.rules.finops_cache_collapse.min_eligible_reqs,35);
  assert.equal(p.rules.finops_cache_collapse.min_eligible_tokens,72000);
  assert.match(panel.innerHTML,/本地 v10 → 线上最新 v11/);
  assert.match(panel.innerHTML,/data-fin-param="collapse_hit_pct"[^>]*value="11"/);
  fire(panel,'[data-fin-field="thin_margin_pct"]',8.5);
  fire(panel,'[data-s2p-sp-save]');await wait(50);
  assert.equal(requests.at(-1).expected_config_version,3);
  assert.equal(requests.at(-1).finops.guardrail.thin_margin_pct,8.5);
  assert.match(panel.innerHTML,/FinOps 红线与分组覆盖草稿已保留/);
});

test('R8 watchdog precedence, honest degradation, evidence and history R6 preview',async t=>{
  const ent={entity_key:'finops:account:42',account_id:42,event_type:'finops_cache_collapse',severity:'critical',
    metrics:{baseline_hit_pct:65,recent_hit_pct:8,extra_uncached_tokens:57000,estimated_waste_usd:null}};
  const s={enabled:true,capability:'unavailable',stale:true,active_anomalies:[ent],pool_summary:{}};
  const paths=[],previews=[];
  const h=createHarness({fetchImpl:async(url,opts)=>{
    paths.push(url);
    if(url.includes('/finops/watchdog'))return itvOk(s);
    if(url.includes('/alerts/history'))return itvOk({entries:[{event_type:ent.event_type,delivery_id:'event42',
      route_scope_summary:'历史定向摘要',entities:[ent],status:'sent'}]});
    if(url.includes('/overview'))return itvOk({accounts:[{account_id:42,status:'active',name:'VIP',schedulable:true,current_priority:10}],summary:{}});
    if(url.endsWith('/intervene')){previews.push(JSON.parse(opts.body));return itvOk({before:{priority:10},after:{priority:150},group_impacts:[]});}
    if(url.includes('/daily')||url.includes('/period')){
      const rep=buildR4FinOpsPeriodFixture();rep.accounts=rep.accounts.slice(0,1);rep.pool_summary.negative_margin_accounts=0;rep.finops.guardrail_thresholds={thin_margin_pct:7.5};return itvOk(rep);
    }
    return itvOk({items:{},auto_refresh_seconds:0});
  }});
  t.after(()=>h.teardown());h.setAccountRows([{id:42,name:'VIP'}]);h.boot();await wait(130);
  const click=(root,attr,value)=>{
    const target=h.document.createElement('button');target.setAttribute(attr,value);
    root.dispatchEvent({type:'click',target,stopPropagation(){}});
  };
  click(h.document.querySelector('[data-s2p-role="toolbar"]'),'data-s2p-action','sched-panel');await wait(100);
  const drawer=h.document.querySelector('.s2p-aq-drawer-backdrop');
  assert.match(drawer.innerHTML,/data-s2p-wd-state="alert" data-s2p-wd-stale="1"/);
  assert.match(drawer.innerHTML,/仅破缓存生效/);assert.match(drawer.innerHTML,/高于 7.5% 健康线/);
  assert.doesNotMatch(drawer.innerHTML,/≈\$0.00 估算/);
  for(const [mode,change] of [['degraded',{active_anomalies:[]}],['warming',{capability:'full'}],
    ['ok',{pool_summary:{has_sufficient_samples:true}}],['disabled',{enabled:false,active_anomalies:[ent]}]]){
    Object.assign(s,change);click(drawer,'data-wd-refresh','1');await wait(20);
    assert.ok(drawer.innerHTML.includes('data-s2p-wd-state="'+mode+'"'),mode);
  }
  click(drawer,'data-s2p-sched-tab','alerts');await wait(30);
  click(drawer,'data-s2p-alert-h-finops','1');await wait(30);
  assert.ok(paths.some(u=>u.includes('event_type=finops')));
  assert.match(drawer.innerHTML,/历史定向摘要/);
  click(drawer,'data-s2p-alert-h-toggle','event42');assert.match(drawer.innerHTML,/data-s2p-wd-detail="42"/);
  click(drawer,'data-s2p-wd-intervene-acc','42');await wait(50);
  assert.equal(previews.length,1);assert.equal(previews[0].account_id,42);assert.equal(previews[0].dry_run,true);
  assert.ok(h.document.querySelector('[data-s2p-itv-backdrop]'));
});

async function r8SettingsFixture(t, conflict = false, diagnostics = {}, enabled = true) {
  const writes = [];
  const h = createHarness({
    pathname: '/admin/settings', hash: '#plugin-account-quality',
    fetchImpl: async (url, opts) => {
      if (url.endsWith('/api/plugins/diagnostics')) return itvOk(diagnostics);
      if (url.endsWith('/alerts/config')) {
        const policy = { enabled, policy_version: 10, rules: {} };
        if (opts.method === 'PUT') {
          const body = JSON.parse(opts.body);
          writes.push(body);
          if (conflict) return itvError(409, 'ALERT_POLICY_VERSION_CONFLICT', { current_policy_version: 12 });
          Object.assign(policy, body, { policy_version: 10 + writes.length });
        }
        return itvOk({ policy });
      }
      if (url.endsWith('/finops/watchdog')) return itvOk({ enabled: true, capability: 'full' });
      if (url.endsWith('/what-if')) return itvOk({ baseline_config_version: 4, group_sla_diffs: [], account_diffs: [],
        account_diff_summary: { net_changed_count: 0 }, risk_gate: { requires_confirmation: false } });
      if (url.endsWith('/config')) return itvOk({ config_version: 4, finops: { watchdog: {
        pool_daily_budget_usd: 300, group_overrides: { 'group:12': { daily_budget_usd: 100 } }
      } } });
      return itvOk({ groups: [{ group_key: 'group:12', display_name: 'VIP', total_accounts: 2 }] });
    }
  });
  t.after(() => h.teardown());
  h.mountSettingsHostDOM();
  h.boot();
  await wait(180);
  const panel = h.document.querySelector('#settings-panel-account-quality');
  function fire(selector, value, badInput = false) {
    const target = panel.querySelector(selector);
    assert.ok(target, selector);
    if (value !== undefined) {
      target.value = String(value);
      target.validity = { badInput };
    }
    panel.dispatchEvent({ type: value === undefined ? 'click' : 'input', target });
    return target;
  }
  return { panel, fire, writes };
}

test('R8 quick mute advances only local policy version and keeps unsaved loss threshold', async t => {
  const { panel, fire, writes } = await r8SettingsFixture(t);
  fire('[data-fin-param="min_loss_usd"]', 4);
  fire('[data-s2p-alert-mute="60"]');
  await wait(40);
  assert.equal(writes[0].expected_policy_version, 10);
  assert.ok(writes[0].silenced_until);
  assert.match(panel.innerHTML, /维护静默生效中/);
  fire('[data-s2p-alert-policy-save]');
  await wait(40);
  assert.equal(writes[1].expected_policy_version, 11);
  assert.equal(writes[1].rules.finops_negative_margin.min_loss_usd, 4);
});

test('R8 quick mute 409 displays latest version and retains the rule draft', async t => {
  const { panel, fire } = await r8SettingsFixture(t, true);
  fire('[data-fin-param="min_loss_usd"]', 4);
  fire('[data-s2p-alert-mute="60"]');
  await wait(40);
  assert.match(panel.innerHTML, /本地 v10 → 线上最新 v12/);
  assert.match(panel.innerHTML, /s2p-aq-conflict-btn-primary[^>]*>拉取最新告警策略/);
  assert.match(panel.innerHTML, /data-fin-param="min_loss_usd"[^>]*value="4"/);
});

test('R8 invalid number editing blocks saving instead of clearing pool and group budgets', async t => {
  const { panel, fire } = await r8SettingsFixture(t);
  for (const key of ['pool_daily_budget_usd', 'daily_budget_usd']) {
    const field = '[data-fin-field="' + key + '"]';
    const input = fire(field, '', true);
    assert.equal(panel.querySelector('[data-s2p-sp-save]').disabled, true, key);
    assert.equal(input.getAttribute('aria-invalid'), 'true');
    assert.equal(panel.querySelector('[data-fin-act="clear"]').hidden, false);
    fire(field, 120);
    assert.equal(panel.querySelector('[data-s2p-sp-save]').disabled, false);
  }
  fire('[data-fin-field="daily_budget_usd"]', '');
  fire('[data-fin-field="pool_daily_budget_usd"]', '');
  assert.equal(panel.querySelector('[data-fin-act="clear"]').hidden, true);
  assert.equal(panel.querySelector('[data-s2p-sp-save]').disabled, false);
});

test('R8 empty budget warning threshold keeps 80 percent helper without NaN', async t => {
  const { panel, fire } = await r8SettingsFixture(t);
  fire('[data-fin-param="budget_warn_pct"]', '');
  assert.equal(panel.querySelector('[data-s2p-alert-policy-save]').disabled, true);
  fire('[data-fin-act="interval_minutes"]');
  assert.match(panel.innerHTML, /达 80% \/ 100% 告警/);
  assert.doesNotMatch(panel.innerHTML, /NaN%/);
});

test('R8 financial jumps only preview manual_drain on eligible accounts', async t => {
  for (const [source, flags] of [
    ['watchdog', { manual_drained: true, schedulable: false }],
    ['history', { circuit_broken_by_plugin: true }],
    ['watchdog', { auth_locked: true }],
    ['history', { schedulable: false }],
    ['watchdog', {}], ['history', {}]
  ]) {
    await t.test(source + ' ' + JSON.stringify(flags), async sub => {
      const previews = [], paths = [];
      const entity = { entity_key: 'finops:account:42', event_type: 'finops_negative_margin',
        account_id: 42, entity_name: 'VIP', severity: 'critical', recommended_action: 'intervene_account' };
      const account = { account_id: 42, name: 'VIP', status: 'active', schedulable: true, current_priority: 10, ...flags };
      const h = createHarness({ fetchImpl: async (url, opts) => {
        paths.push(url);
        if (url.includes('/finops/watchdog')) return itvOk({ enabled: true, capability: 'full', active_anomalies: [entity] });
        if (url.includes('/alerts/history')) return itvOk({ entries: [{ delivery_id: 'loss', status: 'sent',
          event_type: entity.event_type, entities: [entity] }] });
        if (url.includes('/overview')) return itvOk({ accounts: [account], summary: {} });
        if (url.includes('/daily') || url.includes('/period')) return itvOk(buildR4FinOpsPeriodFixture());
        if (url.endsWith('/intervene')) {
          previews.push(JSON.parse(opts.body));
          return itvOk({ before: { priority: 10 }, after: { priority: 150 }, group_impacts: [] });
        }
        return itvOk({ items: {}, auto_refresh_seconds: 0 });
      } });
      sub.after(() => h.teardown());
      h.setAccountRows([{ id: 42, name: 'VIP' }]);
      h.boot();
      await wait(130);
      function click(root, attr, value) {
        const target = h.document.createElement('button');
        target.setAttribute(attr, value);
        root.dispatchEvent({ type: 'click', target, stopPropagation() {} });
      }
      click(h.document.querySelector('[data-s2p-role="toolbar"]'), 'data-s2p-action', 'sched-panel');
      await wait(100);
      const drawer = h.document.querySelector('.s2p-aq-drawer-backdrop');
      if (source === 'history') {
        click(drawer, 'data-s2p-sched-tab', 'alerts');
        await wait(40);
        click(drawer, 'data-s2p-alert-h-toggle', 'loss');
      }
      assert.ok(drawer.innerHTML.includes('data-s2p-wd-intervene-acc="42"'));
      click(drawer, 'data-s2p-wd-intervene-acc', '42');
      await wait(60);
      if (Object.keys(flags).length) {
        assert.deepEqual(previews, []);
        assert.ok(paths.some(url => url.includes('/accounts/42/detail')));
        assert.ok(Array.from(h.document.querySelectorAll('.s2p-aq-drawer-backdrop')).some(el =>
          el.innerHTML.includes('账号质量诊断') && el.innerHTML.includes('不可调度')));
        assert.equal(h.document.querySelector('[data-s2p-itv-backdrop]'), null);
      } else {
        assert.deepEqual(previews.map(p => [p.account_id, p.action, p.dry_run]), [[42, 'manual_drain', true]]);
      }
    });
  }
});

async function r9Harness(t, intercept = () => null) {
  const calls = [], previews = [], matrix = r9Matrix(), probes = r9Probes();
  const h = createHarness({ fetchImpl: async (url, opts) => {
    calls.push({ url, opts });
    const custom = intercept(url, opts);
    if (custom) return custom;
    if (url.includes('/models/matrix')) return itvOk(matrix);
    if (url.includes('/models/probes')) return itvOk(probes);
    if (url.includes('/daily') || url.includes('/period')) return itvOk(buildR4FinOpsPeriodFixture());
    if (url.includes('/overview')) return itvOk({ accounts: [{ account_id:479, name:'主力', schedulable:true, status:'active' }], summary:{} });
    if (url.endsWith('/intervene')) {
      previews.push(JSON.parse(opts.body));
      return itvOk({ before:{ priority:10 }, after:{ priority:150 }, group_impacts:[] });
    }
    return itvOk({items:{},auto_refresh_seconds:0});
  }});
  t.after(() => h.teardown());
  h.setAccountRows([{id:479,name:'主力'}]);
  h.boot();
  await wait(130);
  function dispatch(root, attr, value, extra = {}, type = 'click') {
    const target = h.document.createElement(type === 'input' ? 'input' : 'button');
    target.setAttribute('data-s2p-' + attr, String(value));
    Object.entries(extra).forEach(([k,v]) => target.setAttribute('data-s2p-' + k,v));
    if (type === 'input') target.value = extra.text;
    root.dispatchEvent({type,target,stopPropagation(){}});
  }
  dispatch(h.document.querySelector('[data-s2p-role="toolbar"]'),'action','sched-panel');
  await wait(70);
  const panel = h.document.querySelector('.s2p-aq-drawer-backdrop');
  assert.ok(panel.innerHTML.includes('data-s2p-sched-tab="models"'));
  return {h, panel, matrix, probes, calls, previews, dispatch, click:(...args) => dispatch(panel, ...args)};
}

test('R9 AC-F1, S1: aggregate → account comparison → guarded R6, matrix and probe text escaped', async t => {
  const {panel, click, matrix, probes, previews} = await r9Harness(t);
  matrix.models[5].model = itvAttack;
  matrix.cells[0].account_name = itvAttack;
  probes.plans[0].latest_error_summary = itvAttack;
  click('sched-tab','models');
  await wait(30);
  assert.match(panel.innerHTML,/93\.3% 营收模型无探针/);
  assert.match(panel.innerHTML,/s2p-aq-mh-models/);
  click('mh-expand','gpt-6.3-astra');
  assert.match(panel.innerHTML,/同模型账号横向对比/);
  assert.ok(panel.innerHTML.indexOf('#479') < panel.innerHTML.indexOf('#485'));
  assert.match(panel.innerHTML,/&lt;img src=x/);
  assert.doesNotMatch(panel.innerHTML,/<img src=x/);
  click('mh-view','probes');
  await wait(30);
  assert.match(panel.innerHTML,/裸奔主力模型清单/);
  assert.match(panel.innerHTML,/7d 零真流量/);
  assert.match(panel.innerHTML,/&lt;img src=x/);
  assert.doesNotMatch(panel.innerHTML,/<img src=x/);
  click('mh-view','cells');
  await wait(30);
  click('wd-intervene-acc','479');
  await wait(40);
  assert.equal(previews.length,1);
  assert.equal(previews[0].dry_run,true);
  assert.equal(previews[0].account_id,479);
});

test('R9 AC-F2: model lock, drawer 11+ highlight, cached probe keyed by account and model', async t => {
  const model = 'gpt-6.3-astra';
  const models = Array.from({length:12},(_,i)=>({model:i===11?model:'m'+i,total_requests:100-i,error_rate_pct:i===4?40:0}));
  const {h, panel, click, matrix, calls, dispatch} = await r9Harness(t, url =>
    url.includes('/detail?') ? itvOk({account_meta:{name:'VIP'},summary:{},model_breakdown:models}) : null);
  matrix.cells[0].probe.status='zombie';
  matrix.cells[1].probe.status='covered_failing';
  click('model-drilldown',model);
  await wait(30);
  assert.ok(calls.some(c=>c.url.includes('model='+model)));
  assert.match(panel.innerHTML,/锁定模型: gpt-6\.3-astra/);
  assert.match(panel.innerHTML,/同模型账号横向对比/);
  click('mh-detail',479,{'mh-model':model});
  await wait(35);
  const drawer = h.document.querySelectorAll('.s2p-aq-drawer-backdrop')[1];
  assert.match(drawer.innerHTML,/收起至前 10 个/);
  assert.ok(drawer.innerHTML.indexOf('data-s2p-drawer-model="m4"') < drawer.innerHTML.indexOf('data-s2p-drawer-model="m0"'));
  assert.match(drawer.innerHTML,/僵尸探针/);
  assert.doesNotMatch(drawer.innerHTML,/探针败/);
  dispatch(drawer,'drawer-models-toggle',1);
  assert.equal((drawer.innerHTML.match(/data-s2p-drawer-model=/g)||[]).length,10);
  assert.equal(calls.filter(c=>c.url.includes('/models/')).length,1);
});

test('R9 AC-F3: 100-row pagination, 200ms debounce, stale requests, 503 cache, unmount', async t => {
  let slow, busy = false;
  const {h, panel, dispatch, click, matrix, calls} = await r9Harness(t, url => {
    if (url.includes('/models/matrix?window=1h')) return new Promise(resolve=>{slow=resolve;});
    if (busy && url.includes('/models/matrix')) return itvError(503,'SERVICE_BUSY');
  });
  matrix.cells = Array.from({length:150},(_,i)=>({...matrix.cells[2], account_id:100+i}));
  Object.assign(matrix.summary,{truncated:true,total_cells:7500,returned_cells:150,coverage_basis:'requests'});
  click('sched-tab','models');
  await wait(20);
  click('mh-view','cells');
  assert.match(panel.innerHTML,/87\.4% 请求模型无探针/);
  assert.match(panel.innerHTML,/当前共 7500/);
  assert.match(panel.innerHTML,/40\.0% vs 同号最优 1\.6%/);
  assert.equal((panel.innerHTML.match(/data-s2p-mh-detail=/g)||[]).length,100);
  click('mh-page',1);
  assert.equal((panel.innerHTML.match(/data-s2p-mh-detail=/g)||[]).length,150);
  dispatch(panel,'sched-search','models',{text:'nothing'},'input');
  await wait(80);
  assert.match(panel.innerHTML,/已展示 150/);
  await wait(150);
  assert.match(panel.innerHTML,/当前筛选条件无匹配单元/);
  click('mh-clear',1);
  click('mh-window','1h');
  click('mh-window','7d');
  await wait(20);
  assert.equal(calls.find(c=>c.url.includes('/models/matrix?window=1h')).opts.signal.aborted,true);
  slow(itvOk({summary:{},models:[],cells:[]}));
  await wait(20);
  assert.match(panel.innerHTML,/已展示 100/);
  busy=true;
  click('mh-refresh',1);
  await wait(20);
  assert.match(panel.innerHTML,/分析查询通道繁忙（503）/);
  assert.match(panel.innerHTML,/已展示 100/);
  h.teardown();
  assert.equal(h.document.querySelectorAll('[data-s2p-plugin="account-quality"]').length,0);
});

test('R9 AC-S1: authenticated Blob exports pin four views, never force refresh', async t => {
  const {h,click,calls} = await r9Harness(t);
  click('sched-tab','models');
  await wait(20);
  for (const [key,view] of [['matrix-csv','cells'],['matrix-json','full'],['probes-csv','plans'],['probes-json','full']]) {
    click('fin-export-toggle',1);
    click('fin-export-type',key);
    await wait(20);
    const {url,opts}=calls.filter(c=>c.url.includes('/models/export?')).at(-1);
    const q=new URL(url,'https://example.invalid').searchParams;
    const [scope,format]=key.split('-');
    assert.deepEqual(['scope','format','view','refresh'].map(k=>q.get(k)),[scope,format,view,'false']);
    assert.equal(opts.credentials,'same-origin');
    assert.equal(opts.headers.Accept,'*/*');
  }
  assert.equal(h.blobDownloads.length,4);
});

test('R9 QA P2-10 Card 5 Zone D shows both degraded capabilities and only suspends probe rules', async t => {
  const {panel} = await r8SettingsFixture(t, false, {
    status: "degraded", alerting: {},
    model_health_watchdog: {ops_available: false, probes_available: false}
  });
  assert.match(panel.innerHTML, /Ops 未开启（仅延迟生效） · 探针表不可用（僵尸规则已挂起）/);
  assert.match(panel.innerHTML, /Ops 未开启 · 仅延迟口径/);
  assert.match(panel.innerHTML, /探针表不可用 · 已挂起/);
  assert.equal(panel.querySelector('[data-s2p-alert-rule="account_model_degraded"]').disabled, false);
  assert.equal(panel.querySelector('[data-s2p-alert-rule="probe_zombie_storm"]').disabled, true);
});

test('R9 QA P2-8 signed micro margins, probe count and removable chips', async t => {
  const {panel, click, matrix} = await r9Harness(t);
  matrix.models[0].gross_margin = -0.001;
  matrix.models[1].gross_margin = 12345.67;
  click('sched-tab', 'models');
  await wait(25);
  assert.match(panel.innerHTML, /&lt;-\$0\.01/);
  assert.match(panel.innerHTML, /\+\$12,345\.67/);
  assert.doesNotMatch(panel.innerHTML, /-\$0\.00/);
  assert.match(panel.innerHTML, /探针与僵尸治理 3/);
  click('mh-only', 1);
  assert.doesNotMatch(panel.innerHTML, /data-s2p-mh-reset=/);
  click('mh-view', 'probes');
  await wait(25);
  assert.match(panel.innerHTML, /探针与僵尸治理 3/);
});

test('R9 empty matrix has neutral KPI cards without false success messages', async t => {
  const {panel, click, matrix} = await r9Harness(t);
  Object.assign(matrix, {models: [], cells: [], summary: {total_cells: 0, probes_available: true, ops_available: true}});
  click('sched-tab', 'models');
  await wait(25);
  assert.equal((panel.innerHTML.match(/s2p-aq-mh-kpi-card s2p-aq-mh-muted/g) || []).length, 4);
  assert.doesNotMatch(panel.innerHTML, /探针运行洁净|无隐形切流热点|当前窗口无撕裂/);
});

test('R9 Card 5 Zone D validates exact bounds and persists with policy version', async t => {
  const {panel,fire,writes}=await r8SettingsFixture(t,false,{},false);
  assert.match(panel.innerHTML,/模型健康与探针治理告警 · 2 项/);
  assert.match(panel.innerHTML,/data-fin-param="ttft_p95_ms"[^>]*value="20000" min="3000" max="120000"/);
  fire('[data-fin-param="ttft_p95_ms"]',2999);
  assert.equal(panel.querySelector('[data-s2p-alert-policy-save]').disabled,true);
  fire('[data-fin-param="ttft_p95_ms"]',120000);
  fire('[data-fin-param="min_consecutive_failures"]',20);
  fire('[data-s2p-alert-policy-save]');
  await wait(30);
  assert.equal(writes[0].expected_policy_version,10);
  assert.equal(writes[0].rules.account_model_degraded.ttft_p95_ms,120000);
  assert.equal(writes[0].rules.probe_zombie_storm.min_consecutive_failures,20);
});

test('R9 Tab 4 history routes both model and plan entities before burn fallback', async t => {
  const events = [
    ['account_model_degraded','model_health:account:479:ft:gpt:org',{error_rate_pct:40,tearing_error_gap_pp:38.4}],
    ['probe_zombie_storm','probe_zombie:account:479:plan:42',{consecutive_failures:50,traffic_7d_success:0}]
  ];
  const {panel,click,calls}=await r9Harness(t,url=>url.includes('/alerts/history')?itvOk({
    entries:events.map(([event_type,entity_key,metrics],i)=>({event_type,delivery_id:'evt'+i,status:'sent',entities:[{entity_key,metrics}]}))
  }):null);
  click('sched-tab','alerts');
  await wait(25);
  click('alert-h-model-health',1);
  await wait(25);
  assert.ok(calls.some(c=>c.url.includes('event_type=model_health')));
  assert.match(panel.innerHTML,/撕裂 \+38\.4pp/);
  assert.match(panel.innerHTML,/Plan #42/);
  assert.doesNotMatch(panel.innerHTML,/1h —/);
  click('alert-h-toggle','evt0');
  click('alert-h-toggle','evt1');
  assert.doesNotMatch(panel.innerHTML, /s2p-aq-alert-entity-snap">—/);
  assert.match(panel.innerHTML,/data-s2p-mh-jump="ft:gpt:org"/);
  assert.match(panel.innerHTML,/data-s2p-mh-plan="42"/);
  click('mh-plan','42');
  await wait(25);
  assert.match(panel.innerHTML,/现有定时探针健康与僵尸审计/);
  assert.match(panel.innerHTML,/93\.3% 营收模型无探针/);
});

test('R9 AC-F3: semantic tokens, strict alpha ceilings, keyboard and motion guards',()=>{
  const css=fs.readFileSync(path.join(path.dirname(LOADER_PATH),'loader.css'),'utf8');
  const dark=css.match(/html\.dark\s*\{([^}]*)\}/)[1];
  const tokens=[...dark.matchAll(/(--s2p-mh-[\w-]+):\s*rgba\([^)]*,\s*([.\d]+)\)/g)];
  assert.equal(tokens.length,12);
  for (const [,key,alpha] of tokens) assert.ok(+alpha <= (key.endsWith('-border') ? .36 : .16),key);
  assert.match(css,/prefers-reduced-motion: reduce[\s\S]*s2p-aq-mh-row-pulse/);
  assert.match(LOADER_SOURCE,/role="tab"[^>]+aria-controls="s2p-aq-panel-models"/);
});

// R9 data fixtures follow the public matrix and probe response shapes.
function r9Matrix() {
  const models = ['gpt-6.3-astra', 'gpt-6.2-sol', 'gpt-6.1-sol', 'deepseek-v4.1-flash', 'gemini-pro', 'opus'].map((model, i) => ({
    model, platforms:['openai'], account_count:2, anomaly_account_count: i < 3 ? 1 : 0, critical_account_count:i < 2 ? 1 : 0,
    tearing_account_count:i < 2 ? 1 : 0, total_requests:[12192,5044,912,751,247,86][i], success_count:[12024,5022,899,751,247,86][i],
    visible_error_count:[134,22,0,0,0,0][i], recovered_error_count:[34,0,13,0,0,0][i], error_rate_pct:[1.38,0.44,1.43,0,0,0][i],
    ttft_sample_count:50,ttft_p50_ms:3640+i*180,ttft_p95_ms:13240-i*1200,cache_hit_rate_pct:68.4,cache_eligible_requests:56,large_cold_start_requests:3,
    actual_cost:120.18,gross_margin:i===2?-4.2:42.18,gross_margin_pct:i===2?-3.49:35.1,
    probe_coverage_status:['uncovered','uncovered','has_zombie','covered_ok','covered_failing','covered_ok'][i],probe_covered_accounts:i<3?0:1
  }));
  const cells = models.flatMap((m,i)=>[0,1].map(j=>{
    const bad=!j&&i<3;
    return {...m, account_id: j?485:[479,122,482,148,176,201][i], account_name:j?'稳定通道':('主力通道 '+(i+1)),
      group_names:['生产组'],group_keys:['group:63'],platform:'openai',status:'active',priority:10,schedulable:true,
      total_requests:bad?[228,55,27][i]:m.total_requests-(i<3?[228,55,27][i]:43),visible_error_count:bad?m.visible_error_count:0,
      recovered_error_count:bad?m.recovered_error_count:0,error_rate_pct:bad?[73.68,40,48.15][i]:0,
      cell_status:bad?(i<2?'critical':'degraded'):'healthy',flags:bad?(i===2?['silent_failover_hotspot','model_margin_inversion']:['tearing_error','tearing_latency']):[],
      sibling_best_error_rate_pct:bad?1.6:null,tearing_error_gap_pp:bad?38.4:null,tearing_ttft_ratio:bad?13.04:null,
      sibling_best_ttft_p95_ms:5557,ttft_p95_ms:bad?72480:5557,tps_effective:38.4,probe:{status:i===2&&!j?'zombie':i<2?'uncovered':'covered_ok'}
    };
  }));
  return {window:'24h',include_recovered:true,generated_at:new Date().toISOString(),models,cells,summary:{
    total_models:6,total_accounts:7,total_cells:12,returned_cells:12,critical_cells:2,degraded_cells:1,tearing_accounts:2,silent_failover_cells:1,
    coverage_basis:'revenue',probe_coverage_pct:6.7,uncovered_revenue_pct:93.3,uncovered_request_pct:87.4,zombie_plan_count:1,zombie_fail_24h_total:50,
    ops_available:true,probes_available:true,finops_capability:'full',warnings:[]
  }};
}

function r9Probes() {
  const {models,cells}=r9Matrix();
  return {window:'24h',generated_at:new Date().toISOString(),probes_available:true,finops_capability:'full',
    coverage_summary:{coverage_basis:'revenue',ok_plans:1,failing_plans:1,zombie_plans:1,disabled_plans:1,uncovered_revenue_pct:93.3},
    uncovered_models:models.slice(0,2).map((m,i)=>({...m,revenue_share_pct:i?10.9:82.4,request_share_pct:i?25.6:61.8,
      active_account_count:3,recommended_accounts:cells.slice(0,3)})),
    plans:['zombie','failing','ok','disabled'].map((status,i)=>({...cells[i],status,plan_id:42+i,model_id:models[i+2].model,
      enabled:i!==3,cron_expression:'*/5 * * * *',consecutive_failures:[50,2,0,0][i],fail_24h:[50,4,0,0][i],total_24h:50,
      latest_latency_ms:543,last_run_at:new Date().toISOString(),traffic_7d_success:i?125:0,
      diagnosis_reason:i?'间歇性失败':'404 模型不支持',latest_error_summary:i?'Service temporarily unavailable':'404 model_not_found. The selected channel does not support this model or endpoint. Please check the configured model identifier and plan.'}))
  };
}

function r10Snapshot() {
  return {
    schema_version: 2,
    before: { tier: 'T1', priority: 1, score: 96, group_rank: 1, group_size: 8 },
    after: { tier: 'T2', priority: 10, score: 75, raw_score: 73, ema_score: 75, group_rank: 3, group_size: 8 },
    weighted_sum: 90, prior_score: 72, confidence: .8, imbalance_delta: -1, bayes_shrinkage_delta: -2,
    runtime_penalty: 3, tps_penalty: 4, ttft_penalty: 5, floor_clamp_delta: .01, hard_cap_delta: -2.01,
    ema_smoothing_delta: 2, reconciled_score: 75, guard_tags: ['model_tearing_blocked_t1'],
    contributions: ['可靠性','首字速度','探测延迟','稳定性','缓存命中'].map((label,i) => ({
      label, enabled: true, available: true, raw_score: 90, effective_weight: .2, weighted_points: 18, delta_vs_prev: i-3
    })),
    model_tearing_evidence: [{model: itvAttack, ttft_p95_ms: 34244, error_rate_pct: 8.3, revenue_share_pct: 38.4, request_share_pct: 29.1}],
    reasons: ['t1_shortboard_model_tearing', itvAttack + ' Bearer secretvalue sk-test-secret123 https://u:p@h?token=secretvalue']
  };
}

test('R10 waterfall shows all bridge terms, verifies ±0.1, limits SVG width and masks reasons', () => {
  const view = r7View(), c = r10Snapshot();
  const html = view.causalWaterfall(c);
  assert.equal((html.match(/<svg /g) || []).length, 5);
  assert.match(html, /偏科修正.*-1\.00.*先验收缩.*-2\.00.*运行态罚分.*-3\.00.*低 TPS 罚分.*-4\.00.*高 TTFT 罚分.*-5\.00.*底线归零.*\+0\.01.*硬封顶.*-2\.01.*EMA 平滑差.*\+2\.00.*最终动态分/);
  assert.match(html, /✓ 验算对齐/);
  c.reconciled_score = 75.1;
  assert.match(view.causalWaterfall(c), /✓ 验算对齐/);
  c.reconciled_score = 75.11;
  assert.doesNotMatch(view.causalWaterfall(c), /✓ 验算对齐/);
  c.contributions[0].enabled = false;
  c.contributions[1].available = false;
  assert.match(view.causalWaterfall(c), /未启用.*无数据/);
  assert.match(view.causalBar(500,'up'), /width="100\.0"/);
  assert.match(view.causalBar(-1,'down'), /width="0\.0"/);
  const panel = view.causalPanel({ account_id: 42, causal: c }, '');
  assert.match(panel, /Top-3.*&lt;img.*34\.2s.*38\.4%.*29\.1%/);
  assert.doesNotMatch(panel, /<img|secretvalue|sk-test-secret123|u:p@| style=|NaN/);
});

test('R10 timeline and audit share a batch, OR filters, blocked guards and escaped legacy details', async t => {
  const c = r10Snapshot(), run = 'auto-test-12345678';
  const ch = {account_id:42,account_name:'test-account',status:'blocked_transition',old_priority:1,new_priority:10,causal:c};
  const event = {...ch, run_id:run, trigger:'auto', score_delta:-21, rollbackable:false};
  const h = await interventionHarness(t, {score_breakdown:{}}, url => {
    if (url.includes('/causal-timeline')) return itvOk({current:c, events:[event], bridge_degraded:true, bridge_status:'stale_bypassed'});
    if (url.includes('/scheduling/audit')) return itvOk({
      heartbeat:{noop_ticks_since_last_change:24, retention_span_hours:49, audit_file_bytes:1048576, audit_max_bytes:20971520},
      entries:[{run_id:run,trigger:'auto',changes:[ch,{...ch,account_id:43,status:'applied',causal:null,dynamic_score:71,reason:itvAttack}]}]
    });
  });
  assert.ok(h.calls.some(c => c.url.endsWith('/accounts/42/causal-timeline?limit=10&window=7d')));
  assert.ok(!h.calls.some(c => c.url.includes('/scheduling/audit')));
  assert.match(h.drawer().innerHTML,/Fail-Open.*5 维加权因果瀑布/);
  assert.match(h.slot('audit').innerHTML,/最近 10 条因果变迁时间线.*定位批次/);
  assert.doesNotMatch(h.slot('audit').innerHTML,/单号回滚/);
  h.click('r10-jump-run',run);
  await wait(30);
  const audit = () => h.calls.filter(c => c.url.includes('/scheduling/audit')).at(-1).url;
  assert.match(audit(),/account_id=42&changes_only=true/);
  assert.match(h.drawer().innerHTML,/已折叠 24 次.*2d 1h.*5\.0%.*s2p-aq-audit-card-flash.*已拦截.*动态分 71\.0.*生效.*HTTP 200/);
  assert.equal(h.drawer().innerHTML.match(/data-s2p-r10-guard-filter=/g).length,7);
  assert.match(h.drawer().innerHTML,/data-s2p-rb-account-id="42"[^>]*disabled/);
  for (const tags of ['model_tearing_blocked_t1,model_tearing_capped_t3','proven_good_explore_aligned,proven_good_explore_extended',
    'cache_cold_start_damped,cache_model_exempted','zero_traffic_probe_damped','ttft_circuit_break','manual_intervention,manual_rollback,manual_pin']) {
    const pill = h.drawer().querySelectorAll('[data-s2p-r10-guard-filter]').find(el => el.getAttribute('data-s2p-r10-guard-filter') === tags);
    assert.ok(pill,tags);
    h.drawer().dispatchEvent({type:'click',target:pill});
    await wait(12);
    assert.ok(audit().includes('guard_tag='+encodeURIComponent(tags)));
  }
  h.click('r10-audit-changes-only');
  await wait(12);
  assert.match(audit(),/changes_only=false/);
  h.click('r10-toggle-causal',run+':42');
  h.click('r10-toggle-causal',run+':43');
  assert.match(h.drawer().innerHTML,/5 维加权因果瀑布.*v1\.9 历史记录/);
  assert.doesNotMatch(h.drawer().innerHTML,/<img|NaN|200 成功/);
});

test('R10 overview uses one response for bridge warnings and guard evidence, popover closes cleanly', async t => {
  const c = r10Snapshot();
  const h = await interventionHarness(t, {}, url => {
    if (url.includes('/overview')) return itvOk({ bridge_status:'stale_bypassed', bridge_degraded:true, accounts:[{
      account_id:42,name:'support',guard_tags:[...c.guard_tags,'proven_good_explore_extended','cache_model_exempted','zero_traffic_probe_damped'],
      model_tearing_evidence:c.model_tearing_evidence
    }],summary:{} });
  });
  h.click('itv-open-audit');
  await wait(20);
  h.click('sched-tab','overview');
  await wait(20);
  assert.match(h.drawer().innerHTML,/快照已超龄.*Fail-Open/);
  assert.equal(h.drawer().innerHTML.match(/data-s2p-r10-guard-pop=/g).length,4);
  const count = h.calls.length;
  h.click('r10-guard-pop','42:tear');
  const pop = h.query('.s2p-aq-r10-guard-pop');
  assert.match(pop.innerHTML,/Top-3.*&lt;img.*34\.2s/);
  assert.doesNotMatch(pop.innerHTML,/<img/);
  assert.equal(h.calls.length,count);
  h.click('r10-guard-pop','42:tear');
  assert.equal(h.query('.s2p-aq-r10-guard-pop'),null);
});

test('R10 anti-noise draft, v1.9 read-only replay and versioned save use distinct candidates', async t => {
  const calls=[];
  const h=createHarness({pathname:'/admin/settings',hash:'#plugin-account-quality',fetchImpl:async(url,opts)=>{
    const body=opts.body?JSON.parse(opts.body):{};
    calls.push({url,body,method:opts.method});
    if(url.endsWith('/what-if')) return itvOk({baseline_config_version:8,group_sla_diffs:[],risk_gate:{requires_confirmation:false},
      account_diff_summary:{net_changed_count:1},account_diffs:[{name:'sample',account_id:42,baseline_priority:1,candidate_priority:10,
        net_priority_delta:9,guard_tags_changed:true,baseline_guard_tags:['cache_model_exempted'],candidate_guard_tags:['model_tearing_blocked_t1']}]});
    if(url.endsWith('/config')) return itvOk({config_version:8,scoring:{algorithm_version:'v2',anti_noise_v2:{cache_smooth_damping_enabled:false}}});
    return itvOk({groups:[],accounts:[]});
  }});
  t.after(()=>h.teardown());
  h.mountSettingsHostDOM();h.boot();await wait(200);
  const panel=h.document.querySelector('#settings-panel-account-quality');
  const field=k=>panel.querySelector('[data-s2p-sp-field="scoring.anti_noise_v2.'+k+'"]');
  const edit=(key,value)=>{
    const target=field(key);assert.ok(target,key);
    if(typeof value==='boolean')target.checked=value;else target.value=String(value);
    panel.dispatchEvent({type:'change',target});
  };
  assert.equal(field('cache_smooth_damping_enabled').checked,false);
  assert.equal(field('explore_idle_extension_enabled').checked,true);
  edit('model_tearing_min_revenue_share_pct',22);
  edit('model_tearing_min_request_share_pct',23);
  edit('explore_idle_extension_enabled',false);
  edit('online_proven_min_samples',9);
  edit('relative_ttft_min_samples',6);
  edit('ema_reset_gap_minutes',180);
  await wait(460);
  const previews=()=>calls.filter(c=>c.url.endsWith('/what-if'));
  const draft=previews().at(-1).body.anti_noise_v2;
  assert.equal(Object.keys(draft).length,18);
  assert.equal(draft.model_tearing_min_revenue_share_pct,22);
  assert.equal(draft.model_tearing_min_request_share_pct,23);
  assert.equal(draft.explore_idle_extension_enabled,false);
  assert.equal(draft.relative_ttft_min_samples,6);
  assert.equal(draft.online_proven_min_samples,9);
  assert.equal(draft.ema_reset_gap_minutes,180);
  panel.dispatchEvent({type:'click',target:panel.querySelector('[data-s2p-r10-wi-compare-v19]')});
  await wait(50);
  const legacy=previews().at(-1).body.anti_noise_v2;
  assert.ok(Object.keys(legacy).filter(k=>k.endsWith('_enabled')).every(k=>legacy[k]===false));
  assert.equal(legacy.ema_reset_gap_minutes,30);
  assert.match(panel.querySelector('[data-s2p-wi-slot]').innerHTML,/当前 → 模拟 v1\.9.*降级降权.*新增 .*撕裂拦 T1.*解除 .*非缓存模型豁免/);
  assert.ok(!calls.some(c=>c.method==='PUT'));
  panel.dispatchEvent({type:'click',target:panel.querySelector('[data-s2p-sp-save]')});
  await wait(70);
  const save=calls.find(c=>c.method==='PUT');
  assert.equal(save.body.expected_config_version,8);
  assert.equal(save.body.enforce_what_if_gate,true);
  assert.deepEqual(save.body.scoring.anti_noise_v2,draft);
  assert.deepEqual(calls[calls.indexOf(save)-1].body.anti_noise_v2,draft);
});

test('R10 reminder presets update the preview and versioned policy without auto-enabling alerts',async t=>{
  const {panel,fire,writes}=await r8SettingsFixture(t,false,{},false);
  assert.match(panel.innerHTML,/30m → 60m → 120m → 240m → 480m/);
  const activePresets = () => panel.querySelectorAll('[data-s2p-r10-reminder]').filter(chip => chip.classList.contains('s2p-aq-active')).map(chip => chip.getAttribute('value'));
  assert.deepEqual(activePresets(), ['2', '5']);
  fire('[data-s2p-alert-policy="reminder_backoff_multiplier"]',3);
  fire('[data-s2p-alert-policy="max_reminders_per_incident"]',3);
  assert.match(panel.querySelector('[data-s2p-r10-preview]').innerHTML,/30m → 90m → 270m/);
  assert.deepEqual(activePresets(), ['3', '3']);
  fire('[data-s2p-r10-reminder="reminder_backoff_multiplier"]');
  assert.deepEqual(activePresets(), ['1', '3']);
  fire('[data-s2p-alert-policy-save]');
  await wait(40);
  assert.equal(writes[0].expected_policy_version,10);
  assert.equal(writes[0].enabled,false);
  assert.equal(writes[0].reminder_backoff_multiplier,1);
  assert.equal(writes[0].max_reminders_per_incident,3);
});

test('R10 drawer rendering, charts, skeletons and hover labels require no inline styles', () => {
  const start = LOADER_SOURCE.indexOf('function renderDrawer()');
  const end = LOADER_SOURCE.indexOf('function onDrawerClick', start);
  assert.ok(start > 0 && end > start);
  const drawer = LOADER_SOURCE.slice(start, end);
  assert.doesNotMatch(drawer, /\bstyle\s*=|\.style\.|\son[a-z]+\s*=\s*["']/i);
  assert.match(drawer, /<rect class="s2p-aq-mece-seg"/);
  assert.match(drawer, /causalBar\(v,/);
});

test('R10 audit diff signs and colors are independent for errors, TTFT and cache', () => {
  const view = r7View(), c = r10Snapshot();
  Object.assign(c.before, {ttft_p95_ms:6600,error_rate_pct:0.2,cache_hit_rate_pct:80});
  Object.assign(c.after, {ttft_p95_ms:13400,error_rate_pct:1.2,cache_hit_rate_pct:71});
  const panel = view.causalPanel({causal:c}, '');
  assert.match(panel, /s2p-aq-r10-down">\+103\.0%.*s2p-aq-r10-down">\+1\.0 pp.*s2p-aq-r10-down">-9\.0 pp/);
  assert.match(panel, /∑ 75\.00 = <strong>75\.00<\/strong>.*\(.*-21\.00.*\)/);
  [c.before,c.after]=[c.after,c.before];
  assert.match(view.causalPanel({causal:c}, ''), /s2p-aq-r10-up">-50\.7%.*s2p-aq-r10-up">-1\.0 pp.*s2p-aq-r10-up">\+9\.0 pp/);
  assert.doesNotMatch(view.causalPanel({}, '单号回滚'), /单号回滚/);
});
