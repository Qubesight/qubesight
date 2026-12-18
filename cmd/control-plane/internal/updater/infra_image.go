// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"errors"
	"fmt"

	"github.com/qubesight/control-plane/internal/imageid"
	"github.com/qubesight/control-plane/internal/infraupg"
)

// imgSupply is how the target image of a service reaches this server: already present with the locked image ID, an archive of <install dir>/infra-images/ whose
// image ID is the locked one, or a pull by the locked digest (never by a floating tag). Whatever the way, the image is verified by its ID afterwards and tagged
// with the name the compose file uses.
type imgSupply struct {
	Ref      string
	Locked   infraupg.LockedImage
	Identity imageid.Locked // what the lock records for this architecture: the rule every delivered image is verified by
	LockedID string
	Source   string // present | tar | pull | missing
	// PullUnchecked: Source is "pull" but the engine could not be asked whether the registry answers (Podman has no /distribution endpoint): the pull is attempted when the
	// step runs. A pull that fails then stops the step before any container is touched (imgDeliver), and says that it could not be checked beforehand.
	PullUnchecked bool
	Tar           string
	TarLayers     string // layer list of Tar (see lockedImageHeld)
}

func (e *Engine) imgProbe(ctx context.Context, ref string) (imgSupply, error) {
	s := imgSupply{Ref: ref, Source: "missing"}
	lk, ok := infraupg.LockedImageFor(ref)
	if !ok {
		return s, errors.New("the target image is not in the release lock")
	}
	s.Locked = lk
	id, err := lk.ID(e.hostArch(ctx))
	if err != nil || id == "" {
		return s, fmt.Errorf("no locked image for this architecture: %v", err)
	}
	s.LockedID = id
	if s.Identity, err = lk.Identity(e.hostArch(ctx)); err != nil {
		return s, fmt.Errorf("no locked image for this architecture: %v", err)
	}
	tar, layers := e.infraArchive(id)
	switch {
	case e.lockedImageHeld(ctx, ref, s.Identity, layers):
		s.Source, s.TarLayers = "present", layers
	case tar != "":
		s.Source, s.Tar, s.TarLayers = "tar", tar, layers
	default:
		switch registryProbe(ctx, s.Locked.PullRef()) {
		case registryYes:
			s.Source = "pull"
		case registryUnknown:
			s.Source, s.PullUnchecked = "pull", true
		}
	}
	return s, nil
}

// imgDeliver brings the image to this server and names it. It changes no container.
func (e *Engine) imgDeliver(ctx context.Context, s imgSupply) error {
	switch s.Source {
	case "present":
	case "tar":
		if _, err := e.Docker.LoadImage(ctx, s.Tar); err != nil {
			return fmt.Errorf("the image archive could not be loaded: %w", err)
		}
	case "pull":
		if err := e.Docker.PullImage(ctx, s.Locked.PullRef()); err != nil {
			if s.PullUnchecked {
				return fmt.Errorf("the image could not be pulled by its locked digest (this container engine cannot say beforehand whether the registry is reachable; if the server has no internet access, load the image from the offline package with ./install.sh --stage-infra-images): %w", err)
			}
			return fmt.Errorf("the image could not be pulled by its locked digest: %w", err)
		}
	default:
		return errors.New("the new image is not available")
	}
	return e.nameLockedImage(ctx, s)
}

// nameLockedImage verifies the delivered image and gives it the name the compose file uses (s.Ref).
//
// A pulled image is verified under the digest reference it was pulled by (Docker on the containerd image store knows it by that name and by the index digest, never by the
// configuration digest): it must pass the lock rule (imageid.Locked.Check: the configuration digest, or the locked digest together with the locked layer list) and only then
// gets the compose name. An archive that was loaded, or an image that was already there, is looked up by its locked ID first (classic store, Podman), else it is recognised under
// its own name: by the lock rule, or by the layer list of the archive that was verified against the lock (lockedImageHeld). Nothing else is ever accepted.
func (e *Engine) nameLockedImage(ctx context.Context, s imgSupply) error {
	if s.Source == "pull" {
		pr := s.Locked.PullRef()
		held, err := e.Docker.InspectHeld(ctx, pr)
		if err != nil {
			return fmt.Errorf("the pulled image could not be read back: %w", err)
		}
		if _, err := s.Identity.Check(held); err != nil {
			return errors.New("the pulled image does not match the release lock (image ID, digest or layers differ); nothing was changed")
		}
		if err := e.Docker.TagImage(ctx, pr, s.Ref); err != nil {
			return fmt.Errorf("the image could not be named %s: %w", s.Ref, err)
		}
		return nil
	}
	if id, _, err := e.Docker.InspectImage(ctx, s.LockedID); err == nil && infraupg.SameImageID(id, s.LockedID) {
		if err := e.Docker.TagImage(ctx, s.LockedID, s.Ref); err != nil {
			return fmt.Errorf("the image could not be named %s: %w", s.Ref, err)
		}
		return nil
	}
	if e.lockedImageHeld(ctx, s.Ref, s.Identity, s.TarLayers) {
		return nil
	}
	return errors.New("the new image does not match the release lock (image ID differs); nothing was changed")
}
