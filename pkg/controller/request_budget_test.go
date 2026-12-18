package controller

import (
	"errors"
	"testing"
	"time"

	"github.com/nexusriot/etcd-walker/pkg/model"
	"github.com/rivo/tview"
)

// Request budgets of whole user actions, against the fake model. The VPS round
// measured every action's cost on a real cluster (test/e2e/perf.py); these pin
// the fixes so the redundant reads it found cannot creep back.

func budgetFake() *fakeModel {
	return &fakeModel{
		nodes: map[string][]*model.Node{
			"/":   {{Name: "/d", IsDir: true}, {Name: "/k"}},
			"/d/": {{Name: "/d/a"}, {Name: "/d/b"}},
		},
		gets: map[string]*model.Node{
			"/k":   {Name: "/k", Value: "v", ModRev: 3},
			"/d/a": {Name: "/d/a", Value: "a", ModRev: 4},
			"/d/b": {Name: "/d/b", Value: "b", ModRev: 5},
			"/d":   {Name: "/d", IsDir: true},
		},
		nodesAt: map[string][]*model.Node{"/": {{Name: "/k"}}},
		rev:     10,
	}
}

// resetCounts zeroes the read counters and puts the last cursor move long in
// the past, so no details refresh is coalesced into a deferred one that would
// land after the test has counted (the burst window of onFocus).
func resetCounts(c *Controller, f *fakeModel) {
	f.lsCalls, f.getCalls = 0, map[string]int{}
	c.lastFocus = time.Time{}
}

// A jump reads its target once and lists its parent once. It used to read the
// target three times: the jump's own read, a details refresh per cursor move
// while the list was rebuilt, and an explicit refresh.
func TestJumpReadsTargetOnce(t *testing.T) {
	f := budgetFake()
	c := newTestController(f)
	c.start()
	resetCounts(c, f)

	c.jump()
	inp := frontPage(c).(*tview.InputField)
	inp.SetText("/d/b")
	pressEnter(inp)

	if f.getCalls["/d/b"] != 1 || f.lsCalls != 1 {
		t.Errorf("jump cost %d reads of /d/b and %d listings, want 1 and 1 (gets: %v)", f.getCalls["/d/b"], f.lsCalls, f.getCalls)
	}
	if fp := currentMapKeyOf(c.view.List); fp != "b|file" {
		t.Errorf("cursor on %q, want b|file", fp)
	}
}

// Moving to a past revision lists the directory once: the readability probe
// and the listing shown are the same read.
func TestTimeTravelListsOnce(t *testing.T) {
	f := budgetFake()
	c := newTestController(f)
	c.start()
	resetCounts(c, f)

	c.applyRevision(5)

	if f.lsCalls != 1 {
		t.Errorf("going to a revision listed %d times, want 1", f.lsCalls)
	}
	if c.rev != 5 || c.listTitle() == "" {
		t.Errorf("pane not at rev 5: %d", c.rev)
	}
}

// A failed historical read still leaves the pane exactly as it was.
func TestTimeTravelFailureKeepsListing(t *testing.T) {
	f := budgetFake()
	f.revErr = errors.New("mvcc: required revision has been compacted")
	c := newTestController(f)
	c.start()
	before := len(c.currentNodes)

	c.applyRevision(5)

	if c.rev != 0 || len(c.currentNodes) != before {
		t.Errorf("failed time travel changed the pane: rev %d, %d nodes (had %d)", c.rev, len(c.currentNodes), before)
	}
}

// Saving a value refreshes its details with one read, not one per cursor move
// plus one.
func TestSaveValueReadsBackOnce(t *testing.T) {
	f := budgetFake()
	c := newTestController(f)
	c.start()
	c.selectRow("k", c.ordered)
	val := c.currentNodes["k|file"]
	resetCounts(c, f)

	c.saveValue(val, &model.Node{Name: "/k", Value: "v", ModRev: 3}, "v2")

	if f.getCalls["/k"] != 1 || f.lsCalls != 1 {
		t.Errorf("save cost %d reads of /k and %d listings, want 1 and 1", f.getCalls["/k"], f.lsCalls)
	}
}

// Setting a TTL: the dialog's re-read (needed for the CAS), the listing and
// one details read — the post-write refresh used to read the key twice.
func TestSetTTLRequestBudget(t *testing.T) {
	f := budgetFake()
	c := newTestController(f)
	c.start()
	c.selectRow("k", c.ordered)
	resetCounts(c, f)

	c.setTTL()
	form := formOnScreen(t, c)
	form.GetFormItem(0).(*tview.InputField).SetText("60")
	pressButton(t, form, "Save")

	if f.getCalls["/k"] != 2 || f.lsCalls != 1 {
		t.Errorf("TTL change cost %d reads of /k and %d listings, want 2 and 1", f.getCalls["/k"], f.lsCalls)
	}
}
