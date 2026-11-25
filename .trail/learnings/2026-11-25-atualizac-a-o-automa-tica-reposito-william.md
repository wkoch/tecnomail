---
title: "Atualização automática: repositório privado, token de leitura embutido no binário, instala ao abrir ou por clique"
author: William
date: 2026-11-25
branch: main
cost: { minutes: 1, tokens: 1835 }
id: l-09d4a6cd
scope: repo
status: active
replaces: l-e4e27849
src: agent
touches:
  - README.md
---

## Decided
O repositório continua privado e o binário publicado leva um token de leitura embutido, because só o dono usa o programa e ele aceitou que o token pode ser extraído do arquivo. A atualização instala ao abrir, antes do login, e com o painel aberto só por clique na própria máquina, because reiniciar trava o cofre e cancela a ativação diária. Só instala manifesto assinado, because o executável baixado substitui o programa que guarda as credenciais.

## Tried and ruled out
Tornar o repositório público foi descartado, because havia informação interna no código, no histórico, nas releases e nos binários. Pedir o token nas Configurações foi descartado, because o dono preferiu não configurar nada em cada instalação. Atualização automática com o programa em uso foi recusada, because interromperia a análise até um novo login.

## Watch out
O token e a chave de assinatura ficam fora do repositório, otherwise vazam no histórico. O token deve ser fine-grained, só deste repositório e só leitura, because quem recebe o binário consegue extraí-lo e ler o código. Token expirado ou chave perdida exigem trocar o executável manualmente, because as instalações deixam de aceitar atualizações.

In the code: internal/update/update.go (Token), Makefile (check-token, release, publish), README.md.
