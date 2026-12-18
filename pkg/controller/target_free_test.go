package controller

import (
	"reflect"
	"strings"
	"testing"

	"github.com/nexusriot/etcd-walker/pkg/model"
	"github.com/rivo/tview"
)

// Optimization round: key copy / rename / cross-pane transfer no longer read
// the target first — the model's write refuses a taken path itself (one
// request instead of two, and no window for a concurrent write to be lost).
// These pin both halves: no pre-read, and a taken target still refused.

func TestDuplicateKeyNoPreReadAndRefusesTaken(t *testing.T) {
	f := &fakeModel{
		nodes: map[string][]*model.Node{"/app/": {{Name: "/app/src"}}},
		gets:  map[string]*model.Node{"/app/taken": {Name: "/app/taken"}},
	}
	c := newTestController(f)
	c.currentDir = "/app/"
	c.updateList()
	c.view.List.SetCurrentItem(1)
	f.getCalls = map[string]int{}

	c.duplicate()
	form := formOnScreen(t, c)
	form.GetFormItem(0).(*tview.InputField).SetText("copy")
	pressButton(t, form, "Save")
	if f.getCalls["/app/copy"] > 1 {
		t.Errorf("target read %d times; the copy checks it itself", f.getCalls["/app/copy"])
	}

	f.calls = nil
	c.view.List.SetCurrentItem(1)
	c.duplicate()
	form = formOnScreen(t, c)
	form.GetFormItem(0).(*tview.InputField).SetText("taken")
	pressButton(t, form, "Save")
	if len(f.calls) != 0 {
		t.Errorf("copy onto a taken key wrote: %v", f.calls)
	}
	if !modalSays(c, "Target exists") {
		t.Errorf("no Target exists error shown")
	}
}

func TestRenameKeyOntoTakenIsRefused(t *testing.T) {
	f := &fakeModel{
		nodes: map[string][]*model.Node{"/app/": {{Name: "/app/a"}}},
		gets:  map[string]*model.Node{"/app/b": {Name: "/app/b"}},
	}
	c := newTestController(f)
	c.currentDir = "/app/"
	c.updateList()
	c.view.List.SetCurrentItem(1)
	f.getCalls = map[string]int{}

	c.rename()
	form := formOnScreen(t, c)
	form.GetFormItem(0).(*tview.InputField).SetText("b")
	pressButton(t, form, "Save")

	if len(f.renameKeyCalls) != 0 {
		t.Errorf("rename onto a taken key went through: %v", f.renameKeyCalls)
	}
	if f.getCalls["/app/b"] != 0 {
		t.Errorf("target pre-read %d times", f.getCalls["/app/b"])
	}
	if !modalSays(c, "Target exists") {
		t.Errorf("no Target exists error shown")
	}
}

// A cross-pane key copy lists only the pane it wrote into; this pane's
// directory did not change. (It used to relist both.)
func TestCrossPaneKeyCopyListsOnlyTheTarget(t *testing.T) {
	f := &fakeModel{nodes: map[string][]*model.Node{
		"/src/": {{Name: "/src/key"}},
		"/dst/": nil,
	}}
	c := twoPaneController(f)
	c.currentDir = "/src/"
	c.updateList()
	c.inactive.currentDir = "/dst/"
	c.view.List.SetCurrentItem(1)
	f.lsCalls, f.getCalls = 0, map[string]int{}

	c.crossTransfer(false)

	if f.lsCalls != 1 || f.getCalls["/dst/key"] != 0 {
		t.Errorf("cross copy cost %d listings and %d target reads, want 1 and 0", f.lsCalls, f.getCalls["/dst/key"])
	}
}

// ...but a target inside this pane's directory, or a move, relists it.
func TestCrossPaneTransferRelistsSourceWhenAffected(t *testing.T) {
	for _, tc := range []struct {
		name, other string
		move        bool
		want        int
	}{
		{"copy into a subdirectory this pane does not show yet", "/src/sub/", false, 2},
		{"copy into a subdirectory this pane shows", "/src/shown/", false, 1},
		{"move", "/dst/", true, 2},
	} {
		f := &fakeModel{nodes: map[string][]*model.Node{"/src/": {{Name: "/src/key"}, {Name: "/src/shown", IsDir: true}}}}
		c := twoPaneController(f)
		c.currentDir = "/src/"
		c.updateList()
		c.inactive.currentDir = tc.other
		c.view.List.SetCurrentItem(1)
		f.lsCalls = 0
		c.crossTransfer(tc.move)
		if f.lsCalls != tc.want {
			t.Errorf("%s: %d listings, want %d", tc.name, f.lsCalls, tc.want)
		}
	}
}

func TestCrossPaneKeyCopyOntoTakenIsRefused(t *testing.T) {
	f := &fakeModel{
		nodes: map[string][]*model.Node{"/src/": {{Name: "/src/key"}}, "/dst/": nil},
		gets:  map[string]*model.Node{"/dst/key": {Name: "/dst/key"}},
	}
	c := twoPaneController(f)
	c.currentDir = "/src/"
	c.updateList()
	c.inactive.currentDir = "/dst/"
	c.view.List.SetCurrentItem(1)

	c.crossTransfer(false)

	if len(f.calls) != 0 || !modalSays(c, "already exists in the other pane") {
		t.Errorf("copy onto a taken key: calls %v", f.calls)
	}
}

func TestDryRunKeyCopyAndRenameStillRefuseTaken(t *testing.T) {
	f := &fakeModel{gets: map[string]*model.Node{"/taken": {Name: "/taken"}}}
	w := newJournaling(f, &Journal{}, true)
	if _, ok := model.AsExists(w.CopyKey("/a", "/taken")); !ok {
		t.Errorf("dry-run copy onto a taken key not refused")
	}
	if _, ok := model.AsExists(w.RenameKey("/a", "/taken")); !ok {
		t.Errorf("dry-run rename onto a taken key not refused")
	}
}

func TestIsUnder(t *testing.T) {
	for _, tc := range []struct {
		p, d string
		want bool
	}{
		{"/a/b", "/a/", true}, {"/a/b/c", "/a", true}, {"/ab", "/a/", false},
		{"/a", "/a/", false}, {"/x", "/", true}, {"/", "/", false},
	} {
		if got := isUnder(tc.p, tc.d); got != tc.want {
			t.Errorf("isUnder(%q, %q) = %t", tc.p, tc.d, got)
		}
	}
}

// modalSays reports whether the front page is a modal whose text contains s.
// tview.Modal has no text getter; its unexported field is read via reflect.
func modalSays(c *Controller, s string) bool {
	m, ok := frontPage(c).(*tview.Modal)
	if !ok {
		return false
	}
	return strings.Contains(reflect.ValueOf(m).Elem().FieldByName("text").String(), s)
}
