// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package vectorup

import (
	"errors"
	"strings"
)

// SwitchVar is the environment variable Vector 0.57+ needs to substitute ${VAR} in vector.yaml.
const SwitchVar = "VECTOR_DANGEROUSLY_ALLOW_ENV_VAR_INTERPOLATION"

// Why a compose file is not patched. The administrator's own edits are never overwritten: the upgrade refuses and says what it saw.
var (
	ErrNoVectorService  = errors.New("the compose file has no vector service")
	ErrManyVector       = errors.New("the compose file has more than one vector service")
	ErrNoImageLine      = errors.New("the vector service has no plain image line")
	ErrForeignImage     = errors.New("the vector service uses an image other than timberio/vector")
	ErrVariableImage    = errors.New("the vector image is a variable or a digest, not a tag")
	ErrNoEnvironment    = errors.New("the vector service has no environment list")
	ErrEnvironmentStyle = errors.New("the vector environment is not a list of KEY=value lines")
)

// ComposeState is what the upgrade learned from the compose file of the node.
type ComposeState struct {
	Image     string // the image reference of the vector service
	Version   Version
	VersionOK bool // the tag carries a version number
	HasSwitch bool // the environment already has the interpolation switch
}

// Done: the compose already names the target (or newer) version and carries the switch: nothing to patch.
func (s ComposeState) Done() bool {
	return s.VersionOK && !s.Version.Less(Target()) && s.HasSwitch
}

// serviceRange finds the lines of the vector service: [start, end) where start is the "  vector:" line.
func serviceRange(lines []string) (int, int, error) {
	start := -1
	for i, l := range lines {
		if strings.TrimRight(l, " \r") == "  vector:" {
			if start >= 0 {
				return 0, 0, ErrManyVector
			}
			start = i
		}
	}
	if start < 0 {
		return 0, 0, ErrNoVectorService
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		l := lines[i]
		t := strings.TrimRight(l, " \r")
		if t == "" || strings.HasPrefix(strings.TrimLeft(t, " "), "#") {
			continue
		}
		if indent(t) <= 2 { // the next service or the next top-level key
			end = i
			break
		}
	}
	return start, end, nil
}

func indent(s string) int { return len(s) - len(strings.TrimLeft(s, " ")) }

// InspectCompose reads the vector service of a compose file.
func InspectCompose(content string) (ComposeState, error) {
	lines := strings.Split(content, "\n")
	start, end, err := serviceRange(lines)
	if err != nil {
		return ComposeState{}, err
	}
	img, imgAt := "", -1
	for i := start + 1; i < end; i++ {
		t := strings.TrimRight(lines[i], " \r")
		if indent(t) == 4 && strings.HasPrefix(strings.TrimLeft(t, " "), "image:") {
			img = strings.TrimSpace(strings.TrimPrefix(strings.TrimLeft(t, " "), "image:"))
			if c := strings.Index(img, " #"); c >= 0 {
				img = strings.TrimSpace(img[:c])
			}
			img = strings.Trim(img, `"'`)
			imgAt = i
		}
	}
	if imgAt < 0 || img == "" {
		return ComposeState{}, ErrNoImageLine
	}
	if strings.Contains(img, "${") || strings.Contains(img, "@") {
		return ComposeState{}, ErrVariableImage
	}
	if ImageRepository(img) != Repository {
		return ComposeState{}, ErrForeignImage
	}
	st := ComposeState{Image: img}
	st.Version, st.VersionOK = ImageVersion(img)
	envAt := envLine(lines, start, end)
	if envAt >= 0 {
		items, _, style := envItemsStyled(lines, envAt, end)
		if !style {
			return ComposeState{}, ErrEnvironmentStyle
		}
		for _, it := range items {
			if strings.HasPrefix(strings.TrimSpace(it), SwitchVar) {
				st.HasSwitch = true
			}
		}
	}
	return st, nil
}

func envLine(lines []string, start, end int) int {
	for i := start + 1; i < end; i++ {
		if strings.TrimRight(lines[i], " \r") == "    environment:" {
			return i
		}
	}
	return -1
}

// envItems returns the "- KEY=value" items of the environment list; ok is false when the block is written in another style (a map).
func envItems(lines []string, envAt, end int) ([]string, bool) {
	items, _, ok := envItemsStyled(lines, envAt, end)
	return items, ok
}

// envItemsStyled reads the environment of the vector service in either style Compose accepts: a list ("- KEY=value", the single-server install file) or a
// mapping ("KEY: value", the cluster wizard's rendering). Items are returned as "KEY=value" in both cases; mapStyle says which one the file uses (a patch
// must write the line it adds in the same style). An environment that is empty or mixes the two styles is not understood.
func envItemsStyled(lines []string, envAt, end int) (items []string, mapStyle bool, ok bool) {
	style := ""
	for i := envAt + 1; i < end; i++ {
		t := strings.TrimRight(lines[i], " \r")
		if t == "" || strings.HasPrefix(strings.TrimLeft(t, " "), "#") {
			continue
		}
		if indent(t) <= 4 {
			break
		}
		s := strings.TrimLeft(t, " ")
		switch {
		case strings.HasPrefix(s, "- "):
			if style == "map" {
				return nil, false, false
			}
			style = "list"
			items = append(items, strings.TrimPrefix(s, "- "))
		case indent(t) == 6 && strings.Contains(s, ":"):
			if style == "list" {
				return nil, false, false
			}
			style = "map"
			k, v, _ := strings.Cut(s, ":")
			items = append(items, strings.TrimSpace(k)+"="+strings.TrimSpace(v))
		default:
			return nil, false, false
		}
	}
	return items, style == "map", true
}

// PatchCompose returns the compose content with the vector image replaced by image and the interpolation switch added to the environment (as a list item
// or as a mapping entry, in the style the file uses), and nothing else changed (every other byte, comment and line ending stays). It refuses a compose it
// does not understand (InspectCompose errors); a state with nothing to do returns the content unchanged with changed=false.
func PatchCompose(content, image string) (out string, changed bool, err error) {
	st, err := InspectCompose(content)
	if err != nil {
		return "", false, err
	}
	lines := strings.Split(content, "\n")
	start, end, _ := serviceRange(lines)
	if envLine(lines, start, end) < 0 {
		return "", false, ErrNoEnvironment
	}
	if st.Image != image {
		for i := start + 1; i < end; i++ {
			t := strings.TrimRight(lines[i], " \r")
			if indent(t) == 4 && strings.HasPrefix(strings.TrimLeft(t, " "), "image:") {
				cr := ""
				if strings.HasSuffix(lines[i], "\r") {
					cr = "\r"
				}
				lines[i] = "    image: " + image + cr
				changed = true
			}
		}
	}
	if !st.HasSwitch {
		envAt := envLine(lines, start, end)
		cr := ""
		if strings.HasSuffix(lines[envAt], "\r") {
			cr = "\r"
		}
		_, mapStyle, _ := envItemsStyled(lines, envAt, end)
		sw := "      - " + SwitchVar + "=true" + cr
		if mapStyle {
			sw = "      " + SwitchVar + ": \"true\"" + cr
		}
		ins := []string{
			"      # Vector 0.57 and later substitute ${VAR} in the configuration only when this is set (it is ignored by older versions)." + cr,
			sw,
		}
		lines = append(lines[:envAt+1], append(ins, lines[envAt+1:]...)...)
		changed = true
	}
	if !changed {
		return content, false, nil
	}
	return strings.Join(lines, "\n"), true, nil
}
