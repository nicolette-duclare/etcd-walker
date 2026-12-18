package controller

import (
	"strings"
	"testing"
	"time"

	"github.com/nexusriot/etcd-walker/pkg/model"
)

// VPS round request audit: focusing a directory listed its whole subtree (on
// v3 a prefix listing is recursive) to count its children. It must use the
// bounded summary instead, and never a listing.
func TestDirectoryFocusUsesBoundedSummary(t *testing.T) {
	f := budgetFake()
	c := newTestController(f)
	c.start()
	resetCounts(c, f)

	c.selectRow("d/", c.ordered)

	if f.lsCalls != 0 {
		t.Errorf("focusing a directory listed it %d time(s)", f.lsCalls)
	}
	if f.summaryCalls != 1 {
		t.Errorf("summary calls = %d, want 1", f.summaryCalls)
	}
	if txt := c.view.Details.GetText(true); !strings.Contains(txt, "Children: 2") {
		t.Errorf("details:\n%s", txt)
	}
}

// summaryModel serves a canned summary for the rendering test.
type summaryModel struct {
	*fakeModel
	sum model.DirSummary
}

func (s summaryModel) DirSummaryAt(string, int64) (model.DirSummary, error) { return s.sum, nil }

// A truncated summary says so instead of presenting partial counts as exact.
func TestDirectoryDetailsLargeSubtree(t *testing.T) {
	f := budgetFake()
	c := newTestController(summaryModel{f, model.DirSummary{Subdirs: 3, Keys: 40, Total: 250000}})
	c.start()
	c.lastFocus = time.Time{} // an isolated move, not part of a burst
	c.selectRow("d/", c.ordered)
	txt := c.view.Details.GetText(true)
	for _, want := range []string{"at least 43", "≥ 3", "≥ 40", "Keys in subtree: 250000"} {
		if !strings.Contains(txt, want) {
			t.Errorf("details missing %q:\n%s", want, txt)
		}
	}
}
