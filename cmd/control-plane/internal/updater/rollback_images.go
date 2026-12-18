// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"fmt"
	"strings"

	"github.com/qubesight/control-plane/internal/patch"
)

// ErrRollbackImagesMissing: the images of the release a rollback would return to are no longer on this host (a cleanup removed them).
// It wraps patch.ErrIncompatible, so the update service answers 409 and the console shows the code below instead of starting a rollback
// that would fail half way (2.0.140: the lab offered "roll back to 2.0.138" after the old images had been deleted).
var ErrRollbackImagesMissing = fmt.Errorf("%w: rollback_images_missing", patch.ErrIncompatible)

// RollbackImagesError names the services whose previous image is gone.
type RollbackImagesError struct {
	Version string
	Missing []string // service names
}

// Error is English only: the update service writes English, and the control plane's relay (patch_admin.go) translates it into message (TR)
// and message_en (EN). A message that carried both languages in one string ended up in message_en as Turkish (lab round 4, F4).
func (e *RollbackImagesError) Error() string {
	return fmt.Sprintf("rollback to %s is not possible: the images of %s are no longer on this host", e.Version, strings.Join(e.Missing, ", "))
}

func (e *RollbackImagesError) Unwrap() error { return ErrRollbackImagesMissing }

// missingRollbackImages returns the services of the previous release whose image (by content id, else by reference) is not in the local
// image store. Only an answer from the daemon that says "no such image" counts; an unreachable daemon is the caller's other error.
func (e *Engine) missingRollbackImages(ctx context.Context, svcs []PlanService) []string {
	var missing []string
	for _, p := range svcs {
		ref := p.Previous.ID
		if ref == "" {
			ref = p.Previous.Ref
		}
		if ref == "" {
			continue
		}
		if _, _, err := e.Docker.InspectImage(ctx, ref); err != nil {
			missing = append(missing, p.Name)
		}
	}
	return missing
}
