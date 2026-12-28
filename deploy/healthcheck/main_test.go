package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

func TestHTTP(t *testing.T) {
	status := http.StatusOK
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
	}))
	defer server.Close()

	if err := check(t.Context(), server.URL+"/readyz"); err != nil {
		t.Errorf("healthy server: %v", err)
	}
	status = http.StatusServiceUnavailable
	if err := check(t.Context(), server.URL+"/readyz"); err == nil {
		t.Error("a 503 passed as healthy")
	}
}

func TestGRPC(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	service := health.NewServer()
	server := grpc.NewServer()
	healthpb.RegisterHealthServer(server, service)
	go server.Serve(listener)
	defer server.Stop()

	target := "grpc://" + listener.Addr().String()
	if err := check(t.Context(), target); err != nil {
		t.Errorf("serving: %v", err)
	}
	service.SetServingStatus("", healthpb.HealthCheckResponse_NOT_SERVING)
	if err := check(t.Context(), target); err == nil {
		t.Error("NOT_SERVING passed as healthy")
	}
}

func TestUnreachable(t *testing.T) {
	// A port that was free a moment ago, with nobody listening.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	listener.Close()

	for _, target := range []string{"http://" + addr, "grpc://" + addr, "ftp://" + addr, "::"} {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		if err := check(ctx, target); err == nil {
			t.Errorf("%s passed as healthy", target)
		}
		cancel()
	}
}
