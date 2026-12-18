// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"context"
	"log"
	"strings"
	"sync"

	"github.com/qubesight/control-plane/internal/api"
	"github.com/qubesight/control-plane/internal/snmpd"
)

// snmpV1V2CWithV3 decides whether v1/v2c traps (with the registered community) are also accepted when SNMPv3 is enabled. While v3 is on, v1/v2c is accepted only with a community
// the operator explicitly set, or when the operator has never configured v3:
//   - a registered community different from the product's default ("qubesight"): the operator entered it;
//   - the default community, only if QubeSight applied it to the Guardium alerter (applied_at: "Apply to Guardium (SNMP)" or the integration wizard;
//     both apply only v2c). This protects the traps of an install that set up the alerter with v2c and later switched the SNMP profile to v3 for the health query;
//   - the default community, when there is no SNMPv3 password in the record at all (SEC-02 review): "v3" is only the product's default profile, the operator has not
//     configured v3 and the Guardium alerter may have been set up manually with v2c + "qubesight" per the documentation (applied_at empty). Rejecting these traps would
//     silently lose live events after the upgrade. Remaining risk: the default community is known to everyone; someone who can reach the listener by UDP
//     and passes the ingest source allow list can write events (the same holds while v3 is off).
//
// When v3 passwords are registered and the default community has not been applied, v1/v2c is rejected: otherwise a v2c packet sent with the publicly known community
// would bypass the v3 authentication the operator enabled.
func snmpV1V2CWithV3(s api.GuardiumSMTPSettings) bool {
	c := strings.TrimSpace(s.SnmpCommunity)
	if c == "" {
		return false
	}
	if c == snmpd.DefaultCommunity {
		return strings.TrimSpace(s.AppliedAt) != "" || !s.SnmpV3CredentialsStored
	}
	return true
}

// snmpListenerConfig produces the listener's v3 configuration from the registered SNMP setting.
func snmpListenerConfig(settings api.GuardiumSMTPSettings) snmpd.V3Config {
	if settings.SnmpVersion != "v3" {
		return snmpd.V3Config{Enabled: false}
	}
	user := settings.SnmpV3User
	if user == "" {
		user = "qubesight"
	}
	return snmpd.V3Config{
		Enabled:      true,
		User:         user,
		AuthProto:    settings.SnmpV3AuthProto,
		AuthPassword: settings.SnmpV3AuthPass,
		PrivProto:    settings.SnmpV3PrivProto,
		PrivPassword: settings.SnmpV3PrivPass,
		AcceptV1V2C:  snmpV1V2CWithV3(settings),
	}
}

// snmpConfigLoader loads the SNMP listener's setting from PostgreSQL (at startup and on snmp-reload). A read error does NOT CHANGE the listener's current policy
// (SEC-02 review): the last successfully loaded configuration is returned and the community is not touched. For example an
// snmp-reload during a PG failover in the cluster does not make v2c and v3 traps get rejected until the next reload, and does not overwrite the custom community with the default. If at startup there is no
// good setting at all the pre-fix behaviour continues (v3 off, v1/v2c with the product's default community) and this is logged loudly.
type snmpConfigLoader struct {
	read         func(context.Context) (api.GuardiumSMTPSettings, error)
	setCommunity func(string)

	mu   sync.Mutex
	last *snmpd.V3Config
}

func (l *snmpConfigLoader) load() snmpd.V3Config {
	settings, err := l.read(context.Background())
	l.mu.Lock()
	defer l.mu.Unlock()
	if err != nil {
		if l.last != nil {
			log.Printf("[worker] could not read the SNMP settings; the listener continues with the last loaded settings (v3=%t): %v", l.last.Enabled, err)
			return *l.last
		}
		log.Printf("[worker] WARNING: could not read the SNMP settings and no settings are loaded: the listener starts with the product default (SNMPv3 off, "+
			"v1/v2c only with the product's default community). A saved v3 or custom community setting does not apply until the setting is read and snmp-reload is done: %v", err)
		return snmpd.V3Config{}
	}
	if c := strings.TrimSpace(settings.SnmpCommunity); c != "" && l.setCommunity != nil {
		l.setCommunity(c)
	}
	cfg := snmpListenerConfig(settings)
	l.last = &cfg
	return cfg
}

// loaded says whether a setting has been loaded successfully at least once (if it could not be read at startup the worker retries).
func (l *snmpConfigLoader) loaded() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.last != nil
}
