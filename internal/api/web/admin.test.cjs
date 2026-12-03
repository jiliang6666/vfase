'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const defaultPagePath = path.join(__dirname, 'admin.html');
const pagePath = process.env.VF_ADMIN_HTML
  ? path.resolve(process.env.VF_ADMIN_HTML)
  : defaultPagePath;
let pageCache = '';

const expectedIds = [
  'autoNew',
  'apiDocGroups',
  'apiDocSearch',
  'apiDocStatus',
  'backfillNow',
  'backfillOnStart',
  'connect',
  'connection',
  'copyToken',
  'createToken',
  'dismissToken',
  'frames',
  'height',
  'issuedToken',
  'libraryEditorForm',
  'libraryId',
  'libraryList',
  'libraryName',
  'libraryRoots',
  'librarySettingsStatus',
  'refreshTokens',
  'refreshLibraries',
  'reloadDocs',
  'reload',
  'resetWeights',
  'saveLibrary',
  'save',
  'saveNote',
  'scanNow',
  'statAnalyzed',
  'statFavorites',
  'statFailed',
  'statItems',
  'statPending',
  'statPlayed',
  'statPlays',
  'statResume',
  'statSessions',
  'timeout',
  'timezone',
  'toast',
  'token',
  'tokenCreateStatus',
  'tokenCreateForm',
  'tokenList',
  'tokenName',
  'tokenReveal',
  'tokenRole',
  'tokenStatus',
  'wAudio',
  'wCast',
  'wGenre',
  'wQuality',
  'wRhythm',
  'wSeries',
  'wTag',
  'wVisual',
  'weightTotal',
  'width',
  'workers'
];

const expectedApiPaths = [
  '/api/v1/analysis/backfill',
  '/api/v1/api-docs',
  '/api/v1/library-settings',
  '/api/v1/scan',
  '/api/v1/settings',
  '/api/v1/tokens',
  '/api/v1/tokens/'
];

const weightKeys = [
  'visual',
  'rhythm',
  'audio',
  'tag',
  'genre',
  'cast',
  'series_studio',
  'quality'
];

const weightIds = {
  visual: 'wVisual',
  rhythm: 'wRhythm',
  audio: 'wAudio',
  tag: 'wTag',
  genre: 'wGenre',
  cast: 'wCast',
  series_studio: 'wSeries',
  quality: 'wQuality'
};

const sampleSettings = {
  analysis: {
    auto_new: false,
    backfill_on_start: false,
    workers: 3,
    frames: 8,
    width: 96,
    height: 96,
    timeout_seconds: 120
  },
  similarity: {
    visual: 0.5,
    rhythm: 0.1,
    audio: 0.1,
    tag: 0.15,
    genre: 0.1,
    cast: 0.05,
    series_studio: 0.05,
    quality: 0.05
  },
  schedules: {
    scan: {
      enabled: false,
      mode: 'daily',
      interval_minutes: 1440,
      daily_time: '03:00'
    },
    analysis: {
      enabled: false,
      mode: 'daily',
      interval_minutes: 1440,
      daily_time: '03:00'
    }
  }
};

function readPage() {
  if (pageCache) return pageCache;
  try {
    pageCache = fs.readFileSync(pagePath, 'utf8');
    return pageCache;
  } catch (error) {
    throw new Error(`无法读取 admin 页面 ${pagePath}: ${error.message}`);
  }
}

function inlineScript(html) {
  const match = html.match(/<script\b[^>]*>([\s\S]*?)<\/script>/i);
  assert.ok(match, 'admin 页面必须包含内联脚本');
  return match[1];
}

function openingTag(html, id) {
  const escaped = id.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  const match = html.match(new RegExp(`<[a-z][^>]*\\bid=["']${escaped}["'][^>]*>`, 'i'));
  assert.ok(match, `缺少 #${id}`);
  return match[0];
}

class FakeClassList {
  constructor(element) {
    this.element = element;
  }

  add(...names) {
    for (const name of names) this.element._classes.add(name);
  }

  remove(...names) {
    for (const name of names) this.element._classes.delete(name);
  }

  contains(name) {
    return this.element._classes.has(name);
  }

  toggle(name, force) {
    const enabled = force === undefined ? !this.contains(name) : Boolean(force);
    if (enabled) this.add(name);
    else this.remove(name);
    return enabled;
  }
}

class FakeEvent {
  constructor(type, init = {}) {
    this.type = type;
    this.target = init.target || null;
    this.currentTarget = init.currentTarget || this.target;
    this.submitter = init.submitter || null;
    this.key = init.key || '';
    this.defaultPrevented = false;
  }

  preventDefault() {
    this.defaultPrevented = true;
  }
}

class FakeElement {
  constructor(document, tagName, id = '', options = {}) {
    this.ownerDocument = document;
    this.tagName = tagName.toUpperCase();
    this.id = id;
    this.parentNode = null;
    this.children = [];
    this._classes = new Set();
    this._classList = new FakeClassList(this);
    this._listeners = new Map();
    this._attributes = new Map();
    this._disabled = false;
    this._inert = false;
    this._customValidity = '';
    this._value = options.value ?? '';
    this.checked = Boolean(options.checked);
    this.type = options.type || '';
    this.name = options.name || '';
    this._textContent = options.textContent || '';
    this.readOnly = Boolean(options.readOnly);
    this.dataset = {...(options.dataset || {})};
    this.data = {...(options.data || {})};
    this.form = null;
  }

  get className() {
    return [...this._classes].join(' ');
  }

  set className(value) {
    this._classes = new Set(String(value).split(/\s+/).filter(Boolean));
  }

  get classList() {
    return this._classList;
  }

  get disabled() {
    return this._disabled;
  }

  set disabled(value) {
    this._disabled = Boolean(value);
    if (this._disabled && this.ownerDocument.activeElement === this) {
      this.ownerDocument.activeElement = this.ownerDocument.body;
    }
  }

  get inert() {
    return this._inert;
  }

  set inert(value) {
    this._inert = Boolean(value);
    const active = this.ownerDocument.activeElement;
    if (this._inert && active && this.contains(active)) {
      this.ownerDocument.activeElement = this.ownerDocument.body;
    }
  }

  get value() {
    return this._value;
  }

  set value(value) {
    this._value = String(value);
  }

  get textContent() {
    if (this.children.length === 0) return this._textContent;
    return this.children.map((child) => child.textContent).join('');
  }

  set textContent(value) {
    this._textContent = String(value);
    for (const child of this.children) child.parentNode = null;
    this.children = [];
  }

  get required() {
    return this._attributes.has('required');
  }

  get validity() {
    return {valid: this.checkValidity()};
  }

  append(...nodes) {
    for (const node of nodes) {
      if (node && node.nodeType === 3) {
        node.parentNode = this;
        this.children.push(node);
        continue;
      }
      if (!(node instanceof FakeElement)) continue;
      node.parentNode = this;
      this.children.push(node);
      if (this.tagName === 'FORM' && ['INPUT', 'SELECT', 'TEXTAREA', 'BUTTON'].includes(node.tagName)) {
        node.form = this;
      }
    }
  }

  replaceChildren(...nodes) {
    for (const child of this.children) child.parentNode = null;
    this.children = [];
    this.append(...nodes);
  }

  contains(node) {
    for (let current = node; current; current = current.parentNode) {
      if (current === this) return true;
    }
    return false;
  }

  closest(selector) {
    for (let current = this; current; current = current.parentNode) {
      if (matchSelector(current, selector)) return current;
    }
    return null;
  }

  matches(selector) {
    return matchSelector(this, selector);
  }

  querySelector(selector) {
    return this.querySelectorAll(selector)[0] || null;
  }

  querySelectorAll(selector) {
    const found = [];
    visit(this, (node) => {
      if (node !== this && matchSelector(node, selector)) found.push(node);
    });
    return found;
  }

  addEventListener(type, listener) {
    const listeners = this._listeners.get(type) || [];
    listeners.push(listener);
    this._listeners.set(type, listeners);
  }

  dispatchEvent(event) {
    if (!event.target) event.target = this;
    if (!event.currentTarget) event.currentTarget = this;
    const listeners = this._listeners.get(event.type) || [];
    for (const listener of listeners) listener.call(this, event);
    return !event.defaultPrevented;
  }

  click() {
    if (this.disabled) return;
    if (this.type === 'submit' && this.form) {
      this.form.requestSubmit(this);
      return;
    }
    this.dispatchEvent(new FakeEvent('click', {target: this, currentTarget: this}));
  }

  focus() {
    if (this.disabled || this.isInert()) return;
    this.ownerDocument.activeElement = this;
  }

  blur() {
    if (this.ownerDocument.activeElement === this) {
      this.ownerDocument.activeElement = this.ownerDocument.body;
    }
  }

  select() {}

  setSelectionRange() {}

  isInert() {
    for (let current = this; current; current = current.parentNode) {
      if (current.inert) return true;
    }
    return false;
  }

  checkValidity() {
    if (this.disabled) return true;
    if (this._customValidity) return false;
    if (this.required && this.value.trim() === '') return false;
    if (this.type === 'number' && this.value !== '') {
      const value = Number(this.value);
      if (!Number.isFinite(value)) return false;
      if (this.min !== '' && value < Number(this.min)) return false;
      if (this.max !== '' && value > Number(this.max)) return false;
    }
    return true;
  }

  reportValidity() {
    const valid = this.checkValidity();
    if (!valid) this.focus();
    return valid;
  }

  setCustomValidity(message) {
    this._customValidity = String(message);
  }

  requestSubmit(submitter = null) {
    const controls = this.querySelectorAll('input,select,textarea');
    for (const control of controls) {
      if (!control.checkValidity()) {
        control.focus();
        control.dispatchEvent(new FakeEvent('invalid', {target: control}));
        return;
      }
    }
    this.dispatchEvent(new FakeEvent('submit', {
      target: this,
      currentTarget: this,
      submitter
    }));
  }

  setAttribute(name, value) {
    const text = String(value);
    this._attributes.set(name, text);
    if (name === 'class') this.className = text;
  }

  getAttribute(name) {
    return this._attributes.has(name) ? this._attributes.get(name) : null;
  }

  hasAttribute(name) {
    return this._attributes.has(name);
  }

  removeAttribute(name) {
    this._attributes.delete(name);
  }
}

class FakeDocument {
  constructor() {
    this.elements = new Map();
    this.body = new FakeElement(this, 'body');
    this.activeElement = this.body;
    this.hidden = false;
  }

  createElement(tagName) {
    return new FakeElement(this, tagName);
  }

  createTextNode(textContent) {
    return {
      nodeType: 3,
      parentNode: null,
      children: [],
      textContent: String(textContent)
    };
  }

  getElementById(id) {
    return this.elements.get(id) || null;
  }

  querySelector(selector) {
    return this.querySelectorAll(selector)[0] || null;
  }

  querySelectorAll(selector) {
    const found = [];
    visit(this.body, (node) => {
      if (node !== this.body && matchSelector(node, selector)) found.push(node);
    });
    return found;
  }
}

class FakeFormData {
  constructor(form) {
    this.values = new Map();
    for (const control of form.querySelectorAll('input,select,textarea')) {
      if (!control.name) continue;
      this.values.set(control.name, control.value);
    }
  }

  get(name) {
    return this.values.has(name) ? this.values.get(name) : null;
  }
}

function visit(root, callback) {
  callback(root);
  for (const child of root.children) visit(child, callback);
}

function matchSelector(element, selector) {
  if (!element || element.nodeType === 3) return false;
  const parts = selector.trim().split(/\s+/);
  if (parts.length > 1) {
    if (!matchSelector(element, parts[parts.length - 1])) return false;
    for (let ancestor = element.parentNode; ancestor; ancestor = ancestor.parentNode) {
      let matches = true;
      for (let index = 0; index < parts.length - 1; index++) {
        if (!matchSelector(ancestor, parts[index])) {
          matches = false;
          break;
        }
      }
      if (matches) return true;
    }
    return false;
  }
  if (selector === 'main') return element.tagName === 'MAIN';
  if (selector === 'input') return element.tagName === 'INPUT';
  if (selector === 'select') return element.tagName === 'SELECT';
  if (selector === 'textarea') return element.tagName === 'TEXTAREA';
  if (selector === 'button') return element.tagName === 'BUTTON';
  if (selector === 'input:enabled') return element.tagName === 'INPUT' && !element.disabled;
  if (selector === 'input,select,textarea') {
    return ['INPUT', 'SELECT', 'TEXTAREA'].includes(element.tagName);
  }
  if (selector.startsWith('#')) return element.id === selector.slice(1);
  if (selector.startsWith('.') && !selector.includes('[')) {
    return element.classList.contains(selector.slice(1));
  }
  const attribute = selector.match(/^\[([^\]=]+)(?:=["']?([^"'\]]*)["']?)?\]$/);
  if (attribute) {
    const [, name, expected] = attribute;
    if (Object.hasOwn(element.data, name)) {
      return expected === undefined || String(element.data[name]) === expected;
    }
    const actual = element.getAttribute(name);
    return actual !== null && (expected === undefined || actual === expected);
  }
  return false;
}

function buildDocument(html) {
  const document = new FakeDocument();
  const add = (parent, tagName, id, options = {}) => {
    const element = new FakeElement(document, tagName, id, options);
    parent.append(element);
    if (id) document.elements.set(id, element);
    return element;
  };

  const page = add(document.body, 'div', '', {});
  const main = add(page, 'main', '');
  const rail = add(page, 'aside', '');
  const connectForm = add(rail, 'form', 'connectForm');
  add(connectForm, 'input', 'token', {type: 'password', name: 'token'});
  add(connectForm, 'button', 'connect', {type: 'submit'});
  add(rail, 'p', 'connection', {textContent: '输入管理员令牌后加载配置。'});
  add(rail, 'p', 'connectionInline', {textContent: '尚未连接'});

  const stats = add(page, 'section', '');
  for (const id of [
    'statItems', 'statAnalyzed', 'statPending', 'statFailed',
    'statFavorites', 'statPlayed', 'statResume', 'statPlays', 'statSessions'
  ]) {
    add(stats, 'strong', id, {textContent: '—'});
  }

  const libraries = add(main, 'section', 'libraries');
  const libraryListPanel = add(libraries, 'section', '');
  add(libraryListPanel, 'p', 'librarySettingsStatus');
  add(libraryListPanel, 'button', 'refreshLibraries', {type: 'button'});
  add(libraryListPanel, 'div', 'libraryList');
  const libraryEditor = add(libraries, 'section', '');
  add(libraryEditor, 'h3', 'libraryEditorTitle');
  add(libraryEditor, 'p', 'libraryEditorMeta');
  add(libraryEditor, 'button', 'newLibrary', {type: 'button'});
  const libraryForm = add(libraryEditor, 'form', 'libraryEditorForm');
  add(libraryForm, 'input', 'libraryId', {type: 'text'});
  add(libraryForm, 'input', 'libraryName', {type: 'text'});
  add(libraryForm, 'input', 'libraryEnabled', {type: 'checkbox', checked: true});
  add(libraryForm, 'button', 'addLibraryPath', {type: 'button'});
  add(libraryForm, 'div', 'libraryRoots');
  add(libraryForm, 'p', 'libraryEditorStatus');
  add(libraryForm, 'button', 'saveLibrary', {type: 'submit'});
  add(libraryForm, 'button', 'scanLibrary', {type: 'button'});
  add(libraryForm, 'button', 'resetLibrary', {type: 'button'});

  const analysis = add(main, 'section', 'analysis');
  for (const id of ['autoNew', 'backfillOnStart', 'workers', 'frames', 'width', 'height', 'timeout']) {
    const tagName = id === 'autoNew' || id === 'backfillOnStart' ? 'input' : 'input';
    add(analysis, tagName, id, {
      type: id === 'autoNew' || id === 'backfillOnStart' ? 'checkbox' : 'number'
    });
  }
  add(analysis, 'button', 'backfillNow', {type: 'button'});
  add(analysis, 'button', 'scanNow', {type: 'button'});

  const strategy = add(main, 'section', 'strategy');
  const weights = add(strategy, 'div', 'weights');
  for (const key of weightKeys) {
    add(weights, 'input', weightIds[key], {
      type: 'range',
      data: {'data-weight': key}
    });
    const output = add(weights, 'output', '', {data: {'data-output': key}});
    output.setAttribute('data-output', key);
  }
  add(strategy, 'strong', 'weightTotal', {textContent: '—'});
  add(strategy, 'button', 'resetWeights', {type: 'button'});

  const schedule = add(main, 'section', 'schedule');
  add(schedule, 'span', 'timezone');
  for (const name of ['scan', 'analysis']) {
    const block = add(schedule, 'div', '', {data: {'data-schedule': name}});
    const enabled = add(block, 'input', '', {type: 'checkbox'});
    const mode = add(block, 'select', '');
    mode.value = 'daily';
    const intervalField = add(block, 'label', '');
    intervalField.classList.add('interval-field');
    const interval = add(intervalField, 'input', '', {type: 'number'});
    const dailyField = add(block, 'label', '');
    dailyField.classList.add('daily-field');
    const dailyTime = add(dailyField, 'input', '', {type: 'time'});
    const meta = add(block, 'p', '');
    enabled.setAttribute('data-schedule-enabled', '');
    mode.setAttribute('data-schedule-mode', '');
    interval.setAttribute('data-schedule-interval', '');
    dailyTime.setAttribute('data-schedule-time', '');
    meta.setAttribute('data-schedule-meta', '');
  }

  const tokens = add(main, 'section', 'tokens');
  const form = add(tokens, 'form', 'tokenCreateForm');
  add(form, 'input', 'tokenName', {type: 'text', name: 'tokenName'});
  document.getElementById('tokenName').setAttribute('required', '');
  add(form, 'select', 'tokenRole', {name: 'tokenRole', value: ''});
  add(form, 'button', 'createToken', {type: 'submit'});
  add(form, 'p', 'tokenCreateStatus');
  const reveal = add(tokens, 'section', 'tokenReveal');
  reveal.classList.add('hidden');
  add(reveal, 'h3', 'tokenRevealTitle');
  add(reveal, 'textarea', 'issuedToken', {readOnly: true});
  add(reveal, 'button', 'copyToken', {type: 'button'});
  add(reveal, 'button', 'dismissToken', {type: 'button'});
  add(tokens, 'h3', 'tokenListTitle');
  add(tokens, 'button', 'refreshTokens', {type: 'button'});
  add(tokens, 'p', 'tokenStatus');
  add(tokens, 'ul', 'tokenList');

  add(page, 'span', 'saveNote');
  add(page, 'button', 'reload', {type: 'button'});
  add(page, 'button', 'save', {type: 'button'});
  add(page, 'div', 'toast');

  const pageIds = [...html.matchAll(/\bid=["']([^"']+)["']/g)].map((match) => match[1]);
  for (const id of new Set([...expectedIds, ...pageIds])) {
    if (!document.getElementById(id)) {
      const element = add(page, id === 'main' ? 'main' : 'div', id);
      if (id === 'issuedToken') element.readOnly = true;
    }
  }
  return {document, main};
}

function jsonResponse(data, options = {}) {
  const ok = options.ok !== false;
  const code = options.code ?? (ok ? 0 : 401);
  return {
    ok,
    status: options.status || (ok ? 200 : 401),
    async json() {
      return {
        code,
        message: options.message || (ok ? '' : '请求失败'),
        data
      };
    }
  };
}

function failureResponse(message = '令牌无效') {
  return jsonResponse({error: message}, {ok: false, code: 401, message});
}

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return {promise, resolve, reject};
}

function createHarness(route) {
  const html = readPage();
  const script = inlineScript(html);
  const {document, main} = buildDocument(html);
  const calls = [];
  const intervals = [];
  const timers = new Map();
  let nextTimer = 1;

  const fetch = async (url, options = {}) => {
    const headers = {};
    for (const [key, value] of Object.entries(options.headers || {})) {
      headers[key.toLowerCase()] = value;
    }
    const call = {
      url,
      method: options.method || 'GET',
      token: String(headers.authorization || '').replace(/^Bearer\s+/i, ''),
      headers,
      body: options.body
    };
    calls.push(call);
    return route(call);
  };

  const context = vm.createContext({
    document,
    window: null,
    navigator: {clipboard: null},
    fetch,
    console,
    Date,
    Number,
    String,
    Boolean,
    Array,
    Object,
    Math,
    JSON,
    Promise,
    encodeURIComponent,
    FormData: FakeFormData,
    setInterval(callback, delay) {
      const id = nextTimer++;
      intervals.push({id, callback, delay});
      return id;
    },
    clearInterval(id) {
      const index = intervals.findIndex((timer) => timer.id === id);
      if (index >= 0) intervals.splice(index, 1);
    },
    setTimeout(callback, delay) {
      const id = nextTimer++;
      timers.set(id, {callback, delay});
      return id;
    },
    clearTimeout(id) {
      timers.delete(id);
    }
  });
  context.window = context;
  context.confirm = () => true;
  context.window.confirm = context.confirm;
  context.window.isSecureContext = false;

  vm.runInNewContext(script, context, {filename: pagePath});

  async function settle(rounds = 5) {
    for (let index = 0; index < rounds; index++) {
      await Promise.resolve();
      await new Promise((resolve) => setImmediate(resolve));
    }
  }

  async function connect(token) {
    document.getElementById('token').value = token;
    const form = document.getElementById('connectForm');
    const button = document.getElementById('connect');
    if (form) form.requestSubmit(button);
    else button.click();
    await settle();
  }

  return {
    context,
    document,
    main,
    calls,
    intervals,
    settle,
    connect
  };
}

function assertEditable(harness, id) {
  const element = harness.document.getElementById(id);
  assert.equal(harness.main.inert, false, '编辑区不应整体 inert');
  assert.equal(element.disabled, false, `#${id} 不应被禁用`);
  assert.equal(harness.document.activeElement, element, `#${id} 应保留焦点`);
}

test('保留现有控件 ID 与 API 路径', () => {
  const html = readPage();
  const ids = new Set([...html.matchAll(/\bid=["']([^"']+)["']/g)].map((match) => match[1]));
  for (const id of expectedIds) {
    assert.ok(ids.has(id), `缺少现有控件 #${id}`);
  }
  for (const apiPath of expectedApiPaths) {
    assert.ok(html.includes(`"${apiPath}`), `缺少现有 API 路径 ${apiPath}`);
  }
  for (const id of ['refreshLibraries', 'saveLibrary', 'reload', 'save', 'createToken']) {
    assert.doesNotMatch(openingTag(html, id), /\bdisabled\b/i, `#${id} 不应在首屏静态禁用`);
  }
});

test('解除整页 inert 并保留原生 required 表单语义', () => {
  const html = readPage();
  const mainTag = html.match(/<main\b[^>]*>/i);
  assert.ok(mainTag, '缺少 <main>');
  assert.doesNotMatch(mainTag[0], /\binert\b/i, '<main> 不应静态 inert');

  const formTag = openingTag(html, 'tokenCreateForm');
  assert.match(formTag, /^<form\b/i, '#tokenCreateForm 必须是 form');
  assert.doesNotMatch(formTag, /\bnovalidate\b/i, '令牌表单不应关闭原生验证');

  const nameTag = openingTag(html, 'tokenName');
  assert.match(nameTag, /\brequired\b/i, '#tokenName 必须使用 required');

  const createTag = openingTag(html, 'createToken');
  assert.match(createTag, /\btype=["']submit["']/i, '#createToken 必须是 submit 控件');

  const script = inlineScript(html);
  assert.ok(
    !script.includes('.setCustomValidity('),
    '空名称应交给 required 校验，不要手写 custom validity'
  );
});

test('空管理员令牌给出提示且不请求接口', async () => {
  const harness = createHarness(() => {
    throw new Error('空令牌不应发起请求');
  });

  await harness.connect('   ');

  const message = harness.document.getElementById('connection').textContent;
  assert.match(message, /请.*令牌|令牌.*(?:不能为空|必填)/, '应提示输入管理员令牌');
  assert.equal(harness.calls.length, 0, '空令牌不应请求 settings 或 tokens');
});

test('重连失败时保留已有连接和旧令牌', async () => {
  const harness = createHarness(async (call) => {
    if (call.url === '/api/v1/settings' && call.token === 'old-token') {
      return jsonResponse({
        settings: sampleSettings,
        runtime: {items: 1, analyzed: 1, pending: 0, feature_failed: 0, analysis_available: true},
        schedules: {},
        default_similarity: sampleSettings.similarity,
        timezone: 'Asia/Shanghai'
      });
    }
    if (call.url === '/api/v1/tokens' && call.token === 'old-token') {
      return jsonResponse({items: []});
    }
    if (call.url === '/api/v1/settings' && call.token === 'bad-token') {
      return failureResponse('令牌无效');
    }
    if (call.url === '/api/v1/scan' && call.method === 'POST') {
      return jsonResponse({queued: 0});
    }
    throw new Error(`未处理请求: ${call.method} ${call.url} (${call.token})`);
  });

  await harness.connect('old-token');
  assert.equal(harness.document.getElementById('workers').value, '3');

  harness.document.getElementById('token').value = 'bad-token';
  harness.document.getElementById('connect').click();
  await harness.settle();

  assert.equal(harness.document.getElementById('workers').value, '3', '重连失败不应清空已加载配置');
  assert.equal(harness.main.inert, false, '重连失败不应让编辑区 inert');
  assert.equal(harness.document.getElementById('workers').disabled, false);
  assert.equal(harness.document.getElementById('scanNow').disabled, false);

  harness.document.getElementById('scanNow').click();
  await harness.settle();
  const scan = harness.calls.find((call) => call.url === '/api/v1/scan' && call.method === 'POST');
  assert.ok(scan, '重连失败后仍应能用原连接启动扫描');
  assert.equal(scan.token, 'old-token', '扫描应继续使用原连接令牌');
});

test('启动扫描期间编辑区保留焦点且不禁用输入', async () => {
  const scanGate = deferred();
  const harness = createHarness(async (call) => {
    if (call.url === '/api/v1/settings' && call.method === 'GET') {
      return jsonResponse({
        settings: sampleSettings,
        runtime: {items: 1, analyzed: 1, pending: 0, feature_failed: 0, analysis_available: true},
        schedules: {},
        default_similarity: sampleSettings.similarity,
        timezone: 'Asia/Shanghai'
      });
    }
    if (call.url === '/api/v1/tokens') return jsonResponse({items: []});
    if (call.url === '/api/v1/scan') return scanGate.promise;
    throw new Error(`未处理请求: ${call.method} ${call.url}`);
  });

  await harness.connect('old-token');
  const workers = harness.document.getElementById('workers');
  workers.focus();
  harness.document.getElementById('scanNow').click();
  await harness.settle(2);

  assertEditable(harness, 'workers');
  assert.equal(workers.value, '3');

  scanGate.resolve(jsonResponse({queued: 2}));
  await harness.settle();
  assertEditable(harness, 'workers');
});

test('仅时钟刷新不覆盖表单、禁用输入或抢走焦点', async () => {
  let settingsGate = null;
  const harness = createHarness(async (call) => {
    if (call.url === '/api/v1/settings') {
      if (settingsGate) return settingsGate.promise;
      return jsonResponse({
        settings: sampleSettings,
        runtime: {items: 1, analyzed: 1, pending: 0, feature_failed: 0, analysis_available: true},
        schedules: {},
        default_similarity: sampleSettings.similarity,
        timezone: 'Asia/Shanghai'
      });
    }
    if (call.url === '/api/v1/tokens') return jsonResponse({items: []});
    throw new Error(`未处理请求: ${call.method} ${call.url}`);
  });

  await harness.connect('old-token');
  const workers = harness.document.getElementById('workers');
  workers.value = '7';
  workers.focus();

  settingsGate = deferred();
  const clock = harness.intervals.find((timer) => timer.delay === 15000);
  assert.ok(clock, '页面应保留 15 秒状态刷新');
  const clockRequest = clock.callback();
  await harness.settle(2);

  assertEditable(harness, 'workers');
  assert.equal(workers.value, '7', '时钟刷新不应重渲染表单');

  settingsGate.resolve(jsonResponse({
    settings: {...sampleSettings, analysis: {...sampleSettings.analysis, workers: 9}},
    runtime: {items: 2, analyzed: 1, pending: 1, feature_failed: 0, analysis_available: true},
    schedules: {},
    default_similarity: sampleSettings.similarity,
    timezone: 'Asia/Shanghai'
  }));
  await clockRequest;
  await harness.settle();
  assertEditable(harness, 'workers');
  assert.equal(workers.value, '7', '状态刷新完成后也不应覆盖编辑中的值');
});

test('恢复默认权重在连接前也使用内置默认值', async () => {
  const harness = createHarness(async () => {
    throw new Error('未连接时不应请求接口');
  });
  const document = harness.document;
  const expected = ['50.00', '10.00', '10.00', '15.00', '10.00', '5.00', '5.00', '5.00'];
  const values = () => weightKeys.map((key) => document.querySelector(`[data-weight="${key}"]`).value);

  assert.deepEqual(values(), expected, '首屏滑杆应与默认权重一致');
  assert.equal(document.getElementById('weightTotal').textContent, '110.00%');
  for (const key of weightKeys) {
    document.querySelector(`[data-weight="${key}"]`).value = '0';
  }
  document.getElementById('resetWeights').click();
  await harness.settle();
  assert.deepEqual(values(), expected, '恢复默认权重不能把滑杆归零');
  assert.equal(document.getElementById('weightTotal').textContent, '110.00%');
  assert.equal(harness.calls.length, 0);
});

test('未连接时操作按钮仍可点击并提示先连接', async () => {
  const harness = createHarness(async () => {
    throw new Error('未连接时不应请求接口');
  });
  const document = harness.document;
  const token = document.getElementById('token');

  document.getElementById('tokenName').value = '播放器';
  document.getElementById('tokenRole').value = 'read';
  document.getElementById('createToken').click();
  await harness.settle();
  assert.match(document.getElementById('tokenCreateStatus').textContent, /管理员令牌/);
  assert.equal(document.activeElement, token, '生成令牌提示后应聚焦连接令牌输入框');

  document.getElementById('save').click();
  await harness.settle();
  assert.equal(document.activeElement, token, '保存配置提示后应聚焦连接令牌输入框');
  assert.match(document.getElementById('toast').textContent, /连接/);

  document.getElementById('reload').click();
  await harness.settle();
  assert.equal(document.activeElement, token, '重新读取提示后应聚焦连接令牌输入框');
  assert.equal(harness.calls.length, 0);
});

test('连接前和列表加载期间都能选择令牌权限', async () => {
  const tokensGate = deferred();
  const harness = createHarness(async (call) => {
    if (call.url === '/api/v1/settings') {
      return jsonResponse({
        settings: sampleSettings,
        can_manage_tokens: true,
        default_similarity: sampleSettings.similarity
      });
    }
    if (call.url === '/api/v1/tokens' && call.method === 'GET') return tokensGate.promise;
    throw new Error(`未处理请求: ${call.method} ${call.url}`);
  });
  const document = harness.document;
  const role = document.getElementById('tokenRole');
  const name = document.getElementById('tokenName');
  const create = document.getElementById('createToken');
  const status = document.getElementById('tokenCreateStatus');

  role.focus();
  assert.ok(document.activeElement === role, '连接前应能键盘聚焦权限下拉框');
  assert.equal(name.disabled, false);
  assert.equal(create.disabled, false);
  assert.match(status.textContent, /管理员令牌/);
  name.value = '媒体库编辑';
  role.value = 'read';

  await harness.connect('admin-token');
  assert.ok(harness.calls.some(call => call.url === '/api/v1/tokens'));
  assert.equal(role.disabled, false, '加载令牌列表时应能继续选择权限');
  assert.equal(name.disabled, false);
  assert.equal(create.disabled, false);
  role.value = 'write';

  tokensGate.resolve(jsonResponse({items: []}));
  await harness.settle();
  assert.equal(create.disabled, false);
  assert.equal(name.value, '媒体库编辑');
  assert.equal(role.value, 'write');
});

test('首次成功连接后才加载令牌，且令牌 busy 不影响配置编辑', async () => {
  const settingsGate = deferred();
  const createGate = deferred();
  let tokenLoads = 0;
  const harness = createHarness(async (call) => {
    if (call.url === '/api/v1/settings') return settingsGate.promise;
    if (call.url === '/api/v1/tokens' && call.method === 'GET') {
      tokenLoads++;
      return jsonResponse({items: []});
    }
    if (call.url === '/api/v1/tokens' && call.method === 'POST') {
      assert.deepEqual(JSON.parse(call.body), {name: '媒体库编辑', role: 'write'});
      return createGate.promise;
    }
    throw new Error(`未处理请求: ${call.method} ${call.url}`);
  });

  harness.document.getElementById('token').value = 'old-token';
  harness.document.getElementById('connect').click();
  await harness.settle(2);
  assert.equal(tokenLoads, 0, '连接成功前不应加载令牌');

  settingsGate.resolve(jsonResponse({
    settings: sampleSettings,
    can_manage_tokens: true,
    runtime: {items: 1, analyzed: 1, pending: 0, feature_failed: 0, analysis_available: true},
    schedules: {},
    default_similarity: sampleSettings.similarity,
    timezone: 'Asia/Shanghai'
  }));
  await harness.settle();
  assert.ok(
    tokenLoads > 0,
    `首次成功连接后应加载令牌；已请求 ${harness.calls.map((call) => `${call.method} ${call.url}`).join(', ')}；连接提示：${harness.document.getElementById('connection').textContent}`
  );

  const workers = harness.document.getElementById('workers');
  workers.focus();
  harness.document.getElementById('tokenName').value = '媒体库编辑';
  harness.document.getElementById('tokenRole').value = 'write';
  harness.document.getElementById('createToken').click();
  await harness.settle(2);

  assert.equal(workers.disabled, false, '令牌操作不应禁用配置输入');
  assert.equal(harness.main.inert, false, '令牌操作不应让整页 inert');
  assert.equal(harness.document.activeElement, workers, '令牌操作不应抢走配置区焦点');
  assert.equal(harness.document.getElementById('tokenName').disabled, false, '生成期间仍可编辑令牌名称');
  assert.equal(harness.document.getElementById('tokenRole').disabled, false, '生成期间仍可选择权限');
  assert.equal(harness.document.getElementById('createToken').disabled, true, '令牌按钮应单独 busy');

  harness.document.getElementById('tokenName').value = '下一个令牌';
  harness.document.getElementById('tokenRole').value = 'read';
  harness.document.getElementById('tokenRole').focus();
  createGate.resolve(jsonResponse({id: 1, name: '媒体库编辑', role: 'write', token: 'issued-token'}));
  await harness.settle();
  assert.equal(workers.disabled, false);
  assert.equal(harness.main.inert, false);
  assert.equal(harness.document.getElementById('issuedToken').value, 'issued-token');
  assert.equal(harness.document.getElementById('tokenName').value, '下一个令牌');
  assert.equal(harness.document.getElementById('tokenRole').value, 'read');
  assert.ok(harness.document.activeElement === harness.document.getElementById('tokenRole'));
});

test('用读写令牌连接后仍可保存设置，但令牌管理只对管理员开放', async () => {
  const createGate = deferred();
  const harness = createHarness(async (call) => {
    if (call.url === '/api/v1/settings') {
      return jsonResponse({
        settings: sampleSettings,
        can_manage_tokens: call.token === 'admin-token',
        runtime: {analysis_available: true},
        default_similarity: sampleSettings.similarity
      });
    }
    if (call.url === '/api/v1/tokens' && call.token === 'admin-token') {
      if (call.method === 'POST') return createGate.promise;
      return jsonResponse({items: [{name: '管理员示例', role: 'admin'}]});
    }
    throw new Error(`未处理请求: ${call.method} ${call.url}`);
  });

  await harness.connect('admin-token');
  const document = harness.document;
  assert.equal(document.getElementById('createToken').disabled, false);
  document.getElementById('tokenName').value = '读写示例';
  document.getElementById('tokenRole').value = 'write';
  document.getElementById('createToken').click();
  await harness.settle();

  await harness.connect('write-token');
  assert.equal(document.getElementById('save').disabled, false);
  assert.equal(document.getElementById('tokenRole').disabled, false);
  assert.equal(document.getElementById('createToken').disabled, false);
  assert.match(document.getElementById('tokenCreateStatus').textContent, /只有管理员/);
  assert.match(document.getElementById('tokenStatus').textContent, /管理员/);
  assert.equal(document.getElementById('tokenList').children.length, 0);
  document.getElementById('createToken').click();
  await harness.settle();
  assert.match(document.getElementById('tokenCreateStatus').textContent, /只有管理员/);
  assert.equal(
    harness.calls.some(call => call.url === '/api/v1/tokens' && call.method === 'POST' && call.token === 'write-token'),
    false
  );
  createGate.resolve(jsonResponse({token: 'previous-session-secret'}));
  await harness.settle();
  assert.equal(document.getElementById('issuedToken').value, '');
  assert.equal(harness.calls.some(call => call.url === '/api/v1/tokens' && call.token === 'write-token'), false);
});

test('保存补跑视频分析配置后显示持久成功状态', async () => {
  let savedPayload = null;
  const harness = createHarness(async (call) => {
    if (call.url === '/api/v1/settings' && call.method === 'GET') {
      return jsonResponse({
        settings: sampleSettings,
        runtime: {analysis_available: true},
        default_similarity: sampleSettings.similarity
      });
    }
    if (call.url === '/api/v1/settings' && call.method === 'PUT') {
      savedPayload = JSON.parse(call.body);
      return jsonResponse({
        settings: savedPayload,
        runtime: {analysis_available: true},
        default_similarity: sampleSettings.similarity,
        schedules: {}
      });
    }
    if (call.url === '/api/v1/tokens') return jsonResponse({items: []});
    if (call.url === '/api/v1/library-settings') return jsonResponse({libraries: []});
    throw new Error(`未处理请求: ${call.method} ${call.url}`);
  });

  await harness.connect('admin-token');
  harness.document.querySelector('[data-schedule="analysis"] [data-schedule-enabled]').checked = true;
  harness.document.getElementById('save').click();
  await harness.settle();

  const request = harness.calls.find((call) => call.url === '/api/v1/settings' && call.method === 'PUT');
  assert.ok(request, '保存配置应发出 PUT 请求');
  assert.equal(request.token, 'admin-token');
  assert.equal(savedPayload.schedules.analysis.enabled, true, '补跑开关必须进入请求体');
  assert.match(harness.document.getElementById('saveNote').textContent, /配置已保存/);
});

test('保存配置失败时保留错误状态而不是显示已保存', async () => {
  const harness = createHarness(async (call) => {
    if (call.url === '/api/v1/settings' && call.method === 'GET') {
      return jsonResponse({
        settings: sampleSettings,
        runtime: {analysis_available: true},
        default_similarity: sampleSettings.similarity
      });
    }
    if (call.url === '/api/v1/settings' && call.method === 'PUT') {
      return jsonResponse({error: '数据目录不可写'}, {
        ok: false,
        code: 1900,
        status: 500,
        message: '内部错误'
      });
    }
    if (call.url === '/api/v1/tokens') return jsonResponse({items: []});
    if (call.url === '/api/v1/library-settings') return jsonResponse({libraries: []});
    throw new Error(`未处理请求: ${call.method} ${call.url}`);
  });

  await harness.connect('admin-token');
  harness.document.getElementById('save').click();
  await harness.settle();
  assert.match(harness.document.getElementById('saveNote').textContent, /保存失败.*数据目录不可写/);
});

test('刷新媒体库同时更新已收录条目统计', async () => {
  let settingsCalls = 0;
  const harness = createHarness(async (call) => {
    if (call.url === '/api/v1/settings') {
      settingsCalls++;
      return jsonResponse({
        settings: sampleSettings,
        runtime: {items: settingsCalls === 1 ? 1 : 2, analyzed: 0, pending: 0, feature_failed: 0, analysis_available: true},
        default_similarity: sampleSettings.similarity
      });
    }
    if (call.url === '/api/v1/tokens') return jsonResponse({items: []});
    if (call.url === '/api/v1/library-settings') {
      return jsonResponse({libraries: [{id: 'lib', name: 'Lib', enabled: true, roots: ['/media/lib']}]});
    }
    throw new Error(`未处理请求: ${call.method} ${call.url}`);
  });

  await harness.connect('admin-token');
  assert.equal(harness.document.getElementById('statItems').textContent, '1');
  harness.document.getElementById('refreshLibraries').click();
  await harness.settle();
  assert.equal(harness.document.getElementById('statItems').textContent, '2');
  assert.equal(
    harness.calls.filter((call) => call.url === '/api/v1/library-settings' && call.method === 'GET').length,
    2
  );
});

test('删除媒体库调用 DELETE 并移除列表项', async () => {
  const harness = createHarness(async (call) => {
    if (call.url === '/api/v1/settings') {
      return jsonResponse({
        settings: sampleSettings,
        runtime: {items: 3, analyzed: 0, pending: 0, feature_failed: 0, analysis_available: true},
        default_similarity: sampleSettings.similarity
      });
    }
    if (call.url === '/api/v1/tokens') return jsonResponse({items: []});
    if (call.url === '/api/v1/library-settings' && call.method === 'GET') {
      return jsonResponse({libraries: [{id: 'lib', name: 'Lib', enabled: true, roots: ['/media/lib']}]});
    }
    if (call.url === '/api/v1/library-settings/lib' && call.method === 'DELETE') {
      return jsonResponse({libraries: [], deleted_items: 3});
    }
    throw new Error(`未处理请求: ${call.method} ${call.url}`);
  });

  await harness.connect('admin-token');
  const item = harness.document.querySelector('[data-library-id="lib"]');
  assert.ok(item, '媒体库列表应包含待删除项');
  const remove = item.querySelectorAll('button').find((button) => button.textContent === '删除');
  assert.ok(remove, '媒体库列表应包含删除按钮');
  remove.click();
  await harness.settle();

  const request = harness.calls.find((call) => call.url === '/api/v1/library-settings/lib' && call.method === 'DELETE');
  assert.ok(request, '删除媒体库应发出 DELETE 请求');
  assert.equal(request.token, 'admin-token');
  assert.equal(harness.document.querySelectorAll('[data-library-id="lib"]').length, 0);
  assert.match(harness.document.getElementById('librarySettingsStatus').textContent, /已删除/);
});

test('接口文档按原生与 Jellyfin 分组展示、可搜索并复制 curl', async () => {
  const docs = {
    jellyfin_version: '10.11.0',
    routes: [
      {
        method: 'GET',
        path: '/api/v1/items',
        group: '原生',
        summary: '条目查询',
        auth: 'read',
        params: 'library、limit',
        response: '{code,data,message}',
        status: '已实现'
      },
      {
        method: 'DELETE',
        path: '/Items/{id}',
        group: 'Jellyfin',
        summary: '删除条目与媒体文件',
        auth: 'write',
        request: '完整 Item DTO',
        response: '204',
        status: '已实现'
      }
    ]
  };
  const harness = createHarness(async (call) => {
    if (call.url === '/api/v1/settings' && call.method === 'GET') {
      return jsonResponse({
        settings: sampleSettings,
        runtime: {
          items: 12, analyzed: 7, pending: 1, feature_failed: 0,
          analysis_available: true,
          behavior: {
            favorites: 3, played: 4, resume: 2, play_count: 18, active_sessions: 1
          }
        },
        schedules: {},
        default_similarity: sampleSettings.similarity,
        timezone: 'Asia/Shanghai'
      });
    }
    if (call.url === '/api/v1/tokens') return jsonResponse({items: []});
    if (call.url === '/api/v1/library-settings') return jsonResponse({libraries: []});
    if (call.url === '/api/v1/api-docs') return jsonResponse(docs);
    throw new Error(`未处理请求: ${call.method} ${call.url}`);
  });
  let copied = '';
  harness.context.navigator.clipboard = {
    async writeText(value) { copied = value; }
  };

  await harness.connect('write-token');

  assert.equal(harness.document.getElementById('statFavorites').textContent, '3');
  assert.equal(harness.document.getElementById('statPlayed').textContent, '4');
  assert.equal(harness.document.getElementById('statResume').textContent, '2');
  assert.equal(harness.document.getElementById('statPlays').textContent, '18');
  assert.equal(harness.document.getElementById('statSessions').textContent, '1');
  const groups = harness.document.getElementById('apiDocGroups');
  assert.match(groups.textContent, /vfast 原生 API/);
  assert.match(groups.textContent, /Jellyfin 兼容 API/);
  assert.match(harness.document.getElementById('apiDocStatus').textContent, /2 \/ 2/);

  const search = harness.document.getElementById('apiDocSearch');
  search.value = 'jellyfin';
  search.dispatchEvent(new FakeEvent('input', {target: search}));
  assert.match(groups.textContent, /DELETE/);
  assert.doesNotMatch(groups.textContent, /条目查询/);
  assert.match(harness.document.getElementById('apiDocStatus').textContent, /1 \/ 2/);

  const copy = groups.querySelectorAll('button')[0];
  assert.ok(copy, '文档行必须提供复制按钮');
  groups.dispatchEvent(new FakeEvent('click', {target: copy, currentTarget: groups}));
  await harness.settle();
  assert.match(copied, /curl -X DELETE/);
  assert.match(copied, /\/Items\/\{id\}/);
  assert.match(copied, /Bearer write-token/);
});

test('接口文档加载失败显示错误且不破坏其他设置', async () => {
  const harness = createHarness(async (call) => {
    if (call.url === '/api/v1/settings' && call.method === 'GET') {
      return jsonResponse({
        settings: sampleSettings,
        runtime: {items: 1, analyzed: 1, pending: 0, feature_failed: 0, analysis_available: true},
        schedules: {},
        default_similarity: sampleSettings.similarity,
        timezone: 'Asia/Shanghai'
      });
    }
    if (call.url === '/api/v1/tokens') return jsonResponse({items: []});
    if (call.url === '/api/v1/library-settings') return jsonResponse({libraries: []});
    if (call.url === '/api/v1/api-docs') return failureResponse('文档不可用');
    throw new Error(`未处理请求: ${call.method} ${call.url}`);
  });

  await harness.connect('write-token');

  assert.match(harness.document.getElementById('apiDocStatus').textContent, /文档不可用/);
  assert.equal(harness.document.getElementById('workers').value, '3', '文档失败不应清空设置');
});
