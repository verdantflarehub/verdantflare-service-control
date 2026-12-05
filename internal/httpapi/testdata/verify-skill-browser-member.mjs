import assert from 'node:assert/strict';
import { createHash, randomBytes } from 'node:crypto';
import { execFileSync } from 'node:child_process';
import { mkdir, readFile, writeFile } from 'node:fs/promises';
import { resolve } from 'node:path';
import { chromium, request } from 'playwright';

let phase = 'isolated configuration';
process.on('uncaughtException', () => {
  process.stderr.write('Member browser test failed during ' + phase + '\n');
  process.exit(1);
});

const hub = new URL('http://localhost:18040');
const login = new URL('http://localhost:18050');
const output = resolve(process.argv[2] || '.tmp/center-skill-versioning/member-browser');
assert.equal(process.env.BROWSER_MEMBER, 'true');
const pod = process.argv[3];
assert(/^center-skill-market-validation-[a-z0-9-]+$/.test(pod), 'isolated validator Pod required');
const username = 'skill-browser-member@example.invalid';
const password = 'A1a!' + randomBytes(24).toString('base64url');

const setup = await request.newContext({ baseURL: login.origin, timeout: 10000, maxRedirects: 0 });
let subject;
try {
  phase = 'temporary Login verification code';
  const sent = await setup.post('/api/auth/verification-code', { data: { email: username } });
  assert.equal(sent.status(), 202);
  const code = (await sent.json()).debugCode;
  assert(typeof code === 'string' && code.length > 0, 'isolated verification code missing');
  phase = 'temporary Login sign-up';
  const created = await setup.post('/api/auth/sign-up', {
    data: { email: username, password, code, accepted: true, returnTo: '/skills/verdantflare-project' },
  });
  assert.equal(created.status(), 201);
  phase = 'temporary Login session bootstrap';
  const signedIn = await setup.post('/api/auth/sign-in', {
    data: { email: username, password, returnTo: '/skills/verdantflare-project' },
  });
  assert.equal(signedIn.status(), 200);
  const session = await setup.get('/api/auth/session');
  assert.equal(session.status(), 200);
  subject = (await session.json()).userId;
  assert(/^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$/.test(subject));
  assert.equal((await setup.post('/api/auth/logout')).status(), 204);
} finally {
  await setup.dispose();
}
const kubectl = ['--context', 'center-validation', '-n', 'verdantflare'];
phase = 'ordinary member binding';
execFileSync('kubectl', [...kubectl, 'exec', '-i', pod, '-c', 'validator', '--', 'sh', '-ec',
  'umask 077; cat > /state/member-subject.tmp; mv /state/member-subject.tmp /state/member-subject'],
{ input: subject + '\n', stdio: ['pipe', 'ignore', 'pipe'], timeout: 10000 });
let bound = false;
for (let attempt = 0; attempt < 12; attempt++) {
  try {
    execFileSync('kubectl', [...kubectl, 'exec', pod, '-c', 'validator', '--', 'test', '-s', '/state/member-ready'],
      { stdio: 'ignore', timeout: 8000 });
    bound = true;
    break;
  } catch {
    await new Promise((resolve) => setTimeout(resolve, 1000));
  }
}
assert(bound, 'isolated member binding did not become ready');
const legacy = '0.1.1-public.20261203.1';
const version = '1.0.0-acceptance.20261205.2';
const hashes = {
  legacyArtifact: 'dee6a4d3bbd0f4bf06e8199ca82213b04de98714315019343ff5b0308ac31f91',
  legacyProject: '881b5e0e3198ea4fb3110b73b9a91b189c452eb62bc0f2383d534aa64d9fe8ad',
  legacyGuide: 'f3fd2e2b121ee96808fb2cdfd28aa9579a0a25c7ee86e14b8f7dea8dd2bb70b0',
  specialist: '6738f0e1861f2e56094cc5bb472ad26e751891eb5ff43ac86ffced5de310eff5',
  specialistGuide: 'e1c0dea0acd001914ba295c76401b54d0e581687a21ef02d3b5183da6af14ffb',
};
await mkdir(output, { recursive: true });
const browser = await chromium.launch({ headless: true });
try {
  const context = await browser.newContext({
    acceptDownloads: true, viewport: { width: 1440, height: 1000 }, serviceWorkers: 'block',
  });
  await context.grantPermissions(['clipboard-read', 'clipboard-write'], { origin: hub.origin });
  await context.route('**/*', (route) => {
    const origin = new URL(route.request().url()).origin;
    return origin === hub.origin || origin === login.origin ? route.continue() : route.abort();
  });
  const page = await context.newPage();
  let pageErrors = 0;
  page.on('pageerror', () => pageErrors++);

  const credentials = new URL('/sign-in', login);
  phase = 'browser login form';
  credentials.searchParams.set('return_to', '/skills/verdantflare-project');
  await page.goto(credentials.href);
  assert.equal(new URL(page.url()).origin, login.origin);
  await page.locator('input[autocomplete="username"]').fill(username);
  await page.locator('input[autocomplete="current-password"]').fill(password);
  phase = 'browser login submission and return to Hub';
  await Promise.all([
    page.waitForURL((url) => url.origin === hub.origin && url.pathname === '/skills/verdantflare-project'),
    page.getByRole('button', { name: '登录', exact: true }).click(),
  ]);
  phase = 'browser ordinary role and permissions';
  const identity = await context.request.get(new URL('/api/control/context', hub).href, { maxRedirects: 0 });
  assert.equal(identity.status(), 200);
  const account = await identity.json();
  const org = account.organizations?.find((entry) => entry.organizationId === account.activeOrganizationId);
  assert(org && Array.isArray(org.roles), 'member active organization missing');
  assert.equal(account.loginSubject, subject);
  assert.deepEqual([...org.roles].sort(), ['member']);
  assert.equal((await context.request.get(new URL('/api/control/ops/v2/skills/verdantflare-project/versions', hub).href, { maxRedirects: 0 })).status(), 403);
  assert.equal(await page.locator('vite-error-overlay, nextjs-portal').count(), 0);

  const result = { source: 'real Login and Hub, same isolated account', roles: ['member'], selections: [], downloads: [], prompts: [] };
  async function download(section, id, file, sha) {
    const card = section.locator('article').filter({ has: page.getByText(new RegExp('^' + id + ' · ')) });
    const link = card.locator('a[download="' + file + '"]');
    await link.waitFor({ state: 'visible' });
    const url = new URL(await link.getAttribute('href'), page.url());
    assert.equal(url.origin, hub.origin);
    const [downloaded] = await Promise.all([page.waitForEvent('download'), link.click()]);
    assert.equal(downloaded.suggestedFilename(), file);
    assert.equal(await downloaded.failure(), null);
    const digest = createHash('sha256').update(await readFile(await downloaded.path())).digest('hex');
    assert.equal(digest, sha);
    result.downloads.push({ id, file, path: url.pathname, sha256: digest });
  }
  async function selectVersion(choice, id, route) {
    const section = page.getByRole('region', { name: '固定版本下载' });
    const select = section.getByRole('combobox', { name: '选择技能版本' });
    const [planResponse] = await Promise.all([
      page.waitForResponse((response) => new URL(response.url()).origin === hub.origin && new URL(response.url()).pathname === route && response.ok()),
      select.selectOption(choice),
    ]);
    const plan = await planResponse.json();
    assert.equal(plan.available, true);
    assert.equal(plan.root.skillId, id);
    assert.match(plan.closureSha256, /^[a-f0-9]{64}$/);
    result.selections.push({ id, choice, closureSha256: plan.closureSha256, packages: plan.packages.map((row) => row.ref) });
    return section;
  }

  phase = 'Project legacy selection and download';
  const project = await selectVersion('legacy:' + legacy, 'verdantflare-project', '/api/control/market/skills/verdantflare-project/legacy/' + legacy + '/install-plan');
  const projectRefs = result.selections.at(-1).packages;
  assert.deepEqual(projectRefs.map((ref) => [ref.skillId, ref.legacyReleaseId, ref.packageVersion]), [
    ['verdantflare-artifact', legacy, undefined], ['verdantflare-project', legacy, undefined],
  ]);
  await download(project, 'verdantflare-artifact', 'verdantflare-artifact.zip', hashes.legacyArtifact);
  await download(project, 'verdantflare-project', 'verdantflare-project.zip', hashes.legacyProject);
  await download(project, 'verdantflare-project', 'Install.md', hashes.legacyGuide);
  await project.screenshot({ path: resolve(output, 'project-fixed-dependency.png') });

  phase = 'specialist v4 selection and installation prompts';
  await page.goto(new URL('/skills/verdantflare-meta-update', hub).href);
  const specialist = await selectVersion('version:' + version, 'verdantflare-meta-update', '/api/control/market/skills/verdantflare-meta-update/versions/' + version + '/install-plan');
  await download(specialist, 'verdantflare-meta-update', 'verdantflare-meta-update.zip', hashes.specialist);
  await download(specialist, 'verdantflare-meta-update', 'Install.md', hashes.specialistGuide);
  for (const [host, key, root] of [
    ['WorkBuddy', 'workbuddy', '~/.workbuddy/skills/'],
    ['Codex', 'codex', '~/.agents/skills/'],
    ['Claude Code', 'claude', '~/.claude/skills/'],
  ]) {
    await specialist.getByRole('button', { name: host, exact: true }).click();
    await specialist.getByRole('button', { name: '复制安装／更新提示词' }).click();
    await specialist.getByText('提示词已复制', { exact: true }).waitFor({ state: 'visible' });
    const promptText = await page.evaluate(() => navigator.clipboard.readText());
    assert(promptText.includes(host) && promptText.includes(version) && promptText.includes(hashes.specialist)
      && promptText.includes(root) && promptText.includes('~/.vf-skill-backups/' + key + '/'));
    result.prompts.push({ host, sha256: createHash('sha256').update(promptText).digest('hex') });
  }
  await page.setViewportSize({ width: 390, height: 844 });
  assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  await specialist.screenshot({ path: resolve(output, 'specialist-selected-mobile.png') });
  assert.equal(pageErrors, 0);
  phase = 'member session teardown';
  assert.equal((await context.request.post(new URL('/api/auth/logout', login).href, { maxRedirects: 0 })).status(), 204);
  await writeFile(resolve(output, 'member-browser-receipt.json'), JSON.stringify(result, null, 2) + '\n', { mode: 0o600 });
} finally {
  await browser.close();
}
