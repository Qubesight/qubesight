// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// The account directory connection for the service account distinction ("non-service accounts").
//
// The connection is made with WireAIFeatures in ai119_wiring.go (the names with Kind=service in the account directory).
//
// Until connected, Q&A does not make this concept a filter: the response carries the note "Not applied: the account directory is not connected" (assistant_concepts.go).
// Scope (server / database type) is ignored: if a name is marked as service it counts as a service account everywhere.
