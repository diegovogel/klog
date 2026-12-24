// Draws the pages of the import comparison (../pictures_test.go) in the
// installed Playwright's headless shell, one fresh context per picture.
//
//   NODE_PATH="$(npm root -g)" node pictures.cjs JOBS.json
//
// Each job is a captured answer: the document is served from the capture, so a
// page a POST led to draws as it was, and everything else comes from the app
// that answered it. Nothing outside that app is requested.

const fs = require('node:fs');
const { chromium } = require('playwright');

const widths = [1280, 375];
const dropped = ['content-length', 'content-encoding', 'transfer-encoding', 'connection', 'set-cookie'];

(async () => {
    const jobs = JSON.parse(fs.readFileSync(process.argv[2], 'utf8'));
    const browser = await chromium.launch();
    try {
        for (const job of jobs) {
            for (const width of widths) {
                const context = await browser.newContext({
                    viewport: { width, height: 800 },
                    serviceWorkers: 'block',
                    reducedMotion: 'reduce',
                });
                await context.addCookies(job.cookies.map((c) => ({ name: c.name, value: c.value, url: job.base })));
                const headers = Object.fromEntries(
                    Object.entries(job.headers).filter(([name]) => !dropped.includes(name.toLowerCase())),
                );
                await context.route('**/*', (route) => {
                    const request = route.request();
                    if (request.url() === job.url && request.resourceType() === 'document') {
                        return route.fulfill({ status: job.status, headers, body: fs.readFileSync(job.html) });
                    }
                    return request.url().startsWith(job.base + '/') ? route.continue() : route.abort();
                });
                const page = await context.newPage();
                await page.goto(job.url, { waitUntil: 'networkidle' });
                await page.evaluate(() => Promise.all(document.getAnimations().map((animation) => animation.finished)));
                // A player draws a spinner of its own while it loads: it is
                // painted over, which still compares its place and size.
                await page.screenshot({
                    path: `${job.out}-${width}.png`,
                    fullPage: true,
                    animations: 'disabled',
                    mask: [page.locator('video, audio')],
                });
                await context.close();
            }
        }
    } finally {
        await browser.close();
    }
})().catch((error) => {
    console.error(error);
    process.exit(1);
});
