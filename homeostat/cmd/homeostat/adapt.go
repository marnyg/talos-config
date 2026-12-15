// The adapt level's timer: once at start and then every hour, beside
// the tick. A run judges the ledger as of the local day's start and is
// idempotent within it (package adapt), so hourly is often enough to
// act on a new day soon after midnight and costs nothing in between.
package main

import (
	"context"
	"log"
	"time"

	"github.com/marnyg/talos-config/homeostat/adapt"
)

// runAdapt runs ad now and then every interval until ctx ends.
func runAdapt(ctx context.Context, ad *adapt.Adapter, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		rep, err := ad.Run(ctx, time.Now())
		switch {
		case err != nil && ctx.Err() == nil:
			log.Printf("homeostat: adapt: %v", err)
		case len(rep.Tuned)+len(rep.Proposed) > 0:
			log.Printf("homeostat: adapt: %d tuned, %d proposed, %d held", len(rep.Tuned), len(rep.Proposed), len(rep.Held))
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
