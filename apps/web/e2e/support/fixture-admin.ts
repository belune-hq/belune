import { randomBytes } from "node:crypto";
import { expect, type BrowserContext, type Page } from "@playwright/test";

// Each later project needs a different user, not another session sharing the
// setup admin's rate-limit bucket. Credentials live only in this setup process.
export async function createFixtureAdmin(
  context: BrowserContext,
  origin: string,
  purpose: "http" | "adoption",
) {
  const username = `e2e-${purpose}-${randomBytes(6).toString("hex")}`;
  const email = `${username}@belune.invalid`;
  const password = randomBytes(24).toString("hex");
  const csrf = (await context.cookies(origin)).find(
    (cookie) => cookie.name === "csrf_token",
  )?.value;
  const response = await context.request.post(
    new URL("/api/users", origin).href,
    {
      headers: csrf ? { "X-CSRF-Token": csrf } : {},
      data: { username, email, password, role: "admin" },
    },
  );
  expect(
    response.status(),
    "create project fixture admin through real API",
  ).toBe(201);
  const user = (await response.json()) as { id: string };
  return { id: user.id, email, password };
}

async function submitLogin(
  page: Page,
  actor: Awaited<ReturnType<typeof createFixtureAdmin>>,
) {
  await page.goto("/login");
  await page.locator("#email").fill(actor.email);
  await page.locator("#password").fill(actor.password);
  const login = page.waitForResponse(
    (response) =>
      new URL(response.url()).pathname === "/api/auth/login" &&
      response.request().method() === "POST",
  );
  await page.getByRole("button", { name: "Sign in", exact: true }).click();
  return login;
}

// The drill signs in six times from one address against a limit of five a
// minute, and httprate's windows start when Belune boots, so whether the last
// sign-in lands in a fresh window is timing. Waiting out the limiter's own
// Retry-After respects the limit instead of switching it off. The extra 10s is
// arithmetic, not slack: httprate rounds a sliding-window rate, and a retry
// less than 6s into the next window still rounds to the full five. A rejected
// attempt does not count against the limit, so one wait is enough.
const LIMIT_MARGIN_SECONDS = 10;

export async function signInFixtureAdmin(
  page: Page,
  actor: Awaited<ReturnType<typeof createFixtureAdmin>>,
  origin: string,
) {
  let response = await submitLogin(page, actor);
  let waitedSeconds = 0;
  if (response.status() === 429) {
    const retryAfter = Number(response.headers()["retry-after"]);
    expect(
      retryAfter,
      "a 429 from the login limiter names its own wait",
    ).toBeGreaterThan(0);
    waitedSeconds = retryAfter + LIMIT_MARGIN_SECONDS;
    console.log(`Login limited; waiting ${waitedSeconds}s as Retry-After asks`);
    await page.waitForTimeout(waitedSeconds * 1000);
    response = await submitLogin(page, actor);
  }
  expect(
    response.status(),
    "fixture login must respect the real IP limit",
  ).toBe(200);
  await expect(page).toHaveURL(`${origin}/projects`);
  const me = await page.evaluate(async () =>
    (await fetch("/api/auth/me")).json(),
  );
  expect(me).toMatchObject({ id: actor.id, email: actor.email, role: "admin" });
  const budget = {
    actorID: actor.id,
    origin,
    status: response.status(),
    remaining: response.headers()["x-ratelimit-remaining"],
    waitedSeconds,
  };
  console.log("Fixture login budget:", budget);
  return budget;
}
