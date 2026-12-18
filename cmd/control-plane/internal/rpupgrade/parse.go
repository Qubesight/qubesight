// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package rpupgrade

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Parsers of the rpk output the upgrade decides on. Formats verified against the rpk sources of v23.2.29 and v26.2.2 (cli/group/describe.go,
// cli/topic/list.go, cli/cluster/health.go, cli/security/user): the summary is "KEY<spaces>value" lines, tables have a header row of capitalised
// column names. Columns are found by NAME, never by position, so the column added by 26.x (LOG-START-OFFSET) changes nothing.

// GroupPartition is one row of the per-partition table of "rpk group describe".
type GroupPartition struct {
	Topic         string
	Partition     int
	CurrentOffset int64 // -1: the group has no committed offset (rpk prints "-")
	LogEnd        int64
	Lag           int64
}

// Group is the parsed "rpk group describe <group>".
type Group struct {
	Name     string
	State    string
	Members  int
	TotalLag int64
	Rows     []GroupPartition
}

// ansiRe matches the terminal control sequences a compose provider writes around the command output. Podman prints
// ">>>> Executing external compose provider ..." with underline/reset sequences when it hands "compose exec" to Docker Compose (Rocky 9 + Podman 5), and the
// reset "ESC[0m" ends up glued to the first line of the rpk answer (ESC[0mNAME ...), so the header row was not found and the Redpanda step rolled back.
var ansiRe = regexp.MustCompile("\x1b\\[[0-9;?]*[A-Za-z]")

// clean removes the control sequences from an rpk answer before it is parsed.
func clean(out string) string { return ansiRe.ReplaceAllString(out, "") }

var kvRe = regexp.MustCompile(`^([A-Z][A-Z-]*)\s+(.*\S)\s*$`)

// ParseGroupDescribe parses the summary and the partition table. It fails when the summary lacks STATE, MEMBERS or TOTAL-LAG: a decision is never
// taken on a half-read answer.
func ParseGroupDescribe(out string) (Group, error) {
	out = clean(out)
	var g Group
	seen := map[string]bool{}
	var header []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		f := strings.Fields(line)
		if f[0] == "TOPIC" && len(f) >= 4 { // table header
			header = f
			continue
		}
		if header != nil {
			row, err := groupRow(header, f)
			if err != nil {
				return g, err
			}
			g.Rows = append(g.Rows, row)
			continue
		}
		m := kvRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		switch m[1] {
		case "GROUP":
			g.Name = m[2]
		case "STATE":
			g.State, seen["STATE"] = m[2], true
		case "MEMBERS":
			n, err := strconv.Atoi(m[2])
			if err != nil {
				return g, fmt.Errorf("MEMBERS is not a number: %q", m[2])
			}
			g.Members, seen["MEMBERS"] = n, true
		case "TOTAL-LAG":
			n, err := strconv.ParseInt(m[2], 10, 64)
			if err != nil {
				return g, fmt.Errorf("TOTAL-LAG is not a number: %q", m[2])
			}
			g.TotalLag, seen["TOTAL-LAG"] = n, true
		}
	}
	for _, k := range []string{"STATE", "MEMBERS", "TOTAL-LAG"} {
		if !seen[k] {
			return g, fmt.Errorf("rpk group describe: %s line not found", k)
		}
	}
	return g, nil
}

func groupRow(header, f []string) (GroupPartition, error) {
	col := map[string]int{}
	for i, h := range header {
		col[h] = i
	}
	for _, need := range []string{"TOPIC", "PARTITION", "CURRENT-OFFSET", "LOG-END-OFFSET", "LAG"} {
		if _, ok := col[need]; !ok {
			return GroupPartition{}, fmt.Errorf("rpk group describe: column %s not found", need)
		}
	}
	if len(f) < len(header)-3 { // trailing columns (INSTANCE-ID, ERROR) may be empty
		return GroupPartition{}, fmt.Errorf("rpk group describe: short row %q", strings.Join(f, " "))
	}
	num := func(name string, dash int64) (int64, error) {
		i := col[name]
		if i >= len(f) {
			return 0, fmt.Errorf("rpk group describe: row has no %s", name)
		}
		if f[i] == "-" {
			return dash, nil
		}
		return strconv.ParseInt(f[i], 10, 64)
	}
	p, err := num("PARTITION", 0)
	if err != nil {
		return GroupPartition{}, err
	}
	cur, err := num("CURRENT-OFFSET", -1)
	if err != nil {
		return GroupPartition{}, err
	}
	end, err := num("LOG-END-OFFSET", -1)
	if err != nil {
		return GroupPartition{}, err
	}
	lag, err := num("LAG", -1)
	if err != nil {
		return GroupPartition{}, err
	}
	return GroupPartition{Topic: f[col["TOPIC"]], Partition: int(p), CurrentOffset: cur, LogEnd: end, Lag: lag}, nil
}

// TopicInfo is one row of "rpk topic list" (NAME PARTITIONS REPLICAS).
type TopicInfo struct {
	Name       string
	Partitions int
	Replicas   int
}

// ParseTopicList parses "rpk topic list" (also "-i").
func ParseTopicList(out string) ([]TopicInfo, error) {
	out = clean(out)
	var res []TopicInfo
	header := false
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if f[0] == "NAME" {
			header = true
			continue
		}
		if !header {
			continue
		}
		if len(f) < 3 {
			return nil, fmt.Errorf("rpk topic list: short row %q", line)
		}
		p, err1 := strconv.Atoi(f[1])
		r, err2 := strconv.Atoi(f[2])
		if err1 != nil || err2 != nil {
			return nil, fmt.Errorf("rpk topic list: bad row %q", line)
		}
		res = append(res, TopicInfo{Name: f[0], Partitions: p, Replicas: r})
	}
	if !header {
		return nil, fmt.Errorf("rpk topic list: header not found")
	}
	return res, nil
}

// TopicShape renders the QS_KAFKA_TOPIC_SHAPE value of pipeline/redpanda/kafka-auth.sh ("topic=partitions:replicas", space separated) for the named
// topics: the partition counts and replication the new brokers must be created with so the topology the old cluster had (capacity.go raises the
// partitions of raw-db-logs, raiseReplication the replicas) is restored. A named topic that is missing is an error: a replace must never silently
// drop a topic's shape.
func TopicShape(infos []TopicInfo, names []string) (string, error) {
	by := map[string]TopicInfo{}
	for _, t := range infos {
		by[t.Name] = t
	}
	var parts []string
	for _, n := range names {
		t, ok := by[n]
		if !ok {
			return "", fmt.Errorf("topic %q is not on the old cluster", n)
		}
		if t.Partitions < 1 || t.Replicas < 1 {
			return "", fmt.Errorf("topic %q has an impossible shape %d:%d", n, t.Partitions, t.Replicas)
		}
		parts = append(parts, fmt.Sprintf("%s=%d:%d", n, t.Partitions, t.Replicas))
	}
	return strings.Join(parts, " "), nil
}

// ParseUserList returns the user names of "rpk security user list" / "rpk acl user list" (header Username).
func ParseUserList(out string) []string {
	out = clean(out)
	var users []string
	header := false
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if !header {
			if strings.EqualFold(f[0], "USERNAME") || strings.EqualFold(f[0], "USER") {
				header = true
			}
			continue
		}
		users = append(users, f[0])
	}
	sort.Strings(users)
	return users
}

var healthyRe = regexp.MustCompile(`(?mi)^\s*Healthy:\s+(\S+)`)

// ParseClusterHealthy reads the "Healthy:" line of "rpk cluster health".
func ParseClusterHealthy(out string) (healthy, found bool) {
	out = clean(out)
	m := healthyRe.FindStringSubmatch(out)
	if m == nil {
		return false, false
	}
	return strings.EqualFold(m[1], "true"), true
}

var allNodesRe = regexp.MustCompile(`(?mi)^\s*All nodes:\s+\[([^\]]*)\]`)
var nodesDownRe = regexp.MustCompile(`(?mi)^\s*Nodes down:\s+\[([^\]]*)\]`)

// ParseClusterNodes reads the "All nodes:" and "Nodes down:" lines of "rpk cluster health": the broker ids that are members and the ones reported down.
// found is false when the output has no "All nodes:" line.
func ParseClusterNodes(out string) (all, down []int, found bool) {
	out = clean(out)
	m := allNodesRe.FindStringSubmatch(out)
	if m == nil {
		return nil, nil, false
	}
	ints := func(s string) []int {
		var r []int
		for _, f := range strings.Fields(s) {
			if n, err := strconv.Atoi(f); err == nil {
				r = append(r, n)
			}
		}
		sort.Ints(r)
		return r
	}
	all = ints(m[1])
	if d := nodesDownRe.FindStringSubmatch(out); d != nil {
		down = ints(d[1])
	}
	return all, down, true
}

var controllerRe = regexp.MustCompile(`(?mi)^\s*Controller\s*ID:\s+(\d+)`)

// ParseControllerID reads the "Controller ID:" line of "rpk cluster health": the broker id that leads the controller group. Calls that only the controller
// may answer (the Admin API's user management) are redirected to it by rpk from every other broker, to the address that broker advertises for its Admin API.
func ParseControllerID(out string) (id int, found bool) {
	out = clean(out)
	m := controllerRe.FindStringSubmatch(out)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, false
	}
	return n, true
}

var underReplicatedRe = regexp.MustCompile(`(?mi)^\s*Under-replicated partitions(?:\s*\((\d+)\))?:\s*\[([^\]]*)\]`)

// ParseUnderReplicated reads the "Under-replicated partitions:" line of "rpk cluster health" (v23.2 and later print it as "Under-replicated partitions: []" or with
// the partitions listed; a "(N)" count after the name is accepted too): the number of partitions with a replica that is not in sync. found is false when the output has
// no such line, which says nothing about the partitions: a caller must not read it as "in sync".
func ParseUnderReplicated(out string) (n int, found bool) {
	out = clean(out)
	m := underReplicatedRe.FindStringSubmatch(out)
	if m == nil {
		return 0, false
	}
	items := strings.FieldsFunc(m[2], func(r rune) bool { return r == ',' || r == ' ' || r == '\t' })
	n = len(items)
	if m[1] != "" {
		if c, err := strconv.Atoi(m[1]); err == nil && c > n {
			n = c
		}
	}
	return n, true
}

// Maintenance is the row of one broker in "rpk cluster maintenance status" (columns NODE-ID DRAINING|ENABLED FINISHED ERRORS PARTITIONS ELIGIBLE TRANSFERRING FAILED).
type Maintenance struct {
	Draining bool // maintenance mode is on for the broker
	Finished bool // the broker has handed every partition leadership away
	Errors   bool // a leadership transfer failed
}

// ParseMaintenanceStatus reads the row of broker id out of "rpk cluster maintenance status". Columns are found by NAME. found is false when the table or the row is
// missing: a caller must not read that as "finished".
func ParseMaintenanceStatus(out string, id int) (m Maintenance, found bool) {
	out = clean(out)
	var header []string
	col := map[string]int{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if strings.EqualFold(f[0], "NODE-ID") {
			header = f
			for i, h := range f {
				col[strings.ToUpper(h)] = i
			}
			continue
		}
		if header == nil || f[0] != strconv.Itoa(id) {
			continue
		}
		get := func(name string) (bool, bool) {
			i, ok := col[name]
			if !ok || i >= len(f) {
				return false, false
			}
			return strings.EqualFold(f[i], "true"), true
		}
		// The first state column is DRAINING on newer rpk and ENABLED on v23.2 (measured on v23.2.28: NODE-ID ENABLED FINISHED ERRORS PARTITIONS ELIGIBLE TRANSFERRING FAILED).
		d, ok1 := get("DRAINING")
		if !ok1 {
			d, ok1 = get("ENABLED")
		}
		fin, ok2 := get("FINISHED")
		if !ok1 || !ok2 {
			return Maintenance{}, false
		}
		e, _ := get("ERRORS")
		return Maintenance{Draining: d, Finished: fin, Errors: e}, true
	}
	return Maintenance{}, false
}
