---
title: A fila de pendências ordena por prioridade por padrão; data é a alternativa
author: William
date: 2026-11-19
branch: main
cost: { minutes: 1, tokens: 899 }
id: l-cbe4fe4b
scope: repo
status: active
src: agent
touches:
  - internal/web/views.go
  - internal/web/workflows_test.go
---

## Decided
Nas telas Pendências e Pasta, a fila abre ordenada por prioridade (alta primeiro) e depois por data, porque quem atende precisa ver o urgente antes. Quem quiser só por data usa sort=date.

## Tried and ruled out
Deixar a prioridade opcional (sort=priority) falhou, because nenhum controle da tela a ativava: a fila abria só por data e o teste de ordenação falhava com "queue priority or supersession was ignored".

## Watch out
O teste TestOperatorActionsAndOrganization exige a prioridade como padrão, otherwise falha. SortURL existe mas nenhuma tela o usa ainda, então não há controle visível para trocar a ordem.

In the code: internal/web/queue.go (readQueue, values), internal/web/views.go (renderDashboard), internal/web/workflows_test.go.
