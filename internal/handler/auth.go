package handler

import (
	"context"
	"crypto/subtle"
	"maps"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect/v2"
	"golang.org/x/time/rate"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/zenkiet/bundle-pilot/internal/domain"
	"github.com/zenkiet/bundle-pilot/internal/gen/gatewayv1"
	"github.com/zenkiet/bundle-pilot/internal/gen/gatewayv1/gatewayv1connect"
)

type headers interface {
	Get(string) string
	Values(string) []string
}

type caller struct {
	who, scope string
	ip         netip.Addr
	exp        time.Time
}

type callerKey struct{}

func withCaller(ctx context.Context, c caller) context.Context {
	return context.WithValue(ctx, callerKey{}, c)
}

func from(ctx context.Context) caller {
	c, _ := ctx.Value(callerKey{}).(caller)
	return c
}

var needs = map[string]string{
	gatewayv1connect.GatewayServiceGetInfoProcedure:        "",
	gatewayv1connect.GatewayServiceLoginProcedure:          "",
	gatewayv1connect.GatewayServiceRefreshSessionProcedure: "",
	gatewayv1connect.GatewayServiceWhoAmIProcedure:         "read",
	gatewayv1connect.GatewayServiceGetStatusProcedure:      "read",
	gatewayv1connect.GatewayServiceWatchProcedure:          "read",
	gatewayv1connect.GatewayServiceListEventsProcedure:     "read",
	gatewayv1connect.GatewayServiceGetConfigProcedure:      "read",
	gatewayv1connect.GatewayServiceCheckConfigProcedure:    "read",
	gatewayv1connect.GatewayServiceDecideProcedure:         "read",
	gatewayv1connect.GatewayServiceListHistoryProcedure:    "read",
	gatewayv1connect.GatewayServiceGetRevisionProcedure:    "read",
}

func (rt *Router) authorize(h headers, ip netip.Addr, need string) (caller, *connect.Error) {
	snap := rt.cat.Current()
	a := snap.Config.Auth
	if a.Hash == "" {
		if snap.Setup == "" {
			return caller{}, connect.NewError(connect.CodeUnauthenticated, "admin account required: remove config.pb and restart to run setup")
		}
		tokenOK := subtle.ConstantTimeCompare([]byte(h.Get("X-Setup-Token")), []byte(snap.Setup)) == 1
		if need != "read" && !tokenOK {
			return caller{}, connect.NewError(connect.CodePermissionDenied,
				"setup token required: the gateway printed it to its log")
		}
		scope := "read"
		if tokenOK {
			scope = "admin"
		}
		return caller{who: "setup", scope: scope, ip: ip}, nil
	}

	secret, ok := strings.CutPrefix(h.Get("Authorization"), "Bearer ")
	if !ok {
		return caller{}, connect.NewError(connect.CodeUnauthenticated, "sign in required")
	}
	if strings.HasPrefix(secret, domain.SessionPrefix) {
		exp, ok := a.SessionExpiry(secret)
		if !ok {
			return caller{}, connect.NewError(connect.CodeUnauthenticated, "login expired or ended: sign in again")
		}
		return caller{who: a.Username, scope: "admin", ip: ip, exp: exp}, nil
	}
	t, found := snap.Config.Token(secret)
	now := time.Now()
	switch {
	case !found:
		rt.log.Warn("unknown token", "remote", ip)
		return caller{}, connect.NewError(connect.CodeUnauthenticated, "unknown token")
	case t.Expired(now):
		return caller{}, connect.Errorf(connect.CodeUnauthenticated, "token %s expired", t.Name)
	case !domain.Allows(t.Scope, need):
		return caller{}, connect.Errorf(connect.CodePermissionDenied,
			"token %s has scope %s, this needs %s", t.Name, t.Scope, need)
	}
	rt.cat.TokenUsed(t.Name, now)
	return caller{who: "token:" + t.Name, scope: t.Scope, ip: ip, exp: t.Expires}, nil
}

func (rt *Router) authInterceptor(next connect.ServerFunc) connect.ServerFunc {
	return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
		info, _ := connect.CallInfoForServerContext(ctx)
		h := info.RequestHeader()
		ip := clientIP(info.PeerAddr, h)
		need, listed := needs[spec.Procedure]
		if !listed {
			need = "admin"
		}
		if need == "" {
			return next(withCaller(ctx, caller{ip: ip}), spec, stream)
		}
		c, err := rt.authorize(h, ip, need)
		if err != nil {
			return err
		}
		return next(withCaller(ctx, c), spec, stream)
	}
}

func (rt *Router) auth(need string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, err := rt.authorize(r.Header, clientIP(r.RemoteAddr, r.Header), need)
		if err != nil {
			status := http.StatusForbidden
			if err.Code() == connect.CodeUnauthenticated {
				status = http.StatusUnauthorized
			}
			problem(w, r, status, err.Message())
			return
		}
		next(w, r.WithContext(withCaller(r.Context(), c)))
	}
}

func (rt *Router) Login(ctx context.Context, req *gatewayv1.LoginRequest) (*gatewayv1.LoginResponse, error) {
	a := rt.cat.Current().Config.Auth
	if a.Hash == "" {
		return nil, connect.NewError(connect.CodeFailedPrecondition, "no admin password yet: finish setup first")
	}
	ip := from(ctx).ip
	key := clientKey(ip)
	if d := rt.logins.wait(key, time.Now()); d > 0 {
		if info, ok := connect.CallInfoForServerContext(ctx); ok {
			info.ResponseHeader().Set("Retry-After", strconv.Itoa(int(d.Seconds())+1))
		}
		return nil, connect.NewError(connect.CodeResourceExhausted, "too many wrong passwords from this address: retry later")
	}
	select {
	case rt.verifying <- struct{}{}:
	default:
		return nil, connect.NewError(connect.CodeResourceExhausted, "too many logins at once, retry shortly")
	}
	good := domain.VerifyPassword(a.Hash, req.Password)
	<-rt.verifying
	if !good || subtle.ConstantTimeCompare([]byte(req.Username), []byte(a.Username)) != 1 {
		rt.logins.fail(key, time.Now())
		rt.log.Warn("login failed", "remote", ip)
		return nil, connect.NewError(connect.CodeUnauthenticated, "wrong username or password")
	}
	rt.logins.forget(key)
	token, exp := a.Session(time.Now())
	rt.log.Info("login", "user", a.Username, "remote", ip)
	return &gatewayv1.LoginResponse{Token: token, ExpiresAt: timestamppb.New(exp)}, nil
}

func (rt *Router) RefreshSession(ctx context.Context, _ *gatewayv1.RefreshSessionRequest) (*gatewayv1.RefreshSessionResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	secret, _ := strings.CutPrefix(info.RequestHeader().Get("Authorization"), "Bearer ")
	token, exp, err := rt.cat.Current().Config.Auth.Refresh(secret, time.Now())
	if err != nil {
		return nil, connect.NewError(connect.CodeUnauthenticated, err.Error())
	}
	return &gatewayv1.RefreshSessionResponse{Token: token, ExpiresAt: timestamppb.New(exp)}, nil
}

func (rt *Router) WhoAmI(ctx context.Context, _ *gatewayv1.WhoAmIRequest) (*gatewayv1.WhoAmIResponse, error) {
	c := from(ctx)
	out := &gatewayv1.WhoAmIResponse{By: c.who, Scope: c.scope}
	if !c.exp.IsZero() {
		out.ExpiresAt = timestamppb.New(c.exp)
	}
	return out, nil
}

const (
	loginBurst = 5
	loginEvery = time.Minute
)

type logins struct {
	mu sync.Mutex
	m  map[netip.Prefix]*rate.Limiter
}

func (l *logins) wait(key netip.Prefix, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	lim := l.m[key]
	if lim == nil {
		return 0
	}
	r := lim.ReserveN(now, 1)
	defer r.CancelAt(now)
	return r.DelayFrom(now)
}

func (l *logins) fail(key netip.Prefix, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	maps.DeleteFunc(l.m, func(_ netip.Prefix, lim *rate.Limiter) bool { return lim.TokensAt(now) >= loginBurst })
	lim := l.m[key]
	if lim == nil {
		lim = rate.NewLimiter(rate.Every(loginEvery), loginBurst)
		l.m[key] = lim
	}
	lim.AllowN(now, 1)
}

func (l *logins) forget(key netip.Prefix) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.m, key)
}

func clientKey(ip netip.Addr) netip.Prefix {
	p, _ := ip.Prefix(min(ip.BitLen(), 64))
	return p
}

func clientIP(peer string, h headers) netip.Addr {
	addr, _ := netip.ParseAddrPort(peer)
	ip := addr.Addr().Unmap()
	fwd := h.Values("X-Forwarded-For")
	viaProxy := ip.IsLoopback() || ip.IsPrivate()
	if len(fwd) == 0 || !viaProxy {
		return ip
	}
	hops := strings.Split(fwd[len(fwd)-1], ",")
	if last, err := netip.ParseAddr(strings.TrimSpace(hops[len(hops)-1])); err == nil {
		return last.Unmap()
	}
	return ip
}
