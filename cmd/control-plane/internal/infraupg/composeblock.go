// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package infraupg

import (
	"errors"
	"strings"
)

// ErrNoServiceBlock: the compose file has no such service (or more than one).
var ErrNoServiceBlock = errors.New("the compose file does not have exactly one service block of that name")

// ServiceBlock returns the lines of one service of a compose file: from its "  <name>:" line to the line before the next line that is indented by two spaces
// or less (the next service, or a comment that introduces it); trailing blank lines are not part of the block. The files of the product are plain block YAML
// written by install.sh or the stack copy, with the services two spaces deep.
func ServiceBlock(compose, name string) (start, end int, err error) {
	lines := strings.Split(compose, "\n")
	inServices := false
	start = -1
	for i, l := range lines {
		trim := strings.TrimSpace(l)
		if trim == "" {
			continue
		}
		indent := len(l) - len(strings.TrimLeft(l, " "))
		if indent == 0 {
			if start >= 0 {
				end = i
				break
			}
			inServices = trim == "services:"
			continue
		}
		if !inServices {
			continue
		}
		if start >= 0 {
			if indent <= 2 {
				end = i
				break
			}
			continue
		}
		if indent == 2 && strings.TrimRight(l, " \r") == "  "+name+":" {
			start = i
		}
	}
	if start < 0 {
		return -1, -1, ErrNoServiceBlock
	}
	if end == 0 || end <= start {
		end = len(lines)
	}
	for end > start+1 && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	// a second service of the same name is a file we do not understand
	for _, l := range lines[end:] {
		if strings.TrimRight(l, " \r") == "  "+name+":" {
			return -1, -1, ErrNoServiceBlock
		}
	}
	return start, end, nil
}

// ServiceBlockText returns the text of the block.
func ServiceBlockText(compose, name string) (string, error) {
	s, e, err := ServiceBlock(compose, name)
	if err != nil {
		return "", err
	}
	return strings.Join(strings.Split(compose, "\n")[s:e], "\n"), nil
}

// ReplaceServiceBlock replaces the block of one service by the same service's block of another compose file; every other line of compose stays as it is.
func ReplaceServiceBlock(compose, name, from string) (string, error) {
	block, err := ServiceBlockText(from, name)
	if err != nil {
		return "", err
	}
	s, e, err := ServiceBlock(compose, name)
	if err != nil {
		return "", err
	}
	lines := strings.Split(compose, "\n")
	out := append(append(append([]string(nil), lines[:s]...), strings.Split(block, "\n")...), lines[e:]...)
	return strings.Join(out, "\n"), nil
}

// RaiseRedpandaMemoryLimit moves the container memory limit of the redpanda service from the 1G that releases up to 2.0.140 wrote to 1536M. Redpanda 26.2
// (Seastar) reads the container limit and refuses to start when its own --memory (1G) is not below it ("insufficient physical memory", restart loop), 23.2 did not
// check. A new install already has 1536M; an install that was updated by patch keeps the old compose file, so the Redpanda step has to move the limit with the image.
// Only the literal "memory: 1G" under the service's limits is changed (a limit the operator set to anything else is theirs); the second result is whether a line changed.
func RaiseRedpandaMemoryLimit(compose string) (string, bool) {
	s, e, err := ServiceBlock(compose, "redpanda")
	if err != nil {
		return compose, false
	}
	lines := strings.Split(compose, "\n")
	inLimits, changed := false, false
	for i := s; i < e && i < len(lines); i++ {
		trim := strings.TrimSpace(lines[i])
		if trim == "limits:" {
			inLimits = true
			continue
		}
		if inLimits {
			indent := len(lines[i]) - len(strings.TrimLeft(lines[i], " "))
			if indent <= 8 && trim != "" && !strings.HasPrefix(trim, "#") && !strings.HasPrefix(trim, "cpus:") && !strings.HasPrefix(trim, "memory:") {
				inLimits = false
				continue
			}
			if rest, ok := strings.CutPrefix(trim, "memory:"); ok {
				v := strings.Trim(strings.TrimSpace(strings.SplitN(rest, "#", 2)[0]), `"'`)
				if v == "1G" || v == "1g" || v == "1024M" {
					lines[i] = strings.Replace(lines[i], strings.TrimSpace(strings.SplitN(rest, "#", 2)[0]), "1536M", 1)
					changed = true
				}
				inLimits = false
			}
		}
	}
	return strings.Join(lines, "\n"), changed
}
