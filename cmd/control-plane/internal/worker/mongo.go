// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"regexp"
	"strings"

	"github.com/qubesight/control-plane/internal/cmdclass"
)

// In Guardium's MongoDB events the "SQL" text is in shell/command syntax: db.users.find({...}), mydb.orders.insertOne({...}), admin.$cmd.hello({...}).
// The MySQL-grammar parser cannot resolve these and previously all were counted UNKNOWN (including driver heartbeats). The command name and namespace (database.collection)
// are read from the text; unknown commands stay UNKNOWN as before.

// mongoWriteStageRE finds the write stages in an aggregate pipeline ("$out": ..., {$merge: ...}).
var mongoWriteStageRE = regexp.MustCompile(`['"]?\$(?:out|merge)['"]?\s*:`)

var mongoPathRE = regexp.MustCompile(`^[A-Za-z0-9_$\-]+(?:\.[A-Za-z0-9_$\-]+)+$`)

// mongoCommandCategory: lowercase command name -> category. DQL_SELECT/DML_MODIFY/DDL/AUTH use the same dictionary as the Filebeat audit mapping (filebeat.go); the driver
// handshake and heartbeat are SESSION, server status/maintenance commands are ADMIN (not data access, so they do not inflate DQL_SELECT). It is the same as the read-time
// classification (internal/cmdclass); a command not here is classified from that table (mongoCategory). AUTH (saslStart/authenticate...)
// corresponds to the SESSION class at read time.
var mongoCommandCategory = func() map[string]string {
	m := map[string]string{}
	add := func(cat string, cmds ...string) {
		for _, c := range cmds {
			m[strings.ToLower(c)] = cat
		}
	}
	add("DQL_SELECT", "find", "findOne", "aggregate", "count", "countDocuments", "estimatedDocumentCount", "distinct", "getMore", "mapReduce", "listCollections", "listIndexes", "explain")
	add("DML_MODIFY", "insert", "insertOne", "insertMany", "update", "updateOne", "updateMany", "replaceOne", "delete", "deleteOne", "deleteMany", "remove", "save",
		"findAndModify", "findOneAndUpdate", "findOneAndReplace", "findOneAndDelete", "bulkWrite")
	add("DDL", "create", "createCollection", "createIndex", "createIndexes", "createView", "drop", "dropDatabase", "dropIndex", "dropIndexes", "renameCollection", "collMod",
		"convertToCapped")
	add("DCL", "createUser", "dropUser", "updateUser", "grantRolesToUser", "revokeRolesFromUser", "createRole", "dropRole", "updateRole", "grantPrivilegesToRole",
		"revokePrivilegesFromRole", "grantRolesToRole", "revokeRolesFromRole", "dropAllUsersFromDatabase", "dropAllRolesFromDatabase")
	add("AUTH", "saslStart", "saslContinue", "authenticate", "logout", "getnonce")
	add("TCL", "commitTransaction", "abortTransaction", "startTransaction")
	add("SESSION", "hello", "isMaster", "ping", "connectionStatus", "endSessions", "startSession", "refreshSessions", "whatsmyuri", "killCursors")
	add("ADMIN", "buildInfo", "hostInfo", "serverStatus", "getParameter", "setParameter", "getCmdLineOpts", "killSessions", "getLog", "replSetGetStatus",
		"replSetGetConfig", "listDatabases", "collStats", "dbStats", "currentOp", "killOp", "fsync", "shutdown", "top", "features", "lockInfo", "usersInfo",
		"rolesInfo", "logRotate", "atlasVersion", "compact", "reIndex")
	return m
}()

// mongoCategory: the category of a MongoDB command name (the dictionary, otherwise the common classification table); "" if not recognised.
func mongoCategory(cmd string) string {
	if c, ok := mongoCommandCategory[strings.ToLower(cmd)]; ok {
		return c
	}
	return cmdclass.WorkerCategory(cmdclass.OpClass(cmd))
}

// classifyMongoCommand extracts the category and the affected collection from MongoDB shell/command text. ok=false: the text is not a Mongo command or the command is not recognised
// (the caller continues on the SQL path). It works on texts where the server type is Mongo or the namespace contains "$cmd"; it does not touch SQL texts.
func classifyMongoCommand(sql, serverType string) (category string, tables []string, ok bool) {
	isMongo := strings.Contains(strings.ToUpper(serverType), "MONGO")
	t := strings.TrimSpace(sql)
	if !isMongo && !strings.Contains(t, ".$cmd.") {
		return "", nil, false
	}
	open := strings.IndexByte(t, '(')
	if open <= 0 {
		return "", nil, false
	}
	path := strings.TrimSpace(t[:open])
	if !mongoPathRE.MatchString(path) {
		return "", nil, false
	}
	segs := strings.Split(path, ".")
	cat := mongoCategory(segs[len(segs)-1])
	if cat == "" {
		return "", nil, false
	}
	// An aggregate with a $out / $merge stage WRITES to a collection (it is not a read): if counted as DQL_SELECT, DML rules and dashboards would not see the write.
	if cat == "DQL_SELECT" && strings.EqualFold(segs[len(segs)-1], "aggregate") && mongoWriteStageRE.MatchString(t) {
		cat = "DML_MODIFY"
	}
	tables = make([]string, 0)
	ns := segs[:len(segs)-1]
	if len(ns) >= 2 {
		// "db" is the shell variable (db.users.find); any other first part is the database name (mydb.users.find -> "mydb.users"). "$cmd" is a command namespace, not a collection.
		coll := strings.Join(ns[1:], ".")
		if coll != "$cmd" {
			if ns[0] == "db" {
				tables = append(tables, coll)
			} else {
				tables = append(tables, ns[0]+"."+coll)
			}
		}
	}
	return cat, tables, true
}
