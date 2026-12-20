// ==UserScript==
// @name         Google IP 位置纠正批量上报
// @namespace    https://github.com/JJFLYCLOUD/GoogleNotCN
// @version      1.0.0
// @description  在 Google「报告 IP 问题」页面维护地区/IP 列表并一键批量提交
// @match        https://support.google.com/websearch/workflow/9308722*
// @grant        GM_getValue
// @grant        GM_setValue
// @run-at       document-idle
// ==/UserScript==

(function () {
    'use strict';

    const BASE_URL = 'https://support.google.com/websearch/workflow/9308722';
    const LIST_KEY = 'gnc_ip_report_list_v1';
    const STATE_KEY = 'gnc_ip_report_state_v1';
    const DEFAULT_LIST = `香港 1.1.1.1
台湾 2.2.2.2
日本 3.3.3.3`;

    // 地区别名用于匹配 Google 表单里的国家/地区选项（中英文均可）。
    // 未收录的地区会直接使用你在列表里填写的地区名称进行匹配。
    const REGION_ALIASES = {
        '香港': ['香港', '中国香港', '香港特别行政区', 'Hong Kong', 'HK'],
        '台湾': ['台湾', '台灣', '中国台湾', 'Taiwan', 'TW'],
        '日本': ['日本', 'Japan', 'JP'],
        '美国': ['美国', '美國', 'United States', 'United States of America', 'US', 'USA'],
        '英国': ['英国', '英國', 'United Kingdom', 'UK', 'GB'],
        '新加坡': ['新加坡', 'Singapore', 'SG'],
        '韩国': ['韩国', '韓國', 'South Korea', 'Republic of Korea', 'Korea', 'KR'],
        '德国': ['德国', '德國', 'Germany', 'DE'],
        '法国': ['法国', '法國', 'France', 'FR'],
        '加拿大': ['加拿大', 'Canada', 'CA'],
        '澳大利亚': ['澳大利亚', '澳洲', 'Australia', 'AU'],
        '马来西亚': ['马来西亚', '馬來西亞', 'Malaysia', 'MY'],
        '泰国': ['泰国', '泰國', 'Thailand', 'TH'],
        '越南': ['越南', 'Vietnam', 'VN'],
        '印度尼西亚': ['印度尼西亚', '印尼', 'Indonesia', 'ID'],
        '菲律宾': ['菲律宾', '菲律賓', 'Philippines', 'PH'],
        '荷兰': ['荷兰', '荷蘭', 'Netherlands', 'NL'],
        '土耳其': ['土耳其', 'Turkey', 'Türkiye', 'TR'],
        '沙特阿拉伯': ['沙特阿拉伯', '沙特', 'Saudi Arabia', 'SA'],
        '阿联酋': ['阿联酋', '阿拉伯联合酋长国', 'United Arab Emirates', 'UAE', 'AE'],
        '印度': ['印度', 'India', 'IN'],
        '俄罗斯': ['俄罗斯', '俄羅斯', 'Russia', 'RU'],
        '巴西': ['巴西', 'Brazil', 'BR'],
        '墨西哥': ['墨西哥', 'Mexico', 'MX'],
    };

    const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

    function gmGet(key, fallback) {
        try {
            if (typeof GM_getValue === 'function') return GM_getValue(key, fallback);
        } catch (e) { /* ignore */ }
        try {
            const raw = localStorage.getItem(key);
            return raw === null ? fallback : raw;
        } catch (e) {
            return fallback;
        }
    }

    function gmSet(key, value) {
        try {
            if (typeof GM_setValue === 'function') {
                GM_setValue(key, value);
                return;
            }
        } catch (e) { /* ignore */ }
        try {
            localStorage.setItem(key, value);
        } catch (e) { /* ignore */ }
    }

    function parseStoredList(raw) {
        if (typeof raw !== 'string' || raw.trim() === '') return null;
        try {
            const obj = JSON.parse(raw);
            if (obj && typeof obj.text === 'string') {
                return { text: obj.text, savedAt: Number(obj.savedAt) || 0 };
            }
        } catch (e) { /* 兼容旧版明文存储 */ }
        return { text: raw, savedAt: 0 };
    }

    function loadSavedList() {
        const candidates = [];
        const add = (raw) => {
            const parsed = parseStoredList(raw);
            if (parsed && parsed.text.trim()) candidates.push(parsed);
        };
        try {
            if (typeof GM_getValue === 'function') add(GM_getValue(LIST_KEY, ''));
        } catch (e) { /* ignore */ }
        try { add(localStorage.getItem(LIST_KEY)); } catch (e) { /* ignore */ }
        try { add(localStorage.getItem(LIST_KEY + '_backup')); } catch (e) { /* ignore */ }
        try { add(localStorage.getItem(LIST_KEY + '_backup2')); } catch (e) { /* ignore */ }
        if (!candidates.length) return '';
        candidates.sort((a, b) => (b.savedAt - a.savedAt) || (b.text.length - a.text.length));
        return candidates[0].text;
    }

    function persistSavedList(text) {
        const payload = JSON.stringify({ savedAt: Date.now(), text });
        try {
            if (typeof GM_setValue === 'function') GM_setValue(LIST_KEY, payload);
        } catch (e) { /* ignore */ }
        try { localStorage.setItem(LIST_KEY, payload); } catch (e) { /* ignore */ }
        try { localStorage.setItem(LIST_KEY + '_backup', payload); } catch (e) { /* ignore */ }
        try { localStorage.setItem(LIST_KEY + '_backup2', payload); } catch (e) { /* ignore */ }
        return payload;
    }

    function parseEntries(text) {
        const entries = [];
        const errors = [];
        text.split(/\r?\n/).forEach((line, idx) => {
            const trimmed = line.trim();
            if (!trimmed || trimmed.startsWith('#')) return;
            const m = trimmed.match(/^(.+?)[\s,，]+([0-9a-fA-F:.]+)$/);
            if (!m) {
                errors.push(`第 ${idx + 1} 行格式不是「地区 IP」: ${trimmed}`);
                return;
            }
            const region = m[1].trim();
            const ip = m[2].trim();
            const isIPv4 = /^(?:\d{1,3}\.){3}\d{1,3}$/.test(ip) &&
                ip.split('.').every((p) => Number(p) >= 0 && Number(p) <= 255);
            const isIPv6 = /^[0-9a-fA-F:]+$/.test(ip) && ip.includes(':');
            if (!isIPv4 && !isIPv6) {
                errors.push(`第 ${idx + 1} 行 IP 地址无效: ${trimmed}`);
                return;
            }
            entries.push({ region, ip });
        });
        return { entries, errors };
    }

    function normalize(text) {
        return String(text || '')
            .toLowerCase()
            .replace(/[\s\u00a0·・\-_/（）()]/g, '');
    }

    function aliasesFor(region) {
        const aliases = REGION_ALIASES[region] ? REGION_ALIASES[region].slice() : [];
        aliases.push(region);
        return aliases.map(normalize).filter(Boolean);
    }

    function isVisible(el) {
        if (!el || !el.isConnected) return false;
        const style = window.getComputedStyle(el);
        if (style.display === 'none' || style.visibility === 'hidden' || style.opacity === '0') return false;
        const rect = el.getBoundingClientRect();
        return rect.width > 0 && rect.height > 0;
    }

    function elementLabel(el) {
        const parts = [];
        const add = (v) => { if (v) parts.push(String(v)); };
        add(el.getAttribute('aria-label'));
        add(el.getAttribute('placeholder'));
        add(el.getAttribute('title'));
        add(el.getAttribute('name'));
        add(el.id);
        const labelledBy = (el.getAttribute('aria-labelledby') || '').split(/\s+/).filter(Boolean);
        labelledBy.forEach((id) => {
            const n = document.getElementById(id);
            if (n) add(n.innerText || n.textContent);
        });
        if (el.id) {
            try {
                const lab = document.querySelector(`label[for="${CSS.escape(el.id)}"]`);
                if (lab) add(lab.innerText || lab.textContent);
            } catch (e) { /* ignore */ }
        }
        const parentLabel = el.closest('label');
        if (parentLabel) add(parentLabel.innerText || parentLabel.textContent);
        // 有些表单把标题放在上一层容器里，向前找最近的文字作为补充。
        let parent = el.parentElement;
        for (let i = 0; parent && i < 3; i++, parent = parent.parentElement) {
            const txt = (parent.innerText || '').trim();
            if (txt && txt.length < 200) {
                add(txt);
                break;
            }
        }
        return parts.join(' ').toLowerCase();
    }

    function candidates(selector) {
        return Array.from(document.querySelectorAll(selector)).filter(isVisible);
    }

    function findIPInput() {
        const inputs = candidates('input, textarea').filter((el) => {
            const type = (el.getAttribute('type') || 'text').toLowerCase();
            return !['hidden', 'checkbox', 'radio', 'button', 'submit', 'file', 'email', 'password', 'search'].includes(type)
                && !el.readOnly && !el.disabled;
        });
        return inputs.find((el) => /\bip\b|ip地址|ip\s*address|ipv4|ipv6/.test(elementLabel(el))) ||
            inputs.find((el) => {
                const label = elementLabel(el);
                return /地址|address/.test(label) && !/邮箱|email|网址|url|网站/.test(label);
            }) || null;
    }

    function countrySelectorCandidates() {
        return candidates('select, input, [role="combobox"], button[aria-haspopup]').filter((el) => {
            if (el.tagName === 'INPUT') {
                const type = (el.getAttribute('type') || 'text').toLowerCase();
                if (['hidden', 'checkbox', 'radio', 'button', 'submit', 'file'].includes(type)) return false;
            }
            return true;
        });
    }

    function findCountryControl() {
        const all = countrySelectorCandidates();
        return all.find((el) => /国家|國家|地区|地區|country|region/.test(elementLabel(el))) || null;
    }

    function setNativeValue(el, value) {
        const proto = el.tagName === 'TEXTAREA' ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
        const setter = Object.getOwnPropertyDescriptor(proto, 'value');
        if (setter && setter.set) {
            setter.set.call(el, value);
        } else {
            el.value = value;
        }
        el.dispatchEvent(new Event('input', { bubbles: true }));
        el.dispatchEvent(new Event('change', { bubbles: true }));
    }

    function scoreOption(text, aliases) {
        const norm = normalize(text);
        if (!norm) return -1;
        let best = -1;
        aliases.forEach((alias, idx) => {
            if (norm === alias) best = Math.max(best, 1000 - idx);
            else if (norm.includes(alias) || alias.includes(norm)) best = Math.max(best, 500 - idx);
        });
        return best;
    }

    function pickBestOption(options, aliases) {
        let best = null;
        let bestScore = -1;
        options.forEach((opt) => {
            const text = (opt.innerText || opt.textContent || opt.getAttribute('aria-label') || '').trim();
            const score = scoreOption(text, aliases);
            if (score > bestScore) {
                bestScore = score;
                best = opt;
            }
        });
        return bestScore > 0 ? best : null;
    }

    async function chooseCountry(region) {
        const control = findCountryControl();
        if (!control) return false;
        const aliases = aliasesFor(region);

        if (control.tagName === 'SELECT') {
            const option = pickBestOption(Array.from(control.options), aliases);
            if (!option) return false;
            control.value = option.value;
            control.dispatchEvent(new Event('input', { bubbles: true }));
            control.dispatchEvent(new Event('change', { bubbles: true }));
            return true;
        }

        const inputInside = control.tagName === 'INPUT' ? control : control.querySelector('input');
        control.scrollIntoView({ block: 'center' });
        control.focus();
        control.click();
        await sleep(400);

        if (inputInside) {
            setNativeValue(inputInside, region);
            await sleep(700);
        }

        let options = candidates('[role="option"], [role="menuitem"], li[role="option"], .option, ul li');
            options = options.filter((el) => !el.closest('[role="listbox"]') || isVisible(el));
        let match = pickBestOption(options, aliases);
        if (!match && inputInside) {
            // 尝试用每个别名重新搜索一次，取第一个出现的匹配项。
            for (const alias of aliases) {
                setNativeValue(inputInside, alias);
                await sleep(500);
                options = candidates('[role="option"], [role="menuitem"], li[role="option"]');
                match = pickBestOption(options, aliases);
                if (match) break;
            }
        }
        if (!match) return false;
        match.scrollIntoView({ block: 'center' });
        match.click();
        await sleep(300);
        return true;
    }

    function findActionButton() {
        const els = candidates('button, [role="button"], input[type="submit"], input[type="button"], a[role="button"]');
        const scored = [];
        els.forEach((el) => {
            if (el.disabled || el.getAttribute('aria-disabled') === 'true') return;
            const text = ((el.innerText || el.value || el.getAttribute('aria-label') || '') + '').trim();
            if (!text) return;
            if (/取消|返回|上一步|back|cancel/i.test(text)) return;
            let score = 0;
            if (/继续|下一步|下一页|提交|发送|完成|continue|next|submit|send|done/i.test(text)) score += 10;
            if (el.tagName === 'BUTTON' || el.getAttribute('type') === 'submit') score += 2;
            if (/提交|submit|发送|send/i.test(text)) score += 5;
            if (score > 0) scored.push({ el, score, text });
        });
        scored.sort((a, b) => b.score - a.score);
        return scored.length ? scored[0].el : null;
    }

    function pageText() {
        return ((document.body && (document.body.innerText || document.body.textContent)) || '').trim();
    }

    function isSuccessPage() {
        const text = pageText();
        return /(已收到(您的)?(报告|回报)|收到您的(报告|回报)|感谢您的(报告|回报)|报告已提交|提交成功|已提交您的报告|We['’]ve received your report|Thank you for reporting|Thanks for reporting|Your report has been submitted|Report submitted)/i.test(text);
    }

    function currentEntry() {
        return state && state.queue && state.queue[state.index] ? state.queue[state.index] : null;
    }

    function saveState() {
        gmSet(STATE_KEY, JSON.stringify(state));
    }

    function loadState() {
        try {
            const raw = gmGet(STATE_KEY, '');
            if (!raw) return null;
            const obj = JSON.parse(raw);
            if (obj && Array.isArray(obj.queue)) return obj;
        } catch (e) { /* ignore */ }
        return null;
    }

    function setStatus(message, isError) {
        if (!statusEl) return;
        statusEl.textContent = message;
        statusEl.style.color = isError ? '#ff8a80' : '#d7ffd7';
    }

    let state = loadState() || { running: false, index: 0, clicks: 0, queue: [] };
    if (!state.running && state.queue.length && state.index >= state.queue.length) {
        // 已完成的历史状态不再自动继续。
        state.index = 0;
        state.queue = [];
    }

    function pause(message) {
        state.running = false;
        saveState();
        if (textarea) textarea.readOnly = false;
        setStatus(message + '（已暂停，可修正后点「继续」）', true);
        renderProgress();
    }

    async function completeCurrent() {
        const entry = currentEntry();
        setStatus(`第 ${state.index + 1}/${state.queue.length} 条已提交：${entry.region} ${entry.ip}`);
        state.index += 1;
        state.clicks = 0;
        saveState();
        renderProgress();
        if (state.index >= state.queue.length) {
            state.running = false;
            saveState();
            if (textarea) textarea.readOnly = false;
            setStatus(`全部完成，共提交 ${state.queue.length} 条。`);
            return;
        }
        setStatus(`等待 2 秒后开始下一条：${state.queue[state.index].region} ${state.queue[state.index].ip}`);
        await sleep(2000);
        if (state.running && state.index < state.queue.length) {
            // 带上语言参数和随机参数强制重新加载表单，避免 SPA 保留上一次提交状态或缓存页面。
            const lang = (document.documentElement.lang || document.querySelector('html')?.getAttribute('lang') || 'zh-CN');
            window.location.href = `${BASE_URL}?hl=${encodeURIComponent(lang)}&_r=${Date.now()}`;
        }
    }

    // 等待表单稳定出现，避免在 Google 页面骨架尚未初始化完成时填写后被页面重置。
    async function waitForStableForm(timeoutMs) {
        const deadline = Date.now() + timeoutMs;
        let controlsSince = 0;
        while (Date.now() < deadline) {
            if (isSuccessPage()) return 'success';
            const hasForm = !!(findIPInput() || findCountryControl());
            if (hasForm && document.readyState === 'complete') {
                if (!controlsSince) controlsSince = Date.now();
                if (Date.now() - controlsSince >= 1000) return 'form';
            } else {
                controlsSince = 0;
            }
            await sleep(250);
        }
        return 'timeout';
    }

    async function fillEntry(entry) {
        const ipInput0 = findIPInput();
        const countryControl0 = findCountryControl();
        if (!ipInput0 && !countryControl0) return { ok: false, reason: 'no-controls' };

        if (countryControl0) {
            const ok = await chooseCountry(entry.region);
            if (!ok) return { ok: false, reason: `未能在国家/地区选项中匹配「${entry.region}」` };
        }

        let ipInput = findIPInput();
        if (!ipInput) return { ok: false, reason: '未找到 IP 输入框' };
        setNativeValue(ipInput, entry.ip);
        await sleep(600);

        // 校验填写是否被页面初始化逻辑清空，如果被清空则重填，最多尝试 3 次。
        for (let attempt = 0; attempt < 3; attempt++) {
            ipInput = findIPInput();
            if (ipInput && (ipInput.value || '').trim() === entry.ip) {
                return { ok: true };
            }
            if (countryControl0) {
                await chooseCountry(entry.region);
            }
            ipInput = findIPInput();
            if (!ipInput) return { ok: false, reason: '填写过程中表单被重置，未找到 IP 输入框' };
            setNativeValue(ipInput, entry.ip);
            await sleep(800);
        }
        return { ok: false, reason: `IP 输入框在填写后被重置：${entry.region} ${entry.ip}` };
    }

    async function step() {
        if (!state.running) return;
        if (state.index >= state.queue.length) {
            state.running = false;
            saveState();
            if (textarea) textarea.readOnly = false;
            setStatus(`全部完成，共提交 ${state.queue.length} 条。`);
            return;
        }
        const entry = currentEntry();
        renderProgress();

        if (isSuccessPage()) {
            await completeCurrent();
            return;
        }

        // 页面刚加载或表单异步渲染时，先等待控件稳定出现。
        if (!findIPInput() && !findCountryControl()) {
            setStatus(`等待表单加载：${entry.region} ${entry.ip}`);
            const ready = await waitForStableForm(15000);
            if (ready === 'success') {
                await completeCurrent();
                return;
            }
        }

        const ipInput = findIPInput();
        const countryControl = findCountryControl();
        if (ipInput || countryControl) {
            setStatus(`正在填写：${entry.region} ${entry.ip}`);
            const filled = await fillEntry(entry);
            if (!filled.ok) {
                pause(`${filled.reason}（当前条目：${entry.region} ${entry.ip}）`);
                return;
            }
            if (state.clicks >= 6) {
                pause('当前条目点击次数过多，请手动检查页面');
                return;
            }
            const btn = findActionButton();
            if (!btn) {
                pause('未找到继续/提交按钮');
                return;
            }
            state.clicks += 1;
            saveState();
            btn.click();
            setTimeout(step, 2600);
            return;
        }

        const btn = findActionButton();
        if (btn) {
            if (state.clicks >= 6) {
                pause('当前条目点击次数过多，请手动检查页面');
                return;
            }
            state.clicks += 1;
            saveState();
            btn.click();
            setTimeout(step, 2600);
            return;
        }

        pause('无法识别当前页面，请确认已登录 Google 账号且页面没有验证码/异常提示');
    }

    function renderProgress() {
        if (!progressEl) return;
        if (!state.queue.length) {
            progressEl.textContent = '尚未开始';
            return;
        }
        const entry = currentEntry();
        const cur = entry ? `当前第 ${state.index + 1}/${state.queue.length} 条：${entry.region} ${entry.ip}` :
            `已完成 ${state.index}/${state.queue.length} 条`;
        progressEl.textContent = cur;
    }

    let statusEl;
    let progressEl;
    let textarea;

    function buildPanel() {
        const panel = document.createElement('div');
        panel.id = 'gnc-ip-report-panel';
        panel.style.cssText = [
            'position:fixed', 'right:16px', 'bottom:16px', 'z-index:2147483647',
            'width:340px', 'padding:12px', 'border-radius:10px',
            'background:#202124', 'color:#e8eaed',
            'box-shadow:0 8px 30px rgba(0,0,0,.45)',
            'font:13px/1.5 -apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif',
        ].join(';');

        const title = document.createElement('div');
        title.textContent = 'Google IP 位置纠正批量上报';
        title.style.cssText = 'font-weight:700;margin-bottom:6px;font-size:14px;';
        panel.appendChild(title);

        const hint = document.createElement('div');
        hint.textContent = '每行一条：地区 IP（例如 香港 1.1.1.1），修改后请点「保存」。请先登录 Google 账号。';
        hint.style.cssText = 'color:#bdc1c6;margin-bottom:8px;font-size:12px;';
        panel.appendChild(hint);

        textarea = document.createElement('textarea');
        const savedList = loadSavedList();
        const queueList = (state.queue || []).map((e) => `${e.region} ${e.ip}`).join('\n');
        textarea.value = savedList || queueList || DEFAULT_LIST;
        textarea.rows = 7;
        textarea.spellcheck = false;
        textarea.style.cssText = [
            'width:100%', 'box-sizing:border-box', 'resize:vertical',
            'background:#303134', 'color:#e8eaed', 'border:1px solid #5f6368',
            'border-radius:6px', 'padding:6px', 'font-family:ui-monospace,Consolas,monospace',
        ].join(';');
        textarea.addEventListener('change', () => {
            if (!state.running) persistSavedList(textarea.value);
        });
        textarea.readOnly = !!state.running;
        panel.appendChild(textarea);

        const actions = document.createElement('div');
        actions.style.cssText = 'display:flex;gap:6px;margin-top:8px;flex-wrap:wrap;';

        const makeButton = (label, style, handler) => {
            const b = document.createElement('button');
            b.type = 'button';
            b.textContent = label;
            b.style.cssText = 'cursor:pointer;border:0;border-radius:6px;padding:6px 10px;font-weight:600;' + style;
            b.addEventListener('click', handler);
            actions.appendChild(b);
            return b;
        };

        const saveList = () => {
            const { entries, errors } = parseEntries(textarea.value);
            if (errors.length) {
                setStatus(errors.join('；'), true);
                return false;
            }
            if (!entries.length) {
                setStatus('列表为空，未保存', true);
                return false;
            }
            persistSavedList(textarea.value);
            setStatus(`列表已保存，共 ${entries.length} 条`);
            return true;
        };

        makeButton('保存', 'background:#fdd663;color:#202124;', saveList);

        makeButton('一键上报', 'background:#8ab4f8;color:#202124;', async () => {
            const { entries, errors } = parseEntries(textarea.value);
            if (errors.length) {
                setStatus(errors.join('；'), true);
                return;
            }
            if (!entries.length) {
                setStatus('列表为空', true);
                return;
            }
            persistSavedList(textarea.value);
            state = { running: true, index: 0, clicks: 0, queue: entries };
            saveState();
            textarea.readOnly = true;
            setStatus(`开始上报，共 ${entries.length} 条`);
            setTimeout(step, 500);
        });

        makeButton('继续', 'background:#81c995;color:#202124;', () => {
            if (!state.queue.length || state.index >= state.queue.length) {
                setStatus('没有可继续的任务', true);
                return;
            }
            state.running = true;
            saveState();
            textarea.readOnly = true;
            setStatus('继续当前任务');
            setTimeout(step, 300);
        });

        makeButton('停止', 'background:#5f6368;color:#fff;', () => {
            state.running = false;
            saveState();
            textarea.readOnly = false;
            setStatus('已停止');
        });

        panel.appendChild(actions);

        progressEl = document.createElement('div');
        progressEl.style.cssText = 'margin-top:8px;color:#bdc1c6;font-size:12px;';
        panel.appendChild(progressEl);

        statusEl = document.createElement('div');
        statusEl.style.cssText = 'margin-top:4px;color:#d7ffd7;font-size:12px;word-break:break-word;';
        panel.appendChild(statusEl);

        document.body.appendChild(panel);
        renderProgress();
        setStatus(state.running ? '检测到上次未完成任务，正在继续...' : '就绪');
        if (state.running && state.queue.length) {
            setTimeout(step, 800);
        }
    }

    if (document.readyState === 'loading') {
        document.addEventListener('DOMContentLoaded', buildPanel);
    } else {
        buildPanel();
    }
})();
