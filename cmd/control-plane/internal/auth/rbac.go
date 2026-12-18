// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"errors"
	"fmt"
)

// Authorizer evaluates role and resource-level access permissions based on the V2 RBAC matrix.
type Authorizer struct{}

func NewAuthorizer() *Authorizer {
	return &Authorizer{}
}

// CanAccess evaluates whether a user can execute the requested action.
// There is no per-database scope (assigned_dbs) (SEC-02 #3): the field was removed because no data path enforced it; a real
// database scope will be added later as a separate feature.
func (a *Authorizer) CanAccess(user *User, action Action) error {
	if user == nil {
		return errors.New("unauthenticated: user is required")
	}

	role := NormalizeRole(user.Role)

	switch role {
	case RoleAdmin:
		// Admin has full access across all databases and administrative operations.
		switch action {
		case ActionViewSensitiveSQL, ActionExportReports:
			// If permissions are explicitly specified on user, check them; otherwise Admin has default access
			if len(user.Permissions) > 0 && !hasPermission(user.Permissions, string(action)) {
				return fmt.Errorf("%w: %s requires permission grant", ErrForbiddenSpecialPermission, action)
			}
			return nil
		default:
			return nil
		}

	case RoleAnalyst:
		// Security Analyst:
		// - Manage users/license/config: strictly forbidden
		// - Query activity, draft rules, review alerts: permitted
		// - Sensitive SQL, publish rules, trigger restore, export reports, reinstall policy: requires explicit permission grant
		switch action {
		case ActionManageUsers, ActionManageLicense, ActionManageConfig:
			return fmt.Errorf("%w: analysts cannot modify administrative settings, users or licences", ErrForbiddenAdminOnly)
		case ActionPublishRules, ActionTriggerRestore, ActionExportReports, ActionViewSensitiveSQL, ActionReinstallPolicy:
			if !hasPermission(user.Permissions, string(action)) {
				return fmt.Errorf("%w: analyst requires explicit '%s' permission", ErrForbiddenSpecialPermission, action)
			}
			return nil
		case ActionQueryActivity, ActionDraftRules, ActionReviewAlerts:
			return nil
		default:
			return ErrForbiddenAdminOnly
		}

	case RoleDBA:
		// Database Administrator:
		// - Manage users/license, publish global rules: strictly forbidden
		switch action {
		case ActionManageUsers, ActionManageLicense, ActionPublishRules:
			return fmt.Errorf("%w: DBA cannot manage users, licences or publish global rules", ErrForbiddenAdminOnly)
		case ActionManageConfig, ActionTriggerRestore, ActionExportReports, ActionViewSensitiveSQL, ActionReinstallPolicy:
			if !hasPermission(user.Permissions, string(action)) {
				return fmt.Errorf("%w: DBA requires explicit '%s' permission", ErrForbiddenSpecialPermission, action)
			}
			return nil
		case ActionQueryActivity, ActionDraftRules, ActionReviewAlerts:
			return nil
		default:
			return ErrForbiddenAdminOnly
		}

	case RoleAuditor:
		// Auditor:
		// - Read-only: cannot perform mutating actions
		// - Query activity, review alerts: permitted
		// - Export reports, view sensitive SQL: requires explicit permission
		switch action {
		case ActionManageUsers, ActionManageLicense, ActionManageConfig, ActionDraftRules, ActionPublishRules, ActionTriggerRestore, ActionReinstallPolicy:
			return fmt.Errorf("%w: auditor cannot perform mutating actions", ErrForbiddenReadOnly)
		case ActionExportReports, ActionViewSensitiveSQL:
			if !hasPermission(user.Permissions, string(action)) {
				return fmt.Errorf("%w: auditor requires explicit '%s' permission", ErrForbiddenSpecialPermission, action)
			}
			return nil
		case ActionQueryActivity, ActionReviewAlerts:
			return nil
		default:
			return ErrForbiddenReadOnly
		}

	default:
		return fmt.Errorf("unrecognized role '%s'", role)
	}
}

func hasPermission(perms []string, p string) bool {
	for _, perm := range perms {
		if perm == "all" || perm == p {
			return true
		}
	}
	return false
}
