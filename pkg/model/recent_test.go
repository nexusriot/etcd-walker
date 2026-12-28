package model

import (
	"errors"
	"testing"

	"go.etcd.io/etcd/api/v3/v3rpc/rpctypes"
)

func TestV3RecentSkipsMarkers(t *testing.T) {
	b, _ := newTestBackend(map[string]string{"/a/x": "1", "/a/.dir": "", "/b": "2"})
	got, more, err := b.recent("/a", 5, 0)
	if err != nil || more || len(got) != 1 || got[0].Name != "/a/x" || got[0].ModRev == 0 {
		t.Errorf("%+v, %v, %v", got, more, err)
	}
}

func TestV3LeaseTTLs(t *testing.T) {
	kv := newFakeKV()
	l := newFakeLessor(kv)
	l.ttl[1], l.ttl[2] = 5, -1
	b := &v3Backend{cli: kv, lessor: l}
	got, err := b.leaseTTLs([]int64{1, 2})
	if err != nil || got[1] != 5 || got[2] != LeaseGone {
		t.Errorf("%v, %v", got, err)
	}
	l.ttlErr = rpctypes.ErrLeaseNotFound
	if got, err = b.leaseTTLs([]int64{1}); err != nil || got[1] != LeaseGone {
		t.Errorf("not found: %v, %v", got, err)
	}
	l.ttlErr = rpctypes.ErrPermissionDenied
	if got, err = b.leaseTTLs([]int64{1}); err != nil || len(got) != 0 {
		t.Errorf("denied: %v, %v", got, err)
	}
	l.ttlErr = errors.New("timed out")
	if _, err = b.leaseTTLs([]int64{1}); err == nil {
		t.Error("a failure must be reported")
	}
}
