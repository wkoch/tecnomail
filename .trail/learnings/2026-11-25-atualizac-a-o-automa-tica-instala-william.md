---
title: "Atualização automática: instala ao abrir ou por clique, só com assinatura, e depende de releases públicas"
author: William
date: 2026-11-25
branch: main
cost: { minutes: 5, tokens: 150999 }
id: l-e4e27849
scope: repo
status: active
src: agent
touches:
  - internal/update/update.go
  - internal/update/restart_unix.go
  - internal/update/restart_windows.go
  - internal/update/pubkey.txt
  - cmd/tecnomail-release/main.go
  - cmd/tecnomail/main.go
---

## Decided
O programa se atualiza ao abrir, antes do login, e com o painel aberto só quando o operador clica (apenas no navegador da própria máquina), porque reiniciar trava o cofre e cancela a ativação diária. Só instala manifesto assinado. Compilação sem versão ou sem chave pública não se atualiza.
O dono aceita tornar o repositório público somente se ele não tiver nenhuma informação interna da instituição nem do sistema de e-mail.

## Tried and ruled out
Atualização totalmente automática com o programa em uso foi recusada. Em 2026-11-24 a auditoria mostrou que o repositório ainda não atende à condição: nomes da instituição, endereço da conta e servidor de e-mail aparecem no código, no README, no histórico git, nas notas de release e dentro dos binários. Um repositório público só de binários também exporia isso.

## Watch out
Não tornar o repositório público antes de limpar código, histórico e releases antigas. Enquanto for privado, a consulta anônima falha e nada é atualizado. Perder a chave privada impede atualizar instalações existentes. Os nomes dos arquivos da release não podem mudar.

In the code: internal/update/ (update.go, pubkey.txt), cmd/tecnomail-release, Makefile (signing-key, release), cmd/tecnomail/main.go.
