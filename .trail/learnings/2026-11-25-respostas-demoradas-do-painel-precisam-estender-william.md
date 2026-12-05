---
title: "Respostas demoradas do painel precisam estender o prazo de escrita, e publicar versão tem armadilhas conhecidas"
author: William
date: 2026-11-25
branch: main
cost: { minutes: 2, tokens: 49732 }
id: l-4adff20b
scope: repo
status: active
src: agent
touches:
  - Makefile
  - README.md
  - cmd/tecnomail-release/main.go
  - cmd/tecnomail-release/main_test.go
  - cmd/tecnomail/main.go
  - cmd/tecnomail/main_test.go
  - e2e/panel.spec.mjs
  - internal/triage/ai.go
  - internal/triage/classify.go
  - internal/triage/state.go
---

## Decided
Toda ação do painel que pode passar de meio minuto (chamada à IA, download de atualização) estende o prazo de escrita da própria resposta, because o servidor corta a escrita em 30 segundos e a tela não recebe o resultado. Versões saem direto do ramo principal, um commit por versão, because é o histórico que o repositório já segue.

## Tried and ruled out
Limitar só o contexto da chamada à IA para deixar tempo de renderizar falhava, because os limites usados (50 e 100 segundos) eram maiores que o prazo de escrita. O formulário de ensinar regra exigia prioridade e uma das telas não enviava o campo, so ensinar uma pendência sempre falhava.

## Watch out
A meta de cobertura acima de 80% já falhava antes desta versão, com 79,6%, e caiu para 77,3% because as telas de ajuda da IA não têm teste. A atualização foi provada contra o GitHub real só no Linux, so no Windows ainda é hipótese. O programa só respeita proxy definido por variável de ambiente, otherwise a consulta falha em rede que exige o proxy do sistema.

In the code: internal/web/server.go (installUpdate), internal/web/views.go (assistItem, batchAssist, teach), cmd/tecnomail/main.go (WriteTimeout), Makefile (publish, coverage), internal/update/update.go.
