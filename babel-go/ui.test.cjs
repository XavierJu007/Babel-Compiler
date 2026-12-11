const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

const html = fs.readFileSync(path.join(__dirname, 'ui', 'index.html'), 'utf8');
const uiModuleNames = ['shell.js', 'domains.js', 'config.js', 'compiler.js', 'proxy.js', 'insights.js', 'history.js', 'bootstrap.js'];
const uiModuleSources = uiModuleNames.map(name => fs.readFileSync(path.join(__dirname, 'ui', name), 'utf8'));
const script = uiModuleSources.join('\n');
// Parse the whole shipped script modules, then run application functions without
// startup network requests or polling timers.
new vm.Script(script, { filename: 'ui/app.js' });
const app = uiModuleSources.slice(0, 5).join('\n');

class Element {
    constructor(tagName = 'div') {
        this.tagName = tagName.toUpperCase();
        this.className = '';
        this.children = [];
        this.style = {};
        this.dataset = {};
        this.value = '';
        this.checked = false;
        this.disabled = false;
        this._text = '';
        this.classList = {
            add: (...names) => this.setClasses([...this.classes(), ...names]),
            remove: (...names) => this.setClasses(this.classes().filter(name => !names.includes(name))),
            contains: name => this.classes().includes(name),
            toggle: (name, force) => {
                const add = force === undefined ? !this.classes().includes(name) : force;
                add ? this.classList.add(name) : this.classList.remove(name);
                return add;
            }
        };
    }
    classes() { return this.className.split(/\s+/).filter(Boolean); }
    setClasses(names) { this.className = [...new Set(names)].join(' '); }
    set textContent(value) { this._text = String(value); this.children = []; }
    get textContent() { return this._text + this.children.map(child => child.textContent).join(''); }
    set innerHTML(value) { this._text = String(value); this.children = []; }
    appendChild(child) { this.children.push(child); return child; }
    get options() { return this.children; }
    add(child) { this.appendChild(child); if (child.selected) this.value = child.value; }
    replaceChildren(...children) { this._text = ''; this.children = children; }
    setAttribute(name, value) { this[name] = value; }
    getAttribute(name) { return this[name] ?? null; }
    querySelectorAll() { return []; }
    focus() { this.focused = true; }
    select() { this.selected = true; }
}

function setup(responses = []) {
    const elements = new Map();
    const get = id => {
        if (!elements.has(id)) elements.set(id, new Element());
        return elements.get(id);
    };
    const requests = [];
    const storage = new Map();
    const session = new Map();
    const context = vm.createContext({
        document: {
            getElementById: get, createElement: tagName => new Element(tagName),
            createTextNode: txt => ({ textContent: String(txt) }),
            querySelectorAll: () => [], querySelector: () => null
        },
        Option: function(text, value, defaultSelected, selected) {
            const option = new Element('option');
            option.textContent = text;
            option.value = value;
            option.selected = selected;
            return option;
        },
        localStorage: { getItem: key => storage.get(key) ?? null, setItem: (key, value) => storage.set(key, value) },
        sessionStorage: {
            getItem: key => session.get(key) ?? null,
            setItem: (key, value) => session.set(key, String(value)),
            removeItem: key => session.delete(key)
        },
        console: { error: () => {} },
        window: { location: { origin: 'http://127.0.0.1:8080' } },
        fetch: async (url, options) => {
            requests.push({ url, options });
            let response = responses.shift();
            if (typeof response === 'function') response = await response(options);
            if (response instanceof Error) throw response;
            if (!response) throw new Error('Unexpected fetch');
            const status = response.status || 200;
            return {
                status,
                ok: status >= 200 && status < 300,
                headers: response.headers,
                body: response.body,
                text: async () => response.raw ?? JSON.stringify(response.data)
            };
        },
        setTimeout: () => {},
        confirm: () => true,
        navigator: { clipboard: { writeText: async () => {} } },
        TextDecoder,
        AbortController,
        alert: message => { throw new Error(`Unexpected alert: ${message}`); }
    });
    vm.runInContext(app, context);
    get('rawInput').value = '禁止删除订单；金额 > 50 元时审批。';
    for (const id of ['authBanner', 'candidateBadge', 'statsBadge', 'latencySlaBadge', 'cacheBadge', 'auditBox', 'invariantCapsules', 'logsError', 'dryRunBanner', 'proxyQuickstartPanel', 'stopBtn', 'compileProgressBar', 'operatorBar', 'routePreviewBadge', 'historyPanel', 'forceDeepBtn', 'toggleDiffViewBtn', 'diffCompareView', 'promptInsightBar']) {
        get(id).className = 'hidden';
    }
    return { context, get, requests, storage, session };
}

function validation(status, method = 'llm_compare', issues = []) {
    return { status, method, issues, policy_version: 'semantic-gate-v2' };
}

function result(overrides = {}) {
    return {
        compiled: '禁止删除订单；金额 > 50 元时审批。',
        validation: validation('passed'), cache_hit: true,
        stats: { original_tokens: 100, compiled_tokens: 70, measurement_kind: 'estimated',
            measurement_source: 'heuristic-v2', measurement_scope: 'text',
            measurement_encoding: 'estimate', measurement_version: '2',
            compression_ratio: '实测节省 99%' }, ...overrides
    };
}

test('legacy PASS text and matching symbols cannot manufacture a validation pass', async () => {
    const { context, get } = setup([{ data: result({ validation: undefined,
        compiled: '50 !', audit: '[PASS] 100% 合格' }) }]);
    await context.runCompile();
    assert.equal(get('invariantCapsules').dataset.validationStatus, 'not_run');
    assert.match(get('invariantCapsules').textContent, /未校验/);
    assert.equal(get('invariantCapsules').children.some(e => e.className === 'inv-pill-ok'), false);
    assert.doesNotMatch(get('auditBox').textContent, /100%|PASS/);
});

test('a reported pass identifies its method and all token savings remain estimated', async () => {
    const { context, get, requests } = setup([{ data: result() }]);
    get('verifyCheck').checked = true;
    const source = '  keep exact whitespace\n\n  ';
    get('rawInput').value = source;
    await context.runCompile();
    assert.equal(JSON.parse(requests[0].options.body).text, source);
    assert.equal(get('invariantCapsules').dataset.validationStatus, 'passed');
    assert.match(get('invariantCapsules').textContent, /模型对照通过/);
    assert.match(get('statsBadge').textContent, /估算 100→70/);
    assert.match(get('statsBadge').textContent, /估算减少 30\.0%/);
    assert.doesNotMatch(get('statsBadge').textContent, /实测|99%/);
    assert.equal(get('copyBtn').disabled, false);
});

test('starting a new request clears prior success; HTTP 422 shows a failed candidate for inspection and copying', async () => {
    let resolve;
    const delayed = new Promise(done => { resolve = done; });
    const { context, get } = setup([{ data: result() }, () => delayed]);
    get('verifyCheck').checked = true;
    await context.runCompile();
    const pending = context.runCompile();
    assert.equal(get('dslOutput').value, '');
    assert.equal(get('copyBtn').disabled, true);
    assert.equal(get('statsBadge').classList.contains('hidden'), true);
    assert.equal(get('cacheBadge').classList.contains('hidden'), true);
    assert.equal(get('invariantCapsules').dataset.validationStatus, undefined);
    const candidate = '  订单状态→待确认\n';
    resolve({ status: 422, data: result({ compiled: candidate, cache_hit: false, detail: '候选未通过',
        validation: validation('failed', 'local_checks', ['缺失订单字段']) }) });
    await pending;
    assert.equal(get('dslOutput').value, candidate);
    assert.equal(get('dslOutput').dataset.candidateStatus, 'failed');
    assert.equal(get('copyBtn').disabled, false);
    assert.equal(get('copyBtn').textContent, '复制未通过候选');
    assert.match(get('candidateBadge').textContent, /未通过候选.*仅供检查/);
    assert.equal(get('candidateBadge').classList.contains('inv-pill-fail'), true);
    assert.match(get('statsBadge').textContent, /估算 100→70/);
    assert.equal(get('statsBadge').classList.contains('hidden'), false);
    assert.equal(get('cacheBadge').classList.contains('hidden'), true);
    assert.equal(get('invariantCapsules').dataset.validationStatus, 'failed');
    assert.match(get('auditBox').textContent, /缺失订单字段/);
    assert.equal(get('auditBox').classList.contains('is-passed'), false);
    let resetLabel, copied;
    context.setTimeout = callback => { resetLabel = callback; };
    context.navigator.clipboard.writeText = async text => { copied = text; };
    await context.copyResult();
    assert.equal(copied, candidate);
    assert.equal(get('copyBtn').textContent, '已复制候选');
    assert.equal(get('invariantCapsules').dataset.validationStatus, 'failed');
    assert.equal(get('candidateBadge').classList.contains('inv-pill-fail'), true);
    resetLabel();
    assert.equal(get('copyBtn').textContent, '复制未通过候选');
});

test('audit service errors retain the current candidate and diagnostics without presenting acceptance', async () => {
    const candidate = '<script>alert("candidate")</script>\n金额>50→审批';
    const { context, get } = setup([{ status: 502, data: result({ compiled: candidate, cache_hit: false,
        detail: '审计服务不可用', validation: validation('error', 'llm_compare', ['上游超时']) }) }]);
    get('verifyCheck').checked = true;
    await context.runCompile();
    assert.equal(get('dslOutput').value, candidate);
    assert.equal(get('dslOutput').dataset.candidateStatus, 'error');
    assert.equal(get('copyBtn').textContent, '复制未验收候选');
    assert.equal(get('copyBtn').disabled, false);
    assert.match(get('candidateBadge').textContent, /未验收候选.*仅供检查/);
    assert.equal(get('candidateBadge').classList.contains('inv-pill-fail'), true);
    assert.equal(get('invariantCapsules').dataset.validationStatus, 'error');
    assert.match(get('auditBox').textContent, /上游超时/);
    assert.match(get('auditBox').textContent, /审计服务不可用/);
    assert.equal(get('auditBox').classList.contains('is-passed'), false);
    assert.match(get('statsBadge').textContent, /估算 100→70/);
});

test('candidate failures mentioning API Key must not obscure the candidate with a configuration dialog', async () => {
    const literalIssue = '未保留技术字面量: "API Key"';
    const readerIssue = '当前配置方案 [reader] 未设置 API Key';
    const readerError = blindValidation('error');
    readerError.issues = [readerIssue];
    readerError.stages[1].status = 'error';
    readerError.stages[1].issues = [readerIssue];
    readerError.stages[2].status = 'not_run';
    for (const tc of [
        { status: 422, detail: `[语义门禁拦截] ${literalIssue}`, validation: validation('failed', 'local_checks', [literalIssue]) },
        { status: 502, detail: readerIssue, validation: readerError }
    ]) {
        const { context, get } = setup([{ data: configFixture() }, { status: tc.status, data: result({
            compiled: '保留配置字段', detail: tc.detail, validation: tc.validation }) }]);
        await context.loadInitConfig();
        get('verifyCheck').checked = true;
        get('validationModeSelect').value = tc.validation.method === 'blind_read' ? 'blind' : 'compare';
        get('configModal').className = 'hidden';
        get('rawInput').value = '请逐字保留字符串 "API Key"。';
        await context.runCompile();
        assert.equal(get('dslOutput').value, '保留配置字段');
        assert.equal(get('invariantCapsules').dataset.validationStatus, tc.validation.status);
        assert.ok(get('auditBox').textContent.includes(tc.detail));
        assert.equal(get('configModal').classList.contains('hidden'), true);
        if (tc.validation.method === 'blind_read') {
            assert.match(get('auditBox').textContent, /独立阅读器：异常/);
            assert.match(get('auditBox').textContent, /原文对照：未执行/);
        }
    }
});

test('a local missing-key error without a candidate still opens model configuration', async () => {
    const { context, get } = setup([{ data: configFixture({ has_api_key: false }) }, {
        status: 400, data: { detail: '当前配置方案 [compiler] 未设置 API Key' }
    }]);
    await context.loadInitConfig();
    get('verifyCheck').checked = true;
    get('configModal').className = 'hidden';
    await context.runCompile();
    assert.equal(get('dslOutput').value, '');
    assert.equal(get('copyBtn').disabled, true);
    assert.equal(get('invariantCapsules').dataset.validationStatus, 'error');
    assert.equal(get('configModal').classList.contains('hidden'), false);
    assert.equal(get('cfgProfileName').value, 'compiler');
});

test('error responses cannot manufacture acceptance or display absent or invalid token counts', async () => {
    for (const stats of [undefined, null, {}, { original_tokens: 100, compiled_tokens: -1 },
        { original_tokens: '100', compiled_tokens: 70 }, { original_tokens: 100.5, compiled_tokens: 70 },
        { original_tokens: 0, compiled_tokens: 0, measurement_kind: '', measurement_scope: '',
            measurement_encoding: '', measurement_source: '', measurement_version: '', compression_ratio: '' }]) {
        const { context, get } = setup([{ status: 502, data: result({ compiled: '当前未验收候选', stats,
            detail: '请求异常但错误地携带通过状态', validation: validation('passed') }) }]);
        get('verifyCheck').checked = true;
        await context.runCompile();
        assert.equal(get('dslOutput').value, '当前未验收候选');
        assert.equal(get('copyBtn').disabled, false);
        assert.equal(get('invariantCapsules').dataset.validationStatus, 'error');
        assert.equal(get('invariantCapsules').children.some(e => e.className === 'inv-pill-ok'), false);
        assert.equal(get('statsBadge').classList.contains('hidden'), true);
        assert.doesNotMatch(get('statsBadge').textContent, /→|减少|增加/);
    }
});

test('HTTP 502 and non-JSON errors cannot retain successful validation', async () => {
    const { context, get } = setup([{ data: result() }, { status: 502,
        data: { detail: '审计服务不可用', validation: validation('error', 'llm_compare', ['上游超时']) } },
    { status: 502, raw: '<html>Bad Gateway</html>' }]);
    await context.runCompile();
    await context.runCompile();
    assert.equal(get('invariantCapsules').dataset.validationStatus, 'error');
    assert.match(get('auditBox').textContent, /上游超时/);
    assert.equal(get('dslOutput').value, '');
    assert.equal(get('copyBtn').disabled, true);
    assert.equal(get('candidateBadge').classList.contains('hidden'), true);
    assert.equal(get('statsBadge').classList.contains('hidden'), true);
    await context.runCompile();
    assert.equal(get('invariantCapsules').dataset.validationStatus, 'error');
    assert.match(get('auditBox').textContent, /HTTP 502/);
    assert.equal(get('dslOutput').value, '');
    assert.equal(get('copyBtn').disabled, true);
});

test('errors without a valid current candidate clear a preceding failed candidate and its copy state', async () => {
    for (const compiled of [undefined, null, '', '   \n', 123]) {
        const { context, get } = setup([
            { status: 422, data: result({ compiled: '上一轮失败候选',
                validation: validation('failed', 'local_checks', ['上一轮缺失字段']) }) },
            { status: 422, data: { compiled, detail: '本次生成未返回候选',
                validation: validation('failed', 'local_checks', ['本次没有候选']) } }
        ]);
        get('verifyCheck').checked = true;
        await context.runCompile();
        assert.equal(get('dslOutput').value, '上一轮失败候选');
        await context.runCompile();
        assert.equal(get('dslOutput').value, '');
        assert.equal(get('dslOutput').dataset.candidateStatus, undefined);
        assert.equal(get('copyBtn').disabled, true);
        assert.equal(get('candidateBadge').classList.contains('hidden'), true);
        assert.equal(get('statsBadge').classList.contains('hidden'), true);
        assert.equal(get('cacheBadge').classList.contains('hidden'), true);
        assert.equal(get('invariantCapsules').dataset.validationStatus, 'failed');
        assert.match(get('auditBox').textContent, /本次没有候选/);
        assert.doesNotMatch(get('auditBox').textContent, /上一轮/);
    }
});

test('editing the source clears the previous candidate, counts, validation and copy state', async () => {
    for (const response of [{ data: result() }, { status: 422, data: result({
        validation: validation('failed', 'local_checks', ['缺少字段']) }) }]) {
        const { context, get } = setup([response]);
        get('verifyCheck').checked = true;
        await context.runCompile();
        assert.equal(get('dslOutput').value, result().compiled);
        assert.equal(get('copyBtn').disabled, false);
        get('rawInput').value = '允许删除订单，不需要审批。';
        context.updateInputCount();
        assert.equal(get('dslOutput').value, '');
        assert.equal(get('dslOutput').dataset.candidateStatus, undefined);
        assert.equal(get('candidateBadge').classList.contains('hidden'), true);
        assert.equal(get('statsBadge').classList.contains('hidden'), true);
        assert.equal(get('cacheBadge').classList.contains('hidden'), true);
        assert.equal(get('copyBtn').disabled, true);
        assert.equal(get('invariantCapsules').dataset.validationStatus, 'not_run');
        assert.match(get('auditBox').textContent, /原文已更改，请重新编译/);
    }
});

test('responses and errors for an edited source cannot become the current result', async () => {
    for (const response of [
        { data: result() },
        { status: 422, data: result({ compiled: '旧原文候选', detail: '旧原文校验失败', validation: validation('failed', 'local_checks', ['旧原文缺失字段']) }) },
        { status: 502, data: result({ compiled: '旧原文候选', detail: '旧请求超时', validation: validation('error', 'llm_compare', ['旧请求异常']) }) }
    ]) {
        let resolve;
        const delayed = new Promise(done => { resolve = done; });
        const { context, get, requests } = setup([() => delayed]);
        get('verifyCheck').checked = true;
        const submitted = get('rawInput').value;
        const pending = context.runCompile();
        get('rawInput').value = '允许删除订单，不需要审批。';
        context.updateInputCount();
        resolve(response);
        await pending;
        assert.equal(JSON.parse(requests[0].options.body).text, submitted);
        assert.equal(get('dslOutput').value, '');
        assert.equal(get('copyBtn').disabled, true);
        assert.equal(get('statsBadge').classList.contains('hidden'), true);
        assert.equal(get('invariantCapsules').dataset.validationStatus, 'not_run');
        assert.match(get('auditBox').textContent, /原文已更改，请重新编译/);
        assert.doesNotMatch(get('auditBox').textContent, /旧原文|旧请求/);
        assert.equal(get('runBtn').disabled, false);
        assert.equal(get('forceBtn').disabled, false);
    }
});

test('a late error candidate cannot overwrite a newer request or restore its buttons early', async () => {
    for (const changedSource of [false, true]) {
        for (const oldFinishesFirst of [false, true]) {
            let resolveOld, resolveNew;
            const oldResponse = new Promise(resolve => { resolveOld = resolve; });
            const newResponse = new Promise(resolve => { resolveNew = resolve; });
            const { context, get } = setup([() => oldResponse, () => newResponse]);
            get('verifyCheck').checked = true;
            const oldRequest = context.runCompile();
            if (changedSource) {
                get('rawInput').value = '新的原文';
                context.updateInputCount();
            }
            const newRequest = context.runCompile();
            const oldError = { status: 422, data: result({ compiled: '旧请求的失败候选', detail: '旧请求拒绝',
                validation: validation('failed', 'local_checks', ['旧请求缺少规则']) }) };
            if (oldFinishesFirst) {
                resolveOld(oldError);
                await oldRequest;
                assert.equal(get('dslOutput').value, '');
                assert.equal(get('runBtn').disabled, true);
                assert.equal(get('forceBtn').disabled, true);
                assert.equal(get('invariantCapsules').dataset.validationStatus, undefined);
            }
            resolveNew({ data: result({ compiled: '当前请求的候选' }) });
            await newRequest;
            if (!oldFinishesFirst) {
                resolveOld(oldError);
                await oldRequest;
            }
            assert.equal(get('dslOutput').value, '当前请求的候选');
            assert.equal(get('copyBtn').disabled, false);
            assert.equal(get('copyBtn').textContent, '复制结果');
            assert.equal(get('invariantCapsules').dataset.validationStatus, 'passed');
            assert.doesNotMatch(get('auditBox').textContent, /旧请求|已更改/);
            assert.equal(get('runBtn').disabled, false);
            assert.equal(get('forceBtn').disabled, false);
        }
    }
});

test('changed compile options and domains invalidate completed and in-flight results', async () => {
    const changes = [
        ['encoding', get => { get('tokenEncodingSelect').value = 'o200k_base'; }],
        ['validation mode', get => { get('validationModeSelect').value = 'compare'; }],
        ['reader', get => { get('readerProfileSelect').value = 'profile:reader'; }],
        ['strict gate', get => { get('verifyCheck').checked = false; }],
        ['domain', get => {
            const input = get('domainChoices').children[1].children[0];
            input.checked = true;
            input.onchange();
        }]
    ];
    for (const [name, change] of changes) {
        for (const inFlight of [false, true]) {
            let resolve;
            const delayed = new Promise(done => { resolve = done; });
            const { context, get, requests } = setup([
                { data: configFixture() },
                { data: domainPayload([domainPack('common'), domainPack('api-contract')]) },
                inFlight ? () => delayed : { data: result({ validation: blindValidation() }) }
            ]);
            await context.loadInitConfig();
            await context.loadDomainPacks();
            get('verifyCheck').checked = true;
            get('validationModeSelect').value = 'blind';
            const pending = context.runCompile();
            if (!inFlight) await pending;
            change(get);
            context.updateCompileOptionsHint();
            assert.equal(get('invariantCapsules').dataset.validationStatus, 'not_run', name);
            if (inFlight) {
                resolve({ status: 422, data: result({ compiled: '旧设置的失败候选',
                    validation: validation('failed', 'local_checks', ['旧设置下未通过']) }) });
                await pending;
            }
            assert.equal(JSON.parse(requests[2].options.body).profile, 'compiler');
            assert.equal(get('dslOutput').value, '', name);
            assert.equal(get('statsBadge').classList.contains('hidden'), true, name);
            assert.equal(get('copyBtn').disabled, true, name);
            assert.equal(get('invariantCapsules').dataset.validationStatus, 'not_run', name);
            assert.match(get('auditBox').textContent, /设置已更改，请重新编译/, name);
            assert.equal(get('runBtn').disabled, false, name);
        }
    }
});

test('profile switching pins each compile request and ignores a late old-profile error', async () => {
    let resolveCompile, resolveSwitch;
    const delayedCompile = new Promise(done => { resolveCompile = done; });
    const delayedSwitch = new Promise(done => { resolveSwitch = done; });
    const config = configFixture();
    config.profiles.reader.token_encoding = 'cl100k_base';
    const switched = structuredClone(config);
    switched.active_profile = 'reader';
    const { context, get, requests } = setup([
        { data: config }, () => delayedCompile, () => delayedSwitch,
        { data: result() }, { data: switched }
    ]);
    await context.loadInitConfig();
    get('verifyCheck').checked = true;
    const compiling = context.runCompile();
    const switching = context.quickSwitchProfile('reader');
    resolveCompile({ status: 502, data: result({ compiled: '旧方案候选', detail: '旧方案超时',
        validation: validation('error', 'llm_compare', ['旧方案异常']) }) });
    await compiling;
    assert.equal(JSON.parse(requests[1].options.body).profile, 'compiler');
    assert.equal(get('dslOutput').value, '');
    assert.equal(get('invariantCapsules').dataset.validationStatus, 'not_run');
    assert.doesNotMatch(get('auditBox').textContent, /旧方案/);
    await context.runCompile();
    const nextRequest = JSON.parse(requests[3].options.body);
    assert.equal(nextRequest.profile, 'reader');
    assert.equal(nextRequest.token_encoding, 'cl100k_base');
    resolveSwitch({ data: { success: true } });
    await switching;
    assert.equal(get('headerProfileSelect').value, 'reader');
});

test('copy reports success only after the exact result reaches the clipboard', async () => {
    const { context, get } = setup();
    const text = '  保留空格\n\n和换行\n';
    get('dslOutput').value = text;
    let resolve, copied, resetLabel;
    context.navigator.clipboard.writeText = value => {
        copied = value;
        return new Promise(done => { resolve = done; });
    };
    context.setTimeout = callback => { resetLabel = callback; };
    const pending = context.copyResult();
    assert.equal(copied, text);
    assert.equal(get('copyBtn').textContent, '复制中...');
    assert.equal(get('copyBtn').disabled, true);
    resolve();
    await pending;
    assert.equal(get('copyBtn').textContent, '已复制');
    assert.equal(get('copyBtn').disabled, false);
    resetLabel();
    assert.equal(get('copyBtn').textContent, '复制结果');
});

test('clipboard denial or absence preserves and selects the result for manual copying', async () => {
    for (const clipboard of [undefined, { writeText: async () => { throw new Error('NotAllowedError'); } }]) {
        const { context, get } = setup();
        const text = '  可手动复制的结果\n';
        get('dslOutput').value = text;
        context.navigator.clipboard = clipboard;
        await context.copyResult();
        assert.equal(get('dslOutput').value, text);
        assert.equal(get('dslOutput').focused, true);
        assert.equal(get('dslOutput').selected, true);
        assert.equal(get('copyBtn').textContent, '复制失败，请手动复制');
        assert.equal(get('copyBtn').disabled, false);
        context.navigator.clipboard = { writeText: async value => { assert.equal(value, text); } };
        await context.copyResult();
        assert.equal(get('copyBtn').textContent, '已复制');
    }
});

test('a late clipboard result or timer cannot relabel a newer compile result', async () => {
    const { context, get } = setup([{ data: result() }, { data: result({ compiled: '新候选' }) }]);
    get('verifyCheck').checked = true;
    await context.runCompile();
    let resolve;
    context.navigator.clipboard.writeText = () => new Promise(done => { resolve = done; });
    const pending = context.copyResult();
    await context.runCompile();
    resolve();
    await pending;
    assert.equal(get('dslOutput').value, '新候选');
    assert.equal(get('copyBtn').disabled, false);
    assert.equal(get('copyBtn').textContent, '复制结果');

    let resetLabel;
    context.navigator.clipboard.writeText = async () => {};
    context.setTimeout = callback => { resetLabel = callback; };
    await context.copyResult();
    context.resetCompileResult();
    get('copyBtn').textContent = '新操作';
    resetLabel();
    assert.equal(get('copyBtn').textContent, '新操作');
});

test('strict mode preserves candidates with incomplete, malformed, and contradictory validation as unaccepted', async () => {
    const { context, get } = setup([
        { data: result({ validation: undefined }) },
        { data: result({ validation: validation('passed', 'local_checks') }) },
        { data: result({ validation: validation('passed', 'none') }) },
        { data: result({ validation: validation('passed', 'llm_compare', ['missing constraint']) }) }
    ]);
    get('verifyCheck').checked = true;
    for (let i = 0; i < 4; i++) {
        await context.runCompile();
        assert.equal(get('dslOutput').value, result().compiled);
        assert.equal(get('copyBtn').disabled, false);
        assert.equal(get('copyBtn').textContent, '复制未验收候选');
        assert.match(get('candidateBadge').textContent, /未验收候选.*仅供检查/);
        assert.notEqual(get('invariantCapsules').dataset.validationStatus, 'passed');
        assert.equal(get('auditBox').classList.contains('is-passed'), false);
    }
});

test('non-strict failed candidates remain visibly failed even when numbers and negation occur', async () => {
    const { context, get } = setup([{ data: result({ compiled: '50 !',
        validation: validation('failed', 'llm_compare', ['丢失删除禁止项']) }) }]);
    await context.runCompile();
    assert.equal(get('dslOutput').value, '50 !');
    assert.equal(get('copyBtn').textContent, '复制未通过候选');
    assert.equal(get('invariantCapsules').dataset.validationStatus, 'failed');
    assert.equal(get('invariantCapsules').children.some(e => e.className === 'inv-pill-ok'), false);
    assert.match(get('auditBox').textContent, /丢失删除禁止项/);
});

test('upstream usage remains a whole-request count, never an inferred actual saving', () => {
    const { context } = setup();
    const legacy = context.formatProxyUsage({ real_prompt_tokens: 80, real_billing_ratio: '实测节省 99%' });
    assert.equal(legacy, '上游实际输入 80 tok（整次请求）');
    const current = context.formatProxyUsage({ real_prompt_tokens: 80,
        real_billing_ratio: '上游实际输入 80 tok（整次请求）；文本估算 100→60 tok' });
    assert.match(current, /已检查文本估算 100→60 tok/);
    assert.doesNotMatch(current, /实测|节省/);
    assert.equal(context.formatProxyUsage({ real_billing_ratio: '实测节省 99%' }), '');
    assert.match(context.formatTokenMeasurement({ original_tokens: 10, compiled_tokens: 6 }).text, /未确认计量来源/);
});

test('proxy decisions and reasons are rendered as text, and refresh errors are visible', async () => {
    const payload = { logs: [{ id: 'one', timestamp: '10:00:00', protocol: 'openai',
        decision: 'kept_original', reason: '候选未减少估算 Token', role: '<img src=x onerror=alert(1)>',
        original: 'source', compiled: 'source', real_prompt_tokens: 42,
        real_billing_ratio: '实测节省 99%' }] };
    const { context, get } = setup([{ data: payload }, new Error('offline')]);
    await context.loadLogs();
    assert.match(get('logsContainer').textContent, /已保留原文/);
    assert.match(get('logsContainer').textContent, /候选未减少估算 Token/);
    assert.match(get('logsContainer').textContent, /实际发送：原文/);
    assert.doesNotMatch(get('logsContainer').textContent, /实测节省/);
    await context.loadLogs();
    assert.equal(get('logsError').classList.contains('hidden'), false);
    assert.match(get('logsError').textContent, /offline.*当前记录可能过期/);
});

function blindValidation(status = 'passed') {
    return { status, method: 'blind_read', policy_version: 'semantic-blind-v1', issues: [], stages: [
        { name: 'local_checks', status: 'completed', policy_version: 'semantic-gate-v2', issues: [] },
        { name: 'reader', status: 'completed', model: 'reader-model', policy_version: 'blind-reader-v1', issues: [],
            duration_ms: 12, reading: { schema_version: 1, entities: ['订单'], relations: [], ambiguities: [] } },
        { name: 'comparator', status: 'passed', model: 'compiler-model', policy_version: 'blind-comparator-v1', issues: [], duration_ms: 16 }
    ] };
}

function configFixture(overrides = {}) {
    return { active_profile: 'compiler', profiles: {
        compiler: { name: 'compiler', model: 'qwen-test', base_url: 'http://127.0.0.1:9000/v1',
            has_api_key: true, token_encoding: 'estimate', validation_mode: 'compare', reader_profile: '', ...overrides },
        reader: { name: 'reader', model: 'reader-model', has_api_key: true, token_encoding: 'estimate', validation_mode: 'compare', reader_profile: '' }
    }, token_encodings: ['estimate', 'cl100k_base', 'o200k_base'] };
}

test('profile saves never preserve credentials in browser backups', async () => {
    for (const profileName of ['compiler', 'fresh']) {
        const saved = configFixture();
        if (profileName === 'fresh') {
            saved.profiles.fresh = { ...saved.profiles.compiler, name: 'fresh', has_api_key: false };
            saved.active_profile = 'fresh';
        }
        const { context, get, requests, storage } = setup([
            { data: configFixture() }, { data: { success: true } }, { data: saved }
        ]);
        storage.set('babel_dsl_backup_v2', JSON.stringify({ profile_name: 'compiler', api_key: 'fixture-old-key' }));
        await context.loadInitConfig();
        get('cfgProfileName').value = profileName;
        get('cfgApiKey').value = profileName === 'compiler' ? 'fixture-new-key' : '';
        await context.saveProfileConfig();
        const request = JSON.parse(requests[1].options.body);
        assert.equal(request.profile_name, profileName);
        assert.equal(request.api_key, profileName === 'compiler' ? 'fixture-new-key' : '');
        const backup = JSON.parse(storage.get('babel_dsl_backup_v2'));
        assert.equal(backup.profile_name, profileName);
        assert.equal(Object.hasOwn(backup, 'api_key'), false);
        assert.doesNotMatch(storage.get('babel_dsl_backup_v2'), /fixture-(?:old|new)-key/);
        assert.equal(requests.length, 3, 'saving a new blank-key profile must not trigger backup key restoration');
        assert.equal(get('headerProfileSelect').value, profileName);
    }
});

test('legacy browser credentials are removed and cannot restore or redirect a profile', async () => {
    for (const active of ['compiler', 'reader']) {
        const config = configFixture();
        config.active_profile = active;
        config.profiles[active].has_api_key = false;
        const { context, get, requests, storage } = setup([{ data: config }]);
        storage.set('babel_dsl_backup_v2', JSON.stringify({
            profile_name: 'compiler', api_key: 'fixture-old-key', base_url: 'https://untrusted.invalid'
        }));
        await context.loadInitConfig();
        assert.equal(requests.length, 1, 'browser state must not write server configuration');
        assert.equal(get('headerProfileSelect').value, active);
        assert.match(get('headerModelBadge').textContent, /缺Key/);
        assert.equal(Object.hasOwn(JSON.parse(storage.get('babel_dsl_backup_v2')), 'api_key'), false);
    }
});

test('malformed browser backup cannot prevent loading server configuration', async () => {
    const { context, get, requests, storage } = setup([{ data: configFixture() }]);
    storage.set('babel_dsl_backup_v2', '{invalid');
    await context.loadInitConfig();
    assert.equal(requests.length, 1);
    assert.equal(get('headerProfileSelect').value, 'compiler');
});

test('clearing logs uses the protected JSON request boundary', async () => {
    const { context, requests } = setup([{ data: { status: 'cleared' } }, { data: { logs: [] } }]);
    await context.clearLogs();
    assert.equal(requests[0].options.method, 'DELETE');
    assert.equal(requests[0].options.headers['Content-Type'], 'application/json');
});

test('connection tests use the same default profile name as saving a blank-name form', async () => {
    const { context, get, requests } = setup([
        { data: configFixture() }, { data: { ok: false, detail: 'missing key' } }
    ]);
    await context.loadInitConfig();
    get('cfgProfileName').value = '  ';
    get('cfgApiKey').value = '';
    await context.testModelConnection();
    const request = JSON.parse(requests[1].options.body);
    assert.equal(request.profile_name, 'default');
    assert.equal(request.api_key, '');
    assert.match(get('cfgTestResult').textContent, /missing key/);
});

test('model request URLs retain custom paths, trailing slashes and queries when loaded, tested and saved', async () => {
    for (const url of [
        'http://127.0.0.1:9000/v1',
        'https://gateway.example/custom/compile/',
        'https://gateway.example/custom/compile/?api-version=2025-01-01&route=%2Fv1%2F'
    ]) {
        const config = configFixture({ base_url: url });
        const { context, get, requests, storage } = setup([
            { data: config }, { data: { ok: true, detail: 'connected', target_url: url } },
            { data: { success: true } }, { data: config }
        ]);
        await context.loadInitConfig();
        assert.equal(get('cfgBaseUrl').value, url);
        assert.match(get('cfgTestResult').textContent, /\/v1 基址自动补 \/chat\/completions/);
        get('cfgBaseUrl').value = `  ${url}  `;
        await context.testModelConnection();
        assert.equal(JSON.parse(requests[1].options.body).base_url, url);
        await context.saveProfileConfig();
        assert.equal(JSON.parse(requests[2].options.body).base_url, url);
        assert.equal(Object.hasOwn(JSON.parse(storage.get('babel_dsl_backup_v2')), 'base_url'), false);
        assert.equal(get('cfgBaseUrl').value, url);
    }
});

test('provider buttons explicitly fill complete request endpoints without a general URL suffix rule', () => {
    const endpoints = new Map([
        ['deepseek', 'https://api.deepseek.com/chat/completions'],
        ['openai', 'https://api.openai.com/v1/chat/completions'],
        ['openrouter', 'https://openrouter.ai/api/v1/chat/completions'],
        ['ollama', 'http://127.0.0.1:11434/v1/chat/completions']
    ]);
    const handlers = [...html.matchAll(/onclick="(applyPreset\([^"\n]+\))"/g)].map(match => match[1]);
    assert.equal(handlers.length, endpoints.size);
    const { context, get } = setup();
    for (const handler of handlers) {
        vm.runInContext(handler, context);
        const name = get('cfgProfileName').value;
        assert.equal(get('cfgBaseUrl').value, endpoints.get(name), name);
        endpoints.delete(name);
    }
    assert.equal(endpoints.size, 0);
    context.applyPreset('custom', 'https://gateway.example/my-route/?a=1', 'custom-model');
    assert.equal(get('cfgBaseUrl').value, 'https://gateway.example/my-route/?a=1');
    assert.doesNotMatch(html, /末尾请带|中转站通常需要带|探测 \/chat\/completions/);
    assert.match(html, /上游服务基址（透明代理转发）/);
    assert.match(html, /OpenAI 留空复用编译请求 URL；Anthropic 需填写/);
    assert.doesNotMatch(html, /留空则默认转发至上方 Base URL/);
});

test('profile token encoding and independent reader choices load, save, and persist', async () => {
    const saved = configFixture({ token_encoding: 'o200k_base', validation_mode: 'blind', reader_profile: 'reader' });
    const { context, get, requests, storage } = setup([
        { data: configFixture() }, { data: { success: true } }, { data: saved }
    ]);
    await context.loadInitConfig();
    assert.equal(get('cfgTokenEncoding').value, 'estimate');
    assert.equal(get('cfgModel').value, 'qwen-test');
    assert.equal(get('cfgReaderProfile').options.some(option => option.value === 'reader'), true);
    get('cfgTokenEncoding').value = 'o200k_base';
    get('cfgValidationMode').value = 'blind';
    get('cfgReaderProfile').value = 'reader';
    context.updateConfigValidationHint();
    assert.equal(get('cfgReaderProfile').disabled, false);
    assert.match(get('cfgValidationHint').textContent, /增加一次阅读器调用/);
    await context.saveProfileConfig();
    const body = JSON.parse(requests[1].options.body);
    assert.equal(body.token_encoding, 'o200k_base');
    assert.equal(body.validation_mode, 'blind');
    assert.equal(body.reader_profile, 'reader');
    const backup = JSON.parse(storage.get('babel_dsl_backup_v2'));
    assert.equal(backup.reader_profile, 'reader');
    assert.equal(backup.token_encoding, 'o200k_base');
    assert.equal(backup.validation_mode, 'blind');
    assert.equal(get('cfgReaderProfile').value, 'reader');
    assert.equal(context.selectedCompileOptions().effective_reader, 'reader');
});

test('compile overrides preserve encoding and omitted versus same-profile reader semantics', async () => {
    const { context, get, requests } = setup([
        { data: configFixture({ token_encoding: 'cl100k_base', validation_mode: 'blind', reader_profile: 'reader' }) },
        { data: result({ validation: blindValidation() }) }, { data: result() },
        { data: result({ validation: blindValidation() }) }
    ]);
    await context.loadInitConfig();
    get('verifyCheck').checked = true;
    await context.runCompile();
    const inherited = JSON.parse(requests[1].options.body);
    assert.equal(inherited.token_encoding, 'cl100k_base');
    assert.equal(inherited.validation_mode, 'blind');
    assert.equal(Object.hasOwn(inherited, 'reader_profile'), false);

    get('tokenEncodingSelect').value = 'estimate';
    get('validationModeSelect').value = 'compare';
    get('readerProfileSelect').value = 'same';
    await context.runCompile();
    const same = JSON.parse(requests[2].options.body);
    assert.equal(same.token_encoding, 'estimate');
    assert.equal(same.validation_mode, 'compare');
    assert.equal(same.reader_profile, '');
    assert.equal(get('invariantCapsules').dataset.validationStatus, 'passed');

    get('tokenEncodingSelect').value = 'o200k_base';
    get('validationModeSelect').value = 'blind';
    get('readerProfileSelect').value = 'profile:reader';
    await context.runCompile();
    const named = JSON.parse(requests[3].options.body);
    assert.equal(named.token_encoding, 'o200k_base');
    assert.equal(named.reader_profile, 'reader');
});

test('strict blind validation requires the correct method and both completed stages', async () => {
    const missingComparator = blindValidation();
    missingComparator.stages.pop();
    const readerOnly = blindValidation();
    readerOnly.stages[2].status = 'not_run';
    const contradictory = blindValidation();
    contradictory.stages[1].status = 'failed';
    contradictory.stages[1].issues = ['无法独立解释 A17'];
    const wrongPolicy = blindValidation();
    wrongPolicy.policy_version = 'semantic-gate-v2';
    const { context, get } = setup([
        validation('passed'), missingComparator, readerOnly, contradictory, wrongPolicy
    ].map(value => ({ data: result({ validation: value }) })));
    get('verifyCheck').checked = true;
    get('validationModeSelect').value = 'blind';
    for (let i = 0; i < 5; i++) {
        await context.runCompile();
        assert.equal(get('dslOutput').value, result().compiled);
        assert.equal(get('copyBtn').disabled, false);
        assert.equal(get('copyBtn').textContent, '复制未验收候选');
        assert.notEqual(get('invariantCapsules').dataset.validationStatus, 'passed');
    }
});

test('blind pass requires all three stages with the current policies and exact statuses', async () => {
    const cases = [];
    for (const name of ['local_checks', 'reader', 'comparator']) {
        const missing = blindValidation();
        missing.stages = missing.stages.filter(stage => stage.name !== name);
        cases.push({ name: `missing ${name}`, validation: missing });
        const stale = blindValidation();
        stale.stages.find(stage => stage.name === name).policy_version += '-old';
        cases.push({ name: `stale ${name}`, validation: stale });
        const incomplete = blindValidation();
        incomplete.stages.find(stage => stage.name === name).status = 'not_run';
        cases.push({ name: `incomplete ${name}`, validation: incomplete });
    }
    const { context, get } = setup(cases.map(tc => ({ data: result({ validation: tc.validation }) })));
    get('verifyCheck').checked = true;
    get('validationModeSelect').value = 'blind';
    for (const tc of cases) {
        await context.runCompile();
        assert.equal(get('dslOutput').value, result().compiled, tc.name);
        assert.equal(get('copyBtn').disabled, false, tc.name);
        assert.equal(get('copyBtn').textContent, '复制未验收候选', tc.name);
        assert.equal(get('invariantCapsules').dataset.validationStatus, 'error', tc.name);
        assert.equal(get('auditBox').classList.contains('is-passed'), false, tc.name);
    }
});

test('blind pass displays stage models with reading folded, and cannot pass compare mode', async () => {
    const { context, get } = setup([{ data: result({ validation: blindValidation() }) },
        { data: result({ validation: blindValidation() }) }]);
    get('verifyCheck').checked = true;
    get('validationModeSelect').value = 'blind';
    await context.runCompile();
    assert.equal(get('invariantCapsules').dataset.validationStatus, 'passed');
    assert.match(get('invariantCapsules').textContent, /独立盲读对照通过/);
    assert.match(get('auditBox').textContent, /独立阅读器：已完成 · reader-model/);
    assert.match(get('auditBox').textContent, /原文对照：通过 · compiler-model/);
    const details = get('auditBox').children.find(child => child.tagName === 'DETAILS');
    assert.ok(details);
    assert.ok(!details.open);
    get('validationModeSelect').value = 'compare';
    await context.runCompile();
    assert.equal(get('dslOutput').value, result().compiled);
    assert.equal(get('copyBtn').textContent, '复制未验收候选');
    assert.notEqual(get('invariantCapsules').dataset.validationStatus, 'passed');
});

test('unchecked strict validation stays unverified even if a prior blind pass is returned', async () => {
    const { context, get, requests } = setup([{ data: result({ validation: blindValidation() }) }]);
    get('validationModeSelect').value = 'blind';
    context.updateCompileOptionsHint();
    assert.equal(get('readerProfileSelect').disabled, true);
    assert.match(get('compileOptionsHint').textContent, /严格校验未开启/);
    await context.runCompile();
    assert.equal(JSON.parse(requests[0].options.body).strict_gate, false);
    assert.equal(get('invariantCapsules').dataset.validationStatus, 'not_run');
    assert.match(get('auditBox').textContent, /未开启严格校验/);
    assert.equal(get('auditBox').classList.contains('is-passed'), false);
});

test('reader service errors clear a preceding blind success and retain stage diagnostics', async () => {
    const failed = blindValidation('error');
    failed.issues = ['独立阅读服务异常'];
    failed.stages[1].status = 'error';
    failed.stages[1].issues = ['reader timeout'];
    failed.stages[2].status = 'not_run';
    const { context, get } = setup([{ data: result({ validation: blindValidation() }) },
        { status: 502, data: { detail: '阅读器超时', validation: failed } }]);
    get('verifyCheck').checked = true;
    get('validationModeSelect').value = 'blind';
    await context.runCompile();
    await context.runCompile();
    assert.equal(get('dslOutput').value, '');
    assert.equal(get('statsBadge').classList.contains('hidden'), true);
    assert.equal(get('invariantCapsules').dataset.validationStatus, 'error');
    assert.match(get('auditBox').textContent, /独立阅读器：异常/);
    assert.match(get('auditBox').textContent, /原文对照：未执行/);
});

test('exact measurements name their encoding, scope, library and version without billing claims', () => {
    const { context } = setup();
    const stats = { original_tokens: 30, compiled_tokens: 20, measurement_kind: 'exact',
        measurement_scope: 'text', measurement_source: 'tiktoken-go/tokenizer',
        measurement_encoding: 'o200k_base', measurement_version: 'v0.3.0' };
    const display = context.formatTokenMeasurement(stats);
    assert.match(display.text, /文本 Token 精确 \[o200k_base\] 30→20/);
    assert.match(display.text, /tiktoken-go\/tokenizer v0.3.0/);
    assert.match(display.title, /范围：text/);
    assert.match(display.title, /不代表.*账单/);
    assert.doesNotMatch(display.text, /估算|实测|账单/);
    for (const corrupt of [{ measurement_encoding: 'qwen' }, { measurement_version: '' }, { measurement_scope: 'request' }, { measurement_source: 'unknown' }]) {
        assert.match(context.formatTokenMeasurement({ ...stats, ...corrupt }).text, /未确认计量来源/);
    }
    const item = { ratio: '文本 Token（所选编码精确计数: o200k_base）30→20 (减少33.3%)',
        measurement_kind: 'exact', measurement_encoding: 'o200k_base', real_prompt_tokens: 80,
        real_billing_ratio: '上游实际输入 80 tok（整次请求）；已检查文本估算 50→40 tok' };
    assert.equal(context.formatProxyMeasurement(item), '文本精确 [o200k_base] 30→20 tok');
    assert.match(context.formatProxyUsage(item), /上游实际输入 80.*文本估算 50→40/);
    assert.doesNotMatch(context.formatProxyUsage(item), /精确|节省/);
});

function domainPack(name, source = 'builtin') {
    return { schema_version: 1, name, label: name === 'common' ? '公共逻辑' : 'API 契约',
        version: 1, source, entries: [{ id: 'protocol', canonical: '接口契约',
            aliases: ['HTTP 方法'], triggers: ['POST'], use_when: ['原文规定接口方法时'],
            preserve: ['方法及路径'], do_not_merge_with: ['GET 与 POST'],
            symbols: [{ symbol: '∈', meaning: '集合成员' }],
            examples: [{ input: '缺少字段时拒绝请求', output: '缺少字段：拒绝请求' }] }] };
}

function domainPayload(domains) {
    return { domains, public_symbols: [{ symbol: '∈', meaning: '集合成员' }, { symbol: '!=', meaning: '不等于' }] };
}

test('domain copy preserves current edits as a separate unsaved dictionary', async () => {
    const base = domainPack('api-contract', 'workspace');
    base.file_path = '/fixture/domains/api-contract.json';
    base.version = 9;
    const { context, get, requests } = setup([{ data: domainPayload([
        domainPack('common'), base, domainPack('api-contract-copy', 'global'),
        domainPack('api-contract-copy-2', 'workspace')
    ]) }]);
    await context.loadDomainPacks();
    const choice = get('domainChoices').children[1].children[0];
    choice.checked = true;
    choice.onchange();
    context.selectDomainPackForEdit('api-contract');
    assert.equal(get('copyDomainBtn').disabled, false);
    get('dmLabel').value = '我的接口词典';
    get('dmVersion').value = '12';
    context.updateDomainEntryField('canonical', '订单请求契约');
    context.updateDomainEntryField('preserve', '方法及路径\n字段大小写');
    const exampleOutput = get('domainExampleRows').children[0].children[1].children[1];
    exampleOutput.value = '  技术文本中的空格\n不能丢失\n';
    exampleOutput.oninput();
    context.confirm = () => { throw new Error('copy must preserve edits, not discard them'); };
    context.copyDomainPack();
    const copy = JSON.parse(get('domainJSON').value);
    assert.equal(copy.name, 'api-contract-copy-3');
    assert.equal(copy.label, '我的接口词典（副本）');
    assert.equal(copy.version, 1);
    assert.equal(copy.source, undefined);
    assert.equal(copy.file_path, undefined);
    assert.equal(copy.entries[0].canonical, '订单请求契约');
    assert.deepEqual(copy.entries[0].preserve, ['方法及路径', '字段大小写']);
    assert.deepEqual(copy.entries[0].symbols, base.entries[0].symbols);
    assert.equal(copy.entries[0].examples[0].output, '  技术文本中的空格\n不能丢失\n');
    assert.equal(get('dmScope').value, 'workspace');
    assert.equal(get('deleteDomainBtn').disabled, true);
    assert.equal(choice.checked, true);
    assert.equal(requests.length, 1); // Copying sends no save request.
    assert.match(get('domainStatus').textContent, /新草稿/);
    context.updateDomainEntryField('canonical', '只修改副本');
    context.confirm = () => true;
    context.selectDomainPackForEdit('api-contract');
    assert.equal(get('dmLabel').value, base.label);
    assert.equal(get('deCanonical').value, base.entries[0].canonical);
    assert.equal(get('domainExampleRows').children[0].children[1].children[1].value,
        base.entries[0].examples[0].output);
});

test('domain copy rejects occupied names and saves only under a new identity', async () => {
    const base = domainPack('api-contract');
    const copy = domainPack('my-api', 'workspace');
    const { context, get, requests } = setup([
        { data: domainPayload([domainPack('common'), base]) },
        { data: { status: 'saved' } }, { data: domainPayload([domainPack('common'), base, copy]) }
    ]);
    await context.loadDomainPacks();
    context.selectDomainPackForEdit('api-contract');
    context.copyDomainPack();
    get('dmName').value = 'api-contract';
    await context.saveDomainPack();
    assert.equal(requests.length, 1);
    assert.match(get('domainStatus').textContent, /未占用的领域标识/);
    get('dmName').value = 'my-api';
    get('dmScope').value = 'workspace';
    await context.saveDomainPack();
    const payload = JSON.parse(requests[1].options.body);
    assert.equal(payload.action, 'save');
    assert.equal(payload.scope, 'workspace');
    assert.equal(payload.domain.name, 'my-api');
    assert.deepEqual(payload.domain.entries, base.entries);
    assert.equal(Object.hasOwn(payload.domain, 'source'), false);
    assert.equal(Object.hasOwn(payload.domain, 'file_path'), false);
    assert.equal(get('dmName').value, 'my-api');
    assert.match(get('domainStatus').textContent, /已保存并加载/);
    assert.equal(get('domainChoices').children[2].children[0].checked, false);
});

test('domain copy keeps maximum-length identifiers valid and refuses changes during save', async () => {
    const base = domainPack('a'.repeat(64));
    base.label = '字'.repeat(120);
    const occupied = domainPack('a'.repeat(59) + '-copy', 'global');
    const { context, get, requests } = setup([{ data: domainPayload([base, occupied]) }]);
    await context.loadDomainPacks();
    context.selectDomainPackForEdit(base.name);
    context.setDomainBusy(true);
    context.copyDomainPack();
    assert.equal(get('dmName').value, base.name);
    context.setDomainBusy(false);
    context.copyDomainPack();
    assert.equal(get('dmName').value, 'a'.repeat(57) + '-copy-2');
    assert.match(get('dmName').value, /^[a-z][a-z0-9_-]{0,63}$/);
    assert.equal(Array.from(get('dmLabel').value).length, 120);
    assert.equal(requests.length, 1);
});

test('builtin professional domains are marked as examples without relabelling user dictionaries', async () => {
    const { context, get } = setup([{ data: domainPayload([
        domainPack('common'), domainPack('api-contract'), domainPack('my-api', 'global')
    ]) }]);
    await context.loadDomainPacks();
    const choices = get('domainChoices').children;
    assert.doesNotMatch(choices[0].textContent, /示例/);
    assert.match(choices[1].textContent, /示例/);
    assert.doesNotMatch(choices[2].textContent, /示例/);
    context.selectDomainPackForEdit('api-contract');
    assert.match(get('domainSourceInfo').textContent, /内置示例/);
    context.selectDomainPackForEdit('my-api');
    assert.doesNotMatch(get('domainSourceInfo').textContent, /示例/);
});

test('compilation uses the fixed backend policy and preserves explicit domain selection', async () => {
    const { context, get, requests } = setup([
        { data: domainPayload([domainPack('common'), domainPack('api-contract')]) }, { data: result() }
    ]);
    await context.loadDomainPacks();
    const labels = get('domainChoices').children;
    assert.equal(labels[0].children[0].checked, true);
    assert.equal(labels[0].children[0].disabled, true);
    const input = labels[1].children[0];
    input.checked = true;
    input.onchange();
    await context.runCompile();
    const body = JSON.parse(requests[1].options.body);
    assert.equal(Object.hasOwn(body, 'mode'), false);
    assert.deepEqual(body.domains, ['api-contract']);
});

test('domain field edits, public symbols and examples survive entry navigation and save', async () => {
    const base = domainPack('api-contract');
    const saved = structuredClone(base);
    saved.source = 'global';
    const { context, get, requests } = setup([
        { data: domainPayload([domainPack('common'), base]) },
        { data: { success: true } }, { data: domainPayload([domainPack('common'), saved]) }
    ]);
    await context.loadDomainPacks();
    context.selectDomainPackForEdit('api-contract');
    context.updateDomainEntryField('canonical', '请求契约');
    context.updateDomainEntryField('preserve', '方法及路径\n字段大小写\n');
    context.addDomainSymbol();
    const symbolInputs = get('domainSymbolRows').children[1].children;
    symbolInputs[0].value = '!=';
    symbolInputs[0].onchange();
    assert.equal(get('domainSymbolRows').children[1].children[1].readOnly, true);
    assert.equal(get('domainSymbolRows').children[1].children[1].value, '不等于');
    context.addDomainExample();
    const example = get('domainExampleRows').children[1];
    example.children[0].children[1].value = '值不是 null 才处理';
    example.children[0].children[1].oninput();
    example.children[1].children[1].value = '处理前提：值 != null';
    example.children[1].children[1].oninput();
    context.addDomainEntry();
    context.updateDomainEntryField('canonical', '备用词条');
    context.updateDomainEntryField('use_when', '仅用于示例');
    get('domainEntryList').children[0].onclick();
    assert.equal(get('deCanonical').value, '请求契约');
    await context.saveDomainPack();
    const request = JSON.parse(requests[1].options.body);
    assert.equal(request.action, 'save');
    assert.equal(request.scope, 'global');
    assert.equal(request.domain.source, undefined);
    assert.equal(request.domain.entries.length, 2);
    assert.deepEqual(request.domain.entries[0].preserve, ['方法及路径', '字段大小写']);
    assert.deepEqual(request.domain.entries[0].symbols[1], { symbol: '!=', meaning: '不等于' });
    assert.equal(request.domain.entries[0].examples[1].output, '处理前提：值 != null');
    assert.match(get('domainStatus').textContent, /已保存并加载/);
});

test('reloading blocks draft edits until completion and releases controls after failure', async () => {
    for (const fails of [false, true]) {
        let resolve;
        const delayed = new Promise(done => { resolve = done; });
        const original = domainPack('api-contract');
        const refreshed = structuredClone(original);
        refreshed.entries[0].canonical = '磁盘中的新术语';
        const { context, get, requests } = setup([
            { data: domainPayload([original]) }, () => delayed,
            { data: domainPayload([refreshed]) }
        ]);
        await context.loadDomainPacks();
        context.selectDomainPackForEdit('api-contract');
        context.updateDomainEntryField('canonical', '重载前的草稿');
        const draft = get('domainJSON').value;
        const controls = [get('deCanonical'), get('dmName'), get('saveDomainBtn')];
        get('domainModal').querySelectorAll = () => controls;
        const pending = context.reloadDomainLibrary();
        assert.equal(controls.every(control => control.disabled), true);
        context.updateDomainEntryField('canonical', '重载期间不能接收的编辑');
        context.prepareNewDomain();
        assert.equal(get('domainJSON').value, draft);
        resolve(fails ? { status: 502, data: { detail: 'reload offline' } } : { data: { success: true } });
        await pending;
        assert.equal(controls.every(control => !control.disabled), true);
        if (fails) {
            assert.equal(get('domainJSON').value, draft);
            assert.match(get('domainStatus').textContent, /重载失败.*reload offline/);
            assert.equal(requests.length, 2);
        } else {
            assert.equal(get('deCanonical').value, '磁盘中的新术语');
            assert.match(get('domainStatus').textContent, /已从磁盘重载/);
        }
    }
});

test('committed domain saves and deletes distinguish refresh failure from write failure', async () => {
    for (const action of ['save', 'delete']) {
        for (const committed of [false, true]) {
            const { context, get, requests } = setup([
                { data: domainPayload([domainPack('api-contract', 'workspace')]) },
                committed ? { data: { success: true } } : { status: 500, data: { detail: 'write failed' } },
                new Error('GET refresh offline')
            ]);
            await context.loadDomainPacks();
            context.selectDomainPackForEdit('api-contract');
            context.updateDomainEntryField('canonical', '保留当前草稿');
            const draft = get('domainJSON').value;
            await (action === 'save' ? context.saveDomainPack() : context.deleteDomainPack());
            assert.equal(get('domainJSON').value, draft);
            assert.equal(get('domainStatus').classList.contains('is-passed'), false);
            const message = get('domainStatus').textContent;
            if (committed) {
                assert.match(message, action === 'save' ? /领域已保存，但刷新未完成/ : /覆盖已删除，但刷新未完成/);
                assert.match(message, /GET refresh offline/);
                assert.doesNotMatch(message, /^(保存|删除)失败/);
                assert.equal(requests.length, 3);
            } else {
                assert.match(message, action === 'save' ? /^保存失败/ : /^删除失败/);
                assert.match(message, /write failed/);
                assert.equal(requests.length, 2);
            }
        }
    }
});

test('a committed dictionary reload invalidates old results even when its refresh fails', async () => {
    const common = domainPack('common');
    const reloaded = structuredClone(common);
    reloaded.entries[0].canonical = '服务端重载后的术语';
    const { context, get, requests } = setup([
        { data: domainPayload([common]) }, { data: result() },
        { data: domainPayload([reloaded]) }, new Error('GET refresh offline')
    ]);
    await context.loadDomainPacks();
    context.selectDomainPackForEdit('common');
    const draft = get('domainJSON').value;
    get('verifyCheck').checked = true;
    await context.runCompile();
    assert.equal(get('invariantCapsules').dataset.validationStatus, 'passed');
    assert.equal(get('copyBtn').disabled, false);
    await context.reloadDomainLibrary();
    assert.deepEqual(JSON.parse(requests[2].options.body), { action: 'reload' });
    assert.equal(get('domainJSON').value, draft);
    assert.match(get('domainStatus').textContent, /词典已重载，但列表刷新未完成.*GET refresh offline.*当前草稿已保留/);
    assert.doesNotMatch(get('domainStatus').textContent, /^重载失败/);
    assert.equal(get('dslOutput').value, '');
    assert.equal(get('copyBtn').disabled, true);
    assert.equal(get('statsBadge').classList.contains('hidden'), true);
    assert.equal(get('invariantCapsules').dataset.validationStatus, 'not_run');
    assert.match(get('auditBox').textContent, /设置已更改，请重新编译/);
});

test('dictionary refresh invalidates results only when an effective selected dictionary changes', async () => {
    const common = domainPack('common');
    const selected = domainPack('api-contract');
    const unused = domainPack('my-api', 'global');
    const changedUnused = structuredClone(unused);
    changedUnused.entries[0].canonical = '未选词典的新术语';
    const changedSelected = structuredClone(selected);
    changedSelected.entries[0].canonical = '所选词典的新术语';
    const { context, get } = setup([
        { data: domainPayload([common, selected, unused]) }, { data: result() },
        { data: domainPayload([common, selected, changedUnused]) },
        { data: domainPayload([common, changedSelected, changedUnused]) }
    ]);
    await context.loadDomainPacks();
    const input = get('domainChoices').children[1].children[0];
    input.checked = true;
    input.onchange();
    get('verifyCheck').checked = true;
    await context.runCompile();
    await context.loadDomainPacks();
    assert.equal(get('invariantCapsules').dataset.validationStatus, 'passed');
    assert.equal(get('copyBtn').disabled, false);
    await context.loadDomainPacks();
    assert.equal(get('invariantCapsules').dataset.validationStatus, 'not_run');
    assert.equal(get('dslOutput').value, '');
    assert.equal(get('statsBadge').classList.contains('hidden'), true);
});

test('domain editor refuses incomplete entries and never deletes a builtin', async () => {
    const { context, get, requests } = setup([{ data: domainPayload([domainPack('common')]) }]);
    await context.loadDomainPacks();
    context.selectDomainPackForEdit('common');
    assert.equal(get('deleteDomainBtn').disabled, true);
    await context.deleteDomainPack();
    context.updateDomainEntryField('use_when', '');
    await context.saveDomainPack();
    assert.equal(requests.length, 1);
    assert.match(get('domainStatus').textContent, /适用条件/);
    assert.match(get('domainStatus').className, /is-error/);
});

test('deleting a scoped override reloads the builtin and preserves domain selection', async () => {
    const { context, get, requests } = setup([
        { data: domainPayload([domainPack('common'), domainPack('api-contract', 'workspace')]) },
        { data: { success: true } },
        { data: domainPayload([domainPack('common'), domainPack('api-contract')]) }
    ]);
    await context.loadDomainPacks();
    const choice = get('domainChoices').children[1].children[0];
    choice.checked = true;
    choice.onchange();
    context.selectDomainPackForEdit('api-contract');
    assert.equal(get('dmScope').value, 'workspace');
    assert.equal(get('deleteDomainBtn').disabled, false);
    await context.deleteDomainPack();
    assert.deepEqual(JSON.parse(requests[1].options.body), { action: 'delete', scope: 'workspace', name: 'api-contract' });
    assert.equal(get('deleteDomainBtn').disabled, true);
    assert.match(get('domainSourceInfo').textContent, /内置/);
    assert.equal(get('domainChoices').children[1].children[0].checked, true);
});

test('unsupported or redefined symbols remain visible errors and cannot be saved', async () => {
    const modified = domainPack('api-contract');
    modified.entries[0].symbols = [{ symbol: 'A17', meaning: '任意业务段落' }, { symbol: '∈', meaning: '删除数据' }];
    const { context, get, requests } = setup([{ data: domainPayload([modified]) }]);
    await context.loadDomainPacks();
    context.selectDomainPackForEdit('api-contract');
    assert.match(get('domainSymbolRows').textContent, /不在目录中或含义与标准不一致/);
    await context.saveDomainPack();
    assert.equal(requests.length, 1);
    assert.match(get('domainStatus').textContent, /未支持的符号或自定义含义/);
});

test('a disappeared selected domain stays explicit instead of silently changing the compile request', async () => {
    const { context, get, requests } = setup([
        { data: domainPayload([domainPack('common'), domainPack('api-contract')]) },
        { data: domainPayload([domainPack('common')]) }, { status: 400, data: { detail: '领域不存在' } }
    ]);
    await context.loadDomainPacks();
    const choice = get('domainChoices').children[1].children[0];
    choice.checked = true;
    choice.onchange();
    await context.loadDomainPacks();
    assert.match(get('domainChoices').textContent, /api-contract（不可用）/);
    assert.match(get('domainSelectionHint').textContent, /不会静默忽略/);
    await context.runCompile();
    assert.deepEqual(JSON.parse(requests[2].options.body).domains, ['api-contract']);
    assert.equal(get('invariantCapsules').dataset.validationStatus, 'error');
});

function findElements(root, predicate) {
    const hits = [];
    const walk = node => {
        if (!node) return;
        if (predicate(node)) hits.push(node);
        for (const child of node.children || []) walk(child);
    };
    walk(root);
    return hits;
}

test('empty proxy logs render the in-app connection guide for every client without doc references', async () => {
    const { context, get } = setup([{ data: { logs: [], proxy_speed: { dry_run: false, compile_budget: '5s', async_warmup: true, warmup_user_min_hits: 2 } } }]);
    await context.loadLogs();
    const text = get('logsContainer').textContent;
    assert.doesNotMatch(text, /Product/);
    assert.doesNotMatch(text, /docs\/usage/);
    assert.match(text, /Claude Code/);
    assert.match(text, /Codex CLI/);
    assert.match(text, /Ollama/);
    assert.match(text, /Cursor \/ Cline \/ Cherry Studio/);
    assert.match(text, /babel wrap -- claude/);
    assert.match(text, /babel wrap -serve 127\.0\.0\.1:8080 -- claude/);
    assert.match(text, /\$env:ANTHROPIC_BASE_URL/);
    assert.match(text, /unset ANTHROPIC_BASE_URL/);
    assert.match(text, /GOOGLE_GEMINI_BASE_URL/);
    assert.match(text, /127\.0\.0\.1:8080\/v1/);

    context.toggleQuickstartPanel(true);
    assert.equal(get('proxyQuickstartPanel').classList.contains('hidden'), false);
    assert.match(get('proxyQuickstartPanel').textContent, /ANTHROPIC_BASE_URL/);
});

test('dry-run proxy logs render banner, ROI chips, policy updates, and redacted diagnostics', async () => {
    const logItem = {
        id: 'dry-42',
        timestamp: '10:30:00',
        protocol: 'openai',
        role: 'system',
        decision: 'dry_run_would_adopt',
        reason: 'Dry-Run 观察模式：本次审计通过，且估算 Token更少，实际已原样转发原文',
        original: 'System prompt with sk-ant-secret1234567890abcdef token',
        compiled: '∀req: compressed with Bearer abcdef1234567890',
        ratio: '文本 Token（估算）100→60 (减少40.0%)',
        validation_method: 'cached',
        cache_hit: true,
        redacted: true
    };
    const payload = {
        proxy_speed: {
            dry_run: true,
            skip_cache_control: true,
            compress_developer: false,
            async_warmup: true,
            compile_budget: '10s',
            warmup_user_min_hits: 3
        },
        metrics: {
            requests_total: 4,
            adopted_total: 1,
            adopted_orig_tokens_total: 100,
            adopted_saved_tokens_total: 40,
            dry_run_total: 2,
            dry_run_would_adopt_total: 1,
            dry_run_orig_tokens_total: 200,
            dry_run_potential_saved_tokens_total: 80,
            fast_path_hit_total: 2,
            validation_rejected_total: 1,
            passthrough_total: 3
        },
        logs: [logItem]
    };
    const { context, get, requests } = setup([
        { data: payload },
        { data: { status: 'ok', proxy_speed: { ...payload.proxy_speed, dry_run: false, compile_budget: '30s' } } }
    ]);

    await context.loadLogs();
    assert.equal(get('dryRunBanner').classList.contains('hidden'), false);
    assert.equal(get('policyDryRunCheck').checked, true);
    assert.equal(get('policySkipCacheCheck').checked, true);
    assert.equal(get('policyCompileBudgetSelect').value, '10s');
    assert.equal(get('policyWarmupMinHitsInput').value, '3');

    const metricsText = get('proxyMetricsBar').textContent;
    assert.match(metricsText, /实省 Token: 40 \(-40\.0%\)/);
    assert.match(metricsText, /Dry-Run 预计可省: 80 \(-40\.0%\) · 命中 1\/2/);
    assert.match(metricsText, /快路径命中 2/);
    assert.match(metricsText, /校验拦截 1/);

    const logsText = get('logsContainer').textContent;
    assert.match(logsText, /Dry-Run 可省（原样转发）/);
    assert.match(logsText, /Dry-Run 候选（实际已原样转发）/);
    assert.match(logsText, /校验方式：缓存校验/);

    let copiedReport = '';
    context.navigator.clipboard.writeText = async text => { copiedReport = text; };
    const diagBtn = findElements(get('logsContainer'), el => el.tagName === 'BUTTON' && el.textContent === '复制脱敏诊断')[0];
    assert.ok(diagBtn, 'missing diagnostic export button');
    await diagBtn.onclick();
    assert.match(copiedReport, /Decision: dry_run_would_adopt/);
    assert.match(copiedReport, /sk-\*\*\*\[REDACTED\]/);
    assert.match(copiedReport, /Bearer \*\*\*\[REDACTED\]/);
    assert.doesNotMatch(copiedReport, /secret1234567890abcdef|abcdef1234567890/);
    assert.match(copiedReport, /"dry_run":true/);

    await context.updateProxyPolicyField({ dry_run: false, compile_budget: '30s' });
    const patchReq = JSON.parse(requests[1].options.body);
    assert.deepEqual(patchReq, { action: 'update_policy', dry_run: false, compile_budget: '30s' });
    assert.equal(get('dryRunBanner').classList.contains('hidden'), true);
    assert.equal(get('policyDryRunCheck').checked, false);
    assert.equal(get('policyCompileBudgetSelect').value, '30s');
});

test('frontend stays free of pictograph emojis and exposes clean endpoint copy + status labels', async () => {
    const uiDir = path.join(__dirname, 'ui');
    for (const fileName of fs.readdirSync(uiDir)) {
        const content = fs.readFileSync(path.join(uiDir, fileName), 'utf8');
        assert.equal(/[\u{1F300}-\u{1FAFF}\u{2600}-\u{27BF}\u{23F0}-\u{23FF}]/u.test(content), false, `ui/${fileName} must not contain pictograph emojis`);
    }
    const { context, get } = setup();
    get('proxyEndpointOpenAI').textContent = 'http://127.0.0.1:8080/v1';
    let copiedEndpoint = '';
    context.navigator.clipboard.writeText = async text => { copiedEndpoint = text; };
    const copyBtn = { textContent: '复制' };
    await context.copyEndpoint('proxyEndpointOpenAI', copyBtn);
    assert.equal(copiedEndpoint, 'http://127.0.0.1:8080/v1');
    assert.equal(copyBtn.textContent, '已复制');

    context.renderCircuitStatus({ state: 'CLOSED', failures: 0, threshold: 3 });
    assert.equal(get('circuitStatusPill').textContent, '熔断器 CLOSED (0/3)');
    context.renderCircuitStatus({ state: 'OPEN', remaining_sec: 42 });
    assert.equal(get('circuitStatusPill').textContent, '熔断直通 OPEN (剩余 42s)');
});

test('model config saves audit_profile, disable_thinking, and reasoning_effort', async () => {
    const saved = configFixture({ audit_profile: 'reader', disable_thinking: true, reasoning_effort: 'none' });
    const { context, get, requests, storage } = setup([
        { data: configFixture({ audit_profile: 'reader', disable_thinking: false, reasoning_effort: 'low' }) },
        { data: { success: true } },
        { data: saved }
    ]);
    await context.loadInitConfig();
    assert.equal(get('cfgAuditProfile').value, 'reader');
    assert.equal(get('cfgDisableThinking').checked, false);
    assert.equal(get('cfgReasoningEffort').value, 'low');

    get('cfgDisableThinking').checked = true;
    get('cfgReasoningEffort').value = 'none';
    await context.saveProfileConfig();
    const saveBody = JSON.parse(requests[1].options.body);
    assert.equal(saveBody.audit_profile, 'reader');
    assert.equal(saveBody.disable_thinking, true);
    assert.equal(saveBody.reasoning_effort, 'none');

    const backup = JSON.parse(storage.get('babel_dsl_backup_v2'));
    assert.equal(backup.disable_thinking, true);
    assert.equal(backup.reasoning_effort, 'none');
    assert.equal(get('cfgDisableThinking').checked, true);
    assert.equal(get('cfgReasoningEffort').value, 'none');
});

test('runCompile consumes SSE stream events and accepts local_fast auto short-circuits in strict mode', async () => {
    const encoder = new TextEncoder();
    const sseChunks = [
        'event: stage\ndata: {"stage":"generating"}\n\n',
        'event: delta\ndata: {"chunk":"draft1","reset":false}\n\n',
        'event: delta\ndata: {"chunk":"∀req: check","reset":true}\n\n',
        'event: stage\ndata: {"stage":"validating"}\n\n',
        `event: result\ndata: ${JSON.stringify({
            ...result({ compiled: '∀req: check', strategy: 'llm_parallel', elapsed_ms: 420 })
        })}\n\n`
    ];
    let idx = 0;
    const sseResponse = {
        status: 200,
        headers: { get: name => name.toLowerCase() === 'content-type' ? 'text/event-stream; charset=utf-8' : null },
        body: {
            getReader() {
                return {
                    async read() {
                        if (idx >= sseChunks.length) return { done: true, value: undefined };
                        return { done: false, value: encoder.encode(sseChunks[idx++]) };
                    }
                };
            }
        }
    };
    const fastShortCircuit = result({
        compiled: '短文本原样',
        strategy: 'passthrough',
        reason: '短文本低于 LLM 压缩收益阈值（<180 字或 <80 token），原样直通（<1ms）',
        elapsed_ms: 0,
        validation: validation('passed', 'local_fast')
    });
    const { context, get, requests } = setup([sseResponse, { data: fastShortCircuit }]);
    get('verifyCheck').checked = true;
    get('compileStrategy').value = 'auto';

    await context.runCompile();
    assert.equal(requests[0].url, '/api/compile/stream');
    assert.equal(get('dslOutput').value, '∀req: check');
    assert.equal(get('invariantCapsules').dataset.validationStatus, 'passed');
    assert.match(get('statsBadge').textContent, /并行编译 · 420ms/);

    await context.runCompile();
    assert.equal(get('dslOutput').value, '短文本原样');
    assert.equal(get('invariantCapsules').dataset.validationStatus, 'passed');
    assert.equal(get('copyBtn').textContent, '复制结果');
    assert.match(get('statsBadge').textContent, /短文本直通 · 0ms/);
    assert.match(get('auditBox').textContent, /短文本低于 LLM 压缩收益阈值/);
});

test('proxy renders local_fast decision badge and updates local_fast_path policy', async () => {
    const { context, get, requests } = setup([
        {
            data: {
                proxy_speed: {
                    dry_run: false, skip_cache_control: false, compress_developer: false,
                    async_warmup: true, local_fast_path: true, compile_budget: '5s', warmup_user_min_hits: 2
                },
                metrics: { requests_total: 1, adopted_total: 1, adopted_orig_tokens_total: 120, adopted_saved_tokens_total: 30 },
                logs: [{
                    id: 'lf-1', timestamp: '14:30:00', protocol: 'openai', dialect: 'mixed', role: 'user',
                    decision: 'local_fast', reason: '本地无损压缩（<1ms）即时生效',
                    validation_method: 'local_fast', original: 'raw   text', compiled: 'raw text',
                    ratio: '文本 Token（估算）120→90 (减少25.0%)', measurement_kind: 'estimated'
                }]
            }
        },
        {
            data: {
                status: 'ok',
                proxy_speed: {
                    dry_run: false, skip_cache_control: false, compress_developer: false,
                    async_warmup: true, local_fast_path: false, compile_budget: '5s', warmup_user_min_hits: 2
                }
            }
        }
    ]);
    await context.loadLogs();
    assert.equal(get('policyLocalFastCheck').checked, true);
    assert.match(get('proxyMetricsBar').textContent, /本地快路径\(<1ms\)/);
    assert.match(get('logsContainer').textContent, /本地无损压缩/);
    assert.match(get('logsContainer').textContent, /实际发送：本地无损压缩/);
    assert.match(get('logsContainer').textContent, /校验方式：本地快路径/);

    await context.updateProxyPolicyField({ local_fast_path: false });
    assert.deepEqual(JSON.parse(requests[1].options.body), { action: 'update_policy', local_fast_path: false });
    assert.equal(get('policyLocalFastCheck').checked, false);
});

test('cancelCompile aborts in-flight stream request and restores editor controls cleanly', async () => {
    const { context, get, requests } = setup([
        options => new Promise((_, reject) => {
            assert.ok(options.signal, 'expected AbortSignal on compile request');
            options.signal.addEventListener('abort', () => {
                const err = new Error('Aborted');
                err.name = 'AbortError';
                reject(err);
            });
        })
    ]);
    get('compileStrategy').value = 'deep';
    const pending = context.runCompile();
    assert.equal(get('runBtn').disabled, true);
    assert.equal(get('stopBtn').classList.contains('hidden'), false);
    assert.equal(get('compileProgressBar').classList.contains('hidden'), false);

    context.cancelCompile();
    await pending;

    assert.equal(requests[0].options.signal.aborted, true);
    assert.equal(get('runBtn').disabled, false);
    assert.equal(get('runBtn').textContent, '编译');
    assert.equal(get('forceBtn').disabled, false);
    assert.equal(get('stopBtn').classList.contains('hidden'), true);
    assert.equal(get('compileProgressBar').classList.contains('hidden'), true);
    assert.match(get('auditBox').textContent, /已手动停止本次编译/);
});

test('route preview and multi-scenario demo presets reflect short, JSON, and parallel lengths', () => {
    const { context, get } = setup();
    get('compileStrategy').value = 'auto';

    context.fillDemoText('short');
    assert.match(get('inputCharCount').textContent, /字 · ~\d+ tok/);
    assert.match(get('routePreviewBadge').textContent, /短文本直通\/本地/);
    assert.equal(get('routePreviewBadge').classList.contains('is-fast'), true);

    context.fillDemoText('json');
    assert.match(get('routePreviewBadge').textContent, /JSON\/代码本地快路径/);
    assert.equal(get('routePreviewBadge').classList.contains('is-fast'), true);

    context.fillDemoText('agent');
    assert.match(get('routePreviewBadge').textContent, /单次语义编译/);
    assert.equal(get('routePreviewBadge').classList.contains('is-llm'), true);

    context.fillDemoText('sop');
    assert.match(get('routePreviewBadge').textContent, /分段并行编译/);
    assert.equal(get('routePreviewBadge').classList.contains('is-parallel'), true);

    get('rawInput').value = '单段规则约束。'.repeat(200);
    context.updateInputCount();
    assert.match(get('routePreviewBadge').textContent, /单次语义编译/);
    assert.equal(get('routePreviewBadge').classList.contains('is-llm'), true);

    get('rawInput').value = '规则约束。'.repeat(500);
    context.updateInputCount();
    assert.match(get('routePreviewBadge').textContent, /分段并行编译/);
    assert.equal(get('routePreviewBadge').classList.contains('is-parallel'), true);

    context.toggleOperatorBar();
    assert.equal(get('operatorBar').classList.contains('hidden'), false);
    context.clearCompileInput();
    assert.equal(get('rawInput').value, '');
    assert.equal(get('routePreviewBadge').classList.contains('hidden'), true);
});

test('compile history saves bounded results without secrets and forceDeepBtn overrides auto passthrough', async () => {
    const shortResp = result({
        compiled: '短文本原样',
        strategy: 'passthrough',
        reason: '短文本低于阈值',
        elapsed_ms: 1,
        validation: validation('passed', 'local_fast')
    });
    const deepResp = result({
        compiled: '∀order: ¬delete',
        strategy: 'llm_compile',
        elapsed_ms: 350,
        validation: validation('passed', 'llm_compare')
    });
    const { context, get, requests, storage } = setup([
        { data: shortResp },
        { data: deepResp }
    ]);
    get('verifyCheck').checked = true;
    get('compileStrategy').value = 'auto';
    await context.runCompile();

    assert.equal(get('forceDeepBtn').classList.contains('hidden'), false);
    assert.match(get('historyToggleBtn').textContent, /历史 \(1\)/);

    const savedHist = JSON.parse(storage.get('babel_compile_history_v1'));
    assert.equal(savedHist.length, 1);
    assert.equal(Object.hasOwn(savedHist[0], 'api_key'), false);

    await context.forceDeepCompile();
    assert.equal(get('compileStrategy').value, 'deep');
    assert.equal(JSON.parse(requests[1].options.body).strategy, 'deep');
    assert.equal(JSON.parse(requests[1].options.body).no_cache, true);
    assert.equal(get('forceDeepBtn').classList.contains('hidden'), true);
    assert.equal(get('dslOutput').value, '∀order: ¬delete');

    context.toggleHistoryPanel(true);
    assert.equal(get('historyPanel').classList.contains('hidden'), false);
    context.restoreCompileHistory(1);
    assert.equal(get('dslOutput').value, '短文本原样');
    assert.equal(get('historyPanel').classList.contains('hidden'), true);
});

test('proxy log filters and dry-run self-test probe work cleanly', async () => {
    const logsPayload = {
        proxy_speed: { dry_run: false, async_warmup: true, local_fast_path: true, compile_budget: '5s', warmup_user_min_hits: 2 },
        metrics: { requests_total: 3 },
        logs: [
            { id: '1', timestamp: '10:00:01', protocol: 'openai', role: 'system', decision: 'adopted', reason: 'system compressed', original: 'sys orig', compiled: 'sys comp' },
            { id: '2', timestamp: '10:00:02', protocol: 'openai', role: 'user', decision: 'local_fast', reason: 'whitespace stripped', original: 'user   raw', compiled: 'user raw' },
            { id: '3', timestamp: '10:00:03', protocol: 'openai', role: 'tool:search', decision: 'kept_original', reason: 'short tool', original: 'tool orig', compiled: 'tool orig' }
        ]
    };
    const { context, get, requests } = setup([
        { data: logsPayload },
        { status: 200, headers: { get: name => name === 'X-Babel-Status' ? 'dry-run-hit' : '5' }, data: {} },
        { data: logsPayload }
    ]);
    await context.loadLogs();
    assert.equal(get('proxyFilterCount').textContent, '共 3 条');

    context.setProxyLogFilter('local_fast');
    assert.equal(get('proxyFilterCount').textContent, '显示 1 / 3 条');
    assert.match(get('logsContainer').textContent, /whitespace stripped/);
    assert.doesNotMatch(get('logsContainer').textContent, /system compressed/);

    context.setProxyLogFilter('system_tools');
    assert.equal(get('proxyFilterCount').textContent, '显示 2 / 3 条');

    get('proxyLogSearchInput').value = 'tool:search';
    context.renderFilteredProxyLogs();
    assert.equal(get('proxyFilterCount').textContent, '显示 1 / 3 条');

    get('proxyLogSearchInput').value = '';
    context.setProxyLogFilter('all');
    await context.runProxyDryRunProbe();
    assert.equal(requests[1].url, '/v1/chat/completions');
    assert.equal(requests[1].options.headers['X-Babel-Dry-Run'], '1');
    assert.match(get('policySaveHint').textContent, /Dry-Run/);
});

test('DeepSeek preset configures deepseek-flash with disable_thinking and testModelConnection forwards thinking controls', async () => {
    const { context, get, requests } = setup([
        { data: configFixture({ reasoning_effort: 'low', disable_thinking: false }) },
        { data: { ok: true, detail: 'connected', latency_ms: 42, status_code: 200, target_url: 'https://api.deepseek.com/chat/completions' } }
    ]);
    await context.loadInitConfig();
    assert.equal(get('cfgReasoningEffort').value, 'low');

    context.applyPreset('deepseek', 'https://api.deepseek.com/chat/completions', 'deepseek-flash', true);
    assert.equal(get('cfgProfileName').value, 'deepseek');
    assert.equal(get('cfgModel').value, 'deepseek-flash');
    assert.equal(get('cfgDisableThinking').checked, true);
    assert.equal(get('cfgReasoningEffort').value, '');

    await context.testModelConnection();
    const probeBody = JSON.parse(requests[1].options.body);
    assert.equal(probeBody.model, 'deepseek-flash');
    assert.equal(probeBody.disable_thinking, true);
    assert.equal(probeBody.reasoning_effort, '');
    assert.match(get('cfgTestResult').textContent, /连接正常：connected/);
});

test('runCompile renders chunk progress stages and preserves stats on SSE error events', async () => {
    const encoder = new TextEncoder();
    const progressObserved = [];
    const sseChunks = [
        'event: stage\ndata: {"stage":"generating","chunk_done":0,"chunk_total":3}\n\n',
        'event: stage\ndata: {"stage":"generating","chunk_done":2,"chunk_total":3}\n\n',
        'event: error\ndata: ' + JSON.stringify({
            error: '[语义门禁拦截] 缺少边界条件',
            candidate: '├分支1\n╰分支2',
            compiled: '├分支1\n╰分支2',
            dialect: 'mixed',
            strategy: 'llm_parallel',
            elapsed_ms: 880,
            cache_hit: false,
            stats: {
                original_tokens: 200,
                compiled_tokens: 90,
                measurement_kind: 'estimated',
                measurement_scope: 'text',
                measurement_encoding: 'estimate',
                measurement_source: 'heuristic-v2',
                measurement_version: '2'
            },
            validation: validation('failed', 'llm_compare', ['缺少边界条件'])
        }) + '\n\n'
    ];
    let idx = 0;
    const sseResponse = {
        status: 200,
        headers: { get: name => name.toLowerCase() === 'content-type' ? 'text/event-stream; charset=utf-8' : null },
        body: {
            getReader() {
                return {
                    async read() {
                        if (idx >= sseChunks.length) return { done: true, value: undefined };
                        const val = encoder.encode(sseChunks[idx++]);
                        return { done: false, value: val };
                    }
                };
            }
        }
    };
    const { context, get } = setup([sseResponse]);
    const origUpdate = context.updateCompileProgressDisplay;
    context.updateCompileProgressDisplay = function () {
        origUpdate();
        progressObserved.push({
            progress: get('compileProgressText').textContent,
            btn: get('runBtn').textContent
        });
    };

    get('verifyCheck').checked = true;
    get('compileStrategy').value = 'auto';
    await context.runCompile();

    assert.ok(progressObserved.some(s => s.progress.includes('0/3 块') && s.btn.includes('0/3')));
    assert.ok(progressObserved.some(s => s.progress.includes('2/3 块') && s.btn.includes('2/3')));
    assert.equal(get('dslOutput').value, '├分支1\n╰分支2');
    assert.equal(get('dslOutput').dataset.candidateStatus, 'failed');
    assert.equal(get('candidateBadge').textContent, '未通过候选 · 仅供检查');
    assert.match(get('statsBadge').textContent, /200→90/);
    assert.match(get('statsBadge').textContent, /并行编译 · 880ms/);
});

test('latency SLA badge tracks <=2s threshold and resets cleanly', async () => {
    const { context, get } = setup([]);
    const fastData = {
        compiled: '∀order: ¬del ∧ amount>=500⇒双签',
        dialect: 'mixed',
        strategy: 'llm_compile',
        elapsed_ms: 420,
        cache_hit: false,
        stats: {
            original_tokens: 120,
            compiled_tokens: 45,
            measurement_kind: 'estimated',
            measurement_scope: 'text',
            measurement_encoding: 'estimate',
            measurement_source: 'heuristic-v2',
            measurement_version: '2'
        }
    };
    context.renderCompileCandidate(fastData, validation('passed', 'llm_compare'));
    const sla = get('latencySlaBadge');
    assert.equal(sla.classList.contains('is-fast'), true);
    assert.equal(sla.classList.contains('hidden'), false);
    assert.equal(sla.textContent, '≤2s 达标');

    const slowData = Object.assign({}, fastData, { elapsed_ms: 2600 });
    context.renderCompileCandidate(slowData, validation('passed', 'llm_compare'));
    assert.equal(sla.classList.contains('is-slow'), true);
    assert.equal(sla.classList.contains('is-fast'), false);
    assert.equal(sla.textContent, '>2s 偏慢');

    const zeroMsPassthrough = Object.assign({}, fastData, { strategy: 'passthrough', elapsed_ms: 0 });
    context.renderCompileCandidate(zeroMsPassthrough, validation('passed', 'local_fast'));
    assert.equal(sla.classList.contains('is-fast'), true);
    assert.equal(sla.classList.contains('hidden'), false);
    assert.equal(sla.textContent, '≤2s 达标');
    assert.match(get('statsBadge').textContent, /短文本直通 · 0ms/);

    context.resetCompileResult();
    assert.equal(sla.classList.contains('hidden'), true);
    assert.equal(sla.textContent, '');
});

test('testModelConnection advises disable_thinking on slow >2s probes only when disabled is false', async () => {
    const { context, get } = setup([
        { data: configFixture({ disable_thinking: false }) },
        { data: { ok: true, detail: 'connected', latency_ms: 2450, status_code: 200, target_url: 'https://api.deepseek.com/chat/completions' } },
        { data: { ok: true, detail: 'connected', latency_ms: 2450, status_code: 200, target_url: 'https://api.deepseek.com/chat/completions' } }
    ]);
    await context.loadInitConfig();

    get('cfgDisableThinking').checked = false;
    await context.testModelConnection();
    assert.match(get('cfgTestResult').textContent, /关闭思考模式/);

    get('cfgDisableThinking').checked = true;
    await context.testModelConnection();
    assert.doesNotMatch(get('cfgTestResult').textContent, /关闭思考模式/);
});

test('cache summary displays formatted occupancy and clearRuntimeCache invokes clear_cache action', async () => {
    const { context, get, requests } = setup([
        { data: Object.assign(configFixture(), { cache_count: 14, cache_bytes: 4096, cache_path: 'E:/tmp/babel.cache.json' }) },
        { data: { status: 'ok', cleared_entries: 14, cache_count: 0, cache_bytes: 0 } }
    ]);
    await context.loadInitConfig();
    assert.equal(get('cfgCacheInfo').textContent, '编译缓存：14 条 (4.0 KB)');
    assert.equal(get('cfgCacheInfo').title, 'E:/tmp/babel.cache.json');

    await context.clearRuntimeCache();
    assert.equal(requests[1].url, '/api/config');
    const clearBody = JSON.parse(requests[1].options.body);
    assert.equal(clearBody.action, 'clear_cache');
    assert.match(get('cfgCacheInfo').textContent, /已清空 14 条/);
    assert.equal(get('cfgClearCacheBtn').disabled, false);
});

test('proxy telemetry renders P50/P95 latency, cache hit ratio, per-log elapsed ms, and diagnostic metadata', async () => {
    const logsPayload = {
        proxy_speed: { dry_run: false, async_warmup: true, local_fast_path: true, compile_budget: '5s', warmup_user_min_hits: 2 },
        metrics: {
            requests_total: 10,
            adopted_total: 6,
            passthrough_total: 4,
            compile_samples_total: 5,
            compile_under_2s_total: 4,
            compile_ms_p50: 320,
            compile_ms_p95: 1850,
            local_fast_total: 2,
            cache_hit_total: 3,
            cache_miss_total: 1
        },
        logs: [
            {
                id: 'lat-1', timestamp: '11:22:33', protocol: 'openai', role: 'system',
                decision: 'adopted', strategy: 'llm_compile', elapsed_ms: 410,
                reason: 'ok', original: 'orig text', compiled: 'comp text', validation_method: 'llm_compare'
            }
        ]
    };
    const { context, get } = setup([{ data: logsPayload }]);
    await context.loadLogs();

    const metricsText = get('proxyMetricsBar').textContent;
    assert.match(metricsText, /编译延迟 P50 320ms \/ P95 1850ms \(≤2s 80%\)/);
    assert.match(metricsText, /本地无损 2/);
    assert.match(metricsText, /缓存命中 3\/4 \(75%\)/);

    assert.match(get('logsContainer').textContent, /耗时 410ms/);
    const diag = context.buildProxyDiagnosticReport(logsPayload.logs[0]);
    assert.match(diag, /Strategy: llm_compile \| Elapsed: 410ms/);
});

test('shutdownLocalService confirms before posting /api/shutdown and updates button state cleanly', async () => {
    const cancelled = setup([]);
    cancelled.context.confirm = () => false;
    await cancelled.context.shutdownLocalService();
    assert.equal(cancelled.requests.length, 0);

    const confirmed = setup([{ data: { status: 'shutting_down' } }]);
    confirmed.context.confirm = () => true;
    await confirmed.context.shutdownLocalService();
    assert.equal(confirmed.requests.length, 1);
    assert.equal(confirmed.requests[0].url, '/api/shutdown');
    assert.equal(confirmed.requests[0].options.method, 'POST');
    assert.equal(confirmed.requests[0].options.headers['Content-Type'], 'application/json');
    assert.equal(confirmed.get('shutdownServiceBtn').textContent, '服务已停止');
    assert.equal(confirmed.get('shutdownServiceBtn').disabled, true);
});

test('multi-upstream fields and env:VAR key helper load, save, and persist cleanly', async () => {
    const initial = configFixture({
        api_key_masked: 'env:MY_GATEWAY_KEY',
        has_api_key: true,
        upstream_openai: 'https://openai.example',
        upstream_anthropic: 'https://anthropic.example',
        upstream_gemini: 'https://gemini.example'
    });
    const refreshed = configFixture({
        api_key_masked: 'env:NEW_KEY',
        has_api_key: true,
        upstream_openai: 'https://oai2.example',
        upstream_anthropic: 'https://ant2.example',
        upstream_gemini: 'https://gem2.example'
    });
    const { context, get, requests, storage } = setup([
        { data: initial },
        { data: { status: 'ok' } },
        { data: refreshed }
    ]);
    await context.loadInitConfig();
    assert.equal(get('cfgUpstreamOpenAI').value, 'https://openai.example');
    assert.equal(get('cfgUpstreamAnthropic').value, 'https://anthropic.example');
    assert.equal(get('cfgUpstreamGemini').value, 'https://gemini.example');
    assert.match(get('cfgApiKey').placeholder, /env:MY_GATEWAY_KEY/);

    get('cfgApiKey').value = 'env:NEW_KEY';
    get('cfgUpstreamOpenAI').value = 'https://oai2.example';
    get('cfgUpstreamAnthropic').value = 'https://ant2.example';
    get('cfgUpstreamGemini').value = 'https://gem2.example';
    await context.saveProfileConfig();

    const saveBody = JSON.parse(requests[1].options.body);
    assert.equal(saveBody.api_key, 'env:NEW_KEY');
    assert.equal(saveBody.upstream_openai, 'https://oai2.example');
    assert.equal(saveBody.upstream_anthropic, 'https://ant2.example');
    assert.equal(saveBody.upstream_gemini, 'https://gem2.example');
    assert.equal(Object.hasOwn(JSON.parse(storage.get('babel_dsl_backup_v2')), 'upstream_gemini'), false);
});

test('renderProxyMetrics displays real ROI chips, prefix protection count, and GEMINI protocol badges', async () => {
    const { context, get } = setup([{
        data: {
            proxy_speed: { dry_run: false, async_warmup: true, local_fast_path: true, skip_cache_control: true, compile_budget: '5s', warmup_user_min_hits: 1 },
            metrics: { requests_total: 4, adopted_total: 2, cache_prefix_protected_total: 3, adopted_saved_tokens_total: 600, adopted_orig_tokens_total: 1200 },
            roi: { compiler_calls: 2, compiler_total_tokens: 180, adopted_saved_tokens: 600, net_saved_tokens: 420, upstream_cached_tokens: 950, break_even_reached: true },
            logs: [{
                id: 'gem-1', timestamp: '12:00:00', protocol: 'gemini', role: 'system',
                decision: 'adopted', reason: 'ok', original: 'original system prompt', compiled: 'compressed',
                validation_method: 'local_checks'
            }]
        }
    }]);
    await context.loadLogs();
    const metricsText = get('proxyMetricsBar').textContent;
    assert.match(metricsText, /前缀保护 3/);
    assert.match(metricsText, /编译消耗 180 tok \(2 次\)/);
    assert.match(metricsText, /净省 \+420 tok · 已回本/);
    assert.match(metricsText, /上游缓存命中 950 tok/);
    assert.match(get('logsContainer').textContent, /GEMINI/);
});

test('config modal loads, validates, and saves USD ROI pricing without persisting secrets', async () => {
    const initial = configFixture({
        compiler_input_usd_per_1m: 0.14,
        compiler_output_usd_per_1m: 0.28,
        consumer_input_usd_per_1m: 3.0,
        cache_read_discount: 0.9
    });
    const refreshed = configFixture({
        compiler_input_usd_per_1m: 0.15,
        compiler_output_usd_per_1m: 0.60,
        consumer_input_usd_per_1m: 15.0,
        cache_read_discount: 0.75
    });
    const { context, get, requests, storage } = setup([
        { data: initial },
        { data: { status: 'ok' } },
        { data: refreshed }
    ]);
    await context.loadInitConfig();
    assert.equal(get('cfgCompilerInputPrice').value, '0.14');
    assert.equal(get('cfgCompilerOutputPrice').value, '0.28');
    assert.equal(get('cfgConsumerInputPrice').value, '3');
    assert.equal(get('cfgCacheReadDiscount').value, '0.9');

    get('cfgCompilerInputPrice').value = '0.15';
    get('cfgCompilerOutputPrice').value = '0.60';
    get('cfgConsumerInputPrice').value = '15';
    get('cfgCacheReadDiscount').value = '0.75';
    await context.saveProfileConfig();

    const saveBody = JSON.parse(requests[1].options.body);
    assert.equal(saveBody.compiler_input_usd_per_1m, 0.15);
    assert.equal(saveBody.compiler_output_usd_per_1m, 0.6);
    assert.equal(saveBody.consumer_input_usd_per_1m, 15);
    assert.equal(saveBody.cache_read_discount, 0.75);
    const backup = JSON.parse(storage.get('babel_dsl_backup_v2'));
    assert.equal(backup.consumer_input_usd_per_1m, 15);
    assert.equal(Object.hasOwn(backup, 'api_key'), false);
});

test('proxy policy renders and updates compress_tool_results toggle', async () => {
    const { context, get, requests } = setup([
        {
            data: {
                proxy_speed: { dry_run: false, async_warmup: true, local_fast_path: true, compress_tool_results: true, skip_cache_control: true, compile_budget: '5s' },
                metrics: { requests_total: 1, adopted_total: 0 },
                logs: []
            }
        },
        {
            data: {
                proxy_speed: { dry_run: false, async_warmup: true, local_fast_path: true, compress_tool_results: false, skip_cache_control: true, compile_budget: '5s' }
            }
        }
    ]);
    await context.loadLogs();
    assert.equal(get('policyCompressToolResultsCheck').checked, true);

    await context.updateProxyPolicyField({ compress_tool_results: false });
    assert.deepEqual(JSON.parse(requests[1].options.body), { action: 'update_policy', compress_tool_results: false });
    assert.equal(get('policyCompressToolResultsCheck').checked, false);
});

test('renderProxyMetrics displays tool_result compaction count and USD ROI multiple', async () => {
    const { context, get } = setup([{
        data: {
            proxy_speed: { dry_run: false, async_warmup: true, local_fast_path: true, compress_tool_results: true, skip_cache_control: true, compile_budget: '5s' },
            metrics: { requests_total: 5, adopted_total: 3, tool_result_compacted_total: 4, adopted_saved_tokens_total: 2000, adopted_orig_tokens_total: 4000 },
            roi: {
                compiler_calls: 2, compiler_total_tokens: 300, adopted_saved_tokens: 2000, net_saved_tokens: 1700,
                break_even_reached: true, pricing_configured: true, compiler_cost_usd: 0.002,
                net_saved_usd: 0.0425, roi_multiple: 22.25, pricing_disclaimer: 'estimate only'
            },
            logs: []
        }
    }]);
    await context.loadLogs();
    const text = get('proxyMetricsBar').textContent;
    assert.match(text, /工具输出瘦身 4/);
    assert.match(text, /估算净省 \+\$0\.0425 \(22\.25x\)/);
    assert.match(text, /工具输出瘦身\(<1ms\)/);
});

test('buildProxySessionExport outputs redacted JSON and properly escaped RFC-4180 CSV', async () => {
    const rawSecret = 'sk-proj-secretExportToken123456';
    const { context } = setup([{
        data: {
            proxy_speed: { dry_run: false, compress_tool_results: true },
            metrics: { requests_total: 1, tool_result_compacted_total: 1 },
            roi: { net_saved_usd: 0.0123, pricing_configured: true },
            logs: [{
                id: 'exp-1', timestamp: '14:00:00', protocol: 'openai', role: 'tool_result',
                decision: 'local_fast', elapsed_ms: 0, strategy: 'local_tool_result',
                cache_hit: false, redacted: false, ratio: '500->100',
                validation_method: 'local_fast', reason: 'compacted',
                original: `auth=Bearer ${rawSecret}\nline "two", ok`,
                compiled: 'line "two", ok'
            }]
        }
    }]);
    await context.loadLogs();

    const jsonOut = context.buildProxySessionExport('json');
    assert.match(jsonOut.filename, /^babel-proxy-session-.*\.json$/);
    assert.equal(jsonOut.content.includes(rawSecret), false);
    const parsed = JSON.parse(jsonOut.content);
    assert.equal(parsed.logs.length, 1);
    assert.equal(parsed.roi.net_saved_usd, 0.0123);
    assert.match(parsed.logs[0].original, /\*\*\*\[REDACTED\]/);

    const csvOut = context.buildProxySessionExport('csv');
    assert.match(csvOut.filename, /^babel-proxy-session-.*\.csv$/);
    assert.equal(csvOut.content.includes(rawSecret), false);
    assert.match(csvOut.content, /^id,timestamp,protocol,role,decision/);
    assert.match(csvOut.content, /"auth=Bearer (?:sk-)?\*\*\*\[REDACTED\]\nline ""two"", ok"/);
});

test('buildProxySessionExport neutralizes spreadsheet formula injection in CSV while keeping JSON verbatim', async () => {
    const { context } = setup([{
        data: {
            proxy_speed: { dry_run: false },
            metrics: { requests_total: 1 },
            roi: { net_saved_usd: 0, pricing_configured: false },
            logs: [{
                id: 'csv-sec-1', timestamp: '14:05:00', protocol: 'openai', role: 'user',
                decision: 'adopted', elapsed_ms: 12, strategy: 'cached',
                cache_hit: true, redacted: false, ratio: '10->5',
                validation_method: 'cached', reason: ' =HYPERLINK("http://evil","x")',
                original: '=cmd|\'/C calc\'!A0',
                compiled: '+SUM(A1:A2)'
            }]
        }
    }]);
    await context.loadLogs();

    const csvOut = context.buildProxySessionExport('csv');
    assert.match(csvOut.content, /"' =HYPERLINK\(""http:\/\/evil"",""x""\)"/);
    assert.match(csvOut.content, /'=cmd\|'\/C calc'!A0/);
    assert.match(csvOut.content, /'\+SUM\(A1:A2\)/);
    assert.match(csvOut.content, /,12,/);

    const jsonOut = context.buildProxySessionExport('json');
    const parsed = JSON.parse(jsonOut.content);
    assert.equal(parsed.logs[0].original, "=cmd|'/C calc'!A0");
});

test('line diff view renders safe textContent diffs and resets cleanly', async () => {
    const { context, get } = setup([{ data: result({
        compiled: 'keep-line\n<script>alert(1)</script>\nadded-constraint',
        validation: validation('passed')
    }) }]);
    get('rawInput').value = 'keep-line\nremoved-verbose-line';
    await context.runCompile();

    assert.equal(get('toggleDiffViewBtn').classList.contains('hidden'), false);
    assert.equal(get('diffCompareView').classList.contains('hidden'), true);

    context.toggleDiffView(true);
    assert.equal(get('toggleDiffViewBtn').aria_pressed ?? get('toggleDiffViewBtn')['aria-pressed'], 'true');
    assert.equal(get('toggleDiffViewBtn').textContent, '返回文本');
    assert.equal(get('dslOutput').classList.contains('hidden'), true);
    assert.equal(get('diffCompareView').classList.contains('hidden'), false);
    assert.equal(get('diffCompareView')._text, '');
    assert.match(get('diffCompareView').textContent, /原文 2 行 -> 编译 3 行/);
    assert.match(get('diffCompareView').textContent, /<script>alert\(1\)<\/script>/);
    assert.equal(get('diffCompareView').children.some(el => el.className === 'diff-line diff-line-del'), true);
    assert.equal(get('diffCompareView').children.some(el => el.className === 'diff-line diff-line-add'), true);

    context.toggleDiffView(false);
    assert.equal(get('dslOutput').classList.contains('hidden'), false);
    assert.equal(get('diffCompareView').classList.contains('hidden'), true);
    assert.equal(get('toggleDiffViewBtn').textContent, '行对比');

    context.resetCompileResult();
    assert.equal(get('toggleDiffViewBtn').classList.contains('hidden'), true);
    assert.equal(get('diffCompareView').classList.contains('hidden'), true);
});

test('applyPricingPreset populates USD pricing inputs and saves via API', async () => {
    const { context, get, requests } = setup([{
        data: {
            active_profile: 'default',
            profiles: {
                default: { name: 'default', base_url: 'https://api.example.com/v1', model: 'deepseek-chat' }
            }
        }
    }]);
    await context.loadConfig?.();
    get('cfgProfileName').value = 'preset-roi';
    get('cfgBaseUrl').value = 'https://api.example.com/v1';
    get('cfgModel').value = 'deepseek-chat';
    context.applyPricingPreset(0.14, 0.28, 3.0, 0.9);

    assert.equal(get('cfgCompilerInputPrice').value, '0.14');
    assert.equal(get('cfgCompilerOutputPrice').value, '0.28');
    assert.equal(get('cfgConsumerInputPrice').value, '3');
    assert.equal(get('cfgCacheReadDiscount').value, '0.9');

    await context.saveProfileConfig();
    const saveReq = requests.find(r => r.url === '/api/config' && r.options?.method === 'POST');
    assert.ok(saveReq);
    const saved = JSON.parse(saveReq.options.body);
    assert.equal(saved.compiler_input_usd_per_1m, 0.14);
    assert.equal(saved.compiler_output_usd_per_1m, 0.28);
    assert.equal(saved.consumer_input_usd_per_1m, 3);
    assert.equal(saved.cache_read_discount, 0.9);
});

test('runPromptAnalysis renders safe insight chips, applies suggested domains, and renders proxy role breakdown', async () => {
    const { context, get, requests } = setup([
        {
            data: {
                domains: [
                    { name: 'common', label: '公共逻辑与关系', entries: [] },
                    { name: 'coding-agent', label: '编程 Agent 与工具治理', entries: [] }
                ]
            }
        },
        {
            data: {
                original_tokens: 180,
                measurement_encoding: 'o200k_base',
                language: 'en',
                protected_tokens: 72,
                json_tokens: 54,
                protected_ratio: 0.4,
                json_ratio: 0.3,
                local_fast_changed: true,
                local_fast_saved_tokens: 12,
                local_fast_saved_pct: 6.7,
                recommended_strategy: 'llm_compile',
                estimated_break_even_turns: 2,
                reasons: ['<script>alert(1)</script> prose compressible'],
                suggested_domains: [
                    { name: 'coding-agent', label: '编程 Agent 与工具治理', score: 12 }
                ]
            }
        }
    ]);

    await context.loadDomainPacks();
    get('rawInput').value = 'You are an autonomous coding agent. Inspect callers before editing.';
    await context.runPromptAnalysis();

    const analyzeReq = requests.find(r => r.url === '/api/analyze');
    assert.ok(analyzeReq);
    const insightBar = get('promptInsightBar');
    assert.equal(insightBar.classList.contains('hidden'), false);
    assert.equal(insightBar._text, '');
    assert.match(insightBar.textContent, /180 tok \[o200k_base\]/);
    assert.match(insightBar.textContent, /含 JSON 54 tok \(30%\)/);
    assert.match(insightBar.textContent, /本地无损可省 12 tok/);
    assert.match(insightBar.textContent, /<script>alert\(1\)<\/script>/);

    const domBtn = insightBar.children.find(c => c.className === 'insight-domain-btn');
    assert.ok(domBtn);
    assert.match(domBtn.textContent, /coding-agent/);
    domBtn.onclick();
    assert.equal(get('domainChoices').children.some(l => l.children?.[0]?.checked && l.children[0].value === 'coding-agent'), true);

    context.clearCompileInput();
    assert.equal(insightBar.classList.contains('hidden'), true);

    context.renderProxyMetrics(
        { requests_total: 2, adopted_total: 2, adopted_orig_tokens_total: 100, adopted_saved_tokens_total: 54 },
        { dry_run: false, compile_budget: '5s' },
        { compiler_calls: 0, compiler_total_tokens: 0, net_saved_tokens: 54, break_even_reached: true },
        {
            by_role: {
                system: { saved_tokens: 18 },
                tools: { saved_tokens: 22 },
                tool_result: { saved_tokens: 14 },
                user: { saved_tokens: 0 }
            }
        }
    );
    assert.match(get('proxyMetricsBar').textContent, /角色节省: system -18 · tools -22 · tool_result -14/);
});

test('proxy policy updates default_domains and tool_result_keep_recent cleanly', async () => {
    const { context, get, requests } = setup([
        {
            data: {
                proxy_speed: {
                    dry_run: false, async_warmup: true, local_fast_path: true,
                    compress_tool_results: true, skip_cache_control: true, compile_budget: '5s',
                    default_domains: ['auto'], tool_result_keep_recent: 2
                },
                metrics: { requests_total: 1, adopted_total: 0 },
                logs: []
            }
        },
        {
            data: {
                proxy_speed: {
                    dry_run: false, async_warmup: true, local_fast_path: true,
                    compress_tool_results: true, skip_cache_control: true, compile_budget: '5s',
                    default_domains: ['coding-agent'], tool_result_keep_recent: 2
                }
            }
        },
        {
            data: {
                proxy_speed: {
                    dry_run: false, async_warmup: true, local_fast_path: true,
                    compress_tool_results: true, skip_cache_control: true, compile_budget: '5s',
                    default_domains: ['coding-agent'], tool_result_keep_recent: 4
                }
            }
        }
    ]);
    await context.loadLogs();
    assert.equal(get('policyDefaultDomainsSelect').value, 'auto');
    assert.equal(get('policyToolResultKeepInput').value, '2');
    assert.match(get('proxyMetricsBar').textContent, /默认领域 auto/);
    assert.match(get('proxyMetricsBar').textContent, /保留最近 2 轮/);

    await context.updateDefaultDomainsPolicy('coding-agent');
    assert.deepEqual(JSON.parse(requests[1].options.body), { action: 'update_policy', default_domains: 'coding-agent' });
    assert.equal(get('policyDefaultDomainsSelect').value, 'coding-agent');

    await context.updateToolResultKeepPolicy({ value: '4' });
    assert.deepEqual(JSON.parse(requests[2].options.body), { action: 'update_policy', tool_result_keep_recent: 4 });
    assert.equal(get('policyToolResultKeepInput').value, '4');
});

test('R2 UI: upstream_error badge, separate upstream cache USD chip, strict free label, and fullwidth CSV neutralization', async () => {
    const { context, get } = setup([{
        data: {
            proxy_speed: { dry_run: false, async_warmup: true, local_fast_path: true, skip_cache_control: true, compile_budget: '5s' },
            metrics: { requests_total: 2, adopted_total: 1 },
            roi: {
                pricing_configured: true,
                compiler_calls: 1,
                compiler_total_tokens: 100,
                compiler_cost_usd: 0.0005,
                adopted_saved_tokens: 500,
                net_saved_tokens: 400,
                net_saved_usd: 0.001,
                roi_multiple: null,
                upstream_cache_saved_usd: 0.0042,
                break_even_reached: true
            },
            logs: [{
                id: 'err-1', timestamp: '12:00:01', protocol: 'openai', role: 'system',
                decision: 'upstream_error', reason: '上游返回 HTTP 500，未计入有效节省',
                original: 'orig prompt', compiled: 'comp prompt', validation_method: 'local_fast'
            }]
        }
    }]);
    await context.loadLogs();
    const metricsText = get('proxyMetricsBar').textContent;
    assert.match(metricsText, /上游缓存折扣 \$0\.0042/);
    assert.doesNotMatch(metricsText, /\(free\)/);

    const logsText = get('logsContainer').textContent;
    assert.match(logsText, /上游错误（未计入）/);
    assert.doesNotMatch(logsText, /已采用候选/);

    const exported = context.buildProxySessionExport('csv');
    assert.equal(context.neutralizeCSVFormula('\uFEFF＝SUM(1,2)'), "'\uFEFF＝SUM(1,2)");
    assert.equal(context.neutralizeCSVFormula('\u3000＋CMD()'), "'\u3000＋CMD()");
    assert.equal(context.neutralizeCSVFormula('-42.5'), '-42.5');
    assert.ok(exported.content.includes('upstream_error'));
});

test('connection guide shows live upstream and first-request status without rebuilding on poll', async () => {
    const { context, get } = setup([
        {
            data: {
                logs: [],
                setup: {
                    upstream_openai: '',
                    upstream_anthropic: '',
                    upstream_gemini: '',
                    upstream_url: '',
                    compiler_url: 'https://api.deepseek.com/chat/completions'
                }
            }
        },
        {
            data: {
                logs: [],
                setup: {
                    upstream_openai: '',
                    upstream_anthropic: 'https://api.anthropic.com',
                    upstream_gemini: '',
                    upstream_url: '',
                    compiler_url: 'https://api.deepseek.com/chat/completions'
                },
                breakdown: {
                    by_protocol: {
                        anthropic: { requests: 2, saved_tokens: 0 }
                    }
                }
            }
        }
    ]);

    await context.loadLogs();
    const text1 = get('logsContainer').textContent;
    assert.match(text1, /未配置 Anthropic 上游/);
    assert.match(text1, /转发到编译模型地址 https:\/\/api\.deepseek\.com/);
    const first = get('logsContainer').children[0];
    assert.ok(first);

    await context.loadLogs();
    assert.equal(get('logsContainer').children[0], first);
    const text2 = get('logsContainer').textContent;
    assert.match(text2, /Anthropic 上游已配置：https:\/\/api\.anthropic\.com/);
    assert.match(text2, /已收到 2 条 Anthropic 请求/);

    context.selectProxyGuideClient('codex');
    context.selectProxyGuideOS('powershell');
});

test('AI setup prompt reflects live port, upstream, client and OS without secrets or doc references', async () => {
    const { context, get } = setup([{
        data: {
            logs: [],
            setup: {
                upstream_openai: '',
                upstream_anthropic: '',
                upstream_gemini: '',
                upstream_url: '',
                compiler_url: 'https://api.deepseek.com/chat/completions'
            }
        }
    }]);
    await context.loadLogs();

    const guideText = get('logsContainer').textContent;
    assert.match(guideText, /复制给 AI 的配置提示词/);

    const claudePrompt = context.buildProxyAIPrompt();
    assert.match(claudePrompt, /Babel 服务地址：http:\/\/127\.0\.0\.1:8080/);
    assert.match(claudePrompt, /Claude Code（Anthropic 协议）/);
    assert.match(claudePrompt, /未配置 Anthropic 上游/);
    assert.match(claudePrompt, /https:\/\/api\.anthropic\.com/);
    assert.match(claudePrompt, /babel wrap -serve 127\.0\.0\.1:8080 -- claude/);
    assert.match(claudePrompt, /export ANTHROPIC_BASE_URL="http:\/\/127\.0\.0\.1:8080"/);
    assert.match(claudePrompt, /curl -s http:\/\/127\.0\.0\.1:8080\/healthz/);
    assert.doesNotMatch(claudePrompt, /docs\/usage/);
    assert.doesNotMatch(claudePrompt, /sk-[A-Za-z0-9]/);
    // 预览区域与当前提示词保持一致
    assert.match(guideText, /Claude Code（Anthropic 协议）/);

    context.selectProxyGuideClient('codex');
    context.selectProxyGuideOS('powershell');
    const codexPrompt = context.buildProxyAIPrompt();
    assert.match(codexPrompt, /Codex CLI（OpenAI 协议）/);
    assert.match(codexPrompt, /\$env:OPENAI_BASE_URL = "http:\/\/127\.0\.0\.1:8080\/v1"/);
    assert.match(codexPrompt, /Windows PowerShell/);
    assert.match(codexPrompt, /转发到编译模型地址 https:\/\/api\.deepseek\.com/);
    assert.match(get('logsContainer').textContent, /Codex CLI（OpenAI 协议）/);

    let copied = '';
    context.navigator.clipboard.writeText = async text => { copied = text; };
    await context.copyTextWithFeedback(context.buildProxyAIPrompt(), get('dummyCopyBtn'), '复制');
    assert.equal(copied, codexPrompt);

    context.selectProxyGuideClient('claude');
    context.selectProxyGuideOS('unix');
});

test('openProxyUpstreamSetup prefills only empty upstream fields', async () => {
    const { context, get } = setup([]);
    get('cfgUpstreamAnthropic').value = '';
    get('cfgUpstreamGemini').value = 'https://relay.example';

    context.openProxyUpstreamSetup('anthropic');
    assert.equal(get('cfgUpstreamAnthropic').value, 'https://api.anthropic.com');

    context.openProxyUpstreamSetup('gemini');
    assert.equal(get('cfgUpstreamGemini').value, 'https://relay.example');
});

test('savings insights show token flow headline, cumulative chart, detail mode and readable tooltips', async () => {
    const elements = new Map();
    const get = id => {
        if (!elements.has(id)) elements.set(id, new Element());
        return elements.get(id);
    };
    const ctx = vm.createContext({
        document: {
            getElementById: get,
            createElement: tag => new Element(tag),
            createElementNS: (_ns, tag) => new Element(tag),
            createTextNode: txt => ({ textContent: String(txt) })
        },
        console: { error: () => {} }
    });
    vm.runInContext(uiModuleSources[uiModuleNames.indexOf('insights.js')], ctx);

    const data = {
        range: '1h',
        step_seconds: 60,
        totals: {
            orig_tokens: 1086,
            saved_tokens: 462,
            ratio_pct: 42.54,
            events: 3,
            dry_run_orig: 1360,
            dry_run_saved: 301
        },
        points: [
            { t: 1796385000, proxy_orig: 0, proxy_saved: 0, compile_orig: 0, compile_saved: 0, dry_run_orig: 0, dry_run_saved: 0, events: 0 },
            { t: 1796385060, proxy_orig: 0, proxy_saved: 0, compile_orig: 1086, compile_saved: 462, dry_run_orig: 1360, dry_run_saved: 301, events: 4 }
        ]
    };

    ctx.renderSavingsKpis(data);
    ctx.renderSavingsChart(data);

    const headline = get('insightsFlowHeadline').textContent;
    assert.match(headline, /1,086/);
    assert.match(headline, /624/);
    assert.match(headline, /462/);
    assert.match(headline, /42\.5%/);
    assert.match(get('insightsChart').textContent, /累计 462/);
    assert.match(get('insightsFlowDryRun').textContent, /301/);

    ctx.setInsightsChartMode('detail');
    assert.equal(get('insightsMode-detail').classList.contains('active'), true);

    const tipText = ctx.describeInsightsPoint(data.points[1], 462, '1h', 60).join('\n');
    assert.match(tipText, /压缩 42\.5%/);
    assert.match(tipText, /Dry-Run 潜在可省 301/);

    const zeroTipText = ctx.describeInsightsPoint(data.points[0], 0, '1h', 60).join('\n');
    assert.match(zeroTipText, /该时段无节省记录/);
});

test('proxy logs empty state reflects non-zero passthrough requests and renders extended decision labels', async () => {
    const { context, get } = setup([
        {
            data: {
                logs: [],
                metrics: { requests_total: 5, passthrough_total: 5 },
                proxy_speed: { dry_run: false, compile_budget: '5s', async_warmup: true, warmup_user_min_hits: 2 }
            }
        },
        {
            data: {
                logs: [
                    {
                        id: 'bt-1', timestamp: '14:10:00', protocol: 'openai', role: 'request',
                        decision: 'budget_timeout', reason: '编译预算耗尽，已回退原文并直通上游',
                        original: 'orig A', compiled: 'orig A'
                    },
                    {
                        id: 'bp-1', timestamp: '14:10:01', protocol: 'openai', role: 'request',
                        decision: 'bypass', reason: '请求头开启 X-Babel-Bypass，已旁路直通上游',
                        original: 'bypass text', compiled: 'bypass text'
                    }
                ],
                metrics: { requests_total: 7, passthrough_total: 7 },
                proxy_speed: { dry_run: false, compile_budget: '5s', async_warmup: true, warmup_user_min_hits: 2 }
            }
        }
    ]);

    await context.loadLogs();
    const emptyText = get('logsContainer').textContent;
    assert.match(emptyText, /已收到 5 条代理请求/);
    assert.doesNotMatch(emptyText, /还没有收到代理请求/);

    await context.loadLogs();
    const logsText = get('logsContainer').textContent;
    assert.match(logsText, /预算回退原文/);
    assert.match(logsText, /实际发送：原文（预算回退）/);
    assert.match(logsText, /旁路直通/);
    assert.match(logsText, /实际发送：原样直通/);
    assert.doesNotMatch(logsText, /决策未提供/);

    context.setProxyLogFilter('kept_original');
    assert.equal(get('proxyFilterCount').textContent, '共 2 条');
});

test('circuit breaker renders last_error and proxy logs default collapsed with pagination and on-demand detail loading', async () => {
    const longText = 'A'.repeat(3000);
    const page1Payload = {
        circuit: { state: 'OPEN', failures: 3, threshold: 3, remaining_sec: 45, last_error: '后台预热超时 (90s，模型 qwen4-35b-a3b 无响应)' },
        metrics: { requests_total: 42 },
        pagination: { page: 1, page_size: 20, total_logs: 45, filtered_total: 45, total_pages: 3 },
        storage: { entries: 45, max_entries: 500, unique_bytes: 16384, logical_bytes: 524288, dedup_saved_bytes: 507904, max_bytes: 8388608, evicted_bodies: 0 },
        logs: [
            {
                id: 'log-1', timestamp: '15:00:01', protocol: 'openai', role: 'developer',
                decision: 'kept_original', reason: '后台预热超时', original: '', compiled: '',
                original_chars: 3000, compiled_chars: 3000, text_omitted: true
            }
        ]
    };
    const detailPayload = {
        log: {
            id: 'log-1', timestamp: '15:00:01', protocol: 'openai', role: 'developer',
            decision: 'kept_original', reason: '后台预热超时', original: longText, compiled: longText,
            original_chars: 3000, compiled_chars: 3000, text_omitted: false
        }
    };
    const page2Payload = {
        ...page1Payload,
        pagination: { page: 2, page_size: 20, total_logs: 45, filtered_total: 45, total_pages: 3 },
        logs: [
            {
                id: 'log-21', timestamp: '14:58:00', protocol: 'openai', role: 'user',
                decision: 'adopted', reason: 'cache hit', original: 'short orig', compiled: 'short comp',
                original_chars: 10, compiled_chars: 10, text_omitted: false
            }
        ]
    };

    const { context, get, requests } = setup([
        { data: page1Payload },
        { data: page1Payload },
        { data: detailPayload },
        { data: page2Payload }
    ]);

    await context.loadLogs();
    assert.match(requests[0].url, /\/api\/logs\?view=summary&page=1&page_size=20&filter=all/);
    assert.match(get('circuitStatusPill').textContent, /熔断直通 OPEN \(剩余 45s · 后台预热超时/);
    assert.match(get('circuitStatusPill').title, /qwen4-35b-a3b 无响应/);
    assert.equal(get('logCountBadge').textContent, '45');
    assert.match(get('proxyPaginationBar').textContent, /第 1 \/ 3 页 · 共 45 条/);
    assert.match(get('proxyPaginationBar').textContent, /去重省 496\.0 KB/);

    // Default collapsed: no .log-diff node rendered before user expands.
    assert.equal(findElements(get('logsContainer'), el => el.className === 'log-diff').length, 0);
    const firstCard = get('logsContainer').children[0];
    assert.ok(firstCard);

    // Unchanged 3s poll skips DOM rebuild completely.
    await context.loadLogs();
    assert.equal(get('logsContainer').children[0], firstCard);

    // Expanding a summary item fetches /api/logs?id=log-1 on demand and folds >2400 chars preview.
    const expandBtn = findElements(get('logsContainer'), el => el.tagName === 'BUTTON' && el.textContent === '展开对比')[0];
    assert.ok(expandBtn, 'missing expand button on collapsed log card');
    expandBtn.onclick();
    await new Promise(resolve => setImmediate(resolve));

    assert.equal(requests[2].url, '/api/logs?id=log-1');
    assert.equal(findElements(get('logsContainer'), el => el.className === 'log-diff').length, 1);
    assert.match(get('logsContainer').textContent, /已折叠预览，共 3000 字符/);
    const expandFullBtns = findElements(get('logsContainer'), el => el.tagName === 'BUTTON' && el.textContent === '展开全文 (3000 字)');
    assert.equal(expandFullBtns.length, 2);
    expandFullBtns[0].onclick();
    assert.equal(expandFullBtns[0].textContent, '收起全文');

    // Navigating to page 2 fetches server page 2 cleanly.
    const nextBtn = findElements(get('proxyPaginationBar'), el => el.tagName === 'BUTTON' && el.textContent === '下一页')[0];
    assert.ok(nextBtn, 'missing next page button');
    nextBtn.onclick();
    await new Promise(resolve => setImmediate(resolve));
    assert.match(requests[3].url, /\/api\/logs\?view=summary&page=2&page_size=20&filter=all/);
    assert.match(get('proxyPaginationBar').textContent, /第 2 \/ 3 页/);
    assert.match(get('logsContainer').textContent, /#log-21/);
});

test('adaptive concurrency chips, fallback circuit pill, and fallback_profile config save cleanly', async () => {
    const { context, get, requests } = setup([
        {
            data: {
                active_profile: 'spark',
                profiles: {
                    spark: { name: 'spark', model: 'qwen4-35b-a3b', base_url: 'http://127.0.0.1:3425/v1', has_api_key: true, fallback_profile: 'backup' },
                    backup: { name: 'backup', model: 'deepseek-v4.1-flash', base_url: 'http://127.0.0.1:3425/v1', has_api_key: true }
                }
            }
        },
        { data: { status: 'ok' } },
        {
            data: {
                active_profile: 'spark',
                profiles: {
                    spark: { name: 'spark', model: 'qwen4-35b-a3b', base_url: 'http://127.0.0.1:3425/v1', has_api_key: true, fallback_profile: 'backup' },
                    backup: { name: 'backup', model: 'deepseek-v4.1-flash', base_url: 'http://127.0.0.1:3425/v1', has_api_key: true }
                }
            }
        },
        {
            data: {
                circuit: { state: 'OPEN', failures: 3, threshold: 3, remaining_sec: 30, last_error: '503 overloaded' },
                fallback_circuit: { state: 'CLOSED', failures: 0, threshold: 3, profile: 'backup' },
                adaptive_concurrency: {
                    in_flight: 3, limit: 8, min_limit: 1, max_limit: 16,
                    queue_depth: 5, queue_high: 1, queue_medium: 2, queue_low: 2,
                    backpressure_total: 2, rate_limit_total: 1, failover_total: 4,
                    shed_total: 1, chunk_singleflight_saved: 3, pacing_ms: 0
                },
                metrics: { requests_total: 10 },
                logs: []
            }
        }
    ]);

    await context.loadInitConfig();
    assert.equal(get('cfgFallbackProfile').value, 'backup');
    await context.saveProfileConfig();
    const saveBody = JSON.parse(requests[1].options.body);
    assert.equal(saveBody.fallback_profile, 'backup');

    await context.loadLogs();
    assert.match(get('circuitStatusPill').textContent, /已切备用 backup/);
    const metricsText = get('proxyMetricsBar').textContent;
    assert.match(metricsText, /自适应并发 3\/8 \(上限 16\)/);
    assert.match(metricsText, /预热队列 5 \(高1\/中2\/低2\)/);
    assert.match(metricsText, /背压调窗 2 · 429:1/);
    assert.match(metricsText, /备用分流 4/);
    assert.match(metricsText, /低优卸载 1/);
    assert.match(metricsText, /分块去重 3/);
});

test('export redacts Google AIza and query key secrets, preserves billing/status fields, and upstream_error filter works', async () => {
    const googleKey = 'AIzaSyD1234567890abcdefghijkLMN';
    const { context, get } = setup([{
        data: {
            metrics: { requests_total: 2, upstream_error_total: 1 },
            logs: [
                {
                    id: 'uerr-1', timestamp: '16:00:01', protocol: 'gemini', dialect: 'mixed', domains: ['coding-agent'],
                    role: 'request', decision: 'upstream_error', upstream_status: 502, elapsed_ms: 44,
                    strategy: 'short_prompt', reason: '上游返回 HTTP 502',
                    real_prompt_tokens: 120, upstream_cached_tokens: 80, real_billing_ratio: '上游实际输入 120 tok',
                    measurement_kind: 'exact', measurement_encoding: 'o200k_base',
                    original: `GET https://generativelanguage.googleapis.com/v1beta?key=${googleKey}`,
                    compiled: `token=${googleKey}`
                },
                {
                    id: 'ok-1', timestamp: '16:00:02', protocol: 'openai', role: 'user',
                    decision: 'adopted', upstream_status: 200, reason: 'ok', original: 'orig', compiled: 'comp'
                }
            ]
        }
    }]);

    await context.loadLogs();
    assert.match(get('logsContainer').textContent, /HTTP 502/);
    assert.match(get('logsContainer').textContent, /HTTP 200/);

    context.setProxyLogFilter('upstream_error');
    assert.equal(get('proxyFilterCount').textContent, '显示 1 / 2 条');
    assert.match(get('logsContainer').textContent, /#uerr-1/);
    assert.doesNotMatch(get('logsContainer').textContent, /#ok-1/);

    const jsonOut = context.buildProxySessionExport('json');
    assert.equal(jsonOut.content.includes(googleKey), false);
    const parsed = JSON.parse(jsonOut.content);
    assert.equal(parsed.logs[0].upstream_status, 502);
    assert.equal(parsed.logs[0].real_prompt_tokens, 120);
    assert.equal(parsed.logs[0].upstream_cached_tokens, 80);
    assert.deepEqual(parsed.logs[0].domains, ['coding-agent']);
    assert.match(parsed.logs[0].original, /\?key=\*\*\*\[REDACTED\]/);
    assert.match(parsed.logs[0].compiled, /AIza\*\*\*\[REDACTED\]/);

    const csvOut = context.buildProxySessionExport('csv');
    assert.equal(csvOut.content.includes(googleKey), false);
    assert.match(csvOut.content, /upstream_status,real_prompt_tokens,upstream_cached_tokens/);
    assert.match(csvOut.content, /,502,120,80,/);
});

test('coding agent Plan A + B policy controls, presets, and telemetry chips render cleanly', async () => {
    const { context, get, requests } = setup([
        {
            data: {
                metrics: {
                    requests_total: 12,
                    tool_result_compacted_total: 4,
                    tool_result_distilled_total: 3,
                    literal_repair_attempt_total: 5,
                    literal_repair_success_total: 4
                },
                proxy_speed: {
                    dry_run: false,
                    skip_cache_control: true,
                    compress_developer: false,
                    compress_tool_results: true,
                    auto_repair_literals: false,
                    compress_tool_descriptions: false,
                    tool_result_distill: 'off',
                    compile_budget: '5s',
                    async_warmup: true,
                    local_fast_path: true,
                    warmup_user_min_hits: 2,
                    tool_result_keep_recent: 2
                },
                logs: []
            }
        },
        {
            data: {
                status: 'ok',
                proxy_speed: {
                    dry_run: false,
                    skip_cache_control: true,
                    compress_developer: true,
                    compress_tool_results: true,
                    auto_repair_literals: true,
                    compress_tool_descriptions: true,
                    tool_result_distill: 'epoch',
                    compile_budget: '5s',
                    async_warmup: true,
                    local_fast_path: true,
                    warmup_user_min_hits: 2,
                    tool_result_keep_recent: 2
                }
            }
        },
        {
            data: {
                status: 'ok',
                proxy_speed: {
                    dry_run: false,
                    skip_cache_control: true,
                    compress_developer: true,
                    compress_tool_results: true,
                    auto_repair_literals: true,
                    compress_tool_descriptions: true,
                    tool_result_distill: 'aggressive',
                    compile_budget: '5s',
                    async_warmup: true,
                    local_fast_path: true,
                    warmup_user_min_hits: 2,
                    tool_result_keep_recent: 2
                }
            }
        },
        {
            data: {
                status: 'ok',
                proxy_speed: {
                    dry_run: false,
                    skip_cache_control: true,
                    compress_developer: false,
                    compress_tool_results: true,
                    auto_repair_literals: false,
                    compress_tool_descriptions: false,
                    tool_result_distill: 'off',
                    compile_budget: '5s',
                    async_warmup: true,
                    local_fast_path: true,
                    warmup_user_min_hits: 2,
                    tool_result_keep_recent: 2
                }
            }
        }
    ]);

    await context.loadLogs();
    assert.equal(get('policyAutoRepairLiteralsCheck').checked, false);
    assert.equal(get('policyCompressToolDescCheck').checked, false);
    assert.equal(get('policyToolResultDistillSelect').value, 'off');
    const metricsBefore = get('proxyMetricsBar').textContent;
    assert.match(metricsBefore, /字面量修复 4\/5/);
    assert.match(metricsBefore, /历史工具蒸馏 3/);

    await context.applyProxyPolicyPreset('coding_cached');
    assert.deepEqual(JSON.parse(requests[1].options.body), {
        action: 'update_policy',
        compress_developer: true,
        auto_repair_literals: true,
        compress_tool_descriptions: true,
        tool_result_distill: 'epoch',
        skip_cache_control: true
    });
    assert.equal(get('policyAutoRepairLiteralsCheck').checked, true);
    assert.equal(get('policyCompressToolDescCheck').checked, true);
    assert.equal(get('policyToolResultDistillSelect').value, 'epoch');
    const metricsCached = get('proxyMetricsBar').textContent;
    assert.match(metricsCached, /字面量自动修复/);
    assert.match(metricsCached, /工具描述深压/);
    assert.match(metricsCached, /工具蒸馏\(epoch\)/);

    await context.updateToolResultDistillPolicy('aggressive');
    assert.deepEqual(JSON.parse(requests[2].options.body), {
        action: 'update_policy',
        tool_result_distill: 'aggressive'
    });
    assert.equal(get('policyToolResultDistillSelect').value, 'aggressive');

    await context.applyProxyPolicyPreset('conservative');
    assert.deepEqual(JSON.parse(requests[3].options.body), {
        action: 'update_policy',
        compress_developer: false,
        auto_repair_literals: false,
        compress_tool_descriptions: false,
        tool_result_distill: 'off',
        skip_cache_control: true
    });
    assert.equal(get('policyToolResultDistillSelect').value, 'off');
});

test('history audit tab loads summary/entries, filters, expands detail, exports safely and clears', async () => {
    const historyScript = uiModuleSources[uiModuleNames.indexOf('history.js')];
    const summaryEntry = {
        id: 'aud-h-1',
        created_at: '2026-12-09T20:00:00+08:00',
        timestamp: '2026-12-09 20:00:00',
        source: 'proxy',
        protocol: 'anthropic',
        role: 'system',
        decision: 'adopted',
        strategy: 'deep',
        validation_method: 'blind_read',
        upstream_status: 200,
        elapsed_ms: 420,
        cache_hit: false,
        redacted: true,
        ratio: '400→200 tok (-50%)',
        saved_tokens: 200,
        original_tokens: 400,
        compiled_tokens: 200,
        original_chars: 1200,
        compiled_chars: 600,
        reason: '语义等价压缩',
        text_omitted: true,
        original: '',
        compiled: ''
    };
    const compileEntry = {
        id: 'cmp-h-2',
        created_at: '2026-12-09 19:58:00',
        timestamp: '2026-12-09 19:58:00',
        source: 'compile',
        protocol: 'compiler',
        role: 'compile',
        decision: 'failed',
        reason: '=CMD() sk-ant-rawsecret1234567890abcdef',
        original: 'Original sk-proj-rawsecret1234567890abcdef prompt',
        compiled: 'Failed output'
    };
    const responses = [
        {
            data: {
                entries: [summaryEntry, compileEntry],
                pagination: { page: 1, page_size: 20, total_entries: 2, filtered_total: 2, total_pages: 1 },
                summary: { total: 2, proxy_count: 1, compile_count: 1, adopted_count: 1, local_count: 0, dry_run_count: 0, error_count: 0, failed_count: 1, saved_tokens: 200, orig_tokens: 400, retention_days: 30 },
                storage: { entries: 2, max_entries: 2000, retention_days: 30, unique_bytes: 2048, logical_bytes: 4096, dedup_saved_bytes: 2048, max_bytes: 16777216, evicted_bodies: 0 }
            }
        },
        {
            data: {
                entry: {
                    ...summaryEntry,
                    text_omitted: false,
                    original: 'Full redacted original prompt body.',
                    compiled: 'Full concise compiled prompt body.'
                }
            }
        },
        {
            data: {
                entries: [compileEntry],
                pagination: { page: 1, page_size: 20, total_entries: 2, filtered_total: 1, total_pages: 1 },
                summary: { total: 1, proxy_count: 0, compile_count: 1, adopted_count: 0, local_count: 0, dry_run_count: 0, error_count: 0, failed_count: 1, saved_tokens: 0, orig_tokens: 0, retention_days: 30 },
                storage: { entries: 2, max_entries: 2000, retention_days: 30, unique_bytes: 2048, logical_bytes: 4096, dedup_saved_bytes: 2048, max_bytes: 16777216, evicted_bodies: 0 }
            }
        },
        { data: { status: 'cleared' } },
        {
            data: {
                entries: [],
                pagination: { page: 1, page_size: 20, total_entries: 0, filtered_total: 0, total_pages: 1 },
                summary: { total: 0, proxy_count: 0, compile_count: 0, adopted_count: 0, local_count: 0, dry_run_count: 0, error_count: 0, failed_count: 0, saved_tokens: 0, orig_tokens: 0, retention_days: 30 },
                storage: { entries: 0, max_entries: 2000, retention_days: 30, unique_bytes: 0, logical_bytes: 0, dedup_saved_bytes: 0, max_bytes: 16777216, evicted_bodies: 0 }
            }
        }
    ];
    const { context, get, requests } = setup(responses);
    vm.runInContext(historyScript, context);

    await context.loadAuditHistory();
    assert.match(requests[0].url, /\/api\/history\?view=summary/);
    assert.equal(get('historyCountBadge').textContent, '2');
    assert.equal(get('historyCountBadge').classList.contains('hidden'), false);
    assert.match(get('historySummaryBar').textContent, /匹配记录.*2/);
    assert.match(get('historySummaryBar').textContent, /SHA-256 去重省 2\.0 KB/);
    assert.match(get('historyContainer').textContent, /透明代理/);
    assert.match(get('historyContainer').textContent, /编译台/);
    assert.match(get('historyContainer').textContent, /HTTP 200/);
    assert.match(get('historyPaginationBar').textContent, /第 1 \/ 1 页/);

    // Expanding omitted entry fetches /api/history?id=... and renders full diff.
    context.toggleHistoryEntryExpand(summaryEntry);
    await new Promise(resolve => setImmediate(resolve));
    assert.equal(requests[1].url, '/api/history?id=aud-h-1');
    assert.match(get('historyContainer').textContent, /Full redacted original prompt body\./);
    assert.match(get('historyContainer').textContent, /Full concise compiled prompt body\./);

    // Filter by source/protocol/decision triggers filtered query.
    get('historyProtocolSelect').value = 'compiler';
    get('historyDecisionSelect').value = 'failed';
    context.setHistorySourceFilter('compile');
    await new Promise(resolve => setImmediate(resolve));
    assert.match(requests[2].url, /source=compile/);
    assert.match(requests[2].url, /protocol=compiler/);
    assert.match(requests[2].url, /decision=failed/);

    // Safe export neutralizes CSV formula prefixes and redacts secrets.
    const csvExport = context.buildAuditHistoryExport('csv', [compileEntry]);
    assert.doesNotMatch(csvExport.content, /sk-ant-rawsecret1234567890abcdef|sk-proj-rawsecret1234567890abcdef/);
    assert.match(csvExport.content, /'=CMD\(\)/);

    const jsonExport = context.buildAuditHistoryExport('json', [compileEntry]);
    assert.doesNotMatch(jsonExport.content, /sk-ant-rawsecret1234567890abcdef|sk-proj-rawsecret1234567890abcdef/);

    // Clear history sends DELETE /api/history and refreshes to empty state.
    await context.clearAuditHistoryLogs();
    assert.equal(requests[3].url, '/api/history');
    assert.equal(requests[3].options.method, 'DELETE');
    assert.equal(get('historyCountBadge').classList.contains('hidden'), true);
});

test('loadLogs supersedes stale in-flight requests and clearLogs always refreshes post-DELETE', async () => {
    const page1All = {
        pagination: { page: 1, page_size: 20, total_logs: 2, filtered_total: 2, total_pages: 1 },
        metrics: { requests_total: 2 },
        logs: [{ id: 'log-1', timestamp: '10:00:01', protocol: 'openai', role: 'system', decision: 'kept_original', reason: 'initial entry', original: 'orig1', compiled: 'orig1' }]
    };
    const adoptedPayload = {
        pagination: { page: 1, page_size: 20, total_logs: 2, filtered_total: 1, total_pages: 1 },
        metrics: { requests_total: 2 },
        logs: [{ id: 'log-2', timestamp: '10:00:02', protocol: 'openai', role: 'system', decision: 'adopted', reason: 'adopted winner', original: 'orig2', compiled: 'comp2' }]
    };
    const stalePayload = {
        pagination: { page: 2, page_size: 20, total_logs: 2, filtered_total: 2, total_pages: 2 },
        metrics: { requests_total: 1 },
        logs: [{ id: 'log-stale', timestamp: '09:59:00', protocol: 'openai', role: 'user', decision: 'kept_original', reason: 'stale slow response', original: 'stale', compiled: 'stale' }]
    };
    const clearedPayload = {
        pagination: { page: 1, page_size: 20, total_logs: 0, filtered_total: 0, total_pages: 1 },
        metrics: { requests_total: 0 },
        logs: []
    };

    let resolveSlowPoll;
    let rejectSlowError;
    let resolvePreDeletePoll;
    const { context, get, requests } = setup([
        { data: page1All },
        () => new Promise(resolve => { resolveSlowPoll = resolve; }),
        { data: adoptedPayload },
        () => new Promise((_, reject) => { rejectSlowError = reject; }),
        { data: adoptedPayload },
        () => new Promise(resolve => { resolvePreDeletePoll = resolve; }),
        { data: { status: 'cleared' } },
        { data: clearedPayload }
    ]);

    await context.loadLogs();
    assert.match(get('logsContainer').textContent, /initial entry/);

    // Start slow poll, then immediately switch filter before poll finishes.
    const slowPollPromise = context.loadLogs();
    assert.ok(requests[1].options.signal, 'loadLogs must pass AbortSignal');
    assert.equal(requests[1].options.signal.aborted, false);

    context.setProxyLogFilter('adopted');
    assert.equal(requests[1].options.signal.aborted, true);
    await new Promise(resolve => setImmediate(resolve));
    assert.match(get('logsContainer').textContent, /adopted winner/);

    // Late resolution of superseded slow poll must NOT overwrite newer filter state.
    resolveSlowPoll({ data: stalePayload });
    await slowPollPromise;
    assert.match(get('logsContainer').textContent, /adopted winner/);
    assert.doesNotMatch(get('logsContainer').textContent, /stale slow response/);

    // Late non-abort error from superseded request must NOT show stale error banner.
    const slowErrPromise = context.loadLogs();
    const freshPromise = context.loadLogs();
    await freshPromise;
    rejectSlowError(new Error('stale timeout'));
    await slowErrPromise;
    assert.equal(get('logsError').classList.contains('hidden'), true);

    // clearLogs aborts in-flight poll and still runs post-DELETE loadLogs refresh.
    const preDeletePoll = context.loadLogs();
    await context.clearLogs();
    assert.equal(requests[5].options.signal.aborted, true);
    assert.equal(requests[6].options.method, 'DELETE');
    assert.equal(requests[6].url, '/api/logs');
    assert.match(requests[7].url, /^\/api\/logs\?view=summary/);
    assert.equal(get('logCountBadge').classList.contains('hidden'), true);

    // Stale pre-DELETE poll resolving afterwards cannot resurrect cleared logs.
    resolvePreDeletePoll({ data: stalePayload });
    await preDeletePoll;
    assert.equal(get('logCountBadge').classList.contains('hidden'), true);
    assert.doesNotMatch(get('logsContainer').textContent, /stale slow response/);
});

test('loadAuditHistory supersedes stale in-flight requests and clearAuditHistoryLogs always refreshes post-DELETE', async () => {
    const historyScript = uiModuleSources[uiModuleNames.indexOf('history.js')];
    const staleEntry = {
        id: 'hist-stale', created_at: '2026-12-10 10:00:00', timestamp: '2026-12-10 10:00:00',
        source: 'proxy', protocol: 'openai', role: 'system', decision: 'kept_original',
        reason: 'stale history row', original: 'stale', compiled: 'stale'
    };
    const compileEntry = {
        id: 'hist-compile', created_at: '2026-12-10 10:05:00', timestamp: '2026-12-10 10:05:00',
        source: 'compile', protocol: 'compiler', role: 'compile', decision: 'adopted',
        reason: 'compile history winner', original: 'orig', compiled: 'comp'
    };
    const compilePayload = {
        entries: [compileEntry],
        pagination: { page: 1, page_size: 20, total_entries: 2, filtered_total: 1, total_pages: 1 },
        summary: { total: 1, proxy_count: 0, compile_count: 1, adopted_count: 1 },
        storage: { entries: 2, max_entries: 2000, retention_days: 30, unique_bytes: 512, max_bytes: 16777216 }
    };
    const stalePayload = {
        entries: [staleEntry],
        pagination: { page: 2, page_size: 20, total_entries: 2, filtered_total: 2, total_pages: 2 },
        summary: { total: 2, proxy_count: 1, compile_count: 1, adopted_count: 1 },
        storage: { entries: 2, max_entries: 2000, retention_days: 30, unique_bytes: 512, max_bytes: 16777216 }
    };
    const emptyPayload = {
        entries: [],
        pagination: { page: 1, page_size: 20, total_entries: 0, filtered_total: 0, total_pages: 1 },
        summary: { total: 0, proxy_count: 0, compile_count: 0, adopted_count: 0 },
        storage: { entries: 0, max_entries: 2000, retention_days: 30, unique_bytes: 0, max_bytes: 16777216 }
    };

    let resolveSlowHistory;
    let rejectSlowHistoryErr;
    let resolvePreDeleteHistory;
    const { context, get, requests } = setup([
        () => new Promise(resolve => { resolveSlowHistory = resolve; }),
        { data: compilePayload },
        () => new Promise((_, reject) => { rejectSlowHistoryErr = reject; }),
        { data: compilePayload },
        () => new Promise(resolve => { resolvePreDeleteHistory = resolve; }),
        { data: { status: 'cleared' } },
        { data: emptyPayload }
    ]);
    vm.runInContext(historyScript, context);
    get('historyError').className = 'audit-bar is-error hidden';

    const slowHistoryPromise = context.loadAuditHistory();
    assert.ok(requests[0].options.signal, 'loadAuditHistory must pass AbortSignal');
    assert.equal(requests[0].options.signal.aborted, false);

    context.setHistorySourceFilter('compile');
    assert.equal(requests[0].options.signal.aborted, true);
    await new Promise(resolve => setImmediate(resolve));
    assert.match(get('historyContainer').textContent, /compile history winner/);

    resolveSlowHistory({ data: stalePayload });
    await slowHistoryPromise;
    assert.match(get('historyContainer').textContent, /compile history winner/);
    assert.doesNotMatch(get('historyContainer').textContent, /stale history row/);

    const slowErrPromise = context.loadAuditHistory();
    const freshPromise = context.loadAuditHistory();
    await freshPromise;
    rejectSlowHistoryErr(new Error('stale history error'));
    await slowErrPromise;
    assert.equal(get('historyError').classList.contains('hidden'), true);

    const preDeleteHistory = context.loadAuditHistory();
    await context.clearAuditHistoryLogs();
    assert.equal(requests[4].options.signal.aborted, true);
    assert.equal(requests[5].options.method, 'DELETE');
    assert.equal(requests[5].url, '/api/history');
    assert.match(requests[6].url, /^\/api\/history\?view=summary/);
    assert.equal(get('historyCountBadge').classList.contains('hidden'), true);

    resolvePreDeleteHistory({ data: stalePayload });
    await preDeleteHistory;
    assert.equal(get('historyCountBadge').classList.contains('hidden'), true);
    assert.doesNotMatch(get('historyContainer').textContent, /stale history row/);
});

test('accessibility attributes, aria-pressed sync, theme tokens, and post-action button labels stay consistent', async () => {
    const historyScript = uiModuleSources[uiModuleNames.indexOf('history.js')];
    const css = fs.readFileSync(path.join(__dirname, 'ui', 'styles.css'), 'utf8');

    // Verify shipped HTML accessibility & layout classes.
    for (const id of ['tabBtnCompiler', 'tabBtnProxy', 'tabBtnInsights', 'tabBtnHistory', 'tabBtnDomains', 'tabBtnSettings']) {
        const tag = html.match(new RegExp(`<button\\s+id="${id}"[^>]*>`))?.[0] || '';
        assert.ok(tag, `missing nav button ${id}`);
        assert.match(tag, /\baria-label="[^"]+"/);
        assert.match(tag, /\btitle="[^"]+"/);
    }
    for (const id of ['proxyLogSearchInput', 'historySearchInput']) {
        const tag = html.match(new RegExp(`<input\\s+id="${id}"[^>]*>`))?.[0] || '';
        assert.ok(tag, `missing search input ${id}`);
        assert.match(tag, /\baria-label="[^"]+"/);
    }
    assert.match(html, /id="historySummaryBar"[^>]*class="proxy-metrics-shell hidden"/);
    assert.doesNotMatch(html, /proxy-metrics-wrap/);

    // Verify CSS theme & disabled copy button styles without 999px capsules.
    assert.match(css, /\.proxy-kpi-value\.is-accent\s*\{\s*color:\s*var\(--accent\);/);
    assert.doesNotMatch(css, /border-radius:\s*999(?:9)?px/);

    const { context, get } = setup([
        { status: 200, headers: { get: () => 'dry-run-hit' }, data: {} },
        { data: { logs: [] } },
        { status: 500, data: { detail: 'probe error' } },
        { status: 200, headers: { get: () => 'dry-run-hit' }, data: {} },
        { data: { logs: [] } },
        { data: { char_count: 120, estimated_tokens: 40, local_save_pct: 10, suggested_domains: [] } },
        { status: 500, data: { detail: 'analyze failed' } }
    ]);
    vm.runInContext(historyScript, context);

    // Filter pill aria-pressed sync in proxy.js and history.js.
    context.setProxyLogFilter('local_fast');
    assert.equal(get('filterBtn-local_fast').getAttribute('aria-pressed'), 'true');
    assert.equal(get('filterBtn-all').getAttribute('aria-pressed'), 'false');
    assert.equal(get('filterBtn-adopted').getAttribute('aria-pressed'), 'false');

    context.setHistorySourceFilter('compile');
    assert.equal(get('historySource-compile').getAttribute('aria-pressed'), 'true');
    assert.equal(get('historySource-all').getAttribute('aria-pressed'), 'false');
    assert.equal(get('historySource-proxy').getAttribute('aria-pressed'), 'false');

    // Top-right probe button restores to '测试链路' on both success and failure.
    get('proxyDryRunProbeBtn').textContent = '测试链路';
    await context.runProxyDryRunProbe(get('proxyDryRunProbeBtn'));
    assert.equal(get('proxyDryRunProbeBtn').disabled, false);
    assert.equal(get('proxyDryRunProbeBtn').textContent, '测试链路');

    await context.runProxyDryRunProbe();
    assert.equal(get('proxyDryRunProbeBtn').disabled, false);
    assert.equal(get('proxyDryRunProbeBtn').textContent, '测试链路');

    // Guide probe button restores its own label without mutating #proxyDryRunProbeBtn.
    const guideBtn = { textContent: '发送一条测试请求 (Dry-Run)', disabled: false };
    await context.runProxyDryRunProbe(guideBtn);
    assert.equal(guideBtn.disabled, false);
    assert.equal(guideBtn.textContent, '发送一条测试请求 (Dry-Run)');
    assert.equal(get('proxyDryRunProbeBtn').textContent, '测试链路');

    // Analyze prompt button restores to '诊断' on both success and failure.
    get('analyzePromptBtn').textContent = '诊断';
    await context.runPromptAnalysis();
    assert.equal(get('analyzePromptBtn').disabled, false);
    assert.equal(get('analyzePromptBtn').textContent, '诊断');

    await context.runPromptAnalysis();
    assert.equal(get('analyzePromptBtn').disabled, false);
    assert.equal(get('analyzePromptBtn').textContent, '诊断');

    // Domain symbol mismatch warning uses CSS variable var(--danger), not hardcoded #fda4af.
    const domainsJs = fs.readFileSync(path.join(__dirname, 'ui', 'domains.js'), 'utf8');
    assert.doesNotMatch(domainsJs, /#fda4af/i);
    assert.match(domainsJs, /warning\.style\.color\s*=\s*'var\(--danger\)'/);
});

test('BABEL_AUTH_TOKEN header injection works across fetchJSON, fetchCompileStream and loadSavingsInsights', async () => {
    const insightsScript = uiModuleSources[uiModuleNames.indexOf('insights.js')];
    const { context, requests, session } = setup([
        { data: configFixture() },
        { data: result() },
        { data: { range: '24h', totals: { orig_tokens: 0, saved_tokens: 0, events: 0 }, points: [] } },
        { data: configFixture() },
        { data: result() },
        { data: { range: '24h', totals: { orig_tokens: 100, saved_tokens: 40, ratio_pct: 40, events: 1 }, points: [] } },
        { data: configFixture() }
    ]);
    vm.runInContext(insightsScript, context);

    // Without token: localhost requests omit X-Babel-Auth-Token.
    await context.loadInitConfig();
    assert.equal(requests[0].options.headers?.['X-Babel-Auth-Token'], undefined);
    await context.runCompile();
    assert.equal(requests[1].options.headers['X-Babel-Auth-Token'], undefined);
    await context.loadSavingsInsights('24h');
    assert.equal(requests[2].url, '/api/savings?range=24h');
    assert.equal(requests[2].options.headers?.['X-Babel-Auth-Token'], undefined);

    // With token in sessionStorage: all /api/* paths attach X-Babel-Auth-Token.
    context.setBabelAuthToken('adm-secret-token');
    assert.equal(session.get('babel_auth_token'), 'adm-secret-token');

    await context.loadInitConfig();
    assert.equal(requests[3].options.headers['X-Babel-Auth-Token'], 'adm-secret-token');

    await context.runCompile();
    assert.equal(requests[4].url, '/api/compile/stream');
    assert.equal(requests[4].options.headers['Content-Type'], 'application/json');
    assert.equal(requests[4].options.headers['X-Babel-Auth-Token'], 'adm-secret-token');

    await context.loadSavingsInsights('24h');
    assert.equal(requests[5].url, '/api/savings?range=24h');
    assert.equal(requests[5].options.headers['X-Babel-Auth-Token'], 'adm-secret-token');

    // Clearing token removes it from sessionStorage and stops sending header.
    context.clearBabelAuthTokenUI();
    assert.equal(session.has('babel_auth_token'), false);
    await context.loadInitConfig();
    assert.equal(requests[6].options.headers?.['X-Babel-Auth-Token'], undefined);
});

test('401 responses surface auth banner, avoid silent proxy swallow, and recover via inline submit and Settings', async () => {
    const insightsScript = uiModuleSources[uiModuleNames.indexOf('insights.js')];
    const auth401 = { status: 401, data: { detail: '缺少或无效的管理接口鉴权凭据' } };
    const { context, get, requests, session } = setup([
        auth401, // toggleLogRedaction -> 401
        auth401, // resetCircuitBreaker -> 401
        auth401, // loadSavingsInsights -> 401
        // submitAuthTokenBanner retries loadInitConfig, loadDomainPacks, loadLogs (since viewProxy visible)
        { data: configFixture() },
        { data: { domains: [{ name: 'common', label: '公共逻辑', version: 1, source: 'builtin', entries: [] }], public_symbols: [] } },
        { data: { logs: [{ id: 'ok-1', timestamp: '11:00:00', protocol: 'openai', role: 'system', decision: 'adopted', reason: 'recovered', original: 'orig', compiled: 'comp' }], metrics: { requests_total: 1 } } },
        // applySettingsAuthToken retries loadInitConfig and loadDomainPacks
        { data: configFixture() },
        { data: { domains: [{ name: 'common', label: '公共逻辑', version: 1, source: 'builtin', entries: [] }], public_symbols: [] } }
    ]);
    vm.runInContext(insightsScript, context);
    get('viewProxy').classList.remove('hidden');
    get('viewInsights').classList.add('hidden');
    get('viewHistory').classList.add('hidden');

    await context.toggleLogRedaction(false);
    assert.equal(get('authBanner').classList.contains('hidden'), false);
    assert.equal(get('logsError').classList.contains('hidden'), false);
    assert.match(get('logsError').textContent, /切换凭据脱敏失败/);

    get('authBanner').classList.add('hidden');
    get('logsError').classList.add('hidden');
    await context.resetCircuitBreaker();
    assert.equal(get('authBanner').classList.contains('hidden'), false);
    assert.equal(get('logsError').classList.contains('hidden'), false);
    assert.match(get('logsError').textContent, /重置熔断器失败/);

    get('authBanner').classList.add('hidden');
    await context.loadSavingsInsights('1h');
    assert.equal(get('authBanner').classList.contains('hidden'), false);
    assert.match(get('insightsEmpty').textContent, /加载节省趋势失败/);

    // Enter token in inline banner and submit -> saves to sessionStorage, hides banner, retries views.
    get('authTokenInput').value = '  token-from-banner  ';
    const submitted = await context.submitAuthTokenBanner({ preventDefault() {} });
    assert.equal(submitted, true);
    assert.equal(session.get('babel_auth_token'), 'token-from-banner');
    assert.equal(get('authBanner').classList.contains('hidden'), true);
    assert.equal(get('logsError').classList.contains('hidden'), true);
    assert.match(get('logsContainer').textContent, /recovered/);
    assert.equal(requests[3].options.headers['X-Babel-Auth-Token'], 'token-from-banner');
    assert.equal(requests[4].options.headers['X-Babel-Auth-Token'], 'token-from-banner');
    assert.equal(requests[5].options.headers['X-Babel-Auth-Token'], 'token-from-banner');
    assert.match(get('cfgAuthTokenStatus').textContent, /已保存/);

    // Update token via Settings and clear via clearBabelAuthTokenUI.
    get('viewProxy').classList.add('hidden');
    get('cfgAdminAuthToken').value = 'token-from-settings';
    const applied = await context.applySettingsAuthToken();
    assert.equal(applied, true);
    assert.equal(session.get('babel_auth_token'), 'token-from-settings');
    assert.equal(requests[6].options.headers['X-Babel-Auth-Token'], 'token-from-settings');
    context.clearBabelAuthTokenUI();
    assert.equal(session.has('babel_auth_token'), false);
    assert.match(get('cfgAuthTokenStatus').textContent, /未设置/);
});

test('zero-saving percentages omit negative sign, history subline is clear, and QA CSS/HTML invariants hold', () => {
    const historyScript = uiModuleSources[uiModuleNames.indexOf('history.js')];
    const css = fs.readFileSync(path.join(__dirname, 'ui', 'styles.css'), 'utf8');
    const { context, get } = setup();
    vm.runInContext(historyScript, context);

    context.renderProxyMetrics({
        requests_total: 1,
        adopted_total: 0,
        dry_run_total: 1,
        dry_run_orig_tokens_total: 100,
        dry_run_potential_saved_tokens_total: 0,
        dry_run_would_adopt_total: 0
    });
    const proxyMetricsText = get('proxyMetricsBar').textContent;
    assert.match(proxyMetricsText, /Dry 0%/);
    assert.match(proxyMetricsText, /Dry-Run 预计可省: 0 \(0%\)/);
    assert.doesNotMatch(proxyMetricsText, /-0\.0%/);

    context.renderHistorySummary({
        total: 1,
        proxy_count: 1,
        compile_count: 0,
        adopted_count: 1,
        local_count: 0,
        saved_tokens: 28,
        orig_tokens: 162
    }, {});
    assert.match(get('historySummaryBar').textContent, /样本 162 tok \(-17%\)/);
    assert.doesNotMatch(get('historySummaryBar').textContent, /样本压缩.*->/);

    context.renderHistorySummary({
        total: 1,
        proxy_count: 1,
        compile_count: 0,
        adopted_count: 0,
        local_count: 0,
        saved_tokens: 0,
        orig_tokens: 162
    }, {});
    assert.match(get('historySummaryBar').textContent, /样本 162 tok \(0%\)/);

    // CSS & HTML QA fixes (sticky bottom, narrow tabs, history header, WCAG contrast, endpoint strip & auth token width)
    assert.match(css, /\[data-theme="dark"\][\s\S]*?--text-3:\s*#858590;/);
    assert.match(css, /\[data-theme="light"\][\s\S]*?--text-3:\s*#6c6c76;[\s\S]*?--success:\s*#19784c;[\s\S]*?--warning:\s*#945c04;/);
    assert.match(css, /\.settings-actions\s*\{[\s\S]*?bottom:\s*calc\(-1 \* var\(--page-pb, 48px\)\);/);
    assert.match(css, /@media\s*\(max-width:\s*960px\)[\s\S]*?--page-pb:\s*36px;[\s\S]*?\.guide-tabs\s*\{[\s\S]*?flex-wrap:\s*nowrap;[\s\S]*?overflow-x:\s*auto;/);
    assert.match(css, /#viewHistory\s+\.page-heading\s*\{[^}]*max-width:\s*620px;/);
    assert.match(css, /\.input-sm\.auth-token-input\s*\{\s*width:\s*min\(264px,\s*100%\);/);
    assert.match(css, /\.endpoint-strip-list\s*\{[\s\S]*?gap:\s*5px;[\s\S]*?flex-wrap:\s*wrap;/);
    assert.match(css, /\.endpoint-chip\s+\.btn-xs\s*\{[^}]*padding:\s*0 5px;/);
    assert.match(html, /id="historySearchInput"[^>]*placeholder="搜索角色 \/ 原因 \/ 正文"/);
});

test('renderProxyMetrics, renderHistorySummary, and pagination bars skip redundant DOM rebuilds on unchanged polls', async () => {
    const historyScript = uiModuleSources[uiModuleNames.indexOf('history.js')];
    const proxyPage = {
        metrics: { requests_total: 5, adopted_total: 2, adopted_orig_tokens_total: 500, adopted_saved_tokens_total: 200 },
        proxy_speed: { dry_run: false, compile_budget: '5s', async_warmup: true, local_fast_path: true },
        roi: { compiler_calls: 1, compiler_total_tokens: 50, adopted_saved_tokens: 200, net_saved_tokens: 150 },
        pagination: { page: 1, page_size: 20, total_logs: 5, filtered_total: 5, total_pages: 1 },
        storage: { entries: 5, max_entries: 500, unique_bytes: 1024, max_bytes: 8388608 },
        logs: [{ id: 'p-1', timestamp: '10:00:00', protocol: 'openai', role: 'system', decision: 'adopted', reason: 'ok', original: '', compiled: '', text_omitted: true, original_chars: 100, compiled_chars: 50 }]
    };
    const proxyUpdated = {
        ...proxyPage,
        metrics: { ...proxyPage.metrics, requests_total: 6 }
    };
    const histPage = {
        entries: [{ id: 'h-1', created_at: '2026-12-10 10:00:00', timestamp: '2026-12-10 10:00:00', source: 'proxy', protocol: 'openai', role: 'system', decision: 'adopted', reason: 'ok', original: '', compiled: '', text_omitted: true, original_chars: 100, compiled_chars: 50 }],
        pagination: { page: 1, page_size: 20, total_entries: 3, filtered_total: 3, total_pages: 1 },
        summary: { total: 3, proxy_count: 3, compile_count: 0, adopted_count: 2, local_count: 1, saved_tokens: 200, orig_tokens: 500, retention_days: 30 },
        storage: { entries: 3, max_entries: 2000, retention_days: 30, unique_bytes: 1024, max_bytes: 16777216 }
    };
    const histUpdated = {
        ...histPage,
        summary: { ...histPage.summary, saved_tokens: 260 }
    };

    const { context, get } = setup([
        { data: proxyPage },
        { data: proxyPage },
        { data: proxyUpdated },
        { data: histPage },
        { data: histPage },
        { data: histUpdated }
    ]);
    vm.runInContext(historyScript, context);

    const countClears = el => {
        let clears = 0;
        let text = el._text || '';
        Object.defineProperty(el, 'innerHTML', {
            configurable: true,
            set(value) {
                if (value === '') clears++;
                text = String(value);
                el._text = text;
                el.children = [];
            },
            get() { return text; }
        });
        return () => clears;
    };

    const proxyMetricsClears = countClears(get('proxyMetricsBar'));
    const proxyPageClears = countClears(get('proxyPaginationBar'));
    const histSummaryClears = countClears(get('historySummaryBar'));
    const histPageClears = countClears(get('historyPaginationBar'));

    await context.loadLogs();
    const metricsGrid1 = get('proxyMetricsBar').children[0];
    const proxyPageMeta1 = get('proxyPaginationBar').children[0];
    assert.ok(metricsGrid1);
    assert.ok(proxyPageMeta1);
    assert.equal(proxyMetricsClears(), 1);
    assert.equal(proxyPageClears(), 1);

    // Unchanged 3s poll must skip innerHTML = '' and keep DOM nodes intact.
    await context.loadLogs();
    assert.equal(get('proxyMetricsBar').children[0], metricsGrid1);
    assert.equal(get('proxyPaginationBar').children[0], proxyPageMeta1);
    assert.equal(proxyMetricsClears(), 1);
    assert.equal(proxyPageClears(), 1);

    // Changed metric value triggers metrics rebuild while unchanged pagination stays intact.
    await context.loadLogs();
    assert.notEqual(get('proxyMetricsBar').children[0], metricsGrid1);
    assert.equal(get('proxyPaginationBar').children[0], proxyPageMeta1);
    assert.equal(proxyMetricsClears(), 2);
    assert.equal(proxyPageClears(), 1);

    await context.loadAuditHistory();
    const histGrid1 = get('historySummaryBar').children[0];
    const histPageMeta1 = get('historyPaginationBar').children[0];
    assert.ok(histGrid1);
    assert.ok(histPageMeta1);
    assert.equal(histSummaryClears(), 1);
    assert.equal(histPageClears(), 1);

    // Unchanged history poll must skip innerHTML = '' and keep DOM nodes intact.
    await context.loadAuditHistory();
    assert.equal(get('historySummaryBar').children[0], histGrid1);
    assert.equal(get('historyPaginationBar').children[0], histPageMeta1);
    assert.equal(histSummaryClears(), 1);
    assert.equal(histPageClears(), 1);

    // Changed summary triggers summary rebuild while unchanged pagination stays intact.
    await context.loadAuditHistory();
    assert.notEqual(get('historySummaryBar').children[0], histGrid1);
    assert.equal(get('historyPaginationBar').children[0], histPageMeta1);
    assert.equal(histSummaryClears(), 2);
    assert.equal(histPageClears(), 1);
});

test('expandedProxyLogIds and expandedHistoryIds prune stale IDs when items leave the loaded page', async () => {
    const historyScript = uiModuleSources[uiModuleNames.indexOf('history.js')];
    const longBody = 'X'.repeat(7000);
    const proxyItem1 = { id: 'px-1', timestamp: '10:00:01', protocol: 'openai', role: 'system', decision: 'adopted', reason: 'ok', original: longBody, compiled: longBody, text_omitted: false };
    const proxyItem2 = { id: 'px-2', timestamp: '10:00:02', protocol: 'openai', role: 'user', decision: 'kept_original', reason: 'ok', original: 'a', compiled: 'a', text_omitted: false };
    const proxyItem3 = { id: 'px-3', timestamp: '10:00:03', protocol: 'openai', role: 'user', decision: 'adopted', reason: 'ok', original: 'b', compiled: 'c', text_omitted: false };

    const histItem1 = { id: 'hs-1', created_at: '2026-12-10 10:00:01', timestamp: '2026-12-10 10:00:01', source: 'proxy', protocol: 'openai', role: 'system', decision: 'adopted', reason: 'ok', original: longBody, compiled: longBody, text_omitted: false };
    const histItem2 = { id: 'hs-2', created_at: '2026-12-10 10:00:02', timestamp: '2026-12-10 10:00:02', source: 'compile', protocol: 'compiler', role: 'compile', decision: 'adopted', reason: 'ok', original: 'a', compiled: 'b', text_omitted: false };
    const histItem3 = { id: 'hs-3', created_at: '2026-12-10 10:00:03', timestamp: '2026-12-10 10:00:03', source: 'proxy', protocol: 'openai', role: 'user', decision: 'adopted', reason: 'ok', original: 'c', compiled: 'd', text_omitted: false };

    const { context } = setup([
        { data: { pagination: { page: 1, page_size: 20, total_logs: 2, filtered_total: 2, total_pages: 1 }, logs: [proxyItem1, proxyItem2] } },
        { data: { pagination: { page: 1, page_size: 20, total_logs: 3, filtered_total: 3, total_pages: 1 }, logs: [proxyItem1, proxyItem2] } },
        { data: { pagination: { page: 1, page_size: 20, total_logs: 3, filtered_total: 3, total_pages: 1 }, logs: [proxyItem3] } },
        { data: { pagination: { page: 1, page_size: 20, total_entries: 2, filtered_total: 2, total_pages: 1 }, summary: { total: 2 }, storage: { entries: 2 }, entries: [histItem1, histItem2] } },
        { data: { pagination: { page: 1, page_size: 20, total_entries: 3, filtered_total: 3, total_pages: 1 }, summary: { total: 3 }, storage: { entries: 3 }, entries: [histItem1, histItem2] } },
        { data: { pagination: { page: 1, page_size: 20, total_entries: 3, filtered_total: 3, total_pages: 1 }, summary: { total: 3 }, storage: { entries: 3 }, entries: [histItem3] } }
    ]);
    vm.runInContext(historyScript, context);

    await context.loadLogs();
    context.toggleProxyLogExpand(proxyItem1);
    vm.runInContext("expandedProxyLogCols.add('px-1:orig')", context);
    assert.equal(vm.runInContext('expandedProxyLogIds.has("px-1")', context), true);
    assert.equal(vm.runInContext('expandedProxyLogCols.has("px-1:orig")', context), true);

    // Item remains on page -> stays expanded.
    await context.loadLogs();
    assert.equal(vm.runInContext('expandedProxyLogIds.has("px-1")', context), true);
    assert.equal(vm.runInContext('expandedProxyLogCols.has("px-1:orig")', context), true);

    // Item scrolls out -> pruned cleanly.
    await context.loadLogs();
    assert.equal(vm.runInContext('expandedProxyLogIds.size', context), 0);
    assert.equal(vm.runInContext('expandedProxyLogCols.size', context), 0);

    await context.loadAuditHistory();
    context.toggleHistoryEntryExpand(histItem1);
    vm.runInContext("expandedHistoryCols.add('hs-1:orig')", context);
    assert.equal(vm.runInContext('expandedHistoryIds.has("hs-1")', context), true);
    assert.equal(vm.runInContext('expandedHistoryCols.has("hs-1:orig")', context), true);

    await context.loadAuditHistory();
    assert.equal(vm.runInContext('expandedHistoryIds.has("hs-1")', context), true);

    await context.loadAuditHistory();
    assert.equal(vm.runInContext('expandedHistoryIds.size', context), 0);
    assert.equal(vm.runInContext('expandedHistoryCols.size', context), 0);
});

test('exportProxySession and exportAuditHistory fetch paginated batches, respect safe caps, and keep small exports intact', async () => {
    const historyScript = uiModuleSources[uiModuleNames.indexOf('history.js')];
    const makeProxyLogs = (prefix, count, withSecretIndex = -1) => Array.from({ length: count }, (_, idx) => ({
        id: `${prefix}-${idx + 1}`,
        timestamp: '12:00:00',
        protocol: 'openai',
        role: 'user',
        decision: 'adopted',
        reason: 'ok',
        original: idx === withSecretIndex ? 'Authorization: Bearer sk-proj-secretBatchToken123456' : `orig-${idx + 1}`,
        compiled: `comp-${idx + 1}`
    }));
    const makeHistoryEntries = (prefix, count, withSecretIndex = -1) => Array.from({ length: count }, (_, idx) => ({
        id: `${prefix}-${idx + 1}`,
        created_at: '2026-12-10 12:00:00',
        timestamp: '2026-12-10 12:00:00',
        source: 'proxy',
        protocol: 'openai',
        role: 'user',
        decision: 'adopted',
        reason: idx === withSecretIndex ? '=CMD()' : 'ok',
        original: idx === withSecretIndex ? 'sk-ant-secretBatchHistory123456' : `orig-${idx + 1}`,
        compiled: `comp-${idx + 1}`
    }));

    const capPages = Array.from({ length: 20 }, (_, idx) => ({
        data: {
            pagination: { page: idx + 1, page_size: 100, total_logs: 2500, filtered_total: 2500, total_pages: 25 },
            logs: makeProxyLogs(`cap-${idx + 1}`, 100)
        }
    }));

    const responses = [
        // 1. Initial paginated loadLogs
        { data: { pagination: { page: 1, page_size: 20, total_logs: 150, filtered_total: 150, total_pages: 8 }, metrics: { requests_total: 150 }, logs: makeProxyLogs('view', 20) } },
        // 2-3. exportProxySession('json') paginated 100 + 50
        { data: { pagination: { page: 1, page_size: 100, total_logs: 150, filtered_total: 150, total_pages: 2 }, metrics: { requests_total: 150 }, logs: makeProxyLogs('p1', 100) } },
        { data: { pagination: { page: 2, page_size: 100, total_logs: 150, filtered_total: 150, total_pages: 2 }, logs: makeProxyLogs('p2', 50, 10) } },
        // 4. Initial paginated loadAuditHistory
        { data: { pagination: { page: 1, page_size: 20, total_entries: 120, filtered_total: 120, total_pages: 6 }, summary: { total: 120 }, storage: { entries: 120 }, entries: makeHistoryEntries('hv', 20) } },
        // 5-6. exportAuditHistory('json') paginated 100 + 20
        { data: { pagination: { page: 1, page_size: 100, total_entries: 120, filtered_total: 120, total_pages: 2 }, summary: { total: 120 }, storage: { entries: 120 }, entries: makeHistoryEntries('h1', 100) } },
        { data: { pagination: { page: 2, page_size: 100, total_entries: 120, filtered_total: 120, total_pages: 2 }, entries: makeHistoryEntries('h2', 20, 5) } },
        // 7. Small single-page CSV exportAuditHistory('csv')
        { data: { pagination: { page: 1, page_size: 100, total_entries: 2, filtered_total: 2, total_pages: 1 }, entries: makeHistoryEntries('small', 2, 0) } },
        // 8-27. exportProxySession('json') capped at 2000 (25 pages available -> stops at 20; 21st throws)
        ...capPages,
        () => { throw new Error('must not fetch page 21 beyond PROXY_EXPORT_MAX_RECORDS'); }
    ];

    const { context, get, requests } = setup(responses);
    vm.runInContext(historyScript, context);
    const exportedPayloads = [];
    context.Blob = class MockBlob {
        constructor(parts, opts) {
            this.parts = parts;
            this.type = opts?.type || '';
            exportedPayloads.push(parts.join(''));
        }
    };
    context.URL = { createObjectURL: () => 'blob:mock-export', revokeObjectURL: () => {} };

    await context.loadLogs();
    await context.exportProxySession('json');
    assert.equal(requests[1].url, '/api/logs?page=1&page_size=100');
    assert.equal(requests[2].url, '/api/logs?page=2&page_size=100');
    const proxyExported = JSON.parse(exportedPayloads[0]);
    assert.equal(proxyExported.logs.length, 150);
    assert.equal(exportedPayloads[0].includes('sk-proj-secretBatchToken123456'), false);
    assert.match(proxyExported.logs[110].original, /\*\*\*\[REDACTED\]/);
    assert.match(get('policySaveHint').textContent, /已导出 150 条脱敏代理记录/);

    await context.loadAuditHistory();
    const beforeHistReqCount = requests.length;
    await context.exportAuditHistory('json');
    assert.equal(requests.length - beforeHistReqCount, 2);
    assert.match(requests[beforeHistReqCount].url, /\/api\/history\?page=1&page_size=100/);
    assert.doesNotMatch(requests[beforeHistReqCount].url, /view=summary/);
    assert.match(requests[beforeHistReqCount + 1].url, /\/api\/history\?page=2&page_size=100/);
    const histExported = JSON.parse(exportedPayloads[1]);
    assert.equal(histExported.entries.length, 120);
    assert.equal(exportedPayloads[1].includes('sk-ant-secretBatchHistory123456'), false);
    assert.match(get('historySaveHint').textContent, /已导出 120 条历史审计记录/);

    await context.exportAuditHistory('csv');
    assert.equal(exportedPayloads[2].includes('sk-ant-secretBatchHistory123456'), false);
    assert.match(exportedPayloads[2], /'=CMD\(\)/);
    assert.match(get('historySaveHint').textContent, /已导出 2 条历史审计记录/);

    // Verify safe cap stops at 2000 (20 pages of 100) without requesting page 21.
    await context.exportProxySession('json');
    const cappedProxy = JSON.parse(exportedPayloads[3]);
    assert.equal(cappedProxy.logs.length, 2000);
    assert.match(get('policySaveHint').textContent, /已导出 2000 条脱敏代理记录.*已达单次导出上限 2000 条/);
});

test('paged exports deduplicate overlapping IDs when live traffic shifts pages mid-export', async () => {
    const historyScript = uiModuleSources[uiModuleNames.indexOf('history.js')];
    const makeItem = (id, source = 'proxy') => ({
        id,
        created_at: '2026-12-10 12:00:00',
        timestamp: '12:00:00',
        source,
        protocol: 'openai',
        role: 'user',
        decision: 'adopted',
        reason: 'ok',
        original: `orig-${id}`,
        compiled: `comp-${id}`
    });

    const proxyPage1Tail = makeItem('px-tail-overlap');
    const histPage1Tail = makeItem('hs-tail-overlap');

    const { context, get } = setup([
        // loadLogs initial
        { data: { pagination: { page: 1, page_size: 20, total_logs: 4, filtered_total: 4, total_pages: 1 }, logs: [makeItem('px-1')] } },
        // exportProxySession page 1 & page 2 (page 2 repeats px-tail-overlap at head)
        { data: { pagination: { page: 1, page_size: 100, total_logs: 4, filtered_total: 4, total_pages: 2 }, logs: [makeItem('px-1'), proxyPage1Tail] } },
        { data: { pagination: { page: 2, page_size: 100, total_logs: 5, filtered_total: 5, total_pages: 2 }, logs: [proxyPage1Tail, makeItem('px-3')] } },
        // loadAuditHistory initial
        { data: { pagination: { page: 1, page_size: 20, total_entries: 4, filtered_total: 4, total_pages: 1 }, summary: { total: 4 }, storage: { entries: 4 }, entries: [makeItem('hs-1')] } },
        // exportAuditHistory page 1 & page 2 (page 2 repeats hs-tail-overlap at head)
        { data: { pagination: { page: 1, page_size: 100, total_entries: 4, filtered_total: 4, total_pages: 2 }, summary: { total: 4 }, storage: { entries: 4 }, entries: [makeItem('hs-1'), histPage1Tail] } },
        { data: { pagination: { page: 2, page_size: 100, total_entries: 5, filtered_total: 5, total_pages: 2 }, entries: [histPage1Tail, makeItem('hs-3')] } }
    ]);
    vm.runInContext(historyScript, context);
    const exportedPayloads = [];
    context.Blob = class MockBlob {
        constructor(parts) { exportedPayloads.push(parts.join('')); }
    };
    context.URL = { createObjectURL: () => 'blob:mock-dedup', revokeObjectURL: () => {} };

    await context.loadLogs();
    await context.exportProxySession('json');
    const proxyExported = JSON.parse(exportedPayloads[0]);
    assert.deepEqual(proxyExported.logs.map(l => l.id), ['px-1', 'px-tail-overlap', 'px-3']);
    assert.match(get('policySaveHint').textContent, /已导出 3 条脱敏代理记录/);

    await context.loadAuditHistory();
    await context.exportAuditHistory('json');
    const histExported = JSON.parse(exportedPayloads[1]);
    assert.deepEqual(histExported.entries.map(e => e.id), ['hs-1', 'hs-tail-overlap', 'hs-3']);
    assert.match(get('historySaveHint').textContent, /已导出 3 条历史审计记录/);
});

test('narrow-mobile (<= 640px) CSS rules wrap pane-footer, log-row-right, and constrain guide-tabs without breaking themes or zero-capsule style', () => {
    const css = fs.readFileSync(path.join(__dirname, 'ui', 'styles.css'), 'utf8');

    // Compiler .pane-footer wraps cleanly on narrow screens while keeping desktop spacer behavior intact.
    assert.match(css, /\.pane-footer\s*\{[^}]*display:\s*flex;[^}]*flex-wrap:\s*wrap;/);
    assert.match(css, /\.log-row-primary\s*\{[^}]*min-width:\s*0;[^}]*max-width:\s*100%;/);
    assert.match(css, /\.log-row-right\s*\{[^}]*flex-wrap:\s*wrap;[^}]*max-width:\s*100%;[^}]*min-width:\s*0;/);
    assert.match(css, /\.log-role\s*\{[^}]*max-width:\s*100%;[^}]*overflow-wrap:\s*anywhere;/);
    assert.match(css, /\.guide\s*\{[^}]*min-width:\s*0;/);
    assert.match(css, /@media\s*\(max-width:\s*960px\)[\s\S]*?\.guide-tabs\s*\{[^}]*flex-wrap:\s*nowrap;[^}]*max-width:\s*100%;[^}]*min-width:\s*0;[^}]*overflow-x:\s*auto;/);

    const mobileMatch = css.match(/@media\s*\(max-width:\s*640px\)\s*\{([\s\S]*?)\n\}/);
    assert.ok(mobileMatch, '@media (max-width: 640px) block must exist');
    const mobileBlock = mobileMatch[1];
    assert.match(mobileBlock, /\.pane-footer\s*\{[^}]*gap:\s*8px 10px;/);
    assert.match(mobileBlock, /\.pane-footer\s+\.input-sm\s*\{\s*max-width:\s*100%;\s*\}/);
    assert.match(mobileBlock, /\.pane-footer\s+\.pane-footer-spacer\s*\{\s*display:\s*none;\s*\}/);
    assert.match(mobileBlock, /\.pane-footer\s+\.kbd-hint\s*\{\s*margin-left:\s*auto;\s*\}/);
    assert.match(mobileBlock, /\.log-row-primary,\s*\.log-row-right\s*\{[^}]*max-width:\s*100%;[^}]*min-width:\s*0;/);
    assert.match(mobileBlock, /\.log-row-right\s*\{[^}]*flex:\s*1 1 100%;[^}]*flex-shrink:\s*1;/);

    // Theme tokens and zero-capsule invariant remain intact.
    assert.match(css, /\[data-theme="night"\]/);
    assert.match(css, /\[data-theme="dark"\]/);
    assert.match(css, /\[data-theme="light"\]/);
    assert.doesNotMatch(css, /border-radius:\s*999(?:9)?px/);
});






