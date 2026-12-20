package handler

import (
	"context"
	"log/slog"
	"net/http/httptest"
	"testing"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	"github.com/zenkiet/bundle-pilot/internal/domain"
	"github.com/zenkiet/bundle-pilot/internal/gen/gatewayv1"
	"github.com/zenkiet/bundle-pilot/internal/gen/gatewayv1/gatewayv1connect"
	"github.com/zenkiet/bundle-pilot/internal/usecase"
)

type stubSource struct {
	usecase.Source
	inv domain.Inventory
}

func (s stubSource) Stamp() uint64                   { return 1 }
func (s stubSource) Load() (domain.Inventory, error) { return s.inv, nil }

func TestConnectV2AuthAndGetInfo(t *testing.T) {
	cat := usecase.NewCatalog(stubSource{inv: domain.Inventory{
		Setup:  "setup-secret",
		Config: domain.Config{Project: "shop"},
	}}, slog.New(slog.DiscardHandler))
	if err := cat.Reload(); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	defer close(stop)
	srv := httptest.NewServer(New(cat, nil, slog.New(slog.DiscardHandler), stop))
	defer srv.Close()

	client := gatewayv1connect.NewGatewayServiceClient(connect.NewClient(
		connecthttp.NewTransport(srv.Client(), srv.URL+"/__gateway", connecthttp.WithProtoJSON()),
	))

	info, err := client.GetInfo(context.Background(), &gatewayv1.GetInfoRequest{})
	if err != nil || !info.SetupRequired || info.ProjectName != "shop" {
		t.Fatalf("GetInfo = (%+v, %v)", info, err)
	}

	who, err := client.WhoAmI(context.Background(), &gatewayv1.WhoAmIRequest{})
	if err != nil || who.By != "setup" || who.Scope != "read" {
		t.Fatalf("WhoAmI without token = (%+v, %v)", who, err)
	}

	ctx, call := connect.NewClientContext(context.Background())
	call.RequestHeader().Set("X-Setup-Token", "setup-secret")
	who, err = client.WhoAmI(ctx, &gatewayv1.WhoAmIRequest{})
	if err != nil || who.Scope != "admin" {
		t.Fatalf("WhoAmI with setup token = (%+v, %v)", who, err)
	}

	if _, err := client.Reload(context.Background(), &gatewayv1.ReloadRequest{}); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("Reload without setup token = %v, want permission_denied", err)
	}
}

func TestAuthorizeFailsClosedWithoutAuthOrSetup(t *testing.T) {
	cat := usecase.NewCatalog(stubSource{inv: domain.Inventory{}}, slog.New(slog.DiscardHandler))
	if err := cat.Reload(); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	defer close(stop)
	srv := httptest.NewServer(New(cat, nil, slog.New(slog.DiscardHandler), stop))
	defer srv.Close()

	client := gatewayv1connect.NewGatewayServiceClient(connect.NewClient(
		connecthttp.NewTransport(srv.Client(), srv.URL+"/__gateway"),
	))
	if _, err := client.WhoAmI(context.Background(), &gatewayv1.WhoAmIRequest{}); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("WhoAmI without auth or setup = %v, want unauthenticated", err)
	}
}
