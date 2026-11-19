import { spawn } from 'node:child_process';
import { once } from 'node:events';
import path from 'node:path';
import { createInterface } from 'node:readline';
import { test as base } from 'playwright/test';

export const password = 'senha de teste apenas';

function responseForBrowser(response, origin) {
    const headers = Object.fromEntries(Object.entries(response.Headers).map(
        ([name, values]) => [name.toLowerCase(), values.join(name.toLowerCase() === 'set-cookie' ? '\n' : ', ')],
    ));
    if (response.Status === 303 && headers.location) {
        // Firefox cannot follow an intercepted HTTP redirect without opening a
        // socket. Preserve the cookie and perform that same navigation here.
        const target = new URL(headers.location, origin);
        if (target.origin !== origin) throw new Error('Redirecionamento fora da fixture.');
        const destination = JSON.stringify(target.href).replaceAll('<', '\\u003c');
        delete headers.location;
        headers['content-type'] = 'text/html; charset=utf-8';
        headers['content-security-policy'] = "default-src 'none'; script-src 'nonce-fixture'";
        return { status: 200, headers, body: '<!doctype html><script nonce="fixture">location.replace(' + destination + ')</script>' };
    }
    return { status: response.Status, headers, body: Buffer.from(response.Body || '', 'base64') };
}

export const test = base.extend({
    transport: async ({}, use) => {
        const filename = process.env.TECNOMAIL_E2E_FIXTURE;
        if (!filename) throw new Error('Execute make test-frontend para compilar o servidor de teste.');
        const child = spawn(path.resolve(filename), ['-test.run=^TestBrowserBridge$'], {
            env: { ...process.env, TECNOMAIL_BROWSER_FIXTURE: '1' },
            stdio: ['pipe', 'pipe', 'inherit'],
        });
        const childDone = once(child, 'exit');
        const lines = createInterface({ input: child.stdout })[Symbol.asyncIterator]();
        const read = async () => {
            const line = await lines.next();
            if (line.done) throw new Error('O servidor Go encerrou antes de responder.');
            return JSON.parse(line.value);
        };
        let queue = Promise.resolve();
        try {
            const { setupCode, url } = await read();
            const dispatch = (request) => {
                const answer = queue.then(async () => {
                    child.stdin.write(JSON.stringify({
                        method: request.method(),
                        url: request.url(),
                        headers: await request.allHeaders(),
                        body: request.postData() || '',
                    }) + '\n');
                    return read();
                });
                queue = answer.catch(() => {});
                return answer;
            };
            await use({ setupCode, url, dispatch });
        } finally {
            await queue;
            child.stdin.end();
            const [code] = await childDone;
            if (code !== 0) throw new Error('O servidor de teste encerrou com código ' + code);
        }
    },
    baseURL: async ({ transport }, use) => use(transport.url),
    panel: async ({ page, transport }, use) => {
        const restricted = process.env.TECNOMAIL_E2E_RESTRICTED === '1';
        await page.route('**/*', async (route) => {
            if (new URL(route.request().url()).origin !== transport.url) {
                await route.abort();
                return;
            }
            if (!restricted) {
                await route.continue();
                return;
            }
            try {
                const response = await transport.dispatch(route.request());
                await route.fulfill(responseForBrowser(response, transport.url));
            } catch (error) {
                await route.abort().catch(() => {});
                throw error;
            }
        });
        try {
            await use({ setupCode: transport.setupCode });
        } finally {
            await page.unrouteAll({ behavior: 'wait' });
        }
    },
});

export async function setupVault(page, setupCode) {
    await page.goto('/');
    await page.getByLabel('Código do terminal').fill(setupCode);
    await page.getByLabel('Senha de acesso').fill(password);
    await page.getByLabel('Repita a senha').fill(password);
    await page.getByRole('button', { name: 'Criar cofre' }).click();
}

export const nav = (page, text) => page.getByRole('navigation', { name: 'Navegação principal' }).getByRole('link', { name: text });

export async function configureExpresso(page) {
    await page.getByLabel('Endereço da conta').fill('gtec@example.org');
    await page.getByLabel('Senha IMAP').fill('senha imap sintética');
    await page.getByLabel('Permitir operações manuais no Expresso').check();
    await page.getByLabel('Inbox Zero', { exact: false }).check();
    await page.getByRole('button', { name: 'Salvar configuração' }).click();
}
