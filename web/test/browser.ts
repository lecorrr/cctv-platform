// Uses the page as the people of a site do, in a real browser and with the running demo. PASSWORD is that of the demo's
// users, and PICTURES a folder for pictures of what it saw.
import assert from "node:assert/strict";
import { join } from "node:path";
import { chromium, type Page } from "playwright-core";

const address = process.env["API_URL"] ?? "http://127.0.0.1:8480";
const password = process.env["PASSWORD"] ?? assert.fail("PASSWORD is not set, see make test-page");
const pictures = process.env["PICTURES"];

const browser = await chromium.launch({ channel: "chrome" });
const problems: string[] = [];

async function open(login: string, look: { colorScheme?: "light" | "dark"; locale?: string } = {}): Promise<Page> {
  const context = await browser.newContext({ locale: "uk-UA", timezoneId: "Europe/Kyiv", viewport: { width: 1360, height: 850 }, ...look });
  const page = await context.newPage();
  page.setDefaultTimeout(60_000);
  page.on("console", (message) => {
    // Chrome also writes down every refusal, and this asks for some.
    if (message.type() === "error" && !/status of 40[01]/.test(message.text())) problems.push(message.text());
  });
  page.on("pageerror", (error) => problems.push(String(error)));
  await page.goto(address);
  await page.locator("[name=login]").fill(login);
  await page.locator("[name=password]").fill(password);
  await page.locator("form button.primary").click();
  await page.locator("header.top").waitFor();
  return page;
}
const step = (name: string) => console.log(`  ${name} ... ok`);
const picture = async (page: Page, name: string) => { if (pictures) await page.screenshot({ path: join(pictures, `${name}.png`) }); };
// How long a video is depends on the recording: after a power cut it can be some seconds. So this only asks that it moves.
const plays = (page: Page, where: string) => page.waitForFunction((where) => {
  const video = document.querySelector<HTMLVideoElement>(`${where} video`);
  if (!video || video.videoWidth === 0 || video.paused) return false;
  const before = Number(video.dataset["seen"] ?? NaN);
  video.dataset["seen"] = String(video.currentTime);
  return video.currentTime > before;
}, where);

try {
  const stranger = await browser.newPage({ locale: "uk-UA" });
  await stranger.goto(address);
  await stranger.locator("[name=login]").fill("olena");
  await stranger.locator("[name=password]").fill("not her password at all");
  await stranger.locator("form button.primary").click();
  await stranger.getByText("Логін або пароль неправильний").waitFor();
  assert.equal(await stranger.locator("header.top").count(), 0);
  await stranger.close();
  step("a wrong password lets nobody in");

  const page = await open("olena");
  await page.getByText("Наживо").waitFor();
  const fresh = page.locator('[data-status="new"] .row');
  await fresh.first().waitFor();
  const seen = await fresh.count();
  await page.waitForFunction((n) => document.querySelectorAll('[data-status="new"] .row').length > n, seen);
  step("a new alert appears by itself");

  // The newest alerts have no video yet, so this looks for one that has.
  const show = page.getByRole("button", { name: "Показати відео" });
  for (let i = 0; !(await show.isVisible()); i++) {
    assert.ok(i < await fresh.count(), "no alert has a video");
    await fresh.nth(i).click();
  }
  await show.click();
  await plays(page, ".details");
  await picture(page, "alert");
  step("its video plays");

  const taken = await page.locator(".row[aria-current] .plate-text").getAttribute("aria-label");
  await page.getByRole("button", { name: "Взяти в роботу" }).click();
  await page.locator('[data-status="acknowledged"] .row[aria-current]').waitFor();
  assert.ok(await page.locator("video").count(), "the video was interrupted");
  await page.getByLabel("Чим закінчилось?").selectOption("confirmed");
  await page.getByLabel("Примітка").fill("Патруль на місці");
  await page.getByRole("button", { name: "Закрити тривогу" }).click();
  await page.locator('[data-status="closed"] .row[aria-current]').waitFor();
  await page.getByText("Патруль на місці").waitFor();
  step(`${taken} is taken and closed`);

  // Every part of the page stays in it, and one is shown.
  const shown = page.locator("main > :not([hidden])");
  await page.getByRole("button", { name: "Пошук" }).click();
  await shown.getByLabel("Збіг").selectOption("pattern");
  await shown.getByLabel("Номер").fill("*7*");
  await shown.getByLabel("Підстава").fill("Перевірка сторінки");
  await page.getByRole("button", { name: "Шукати" }).click();
  await shown.getByText("Сервер відмовив").waitFor(); // half of all plates have a 7
  await shown.getByLabel("Номер").fill("*77*");
  await page.getByRole("button", { name: "Шукати" }).click();
  await shown.locator("tbody tr").first().waitFor();
  // After a power cut the newest vehicles may have passed while nothing was recorded.
  const recordings = shown.getByRole("button", { name: "Показати", exact: true });
  const dialog = page.locator("dialog");
  let found = 0;
  for (; !(await dialog.isVisible()); found++) {
    assert.ok(found < await recordings.count(), "no vehicle has a recording");
    await recordings.nth(found).click();
    await page.waitForFunction(() => !document.querySelector("tbody button:disabled"));
  }
  await plays(page, "dialog");
  await picture(page, "recording");
  await dialog.getByRole("button", { name: "Закрити" }).click();
  step("a search finds vehicles, and the recording of one plays");

  // As if the camera had come back one second later than it did.
  const begins = new Set<string>();
  await page.route("**/recordings?*", async (route) => {
    const response = await route.fetch();
    const { items } = await response.json();
    for (const part of items) {
      part.starts_at = new Date(Date.parse(part.starts_at) + 1000).toISOString();
      begins.add(part.starts_at);
    }
    await route.fulfill({ response, json: { items } });
  });
  const asked = page.waitForRequest("**/recordings/playback");
  await recordings.nth(found - 1).click();
  assert.ok(begins.has((await asked).postDataJSON().from), "the page asks for a time that is not recorded");
  await dialog.getByRole("button", { name: "Закрити" }).click();
  step("after a gap it plays from where the recording begins");

  // As if the camera had dropped out before the vehicle came.
  await page.unrouteAll();
  await page.route("**/recordings/playback", (route) => route.continue({ postData: { ...route.request().postDataJSON(), seconds: 3 } }));
  await recordings.nth(found - 1).click();
  await plays(page, "dialog");
  await dialog.getByRole("button", { name: "Закрити" }).click();
  await page.unrouteAll();
  step("a video that ends before the vehicle comes plays from its beginning");

  await page.getByRole("button", { name: "Розшук" }).click();
  const row = shown.locator("tr", { has: page.getByRole("img", { name: "KA0777AK" }) });
  await shown.getByLabel("Номер").fill("ка 0777 ак");
  await shown.getByLabel("Причина розшуку").fill("Викрадено, перевірка сторінки");
  await page.getByRole("button", { name: "Додати в розшук" }).click();
  await row.waitFor();
  await picture(page, "watchlist");
  page.once("dialog", (dialog) => void dialog.accept());
  await row.getByRole("button", { name: "Прибрати" }).click();
  await row.waitFor({ state: "detached" });
  step("a plate is watched, and then no longer");

  await page.getByRole("button", { name: "Камери" }).click();
  await page.locator('[data-state="recording"]').first().waitFor();
  step("the cameras are recorded");

  await page.getByRole("button", { name: "Вийти" }).click();
  await page.locator(".sign-in").waitFor();
  step("nobody is signed in afterwards");

  const operator = await open("andrii", { colorScheme: "dark", locale: "en-GB" });
  await operator.locator(".row").first().waitFor();
  const where = await operator.locator(".row .where").allInnerTexts();
  assert.ok(where.every((text) => text.startsWith("Bridge")), "an operator sees cameras of another group");
  assert.equal(await operator.getByRole("button", { name: "Search" }).count(), 0);
  await operator.locator(".row").first().click();
  await picture(operator, "operator");
  const auditor = await open("iryna");
  await auditor.getByText("ваша роль їх не бачить").waitFor();
  step("everybody sees what their role is for");

  assert.deepEqual(problems, []);
  step("and the browser has nothing to complain about");
} catch (error) {
  for (const context of browser.contexts()) for (const page of context.pages()) await picture(page, "failed");
  throw error;
} finally {
  await browser.close();
}
