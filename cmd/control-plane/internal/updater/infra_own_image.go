// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"errors"
	"fmt"

	"github.com/qubesight/control-plane/internal/imageid"
	"github.com/qubesight/control-plane/internal/infraupg"
	"github.com/qubesight/control-plane/internal/ownimages"
)

// ownSupply is how an image QubeSight builds itself (derived PostgreSQL, restore helper) reaches this server. Its identity exists only in the signed record of the release
// (internal/ownimages, docs/plans/INFRA_UPGRADE_MECHANISM.md section 3.1): there is no row in deploy/images.lock and no registry to pull it from (the qubesight namespace
// of a public registry is not ours to trust). The image is present under its name with the signed identity, or an archive of <install dir>/infra-images/ holds exactly that
// image, or the step is refused. A release without a record for the image refuses too: these images are new in 2.0.141, there is no older behaviour to keep.
type ownSupply struct {
	Ref    string
	Signed ownimages.Image
	Source string // present | tar | missing | norecord
	Tar    string
}

func (e *Engine) ownProbe(ctx context.Context, ref string) ownSupply {
	s := ownSupply{Ref: ref, Source: "norecord"}
	im, ok := e.ownImage(ref)
	if !ok {
		return s
	}
	s.Signed, s.Source = im, "missing"
	if e.heldAsSigned(ctx, ref, im) {
		s.Source = "present"
		return s
	}
	for _, f := range e.infraArchiveFiles() {
		if e.archiveHoldsSigned(f, im) {
			s.Source, s.Tar = "tar", f
			return s
		}
	}
	return s
}

// archiveHoldsSigned: the archive holds exactly one image and it is the signed one (configuration digest equal to the signed ID).
func (e *Engine) archiveHoldsSigned(file string, im ownimages.Image) bool {
	facts, err := imageid.ReadFile(file)
	if err != nil {
		return false
	}
	img, err := facts.Sole()
	if err != nil {
		return false
	}
	return imageid.NormID(img.ConfigID) == imageid.NormID(im.ID)
}

// ownProbeFor is ownProbe plus the update channel: an image that is neither present nor in an archive but whose signed archive the channel offers (OfferedImages, found by the
// control plane in the signed channel manifest) is reported as "channel"; the control plane downloads it into infra-images/ before the step starts (own_image_stage.go), after which
// it is an ordinary archive ("tar"). The row names the image in State.ImageRef.
func (e *Engine) ownProbeFor(ctx context.Context, req InfraRequest, ref string) ownSupply {
	s := e.ownProbe(ctx, ref)
	if s.Source == "missing" && req.offers(ref) {
		s.Source = "channel"
	}
	return s
}

// ownDeliver brings the image to this server and verifies it once more after it was loaded. It changes no container.
func (e *Engine) ownDeliver(ctx context.Context, s ownSupply) error {
	switch s.Source {
	case "present":
		return nil
	case "tar":
		if _, err := e.Docker.LoadImage(ctx, s.Tar); err != nil {
			return fmt.Errorf("the image archive could not be loaded: %w", err)
		}
		if !e.heldAsSigned(ctx, s.Ref, s.Signed) {
			return errors.New("the loaded image is not the signed image of this release; nothing was changed")
		}
		return nil
	case "norecord":
		return errors.New("this release has no signed record for the image")
	case "channel":
		return errors.New("the signed archive from the update channel was not staged on this server (the preview was offered it but the download did not happen); show the preview again")
	}
	return errors.New("the new image is not available")
}

// ownBlock is the refusal of an own image that cannot be supplied, as the BlockView of the given text function (code no_record / no_image).
func ownBlock(s ownSupply, text func(code, detail string) infraupg.Text, detail string) []infraupg.BlockView {
	switch s.Source {
	case "norecord":
		return []infraupg.BlockView{blockOf(text("no_record", detail), "", "no_record", detail)}
	case "missing":
		return []infraupg.BlockView{blockOf(text("no_image", detail), "", "no_image", detail)}
	}
	return nil
}
