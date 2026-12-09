const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

const html = fs.readFileSync(path.join(__dirname, 'ui', 'index.html'), 'utf8');
const jsFiles = ['shell.js', 'domains.js', 'config.js', 'compiler.js', 'proxy.js', 'insights.js', 'history.js', 'bootstrap.js'];
const script = jsFiles
    .map(name => fs.readFileSync(path.join(__dirname, 'ui', name), 'utf8'))
    .join('\n');
// Exercise the shipped shell, navigation and keyboard listeners, but omit startup
// API calls. Timers are captured without running the proxy's polling callback.
const startup = script.lastIndexOf('    loadDomainPacks().catch(');
assert.ok(startup > 0, 'startup API boundary must exist');

function eventTarget(extra = {}) {
    const listeners = new Map();
    return Object.assign({
        addEventListener(type, listener) {
            if (!listeners.has(type)) listeners.set(type, []);
            listeners.get(type).push(listener);
        },
        emit(type, event = {}) {
            for (const listener of listeners.get(type) || []) listener(event);
        }
    }, extra);
}

function setup({ prefersLight = false, storedTheme = null } = {}) {
    const document = eventTarget({ hidden: false, activeElement: null });
    class Element {
        constructor(id = '', classes = '') {
            this.id = id;
            this.attributes = new Map();
            this.classes = new Set(classes.split(/\s+/).filter(Boolean));
            this.textContent = '';
            this.value = '';
            this.disabled = false;
            this.classList = {
                contains: name => this.classes.has(name),
                add: (...names) => names.forEach(name => this.classes.add(name)),
                remove: (...names) => names.forEach(name => this.classes.delete(name)),
                toggle: (name, force = !this.classes.has(name)) => {
                    force ? this.classes.add(name) : this.classes.delete(name);
                    return force;
                }
            };
        }
        setAttribute(name, value) { this.attributes.set(name, String(value)); }
        getAttribute(name) { return this.attributes.get(name) ?? null; }
        focus() { document.activeElement = this; }
        querySelectorAll() { return []; }
        replaceChildren() { this.textContent = ''; }
        appendChild(child) { return child; }
    }
    const elements = new Map();
    for (const match of html.matchAll(/<[^>]+\bid="([^"]+)"[^>]*>/g)) {
        const classes = match[0].match(/\bclass="([^"]*)"/)?.[1] || '';
        elements.set(match[1], new Element(match[1], classes));
    }
    const get = id => {
        assert.ok(elements.has(id), `missing shipped DOM element: ${id}`);
        return elements.get(id);
    };
    document.getElementById = get;
    document.body = new Element('body');
    document.documentElement = new Element('html');
    const media = eventTarget({ matches: prefersLight });
    const window = eventTarget({
        innerWidth: 1440, innerHeight: 900, devicePixelRatio: 1,
        location: { origin: 'http://127.0.0.1:8080', host: '127.0.0.1:8080' },
        matchMedia: () => media
    });
    const storage = new Map(storedTheme ? [['babel_theme', storedTheme]] : []);
    const context = vm.createContext({
        document, window,
        localStorage: { getItem: key => storage.get(key) ?? null, setItem: (key, value) => storage.set(key, String(value)) },
        setInterval: () => 1,
        setTimeout: () => 1,
        console: { error() {} },
        fetch: () => { throw new Error('Theme regression must not call the network'); }
    });
    vm.runInContext(script.slice(0, startup), context, { filename: 'ui/app.js' });
    return {
        context, document, window, get, media, storage,
        key(key, extra = {}) {
            const event = { key, prevented: false, ...extra,
                preventDefault() { this.prevented = true; } };
            document.emit('keydown', event);
            return event;
        }
    };
}

test('theme defaults to night (previous style), keeps dark/light/system selectable, and persists', () => {
    const ui = setup({ prefersLight: true });
    ui.context.initTheme();
    const root = ui.document.documentElement;
    assert.equal(root.getAttribute('data-theme'), 'night');
    assert.equal(ui.get('themeOpt-night').classList.contains('active'), true);

    ui.context.setTheme('system');
    assert.equal(root.getAttribute('data-theme'), 'light');
    assert.equal(ui.storage.get('babel_theme'), 'system');
    assert.equal(ui.get('themeOpt-system').classList.contains('active'), true);

    ui.media.matches = false;
    ui.media.emit('change');
    assert.equal(root.getAttribute('data-theme'), 'night');

    ui.context.setTheme('dark');
    assert.equal(root.getAttribute('data-theme'), 'dark');
    assert.equal(ui.storage.get('babel_theme'), 'dark');
    assert.equal(ui.get('themeOpt-dark').getAttribute('aria-pressed'), 'true');
    assert.equal(ui.get('themeOpt-system').classList.contains('active'), false);

    // An explicit theme ignores later system changes.
    ui.media.matches = true;
    ui.media.emit('change');
    assert.equal(root.getAttribute('data-theme'), 'dark');

    ui.context.setTheme('not-a-theme');
    assert.equal(ui.storage.get('babel_theme'), 'dark');

    const reloaded = setup({ storedTheme: 'light', prefersLight: false });
    reloaded.context.initTheme();
    assert.equal(reloaded.document.documentElement.getAttribute('data-theme'), 'light');
    assert.equal(reloaded.get('themeOpt-light').classList.contains('active'), true);

    const invalid = setup({ storedTheme: 'neon', prefersLight: true });
    invalid.context.initTheme();
    assert.equal(invalid.document.documentElement.getAttribute('data-theme'), 'night');
});

test('stylesheet avoids pill/capsule border-radius bloat', () => {
    const css = fs.readFileSync(path.join(__dirname, 'ui', 'styles.css'), 'utf8');
    assert.doesNotMatch(css, /border-radius:\s*999(?:9)?px/);
});

test('sidebar navigation shows one page at a time and settings/domains return to the last work page', () => {
    const ui = setup();
    const pages = ['viewCompiler', 'viewProxy', 'viewInsights', 'viewHistory', 'domainModal', 'configModal'];
    const visible = () => pages.filter(id => !ui.get(id).classList.contains('hidden'));
    assert.deepEqual(visible(), ['viewCompiler']);

    ui.context.switchTab('history');
    assert.deepEqual(visible(), ['viewHistory']);
    assert.equal(ui.get('tabBtnHistory').classList.contains('active'), true);
    assert.equal(ui.get('tabBtnHistory').getAttribute('aria-current'), 'page');

    ui.context.switchTab('insights');
    assert.deepEqual(visible(), ['viewInsights']);
    assert.equal(ui.get('tabBtnInsights').classList.contains('active'), true);
    assert.equal(ui.get('tabBtnInsights').getAttribute('aria-current'), 'page');
    assert.equal(ui.get('tabBtnCompiler').classList.contains('active'), false);
    assert.equal(ui.get('tabBtnHistory').classList.contains('active'), false);

    ui.context.toggleConfigModal(true);
    assert.deepEqual(visible(), ['configModal']);
    assert.equal(ui.get('tabBtnSettings').classList.contains('active'), true);
    ui.context.toggleConfigModal(false);
    assert.deepEqual(visible(), ['viewInsights']);

    ui.context.toggleDomainModal(true);
    assert.deepEqual(visible(), ['domainModal']);
    ui.context.toggleDomainModal(false);
    assert.deepEqual(visible(), ['viewInsights']);
});

test('status bar reflects service, profile, proxy requests and circuit state', () => {
    const ui = setup();
    ui.context.updateStatusBar({ online: true, profile: 'deepseek', requests: 12, circuit: 'CLOSED', version: 'v1.4.0' });
    assert.equal(ui.get('statusDot').className, 'status-dot is-ok');
    assert.equal(ui.get('statusService').textContent, '服务运行中');
    assert.equal(ui.get('statusProfile').textContent, '方案 deepseek');
    assert.equal(ui.get('statusRequests').textContent, '代理请求 12');
    assert.equal(ui.get('statusCircuit').textContent, '熔断 CLOSED');
    assert.equal(ui.get('statusCircuit').classList.contains('is-warn'), false);
    assert.equal(ui.get('statusVersion').textContent, 'Babel v1.4.0');

    ui.context.updateStatusBar({ online: false, circuit: 'OPEN' });
    assert.equal(ui.get('statusDot').className, 'status-dot is-error');
    assert.equal(ui.get('statusService').textContent, '服务未响应');
    assert.equal(ui.get('statusCircuit').classList.contains('is-warn'), true);
    assert.equal(ui.get('statusProfile').textContent, '方案 deepseek');
});

test('Cmd/Ctrl+Enter compiles only from the compiler page with non-empty input', () => {
    const ui = setup();
    let runs = 0;
    ui.context.runCompile = () => { runs++; };
    ui.get('rawInput').value = '   ';
    assert.equal(ui.key('Enter', { metaKey: true }).prevented, false);
    ui.get('rawInput').value = '每笔回调先验签。';
    assert.equal(ui.key('Enter', { metaKey: true }).prevented, true);
    assert.equal(ui.key('Enter', { ctrlKey: true, isComposing: true }).prevented, false);
    ui.context.switchTab('insights');
    assert.equal(ui.key('Enter', { ctrlKey: true }).prevented, false);
    assert.equal(runs, 1);
});
