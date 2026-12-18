package model

import (
	"testing"
	"time"

	clientv2 "github.com/coreos/etcd/client"
)

func TestCountChildren(t *testing.T) {
	keys := [][]byte{
		[]byte("/d/a"), []byte("/d/b/x"), []byte("/d/b/y/z"), []byte("/d/b"), // b: key and dir
		[]byte("/d/.dir"), []byte("/d/c/.dir"), []byte("/d/"), []byte("/d//e"),
	}
	dirs, files := countChildren("/d/", keys)
	// dirs: b, c   files: a, b, e
	if dirs != 2 || files != 3 {
		t.Errorf("countChildren = %d dirs, %d keys; want 2, 3", dirs, files)
	}
}

// A small directory is summarised exactly, markers excluded from the total.
func TestV3DirSummaryComplete(t *testing.T) {
	b, kv := newTestBackend(map[string]string{
		"/d/a": "1", "/d/sub/x": "2", "/d/sub/y": "3", "/d/empty/.dir": "", "/other": "o",
	})
	kv.calls = map[string]int{}
	s, err := b.dirSummary("/d", 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Complete || s.Subdirs != 2 || s.Keys != 1 || s.Total != 3 {
		t.Errorf("summary = %+v, want complete 2 subdirs, 1 key, 3 keys in subtree", s)
	}
	if kv.calls["Get"] != 1 {
		t.Errorf("summary cost %d reads, want 1", kv.calls["Get"])
	}
}

// VPS round corner case: a key written with a trailing slash ("/d/", which
// some tools produce) is the directory's own name, not a child of it. ls used
// to normalise it to "/d" and then list it INSIDE /d/ as a phantom key "d"
// whose path (/d/d) does not exist.
func TestV3LsTrailingSlashKeyIsNotItsOwnChild(t *testing.T) {
	b, _ := newTestBackend(map[string]string{"/d/": "self", "/d/a": "1"})
	nodes, err := b.ls("/d", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes {
		if n.Name == "/d/d" {
			t.Fatalf("phantom child /d/d listed: %+v", nodes)
		}
	}
	if len(nodes) != 1 || nodes[0].Name != "/d/a" {
		t.Errorf("ls(/d) = %v, want just /d/a", names(nodes))
	}
	// From the parent it still shows, as the directory d.
	root, _ := b.ls("/", 0)
	if len(root) != 1 || root[0].Name != "/d" || !root[0].IsDir {
		t.Errorf("ls(/) = %v, want the directory /d", names(root))
	}
}

func names(ns []*Node) []string {
	out := make([]string, len(ns))
	for i, n := range ns {
		out[i] = n.Name
	}
	return out
}

// On v2 the summary is one non-recursive listing of the directory itself.
func TestV2DirSummaryCountsOneLevel(t *testing.T) {
	dir := &clientv2.Node{Key: "/d", Dir: true, Nodes: clientv2.Nodes{
		{Key: "/d/a", Value: "1"},
		{Key: "/d/b", Value: "2"},
		{Key: "/d/sub", Dir: true},
	}}
	fake := &fakeKeysAPI{gets: map[string]*clientv2.Response{"/d": {Node: dir}, "/d/": {Node: dir}}}
	b := &v2Backend{api: fake, timeout: time.Second}
	s, err := b.dirSummary("/d", 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Complete || s.Subdirs != 1 || s.Keys != 2 || s.Total != -1 {
		t.Errorf("v2 summary = %+v, want complete 1 subdir, 2 keys, total unknown", s)
	}
}
