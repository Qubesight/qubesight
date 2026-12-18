// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/qubesight/control-plane/internal/capabilities"
)

// Community build: agents, automations, flows and person tickets are Enterprise features and are not compiled in. The four services exist only
// as empty values so that Assurance keeps one shape in both builds; they have no job and their routes are the generated stubs in ee_routes_ce.go
// (501 capability_disabled). The seams of orchestration_shared.go answer "nothing there".

type AgentService struct{}

func NewAgentService(a *Assurance) *AgentService                              { return &AgentService{} }
func (s *AgentService) Start(ctx context.Context)                             {}
func (s *AgentService) licensed() bool                                        { return false }
func (s *AgentService) onAlert(ctx context.Context, rule AlertRule, al Alert) {}

type FlowService struct{}

func NewFlowService(a *Assurance, ag *AgentService) *FlowService             { return &FlowService{} }
func (s *FlowService) Start(ctx context.Context)                             {}
func (s *FlowService) onAlert(ctx context.Context, rule AlertRule, al Alert) {}

type PersonTicketService struct{}

func NewPersonTicketService(a *Assurance) *PersonTicketService { return &PersonTicketService{} }
func (s *PersonTicketService) Start(ctx context.Context)       {}

type AutomationService struct{}

func NewAutomationService(a *Assurance) *AutomationService { return &AutomationService{} }
func (s *AutomationService) Start(ctx context.Context)     {}

func (a *Assurance) serviceAccountItems() serviceAccountItems { return nil }
func (a *Assurance) wireTicketHub()                           {}

// aiHubInboxEnterpriseDeps: no automation or agent counters in the Community build.
func (a *Assurance) aiHubInboxEnterpriseDeps(reg *capabilities.Registry, d *aiHubInboxDeps) {}

// planOpenPersonTickets: the assistant tool open_person_tickets answers what an unlicensed build answers.
func (a *Assurance) planOpenPersonTickets(ctx context.Context, c *mcpCall, args map[string]any) (*aiChange, error) {
	return nil, &mcpToolError{msg: "person tickets are an Enterprise feature (capability ai_tickets); enter the licence key in Settings > License"}
}

// ticketMailFailures: no ticket mail exists in the Community build.
func ticketMailFailures(ctx context.Context, db *sql.DB) (tickets int, lastErr string, maxAttempts int, err error) {
	return 0, "", 0, nil
}

// orchDecisionEnterpriseDeps: no Enterprise decision source in the Community build.
func (a *Assurance) orchDecisionEnterpriseDeps(reg *capabilities.Registry, hub aiHubDeps, canAct bool, d *orchDecisionDeps) {
}

// orchRunRowsEnterprise: no automation, agent or flow runs exist in the Community build.
func (a *Assurance) orchRunRowsEnterprise(ctx context.Context, reg *capabilities.Registry, q orchRunQuery) []orchRun {
	return []orchRun{}
}

// runStatsEnterprise: no run statistics exist in the Community build.
func (a *Assurance) runStatsEnterprise(ctx context.Context, reg *capabilities.Registry, since time.Time) ([]orchRunStat, error) {
	return []orchRunStat{}, nil
}

// ceMarkTickets: what the application-account mark does with a ticket in the Community build. A person ticket is looked up like the Enterprise
// service looks it up (the account and server it names), so marking from a ticket answers "ticket not found" for an unknown ticket, like an
// unlicensed official build. Closing a ticket and writing a note are ticket-service logic (Enterprise): the Community build has no ticket that could
// be closed, and a row stored by an earlier Enterprise period is not changed here.
type ceMarkTickets struct{ a *Assurance }

func (m ceMarkTickets) Account(ctx context.Context, id string) (string, string, error) {
	db := m.a.pg()
	if db == nil {
		return "", "", sql.ErrNoRows
	}
	var user, server string
	if err := db.QueryRowContext(ctx, `SELECT db_user, db_server FROM person_tickets WHERE id = $1`, id).Scan(&user, &server); err != nil {
		return "", "", err
	}
	return user, server, nil
}

func (m ceMarkTickets) CloseAppAccount(ctx context.Context, id, actor string) error {
	return errNoTicketService
}

func (m ceMarkTickets) AddNote(ctx context.Context, id, text, actor string) error {
	return errNoTicketService
}

var errNoTicketService = errors.New("the ticket service is part of the Enterprise build")

func (a *Assurance) serviceMarkTickets() serviceMarkTickets { return ceMarkTickets{a: a} }
