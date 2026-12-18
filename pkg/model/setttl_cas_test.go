package model

import (
	"testing"
	"time"
)

// VPS round finding: the TTL dialog re-read the key, then (after a protected
// prefix confirmation that can take the user seconds) rewrote the value it had
// read with an unconditional Put — reverting any write made in between.
// SetTTLAt is conditional on the revision the value was read at.
func TestV3SetTTLAtConflictWritesNothing(t *testing.T) {
	b, kv, ls := leasedBackend(map[string]string{"/k": "theirs"}, nil)
	kv.modRevs = map[string]int64{"/k": 31} // someone wrote after our read at 20

	err := b.setTTL("/k", "ours-stale", 120, 0, 20)
	ce, ok := AsConflict(err)
	if !ok {
		t.Fatalf("err = %v, want a conflict", err)
	}
	if ce.Actual != 31 || ce.Deleted {
		t.Errorf("conflict = %+v, want actual 31", ce)
	}
	if kv.store["/k"] != "theirs" {
		t.Errorf("value = %q: the concurrent write was reverted", kv.store["/k"])
	}
	// The lease granted for the failed write must not be left ticking.
	if len(ls.granted) != 1 || len(ls.revoked) != 1 {
		t.Errorf("granted %v, revoked %v: the unused lease leaked", ls.granted, ls.revoked)
	}
}

func TestV3SetTTLAtDeletedKeyIsNotResurrected(t *testing.T) {
	b, kv, _ := leasedBackend(map[string]string{}, nil)
	err := b.setTTL("/gone", "v", 0, 0, 20)
	ce, ok := AsConflict(err)
	if !ok || !ce.Deleted {
		t.Fatalf("err = %v, want a deleted-key conflict", err)
	}
	if _, ok := kv.store["/gone"]; ok {
		t.Error("a TTL change resurrected a deleted key")
	}
}

// The conditional path knows the old lease from the caller's read: it must not
// read the key again (that Range was pure overhead on every TTL change).
func TestV3SetTTLAtSkipsReread(t *testing.T) {
	b, kv, ls := leasedBackend(map[string]string{"/k": "v"}, map[string]int64{"/k": 42})
	ls.ttl[42] = 100
	kv.calls = map[string]int{}

	if err := b.setTTL("/k", "v", 120, 42, fakeModRev); err != nil {
		t.Fatal(err)
	}
	if kv.calls["Get"] != 0 {
		t.Errorf("conditional TTL write re-read the key %d time(s)", kv.calls["Get"])
	}
	if kv.calls["Txn"] != 1 || kv.calls["Put"] != 0 {
		t.Errorf("calls = %v, want exactly one Txn", kv.calls)
	}
	if kv.leases["/k"] == 42 || kv.leases["/k"] == 0 {
		t.Errorf("key lease = %d, want the new lease", kv.leases["/k"])
	}
	// The superseded lease was the key's alone: it is reaped.
	if len(ls.revoked) != 1 || ls.revoked[0] != 42 {
		t.Errorf("revoked %v, want [42]", ls.revoked)
	}
}

// v2: the same CAS rides on PrevIndex, with the new TTL on the same write.
func TestV2SetTTLAtIsConditional(t *testing.T) {
	fake := &fakeKeysAPI{}
	b := &v2Backend{api: fake, timeout: time.Second}
	if err := b.setTTL("/k", "v", 60, 0, 20); err != nil {
		t.Fatal(err)
	}
	set := fake.setFor("/k")
	if set == nil || set.opts == nil || set.opts.PrevIndex != 20 || set.opts.TTL != 60*time.Second {
		t.Fatalf("set = %+v, want PrevIndex 20 and TTL 60s", set)
	}
	// Unconditional SetTTL keeps its old shape: no PrevIndex.
	fake.sets = nil
	if err := b.setTTL("/k", "v", 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	if set := fake.setFor("/k"); set == nil || set.opts == nil || set.opts.PrevIndex != 0 || set.opts.TTL != 0 {
		t.Errorf("set = %+v, want a plain permanent write", set)
	}
}
