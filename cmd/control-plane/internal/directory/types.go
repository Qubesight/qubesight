// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package directory answers the question "who is the real person behind this database account?" (2.0.119, Identity and Access -> Account directory).
//
// Fixed contract (person tickets and alarm features are written against this interface; it does not change):
//
//	type Person struct { Name, Mail, Department, ManagerName, ManagerMail string; Kind string; Source string }
//	type Query struct { DBUser, Server, DBType, ClientIP string }
//	type Resolver interface { Resolve(ctx, Query) (Person, bool, error); ResolveMany(ctx, []Query) ([]Result, error) }
//
// The most specific rule wins: server+user+client IP > server+user > user (the database type also adds specificity).
package directory

import "context"

// Account kinds.
const (
	KindPerson  = "person"  // an account that belongs to a single person
	KindService = "service" // application/service account: no ticket is opened to a person
	KindShared  = "shared"  // shared account (SYS, sa, postgres ...): the person is found only by the client IP
)

// Kaynaklar.
const (
	SourceManual = "manual"
	SourceCSV    = "csv"
	SourceLDAP   = "ldap"
	SourceDB     = "db" // synced from the customer database (2.0.121)
)

// Reasons for not being resolved (Result.Reason).
const (
	ReasonUnmapped      = "unmapped"        // no rule at all for the account
	ReasonService       = "service_account" // the account is marked as a service account
	ReasonSharedNeedsIP = "shared_needs_ip" // shared account and this client IP is not mapped to a person
	ReasonNoMail        = "no_mail"         // the person is known but has no e-mail
)

// Person is the person behind the account.
type Person struct {
	Name        string
	Mail        string
	Department  string
	ManagerName string
	ManagerMail string
	Kind        string // person | service | shared
	Source      string // manual | csv | ldap
}

// Query is the account to be resolved and its context (if any). An empty field means "unknown".
type Query struct {
	DBUser   string
	Server   string
	DBType   string
	ClientIP string
}

// Result is the result of a query. While Found=false Reason says the cause; Person is still filled if a rule was found (service_account, no_mail).
type Result struct {
	Query
	Person
	Found  bool
	Reason string
	// Matched: the account name of the matching rule (it differs from the one in the query if the name in the query matched after being normalized).
	Matched string
}

// Resolver is the interface held by the callers (person tickets, alarms).
type Resolver interface {
	// Resolve resolves a single account. found=true only if the person was found and has an e-mail.
	Resolve(ctx context.Context, q Query) (Person, bool, error)
	// ResolveMany reads the rule table once and resolves all of them; the result order is the same as the input.
	ResolveMany(ctx context.Context, qs []Query) ([]Result, error)
}
