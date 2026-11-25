# Tecnomail 0.4.0

Painel interno do GTEC para operar a caixa `tecnologia@appa.pr.gov.br`. O programa roda no terminal e serve a interface voltada para computadores desktop pela rede interna. O executável Go incorpora templates, HTMX, componentes com o tema shadcn/ui adaptado para HTML renderizado no servidor, fontes e o driver SQLite. O computador precisa manter o processo aberto. JavaScript, estilos e fontes são servidos pelo próprio aplicativo.

## Executar

No Windows, abra `tecnomail-windows-amd64.exe`. No Linux, execute `./tecnomail-linux-amd64`. Sem parâmetros, o programa tenta abrir o navegador em [127.0.0.1:8090](http://127.0.0.1:8090). Se o navegador não abrir automaticamente, use o endereço exibido no terminal. Deixe o programa aberto.

A partir do código-fonte, execute `make run` na raiz do projeto com Go e Make instalados. Para abrir a demonstração, use `make run ARGS=-demo`.

No primeiro acesso, informe o código exibido no terminal e defina uma senha exclusiva. Em **Configurações → Conta do Expresso**, salve o endereço completo e a senha da conta. A conexão IMAP usa TLS em `expresso.pr.gov.br:993`. Para experimentar com mensagens fictícias, execute o mesmo binário com `-demo`.

### Acesso pela rede local

Por padrão, apenas a máquina que executa o programa tem acesso. Se outros computadores precisarem usar o painel:

1. Na própria máquina, abra **Configurações → Acesso pela rede local**. Marque **Permitir acesso de outros computadores**, escolha o IP privado sugerido e salve. O Tecnomail gera o certificado e exibe o endereço HTTPS na porta 8443. A mudança entra em vigor na hora.
2. Use **Baixar certificado da rede** na própria máquina. Distribua o certificado público por um canal interno confiável. Importe-o como autoridade confiável nos computadores autorizados e abra o endereço exibido. A configuração de confiança e a liberação da porta no firewall seguem a política de TI do GTEC. A chave privada permanece no cofre.
3. Após reiniciar o Tecnomail, entre uma vez pelo navegador da máquina que executa o programa para desbloquear o cofre e reabrir o acesso pela rede.

O modo padrão usa um único IPv4 privado desta máquina e permite conexões HTTPS de endereços privados. Os parâmetros avançados de inicialização continuam disponíveis em `-h` para instalações com certificado corporativo. Use uma estação com hora e fuso locais corretos.

## Atualizações

Os binários publicados verificam a última release do GitHub ao abrir e, depois, a cada seis horas.

- **Ao abrir**, uma versão nova é baixada, instalada e iniciada antes do login. Sem rede ou em caso de falha, o programa segue com a versão atual.
- **Com o painel aberto**, um aviso oferece **Atualizar e reiniciar** no navegador da máquina que executa o programa. O reinício trava o cofre: entre de novo e reative a análise.

O programa só instala arquivos listados em um manifesto assinado com Ed25519, confere tamanho e SHA-256, recusa versões iguais ou anteriores e testa o novo executável antes da troca. O executável substituído fica ao lado com o sufixo `.old` até a próxima abertura. A pasta do programa precisa permitir gravação. Use `-no-update` para desligar. Compilações locais (`make run`, `go build` sem versão) e a demonstração não se atualizam. Versões até 0.3.5 precisam ser trocadas manualmente uma última vez.

O repositório é privado. O binário publicado leva embutido um token do GitHub para ler as releases, e qualquer pessoa com o arquivo consegue extraí-lo. Distribua os binários somente para quem pode ler o código. Use um token *fine-grained*, limitado a este repositório, com **Contents: Read-only**. Se o token expirar ou for revogado, gere outro, publique uma versão nova e troque o executável manualmente.

### Preparar a máquina que publica (uma vez)

1. Crie o token em [Fine-grained tokens](https://github.com/settings/personal-access-tokens/new), salve em `~/.config/tecnomail-release/token` com permissão 600 e confira com `make check-token`.
2. Execute `make signing-key` e inclua `internal/update/pubkey.txt` no commit. A chave privada fica em `~/.config/tecnomail-release/signing.key`. Guarde uma cópia segura: sem ela, as instalações existentes deixam de aceitar atualizações, e quem a obtiver pode assinar versões que elas aceitam.

### Publicar uma versão

Com as alterações em commit e enviadas ao GitHub, e o GitHub CLI autenticado:

```bash
make publish VERSION=1.2.3
```

O comando compila e assina os binários e cria a release `v1.2.3` como a mais recente.

## Operação

1. Em **Pendências**, clique em **Ativar hoje**. De segunda a sexta, a análise roda no horário configurado em **Configurações → Horário de análise**, conforme o relógio da estação. O padrão é **08:00–18:00**. Você pode definir início e fim entre **00:00 e 23:59**, com o fim sempre posterior ao início e no mesmo dia. Alterações salvas valem na hora. A autorização vale para a data corrente e é descartada ao reiniciar. Clique em **Pausar análise** para cancelar o ciclo em andamento. O painel continua acessível com a análise parada.
2. A varredura prioriza a caixa de entrada e alterna as demais pastas elegíveis. Os ciclos começam a cada cinco minutos. A primeira leitura de uma pasta começa pelos UIDs mais recentes e os ciclos seguintes avançam pelo histórico. A Lixeira reconhecida pelo IMAP, os nomes padrão, suas subpastas, a quarentena do Tecnomail e a pasta agregada `\All` são excluídas da varredura. Use **Outras pastas a excluir** para nomes locais personalizados. O aplicativo baixa uma prévia textual limitada, sem baixar anexos. Obtém metadados de Enviados e Rascunhos para distinguir correspondência de novas demandas.
3. Revise a fila por prioridade e categoria. Abra uma mensagem para preservar a classificação, concluir, corrigir, arquivar ou preparar um rascunho. **Arquivar no histórico** tira a mensagem da fila e a mantém pesquisável no Histórico; o e-mail continua no Expresso. Para reabrir, corrija o tipo da mensagem. Um rascunho salvo aparece na aba **Rascunhos**. As ações manuais no Expresso são configuradas separadamente.
4. A análise sinaliza retornos usando `In-Reply-To`, inclusive quando a resposta intermediária está em Enviados. Assunto e remetente coincidentes em um intervalo de 30 dias podem indicar recorrência. Um atendimento simples de acesso concluído há 30 dias pode aparecer em **Revisão após 30 dias** se a análise não identificou retornos ou recorrência. A decisão fica com o operador.
5. Corrija classificações para ensinar o Tecnomail. Correções semelhantes em pelo menos dois assuntos geram uma proposta na aba **Aprendizados**. Uma proposta aprovada passa a influenciar novas mensagens. O descarte de uma proposta é lembrado entre ciclos. Também é possível **ensinar uma regra** na própria mensagem ou em **Aprendizados**: ela vale na hora para novas mensagens com o termo e para as que aguardam triagem.
6. Com a IA habilitada, peça uma classificação para uma mensagem ou para a fila de **Triagem manual** (até 10 por vez, dentro do limite diário).

O padrão de persistência é `Tecnomail` dentro do diretório de configuração do usuário, por exemplo `~/.config/Tecnomail` no Linux e `%APPDATA%\Tecnomail` no Windows. Use `-data-dir` para escolher outro local. Ao reiniciar, é necessário entrar com a senha para desbloquear novamente o cofre. Encerrar a sessão web invalida a sessão, enquanto a autorização diária pode continuar até a pausa ou o horário de corte.

Se a senha do painel for perdida, pare o programa e execute `tecnomail reset -confirmar` com o mesmo `-data-dir`, se usado. O reset exclui o banco local e seus arquivos auxiliares, incluindo credenciais, mensagens indexadas, rascunhos, aprendizados e o registro de operações remotas. A próxima execução reinicia a configuração. O comando não conecta ao Expresso.

## Inbox Zero

Em **Configurações → Conta do Expresso**, habilite **Inbox Zero · arquivar mensagens respondidas**. A opção começa desabilitada. Durante os ciclos de análise, o Tecnomail revisita as mensagens da Caixa de entrada e move as respondidas para a quarentena. Para confirmar uma resposta, ele verifica a marca IMAP `\Answered` ou uma resposta direta em **Enviados** com o ID da mensagem original, remetente da conta configurada e destinatário correspondente. Assunto parecido ou rascunho salvo não conta como resposta. [IMAP4rev2](https://www.rfc-editor.org/rfc/rfc9051.html)

Os ciclos começam a cada cinco minutos. Cada ciclo pode verificar até 120 mensagens e mover até oito, priorizando as mais novas e revisitando as anteriores em rodízio. Mensagens novas ou sem resposta confirmada continuam na Caixa de entrada. Para abrir exceção, use **Manter na Caixa de entrada**. Uma mensagem restaurada fica protegida do arquivamento automático até você escolher **Permitir arquivamento automático**.

Na tela **Pastas do Expresso**, acompanhe as pendências, mensagens em triagem, itens de histórico e descartes sugeridos de cada pasta indexada. Abra a pasta para revisar os itens e aplicar as ações manuais. O Inbox Zero só move mensagens da Caixa de entrada.

## Quarentena e rascunhos no Expresso

Em **Configurações → Conta do Expresso**, habilite **Permitir operações manuais no Expresso**. Você inicia essas ações no detalhe de uma mensagem. A ativação diária controla a varredura, a IA e o Inbox Zero. O painel e as ações manuais continuam acessíveis fora dessa janela.

| Ação | Resultado |
| --- | --- |
| **Mover para quarentena** | Move uma mensagem candidata da pasta original para `Tecnomail-Quarentena`. Se a pasta ainda não existir, o Tecnomail a cria no primeiro uso. A pasta deve ficar fora das políticas institucionais de expurgo automático. O Expresso precisa anunciar `MOVE` nativo e fornecer o mapeamento de UIDs. |
| **Restaurar pasta original** | Restaura pela aba **Quarentena**, usando a identidade IMAP registrada. Se a pasta original tiver sido recriada ou removida, confira a mensagem no Expresso. |
| **Copiar rascunho salvo para o Expresso** | Copia uma vez o texto já salvo no painel para a pasta **Rascunhos**, marcado como rascunho. Revise assunto, destinatário e texto no Expresso. Edições posteriores no Tecnomail afetam o texto local. |
| **Verificar no Expresso** | Confere por leitura uma operação cuja resposta se perdeu. Se a confirmação ainda for inconclusiva, a operação fica sinalizada e o Tecnomail não a repete. |

O cofre registra a intenção antes de qualquer alteração e a confirmação depois. Se for perdido, as mensagens já movidas continuam acessíveis na pasta de quarentena do Expresso. Os rascunhos copiados continuam em **Rascunhos**. A versão 0.3.0 abre os cofres das versões 0.1.0 e 0.2.0. Depois da primeira gravação na 0.3.0, use a mesma versão ou uma mais recente para preservar o histórico e as configurações.

## OpenRouter

A IA fica desabilitada na configuração inicial. Configure a chave, o modelo e o limite diário em **Configurações → IA via OpenRouter**. O modelo padrão é **Claude Haiku Latest** (`~anthropic/claude-haiku-latest`). Escolha uma sugestão ou digite o identificador de outro modelo compatível. Um campo vazio volta ao padrão. O modelo já salvo em instalações anteriores continua selecionado. A chave fica no cofre. É possível usar um modelo de chat compatível com JSON Schema, inclusive GPT ou Claude, ou um Jev, como `typesafe/jev-1.14`, pela Decisions API. O chat pode propor categorias. O Jev escolhe entre categorias definidas no aplicativo. Abaixo de 0,80 de probabilidade para a opção escolhida, a análise recorre à triagem local. Esse limiar inicial deve ser calibrado com exemplos do GTEC.

A IA analisa somente parte das mensagens de triagem manual e tarefas ainda abertas que podem precisar de refinamento. Regras aprovadas, correções manuais, correspondência de saída e incidentes já reconhecidos como críticos ficam fora dessa fila. Uma sugestão da IA pode refinar uma tarefa identificada localmente, preservando sua presença na fila. São reservadas até seis chamadas por ciclo e 40 por dia por padrão. O limite diário configurável é de 1 a 250 chamadas. A reserva é salva antes da requisição para segurar o teto entre reinícios.

O texto enviado à IA se limita a trechos de assunto e corpo com mascaramento parcial de endereços, CPF/CNPJ, telefones, links e padrões de credenciais. Nomes e fatos institucionais ainda podem constar nesses trechos. Use uma chave autorizada para esse tratamento. As requisições pedem `zdr: true` e `data_collection: deny`. Para excluir endpoints com retenção de segurança, configure **ZDR only** na conta ou no guardrail da chave. A configuração de privacidade do OpenRouter também determina as opções disponíveis. [Zero Data Retention](https://openrouter.ai/docs/guides/features/zdr) · [Saída estruturada](https://openrouter.ai/docs/guides/features/structured-outputs)

## Controles e verificação

| Risco | Controle desta versão |
| --- | --- |
| Instruções vindas de mensagens ou do modelo | O cliente Go monta instruções fixas e fornece textos em campos de dados. O conteúdo da mensagem nunca monta prompts de sistema, parâmetros da API ou ações. O resultado é validado como tipo, categoria e prioridade. Anexos ficam fora do processamento. |
| Envio de e-mail ou contato externo | A sincronização IMAP usa `EXAMINE` e `BODY.PEEK`. As ações manuais exigem sessão autenticada, formulário protegido e habilitação do operador. O Inbox Zero exige habilitação, ativação diária e evidência de resposta. O cliente só movimenta com `UID MOVE` nativo e copia rascunhos com `APPEND` e a marca `\Draft`. A aplicação não possui comandos de envio ou expurgo. O único cliente de IA aceita dois caminhos HTTPS fixos do OpenRouter, bloqueia redirecionamentos e opera sem ferramentas. Notificações aparecem nas telas do Tecnomail. |
| Acesso à rede sem senha | HTTPS obrigatório fora do loopback, senha de configuração protegida por um código inicial do terminal, sessões aleatórias com expiração, limitação de tentativas, proteção CSRF e host fixado. |
| Cópia do banco | Uma chave Argon2id com sal aleatório e AES-256-GCM protege os dados da aplicação gravados no SQLite, incluindo credenciais e cópias de mensagens. O tamanho do banco e o sal ficam visíveis. O processo em execução retém a chave em memória enquanto o cofre está desbloqueado. |
| HTML, rastreadores e navegação | O corpo é convertido em texto, escapado no template e mostrado em uma área sem processamento HTMX. A política CSP limita recursos e conexões à origem do painel. O navegador recebe diretivas para impedir cache de conteúdo sensível. |
| Operação fora do horário | O agendador verifica data, dia da semana e horário antes de iniciar trabalho. Pausa, fim do horário e encerramento cancelam a conexão e a gravação dos resultados em curso. |

A validação inclui a recusa de comandos alternativos que marcariam mensagens como apagadas ou as expurgariam. As medidas seguem as práticas de armazenamento de senhas, sessões, CSRF e isolamento de entradas de modelos descritas pela OWASP. A verificação automatizada cobre HTTP em memória, um servidor IMAP de roteiro, respostas simuladas do OpenRouter, cofre, regras de triagem e agendamento. [Senhas](https://cheatsheetseries.owasp.org/cheatsheets/Password_Storage_Cheat_Sheet.html) · [Sessões](https://cheatsheetseries.owasp.org/cheatsheets/Session_Management_Cheat_Sheet.html) · [CSRF](https://cheatsheetseries.owasp.org/cheatsheets/Cross-Site_Request_Forgery_Prevention_Cheat_Sheet.html) · [Injeção de prompt](https://cheatsheetseries.owasp.org/cheatsheets/LLM_Prompt_Injection_Prevention_Cheat_Sheet.html)

## Próximas etapas

1. **Piloto no Expresso.** Em uma conta de teste, conferir nomes de pasta, exclusão da Lixeira, respostas IMAP, retenção da quarentena e recuperação após interrupção. Validar os rascunhos no webmail e o painel nos navegadores da rede. Medir a qualidade da triagem com exemplos rotulados.
2. **Operação em volume.** Evoluir o cofre inicial de uma carga criptografada para registros criptografados em lotes quando o volume da caixa exigir. Medir latência, retomada de ciclos e espaço ocupado. Validar as políticas institucionais e executar uma análise atualizada de dependências antes da produção.

A versão foi compilada para Linux e Windows x86-64. A leitura, a criação da pasta, o arquivamento automático e a restauração foram verificados em servidor IMAP simulado. O aceite em conta real, o acesso entre computadores na rede do GTEC, a integração ao vivo com OpenRouter e a execução no Windows ficam para o piloto. [IMAP MOVE e COPYUID](https://www.rfc-editor.org/rfc/rfc6851.html)

## Compilar

Go 1.26 ou posterior. Execute na raiz do código.

```bash
go test ./...
go vet ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -buildvcs=false -trimpath -ldflags "-s -w" -o dist/tecnomail-linux-amd64 ./cmd/tecnomail
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -buildvcs=false -trimpath -ldflags "-s -w" -o dist/tecnomail-windows-amd64.exe ./cmd/tecnomail
```

Para publicar uma versão com atualização automática, use `make release` (veja **Atualizações**).

## Testes

Na raiz do projeto, execute `make test` para rodar a suíte Go com detector de corridas. `make coverage` mede a cobertura de instruções do código Go em todos os pacotes do aplicativo e falha se o total for **80% ou menos**. Os relatórios por função e por arquivo ficam em `.test-output/coverage.txt` e `.test-output/coverage.html`.

Com Node.js 20 ou mais recente, instale as dependências e rode a suíte de navegador.

```bash
npm ci --prefix e2e
npm --prefix e2e exec -- playwright install firefox
make test-frontend
```

O Playwright abre o Firefox em resolução desktop e testa criação do cofre, login, logout, configuração do Expresso, modelo de IA, validação de horário, ativação e pausa, ordenação e filtros HTMX, navegação por pasta, triagem, rascunhos, quarentena e restauração, revisão em 30 dias e aprendizados. Cada cenário usa um cofre temporário, os handlers e templates reais e respostas simuladas do Expresso. Os testes Go exercitam separadamente o protocolo IMAP, o journal de operações, os controles de acesso, os limites do Inbox Zero e o TLS da rede local. Nenhuma conta ou chave de produção é necessária.

A suíte de navegador usa HTTPS em loopback por padrão. Onde o ambiente proíbe sockets TCP, `TECNOMAIL_E2E_RESTRICTED=1 make test-frontend` usa o mesmo Firefox e encaminha as requisições aos handlers Go por entrada e saída padrão. Nesse modo, o adaptador preserva os cookies e reproduz o destino dos redirecionamentos. A suíte Go testa separadamente os códigos HTTP e o TLS. Falhas do navegador deixam rastros e capturas em `.test-output/playwright`.
