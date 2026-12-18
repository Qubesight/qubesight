// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package patch

import (
	"sort"
	"strings"
)

// Cleanup of old version images: every patch leaves a ~1 GB image and if none is deleted the disk grows with every version (lab Nov 2026:
// 41 control-plane images, 13.9 GB reclaimable). After a successful run the update service, and after updating a node the cluster update too,
// delete the tags PruneRefs selects, without force: an image used by a container is protected by the engine.

// KeepReleases is how many release images per repository survive a cleanup (the running one, the rollback target and one more).
const KeepReleases = 3

// LocalImage is one tag of a local image.
type LocalImage struct {
	Ref string // repository:tag as the engine lists it (docker.io/ or localhost/ prefixes allowed)
	ID  string
}

// PrunableRepos are the repositories patches replace; other images (vendor infrastructure, keepalived, minio) are never touched.
var PrunableRepos = map[string]bool{"qubesight/control-plane": true, "qubesight/worker": true, "qubesight/ui": true, "qubesight/gateway": true, "qubesight/updater": true}

// PruneRefs returns the tags to remove: per prunable repository, every tag that is a release number older than the keep newest releases,
// unless its image id is protected or is also the image of a kept tag. Tags that are not release numbers ("latest", "analysis-test") are
// never removed.
func PruneRefs(images []LocalImage, keep int, protect map[string]bool) []string {
	type tagged struct {
		ref, id, version string
	}
	byRepo := map[string][]tagged{}
	for _, im := range images {
		repo, tag, ok := splitRef(im.Ref)
		if !ok || !PrunableRepos[repo] {
			continue
		}
		if _, err := ParseVersion(tag); err != nil {
			continue
		}
		byRepo[repo] = append(byRepo[repo], tagged{ref: im.Ref, id: im.ID, version: tag})
	}
	var out []string
	repos := make([]string, 0, len(byRepo))
	for r := range byRepo {
		repos = append(repos, r)
	}
	sort.Strings(repos)
	for _, repo := range repos {
		list := byRepo[repo]
		sort.SliceStable(list, func(i, j int) bool { return CompareVersions(list[i].version, list[j].version) > 0 })
		kept := map[string]bool{}
		versions := 0
		last := ""
		for _, t := range list {
			if t.version != last {
				versions++
				last = t.version
			}
			if versions <= keep {
				kept[t.id] = true
			}
		}
		for _, t := range list {
			if !kept[t.id] && !protect[t.id] {
				out = append(out, t.ref)
			}
		}
	}
	return out
}

// splitRef returns the repository without a registry prefix and the tag.
func splitRef(ref string) (string, string, bool) {
	i := strings.LastIndex(ref, ":")
	if i <= 0 || strings.Contains(ref[i:], "/") {
		return "", "", false
	}
	repo := ref[:i]
	for _, p := range []string{"docker.io/", "localhost/"} {
		repo = strings.TrimPrefix(repo, p)
	}
	return repo, ref[i+1:], true
}
