// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

import (
	"context"
	"net/http"
)

// Community build: scheduled report delivery and report alerts are Enterprise features and are not compiled in. The services exist only as
// empty values so that Assurance keeps one shape in both builds; they have no job (Start does nothing) and their routes are the generated
// stubs in ee_routes_ce.go (501 capability_disabled).

// ReportDeliveryService: Enterprise scheduled delivery (report_delivery_ee.go). Empty in the Community build.
type ReportDeliveryService struct{}

func NewReportDeliveryService(a *Assurance) *ReportDeliveryService { return &ReportDeliveryService{} }

// Start: no scheduler in the Community build.
func (s *ReportDeliveryService) Start(ctx context.Context) {}

// ReportAlertService: Enterprise report alerts (report_alert_ee.go). Empty in the Community build.
type ReportAlertService struct{}

func NewReportAlertService(a *Assurance) *ReportAlertService { return &ReportAlertService{} }

// Start: no evaluation loop in the Community build.
func (s *ReportAlertService) Start(ctx context.Context) {}

// ceDeliveryFileNotFound: the download link of a delivered report file. A Community build never delivered a file, so every link is unknown; this
// is the answer the Enterprise handler gives for an unknown or expired link.
func ceDeliveryFileNotFound(w http.ResponseWriter, r *http.Request) {
	writeErrorLoc(w, http.StatusNotFound, L("dosya bulunamadı ya da bağlantının süresi doldu", "file not found or the link has expired"))
}
