// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package ldaplookup looks up account names in the directory (LDAP) in bulk and with LIMITS (2.0.121): the ticket plan, the "unmapped accounts" bulk action and
// "refresh from LDAP" use it. It never makes the caller wait if the directory is slow or down: there is a per-search timeout, a total budget per request,
// an upper limit on the number of searches and a small in-memory cache (positive/negative TTL). No password, connection detail or raw directory error
// is returned; only a classified reason is. For each name the forms from identnorm.Forms are tried in order (as is first, then normalized);
// on "not found" the next form is tried, other results (found, no e-mail, ambiguous, unreachable) end the search.
package ldaplookup

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/identnorm"
)

// Reasons (Outcome.Reason). Empty = found and has an e-mail.
const (
	ReasonNotFound    = "ldap_not_found"   // hesap dizinde yok
	ReasonNoMail      = "ldap_no_mail"     // person exists, the e-mail attribute is empty/invalid
	ReasonAmbiguous   = "ldap_ambiguous"   // the filter matched more than one entry
	ReasonUnreachable = "ldap_unreachable" // the directory could not be reached / bound to
	ReasonBudget      = "ldap_budget"      // total time budget used up, not searched
	ReasonCap         = "ldap_cap"         // search count limit exceeded, not searched
	ReasonInvalid     = "ldap_invalid"     // account name cannot be searched (empty/too long)
)

// Default limits.
const (
	DefaultPerLookup   = 5 * time.Second
	DefaultBudget      = 12 * time.Second
	DefaultCap         = 25
	DefaultConcurrency = 4
	PositiveTTL        = 10 * time.Minute
	NegativeTTL        = 2 * time.Minute
	UnreachableTTL     = 30 * time.Second
	maxCacheEntries    = 2000
	maxForms           = 3
)

// Lookuper is what looks up a single account in the directory (auth.LDAPConfig provides it). The call is blocking; Looker enforces the timeout.
type Lookuper interface {
	LookupPerson(username string) (*auth.LDAPPerson, error)
}

// Outcome is the lookup result for one account.
type Outcome struct {
	Account string // input (as is)
	Lookup  string // the name that matched in the directory (or the last one tried)
	Person  *auth.LDAPPerson
	Reason  string // empty = found
	Cached  bool
}

// Found: the person was found and has a valid e-mail.
func (o Outcome) Found() bool { return o.Reason == "" && o.Person != nil }

// Batch is the result of a bulk lookup.
type Batch struct {
	Outcomes    []Outcome // in input order
	Looked      int       // number of unique accounts actually asked of the directory (excluding the cache)
	Capped      int       // number of unique accounts not searched because of the upper limit
	OutOfBudget int       // number of unique accounts not searched because the budget ran out
	Unreachable int       // number of accounts for which the directory was unreachable
}

// Limits are the limits of a bulk lookup; a zero value selects the default.
type Limits struct {
	PerLookup, Budget time.Duration
	Cap, Concurrency  int
}

func (l Limits) norm() Limits {
	if l.PerLookup <= 0 {
		l.PerLookup = DefaultPerLookup
	}
	if l.Budget <= 0 {
		l.Budget = DefaultBudget
	}
	if l.Cap <= 0 {
		l.Cap = DefaultCap
	}
	if l.Concurrency <= 0 {
		l.Concurrency = DefaultConcurrency
	}
	return l
}

type cacheEntry struct {
	person  *auth.LDAPPerson
	reason  string
	lookup  string
	expires time.Time
}

// Cache is a small in-memory cache with expiry (key: configuration fingerprint + lowercased raw name).
type Cache struct {
	mu  sync.Mutex
	m   map[string]cacheEntry
	now func() time.Time
}

// NewCache creates an empty cache.
func NewCache() *Cache { return &Cache{m: map[string]cacheEntry{}, now: time.Now} }

func (c *Cache) get(key string) (cacheEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[key]
	if !ok {
		return cacheEntry{}, false
	}
	if !c.now().Before(e.expires) {
		delete(c.m, key)
		return cacheEntry{}, false
	}
	return e, true
}

func (c *Cache) put(key string, e cacheEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.m) >= maxCacheEntries {
		now := c.now()
		for k, v := range c.m {
			if !now.Before(v.expires) {
				delete(c.m, k)
			}
		}
		if len(c.m) >= maxCacheEntries {
			c.m = map[string]cacheEntry{}
		}
	}
	c.m[key] = e
}

// Len is the number of entries in the cache.
func (c *Cache) Len() int { c.mu.Lock(); defer c.mu.Unlock(); return len(c.m) }

// Looker runs the bounded bulk lookup.
type Looker struct {
	L           Lookuper
	Fingerprint string // goes into the cache key (url+base+filter+rule; NO password)
	Cache       *Cache
	Limits      Limits
	Rule        identnorm.Rule
}

func (k *Looker) key(account string) string {
	return k.Fingerprint + "\x00" + strings.ToLower(strings.TrimSpace(account))
}

func (k *Looker) forms(account string) []string {
	f := identnorm.Forms(account, k.Rule)
	if len(f) > maxForms {
		f = f[:maxForms]
	}
	return f
}

type probe struct {
	p   *auth.LDAPPerson
	err error
}

// one looks up a single form with the timeout.
func (k *Looker) one(ctx context.Context, name string, per time.Duration) probe {
	ch := make(chan probe, 1)
	go func() {
		p, err := k.L.LookupPerson(name)
		ch <- probe{p, err}
	}()
	tctx, cancel := context.WithTimeout(ctx, per)
	defer cancel()
	select {
	case r := <-ch:
		return r
	case <-tctx.Done():
		return probe{err: auth.ErrLDAPUnavailable} // the background call ends on its own at the configured timeout
	}
}

func classify(r probe) (reason string, person *auth.LDAPPerson, ttl time.Duration) {
	switch {
	case r.err == nil && r.p != nil:
		p := *r.p
		p.Mail = strings.TrimSpace(p.Mail)
		if !validMail(p.Mail) {
			return ReasonNoMail, &p, NegativeTTL
		}
		return "", &p, PositiveTTL
	case errors.Is(r.err, auth.ErrLDAPAmbiguous):
		return ReasonAmbiguous, nil, NegativeTTL
	case errors.Is(r.err, auth.ErrLDAPUnavailable):
		return ReasonUnreachable, nil, UnreachableTTL
	case errors.Is(r.err, auth.ErrLDAPInvalid):
		return ReasonNotFound, nil, NegativeTTL
	}
	return ReasonUnreachable, nil, UnreachableTTL
}

func (k *Looker) lookupOne(ctx context.Context, account string) Outcome {
	lim := k.Limits.norm()
	out := Outcome{Account: account}
	forms := k.forms(account)
	if len(forms) == 0 {
		out.Reason = ReasonInvalid
		return out
	}
	var ttl time.Duration
	for _, f := range forms {
		out.Lookup = f
		out.Reason, out.Person, ttl = classify(k.one(ctx, f, lim.PerLookup))
		if out.Reason != ReasonNotFound {
			break
		}
		if ctx.Err() != nil {
			out.Reason, ttl = ReasonUnreachable, UnreachableTTL
			break
		}
	}
	if k.Cache != nil {
		k.Cache.put(k.key(account), cacheEntry{person: out.Person, reason: out.Reason, lookup: out.Lookup, expires: k.Cache.now().Add(ttl)})
	}
	return out
}

// LookupMany looks up the accounts. The same name is asked once; at most Cap unique names are asked and the rest get ReasonCap; if the total time exceeds Budget
// the unsearched ones get ReasonBudget. Entries served from the cache do not count toward Cap or Budget.
func (k *Looker) LookupMany(ctx context.Context, accounts []string) Batch {
	lim := k.Limits.norm()
	bctx, cancel := context.WithTimeout(ctx, lim.Budget)
	defer cancel()

	uniq := map[string]int{}
	var names []string
	for _, a := range accounts {
		key := strings.ToLower(strings.TrimSpace(a))
		if _, ok := uniq[key]; !ok {
			uniq[key] = len(names)
			names = append(names, a)
		}
	}
	res := make([]Outcome, len(names))
	var todo []int
	for i, a := range names {
		if len(k.forms(a)) == 0 {
			res[i] = Outcome{Account: a, Reason: ReasonInvalid}
			continue
		}
		if k.Cache != nil {
			if e, ok := k.Cache.get(k.key(a)); ok {
				res[i] = Outcome{Account: a, Lookup: e.lookup, Person: e.person, Reason: e.reason, Cached: true}
				continue
			}
		}
		todo = append(todo, i)
	}
	b := Batch{}
	if len(todo) > lim.Cap {
		for _, i := range todo[lim.Cap:] {
			res[i] = Outcome{Account: names[i], Reason: ReasonCap}
			b.Capped++
		}
		todo = todo[:lim.Cap]
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	sem := make(chan struct{}, lim.Concurrency)
	for _, i := range todo {
		acquired := false
		select {
		case sem <- struct{}{}:
			acquired = true
		case <-bctx.Done():
		}
		if bctx.Err() != nil {
			if acquired {
				<-sem
			}
			res[i] = Outcome{Account: names[i], Reason: ReasonBudget}
			b.OutOfBudget++
			continue
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			o := k.lookupOne(bctx, names[i])
			mu.Lock()
			res[i] = o
			b.Looked++
			if o.Reason == ReasonUnreachable {
				b.Unreachable++
			}
			mu.Unlock()
		}(i)
	}
	wg.Wait()
	b.Outcomes = make([]Outcome, len(accounts))
	for j, a := range accounts {
		o := res[uniq[strings.ToLower(strings.TrimSpace(a))]]
		o.Account = a
		b.Outcomes[j] = o
	}
	return b
}

func validMail(s string) bool {
	if s == "" || len(s) > 254 || strings.ContainsAny(s, " \t\r\n<>,;\"") {
		return false
	}
	at := strings.LastIndex(s, "@")
	return at > 0 && at < len(s)-1 && strings.Contains(s[at+1:], ".") && !strings.HasSuffix(s, ".")
}
