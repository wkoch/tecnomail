---
title: Arquivar substitui o descarte local; quarentena só vale para descarte sugerido e revisão de 30 dias
author: William
date: 2026-11-19
branch: main
cost: { minutes: 6, tokens: 43161 }
id: l-e977f33e
scope: repo
status: active
src: agent
touches:
  - internal/triage/state.go
  - internal/vault/vault.go
  - internal/web/views.go
  - e2e/panel.spec.mjs
---

## Decided
O descarte local virou "Arquivar no histórico": a mensagem sai da fila e fica no Histórico, sem mexer no Expresso. O marcador antigo de descarte só existe para migrar dados salvos, because ele duplicava o histórico e a quarentena já tem marcador próprio.

## Tried and ruled out
Manter a tela "Descartes locais" para reverter foi descartado, because quase ninguém a abriria e ela exigia uma regra a mais em todo o código. O teste de navegador falhou na primeira tentativa, because ele esperava mandar para a quarentena um item já arquivado.

## Watch out
Uma mensagem arquivada não pode ir para a quarentena, otherwise a regra de mover só para descarte sugerido ou revisão de 30 dias seria quebrada. Para isso, o teste volta o tipo para "Descarte sugerido" antes. Arquivar conta como correção manual e limpa a data de conclusão.

In the code: internal/triage/state.go (Archive, Migrate), internal/vault/vault.go (read), internal/web/views.go (itemChange), e2e/panel.spec.mjs.
