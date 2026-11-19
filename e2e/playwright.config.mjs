import { defineConfig } from 'playwright/test';

const browserName = process.env.TECNOMAIL_E2E_BROWSER || 'firefox';
const restrictedFirefox = browserName === 'firefox' && process.env.TECNOMAIL_E2E_RESTRICTED === '1';

export default defineConfig({
    testDir: '.',
    testMatch: '*.spec.mjs',
    timeout: 45_000,
    expect: { timeout: 8_000 },
    workers: 1,
    reporter: 'list',
    outputDir: '../.test-output/playwright',
    use: {
        ignoreHTTPSErrors: true,
        browserName,
        viewport: { width: 1440, height: 900 },
        screenshot: 'only-on-failure',
        trace: 'retain-on-failure',
        launchOptions: restrictedFirefox ? {
            env: {
                ...process.env,
                MOZ_DISABLE_CONTENT_SANDBOX: '1',
                MOZ_DISABLE_SOCKET_PROCESS: '1',
            },
        } : {},
    },
});
