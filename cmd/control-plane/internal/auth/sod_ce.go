// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package auth

// SoD: separation of duties can neither be enforced nor changed in the Community build (capability enterprise_auth): the policy is the default one
// (not enforced; its conflict pairs still steer LDAP role mapping to the least privileged role), whatever an earlier Enterprise period stored.
func (s *SessionStore) SoD() SoDPolicy { return DefaultSoDPolicy() }
