package controller

import (
	"strings"
	"testing"

	"github.com/nexusriot/etcd-walker/pkg/model"
	"github.com/rivo/tview"
)

func TestPolicyProtectsTree(t *testing.T) {
	p := Policy{ProtectedPrefixes: []string{"/registry/pods", " ", "/vault"}}
	cases := []struct {
		dir, want string
		ok        bool
	}{
		// Covered by a prefix, as protects() already reported.
		{"/registry/pods", "/registry/pods", true},
		{"/registry/pods/ns", "/registry/pods", true},
		{"/vault/x", "/vault", true},
		// An ancestor of a protected prefix: the operation reaches into it.
		{"/registry", "/registry/pods", true},
		{"/registry/", "/registry/pods", true},
		{"/", "/registry/pods", true},
		// Siblings and string-prefix look-alikes are not ancestors.
		{"/registry/services", "", false},
		{"/reg", "", false},
		{"/registry/po", "", false},
		{"/apps", "", false},
	}
	for _, tc := range cases {
		got, ok := p.protectsTree(tc.dir)
		if ok != tc.ok || got != tc.want {
			t.Errorf("protectsTree(%q) = (%q,%v), want (%q,%v)", tc.dir, got, ok, tc.want, tc.ok)
		}
	}
	if _, ok := (Policy{}).protectsTree("/"); ok {
		t.Error("an empty policy protects nothing, not even from the root")
	}
}

// expectProtectedPrompt asserts the front page is the protected-prefix
// confirmation (it names the prefix, not just the directory's own name).
func expectProtectedPrompt(t *testing.T, c *Controller, prefix string) *tview.InputField {
	t.Helper()
	inp, ok := frontPage(c).(*tview.InputField)
	if !ok {
		t.Fatalf("expected the protected-prefix confirmation, got %T", frontPage(c))
	}
	if !strings.Contains(inp.GetTitle(), prefix+" is protected") {
		t.Fatalf("prompt does not name the protected prefix %s: %q", prefix, inp.GetTitle())
	}
	return inp
}

// Review finding: with /registry/pods protected, renaming /registry moved the
// protected subtree away with no confirmation at all — protection was only
// checked against the renamed path itself, which is not under the prefix.
func TestRenameAncestorOfProtectedPrefixAsksFirst(t *testing.T) {
	f := &fakeModel{nodes: map[string][]*model.Node{
		"/": {{Name: "/registry", IsDir: true}},
	}}
	c := newTestController(f)
	c.policy = Policy{ProtectedPrefixes: []string{"/registry/pods"}}
	c.updateList()
	c.view.List.SetCurrentItem(1)

	c.rename()
	form := formOnScreen(t, c)
	form.GetFormItem(0).(*tview.InputField).SetText("old-registry")
	pressButton(t, form, "Save")

	if len(f.renameDirCalls) != 0 {
		t.Fatalf("protected subtree renamed without confirmation: %v", f.renameDirCalls)
	}
	inp := expectProtectedPrompt(t, c, "/registry/pods")
	inp.SetText("pods")
	pressEnter(inp)
	if len(f.renameDirCalls) != 1 || f.renameDirCalls[0] != "/registry -> /old-registry" {
		t.Errorf("rename after confirmation = %v", f.renameDirCalls)
	}
}

// Renaming something ONTO an ancestor of a protected prefix writes into it.
func TestRenameOntoAncestorOfProtectedPrefixAsksFirst(t *testing.T) {
	f := &fakeModel{nodes: map[string][]*model.Node{
		"/": {{Name: "/staging", IsDir: true}},
	}}
	c := newTestController(f)
	c.policy = Policy{ProtectedPrefixes: []string{"/registry/pods"}}
	c.updateList()
	c.view.List.SetCurrentItem(1)

	c.rename()
	form := formOnScreen(t, c)
	form.GetFormItem(0).(*tview.InputField).SetText("registry")
	pressButton(t, form, "Save")

	if len(f.renameDirCalls) != 0 {
		t.Fatalf("subtree renamed onto a protected prefix's parent without confirmation: %v", f.renameDirCalls)
	}
	expectProtectedPrompt(t, c, "/registry/pods")
}

// A recursive delete of the ancestor asks for the protected prefix's word,
// not merely the directory's own name.
func TestDeleteAncestorOfProtectedPrefixAsksForProtectedWord(t *testing.T) {
	f := &fakeModel{nodes: map[string][]*model.Node{
		"/": {{Name: "/registry", IsDir: true}},
	}}
	c := newTestController(f)
	c.policy = Policy{ProtectedPrefixes: []string{"/registry/pods"}}
	c.updateList()
	c.view.List.SetCurrentItem(1)

	c.delete()
	inp := expectProtectedPrompt(t, c, "/registry/pods")
	inp.SetText("registry") // the directory's own name is not enough
	pressEnter(inp)
	if len(f.delDirCalls) != 0 {
		t.Fatalf("protected subtree deleted with the wrong word: %v", f.delDirCalls)
	}
}

// Ctrl+D of a directory onto the parent of a protected prefix copies into it.
func TestDuplicateDirOntoAncestorOfProtectedPrefixAsksFirst(t *testing.T) {
	f := &fakeModel{nodes: map[string][]*model.Node{
		"/": {{Name: "/seed", IsDir: true}},
	}}
	c := newTestController(f)
	c.policy = Policy{ProtectedPrefixes: []string{"/registry/pods"}}
	c.updateList()
	c.view.List.SetCurrentItem(1)

	c.duplicate()
	form := formOnScreen(t, c)
	form.GetFormItem(0).(*tview.InputField).SetText("/registry")
	pressButton(t, form, "Save")

	if len(f.calls) != 0 {
		t.Fatalf("copied into a protected subtree without confirmation: %v", f.calls)
	}
	expectProtectedPrompt(t, c, "/registry/pods")
}

// F6 of an ancestor directory into the other pane.
func TestCrossPaneMoveOfAncestorAsksFirst(t *testing.T) {
	f := &fakeModel{nodes: map[string][]*model.Node{
		"/": {{Name: "/registry", IsDir: true}},
	}}
	c := twoPaneController(f)
	c.policy = Policy{ProtectedPrefixes: []string{"/registry/pods"}}
	c.inactive.currentDir = "/archive/"
	c.view.List.SetCurrentItem(1)

	c.crossTransfer(true)
	if len(f.renameDirCalls) != 0 {
		t.Fatalf("protected subtree moved across panes without confirmation: %v", f.renameDirCalls)
	}
	expectProtectedPrompt(t, c, "/registry/pods")
}

// Keys (not directories) keep the exact-path semantics: a key named like the
// protected prefix's parent holds no subtree, so it is not gated.
func TestKeyOpsKeepExactPathProtection(t *testing.T) {
	f := &fakeModel{nodes: map[string][]*model.Node{
		"/": {{Name: "/registry"}},
	}}
	c := newTestController(f)
	c.policy = Policy{ProtectedPrefixes: []string{"/registry/pods"}}
	c.updateList()
	c.view.List.SetCurrentItem(1)

	c.rename()
	form := formOnScreen(t, c)
	form.GetFormItem(0).(*tview.InputField).SetText("registry-old")
	pressButton(t, form, "Save")
	if len(f.renameKeyCalls) != 1 {
		t.Errorf("plain key rename was gated or dropped: %v (front %T)", f.renameKeyCalls, frontPage(c))
	}
}
