// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"context"
	"fmt"
	"strings"

	"github.com/qubesight/control-plane/internal/imageid"
)

// ImageEntry.Digest is the identity of the image the archive carries: its image ID, the digest of the image configuration ("sha256:<hex>", what
// `docker image inspect --format {{.Id}}` prints on the classic Docker image store and on Podman, and what the archive names its configuration file after).
// The archive's SHA-256 only proves that the file is the one that was signed; the digest is what proves that the image the runtime then holds under the
// name Repository:Tag is that image and not an older one that was already there under the same name.

// verifyLoadedImageIdentity is run after `docker load` of image's archive. Return values: warning is a visible message for an entry that carries no digest (a bundle
// made before the digest was checked: the load is accepted as before); err is a mismatch.
//
// With a digest the loaded ID must equal it. Docker on the containerd image store reports the manifest digest as the ID instead of the configuration digest; there the
// archive is read (it is signed and its SHA-256 has been verified) to learn its configuration digest and layer list, the archive must carry the digest the manifest
// declares, and the layer list of the loaded image must equal the archive's.
func (e *PrivilegedExecutor) verifyLoadedImageIdentity(ctx context.Context, options *LocalDeployOptions, stackDir string, image ImageEntry, archive, loadedID string) (warning string, err error) {
	ref := image.Repository + ":" + image.Tag
	want := imageid.NormID(image.Digest)
	if want == "" {
		return fmt.Sprintf("Offline image %s was loaded without a digest check: the bundle manifest carries no image digest (a bundle made by an older release); only the archive checksum was verified.", ref), nil
	}
	if imageid.NormID(loadedID) == want {
		return "", nil
	}
	facts, ferr := imageid.ReadFile(archive)
	var arch imageid.Image
	if ferr == nil {
		arch, ferr = facts.Image(ref)
	}
	if ferr != nil {
		return "", fmt.Errorf("offline image %s: the loaded image (%.19s) does not have the digest the bundle manifest declares (%.19s) and the archive could not be used to tell why: %v", ref, imageid.NormID(loadedID), want, ferr)
	}
	if arch.ConfigID != want {
		return "", fmt.Errorf("offline image %s: the archive %s carries image %.19s, not the digest %.19s the bundle manifest declares", ref, image.Filename, arch.ConfigID, want)
	}
	stdout, _, code, runErr := options.docker(ctx, stackDir, "image", "inspect", "--format", "{{range .RootFS.Layers}}{{.}},{{end}}", ref)
	layers := ""
	if runErr == nil && code == 0 {
		layers = string(stdout)
	}
	if merr := imageid.Matches(arch, loadedID, layers); merr != nil {
		return "", fmt.Errorf("offline image %s: %w (the name %s must not be trusted: it points to an image other than the one in the bundle)", ref, merr, ref)
	}
	return "", nil
}

// imageIDMatchesDigest is the cheap form used when a completed step is resumed: true only when the image under the name has exactly the declared digest.
func imageIDMatchesDigest(loadedID, digest string) bool {
	d := imageid.NormID(digest)
	return d != "" && imageid.NormID(loadedID) == d
}

func (e *PrivilegedExecutor) warnStep(step, msg string) {
	if strings.TrimSpace(msg) == "" {
		return
	}
	e.mu.Lock()
	e.appendEventLocked(step, "warning", msg, e.percent)
	e.mu.Unlock()
}
