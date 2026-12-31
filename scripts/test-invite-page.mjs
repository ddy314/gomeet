// Run with node --test scripts/test-invite-page.mjs.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { runInNewContext } from 'node:vm';
import test from 'node:test';

const source = readFileSync(fileURLToPath(new URL('../web/join/index.html', import.meta.url)), 'utf8');
const script = source.match(/<script>([\s\S]*?)<\/script>/)[1];

function page(hash, { blocked = false, copyText = async () => {} } = {}) {
  const elements = new Map();
  for (const name of ['meeting', 'invalid', 'code', 'open', 'copy', 'status']) {
    elements.set(name, {
      hidden: true, textContent: '', events: {},
      addEventListener(type, callback) { this.events[type] = callback; },
      removeAttribute(name) { delete this[name]; },
    });
  }
  const requests = [];
  const listeners = {};
  const selection = { removeAllRanges() {}, addRange(range) { this.selected = range.node; } };
  const window = {
    location: { hash, assign(target) { requests.push(target); if (blocked) throw new Error('blocked'); } },
    addEventListener(type, callback) { listeners[type] = callback; },
    getSelection: () => selection,
  };
  const document = {
    getElementById: name => elements.get(name),
    createRange: () => ({ selectNodeContents(node) { this.node = node; } }),
  };
  runInNewContext(script, { window, document, navigator: { clipboard: { writeText: copyText } } });
  return {
    elements, requests, selection,
    changeHash(value) { window.location.hash = value; listeners.hashchange(); },
  };
}

test('valid meetings request only a canonical application URL and copy only digits', async () => {
  for (const code of ['100000000', '123456789', '999999999']) {
    let copied;
    const p = page('#' + code, { copyText: async value => { copied = value; } });
    assert.deepEqual(p.requests, ['gomeet://join/' + code]);
    assert.equal(p.elements.get('open').href, p.requests[0]);
    assert.equal(p.elements.get('code').textContent, code.match(/.{3}/g).join(' '));
    assert.equal(p.elements.get('meeting').hidden, false);
    assert.equal(p.elements.get('invalid').hidden, true);
    await p.elements.get('copy').events.click();
    assert.equal(copied, code);
    assert.equal(p.elements.get('status').textContent, '已复制会议号');
  }
});

test('missing, malformed and hostile fragments cannot launch the app', () => {
  for (const hash of ['', '#', '#023456789', '#12345678', '#1234567890', '#１２３４５６７８９', '#123456789?server=evil', '#123456789/', '#%31%32%33%34%35%36%37%38%39', '#javascript:alert(1)', '#<img src=x onerror=alert(1)>']) {
    const p = page(hash);
    assert.deepEqual(p.requests, [], hash);
    assert.equal(p.elements.get('open').href, undefined, hash);
    assert.equal(p.elements.get('meeting').hidden, true, hash);
    assert.equal(p.elements.get('invalid').hidden, false, hash);
  }
});

test('a blocked automatic open preserves a clickable fallback', () => {
  const p = page('#123456789', { blocked: true });
  assert.equal(p.elements.get('open').href, 'gomeet://join/123456789');
  assert.equal(p.elements.get('status').textContent, '请点击上方按钮打开 GoMeet。');
  p.elements.get('open').events.click();
  assert.equal(p.elements.get('status').textContent, '请在浏览器提示中允许打开 GoMeet。');
});

test('denied clipboard permission selects the displayed meeting number', async () => {
  const p = page('#123456789', { copyText: async () => { throw new Error('permission denied'); } });
  await p.elements.get('copy').events.click();
  assert.equal(p.selection.selected, p.elements.get('code'));
  assert.equal(p.elements.get('status').textContent, '已选中会议号，请手动复制。');
});

test('fragment changes clear stale links and do not show stale clipboard results', async () => {
  let finishCopy;
  const p = page('#123456789', { copyText: () => new Promise(resolve => { finishCopy = resolve; }) });
  const copying = p.elements.get('copy').events.click();
  p.changeHash('#987654321');
  finishCopy();
  await copying;
  assert.equal(p.elements.get('status').textContent, '正在请求打开 GoMeet…');
  assert.equal(p.elements.get('open').href, 'gomeet://join/987654321');
  p.changeHash('#invalid');
  assert.equal(p.elements.get('code').textContent, '');
  assert.equal(p.elements.get('open').href, undefined);
  assert.equal(p.elements.get('meeting').hidden, true);
});

test('the page loads no external resources and sends no requests with the meeting code', () => {
  assert.equal(/<(?:script|img|iframe|link)\b[^>]*(?:src|href)\s*=/i.test(source), false);
  assert.equal(/\b(?:fetch|XMLHttpRequest|sendBeacon|WebSocket)\b/.test(script), false);
  assert.match(source, /name="referrer" content="no-referrer"/);
  assert.match(source, /https:\/\/github.com\/ddy314\/gomeet\/releases\/latest/);
});
