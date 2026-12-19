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
  'apiTestBody',
  'apiTestConfirm',
  'apiTestHistory',
  'apiTestPanel',
  'apiTestParams',
  'apiTestPreview',
  'apiTestResult',
  'apiTestRun',
  'backfillNow',
  'backfillOnStart',
  'connect',
  'connection',
  'copyToken',
  'createToken',
  'dismissToken',
  'frames',
  'forgetConnection',
  'height',
  'movieLibrary',
  'movieUser',
  'movieFavoriteFilter',
  'movieRows',
  'movieSearch',
  'movieSort',
  'movieStatus',
  'movieSummary',
  'movieWatched',
  'moviePrev',
  'movieNext',
  'moviePageInfo',
  'movieEditor',
  'movieEditorForm',
  'movieEditId',
  'movieEditorName',
  'movieEditUser',
  'moviePositionMinutes',
  'moviePlayCount',
  'movieLastPlayed',
  'moviePlayed',
  'movieEditFavorite',
  'movieEditStatus',
  'saveMovie',
  'closeMovieEditor',
  'cancelMovieEditor',
  'historyKey',
  'historyFields',
  'historySyncForm',
  'historySyncStatus',
  'historyURL',
  'issuedToken',
  'libraryEditorForm',
  'libraryId',
  'libraryList',
  'libraryName',
  'libraryRoots',
  'librarySettingsStatus',
  'workspaceRootEditorStatus',
  'workspaceRootForm',
  'workspaceRootId',
  'workspaceRootList',
  'workspaceRootName',
  'workspaceRootPath',
  'workspaceRootStatus',
  'saveWorkspaceRoot',
  'refreshTokens',
  'scanAllLibraries',
  'refreshMovies',
  'refreshSchedules',
  'reloadDocs',
  'reload',
  'resetWeights',
  'saveLibrary',
  'save',
  'saveNote',
  'scanNow',
  'runAnalysisSchedule',
  'runScanSchedule',
  'scheduleHistory',
  'scheduleStatus',
  'statAnalyzed',
  'statSeries',
  'statEpisodes',
  'statHours',
  'statAvgRating',
  'statWithOverview',
  'statWithImages',
  'statFavorites',
  'statFailed',
  'statItems',
  'statMovies',
  'statPending',
  'statPlayed',
  'statPlays',
  'statResume',
  'statSessions',
  'statActors',
  'statTags',
  'statStudios',
  'statRecent7',
  'statRecent30',
  'statAvgPlays',
  'overviewLibraries',
  'overviewYears',
  'overviewGenres',
  'overviewTags',
  'overviewStudios',
  'overviewActors',
  'overviewFavoriteActors',
  'overviewFavoriteMovies',
  'overviewDecades',
  'overviewRatings',
  'overviewRuntimes',
  'pageTitle',
  'pageLede',
  'pbAllowAV1',
  'pbCapabilitiesDetail',
  'pbCapabilitiesSummary',
  'pbDevice',
  'pbHWAccel',
  'pbIdleTimeout',
  'pbMax1080p',
  'pbMax4K',
  'pbMax720p',
  'pbMaxRemux',
  'pbSegmentSeconds',
  'pbSessionRows',
  'pbSessionsStatus',
  'refreshPlayback',
  'syncHistory',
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
  '/api/v1/fs/roots',
  '/api/v1/fs/workspace-roots/',
  '/api/v1/library-settings',
  '/api/v1/movies',
  '/api/v1/movies/',
  '/api/v1/overview',
  '/api/v1/playback/cache',
  '/api/v1/playback/status',
  '/api/v1/playback/transcodes/',
  '/api/v1/users',
  '/api/v1/schedules',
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

  remove() {
    if (!this.parentNode) return;
    const index = this.parentNode.children.indexOf(this);
    if (index >= 0) this.parentNode.children.splice(index, 1);
    this.parentNode = null;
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
    if (name.startsWith('data-')) {
      const key = name.slice(5).replace(/-([a-z])/g, (_, letter) => letter.toUpperCase());
      if (Object.hasOwn(element.dataset, key)) {
        return expected === undefined || String(element.dataset[key]) === expected;
      }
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
  add(page, 'h1', 'pageTitle');
  add(page, 'p', 'pageLede');
  const main = add(page, 'main', '');
  const apiDocs = add(main, 'section', 'api-docs');
  add(apiDocs, 'div', 'apiDocGroups');
  const apiTestPanel = add(apiDocs, 'section', 'apiTestPanel');
  apiTestPanel.classList.add('hidden');
  const apiTestForm = add(apiTestPanel, 'form', 'apiTestForm');
  add(apiTestForm, 'div', 'apiTestParams');
  add(apiTestForm, 'textarea', 'apiTestBody');
  add(apiTestForm, 'input', 'apiTestFile', {type: 'file'});
  add(apiTestForm, 'input', 'apiTestConfirm', {type: 'checkbox'});
  add(apiTestForm, 'button', 'apiTestRun', {type: 'submit'});
  add(apiTestPanel, 'p', 'apiTestResult');
  add(apiTestPanel, 'pre', 'apiTestPreview');
  add(apiDocs, 'ol', 'apiTestHistory');
  const rail = add(page, 'aside', '');
  const connectionCard = add(page, 'section', 'connectionCard', {dataset: {pagePanel: 'overview'}});
  connectionCard.setAttribute('data-page-panel', 'overview');
  connectionCard.setAttribute('hidden', '');
  const connectionRequired = add(page, 'p', 'connectionRequired');
  connectionRequired.setAttribute('hidden', '');
  add(connectionRequired, 'a', 'connectFromOverview');
  const connectForm = add(connectionCard, 'form', 'connectForm');
  add(connectForm, 'input', 'token', {type: 'password', name: 'token'});
  add(connectForm, 'button', 'connect', {type: 'submit'});
  add(rail, 'p', 'connection', {textContent: '输入管理员令牌后加载配置。'});
  add(rail, 'p', 'connectionInline', {textContent: '尚未连接'});

  const stats = add(page, 'section', '');
  for (const id of [
    'statItems', 'statMovies', 'statAnalyzed', 'statPending', 'statFailed',
    'statSeries', 'statEpisodes', 'statHours', 'statAvgRating', 'statWithOverview', 'statWithImages',
    'statFavorites', 'statPlayed', 'statResume', 'statPlays', 'statSessions',
    'statActors', 'statTags', 'statStudios', 'statRecent7', 'statRecent30', 'statAvgPlays'
  ]) {
    add(stats, 'strong', id, {textContent: '—'});
  }
  for (const id of ['overviewLibraries', 'overviewYears', 'overviewGenres', 'overviewTags',
    'overviewStudios', 'overviewActors', 'overviewFavoriteActors', 'overviewFavoriteMovies',
    'overviewDecades', 'overviewRatings', 'overviewRuntimes']) {
    add(stats, 'div', id);
  }
  add(stats, 'p', 'playbackMetricsEmpty', {textContent: '连接后查看播放协商数据。'});
  const playbackMetrics = add(stats, 'div', 'playbackMetricsCards');
  playbackMetrics.hidden = true;
  for (const mode of ['Direct', 'Remux', 'Transcode']) {
    for (const field of ['Count', 'Share', 'Latency']) add(playbackMetrics, 'span', `pb${mode}${field}`);
  }

  const libraries = add(main, 'section', 'libraries');
  const history = add(main, 'section', 'jellyfin-history');
  const historyForm = add(history, 'form', 'historySyncForm');
  add(historyForm, 'input', 'historyURL', {type: 'url'});
  add(historyForm, 'input', 'historyKey', {type: 'password'});
  const historyFields = add(historyForm, 'fieldset', 'historyFields');
  for (const [, value, checked] of html.matchAll(/<input type="checkbox" name="history-field" value="([^"]+)"( checked)?>/g)) {
    add(historyFields, 'input', '', {type: 'checkbox', value, checked: Boolean(checked)});
  }
  add(historyForm, 'button', 'syncHistory', {type: 'submit'});
  add(historyForm, 'p', 'historySyncStatus');
  const libraryListPanel = add(libraries, 'section', '');
  add(libraryListPanel, 'p', 'librarySettingsStatus');
  add(libraryListPanel, 'button', 'scanAllLibraries', {type: 'button'});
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
  add(libraryForm, 'button', 'resetLibrary', {type: 'button'});

  const workspaceListPanel = add(libraries, 'section', '');
  add(workspaceListPanel, 'p', 'workspaceRootStatus');
  add(workspaceListPanel, 'div', 'workspaceRootList');
  const workspaceEditor = add(libraries, 'section', '');
  add(workspaceEditor, 'h3', 'workspaceRootEditorTitle');
  add(workspaceEditor, 'p', 'workspaceRootEditorMeta');
  add(workspaceEditor, 'button', 'newWorkspaceRoot', {type: 'button'});
  const workspaceForm = add(workspaceEditor, 'form', 'workspaceRootForm');
  add(workspaceForm, 'input', 'workspaceRootId', {type: 'text'});
  add(workspaceForm, 'input', 'workspaceRootName', {type: 'text'});
  add(workspaceForm, 'input', 'workspaceRootPath', {type: 'text'});
  add(workspaceForm, 'p', 'workspaceRootEditorStatus');
  add(workspaceForm, 'button', 'saveWorkspaceRoot', {type: 'submit'});
  add(workspaceForm, 'button', 'resetWorkspaceRoot', {type: 'button'});

  const movies = add(main, 'section', 'movies');
  add(movies, 'input', 'movieSearch', {type: 'search'});
  add(movies, 'select', 'movieUser');
  add(movies, 'select', 'movieLibrary');
  add(movies, 'select', 'movieWatched');
  add(movies, 'select', 'movieFavoriteFilter');
  add(movies, 'select', 'movieSort');
  add(movies, 'button', 'refreshMovies', {type: 'button'});
  add(movies, 'div', 'movieSummary');
  add(movies, 'tbody', 'movieRows');
  add(movies, 'p', 'movieStatus');
  add(movies, 'button', 'moviePrev', {type: 'button'});
  add(movies, 'button', 'movieNext', {type: 'button'});
  add(movies, 'span', 'moviePageInfo');
  const editor = add(movies, 'dialog', 'movieEditor');
  const editorForm = add(editor, 'form', 'movieEditorForm');
  add(editorForm, 'input', 'movieEditId', {type: 'hidden'});
  add(editorForm, 'p', 'movieEditorName');
  add(editorForm, 'input', 'movieEditUser', {type: 'text'});
  add(editorForm, 'input', 'moviePositionMinutes', {type: 'number'});
  add(editorForm, 'input', 'moviePlayCount', {type: 'number'});
  add(editorForm, 'input', 'movieLastPlayed', {type: 'datetime-local'});
  add(editorForm, 'input', 'moviePlayed', {type: 'checkbox'});
  add(editorForm, 'input', 'movieEditFavorite', {type: 'checkbox'});
  add(editorForm, 'p', 'movieEditStatus');
  add(editorForm, 'button', 'saveMovie', {type: 'submit'});
  add(editorForm, 'button', 'closeMovieEditor', {type: 'button'});
  add(editorForm, 'button', 'cancelMovieEditor', {type: 'button'});

  const playback = add(main, 'section', 'playback');
  add(playback, 'button', 'refreshPlayback', {type: 'button'});
  add(playback, 'button', 'clearPlaybackCache', {type: 'button'});
  add(playback, 'p', 'pbCacheStatus', {textContent: '连接后加载缓存占用。'});
  const cacheSizes = add(playback, 'div', 'pbCacheSizes');
  add(cacheSizes, 'span', 'pbTranscodeBytes', {textContent: '—'});
  add(cacheSizes, 'span', 'pbThumbnailBytes', {textContent: '—'});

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
    const range = add(weights, 'input', weightIds[key], {
      type: 'range',
      data: {'data-weight': key}
    });
    range.dataset.weight = key;
    const output = add(weights, 'output', '', {data: {'data-output': key}});
    output.setAttribute('data-output', key);
    const numberInput = add(weights, 'input', '', {
      type: 'number',
      data: {'data-weight-input': key}
    });
    numberInput.setAttribute('data-weight-input', key);
    numberInput.dataset.weightInput = key;
  }
  add(strategy, 'strong', 'weightTotal', {textContent: '—'});
  add(strategy, 'button', 'resetWeights', {type: 'button'});

  const schedule = add(main, 'section', 'schedule');
  add(schedule, 'span', 'timezone');
  add(schedule, 'button', 'runScanSchedule', {type: 'button'});
  add(schedule, 'button', 'runAnalysisSchedule', {type: 'button'});
  add(schedule, 'p', 'scheduleStatus');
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
  add(schedule, 'div', 'scheduleHistory');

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

function createHarness(route, page = 'overview', storedToken = '', sessionToken = '', storedValues = []) {
  const html = readPage();
  const script = inlineScript(html);
  const {document, main} = buildDocument(html);
  const calls = [];
  const intervals = [];
  const timers = new Map();
  let nextTimer = 1;

  const fetch = async (url, options = {}) => {
    const headers = {};
    const entries = options.headers instanceof Headers ? options.headers.entries() : Object.entries(options.headers || {});
    for (const [key, value] of entries) {
      headers[key.toLowerCase()] = value;
    }
    const call = {
      url,
      method: options.method || 'GET',
      token: String(headers.authorization || '').replace(/^Bearer\s+/i, ''),
      headers,
      body: options.body,
      signal: options.signal
    };
    calls.push(call);
    return route(call);
  };

  const context = vm.createContext({
    document,
    window: null,
    location: {pathname: `/admin/${page}`, hash: '', origin: 'http://127.0.0.1:8090'},
    localStorage: {
      values: new Map([...storedValues, ...(storedToken ? [['vfast.admin.token', storedToken]] : [])]),
      getItem(key) { return this.values.has(key) ? this.values.get(key) : null; },
      setItem(key, value) { this.values.set(key, String(value)); },
      removeItem(key) { this.values.delete(key); }
    },
    sessionStorage: {
      values: new Map(sessionToken ? [['vfast.session.token', sessionToken]] : []),
      getItem(key) { return this.values.get(key) ?? null; },
      setItem(key, value) { this.values.set(key, String(value)); },
      removeItem(key) { this.values.delete(key); }
    },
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
    URL,
    Headers,
    AbortController,
    TextDecoder,
    performance,
    encodeURIComponent,
    URLSearchParams,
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
    timers,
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
  for (const id of ['scanAllLibraries', 'saveLibrary', 'reload', 'save', 'createToken']) {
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
  }, 'tokens');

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
  }, 'tokens');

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

test('推荐策略支持直接输入比例并与滑杆、合计联动', async () => {
  const harness = createHarness(async () => {
    throw new Error('未连接时不应请求接口');
  });
  const document = harness.document;
  const visualRange = document.querySelector('[data-weight="visual"]');
  const visualNumber = document.querySelector('[data-weight-input="visual"]');
  const visualOutput = document.querySelector('[data-output="visual"]');

  assert.equal(visualNumber.value, '50.00', '初始数字输入框应同步默认权重');

  // 直接输入小数比例
  visualNumber.value = '32.5';
  visualNumber.dispatchEvent({type: 'input'});
  assert.equal(visualRange.value, '32.50');
  assert.equal(visualOutput.textContent, '32.50%');
  assert.equal(document.getElementById('weightTotal').textContent, '92.50%');

  // 失焦后格式化为两位小数
  visualNumber.dispatchEvent({type: 'blur'});
  assert.equal(visualNumber.value, '32.50');

  // 越界输入自动夹逼到 [0, 100]
  visualNumber.value = '150';
  visualNumber.dispatchEvent({type: 'input'});
  assert.equal(visualRange.value, '100.00');
  assert.equal(visualNumber.value, '100.00');
  assert.equal(document.getElementById('weightTotal').textContent, '160.00%');

  // 负数夹逼到 0
  visualNumber.value = '-8';
  visualNumber.dispatchEvent({type: 'input'});
  assert.equal(visualRange.value, '0.00');
  assert.equal(visualNumber.value, '0.00');
  assert.equal(document.getElementById('weightTotal').textContent, '60.00%');

  // 拖动滑杆反向同步数字输入框
  visualRange.value = '22.25';
  visualRange.dispatchEvent({type: 'input'});
  assert.equal(visualNumber.value, '22.25');
  assert.equal(document.getElementById('weightTotal').textContent, '82.25%');

  // 清空后失焦归零
  visualNumber.value = '';
  visualNumber.dispatchEvent({type: 'input'});
  assert.equal(visualRange.value, '22.25', '输入过程中的空值不应立即覆盖滑杆');
  visualNumber.dispatchEvent({type: 'blur'});
  assert.equal(visualRange.value, '0.00');
  assert.equal(visualNumber.value, '0.00');

  // 恢复默认权重同步数字输入框
  document.getElementById('resetWeights').click();
  await harness.settle();
  assert.equal(visualNumber.value, '50.00');
  assert.equal(document.getElementById('weightTotal').textContent, '110.00%');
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
  }, 'tokens');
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
  }, 'tokens');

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

test('管理员可以同步 Jellyfin 历史，完成后更新行为统计', async () => {
  const pending = deferred();
  let synced = false;
  let submissions = 0;
  const harness = createHarness(async (call) => {
    if (call.url === '/api/v1/settings') {
      return jsonResponse({
        settings: sampleSettings,
        runtime: {behavior: {favorites: synced ? 1 : 0}},
        can_manage_tokens: call.token === 'admin-token',
      });
    }
    if (call.url === '/api/v1/tokens') return jsonResponse({items: []});
    if (call.url === '/api/v1/library-settings') return jsonResponse({libraries: []});
    if (call.url === '/api/v1/api-docs') return jsonResponse({routes: []});
    if (call.url === '/api/v1/jellyfin/history-sync') {
      if (++submissions === 1) return failureResponse('Jellyfin API Key 无效');
      return pending.promise;
    }
    throw new Error(`未处理请求 ${call.url}`);
  });
  const input = (id) => harness.document.getElementById(id);
  const button = input('syncHistory');
  const status = input('historySyncStatus');
  const fieldset = input('historyFields');
  const options = fieldset.querySelectorAll('input');
  assert.deepEqual(options.filter((option) => option.checked).map((option) => option.value),
    ['user_profiles', 'played', 'playback_progress', 'play_count', 'last_played', 'favorites', 'people_profiles']);
  assert.equal(button.disabled, true);
  await harness.connect('write-token');
  assert.equal(button.disabled, true);
  assert.match(status.textContent, /管理员令牌/);
  await harness.connect('admin-token');
  assert.equal(button.disabled, false);
  input('historyURL').value = 'http://nas:8096/jellyfin';
  input('historyKey').value = 'source-key';
  options.forEach((option) => { option.checked = false; });
  input('historySyncForm').requestSubmit(button);
  await harness.settle();
  assert.match(status.textContent, /至少选择一项/);
  assert.equal(harness.document.activeElement, options[0]);
  assert.equal(submissions, 0);
  assert.equal(input('historyKey').value, 'source-key');
  options[2].checked = options[5].checked = true;
  input('historySyncForm').requestSubmit(button);
  await harness.settle();
  assert.match(status.textContent, /API Key 无效/);
  assert.equal(button.disabled, false);
  assert.equal(fieldset.disabled, false);
  assert.deepEqual(options.filter((option) => option.checked).map((option) => option.value),
    ['playback_progress', 'favorites']);
  input('historyKey').value = 'source-key';
  input('historySyncForm').requestSubmit(button);
  await harness.settle();
  assert.equal(button.disabled, true);
  assert.equal(fieldset.disabled, true);
  assert.equal(input('historyKey').value, '');
  assert.match(status.textContent, /正在读取/);
  const submit = harness.calls.find((call) => call.url === '/api/v1/jellyfin/history-sync');
  assert.equal(submit.method, 'POST');
  assert.equal(submit.token, 'admin-token');
  assert.deepEqual(JSON.parse(submit.body), {url: 'http://nas:8096/jellyfin', api_key: 'source-key',
    fields: ['playback_progress', 'favorites']});
  synced = true;
  pending.resolve(jsonResponse({users: 1, written: 1, unchanged: 0, preserved: 0, unmatched: 2, ambiguous: 0}));
  await harness.settle();
  assert.match(status.textContent, /用户 1.*写入 1.*未匹配 2/);
  assert.equal(input('statFavorites').textContent, '1');
  assert.equal(button.disabled, false);
  assert.equal(fieldset.disabled, false);
});

test('定时任务最近执行与说明、记录保持可见间距', async () => {
  const harness = createHarness(async (call) => {
    if (call.url === '/api/v1/settings') {
      return jsonResponse({
        settings: sampleSettings,
        runtime: {items: 1, analyzed: 1, pending: 0, analysis_available: true},
        schedules: {},
        default_similarity: sampleSettings.similarity,
        timezone: 'Asia/Shanghai'
      });
    }
    if (call.url === '/api/v1/tokens') return jsonResponse({items: []});
    if (call.url === '/api/v1/schedules') {
      return jsonResponse({items: [{
        name: 'scan', config: {}, status: {},
        history: [{task: 'scan', trigger: 'manual', status: 'succeeded', started_at: 1770000000}]
      }]});
    }
    throw new Error(`未处理请求 ${call.url}`);
  }, 'schedules');
  await harness.connect('read-token');
  await harness.settle();
  const css = readPage().match(/\.task-history\s*\{[^}]*\}/)?.[0] || '';
  assert.match(css, /padding:\s*18px 20px/);
  assert.match(readPage(), /#scheduleHistory:not\(:empty\)\s*\{[^}]*margin-top:\s*14px/);
  assert.match(readPage(), /\.task-run\s*\{[^}]*padding:\s*11px 0/);
  assert.match(harness.document.getElementById('scheduleHistory').textContent, /扫描媒体库 · 成功/);
});

test('概览分别显示条目总数和影片数，状态刷新后同步更新', async () => {
  let settingsCalls = 0;
  const counts = [
    {items: 4, playable_items: 3, titles: 2, types: {Movie: 2, Series: 1, Episode: 1}},
    {items: 5, playable_items: 4, titles: 3, types: {Movie: 3, Series: 1, Episode: 1}},
    {items: 2, playable_items: 1, titles: 0, types: {Series: 1, Episode: 1}},
  ];
  const harness = createHarness(async (call) => {
    if (call.url === '/api/v1/settings') {
      return jsonResponse({
        settings: sampleSettings,
        runtime: {...counts[settingsCalls++], analysis_available: true},
        default_similarity: sampleSettings.similarity
      });
    }
    if (call.url === '/api/v1/tokens') return jsonResponse({items: []});
    if (call.url === '/api/v1/library-settings') {
      return jsonResponse({libraries: [{id: 'lib', name: 'Lib', enabled: true, roots: ['/media/lib']}]});
    }
    throw new Error(`未处理请求: ${call.method} ${call.url}`);
  });

  const items = harness.document.getElementById('statItems');
  const movies = harness.document.getElementById('statMovies');
  assert.equal(movies.textContent, '—');
  await harness.connect('admin-token');
  assert.equal(items.textContent, '3');
  assert.equal(movies.textContent, '2');
  await harness.context.refreshRuntimeStatus('admin-token');
  assert.equal(items.textContent, '4');
  assert.equal(movies.textContent, '3');
  await harness.context.refreshRuntimeStatus('admin-token');
  assert.equal(items.textContent, '1');
  assert.equal(movies.textContent, '0');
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
  }, 'libraries');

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

test('媒体库扫描位于卡片操作区，支持单库和全量扫描', async () => {
  const harness = createHarness(async (call) => {
    if (call.url === '/api/v1/settings') {
      return jsonResponse({
        settings: sampleSettings,
        runtime: {items: 3, analyzed: 0, pending: 0, analysis_available: true},
        default_similarity: sampleSettings.similarity
      });
    }
    if (call.url === '/api/v1/tokens') return jsonResponse({items: []});
    if (call.url === '/api/v1/library-settings') {
      return jsonResponse({libraries: [
        {id: 'lib', name: 'Lib', enabled: true, roots: ['/media/lib']},
        {id: 'paused', name: 'Paused', enabled: false, roots: ['/media/paused']}
      ], scan_progress: {}});
    }
    if (call.url === '/api/v1/scan' && call.method === 'POST') {
      return jsonResponse({id: 'task-1', status: 'running'});
    }
    throw new Error(`未处理请求: ${call.method} ${call.url}`);
  }, 'libraries');

  await harness.connect('admin-token');
  const cards = harness.document.querySelectorAll('[data-library-id]');
  const lib = cards.find((card) => card.getAttribute('data-library-id') === 'lib');
  const paused = cards.find((card) => card.getAttribute('data-library-id') === 'paused');
  const libScan = lib.querySelectorAll('button').find((button) => button.getAttribute('data-library-scan') === 'lib');
  const pausedScan = paused.querySelectorAll('button').find((button) => button.getAttribute('data-library-scan') === 'paused');
  assert.ok(libScan, '每个启用的媒体库应提供扫描按钮');
  assert.equal(pausedScan.disabled, true, '停用的媒体库不能扫描');
  assert.equal(harness.document.getElementById('libraryEditorForm').querySelector('[data-library-scan]'), null,
    '扫描入口不应放在编辑表单里');

  libScan.click();
  await harness.settle();
  let request = harness.calls.filter((call) => call.url === '/api/v1/scan' && call.method === 'POST').at(-1);
  assert.equal(request.token, 'admin-token');
  assert.deepEqual(JSON.parse(request.body), {library_id: 'lib'});
  assert.equal(harness.document.getElementById('scanAllLibraries').getAttribute('aria-busy'), null);

  harness.document.getElementById('scanAllLibraries').click();
  await harness.settle();
  request = harness.calls.filter((call) => call.url === '/api/v1/scan' && call.method === 'POST').at(-1);
  assert.deepEqual(JSON.parse(request.body), {});
  assert.equal(harness.calls.filter((call) => call.url === '/api/v1/scan' && call.method === 'POST').length, 2);
});

test('扫描进度显示在对应媒体库卡片底部', async () => {
  let finished = false;
  const harness = createHarness(async (call) => {
    if (call.url === '/api/v1/settings') {
      return jsonResponse({settings: sampleSettings, runtime: {analysis_available: true}});
    }
    if (call.url === '/api/v1/tokens') return jsonResponse({items: []});
    if (call.url === '/api/v1/library-settings') {
      return jsonResponse({
        libraries: [
          {id: 'lib', name: 'Lib', enabled: true, roots: ['/media/lib']},
          {id: 'empty', name: 'Empty', enabled: true, roots: ['/media/empty']}
        ],
        scan_progress: finished ? {
          lib: {task_id: 'task-1', status: 'succeeded', phase: 'done', processed: 40, total: 40, percent: 100},
          empty: {task_id: 'task-1', status: 'succeeded', phase: 'done', processed: 0, total: 0, percent: 100}
        } : {
          lib: {task_id: 'task-1', status: 'running', phase: 'ingest', processed: 12, total: 40, percent: 41},
          empty: {task_id: 'task-1', status: 'running', phase: 'discover', processed: 0, total: 0, percent: 7}
        }
      });
    }
    throw new Error(`未处理请求: ${call.method} ${call.url}`);
  }, 'libraries');

  await harness.connect('admin-token');
  const lib = harness.document.querySelector('[data-library-id="lib"]');
  const progress = lib.querySelector('.library-progress');
  const track = progress.querySelector('.library-progress-track');
  assert.doesNotMatch(progress.className, /\bhidden\b/, '正在扫描的库应显示进度条');
  assert.match(progress.textContent, /正在扫描/);
  assert.match(progress.textContent, /12 \/ 40 · 41%/);
  assert.equal(track.getAttribute('aria-valuenow'), '41');
  assert.equal(progress.parentNode, lib, '进度条应位于媒体库卡片内');

  const empty = harness.document.querySelector('[data-library-id="empty"]');
  const emptyProgress = empty.querySelector('.library-progress');
  assert.match(emptyProgress.textContent, /正在查找媒体文件/);
  assert.match(emptyProgress.textContent, /7%/);
  assert.equal(emptyProgress.querySelector('.library-progress-track').getAttribute('aria-valuenow'), '7');
  assert.doesNotMatch(emptyProgress.className, /indeterminate/);
  assert.equal(harness.document.getElementById('scanAllLibraries').disabled, true,
    '已有扫描运行时不能重复启动全量扫描');

  finished = true;
  harness.intervals.find((timer) => timer.delay === 1000).callback();
  await harness.settle();
  assert.match(progress.textContent, /扫描完成.*40 \/ 40 · 100%/);
  assert.equal(track.getAttribute('aria-valuenow'), '100');
  assert.match(emptyProgress.textContent, /扫描完成.*100%/);
  assert.doesNotMatch(emptyProgress.className, /\bhidden\b/);
  assert.equal(harness.document.getElementById('scanAllLibraries').disabled, false);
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
        request_headers: [{name: 'Authorization', required: true, example: 'Bearer <令牌>', description: '读取权限'}],
        parameters: [{name: 'cursor', in: 'query', type: 'string', required: false, description: '下一页游标'}],
        responses: [{status: 200, content_type: 'application/json', description: '条目分页',
          example: '{"code":0,"data":{"items":[],"next_cursor":"example"},"message":"ok"}'}],
        status: '已实现'
      },
      {
        method: 'POST',
        path: '/Users/AuthenticateByName',
        group: 'Jellyfin',
        summary: '用户登录',
        auth: 'read',
        request_content_type: 'application/json',
        request_example: '{"Username":"demo","Pw":"example"}',
        request_headers: [{name: 'Content-Type', required: true, example: 'application/json', description: 'JSON 请求体'}],
        parameters: [{name: 'Username', in: 'body', type: 'string', required: true, description: '登录名'}],
        responses: [
          {status: 200, content_type: 'application/json', description: '用户与访问令牌',
            example: '{"User":{"Id":"example"},"AccessToken":"user-example"}'},
          {status: 401, description: '用户名或密码错误'}
        ],
        status: '已实现'
      },
      {
        method: 'POST',
        path: '/ScheduledTasks/Running/{id}',
        group: 'Jellyfin',
        summary: '运行媒体库扫描',
        auth: 'write',
        parameters: [{name: 'id', in: 'path', type: 'string', required: true, description: '任务 ID'}],
        responses: [{status: 204, description: '启动成功'}],
        status: '已实现'
      },
      {
        method: 'POST',
        path: '/api/v1/items/{id}/images/{type}',
        group: '原生',
        summary: '上传条目图片',
        auth: 'write Bearer',
        request_content_type: 'image/jpeg',
        request_example_file: 'poster.jpg',
        responses: [{status: 200, description: '保存成功'}],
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
  }, 'api-docs');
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
  assert.match(harness.document.getElementById('apiDocStatus').textContent, /4 \/ 4/);
  for (const text of [/请求类型/, /请求头/, /请求参数/, /返回结果/, /下一页游标/, /用户名或密码错误/, /"AccessToken": "user-example"/, /204 无响应体/]) {
    assert.match(groups.textContent, text);
  }

  const search = harness.document.getElementById('apiDocSearch');
  search.value = '登录名';
  search.dispatchEvent(new FakeEvent('input', {target: search}));
  assert.match(groups.textContent, /AuthenticateByName/);
  assert.doesNotMatch(groups.textContent, /条目查询/);
  assert.match(harness.document.getElementById('apiDocStatus').textContent, /1 \/ 4/);

  const copy = groups.querySelector('[data-copy-method]');
  assert.ok(copy, '文档行必须提供复制按钮');
  groups.dispatchEvent(new FakeEvent('click', {target: copy, currentTarget: groups}));
  await harness.settle();
  assert.match(copied, /curl -X POST.*\/Users\/AuthenticateByName/);
  assert.match(copied, /Bearer write-token/);
  assert.match(copied, /Content-Type: application\/json/);
  assert.match(copied, /--data-raw '\{"Username":"demo","Pw":"example"\}'/);

  search.value = 'Running';
  search.dispatchEvent(new FakeEvent('input', {target: search}));
  await harness.context.copyDocCommand(groups.querySelector('[data-copy-method]'));
  assert.match(copied, /\/ScheduledTasks\/Running\/\{id\}/);
  assert.doesNotMatch(copied, /Content-Type|--data/);

  search.value = '上传条目图片';
  search.dispatchEvent(new FakeEvent('input', {target: search}));
  assert.match(groups.textContent, /poster\.jpg/);
  await harness.context.copyDocCommand(groups.querySelector('[data-copy-method]'));
  assert.match(copied, /Content-Type: image\/jpeg/);
  assert.match(copied, /--data-binary '@poster\.jpg'/);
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
  }, 'api-docs');

  await harness.connect('write-token');

  assert.match(harness.document.getElementById('apiDocStatus').textContent, /文档不可用/);
  assert.equal(harness.document.getElementById('workers').value, '3', '文档失败不应清空设置');
});

const apiTestHistoryKey = 'vfast.admin.api-test-history.v1';

const apiTesterRoutes = [
  {
    method: 'GET',
    path: '/api/v1/items',
    group: '原生',
    summary: '查询条目',
    auth: 'read',
    parameters: [{name: 'limit', in: 'query', type: 'integer', required: false}]
  },
  {
    method: 'GET',
    path: '/Persons/{name}',
    group: 'Jellyfin',
    summary: '查询人物',
    auth: 'read',
    parameters: [{name: 'name', in: 'path', type: 'string', required: true}]
  },
  {
    method: 'GET',
    path: '/api/v1/events',
    group: '原生',
    summary: '事件流',
    auth: 'read',
    parameters: []
  },
  {
    method: 'POST',
    path: '/api/v1/scan',
    group: '原生',
    summary: '启动扫描',
    auth: 'write',
    request_content_type: 'application/json',
    request_example: '{}',
    parameters: [{name: 'library_id', in: 'body', type: 'string', required: false}]
  }
];

function apiTesterHarness(testRequest, history = null) {
  return createHarness(async (call) => {
    switch (call.method + ' ' + call.url) {
      case 'GET /api/v1/settings':
        return jsonResponse({settings: sampleSettings, runtime: {}, schedules: {}, can_manage_tokens: true});
      case 'GET /api/v1/tokens':
        return jsonResponse({items: []});
      case 'GET /api/v1/api-docs':
        return jsonResponse({routes: apiTesterRoutes});
      case 'GET /api/v1/library-settings':
        return jsonResponse({libraries: []});
      default: {
        const url = new URL(call.url, 'http://127.0.0.1:8090');
        assert.equal(url.origin, 'http://127.0.0.1:8090');
        return testRequest({...call, url: url.pathname + url.search});
      }
    }
  }, 'api-docs', '', '', history === null ? [] : [[apiTestHistoryKey, history]]);
}

function openAPITest(harness, method, path) {
  const groups = harness.document.getElementById('apiDocGroups');
  const button = groups.querySelectorAll('[data-test-method]').find((candidate) =>
    candidate.dataset.testMethod === method && candidate.dataset.testPath === path);
  assert.ok(button, `${method} ${path} 应提供接口测试入口`);
  groups.dispatchEvent(new FakeEvent('click', {target: button, currentTarget: groups}));
}

function apiTestResponse(status, data) {
  return new Response(JSON.stringify(data), {
    status,
    headers: {'Content-Type': 'application/json'}
  });
}

test('接口测试预填可编辑查询参数，发送真实请求并记录耗时', async () => {
  const requests = [];
  const harness = apiTesterHarness((request) => {
    requests.push(request);
    return apiTestResponse(200, {code: 0, data: {items: [{name: '样本影片'}]}});
  });
  await harness.connect('admin-token');

  openAPITest(harness, 'GET', '/api/v1/items');
  const panel = harness.document.getElementById('apiTestPanel');
  const params = harness.document.getElementById('apiTestParams');
  const limit = params.querySelector('[data-param-name="limit"]');
  assert.ok(limit, '接口测试提供 limit 输入框');
  const optionalGroup = params.querySelector('.doc-test-optional');
  assert.ok(optionalGroup, '可选参数应放在折叠区域内');
  assert.match(optionalGroup.querySelector('.doc-test-optional-title').textContent, /可选参数 · 1 项/,
    '可选参数默认折叠并保留可编辑字段');
  assert.equal(panel.classList.contains('hidden'), false);
  assert.equal(limit.value, '10');
  assert.equal(requests.length, 0, '打开测试面板不应自动发送请求');

  const run = harness.document.getElementById('apiTestRun');
  run.click();
  await harness.settle();
  assert.equal(requests.length, 1);
  assert.equal(requests[0].url, '/api/v1/items?limit=10');
  assert.equal(requests[0].method, 'GET');
  assert.equal(requests[0].token, 'admin-token');
  assert.equal(requests[0].body, undefined);
  const result = harness.document.getElementById('apiTestResult');
  assert.match(result.textContent, /200/);
  assert.match(result.textContent, /\d+(?:\.\d+)?\s*(?:ms|毫秒)/i);
  assert.match(harness.document.getElementById('apiTestPreview').textContent, /样本影片/);

  limit.value = '3';
  run.click();
  await harness.settle();
  assert.equal(requests[1].url, '/api/v1/items?limit=3');
  const history = harness.document.getElementById('apiTestHistory');
  assert.match(history.textContent, /\/api\/v1\/items/);
  assert.match(history.textContent, /200/);
  const persisted = harness.context.localStorage.getItem(apiTestHistoryKey);
  assert.ok(persisted);
  assert.doesNotMatch(persisted, /admin-token|limit=|样本影片/);
});

test('接口测试校验必填路径参数，并对参数值编码', async () => {
  const requests = [];
  const harness = apiTesterHarness((request) => {
    requests.push(request);
    return apiTestResponse(200, {Name: '张 三?'});
  });
  await harness.connect('admin-token');

  openAPITest(harness, 'GET', '/Persons/{name}');
  const name = harness.document.getElementById('apiTestParams').querySelector('[data-param-name="name"]');
  const run = harness.document.getElementById('apiTestRun');
  assert.ok(name);
  name.value = '';
  run.click();
  await harness.settle();
  assert.equal(requests.length, 0);
  assert.match(harness.document.getElementById('apiTestResult').textContent, /name|必填|路径/);

  name.value = '张 三?';
  run.click();
  await harness.settle();
  assert.equal(requests.length, 1);
  assert.equal(requests[0].url, '/Persons/%E5%BC%A0%20%E4%B8%89%3F');
  const persisted = harness.context.localStorage.getItem(apiTestHistoryKey);
  assert.match(persisted, /\/Persons\/\{name\}/);
  assert.doesNotMatch(persisted, /张 三|%E5%BC%A0/);
});

test('接口测试确认写入操作，校验 JSON 后才发送请求', async () => {
  const requests = [];
  const harness = apiTesterHarness((request) => {
    requests.push(request);
    return apiTestResponse(200, {code: 0, data: {id: 'sample-scan'}});
  });
  await harness.connect('admin-token');

  openAPITest(harness, 'POST', '/api/v1/scan');
  const confirm = harness.document.getElementById('apiTestConfirm');
  const run = harness.document.getElementById('apiTestRun');
  const body = harness.document.getElementById('apiTestBody');
  const result = harness.document.getElementById('apiTestResult');
  assert.equal(confirm.checked, false);
  assert.deepEqual(JSON.parse(body.value), {});
  run.click();
  await harness.settle();
  assert.equal(requests.length, 0);

  confirm.checked = true;
  confirm.dispatchEvent(new FakeEvent('change'));
  body.value = '{"library_id":';
  run.click();
  await harness.settle();
  assert.equal(requests.length, 0);
  assert.match(result.textContent, /JSON/i);

  body.value = '{"library_id":"sample-secret-root"}';
  run.click();
  await harness.settle();
  assert.equal(requests.length, 1);
  assert.equal(requests[0].url, '/api/v1/scan');
  assert.equal(requests[0].method, 'POST');
  assert.equal(requests[0].headers['content-type'], 'application/json');
  assert.deepEqual(JSON.parse(requests[0].body), {library_id: 'sample-secret-root'});
  assert.match(result.textContent, /200/);
  assert.doesNotMatch(harness.context.localStorage.getItem(apiTestHistoryKey),
    /sample-secret-root|sample-scan|admin-token/);
});

test('接口测试区分 HTTP 错误和网络失败，并在刷新后恢复测量记录', async () => {
  let attempts = 0;
  const harness = apiTesterHarness(() => {
    attempts++;
    if (attempts === 1) return apiTestResponse(403, {code: 1103, message: '权限不足'});
    throw new TypeError('network disconnected');
  });
  await harness.connect('admin-token');
  openAPITest(harness, 'GET', '/api/v1/items');
  const result = harness.document.getElementById('apiTestResult');
  const run = harness.document.getElementById('apiTestRun');

  run.click();
  await harness.settle();
  assert.match(result.textContent, /403/);
  assert.match(harness.document.getElementById('apiTestPreview').textContent, /权限不足/);
  run.click();
  await harness.settle();
  assert.match(result.textContent, /网络|连接|请求失败/);
  assert.doesNotMatch(result.textContent, /403/);

  const persisted = harness.context.localStorage.getItem(apiTestHistoryKey);
  assert.ok(persisted);
  assert.match(persisted, /403/);
  assert.doesNotMatch(persisted, /network disconnected|权限不足/);
  const refreshed = apiTesterHarness(() => assert.fail('加载历史不应重新请求接口'), persisted);
  await refreshed.connect('admin-token');
  openAPITest(refreshed, 'GET', '/api/v1/items');
  const history = refreshed.document.getElementById('apiTestHistory');
  assert.match(history.textContent, /403/);
  assert.match(history.textContent, /网络|连接|请求失败/);
});

test('接口测试只测量事件流响应头，并取消流以释放连接', async () => {
  let cancelCount = 0;
  const harness = apiTesterHarness((request) => {
    assert.equal(request.url, '/api/v1/events');
    const body = new ReadableStream({
      cancel() { cancelCount++; }
    });
    return new Response(body, {headers: {'Content-Type': 'text/event-stream'}});
  });
  await harness.connect('admin-token');
  openAPITest(harness, 'GET', '/api/v1/events');

  harness.document.getElementById('apiTestRun').click();
  await harness.settle();
  const result = harness.document.getElementById('apiTestResult');
  assert.match(result.textContent, /200/);
  assert.match(result.textContent, /响应头.*ms/);
  assert.match(harness.document.getElementById('apiTestPreview').textContent, /仅测量响应头/);
  assert.equal(cancelCount, 1);
});

test('接口测试超时取消请求、记录超时并允许重试', async () => {
  const harness = apiTesterHarness(({signal}) => new Promise((_, reject) => {
    signal.addEventListener('abort', () => reject(signal.reason), {once: true});
  }));
  await harness.connect('admin-token');
  openAPITest(harness, 'GET', '/api/v1/items');

  const run = harness.document.getElementById('apiTestRun');
  run.click();
  await harness.settle();
  assert.equal(run.disabled, true);
  assert.match(harness.document.getElementById('apiTestResult').textContent, /正在请求|请求中/);
  const timeout = [...harness.timers.values()].find((timer) => timer.delay === 15000);
  assert.ok(timeout, '性能测试应该设有请求超时');
  timeout.callback();
  await harness.settle();

  assert.equal(run.disabled, false);
  assert.match(harness.document.getElementById('apiTestResult').textContent, /超时/);
  assert.match(harness.document.getElementById('apiTestHistory').textContent, /超时/);
  assert.equal([...harness.timers.values()].some((timer) => timer.delay === 15000), false);
});

test('只有概览显示连接表单，未连接的子页提供概览入口', async () => {
  const html = readPage();
  assert.match(openingTag(html, 'connectionCard'), /data-page-panel="overview"/);
  assert.match(openingTag(html, 'connectFromOverview'), /href="\/admin\/overview#connectTitle"/);
  const unexpected = ({url}) => assert.fail(`未连接时不应请求 ${url}`);
  const overview = createHarness(unexpected);
  assert.equal(overview.document.getElementById('connectionCard').hasAttribute('hidden'), false);
  assert.equal(overview.document.getElementById('connectionRequired').hasAttribute('hidden'), true);
  for (const page of ['libraries', 'movies', 'analysis', 'strategy', 'schedules', 'tokens', 'history', 'api-docs']) {
    const subpage = createHarness(unexpected, page);
    assert.equal(subpage.document.getElementById('connectionCard').hasAttribute('hidden'), true, page);
    assert.equal(subpage.document.getElementById('connectionRequired').hasAttribute('hidden'), false, page);
  }
  const libraries = createHarness(unexpected, 'libraries');
  libraries.document.getElementById('scanAllLibraries').click();
  assert.equal(libraries.document.activeElement, libraries.document.getElementById('connectFromOverview'));
});

test('读写令牌只在当前标签页延续连接', async () => {
  const route = async (call) => {
    if (call.url === '/api/v1/settings') return jsonResponse({settings: sampleSettings});
    if (call.url === '/api/v1/overview') return jsonResponse({});
    if (call.url === '/api/v1/library-settings') return jsonResponse({libraries: []});
    assert.fail(`未处理请求 ${call.url}`);
  };
  const overview = createHarness(route);
  await overview.connect('write-token');
  assert.equal(overview.context.localStorage.getItem('vfast.admin.token'), null);
  const saved = overview.context.sessionStorage.getItem('vfast.session.token');
  assert.equal(saved, 'write-token');
  const libraries = createHarness(route, 'libraries', '', saved);
  await libraries.settle();
  assert.ok(libraries.calls.some((call) => call.url === '/api/v1/library-settings' && call.token === 'write-token'));
  assert.equal(libraries.document.getElementById('connectionRequired').hasAttribute('hidden'), true);
});

test('管理员令牌写入本地存储，刷新子页后自动连接', async () => {
  const harness = createHarness(async (call) => {
    if (call.url === '/api/v1/settings') {
      return jsonResponse({settings: sampleSettings, runtime: {}, can_manage_tokens: true});
    }
    if (call.url === '/api/v1/tokens') return jsonResponse({items: []});
    if (call.url === '/api/v1/library-settings') return jsonResponse({libraries: []});
    if (call.url === '/api/v1/api-docs') return jsonResponse({routes: []});
    if (call.url.startsWith('/api/v1/overview')) return jsonResponse({items: 3, movies: 2, actors: 1});
    if (call.url.startsWith('/api/v1/movies')) return jsonResponse({items: [], total: 0, summary: {}});
    if (call.url === '/api/v1/schedules') return jsonResponse({items: []});
    throw new Error(`未处理请求 ${call.url}`);
  });
  await harness.connect('admin-token');
  assert.equal(harness.context.localStorage.getItem('vfast.admin.token'), 'admin-token');

  const auto = createHarness(async (call) => {
    if (call.url === '/api/v1/settings') {
      return jsonResponse({settings: sampleSettings, runtime: {items: 8, types: {Movie: 5}}, can_manage_tokens: true});
    }
    if (call.url === '/api/v1/tokens') return jsonResponse({items: []});
    throw new Error(`自动连接未处理请求 ${call.url}`);
  }, 'tokens', 'admin-token');
  await auto.settle();
  assert.equal(auto.document.getElementById('statMovies').textContent, '5');
  assert.ok(auto.calls.some((call) => call.url === '/api/v1/tokens' && call.token === 'admin-token'));
  assert.equal(auto.document.getElementById('connectionCard').hasAttribute('hidden'), true);
  assert.equal(auto.document.getElementById('connectionRequired').hasAttribute('hidden'), true);
});

test('独立页面只加载当前页概览、影片或任务数据', async () => {
  const overview = createHarness(async (call) => {
    if (call.url === '/api/v1/settings') return jsonResponse({settings: sampleSettings, runtime: {}});
    if (call.url.startsWith('/api/v1/overview')) {
      return jsonResponse({
        items: 3, movies: 2, actors: 1, tags: 4, studios: 2, recent_7d: 1, recent_30d: 2, plays: 4,
        libraries: [{id: 'lib', name: 'Main', items: 3, movies: 2, series: 0, episodes: 1}],
        years: [{name: '2014', count: 1}], top_genres: [], top_tags: [], top_studios: [], top_actors: [],
        ratings: [], runtimes: []
      });
    }
    throw new Error(`概览页未处理请求 ${call.url}`);
  });
  await overview.connect('admin-token');
  assert.equal(overview.document.getElementById('statActors').textContent, '1');
  assert.equal(overview.document.getElementById('statTags').textContent, '4');
  assert.equal(overview.calls.some((call) => call.url.startsWith('/api/v1/movies')), false);

  const movies = createHarness(async (call) => {
    if (call.url === '/api/v1/settings') return jsonResponse({settings: sampleSettings, runtime: {}});
    if (call.url === '/api/v1/users') return jsonResponse({items: [{id: 'u1', name: 'Viewer'}]});
    if (call.url.startsWith('/api/v1/overview')) return jsonResponse({movies: 1, libraries: [{id: 'lib', name: 'Main'}]});
    if (call.url.startsWith('/api/v1/movies')) {
      return jsonResponse({
        items: [{id: 'm1', name: 'Example', year: 2014, library_id: 'lib', progress_pct: 42, remaining_seconds: 600,
          user_data: {played: false, play_count: 2, last_played_date: '2026-01-01T00:00:00Z'}}],
        total: 1, offset: 0, limit: 50, summary: {total: 1, watched: 0, favorites: 0, resume: 1}
      });
    }
    throw new Error(`影片页未处理请求 ${call.url}`);
  }, 'movies');
  await movies.connect('admin-token');
  assert.match(movies.document.getElementById('movieRows').textContent, /Example/);
  assert.match(movies.document.getElementById('movieRows').textContent, /42%/);

  const schedules = createHarness(async (call) => {
    if (call.url === '/api/v1/settings') return jsonResponse({settings: sampleSettings, runtime: {}});
    if (call.url === '/api/v1/schedules') {
      return jsonResponse({items: [
        {name: 'scan', config: {}, status: {next_run_local: '01-01 03:00'}, history: [{task: 'scan', trigger: 'manual', status: 'succeeded', started_at: 1, message: '新增 2'}]},
        {name: 'analysis', config: {}, status: {}, history: []}
      ]});
    }
    throw new Error(`任务页未处理请求 ${call.url}`);
  }, 'schedules');
  await schedules.connect('admin-token');
  assert.match(schedules.document.getElementById('scheduleHistory').textContent, /新增 2/);
});

test('令牌列表显示遮罩并通过专用接口复制完整令牌', async () => {
  const harness = createHarness(async (call) => {
    if (call.url === '/api/v1/settings') return jsonResponse({settings: sampleSettings, runtime: {}, can_manage_tokens: true});
    if (call.url === '/api/v1/tokens') {
      return jsonResponse({items: [{id: 't1', name: 'Player', role: 'read', token_prefix: 'vfast_abc', can_copy: true, created_at: 1}]});
    }
    if (call.url === '/api/v1/tokens/t1/secret') {
      return jsonResponse({token: 'vfast_abcdefghijklmnopqrstuvwxyz0123456789'});
    }
    throw new Error(`未处理请求 ${call.url}`);
  }, 'tokens');
  let copied = '';
  harness.context.navigator.clipboard = {writeText: async (value) => { copied = value; }};
  harness.context.isSecureContext = true;
  await harness.connect('admin-token');
  const list = harness.document.getElementById('tokenList');
  assert.match(list.textContent, /vfast_••••••••/);
  assert.doesNotMatch(list.textContent, /abcdefghijklmnopqrstuvwxyz/);
  const copy = list.querySelectorAll('button').find((button) => button.textContent === '复制');
  assert.ok(copy, '缺少复制按钮');
  copy.click();
  await harness.settle();
  assert.equal(copied, 'vfast_abcdefghijklmnopqrstuvwxyz0123456789');
  assert.ok(harness.calls.some((call) => call.url === '/api/v1/tokens/t1/secret' && call.token === 'admin-token'));
});

test('影片页可以录入播放进度、次数、已看和收藏', async () => {
  const harness = createHarness(async (call) => {
    if (call.url === '/api/v1/settings') return jsonResponse({settings: sampleSettings, runtime: {}});
    if (call.url === '/api/v1/users') return jsonResponse({items: [{id: 'u1', name: 'Viewer'}]});
    if (call.url.startsWith('/api/v1/overview')) return jsonResponse({movies: 1, libraries: [{id: 'lib', name: 'Main'}]});
    if (call.url.startsWith('/api/v1/movies') && call.method === 'GET') {
      return jsonResponse({
        items: [{id: 'm1', name: 'Example', year: 2014, library_id: 'lib', progress_pct: 50, remaining_seconds: 600,
          user_data: {playback_position_ticks: 3000000000, played: false, play_count: 1, is_favorite: false}}],
        total: 1, offset: 0, limit: 50, summary: {total: 1, watched: 0, favorites: 0, resume: 1}
      });
    }
    if (call.url === '/api/v1/movies/m1' && call.method === 'PUT') {
      return jsonResponse({id: 'm1', name: 'Example', user_data: JSON.parse(call.body)});
    }
    throw new Error(`影片编辑未处理请求 ${call.method} ${call.url}`);
  }, 'movies');
  await harness.connect('admin-token');
  harness.document.getElementById('movieUser').value = 'u1';
  harness.document.getElementById('movieUser').dispatchEvent(new FakeEvent('change', {target: harness.document.getElementById('movieUser')}));
  await harness.settle();
  const edit = harness.document.getElementById('movieRows').querySelectorAll('button').find((button) => button.textContent === '编辑');
  assert.ok(edit, '影片行应提供编辑按钮');
  edit.click();
  await harness.settle();
  assert.equal(harness.document.getElementById('moviePositionMinutes').value, '5.0');
  harness.document.getElementById('moviePositionMinutes').value = '12.5';
  harness.document.getElementById('moviePlayCount').value = '3';
  harness.document.getElementById('movieEditFavorite').checked = true;
  harness.document.getElementById('movieEditorForm').requestSubmit(harness.document.getElementById('saveMovie'));
  await harness.settle();
  const request = harness.calls.find((call) => call.url === '/api/v1/movies/m1' && call.method === 'PUT');
  assert.ok(request, '保存观看记录应发出 PUT 请求');
  const payload = JSON.parse(request.body);
  assert.equal(payload.user_id, 'u1');
  assert.equal(payload.playback_position_ticks, 7500000000);
  assert.equal(payload.play_count, 3);
  assert.equal(payload.is_favorite, true);
  assert.equal(payload.played, false);
});

test('播放与转码页加载硬件能力、停止会话并保存转码配额设置', async () => {
  let savedPayload = null;
  let active = [{
    play_session_id: 'ps-1',
    item_id: 'movie-4k',
    mode: 'transcode',
    tier: '4k',
    backend: 'vaapi',
    video_codec: 'h264',
    audio_codec: 'aac',
    started_at: 1759999900,
    last_used_at: 1760000000
  }];
  const harness = createHarness(async (call) => {
    if (call.url === '/api/v1/settings' && call.method === 'GET') {
      return jsonResponse({
        settings: {
          ...sampleSettings,
          playback: {
            hw_accel: 'vaapi',
            hardware_device: '/dev/dri/renderD128',
            segment_seconds: 4,
            idle_timeout_seconds: 180,
            max_4k: 1,
            max_1080p: 3,
            max_720p: 5,
            max_remux: 10,
            allow_av1_transcode: true
          }
        },
        runtime: {},
        default_similarity: sampleSettings.similarity
      });
    }
    if (call.url === '/api/v1/playback/status' && call.method === 'GET') {
      return jsonResponse({
        capabilities: {available: true, preferred_backend: 'vaapi', device_path: '/dev/dri/renderD128', device_ready: true, encoders: ['h264_vaapi', 'libx264']},
        active,
        active_sessions: 1
      });
    }
    if (call.url === '/api/v1/playback/cache' && call.method === 'GET') {
      return jsonResponse({transcode_bytes: 0, thumbnail_bytes: 0});
    }
    if (call.url === '/api/v1/playback/transcodes/ps-1' && call.method === 'DELETE') {
      active = [];
      return jsonResponse({stopped: true, play_session_id: 'ps-1'});
    }
    if (call.url === '/api/v1/settings' && call.method === 'PUT') {
      savedPayload = JSON.parse(call.body);
      return jsonResponse({settings: savedPayload, runtime: {}, default_similarity: sampleSettings.similarity});
    }
    throw new Error(`未处理请求 ${call.method} ${call.url}`);
  }, 'playback');

  await harness.connect('admin-token');
  assert.equal(harness.document.getElementById('pbHWAccel').value, 'vaapi');
  assert.equal(harness.document.getElementById('pbDevice').value, '/dev/dri/renderD128');
  assert.equal(harness.document.getElementById('pbSegmentSeconds').value, '4');
  assert.equal(harness.document.getElementById('pbAllowAV1').checked, true);
  assert.match(harness.document.getElementById('pbCapabilitiesSummary').textContent, /VAAPI 可用/);
  assert.match(harness.document.getElementById('pbCapabilitiesDetail').textContent, /已就绪/);
  assert.match(harness.document.getElementById('pbSessionRows').textContent, /movie-4k/);
  assert.match(harness.document.getElementById('pbSessionRows').textContent, /4k \(vaapi\)/);

  const stop = harness.document.getElementById('pbSessionRows').querySelectorAll('button').find((button) => button.textContent === '停止');
  assert.ok(stop, '活动会话应提供停止按钮');
  stop.click();
  await harness.settle();
  assert.ok(harness.calls.some((call) => call.method === 'DELETE' && call.url === '/api/v1/playback/transcodes/ps-1'));
  assert.match(harness.document.getElementById('pbSessionRows').textContent, /当前没有活动的转码或 Remux 会话/);

  harness.document.getElementById('pbMax4K').value = '2';
  harness.document.getElementById('pbAllowAV1').checked = false;
  harness.document.getElementById('save').click();
  await harness.settle();
  assert.equal(savedPayload.playback.max_4k, 2);
  assert.equal(savedPayload.playback.allow_av1_transcode, false);
});

function playbackCacheHarness(cacheRequest) {
  return createHarness((call) => {
    if (call.url === '/api/v1/settings') return jsonResponse({settings: sampleSettings});
    if (call.url === '/api/v1/playback/status') return jsonResponse({capabilities: {}, active: []});
    if (call.url === '/api/v1/playback/cache') return cacheRequest(call);
    assert.fail(`未处理请求 ${call.method} ${call.url}`);
  }, 'playback');
}

test('播放缓存展示磁盘占用，确认后用读写 Bearer 清理并展示剩余占用', async () => {
  const read = deferred();
  const clear = deferred();
  const harness = playbackCacheHarness((call) => call.method === 'GET' ? read.promise : clear.promise);
  const get = (id) => harness.document.getElementById(id);
  const button = get('clearPlaybackCache');
  const refresh = get('refreshPlayback');
  const status = get('pbCacheStatus');
  const requests = () => harness.calls.filter((call) => call.url === '/api/v1/playback/cache');
  assert.equal(button.disabled, true);
  assert.equal(refresh.disabled, true);
  assert.match(status.textContent, /连接后/);
  button.click();
  assert.equal(requests().length, 0);

  await harness.connect('write-token');
  assert.match(status.textContent, /正在读取/);
  assert.equal(get('pbCacheSizes').getAttribute('aria-busy'), 'true');
  assert.equal(button.disabled, true);
  assert.equal(refresh.disabled, true);
  assert.equal(requests()[0].headers.authorization, 'Bearer write-token');
  read.resolve(jsonResponse({transcode_bytes: 2 * 1024 * 1024, thumbnail_bytes: 1536}));
  await harness.settle();
  assert.equal(get('pbTranscodeBytes').textContent, '2 MiB');
  assert.equal(get('pbThumbnailBytes').textContent, '1.5 KiB');
  assert.equal(button.disabled, false);

  harness.context.confirm = (message) => {
    assert.match(message, /活动转码会话的缓存会保留/);
    return false;
  };
  button.click();
  assert.equal(requests().length, 1);
  harness.context.confirm = () => true;
  button.click();
  button.click();
  refresh.click();
  assert.match(status.textContent, /正在清理/);
  assert.equal(button.disabled, true);
  assert.equal(refresh.disabled, true);
  assert.deepEqual(requests().map(({method}) => method), ['GET', 'DELETE']);
  assert.equal(requests()[1].headers.authorization, 'Bearer write-token');
  assert.equal(requests()[1].body, undefined);
  clear.resolve(jsonResponse({transcode_bytes: 512, thumbnail_bytes: 0}));
  await harness.settle();
  assert.equal(get('pbTranscodeBytes').textContent, '512 B');
  assert.equal(get('pbThumbnailBytes').textContent, '0 B');
  assert.equal(get('pbCacheSizes').getAttribute('aria-busy'), 'false');
  assert.match(status.textContent, /清理完成/);
});

test('播放缓存读取失败可刷新，清理权限被拒绝后保留只读占用', async () => {
  let reads = 0;
  let deletes = 0;
  const harness = playbackCacheHarness((call) => {
    if (call.method === 'DELETE') {
      deletes++;
      return jsonResponse(null, {ok: false, status: 403, message: '权限不足'});
    }
    if (++reads === 1) return jsonResponse(null, {ok: false, status: 500, message: '磁盘读取失败'});
    return jsonResponse({transcode_bytes: 0, thumbnail_bytes: 768});
  });
  const get = (id) => harness.document.getElementById(id);
  const status = get('pbCacheStatus');
  const button = get('clearPlaybackCache');
  const refresh = get('refreshPlayback');
  await harness.connect('write-token');
  assert.match(status.textContent, /读取缓存占用失败.*磁盘读取失败/);
  assert.ok(status.classList.contains('bad'));
  assert.equal(button.disabled, true);
  assert.equal(refresh.disabled, false);
  refresh.click();
  await harness.settle();
  assert.equal(button.disabled, false);
  button.click();
  await harness.settle();
  assert.match(status.textContent, /清理缓存需要.*令牌/);
  assert.ok(status.classList.contains('bad'));
  assert.equal(get('pbThumbnailBytes').textContent, '768 B');
  assert.equal(button.disabled, true);
  refresh.click();
  await harness.settle();
  assert.equal(reads, 3);
  assert.equal(button.disabled, true);
  assert.match(status.textContent, /清理缓存需要.*令牌/);
  assert.equal(deletes, 1);
});

test('概览按模式展示全服务播放协商次数、占比和平均协商耗时', async () => {
  const harness = createHarness((call) => {
    if (call.url === '/api/v1/settings') return jsonResponse({settings: sampleSettings});
    if (call.url === '/api/v1/overview') return jsonResponse({playback_metrics: {
      direct: {count: 5, average_ms: 0.42}, remux: {count: 2, average_ms: 2.5}, transcode: {count: 1, average_ms: 18}
    }});
    assert.fail(`未处理请求 ${call.url}`);
  });
  const get = (id) => harness.document.getElementById(id);
  await harness.connect('write-token');
  assert.equal(get('playbackMetricsCards').hidden, false);
  assert.equal(get('playbackMetricsEmpty').hidden, true);
  for (const [mode, count, share, latency] of [
    ['Direct', '5 次', '占比 62.5%', '平均协商耗时 0.42 ms'],
    ['Remux', '2 次', '占比 25%', '平均协商耗时 2.5 ms'],
    ['Transcode', '1 次', '占比 12.5%', '平均协商耗时 18 ms']
  ]) {
    assert.equal(get(`pb${mode}Count`).textContent, count);
    assert.equal(get(`pb${mode}Share`).textContent, share);
    assert.equal(get(`pb${mode}Latency`).textContent, latency);
  }
});

test('概览处理空协商指标和零次数的模式', async () => {
  let metrics;
  const harness = createHarness((call) => {
    if (call.url === '/api/v1/settings') return jsonResponse({settings: sampleSettings});
    if (call.url === '/api/v1/overview') return jsonResponse({playback_metrics: metrics});
    assert.fail(`未处理请求 ${call.url}`);
  });
  const get = (id) => harness.document.getElementById(id);
  await harness.connect('write-token');
  assert.equal(get('playbackMetricsCards').hidden, true);
  assert.equal(get('playbackMetricsEmpty').hidden, false);
  assert.match(get('playbackMetricsEmpty').textContent, /暂无播放协商数据/);

  metrics = {direct: {count: 0, average_ms: 0}, remux: {count: 0, average_ms: 0}, transcode: {count: 0, average_ms: 0}};
  await harness.connect('write-token');
  assert.equal(get('playbackMetricsCards').hidden, true);
  metrics.direct.count = 1;
  await harness.connect('write-token');
  assert.equal(get('playbackMetricsCards').hidden, false);
  assert.equal(get('pbDirectLatency').textContent, '平均协商耗时 0 ms');
  assert.equal(get('pbTranscodeCount').textContent, '0 次');
  assert.equal(get('pbTranscodeShare').textContent, '占比 0%');
  assert.equal(get('pbTranscodeLatency').textContent, '平均协商耗时 —');
});

test('影片页渲染容器、分辨率与音字幕轨摘要', async () => {
  const harness = createHarness(async (call) => {
    if (call.url === '/api/v1/settings') return jsonResponse({settings: sampleSettings, runtime: {}});
    if (call.url === '/api/v1/users') return jsonResponse({items: [{id: 'u1', name: 'Viewer'}]});
    if (call.url.startsWith('/api/v1/overview')) return jsonResponse({movies: 1, libraries: [{id: 'lib', name: 'Main'}]});
    if (call.url.startsWith('/api/v1/movies')) {
      return jsonResponse({
        items: [{
          id: 'm1',
          name: '4K Movie',
          year: 2025,
          library_id: 'lib',
          container: 'mkv',
          media_streams: [
            {type: 'Video', codec: 'hevc', width: 3840, height: 2160},
            {type: 'Audio', codec: 'aac'},
            {type: 'Subtitle', codec: 'srt'}
          ],
          progress_pct: 10,
          remaining_seconds: 1200,
          user_data: {played: false, play_count: 1}
        }],
        total: 1, offset: 0, limit: 50, summary: {total: 1, watched: 0, favorites: 0, resume: 1}
      });
    }
    throw new Error(`未处理请求 ${call.url}`);
  }, 'movies');
  await harness.connect('admin-token');
  const text = harness.document.getElementById('movieRows').textContent;
  assert.match(text, /MKV/);
  assert.match(text, /4K HEVC/);
  assert.match(text, /AAC/);
  assert.match(text, /1字幕/);
});

test('媒体库页支持增删改远程工作目录白名单', async () => {
  let workspaceRoots = [
    {id: 'downloads', name: '下载目录', path: '/volume1/downloads', exists: true}
  ];
  const harness = createHarness(async (call) => {
    if (call.url === '/api/v1/settings') return jsonResponse({settings: sampleSettings, runtime: {}});
    if (call.url === '/api/v1/library-settings') return jsonResponse({libraries: []});
    if (call.url === '/api/v1/fs/roots' && call.method === 'GET') {
      return jsonResponse({roots: [], workspace_roots: workspaceRoots});
    }
    if (call.url === '/api/v1/fs/workspace-roots/failed' && call.method === 'PUT') {
      const payload = JSON.parse(call.body);
      workspaceRoots = [...workspaceRoots, {id: 'failed', name: payload.name, path: payload.path, exists: true}];
      return jsonResponse({roots: [], workspace_roots: workspaceRoots});
    }
    if (call.url === '/api/v1/fs/workspace-roots/downloads' && call.method === 'DELETE') {
      workspaceRoots = workspaceRoots.filter((item) => item.id !== 'downloads');
      return jsonResponse({roots: [], workspace_roots: workspaceRoots});
    }
    throw new Error(`未处理请求 ${call.method} ${call.url}`);
  }, 'libraries');

  await harness.connect('write-token');
  const doc = harness.document;
  const wsList = doc.getElementById('workspaceRootList');
  assert.match(wsList.textContent, /下载目录/);
  assert.match(wsList.textContent, /\/volume1\/downloads/);
  const wsCard = wsList.querySelector('[data-workspace-root-id="downloads"]');
  assert.ok(wsCard, '应使用与媒体库一致的卡片结构');
  assert.match(wsCard.className, /\blibrary-item\b/);
  const wsCopy = wsCard.querySelector('.library-item-copy');
  assert.ok(wsCopy, '应包含 library-item-copy 内容区');
  assert.ok(wsCopy.querySelector('.library-identity'), '应包含 library-identity 标识区');
  assert.ok(wsCopy.querySelector('.library-name'), '应包含 library-name 标题');
  const wsBadge = wsCopy.querySelector('.library-badge');
  assert.ok(wsBadge && /\bactive\b/.test(wsBadge.className), '可访问状态应使用 active 徽章');
  assert.ok(wsCopy.querySelector('.library-root-list'), '目录路径应使用 library-root-list');
  const wsActions = wsCard.querySelector('.library-actions');
  assert.ok(wsActions, '应包含 library-actions 操作区');
  const editBtn = wsActions.querySelector('[data-workspace-edit="downloads"]');
  assert.ok(editBtn && /\bghost\b/.test(editBtn.className), '编辑按钮应使用 button ghost');
  const delBtnInitial = wsActions.querySelector('[data-workspace-delete="downloads"]');
  assert.ok(delBtnInitial && /\bdanger\b/.test(delBtnInitial.className), '删除按钮应使用 button danger');

  editBtn.click();
  const selectedCard = wsList.querySelector('[data-workspace-root-id="downloads"]');
  assert.match(selectedCard.className, /\bis-selected\b/, '点击编辑后卡片应高亮选中');
  assert.equal(doc.getElementById('saveWorkspaceRoot').textContent, '保存更改');

  doc.getElementById('newWorkspaceRoot').click();
  const clearedCard = wsList.querySelector('[data-workspace-root-id="downloads"]');
  assert.doesNotMatch(clearedCard.className, /\bis-selected\b/, '点击新建后应取消选中');

  doc.getElementById('workspaceRootId').value = 'failed';
  doc.getElementById('workspaceRootName').value = '失败归档';
  doc.getElementById('workspaceRootPath').value = '/volume1/failed';
  doc.getElementById('workspaceRootForm').dispatchEvent(new FakeEvent('submit'));
  await harness.settle();

  assert.match(doc.getElementById('workspaceRootList').textContent, /失败归档/);
  assert.match(doc.getElementById('workspaceRootEditorStatus').textContent, /已保存工作目录/);

  const delBtn = doc.getElementById('workspaceRootList').querySelector('[data-workspace-delete="downloads"]');
  assert.ok(delBtn, '应渲染删除按钮');
  delBtn.click();
  await harness.settle();

  assert.doesNotMatch(doc.getElementById('workspaceRootList').textContent, /下载目录/);
  assert.match(doc.getElementById('workspaceRootList').textContent, /失败归档/);
});
