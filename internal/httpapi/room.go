package httpapi

import (
	"cmp"
	"context"
	"errors"
	"sync/atomic"
	"time"

	trawlv1 "github.com/Aditya-Tripuraneni/trawl/gen/trawl/v1"
)

// ordinaryLines is how many lines a search can ask for, files times lines per
// file, without counting as large. The page and the command line ask for 500.
const ordinaryLines = 1000

// largeWait is how long a large search waits for others of its kind to end.
const largeWait = time.Second

// maxUnsent is how many bytes of ordinary answers can wait for their clients
// without counting as running searches. Most answers have less than 100 kB, and
// the network takes that much before the client has read anything.
const maxUnsent = 32 << 20

var (
	errNoRoom         = errors.New("too many searches are running")
	errNoRoomForLarge = errors.New("too many searches with large answers are running")
)

// room limits the searches that run at the same time, and the memory that their
// answers take up until the clients have them.
type room struct {
	slots  chan struct{} // holds one element per running search
	large  chan struct{} // and this one per large search, until its answer is sent
	unsent atomic.Int64  // the size of the other answers that are being sent
}

// place is what one search takes up of a room.
type place struct {
	room   *room
	slot   bool
	large  bool
	unsent int64
}

// enter makes sure that there is room for a search. The caller must call leave
// once the answer is sent.
func (r *room) enter(ctx context.Context, req *trawlv1.SearchRequest) (*place, error) {
	p := &place{room: r}
	if isLarge(req) {
		// Waits here first, so that it does not take the place of another search.
		select {
		case r.large <- struct{}{}:
			p.large = true
		case <-time.After(largeWait):
			return nil, errNoRoomForLarge
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return nil, errNoRoomForLarge // it has not even begun
			}
			return nil, ctx.Err()
		}
	}
	select {
	case r.slots <- struct{}{}:
		p.slot = true
		return p, nil
	default:
		p.leave()
		return nil, errNoRoom
	}
}

// sending says that the search is over and that its answer has so many bytes.
// From here on it depends on the client how long it takes, so other searches get
// the slot. If too much is waiting for clients already, the answer keeps it.
func (p *place) sending(size int) {
	if !p.large {
		if p.room.unsent.Add(int64(size)) > maxUnsent {
			p.room.unsent.Add(-int64(size))
			return
		}
		p.unsent = int64(size)
	}
	p.slot = false
	<-p.room.slots
}

func (p *place) leave() {
	if p.slot {
		<-p.room.slots
	}
	if p.large {
		<-p.room.large
	}
	p.room.unsent.Add(-p.unsent)
}

func isLarge(req *trawlv1.SearchRequest) bool {
	// Zero stands for the protocol's defaults.
	return cmp.Or(req.MaxFiles, 50)*cmp.Or(req.MaxLinesPerFile, 10) > ordinaryLines
}
