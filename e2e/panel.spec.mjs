import { expect } from 'playwright/test';
import { configureExpresso, nav, password, setupVault, test } from './panel-fixture.mjs';

async function openConfigured(page, panel) {
    await setupVault(page, panel.setupCode);
    await expect(page.getByRole('heading', { name: 'Configurações' })).toBeVisible();
    await configureExpresso(page);
    await expect(page.getByText('Configuração do Expresso salva.')).toBeVisible();
}

test('cofre, sessão, logout e login do operador', async ({ page, panel, context }) => {
    await page.goto('/');
    await expect(page).toHaveURL(/\/login$/);
    await expect(page.getByRole('heading', { name: 'Configurar o painel' })).toBeVisible();
    await page.getByLabel('Código do terminal').fill(panel.setupCode);
    await page.getByLabel('Senha de acesso').fill(password);
    await page.getByLabel('Repita a senha').fill('uma senha diferente');
    await page.getByRole('button', { name: 'Criar cofre' }).click();
    await expect(page.getByRole('alert')).toContainText('mesma senha');
    await page.getByLabel('Código do terminal').fill(panel.setupCode);
    await page.getByLabel('Senha de acesso').fill(password);
    await page.getByLabel('Repita a senha').fill(password);
    await page.getByRole('button', { name: 'Criar cofre' }).click();
    await expect(page).toHaveURL(/\/settings$/);
    const cookie = (await context.cookies()).find((item) => item.name === 'tecnomail_session');
    expect(cookie).toMatchObject({ httpOnly: true, secure: true, sameSite: 'Strict' });
    await page.getByRole('button', { name: 'Sair' }).click();
    await expect(page).toHaveURL(/\/login$/);
    await page.goto('/item/urgent');
    await expect(page.getByRole('heading', { name: 'Acessar o painel' })).toBeVisible();
    await page.getByLabel('Senha de acesso').fill(password);
    await page.getByRole('button', { name: 'Entrar' }).click();
    await expect(page.getByRole('heading', { name: 'Pendências' })).toBeVisible();
});

test('configuração IMAP, horário, modelo e ativação diária', async ({ page, panel }) => {
    await openConfigured(page, panel);
    await expect(page.getByLabel('Endereço da conta')).toHaveValue('gtec@example.org');
    await expect(page.getByLabel('Senha IMAP')).toHaveValue('');
    await expect(page.getByText('Acesso pela rede local', { exact: true })).toBeVisible();
    await expect(page.getByLabel('Permitir acesso de outros computadores')).not.toBeChecked();
    const schedule = page.locator('#analysis-hours');
    const start = schedule.getByLabel('Início');
    const end = schedule.getByLabel('Fim');
    await expect(start).toHaveValue('08:00');
    await expect(end).toHaveValue('18:00');
    await start.fill('14:00');
    await end.fill('13:00');
    await expect.poll(() => end.evaluate((input) => input.validity.customError)).toBe(true);
    await schedule.getByRole('button', { name: 'Salvar horário' }).click();
    await expect(page.getByText('Horário de análise salvo.')).toHaveCount(0);
    await start.fill('07:25');
    await end.fill('20:10');
    await schedule.getByRole('button', { name: 'Salvar horário' }).click();
    await expect(page.getByText('Horário de análise salvo.')).toBeVisible();
    await expect(start).toHaveValue('07:25');
    await expect(end).toHaveValue('20:10');

    const model = page.getByLabel('Modelo de análise');
    await expect(model).toHaveValue('~anthropic/claude-haiku-latest');
    await model.fill('typesafe/jev-1.14');
    await page.getByLabel('Chave do OpenRouter').fill('sk-or-v1-synthetic-browser-key');
    await page.getByLabel('Habilitar análise via OpenRouter').check();
    await page.getByRole('button', { name: 'Salvar IA' }).click();
    await expect(page.getByText('Configuração do OpenRouter salva.')).toBeVisible();
    await expect(model).toHaveValue('typesafe/jev-1.14');
    await expect(page.getByLabel('Chave do OpenRouter')).toHaveValue('');
    await nav(page, 'Pendências').click();
    await expect(page.locator('#operation')).toContainText('das 07:25 às 20:10');
    await page.getByRole('button', { name: 'Ativar hoje' }).click();
    await expect(page.getByRole('button', { name: 'Pausar análise' })).toBeVisible();
    await page.getByRole('button', { name: 'Pausar análise' }).click();
    await expect(page.getByRole('button', { name: 'Ativar hoje' })).toBeVisible();
});

test('fila desktop, prioridades, filtros HTMX e navegação por pasta', async ({ page, panel }) => {
    await openConfigured(page, panel);
    await nav(page, 'Pendências').click();
    const messages = page.locator('tbody .message-subject');
    await expect(messages).toHaveText([
        'Rede do cais fora do ar',
        'Redefinir senha da estação',
        'VPN do setor financeiro',
    ]);
    await expect(page.locator('.app-frame')).toHaveCSS('display', 'grid');
    await expect(page.locator('.sidebar')).toHaveCSS('width', '232px');

    const htmxResponse = (response) => response.request().headers()['hx-request'] === 'true' &&
        response.url().includes('category=');
    await Promise.all([
        page.waitForResponse(htmxResponse),
        page.getByRole('link', { name: /Infraestrutura/ }).click(),
    ]);
    await expect(messages).toHaveText(['VPN do setor financeiro']);
    await page.getByRole('searchbox').fill('inexistente');
    await page.getByRole('button', { name: 'Buscar' }).click();
    await expect(page.getByRole('heading', { name: 'Nenhuma mensagem nesta fila' })).toBeVisible();

    await nav(page, 'Pastas do Expresso').click();
    await page.getByRole('link', { name: 'INBOX/Ambiente & rede' }).click();
    await expect(messages).toHaveText(['VPN do setor financeiro']);
    await page.getByRole('link', { name: 'Todas as pastas' }).click();
    await page.getByRole('link', { name: 'INBOX/Vazia' }).click();
    await expect(page.getByRole('heading', { name: 'Nenhuma mensagem nesta fila' })).toBeVisible();
});

test('classificação manual, conclusão e rascunho sem execução de HTML da mensagem', async ({ page, panel }) => {
    await openConfigured(page, panel);
    await nav(page, 'Triagem manual').click();
    await page.getByRole('link', { name: 'Conferir cadastro externo' }).click();
    await expect(page.getByText(/window\.tecnomailInjected/)).toBeVisible();
    expect(await page.evaluate(() => window.tecnomailInjected)).toBeUndefined();
    const correction = page.locator('form').filter({ has: page.getByRole('button', { name: 'Salvar classificação' }) });
    await correction.getByLabel('Tipo').selectOption('task');
    await correction.getByLabel('Categoria').fill('Equipamentos');
    await page.getByRole('button', { name: 'Salvar classificação' }).click();
    await expect(page.getByText('Pendência · Equipamentos')).toBeVisible();
    await page.getByRole('button', { name: 'Marcar concluída' }).click();
    await expect(page.getByRole('button', { name: 'Reabrir pendência' })).toBeVisible();
    await page.getByRole('button', { name: 'Reabrir pendência' }).click();
    await expect(page.getByRole('button', { name: 'Marcar concluída' })).toBeVisible();

    await page.getByRole('button', { name: 'Usar modelo de resposta' }).click();
    const draft = page.getByLabel('Texto do rascunho');
    await expect(draft).toHaveValue(/Recebemos sua solicitação/);
    await draft.fill('Olá, o cadastro foi revisado.');
    await page.getByRole('button', { name: 'Salvar rascunho', exact: true }).click();
    await nav(page, 'Rascunhos').click();
    await page.getByRole('link', { name: 'Conferir cadastro externo' }).click();
    await expect(draft).toHaveValue('Olá, o cadastro foi revisado.');
    await page.getByRole('button', { name: 'Copiar rascunho salvo para o Expresso' }).click();
    await expect(draft).toHaveValue('Olá, o cadastro foi revisado.');
    await expect(page.getByText('No Expresso', { exact: true }).first()).toBeVisible();
});

test('arquivamento, conferência de quarentena, restauração e aprendizados', async ({ page, panel }) => {
    await openConfigured(page, panel);
    await nav(page, 'Descarte sugerido').click();
    await page.getByRole('link', { name: 'Oferta não solicitada' }).click();
    await page.getByRole('button', { name: 'Arquivar no histórico' }).click();
    await nav(page, 'Histórico').click();
    await expect(page.getByRole('link', { name: 'Oferta não solicitada' })).toBeVisible();
    await page.getByRole('link', { name: 'Oferta não solicitada' }).click();
    await page.getByLabel('Tipo').selectOption('junk');
    await page.getByRole('button', { name: 'Salvar classificação' }).click();
    await nav(page, 'Descarte sugerido').click();
    await page.getByRole('link', { name: 'Oferta não solicitada' }).click();
    await page.getByRole('button', { name: 'Mover para quarentena' }).click();
    await nav(page, 'Conferir no Expresso').click();
    await page.getByRole('link', { name: 'Oferta não solicitada' }).click();
    await page.getByRole('button', { name: 'Verificar no Expresso' }).click();
    await nav(page, 'Quarentena').click();
    await page.getByRole('link', { name: 'Oferta não solicitada' }).click();
    await page.getByRole('button', { name: 'Restaurar pasta original' }).click();
    await expect(page.getByText('Mensagem restaurada para INBOX.')).toBeVisible();
    await expect(page.getByRole('button', { name: 'Permitir arquivamento automático' })).toBeVisible();

    await nav(page, 'Aprendizados').click();
    const rule = (word) => page.locator('article.rule').filter({ hasText: word });
    await rule('equipamento').getByRole('button', { name: 'Aprovar' }).click();
    await expect(rule('equipamento')).toContainText('Aprovada');
    await rule('promoção').getByRole('button', { name: 'Descartar sugestão' }).click();
    await expect(rule('promoção')).toContainText('Descartada');
    await nav(page, 'Revisão após 30 dias').click();
    await page.getByRole('link', { name: 'Troca antiga de senha' }).click();
    await page.getByRole('button', { name: 'Manter no histórico' }).click();
    await nav(page, 'Revisão após 30 dias').click();
    await expect(page.getByRole('heading', { name: 'Nenhuma mensagem nesta fila' })).toBeVisible();
});
