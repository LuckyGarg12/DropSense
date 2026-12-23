package ai

import (
	"context"
	"google.golang.org/grpc"
	health "google.golang.org/grpc/health/grpc_health_v1"
	"log"
	"time"
)

// Report state changes separately from the status of individual indexing jobs.
func Monitor(ctx context.Context, conn *grpc.ClientConn, watch bool) {
	client := health.NewHealthClient(conn)
	last := ""
	check := func() {
		probe, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		response, err := client.Check(probe, &health.HealthCheckRequest{})
		state := response.GetStatus().String()
		if err != nil {
			state = "OFFLINE — start ai-service/server.py with the same --source"
		}
		if ctx.Err() == nil && state != last {
			log.Printf("[AI SERVICE] %s %s", conn.Target(), state)
			last = state
		}
	}
	check()
	if watch {
		go func() {
			ticker := time.NewTicker(10 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					check()
				}
			}
		}()
	}
}
