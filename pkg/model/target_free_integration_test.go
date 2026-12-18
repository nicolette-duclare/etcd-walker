//go:build integration

package model

import (
	"fmt"
	"testing"
)

// Optimization round: Create, CopyKey and RenameKey refuse a taken target in
// the write itself — on v3 through prefix compares, which only a real server
// can prove. Every combination of what is asked for and what is there.
func TestIntegrationWritesRefuseTakenTargets(t *testing.T) {
	for _, pc := range protocols() {
		t.Run(pc.name, func(t *testing.T) {
			m := pc.m(t)
			p := scratch(t, m)
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			must(m.Set(p+"/key", "orig"))
			must(m.Set(p+"/dir/child", "c"))
			must(m.Set(p+"/src", "s"))
			must(m.MkDir(p + "/empty")) // v3: a directory that is only its marker

			taken := []string{p + "/key", p + "/dir", p + "/empty"}
			for _, tgt := range taken {
				for name, op := range map[string]func() error{
					"create key": func() error { return m.Create(tgt, "x", false) },
					"create dir": func() error { return m.Create(tgt, "", true) },
					"copy key":   func() error { return m.CopyKey(p+"/src", tgt) },
					"rename key": func() error { return m.RenameKey(p+"/src", tgt) },
				} {
					if _, ok := AsExists(op()); !ok {
						t.Errorf("%s onto %s: not refused as ExistsError", name, tgt)
					}
				}
			}
			// Nothing was disturbed by the refusals.
			for k, want := range map[string]string{p + "/key": "orig", p + "/dir/child": "c", p + "/src": "s"} {
				if n, err := m.Get(k); err != nil || n.Value != want {
					t.Errorf("%s after refusals = %v, %v; want %q", k, n, err, want)
				}
			}

			// Free targets work, and the same name then counts as taken.
			for i, op := range []func(string) error{
				func(d string) error { return m.Create(d, "x", false) },
				func(d string) error { return m.Create(d, "", true) },
				func(d string) error { return m.CopyKey(p+"/src", d) },
			} {
				d := fmt.Sprintf("%s/free%d", p, i)
				must(op(d))
				if _, ok := AsExists(op(d)); !ok {
					t.Errorf("free%d: second write onto the same path not refused", i)
				}
			}
			must(m.RenameKey(p+"/src", p+"/moved"))
			if n, err := m.Get(p + "/moved"); err != nil || n.Value != "s" {
				t.Errorf("rename onto a free path: %v, %v", n, err)
			}
		})
	}
}
