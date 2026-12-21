import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import vm from 'node:vm';

const html = readFileSync(new URL('templates/index.html', import.meta.url), 'utf8');
const script = html.match(/<script>([\s\S]*?)<\/script>/)[1];
const flush = async () => { for (let i = 0; i < 12; i++) await Promise.resolve(); };

function makeNode(tag) {
  return {
    tag,
    className: '',
    textContent: '',
    children: [],
    get firstChild() { return this.children[0] || null; },
    appendChild(child) { this.children.push(child); return child; },
    removeChild(child) {
      const idx = this.children.indexOf(child);
      if (idx >= 0) this.children.splice(idx, 1);
      return child;
    },
  };
}

function page({ status = 'idle', touched = false } = {}) {
  const timers = new Map();
  const requests = [];
  let reloads = 0;
  const listeners = {};
  let id = 0;

  const main = {
    ...makeNode('main'),
    getAttribute: name => (name === 'data-status' ? status : null),
    contains: () => false,
  };
  main.appendChild(makeNode('form'));

  const pw = { value: touched ? 'secret' : '' };
  const body = makeNode('body');
  const document = {
    body,
    activeElement: body,
    visibilityState: 'visible',
    querySelector: sel => (sel === 'main' ? main : null),
    getElementById: elId => (elId === 'password' ? pw : null),
    createElement: tag => makeNode(tag),
    addEventListener: (name, fn) => { listeners[name] = fn; },
  };
  const fetch = (url, opts) => new Promise((resolve, reject) => {
    requests.push({ url, opts, resolve, reject });
    opts.signal.addEventListener('abort', () => reject(new Error('aborted')));
  });

  vm.runInNewContext(script, {
    window: {
      fetch,
      AbortController,
      location: { reload: () => { reloads += 1; } },
    },
    document, fetch, AbortController,
    setTimeout: (fn, ms) => { timers.set(++id, { fn, ms }); return id; },
    clearTimeout: tid => timers.delete(tid),
  });

  const setVisibility = state => {
    document.visibilityState = state;
    listeners.visibilitychange?.();
  };

  return {
    requests, main, timers,
    get reloads() { return reloads; },
    handedOff: () => main.children.some(c => c.textContent === 'Setup continues on your Art Computer'),
    setVisibility,
    tick(ms) {
      const timer = [...timers].find(([, t]) => t.ms === ms);
      assert.ok(timer, `expected ${ms}ms timer; have ${[...timers.values()].map(t => t.ms)}`);
      timers.delete(timer[0]);
      timer[1].fn();
    },
  };
}

const answer = (req, state) => req.resolve({ ok: true, json: async () => ({ state }) });

test('post-sheet Safari return aborts frozen poll and hands off in 2 fast misses', async () => {
  const p = page();
  assert.equal(p.requests.length, 1);

  // Native sheet slides over Safari while the initial poll is still in flight.
  p.setVisibility('hidden');
  // Sheet submits and closes; Safari returns with the hotspot already gone.
  p.setVisibility('visible');
  await flush();
  assert.ok(p.requests[0].opts.signal.aborted, 'frozen pre-sheet poll is aborted');
  assert.equal(p.requests.length, 2, 'fresh visibility poll starts immediately');

  // Two fast misses (700 ms timeout, 200 ms retry) hand off instead of waiting ~6.5 s.
  p.tick(700);
  await flush();
  assert.equal(p.handedOff(), false);
  p.tick(200);
  assert.equal(p.requests.length, 3);
  p.tick(700);
  await flush();
  assert.equal(p.handedOff(), true);

  // Return watcher still reloads into the picker if the join fails and the AP comes back.
  p.tick(3000);
  assert.equal(p.requests[3].opts.headers['X-Setup-Watcher'], '1');
  answer(p.requests[3], 'failed');
  await flush();
  assert.equal(p.reloads, 1);
});

test('returning from hidden while hotspot is still up keeps the form intact', async () => {
  const p = page();
  answer(p.requests[0], 'idle');
  await flush();

  p.setVisibility('hidden');
  p.setVisibility('visible');
  assert.equal(p.requests.length, 2);
  answer(p.requests[1], 'idle');
  await flush();
  assert.equal(p.handedOff(), false);

  // After answering once, normal foreground miss budget (3 × 1500 ms) applies again.
  p.tick(2000);
  p.tick(1500);
  await flush();
  p.tick(1000);
  p.tick(1500);
  await flush();
  assert.equal(p.handedOff(), false, 'two misses in foreground are not enough');
});

test('touched form never hands off on network misses even after hidden return', async () => {
  const p = page({ touched: true });
  answer(p.requests[0], 'idle');
  await flush();

  p.setVisibility('hidden');
  p.setVisibility('visible');
  for (let i = 0; i < 4; i++) {
    p.tick(1500);
    await flush();
    p.tick(1000);
  }
  assert.equal(p.handedOff(), false);
});
