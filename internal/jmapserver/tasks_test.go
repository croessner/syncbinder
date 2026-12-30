// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

//go:build pgtest

package jmapserver_test

import (
	"testing"
	"time"
)

const taskCap = `,"urn:ietf:params:jmap:tasks"`

func newTasks(t *testing.T) *fixture {
	t.Helper()

	f := newFixture(t)
	f.more = taskCap
	f.call("TaskList/get", `{}`).want("list/1 = -", `list/0/name = "Tasks"`, "list/0/isDefault = true", "list/0/isVisible = true",
		`list/0/myRights = {"mayReadItems":true,"mayWrite":true,"mayUpdatePrivate":true,"mayShare":true,"mayDelete":true}`).keep("l = list/0/id")

	return f
}

func TestTaskLists(t *testing.T) {
	f := newTasks(t)

	const soon = `"defaultAlertsWithTime":{"s":{"@type":"Alert","trigger":{"@type":"OffsetTrigger","offset":"-PT15M"}}}`

	f.call("TaskList/set", `{"create":{"n":{"name":"Shopping","color":"#aabbcc",`+soon+`},"x":{"name":"X","includeInAvailability":"all"}},"onSuccessSetIsDefault":"$l"}`).
		want("created/n/isDefault = false", `notCreated/x/properties = ["includeInAvailability"]`).keep("n = created/n/id", "s = newState")
	f.call("TaskList/set", `{"update":{"$n":{"isVisible":false}},"onSuccessSetIsDefault":"$n"}`).want("updated/$n/isDefault = true", "updated/$l/isDefault = false")
	f.call("TaskList/changes", `{"sinceState":"$s"}`).want("updated/1 = ?", "updated/2 = -")
	f.call("Task/set", `{"create":{"a":{"taskListIds":{"$n":true},"title":"Milk"}}}`).want("notCreated = {}")
	f.call("TaskList/set", `{"destroy":["$n"]}`).want(`notDestroyed/$n/type = "taskListHasTask"`)
	f.call("TaskList/set", `{"destroy":["$n"],"onDestroyRemoveTasks":true}`).want(`destroyed = ["$n"]`)
	f.call("Task/get", `{}`).want("list = []")
	f.call("TaskList/export", `{"id":"$l"}`).want(`type = "unknownMethod"`)

	f.u.Tenant.Tasks = false
	if w := f.do("POST", "/jmap/api", `{"using":["urn:ietf:params:jmap:tasks"],"methodCalls":[]}`); w.Code != 400 {
		t.Error(w.Code)
	}
}

func TestTasks(t *testing.T) {
	f := newTasks(t)

	// The example of the draft, section 7.2.
	f.call("Task/set", `{"create":{"k":{"taskListIds":{"$l":true},"title":"Renew passport","due":"2026-09-01T09:00:00","timeZone":"Australia/Melbourne",
		"estimatedDuration":"PT2H","priority":3,"updated":"2020-01-01T00:00:00Z"}}}`).
		want("created/k/uid = ?", `created/k/@type = "Task"`, `created/k/version = "2.0"`, `created/k/updated = "2026-01-02T03:04:05Z"`, "created/k/useDefaultAlerts = false", "created/k/isOrigin = -").
		keep("k = created/k/id", "s = newState")

	f.now = f.now.Add(time.Hour)

	f.call("Task/set", `{"update":{"$k":{"progress":"completed","percentComplete":100}}}`).want(`updated/$k/updated = "2026-01-02T04:04:05Z"`)
	f.call("Task/changes", `{"sinceState":"$s"}`).want(`updated = ["$k"]`)
	f.call("Task/get", `{"ids":["$k"],"properties":["progress","baseTaskId","taskListIds"]}`).want(`list = [{"id":"$k","progress":"completed","baseTaskId":null,"taskListIds":{"$l":true}}]`)
	f.call("CalendarEvent/get", `{"ids":["$k"]}`).want(`notFound = ["$k"]`)

	// One of a series is done, another one goes.
	f.call("Task/set", `{"create":{"w":{"taskListIds":{"$l":true},"title":"Water the plants","start":"2026-01-05T09:00:00","due":"2026-01-05T10:00:00","timeZone":"Europe/Berlin",
		"recurrenceRule":{"@type":"RecurrenceRule","frequency":"weekly"}}}}`).keep("w = created/w/id")
	f.call("Task/set", `{"update":{"$w_20260112T090000":{"progress":"completed"}},"destroy":["$w_20260119T090000"]}`).want("notUpdated = {}", `destroyed = ["$w_20260119T090000"]`)
	f.call("Task/get", `{"ids":["$w","$w_20260112T090000","$w_20260119T090000"]}`).
		want(`list/0/recurrenceOverrides = {"2026-01-12T09:00:00":{"progress":"completed"},"2026-01-19T09:00:00":{"excluded":true}}`, "list/0/progress = -",
			`list/1/baseTaskId = "$w"`, `list/1/due = "2026-01-12T10:00:00"`, `list/1/progress = "completed"`, `list/1/recurrenceRule = null`, `notFound = ["$w_20260119T090000"]`)
	f.call("Task/get", `{"reduceParticipants":true}`).want(`type = "invalidArguments"`)

	const early = `"alerts":{"a":{"@type":"Alert","trigger":{"@type":"OffsetTrigger","offset":"-PT5M"}}}`

	f.call("Task/set", `{"create":{
		"a":{"taskListIds":{"$l":true},"timeZone":"Europe/Berlin"},"b":{"taskListIds":{"$l":true},"showWithoutTime":true},
		"c":{"taskListIds":{"$l":true},"due":"2026-01-05T09:00:00","recurrenceRule":{"@type":"RecurrenceRule","frequency":"daily"}},
		"d":{"taskListIds":{"$l":true},"due":"2026-01-05T09:00:00",`+early+`},"e":{"taskListIds":{"$l":true},"sortOrder":-1},
		"f":{"taskListIds":{"$l":true},"method":"request"},"g":{"taskListIds":{}},"h":{"calendarIds":{"$l":true}},"i":{"taskListIds":{"$l":true},"@type":"Event","start":"2026-01-05T09:00:00"},
		"j":{"taskListIds":{"$l":true},"utcStart":"2026-01-05T09:00:00Z"},"ok":{"taskListIds":{"$l":true},"sortOrder":5,"start":"2026-01-05T09:00:00",`+early+`}},
		"update":{"$w_20260126T090000":{"taskListIds":{"x":true}}}}`).
		want(`notCreated/a/properties = ["timeZone"]`, `notCreated/b/properties = ["showWithoutTime"]`, `notCreated/c/properties = ["recurrenceRule"]`, `notCreated/d/properties = ["alerts"]`,
			`notCreated/e/properties = ["sortOrder"]`, `notCreated/f/properties = ["method"]`, `notCreated/g/properties = ["taskListIds"]`, `notCreated/h/properties = ["taskListIds"]`,
			`notCreated/i/properties = ["@type"]`, `notCreated/j/type = "invalidProperties"`, "notCreated/ok = -", `notUpdated/$w_20260126T090000/properties = ["taskListIds"]`)
}

func TestQueryTasks(t *testing.T) {
	f := newTasks(t)
	f.call("Task/set", `{"create":{
		"n":{"taskListIds":{"$l":true},"title":"Someday","priority":1},
		"d":{"taskListIds":{"$l":true},"title":"Tax","due":"2026-01-10T12:00:00","timeZone":"America/New_York","progress":"in-process","sortOrder":2},
		"b":{"taskListIds":{"$l":true},"title":"Trip","start":"2026-01-08T09:00:00","due":"2026-01-12T09:00:00","priority":9,"percentComplete":50},
		"w":{"taskListIds":{"$l":true},"title":"Plants","start":"2026-01-05T09:00:00","recurrenceRule":{"@type":"RecurrenceRule","frequency":"weekly"},"progress":"completed"}}}`).
		keep("n = created/n/id", "d = created/d/id", "b = created/b/id", "w = created/w/id")

	sorted := func(by string) string { return `{"sort":[{"property":"` + by + `"},{"property":"id"}]}` }

	f.call("Task/query", sorted("due")).want(`ids = ["$d","$b","$n","$w"]`).keep("q = queryState")
	f.call("Task/query", `{"sort":[{"property":"due","isAscending":false},{"property":"id"}]}`).want(`ids = ["$b","$d","$n","$w"]`)
	f.call("Task/query", sorted("start")).want(`ids = ["$w","$b","$d","$n"]`)
	f.call("Task/query", sorted("priority")).want(`ids = ["$n","$b","$d","$w"]`)
	f.call("Task/query", sorted("percentComplete")).want(`ids/0 = "$b"`)
	f.call("Task/query", sorted("progress")).want(`ids = ["$b","$n","$d","$w"]`)
	f.call("Task/query", sorted("sortOrder")).want(`ids/3 = "$d"`)
	f.call("Task/query", sorted("title")).want(`type = "unsupportedSort"`)

	f.call("Task/query", `{"filter":{"inTaskList":"$l","progress":["completed","in-process"]},"sort":[{"property":"start"}]}`).want(`ids = ["$w","$d"]`)
	f.call("Task/query", `{"filter":{"progress":"completed"}}`).want(`type = "invalidArguments"`)
	f.call("Task/query", `{"filter":{"inCalendar":"$l"}}`).want(`type = "unsupportedFilter"`)
	f.call("Task/query", `{"filter":{"location":"x"}}`).want(`type = "unsupportedFilter"`)
	f.call("Task/query", `{"filter":{"text":"trip"}}`).want(`ids = ["$b"]`)

	// The span until it is due counts, both ends as the draft says.
	f.call("Task/query", `{"filter":{"after":"2026-01-10T17:00:00","before":"2026-01-11T00:00:00"},"sort":[{"property":"start"}]}`).want(`ids = ["$b","$d"]`)
	f.call("Task/query", `{"filter":{"after":"2026-01-10T17:00:01","before":"2026-01-11T00:00:00"}}`).want(`ids = ["$b"]`)
	f.call("Task/query", `{"expandRecurrences":true,"filter":{"after":"2026-01-12T09:00:00","before":"2026-01-20T00:00:00"},"sort":[{"property":"start"}]}`).
		want(`ids = ["$b","$w_20260112T090000","$w_20260119T090000"]`)

	f.call("Task/set", `{"destroy":["$d"]}`)
	f.call("Task/queryChanges", `{"sinceQueryState":"$q",`+sorted("due")[1:]).want(`removed = ["$d"]`, "added = []")
}

func TestSharedTasks(t *testing.T) {
	f := newTasks(t)
	eva := f.as("eva")

	const at = `{"accountId":"max-1",`

	f.call("TaskList/set", `{"update":{"$l":{"shareWith":{"eva":{"mayReadItems":true}}}}}`).want("notUpdated = {}")
	f.call("Task/set", `{"create":{"a":{"taskListIds":{"$l":true},"title":"Milk"},"p":{"taskListIds":{"$l":true},"title":"Gift","privacy":"private"},"s":{"taskListIds":{"$l":true},"privacy":"secret"}}}`).
		keep("a = created/a/id", "p = created/p/id")

	eva.call("TaskList/get", at+`"ids":null}`).want("list/0/myRights/mayWrite = false", "list/0/myRights/mayWriteOwn = -")
	eva.call("Task/get", at+`"ids":["$a","$p"]}`).want(`list/0/title = "Milk"`, "list/1/title = -")
	eva.call("Task/get", at+`"ids":null}`).want("list/2 = -")
	eva.call("Task/set", at+`"update":{"$a":{"progress":"completed"}}}`).want(`notUpdated/$a/type = "forbidden"`)
	eva.call("Calendar/get", at+`"ids":null}`).want(`type = "accountNotSupportedByMethod"`)

	f.call("TaskList/set", `{"update":{"$l":{"shareWith/eva/mayWrite":true}}}`).want("notUpdated = {}")
	eva.call("TaskList/set", at+`"update":{"$l":{"isSubscribed":true}}}`).want("notUpdated = {}")
	eva.call("Task/set", at+`"update":{"$a":{"progress":"completed"}}}`).want("notUpdated = {}")
	eva.call("Task/set", at+`"create":{"x":{"taskListIds":{"$l":true},"privacy":"private"}}}`).want(`notCreated/x/properties = ["privacy"]`)
	eva.call("Task/copy", `{"accountId":"eva","fromAccountId":"max-1","create":{"c":{"id":"$p"}}}`).want(`notCreated/c/type = "forbidden"`)

	// The owner hears of it, and of nothing that they did themselves.
	f.call("TaskNotification/get", `{}`).want("list/1 = -", `list/0/type = "updated"`, `list/0/taskId = "$a"`, `list/0/task/title = "Milk"`, `list/0/taskPatch/progress = "completed"`,
		`list/0/changedBy/name = "EVA"`, "list/0/event = -", "list/0/comment = -", "list/0/isDraft = -").keep("u = list/0/id")
	f.call("TaskNotification/query", `{"filter":{"taskIds":["$a"]}}`).want(`ids = ["$u"]`)
	f.call("CalendarEventNotification/get", `{}`).want("list = []")
	f.call("TaskNotification/set", `{"destroy":["$u"]}`).want(`destroyed = ["$u"]`)
}

// An account that is older than a kind of object gets it at the first change.
func TestOlderAccount(t *testing.T) {
	f := newTasks(t)
	f.sql("UPDATE accounts SET states = states[1:8]")
	f.call("TaskNotification/get", `{}`).want("list = []", "state = ?")

	eva := f.as("eva")
	f.call("TaskList/set", `{"update":{"$l":{"shareWith":{"eva":{"mayWrite":true}}}}}`)
	eva.call("Task/set", `{"accountId":"max-1","create":{"a":{"taskListIds":{"$l":true},"title":"Milk"}}}`).want("notCreated = {}")
	f.call("TaskNotification/get", `{}`).want(`list/0/type = "created"`, "list/1 = -")
}
