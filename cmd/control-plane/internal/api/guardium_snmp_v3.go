// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

type guardiumSNMPv3Config struct {
	Username  string
	AuthProto string
	AuthPass  string
	PrivProto string
	PrivPass  string
	State     string
}

func (gm *GuardiumManager) getGuardiumSNMPv3Config(ctx context.Context, cmIP, ip string) (*guardiumSNMPv3Config, error) {
	pg := gm.getDB()
	if pg == nil {
		return nil, errNoConfigDB
	}
	var config guardiumSNMPv3Config
	var authEnc, privEnc string
	err := pg.QueryRowContext(ctx, `SELECT user_name, auth_proto, auth_pass_enc, priv_proto, priv_pass_enc, state
		FROM guardium_snmp_device_v3_credentials WHERE cm_ip = $1 AND ip = $2`, cmIP, ip).
		Scan(&config.Username, &config.AuthProto, &authEnc, &config.PrivProto, &privEnc, &config.State)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	config.AuthPass, err = decryptPassword(authEnc)
	if err != nil || config.AuthPass == "" {
		return nil, fmt.Errorf("SNMPv3 auth bilgisi çözülemedi")
	}
	config.PrivPass, err = decryptPassword(privEnc)
	if err != nil || config.PrivPass == "" {
		return nil, fmt.Errorf("SNMPv3 priv bilgisi çözülemedi")
	}
	return &config, nil
}

func (gm *GuardiumManager) saveGuardiumSNMPv3Config(ctx context.Context, cmIP, ip string, config *guardiumSNMPv3Config) error {
	authEnc, err := encryptPassword(config.AuthPass)
	if err != nil {
		return err
	}
	privEnc, err := encryptPassword(config.PrivPass)
	if err != nil {
		return err
	}
	pg := gm.getDB()
	if pg == nil {
		return errNoConfigDB
	}
	_, err = pg.ExecContext(ctx, `INSERT INTO guardium_snmp_device_v3_credentials
		(cm_ip, ip, user_name, auth_proto, auth_pass_enc, priv_proto, priv_pass_enc, state, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NOW())
		ON CONFLICT (cm_ip, ip) DO UPDATE SET user_name = EXCLUDED.user_name, auth_proto = EXCLUDED.auth_proto, auth_pass_enc = EXCLUDED.auth_pass_enc,
			priv_proto = EXCLUDED.priv_proto, priv_pass_enc = EXCLUDED.priv_pass_enc, state = EXCLUDED.state, updated_at = NOW()`,
		cmIP, ip, config.Username, config.AuthProto, authEnc, config.PrivProto, privEnc, config.State)
	return err
}
