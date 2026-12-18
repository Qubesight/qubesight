// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/qubesight/control-plane/internal/dnsfanout"
)

// runDNSCheck: `control-plane -dns-check [-json] [name...]` - checks whether this container's name servers resolve the service names consistently
// (Podman CNI + external DNS on the host -> "split DNS"; internal/dnsfanout). If no name is given, the service names in the environment (CLICKHOUSE_ADDR,
// POSTGRES_HOST...) are checked. install.sh calls it after installation. Exit: 0 ok or compensated (split but QubeSight is not affected),
// 1 at least one name cannot be resolved.
func runDNSCheck(args []string) int {
	asJSON := false
	var names []string
	for _, a := range args {
		if a == "-json" || a == "--json" {
			asJSON = true
			continue
		}
		names = append(names, a)
	}
	if len(names) == 0 {
		names = dnsfanout.NamesFromEnv()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rep := dnsfanout.Check(ctx, names)
	if asJSON {
		_ = json.NewEncoder(os.Stdout).Encode(rep)
	} else {
		fmt.Print(rep.Text())
	}
	if rep.Status == "broken" {
		return 1
	}
	return 0
}
