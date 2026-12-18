package model

import (
	"context"
	"testing"
	"time"

	clientv2 "github.com/coreos/etcd/client"
)

// Optimization round: create is one conditional request. The UI used to read
// the path first and write second — a request more, and a window in which a
// concurrent create of the same name was silently overwritten.
func TestV3CreateIsOneConditionalTxn(t *testing.T) {
	b, kv := newTestBackend(map[string]string{"/taken": "old", "/dir/child": "c"})
	kv.calls = map[string]int{}

	if err := b.create("/new", "v", false); err != nil {
		t.Fatal(err)
	}
	if kv.store["/new"] != "v" {
		t.Errorf("key not written: %v", kv.store)
	}
	if err := b.create("/newdir", "ignored", true); err != nil {
		t.Fatal(err)
	}
	if _, ok := kv.store["/newdir/"+dirMarker]; !ok {
		t.Errorf("directory marker not written: %v", kv.store)
	}
	if kv.calls["Txn"] != 2 || kv.calls["Get"] != 0 || kv.calls["Put"] != 0 {
		t.Errorf("two creates cost %v, want exactly 2 Txn", kv.calls)
	}

	for _, tc := range []struct {
		path  string
		isDir bool
	}{
		{"/taken", false}, // a key is there
		{"/taken", true},  // a key is there, a directory is asked for
		{"/dir", false},   // a directory is there, a key is asked for
		{"/dir", true},
	} {
		err := b.create(tc.path, "clobber", tc.isDir)
		if _, ok := AsExists(err); !ok {
			t.Errorf("create %s (dir %t) = %v, want ExistsError", tc.path, tc.isDir, err)
		}
	}
	if kv.store["/taken"] != "old" || kv.store["/dir/child"] != "c" {
		t.Errorf("a refused create wrote anyway: %v", kv.store)
	}
	if _, ok := kv.store["/taken/"+dirMarker]; ok {
		t.Errorf("a refused mkdir wrote its marker")
	}
}

// existsKeysAPI answers creates the way a v2 server does: 105 for a taken path.
type existsKeysAPI struct {
	fakeKeysAPI
	taken map[string]bool
}

func (f *existsKeysAPI) Set(ctx context.Context, key, value string, opts *clientv2.SetOptions) (*clientv2.Response, error) {
	if opts != nil && opts.PrevExist == clientv2.PrevNoExist && f.taken[key] {
		return nil, clientv2.Error{Code: clientv2.ErrorCodeNodeExist, Message: "Key already exists"}
	}
	return f.fakeKeysAPI.Set(ctx, key, value, opts)
}

func TestV2CreateIsOneConditionalSet(t *testing.T) {
	fake := &existsKeysAPI{taken: map[string]bool{"/taken": true}}
	b := &v2Backend{api: fake, timeout: time.Second}

	if err := b.create("/k", "v", false); err != nil {
		t.Fatal(err)
	}
	if err := b.create("/d", "junk", true); err != nil {
		t.Fatal(err)
	}
	if len(fake.sets) != 2 {
		t.Fatalf("sets = %d, want 2", len(fake.sets))
	}
	k, d := fake.sets[0], fake.sets[1]
	if k.opts.PrevExist != clientv2.PrevNoExist || k.opts.Dir || k.value != "v" {
		t.Errorf("key create opts %+v value %q", k.opts, k.value)
	}
	if d.opts.PrevExist != clientv2.PrevNoExist || !d.opts.Dir || d.value != "" {
		t.Errorf("dir create opts %+v value %q", d.opts, d.value)
	}
	if _, ok := AsExists(b.create("/taken", "x", false)); !ok {
		t.Errorf("taken path not reported as ExistsError")
	}
}
