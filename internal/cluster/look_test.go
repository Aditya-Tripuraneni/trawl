package cluster

import (
	"context"
	"net"
	"testing"

	trawlv1 "github.com/Aditya-Tripuraneni/trawl/gen/trawl/v1"
)

// A search that ends because another replica was faster also ends the look that it
// began. That says nothing about the replica, which must not count as unknown.
func TestLookThatIsCutShortChangesNothing(t *testing.T) {
	r, err := newReplica("r:1", func(ctx context.Context, _ string) (net.Conn, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	defer r.conn.Close()
	r.state.Store(&state{info: &trawlv1.InfoResponse{Generation: "g1"}})

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	(&shard{replicas: []*replica{r}}).look(ctx, 0)
	if got := r.info().GetGeneration(); got != "g1" {
		t.Errorf("the replica has generation %q now, want g1", got)
	}
}
