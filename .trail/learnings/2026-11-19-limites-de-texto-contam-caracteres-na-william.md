---
title: "Limites de texto contam caracteres, não bytes, e o formulário aceita até 128 KB"
author: William
date: 2026-11-19
branch: main
cost: { minutes: 6, tokens: 188065 }
id: l-60f05514
scope: repo
status: active
src: agent
touches:
  - internal/web/server.go
  - internal/web/views.go
  - internal/web/pages.html
  - internal/web/assets/app.css
  - internal/web/assets/hours.js
  - internal/web/queue.go
---

## Decided
Rascunho (6.000) e categoria (80) passam a ser contados em caracteres, igual ao maxlength do navegador, e as quebras de linha são guardadas como LF. O corpo de formulário aceita até 128 KB. Erros viram página do painel com caminho de volta, e o texto digitado volta preenchido quando a validação falha.

## Tried and ruled out
Manter len() em bytes: um rascunho acentuado dentro do limite do campo era recusado e o texto se perdia.

## Watch out
Com URL-encoding, 6.000 caracteres acentuados passam de 32 KB (o limite antigo) e davam "Formulário inválido" em texto puro. Se baixar o limite de novo, o teste TestFailuresKeepOperatorInsideThePanelAndKeepTheirInput falha.

In the code: internal/web/server.go (handler, fail), internal/web/views.go (cleanDraft, maxDraft, renderItemEdit, keepSubmitted), internal/web/hardening_test.go.
