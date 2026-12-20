package handler

import (
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"golang.org/x/time/rate"

	"github.com/zenkiet/bundle-pilot/internal/gen/gatewayv1/gatewayv1connect"
	"github.com/zenkiet/bundle-pilot/internal/usecase"
)

const maxRequest = 1 << 20

type Router struct {
	cat       *usecase.Catalog
	log       *slog.Logger
	stop      <-chan struct{}
	started   time.Time
	verifying chan struct{}
	mu        sync.Mutex
	byVia     map[string]uint64
	byBundle  map[string]uint64
	traffic   traffic
	logins    logins
}

func New(cat *usecase.Catalog, origins []string, log *slog.Logger, stop <-chan struct{}) http.Handler {
	rt := &Router{
		cat:       cat,
		log:       log,
		stop:      stop,
		started:   time.Now(),
		verifying: make(chan struct{}, 2),
		byVia:     map[string]uint64{},
		byBundle:  map[string]uint64{},
		traffic:   traffic{byBundle: map[string]*[60]uint64{}, byVia: map[string]*[60]uint64{}},
		logins:    logins{m: map[netip.Prefix]*rate.Limiter{}},
	}
	srv := connect.NewServer(rt.authInterceptor)
	gatewayv1connect.RegisterGatewayServiceHandler(srv, rt)
	rpcMux := http.NewServeMux()
	connecthttp.Mount(rpcMux, srv,
		connecthttp.WithReadMaxBytes(maxRequest),
		connecthttp.WithCompressMinBytes(1024),
	)
	rpc := http.StripPrefix("/__gateway", rpcMux)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		select {
		case <-rt.stop:
			http.Error(w, "draining", http.StatusServiceUnavailable)
		default:
		}
	})
	mux.HandleFunc("POST /__gateway/data", rt.data)
	mux.HandleFunc("GET /__gateway/bundles/{name}", rt.getBundle)
	mux.HandleFunc("GET /__gateway/bundles/{version}/{path...}", rt.getBundleFile)
	mux.HandleFunc("PUT /__gateway/bundles/{name}", rt.auth("upload", rt.putBundle))
	mux.HandleFunc("DELETE /__gateway/bundles/{name}", rt.auth("admin", rt.deleteBundle))
	mux.Handle("POST /__gateway/"+gatewayv1connect.GatewayServiceName+"/", rpc)
	mux.HandleFunc("POST /__gateway"+gatewayv1connect.GatewayServiceWatchProcedure, func(w http.ResponseWriter, r *http.Request) {
		// A watch outlives the server's read and write timeouts.
		rc := http.NewResponseController(w)
		_ = rc.SetReadDeadline(time.Time{})
		_ = rc.SetWriteDeadline(time.Time{})
		rpc.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /__gateway/", func(w http.ResponseWriter, r *http.Request) {
		problem(w, r, http.StatusNotFound, "no such endpoint")
	})
	mux.HandleFunc("GET /", rt.root)
	return rt.cors(origins, mux)
}

func (rt *Router) root(w http.ResponseWriter, r *http.Request) {
	p, snap := r.URL.Path, rt.cat.Current()
	if len(snap.Bundles()) == 0 {
		problem(w, r, http.StatusServiceUnavailable, "no bundle deployed yet")
		return
	}
	base := snap.BasePath // always ends with "/"
	switch {
	case strings.HasPrefix(p, base):
		rel := p[len(base)-1:] // the path under base, keeping its leading "/"
		rt.static(w, r, snap, rel)
	case p == "/" || p == strings.TrimSuffix(base, "/"):
		if r.URL.RawQuery != "" {
			base += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, base, http.StatusFound)
	default:
		problem(w, r, http.StatusNotFound, "outside the app's base path "+base)
	}
}
