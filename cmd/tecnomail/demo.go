package main

import (
	"fmt"
	"time"

	"tecnomail/internal/triage"
)

func demoState(now time.Time) triage.State {
	s := triage.NewState()
	s.Login = "tecnologia@appa.pr.gov.br"
	s.LastSync = now.Add(-15 * time.Minute)
	type example struct {
		subject, sender, body string
		folder                string
	}
	examples := []example{
		{"SAP indisponível no terminal de operações", "marina.lopes@example.org", "Desde o início do turno, o SAP está indisponível para a equipe de operações. O erro aparece após autenticar. Favor verificar a disponibilidade do sistema.", "INBOX"},
		{"Erro ao lançar requisição no SAP", "ricardo.melo@example.org", "Erro ao gravar a requisição no sistema. Ocorre na etapa de confirmação.", "INBOX"},
		{"Erro no sistema de credenciamento de visitantes", "paula.reis@example.org", "O sistema apresenta erro quando tento cadastrar um visitante.", "INBOX"},
		{"Reset de senha do Expresso", "fernanda.silva@example.org", "Esqueci a senha do Expresso e preciso redefinir a credencial.", "INBOX"},
		{"Conta bloqueada para acesso remoto", "bruno.costa@example.org", "Minha conta está bloqueada após a troca de senha. Poderiam verificar?", "INBOX"},
		{"Reset de senha do Expresso", "fernanda.silva@example.org", "Olá, sigo aguardando o reset de senha. Preciso acessar a caixa ainda hoje.", "INBOX"},
		{"Configuração de impressora da sala de apoio", "lucas.souza@example.org", "Solicito ajuda para configurar a impressora da sala de apoio.", "INBOX"},
		{"Impressora da sala administrativa", "diana.lima@example.org", "Solicito instalação da impressora de rede no computador novo.", "INBOX"},
		{"Informações sobre a troca de turno", "operacoes@example.org", "Segue a escala prevista para a próxima semana.", "INBOX"},
		{"Comunicado interno de manutenção", "comunicacao@example.org", "Comunicado encaminhado para ciência da equipe.", "INBOX"},
		{"Referência técnica para validação", "suporte@example.org", "Compartilho material para avaliar na reunião.", "INBOX"},
		{"Newsletter · Eventos de tecnologia", "editorial@example.org", "Confira as novidades do mês.", "INBOX/Spam"},
		{"Oferta exclusiva de licenças", "comercial@example.org", "Válido até sexta-feira.", "INBOX"},
		{"Termo de aceite · Atualização de rede", "fiscalizacao@example.org", "Registro de aceite da atualização de rede da sede.", "INBOX/Evidências"},
		{"Reset de senha da estação de apoio", "juliana.faria@example.org", "Preciso redefinir minha credencial de acesso.", "INBOX"},
		{"Acesso VPN para equipe de manutenção", "diego.mendes@example.org", "Solicito orientação sobre o acesso VPN da equipe.", "INBOX"},
	}
	var list []triage.Message
	for i, e := range examples {
		m := triage.Message{Subject: e.subject, Sender: e.sender, Body: e.body, Folder: e.folder,
			UID: uint32(i + 1), Validity: 1, MessageID: fmt.Sprintf("%d@example.org", i+1),
			Received: now.Add(-time.Duration(i+1) * 19 * time.Minute)}
		if i == 5 {
			m.Received = now.Add(-time.Hour)
			m.RepliesTo = []string{"4@example.org"}
		}
		if i == 14 {
			m.Received = now.AddDate(0, 0, -39)
		}
		list = append(list, m)
	}
	s.Ingest(list)
	for _, m := range list {
		id := m.Key()
		item := s.Items[id]
		switch m.UID {
		case 16:
			item.Draft = "Olá, Diego. Para orientar o acesso da equipe, preciso confirmar quais estações serão usadas e em qual período."
			item.ResolvedAt = now.Add(-time.Hour)
		case 15:
			item.ResolvedAt = now.AddDate(0, 0, -38)
		}
		s.Items[id] = item
		if m.UID == 7 || m.UID == 8 {
			s.Correct(id, triage.Task, "Equipamentos")
		}
	}
	s.Discover()
	return s
}
