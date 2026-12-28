package model

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	clientv2 "github.com/coreos/etcd/client"
	"go.etcd.io/etcd/api/v3/v3rpc/rpctypes"
	clientv3 "go.etcd.io/etcd/client/v3"
)

// scanTimeout stretches the per-operation timeout for a read whose cost grows
// with the subtree, as search does.
func scanTimeout(base time.Duration) time.Duration {
	return max(base*10, 30*time.Second)
}

// recent has the server sort by modification revision and send only the names of
// the newest keys, so it costs one small response however big the subtree is.
func (b *v3Backend) recent(dir string, limit int, rev int64) ([]*Node, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), scanTimeout(b.timeout))
	defer cancel()
	// Directory markers are filtered out below. Ask for more when they (and
	// not the end of the data) are why the page came up short.
	for ask := int64(limit) + 1; ; ask *= 4 {
		resp, err := b.cli.Get(ctx, withTrail(dir), atRev(rev, clientv3.WithPrefix(), clientv3.WithKeysOnly(),
			clientv3.WithSort(clientv3.SortByModRevision, clientv3.SortDescend), clientv3.WithLimit(ask))...)
		if err != nil {
			return nil, false, err
		}
		clusterID := fmt.Sprintf("%d", resp.Header.GetClusterId())
		var out []*Node
		for _, kv := range resp.Kvs {
			if strings.HasSuffix(string(kv.Key), "/"+dirMarker) {
				continue
			}
			out = append(out, &Node{
				Name:      normPath(string(kv.Key)),
				ClusterId: clusterID,
				LeaseID:   kv.Lease,
				CreateRev: kv.CreateRevision,
				ModRev:    kv.ModRevision,
				Version:   kv.Version,
			})
		}
		if len(out) > limit {
			return out[:limit], true, nil
		}
		if !resp.More {
			return out, false, nil
		}
	}
}

// recent on v2 has to read the subtree: the store cannot sort by index.
func (b *v2Backend) recent(dir string, limit int, rev int64) ([]*Node, bool, error) {
	if err := noRevisions(rev); err != nil {
		return nil, false, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), scanTimeout(b.timeout))
	defer cancel()
	resp, err := b.api.Get(ctx, normPath(dir), &clientv2.GetOptions{Recursive: true})
	if err != nil {
		if clientv2.IsKeyNotFound(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	var out []*Node
	var walk func(clientv2.Nodes)
	walk = func(nodes clientv2.Nodes) {
		for _, n := range nodes {
			if n.Dir {
				walk(n.Nodes)
				continue
			}
			out = append(out, &Node{
				Name:      n.Key,
				ClusterId: resp.ClusterID,
				TTL:       n.TTL,
				CreateRev: int64(n.CreatedIndex),
				ModRev:    int64(n.ModifiedIndex),
			})
		}
	}
	walk(resp.Node.Nodes)
	sort.SliceStable(out, func(i, j int) bool { return out[i].ModRev > out[j].ModRev })
	if len(out) > limit {
		return out[:limit], true, nil
	}
	return out, false, nil
}

func (b *v3Backend) leaseTTLs(ids []int64) (map[int64]int64, error) {
	if b.lessor == nil {
		return nil, fmt.Errorf("lease operations require a live etcd client")
	}
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout)
	defer cancel()
	out := make(map[int64]int64, len(ids))
	var mu sync.Mutex
	err := runParallel(len(ids), func(i int) error {
		ttl := int64(LeaseGone)
		resp, err := b.lessor.TimeToLive(ctx, clientv3.LeaseID(ids[i]))
		switch {
		case err == nil:
			// An expired lease is not an error: the server answers TTL -1.
			ttl = max(resp.TTL, LeaseGone)
		case isPermissionDenied(err):
			return nil // some other tenant's keys share it: unknown, not a failure
		case rpctypes.Error(err) != rpctypes.ErrLeaseNotFound:
			return err
		}
		mu.Lock()
		out[ids[i]] = ttl
		mu.Unlock()
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// leaseTTLs on v2 has nothing to add: a listing already carries every TTL.
func (b *v2Backend) leaseTTLs([]int64) (map[int64]int64, error) { return nil, nil }
