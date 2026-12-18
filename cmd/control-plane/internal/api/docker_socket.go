// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"net"
	"net/http"
	"os"
	"strings"
)

const (
	localDockerSocket   = "/var/run/docker.sock"
	defaultRemoteDocker = "tcp:remote-docker:2375"
)

// localContainers are the containers the control-plane reaches with its own docker socket (localDockerSocket) and that run on the same engine as it.
// In the product stack (docker-compose.yml) ui and control-plane are like this. In the development layout the control-plane runs on podman at 192.0.2.10
// and the podman socket is connected to its container (deploy/docker-compose.control-plane.remote.yml): all the qubesight_* containers
// are reached through the same socket. Since the UI there is not a container but the developer machine's `npm run dev`, no container is found for "qubesight_ui".
// In the old hybrid layout (the control-plane local) the other services were reached with REMOTE_DOCKER_SOCKET (tcp:host:port) opened through an SSH tunnel;
// that path is still supported.
var localContainers = map[string]bool{
	"qubesight_ui":            true,
	"qubesight_control_plane": true,
}

// dockerSocketFor returns the unix socket path for a container or the remote docker API address
// in the form "tcp:host:port".
func dockerSocketFor(containerName string) string {
	if localContainers[containerName] {
		return localDockerSocket
	}
	if v := os.Getenv("REMOTE_DOCKER_SOCKET"); v != "" {
		return v
	}
	return defaultRemoteDocker
}

// dockerClient returns an HTTP client that dials the given unix socket or tcp target.
func dockerClient(target string) *http.Client {
	network, addr := "unix", target
	if strings.HasPrefix(target, "tcp:") {
		network, addr = "tcp", strings.TrimPrefix(target, "tcp:")
	}
	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network_, addr_ string) (net.Conn, error) {
				return net.Dial(network, addr)
			},
		},
	}
}
