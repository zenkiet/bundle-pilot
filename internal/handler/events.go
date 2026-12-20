package handler

import (
	"context"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/zenkiet/bundle-pilot/internal/domain"
	"github.com/zenkiet/bundle-pilot/internal/gen/gatewayv1"
	"github.com/zenkiet/bundle-pilot/internal/gen/gatewayv1/gatewayv1connect"
)

const (
	maxEvents  = 500
	watchEvery = 10 * time.Second
)

func (rt *Router) ListEvents(_ context.Context, req *gatewayv1.ListEventsRequest) (*gatewayv1.ListEventsResponse, error) {
	limit := int(req.Limit)
	if limit <= 0 {
		limit = 100
	}
	out := &gatewayv1.ListEventsResponse{}
	for _, e := range rt.cat.Events(req.After, min(limit, maxEvents)) {
		out.Events = append(out.Events, event(e))
	}
	return out, nil
}

func (rt *Router) Watch(ctx context.Context, req *gatewayv1.WatchRequest, stream gatewayv1connect.GatewayServiceWatchServerStream) error {
	c := from(ctx)
	info, _ := connect.CallInfoForServerContext(ctx)
	after, limit := req.After, 100
	var seen *domain.Snapshot
	var sent time.Time
	timer := time.NewTimer(watchEvery)
	defer timer.Stop()
	for {
		ch := rt.cat.Changed()
		now := time.Now()
		if !c.exp.IsZero() && !now.Before(c.exp) {
			return connect.NewError(connect.CodeUnauthenticated, "token expired: refresh the login, or use another token, and watch again")
		}
		snap := rt.cat.Current()
		if seen != nil && snap != seen {
			if _, err := rt.authorize(info.RequestHeader(), c.ip, "read"); err != nil {
				return err
			}
		}
		events := rt.cat.Events(after, limit)
		if len(events) > 0 || snap != seen || now.Sub(sent) >= watchEvery {
			msg := &gatewayv1.WatchResponse{Status: rt.status()}
			for _, e := range events {
				msg.Events = append(msg.Events, event(e))
			}
			if err := stream.Send(msg); err != nil {
				return err
			}
			if len(events) > 0 {
				after = events[len(events)-1].ID
			}
			seen, sent, limit = snap, time.Now(), maxEvents
		}
		wait := max(time.Until(sent.Add(watchEvery)), 0)
		if !c.exp.IsZero() {
			wait = min(wait, max(time.Until(c.exp), 0))
		}
		timer.Reset(wait)
		select {
		case <-ctx.Done():
			return nil
		case <-rt.stop:
			return nil
		case <-ch:
		case <-timer.C:
		}
	}
}

func event(e domain.Event) *gatewayv1.Event {
	return &gatewayv1.Event{
		Id:       e.ID,
		At:       timestamppb.New(e.At),
		Kind:     e.Kind,
		By:       e.By,
		Bundle:   e.Bundle,
		Token:    e.Token,
		Revision: e.Revision,
		Note:     e.Note,
		Code:     e.Code,
		Rule:     e.Rule,
		Reason:   e.Reason,
	}
}
