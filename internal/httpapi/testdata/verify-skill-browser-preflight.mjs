import assert from "node:assert/strict";
import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import { chromium } from "playwright";

const hub = new URL("http://localhost:18040");
const login = new URL("http://localhost:18050");
const output = process.argv[2];
assert(output, "validation results directory is required");
const browser = await chromium.launch({ headless: true });
try {
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, serviceWorkers: "block" });
  await context.route("**/*", (route) => {
    const origin = new URL(route.request().url()).origin;
    return origin === hub.origin || origin === login.origin ? route.continue() : route.abort();
  });
  const get = (base, path) => context.request.get(new URL(path, base).href, { maxRedirects: 0, timeout: 10000 });
  assert.equal((await get(login, "/healthz")).status(), 200);
  assert.equal((await get(login, "/api/auth/session")).status(), 401);
  assert.equal((await get(hub, "/api/control/market/skills/verdantflare-project/install-plan")).status(), 401);
  assert.equal((await get(hub, "/api/control/market/skill-releases/0.1.1-public.20261203.1/files/Install.md")).status(), 401);
  const page = await context.newPage();
  const pageErrors = [];
  page.on("pageerror", (error) => pageErrors.push(error.name));
  await page.goto(new URL("/skills/verdantflare-project", hub).href, { waitUntil: "commit" });
  await page.waitForURL((url) => url.origin === login.origin && url.pathname === "/sign-in");
  await page.getByRole("heading", { name: "欢迎回来。" }).waitFor();
  await page.locator('input[autocomplete="username"]').waitFor();
  await page.locator('input[autocomplete="current-password"]').waitFor();
  assert.equal(await page.locator("vite-error-overlay").count(), 0);
  assert.deepEqual(pageErrors, []);
  assert.equal(new URL(page.url()).searchParams.get("return_to"), "/skills/verdantflare-project");
  await page.screenshot({ path: join(output, "isolated-browser-login.png") });
  await writeFile(join(output, "browser-preflight.json"), JSON.stringify({
    scope: "anonymous browser against an isolated Center workload",
    loginHealthStatus: 200, anonymousSessionStatus: 401, installPlanStatus: 401, legacyGuideStatus: 401,
    redirectedToLogin: true, returnPathPreserved: true, loginFormVisible: true, pageErrors: pageErrors.length,
    signedIn: false, productionContacted: false,
  }, null, 2) + "\n");
} finally {
  await browser.close();
}
