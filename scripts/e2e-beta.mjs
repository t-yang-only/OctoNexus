#!/usr/bin/env node
// OctoNexus beta E2E suite (reusable).
// Reads credentials from env only (never hard-code secrets):
//   E2E_BASE_URL   default https://beta.yangonly.com
//   E2E_ADMIN_USER / E2E_ADMIN_PASS
//   E2E_API_KEY    an OctoNexus API key (sk-octopus-...)
//   E2E_GROUP      group/model name for chat tests (default: deepseek)
//   E2E_IMAGE_GROUP group/model name for the image endpoint (optional)
//   E2E_PROXY_FILE optional path to a Clash subscription yaml for proxy test (kept outside repo)
//   E2E_PROXY_TOKEN_BINDINGS optional JSON [{keyId, target}] for proxy exit test
// Usage: node scripts/e2e-beta.mjs [--quick]

import fs from 'node:fs';

const BASE = (process.env.E2E_BASE_URL || 'https://beta.yangonly.com').replace(/\/+$/, '');
const USER = process.env.E2E_ADMIN_USER || 'admin';
const PASS = process.env.E2E_ADMIN_PASS || '';
const API_KEY = process.env.E2E_API_KEY || '';
const GROUP = process.env.E2E_GROUP || 'deepseek';
const IMAGE_GROUP = process.env.E2E_IMAGE_GROUP || '';
const PROXY_ECHO_BASE = process.env.E2E_PROXY_ECHO_BASE || '';
const SITE_MOCK_URL = process.env.E2E_SITE_MOCK_URL || '';
const MOCK_BENCH_URL = process.env.E2E_BENCH_UPSTREAM_URL || '';
const QUICK = process.argv.includes('--quick');

const results = [];
function record(name, ok, detail, ms) {
    results.push({ name, ok, detail, ms });
    console.log(`${ok ? 'PASS' : 'FAIL'} | ${name} | ${ms ?? '-'}ms | ${detail}`);
}

async function timed(name, fn) {
    const t0 = Date.now();
    try {
        const detail = await fn();
        record(name, true, detail ?? '', Date.now() - t0);
        return true;
    } catch (e) {
        record(name, false, e && e.message ? e.message : String(e), Date.now() - t0);
        return false;
    }
}

function assert(cond, msg) {
    if (!cond) throw new Error(msg);
}

async function adminFetch(path, opts = {}, cookie) {
    const res = await fetch(`${BASE}${path}`, {
        ...opts,
        headers: {
            ...(opts.body !== undefined ? { 'Content-Type': 'application/json' } : {}),
            ...(cookie ? { Cookie: cookie } : {}),
            ...(opts.headers || {}),
        },
    });
    const text = await res.text();
    let json = null;
    try { json = JSON.parse(text); } catch {}
    return { status: res.status, json, text, headers: res.headers };
}

async function login() {
    const res = await fetch(`${BASE}/api/v1/user/login`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ username: USER, password: PASS, expire: 3600 }),
    });
    const text = await res.text();
    assert(res.status === 200, `login status ${res.status}: ${text.slice(0, 200)}`);
    const setCookie = res.headers.get('set-cookie') || '';
    const m = setCookie.match(/auth=([^;]+)/);
    assert(m, 'login did not set auth cookie');
    return `auth=${m[1]}`;
}

async function createApiKey(cookie, name) {
    const r = await adminFetch('/api/v1/apikey/create', {
        method: 'POST',
        body: JSON.stringify({ name, enabled: true }),
    }, cookie);
    assert(r.status === 200 && r.json && r.json.data && r.json.data.id, `create api key failed: ${r.status} ${r.text.slice(0, 200)}`);
    return r.json.data;
}

async function deleteApiKey(cookie, id) {
    await adminFetch(`/api/v1/apikey/delete/${id}`, { method: 'DELETE' }, cookie);
}

async function main() {
    // ---- 1. Static/frontend & admin session ----
    let cookie = '';
    await timed('frontend.index', async () => {
        const res = await fetch(`${BASE}/`, { headers: { 'Accept-Encoding': 'gzip' } });
        assert(res.status === 200, `status ${res.status}`);
        const html = await res.text();
        assert(html.includes('<div id="root">') || html.includes('id="root"'), 'index html missing root mount');
        assert((res.headers.get('content-type') || '').includes('text/html'), 'content-type not html');
        return `status=200 cache=${res.headers.get('cache-control')}`;
    });
    await timed('frontend.asset', async () => {
        const res = await fetch(`${BASE}/`, { headers: { 'Accept-Encoding': 'gzip' } });
        const html = await res.text();
        const m = html.match(/src="\.?\/?([^"]*assets\/[^"]+\.js)"/) || html.match(/(?:src|href)="\.?\/?([^"]+\.(?:js|css))"/);
        assert(m, 'no asset reference found in index');
        const asset = m[1].replace(/^\.\//, '').replace(/^\//, '');
        const r2 = await fetch(`${BASE}/${asset}`);
        assert(r2.status === 200, `asset ${asset} status ${r2.status}`);
        return `asset=${asset} status=200`;
    });
    await timed('admin.login', async () => {
        assert(PASS, 'E2E_ADMIN_PASS not set');
        cookie = await login();
        const r = await adminFetch('/api/v1/user/status', {}, cookie);
        assert(r.status === 200 && r.json && r.json.data === 'ok', `status endpoint failed ${r.status}`);
        return 'cookie + /user/status ok';
    });

    // ---- 2. Admin CRUD: channel/group/key + proxy UI ----
    const unique = `e2e-${Date.now()}`;
    await timed('admin.channel-crud', async () => {
        const detail = {
            name: unique,
            dialect: 'generic',
            enabled: true,
            base_url: 'https://example.invalid',
            keys: [{ name: 'k1', key: 'sk-test-fixture', enabled: true, max_concurrency: 0, proxy_mode: 'inherit', proxy_url: '', proxy_target: '', proxy_fallback: 'inherit' }],
            models: ['m1'],
            grants: [{ model_name: 'm1', key_name: 'k1', protocols: 2 }],
        };
        const created = await adminFetch('/api/v1/channel/create', { method: 'POST', body: JSON.stringify(detail) }, cookie);
        assert(created.status === 200, `create ${created.status}: ${created.text.slice(0, 300)}`);
        const id = created.json.data.id;
        assert(id > 0, 'missing id');
        const got = await adminFetch(`/api/v1/channel/detail/${id}`, {}, cookie);
        assert(got.status === 200 && got.json.data.name === unique, 'detail mismatch');
        assert(got.json.data.keys.length === 1 && got.json.data.models.length === 1 && got.json.data.grants.length === 1, 'child counts mismatch');
        const del = await adminFetch(`/api/v1/channel/delete/${id}`, { method: 'DELETE' }, cookie);
        assert(del.status === 200, `delete ${del.status}`);
        return `id=${id} created+read+deleted`;
    });
    await timed('admin.group-crud', async () => {
        const created = await adminFetch('/api/v1/group/create', {
            method: 'POST',
            body: JSON.stringify({ name: unique, mode: 'failover', match_regex: '^gpt-5\\.4$', items: [] }),
        }, cookie);
        assert(created.status === 200, `create ${created.status}: ${created.text.slice(0, 300)}`);
        const id = created.json.data.id;
        const updated = await adminFetch(`/api/v1/group/update/${id}`, {
            method: 'POST',
            body: JSON.stringify({ name: `${unique}-u`, mode: 'load_balance', match_regex: '' }),
        }, cookie);
        assert(updated.status === 200 && updated.json.data.name === `${unique}-u` && updated.json.data.mode === 'load_balance', 'update mismatch');
        const del = await adminFetch(`/api/v1/group/delete/${id}`, { method: 'DELETE' }, cookie);
        assert(del.status === 200, `delete ${del.status}`);
        return `id=${id} created+updated+deleted`;
    });
    let tempKey = null;
    await timed('admin.apikey-crud', async () => {
        tempKey = await createApiKey(cookie, unique);
        assert(tempKey.api_key.startsWith('sk-octopus-'), 'api key prefix');
        const list = await adminFetch('/api/v1/apikey/list', {}, cookie);
        assert(list.status === 200 && list.json.data.some((k) => k.id === tempKey.id), 'list missing created key');
        const upd = await adminFetch('/api/v1/apikey/update', {
            method: 'POST',
            body: JSON.stringify({ ...tempKey, enabled: false }),
        }, cookie);
        assert(upd.status === 200 && upd.json.data.enabled === false, 'update mismatch');
        const del = await adminFetch(`/api/v1/apikey/delete/${tempKey.id}`, { method: 'DELETE' }, cookie);
        assert(del.status === 200, `delete ${del.status}`);
        tempKey = null;
        return `id=${upd.json.data.id} created+listed+updated+deleted`;
    });
    await timed('admin.proxy-ui', async () => {
        const engine = await adminFetch('/api/v1/proxy/engine/status', {}, cookie);
        assert(engine.status === 200 && engine.json.data.status, 'engine status missing');
        assert(engine.json.data.status.enabled === true, 'engine not enabled');
        assert(engine.json.data.status.running === true, 'sing-box not running');
        const nodes = await adminFetch('/api/v1/proxy/nodes', {}, cookie);
        assert(nodes.status === 200, `nodes status ${nodes.status}`);
        assert(Array.isArray(nodes.json.data.nodes) && nodes.json.data.nodes.length > 0, 'no nodes');
        assert(Array.isArray(nodes.json.data.groups), 'no groups array');
        const first = nodes.json.data.nodes[0];
        assert(first.target && first.target.startsWith('node:'), 'node target missing');
        assert(first.outbound_json === undefined && first.outbound === undefined, 'outbound secret leaked');
        const subs = await adminFetch('/api/v1/proxy/subscriptions', {}, cookie);
        assert(subs.status === 200 && Array.isArray(subs.json.data), 'subscriptions list');
        for (const s of subs.json.data) {
            assert(s.masked_url && !s.url, 'subscription url must be masked');
        }
        return `engine running pid=${engine.json.data.status.pid} nodes=${nodes.json.data.nodes.length} groups=${nodes.json.data.groups.length} subs=${subs.json.data.length}`;
    });

    // ---- 2b. Group events SSE ----
    if (cookie) {
        await timed('admin.group-events-sse', async () => {
            const ac = new AbortController();
            const res = await fetch(`${BASE}/api/v1/group/events`, { headers: { Cookie: cookie }, signal: ac.signal });
            assert(res.status === 200, `events status ${res.status}`);
            assert((res.headers.get('content-type') || '').includes('text/event-stream'), 'events not event-stream');
            const reader = res.body.getReader();
            const dec = new TextDecoder();
            let text = '';
            const waiters = [];
            const wakeAll = () => { while (waiters.length) waiters.shift()(); };
            (async () => {
                try {
                    while (true) {
                        const { done, value } = await reader.read();
                        if (done) break;
                        text += dec.decode(value, { stream: true });
                        wakeAll();
                    }
                } catch {}
            })();
            const waitFor = (re, ms, label) => new Promise((resolve, reject) => {
                const t = setTimeout(() => reject(new Error(`timeout waiting for ${label} (got ${text.length} bytes)`)), ms);
                const check = () => {
                    if (re.test(text)) { clearTimeout(t); resolve(); return true; }
                    return false;
                };
                if (check()) return;
                const w = () => { if (check()) return; waiters.push(w); };
                waiters.push(w);
            });
            let groupId = 0;
            try {
                const grp = await adminFetch('/api/v1/group/create', {
                    method: 'POST',
                    body: JSON.stringify({ name: `${unique}-evt`, mode: 'failover', match_regex: '', items: [] }),
                }, cookie);
                assert(grp.status === 200, `event group create ${grp.status}`);
                groupId = grp.json.data.id;
                assert(grp.json.data.runtime && typeof grp.json.data.runtime.group_id === 'number', 'group response missing runtime');
                await waitFor(new RegExp(`event: changed[\\s\\S]*?${unique}-evt`), 5000, 'changed event');
                await adminFetch(`/api/v1/group/delete/${groupId}`, { method: 'DELETE' }, cookie);
                groupId = 0;
                await waitFor(new RegExp(`event: deleted\\ndata: ${grp.json.data.id}`), 5000, 'deleted event');
                return 'changed+deleted events received; runtime field present';
            } finally {
                if (groupId) await adminFetch(`/api/v1/group/delete/${groupId}`, { method: 'DELETE' }, cookie);
                ac.abort();
            }
        });
    }

    // ---- 2c. Channel probe / balance / concurrency / fetch-model ----
    if (cookie && MOCK_BENCH_URL) {
        await timed('admin.channel-probe-balance-concurrency-fetch', async () => {
            let chId = 0;
            try {
                const ch = await adminFetch('/api/v1/channel/create', {
                    method: 'POST',
                    body: JSON.stringify({
                        name: `${unique}-bench-ch`, dialect: 'generic', enabled: true, base_url: MOCK_BENCH_URL,
                        openai_chat_completion_path: '/v1/chat/completions',
                        keys: [{ name: 'k', key: 'sk-bench', enabled: true }],
                        models: ['bench-model'],
                        grants: [{ model_name: 'bench-model', key_name: 'k', protocols: 2 }],
                    }),
                }, cookie);
                assert(ch.status === 200, `bench channel create ${ch.status}: ${ch.text.slice(0, 200)}`);
                chId = ch.json.data.id;
                const probe = await adminFetch('/api/v1/channel/test', { method: 'POST', body: JSON.stringify({ channel_id: chId, model: 'bench-model' }) }, cookie);
                assert(probe.status === 200 && probe.json.data.ok === true, `probe failed ${probe.status}: ${probe.text.slice(0, 200)}`);
                assert(probe.json.data.status_code === 200 && probe.json.data.key_name === 'k' && probe.json.data.protocol === 2, 'probe fields mismatch');
                const bal = await adminFetch(`/api/v1/channel/balance?channel_id=${chId}`, {}, cookie);
                assert(bal.status === 200 && Array.isArray(bal.json.data) && bal.json.data.length === 1, `balance ${bal.status}: ${bal.text.slice(0, 200)}`);
                assert(bal.json.data[0].supported === false && bal.json.data[0].message === 'provider is not supported', 'balance unsupported mismatch');
                const conc = await adminFetch('/api/v1/channel/probe-concurrency', { method: 'POST', body: JSON.stringify({ channel_id: chId, key_name: 'k', max_probe: 2 }) }, cookie);
                assert(conc.status === 200 && conc.json.data.ok === true, `concurrency probe failed ${conc.status}: ${conc.text.slice(0, 200)}`);
                assert(conc.json.data.recommended_concurrency === 2 && conc.json.data.reached_ceiling === true && conc.json.data.model === 'bench-model', 'concurrency result mismatch');
                let fetchDetail = 'fetch=skipped';
                if (SITE_MOCK_URL) {
                    const fm = await adminFetch('/api/v1/channel/fetch-model', {
                        method: 'POST',
                        body: JSON.stringify({
                            channel: { base_url: SITE_MOCK_URL, openai_response_path: '/v1/responses', anthropic_message_path: '/v1/messages', enabled: true },
                            key: 'sk-mock-default',
                        }),
                    }, cookie);
                    assert(fm.status === 200 && Array.isArray(fm.json.data), `fetch-model ${fm.status}: ${fm.text.slice(0, 300)}`);
                    const names = fm.json.data.map((m) => m.name);
                    assert(names.includes('gpt-5.4') && names.includes('claude-sonnet-4-5'), `fetch-model names=${names.join(',')}`);
                    assert(fm.json.data.every((m) => (m.protocols & 4) !== 0), 'fetch-model protocol bits mismatch');
                    fetchDetail = `fetchModels=${fm.json.data.length}`;
                }
                return `probe ok latency=${probe.json.data.latency_ms}ms balanceSupported=false conc=${conc.json.data.recommended_concurrency} ${fetchDetail}`;
            } finally {
                if (chId) await adminFetch(`/api/v1/channel/delete/${chId}`, { method: 'DELETE' }, cookie);
            }
        });
    }

    // ---- 3. Chat: non-stream + SSE + logs ----
    const apiKey = API_KEY || (tempKey && tempKey.api_key);
    if (!apiKey) {
        record('relay.skip', true, 'no E2E_API_KEY provided; skipping chat tests');
    } else {
        const authHeaders = { Authorization: `Bearer ${apiKey}`, 'Content-Type': 'application/json' };
        let beforeLogs = 0;
        if (cookie) {
            const s = await adminFetch('/api/v1/log/summary', {}, cookie);
            if (s.status === 200 && s.json) beforeLogs = s.json.data.requests;
        }
        await timed('relay.non-stream', async () => {
            const t0 = Date.now();
            const res = await fetch(`${BASE}/v1/chat/completions`, {
                method: 'POST',
                headers: authHeaders,
                body: JSON.stringify({ model: GROUP, messages: [{ role: 'user', content: 'Reply with exactly: ok' }], max_tokens: 8 }),
            });
            const text = await res.text();
            assert(res.status === 200, `status ${res.status}: ${text.slice(0, 300)}`);
            const json = JSON.parse(text);
            assert(json.choices && json.choices.length > 0, 'no choices');
            assert(json.usage && typeof json.usage.total_tokens === 'number', 'no usage');
            return `status=200 tokens=${json.usage.total_tokens} ms=${Date.now() - t0}`;
        });

        await timed('relay.sse-stream', async () => {
            const res = await fetch(`${BASE}/v1/chat/completions`, {
                method: 'POST',
                headers: { ...authHeaders, Accept: 'text/event-stream' },
                body: JSON.stringify({ model: GROUP, stream: true, messages: [{ role: 'user', content: 'Count from 1 to 5 slowly.' }], max_tokens: 32 }),
            });
            if (res.status !== 200) {
                const errText = await res.text();
                throw new Error(`status ${res.status}: ${errText.slice(0, 300)}`);
            }
            assert((res.headers.get('content-type') || '').includes('text/event-stream'), 'not event-stream');
            const reader = res.body.getReader();
            const decoder = new TextDecoder();
            const t0 = Date.now();
            let firstByteMs = null;
            let text = '';
            let chunks = 0;
            while (true) {
                const { done, value } = await reader.read();
                if (done) break;
                if (firstByteMs === null) firstByteMs = Date.now() - t0;
                chunks++;
                text += decoder.decode(value, { stream: true });
            }
            const totalMs = Date.now() - t0;
            assert(firstByteMs !== null && firstByteMs < totalMs + 1, 'no first byte');
            const frames = text.split('\n').filter((l) => l.startsWith('data:'));
            assert(frames.length > 0, 'no SSE data frames');
            const hasDone = frames.some((f) => f.trim() === 'data: [DONE]');
            const events = frames.filter((f) => f.trim() !== 'data: [DONE]').map((f) => { try { return JSON.parse(f.slice(5).trim()); } catch { return null; } }).filter(Boolean);
            const content = events.map((e) => {
                const d = e.choices && e.choices[0] && e.choices[0].delta;
                if (!d) return '';
                return (d.content || '') + (d.reasoning_content || d.reasoning || '');
            }).join('');
            assert(content.length > 0, `empty streamed content (frames=${frames.length}, events=${events.length})`);
            return `chunks=${chunks} frames=${frames.length} done=${hasDone} firstByte=${firstByteMs}ms total=${totalMs}ms contentLen=${content.length}`;
        });

        await timed('relay.sse-client-abort', async () => {
            const ac = new AbortController();
            const res = await fetch(`${BASE}/v1/chat/completions`, {
                method: 'POST',
                headers: { ...authHeaders, Accept: 'text/event-stream' },
                body: JSON.stringify({ model: GROUP, stream: true, messages: [{ role: 'user', content: 'Write a long story about the ocean.' }], max_tokens: 512 }),
                signal: ac.signal,
            });
            assert(res.status === 200, `status ${res.status}`);
            const reader = res.body.getReader();
            const first = await reader.read();
            assert(!first.done, 'stream ended before first chunk');
            ac.abort();
            await reader.cancel().catch(() => {});
            // Give the server a moment to finalize the canceled log.
            await new Promise((r) => setTimeout(r, 1500));
            return `aborted after first chunk (${first.value.length} bytes)`;
        });

        if (cookie) {
            await timed('relay.logs-and-billing', async () => {
                await new Promise((r) => setTimeout(r, 1800));
                const logs = await adminFetch(`/api/v1/log/list?page=1&page_size=10&model=${encodeURIComponent(GROUP)}`, {}, cookie);
                assert(logs.status === 200, `log list ${logs.status}`);
                const items = logs.json.data.items;
                assert(items.length > 0, 'no logs for group');
                const latest = items[0];
                for (const f of ['status', 'started_at', 'duration', 'model', 'prompt_tokens', 'completion_tokens', 'cost', 'channel_id', 'channel_name', 'target_model', 'round', 'target_channel_key']) {
                    assert(latest[f] !== undefined, `log missing field ${f}`);
                }
                assert(latest.request_body === undefined || typeof latest.request_body === 'string', 'body type');
                // Canceled entry from the abort test should exist (or still be settling).
                const canceled = items.slice(0, 5).find((l) => l.status === 'canceled');
                const summary = await adminFetch('/api/v1/log/summary', {}, cookie);
                assert(summary.status === 200, 'summary status');
                assert(summary.json.data.requests >= beforeLogs, 'summary requests did not grow');
                const detail = await adminFetch(`/api/v1/log/detail/${latest.id}`, {}, cookie);
                assert(detail.status === 200 && typeof detail.json.data.request_body === 'string', 'detail body missing');
                assert(typeof detail.json.data.effective_request_body === 'string', 'detail effective body missing');
                return `latest=${latest.id} status=${latest.status} cost=${latest.cost} canceledSeen=${Boolean(canceled)} totalLogs=${logs.json.data.total}`;
            });
        }
    }

    // ---- 4. Images ----
    // When E2E_IMAGE_GROUP is not given but E2E_IMAGE_SOURCE_CHANNEL is set, the
    // script temporarily clones one image model/key from that (existing) channel
    // into an isolated image-only channel + group, runs the tests, then removes
    // both. No upstream credentials are printed or stored.
    let imageGroup = IMAGE_GROUP;
    let tempImageChannelId = 0;
    let tempImageGroupId = 0;
    if (!imageGroup && cookie && (process.env.E2E_IMAGE_SOURCE_CHANNEL || process.env.E2E_IMAGE_BASE_URL)) {
        try {
            let pickModel = '';
            let pickKey = null;
            let imgBaseUrl = '';
            let imgPaths = { gen: '/v1/images/generations', edit: '/v1/images/edits', var: '/v1/images/variations' };
            let imgDialect = 'generic';
            if (process.env.E2E_IMAGE_BASE_URL) {
                // Local mock upstream mode (verifies full HTTPS->relay->multipart chain on beta).
                imgBaseUrl = process.env.E2E_IMAGE_BASE_URL;
                pickModel = process.env.E2E_IMAGE_MODEL || 'mock-image-model';
                pickKey = { name: 'ik', key: process.env.E2E_IMAGE_UPSTREAM_KEY || 'mock-image-key' };
            } else {
                const srcId = Number(process.env.E2E_IMAGE_SOURCE_CHANNEL);
                const src = await adminFetch(`/api/v1/channel/detail/${srcId}`, {}, cookie);
                assert(src.status === 200 && src.json && src.json.data, `source channel ${srcId} detail failed ${src.status}`);
                const s = src.json.data;
                const modelCandidates = (s.models || []).filter((m) => /image|dall|flux/i.test(m));
                pickModel = process.env.E2E_IMAGE_MODEL
                    || modelCandidates.find((m) => m === 'gpt-image-2')
                    || modelCandidates[0];
                const srcCands = await adminFetch('/api/v1/channel/grants', {}, cookie);
                const srcGrant = (srcCands.json && Array.isArray(srcCands.json.data) ? srcCands.json.data : [])
                    .find((g) => g.channel_id === srcId && g.model_name === pickModel && g.available && g.key_name);
                const wantKeyName = process.env.E2E_IMAGE_SOURCE_KEY || (srcGrant && srcGrant.key_name) || '';
                pickKey = (s.keys || []).find((k) => k.enabled && k.key && k.name === wantKeyName)
                    || (s.keys || []).find((k) => k.enabled && k.key)
                    || (s.keys || []).find((k) => k.key);
                imgBaseUrl = s.base_url;
                imgPaths = {
                    gen: s.openai_image_generation_path || '/v1/images/generations',
                    edit: s.openai_image_edit_path || '/v1/images/edits',
                    var: s.openai_image_variation_path || '/v1/images/variations',
                };
                imgDialect = s.dialect || 'generic';
            }
            assert(pickModel, 'source channel has no image model');
            assert(pickKey, 'source channel has no usable key');
            const imgCh = await adminFetch('/api/v1/channel/create', {
                method: 'POST',
                body: JSON.stringify({
                    name: `${unique}-img-ch`, dialect: imgDialect, enabled: true, base_url: imgBaseUrl,
                    proxy_mode: 'direct',
                    openai_image_generation_path: imgPaths.gen,
                    openai_image_edit_path: imgPaths.edit,
                    openai_image_variation_path: imgPaths.var,
                    keys: [{ name: 'ik', key: pickKey.key, enabled: true, max_concurrency: 0, proxy_mode: 'inherit', proxy_url: '', proxy_target: '', proxy_fallback: 'inherit' }],
                    models: [pickModel],
                    grants: [{ model_name: pickModel, key_name: 'ik', protocols: 16 }],
                }),
            }, cookie);
            assert(imgCh.status === 200, `temp image channel create ${imgCh.status}: ${imgCh.text.slice(0, 300)}`);
            tempImageChannelId = imgCh.json.data.id;
            const cands = await adminFetch('/api/v1/channel/grants', {}, cookie);
            assert(cands.status === 200 && Array.isArray(cands.json.data), 'grant candidates failed');
            const grant = cands.json.data.find((g) => g.channel_id === tempImageChannelId && (g.protocols & 16) !== 0);
            assert(grant, 'temp image grant not found');
            const grp = await adminFetch('/api/v1/group/create', {
                method: 'POST',
                body: JSON.stringify({ name: `${unique}-img`, mode: 'failover', match_regex: '', items: [{ channel_grant_id: grant.id }] }),
            }, cookie);
            assert(grp.status === 200, `temp image group create ${grp.status}: ${grp.text.slice(0, 200)}`);
            tempImageGroupId = grp.json.data.id;
            imageGroup = `${unique}-img`;
            console.log(`INFO | images.provision | temp group ${imageGroup} -> channel ${tempImageChannelId} model=${pickModel}`);
        } catch (e) {
            record('images.provision', false, e && e.message ? e.message : String(e));
        }
    }
    let imageApiKey = process.env.E2E_IMAGE_API_KEY || '';
    let tempImageKeyId = 0;
    if (imageGroup && !imageApiKey && cookie) {
        const k = await createApiKey(cookie, `${unique}-img-key`);
        imageApiKey = k.api_key;
        tempImageKeyId = k.id;
    }
    if (imageGroup && (imageApiKey || apiKey)) {
        if (!imageApiKey) imageApiKey = apiKey;
        const authHeaders = { Authorization: `Bearer ${imageApiKey}` };
        await timed('images.generations', async () => {
            const res = await fetch(`${BASE}/v1/images/generations`, {
                method: 'POST',
                headers: { ...authHeaders, 'Content-Type': 'application/json' },
                body: JSON.stringify({ model: imageGroup, prompt: 'a tiny red dot', n: 1, size: '1024x1024' }),
            });
            const text = await res.text();
            assert(res.status === 200, `status ${res.status}: ${text.slice(0, 300)}`);
            const json = JSON.parse(text);
            assert(Array.isArray(json.data) && json.data.length > 0, 'no image data');
            return `status=200 entries=${json.data.length} keys=${Object.keys(json.data[0]).join(',')}`;
        });
        await timed('images.edits-multipart', async () => {
            // Minimal valid 1x1 PNG.
            const png = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==', 'base64');
            const form = new FormData();
            form.append('model', imageGroup);
            form.append('prompt', 'make it blue');
            form.append('image', new Blob([png], { type: 'image/png' }), 'dot.png');
            const res = await fetch(`${BASE}/v1/images/edits`, { method: 'POST', headers: authHeaders, body: form });
            const text = await res.text();
            assert(res.status === 200, `status ${res.status}: ${text.slice(0, 300)}`);
            const json = JSON.parse(text);
            assert(Array.isArray(json.data) && json.data.length > 0, 'no edited image data');
            return `status=200 multipart forwarded entries=${json.data.length}`;
        });
        await timed('images.variations-multipart', async () => {
            const png = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==', 'base64');
            const form = new FormData();
            form.append('model', imageGroup);
            form.append('image', new Blob([png], { type: 'image/png' }), 'dot.png');
            const res = await fetch(`${BASE}/v1/images/variations`, { method: 'POST', headers: authHeaders, body: form });
            const text = await res.text();
            assert(res.status === 200, `status ${res.status}: ${text.slice(0, 300)}`);
            const json = JSON.parse(text);
            assert(Array.isArray(json.data) && json.data.length > 0, 'no variation image data');
            return `status=200 variation returned entries=${json.data.length}`;
        });
    } else {
        record('images.skip', true, 'E2E_IMAGE_GROUP not set; skipping image tests');
    }
    if (tempImageGroupId) {
        await adminFetch(`/api/v1/group/delete/${tempImageGroupId}`, { method: 'DELETE' }, cookie);
    }
    if (tempImageChannelId) {
        await adminFetch(`/api/v1/channel/delete/${tempImageChannelId}`, { method: 'DELETE' }, cookie);
    }
    if (tempImageKeyId) {
        await deleteApiKey(cookie, tempImageKeyId);
    }

    // ---- 5. Proxy exit test (via /api/v1/proxy) ----
    if (cookie && !QUICK) {
        await timed('proxy.exit-probe', async () => {
            const status = await adminFetch('/api/v1/proxy/engine/status', {}, cookie);
            assert(status.status === 200 && status.json.data.status.running, 'engine not running');
            const nodes = await adminFetch('/api/v1/proxy/nodes', {}, cookie);
            const activeNodes = nodes.json.data.nodes.filter((n) => n.status === 'active');
            assert(activeNodes.length >= 2, 'need >=2 active nodes');
            // Prefer nodes that have previously reported an exit IP (reachable at last check).
            const withIp = activeNodes.filter((n) => n.last_exit_ip);
            const pool = withIp.length >= 2 ? withIp : activeNodes.slice(-3);
            const chosen = [];
            const regions = new Set();
            for (const n of pool) {
                if (chosen.length >= 3) break;
                if (regions.has(n.region)) continue;
                regions.add(n.region);
                chosen.push(n);
            }
            if (chosen.length < 2) chosen.push(...pool.slice(0, 3 - chosen.length));
            const active = chosen;
            const probe = await adminFetch('/api/v1/proxy/nodes/test', {
                method: 'POST',
                body: JSON.stringify({ targets: active.map((n) => n.target) }),
            }, cookie);
            assert(probe.status === 200, `probe ${probe.status}: ${probe.text.slice(0, 200)}`);
            const results = probe.json.data.results;
            assert(results.length === active.length, 'result count mismatch');
            const okResults = results.filter((r) => r.ok && r.exit_ip);
            const distinctIps = new Set(okResults.map((r) => r.exit_ip));
            assert(okResults.length >= 1, `no exit probe succeeded: ${results.map((r) => r.error).join('; ').slice(0, 300)}`);
            return `probed=${results.length} ok=${okResults.length} distinctExitIps=${distinctIps.size} ${[...distinctIps].join(',')}`;
        });
    }

    // ---- 5b. Proxy per-key exit routing (real relay requests through sing-box) ----
    if (cookie && !QUICK && PROXY_ECHO_BASE) {
        await timed('proxy.key-exit-routing', async () => {
            let chId = 0, gA = 0, gB = 0, kId = 0;
            try {
                const nodesRes = await adminFetch('/api/v1/proxy/nodes', {}, cookie);
                assert(nodesRes.status === 200, 'nodes list failed');
                const active = nodesRes.json.data.nodes.filter((n) => n.status === 'active' && n.last_exit_ip && n.target);
                const chosen = [];
                const regs = new Set();
                for (const n of active) {
                    if (regs.has(n.region)) continue;
                    regs.add(n.region);
                    chosen.push(n);
                    if (chosen.length === 2) break;
                }
                for (const n of active) {
                    if (chosen.length >= 2) break;
                    if (!chosen.includes(n)) chosen.push(n);
                }
                assert(chosen.length === 2, 'need 2 active nodes with exit IP');
                const base = PROXY_ECHO_BASE.replace(/\/+$/, '');
                const ch = await adminFetch('/api/v1/channel/create', {
                    method: 'POST',
                    body: JSON.stringify({
                        name: `${unique}-echo-ch`, dialect: 'generic', enabled: true, base_url: base,
                        openai_chat_completion_path: '/v1/chat/completions',
                        keys: [
                            { name: 'kn-a', key: 'echo', enabled: true, proxy_mode: 'node', proxy_target: chosen[0].target, proxy_fallback: 'fail' },
                            { name: 'kn-b', key: 'echo', enabled: true, proxy_mode: 'node', proxy_target: chosen[1].target, proxy_fallback: 'fail' },
                        ],
                        models: ['echo'],
                        grants: [
                            { model_name: 'echo', key_name: 'kn-a', protocols: 2 },
                            { model_name: 'echo', key_name: 'kn-b', protocols: 2 },
                        ],
                    }),
                }, cookie);
                assert(ch.status === 200, `echo channel create ${ch.status}: ${ch.text.slice(0, 300)}`);
                chId = ch.json.data.id;
                const cands = await adminFetch('/api/v1/channel/grants', {}, cookie);
                const grantFor = (keyName) => cands.json.data.find((g) => g.channel_id === chId && g.key_name === keyName && g.protocols === 2);
                const ga = grantFor('kn-a');
                const gb = grantFor('kn-b');
                assert(ga && gb, 'echo grants missing');
                const mkGrp = async (name, grantId) => {
                    const r = await adminFetch('/api/v1/group/create', {
                        method: 'POST',
                        body: JSON.stringify({ name, mode: 'failover', match_regex: '', items: [{ channel_grant_id: grantId }] }),
                    }, cookie);
                    assert(r.status === 200, `echo group create ${r.status}: ${r.text.slice(0, 200)}`);
                    return r.json.data.id;
                };
                gA = await mkGrp(`${unique}-echo-a`, ga.id);
                gB = await mkGrp(`${unique}-echo-b`, gb.id);
                const ak = await createApiKey(cookie, `${unique}-echo-key`);
                kId = ak.id;
                const ask = async (groupName, tag) => {
                    const res = await fetch(`${BASE}/v1/chat/completions`, {
                        method: 'POST',
                        headers: { Authorization: `Bearer ${ak.api_key}`, 'Content-Type': 'application/json' },
                        body: JSON.stringify({ model: groupName, messages: [{ role: 'user', content: 'echo' }] }),
                    });
                    const text = await res.text();
                    assert(res.status === 200, `${tag} status ${res.status}: ${text.slice(0, 300)}`);
                    const json = JSON.parse(text);
                    const content = (json.choices && json.choices[0] && json.choices[0].message && json.choices[0].message.content) || '';
                    const m = content.match(/EXIT_IP:([0-9a-fA-F:.]+)/);
                    assert(m, `${tag} no EXIT_IP in response: ${content.slice(0, 100)}`);
                    return m[1];
                };
                const ipA = await ask(`${unique}-echo-a`, 'A');
                const ipB = await ask(`${unique}-echo-b`, 'B');
                assert(ipA !== ipB, `same exit IP for both keys: ${ipA}`);
                const directIp = process.env.E2E_ECHO_DIRECT_IP || '';
                if (directIp) assert(ipA !== directIp && ipB !== directIp, `proxy bypassed (direct ${directIp}): ${ipA},${ipB}`);
                return `nodeA=${chosen[0].region} exit=${ipA} | nodeB=${chosen[1].region} exit=${ipB} distinct=true`;
            } finally {
                if (gA) await adminFetch(`/api/v1/group/delete/${gA}`, { method: 'DELETE' }, cookie);
                if (gB) await adminFetch(`/api/v1/group/delete/${gB}`, { method: 'DELETE' }, cookie);
                if (chId) await adminFetch(`/api/v1/channel/delete/${chId}`, { method: 'DELETE' }, cookie);
                if (kId) await deleteApiKey(cookie, kId);
            }
        });
    }

    // ---- 6. Site sync dry-run + regex ----
    if (cookie) {
        await timed('sitesync.detect-and-regex', async () => {
            const detect = await adminFetch('/api/v1/site/detect', { method: 'POST', body: JSON.stringify({ url: 'https://api.anthropic.com' }) }, cookie);
            assert(detect.status === 200 && detect.json.data.platform === 'api', `detect failed ${detect.status}: ${detect.text.slice(0, 200)}`);
            // Regex auto-group behavior: create channel with model names + group regex, run auto-group config/run endpoints, then cleanup.
            const ch = await adminFetch('/api/v1/channel/create', {
                method: 'POST',
                body: JSON.stringify({
                    name: `${unique}-ag`, dialect: 'generic', enabled: true, base_url: 'https://example.invalid', auto_group: 1,
                    keys: [{ name: 'k', key: 'sk-x', enabled: true }],
                    models: ['gpt-5.4', 'gpt-5.4-pro', 'gpt-5.4-mini', 'gpt-5.4-nano'],
                    grants: ['gpt-5.4', 'gpt-5.4-pro', 'gpt-5.4-mini', 'gpt-5.4-nano'].map((m) => ({ model_name: m, key_name: 'k', protocols: 2 })),
                }),
            }, cookie);
            assert(ch.status === 200, `channel create ${ch.status}: ${ch.text.slice(0, 300)}`);
            const chId = ch.json.data.id;
            const grp = await adminFetch('/api/v1/group/create', {
                method: 'POST',
                body: JSON.stringify({ name: `${unique}-ag-grp`, mode: 'failover', match_regex: '^gpt-5\\.4(-pro)?$', items: [] }),
            }, cookie);
            assert(grp.status === 200, `group create ${grp.status}: ${grp.text.slice(0, 200)}`);
            const grpId = grp.json.data.id;
            const run = await adminFetch('/api/v1/group/auto-group/run', { method: 'POST', body: JSON.stringify({ channel_ids: [chId] }) }, cookie);
            assert(run.status === 200, `auto-group run ${run.status}: ${run.text.slice(0, 300)}`);
            const got = await adminFetch(`/api/v1/group/get/${grpId}`, {}, cookie);
            assert(got.status === 200, 'group get');
            const names = got.json.data.items.map((i) => i.model_name).sort();
            assert(JSON.stringify(names) === JSON.stringify(['gpt-5.4', 'gpt-5.4-pro']), `regex-first mismatch: ${JSON.stringify(names)}`);
            // cleanup
            await adminFetch(`/api/v1/group/delete/${grpId}`, { method: 'DELETE' }, cookie);
            await adminFetch(`/api/v1/channel/delete/${chId}`, { method: 'DELETE' }, cookie);
            return `detect=api regexMatched=${names.join(',')} (mini/nano excluded)`;
        });
        await timed('sitesync.dry-run-list', async () => {
            const list = await adminFetch('/api/v1/site/list', {}, cookie);
            assert(list.status === 200 && Array.isArray(list.json.data), 'site list');
            const archived = await adminFetch('/api/v1/site/archived', {}, cookie);
            assert(archived.status === 200 && Array.isArray(archived.json.data), 'site archived');
            const sc = await adminFetch('/api/v1/site-channel/list?include_history=false', {}, cookie);
            assert(sc.status === 200 && Array.isArray(sc.json.data), 'site-channel list');
            const models = await adminFetch('/api/v1/site/list', {}, cookie);
            const first = models.json.data[0];
            let msg = `sites=${list.json.data.length}`;
            if (first) {
                const avail = await adminFetch(`/api/v1/site/${first.id}/available-models`, {}, cookie);
                assert(avail.status === 200, 'available models');
                msg += ` firstSiteModels=${(avail.json.data.models || []).length}`;
            }
            return msg;
        });
    }

    // ---- 7. Site sync real flow against local new-api mock ----
    if (cookie && SITE_MOCK_URL) {
        await timed('sitesync.real-sync-regex-projection', async () => {
            const siteUrl = SITE_MOCK_URL.replace(/\/+$/, '');
            let siteId = 0, accountId = 0, regexGroupId = 0, autoGroupTouched = false;
            const managedChannelIds = [];
            try {
                const detect = await adminFetch('/api/v1/site/detect', { method: 'POST', body: JSON.stringify({ url: siteUrl }) }, cookie);
                assert(detect.status === 200 && detect.json.data.platform === 'new-api', `detect platform ${detect.status}: ${detect.text.slice(0, 200)}`);
                const siteRes = await adminFetch('/api/v1/site/create', {
                    method: 'POST',
                    body: JSON.stringify({ name: `${unique}-site`, platform: 'new-api', base_url: siteUrl, enabled: true, proxy: false, use_system_proxy: false }),
                }, cookie);
                assert(siteRes.status === 200 && siteRes.json.data.id > 0, `site create ${siteRes.status}: ${siteRes.text.slice(0, 300)}`);
                siteId = siteRes.json.data.id;
                const accRes = await adminFetch('/api/v1/site/account/create', {
                    method: 'POST',
                    body: JSON.stringify({
                        site_id: siteId, name: `${unique}-acc`, credential_type: 'username_password',
                        username: 'mockuser', password: 'mockpass', enabled: true, auto_sync: false, auto_checkin: false,
                        checkin_interval_hours: 24, checkin_random_window_minutes: 0,
                    }),
                }, cookie);
                assert(accRes.status === 200 && accRes.json.data.id > 0, `account create ${accRes.status}: ${accRes.text.slice(0, 300)}`);
                accountId = accRes.json.data.id;
                const sync = await adminFetch(`/api/v1/site/account/sync/${accountId}`, { method: 'POST', body: JSON.stringify({}) }, cookie);
                assert(sync.status === 200, `sync ${sync.status}: ${sync.text.slice(0, 400)}`);
                const r = sync.json.data;
                assert(r.status === 'success', `sync status=${r.status} msg=${r.message}`);
                assert(r.group_count === 2 && r.token_count === 2, `group/token count g=${r.group_count} t=${r.token_count}`);
                assert(r.model_count === 10, `model_count=${r.model_count}`);
                const uniqueModels = [...new Set(r.models || [])].sort();
                assert(JSON.stringify(uniqueModels) === JSON.stringify(['claude-sonnet-4-5', 'gemini-2.5-pro', 'gpt-5.4', 'gpt-5.4-mini', 'gpt-5.4-pro', 'gpt-image-2']), `models=${uniqueModels.join(',')}`);
                assert(r.channel_count === 4 && (r.managed_channels || []).length === 4, `channel_count=${r.channel_count}`);
                managedChannelIds.push(...r.managed_channels);
                const sc = await adminFetch(`/api/v1/site-channel/${siteId}/account/${accountId}`, {}, cookie);
                assert(sc.status === 200, `site-channel get ${sc.status}`);
                const acc = sc.json.data;
                assert(acc.group_count === 2 && (acc.groups || []).length === 2, `groups=${acc.group_count}/${(acc.groups || []).length}`);
                assert(acc.model_count === 10, `account model_count=${acc.model_count}`);
                const totalKeyCount = acc.groups.reduce((sum, g) => sum + (g.key_count || 0), 0);
                assert(totalKeyCount === 2, `totalKeyCount=${totalKeyCount}`);
                const projIds = [...new Set(acc.groups.flatMap((g) => g.projected_channel_ids || []))];
                assert(projIds.length === 4, `projectedChannelIds=${projIds.length}`);
                assert(acc.groups.every((g) => g.model_sync_status === 'synced' && g.has_keys && g.has_projected_channel), 'group sync metadata mismatch');
                let chatChannel = null;
                for (const cid of r.managed_channels) {
                    const d = await adminFetch(`/api/v1/channel/detail/${cid}`, {}, cookie);
                    assert(d.status === 200, `managed channel ${cid} detail ${d.status}`);
                    const dc = d.json.data;
                    assert(dc.keys.length === 1 && dc.keys[0].key.startsWith('sk-mock-'), `managed channel ${cid} key mismatch`);
                    if (dc.openai_chat_completion_path === '/v1/chat/completions' && dc.models.includes('gpt-5.4')) {
                        chatChannel = dc;
                        assert(dc.grants.every((g) => g.protocols === 2), 'chat channel grant protocol mismatch');
                    }
                    if (dc.anthropic_message_path === '/v1/messages' && dc.models.includes('claude-sonnet-4-5')) {
                        assert(dc.grants.every((g) => g.protocols === 8), 'anthropic channel grant protocol mismatch');
                    }
                }
                assert(chatChannel, 'projected openai_chat channel not found');
                // Regex-first auto group over projected channels.
                const grp = await adminFetch('/api/v1/group/create', {
                    method: 'POST',
                    body: JSON.stringify({ name: `${unique}-site-regex`, mode: 'failover', match_regex: '^gpt-5\\.4(-pro)?$', items: [] }),
                }, cookie);
                assert(grp.status === 200, `regex group create ${grp.status}: ${grp.text.slice(0, 200)}`);
                regexGroupId = grp.json.data.id;
                const cfg = await adminFetch('/api/v1/group/auto-group/config', {
                    method: 'PUT',
                    body: JSON.stringify({ projected_global_auto_group: 2, items: [], run_now: false }),
                }, cookie);
                assert(cfg.status === 200, `auto-group config ${cfg.status}: ${cfg.text.slice(0, 300)}`);
                autoGroupTouched = true;
                const got = await adminFetch(`/api/v1/group/get/${regexGroupId}`, {}, cookie);
                assert(got.status === 200, 'regex group get');
                const names = [...new Set(got.json.data.items.map((i) => i.model_name))].sort();
                assert(JSON.stringify(names) === JSON.stringify(['gpt-5.4', 'gpt-5.4-pro']), `regex-first mismatch over projected channels: ${JSON.stringify(names)}`);
                const reset = await adminFetch('/api/v1/group/auto-group/config', {
                    method: 'PUT',
                    body: JSON.stringify({ projected_global_auto_group: 0, items: [], run_now: false }),
                }, cookie);
                assert(reset.status === 200, `auto-group reset ${reset.status}`);
                autoGroupTouched = false;
                return `detect=new-api groups=${r.group_count} tokens=${r.token_count} models=${r.model_count} uniqueModels=${uniqueModels.length} channels=${r.channel_count} regexMatched=${names.join(',')}`;
            } finally {
                if (autoGroupTouched) {
                    await adminFetch('/api/v1/group/auto-group/config', { method: 'PUT', body: JSON.stringify({ projected_global_auto_group: 0, items: [], run_now: false }) }, cookie);
                }
                if (regexGroupId) await adminFetch(`/api/v1/group/delete/${regexGroupId}`, { method: 'DELETE' }, cookie);
                if (accountId) await adminFetch(`/api/v1/site/account/delete/${accountId}`, { method: 'DELETE' }, cookie);
                if (siteId) await adminFetch(`/api/v1/site/delete/${siteId}`, { method: 'DELETE' }, cookie);
            }
        });
    }

    // ---- Summary ----
    const failed = results.filter((r) => !r.ok);
    console.log(`\nSUMMARY total=${results.length} passed=${results.length - failed.length} failed=${failed.length}`);
    if (failed.length > 0) {
        console.log('FAILED:', failed.map((f) => `${f.name}: ${f.detail}`).join(' || '));
        process.exit(1);
    }
}

main().catch((e) => {
    console.error('E2E fatal:', e);
    process.exit(2);
});
