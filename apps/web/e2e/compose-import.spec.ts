import { expect, test, type Page } from "@playwright/test";
import { settled } from "./support/settled";

/**
 * The Compose import wizard against the real stack: that what it reviews is what
 * gets created, and that the services it creates really start.
 *
 * Environment prepared by scripts/smoke-browser.sh.
 */
async function get<T>(page: Page, path: string): Promise<T> {
  return page.evaluate(async (path) => {
    const res = await fetch(`/api${path}`);
    if (!res.ok) throw new Error(`GET ${path}: ${res.status}`);
    return res.json();
  }, path) as Promise<T>;
}

async function plan(page: Page, compose: string, project: string) {
  await page.goto("/projects/import");
  // The editor is a lazy chunk; filling the plain field as it swaps is a race.
  await expect(page.locator(".cm-content")).toBeVisible();
  await page.getByRole("textbox", { name: "Compose file" }).fill(compose);
  await page.getByRole("textbox", { name: "Project Name" }).fill(project);
  await page.getByRole("button", { name: "Plan", exact: true }).click();
}

const importButton = (page: Page) =>
  page.getByRole("button", { name: "Import", exact: true });

async function importAndOpenProject(page: Page): Promise<string> {
  await importButton(page).click();
  const result = page.getByTestId("compose-result");
  await expect(result).toBeVisible();
  expect((await settled(result)).height).toBeGreaterThan(40);
  await result.getByRole("link", { name: "Open Project" }).click();
  await expect(page).toHaveURL(/\/projects\/[0-9a-f-]{36}$/);
  return page.url().split("/").pop() as string;
}

test("imports two services, one waiting for the other, and both run", async ({
  page,
}) => {
  test.setTimeout(240_000);
  await page.goto("/projects");
  await page
    .getByRole("link", { name: "Import from Compose", exact: true })
    .click();
  await expect(page).toHaveURL(/\/projects\/import/);

  await plan(
    page,
    [
      "services:",
      "  web:",
      "    image: nginx:alpine",
      "  sidecar:",
      "    image: nginx:alpine",
      "    depends_on: [web]",
    ].join("\n"),
    `Compose ${Date.now()}`,
  );
  await expect(page.getByTestId("compose-service-web")).toBeVisible();
  await expect(page.getByTestId("compose-service-sidecar")).toBeVisible();
  await expect(importButton(page)).toBeEnabled();

  const projectId = await importAndOpenProject(page);
  for (const name of ["web", "sidecar"]) {
    await expect(page.getByRole("link", { name, exact: true })).toBeVisible();
  }
  await expect
    .poll(
      async () => {
        const apps = await get<{ name: string; status: string }[]>(
          page,
          `/projects/${projectId}/applications`,
        );
        return apps.map((a) => `${a.name}:${a.status}`).sort();
      },
      { timeout: 180_000, intervals: [2000] },
    )
    .toEqual(["sidecar:running", "web:running"]);
});

test("a shared volume is refused, naming both services, until one is left out", async ({
  page,
}) => {
  await plan(
    page,
    [
      "services:",
      "  one:",
      "    image: nginx:alpine",
      "    volumes: [shared:/data]",
      "  two:",
      "    image: nginx:alpine",
      "    volumes: [shared:/data]",
      "volumes:",
      "  shared: {}",
    ].join("\n"),
    `Shared ${Date.now()}`,
  );
  const refusals = page.getByTestId("compose-refusals");
  await expect(refusals).toBeVisible();
  expect((await settled(refusals)).height).toBeGreaterThan(20);
  await expect(
    refusals.getByRole("button", { name: "Show service one", exact: true }),
  ).toBeVisible();
  await expect(
    refusals.getByRole("button", { name: "Show service two", exact: true }),
  ).toBeVisible();
  await expect(importButton(page)).toBeDisabled();

  await page.getByRole("switch", { name: "Include two", exact: true }).click();
  await expect(refusals).toHaveCount(0);
  await expect(importButton(page)).toBeEnabled();
});

test("a missing env_file blocks the import until it is pasted", async ({
  page,
}) => {
  await plan(
    page,
    [
      "services:",
      "  web:",
      "    image: nginx:alpine",
      "    env_file: ./app.env",
    ].join("\n"),
    `Env ${Date.now()}`,
  );
  await expect(importButton(page)).toBeDisabled();
  await page
    .getByRole("textbox", { name: "Contents of app.env" })
    .fill("GREETING=hello");
  await expect(importButton(page)).toBeEnabled();

  const projectId = await importAndOpenProject(page);
  const [app] = await get<{ id: string }[]>(
    page,
    `/projects/${projectId}/applications`,
  );
  const vars = await get<{ key: string }[]>(
    page,
    `/projects/${projectId}/applications/${app.id}/env`,
  );
  expect(vars.map((v) => v.key)).toEqual(["GREETING"]);
});
