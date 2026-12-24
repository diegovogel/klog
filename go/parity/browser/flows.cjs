// The browser flows: what only a browser running the pages' own scripts can
// show. ../browser_test.go starts the app, writes its fixtures, runs one flow
// with the installed Playwright and then checks what the app stored.
//
//   NODE_PATH="$(npm root -g)" node flows.cjs --probe
//   NODE_PATH="$(npm root -g)" node flows.cjs FLOW JOB.json
//
// A flow that needs the test to change something first prints "STEP name" and
// waits for a line on stdin. Every flow also fails on a script error, a console
// error or a request to anything but the app. Exit code 77 means Playwright or
// its browser is not installed.
//
// No flow plays audio or video or records from a camera or microphone
// (audio-player.js, media-capture.js): the manual procedure covers those.

const assert = require('node:assert/strict');
const fs = require('node:fs');
const readline = require('node:readline');

let chromium;
try {
    ({ chromium } = require('playwright'));
} catch (error) {
    if (error.code !== 'MODULE_NOT_FOUND') throw error;
    console.log('Playwright is not installed');
    process.exit(77);
}

const TIMEOUT = 20000;

const input = readline.createInterface({ input: process.stdin });
const lines = input[Symbol.asyncIterator]();

async function step(name) {
    console.log(`STEP ${name}`);
    const { done } = await lines.next();
    assert.ok(!done, `the test closed stdin at step ${name}`);
}

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

// eventually waits until check no longer throws.
async function eventually(check) {
    const deadline = Date.now() + TIMEOUT;
    for (;;) {
        try {
            return await check();
        } catch (error) {
            if (Date.now() > deadline) throw error;
            await sleep(50);
        }
    }
}

const count = (locator, n) => eventually(async () => assert.equal(await locator.count(), n, `${locator}`));
const text = (locator, want) => eventually(async () => assert.equal((await locator.innerText()).trim(), want, `${locator}`));
const contains = (locator, want) =>
    eventually(async () => assert.ok((await locator.innerText()).includes(want), `${locator} has no "${want}"`));
const value = (locator, want) => eventually(async () => assert.equal(await locator.inputValue(), want, `${locator}`));
const visible = (locator, want = true) =>
    eventually(async () => assert.equal(await locator.isVisible(), want, `${locator} visible`));

async function logIn(page, job) {
    await page.goto(`${job.base}/login`);
    await page.getByLabel('Email').fill(job.email);
    await page.getByLabel('Password').fill(job.password);
    await page.getByRole('button', { name: 'Log in' }).click();
    await page.waitForURL(`${job.base}/`);
}

// requests collects the requests of one method whose path matches.
function requests(page, method, path) {
    const seen = [];
    page.on('request', (request) => {
        if (request.method() === method && path.test(new URL(request.url()).pathname)) seen.push(request.url());
    });
    return seen;
}

const childWarning = 'No children tagged. Submit again to confirm.';

const flows = {
    // Eager chunked uploads, the resize before them, and a save that has to
    // wait for one still under way.
    async upload(page, job) {
        await logIn(page, job);
        await page.goto(`${job.base}/memories/create`);
        const inits = requests(page, 'POST', /^\/uploads\/init$/);
        const chunks = requests(page, 'POST', /^\/uploads\/[^/]+\/chunk$/);
        const cancels = requests(page, 'DELETE', /^\/uploads\/[^/]+$/);
        let delay = 0;
        await page.route('**/uploads/*/chunk', async (route) => {
            await sleep(delay);
            await route.continue();
        });

        const files = page.locator('[data-media-upload-input]');
        const items = page.locator('.media-upload__item');
        const uploaded = page.locator('.media-upload__item.is-uploaded');
        const counter = page.locator('[data-media-upload-count]');
        const uploading = () =>
            page.evaluate(() => {
                const event = new Event('beforeunload', { cancelable: true });
                window.dispatchEvent(event);
                return event.defaultPrevented;
            });

        await files.setInputFiles(job.files);
        await count(uploaded, job.files.length);
        await text(counter, String(job.files.length));
        assert.equal(inits.length, job.files.length, 'one upload session a file');
        assert.equal(chunks.length, job.chunks, 'chunks sent');
        assert.equal(await uploading(), false, 'leaving is not held once every upload ended');

        // The same file again is no second upload.
        await files.setInputFiles(job.files.slice(0, 1));
        await sleep(300);
        await count(items, job.files.length);
        assert.equal(inits.length, job.files.length);

        // Over the limit the script refuses a file itself.
        await files.setInputFiles(job.tooLarge);
        await contains(page.locator('.media-upload__item.is-error'), 'Max upload size exceeded (20 MB)');
        assert.equal(inits.length, job.files.length, 'a file over the limit starts no upload');
        await page.locator('.media-upload__item.is-error').getByTitle('Remove').click();

        // Removing a finished upload cancels it on the server.
        const cancelled = page.waitForResponse((response) => response.request().method() === 'DELETE');
        await items.filter({ hasText: job.removed }).getByTitle('Remove').click();
        assert.equal((await cancelled).status(), 204);
        assert.equal(cancels.length, 1);
        await count(items, job.files.length - 1);
        await text(counter, String(job.files.length - 1));

        // A file dropped on the area is taken like a picked one.
        const dropped = { name: 'dropped.wav', data: fs.readFileSync(job.dropped).toString('base64') };
        await page.locator('[data-media-upload-dropzone]').evaluate((zone, file) => {
            const transfer = new DataTransfer();
            const bytes = Uint8Array.from(atob(file.data), (c) => c.charCodeAt(0));
            transfer.items.add(new File([bytes], file.name, { type: 'audio/wav' }));
            zone.dispatchEvent(new DragEvent('drop', { dataTransfer: transfer, bubbles: true, cancelable: true }));
        }, dropped);
        await count(uploaded, job.files.length);

        await page.getByLabel('Title').fill('Uploaded by the browser');
        await page.locator('.child-selector__btn', { hasText: 'Ada' }).click();
        delay = 700;
        await files.setInputFiles(job.late);
        await visible(page.locator('.media-upload__item.is-uploading'));
        assert.equal(await uploading(), true, 'leaving is held while an upload runs');
        await page.getByRole('button', { name: 'Save Memory' }).click();
        await contains(page.locator('.media-upload-overlay'), 'Uploading files…');
        assert.equal(page.url(), `${job.base}/memories/create`, 'the form waits for the upload');
        await page.waitForURL(`${job.base}/`);
        await contains(page.locator('.memory-card'), 'Uploaded by the browser');
    },

    async editor(page, job) {
        await logIn(page, job);
        await page.goto(`${job.base}/memories/create`);
        const editor = page.locator('[data-editor-content]');
        const button = (name) => page.getByRole('toolbar').getByRole('button', { name });
        const pressed = async (name, want) =>
            eventually(async () => assert.equal(await button(name).getAttribute('aria-pressed'), String(want), name));
        const answer = (url) => page.once('dialog', (dialog) => (url === null ? dialog.dismiss() : dialog.accept(url)));
        const back = async (n) => {
            for (let i = 0; i < n; i++) await page.keyboard.press('Shift+ArrowLeft');
        };

        await editor.click();
        await page.keyboard.type('Plain ');
        await button('Bold').click();
        await pressed('Bold', true);
        await page.keyboard.type('bold');
        await button('Bold').click();
        await pressed('Bold', false);
        await page.keyboard.type(' and ');
        await button('Italic').click();
        await pressed('Italic', true);
        await page.keyboard.type('italic');
        await button('Italic').click();
        await page.keyboard.type(' then a link');

        // A dismissed prompt links nothing.
        await back(6);
        answer(null);
        await button('Link').click();
        await count(editor.locator('a'), 0);

        answer('https://example.invalid/page');
        await button('Link').click();
        await text(editor.locator('a'), 'a link');

        // With the caret inside it, Ctrl+K takes the link away again.
        await page.keyboard.press('ArrowLeft');
        await page.keyboard.press('ArrowRight');
        await page.keyboard.press('Control+k');
        await count(editor.locator('a'), 0);
        await contains(editor, 'then a link');

        await page.keyboard.press('End');
        await back(4);
        answer('https://example.invalid/other');
        await page.keyboard.press('Control+k');
        await text(editor.locator('a'), 'link');

        await page.locator('.child-selector__btn', { hasText: 'Ada' }).click();
        await page.getByRole('button', { name: 'Save Memory' }).click();
        await page.waitForURL(`${job.base}/`);
        await text(page.locator('.memory-card__text a'), 'link');
    },

    // Lines typed with Enter or Shift+Enter, and pasted ones, are saved as the
    // editor showed them, and stay so through a refused save.
    async linebreaks(page, job) {
        // The headless shell has a clipboard of its own.
        await page.context().grantPermissions(['clipboard-read', 'clipboard-write']);
        await logIn(page, job);
        await page.goto(`${job.base}/memories/create`);
        const editor = page.locator('[data-editor-content]');
        const bold = page.getByRole('toolbar').getByRole('button', { name: 'Bold' });
        const k = page.keyboard;
        const enter = () => k.press('Enter');

        await editor.click();
        await k.type('first');
        await enter();
        await k.type('second');
        await enter();
        await enter();
        await k.type('after a blank');
        await k.press('Shift+Enter');
        await k.type('soft ');
        await bold.click();
        await k.type('bold');
        await enter();
        await k.type('still bold');
        await bold.click();
        await enter();
        // Enter inside a link leaves a link on both lines.
        await k.type('onetwo');
        for (let i = 0; i < 6; i++) await k.press('Shift+ArrowLeft');
        page.once('dialog', (dialog) => dialog.accept('https://example.invalid/page'));
        await k.press('Control+k');
        await text(editor.locator('a'), 'onetwo');
        await k.press('ArrowLeft');
        for (let i = 0; i < 3; i++) await k.press('ArrowRight');
        await enter();
        for (let i = 0; i < 3; i++) await k.press('ArrowRight');
        await enter();
        await page.evaluate(async () => {
            const html =
                '<h2>a heading</h2><p>para one</p><p>para two</p><ul><li>item one</li><li>item two</li></ul>' +
                '<table><tbody><tr><td>left</td><td>right</td></tr><tr><td>below</td></tr></tbody></table>';
            const blob = new Blob([html], { type: 'text/html' });
            await navigator.clipboard.write([new ClipboardItem({ 'text/html': blob })]);
        });
        await k.press('ControlOrMeta+v');
        await contains(editor, 'below');
        // Empty lines left at the end are not saved.
        await enter();
        await enter();

        await page.locator('.child-selector__btn', { hasText: 'Ada' }).click();
        // A refused save brings the text back, and the next one saves it as is.
        await page.getByLabel('Title').fill('x'.repeat(256));
        await page.getByRole('button', { name: 'Save Memory' }).click();
        await contains(page.locator('.alert--error'), 'There were problems with some of the memory info.');
        await contains(editor, 'below');
        await page.getByLabel('Title').fill('Lines');
        await page.getByRole('button', { name: 'Save Memory' }).click();
        await page.waitForURL(`${job.base}/`);

        const card = page.locator('.memory-card__text');
        // The editor draws no space above the heading: it starts the block the
        // paste made.
        const lines = [
            'first', 'second', '', 'after a blank', 'soft bold', 'still bold', 'one', 'two',
            'a heading', '', 'para one', '', 'para two', '', 'item one', 'item two', '', 'left right', 'below',
        ];
        await text(card, lines.join('\n'));
        assert.deepEqual(await card.locator('strong').allInnerTexts(), ['bold', 'still bold']);
        assert.deepEqual(await card.locator('a').allInnerTexts(), ['one', 'two']);
    },

    // The tag and child pickers, the date warning and the submit spinner.
    async pickers(page, job) {
        await logIn(page, job);
        await page.goto(`${job.base}/memories/create`);
        const date = page.getByLabel('Date');
        const warning = page.locator('#memory-date-warning');
        const today = await date.inputValue();
        await visible(warning, false);
        await date.fill('2020-01-01');
        await visible(warning);
        await date.fill(today);
        await visible(warning, false);

        const tag = page.locator('#tag-input');
        const pills = page.locator('.tag-input__pill');
        // Suggestions start at two characters.
        await tag.pressSequentially('H');
        assert.equal(await tag.getAttribute('list'), null);
        await tag.pressSequentially('o');
        assert.equal(await tag.getAttribute('list'), 'tag-suggestions');
        // Picking a suggestion sets the whole value at once.
        await tag.fill('Holiday');
        await count(pills, 1);
        await value(tag, '');
        await tag.pressSequentially('holiday');
        await tag.press('Enter');
        await count(pills, 1);
        await tag.pressSequentially('  Beach  ');
        await tag.press('Enter');
        await tag.pressSequentially('Gone');
        await tag.press('Enter');
        await count(pills, 3);
        await page.getByRole('button', { name: 'Remove Gone' }).click();
        await count(pills, 2);
        assert.equal(page.url(), `${job.base}/memories/create`, 'Enter in the tag field saves nothing');

        const children = page.locator('.child-selector__btn');
        const dialog = page.locator('[data-child-selector-dialog]');
        const add = page.getByRole('button', { name: '+ Add New' });
        const name = dialog.getByLabel('Name');
        const save = page.getByRole('button', { name: 'Save Memory' });

        await save.click();
        await contains(page.locator('.child-selector__warning'), childWarning);
        await sleep(300);
        assert.equal(page.url(), `${job.base}/memories/create`, 'the first save with no child only warns');

        await add.click();
        await visible(dialog);
        await name.fill('Never');
        await dialog.getByRole('button', { name: 'Cancel' }).click();
        await visible(dialog, false);
        await count(children, 1);

        await add.click();
        await name.fill('Bea');
        await name.press('Enter');
        await visible(dialog, false);
        await count(children, 2);
        await count(page.locator('.child-selector__warning'), 0);

        // A name that is there already ticks that child.
        await add.click();
        await name.fill('ada');
        await dialog.getByRole('button', { name: 'Add', exact: true }).click();
        await count(children, 2);
        await count(page.locator('.child-selector__btn--active'), 2);

        // A tag still in the field is saved too.
        await page.getByLabel('Title').fill('Picked');
        await tag.pressSequentially('Pending');
        // The page is gone at once after the save, so what the spinner did is
        // noted down by a listener that runs after the page's own.
        await page.locator('.memory-form').evaluate((form) =>
            form.addEventListener('submit', (event) => {
                if (event.defaultPrevented) return;
                const button = form.querySelector('button[type="submit"]');
                const spinner = button.querySelector('.btn-spinner') !== null;
                sessionStorage.setItem('saving', `disabled ${button.disabled}, spinner ${spinner}`);
            }),
        );
        await save.click();
        await page.waitForURL(`${job.base}/`);
        assert.equal(await page.evaluate(() => sessionStorage.getItem('saving')), 'disabled true, spinner true');
        await contains(page.locator('.memory-card').filter({ hasText: 'Picked' }), 'Bea');
    },

    async urlcheck(page, job) {
        await logIn(page, job);
        await page.goto(`${job.base}/memories/create`);
        const checks = requests(page, 'GET', /^\/url-check$/);
        const add = page.getByRole('button', { name: '+ Add Clipping' });
        const url = page.getByLabel('Clipping URL');
        const message = page.locator('.web-clippings__message');
        const down = 'That page seems to be down or inaccessible.';
        // The answer of the app under test, for a blur that asks it.
        const answered = async (act) => {
            const response = page.waitForResponse((r) => new URL(r.url()).pathname === '/url-check');
            await act();
            return (await response).json();
        };

        await add.click();
        await eventually(async () => assert.ok(await url.evaluate((el) => el === document.activeElement), 'focus'));

        // Part of an address is completed without asking the server. A
        // .localhost name never leaves this machine, and both apps refuse it.
        await url.fill('klog-browser.localhost/page');
        await url.press('Tab');
        await contains(message, 'Did you mean https://klog-browser.localhost/page?');
        assert.equal(checks.length, 0);
        const answer = await answered(() => page.getByRole('button', { name: 'Use this URL' }).click());
        assert.equal(answer.ok, false);
        await value(url, 'https://klog-browser.localhost/page');
        await eventually(async () => assert.ok(await url.evaluate((el) => el === document.activeElement), 'focus'));
        await text(message, down);

        await url.press('End');
        await url.pressSequentially('2');
        await visible(message, false);

        await url.fill('http://10.255.255.1/x');
        assert.equal((await answered(() => url.press('Tab'))).ok, false);
        await text(message, down);

        // Neither app can be given a page that answers, so these two answers
        // are made up: what is under test is what the script makes of them.
        await page.route('**/url-check?**', (route) => {
            const signIn = route.request().url().includes('signin');
            return route.fulfill({ json: signIn ? { ok: false, reason: 'auth' } : { ok: true } });
        });
        await url.fill('https://signin.example.invalid/');
        await url.press('Tab');
        await text(message, 'That page requires signing in. Only public pages work here.');
        const asked = checks.length;
        await url.fill('https://fine.example.invalid/');
        await answered(() => url.press('Tab'));
        await visible(message, false);
        assert.equal(checks.length, asked + 1);

        await url.fill('not an address');
        await url.press('Tab');
        await sleep(300);
        await visible(message, false);
        assert.equal(checks.length, asked + 1, 'what is no address is not checked');

        await page.getByRole('button', { name: 'Remove clipping' }).click();
        await count(url, 0);
        await eventually(async () => assert.ok(await add.evaluate((el) => el === document.activeElement), 'focus'));
    },

    async delete(page, job) {
        await logIn(page, job);
        const deletes = requests(page, 'POST', /^\/memories\/\d+$/);
        const card = page.locator('.memory-card').filter({ hasText: 'Delete me' });
        const button = card.locator('.memory-card__delete-btn');

        await button.click();
        await text(button, 'Click to confirm');
        // A click anywhere else takes it back.
        await page.locator('.site-header').click({ position: { x: 5, y: 5 } });
        await text(button, 'Delete');

        // So does waiting.
        await button.click();
        await text(button, 'Click to confirm');
        const armed = Date.now();
        await text(button, 'Delete');
        assert.ok(Date.now() - armed > 2000, 'it stays armed for a while');
        assert.equal(deletes.length, 0);
        await step('armed');

        // By keyboard: once to arm, again to delete.
        await button.press('Enter');
        await text(button, 'Click to confirm');
        await button.press('Enter');
        await count(card, 0);
        assert.equal(deletes.length, 1);
        await contains(page.locator('.memory-card'), 'Keep me');
    },

    // A refused save brings back what was typed and what was uploaded.
    async restore(page, job) {
        await logIn(page, job);
        await page.goto(`${job.base}/memories/create`);
        const inits = requests(page, 'POST', /^\/uploads\/init$/);
        const chunks = requests(page, 'POST', /^\/uploads\/[^/]+\/chunk$/);
        const add = page.getByRole('button', { name: '+ Add Clipping' });
        const urls = page.getByLabel('Clipping URL');
        const clippings = ['http://10.255.255.1/one', 'https://klog-browser.localhost/two'];
        const long = 'x'.repeat(256);
        const items = page.locator('.media-upload__item');

        await page.getByLabel('Title').fill(long);
        await page.locator('[data-editor-content]').click();
        await page.keyboard.type('Kept text');
        await page.locator('[data-media-upload-input]').setInputFiles(job.files);
        await count(page.locator('.media-upload__item.is-uploaded'), job.files.length);
        for (const [i, clipping] of clippings.entries()) {
            await add.click();
            const checked = page.waitForResponse((r) => new URL(r.url()).pathname === '/url-check');
            await urls.nth(i).fill(clipping);
            await urls.nth(i).press('Tab');
            await checked;
        }
        await page.locator('.child-selector__btn', { hasText: 'Ada' }).click();
        await page.locator('#tag-input').pressSequentially('Restored');
        await page.locator('#tag-input').press('Enter');
        await page.getByRole('button', { name: 'Save Memory' }).click();

        await contains(page.locator('.alert--error'), 'There were problems with some of the memory info.');
        await value(page.getByLabel('Title'), long);
        await text(page.locator('[data-editor-content]'), 'Kept text');
        await count(urls, clippings.length);
        for (const [i, clipping] of clippings.entries()) await value(urls.nth(i), clipping);
        await count(page.locator('.media-upload__item.is-uploaded'), job.files.length);
        for (const [i, name] of job.names.entries()) await contains(items.nth(i), name);
        await text(page.locator('[data-media-upload-count]'), String(job.files.length));
        await contains(page.locator('.tag-input__pill'), 'Restored');
        await count(page.locator('.child-selector__btn--active'), 1);
        assert.equal(inits.length, job.files.length, 'a restored upload is not sent again');
        assert.equal(chunks.length, job.files.length);

        const cancelled = page.waitForResponse((response) => response.request().method() === 'DELETE');
        await items.filter({ hasText: job.names[1] }).getByTitle('Remove').click();
        assert.equal((await cancelled).status(), 204);
        await count(items, job.files.length - 1);

        await page.getByLabel('Title').fill('Restored and saved');
        await page.getByRole('button', { name: 'Save Memory' }).click();
        await page.waitForURL(`${job.base}/`);
        await contains(page.locator('.memory-card'), 'Restored and saved');
    },

    // The settings page polls a running screenshot operation and reloads when
    // it has ended.
    async settings(page, job) {
        await logIn(page, job);
        let polls = 0;
        page.on('response', (response) => {
            if (new URL(response.url()).pathname === '/settings/screenshots/status') polls++;
        });
        await page.goto(`${job.base}/settings`);
        const working = page.locator('[data-screenshot-status]');
        await contains(working, 'Working…');
        await page.evaluate(() => (window.klogSamePage = true));
        await eventually(async () => assert.ok(polls >= 2, `${polls} polls`));
        assert.equal(await page.evaluate(() => window.klogSamePage), true, 'it reloaded while still running');
        await step('polled');
        await count(working, 0);
        await contains(page.locator('[data-screenshots-section] .alert--error'), 'failed for the browser test');
    },

    async demo(page, job) {
        await page.goto(`${job.base}/login`);
        const enter = page.getByRole('button', { name: 'Enter demo' });
        await visible(enter);
        assert.notEqual(await page.getByLabel('Email').inputValue(), '', 'the demo address is filled in');
        await enter.click();
        await page.waitForURL(`${job.base}/`);
        await contains(page.locator('.demo-banner'), 'Demo instance');
        await eventually(async () => assert.ok((await page.locator('.memory-card').count()) > 0, 'no memories'));
    },
};

async function main() {
    const [name, jobFile] = process.argv.slice(2);
    let browser;
    try {
        browser = await chromium.launch();
    } catch (error) {
        if (!error.message.includes("Executable doesn't exist")) throw error;
        console.log('Playwright has no browser installed');
        process.exit(77);
    }
    try {
        if (name === '--probe') return;
        assert.ok(Object.hasOwn(flows, name), `no flow ${name}`);
        const job = JSON.parse(fs.readFileSync(jobFile, 'utf8'));
        const context = await browser.newContext({
            viewport: { width: 1280, height: 900 },
            serviceWorkers: 'block',
        });
        context.setDefaultTimeout(TIMEOUT);
        const problems = [];
        await context.route('**/*', (route) => {
            const url = route.request().url();
            if (url.startsWith(`${job.base}/`)) return route.continue();
            problems.push(`request outside the app: ${url}`);
            return route.abort();
        });
        const page = await context.newPage();
        page.on('pageerror', (error) => problems.push(`script error: ${error.message}`));
        page.on('console', (message) => {
            if (message.type() === 'error') problems.push(`console: ${message.text()} ${message.location().url}`);
        });
        try {
            await flows[name](page, job);
        } catch (error) {
            if (problems.length) console.error(problems.join('\n'));
            console.error(`at ${page.url()}`);
            throw error;
        }
        assert.deepEqual(problems, []);
    } finally {
        await browser.close();
        input.close();
    }
}

main().catch((error) => {
    console.error(error);
    process.exit(1);
});
