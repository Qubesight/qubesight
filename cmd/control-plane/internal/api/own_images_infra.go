// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/infraupg"
	"github.com/qubesight/control-plane/internal/ownimages"
)

// "Update infrastructure" on a single server: the own-built images from the update channel (own_images_channel.go). The update service reports an image that is neither on the
// host nor staged as "channel" when this control plane told it (OfferedImages of the request) that the channel offers the signed archive; this file is the control plane's part:
// it tells the service what the channel offers (preview and start), annotates the preview with why the channel could not be used, and at START downloads the archives the plan needs
// into <install dir>/infra-images/ through the update service before the step is started.

const ownImageStartLimit = 25 * time.Minute

// offeredOwnImages lists the references of the signed record in force whose signed archive the channel publishes for this release and architecture.
func (a *Assurance) offeredOwnImages(ctx context.Context) []string {
	rec := a.ownImageRecord(ctx)
	if rec == nil {
		return nil
	}
	var out []string
	for _, im := range rec.Images {
		if _, ferr := a.ownImageOffered(ctx, im.Ref); ferr == nil {
			out = append(out, im.Ref)
		}
	}
	return out
}

type previewRow = map[string]any

// previewRows reads the service rows of an infrastructure preview (nil when the body is not one).
func previewRows(data []byte) (map[string]any, []previewRow) {
	var v map[string]any
	if json.Unmarshal(data, &v) != nil {
		return nil, nil
	}
	list, _ := v["services"].([]any)
	var rows []previewRow
	for _, x := range list {
		if r, ok := x.(map[string]any); ok {
			rows = append(rows, r)
		}
	}
	return v, rows
}

func ownRowStr(r previewRow, k string) string { s, _ := r[k].(string); return s }

// annotateOwnImageSkip adds a note to every row whose image will be built or is missing because the channel could not supply it: the screen says why (reachability, channel off, not
// published...) instead of silently showing the fallback.
func (a *Assurance) annotateOwnImageSkip(ctx context.Context, data []byte) []byte {
	v, rows := previewRows(data)
	changed := false
	for _, r := range rows {
		img := ownRowStr(r, "image")
		if img != "build" && img != "missing" {
			continue
		}
		ref := ownRefOfRow(ownRowStr(r, "id"))
		if ref == "" {
			continue
		}
		_, ferr := a.ownImageOffered(ctx, ref)
		if ferr == nil || ferr.Code == "own_image_no_record" {
			continue
		}
		notes, _ := r["notes"].([]any)
		r["notes"] = append(notes, map[string]any{"tr": "Güncelleme kanalı kullanılamadı: " + ferr.TR, "en": "The update channel was not used: " + ferr.EN})
		changed = true
	}
	if !changed {
		return data
	}
	if out, err := json.Marshal(v); err == nil {
		return out
	}
	return data
}

// ownRefOfRow maps a service row to the own-built image it needs (rows only name a service). Only the services whose step supplies its own image through the channel are listed.
func ownRefOfRow(id string) string {
	switch infraupg.ServiceID(id) {
	case infraupg.SvcMinIO:
		return infraupg.MinIOTargetRef
	case infraupg.SvcPostgres:
		return infraupg.MetadataDBTargetRef
	case infraupg.SvcHelpers:
		return infraupg.RestoreDBTargetRef
	case infraupg.SvcClickHouse:
		return infraupg.ClickHouseTargetRef
	}
	return ""
}

// stageChannelImages is the download at START: every row of the plan whose image is "channel" gets its archive downloaded through the update service. refuse: an archive failed a
// check (nothing was loaded; the update must not start). skipped: the references the channel could not supply (the request goes on without them; the service then reports the next
// source); notes: what to record in the audit trail.
func (p *patchAdmin) stageChannelImages(ctx context.Context, req map[string]any) (refuse *ownFetchError, notes []map[string]string) {
	payload, _ := json.Marshal(req)
	status, data, err := p.do(ctx, http.MethodPost, "/v1/infra/preview", strings.NewReader(string(payload)), int64(len(payload)), nil)
	if err != nil || status != http.StatusOK {
		return nil, nil
	}
	_, rows := previewRows(data)
	offered, _ := req["offered_images"].([]string)
	selected := map[string]bool{} // the services of the request (none named: every row), only their archives are downloaded
	if names, ok := req["services"].([]string); ok {
		for _, n := range names {
			selected[n] = true
		}
	}
	for _, r := range rows {
		if ownRowStr(r, "image") != "channel" {
			continue
		}
		if len(selected) > 0 && !selected[ownRowStr(r, "id")] {
			continue
		}
		ref := ownRowStr(r, "image_ref")
		if ref == "" {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, ownImageStartLimit)
		_, ferr := p.a.supplyOwnImageToUpdater(cctx, p, ref)
		cancel()
		if ferr == nil {
			notes = append(notes, map[string]string{"image": ref, "source": "channel"})
			continue
		}
		if ferr.Refuse {
			return ferr, append(notes, map[string]string{"image": ref, "refused": ferr.Code})
		}
		notes = append(notes, map[string]string{"image": ref, "skipped": ferr.Code, "reason_tr": ferr.TR, "reason_en": ferr.EN})
		var keep []string
		for _, o := range offered {
			if ownimages.RefKey(o) != ownimages.RefKey(ref) {
				keep = append(keep, o)
			}
		}
		offered = keep
		req["offered_images"] = offered
	}
	return nil, notes
}

// skippedOwnImage: the first image of the plan that the update channel offered but could not supply at the start (notes of stageChannelImages). The plan the administrator
// confirmed said "channel"; without the archive it is not the plan any more, so the start is stopped here with the preview's own text (infraupg.NoImageText) plus the reason
// the channel gave, instead of a bare "state changed". MinIO has the build on the server as its next source: there the answer is to show the preview again.
func skippedOwnImage(notes []map[string]string) (tr, en string, refuse bool, ok bool) {
	for _, n := range notes {
		if n["skipped"] == "" {
			continue
		}
		ref := n["image"]
		if strings.HasPrefix(ref, "qubesight/minio:") {
			return ref + ": güncelleme kanalı arşivi veremedi (" + n["reason_tr"] + "). Önizlemeyi yenileyin: bir sonraki kaynak (sunucuda derleme) orada görünür",
				ref + ": the update channel could not supply the archive (" + n["reason_en"] + "). Show the preview again: the next source (a build on the server) is listed there", false, true
		}
		t := infraupg.NoImageText("", ref, true)
		return strings.TrimPrefix(t.TR, ": ") + " (güncelleme kanalı: " + n["reason_tr"] + ")", strings.TrimPrefix(t.EN, ": ") + " (update channel: " + n["reason_en"] + ")", true, true
	}
	return "", "", false, false
}
