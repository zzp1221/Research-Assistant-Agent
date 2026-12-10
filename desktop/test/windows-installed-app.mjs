import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { mkdtemp, writeFile } from 'node:fs/promises';
import { createRequire } from 'node:module';
import { createServer } from 'node:net';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { setTimeout } from 'node:timers/promises';

const requireFrontend = createRequire(new URL('../../research-assistant/frontend/package.json', import.meta.url));
const { chromium } = requireFrontend('playwright');

async function waitFor(description, check, timeout = 60_000) {
  const deadline = Date.now() + timeout;
  while (Date.now() < deadline) {
    const result = await check();
    if (result) return result;
    await setTimeout(250);
  }
  throw new Error(`Timed out waiting for ${description}`);
}

function availablePort() {
  return new Promise((resolvePort, reject) => {
    const listener = createServer().once('error', reject);
    listener.listen(0, '127.0.0.1', () => {
      const { port } = listener.address();
      listener.close((error) => error ? reject(error) : resolvePort(port));
    });
  });
}

async function request(page, path, body) {
  return page.evaluate(async ({ path, body }) => {
    const options = body === undefined ? {} : {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body),
    };
    const response = await fetch(path, { ...options, cache: 'no-store' });
    if (!response.ok) throw new Error(`${path} returned HTTP ${response.status}`);
    return response.json();
  }, { path, body });
}

const installDir = resolve(process.argv[2]);
const dataDir = await mkdtemp(join(tmpdir(), 'ra-installed-app-'));
await writeFile(join(dataDir, 'settings.json'), JSON.stringify({
  onboarding_completed: true,
  llm: { base_url: 'http://127.0.0.1:1', model: 'desktop-smoke' },
  ui: { close_to_tray: false },
}));

async function withInstalledDesktop(launch, check) {
  const port = await availablePort();
  const devtools = `http://127.0.0.1:${port}`;
  const env = {
    ...process.env,
    APP_DATA_DIR: dataDir,
    LOG_DIR: join(dataDir, 'logs'),
    WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS: `--remote-debugging-port=${port}`,
    WEBVIEW2_USER_DATA_FOLDER: join(dataDir, `webview-${launch}`),
  };
  delete env.RA_INSTALL_DIR;
  const shell = spawn(join(installDir, 'ResearchAssistant.exe'), [], { cwd: dataDir, env, windowsHide: true, stdio: 'ignore' });
  let startError;
  shell.once('error', (error) => { startError = error; });

  let browser;
  try {
    await waitFor('WebView2 DevTools', async () => {
      if (startError) throw startError;
      if (shell.exitCode !== null) throw new Error(`Desktop exited during launch (${shell.exitCode})`);
      const response = await fetch(`${devtools}/json/version`, { signal: AbortSignal.timeout(1000) }).catch(() => null);
      return response?.ok;
    });
    browser = await chromium.connectOverCDP(devtools);
    const session = await waitFor('the desktop API in WebView2', async () => {
      const page = browser.contexts().flatMap((context) => context.pages())
        .find((tab) => /^http:\/\/127\.0\.0\.1:\d+\/$/.test(tab.url()));
      if (!page || await page.locator('#root > *').count() === 0) return null;
      const me = await request(page, '/api/me').catch(() => null);
      return me?.user_id ? { page, owner: me.user_id } : null;
    });
    const result = await check(session);
    await session.page.evaluate(() => { setTimeout(() => window.close(), 0); });
    await waitFor('the desktop to exit', () => shell.exitCode !== null, 20_000);
    assert.equal(shell.exitCode, 0, 'Desktop did not exit cleanly');
    return result;
  } finally {
    if (shell.exitCode === null) shell.kill();
    await browser?.close();
  }
}

const title = 'Windows installer restart smoke';
const initial = await withInstalledDesktop(1, async ({ page, owner }) => {
  const node = {
    id: 'echo', name: 'Echo', type: 'tool_call', assigned_to: 'tool_executor',
    inputs: { tool_id: 'native:echo', arguments: { message: title } },
    output_artifacts: ['tool_result'],
    contract: { version: 'v1', allowed_tools: ['native:echo'], output_artifacts: ['tool_result'] },
  };
  const created = await request(page, '/api/plans/from-graph', {
    title, graph: { user_intent: title, intent_type: 'General', nodes: [node], edges: [] },
  });
  const { id: planId, review, current_revision: revision } = created.plan_graph;
  assert(planId, 'Expected a saved plan');
  if (review?.required && review.status !== 'approved') {
    await request(page, `/api/plans/${planId}/revisions/${revision ?? 1}/approve`, {});
  }
  await request(page, `/api/plans/${planId}/execute`, {});
  const finished = await waitFor('the saved plan to finish', async () => {
    const { plan_graph: plan } = await request(page, `/api/plans/${planId}`);
    return ['completed', 'failed', 'canceled', 'blocked'].includes(plan.status) ? plan : null;
  });
  assert.equal(finished.status, 'completed');
  assert.equal(finished.nodes[0].status, 'completed');
  return { planId, owner };
});
await withInstalledDesktop(2, async ({ page, owner }) => {
  assert.equal(owner, initial.owner, 'Desktop identity changed across restarts');
  const { plans } = await request(page, '/api/plans?limit=20');
  assert(plans.some(({ id }) => id === initial.planId), 'Saved plan is missing from the library');
  const { plan_graph: plan } = await request(page, `/api/plans/${initial.planId}`);
  assert.equal(plan.id, initial.planId);
});
console.log('Verified installed WebView2 authentication, plan execution and access after restart');
